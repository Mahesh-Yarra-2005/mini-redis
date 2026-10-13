package cache

import (
	"context"
	"time"
)

// Redis's active expiry parameters
const (
	expirySample    = 20 // keys checked per round
	expiryMaxRounds = 16 // cap per tick: lock never held long
)

// DeleteExpired checks up to sample keys that have a TTL and
// deletes dead ones. One lock hold per call.
// Cursor scan, as Redis 6+: resumes where last round stopped,
// so every key is checked once per pass.
func (c *LRUCache) DeleteExpired(sample int) (deleted, sampled int) {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := c.now().UnixMilli() // one clock read per round
	sample = min(sample, len(c.expiring))
	for sampled < sample && len(c.expiring) > 0 {
		if c.cursor >= len(c.expiring) {
			c.cursor = 0 // pass done: wrap
		}
		node := c.expiring[c.cursor]
		sampled++
		if now > node.expireAt {
			// last element moves into cursor slot: check it next, no advance
			c.remove(node)
			deleted++
		} else {
			c.cursor++
		}
	}
	return deleted, sampled
}

// expireCycle is one tick: repeat while >25% of sample was dead.
// Mostly dead -> likely more; mostly live -> stop, save CPU.
func (c *LRUCache) expireCycle() (total int) {
	for range expiryMaxRounds {
		deleted, sampled := c.DeleteExpired(expirySample)
		total += deleted
		if sampled == 0 || deleted*4 <= sampled {
			break
		}
	}
	return total
}

// RunExpiry sweeps dead keys every interval until ctx is cancelled.
// Run as a goroutine; Redis uses 100ms (10 times a second).
func (c *LRUCache) RunExpiry(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.expireCycle()
		}
	}
}
