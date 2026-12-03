package output

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/ispx-limited/natlog/internal/config"
	"github.com/ispx-limited/natlog/internal/event"
)

// webhook POSTs batches of events as a JSON array. A batch that fails is
// retried a few times with a short backoff and then dropped, counted: a
// webhook is a notification path, not the store of record, so natlog
// never lets it hold up the store.
type webhook struct {
	base
	url      string
	headers  map[string]string
	fields   map[string]bool
	batch    int
	interval time.Duration
	client   *http.Client
}

func newWebhook(name string, cfg *config.Output, buffer int) (Output, error) {
	b, err := newBase(name, cfg, buffer)
	if err != nil {
		return nil, err
	}
	w := &webhook{
		base: b, url: cfg.URL, headers: cfg.Headers, batch: cfg.BatchRows, interval: cfg.FlushInterval,
		client: &http.Client{Timeout: cfg.Timeout},
	}
	if len(cfg.Fields) > 0 {
		w.fields = map[string]bool{}
		for _, f := range cfg.Fields {
			w.fields[f] = true
		}
	}
	return w, nil
}

func (w *webhook) Run(ctx context.Context) error {
	pending := make([]event.Event, 0, w.batch)
	t := time.NewTicker(w.interval)
	defer t.Stop()
	for {
		select {
		case ev := <-w.ch:
			pending = append(pending, ev)
			if len(pending) >= w.batch {
				w.send(ctx, pending)
				pending = pending[:0]
			}
		case <-t.C:
			if len(pending) > 0 {
				w.send(ctx, pending)
				pending = pending[:0]
			}
		case <-ctx.Done():
			drain(w.ch, func(ev *event.Event) { pending = append(pending, *ev) })
			if len(pending) > 0 {
				shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				w.send(shutdown, pending)
				cancel()
			}
			return nil
		}
	}
}

func (w *webhook) encode(evs []event.Event) []byte {
	var buf bytes.Buffer
	buf.WriteByte('[')
	for i := range evs {
		if i > 0 {
			buf.WriteByte(',')
		}
		j := evs[i].ToJSON()
		if w.fields == nil {
			b, _ := json.Marshal(j)
			buf.Write(b)
			continue
		}
		full, _ := json.Marshal(j)
		var m map[string]json.RawMessage
		_ = json.Unmarshal(full, &m)
		for k := range m {
			if !w.fields[k] {
				delete(m, k)
			}
		}
		b, _ := json.Marshal(m)
		buf.Write(b)
	}
	buf.WriteByte(']')
	return buf.Bytes()
}

func (w *webhook) send(ctx context.Context, evs []event.Event) {
	body := w.encode(evs)
	backoff := 500 * time.Millisecond
	for attempt := 0; attempt < 4; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.url, bytes.NewReader(body))
		if err != nil {
			break
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "natlog")
		for k, v := range w.headers {
			req.Header.Set(k, v)
		}
		resp, err := w.client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				rowsTotal.With(w.name).Add(uint64(len(evs)))
				flushesTotal.With(w.name, "ok").Add(1)
				return
			}
			err = &httpStatus{resp.StatusCode}
		}
		flushesTotal.With(w.name, "error").Add(1)
		slog.Warn("webhook delivery failed", "output", w.name, "attempt", attempt+1, "error", err)
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			droppedTotal.With(w.name, "delivery_failed").Add(uint64(len(evs)))
			return
		}
		backoff *= 2
	}
	droppedTotal.With(w.name, "delivery_failed").Add(uint64(len(evs)))
}

type httpStatus struct{ code int }

func (h *httpStatus) Error() string {
	return "HTTP " + strconv.Itoa(h.code) + " " + http.StatusText(h.code)
}
