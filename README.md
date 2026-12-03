<p align="center">
  <img src="docs/assets/images/natlog-lockup.svg" alt="natlog" width="360">
</p>

# natlog

Carrier-grade NAT translation logs for ISPs. natlog listens for the logs a
CGNAT device already sends, turns any vendor's format into one event model,
stores the events in ClickHouse and answers the question the logs exist
for: which subscriber held this public address and port at this time.

One static binary with one listener, one store and one API. No message
queue, no third-party collector, no per-vendor code.

![CGNAT devices send syslog to natlog, which inserts into ClickHouse and answers audited lookups for abuse desks and legal teams](docs/assets/images/where-natlog-sits.png)

## What it does

- Receives syslog over UDP and TCP (RFC 3164 and RFC 5424, newline and
  octet-counted framing) at hundreds of thousands of lines a second per
  core.
- Understands vendors from YAML grammars shipped in the binary: NFWare,
  A10 Thunder (ASCII and CEF), Juniper SRX and MX-SPC3, Juniper MX MS-MPC
  and MS-MIC, F5 BIG-IP, 6WIND and MikroTik. A grammar is a file; a new
  vendor or a firmware that changed its wording needs no release.
- Normalises everything to four event kinds, session, port, port block and
  address mapping, each created, deleted or updated, with the subscriber
  address as IPv6 so DS-Lite and MAP deployments fit.
- Stores events in ClickHouse ordered for the lookup, with codecs chosen
  by measurement and a retention that is a setting. About 12 bytes a
  session event compressed, before the subscriber projection.
- Survives the store being down: batches that cannot be inserted go to a
  disk spool and are replayed when ClickHouse is back, so a burst from a
  rebooting BNG is not lost to a maintenance window.
- Answers lookups over HTTP with a bearer token: who held an address and
  port at a time, with the create that opened each mapping and the delete
  that closed it, and what a subscriber held over a window. Every lookup
  is written to an audit table with the principal that asked.
- Exposes Prometheus metrics, liveness and readiness endpoints, and logs
  structured JSON.

## Quickstart

With Docker:

```sh
git clone https://github.com/ispx-limited/natlog
cd natlog/deploy
cp .env.example .env            # set CLICKHOUSE_PASSWORD and NATLOG_API_TOKEN
docker compose up -d
```

Point a CGNAT device's syslog at port 1514 of the host, or send a sample
line:

```sh
echo '<14>Mar  9 08:02:46 cgn1 A VRF 0 INT 100.64.10.22 EXT 203.0.113.18:1024-2047' | nc -u -w1 127.0.0.1 1514
```

Then ask who held port 1500 on that address:

```sh
export NATLOG_TOKEN=<the token from .env>
natlog lookup external -ip 203.0.113.18 -port 1500 -at "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
```

Or build from source with Go 1.24 or newer: `go build ./cmd/natlog`, start
a ClickHouse, and `natlog run -config natlog.yml`. `natlog.example.yml`
lists every setting with its default. The
[documentation](https://docs.natlog.ispx.co/) covers configuration,
grammars, the API and deployment from one box upward.

## Trying a grammar on your logs

```sh
natlog vendors
natlog test -vendor juniper_srx /var/log/cgnat.log
```

`test` prints the events a grammar produces and every line it did not
match, and exits non-zero when any line was missed, so a sample log in CI
proves a grammar. Grammars live in `internal/grammar/vendors/`; copy one
to a directory, change it, and point `grammars_dir` at the directory.

## What it deliberately does not do

- Hold a copy of the logs anywhere but ClickHouse. The spool is a buffer
  for an outage, not an archive.
- Read NetFlow or IPFIX yet, or RADIUS accounting. Syslog is the first
  input; both are planned and the event model already has the subscriber
  identity fields RADIUS will fill.
- Serve lookups without a token, or without writing the audit row. The
  answers are personal data and the defaults treat them that way.
- Deduplicate a device that logs the same event twice. Both rows are
  stored; the lookup's replay handles the repeat.

## Current limitations

- The grammars were written from each vendor's published log format and
  tested on lines in that format. Reports of lines from real devices that
  do not match, working or not, are welcome as issues.
- IPv4 only on the translated and destination side. NAT64 logs would need
  a schema change.
- Linux is the tested platform.

## License

Apache-2.0. Copyright ISPX LIMITED. See `LICENSE` and `NOTICE`.
