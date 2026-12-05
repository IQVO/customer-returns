// Package reportshttp is the read-only REST inbound adapter of the analytics
// read side (ADR 0012): GET /reports/returns-performance and
// /reports/freshness over a returnsperformance.Reader, plus /healthz and /readyz. It is
// served by cmd/reports, never by cmd/api. Every error is an RFC 9457
// problem; there is no auth (fleet decision 2026-09-11) and no write route.
package reportshttp

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/riandyrn/otelchi"
	otelchimetric "github.com/riandyrn/otelchi/metric"

	"github.com/IQVO/customer-returns/internal/adapters/inbound/requestlog"
	"github.com/IQVO/customer-returns/internal/domain/returnsperformance"
)

// DefaultServiceName names the server spans and the HTTP metrics when the
// composition root passes no service name.
const DefaultServiceName = "customer-returns-reports"

// readyTimeout bounds the /readyz database ping.
const readyTimeout = 2 * time.Second

// Pinger is the readiness check of the analytical database.
type Pinger interface {
	Ping(ctx context.Context) error
}

// Server holds the reader the report handlers call.
type Server struct {
	Reader returnsperformance.Reader
	// Ping checks the analytical database for /readyz; nil means always ready.
	Ping Pinger
	// Now is the clock of the default range and the freshness lag
	// (time.Now when nil).
	Now func() time.Time

	draining atomic.Bool
}

// SetNotReady flips /readyz to 503 for good: the first step of the shutdown.
func (s *Server) SetNotReady() { s.draining.Store(true) }

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// NewRouter builds the router. Middleware order is the fleet observability
// standard (RequestID, otelchi, the request-duration histogram, the request
// logger, Recoverer); telemetry.Setup must have run first, because
// otelchimetric binds the global MeterProvider at construction.
func NewRouter(s *Server, logger *slog.Logger, serviceName string) http.Handler {
	if serviceName == "" {
		serviceName = DefaultServiceName
	}
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	// Probe endpoints (/healthz) fire every few seconds per pod; excluding them
	// from otelchi spans and the otelchimetric RED histogram keeps dashboards and
	// traces free of health-check noise.
	r.Use(otelchi.Middleware(serviceName, otelchi.WithChiRoutes(r),
		otelchi.WithFilter(func(r *http.Request) bool { return r.URL.Path != "/healthz" })))
	requestDuration := otelchimetric.NewServerRequestDuration(otelchimetric.NewBaseConfig(serviceName))
	r.Use(func(next http.Handler) http.Handler {
		instrumented := requestDuration(next)
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Path == "/healthz" {
				next.ServeHTTP(w, req)
				return
			}
			instrumented.ServeHTTP(w, req)
		})
	})
	r.Use(requestlog.RequestLogger(logger))
	r.Use(middleware.Recoverer)
	r.NotFound(func(w http.ResponseWriter, r *http.Request) {
		writeProblem(w, r, notFound, "no resource matches the requested path")
	})
	r.MethodNotAllowed(methodNotAllowedFor(r))
	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, statusBody{Status: "ok"}) })
	r.Get("/readyz", s.handleReadyz)
	r.Get("/reports/returns-performance", s.handleReturnsPerformance)
	r.Get("/reports/freshness", s.handleFreshness)
	return r
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	if s.draining.Load() {
		writeJSON(w, http.StatusServiceUnavailable, statusBody{Status: "not_ready"})
		return
	}
	if s.Ping != nil {
		ctx, cancel := context.WithTimeout(r.Context(), readyTimeout)
		defer cancel()
		if err := s.Ping.Ping(ctx); err != nil {
			writeProblem(w, r, dependencyUnavailable, "not ready: analytical database")
			return
		}
	}
	writeJSON(w, http.StatusOK, statusBody{Status: "ready"})
}

// parseRange reads from/to; a bad range is written as a 400 and false returned.
func (s *Server) parseRange(w http.ResponseWriter, r *http.Request) (returnsperformance.Range, bool) {
	q := r.URL.Query()
	rg, err := returnsperformance.ParseRange(q.Get("from"), q.Get("to"), s.now())
	if err != nil {
		writeProblem(w, r, invalidRange, err.Error())
		return returnsperformance.Range{}, false
	}
	return rg, true
}

func (s *Server) handleReturnsPerformance(w http.ResponseWriter, r *http.Request) {
	rg, ok := s.parseRange(w, r)
	if !ok {
		return
	}
	authorized, err := s.Reader.AuthorizedPerDay(r.Context(), rg)
	if err != nil {
		writeInternal(w, r, err)
		return
	}
	received, err := s.Reader.ReceivedPerDay(r.Context(), rg)
	if err != nil {
		writeInternal(w, r, err)
		return
	}
	reasons, err := s.Reader.ReasonCounts(r.Context(), rg)
	if err != nil {
		writeInternal(w, r, err)
		return
	}
	asOf, err := s.Reader.LastEventAt(r.Context())
	if err != nil {
		writeInternal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, performance(rg, returnsperformance.ReturnsPerformance(authorized, received),
		returnsperformance.ReasonPareto(reasons), returnsperformance.ComputeFreshness(asOf, s.now())))
}

func (s *Server) handleFreshness(w http.ResponseWriter, r *http.Request) {
	asOf, err := s.Reader.LastEventAt(r.Context())
	if err != nil {
		writeInternal(w, r, err)
		return
	}
	f := returnsperformance.ComputeFreshness(asOf, s.now())
	writeJSON(w, http.StatusOK, freshnessBody{AsOf: f.AsOf, LagSeconds: f.LagSeconds})
}

type statusBody struct {
	Status string `json:"status"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
