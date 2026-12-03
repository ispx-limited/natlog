// Package pipeline connects inputs to outputs. A listener hands each line
// to the grammars its input allows; the first grammar whose match string
// the line contains and whose rule fits produces an event; the event goes
// through one bounded queue to a fan-out that offers it to every output.
// Parsing happens on the receiving goroutine because it costs about a
// microsecond, less than the channel hand-off a worker pool would add.
package pipeline

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/ispx-limited/natlog/internal/config"
	"github.com/ispx-limited/natlog/internal/event"
	"github.com/ispx-limited/natlog/internal/grammar"
	"github.com/ispx-limited/natlog/internal/metrics"
	"github.com/ispx-limited/natlog/internal/output"
	"github.com/ispx-limited/natlog/internal/syslog"
)

var (
	linesReceived    = metrics.Default.NewCounter("natlog_lines_received_total", "Lines received by an input.", "input")
	linesUnmatched   = metrics.Default.NewCounter("natlog_lines_unmatched_total", "Lines no grammar claimed, by input.", "input")
	linesDropped     = metrics.Default.NewCounter("natlog_lines_dropped_total", "Lines an input dropped before parsing, by reason.", "input", "reason")
	parseErrors      = metrics.Default.NewCounter("natlog_parse_errors_total", "Lines a grammar matched but could not turn into an event.", "vendor")
	eventsTotal      = metrics.Default.NewCounter("natlog_events_total", "Events parsed.", "vendor", "kind", "action")
	queueDropped     = metrics.Default.NewCounter("natlog_queue_dropped_total", "Events dropped because the queue to the outputs was full.")
	queueDepth       = metrics.Default.NewGauge("natlog_queue_depth", "Events waiting for the outputs.")
	syslogConns      = metrics.Default.NewGauge("natlog_syslog_connections", "Open TCP syslog connections.")
	unmatchedSampled = metrics.Default.NewCounter("natlog_unmatched_samples_logged_total", "Unmatched lines written to the log as samples.")
)

// Pipeline is one running configuration.
type Pipeline struct {
	cfg      *config.Config
	grammars grammar.Set
	outputs  []output.Output
	queue    chan event.Event
	inputs   []*syslog.Server
}

// New builds the pipeline: grammars, outputs and listeners, without
// starting anything.
func New(cfg *config.Config, grammars grammar.Set, outputs []output.Output) (*Pipeline, error) {
	p := &Pipeline{cfg: cfg, grammars: grammars, outputs: outputs, queue: make(chan event.Event, cfg.Queue)}
	for i := range cfg.Inputs {
		in := &cfg.Inputs[i]
		name := fmt.Sprintf("%s[%d]", in.Type, i)
		gs, err := p.grammarsFor(in)
		if err != nil {
			return nil, fmt.Errorf("inputs[%d]: %w", i, err)
		}
		srv := &syslog.Server{
			Addr: in.Listen, UDP: *in.UDP, TCP: *in.TCP, Readers: in.Readers,
			Handler:   p.handler(name, gs),
			Received:  func(n int) { linesReceived.With(name).Add(uint64(n)) },
			Dropped:   func(reason string) { linesDropped.With(name, reason).Add(1) },
			Connected: func(d int) { syslogConns.Add(int64(d)) },
		}
		p.inputs = append(p.inputs, srv)
	}
	return p, nil
}

func (p *Pipeline) grammarsFor(in *config.Input) ([]*grammar.Grammar, error) {
	names := in.Vendors
	if len(names) == 0 {
		names = p.grammars.Names()
	}
	gs := make([]*grammar.Grammar, 0, len(names))
	for _, n := range names {
		g, ok := p.grammars[n]
		if !ok {
			return nil, fmt.Errorf("unknown vendor %q (known: %s)", n, strings.Join(p.grammars.Names(), ", "))
		}
		gs = append(gs, g)
	}
	return gs, nil
}

// handler parses one received line and queues the event.
func (p *Pipeline) handler(input string, gs []*grammar.Grammar) syslog.Handler {
	var sampleMu sync.Mutex
	samples := 0
	return func(m syslog.Message) {
		line := grammar.Line{Text: m.Text, Time: m.Time, Host: m.Host, Program: m.Program}
		for _, g := range gs {
			if !g.Matches(line) {
				continue
			}
			ev, ok, err := g.Parse(line)
			if err != nil {
				parseErrors.With(g.Vendor).Add(1)
				slog.Debug("grammar matched but the event is invalid", "vendor", g.Vendor, "error", err, "line", m.Text)
				return
			}
			if !ok {
				continue
			}
			eventsTotal.With(g.Vendor, ev.Kind.String(), ev.Action.String()).Add(1)
			select {
			case p.queue <- ev:
			default:
				queueDropped.Add(1)
			}
			return
		}
		linesUnmatched.With(input).Add(1)
		// The first few unmatched lines are logged so an operator pointing
		// a new device at natlog sees what arrived and why nothing stored.
		sampleMu.Lock()
		if samples < 20 {
			samples++
			sampleMu.Unlock()
			unmatchedSampled.Inc()
			slog.Info("line matched no grammar", "input", input, "host", m.Host, "program", m.Program, "line", m.Text)
			return
		}
		sampleMu.Unlock()
	}
}

// Run starts listeners, outputs and the fan-out, and stops them all when
// ctx is done. Inputs stop first so the queue drains into the outputs
// before they flush.
func (p *Pipeline) Run(ctx context.Context) error {
	var wg sync.WaitGroup
	errc := make(chan error, len(p.inputs)+len(p.outputs))

	outCtx, stopOutputs := context.WithCancel(context.Background())
	defer stopOutputs()
	for _, o := range p.outputs {
		wg.Add(1)
		go func(o output.Output) {
			defer wg.Done()
			if err := o.Run(outCtx); err != nil {
				errc <- fmt.Errorf("output %s: %w", o.Name(), err)
			}
		}(o)
	}

	fanCtx, stopFan := context.WithCancel(context.Background())
	defer stopFan()
	fanDone := make(chan struct{})
	go func() {
		defer close(fanDone)
		p.fanOut(fanCtx)
	}()

	inCtx, stopInputs := context.WithCancel(ctx)
	defer stopInputs()
	var inWg sync.WaitGroup
	for _, in := range p.inputs {
		inWg.Add(1)
		go func(in *syslog.Server) {
			defer inWg.Done()
			if err := in.Run(inCtx); err != nil {
				errc <- err
			}
		}(in)
	}

	var err error
	select {
	case err = <-errc:
	case <-ctx.Done():
	}
	stopInputs()
	inWg.Wait()
	stopFan()
	<-fanDone
	stopOutputs()
	wg.Wait()
	return err
}

func (p *Pipeline) fanOut(ctx context.Context) {
	offer := func(ev *event.Event) {
		for _, o := range p.outputs {
			o.Offer(ev)
		}
	}
	for {
		select {
		case ev := <-p.queue:
			offer(&ev)
			queueDepth.Set(int64(len(p.queue)))
		case <-ctx.Done():
			for {
				select {
				case ev := <-p.queue:
					offer(&ev)
				default:
					queueDepth.Set(0)
					return
				}
			}
		}
	}
}
