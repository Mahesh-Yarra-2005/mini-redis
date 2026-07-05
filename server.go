package main

import (
	"fmt"
	"net"
	"strings"
	"sync"
)
type Cache struct{
	mu sync.RWMutex
	data map[string]string
}
var cacheObj Cache = Cache{
	data: make(map[string]string),
}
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
		cacheObj.mu.Lock()
		defer cacheObj.mu.Unlock()
		cacheObj.data[key] = value
		return "OK"

	case "GET":
		if len(parts) < 2 {
			return "ERR wrong number of arguments for 'GET'"
		}
		cacheObj.mu.RLock()
		defer cacheObj.mu.RUnlock()
		value, exists := cacheObj.data[parts[1]]
		if exists {
			return value
		}
		return "Key not found"

	case "DEL":
		if len(parts) < 2 {
			return "ERR wrong number of arguments for 'DEL'"
		}
		_, exists := cacheObj.data[parts[1]]
		if exists {
			cacheObj.mu.Lock()
			defer cacheObj.mu.Unlock()
			delete(cacheObj.data, parts[1])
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