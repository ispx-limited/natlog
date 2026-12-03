# Quickstart

From nothing to a stored event and a lookup in about five minutes, with
Docker. Everything here is tested; if a step fails, it is a defect worth an
issue.

## Prerequisites

- Docker with the compose plugin.
- `nc` (netcat) to send a sample line, or a CGNAT device you can point at
  the host.

## Start natlog and ClickHouse

```sh
git clone https://github.com/ispx-limited/natlog
cd natlog/deploy
cp .env.example .env
```

Edit `.env` and set both secrets. `openssl rand -hex 24` makes a good one
for each. Then:

```sh
docker compose up -d
docker compose logs natlog
```

The log ends with a `natlog started` line naming the listeners. natlog
creates the `natlog` database and its two tables on first start.

## Send a line

A port block allocation as NFWare logs it, with a syslog header:

```sh
echo '<14>Mar  9 08:02:46 cgn1 A VRF 0 INT 100.64.10.22 EXT 203.0.113.18:1024-2047' | nc -u -w1 127.0.0.1 1514
```

Within two seconds (the default `flush_interval`) the event is in
ClickHouse:

```sh
docker compose exec clickhouse clickhouse-client --user natlog --password "$CLICKHOUSE_PASSWORD" \
  --query "SELECT time, kind, action, subscriber, external, external_port, external_port_end FROM natlog.nat_events"
```

## Look it up

The API is on `127.0.0.1:8080` and needs the token from `.env`. Ask who
held port 1500 on 203.0.113.18 at the time the line carried (the current
year, 9 March, 08:02:50 UTC):

```sh
export NATLOG_TOKEN=<NATLOG_API_TOKEN from .env>
curl -s -H "Authorization: Bearer $NATLOG_TOKEN" \
  "http://127.0.0.1:8080/v1/lookups/external?ip=203.0.113.18&port=1500&at=$(date -u +%Y)-03-09T08:02:50Z"
```

The answer lists `holders`, here the subscriber 100.64.10.22 with the port
block 1024 to 2047 and the time it was allocated, and `events`, the rows
the answer was built from. The same question from a shell:

```sh
docker compose exec natlog natlog lookup external -ip 203.0.113.18 -port 1500 -at $(date -u +%Y)-03-09T08:02:50Z
```

## Point a real device at it

Configure the CGNAT device to send its NAT logs by syslog to the host on
UDP or TCP port 1514. Every vendor natlog knows is tried on every line by
default; set `vendors` on the input in `deploy/natlog.yml` to the one you
run and restart to try only that. Lines no grammar claims are counted in
`natlog_lines_unmatched_total` on `:9100/metrics`, and the first twenty
are written to the log so you can see what arrived.

See [configuration](configuration.md) for every setting, [vendors](vendors.md)
for the grammar format, [lookups](lookups.md) for the API and
[deployment](deployment.md) for running beyond one box.
