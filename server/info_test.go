package server_test

import (
	"strings"
	"testing"

	"mini-redis/cache"
	"mini-redis/resp"
	"mini-redis/server"
)

func TestInfoCommand(t *testing.T) {
	c := cache.NewSharded(100, 16)
	s := server.New(c)

	// Execute some commands to generate stats
	s.Execute([]string{"SET", "k1", "v1"})
	s.Execute([]string{"GET", "k1"})      // hit
	s.Execute([]string{"GET", "missing"}) // miss

	reply := s.Execute([]string{"INFO"})
	bulk, ok := reply.(resp.BulkString)
	if !ok {
		t.Fatalf("expected resp.BulkString, got %T: %#v", reply, reply)
	}

	body := string(bulk)
	sections := []string{"# Server", "# Clients", "# Stats", "# Persistence", "# Keyspace"}
	for _, sec := range sections {
		if !strings.Contains(body, sec) {
			t.Errorf("INFO output missing section %q\nGot:\n%s", sec, body)
		}
	}

	expectedKeys := []string{
		"redis_version:mini-redis-1.0",
		"uptime_in_seconds:",
		"connected_clients:",
		"total_commands_processed:",
		"keyspace_hits:1",
		"keyspace_misses:1",
		"keys:1",
	}
	for _, k := range expectedKeys {
		if !strings.Contains(body, k) {
			t.Errorf("INFO output missing key %q\nGot:\n%s", k, body)
		}
	}
}

func TestInfoSections(t *testing.T) {
	c := cache.NewLRUCache(10)
	s := server.New(c)

	cases := []struct {
		section     string
		wantHeading string
		avoidHeader string
	}{
		{"server", "# Server", "# Stats"},
		{"SERVER", "# Server", "# Stats"}, // case-insensitivity
		{"clients", "# Clients", "# Server"},
		{"stats", "# Stats", "# Server"},
		{"StAtS", "# Stats", "# Server"}, // mixed-case
		{"keyspace", "# Keyspace", "# Clients"},
		{"persistence", "# Persistence", "# Server"},
		{"default", "# Server", ""}, // default alias for all
	}

	for _, tc := range cases {
		reply := s.Execute([]string{"INFO", tc.section})
		bulk, ok := reply.(resp.BulkString)
		if !ok {
			t.Fatalf("expected resp.BulkString for INFO %s, got %T", tc.section, reply)
		}
		out := string(bulk)
		if !strings.Contains(out, tc.wantHeading) {
			t.Errorf("INFO %s missing heading %q", tc.section, tc.wantHeading)
		}
		if tc.avoidHeader != "" && strings.Contains(out, tc.avoidHeader) {
			t.Errorf("INFO %s should not contain %q", tc.section, tc.avoidHeader)
		}
	}
}

func TestInfoUnknownSection(t *testing.T) {
	c := cache.NewLRUCache(10)
	s := server.New(c)

	reply := s.Execute([]string{"INFO", "nonexistent_section"})
	bulk, ok := reply.(resp.BulkString)
	if !ok {
		t.Fatalf("expected resp.BulkString for unknown section, got %T", reply)
	}
	if string(bulk) != "" {
		t.Fatalf("expected empty string for unknown section, got %q", string(bulk))
	}
}

func TestWithPortOption(t *testing.T) {
	c := cache.NewLRUCache(10)
	s := server.New(c, server.WithPort("9999"))

	reply := s.Execute([]string{"INFO", "server"})
	bulk, ok := reply.(resp.BulkString)
	if !ok {
		t.Fatalf("expected resp.BulkString, got %T", reply)
	}
	if !strings.Contains(string(bulk), "tcp_port:9999") {
		t.Fatalf("expected tcp_port:9999 in INFO server, got:\n%s", string(bulk))
	}
}

func TestStatsAlias(t *testing.T) {
	c := cache.NewLRUCache(10)
	s := server.New(c)

	reply := s.Execute([]string{"STATS"})
	bulk, ok := reply.(resp.BulkString)
	if !ok {
		t.Fatalf("expected resp.BulkString for STATS, got %T", reply)
	}
	if !strings.Contains(string(bulk), "# Stats") {
		t.Errorf("STATS output missing # Stats header\nGot:\n%s", string(bulk))
	}
}

func TestKeyCount(t *testing.T) {
	c := cache.NewSharded(100, 16)
	if got := c.KeyCount(); got != 0 {
		t.Fatalf("expected KeyCount 0, got %d", got)
	}
	c.Set("k1", "v1")
	c.Set("k2", "v2")
	if got := c.KeyCount(); got != 2 {
		t.Fatalf("expected KeyCount 2, got %d", got)
	}
	c.Del("k1")
	if got := c.KeyCount(); got != 1 {
		t.Fatalf("expected KeyCount 1, got %d", got)
	}
}

func TestInfoWrongArgs(t *testing.T) {
	s := server.New(cache.NewLRUCache(10))
	reply := s.Execute([]string{"INFO", "a", "b"})
	if _, ok := reply.(resp.Error); !ok {
		t.Fatalf("expected error for INFO with too many args, got %T: %#v", reply, reply)
	}
}

func TestMetricsConcurrency(t *testing.T) {
	c := cache.NewSharded(1000, 16)
	s := server.New(c)

	const goroutines = 20
	const opsPerGoroutine = 500

	done := make(chan struct{})
	for g := 0; g < goroutines; g++ {
		go func(id int) {
			for i := 0; i < opsPerGoroutine; i++ {
				key := "k" + string(rune('a'+(i%10)))
				s.Execute([]string{"SET", key, "v"})
				s.Execute([]string{"GET", key})
				s.Execute([]string{"GET", "nonexistent"})
				if i%50 == 0 {
					s.Execute([]string{"INFO"})
					s.Execute([]string{"STATS"})
				}
			}
			done <- struct{}{}
		}(g)
	}

	for g := 0; g < goroutines; g++ {
		<-done
	}

	reply := s.Execute([]string{"INFO", "stats"})
	bulk := string(reply.(resp.BulkString))
	if !strings.Contains(bulk, "keyspace_hits:") || !strings.Contains(bulk, "keyspace_misses:") {
		t.Fatalf("missing stats in INFO output:\n%s", bulk)
	}
}
