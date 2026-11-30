# Working rules

Commands live in `README.md`. These are the rules a change is checked against.

## The account boundary is the token

- **Read the user id from `sub` and nowhere else.** A handler that accepts a
  `user_id` field, a query parameter or an `X-User` header is an open mailbox,
  even if it "only reads".
- **Every store method takes a user id and filters by it.** The index interface
  has no "get by id only" method on purpose; do not add one for convenience.
- **A cross-account id is `409`, not `404`.** The caller sent an id it does not
  own, and silently treating that as "not found" hides a client bug that would
  otherwise merge two accounts' histories.

## Bodies and rows move together

- **Body first, index second.** A row must never exist without its body. If the
  index write fails, delete the body again and report the failure.
- **Delete row first, body second.** An orphan blob is invisible and cheap; a
  dangling row is a read that fails for the user.
- **Body keys are deterministic.** Same conversation, same message, same key: a
  retried upload overwrites instead of duplicating.
- **Never log a body.** Ids, sizes and digests are fine; text is the user's.

## Storage contracts

- **D1 is SQL, not an ORM.** Statements are explicit, parameters are bound, and
  timestamps are RFC 3339 UTC so string order is time order. A new query with
  `datetime()` or a local timezone is a paging bug.
- **Schema changes are additive.** Append to `schemaStatements`; a destructive
  change needs its own versioned statement and a release note. The boot path must
  not drop anything.
- **R2 has no public route.** No presigned URLs, no public bucket, no CDN.
- **SigV4 is hand-written and tested.** If it changes, the published AWS vector
  in `internal/bodies/sigv4_test.go` is the gate. Do not "simplify" canonical
  encoding: S3 rejects it and the failure looks like a credential error.

## This service is optional

The authority decides whether an account syncs by minting a token or not. Do not
add an entitlement check here, and do not add a route that skips the token "for
health checks" beyond `/healthz` and `/readyz`.

## Tests

- Handler tests run against the memory stores; they must prove isolation,
  idempotent retries and the delete cascade, not just the happy path.
- Any change to the token format needs a tamper test and an expiry test.
- No test may reach the network. D1 and R2 are verified by the smoke test in
  `docs/OPERATIONS.md`, and the README says which is which.
