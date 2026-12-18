// Command switchyard runs the LLM gateway.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/pprof"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/SadisticGG/switchyard/internal/cache"
	"github.com/SadisticGG/switchyard/internal/config"
	"github.com/SadisticGG/switchyard/internal/embed"
	"github.com/SadisticGG/switchyard/internal/keys"
	"github.com/SadisticGG/switchyard/internal/limits"
	"github.com/SadisticGG/switchyard/internal/provider"
	"github.com/SadisticGG/switchyard/internal/redisbatch"
	"github.com/SadisticGG/switchyard/internal/router"
	"github.com/SadisticGG/switchyard/internal/server"
	"github.com/SadisticGG/switchyard/internal/storage/postgres"
	"github.com/SadisticGG/switchyard/internal/telemetry"
	"github.com/SadisticGG/switchyard/internal/usage"
)

// version is set at build time: -ldflags "-X main.version=v0.3.0".
var version = "dev"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "switchyard:", err)
		os.Exit(1)
	}
}

func run() error {
	configPath := flag.String("config", "configs/demo.yaml", "path to the YAML config file")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println("switchyard", version)
		return nil
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}

	var level slog.Level
	if err := level.UnmarshalText([]byte(cfg.Server.LogLevel)); err != nil {
		return fmt.Errorf("invalid log_level %q", cfg.Server.LogLevel)
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level}))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	shutdownTracing, err := telemetry.SetupTracing(ctx, cfg.Telemetry.Tracing, version)
	if err != nil {
		return err
	}
	if cfg.Telemetry.Tracing.Enabled {
		logger.Info("tracing: otlp", "endpoint", cfg.Telemetry.Tracing.Endpoint, "sample_ratio", *cfg.Telemetry.Tracing.SampleRatio)
	}
	metrics := telemetry.NewMetrics(version)

	rt, err := buildRouter(cfg, logger)
	if err != nil {
		return err
	}
	rt.WithObserver(metrics)
	status := rt.Status()
	for _, p := range status.Providers {
		metrics.InitProvider(p.Name)
		for _, b := range p.Breakers {
			metrics.InitBreaker(p.Name, b.Model)
		}
	}
	probeCtx, stopProbes := context.WithCancel(ctx)
	waitProbes := rt.StartHealthChecks(probeCtx, cfg.Providers)
	defer func() { stopProbes(); waitProbes() }()
	for _, m := range status.Models {
		logger.Info("route", "model", m.Name, "strategy", m.Strategy, "targets", len(m.Targets))
	}

	st, err := openStorage(ctx, cfg, logger)
	if err != nil {
		return err
	}
	defer st.close()

	respCache, err := buildCache(ctx, cfg, st, metrics, logger)
	if err != nil {
		return err
	}

	if st.batch != nil {
		metrics.RegisterCounterFunc("redis_pipelines_total", "Redis pipelines sent for limits, budgets and the exact cache.",
			func() float64 { b, _ := st.batch.Stats(); return float64(b) })
		metrics.RegisterCounterFunc("redis_pipelined_commands_total", "Redis commands sent in those pipelines.",
			func() float64 { _, c := st.batch.Stats(); return float64(c) })
	}

	recorder := usage.NewRecorder(st.usage, logger, usage.RecorderOptions{})
	metrics.RegisterCounterFunc("usage_events_dropped_total",
		"Usage events dropped because the write buffer was full.",
		func() float64 { return float64(recorder.Dropped()) })

	opts := server.Options{
		Router:      rt,
		Logger:      logger,
		Limiter:     st.limiter,
		Budget:      st.budget,
		Usage:       st.usage,
		Recorder:    recorder,
		Cache:       respCache,
		CacheShared: cfg.Cache.Shared,
		Pricing:     usage.NewPricing(cfg.Pricing),
		Metrics:     metrics,
		ReadyChecks: st.readyChecks,
	}
	if cfg.Telemetry.MetricsAddr == cfg.Server.Addr {
		opts.MetricsPath = cfg.Telemetry.MetricsPath
	}
	if cfg.Auth.Enabled {
		opts.Keys = keys.NewCache(st.keys, cfg.Auth.KeyCacheTTL)
		opts.KeyStore = st.keys
		opts.AdminToken = cfg.Auth.AdminToken
		warnUnpriced(cfg, logger)
		if opts.AdminToken == "" {
			logger.Warn("admin API disabled: admin token is empty", "env", cfg.Auth.AdminTokenEnv)
		}
	} else {
		logger.Warn("authentication disabled: anyone who can reach the gateway can use it")
	}

	srv := &http.Server{
		Addr:              cfg.Server.Addr,
		Handler:           server.New(opts),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	if cfg.Server.DebugAddr != "" {
		go serveDebug(cfg.Server.DebugAddr, logger)
	}

	errCh := make(chan error, 2)
	if cfg.Telemetry.MetricsAddr != cfg.Server.Addr {
		mux := http.NewServeMux()
		mux.Handle("GET "+cfg.Telemetry.MetricsPath, metrics.Handler())
		msrv := &http.Server{Addr: cfg.Telemetry.MetricsAddr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
		defer func() { _ = msrv.Close() }() // last, so the shutdown can still be scraped
		go func() {
			if err := msrv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
				errCh <- fmt.Errorf("metrics listener: %w", err)
			}
		}()
		logger.Info("metrics listening", "addr", cfg.Telemetry.MetricsAddr, "path", cfg.Telemetry.MetricsPath)
	}
	go func() {
		logger.Info("switchyard listening", "version", version, "addr", cfg.Server.Addr, "models", rt.Models(), "auth", cfg.Auth.Enabled)
		errCh <- srv.ListenAndServe()
	}()

	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
	}

	// Order matters: stop accepting requests, finish in-flight ones,
	// then flush their usage events, then close storage (deferred).
	logger.Info("shutting down", "timeout", cfg.Server.ShutdownTimeout.String())
	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.Server.ShutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("http shutdown", "error", err)
	}
	if err := respCache.Close(shutdownCtx); err != nil {
		logger.Error("finish cache writes", "error", err)
	}
	if err := recorder.Close(shutdownCtx); err != nil {
		logger.Error("flush usage events", "error", err)
	}
	if err := shutdownTracing(shutdownCtx); err != nil {
		logger.Error("flush traces", "error", err)
	}
	if n := recorder.Dropped(); n > 0 {
		logger.Warn("usage events dropped", "count", n)
	}
	return nil
}

func buildRouter(cfg *config.Config, logger *slog.Logger) (*router.Router, error) {
	providers := make(map[string]provider.Provider, len(cfg.Providers))
	for _, pc := range cfg.Providers {
		if pc.APIKeyEnv != "" && pc.APIKey == "" {
			logger.Warn("provider API key is empty", "provider", pc.Name, "env", pc.APIKeyEnv)
		}
		p, err := provider.New(pc)
		if err != nil {
			return nil, err
		}
		providers[pc.Name] = p
	}
	priced := make([]string, len(cfg.Pricing))
	for i, p := range cfg.Pricing {
		priced[i] = p.Provider + "/" + p.Model
	}
	return router.New(cfg.Models, providers, logger,
		router.WithProviderConfig(cfg.Providers), router.WithDirectModels(priced))
}

// warnUnpriced points out models whose requests cost nothing as far as the
// gateway knows, so that budgets do not limit them.
func warnUnpriced(cfg *config.Config, logger *slog.Logger) {
	prices := usage.NewPricing(cfg.Pricing)
	mocks := map[string]bool{}
	for _, p := range cfg.Providers {
		mocks[p.Name] = p.Type == config.TypeMock
	}
	seen := map[string]bool{}
	for _, m := range cfg.Models {
		for _, t := range m.Targets {
			id := t.Provider + "/" + t.Model
			if _, ok := prices[id]; !ok && !mocks[t.Provider] && !seen[id] {
				seen[id] = true
				logger.Warn("no price configured: budgets do not limit this model", "model", id)
			}
		}
	}
}

// storage bundles the backends picked by config: PostgreSQL and Redis when
// configured, in-memory implementations otherwise.
type storage struct {
	keys    keys.Store
	usage   usage.Store
	limiter limits.RateLimiter
	budget  limits.Budget
	closers []func()
	// readyChecks ping the external dependencies for /readyz.
	readyChecks map[string]func(context.Context) error
	db          *postgres.DB  // nil without PostgreSQL
	redis       *redis.Client // nil without Redis
	batch       *redisbatch.Batcher
}

func (s *storage) close() {
	for i := len(s.closers) - 1; i >= 0; i-- {
		s.closers[i]()
	}
}

func openStorage(ctx context.Context, cfg *config.Config, logger *slog.Logger) (*storage, error) {
	st := &storage{readyChecks: map[string]func(context.Context) error{}}

	if cfg.Storage.PostgresDSN != "" {
		connectCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		db, err := postgres.Open(connectCtx, cfg.Storage.PostgresDSN)
		if err != nil {
			return nil, err
		}
		st.keys, st.usage, st.db = db, db, db
		st.closers = append(st.closers, db.Close)
		st.readyChecks["postgres"] = db.Ping
		logger.Info("storage: postgres")
	} else {
		st.keys, st.usage = keys.NewMemoryStore(), usage.NewMemoryStore()
		logger.Warn("storage: in-memory, keys and usage are lost on restart")
	}

	spendSource := func(ctx context.Context, keyID string, since time.Time) (int64, error) {
		sum, err := st.usage.Summary(ctx, keyID, since)
		return sum.CostMicros, err
	}

	if cfg.Storage.RedisAddr != "" {
		client := redis.NewClient(&redis.Options{Addr: cfg.Storage.RedisAddr, Password: cfg.Storage.RedisPassword})
		pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := client.Ping(pingCtx).Err(); err != nil {
			st.close()
			return nil, fmt.Errorf("redis: %w", err)
		}
		// Limits, budgets and the exact cache share pipelines: one round
		// trip carries the commands of every request in flight.
		batch := redisbatch.New(client, redisbatch.Options{})
		st.limiter = limits.NewRedisRateLimiter(batch)
		st.budget = limits.NewRedisBudget(batch, spendSource)
		st.closers = append(st.closers, func() { _ = client.Close() }, batch.Close) // batch closes first
		st.batch = batch
		st.redis = client
		st.readyChecks["redis"] = func(ctx context.Context) error { return client.Ping(ctx).Err() }
		logger.Info("limits: redis", "addr", cfg.Storage.RedisAddr)
	} else {
		st.limiter = limits.NewMemoryRateLimiter()
		st.budget = limits.NewMemoryBudget(spendSource)
		logger.Info("limits: in-memory (per instance)")
	}
	return st, nil
}

// buildCache wires the response cache: Redis (or memory) for exact matches,
// pgvector (or memory) for semantic ones. It returns nil when caching is off.
func buildCache(ctx context.Context, cfg *config.Config, st *storage, metrics *telemetry.Metrics, logger *slog.Logger) (*cache.Cache, error) {
	cc := cfg.Cache
	o := cache.Options{
		ExactTTL: cc.Exact.TTL, SemanticTTL: cc.Semantic.TTL, Threshold: cc.Semantic.Threshold,
		Observer: metrics, Logger: logger,
	}
	if cc.Exact.Enabled {
		if st.redis != nil {
			o.Exact = cache.NewRedisExact(st.batch)
		} else {
			o.Exact = cache.NewMemoryExact(cc.Exact.MaxEntries)
		}
		logger.Info("cache: exact", "backend", backend(st.redis != nil, "redis"), "ttl", cc.Exact.TTL.String())
	}
	if cc.Semantic.Enabled {
		var p config.Provider
		for _, pc := range cfg.Providers {
			if pc.Name == cc.Semantic.Embedding.Provider {
				p = pc
			}
		}
		emb, err := embed.New(p, cc.Semantic.Embedding)
		if err != nil {
			return nil, err
		}
		o.Embedder = emb
		if st.db != nil {
			sc, err := st.db.SemanticCache(ctx, cc.Semantic.Embedding.Dimensions)
			if err != nil {
				return nil, err
			}
			o.Semantic = sc
			go purgeLoop(ctx, sc, logger)
		} else {
			o.Semantic = cache.NewMemorySemantic(1000)
		}
		logger.Info("cache: semantic", "backend", backend(st.db != nil, "pgvector"),
			"embedding", strings.TrimSuffix(p.Name+"/"+cc.Semantic.Embedding.Model, "/"), "dimensions", cc.Semantic.Embedding.Dimensions,
			"threshold", cc.Semantic.Threshold, "ttl", cc.Semantic.TTL.String(), "shared", cc.Shared)
	}
	return cache.New(o), nil
}

func backend(external bool, name string) string {
	if external {
		return name
	}
	return "memory"
}

// purgeLoop deletes expired semantic cache rows until ctx ends.
func purgeLoop(ctx context.Context, sc *postgres.SemanticCache, logger *slog.Logger) {
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if n, err := sc.Purge(ctx); err != nil {
				logger.Warn("semantic cache purge", "error", err)
			} else if n > 0 {
				logger.Info("semantic cache purged", "rows", n)
			}
		}
	}
}

// serveDebug exposes the Go profiler on its own listener, away from the
// public mux, for diagnosing CPU and memory use in a running gateway.
func serveDebug(addr string, logger *slog.Logger) {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	logger.Warn("profiler listening", "addr", addr)
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	if err := srv.ListenAndServe(); err != nil {
		logger.Error("profiler", "error", err)
	}
}
