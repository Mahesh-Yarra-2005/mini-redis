package cache

import (
	"fmt"
	"sync"
	"time"
)

type Node struct {
	key      string
	value    string
	expireAt int64 // unix ms; 0 = never
	prev     *Node
	next     *Node
}
type LRUCache struct {
	mu       sync.RWMutex
	capacity int
	size     int
	data     map[string]*Node
	expires  map[string]*Node // only keys with TTL; sweeper samples it
	head     *Node
	tail     *Node
	now      func() time.Time
}

// Option configures a cache at construction.
type Option func(*LRUCache)

// WithClock replaces time.Now; tests pass a fake clock.
func WithClock(now func() time.Time) Option {
	return func(c *LRUCache) { c.now = now }
}

// below is the constructor for above struct
func NewLRUCache(capacity int, opts ...Option) *LRUCache {
	// cap < 1: evict on empty list unlinks dummy head
	if capacity < 1 {
		panic(fmt.Sprintf("cache: capacity must be at least 1, got %d", capacity))
	}
	head := &Node{}
	tail := &Node{}
	head.next = tail
	tail.prev = head

	c := &LRUCache{
		capacity: capacity,
		size:     0,
		data:     make(map[string]*Node),
		expires:  make(map[string]*Node),
		head:     head,
		tail:     tail,
		now:      time.Now,
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// (->insertion) head - node - node - tail (<- deletion)
// both head and tail are dummy nodes
// (all nodes remain inside them -> no overhead of dealing first node/last node edge cases)
func (c *LRUCache) addNode(node *Node) {
	after := c.head.next
	c.head.next = node
	node.prev = c.head

	node.next = after
	after.prev = node
}

func (c *LRUCache) deleteNode(node *Node) {
	before := node.prev
	after := node.next

	before.next = after
	after.prev = before

	node.prev = nil
	node.next = nil
	// no references, go's GC will automatically clear it.
}

// remove drops node from list, data and expires.
// Every deletion path goes here: maps never disagree.
func (c *LRUCache) remove(node *Node) {
	c.deleteNode(node)
	delete(c.data, node.key)
	delete(c.expires, node.key)
	c.size--
}

// setExpiry keeps node and expires index in sync.
// Map touched only on change: plain Set skips it.
func (c *LRUCache) setExpiry(node *Node, expireAt int64) {
	if expireAt == node.expireAt {
		return
	}
	node.expireAt = expireAt
	if expireAt == 0 {
		delete(c.expires, node.key)
	} else {
		c.expires[node.key] = node
	}
}

// pastDue: dead once clock passes expireAt, as in Redis.
// Callers check expireAt != 0 first: no clock read, no call.
func (c *LRUCache) pastDue(expireAt int64) bool {
	return c.now().UnixMilli() > expireAt
}

// lookup returns a live node; a dead one is removed (lazy expiry).
// Kept tiny so it inlines; TTL keys take the slow path.
func (c *LRUCache) lookup(key string) (*Node, bool) {
	node, exists := c.data[key]
	if !exists || node.expireAt == 0 {
		return node, exists
	}
	return c.lookupExpiring(node)
}

func (c *LRUCache) lookupExpiring(node *Node) (*Node, bool) {
	if c.pastDue(node.expireAt) {
		c.remove(node)
		return nil, false
	}
	return node, true
}

func (c *LRUCache) touch(node *Node) {
	c.deleteNode(node)
	c.addNode(node)
}

func (c *LRUCache) Get(key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	// hot path: lookup inlined by hand, too big for compiler
	node, exists := c.data[key]
	if exists && node.expireAt != 0 {
		node, exists = c.lookupExpiring(node)
	}
	if !exists {
		return "", false
	}

	c.touch(node)

	return node.value, true
}

// Set stores key with no expiry, clearing any old TTL.
func (c *LRUCache) Set(key string, value string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.set(key, value, 0)
}

// SetWithExpiry stores key until at. A past at stores nothing
// and removes any existing key.
func (c *LRUCache) SetWithExpiry(key, value string, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.set(key, value, at.UnixMilli())
}

func (c *LRUCache) set(key, value string, expireAt int64) {
	// already dead: storing it could evict a live key
	if expireAt != 0 && c.pastDue(expireAt) {
		if node, exists := c.data[key]; exists {
			c.remove(node)
		}
		return
	}

	if node, exists := c.data[key]; exists {
		node.value = value
		c.setExpiry(node, expireAt)
		c.touch(node)
		return
	}

	if c.size >= c.capacity {
		c.remove(c.tail.prev)
	}
	newNode := &Node{key: key, value: value}
	c.addNode(newNode)
	c.data[key] = newNode
	c.size++
	c.setExpiry(newNode, expireAt)
}

func (c *LRUCache) Del(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	node, exists := c.lookup(key)
	if !exists {
		return false
	}

	c.remove(node)

	return true
}

// Expire sets key's expiry to at; false if no such key.
// A past at deletes the key now and still returns true.
func (c *LRUCache) Expire(key string, at time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	node, exists := c.lookup(key)
	if !exists {
		return false
	}
	expireAt := at.UnixMilli()
	if c.pastDue(expireAt) {
		c.remove(node)
		return true
	}
	c.setExpiry(node, expireAt)
	c.touch(node)
	return true
}

// Persist removes key's TTL; false if no key or no TTL.
func (c *LRUCache) Persist(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	node, exists := c.lookup(key)
	if !exists || node.expireAt == 0 {
		return false
	}
	c.setExpiry(node, 0)
	c.touch(node)
	return true
}

// ExpireTime returns when key dies; zero time if never.
// Look only: recency unchanged. Write lock: may lazily delete.
func (c *LRUCache) ExpireTime(key string) (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	node, exists := c.lookup(key)
	if !exists {
		return time.Time{}, false
	}
	if node.expireAt == 0 {
		return time.Time{}, true
	}
	return time.UnixMilli(node.expireAt), true
}

// Each calls fn per entry, least recently used first.
// Holds read lock: fn must not call back into the cache.
func (c *LRUCache) Each(fn func(key, value string)) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	for curr := c.tail.prev; curr != c.head; curr = curr.prev {
		// read lock: can't delete dead keys, only skip
		if curr.expireAt != 0 && c.pastDue(curr.expireAt) {
			continue
		}
		fn(curr.key, curr.value)
	}
}

// Now is the cache's clock; server uses it so TTLs share one time source.
func (c *LRUCache) Now() time.Time {
	return c.now()
}
