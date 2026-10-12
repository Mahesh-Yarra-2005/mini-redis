package server_test

import (
	"bufio"
	"net"
	"os"
	"path/filepath"
	"testing"

	"mini-redis/cache"
	"mini-redis/server"
)

// commands run in order on one server; replies pin current behavior
func TestExecute(t *testing.T) {
	steps := []struct {
		cmd  string
		want string
	}{
		{"", "ERR empty command"},
		{"   ", "ERR empty command"},
		{"PING", "PONG"},
		{"NOPE", "ERR unknown command"},
		{"set a 1", "ERR unknown command"}, // case-sensitive for now
		{"SET a", "ERR wrong number of arguments for 'SET'"},
		{"GET", "ERR wrong number of arguments for 'GET'"},
		{"DEL", "ERR wrong number of arguments for 'DEL'"},
		{"GET a", "Key not found"},
		{"SET a 1", "OK"},
		{"GET a", "1"},
		{"SET a 2 extra", "OK"}, // extra args ignored
		{"GET a", "2"},
		{"DEL a", "OK"},
		{"DEL a", "Key not found"},
		{"GET a", "Key not found"},
	}

	s := server.New(cache.NewLRUCache(10))
	for _, st := range steps {
		if got := s.Execute(st.cmd); got != st.want {
			t.Errorf("Execute(%q) = %q; want %q", st.cmd, got, st.want)
		}
	}
}

func TestLoadSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dump.txt")
	if err := os.WriteFile(path, []byte("SET a 1\n\nSET b 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	s := server.New(cache.NewLRUCache(10))
	if err := s.LoadSnapshot(path); err != nil {
		t.Fatal(err)
	}
	for cmd, want := range map[string]string{"GET a": "1", "GET b": "2"} {
		if got := s.Execute(cmd); got != want {
			t.Errorf("Execute(%q) = %q; want %q", cmd, got, want)
		}
	}
}

func TestLoadSnapshotMissingFile(t *testing.T) {
	s := server.New(cache.NewLRUCache(10))
	if err := s.LoadSnapshot(filepath.Join(t.TempDir(), "none.txt")); err != nil {
		t.Errorf("LoadSnapshot of missing file = %v; want nil", err)
	}
}

// real socket, random port: TCP path unchanged
func TestServeOverTCP(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go server.New(cache.NewLRUCache(10)).Serve(ln)

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	r := bufio.NewReader(conn)

	// one command in flight at a time; old protocol has no framing
	for _, st := range []struct{ cmd, want string }{
		{"PING", "PONG\n"},
		{"SET k v", "OK\n"},
		{"GET k", "v\n"},
	} {
		if _, err := conn.Write([]byte(st.cmd)); err != nil {
			t.Fatal(err)
		}
		got, err := r.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if got != st.want {
			t.Errorf("reply to %q = %q; want %q", st.cmd, got, st.want)
		}
	}
}
