package server_test

import (
	"bufio"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"mini-redis/cache"
	"mini-redis/resp"
	"mini-redis/server"
)

// writer that blocks until released: a very slow disk
type blockingWriter struct {
	started chan struct{}
	release chan struct{}
}

func (b *blockingWriter) Write(p []byte) (int, error) {
	select {
	case b.started <- struct{}{}:
	default:
	}
	<-b.release
	return len(p), nil
}

// snapshot I/O must happen outside the cache lock
func TestSnapshotDoesNotBlockWrites(t *testing.T) {
	s := server.New(cache.NewLRUCache(10))
	s.Execute([]string{"SET", "a", "1"})

	bw := &blockingWriter{started: make(chan struct{}, 1), release: make(chan struct{})}
	done := make(chan error)
	go func() { done <- s.WriteSnapshotTo(bw) }()
	<-bw.started // snapshot is now stuck "on disk"

	set := make(chan resp.Reply)
	go func() { set <- s.Execute([]string{"SET", "b", "2"}) }()
	select {
	case got := <-set:
		if got != resp.SimpleString("OK") {
			t.Errorf("SET during snapshot = %#v; want OK", got)
		}
	case <-time.After(time.Second):
		t.Error("SET blocked while snapshot was writing")
	}

	close(bw.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestSaveCommand(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dump.txt")
	s := server.New(cache.NewLRUCache(10), server.WithSnapshotFile(path))
	s.Execute([]string{"SET", "a", "hello world"})

	if got := s.Execute([]string{"SAVE"}); got != resp.SimpleString("OK") {
		t.Fatalf("SAVE = %#v; want OK", got)
	}
	if got := s.Execute([]string{"SAVE", "x"}); got != resp.Error("ERR wrong number of arguments for 'save' command") {
		t.Errorf("SAVE x = %#v; want arity error", got)
	}

	loaded := server.New(cache.NewLRUCache(10))
	if err := loaded.LoadSnapshot(path); err != nil {
		t.Fatal(err)
	}
	if got := loaded.Execute([]string{"GET", "a"}); got != resp.BulkString("hello world") {
		t.Errorf("GET after load = %#v; want hello world", got)
	}
}

func TestSaveWithoutSnapshotFile(t *testing.T) {
	s := server.New(cache.NewLRUCache(10))
	if got := s.Execute([]string{"SAVE"}); got != resp.Error("ERR no snapshot file configured") {
		t.Errorf("SAVE = %#v; want error", got)
	}
}

func TestSaveFailureReported(t *testing.T) {
	// snapshot dir does not exist: temp file can't be created
	s := server.New(cache.NewLRUCache(10), server.WithSnapshotFile(filepath.Join(t.TempDir(), "no", "dump.txt")))
	if _, ok := s.Execute([]string{"SAVE"}).(resp.Error); !ok {
		t.Error("SAVE into missing dir did not return an error")
	}
}

// acknowledged write before Shutdown is in the snapshot after it;
// Shutdown returns even with an idle client connected
func TestShutdown(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "dump.txt")
	s := server.New(cache.NewLRUCache(10), server.WithSnapshotFile(path))
	served := make(chan struct{})
	go func() { s.Serve(ln); close(served) }()

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.Write(resp.AppendArray(nil, "SET", "k", "v"))
	if got, err := resp.NewReader(conn).ReadReply(); err != nil || got != resp.SimpleString("OK") {
		t.Fatalf("SET reply = %#v, %v", got, err)
	}

	idle, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer idle.Close()

	shut := make(chan struct{})
	go func() { s.Shutdown(); close(shut) }()
	select {
	case <-shut:
	case <-time.After(2 * time.Second):
		t.Fatal("Shutdown hung with an idle client connected")
	}
	select {
	case <-served:
	case <-time.After(time.Second):
		t.Fatal("Serve did not return after Shutdown")
	}

	// closed: EOF if accepted, reset if still in the kernel's accept
	// queue when the listener closed. Either way, never left open.
	idle.SetReadDeadline(time.Now().Add(time.Second))
	_, err = bufio.NewReader(idle).ReadByte()
	if ne, ok := err.(net.Error); err == nil || (ok && ne.Timeout()) {
		t.Errorf("read on idle client after Shutdown = %v; want closed (EOF or reset)", err)
	}

	if err := s.SaveSnapshot(path); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if string(b) != string(resp.AppendArray(nil, "SET", "k", "v")) {
		t.Errorf("snapshot = %q; want the acknowledged SET", b)
	}
}
