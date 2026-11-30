package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/lonexd3vil/meliora-sync/internal/httpx"
	"github.com/lonexd3vil/meliora-sync/internal/index"
)

type conversationRequest struct {
	Title     string          `json:"title"`
	Model     string          `json:"model"`
	Archived  bool            `json:"archived"`
	Metadata  json.RawMessage `json:"metadata"`
	CreatedAt string          `json:"created_at"`
}

type conversationResponse struct {
	Conversation index.Conversation `json:"conversation"`
}

type conversationList struct {
	Conversations []index.Conversation `json:"conversations"`
	Count         int                  `json:"count"`
}

func (s *Server) listConversations(w http.ResponseWriter, r *http.Request) {
	since, ok := parseSince(w, r)
	if !ok {
		return
	}
	limit := s.pageLimit(r)
	includeArchived := r.URL.Query().Get("archived") == "1" ||
		strings.EqualFold(r.URL.Query().Get("archived"), "true")

	conversations, err := s.index.ListConversations(r.Context(), userID(r), since, includeArchived, limit)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if conversations == nil {
		conversations = []index.Conversation{}
	}
	httpx.JSON(w, http.StatusOK, conversationList{Conversations: conversations, Count: len(conversations)})
}

// upsertConversation is the write a desktop repeats after a reconnect. It
// replaces the fields it is given, keeps created_at from the stored row, and is
// safe to call twice.
func (s *Server) upsertConversation(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if !validID(id) {
		httpx.WriteError(w, r, http.StatusBadRequest, "bad_request", "conversation id is required")
		return
	}
	var request conversationRequest
	if !httpx.Decode(w, r, &request, s.cfg.MaxBodyBytes) {
		return
	}
	if len(request.Title) > s.cfg.MaxTitleBytes {
		httpx.WriteError(w, r, http.StatusBadRequest, "bad_request", "title is too long")
		return
	}
	if len(request.Metadata) > 0 && !json.Valid(request.Metadata) {
		httpx.WriteError(w, r, http.StatusBadRequest, "bad_request", "metadata must be valid JSON")
		return
	}
	createdAt, ok := parseTime(w, r, request.CreatedAt)
	if !ok {
		return
	}

	user := userID(r)
	now := time.Now().UTC()
	conversation := index.Conversation{
		ID:        id,
		UserID:    user,
		Title:     strings.TrimSpace(request.Title),
		Model:     strings.TrimSpace(request.Model),
		Archived:  request.Archived,
		Metadata:  request.Metadata,
		CreatedAt: createdAt,
		UpdatedAt: now,
	}
	if existing, err := s.index.GetConversation(r.Context(), user, id); err == nil {
		if conversation.CreatedAt.IsZero() {
			conversation.CreatedAt = existing.CreatedAt
		}
		conversation.MessageCount = existing.MessageCount
		conversation.LastMessageAt = existing.LastMessageAt
	} else if err != index.ErrNotFound {
		s.fail(w, r, err)
		return
	}
	if conversation.CreatedAt.IsZero() {
		conversation.CreatedAt = now
	}

	if err := s.index.UpsertConversation(r.Context(), conversation); err != nil {
		s.fail(w, r, err)
		return
	}
	stored, err := s.index.GetConversation(r.Context(), user, id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, conversationResponse{Conversation: stored})
}

func (s *Server) getConversation(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if !validID(id) {
		httpx.WriteError(w, r, http.StatusBadRequest, "bad_request", "conversation id is required")
		return
	}
	conversation, err := s.index.GetConversation(r.Context(), userID(r), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, conversationResponse{Conversation: conversation})
}

type deleteConversationResponse struct {
	Deleted bool `json:"deleted"`
	Bodies  int  `json:"bodies_deleted"`
}

// deleteConversation removes the thread, its index rows, then its bodies. The
// index goes first: a body without a row is unreachable garbage, a row without
// a body is a read that fails.
func (s *Server) deleteConversation(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if !validID(id) {
		httpx.WriteError(w, r, http.StatusBadRequest, "bad_request", "conversation id is required")
		return
	}
	keys, err := s.index.DeleteConversation(r.Context(), userID(r), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	deleted := 0
	for _, key := range keys {
		if err := s.bodies.Delete(r.Context(), key); err != nil {
			s.log.Warn("could not delete a body", "key", key, "error", err)
			continue
		}
		deleted++
	}
	httpx.JSON(w, http.StatusOK, deleteConversationResponse{Deleted: true, Bodies: deleted})
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	stats, err := s.index.Stats(r.Context(), userID(r))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{
		"stats":         stats,
		"index":         s.cfg.IndexBackend,
		"bodies":        s.cfg.BodiesBackend,
		"page_size":     s.cfg.PageDefault,
		"page_size_max": s.cfg.PageMax,
	})
}

func (s *Server) pageLimit(r *http.Request) int {
	raw := strings.TrimSpace(r.URL.Query().Get("limit"))
	if raw == "" {
		return s.cfg.PageDefault
	}
	value := 0
	for _, ch := range raw {
		if ch < '0' || ch > '9' {
			return s.cfg.PageDefault
		}
		value = value*10 + int(ch-'0')
		if value > s.cfg.PageMax*10 {
			break
		}
	}
	if value <= 0 {
		return s.cfg.PageDefault
	}
	if value > s.cfg.PageMax {
		return s.cfg.PageMax
	}
	return value
}

func parseSince(w http.ResponseWriter, r *http.Request) (time.Time, bool) {
	raw := strings.TrimSpace(r.URL.Query().Get("since"))
	if raw == "" {
		return time.Time{}, true
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "bad_request",
			"since must be an RFC 3339 timestamp")
		return time.Time{}, false
	}
	return parsed.UTC(), true
}

func parseTime(w http.ResponseWriter, r *http.Request, raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, true
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		httpx.WriteError(w, r, http.StatusBadRequest, "bad_request",
			"created_at must be an RFC 3339 timestamp")
		return time.Time{}, false
	}
	return parsed.UTC(), true
}

func validID(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for _, ch := range value {
		switch {
		case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z', ch >= '0' && ch <= '9':
		case ch == '-', ch == '_', ch == '.':
		default:
			return false
		}
	}
	return true
}
