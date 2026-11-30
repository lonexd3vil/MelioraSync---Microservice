package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/lonexd3vil/meliora-sync/internal/httpx"
	"github.com/lonexd3vil/meliora-sync/internal/index"
)

type messageRequest struct {
	Role      string          `json:"role"`
	Seq       int64           `json:"seq"`
	Body      string          `json:"body"`
	Metadata  json.RawMessage `json:"metadata"`
	CreatedAt string          `json:"created_at"`
}

type messageResponse struct {
	Message index.Message `json:"message"`
}

type messageList struct {
	Messages []index.Message `json:"messages"`
	Count    int             `json:"count"`
}

// roles are the turns a chat can contain. An unknown role is refused so a
// client typo cannot become a row no renderer knows what to do with.
var roles = map[string]bool{
	"user":      true,
	"assistant": true,
	"system":    true,
	"tool":      true,
}

func (s *Server) listMessages(w http.ResponseWriter, r *http.Request) {
	conversationID := strings.TrimSpace(r.PathValue("id"))
	if !validID(conversationID) {
		httpx.WriteError(w, r, http.StatusBadRequest, "bad_request", "conversation id is required")
		return
	}
	user := userID(r)
	if _, err := s.index.GetConversation(r.Context(), user, conversationID); err != nil {
		s.fail(w, r, err)
		return
	}
	since, ok := parseSince(w, r)
	if !ok {
		return
	}
	messages, err := s.index.ListMessages(r.Context(), user, conversationID, since, s.pageLimit(r))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if messages == nil {
		messages = []index.Message{}
	}
	httpx.JSON(w, http.StatusOK, messageList{Messages: messages, Count: len(messages)})
}

// upsertMessage stores one turn: the text goes to R2, the metadata to D1. The
// body is written first, because a row that names a missing body is a message
// the reader cannot open; if the index then refuses, the body is removed again.
func (s *Server) upsertMessage(w http.ResponseWriter, r *http.Request) {
	conversationID := strings.TrimSpace(r.PathValue("id"))
	messageID := strings.TrimSpace(r.PathValue("messageID"))
	if !validID(conversationID) || !validID(messageID) {
		httpx.WriteError(w, r, http.StatusBadRequest, "bad_request",
			"conversation id and message id are required")
		return
	}
	var request messageRequest
	if !httpx.Decode(w, r, &request, s.cfg.MaxBodyBytes+4096) {
		return
	}
	role := strings.ToLower(strings.TrimSpace(request.Role))
	if !roles[role] {
		httpx.WriteError(w, r, http.StatusBadRequest, "bad_request",
			"role must be user, assistant, system or tool")
		return
	}
	if int64(len(request.Body)) > s.cfg.MaxBodyBytes {
		httpx.WriteError(w, r, http.StatusRequestEntityTooLarge, "payload_too_large",
			"body is larger than this service stores")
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
	if _, err := s.index.GetConversation(r.Context(), user, conversationID); err != nil {
		s.fail(w, r, err)
		return
	}

	now := time.Now().UTC()
	if createdAt.IsZero() {
		createdAt = now
	}
	payload := []byte(request.Body)
	sum := sha256.Sum256(payload)
	key := bodyKey(user, conversationID, messageID)

	if err := s.bodies.Put(r.Context(), key, payload); err != nil {
		s.fail(w, r, err)
		return
	}
	message := index.Message{
		ID:             messageID,
		UserID:         user,
		ConversationID: conversationID,
		Role:           role,
		Seq:            request.Seq,
		BodyKey:        key,
		BodyBytes:      int64(len(payload)),
		BodySHA256:     hex.EncodeToString(sum[:]),
		Metadata:       request.Metadata,
		CreatedAt:      createdAt,
		UpdatedAt:      now,
	}
	if err := s.index.UpsertMessage(r.Context(), message); err != nil {
		if cleanup := s.bodies.Delete(r.Context(), key); cleanup != nil {
			s.log.Warn("could not remove a body after a failed index write",
				"key", key, "error", cleanup)
		}
		s.fail(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, messageResponse{Message: message})
}

// getMessage returns the metadata, and the text when asked. `include_body=true`
// is a separate opt-in because a conversation list wants the index, not the
// megabytes.
func (s *Server) getMessage(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if !validID(id) {
		httpx.WriteError(w, r, http.StatusBadRequest, "bad_request", "message id is required")
		return
	}
	user := userID(r)
	message, err := s.index.GetMessage(r.Context(), user, id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	includeBody := r.URL.Query().Get("include_body") == "1" ||
		strings.EqualFold(r.URL.Query().Get("include_body"), "true")
	if !includeBody {
		httpx.JSON(w, http.StatusOK, messageResponse{Message: message})
		return
	}
	data, err := s.bodies.Get(r.Context(), message.BodyKey)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{
		"message": message,
		"body":    string(data),
	})
}

func (s *Server) deleteMessage(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if !validID(id) {
		httpx.WriteError(w, r, http.StatusBadRequest, "bad_request", "message id is required")
		return
	}
	key, err := s.index.DeleteMessage(r.Context(), userID(r), id)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if key != "" {
		if err := s.bodies.Delete(r.Context(), key); err != nil {
			// The row is gone, which is what the user asked for; an orphan
			// blob is cheaper than a failed delete they have to retry.
			s.log.Warn("could not delete a body after deleting its message",
				"key", key, "error", err)
		}
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"deleted": true})
}

// bodyKey is the R2 object key. It includes the user so one bucket can hold
// every account, and it is deterministic so a retried upload overwrites rather
// than duplicates.
func bodyKey(userID, conversationID, messageID string) string {
	return "u/" + userID + "/c/" + conversationID + "/m/" + messageID
}
