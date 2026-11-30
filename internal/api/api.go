// Package api is Meliora Sync's HTTP surface.
//
// Two kinds of route: public health, and user data behind a short-lived sync
// token. There is no admin route and no internal route: the authority is the
// control plane, and it mints the tokens this service verifies.
package api

import (
	"context"
	"net/http"
	"time"

	"log/slog"

	"github.com/lonexd3vil/meliora-sync/internal/auth"
	"github.com/lonexd3vil/meliora-sync/internal/bodies"
	"github.com/lonexd3vil/meliora-sync/internal/config"
	"github.com/lonexd3vil/meliora-sync/internal/httpx"
	"github.com/lonexd3vil/meliora-sync/internal/index"
)

type contextKey string

const userKey contextKey = "sync_user"

// Server holds the service's dependencies.
type Server struct {
	cfg     config.Config
	index   index.Store
	bodies  bodies.Store
	log     *slog.Logger
	verify  *auth.Verifier
	version string
	started time.Time
}

// New builds the HTTP handler.
func New(cfg config.Config, idx index.Store, blobs bodies.Store, log *slog.Logger, version string) http.Handler {
	server := &Server{
		cfg:     cfg,
		index:   idx,
		bodies:  blobs,
		log:     log,
		verify:  auth.New(cfg.Secrets, cfg.TokenSkew),
		version: version,
		started: time.Now().UTC(),
	}
	return server.routes()
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("GET /readyz", s.ready)

	mux.Handle("GET /v1/sync/status", s.authed(s.status))

	mux.Handle("GET /v1/conversations", s.authed(s.listConversations))
	mux.Handle("PUT /v1/conversations/{id}", s.authed(s.upsertConversation))
	mux.Handle("GET /v1/conversations/{id}", s.authed(s.getConversation))
	mux.Handle("DELETE /v1/conversations/{id}", s.authed(s.deleteConversation))

	mux.Handle("GET /v1/conversations/{id}/messages", s.authed(s.listMessages))
	mux.Handle("PUT /v1/conversations/{id}/messages/{messageID}", s.authed(s.upsertMessage))
	mux.Handle("GET /v1/messages/{id}", s.authed(s.getMessage))
	mux.Handle("DELETE /v1/messages/{id}", s.authed(s.deleteMessage))

	var handler http.Handler = mux
	handler = httpx.Timeout(45*time.Second, handler)
	handler = httpx.AccessLog(s.log, handler)
	handler = httpx.Recover(s.log, handler)
	handler = httpx.WithRequestID(handler)
	return handler
}

// authed resolves the bearer token to a user id. The id is put in the context
// and never read from a query or a body: that rule is the whole difference
// between a sync service and an open bucket.
func (s *Server) authed(next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims, err := s.verify.Verify(r)
		if err != nil {
			switch err {
			case auth.ErrExpired:
				httpx.WriteError(w, r, http.StatusUnauthorized, "token_expired",
					"the sync token has expired; ask the backend for a new one")
			case auth.ErrScope:
				httpx.WriteError(w, r, http.StatusForbidden, "forbidden",
					"this token cannot read or write sync data")
			default:
				httpx.WriteError(w, r, http.StatusUnauthorized, "unauthorized",
					"a valid sync token is required")
			}
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), userKey, claims.Subject)))
	})
}

func userID(r *http.Request) string {
	value, _ := r.Context().Value(userKey).(string)
	return value
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	httpx.JSON(w, http.StatusOK, map[string]any{
		"status":         "ok",
		"service":        "meliora-sync",
		"version":        s.version,
		"env":            s.cfg.Env,
		"index":          s.cfg.IndexBackend,
		"bodies":         s.cfg.BodiesBackend,
		"uptime_seconds": int(time.Since(s.started).Seconds()),
	})
}

// ready checks both halves: a reachable index and a reachable bucket. Either
// one down means an upload cannot complete, so the answer is "not ready".
func (s *Server) ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := s.index.Ping(ctx); err != nil {
		s.log.Error("index is not ready", "error", err)
		httpx.JSON(w, http.StatusServiceUnavailable, map[string]any{
			"status": "unready", "service": "meliora-sync", "index": "unreachable",
		})
		return
	}
	if err := s.bodies.Ping(ctx); err != nil {
		s.log.Error("body store is not ready", "error", err)
		httpx.JSON(w, http.StatusServiceUnavailable, map[string]any{
			"status": "unready", "service": "meliora-sync", "bodies": "unreachable",
		})
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{
		"status": "ready", "service": "meliora-sync",
	})
}

// fail maps storage errors to answers. A conflict is a 409 rather than a 404:
// the caller named an id it does not own, and both halves of that are worth
// telling apart.
func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case err == index.ErrNotFound || err == bodies.ErrNotFound:
		httpx.WriteError(w, r, http.StatusNotFound, "not_found", "no such record")
	case err == index.ErrConflict:
		httpx.WriteError(w, r, http.StatusConflict, "conflict",
			"that id already belongs to another account")
	case err == context.DeadlineExceeded:
		httpx.WriteError(w, r, http.StatusGatewayTimeout, "timeout", "the storage call took too long")
	default:
		s.log.Error("storage failure", "error", err, "path", r.URL.Path,
			"request_id", httpx.RequestIDFrom(r.Context()))
		httpx.WriteError(w, r, http.StatusBadGateway, "storage_failure",
			"sync storage could not answer")
	}
}
