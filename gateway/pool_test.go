package gateway

import (
	"context"
	"net"
	"sync"
	"testing"

	"mini-redis/cache"
	"mini-redis/resp"
	"mini-redis/server"
)

func startTestMiniRedis(t *testing.T, addr, pass string) (*server.Server, net.Listener) {
	t.Helper()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	c := cache.NewSharded(100, cache.DefaultShards)
	var opts []server.Option
	if pass != "" {
		opts = append(opts, server.WithRequirePass(pass))
	}
	srv := server.New(c, opts...)
	go func() {
		_ = srv.Serve(ln)
	}()
	return srv, ln
}

func TestPoolAuthAndConcurrentDo(t *testing.T) {
	srv, ln := startTestMiniRedis(t, "127.0.0.1:0", "topsecret")
	defer srv.Shutdown()

	pool, err := NewPool(ln.Addr().String(), "topsecret", 4)
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	defer pool.Close()

	ctx := context.Background()
	reply, wire, dur, err := pool.Do(ctx, "SET", "hello", "world")
	if err != nil {
		t.Fatalf("SET: %v", err)
	}
	if reply != resp.SimpleString("OK") {
		t.Fatalf("SET reply = %v; want OK", reply)
	}
	if len(wire) == 0 || dur < 0 {
		t.Fatalf("unexpected wire=%q dur=%v", wire, dur)
	}

	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			r, _, _, err := pool.Do(ctx, "GET", "hello")
			if err != nil {
				t.Errorf("goroutine %d GET: %v", id, err)
				return
			}
			if r != resp.BulkString("world") {
				t.Errorf("goroutine %d GET = %v; want world", id, r)
			}
		}(i)
	}
	wg.Wait()
}

func TestPoolReconnectsAfterServerRestart(t *testing.T) {
	srv1, ln1 := startTestMiniRedis(t, "127.0.0.1:0", "pw")
	addr := ln1.Addr().String()

	pool, err := NewPool(addr, "pw", 2)
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	defer pool.Close()

	if _, _, _, err := pool.Do(context.Background(), "PING"); err != nil {
		t.Fatalf("initial PING: %v", err)
	}

	// Simulate MiniRedis restart on the same address.
	srv1.Shutdown()
	srv2, _ := startTestMiniRedis(t, addr, "pw")
	defer srv2.Shutdown()

	reply, _, _, err := pool.Do(context.Background(), "PING")
	if err != nil {
		t.Fatalf("PING after restart: %v", err)
	}
	if reply != resp.SimpleString("PONG") {
		t.Fatalf("reply = %v; want PONG", reply)
	}
}
