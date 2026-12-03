# Thin task index. Every target delegates to the native tool.
.DEFAULT_GOAL := help
.PHONY: help build test test-race bench lint run up down docs docs-serve dist clean

MODULE  := github.com/ispx-limited/natlog
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
DIST_PLATFORMS ?= linux/amd64 linux/arm64
# The local ClickHouse port; change it when another ClickHouse holds 8123.
export NATLOG_DEV_CH_PORT ?= 8123

help: ## List available targets
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z_-]+:.*## / {printf "%-12s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

build: ## Build the natlog binary into bin/
	@mkdir -p bin
	go build -trimpath -ldflags "$(LDFLAGS)" -o bin/natlog ./cmd/natlog

test: ## Run unit tests
	go test ./...

test-race: ## Run unit tests with the race detector, as CI does
	go test -race ./...

bench: ## Run the parse benchmarks
	go test ./internal/grammar -run '^$$' -bench . -benchmem

lint: ## Check formatting, vet and golangci-lint, the same checks CI runs
	test -z "$$(gofmt -l .)"
	go vet ./...
	golangci-lint run

run: build ## Run natlog against the local ClickHouse from "make up"
	CLICKHOUSE_PASSWORD=natlog-dev NATLOG_API_TOKEN=natlog-dev-token-0123456789 \
	  bin/natlog run -config deploy/natlog.dev.yml -log-level debug

up: ## Start a local ClickHouse for development
	docker compose -f deploy/docker-compose.dev.yml up -d --wait

down: ## Stop the local ClickHouse and delete its data
	docker compose -f deploy/docker-compose.dev.yml down -v

.venv/bin/mkdocs: requirements.txt
	python3 -m venv .venv
	.venv/bin/pip install -q -r requirements.txt

docs: .venv/bin/mkdocs ## Build the documentation site strictly
	.venv/bin/python -m unittest discover -s hooks
	.venv/bin/mkdocs build --strict

DOCS_ADDR ?= 127.0.0.1:8148

docs-serve: .venv/bin/mkdocs ## Serve the documentation locally
	.venv/bin/mkdocs serve -a $(DOCS_ADDR)

# dist builds the release archives exactly as the release workflow does.
# Archive names carry no version so the latest download URL is stable; the
# binary reports its version with "natlog version".
dist: ## Build release archives for every platform into dist/
	@rm -rf dist && mkdir -p dist
	@for p in $(DIST_PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; name="natlog_$${os}_$${arch}"; \
		echo "building $$name"; mkdir -p "dist/$$name" || exit 1; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags "$(LDFLAGS)" -o "dist/$$name/natlog" ./cmd/natlog || exit 1; \
		cp LICENSE NOTICE README.md natlog.example.yml deploy/natlog.service "dist/$$name/" || exit 1; \
		tar -C dist -czf "dist/$$name.tar.gz" "$$name" || exit 1; rm -rf "dist/$$name"; \
	done
	@cd dist && sha256sum *.tar.gz > checksums.txt && ls -l

clean: ## Remove build artifacts
	rm -rf bin dist site .venv
