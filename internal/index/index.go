// Package index is the metadata half of Meliora Sync: conversations and
// messages, without their text.
//
// D1 holds this because it is the part a client lists, searches and pages
// through. Message bodies live in R2 (package bodies) and this package only
// remembers where they are.
package index

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

var (
	// ErrNotFound means the row does not exist for this user.
	ErrNotFound = errors.New("not found")
	// ErrConflict means the id belongs to another user. It is not a 404: the
	// caller sent something it should not be able to overwrite.
	ErrConflict = errors.New("conflict")
)

// Conversation is one chat thread's metadata.
type Conversation struct {
	ID            string          `json:"id"`
	UserID        string          `json:"-"`
	Title         string          `json:"title"`
	Model         string          `json:"model,omitempty"`
	Archived      bool            `json:"archived"`
	Metadata      json.RawMessage `json:"metadata,omitempty"`
	CreatedAt     time.Time       `json:"created_at"`
	UpdatedAt     time.Time       `json:"updated_at"`
	LastMessageAt *time.Time      `json:"last_message_at,omitempty"`
	MessageCount  int64           `json:"message_count"`
}

// Message is one turn's metadata. BodyKey names the R2 object; the text itself
// is never in the index.
type Message struct {
	ID             string          `json:"id"`
	UserID         string          `json:"-"`
	ConversationID string          `json:"conversation_id"`
	Role           string          `json:"role"`
	Seq            int64           `json:"seq"`
	BodyKey        string          `json:"-"`
	BodyBytes      int64           `json:"body_bytes"`
	BodySHA256     string          `json:"body_sha256"`
	Metadata       json.RawMessage `json:"metadata,omitempty"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
}

// Stats is one account's footprint, for the desktop's sync page and for
// enforcing plan limits at the authority.
type Stats struct {
	Conversations int64 `json:"conversations"`
	Messages      int64 `json:"messages"`
	Bytes         int64 `json:"bytes"`
}

// Store is the index contract. Every method is scoped by user; nothing in this
// service can read across accounts.
type Store interface {
	// Ping proves the database is reachable.
	Ping(ctx context.Context) error
	// EnsureSchema creates the tables when they are missing. It is safe to
	// call on every boot.
	EnsureSchema(ctx context.Context) error

	// UpsertConversation creates or updates one conversation. An id owned by
	// another user is ErrConflict.
	UpsertConversation(ctx context.Context, conversation Conversation) error
	GetConversation(ctx context.Context, userID, id string) (Conversation, error)
	ListConversations(ctx context.Context, userID string, since time.Time, includeArchived bool, limit int) ([]Conversation, error)
	// DeleteConversation removes a conversation and its message rows and
	// returns the body keys the caller must delete from R2.
	DeleteConversation(ctx context.Context, userID, id string) ([]string, error)

	// UpsertMessage creates or updates one message row and refreshes the
	// conversation's count and last_message_at.
	UpsertMessage(ctx context.Context, message Message) error
	GetMessage(ctx context.Context, userID, id string) (Message, error)
	ListMessages(ctx context.Context, userID, conversationID string, since time.Time, limit int) ([]Message, error)
	// DeleteMessage removes one row and returns its body key.
	DeleteMessage(ctx context.Context, userID, id string) (string, error)

	Stats(ctx context.Context, userID string) (Stats, error)
	Close() error
}
