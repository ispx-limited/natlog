# Contributing to natlog

Contributions are welcome. The most useful ones:

- A vendor grammar, with a sample log. Grammars live in
  `internal/grammar/vendors/` and every one ships with a sample in
  `internal/grammar/testdata/<vendor>.log` and a golden file beside it.
  Sample lines must use documentation addresses (RFC 5737 and RFC 6598
  ranges) and nothing from a real network.
- A report that a shipped grammar does not fit a device's logs, with the
  lines it did not match. `natlog test -vendor <name> file.log` prints
  them.
- Bug fixes with a reproducing test.

Open an issue before a large change so the design can be agreed first.

## Build and test

Go 1.24 or newer. `scripts/bootstrap.sh` checks the toolchain, starts a
local ClickHouse in Docker and runs the tests.

```
make test
make lint
```

`gofmt`, `go vet` and `golangci-lint` must be clean; CI enforces all three
and runs the tests with the race detector.

## Adding a vendor

1. Write `internal/grammar/vendors/<vendor>.yml`. The format is documented
   at https://docs.natlog.ispx.co/guides/vendors/.
2. Write `internal/grammar/testdata/<vendor>.log` with one line per rule,
   in the form the device sends after the syslog header.
3. Run `go test ./internal/grammar -update`, read the generated
   `<vendor>.golden.jsonl` line by line against the sample, and commit it.

## Commits and pull requests

- PR titles read `type(area): imperative summary`, for example
  `feat(grammar): add Nokia 7750 port block logging`. Types: feat, fix,
  perf, docs, refactor, test, build, ci, chore. The title becomes the
  squash commit and drives the changelog and version.
- Branch from `main`, one logical change per PR.
- New behaviour needs a test.
