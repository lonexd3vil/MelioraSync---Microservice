# Meliora Sync

Chat history storage split off the authority: **metadata in Cloudflare D1,
message bodies in R2**. The desktop's local database stays the first copy, and
this service is the second one — the reason a new machine can open a
conversation it never had.

```
Go 1.27 · no third-party dependencies · D1 HTTP API · S3-compatible R2
```

This is the riskiest split in the migration plan, so it is built to be
**optional**: the authority mints sync tokens only when it wants this service to
answer, and a deployment without it is a working deployment.

---

## What it is responsible for

| Owns | Where | Notes |
| --- | --- | --- |
| Conversation metadata | D1 `sync_conversations` | title, model, archived flag, metadata, counts |
| Message metadata | D1 `sync_messages` | role, seq, body key, size, sha256, timestamps |
| Message bodies | R2 `u/<user>/c/<conversation>/m/<message>` | text only; no attachments |
| Account footprint | `GET /v1/sync/status` | conversations, messages, bytes |

**Not** its job: deciding whether an account may sync (that is entitlements on
the authority, enforced before a token is minted), key management, or being the
only copy of anything. Losing the entire D1 database and R2 bucket costs the
history that had been uploaded; it does not corrupt a local conversation.

## How it functions

```
Desktop ──(1) sync token from Cloud Run ──▶ Cloud Run (authority)
   │
   └──(2) PUT /v1/conversations/… ────────▶ Meliora Sync ──▶ D1 (metadata)
                                          └──────────────▶ R2 (body)
```

1. The authority verifies the account and its plan, then mints a short-lived
   token: `msync1.<base64url claims>.<hex HMAC>`. The token names the user and
   an expiry. There is no user id anywhere else in a request.
2. Writes are upserts keyed by the client's ids, which makes a retried upload
   after a dropped connection idempotent: the same conversation, message and
   body key.
3. A message write goes **body first, index second**. If the index refuses, the
   body is deleted again, so a row never points at text that is not there.
4. Reads page by `since` (RFC 3339, on `updated_at`) and `limit`. The body is
   only fetched when `include_body=true` is asked for.
5. Deletes remove index rows first and bodies second. An orphan blob is cheaper
   than a row that a reader cannot open; the reverse leak is the one that shows
   up as an error.

## Quick start

```bash
cd "MelioraSync [microservice]"
SYNC_INDEX_BACKEND=memory SYNC_BODIES_BACKEND=memory \
SYNC_TOKEN_SECRET=dev-secret go run .
```

```bash
curl -s localhost:8080/healthz
curl -s localhost:8080/readyz
```

Mint a development token (this is exactly what the authority does):

```bash
TOKEN=$(go run ./tools/mint -user user-1 -secret dev-secret -ttl 1h)
curl -s -X PUT localhost:8080/v1/conversations/conv-1 \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"title":"First conversation"}'

curl -s -X PUT localhost:8080/v1/conversations/conv-1/messages/msg-1 \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"role":"user","seq":1,"body":"hello"}'

curl -s "localhost:8080/v1/messages/msg-1?include_body=true" \
  -H "Authorization: Bearer $TOKEN"
```

## Configuration

Full list in [`.env.example`](.env.example). The variables that matter:

| Variable | Default | Meaning |
| --- | --- | --- |
| `SYNC_TOKEN_SECRET` | — | verifies sync tokens; required outside `ENV=development` |
| `SYNC_TOKEN_SECRET_PREVIOUS` | — | accepted during a rotation |
| `SYNC_TOKEN_SKEW` | `2m` | clock tolerance for `exp` |
| `SYNC_INDEX_BACKEND` | `d1` | `d1` or `memory` |
| `CLOUDFLARE_ACCOUNT_ID` | — | required for `d1` |
| `CLOUDFLARE_API_TOKEN` | — | needs **D1: Edit** on the one database, nothing else |
| `D1_DATABASE_ID` | — | required for `d1` |
| `SYNC_BODIES_BACKEND` | `r2` | `r2` or `memory` |
| `R2_ENDPOINT` | `https://<account>.r2.cloudflarestorage.com` | S3 endpoint |
| `R2_BUCKET` | — | required for `r2` |
| `R2_ACCESS_KEY_ID` / `R2_SECRET_ACCESS_KEY` | — | an R2 API token scoped to that bucket |
| `R2_REGION` | `auto` | R2's S3 region name |
| `SYNC_MAX_BODY_BYTES` | `1048576` | one message's text ceiling |
| `SYNC_PAGE_SIZE` / `SYNC_PAGE_SIZE_MAX` | `50` / `200` | list defaults |
| `SYNC_MAX_TITLE_BYTES` | `200` | conversation title ceiling |
| `PORT` / `HOST` | `8080` / `0.0.0.0` | listen address |
| `ENV` / `LOG_LEVEL` | `development` / `info` | logs and boot checks |

## Deployment

### Schema first

The service applies its own schema at boot (`CREATE TABLE IF NOT EXISTS`), so
there is no migration step to forget. Creating the database is manual and
deliberate:

```bash
# One time: create the database and keep the id it prints.
npx wrangler d1 create meliora-sync
npx wrangler d1 create meliora-sync-preview   # optional, for a preview env
```

### Cloud Run

```bash
gcloud builds submit --tag REGION-docker.pkg.dev/PROJECT/meliora/sync:v1 \
  "MelioraSync [microservice]"

gcloud run deploy meliora-sync \
  --image REGION-docker.pkg.dev/PROJECT/meliora/sync:v1 \
  --region REGION \
  --set-env-vars SYNC_INDEX_BACKEND=d1,SYNC_BODIES_BACKEND=r2,CLOUDFLARE_ACCOUNT_ID=…,D1_DATABASE_ID=…,R2_BUCKET=…,ENV=production \
  --set-secrets SYNC_TOKEN_SECRET=sync-token:latest,CLOUDFLARE_API_TOKEN=cf-d1-token:latest,R2_ACCESS_KEY_ID=r2-key:latest,R2_SECRET_ACCESS_KEY=r2-secret:latest \
  --min-instances 0 --max-instances 3 --concurrency 20
```

`deploy/cloudrun.service.yaml` is the same service declaratively.

### How **not** to deploy

- **Do not deploy with `memory` backends.** Message text is lost on every
  restart, and the service only warns.
- **Do not give the Cloudflare API token account-wide "Workers" or "R2" write
  permissions.** It needs D1: Edit on one database. Anything more is a token
  that can delete your buckets if this service is compromised.
- **Do not use a public R2 bucket.** Bodies are private message text. The
  service reads them with its own credentials; the bucket must have no public
  route.
- **Do not enable R2's "public development URL"** for this bucket, and do not
  put bodies behind a CDN.
- **Do not trust a user id from a body or query.** Every account boundary here
  is the token's `sub`; a handler that reads a `user_id` field is an open
  mailbox.
- **Do not skip the authority.** Sync tokens must be minted only for accounts
  whose plan includes sync; this service cannot tell a free account from a paid
  one and must not be reachable without a token.
- **Do not point two deployments at the same D1 database with different
  secrets.** Tokens are the only per-deployment boundary; sharing the database
  means sharing users.

## Development

```bash
make test      # go test ./...
make check     # gofmt, go vet, tests
make run       # memory index + memory bodies, dev secret
make docker
```

The tests cover the token format (round-trip, tamper, expiry, scope, rotation),
the handlers against both memory stores (round trip, per-account isolation,
cross-account conflict, delete cascade, pagination, size limits), and SigV4
against AWS's published example signature.

## What is verified, and what is not

- **Verified here:** the handler contract, the token format, the SigV4 signer
  (published test vector), and the memory stores.
- **Not verified here:** a live D1 database and a live R2 bucket. The SQL and the
  S3 calls are exercised only against the documented APIs. Run the smoke test in
  [`docs/OPERATIONS.md`](docs/OPERATIONS.md) against a scratch D1/R2 before
  pointing a desktop at it.
