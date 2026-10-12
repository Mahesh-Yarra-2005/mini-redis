package server_test

import (
	"bufio"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mini-redis/cache"
	"mini-redis/resp"
	"mini-redis/server"
)

// commands run in order on one server
func TestExecute(t *testing.T) {
	steps := []struct {
		args []string
		want resp.Reply
	}{
		{nil, resp.Error("ERR empty command")},
		{[]string{"PING"}, resp.SimpleString("PONG")},
		{[]string{"ping"}, resp.SimpleString("PONG")},
		{[]string{"PING", "hi there"}, resp.BulkString("hi there")},
		{[]string{"PING", "a", "b"}, resp.Error("ERR wrong number of arguments for 'ping' command")},
		{[]string{"NOPE", "x"}, resp.Error("ERR unknown command 'NOPE'")},
		{[]string{"SET", "a"}, resp.Error("ERR wrong number of arguments for 'set' command")},
		{[]string{"SET", "a", "1", "extra"}, resp.Error("ERR wrong number of arguments for 'set' command")},
		{[]string{"GET"}, resp.Error("ERR wrong number of arguments for 'get' command")},
		{[]string{"DEL"}, resp.Error("ERR wrong number of arguments for 'del' command")},
		{[]string{"GET", "a"}, resp.NullBulk{}},
		{[]string{"set", "a", "hello world"}, resp.SimpleString("OK")},
		{[]string{"GET", "a"}, resp.BulkString("hello world")},
		{[]string{"SET", "b", "2"}, resp.SimpleString("OK")},
		{[]string{"DEL", "a", "b", "missing"}, resp.Integer(2)},
		{[]string{"DEL", "a"}, resp.Integer(0)},
		{[]string{"GET", "a"}, resp.NullBulk{}},
	}

	s := server.New(cache.NewLRUCache(10))
	for _, st := range steps {
		if got := s.Execute(st.args); got != st.want {
			t.Errorf("Execute(%q) = %#v; want %#v", st.args, got, st.want)
		}
	}
}

func TestSnapshotRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dump.txt")
	values := map[string]string{
		"plain":   "1",
		"spaces":  "hello world",
		"newline": "line1\r\nline2",
		"empty":   "",
	}

	src := server.New(cache.NewLRUCache(10))
	for k, v := range values {
		src.Execute([]string{"SET", k, v})
	}
	if err := src.SaveSnapshot(path); err != nil {
		t.Fatal(err)
	}

	dst := server.New(cache.NewLRUCache(10))
	if err := dst.LoadSnapshot(path); err != nil {
		t.Fatal(err)
	}
	for k, v := range values {
		if got := dst.Execute([]string{"GET", k}); got != resp.BulkString(v) {
			t.Errorf("GET %q = %#v; want %q", k, got, v)
		}
	}
}

// pre-RESP dumps still load: lines parse as inline commands
func TestLoadSnapshotOldFormat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dump.txt")
	if err := os.WriteFile(path, []byte("SET a 1\n\nSET b 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := server.New(cache.NewLRUCache(10))
	if err := s.LoadSnapshot(path); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{"a": "1", "b": "2"} {
		if got := s.Execute([]string{"GET", k}); got != resp.BulkString(want) {
			t.Errorf("GET %q = %#v; want %q", k, got, want)
		}
	}
}

func TestLoadSnapshotMissingFile(t *testing.T) {
	s := server.New(cache.NewLRUCache(10))
	if err := s.LoadSnapshot(filepath.Join(t.TempDir(), "none.txt")); err != nil {
		t.Errorf("LoadSnapshot of missing file = %v; want nil", err)
	}
}

func TestLoadSnapshotBadCommand(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dump.txt")
	if err := os.WriteFile(path, []byte("SET a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := server.New(cache.NewLRUCache(10)).LoadSnapshot(path); err == nil {
		t.Error("LoadSnapshot of invalid command = nil; want error")
	}
}

// serve runs a server on a random port, returns its address
func serve(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go server.New(cache.NewLRUCache(10)).Serve(ln)
	return ln.Addr().String()
}

// startServer serves on a random port, returns a connected client
func startServer(t *testing.T) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", serve(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// all commands in one write: server must split them itself
func TestServePipelined(t *testing.T) {
	conn := startServer(t)
	var wire []byte
	wire = resp.AppendArray(wire, "PING")
	wire = resp.AppendArray(wire, "SET", "k", "a b\r\nc")
	wire = append(wire, "GET k\r\n"...) // inline form mixed in
	wire = resp.AppendArray(wire, "GET", "missing")
	if _, err := conn.Write(wire); err != nil {
		t.Fatal(err)
	}

	r := resp.NewReader(conn)
	for _, want := range []resp.Reply{
		resp.SimpleString("PONG"),
		resp.SimpleString("OK"),
		resp.BulkString("a b\r\nc"),
		resp.NullBulk{},
	} {
		got, err := r.ReadReply()
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("reply = %#v; want %#v", got, want)
		}
	}
}

// one command sent a byte at a time: server must wait for the rest
func TestServeSplitWrites(t *testing.T) {
	conn := startServer(t)
	for _, b := range resp.AppendArray(nil, "SET", "k", "v") {
		if _, err := conn.Write([]byte{b}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := resp.NewReader(conn).ReadReply()
	if err != nil {
		t.Fatal(err)
	}
	if got != resp.SimpleString("OK") {
		t.Errorf("reply = %#v; want OK", got)
	}
}

func TestServeProtocolErrorClosesConnection(t *testing.T) {
	conn := startServer(t)
	if _, err := conn.Write([]byte("*1\r\n$x\r\n")); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	line, err := br.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(line, "-ERR protocol error") {
		t.Errorf("reply = %q; want -ERR protocol error...", line)
	}
	if _, err := br.ReadByte(); err != io.EOF {
		t.Errorf("after protocol error, read = %v; want io.EOF (closed)", err)
	}
}
