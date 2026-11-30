package index

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// D1 is the production index: Cloudflare's SQLite, reached through the D1 HTTP
// API so this service stays a plain Go binary with no native driver.
//
// The API token needs "D1: Edit" on the one database. Nothing else.
type D1 struct {
	account  string
	token    string
	database string
	client   *http.Client
}

// NewD1 builds the D1-backed index.
func NewD1(account, token, database string) *D1 {
	return &D1{
		account:  account,
		token:    token,
		database: database,
		client:   &http.Client{Timeout: 15 * time.Second},
	}
}

// schemaStatements are applied in order on every boot. CREATE ... IF NOT EXISTS
// is the migration story: additive, idempotent and safe for a rolling deploy.
// A destructive change gets its own numbered statement and a README note.
var schemaStatements = []string{
	`CREATE TABLE IF NOT EXISTS sync_conversations (
		id TEXT PRIMARY KEY,
		user_id TEXT NOT NULL,
		title TEXT NOT NULL DEFAULT '',
		model TEXT NOT NULL DEFAULT '',
		archived INTEGER NOT NULL DEFAULT 0,
		metadata TEXT,
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		last_message_at TEXT,
		message_count INTEGER NOT NULL DEFAULT 0
	)`,
	`CREATE INDEX IF NOT EXISTS idx_sync_conversations_user
		ON sync_conversations (user_id, updated_at DESC)`,
	`CREATE TABLE IF NOT EXISTS sync_messages (
		id TEXT PRIMARY KEY,
		user_id TEXT NOT NULL,
		conversation_id TEXT NOT NULL,
		role TEXT NOT NULL,
		seq INTEGER NOT NULL DEFAULT 0,
		body_key TEXT NOT NULL,
		body_bytes INTEGER NOT NULL DEFAULT 0,
		body_sha256 TEXT NOT NULL DEFAULT '',
		metadata TEXT,
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_sync_messages_conversation
		ON sync_messages (user_id, conversation_id, created_at)`,
	`CREATE INDEX IF NOT EXISTS idx_sync_messages_user
		ON sync_messages (user_id, updated_at)`,
}

// Schema returns the statements applied at boot, so an operator can run them
// with wrangler or inspect them without starting the service.
func Schema() []string { return append([]string(nil), schemaStatements...) }

// EnsureSchema applies schemaStatements.
func (d *D1) EnsureSchema(ctx context.Context) error {
	for _, statement := range schemaStatements {
		if _, _, err := d.query(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

// Ping reads a constant, which proves DNS, auth and the database together.
func (d *D1) Ping(ctx context.Context) error {
	_, _, err := d.query(ctx, "SELECT 1 AS ok")
	return err
}

// UpsertConversation creates or updates a thread.
func (d *D1) UpsertConversation(ctx context.Context, conversation Conversation) error {
	_, changes, err := d.query(ctx, `
		INSERT INTO sync_conversations
			(id, user_id, title, model, archived, metadata, created_at, updated_at, last_message_at, message_count)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			title = excluded.title,
			model = excluded.model,
			archived = excluded.archived,
			metadata = excluded.metadata,
			updated_at = excluded.updated_at,
			last_message_at = excluded.last_message_at
		WHERE sync_conversations.user_id = excluded.user_id`,
		conversation.ID,
		conversation.UserID,
		conversation.Title,
		conversation.Model,
		boolInt(conversation.Archived),
		nullableText(conversation.Metadata),
		stamp(conversation.CreatedAt),
		stamp(conversation.UpdatedAt),
		nullableTime(conversation.LastMessageAt),
		conversation.MessageCount,
	)
	if err != nil {
		return err
	}
	if changes == 0 {
		return ErrConflict
	}
	return nil
}

// GetConversation reads one thread.
func (d *D1) GetConversation(ctx context.Context, userID, id string) (Conversation, error) {
	rows, _, err := d.query(ctx, `SELECT * FROM sync_conversations WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return Conversation{}, err
	}
	if len(rows) == 0 {
		return Conversation{}, ErrNotFound
	}
	return conversationFrom(rows[0]), nil
}

// ListConversations pages a user's threads, newest first.
func (d *D1) ListConversations(ctx context.Context, userID string, since time.Time, includeArchived bool, limit int) ([]Conversation, error) {
	sql := `SELECT * FROM sync_conversations WHERE user_id = ?`
	params := []any{userID}
	if !includeArchived {
		sql += ` AND archived = 0`
	}
	if !since.IsZero() {
		sql += ` AND updated_at > ?`
		params = append(params, stamp(since))
	}
	sql += ` ORDER BY updated_at DESC, id DESC LIMIT ?`
	params = append(params, limit)

	rows, _, err := d.query(ctx, sql, params...)
	if err != nil {
		return nil, err
	}
	out := make([]Conversation, 0, len(rows))
	for _, row := range rows {
		out = append(out, conversationFrom(row))
	}
	return out, nil
}

// DeleteConversation removes a thread, its messages and reports their bodies.
func (d *D1) DeleteConversation(ctx context.Context, userID, id string) ([]string, error) {
	if _, err := d.GetConversation(ctx, userID, id); err != nil {
		return nil, err
	}
	rows, _, err := d.query(ctx,
		`SELECT body_key FROM sync_messages WHERE user_id = ? AND conversation_id = ?`, userID, id)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(rows))
	for _, row := range rows {
		if key := row.str("body_key"); key != "" {
			keys = append(keys, key)
		}
	}
	if _, _, err := d.query(ctx,
		`DELETE FROM sync_messages WHERE user_id = ? AND conversation_id = ?`, userID, id); err != nil {
		return nil, err
	}
	if _, _, err := d.query(ctx,
		`DELETE FROM sync_conversations WHERE user_id = ? AND id = ?`, userID, id); err != nil {
		return nil, err
	}
	return keys, nil
}

// UpsertMessage creates or updates one message and refreshes the thread's
// count. Two statements rather than a transaction: D1's HTTP API exposes a
// batch, but a count that lags one request is harmless, while a failed batch
// that hides which statement failed is not.
func (d *D1) UpsertMessage(ctx context.Context, message Message) error {
	if _, err := d.GetConversation(ctx, message.UserID, message.ConversationID); err != nil {
		return err
	}
	_, changes, err := d.query(ctx, `
		INSERT INTO sync_messages
			(id, user_id, conversation_id, role, seq, body_key, body_bytes, body_sha256, metadata, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			role = excluded.role,
			seq = excluded.seq,
			body_key = excluded.body_key,
			body_bytes = excluded.body_bytes,
			body_sha256 = excluded.body_sha256,
			metadata = excluded.metadata,
			updated_at = excluded.updated_at
		WHERE sync_messages.user_id = excluded.user_id`,
		message.ID,
		message.UserID,
		message.ConversationID,
		message.Role,
		message.Seq,
		message.BodyKey,
		message.BodyBytes,
		message.BodySHA256,
		nullableText(message.Metadata),
		stamp(message.CreatedAt),
		stamp(message.UpdatedAt),
	)
	if err != nil {
		return err
	}
	if changes == 0 {
		return ErrConflict
	}
	if _, _, err := d.query(ctx, `
		UPDATE sync_conversations SET
			message_count = (SELECT COUNT(*) FROM sync_messages WHERE user_id = ? AND conversation_id = ?),
			last_message_at = (SELECT MAX(created_at) FROM sync_messages WHERE user_id = ? AND conversation_id = ?),
			updated_at = ?
		WHERE user_id = ? AND id = ?`,
		message.UserID, message.ConversationID,
		message.UserID, message.ConversationID,
		stamp(message.UpdatedAt),
		message.UserID, message.ConversationID,
	); err != nil {
		return err
	}
	return nil
}

// GetMessage reads one message.
func (d *D1) GetMessage(ctx context.Context, userID, id string) (Message, error) {
	rows, _, err := d.query(ctx, `SELECT * FROM sync_messages WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return Message{}, err
	}
	if len(rows) == 0 {
		return Message{}, ErrNotFound
	}
	return messageFrom(rows[0]), nil
}

// ListMessages pages one thread, oldest first.
func (d *D1) ListMessages(ctx context.Context, userID, conversationID string, since time.Time, limit int) ([]Message, error) {
	sql := `SELECT * FROM sync_messages WHERE user_id = ? AND conversation_id = ?`
	params := []any{userID, conversationID}
	if !since.IsZero() {
		sql += ` AND updated_at > ?`
		params = append(params, stamp(since))
	}
	sql += ` ORDER BY created_at ASC, seq ASC LIMIT ?`
	params = append(params, limit)

	rows, _, err := d.query(ctx, sql, params...)
	if err != nil {
		return nil, err
	}
	out := make([]Message, 0, len(rows))
	for _, row := range rows {
		out = append(out, messageFrom(row))
	}
	return out, nil
}

// DeleteMessage removes one row and returns its body key.
func (d *D1) DeleteMessage(ctx context.Context, userID, id string) (string, error) {
	message, err := d.GetMessage(ctx, userID, id)
	if err != nil {
		return "", err
	}
	if _, _, err := d.query(ctx, `DELETE FROM sync_messages WHERE id = ? AND user_id = ?`, id, userID); err != nil {
		return "", err
	}
	if _, _, err := d.query(ctx, `
		UPDATE sync_conversations SET
			message_count = (SELECT COUNT(*) FROM sync_messages WHERE user_id = ? AND conversation_id = ?),
			last_message_at = (SELECT MAX(created_at) FROM sync_messages WHERE user_id = ? AND conversation_id = ?),
			updated_at = ?
		WHERE user_id = ? AND id = ?`,
		userID, message.ConversationID,
		userID, message.ConversationID,
		stamp(time.Now()),
		userID, message.ConversationID,
	); err != nil {
		return message.BodyKey, err
	}
	return message.BodyKey, nil
}

// Stats aggregates one account's footprint.
func (d *D1) Stats(ctx context.Context, userID string) (Stats, error) {
	rows, _, err := d.query(ctx, `SELECT
			(SELECT COUNT(*) FROM sync_conversations WHERE user_id = ?1) AS conversations,
			(SELECT COUNT(*) FROM sync_messages WHERE user_id = ?1) AS messages,
			(SELECT COALESCE(SUM(body_bytes), 0) FROM sync_messages WHERE user_id = ?1) AS bytes`,
		userID)
	if err != nil {
		return Stats{}, err
	}
	if len(rows) == 0 {
		return Stats{}, nil
	}
	row := rows[0]
	return Stats{
		Conversations: row.int("conversations"),
		Messages:      row.int("messages"),
		Bytes:         row.int("bytes"),
	}, nil
}

// Close releases the HTTP transport.
func (d *D1) Close() error {
	d.client.CloseIdleConnections()
	return nil
}

// query runs one statement and returns the rows plus the change count.
func (d *D1) query(ctx context.Context, sql string, params ...any) ([]row, int64, error) {
	if params == nil {
		params = []any{}
	}
	payload, err := json.Marshal(map[string]any{"sql": sql, "params": params})
	if err != nil {
		return nil, 0, err
	}
	endpoint := fmt.Sprintf("https://api.cloudflare.com/client/v4/accounts/%s/d1/database/%s/query",
		d.account, d.database)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, 0, err
	}
	request.Header.Set("Authorization", "Bearer "+d.token)
	request.Header.Set("Content-Type", "application/json")
	response, err := d.client.Do(request)
	if err != nil {
		return nil, 0, fmt.Errorf("d1 request failed: %w", err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 16<<20))
	if err != nil {
		return nil, 0, err
	}
	if response.StatusCode != http.StatusOK {
		return nil, 0, fmt.Errorf("d1 answered HTTP %d: %s", response.StatusCode, strings.TrimSpace(string(raw)))
	}

	var envelope struct {
		Success bool `json:"success"`
		Errors  []struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
		Result []struct {
			Success bool  `json:"success"`
			Results []row `json:"results"`
			Meta    struct {
				Changes int64 `json:"changes"`
			} `json:"meta"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, 0, fmt.Errorf("d1 returned an unreadable answer: %w", err)
	}
	if !envelope.Success || len(envelope.Result) == 0 {
		message := "the database refused the statement"
		if len(envelope.Errors) > 0 {
			message = envelope.Errors[0].Message
		}
		return nil, 0, fmt.Errorf("d1: %s", message)
	}
	first := envelope.Result[0]
	if !first.Success {
		return nil, 0, fmt.Errorf("d1: the statement failed")
	}
	return first.Results, first.Meta.Changes, nil
}

// row is one result row. Values arrive as JSON; the helpers keep the scanning
// in one place instead of a type assertion at every use.
type row map[string]json.RawMessage

func (r row) str(key string) string {
	raw, ok := r[key]
	if !ok {
		return ""
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return ""
	}
	return value
}

func (r row) int(key string) int64 {
	raw, ok := r[key]
	if !ok {
		return 0
	}
	var value int64
	if err := json.Unmarshal(raw, &value); err == nil {
		return value
	}
	var number float64
	if err := json.Unmarshal(raw, &number); err == nil {
		return int64(number)
	}
	return 0
}

func (r row) boolean(key string) bool { return r.int(key) != 0 }

func (r row) time(key string) time.Time {
	value := r.str(key)
	if value == "" {
		return time.Time{}
	}
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}
	}
	return parsed.UTC()
}

func (r row) optionalTime(key string) *time.Time {
	value := r.time(key)
	if value.IsZero() {
		return nil
	}
	return &value
}

func (r row) raw(key string) json.RawMessage {
	value := r.str(key)
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return json.RawMessage(value)
}

func conversationFrom(r row) Conversation {
	return Conversation{
		ID:            r.str("id"),
		UserID:        r.str("user_id"),
		Title:         r.str("title"),
		Model:         r.str("model"),
		Archived:      r.boolean("archived"),
		Metadata:      r.raw("metadata"),
		CreatedAt:     r.time("created_at"),
		UpdatedAt:     r.time("updated_at"),
		LastMessageAt: r.optionalTime("last_message_at"),
		MessageCount:  r.int("message_count"),
	}
}

func messageFrom(r row) Message {
	return Message{
		ID:             r.str("id"),
		UserID:         r.str("user_id"),
		ConversationID: r.str("conversation_id"),
		Role:           r.str("role"),
		Seq:            r.int("seq"),
		BodyKey:        r.str("body_key"),
		BodyBytes:      r.int("body_bytes"),
		BodySHA256:     r.str("body_sha256"),
		Metadata:       r.raw("metadata"),
		CreatedAt:      r.time("created_at"),
		UpdatedAt:      r.time("updated_at"),
	}
}

func stamp(value time.Time) string {
	if value.IsZero() {
		value = time.Now()
	}
	return value.UTC().Format(time.RFC3339Nano)
}

func nullableTime(value *time.Time) any {
	if value == nil || value.IsZero() {
		return nil
	}
	return value.UTC().Format(time.RFC3339Nano)
}

func nullableText(value json.RawMessage) any {
	if len(value) == 0 {
		return nil
	}
	return string(value)
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
