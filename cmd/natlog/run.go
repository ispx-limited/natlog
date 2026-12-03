package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/ispx-limited/natlog/internal/api"
	"github.com/ispx-limited/natlog/internal/clickhouse"
	"github.com/ispx-limited/natlog/internal/config"
	"github.com/ispx-limited/natlog/internal/grammar"
	"github.com/ispx-limited/natlog/internal/metrics"
	"github.com/ispx-limited/natlog/internal/ops"
	"github.com/ispx-limited/natlog/internal/output"
	"github.com/ispx-limited/natlog/internal/pipeline"
)

func cmdRun(args []string) int {
	fs := flag.NewFlagSet("natlog run", flag.ContinueOnError)
	configPath := fs.String("config", "natlog.yml", "configuration file")
	logLevel := fs.String("log-level", "info", "debug, info, warn or error")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	setupLogging(*logLevel)

	cfg, err := config.Load(*configPath)
	if err != nil {
		slog.Error("configuration", "error", err)
		return 1
	}
	grammars, err := loadGrammars(cfg.GrammarsDir)
	if err != nil {
		slog.Error("grammars", "error", err)
		return 1
	}

	var (
		storeOnce sync.Once
		store     *clickhouse.Client
		storeErr  error
	)
	factory := func() (*clickhouse.Client, error) {
		storeOnce.Do(func() {
			store, storeErr = clickhouse.New(clickhouse.Config{
				URL: cfg.ClickHouse.URL, Database: cfg.ClickHouse.Database,
				Username: cfg.ClickHouse.Username, Password: cfg.ClickHouse.Password,
				InsecureSkipVerify: cfg.ClickHouse.InsecureSkipVerify, Timeout: cfg.ClickHouse.Timeout,
			})
		})
		return store, storeErr
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// The store is migrated before anything listens: a natlog that cannot
	// reach its store at start is misconfigured, and the operator should
	// know now rather than find a full spool later. Once running, a store
	// outage is survived by the spool.
	st, err := factory()
	if err != nil {
		slog.Error("clickhouse", "error", err)
		return 1
	}
	if err := migrateWithRetry(ctx, st, cfg); err != nil {
		slog.Error("clickhouse schema", "error", err)
		return 1
	}

	var outputs []output.Output
	counts := map[string]int{}
	for i := range cfg.Outputs {
		oc := &cfg.Outputs[i]
		name := oc.Type
		if counts[oc.Type] > 0 {
			name = fmt.Sprintf("%s_%d", oc.Type, counts[oc.Type]+1)
		}
		counts[oc.Type]++
		o, err := output.New(name, oc, factory, cfg.Queue)
		if err != nil {
			slog.Error("output", "name", name, "error", err)
			return 1
		}
		outputs = append(outputs, o)
	}

	p, err := pipeline.New(cfg, grammars, outputs)
	if err != nil {
		slog.Error("pipeline", "error", err)
		return 1
	}

	metrics.Default.NewGauge("natlog_build_info", "Build information, always 1.", "version").With(version).Store(1)

	apiSrv := &api.Server{
		Addr: cfg.API.Listen, Store: st, Tokens: cfg.API.Tokens,
		Lookback: cfg.API.Lookback, Lookahead: cfg.API.Lookahead, MaxRows: cfg.API.MaxRows,
	}
	opsSrv := &ops.Server{Addr: cfg.Ops.Listen, Version: version, Ready: st.Ping}

	if len(cfg.API.Tokens) == 0 {
		slog.Warn("no api tokens configured: every lookup will be refused until one is added")
	}
	for i, in := range cfg.Inputs {
		slog.Info("listening", "input", fmt.Sprintf("%s[%d]", in.Type, i), "addr", in.Listen, "udp", *in.UDP, "tcp", *in.TCP, "vendors", vendorsOf(in, grammars))
	}
	slog.Info("natlog started", "version", version, "api", cfg.API.Listen, "ops", cfg.Ops.Listen, "clickhouse", cfg.ClickHouse.URL, "retention_days", cfg.ClickHouse.RetentionDays)

	errc := make(chan error, 3)
	go func() { errc <- apiSrv.Run(ctx) }()
	go func() { errc <- opsSrv.Run(ctx) }()
	go func() { errc <- p.Run(ctx) }()

	var exit int
	select {
	case err := <-errc:
		if err != nil {
			slog.Error("stopping", "error", err)
			exit = 1
		}
	case <-ctx.Done():
	}
	stop()
	// Give the others a moment to flush.
	deadline := time.After(15 * time.Second)
	for i := 0; i < 2; i++ {
		select {
		case err := <-errc:
			if err != nil {
				slog.Error("stopping", "error", err)
				exit = 1
			}
		case <-deadline:
			slog.Warn("shutdown timed out")
			return exit
		}
	}
	slog.Info("natlog stopped")
	return exit
}

func migrateWithRetry(ctx context.Context, st *clickhouse.Client, cfg *config.Config) error {
	delay := time.Second
	for attempt := 1; ; attempt++ {
		err := st.Migrate(ctx, cfg.ClickHouse.RetentionDays, cfg.ClickHouse.AuditRetentionDays)
		if err == nil {
			return nil
		}
		if attempt >= 10 {
			return err
		}
		slog.Warn("clickhouse not ready, retrying", "attempt", attempt, "error", err)
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return ctx.Err()
		}
		if delay < 10*time.Second {
			delay *= 2
		}
	}
}

func loadGrammars(dir string) (grammar.Set, error) {
	set, err := grammar.Shipped()
	if err != nil {
		return nil, err
	}
	if dir != "" {
		if err := set.LoadDir(dir); err != nil {
			return nil, err
		}
	}
	return set, nil
}

func vendorsOf(in config.Input, set grammar.Set) []string {
	if len(in.Vendors) > 0 {
		return in.Vendors
	}
	return set.Names()
}

func setupLogging(level string) {
	var l slog.Level
	switch level {
	case "debug":
		l = slog.LevelDebug
	case "warn":
		l = slog.LevelWarn
	case "error":
		l = slog.LevelError
	default:
		l = slog.LevelInfo
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: l})))
}
