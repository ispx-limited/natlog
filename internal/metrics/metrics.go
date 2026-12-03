// Package metrics is a small Prometheus-style registry: counters and gauges
// with a fixed label set, rendered in the text exposition format. It is a
// few dozen lines instead of a client library because natlog exposes a few
// dozen series and nothing more, and the dependency would be the largest
// in the binary.
package metrics

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// Registry holds every metric the process exposes.
type Registry struct {
	mu      sync.Mutex
	metrics []metric
}

type metric interface {
	write(w io.Writer)
	name() string
}

// Default is the registry the process uses.
var Default = &Registry{}

// Counter is a monotonically increasing value, with or without labels.
type Counter struct {
	n, help string
	labels  []string
	mu      sync.Mutex
	series  map[string]*atomic.Uint64
	plain   atomic.Uint64
}

// NewCounter registers a counter. labels names the label keys every
// series carries, in order; With supplies the values.
func (r *Registry) NewCounter(name, help string, labels ...string) *Counter {
	c := &Counter{n: name, help: help, labels: labels, series: map[string]*atomic.Uint64{}}
	r.add(c)
	return c
}

// Add increases the unlabelled series.
func (c *Counter) Add(n uint64) { c.plain.Add(n) }

// Inc increases the unlabelled series by one.
func (c *Counter) Inc() { c.plain.Add(1) }

// With returns the series for these label values, creating it on first use.
func (c *Counter) With(values ...string) *atomic.Uint64 {
	key := strings.Join(values, "\x00")
	c.mu.Lock()
	defer c.mu.Unlock()
	s, ok := c.series[key]
	if !ok {
		s = new(atomic.Uint64)
		c.series[key] = s
	}
	return s
}

func (c *Counter) name() string { return c.n }

func (c *Counter) write(w io.Writer) {
	fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s counter\n", c.n, c.help, c.n)
	if len(c.labels) == 0 {
		fmt.Fprintf(w, "%s %d\n", c.n, c.plain.Load())
		return
	}
	c.mu.Lock()
	keys := make([]string, 0, len(c.series))
	for k := range c.series {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(w, "%s{%s} %d\n", c.n, labelPairs(c.labels, strings.Split(k, "\x00")), c.series[k].Load())
	}
	c.mu.Unlock()
}

// Gauge is a value that goes up and down.
type Gauge struct {
	n, help string
	labels  []string
	mu      sync.Mutex
	series  map[string]*atomic.Int64
	plain   atomic.Int64
	// fn, when set, is read at scrape time instead of the stored value.
	fn func() int64
}

// NewGauge registers a gauge.
func (r *Registry) NewGauge(name, help string, labels ...string) *Gauge {
	g := &Gauge{n: name, help: help, labels: labels, series: map[string]*atomic.Int64{}}
	r.add(g)
	return g
}

// NewGaugeFunc registers an unlabelled gauge read from fn at scrape time.
func (r *Registry) NewGaugeFunc(name, help string, fn func() int64) *Gauge {
	g := &Gauge{n: name, help: help, fn: fn}
	r.add(g)
	return g
}

// Set stores the unlabelled value.
func (g *Gauge) Set(v int64) { g.plain.Store(v) }

// Add changes the unlabelled value.
func (g *Gauge) Add(d int64) { g.plain.Add(d) }

// With returns the series for these label values.
func (g *Gauge) With(values ...string) *atomic.Int64 {
	key := strings.Join(values, "\x00")
	g.mu.Lock()
	defer g.mu.Unlock()
	s, ok := g.series[key]
	if !ok {
		s = new(atomic.Int64)
		g.series[key] = s
	}
	return s
}

func (g *Gauge) name() string { return g.n }

func (g *Gauge) write(w io.Writer) {
	fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s gauge\n", g.n, g.help, g.n)
	if g.fn != nil {
		fmt.Fprintf(w, "%s %d\n", g.n, g.fn())
		return
	}
	if len(g.labels) == 0 {
		fmt.Fprintf(w, "%s %d\n", g.n, g.plain.Load())
		return
	}
	g.mu.Lock()
	keys := make([]string, 0, len(g.series))
	for k := range g.series {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(w, "%s{%s} %d\n", g.n, labelPairs(g.labels, strings.Split(k, "\x00")), g.series[k].Load())
	}
	g.mu.Unlock()
}

func labelPairs(names, values []string) string {
	var b strings.Builder
	for i, n := range names {
		if i > 0 {
			b.WriteByte(',')
		}
		v := ""
		if i < len(values) {
			v = values[i]
		}
		v = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(v)
		fmt.Fprintf(&b, `%s="%s"`, n, v)
	}
	return b.String()
}

func (r *Registry) add(m metric) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.metrics {
		if e.name() == m.name() {
			panic("metrics: duplicate registration of " + m.name())
		}
	}
	r.metrics = append(r.metrics, m)
}

// Write renders every metric in the text exposition format.
func (r *Registry) Write(w io.Writer) {
	r.mu.Lock()
	ms := append([]metric(nil), r.metrics...)
	r.mu.Unlock()
	for _, m := range ms {
		m.write(w)
	}
}
