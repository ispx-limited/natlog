package api

import (
	"context"
	"log/slog"
	"time"

	"github.com/ispx-limited/natlog/internal/clickhouse"
)

// auditRow is one lookup as recorded.
type auditRow struct {
	time      time.Time
	principal string
	remote    string
	kind      string
	query     string
	rows      uint32
	status    uint16
}

// auditor batches audit rows into ClickHouse once a second, so a burst of
// lookups is one part, and logs each one as it happens so the record also
// exists in the operator's log pipeline.
type auditor struct {
	store *clickhouse.Client
	ch    chan auditRow
}

func newAuditor(store *clickhouse.Client) *auditor {
	return &auditor{store: store, ch: make(chan auditRow, 1024)}
}

func (a *auditor) record(r auditRow) {
	slog.Info("lookup", "principal", r.principal, "remote", r.remote, "kind", r.kind, "query", r.query, "rows", r.rows, "status", r.status)
	select {
	case a.ch <- r:
	default:
		slog.Error("audit buffer full, lookup not recorded in the store", "principal", r.principal, "query", r.query)
	}
}

func (a *auditor) run(ctx context.Context) {
	var enc clickhouse.RowBinary
	t := time.NewTicker(time.Second)
	defer t.Stop()
	flush := func(ctx context.Context) {
		if enc.Rows() == 0 {
			return
		}
		if err := a.store.Insert(ctx, clickhouse.AuditTable, clickhouse.AuditColumns, enc.Bytes()); err != nil {
			slog.Error("audit insert failed", "rows", enc.Rows(), "error", err)
		}
		enc.Reset()
	}
	for {
		select {
		case r := <-a.ch:
			enc.DateTime64Milli(r.time)
			enc.String(r.principal)
			enc.String(r.remote)
			enc.String(r.kind)
			enc.String(r.query)
			enc.UInt32(r.rows)
			enc.UInt16(r.status)
			enc.EndRow()
		case <-t.C:
			flush(ctx)
		case <-ctx.Done():
			for {
				select {
				case r := <-a.ch:
					enc.DateTime64Milli(r.time)
					enc.String(r.principal)
					enc.String(r.remote)
					enc.String(r.kind)
					enc.String(r.query)
					enc.UInt32(r.rows)
					enc.UInt16(r.status)
					enc.EndRow()
				default:
					shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					flush(shutdown)
					cancel()
					return
				}
			}
		}
	}
}
