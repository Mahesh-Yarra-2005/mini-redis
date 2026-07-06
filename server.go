package main

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
)

const defaultCapacity = 3
const snapshotFile = "dump.txt"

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

	node.prev = nil
	node.next = nil
	// no references, go's GC will automatically clear it.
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

func (c *LRUCache) Set(key string, value string) {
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

func loadSnapshot(filename string) error {
	file, err := os.Open(filename)
	if err != nil {
		if os.IsNotExist(err) { // occurs for the first time
			return nil
		}
		return err
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		executeCommand(line)
	}

	return scanner.Err()
}

var cacheObj *LRUCache = NewLRUCache(defaultCapacity) 

func main() {
	fmt.Println("TS : Starting the Redis-lite")

	if err := loadSnapshot(snapshotFile); err != nil {
		fmt.Println("Failed to load snapshot:", err)
	} else {
		fmt.Println("TS : Snapshot loaded (if one existed)")
	}

	listener, err := net.Listen("tcp", ":8080")
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("TS : Listening on port 8080...")
	fmt.Println("TS : Waiting for the client..")

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				fmt.Println(err)
				continue
			}
			fmt.Println("TS : Client connected..")
			go serveClient(conn)
		}
	}()


	<-sigChan
	fmt.Println("\nTS : Shutdown signal received, saving snapshot...")
	if err := cacheObj.snapshot(snapshotFile); err != nil {
		fmt.Println("Snapshot failed:", err)
	} else {
		fmt.Println("TS : Snapshot saved to", snapshotFile)
	}
	os.Exit(0)
}

// snapshot function
func (c *LRUCache) snapshot(filename string) error {
	c.mu.RLock()
	defer c.mu.RUnlock()

	file, err := os.Create(filename)
	if(err != nil){
		return err
	}
	defer file.Close()

	writer := bufio.NewWriter(file)
	defer writer.Flush()

	curr := c.tail.prev
	for curr != c.head {
		line := fmt.Sprintf("SET %s %s \n", curr.key, curr.value)
		_, err := writer.WriteString(line)
		if err != nil {
			return err
		}
		curr = curr.prev
	}
	return nil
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
// Ideally command dispatcher is preferred, but here we have only 4 commands, so swith case is fine.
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
		cacheObj.Set(key, value)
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