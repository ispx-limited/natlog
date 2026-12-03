package metrics

import (
	"strings"
	"testing"
)

func TestExposition(t *testing.T) {
	r := &Registry{}
	c := r.NewCounter("natlog_events_total", "Events.", "vendor", "kind")
	c.With("nfware", "session").Add(3)
	c.With("a10", `we"ird`).Add(1)
	g := r.NewGauge("natlog_queue_depth", "Depth.")
	g.Set(42)
	f := r.NewGaugeFunc("natlog_up", "Up.", func() int64 { return 1 })
	_ = f
	var b strings.Builder
	r.Write(&b)
	out := b.String()
	for _, want := range []string{
		"# TYPE natlog_events_total counter",
		`natlog_events_total{vendor="a10",kind="we\"ird"} 1`,
		`natlog_events_total{vendor="nfware",kind="session"} 3`,
		"natlog_queue_depth 42",
		"natlog_up 1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}

func TestDuplicatePanics(t *testing.T) {
	r := &Registry{}
	r.NewCounter("x", "")
	defer func() {
		if recover() == nil {
			t.Error("duplicate registration did not panic")
		}
	}()
	r.NewCounter("x", "")
}
