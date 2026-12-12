package main

import (
	"context"
	"crypto/sha256"
	"sync"
	"time"
)

// Cache rendered outline pages only. Hash the bytes already validated for
// parsing, so even same-size edits with identical mtimes miss the cache.
type outlineKey struct {
	digest       [32]byte
	ext          string
	start, limit int
}
type outlineCache struct {
	mu    sync.Mutex
	pages map[outlineKey]string
}

func (c *outlineCache) get(key outlineKey) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, ok := c.pages[key]
	return s, ok
}
func (c *outlineCache) put(key outlineKey, s string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pages == nil {
		c.pages = make(map[outlineKey]string)
	}
	if len(c.pages) >= 64 {
		for k := range c.pages {
			delete(c.pages, k)
			break
		}
	}
	c.pages[key] = s
}
func (w *workspace) cachedOutline(ctx context.Context, n, ext string, data []byte, p *page) (string, error) {
	started := time.Now()
	key := outlineKey{sha256.Sum256(data), ext, p.start, p.limit}
	if out, ok := w.outlines.get(key); ok {
		w.stats.record("outline_cache_hit", started, 0, nil)
		return out, nil
	}
	out, err := renderOutline(ctx, n, ext, data, p)
	if err == nil {
		w.outlines.put(key, out)
	}
	return out, err
}
