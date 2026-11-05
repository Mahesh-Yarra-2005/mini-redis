package server_test

import (
	"bufio"
	"net"
	"testing"

	"mini-redis/cache"
	"mini-redis/resp"
	"mini-redis/server"
)

func TestAuth(t *testing.T) {
	c := cache.NewLRUCache(10)
	s := server.New(c, server.WithRequirePass("secret123"))

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	go s.Serve(ln)
	defer s.Shutdown()

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	r := resp.NewReader(conn)
	w := bufio.NewWriter(conn)

	readReply := func(cmd ...string) resp.Reply {
		t.Helper()
		var b []byte
		b = resp.AppendArray(b, cmd...)
		if _, err := w.Write(b); err != nil {
			t.Fatal(err)
		}
		if err := w.Flush(); err != nil {
			t.Fatal(err)
		}
		reply, err := r.ReadReply()
		if err != nil {
			t.Fatal(err)
		}
		return reply
	}

	// 1. PING works pre-auth (Redis allows PING)
	rep := readReply("PING")
	if s, ok := rep.(resp.SimpleString); !ok || string(s) != "PONG" {
		t.Fatalf("expected PONG pre-auth, got %v", rep)
	}

	// 2. Commands like SET and GET are blocked with NOAUTH
	rep = readReply("SET", "k", "v")
	if errRep, ok := rep.(resp.Error); !ok || string(errRep) != "NOAUTH Authentication required." {
		t.Fatalf("expected NOAUTH, got %v", rep)
	}

	rep = readReply("GET", "k")
	if errRep, ok := rep.(resp.Error); !ok || string(errRep) != "NOAUTH Authentication required." {
		t.Fatalf("expected NOAUTH, got %v", rep)
	}

	// 3. Wrong password
	rep = readReply("AUTH", "wrongpass")
	if errRep, ok := rep.(resp.Error); !ok || string(errRep) != "ERR invalid password" {
		t.Fatalf("expected invalid password error, got %v", rep)
	}

	// 4. Correct password
	rep = readReply("AUTH", "secret123")
	if s, ok := rep.(resp.SimpleString); !ok || string(s) != "OK" {
		t.Fatalf("expected OK for auth, got %v", rep)
	}

	// 5. Now SET and GET succeed
	rep = readReply("SET", "k", "v")
	if s, ok := rep.(resp.SimpleString); !ok || string(s) != "OK" {
		t.Fatalf("expected OK for SET post-auth, got %v", rep)
	}

	rep = readReply("GET", "k")
	if b, ok := rep.(resp.BulkString); !ok || string(b) != "v" {
		t.Fatalf("expected 'v' for GET post-auth, got %v", rep)
	}
}

func TestAuthWhenDisabled(t *testing.T) {
	c := cache.NewLRUCache(10)
	s := server.New(c) // no WithRequirePass

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	go s.Serve(ln)
	defer s.Shutdown()

	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	var b []byte
	b = resp.AppendArray(b, "AUTH", "secret")
	conn.Write(b)

	r := resp.NewReader(conn)
	reply, err := r.ReadReply()
	if err != nil {
		t.Fatal(err)
	}
	if e, ok := reply.(resp.Error); !ok || string(e) != "ERR Client sent AUTH, but no password is set" {
		t.Fatalf("expected error that no password is set, got %v", reply)
	}
}
