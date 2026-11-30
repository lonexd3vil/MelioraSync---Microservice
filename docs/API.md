# Sync API

Base URL in production: `https://sync.<your-domain>`.

All bodies and responses are `application/json; charset=utf-8`. Errors use the
shared envelope:

```json
{ "error": { "code": "not_found", "message": "no such record", "request_id": "…" } }
```

## Authentication

`Authorization: Bearer msync1.<payload>.<signature>`

- `payload` is base64url (no padding) of
  `{"sub":"<user id>","exp":<unix seconds>,"scope":"sync"}`.
- `signature` is hex HMAC-SHA256 of `msync1.<payload>` with `SYNC_TOKEN_SECRET`.
- The token must not be expired beyond `SYNC_TOKEN_SKEW` and must have
  `scope: "sync"`.

Failures: `401 unauthorized` (missing/bad), `401 token_expired`, `403 forbidden`
(wrong scope). The user id is always `sub`; no route accepts a user id in the
body or query.

## Health

`GET /healthz` → `{"status":"ok","service":"meliora-sync","version":"…","env":"…","index":"d1","bodies":"r2","uptime_seconds":…}`

`GET /readyz` → `200 {"status":"ready"}` when D1 and R2 both answer, otherwise
`503` naming the half that failed.

## Status

`GET /v1/sync/status`

```json
{ "stats": { "conversations": 12, "messages": 340, "bytes": 918273 },
  "index": "d1", "bodies": "r2", "page_size": 50, "page_size_max": 200 }
```

## Conversations

### `GET /v1/conversations`

Query: `since` (RFC 3339, matches `updated_at > since`), `limit`
(default `SYNC_PAGE_SIZE`, capped at `SYNC_PAGE_SIZE_MAX`), `archived=1` to
include archived threads.

```json
{ "conversations": [ { "id": "…", "title": "…", "model": "…", "archived": false,
    "created_at": "…", "updated_at": "…", "last_message_at": "…",
    "message_count": 12, "metadata": { } } ],
  "count": 1 }
```

Newest `updated_at` first. An empty list is `[]`, never `null`.

### `PUT /v1/conversations/{id}`

```json
{ "title": "Release notes", "model": "meliora-fast", "archived": false,
  "metadata": { "pinned": true }, "created_at": "2026-11-29T20:00:00Z" }
```

Upsert. `id` is the client's; it may contain letters, digits, `-`, `_`, `.`
(≤128 chars). `created_at` defaults to now and is never overwritten on an
existing row. `title` ≤ `SYNC_MAX_TITLE_BYTES`, `metadata` must be valid JSON.

`200 {"conversation":{…}}`, `409 conflict` if the id belongs to another account.

### `GET /v1/conversations/{id}` → `200 {"conversation":{…}}` or `404`.

### `DELETE /v1/conversations/{id}`

`200 {"deleted":true,"bodies_deleted":12}`. Removes the conversation, its
messages and their bodies.

## Messages

### `GET /v1/conversations/{id}/messages`

Query: `since`, `limit`. Oldest `created_at` first. `404` when the conversation
is not this account's.

```json
{ "messages": [ { "id": "…", "conversation_id": "…", "role": "user", "seq": 1,
    "body_bytes": 11, "body_sha256": "…", "created_at": "…", "updated_at": "…" } ],
  "count": 1 }
```

The text is not in the index. `body_key` is deliberately not exposed.

### `PUT /v1/conversations/{id}/messages/{messageID}`

```json
{ "role": "user", "seq": 1, "body": "hello", "metadata": {}, "created_at": "…" }
```

- `role` must be `user`, `assistant`, `system` or `tool`.
- `body` is stored in R2 as UTF-8; at most `SYNC_MAX_BODY_BYTES`.
- A repeated `messageID` replaces the row and the body (idempotent retry).
- `201`? No: always `200 {"message":{…}}`. The caller does not need to know
  whether it was the first write; both are the same final state.

Errors: `400` bad role/id/metadata, `404` unknown conversation, `409` id owned
by another account, `413` body too large.

### `GET /v1/messages/{id}`

`include_body=1` (or `true`) adds the text:

```json
{ "message": { … }, "body": "hello" }
```

Without it, only metadata. `404` when the message is not this account's.

### `DELETE /v1/messages/{id}`

`200 {"deleted":true}`. The row goes first, then the body.

## Behavioral notes

- **Idempotency:** every write is an upsert keyed by the client's id, so a retry
  after a dropped connection is safe. There is no ETag or `If-Match`; last write
  wins, and that is the correct rule for a single account's own devices.
- **Consistency:** a message row is written only after its body exists. A
  conversation row can exist with zero messages (a new chat).
- **Ordering:** lists page by `updated_at` (conversations) and `created_at`
  (messages) with a stable tiebreak, so a cursor is just the last timestamp you
  saw.
- **No search.** Querying text across bodies is not in this service; it would
  mean reading every object. The desktop searches locally.
