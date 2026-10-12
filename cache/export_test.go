package cache

import "fmt"

// test-only: compiled only by go test, visible to cache_test.
// CheckInvariants verifies list, data and expires agree.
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
	for k, n := range c.data {
		if _, inExpires := c.expires[k]; inExpires != (n.expireAt != 0) {
			return fmt.Errorf("key %q: expireAt %d but in expires = %v", k, n.expireAt, inExpires)
		}
	}
	for k, n := range c.expires {
		if c.data[k] != n {
			return fmt.Errorf("expires has %q, data does not", k)
		}
	}
	return nil
}
