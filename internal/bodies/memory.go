package bodies

import (
	"context"
	"sync"
)

// Memory keeps bodies in process memory. Development and tests only: a restart
// loses every body, which is exactly the kind of silent loss a production
// deployment must not have.
type Memory struct {
	mu      sync.RWMutex
	objects map[string][]byte
}

// NewMemory builds an empty body store.
func NewMemory() *Memory {
	return &Memory{objects: make(map[string][]byte)}
}

// Put writes one object.
func (m *Memory) Put(ctx context.Context, key string, data []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	copied := make([]byte, len(data))
	copy(copied, data)
	m.objects[key] = copied
	return nil
}

// Get reads one object.
func (m *Memory) Get(ctx context.Context, key string) ([]byte, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	data, ok := m.objects[key]
	if !ok {
		return nil, ErrNotFound
	}
	copied := make([]byte, len(data))
	copy(copied, data)
	return copied, nil
}

// Delete removes one object.
func (m *Memory) Delete(ctx context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objects, key)
	return nil
}

// Ping always succeeds.
func (m *Memory) Ping(context.Context) error { return nil }

// Close does nothing.
func (m *Memory) Close() error { return nil }
