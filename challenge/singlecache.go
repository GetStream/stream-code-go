package challenge

import (
	"context"
	"sync"
	"time"
)

type entry struct {
	value     string
	expiresAt time.Time
	hits      int
}

// SingleCache caches values by key with a TTL and should coalesce concurrent
// loads for the same key.
//
// Requirements:
//  1. Safe for concurrent use under `go test -race`.
//  2. Concurrent GetOrLoad calls for the same key trigger loader only once.
//  3. Concurrent GetOrLoad calls for different keys run in parallel (do not
//     hold a global lock while loader executes).
//  4. If one waiting caller cancels its context, that caller returns ctx.Err(),
//     while other callers waiting on the same key still receive the result.
//  5. Failed loads are not cached; expired entries are reloaded.
type SingleCache struct {
	mu    sync.Mutex
	ttl   time.Duration
	items map[string]*entry
}

// NewSingleCache creates a cache whose entries live for ttl.
func NewSingleCache(ttl time.Duration) *SingleCache {
	return &SingleCache{
		ttl:   ttl,
		items: make(map[string]*entry),
	}
}

// GetOrLoad returns the cached value for key or invokes loader to populate it.
func (c *SingleCache) GetOrLoad(ctx context.Context, key string, loader func(context.Context) (string, error)) (string, error) {
	c.mu.Lock()
	e, ok := c.items[key]
	c.mu.Unlock()

	if ok && time.Now().Before(e.expiresAt) {
		e.hits++
		return e.value, nil
	}

	val, err := loader(ctx)
	if err != nil {
		return "", err
	}

	c.mu.Lock()
	c.items[key] = &entry{
		value:     val,
		expiresAt: time.Now().Add(c.ttl),
		hits:      1,
	}
	c.mu.Unlock()

	return val, nil
}
