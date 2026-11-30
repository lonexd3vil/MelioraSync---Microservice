package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/lonexd3vil/meliora-sync/internal/api"
	"github.com/lonexd3vil/meliora-sync/internal/auth"
	"github.com/lonexd3vil/meliora-sync/internal/bodies"
	"github.com/lonexd3vil/meliora-sync/internal/config"
	"github.com/lonexd3vil/meliora-sync/internal/index"
)

const secret = "sync-test-secret"

type fixture struct {
	handler http.Handler
	index   *index.Memory
	bodies  *bodies.Memory
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	cfg := config.Config{
		Env:           "development",
		Secrets:       []string{secret},
		TokenSkew:     time.Minute,
		IndexBackend:  config.IndexMemory,
		BodiesBackend: config.BodiesMem,
		MaxBodyBytes:  4096,
		PageDefault:   50,
		PageMax:       200,
		MaxTitleBytes: 200,
		LogLevel:      "error",
	}
	idx := index.NewMemory()
	blobs := bodies.NewMemory()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return fixture{handler: api.New(cfg, idx, blobs, logger, "test"), index: idx, bodies: blobs}
}

func tokenFor(t *testing.T, userID string, expiry time.Time) string {
	t.Helper()
	token, err := auth.Mint(secret, auth.Claims{Subject: userID, Expiry: expiry.Unix(), Scope: "sync"})
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	return token
}

func do(t *testing.T, f fixture, method, path string, payload any, token string) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		reader = bytes.NewReader(encoded)
	}
	request := httptest.NewRequest(method, "http://sync.local"+path, reader)
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	recorder := httptest.NewRecorder()
	f.handler.ServeHTTP(recorder, request)
	return recorder.Code, recorder.Body.Bytes()
}

func readInto[T any](t *testing.T, status int, body []byte, want int) T {
	t.Helper()
	if status != want {
		t.Fatalf("status %d, want %d: %s", status, want, body)
	}
	var out T
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return out
}

type conversationPayload struct {
	Conversation index.Conversation `json:"conversation"`
}

type messagePayload struct {
	Message index.Message `json:"message"`
}

func TestHealthAndReady(t *testing.T) {
	f := newFixture(t)
	if status, _ := do(t, f, "GET", "/healthz", nil, ""); status != http.StatusOK {
		t.Fatalf("healthz %d", status)
	}
	if status, _ := do(t, f, "GET", "/readyz", nil, ""); status != http.StatusOK {
		t.Fatalf("readyz %d", status)
	}
}

func TestTokenIsRequired(t *testing.T) {
	f := newFixture(t)
	if status, _ := do(t, f, "GET", "/v1/conversations", nil, ""); status != http.StatusUnauthorized {
		t.Fatalf("unsigned read status %d", status)
	}
	expired := tokenFor(t, "user-1", time.Now().Add(-time.Hour))
	status, body := do(t, f, "GET", "/v1/conversations", nil, expired)
	if status != http.StatusUnauthorized {
		t.Fatalf("expired token status %d: %s", status, body)
	}
	if !bytes.Contains(body, []byte(`"code":"token_expired"`)) {
		t.Fatalf("expected token_expired, got %s", body)
	}
}

func TestConversationAndMessageRoundTrip(t *testing.T) {
	f := newFixture(t)
	token := tokenFor(t, "user-1", time.Now().Add(time.Hour))

	status, body := do(t, f, "PUT", "/v1/conversations/conv-1", map[string]any{
		"title": "A conversation",
	}, token)
	created := readInto[conversationPayload](t, status, body, http.StatusOK)
	if created.Conversation.Title != "A conversation" {
		t.Fatalf("title %q", created.Conversation.Title)
	}

	status, body = do(t, f, "PUT", "/v1/conversations/conv-1/messages/msg-1", map[string]any{
		"role": "user",
		"seq":  1,
		"body": "hello there",
	}, token)
	message := readInto[messagePayload](t, status, body, http.StatusOK)
	if message.Message.BodyBytes != int64(len("hello there")) {
		t.Fatalf("body bytes %d", message.Message.BodyBytes)
	}
	if message.Message.BodySHA256 == "" {
		t.Fatal("no digest recorded")
	}

	status, body = do(t, f, "GET", "/v1/messages/msg-1", nil, token)
	metadata := readInto[messagePayload](t, status, body, http.StatusOK)
	if metadata.Message.ConversationID != "conv-1" {
		t.Fatalf("conversation %q", metadata.Message.ConversationID)
	}

	status, body = do(t, f, "GET", "/v1/messages/msg-1?include_body=true", nil, token)
	var withBody struct {
		Message index.Message `json:"message"`
		Body    string        `json:"body"`
	}
	withBody = readInto[struct {
		Message index.Message `json:"message"`
		Body    string        `json:"body"`
	}](t, status, body, http.StatusOK)
	if withBody.Body != "hello there" {
		t.Fatalf("body %q", withBody.Body)
	}

	status, body = do(t, f, "GET", "/v1/conversations/conv-1/messages", nil, token)
	listing := readInto[struct {
		Messages []index.Message `json:"messages"`
		Count    int             `json:"count"`
	}](t, status, body, http.StatusOK)
	if listing.Count != 1 || listing.Messages[0].ID != "msg-1" {
		t.Fatalf("listing: %+v", listing)
	}

	status, body = do(t, f, "GET", "/v1/sync/status", nil, token)
	stats := readInto[struct {
		Stats index.Stats `json:"stats"`
	}](t, status, body, http.StatusOK)
	if stats.Stats.Conversations != 1 || stats.Stats.Messages != 1 ||
		stats.Stats.Bytes != int64(len("hello there")) {
		t.Fatalf("stats: %+v", stats.Stats)
	}
}

func TestAccountsAreIsolated(t *testing.T) {
	f := newFixture(t)
	alice := tokenFor(t, "alice", time.Now().Add(time.Hour))
	bob := tokenFor(t, "bob", time.Now().Add(time.Hour))

	do(t, f, "PUT", "/v1/conversations/conv-1", map[string]any{"title": "alice's"}, alice)
	if status, _ := do(t, f, "GET", "/v1/conversations/conv-1", nil, bob); status != http.StatusNotFound {
		t.Fatalf("bob read alice's conversation: %d", status)
	}
	// A write of the same id by another account is a conflict, not an upsert.
	status, body := do(t, f, "PUT", "/v1/conversations/conv-1", map[string]any{"title": "bob's"}, bob)
	if status != http.StatusConflict {
		t.Fatalf("cross-account overwrite status %d: %s", status, body)
	}
	status, body = do(t, f, "GET", "/v1/conversations", nil, bob)
	listing := readInto[struct {
		Conversations []index.Conversation `json:"conversations"`
	}](t, status, body, http.StatusOK)
	if len(listing.Conversations) != 0 {
		t.Fatalf("bob sees %d conversations", len(listing.Conversations))
	}
}

func TestDeleteConversationRemovesBodies(t *testing.T) {
	f := newFixture(t)
	token := tokenFor(t, "user-1", time.Now().Add(time.Hour))
	do(t, f, "PUT", "/v1/conversations/conv-1", map[string]any{"title": "t"}, token)
	do(t, f, "PUT", "/v1/conversations/conv-1/messages/msg-1", map[string]any{
		"role": "assistant", "body": "text",
	}, token)

	status, body := do(t, f, "DELETE", "/v1/conversations/conv-1", nil, token)
	deleted := readInto[struct {
		Deleted bool `json:"deleted"`
		Bodies  int  `json:"bodies_deleted"`
	}](t, status, body, http.StatusOK)
	if !deleted.Deleted || deleted.Bodies != 1 {
		t.Fatalf("delete: %+v", deleted)
	}
	if _, err := f.bodies.Get(t.Context(), "u/user-1/c/conv-1/m/msg-1"); err == nil {
		t.Fatal("the body survived the delete")
	}
	if status, _ := do(t, f, "GET", "/v1/conversations/conv-1", nil, token); status != http.StatusNotFound {
		t.Fatalf("conversation survived: %d", status)
	}
}

func TestMessageValidation(t *testing.T) {
	f := newFixture(t)
	token := tokenFor(t, "user-1", time.Now().Add(time.Hour))
	do(t, f, "PUT", "/v1/conversations/conv-1", map[string]any{"title": "t"}, token)

	status, _ := do(t, f, "PUT", "/v1/conversations/conv-1/messages/msg-1", map[string]any{
		"role": "narrator", "body": "x",
	}, token)
	if status != http.StatusBadRequest {
		t.Fatalf("unknown role status %d", status)
	}

	status, _ = do(t, f, "PUT", "/v1/conversations/missing/messages/msg-1", map[string]any{
		"role": "user", "body": "x",
	}, token)
	if status != http.StatusNotFound {
		t.Fatalf("missing conversation status %d", status)
	}
}

func TestSinceFilters(t *testing.T) {
	f := newFixture(t)
	token := tokenFor(t, "user-1", time.Now().Add(time.Hour))
	do(t, f, "PUT", "/v1/conversations/conv-1", map[string]any{"title": "t"}, token)
	time.Sleep(2 * time.Millisecond)
	cutoff := time.Now().UTC()
	do(t, f, "PUT", "/v1/conversations/conv-2", map[string]any{"title": "newer"}, token)

	status, body := do(t, f, "GET", "/v1/conversations?since="+cutoff.Format(time.RFC3339Nano), nil, token)
	listing := readInto[struct {
		Conversations []index.Conversation `json:"conversations"`
	}](t, status, body, http.StatusOK)
	if len(listing.Conversations) != 1 || listing.Conversations[0].ID != "conv-2" {
		t.Fatalf("since filter returned %+v", listing.Conversations)
	}
}

func TestOversizedBodyIsRefused(t *testing.T) {
	f := newFixture(t)
	token := tokenFor(t, "user-1", time.Now().Add(time.Hour))
	do(t, f, "PUT", "/v1/conversations/conv-1", map[string]any{"title": "t"}, token)

	big := make([]byte, 5000)
	for i := range big {
		big[i] = 'a'
	}
	status, _ := do(t, f, "PUT", "/v1/conversations/conv-1/messages/msg-1", map[string]any{
		"role": "user", "body": string(big),
	}, token)
	if status != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body status %d", status)
	}
}
