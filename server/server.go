package server

import (
	"bufio"
	"os"
	"strings"

	"mini-redis/cache"
)

// Server holds state shared by all clients.
// Cache passed in, not global: tests make their own.
type Server struct {
	cache *cache.LRUCache
}

func New(c *cache.LRUCache) *Server {
	return &Server{cache: c}
}

func (s *Server) LoadSnapshot(filename string) error {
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
		s.Execute(line)
	}

	return scanner.Err()
}

// Execute only knows about Redis logic.
// Its job: take a command string -> return a response string.
// Ideally command dispatcher is preferred, but here we have only 4 commands, so swith case is fine.
func (s *Server) Execute(cmd string) string {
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
		s.cache.Set(key, value)
		return "OK"

	case "GET":
		if len(parts) < 2 {
			return "ERR wrong number of arguments for 'GET'"
		}
		value, exists := s.cache.Get(parts[1])
		if exists {
			return value
		}
		return "Key not found"

	case "DEL":
		if len(parts) < 2 {
			return "ERR wrong number of arguments for 'DEL'"
		}
		deleted := s.cache.Del(parts[1])
		if deleted {
			return "OK"
		}
		return "Key not found"

	default:
		return "ERR unknown command"
	}
}
