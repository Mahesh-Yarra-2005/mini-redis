package cache

import "fmt"

// test-only: compiled only by go test, visible to cache_test.
// CheckInvariants verifies list, data and expiring agree.
func (c *LRUCache) CheckInvariants() error {
	c.mu.RLock()
	defer c.mu.RUnlock()

	if c.size != len(c.data) {
		return fmt.Errorf("size %d, but data has %d keys", c.size, len(c.data))
	}
	if c.size > c.capacity {
		return fmt.Errorf("size %d exceeds capacity %d", c.size, c.capacity)
	}
	listLen := 0
	for n := c.head.next; n != c.tail; n = n.next {
		listLen++
		if c.data[n.key] != n {
			return fmt.Errorf("list node %q not in data", n.key)
		}
		if n.next.prev != n {
			return fmt.Errorf("broken back link after %q", n.key)
		}
	}
	if listLen != c.size {
		return fmt.Errorf("list has %d nodes, size is %d", listLen, c.size)
	}
	ttlKeys := 0
	for k, n := range c.data {
		if n.expireAt == 0 {
			continue
		}
		ttlKeys++
		if n.expIdx < 0 || n.expIdx >= len(c.expiring) || c.expiring[n.expIdx] != n {
			return fmt.Errorf("key %q has TTL but expiring[%d] is not it", k, n.expIdx)
		}
	}
	if ttlKeys != len(c.expiring) {
		return fmt.Errorf("%d keys have a TTL, expiring holds %d", ttlKeys, len(c.expiring))
	}
	return nil
}

// Len counts stored entries, dead ones included (no lazy delete).
func (c *LRUCache) Len() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.size
}

// ExpireCycle runs one sweeper tick without a ticker.
func (c *LRUCache) ExpireCycle() int {
	return c.expireCycle()
}

// FNV1a exposes the routing hash for test vectors.
var FNV1a = fnv1a

// ShardOf reports which shard owns key.
func (s *Sharded) ShardOf(key string) int {
	return int(fnv1a(key) % uint64(len(s.shards)))
}

// NumShards and ShardCapacities expose the layout.
func (s *Sharded) NumShards() int { return len(s.shards) }

func (s *Sharded) ShardCapacities() []int {
	out := make([]int, len(s.shards))
	for i, sh := range s.shards {
		out[i] = sh.capacity
	}
	return out
}

// CheckInvariants checks every shard.
func (s *Sharded) CheckInvariants() error {
	for i, sh := range s.shards {
		if err := sh.CheckInvariants(); err != nil {
			return fmt.Errorf("shard %d: %w", i, err)
		}
	}
	return nil
}

// Len sums entries over shards, dead ones included.
func (s *Sharded) Len() int {
	n := 0
	for _, sh := range s.shards {
		n += sh.Len()
	}
	return n
}
