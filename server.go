package main

import (
	"fmt"
	"net"
	"strings"
	"sync"
)

const defaultCapacity = 100

type Node struct{
	key string
	value string
	prev *Node
	next *Node 
}
type LRUCache struct{
	mu  sync.RWMutex
	capacity int
	size int 
	data map[string]*Node
	head *Node 
	tail *Node 
}
// below is the constructor for above struct
func NewLRUCache(capacity int) *LRUCache {
	head := &Node{}
	tail := &Node{}
	head.next = tail
	tail.prev = head

	return &LRUCache{
		capacity: capacity,
		size : 0, 
		data : make(map[string]*Node),
		head : head,
		tail : tail,
	}
}
// (->insertion) head - node - node - tail (<- deletion)
// both head and tail are dummy nodes 
// (all nodes remain inside them -> no overhead of dealing first node/last node edge cases)
func (c *LRUCache) addNode (node *Node){
	after := c.head.next
	c.head.next = node
	node.prev = c.head

	node.next = after
	after.prev = node 
}

func (c *LRUCache)  deleteNode (node *Node){
	before := node.prev 
	after:= node.next 

	before.next = after
	after.prev = before 
}

func (c *LRUCache)  Get(key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	node, exists := c.data[key]
	if !exists{
		return "", false 
	}

	c.deleteNode(node)
	c.addNode(node)

	return node.value, true 
}

func (c *LRUCache) Put(key string, value string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if node, exists := c.data[key]; exists{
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
	 if( !exists ){
		return false
	 }

	 c.deleteNode(node)
	 delete(c.data, key)
	 c.size--

	 return true
}

var cacheObj *LRUCache = NewLRUCache(defaultCapacity) 

func main() {
	fmt.Println("TS : Starting the Redis-lite")

	listener, err := net.Listen("tcp", ":8080")
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("TS : Listening on port 8080...")
	fmt.Println("TS : Waiting for the client..")

	for {
		conn, err := listener.Accept()
		if err != nil {
			fmt.Println(err)
			continue;
		}
		fmt.Println("TS : Client connected..")
		go serveClient(conn)
	}
}

// readCommand only knows about the socket.
// Its job: Read -> convert to string -> trim -> return.
func readCommand(conn net.Conn) (string, error) {
	buffer := make([]byte, 1024)
	n, err := conn.Read(buffer)
	if err != nil {
		fmt.Println(err)
		return "", err
	}
	cmd := strings.TrimSpace(string(buffer[:n]))
	fmt.Println(cmd)
	return cmd, nil
}

func serveClient(conn net.Conn){
	defer conn.Close()
	for { // read and reply client until he is sending msgs
		cmd, err := readCommand(conn)
		if err != nil {
			// no read i.e the client is done with requesting
			return
		}
		response := executeCommand(cmd)
		writeResponse(conn, response)
	}
}

// executeCommand only knows about Redis logic.
// Its job: take a command string -> return a response string.
func executeCommand(cmd string) string {
	parts := strings.Fields(cmd)

	if len(parts) == 0 {
		return "ERR empty command"
	}

	switch parts[0] {
	case "PING":
		return "PONG"

	case "SET":
		if len(parts) < 3 {
			return "ERR wrong number of arguments for 'SET'"
		}
		key := parts[1]
		value := parts[2]
		cacheObj.Put(key, value)
		return "OK"

	case "GET":
		if len(parts) < 2 {
			return "ERR wrong number of arguments for 'GET'"
		}
		value, exists := cacheObj.Get(parts[1])
		if exists {
			return value
		}
		return "Key not found"

	case "DEL":
		if len(parts) < 2 {
			return "ERR wrong number of arguments for 'DEL'"
		}
		deleted := cacheObj.Del(parts[1])
		if deleted {
			return "OK"
		}
		return "Key not found"

	default:
		return "ERR unknown command"
	}
}
// writeResponse only knows about the socket.
// Its job: take a response string -> write it back.
func writeResponse(conn net.Conn, response string) {
	conn.Write([]byte(response + "\n"))
}