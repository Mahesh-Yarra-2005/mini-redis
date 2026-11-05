package server

import (
	"crypto/subtle"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"mini-redis/cache"
	"mini-redis/persist"
	"mini-redis/resp"
)

// Store is what the server needs from a cache: single or sharded.
type Store interface {
	Get(key string) (string, bool)
	Set(key, value string)
	SetWithExpiry(key, value string, at time.Time)
	Del(key string) bool
	Expire(key string, at time.Time) bool
	Persist(key string) bool
	ExpireTime(key string) (time.Time, bool)
	Entries() []cache.Entry
	Exclusive(fn func([]cache.Entry) error) error
	SetLogger(fn func(cache.Change))
	DeleteExpired(sample int) (deleted, sampled int)
	Now() time.Time
	KeyCount() int
}

// Server holds state shared by all clients.
// Cache passed in, not global: tests make their own.
type Server struct {
	cache        Store
	snapshotFile string // "" = SAVE disabled
	port         string
	requirePass  string // "" = auth disabled

	metrics Metrics

	aof     *persist.AOF // nil = no append-only log
	aofPath string
	fsync   Fsync
	// log can't be written: memory and disk would diverge, so stop
	fatal func(error)

	// tracked so Shutdown can close them and wait
	mu        sync.Mutex
	closing   bool
	listeners map[net.Listener]struct{}
	conns     map[net.Conn]struct{}
	clients   sync.WaitGroup
}

// Option configures a Server at construction.
type Option func(*Server)

// WithSnapshotFile sets where SAVE writes.
func WithSnapshotFile(path string) Option {
	return func(s *Server) { s.snapshotFile = path }
}

// WithPort sets the server's reported port.
func WithPort(port string) Option {
	return func(s *Server) { s.port = port }
}

// WithRequirePass sets password authentication. "" disables auth.
func WithRequirePass(pass string) Option {
	return func(s *Server) { s.requirePass = pass }
}

func New(c Store, opts ...Option) *Server {
	s := &Server{
		cache:     c,
		metrics:   newMetrics(),
		listeners: make(map[net.Listener]struct{}),
		conns:     make(map[net.Conn]struct{}),
		fatal: func(err error) {
			fmt.Println("FATAL:", err)
			os.Exit(1)
		},
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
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

// SaveSnapshot atomically replaces path with every live key.
func (s *Server) SaveSnapshot(path string) error {
	return persist.WriteFileAtomic(filepath.Dir(path), filepath.Base(path), s.writeSnapshot)
}

// writeSnapshot writes keys as RESP SETs, least recent first.
// Works on a copy: no cache lock held during I/O.
// TTL saved as absolute PXAT: downtime counts against it.
func (s *Server) writeSnapshot(w io.Writer) error {
	return writeEntries(w, s.cache.Entries())
}

// writeEntries writes one SET per entry; snapshot and AOF rewrite
// share this format, so one loader reads both.
func writeEntries(w io.Writer, entries []cache.Entry) error {
	var buf []byte
	for _, e := range entries {
		if e.ExpireAt.IsZero() {
			buf = resp.AppendArray(buf[:0], "SET", e.Key, e.Value)
		} else {
			ms := strconv.FormatInt(e.ExpireAt.UnixMilli(), 10)
			buf = resp.AppendArray(buf[:0], "SET", e.Key, e.Value, "PXAT", ms)
		}
		if _, err := w.Write(buf); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) save(args []string) resp.Reply {
	if len(args) != 1 {
		return wrongArgs(args[0])
	}
	if s.snapshotFile == "" {
		return resp.Error("ERR no snapshot file configured")
	}
	if err := s.SaveSnapshot(s.snapshotFile); err != nil {
		return resp.Error("ERR " + err.Error())
	}
	return resp.SimpleString("OK")
}

// Execute only knows about Redis logic.
// Its job: take a command's args -> return a reply.
// Ideally command dispatcher is preferred, but here we have only 11 commands, so swith case is fine.
// Bigger commands live in their own funcs (ttl.go); switch only dispatches.
func (s *Server) Execute(args []string) resp.Reply {
	if len(args) == 0 {
		return resp.Error("ERR empty command")
	}
	s.metrics.totalCommands.Add(1)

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
			s.metrics.keyspaceHits.Add(1)
			return resp.BulkString(value)
		}
		s.metrics.keyspaceMisses.Add(1)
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

	case "SAVE":
		return s.save(args)
	case "BGREWRITEAOF":
		return s.rewriteAOF(args)

	case "PERSIST":
		if len(args) != 2 {
			return wrongArgs(args[0])
		}
		return boolReply(s.cache.Persist(args[1]))

	case "INFO":
		return s.info(args)

	case "STATS":
		return s.info([]string{"INFO", "stats"})

	case "AUTH":
		if s.requirePass == "" {
			return resp.Error("ERR Client sent AUTH, but no password is set")
		}
		if len(args) != 2 {
			return wrongArgs(args[0])
		}
		if subtle.ConstantTimeCompare([]byte(args[1]), []byte(s.requirePass)) == 1 {
			return resp.SimpleString("OK")
		}
		s.metrics.authFailures.Add(1)
		return resp.Error("ERR invalid password")

	default:
		return resp.Error(fmt.Sprintf("ERR unknown command '%s'", args[0]))
	}
}

func wrongArgs(name string) resp.Reply {
	return resp.Error(fmt.Sprintf("ERR wrong number of arguments for '%s' command", strings.ToLower(name)))
}
