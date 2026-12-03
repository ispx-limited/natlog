package output

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"time"

	"github.com/ispx-limited/natlog/internal/config"
	"github.com/ispx-limited/natlog/internal/event"
)

// stdout writes one JSON object per event, for a pipe into another tool
// or for watching what a grammar produces on a live device.
type stdout struct {
	base
	interval time.Duration
}

func newStdout(name string, cfg *config.Output, buffer int) (Output, error) {
	b, err := newBase(name, cfg, buffer)
	if err != nil {
		return nil, err
	}
	iv := cfg.FlushInterval
	if iv == 0 {
		iv = time.Second
	}
	return &stdout{base: b, interval: iv}, nil
}

func (s *stdout) Run(ctx context.Context) error {
	w := bufio.NewWriterSize(os.Stdout, 256*1024)
	enc := json.NewEncoder(w)
	t := time.NewTicker(s.interval)
	defer t.Stop()
	flush := func() {
		if err := w.Flush(); err != nil {
			flushesTotal.With(s.name, "error").Add(1)
			return
		}
		flushesTotal.With(s.name, "ok").Add(1)
	}
	for {
		select {
		case ev := <-s.ch:
			if err := enc.Encode(ev.ToJSON()); err == nil {
				rowsTotal.With(s.name).Add(1)
			}
			if w.Buffered() > 200*1024 {
				flush()
			}
		case <-t.C:
			if w.Buffered() > 0 {
				flush()
			}
		case <-ctx.Done():
			for {
				select {
				case ev := <-s.ch:
					_ = enc.Encode(ev.ToJSON())
					rowsTotal.With(s.name).Add(1)
				default:
					flush()
					return nil
				}
			}
		}
	}
}

var _ Output = (*stdout)(nil)

// drain empties what remains in a channel into fn, for shutdown.
func drain(ch <-chan event.Event, fn func(*event.Event)) {
	for {
		select {
		case ev := <-ch:
			fn(&ev)
		default:
			return
		}
	}
}
