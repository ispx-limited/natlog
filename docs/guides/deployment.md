# Deployment

![Left, one machine running natlog and ClickHouse with compose; right, a natlog per site sending to one ClickHouse, with lookups answered by any natlog](../assets/images/deploying.png)

## One machine

The `deploy/` directory is a complete deployment for one host: ClickHouse
and natlog in Docker Compose, natlog's configuration, and the ClickHouse
settings a log store wants (system logs off apart from `query_log` and
`part_log` for a week, memory held to 70 percent of RAM). The
[quickstart](quickstart.md) walks it. Publish syslog on 1514 to the
network; keep 8080 (lookups) and 9100 (metrics) on localhost or behind a
reverse proxy with TLS and your own access control in front.

Without Docker: download the release archive, put the binary in
`/usr/local/bin`, the configuration in `/etc/natlog/natlog.yml` with
secrets in `/etc/natlog/natlog.env`, and install
`deploy/natlog.service`. The unit runs as the `natlog` user with a
state directory under `/var/lib/natlog`, which is where the spool lives.

```sh
curl -LO https://github.com/ispx-limited/natlog/releases/latest/download/natlog_linux_amd64.tar.gz
tar xzf natlog_linux_amd64.tar.gz
sudo install natlog_linux_amd64/natlog /usr/local/bin/
sudo useradd --system --home /var/lib/natlog natlog
sudo install -D -m 640 -o natlog natlog_linux_amd64/natlog.example.yml /etc/natlog/natlog.yml
sudo install -m 644 natlog_linux_amd64/natlog.service /etc/systemd/system/
sudo systemctl enable --now natlog
```

## Sizing

Parsing is not the limit. A grammar turns a line into an event in under a
microsecond and the listener, parser and encoder run on a few cores for
any CGNAT deployment. The limits are the UDP socket and the store.

**Lines in.** UDP syslog drops at the kernel when natlog does not read
fast enough; natlog sets an 8 MB receive buffer and `readers` goroutines
per listener (default 2). For a device that logs several hundred thousand
lines a second, raise `readers`, raise `net.core.rmem_max` so the buffer
request is honoured, and prefer TCP from the device when it offers it: TCP
does not drop, it slows the sender.

**Rows stored.** Session logging on a busy CGNAT is tens of thousands of
events a second per box; port block logging is hundreds. Each row is about
12 bytes compressed for sessions and under 10 for port blocks, doubled by
the subscriber projection. The [storage](storage.md) page has the measured
numbers and a worked example. ClickHouse takes a 100000 row batch in well
under a second on ordinary hardware; `batch_rows` and `flush_interval`
trade latency for part count.

**Disk.** Size from retention: rows a day, times bytes a row, times
`retention_days`, times two for the projection. Give the spool directory
`spool_max_mb` on top, on the same disk or a different one, and alert on
`natlog_spool_bytes` above zero for more than a minute.

## Several collectors

Each CGNAT device sends to one natlog. Run one natlog per site or per
device and point them at one ClickHouse, or at a ClickHouse per site; the
lookup API on any natlog asks the store it is configured with, so an
operator who must query everything asks ClickHouse directly or runs a
natlog whose `clickhouse` block names a Distributed table. natlog has no
cluster state of its own; two natlogs never talk to each other.

For a device that must send to one address with failover, anycast or a UDP
load balancer in front of two natlogs works, with the caveat that a device
that logs a create to one collector and the delete to another still gets
a correct answer: both rows are in the same table.

## ClickHouse

natlog needs a user with `CREATE DATABASE`, `CREATE TABLE`, `ALTER`,
`INSERT` and `SELECT` on its database. Run ClickHouse on its own disk,
keep the settings in `deploy/clickhouse/natlog.xml`, and back the data
directory up as you would any store of record. Retention is the table TTL,
set from `retention_days` on every start as a metadata change; parts take
the new TTL as they merge. Restoring a backup restores the TTL with it.

A ClickHouse cluster with replication works unchanged for the insert path:
point natlog at a load balancer or a `Distributed` table. The schema is
`natlog schema`; apply it by hand with `ReplicatedMergeTree` when you want
replication, and natlog's own `CREATE TABLE IF NOT EXISTS` will find the
table present.

## When the store is down

The spool carries the events. The [architecture](architecture.md#what-happens-when-the-store-goes-away)
page shows a measured outage: ClickHouse paused for the length of a
million-line burst, 342 spooled batches, all replayed, nothing lost. Size
`spool_max_mb` for the longest outage you want to survive at your event
rate; the compressed RowBinary batch is roughly the size of the raw syslog
it came from.

## Monitoring

Scrape `:9100/metrics`. `/readyz` answers 503 when ClickHouse does not,
which is the signal to stop sending lookups there, not to restart natlog:
the spool is carrying the events meanwhile and `/healthz` says the process
is alive. The [configuration](configuration.md#metrics) page lists every
metric and what to alert on.

## Upgrading

Stop natlog, replace the binary or the image tag, start it. The spool
format and the schema are forward compatible within a major version; a
schema change arrives as an `ALTER` natlog runs on start and the release
notes say so. Spooled batches from the previous version are replayed.
