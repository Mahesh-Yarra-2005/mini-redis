package cache

import (
	"fmt"
	"sync"
)

type Node struct {
	key   string
	value string
	prev  *Node
	next  *Node
}
type LRUCache struct {
	mu       sync.RWMutex
	capacity int
	size     int
	data     map[string]*Node
	head     *Node
	tail     *Node
}

// below is the constructor for above struct
func NewLRUCache(capacity int) *LRUCache {
	// cap < 1: evict on empty list unlinks dummy head
	if capacity < 1 {
		panic(fmt.Sprintf("cache: capacity must be at least 1, got %d", capacity))
	}
	head := &Node{}
	tail := &Node{}
	head.next = tail
	tail.prev = head

	return &LRUCache{
		capacity: capacity,
		size:     0,
		data:     make(map[string]*Node),
		head:     head,
		tail:     tail,
	}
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

func (c *LRUCache) Get(key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	node, exists := c.data[key]
	if !exists {
		return "", false
	}

	c.deleteNode(node)
	c.addNode(node)

	return node.value, true
}

func (c *LRUCache) Set(key string, value string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if node, exists := c.data[key]; exists {
		node.value = value
		c.deleteNode(node)
		c.addNode(node)
		return
	}

	if c.size >= c.capacity {
		lru := c.tail.prev
		delete(c.data, lru.key)
		c.deleteNode(lru)
		c.size--
	}
	newNode := &Node{key: key, value: value}
	c.addNode(newNode)
	c.data[key] = newNode
	c.size++
}

func (c *LRUCache) Del(key string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	node, exists := c.data[key]
	if !exists {
		return false
	}

	c.deleteNode(node)
	delete(c.data, key)
	c.size--

	return true
}

// Each calls fn per entry, least recently used first.
// Holds read lock: fn must not call back into the cache.
func (c *LRUCache) Each(fn func(key, value string)) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	for curr := c.tail.prev; curr != c.head; curr = curr.prev {
		fn(curr.key, curr.value)
	}
}
