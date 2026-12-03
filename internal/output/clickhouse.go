package output

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/ispx-limited/natlog/internal/clickhouse"
	"github.com/ispx-limited/natlog/internal/config"
	"github.com/ispx-limited/natlog/internal/event"
	"github.com/ispx-limited/natlog/internal/metrics"
	"github.com/ispx-limited/natlog/internal/spool"
)

// ClickHouseFactory supplies the shared store client.
type ClickHouseFactory func() (*clickhouse.Client, error)

var (
	spoolBytes = metrics.Default.NewGauge("natlog_spool_bytes", "Bytes of batches waiting on disk for an output.", "output")
	spoolFiles = metrics.Default.NewGauge("natlog_spool_files", "Batches waiting on disk for an output.", "output")
)

// inFlight is how many encoded batches may wait for the sender before the
// next one goes to disk instead. Two keeps the sender busy while the next
// batch fills; more only hides a slow store in memory.
const inFlight = 2

// chOutput encodes events into RowBinary as they arrive and hands a batch
// to the sender when it reaches batch_rows or flush_interval, whichever
// first. The receive loop never waits on the store: when the sender has
// in-flight batches already, the batch goes to the spool and the replayer
// delivers it later. That split is what lets a burst of a million lines
// land while ClickHouse takes its time.
type chOutput struct {
	base
	client   *clickhouse.Client
	batch    int
	interval time.Duration
	spool    *spool.Spool
	enc      *clickhouse.RowBinary
	pool     sync.Pool
	toSend   chan *clickhouse.RowBinary
}

func newClickHouse(name string, cfg *config.Output, factory ClickHouseFactory, buffer int) (Output, error) {
	b, err := newBase(name, cfg, buffer)
	if err != nil {
		return nil, err
	}
	client, err := factory()
	if err != nil {
		return nil, err
	}
	sp, err := spool.Open(cfg.SpoolDir, cfg.SpoolMaxMB<<20)
	if err != nil {
		return nil, err
	}
	o := &chOutput{base: b, client: client, batch: cfg.BatchRows, interval: cfg.FlushInterval, spool: sp, toSend: make(chan *clickhouse.RowBinary, inFlight)}
	o.pool.New = func() any { return new(clickhouse.RowBinary) }
	o.enc = o.pool.Get().(*clickhouse.RowBinary)
	return o, nil
}

func (o *chOutput) encode(ev *event.Event) {
	e := o.enc
	e.DateTime64Milli(ev.Time)
	e.String(ev.Host)
	e.String(ev.Vendor)
	e.UInt8(uint8(ev.Kind))
	e.UInt8(uint8(ev.Action))
	e.String(ev.VRF)
	e.UInt8(ev.Protocol)
	e.IPv6(ev.Subscriber)
	e.UInt16(ev.SubscriberPort)
	e.IPv4(ev.External)
	e.UInt16(ev.ExternalPort)
	e.UInt16(ev.ExternalPortEnd)
	e.IPv4(ev.Dest)
	e.UInt16(ev.DestPort)
	e.String(ev.Username)
	e.String(ev.SessionID)
	e.String(ev.NAS)
	e.EndRow()
}

func (o *chOutput) Run(ctx context.Context) error {
	senderDone := make(chan struct{})
	senderCtx, stopSender := context.WithCancel(context.Background())
	go func() {
		defer close(senderDone)
		o.sender(senderCtx)
	}()

	t := time.NewTicker(o.interval)
	defer t.Stop()
	o.updateSpoolGauges()
	for {
		select {
		case ev := <-o.ch:
			o.encode(&ev)
			if o.enc.Rows() >= o.batch {
				o.hand()
			}
		case <-t.C:
			if o.enc.Rows() > 0 {
				o.hand()
			}
		case <-ctx.Done():
			drain(o.ch, o.encode)
			if o.enc.Rows() > 0 {
				o.hand()
			}
			close(o.toSend)
			select {
			case <-senderDone:
			case <-time.After(15 * time.Second):
				slog.Warn("clickhouse sender did not finish in time", "output", o.name)
			}
			stopSender()
			return nil
		}
	}
}

// hand passes the current batch to the sender, or spools it when the
// sender is behind, and starts a new one.
func (o *chOutput) hand() {
	batch := o.enc
	o.enc = o.pool.Get().(*clickhouse.RowBinary)
	o.enc.Reset()
	select {
	case o.toSend <- batch:
	default:
		o.toSpool(batch.Bytes(), batch.Rows(), errors.New("sender busy"))
		o.recycle(batch)
	}
}

func (o *chOutput) recycle(b *clickhouse.RowBinary) {
	// A buffer that grew past a generous size is dropped rather than kept
	// hot, so one burst does not pin memory for the life of the process.
	if b.Len() > 64<<20 {
		return
	}
	b.Reset()
	o.pool.Put(b)
}

// sender inserts batches in order and replays the spool between them.
func (o *chOutput) sender(ctx context.Context) {
	replay := time.NewTicker(5 * time.Second)
	defer replay.Stop()
	for {
		select {
		case b, ok := <-o.toSend:
			if !ok {
				shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				o.replay(shutdown)
				cancel()
				return
			}
			o.insert(ctx, b.Bytes(), b.Rows())
			o.recycle(b)
		case <-replay.C:
			o.replay(ctx)
		case <-ctx.Done():
			return
		}
	}
}

func (o *chOutput) insert(ctx context.Context, body []byte, rows int) {
	err := o.client.Insert(ctx, clickhouse.EventsTable, clickhouse.EventColumns, body)
	if err == nil {
		rowsTotal.With(o.name).Add(uint64(rows))
		flushesTotal.With(o.name, "ok").Add(1)
		return
	}
	flushesTotal.With(o.name, "error").Add(1)
	// A body ClickHouse rejected (a 4xx) will be rejected again on replay;
	// only a store that cannot be reached or is overloaded is worth
	// spooling for.
	var chErr *clickhouse.Error
	if errors.As(err, &chErr) && chErr.Status >= 400 && chErr.Status < 500 {
		slog.Error("clickhouse rejected a batch, dropping it", "output", o.name, "rows", rows, "error", err)
		droppedTotal.With(o.name, "rejected").Add(uint64(rows))
		return
	}
	o.toSpool(body, rows, err)
}

func (o *chOutput) toSpool(body []byte, rows int, cause error) {
	if serr := o.spool.Put(body); serr != nil {
		slog.Error("batch could not be spooled, dropping it", "output", o.name, "rows", rows, "cause", cause, "spool_error", serr)
		droppedTotal.With(o.name, "spool_full").Add(uint64(rows))
	} else {
		flushesTotal.With(o.name, "spooled").Add(1)
		slog.Warn("batch spooled", "output", o.name, "rows", rows, "cause", cause, "spool_files", o.spool.Files())
	}
	o.updateSpoolGauges()
}

// replay sends spooled batches oldest first while inserts succeed and no
// fresh batch is waiting, so a backlog never starves live data.
func (o *chOutput) replay(ctx context.Context) {
	for o.spool.Files() > 0 && len(o.toSend) == 0 {
		path, body, ok, err := o.spool.Oldest()
		if err != nil {
			slog.Error("spool read failed", "output", o.name, "error", err)
			return
		}
		if !ok {
			break
		}
		if err := o.client.Insert(ctx, clickhouse.EventsTable, clickhouse.EventColumns, body); err != nil {
			var chErr *clickhouse.Error
			if errors.As(err, &chErr) && chErr.Status >= 400 && chErr.Status < 500 {
				slog.Error("clickhouse rejected a spooled batch, discarding it", "output", o.name, "path", path, "error", err)
				_ = o.spool.Remove(path, len(body))
				continue
			}
			return
		}
		flushesTotal.With(o.name, "replayed").Add(1)
		if err := o.spool.Remove(path, len(body)); err != nil {
			slog.Error("spool remove failed", "output", o.name, "path", path, "error", err)
			return
		}
	}
	o.updateSpoolGauges()
}

func (o *chOutput) updateSpoolGauges() {
	spoolBytes.With(o.name).Store(o.spool.Size())
	spoolFiles.With(o.name).Store(o.spool.Files())
}
