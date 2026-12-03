// Package api answers the questions the logs exist for. Who held this
// public address and port at this time; what did this subscriber hold over
// this window. Every request carries a bearer token from the
// configuration, every answer is personal data, and every lookup is written
// to the audit table with the principal that asked, because the requester
// is usually a police force or an abuse desk and the ISP must be able to
// show who asked what.
package api

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ispx-limited/natlog/internal/clickhouse"
	"github.com/ispx-limited/natlog/internal/config"
	"github.com/ispx-limited/natlog/internal/metrics"
)

var requestsTotal = metrics.Default.NewCounter("natlog_api_requests_total", "API requests by endpoint and status.", "endpoint", "status")

// Server is the lookup API.
type Server struct {
	Addr      string
	Store     *clickhouse.Client
	Tokens    []config.Token
	Lookback  time.Duration
	Lookahead time.Duration
	MaxRows   int

	tokens   map[[32]byte]string
	throttle *throttle
	audit    *auditor
}

// Run serves until ctx is done.
func (s *Server) Run(ctx context.Context) error {
	s.tokens = map[[32]byte]string{}
	for _, t := range s.Tokens {
		s.tokens[sha256.Sum256([]byte(t.Token))] = t.Name
	}
	s.throttle = newThrottle(10, time.Minute)
	s.audit = newAuditor(s.Store)
	go s.audit.run(ctx) //nolint:gosec // ctx is the server's lifetime, not a request's

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/lookups/external", s.withAuth("external", s.lookupExternal))
	mux.HandleFunc("GET /v1/lookups/subscriber", s.withAuth("subscriber", s.lookupSubscriber))
	srv := &http.Server{Addr: s.Addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 120 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
		err := <-errc
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

type handler func(ctx context.Context, principal string, r *http.Request) (any, int, error)

// withAuth checks the bearer token, throttles failures per source, runs the
// handler, writes JSON and records the audit row.
func (s *Server) withAuth(endpoint string, h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		remote := remoteIP(r)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if s.throttle.blocked(remote) {
			requestsTotal.With(endpoint, "429").Add(1)
			writeError(w, http.StatusTooManyRequests, "too many failed authentications from this address, wait a minute")
			return
		}
		principal, ok := s.authenticate(r)
		if !ok {
			s.throttle.fail(remote)
			requestsTotal.With(endpoint, "401").Add(1)
			s.audit.record(auditRow{time: time.Now(), principal: "", remote: remote, kind: endpoint, query: r.URL.RawQuery, status: 401})
			writeError(w, http.StatusUnauthorized, "a valid bearer token is required")
			return
		}
		body, rows, err := h(r.Context(), principal, r)
		status := http.StatusOK
		if err != nil {
			status = rows
			if status == 0 {
				status = http.StatusInternalServerError
			}
			if status >= 500 {
				slog.Error("lookup failed", "endpoint", endpoint, "principal", principal, "error", err)
				err = errors.New("the lookup could not be completed")
			}
			rows = 0
		}
		requestsTotal.With(endpoint, strconv.Itoa(status)).Add(1)
		s.audit.record(auditRow{time: time.Now(), principal: principal, remote: remote, kind: endpoint, query: r.URL.RawQuery, rows: uint32(rows), status: uint16(status)})
		if err != nil {
			writeError(w, status, err.Error())
			return
		}
		w.WriteHeader(status)
		enc := json.NewEncoder(w)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(body)
	}
}

func (s *Server) authenticate(r *http.Request) (string, bool) {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if !strings.HasPrefix(h, prefix) {
		return "", false
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(h[len(prefix):])))
	// Compare against every token so the time taken does not say which
	// one was close.
	var found string
	for stored, name := range s.tokens {
		if subtle.ConstantTimeCompare(sum[:], stored[:]) == 1 {
			found = name
		}
	}
	return found, found != ""
}

func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func writeError(w http.ResponseWriter, status int, msg string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// throttle counts failed authentications per source and blocks a source
// past the limit for the window.
type throttle struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	fails  map[string][]time.Time
}

func newThrottle(limit int, window time.Duration) *throttle {
	return &throttle{limit: limit, window: window, fails: map[string][]time.Time{}}
}

func (t *throttle) prune(ip string, now time.Time) []time.Time {
	ts := t.fails[ip]
	i := 0
	for i < len(ts) && now.Sub(ts[i]) > t.window {
		i++
	}
	ts = ts[i:]
	if len(ts) == 0 {
		delete(t.fails, ip)
	} else {
		t.fails[ip] = ts
	}
	return ts
}

func (t *throttle) blocked(ip string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.prune(ip, time.Now())) >= t.limit
}

func (t *throttle) fail(ip string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	t.fails[ip] = append(t.prune(ip, now), now)
	// Bound the map against a flood of sources.
	if len(t.fails) > 10000 {
		for k := range t.fails {
			delete(t.fails, k)
			if len(t.fails) <= 5000 {
				break
			}
		}
	}
}

// parseTime accepts RFC 3339 or Unix seconds.
func parseTime(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, errors.New("missing")
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return time.Unix(n, 0).UTC(), nil
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("not RFC 3339 or Unix seconds")
	}
	return t.UTC(), nil
}

func parseDuration(s string, def time.Duration) (time.Duration, error) {
	if s == "" {
		return def, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("not a duration such as 30m or 24h")
	}
	return d, nil
}

func parseAddr(s string) (netip.Addr, error) {
	a, err := netip.ParseAddr(s)
	if err != nil {
		return a, fmt.Errorf("not an IP address")
	}
	return a.Unmap(), nil
}

// chTime formats a time the way a DateTime64(3) parameter is read.
func chTime(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05.000") }
