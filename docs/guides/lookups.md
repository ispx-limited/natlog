# Lookups

The API is on the `api.listen` address, `127.0.0.1:8080` by default. Every
request carries `Authorization: Bearer <token>` with a token from
`api.tokens`; without one the answer is 401 and the attempt is recorded.
Ten failed authentications from one address in a minute block that address
for the rest of the minute. Every request, answered or refused, is written
to the `lookup_audit` table and to the log with the principal the token
names, the source address, the query and the number of rows returned.

Times are RFC 3339 (`2026-03-09T08:02:50Z`, any zone) or Unix seconds.

## Who held an address and port at a time

```
GET /v1/lookups/external?ip=203.0.113.18&port=1500&at=2026-03-09T08:02:50Z
```

| Parameter | Meaning |
|---|---|
| `ip` | The public (translated) IPv4 address. Required. |
| `port` | The public port. Optional; without it every mapping on the address in the window is returned, which is how an address mapping (1:1 NAT) is looked up. |
| `at` | The moment of interest. Required. |
| `lookback` | How far before `at` to read for the create that opened the mapping. Default from `api.lookback` (24h). A port block can be held for days; raise it when a holder is missing. |
| `lookahead` | How far after `at` to read for the delete that closed it. Default from `api.lookahead` (1h). |

The answer:

```json
{
  "query": {"ip": "203.0.113.18", "port": "1500", "at": "2026-03-09T08:02:50Z", "lookback": "24h0m0s", "lookahead": "1h0m0s"},
  "holders": [
    {
      "subscriber": "100.64.10.22",
      "kind": "port_block",
      "host": "cgn1",
      "vrf": "0",
      "protocol": 0,
      "external_port": 1024,
      "external_port_end": 2047,
      "since": "2026-03-09T08:02:46Z",
      "until": "2026-03-09T08:31:02Z"
    }
  ],
  "events": [ ... ],
  "truncated": false
}
```

![The nat_events table with the rows one lookup reads shaded, the query beside it, and a timeline replaying those rows to show which mapping is open at the asked time](../assets/images/storage-and-lookup.png)

`holders` is computed by replaying `events` in time order: a create or
update opens a mapping, a delete closes it, and whatever is open at `at`
is a holder. `since` is the create; `until` is the delete when one was seen
within the lookahead, absent otherwise. A port block, a port mapping and a
session on the same port can all be holders at once when the device logs
all three; they agree on the subscriber. `events` are the rows the answer
was built from, so a reader can check the reasoning. `truncated` true
means `api.max_rows` was hit and holders may be incomplete; narrow the
window.

Two holders with different subscribers for the same exact mapping at the
same time means the device logged a create without the matching delete,
or two devices share an address pool. The audit trail is in the events.

## What a subscriber held

```
GET /v1/lookups/subscriber?ip=100.64.10.22&from=2026-03-09T00:00:00Z&to=2026-03-10T00:00:00Z
```

Every event for the subscriber address between `from` and `to`, in time
order, up to `api.max_rows`. The subscriber may be IPv4 or IPv6 (a DS-Lite
B4). This reads the table's subscriber projection, so it costs the same as
the external lookup.

## From a shell

```sh
export NATLOG_URL=http://127.0.0.1:8080 NATLOG_TOKEN=...
natlog lookup external -ip 203.0.113.18 -port 1500 -at 2026-03-09T08:02:50Z
natlog lookup subscriber -ip 100.64.10.22 -from 2026-03-09T00:00:00Z -to 2026-03-10T00:00:00Z
```

## Errors

Errors are JSON, `{"error": "..."}`, with 400 for a bad parameter (the
message names it), 401 for a missing or wrong token, 429 when throttled
and 500 when the store did not answer. A 500 is logged with the cause; the
answer does not carry it.

## Directly in ClickHouse

The table is yours. For a request natlog's API does not shape, for
example every port on a range of addresses over a day for a bulk export,
query `natlog.nat_events` with the ClickHouse client. Filter on
`external`, then `external_port`, then `time` to use the primary key, or
on `subscriber` and `time` for the projection. A query run this way is
not in `lookup_audit`; ClickHouse's own `system.query_log` is the record.
