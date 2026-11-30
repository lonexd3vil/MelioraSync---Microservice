package index

import (
	"context"
	"sort"
	"sync"
	"time"
)

// Memory is the development index. It mirrors D1's semantics, including the
// cross-user conflict rule, so a test that passes here proves the handler, not
// the database.
type Memory struct {
	mu            sync.Mutex
	conversations map[string]Conversation
	messages      map[string]Message
}

// NewMemory builds an empty index.
func NewMemory() *Memory {
	return &Memory{
		conversations: make(map[string]Conversation),
		messages:      make(map[string]Message),
	}
}

// Ping always succeeds.
func (m *Memory) Ping(context.Context) error { return nil }

// EnsureSchema does nothing: there is no schema.
func (m *Memory) EnsureSchema(context.Context) error { return nil }

// UpsertConversation creates or updates a thread.
func (m *Memory) UpsertConversation(ctx context.Context, conversation Conversation) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.conversations[conversation.ID]
	if ok && existing.UserID != conversation.UserID {
		return ErrConflict
	}
	if ok {
		conversation.CreatedAt = existing.CreatedAt
		conversation.MessageCount = existing.MessageCount
		conversation.LastMessageAt = existing.LastMessageAt
	}
	m.conversations[conversation.ID] = conversation
	return nil
}

// GetConversation reads one thread.
func (m *Memory) GetConversation(ctx context.Context, userID, id string) (Conversation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	conversation, ok := m.conversations[id]
	if !ok || conversation.UserID != userID {
		return Conversation{}, ErrNotFound
	}
	return conversation, nil
}

// ListConversations pages through a user's threads, newest first.
func (m *Memory) ListConversations(ctx context.Context, userID string, since time.Time, includeArchived bool, limit int) ([]Conversation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Conversation, 0, limit)
	for _, conversation := range m.conversations {
		if conversation.UserID != userID {
			continue
		}
		if !includeArchived && conversation.Archived {
			continue
		}
		if !since.IsZero() && !conversation.UpdatedAt.After(since) {
			continue
		}
		out = append(out, conversation)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].ID > out[j].ID
		}
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// DeleteConversation removes a thread and its messages.
func (m *Memory) DeleteConversation(ctx context.Context, userID, id string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	conversation, ok := m.conversations[id]
	if !ok || conversation.UserID != userID {
		return nil, ErrNotFound
	}
	keys := make([]string, 0)
	for messageID, message := range m.messages {
		if message.ConversationID != id || message.UserID != userID {
			continue
		}
		keys = append(keys, message.BodyKey)
		delete(m.messages, messageID)
	}
	delete(m.conversations, id)
	return keys, nil
}

// UpsertMessage creates or updates one message.
func (m *Memory) UpsertMessage(ctx context.Context, message Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	existing, ok := m.messages[message.ID]
	if ok && existing.UserID != message.UserID {
		return ErrConflict
	}
	conversation, ok := m.conversations[message.ConversationID]
	if !ok || conversation.UserID != message.UserID {
		return ErrNotFound
	}
	if ok {
		message.CreatedAt = existing.CreatedAt
	}
	m.messages[message.ID] = message
	conversation.MessageCount++
	if conversation.LastMessageAt == nil || message.CreatedAt.After(*conversation.LastMessageAt) {
		at := message.CreatedAt
		conversation.LastMessageAt = &at
	}
	if message.UpdatedAt.After(conversation.UpdatedAt) {
		conversation.UpdatedAt = message.UpdatedAt
	}
	m.conversations[conversation.ID] = conversation
	return nil
}

// GetMessage reads one message.
func (m *Memory) GetMessage(ctx context.Context, userID, id string) (Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	message, ok := m.messages[id]
	if !ok || message.UserID != userID {
		return Message{}, ErrNotFound
	}
	return message, nil
}

// ListMessages pages through one conversation, oldest first.
func (m *Memory) ListMessages(ctx context.Context, userID, conversationID string, since time.Time, limit int) ([]Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Message, 0, limit)
	for _, message := range m.messages {
		if message.UserID != userID || message.ConversationID != conversationID {
			continue
		}
		if !since.IsZero() && !message.UpdatedAt.After(since) {
			continue
		}
		out = append(out, message)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].Seq < out[j].Seq
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// DeleteMessage removes one message and reports its body key.
func (m *Memory) DeleteMessage(ctx context.Context, userID, id string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	message, ok := m.messages[id]
	if !ok || message.UserID != userID {
		return "", ErrNotFound
	}
	delete(m.messages, id)
	if conversation, ok := m.conversations[message.ConversationID]; ok && conversation.MessageCount > 0 {
		conversation.MessageCount--
		m.conversations[conversation.ID] = conversation
	}
	return message.BodyKey, nil
}

// Stats counts one account's rows.
func (m *Memory) Stats(ctx context.Context, userID string) (Stats, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var stats Stats
	for _, conversation := range m.conversations {
		if conversation.UserID == userID {
			stats.Conversations++
		}
	}
	for _, message := range m.messages {
		if message.UserID == userID {
			stats.Messages++
			stats.Bytes += message.BodyBytes
		}
	}
	return stats, nil
}

// Close does nothing.
func (m *Memory) Close() error { return nil }
