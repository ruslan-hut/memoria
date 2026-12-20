package http

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

// Pinger reports storage health for /health.
type Pinger func(ctx context.Context) error

type RouterDeps struct {
	Keys         *KeyStore
	Versions     *VersionsHandler
	Ping         Pinger
	MaxBodyBytes int64
	Logger       *slog.Logger
}

func NewRouter(d RouterDeps) http.Handler {
	r := chi.NewRouter()

	r.Use(middleware.RequestID)
	r.Use(middleware.ClientIPFromXFF("127.0.0.1/32", "::1/128"))
	r.Use(requestLogger(d.Logger))
	r.Use(middleware.Recoverer)

	r.Get("/health", health(d.Ping))

	r.Route("/api/v1", func(r chi.Router) {
		r.Use(limitBody(d.MaxBodyBytes))

		r.With(d.Keys.Require(ScopeVersionsWrite)).Post("/versions", d.Versions.Ingest)
		r.With(d.Keys.Require(ScopeVersionsRead)).Get("/versions", d.Versions.Search)

		r.Route("/objects/{objectType}/{objectUUID}", func(r chi.Router) {
			r.Use(d.Keys.Require(ScopeVersionsRead))
			r.Get("/versions", d.Versions.List)
			r.Get("/versions/{versionID}", d.Versions.Get)
			r.Get("/diff", d.Versions.Diff)
		})

		r.With(d.Keys.Require(ScopeVersionsRead)).Get("/stats", d.Versions.Stats)

		r.With(d.Keys.Require(ScopeSubjectsObfuscate)).Post("/subjects/{subjectUUID}/obfuscate", d.Versions.Obfuscate)
	})

	return r
}

func health(ping Pinger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()

		if err := ping(ctx); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable", "mongodb": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	}
}

func limitBody(limit int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, limit)
			next.ServeHTTP(w, r)
		})
	}
}

func requestLogger(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
			start := time.Now()

			next.ServeHTTP(ww, r)

			logger.Info("http request",
				slog.String("method", r.Method),
				slog.String("path", r.URL.Path),
				slog.Int("status", ww.Status()),
				slog.Int("bytes_in", int(r.ContentLength)),
				slog.Duration("duration", time.Since(start)),
				slog.String("request_id", middleware.GetReqID(r.Context())),
			)
		})
	}
}
