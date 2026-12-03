package output

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/ispx-limited/natlog/internal/config"
	"github.com/ispx-limited/natlog/internal/event"
)

func sample() event.Event {
	return event.Event{
		Time: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Host: "cgn1", Vendor: "nfware",
		Kind: event.KindPortBlock, Action: event.ActionCreate, Protocol: 6,
		Subscriber: netip.MustParseAddr("100.64.1.2"), External: netip.MustParseAddr("203.0.113.1"),
		ExternalPort: 1024, ExternalPortEnd: 1535,
	}
}

func TestFilters(t *testing.T) {
	ev := sample()
	cases := []struct {
		name string
		cfg  []config.Filter
		want bool
	}{
		{"no filters", nil, true},
		{"kind equals", []config.Filter{{Field: "kind", Equals: "port_block"}}, true},
		{"kind equals other", []config.Filter{{Field: "kind", Equals: "session"}}, false},
		{"kind in", []config.Filter{{Field: "kind", In: []string{"session", "port_block"}}}, true},
		{"not in", []config.Filter{{Field: "kind", In: []string{"port_block"}, Not: true}}, false},
		{"cidr", []config.Filter{{Field: "subscriber", CIDR: "100.64.0.0/10"}}, true},
		{"cidr miss", []config.Filter{{Field: "subscriber", CIDR: "10.0.0.0/8"}}, false},
		{"protocol", []config.Filter{{Field: "protocol", Equals: "6"}}, true},
		{"all must pass", []config.Filter{{Field: "kind", Equals: "port_block"}, {Field: "host", Equals: "other"}}, false},
	}
	for _, c := range cases {
		fs, err := compileFilters(c.cfg)
		if err != nil {
			t.Fatal(err)
		}
		if got := fs.pass(&ev); got != c.want {
			t.Errorf("%s: pass = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestWebhookBatchesAndFields(t *testing.T) {
	var mu sync.Mutex
	var bodies [][]byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, b)
		mu.Unlock()
		if r.Header.Get("X-Test") != "yes" {
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()
	cfg := &config.Output{Type: "webhook", URL: srv.URL, Headers: map[string]string{"X-Test": "yes"}, BatchRows: 2, FlushInterval: 50 * time.Millisecond, Timeout: time.Second, Fields: []string{"subscriber", "external_port"}}
	o, err := New("webhook", cfg, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- o.Run(ctx) }()
	ev := sample()
	for i := 0; i < 3; i++ {
		if !o.Offer(&ev) {
			t.Fatal("offer refused")
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		mu.Lock()
		n := len(bodies)
		mu.Unlock()
		if n >= 2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 {
		t.Fatalf("got %d batches, want 2 (one full, one by timer)", len(bodies))
	}
	var first []map[string]any
	if err := json.Unmarshal(bodies[0], &first); err != nil {
		t.Fatal(err)
	}
	if len(first) != 2 || first[0]["subscriber"] != "100.64.1.2" || first[0]["external_port"] != float64(1024) || len(first[0]) != 2 {
		t.Errorf("first batch = %s", bodies[0])
	}
}

func TestOfferDropsWhenFull(t *testing.T) {
	b, err := newBase("x", &config.Output{}, 1)
	if err != nil {
		t.Fatal(err)
	}
	ev := sample()
	if !b.Offer(&ev) || b.Offer(&ev) {
		t.Error("second offer into a buffer of one should be refused")
	}
}
