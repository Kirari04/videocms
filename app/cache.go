package app

import (
	"sync"
	"time"
)

// Cache holds short-lived account summaries and preparation estimates.
// A bounded map avoids background timers and unbounded stale entries.
type Cache struct {
	mu    sync.Mutex
	items map[string]cacheEntry
}
type cacheEntry struct {
	value   any
	expires time.Time
}

func (c *Cache) Get(key string) (any, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.items[key]
	if !ok || !time.Now().Before(entry.expires) {
		delete(c.items, key)
		return nil, false
	}
	return entry.value, true
}
func (c *Cache) Set(key string, value any, ttl time.Duration) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil {
		c.items = make(map[string]cacheEntry)
	}
	if len(c.items) >= 4096 {
		clear(c.items)
	}
	c.items[key] = cacheEntry{value, time.Now().Add(ttl)}
}
func (c *Cache) Delete(key string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.items, key)
}
