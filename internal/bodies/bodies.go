// Package bodies stores message text in R2 and nothing else.
//
// A body is opaque bytes with a key the index chooses. There is no listing, no
// metadata and no search here: those questions belong to D1, and keeping them
// out of the object store is what makes one R2 bucket safe to share.
package bodies

import (
	"context"
	"errors"
)

// ErrNotFound means the object is not in the bucket.
var ErrNotFound = errors.New("body not found")

// Store is the body contract.
type Store interface {
	// Put writes one object. Writing the same key twice replaces it, which is
	// what makes a retried upload idempotent.
	Put(ctx context.Context, key string, data []byte) error
	// Get reads one object.
	Get(ctx context.Context, key string) ([]byte, error)
	// Delete removes one object. A missing object is not an error: the caller
	// is deleting a message and does not care whether the blob was already
	// gone.
	Delete(ctx context.Context, key string) error
	// Ping proves the bucket is reachable and writable-looking (it reads
	// bucket metadata, not an object).
	Ping(ctx context.Context) error
	Close() error
}
