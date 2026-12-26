// Command a2a is the composition root for the customer-returns A2A agent
// (docs/adr/0009-a2a-inbound-adapter.md): it wires env config to the
// outbound Postgres read repositories, the repositories to the SAME read use
// cases the REST adapter exposes (GetSellerScorecard, GetInboundPlan,
// GetInboundShipment; GetLabels stays MCP-only), and those to the inbound A2A
// adapter, then serves A2A over JSON-RPC 2.0 on HTTP, with the Agent Card at
// /.well-known/agent-card.json. It is a third, independent deployable beside
// cmd/api and cmd/mcp, composed exactly like cmd/mcp.
//
// The surface is READ-ONLY: no write use case and no write seam is wired
// here at all (no unit of work, no outbox, no inbox, no SSCC issuer), so
// this binary can never append to the outbox. It never starts the outbox
// relay and never dials Kafka (no KAFKA_BROKERS, no EVENT_PUBLISHER, no
// consumer groups): the relay and the three consumers run in cmd/api only.
// It makes no REST, MCP or A2A call to any sibling context.
//
// There is NO auth of any kind (fleet-wide revert 2026-09-11): no keys, no
// bearer checks, and the Agent Card declares no security schemes. Access control is the in-cluster ClusterIP boundary.
//
// Environment:
//
//	A2A_ADDR                 listen address (default :8093)
//	A2A_AGENT_URL            REQUIRED. Absolute http(s) URL advertised on the Agent Card, e.g.
//	                         http://customer-returns-a2a.warehouse-systems.svc.cluster.local:8093/
//	DATABASE_URL             REQUIRED. Postgres DSN (the service database cmd/api owns)
//	MIGRATIONS_DATABASE_URL  direct DSN for the boot migrations (default DATABASE_URL)
//	LOG_LEVEL                debug | info | warn | error (default info)
//	OTEL_SERVICE_NAME        service.name of spans and metrics (default customer-returns-a2a)
//	OTEL_EXPORTER_OTLP_ENDPOINT  Collector OTLP/gRPC endpoint (default telemetry.DefaultEndpoint); export never blocks
//	SERVICE_VERSION          service.version, logged at boot too (default dev)
//	ENVIRONMENT              deployment.environment.name, logged at boot too (default dev in the boot line, local in telemetry)
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	inbounda2a "github.com/IQVO/customer-returns/internal/adapters/inbound/a2a"
	"github.com/IQVO/customer-returns/internal/adapters/outbound/clock"
	"github.com/IQVO/customer-returns/internal/adapters/outbound/postgres"
	"github.com/IQVO/customer-returns/internal/adapters/outbound/telemetry"
	"github.com/IQVO/customer-returns/internal/application/errdesc"
	"github.com/IQVO/customer-returns/internal/application/usecases"
	"github.com/IQVO/customer-returns/internal/bootretry"
)

// shutdownTimeout bounds the HTTP server's graceful drain.
const shutdownTimeout = 10 * time.Second

// errNoDatabase is the boot error of a missing DATABASE_URL: this binary has
// no in-memory mode.
var errNoDatabase = errors.New("DATABASE_URL is required: this context runs on real Postgres")

// errBadAgentURL is the boot error of a missing or malformed A2A_AGENT_URL: the
// Agent Card advertises it, so a card with no dialable URL would be a lie.
var errBadAgentURL = errors.New("A2A_AGENT_URL is required: an absolute http(s) URL the Agent Card advertises (e.g. http://customer-returns-a2a.warehouse-systems.svc.cluster.local:8093/)")

func main() {
	if err := run(); err != nil {
		slog.Error("a2a server exited with error", "error", err)
		os.Exit(1)
	}
}

func run() error {
	logger := newLogger(getenv("LOG_LEVEL", "info"))
	slog.SetDefault(logger)

	// Refuse to boot on a bad configuration before anything is dialled.
	agentURL, err := validateBootConfig(os.Getenv)
	if err != nil {
		return err
	}

	// Telemetry comes up before the router is built (otelchimetric binds the
	// global MeterProvider at construction) and is flushed last.
	tel := loadTelemetryEnv(os.Getenv)
	flushTelemetry, err := startTelemetry(logger, tel)
	if err != nil {
		return err
	}
	defer flushTelemetry()

	databaseURL := os.Getenv("DATABASE_URL")
	deps, closeAdapters, err := buildDeps(context.Background(), logger, databaseURL, getenv("MIGRATIONS_DATABASE_URL", databaseURL))
	if err != nil {
		return err
	}
	defer closeAdapters()

	logger.Info("a2a server starting", "agent_url", agentURL,
		"version", getenv("SERVICE_VERSION", "dev"), "environment", getenv("ENVIRONMENT", "dev"))

	srv := &http.Server{
		Addr:              getenv("A2A_ADDR", ":8093"),
		Handler:           newAgent(deps, agentURL, tel.serviceVersion, logger, tel.serviceName),
		ReadHeaderTimeout: 5 * time.Second,
	}
	return serveA2A(logger, srv)
}

// validateBootConfig checks the mandatory environment and returns the agent
// URL the card advertises. A missing DATABASE_URL (there is no in-memory mode)
// and a missing or non-absolute-http(s) A2A_AGENT_URL both refuse to boot,
// naming the variable.
func validateBootConfig(env func(string) string) (string, error) {
	if env("DATABASE_URL") == "" {
		return "", errNoDatabase
	}
	raw := strings.TrimSpace(env("A2A_AGENT_URL"))
	u, err := url.Parse(raw)
	if err != nil || raw == "" || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errBadAgentURL
	}
	return raw, nil
}

// buildDeps migrates the database, connects a pgx pool and wires the read
// use cases over the Postgres repositories — the same ones the REST adapter
// serves its GETs from. The returned close func releases the pool. An empty
// databaseURL is a boot error: there is no fallback runtime.
//
// Like cmd/api this binary runs the idempotent embedded migrations on start,
// so it can boot against a fresh database before cmd/api has; golang-
// migrate's advisory lock makes concurrent starts safe.
// migrationsDatabaseURL is used ONLY for that step (a DIRECT Postgres DSN
// where DATABASE_URL points at a pooled connection, which cannot honour the
// session-scoped advisory lock); the runtime pool always uses databaseURL.
func buildDeps(ctx context.Context, logger *slog.Logger, databaseURL, migrationsDatabaseURL string) (inbounda2a.Deps, func(), error) {
	noop := func() {}
	if databaseURL == "" {
		return inbounda2a.Deps{}, noop, errNoDatabase
	}
	// The first outbound dial of an injected pod can be reset (native
	// sidecars), so migrations and the first ping retry with backoff; on
	// exhaustion the process refuses to boot.
	if err := bootretry.Retry(ctx, logger, "run migrations", func() error {
		return postgres.RunMigrations(migrationsDatabaseURL)
	}); err != nil {
		return inbounda2a.Deps{}, noop, err
	}
	pool, err := postgres.NewPool(ctx, databaseURL)
	if err != nil {
		return inbounda2a.Deps{}, noop, err
	}
	if err := bootretry.Retry(ctx, logger, "ping postgres", func() error { return pool.Ping(ctx) }); err != nil {
		pool.Close()
		return inbounda2a.Deps{}, noop, err
	}
	logger.Info("postgres repositories configured")
	// READ-ONLY wiring: only the repositories the read use cases touch.
	// No unit of work, no outbox, no inbox and no SSCC issuer is constructed
	// here, so this binary has no seam to write through at all.
	svc := usecases.New(usecases.Deps{
		Authorizations: postgres.NewAuthorizationRepo(pool),
		Groups:         postgres.NewGroupViewRepo(pool),
		Clock:          clock.System{},
	}, usecases.Config{Logger: logger})
	return inbounda2a.Deps{Reads: svc}, pool.Close, nil
}

// serveA2A runs srv until it fails or SIGINT/SIGTERM arrives, then drains it
// gracefully.
func serveA2A(logger *slog.Logger, srv *http.Server) error {
	serverErr := make(chan error, 1)
	go func() {
		logger.Info("a2a server listening (JSON-RPC over HTTP)", "addr", srv.Addr)
		serverErr <- srv.ListenAndServe()
	}()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	select {
	case err := <-serverErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}

// newLogger builds the process-wide JSON logger. LOG_LEVEL maps
// debug|info|warn|warning|error (case-insensitive; "warning" is accepted
// like "warn" fleet-wide), defaulting to Info.
func newLogger(level string) *slog.Logger {
	var lvl slog.Level
	switch strings.ToLower(level) {
	case "debug":
		lvl = slog.LevelDebug
	case "warn", "warning":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		lvl = slog.LevelInfo
	}
	return slog.New(telemetry.WithTraceContext(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: lvl, ReplaceAttr: errdesc.ReplaceAttr})))
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
