// Package output delivers events to destinations. Every output has the
// same shape: a bounded channel the pipeline writes into, a goroutine that
// batches what arrives and flushes by size or time, and filters that run
// before the channel so a destination only ever sees what it asked for.
// Outputs know nothing about vendors; they take event.Event and nothing
// else, so a new vendor grammar reaches every destination unchanged.
package output

import (
	"context"
	"fmt"
	"net/netip"
	"strconv"

	"github.com/ispx-limited/natlog/internal/config"
	"github.com/ispx-limited/natlog/internal/event"
	"github.com/ispx-limited/natlog/internal/metrics"
)

// Output is one destination.
type Output interface {
	// Name identifies the output in metrics and logs.
	Name() string
	// Offer hands an event to the output without blocking. It returns
	// false when the output's buffer is full and the event was dropped.
	Offer(ev *event.Event) bool
	// Run batches and delivers until ctx is done, then flushes what it
	// holds.
	Run(ctx context.Context) error
}

var (
	rowsTotal    = metrics.Default.NewCounter("natlog_output_rows_total", "Events delivered by an output.", "output")
	flushesTotal = metrics.Default.NewCounter("natlog_output_flushes_total", "Flushes by an output and their result.", "output", "result")
	droppedTotal = metrics.Default.NewCounter("natlog_output_dropped_total", "Events an output could not deliver, by reason.", "output", "reason")
	queueDepth   = metrics.Default.NewGauge("natlog_output_queue_depth", "Events waiting in an output's buffer.", "output")
)

// filters is the compiled form of config.Filter.
type filters []filter

type filter struct {
	field  string
	equals string
	in     map[string]bool
	prefix netip.Prefix
	not    bool
}

func compileFilters(cfg []config.Filter) (filters, error) {
	var fs filters
	for _, c := range cfg {
		f := filter{field: c.Field, equals: c.Equals, not: c.Not}
		if len(c.In) > 0 {
			f.in = map[string]bool{}
			for _, v := range c.In {
				f.in[v] = true
			}
		}
		if c.CIDR != "" {
			p, err := netip.ParsePrefix(c.CIDR)
			if err != nil {
				return nil, fmt.Errorf("filter %s: %w", c.Field, err)
			}
			f.prefix = p.Masked()
		}
		fs = append(fs, f)
	}
	return fs, nil
}

// pass reports whether every filter accepts the event.
func (fs filters) pass(ev *event.Event) bool {
	for i := range fs {
		f := &fs[i]
		var ok bool
		switch {
		case f.prefix.IsValid():
			ok = f.prefix.Contains(fieldAddr(ev, f.field))
		case f.in != nil:
			ok = f.in[fieldString(ev, f.field)]
		default:
			ok = fieldString(ev, f.field) == f.equals
		}
		if ok == f.not {
			return false
		}
	}
	return true
}

func fieldAddr(ev *event.Event, field string) netip.Addr {
	switch field {
	case "subscriber":
		return ev.Subscriber
	case "external":
		return ev.External
	case "dest":
		return ev.Dest
	}
	return netip.Addr{}
}

func fieldString(ev *event.Event, field string) string {
	switch field {
	case "host":
		return ev.Host
	case "vendor":
		return ev.Vendor
	case "kind":
		return ev.Kind.String()
	case "action":
		return ev.Action.String()
	case "vrf":
		return ev.VRF
	case "protocol":
		return strconv.Itoa(int(ev.Protocol))
	case "subscriber":
		return ev.Subscriber.String()
	case "external":
		return ev.External.String()
	case "dest":
		return ev.Dest.String()
	case "username":
		return ev.Username
	case "nas":
		return ev.NAS
	}
	return ""
}

// base is the buffering every output shares.
type base struct {
	name    string
	filters filters
	ch      chan event.Event
}

func newBase(name string, cfg *config.Output, buffer int) (base, error) {
	fs, err := compileFilters(cfg.Filters)
	if err != nil {
		return base{}, err
	}
	return base{name: name, filters: fs, ch: make(chan event.Event, buffer)}, nil
}

func (b *base) Name() string { return b.name }

func (b *base) Offer(ev *event.Event) bool {
	if !b.filters.pass(ev) {
		return true
	}
	select {
	case b.ch <- *ev:
		queueDepth.With(b.name).Store(int64(len(b.ch)))
		return true
	default:
		droppedTotal.With(b.name, "buffer_full").Add(1)
		return false
	}
}

// New builds an output from its configuration. name is unique per output
// in the file (type plus index when a type appears more than once).
func New(name string, cfg *config.Output, ch ClickHouseFactory, buffer int) (Output, error) {
	switch cfg.Type {
	case "stdout":
		return newStdout(name, cfg, buffer)
	case "webhook":
		return newWebhook(name, cfg, buffer)
	case "clickhouse":
		return newClickHouse(name, cfg, ch, buffer)
	}
	return nil, fmt.Errorf("output %s: unknown type %q", name, cfg.Type)
}
