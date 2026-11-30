// Command sync is Meliora Sync: chat and message storage split off the
// authority — metadata in Cloudflare D1, bodies in R2.
//
// It is the riskiest split in the migration plan, which is why it is a separate
// binary with its own store contract: the authority can turn it off by not
// minting sync tokens, and every desktop's local database is still the first
// copy.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/lonexd3vil/meliora-sync/internal/api"
	"github.com/lonexd3vil/meliora-sync/internal/bodies"
	"github.com/lonexd3vil/meliora-sync/internal/config"
	"github.com/lonexd3vil/meliora-sync/internal/index"
)

// Version is set at build time:
//
//	go build -ldflags "-X main.Version=$(git describe --tags --always)"
var Version = "dev"

func main() {
	if err := run(); err != nil {
		slog.Error("meliora-sync stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	logger := newLogger(cfg)

	var idx index.Store
	switch cfg.IndexBackend {
	case config.IndexMemory:
		idx = index.NewMemory()
		logger.Warn("using the in-memory index: rows are lost on restart and this must not be deployed")
	default:
		idx = index.NewD1(cfg.AccountID, cfg.APIToken, cfg.D1DatabaseID)
	}
	defer idx.Close()

	var blobs bodies.Store
	switch cfg.BodiesBackend {
	case config.BodiesMem:
		blobs = bodies.NewMemory()
		logger.Warn("using the in-memory body store: message text is lost on restart and this must not be deployed")
	default:
		blobs = bodies.NewR2(cfg.R2URL(), cfg.R2Bucket, cfg.R2Region, cfg.R2AccessKey, cfg.R2SecretKey)
	}
	defer blobs.Close()

	// The schema is applied at boot rather than by a separate migration step:
	// the statements are additive and idempotent, and a deploy that forgets a
	// migration should fail here rather than on a user's first upload.
	schemaCtx, cancelSchema := context.WithTimeout(context.Background(), 30*time.Second)
	if err := idx.EnsureSchema(schemaCtx); err != nil {
		cancelSchema()
		return err
	}
	cancelSchema()

	server := &http.Server{
		Addr:              cfg.Addr(),
		Handler:           api.New(cfg, idx, blobs, logger, Version),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       90 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	failed := make(chan error, 1)
	go func() {
		logger.Info("listening", "addr", cfg.Addr(), "env", cfg.Env,
			"index", cfg.IndexBackend, "bodies", cfg.BodiesBackend, "version", Version)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			failed <- err
		}
	}()

	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
		logger.Info("shutting down")
	}

	shutdown, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdown); err != nil {
		return err
	}
	return nil
}

func newLogger(cfg config.Config) *slog.Logger {
	level := slog.LevelInfo
	switch strings.ToLower(cfg.LogLevel) {
	case "debug":
		level = slog.LevelDebug
	case "warn", "warning":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}
	options := &slog.HandlerOptions{Level: level}
	if cfg.Env == "development" {
		return slog.New(slog.NewTextHandler(os.Stdout, options))
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, options))
}
