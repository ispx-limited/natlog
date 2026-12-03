# natlog

CGNAT translation logs for ISPs: collect from any vendor, store in
ClickHouse, answer who held a public address and port at a time. One Go
binary, one external dependency (`gopkg.in/yaml.v3`). The user is the ISP;
the ISP's customers are subscribers.

## Layout

- `cmd/natlog`: the command. `run` is the service; `test` replays a log
  through a grammar; `vendors`, `schema`, `lookup` are operator tools.
- `internal/event`: the normalised event every input produces and every
  output consumes. Four kinds (session, port, port_block, address), three
  actions (create, delete, update).
- `internal/grammar`: vendor log formats as YAML (`vendors/*.yml`,
  embedded), compiled to rules. Each shipped grammar has a sample log and
  a golden file in `testdata/`; the test fails if they disagree.
- `internal/syslog`: UDP and TCP listeners, RFC 3164 and 5424 headers,
  newline and octet-counted framing.
- `internal/pipeline`: listener to grammars to one queue to a fan-out over
  outputs. Parsing happens on the receiving goroutine.
- `internal/output`: stdout, webhook, clickhouse. Filters run before the
  output's buffer. The clickhouse output encodes RowBinary, hands batches
  to a sender goroutine and spools to disk when the sender is behind.
- `internal/clickhouse`: HTTP client, RowBinary encoder, schema.
- `internal/spool`: on-disk batches, oldest first.
- `internal/api`: bearer-token lookup API with audit rows.
- `internal/ops`: `/healthz`, `/readyz`, `/metrics`, `/version`.
- `deploy/`: compose, ClickHouse settings, Dockerfile, systemd unit.
- `docs/`: the mkdocs site.

## Commands

- `scripts/bootstrap.sh` sets up a clone; `make help` lists targets.
- `make test`, `make lint`, `make up` then `make run` for a live run.
- `go test ./internal/grammar -update` regenerates golden files after a
  deliberate grammar change; read the diff.

## Rules

- Vendors are declared in YAML, never in Go. If a format needs a new
  extraction (not regex, kv or cef), add it to the grammar engine with a
  test, then declare the vendor.
- Nothing on the wire path takes a new dependency.
- Sample logs use documentation addresses only.
- Copy style: plain words, no dashes as punctuation, no emoji.
