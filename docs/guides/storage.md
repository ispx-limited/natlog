# Storage

The events table is designed around the lookup. Its primary key is
`(external, external_port, time)`: a request for one port on one address
over a window reads a few granules, and a port block lookup reads the key
range from port zero to the asked port on that address, since a block row
keeps its first port in `external_port`. A projection sorted by
`(subscriber, time)` answers the other question an ISP asks, what a
subscriber held, at the cost of a second copy of the data. The partition
is a day, so retention drops whole parts.

```sql
CREATE TABLE natlog.nat_events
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
    PROJECTION by_subscriber (SELECT * ORDER BY (subscriber, time))
)
ENGINE = MergeTree
PARTITION BY toDate(time)
ORDER BY (external, external_port, time)
TTL toDateTime(time) + toIntervalDay(90)
```

`natlog schema` prints it with the configured retention. The
[lookups](lookups.md) page shows the rows one lookup reads and how they are
replayed.

## Measured size

Codecs were chosen by loading a million synthetic NFWare session events
(20000 subscribers, 64 translated addresses, random subscriber and
translated ports, 5000 random destinations) and reading
`system.columns` after `OPTIMIZE TABLE ... FINAL`. Random ports and
destinations are the worst case; real traffic repeats destinations and
compresses better.

| Column | Candidates (bytes per row) | Chosen |
|---|---|---|
| `time` | DoubleDelta 3.89, Delta 2.89, T64 2.65, ZSTD 2.32 | ZSTD. Time is not monotonic inside the sort key, so delta coding hurts. |
| `dest` | ZSTD(1) 3.66, T64 4.00, ZSTD(3) 3.24 | ZSTD(3). |
| `subscriber` | ZSTD(1) 2.15, ZSTD(3) 2.18 | ZSTD(1). |
| `subscriber_port` | NONE 2.00, T64 2.00, ZSTD 2.00 | ZSTD(1). Random ports do not compress. |
| `external_port` | T64 1.16, Delta 0.77 | Delta. Sorted by the key, so deltas are small. |
| `dest_port` | T64 0.72 | T64. |
| `action`, `protocol` | 0.43, 0.40 | Enum8 and UInt8 with default codec. |
| `host`, `vendor`, `vrf`, `kind`, `external`, `nas` | under 0.02 each | LowCardinality or constant within a part. |

A session event is about 12 bytes a row in the table and the same again
in the projection, so plan on 24 bytes a row on disk. A port block event
has no destination and no subscriber port, so under 8 bytes a row before
the projection. The syslog line that produced each row was about 110
bytes.

## A worked example

A CGNAT box carrying 50000 subscribers with port block allocation of 512
ports, blocks lasting an hour on average, logs about 30 allocations and
releases a second: 2.6 million rows a day, 60 MB a day on disk, 5.5 GB
for 90 days. The same box logging every session at 40000 sessions a
second logs 80000 events a second (create and delete): 6.9 billion rows
a day, 165 GB a day, 15 TB for 90 days. Port block logging is what makes
retention affordable, and every vendor natlog ships offers it.

## Retention

`retention_days` is applied as the table TTL on every start, with
`materialize_ttl_after_modify = 0` so the change is metadata only;
existing parts take the new TTL as they merge. Expired rows are removed
when parts merge or when the TTL merge runs, so disk is freed within a
day of the boundary passing, not at the second.

The audit table keeps `audit_retention_days` (default two years) of
lookups: who asked what, when, from where and how many rows came back.
It is partitioned by month and ordered by time.

## Changing the schema

A column can be added with `ALTER TABLE ... ADD COLUMN` without stopping
natlog, since the insert names its columns. A new codec is a
`MODIFY COLUMN` that rewrites parts as they merge. Changing the sort key
or the projection means a new table and an `INSERT ... SELECT`; do it in a
maintenance window, or create the new table under another name, point
natlog's `database` at a database that holds it, and copy the old data
behind it.
