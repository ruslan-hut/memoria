package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/readpref"

	"github.com/ruslan/memoria/internal/config"
	"github.com/ruslan/memoria/internal/domain"
	httphandler "github.com/ruslan/memoria/internal/handler/http"
	"github.com/ruslan/memoria/internal/repository/mongodb"
	"github.com/ruslan/memoria/internal/versioning"
)

type App struct {
	cfg         *config.Config
	logger      *slog.Logger
	mongoClient *mongo.Client
	httpServer  *http.Server
	versions    *mongodb.VersionRepository
	svc         *versioning.Service
}

func New(ctx context.Context, cfg *config.Config) (*App, error) {
	logger := newLogger(cfg.Log)

	client, err := mongodb.NewClient(ctx, cfg.MongoDB)
	if err != nil {
		return nil, fmt.Errorf("mongodb: %w", err)
	}

	db := client.Database(cfg.MongoDB.Database)
	versions := mongodb.NewVersionRepository(db)

	// without the TTL index versions are never deleted, so a failure here is fatal
	if err := versions.EnsureIndexes(ctx, cfg.Versions.Retention()); err != nil {
		_ = client.Disconnect(context.Background())
		return nil, fmt.Errorf("indexes: %w", err)
	}

	svc := versioning.New(versions, mongodb.NewSubjectRepository(db),
		domain.NewMasker(cfg.Obfuscation.Mask, cfg.Obfuscation.Rules), domain.NewTitler(cfg.Obfuscation.Titles), logger)

	router := httphandler.NewRouter(httphandler.RouterDeps{
		Keys:     httphandler.NewKeyStore(cfg.Auth.APIKeys, cfg.Auth.ObfuscateKeys),
		Versions: httphandler.NewVersionsHandler(svc, cfg.Versions.MaxBatch, cfg.Versions.RetentionDays, logger),
		Ping: func(ctx context.Context) error {
			return client.Ping(ctx, readpref.Primary())
		},
		MaxBodyBytes: cfg.HTTP.MaxBodyBytes,
		Logger:       logger,
	})

	return &App{
		cfg:         cfg,
		logger:      logger,
		mongoClient: client,
		versions:    versions,
		svc:         svc,
		httpServer: &http.Server{
			Addr:         net.JoinHostPort(cfg.HTTP.Host, strconv.Itoa(cfg.HTTP.Port)),
			Handler:      router,
			ReadTimeout:  cfg.HTTP.ReadTimeout,
			WriteTimeout: cfg.HTTP.WriteTimeout,
		},
	}, nil
}

// Run serves until SIGINT/SIGTERM, then drains in-flight requests. Search
// indexes and titles of stored versions are built in the background: on a
// large collection it takes minutes, and the deploy checks /health right
// after the start.
func (a *App) Run(ctx context.Context) error {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	fillCtx, cancelFill := context.WithCancel(ctx)
	defer cancelFill()
	fillDone := make(chan struct{})
	go func() {
		defer close(fillDone)
		if err := a.versions.EnsureSearchIndexes(fillCtx); err != nil && fillCtx.Err() == nil {
			a.logger.Error("search indexes failed", slog.String("error", err.Error()))
		}
		if err := a.svc.FillTitles(fillCtx); err != nil && fillCtx.Err() == nil {
			a.logger.Error("fill titles failed", slog.String("error", err.Error()))
		}
	}()

	errCh := make(chan error, 1)
	go func() {
		a.logger.Info("memoria started",
			slog.String("addr", a.httpServer.Addr),
			slog.String("env", a.cfg.App.Environment),
			slog.Int("retention_days", a.cfg.Versions.RetentionDays),
			slog.Int("mask_rules", len(a.cfg.Obfuscation.Rules)),
			slog.Int("title_rules", len(a.cfg.Obfuscation.Titles)))
		if err := a.httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		if err != nil {
			return fmt.Errorf("http server: %w", err)
		}
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), a.cfg.HTTP.ShutdownTimeout)
	defer cancel()

	a.logger.Info("shutting down")
	cancelFill()
	<-fillDone
	httpErr := a.httpServer.Shutdown(shutdownCtx)
	mongoErr := a.mongoClient.Disconnect(shutdownCtx)

	return errors.Join(httpErr, mongoErr)
}

func newLogger(cfg config.LogConfig) *slog.Logger {
	var level slog.Level
	if err := level.UnmarshalText([]byte(cfg.Level)); err != nil {
		level = slog.LevelInfo
	}
	opts := &slog.HandlerOptions{Level: level}

	if strings.EqualFold(cfg.Format, "json") {
		return slog.New(slog.NewJSONHandler(os.Stdout, opts))
	}
	return slog.New(slog.NewTextHandler(os.Stdout, opts))
}
