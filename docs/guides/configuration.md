# Configuration

natlog reads one YAML file, `natlog.yml` by default or the path given to
`run -config`. `${NAME}` anywhere in the file is replaced from the
environment before parsing, and a variable that is not set stops natlog
with a message naming it, so a secret is never silently empty. Every
setting has a default; `natlog.example.yml` in the repository lists them
all.

## clickhouse

The store, shared by the clickhouse output and the lookup API.

| Key | Default | Meaning |
|---|---|---|
| `url` | `http://127.0.0.1:8123` | The HTTP interface. `https://` works; set `insecure_skip_verify: true` for a lab certificate. |
| `database` | `natlog` | Created on start if absent. |
| `username`, `password` | empty | Sent as the ClickHouse user and key headers. |
| `timeout` | `60s` | Per request. |
| `retention_days` | `90` | How long events are kept. Applied as the table TTL on every start, as a metadata change, so editing it here and restarting changes the store. |
| `audit_retention_days` | `730` | How long the record of lookups is kept. |

## inputs

A list of listeners. Each is a syslog server on one address over UDP, TCP
or both.

```yaml
inputs:
  - type: syslog
    listen: 0.0.0.0:1514
    udp: true
    tcp: true
    readers: 2
    vendors: [nfware, juniper_srx]
```

`readers` is the number of goroutines reading the UDP socket; two is
plenty for one device, raise it when a single listener takes several
hundred thousand lines a second. `vendors` restricts which grammars this
listener tries, in order; unset, every grammar natlog knows is tried, each
guarded by its match string so the cost is a substring test per vendor.

Binding port 514 needs `CAP_NET_BIND_SERVICE`; the shipped systemd unit
grants it.

## grammars_dir

A directory of `.yml` grammar files loaded after the shipped ones. A file
whose `vendor` matches a shipped grammar replaces it, so a format change
on a device is fixed with a file and a restart. See [vendors](vendors.md).

## outputs

A list of destinations. Every output takes `filters`; each type has its
own settings.

### clickhouse

```yaml
outputs:
  - type: clickhouse
    batch_rows: 100000
    flush_interval: 2s
    spool_dir: /var/lib/natlog/spool
    spool_max_mb: 10240
```

Events are encoded as they arrive and inserted when `batch_rows` is
reached or `flush_interval` passes, whichever first. A batch the store
cannot take (unreachable, overloaded, or a sender still busy with the last
one) goes to `spool_dir` and is replayed oldest first every five seconds
while inserts succeed. `spool_max_mb` bounds the directory; past it,
batches are dropped and counted in
`natlog_output_dropped_total{reason="spool_full"}`, with an error in the
log, because that is data an ISP may be obliged to keep and the operator
must know. A batch ClickHouse rejects outright (a 4xx, a schema mismatch)
is dropped, not spooled, since replaying it would fail the same way.

### webhook

```yaml
outputs:
  - type: webhook
    url: https://example.net/natlog
    headers:
      Authorization: Bearer ${WEBHOOK_TOKEN}
    timeout: 10s
    batch_rows: 500
    flush_interval: 1s
    fields: [time, subscriber, external, external_port, external_port_end, kind, action]
```

POSTs a JSON array of events. `fields` restricts each object to the named
keys. A failed delivery is retried four times with backoff, then dropped
and counted. A webhook is a notification path; it never holds up the
store.

### stdout

One JSON object per event on standard output. For a pipe, or for watching
what a grammar makes of a live device during integration.

### filters

```yaml
    filters:
      - field: kind
        in: [port_block, address]
      - field: subscriber
        cidr: 100.64.0.0/10
      - field: host
        equals: cgn-lab
        not: true
```

Every filter must pass. Fields: `host`, `vendor`, `kind`, `action`, `vrf`,
`protocol`, `subscriber`, `external`, `dest`, `username`, `nas`. Each
filter gives exactly one of `equals`, `in` or `cidr`; `not` inverts it.

## api

```yaml
api:
  listen: 127.0.0.1:8080
  tokens:
    - name: abuse-desk
      token: ${NATLOG_TOKEN_ABUSE}
    - name: legal
      token: ${NATLOG_TOKEN_LEGAL}
  lookback: 24h
  lookahead: 1h
  max_rows: 10000
```

Without a token no lookup is answered. Each token names a principal that
appears in the audit table and the log for every request it makes. Tokens
must be at least 16 characters; `openssl rand -hex 24` is a good source.
`lookback` and `lookahead` are the default window an external lookup
reads around the asked time (a request can give its own); `max_rows` caps
any answer, which then carries `"truncated": true`. See [lookups](lookups.md).

## ops

```yaml
ops:
  listen: 127.0.0.1:9100
```

`/healthz` (liveness), `/readyz` (readiness: ClickHouse answers),
`/metrics` (Prometheus) and `/version`. Separate from the API so the
scraper and the people asking questions can be firewalled apart.

## queue

The number of parsed events held in memory between parsing and the
outputs (default 200000). Inputs never block on it: when it is full the
event is dropped and `natlog_queue_dropped_total` counts it. At a hundred
bytes an event the default is about twenty megabytes.

## Metrics

| Metric | Meaning |
|---|---|
| `natlog_lines_received_total{input}` | Lines a listener received. |
| `natlog_lines_unmatched_total{input}` | Lines no grammar claimed. |
| `natlog_lines_dropped_total{input,reason}` | Lines dropped before parsing (too long, read error). |
| `natlog_parse_errors_total{vendor}` | A rule matched but the fields did not make a valid event. A grammar bug or a format change. |
| `natlog_events_total{vendor,kind,action}` | Events parsed. |
| `natlog_queue_dropped_total`, `natlog_queue_depth` | The queue to the outputs. |
| `natlog_output_rows_total{output}` | Events an output delivered. |
| `natlog_output_flushes_total{output,result}` | Batches by result: ok, error, spooled, replayed. |
| `natlog_output_dropped_total{output,reason}` | Events lost: buffer_full, rejected, spool_full, delivery_failed. |
| `natlog_spool_bytes{output}`, `natlog_spool_files{output}` | What waits on disk. Anything but zero for long means the store is behind. |
| `natlog_api_requests_total{endpoint,status}` | Lookups by result. |
| `natlog_syslog_connections` | Open TCP syslog connections. |

Alert on `natlog_output_dropped_total` rising at all, on
`natlog_spool_bytes` above zero for longer than a flush interval or two,
and on `natlog_lines_unmatched_total` rising on a listener that was
matching before, which is a device whose wording changed.
