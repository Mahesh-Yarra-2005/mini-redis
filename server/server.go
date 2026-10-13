package server

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"mini-redis/cache"
	"mini-redis/resp"
)

// Server holds state shared by all clients.
// Cache passed in, not global: tests make their own.
type Server struct {
	cache *cache.LRUCache
}

func New(c *cache.LRUCache) *Server {
	return &Server{cache: c}
}

// LoadSnapshot replays the snapshot's commands.
// Same parser as clients: old "SET k v" lines load as inline.
func (s *Server) LoadSnapshot(filename string) error {
	file, err := os.Open(filename)
	if err != nil {
		if os.IsNotExist(err) { // occurs for the first time
			return nil
		}
		return err
	}
	defer file.Close()

	r := resp.NewReader(file)
	for {
		args, err := r.ReadCommand()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if e, ok := s.Execute(args).(resp.Error); ok {
			return fmt.Errorf("replaying %q: %s", args[0], e)
		}
	}
}

// SaveSnapshot writes every key as a RESP SET, least recent first.
// TTL saved as absolute PXAT: downtime counts against it.
func (s *Server) SaveSnapshot(filename string) error {
	file, err := os.Create(filename)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(file)
	var buf []byte
	s.cache.Each(func(k, v string, expireAt time.Time) {
		if expireAt.IsZero() {
			buf = resp.AppendArray(buf[:0], "SET", k, v)
		} else {
			ms := strconv.FormatInt(expireAt.UnixMilli(), 10)
			buf = resp.AppendArray(buf[:0], "SET", k, v, "PXAT", ms)
		}
		w.Write(buf) // bufio keeps first error; Flush returns it
	})
	if err := w.Flush(); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}

// Execute only knows about Redis logic.
// Its job: take a command's args -> return a reply.
// Ideally command dispatcher is preferred, but here we have only 9 commands, so swith case is fine.
// Bigger commands live in their own funcs (ttl.go); switch only dispatches.
func (s *Server) Execute(args []string) resp.Reply {
	if len(args) == 0 {
		return resp.Error("ERR empty command")
	}

	switch strings.ToUpper(args[0]) {
	case "PING":
		switch len(args) {
		case 1:
			return resp.SimpleString("PONG")
		case 2:
			return resp.BulkString(args[1])
		}
		return wrongArgs(args[0])

	case "SET":
		return s.set(args)

	case "GET":
		if len(args) != 2 {
			return wrongArgs(args[0])
		}
		if value, exists := s.cache.Get(args[1]); exists {
			return resp.BulkString(value)
		}
		return resp.NullBulk{}

	case "DEL":
		if len(args) < 2 {
			return wrongArgs(args[0])
		}
		deleted := 0
		for _, key := range args[1:] {
			if s.cache.Del(key) {
				deleted++
			}
		}
		return resp.Integer(deleted)

	case "EXPIRE":
		return s.expire(args, 1000)
	case "PEXPIRE":
		return s.expire(args, 1)
	case "TTL":
		return s.ttl(args, false)
	case "PTTL":
		return s.ttl(args, true)

	case "PERSIST":
		if len(args) != 2 {
			return wrongArgs(args[0])
		}
		return boolReply(s.cache.Persist(args[1]))

	default:
		return resp.Error(fmt.Sprintf("ERR unknown command '%s'", args[0]))
	}
}

func wrongArgs(name string) resp.Reply {
	return resp.Error(fmt.Sprintf("ERR wrong number of arguments for '%s' command", strings.ToLower(name)))
}
