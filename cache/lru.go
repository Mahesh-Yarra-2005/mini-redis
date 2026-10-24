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
	expIdx   int   // slot in expiring; valid only if expireAt != 0
	prev     *Node
	next     *Node
}
type LRUCache struct {
	mu       sync.RWMutex
	capacity int
	size     int
	data     map[string]*Node
	expiring []*Node // only keys with TTL; sweeper scans it
	cursor   int     // sweeper resumes here next round
	head     *Node
	tail     *Node
	now      func() time.Time
	logger   func(Change) // nil while loading: replay never re-logs
}

// Change is one key's full new state, for the append-only log.
// Emitted under the cache lock: log order = apply order.
type Change struct {
	Key, Value string
	ExpireAt   time.Time // zero if no TTL
	Deleted    bool
}

// SetLogger installs fn to receive every change. Call once, after
// loading. fn runs under the cache lock: must be fast, no cache calls.
func (c *LRUCache) SetLogger(fn func(Change)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.logger = fn
}

// logSet records node's whole state: value and expiry together.
func (c *LRUCache) logSet(node *Node) {
	if c.logger == nil {
		return
	}
	ch := Change{Key: node.key, Value: node.value}
	if node.expireAt != 0 {
		ch.ExpireAt = time.UnixMilli(node.expireAt)
	}
	c.logger(ch)
}

func (c *LRUCache) logDel(key string) {
	if c.logger != nil {
		c.logger(Change{Key: key, Deleted: true})
	}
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

// remove drops node from list, data and expiring.
// Every deletion path goes here: structures never disagree.
func (c *LRUCache) remove(node *Node) {
	c.deleteNode(node)
	delete(c.data, node.key)
	if node.expireAt != 0 {
		c.unindex(node)
	}
	c.size--
}

// setExpiry keeps node and expiring index in sync.
// Index touched only on change: plain Set skips it.
func (c *LRUCache) setExpiry(node *Node, expireAt int64) {
	switch {
	case expireAt == node.expireAt:
		return
	case node.expireAt == 0: // gains a TTL
		node.expIdx = len(c.expiring)
		c.expiring = append(c.expiring, node)
	case expireAt == 0: // loses its TTL
		c.unindex(node)
	}
	node.expireAt = expireAt
}

// unindex removes node from expiring in O(1):
// last element fills its slot.
func (c *LRUCache) unindex(node *Node) {
	last := len(c.expiring) - 1
	moved := c.expiring[last]
	c.expiring[node.expIdx] = moved
	moved.expIdx = node.expIdx
	c.expiring[last] = nil // drop ref so GC can free node
	c.expiring = c.expiring[:last]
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
			c.logDel(key)
		}
		return
	}

	if node, exists := c.data[key]; exists {
		node.value = value
		c.setExpiry(node, expireAt)
		c.touch(node)
		c.logSet(node)
		return
	}

	if c.size >= c.capacity {
		// eviction logged too, else replay keeps a key we dropped
		lru := c.tail.prev
		c.remove(lru)
		c.logDel(lru.key)
	}
	newNode := &Node{key: key, value: value}
	c.addNode(newNode)
	c.data[key] = newNode
	c.size++
	c.setExpiry(newNode, expireAt)
	c.logSet(newNode)
}

func (c *LRUCache) Del(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	node, exists := c.lookup(key)
	if !exists {
		return false
	}

	c.remove(node)
	c.logDel(key)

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
		c.logDel(key)
		return true
	}
	c.setExpiry(node, expireAt)
	c.touch(node)
	c.logSet(node)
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
	c.logSet(node)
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

// Entry is one live key, copied out of the cache.
type Entry struct {
	Key, Value string
	ExpireAt   time.Time // zero if no TTL
}

// Entries copies live keys, least recently used first.
// Strings immutable: copy shares bytes, only headers duplicated.
// Caller does slow I/O on the copy, lock already released.
func (c *LRUCache) Entries() []Entry {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.entriesLocked()
}

// Exclusive runs fn on a copy of live keys while blocking every cache
// operation, reads included: no change can slip in until fn returns.
// fn must not call the cache.
func (c *LRUCache) Exclusive(fn func([]Entry) error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return fn(c.entriesLocked())
}

func (c *LRUCache) entriesLocked() []Entry {
	out := make([]Entry, 0, c.size)
	for curr := c.tail.prev; curr != c.head; curr = curr.prev {
		e := Entry{Key: curr.key, Value: curr.value}
		if curr.expireAt != 0 {
			// read lock: can't delete dead keys, only skip
			if c.pastDue(curr.expireAt) {
				continue
			}
			e.ExpireAt = time.UnixMilli(curr.expireAt)
		}
		out = append(out, e)
	}
	return out
}

// Now is the cache's clock; server uses it so TTLs share one time source.
func (c *LRUCache) Now() time.Time {
	return c.now()
}

// KeyCount returns the number of keys stored in this cache.
func (c *LRUCache) KeyCount() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.size
}
