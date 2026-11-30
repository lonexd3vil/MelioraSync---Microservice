# Sync operations

## Schema

Two tables, created at boot by `CREATE TABLE IF NOT EXISTS`:

```sql
sync_conversations (
  id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '', archived INTEGER NOT NULL DEFAULT 0,
  metadata TEXT, created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
  last_message_at TEXT, message_count INTEGER NOT NULL DEFAULT 0
)
sync_messages (
  id TEXT PRIMARY KEY, user_id TEXT NOT NULL, conversation_id TEXT NOT NULL,
  role TEXT NOT NULL, seq INTEGER NOT NULL DEFAULT 0, body_key TEXT NOT NULL,
  body_bytes INTEGER NOT NULL DEFAULT 0, body_sha256 TEXT NOT NULL DEFAULT '',
  metadata TEXT, created_at TEXT NOT NULL, updated_at TEXT NOT NULL
)
```

Indexes: `(user_id, updated_at)` on both, `(user_id, conversation_id,
created_at)` on messages. Timestamps are RFC 3339 UTC strings: lexicographic
order is chronological order, which is what the `since` filter relies on.

`message_count` and `last_message_at` are maintained on message write and delete
by a recalculation, not a delta, so they self-heal after a partial failure.

### Changing the schema

Additive changes are statements appended to `schemaStatements`. A destructive
change needs its own versioned statement and a release note telling operators to
run it with `wrangler d1 execute --remote` before the deploy; the boot path must
never drop a column.

## Free-tier budget

| Resource | Free | This service's usage |
| --- | --- | --- |
| D1 rows written | 100k/day | ~2 rows per message plus 1 count update |
| D1 rows read | 5M/day | 1 per listed row |
| D1 storage | 5 GB | metadata only (no text) |
| R2 storage | 10 GB | message text |
| R2 Class A (writes) | 1M/month | one per message |
| R2 egress | free | reads go through this service |

R2 has no egress fee, which is why bodies live there and not in D1. The D1 write
budget (~33k messages/day) is the first ceiling a busy account can reach.

## Pre-deploy smoke test

Run this against a scratch D1 database and a scratch bucket before pointing a
desktop at the service. It is the only way to know the SQL and the SigV4 signer
work against the live APIs; the unit tests cannot.

```bash
export SYNC_TOKEN_SECRET=smoke-secret
export SYNC_INDEX_BACKEND=d1 SYNC_BODIES_BACKEND=r2
export CLOUDFLARE_ACCOUNT_ID=… CLOUDFLARE_API_TOKEN=… D1_DATABASE_ID=…
export R2_BUCKET=meliora-sync-smoke R2_ACCESS_KEY_ID=… R2_SECRET_ACCESS_KEY=…
go run . &
TOKEN=$(go run ./tools/mint -user smoke -secret "$SYNC_TOKEN_SECRET" -ttl 30m)

curl -fsS localhost:8080/readyz
curl -fsS -X PUT localhost:8080/v1/conversations/smoke-1 \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"title":"smoke"}' | grep smoke-1
curl -fsS -X PUT localhost:8080/v1/conversations/smoke-1/messages/smoke-1 \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"role":"user","body":"hello"}' | grep body_sha256
curl -fsS "localhost:8080/v1/messages/smoke-1?include_body=true" \
  -H "Authorization: Bearer $TOKEN" | grep hello
curl -fsS -X DELETE localhost:8080/v1/conversations/smoke-1 \
  -H "Authorization: Bearer $TOKEN" | grep bodies_deleted
```

The delete must report `bodies_deleted: 1`. If it reports `0`, the R2 delete is
failing (check the bucket token) and orphan bodies are accumulating.

## Failure modes

| Symptom | Meaning | Action |
| --- | --- | --- |
| `/readyz` 503 `index: unreachable` | D1: bad account/database id, token without D1: Edit, or Cloudflare outage | `curl` the D1 HTTP API directly with the same token |
| `/readyz` 503 `bodies: unreachable` | R2 endpoint, bucket or key pair | check `R2_ENDPOINT` matches the account and the token is scoped to the bucket |
| `502 storage_failure` writing a message | the body was written, the index refused, body cleaned up | retry; the client's upsert makes it safe |
| `409 conflict` | the id belongs to another account | expected if ids are shared between accounts; ids should be per-account |
| Bodies exist but lists are empty | `user_id` mismatch between tokens and writes | check that the authority's token `sub` is stable per account |
| `message_count` drifting | a partial message write | it self-heals on the next write or delete |

## Rotation

1. Deploy `SYNC_TOKEN_SECRET_PREVIOUS=<old>` and the new `SYNC_TOKEN_SECRET` to
   this service.
2. Switch the authority to mint with the new secret.
3. Remove the previous value after the longest token TTL has passed
   (`SYNC_TOKEN_SKEW` plus the authority's chosen `ttl`, typically 1 hour).

## Data deletion

Deleting an account's data: delete their conversations through the API (which
removes bodies), then
`wrangler d1 execute meliora-sync --remote --command "DELETE FROM sync_conversations WHERE user_id = '…'"`.
Deleting a user's `sync_messages` rows alone leaves their bodies in R2; delete
`u/<user>/` in the bucket (the dashboard or `wrangler r2 object delete`).
