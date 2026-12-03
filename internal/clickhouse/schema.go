package clickhouse

import (
	"context"
	"fmt"
	"strings"
)

// EventsTable holds every translation event.
const EventsTable = "nat_events"

// AuditTable holds every lookup made through the API.
const AuditTable = "lookup_audit"

// EventColumns is the insert order for nat_events; the RowBinary encoder in
// the output writes them in exactly this order.
var EventColumns = []string{
	"time", "host", "vendor", "kind", "action", "vrf", "protocol",
	"subscriber", "subscriber_port", "external", "external_port", "external_port_end",
	"dest", "dest_port", "username", "session_id", "nas",
}

// AuditColumns is the insert order for lookup_audit.
var AuditColumns = []string{"time", "principal", "remote_addr", "kind", "query", "rows", "status"}

// eventsDDL is the events table.
//
// ORDER BY starts with the translated address and port because that is what
// every lawful lookup supplies, then time, so a lookup of one port on one
// address over a window reads a handful of granules. A port block row keeps
// its first port in external_port, so a lookup for port P on address X is a
// key range (X, 0..P) for blocks and (X, P) for everything else, both
// bounded. The projection re-sorts the same rows by subscriber for the
// other question an ISP asks, "what did this subscriber hold", at the cost
// of a second copy of the data, which the codecs keep small.
//
// Codecs were chosen by measuring each candidate on a million synthetic
// session events with random ports and destinations, the worst case for
// compression (docs/storage.md has the table). Time is not monotonic
// within the sort key, so plain ZSTD beats DoubleDelta on it; the external
// port is sorted, so Delta wins there. The TTL is the retention setting.
const eventsDDL = `CREATE TABLE IF NOT EXISTS %s.%s
(
    time DateTime64(3, 'UTC') CODEC(ZSTD(1)),
    host LowCardinality(String),
    vendor LowCardinality(String),
    kind Enum8('session' = 1, 'port' = 2, 'port_block' = 3, 'address' = 4),
    action Enum8('create' = 1, 'delete' = 2, 'update' = 3),
    vrf LowCardinality(String),
    protocol UInt8,
    subscriber IPv6 CODEC(ZSTD(1)),
    subscriber_port UInt16 CODEC(ZSTD(1)),
    external IPv4 CODEC(ZSTD(1)),
    external_port UInt16 CODEC(Delta(2), ZSTD(1)),
    external_port_end UInt16 CODEC(Delta(2), ZSTD(1)),
    dest IPv4 CODEC(ZSTD(3)),
    dest_port UInt16 CODEC(T64, ZSTD(1)),
    username String CODEC(ZSTD(1)),
    session_id String CODEC(ZSTD(1)),
    nas LowCardinality(String),
    PROJECTION by_subscriber
    (
        SELECT *
        ORDER BY (subscriber, time)
    )
)
ENGINE = MergeTree
PARTITION BY toDate(time)
ORDER BY (external, external_port, time)
TTL toDateTime(time) + toIntervalDay(%d)
SETTINGS index_granularity = 8192`

// auditDDL is the lookup audit. It is kept longer than the events it
// describes, because the question "who looked this up" outlives the data.
const auditDDL = `CREATE TABLE IF NOT EXISTS %s.%s
(
    time DateTime64(3, 'UTC') CODEC(DoubleDelta, ZSTD(1)),
    principal LowCardinality(String),
    remote_addr String,
    kind LowCardinality(String),
    query String CODEC(ZSTD(3)),
    rows UInt32,
    status UInt16
)
ENGINE = MergeTree
PARTITION BY toYYYYMM(time)
ORDER BY time
TTL toDateTime(time) + toIntervalDay(%d)`

// Migrate creates the database and tables when absent, and sets the
// retention on both. The TTL change is metadata only (materialize_ttl is
// off), so a start-up never rewrites parts; existing parts take the new
// TTL as they merge.
func (c *Client) Migrate(ctx context.Context, retentionDays, auditRetentionDays int) error {
	if retentionDays <= 0 || auditRetentionDays <= 0 {
		return fmt.Errorf("clickhouse: retention must be positive days")
	}
	db := c.cfg.Database
	if err := c.ExecDefaultDB(ctx, fmt.Sprintf("CREATE DATABASE IF NOT EXISTS %s", db)); err != nil {
		return err
	}
	if err := c.Exec(ctx, fmt.Sprintf(eventsDDL, db, EventsTable, retentionDays)); err != nil {
		return err
	}
	if err := c.Exec(ctx, fmt.Sprintf(auditDDL, db, AuditTable, auditRetentionDays)); err != nil {
		return err
	}
	ttl := func(table string, days int) string {
		return fmt.Sprintf("ALTER TABLE %s.%s MODIFY TTL toDateTime(time) + toIntervalDay(%d) SETTINGS materialize_ttl_after_modify = 0", db, table, days)
	}
	if err := c.Exec(ctx, ttl(EventsTable, retentionDays)); err != nil {
		return err
	}
	return c.Exec(ctx, ttl(AuditTable, auditRetentionDays))
}

// DDL returns the statements Migrate would run, for "natlog schema".
func DDL(database string, retentionDays, auditRetentionDays int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "CREATE DATABASE IF NOT EXISTS %s;\n\n", database)
	fmt.Fprintf(&b, eventsDDL+";\n\n", database, EventsTable, retentionDays)
	fmt.Fprintf(&b, auditDDL+";\n", database, AuditTable, auditRetentionDays)
	return b.String()
}
