package main

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"mini-redis/cache"
)
const defaultCapacity = 100
const snapshotFile = "dump.txt"

var cacheObj *cache.LRUCache = cache.NewLRUCache(defaultCapacity)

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
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)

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
	if err := cacheObj.Snapshot(snapshotFile); err != nil {
		fmt.Println("Snapshot failed:", err)
	} else {
		fmt.Println("TS : Snapshot saved to", snapshotFile)
	}
	os.Exit(0)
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