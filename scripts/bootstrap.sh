#!/usr/bin/env bash
# One-command, idempotent development environment setup: checks the
# toolchain, downloads modules, starts a local ClickHouse and runs the
# fastest proof that everything works. Safe to run after every pull.
set -euo pipefail

cd "$(dirname "$0")/.."

log() { printf '==> %s\n' "$*"; }
die() { printf 'bootstrap: %s\n' "$*" >&2; exit 1; }

command -v go >/dev/null || die "go 1.24 or newer is required (https://go.dev/dl/)"
command -v docker >/dev/null || die "docker is required for the local ClickHouse"

log "checking toolchain"
go version
want="$(sed -n 's/^go \([0-9.]*\).*/\1/p' go.mod)"
have="$(go env GOVERSION | sed 's/^go//')"
case "$have" in
  "$want"*|1.2[5-9]*|1.[3-9]*) ;;
  *) die "go $want or newer is required, found $have" ;;
esac
if command -v golangci-lint >/dev/null; then
  golangci-lint version
else
  log "golangci-lint not found; make lint will fail until it is installed (https://golangci-lint.run/docs/welcome/install/)"
fi

log "downloading modules"
go mod download

log "starting local ClickHouse on port ${NATLOG_DEV_CH_PORT:-8123}"
export NATLOG_DEV_CH_PORT="${NATLOG_DEV_CH_PORT:-8123}"
docker compose -f deploy/docker-compose.dev.yml up -d --wait

log "verifying"
test -z "$(gofmt -l .)" || die "gofmt would change files: $(gofmt -l .)"
go vet ./...
go test ./...
go build -o bin/natlog ./cmd/natlog
bin/natlog vendors >/dev/null

log "bootstrap complete: make run starts natlog, make help lists the rest"
