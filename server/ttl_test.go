package server_test

import (
	"path/filepath"
	"sync"
	"testing"
	"time"

	"mini-redis/cache"
	"mini-redis/resp"
	"mini-redis/server"
)

// fakeClock: same idea as cache tests; jump time, never sleep
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (f *fakeClock) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.t
}

func (f *fakeClock) Advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.t = f.t.Add(d)
}

// clock starts at Unix ms 1_700_000_000_000
func TestTTLCommands(t *testing.T) {
	steps := []struct {
		advance time.Duration // applied before the command
		args    []string
		want    resp.Reply
	}{
		// SET options, TTL/PTTL, rounding
		{0, []string{"TTL", "k"}, resp.Integer(-2)},
		{0, []string{"PTTL", "k"}, resp.Integer(-2)},
		{0, []string{"SET", "k", "v", "EX", "10"}, resp.SimpleString("OK")},
		{0, []string{"TTL", "k"}, resp.Integer(10)},
		{0, []string{"PTTL", "k"}, resp.Integer(10_000)},
		{1500 * time.Millisecond, []string{"PTTL", "k"}, resp.Integer(8500)},
		{0, []string{"TTL", "k"}, resp.Integer(9)}, // 8.5s rounds to 9
		{0, []string{"SET", "k", "v"}, resp.SimpleString("OK")},
		{0, []string{"TTL", "k"}, resp.Integer(-1)}, // plain SET clears TTL
		{0, []string{"SET", "k", "v", "px", "100"}, resp.SimpleString("OK")},
		{100 * time.Millisecond, []string{"GET", "k"}, resp.BulkString("v")},
		{time.Millisecond, []string{"GET", "k"}, resp.NullBulk{}},
		{0, []string{"SET", "k", "v", "EXAT", "1700000100"}, resp.SimpleString("OK")},
		{0, []string{"TTL", "k"}, resp.Integer(98)}, // clock +1.601s: 98.399s left
		{0, []string{"SET", "k", "v", "PXAT", "1700000005000"}, resp.SimpleString("OK")},
		{0, []string{"PTTL", "k"}, resp.Integer(3399)},
		{0, []string{"SET", "k", "v", "PXAT", "1"}, resp.SimpleString("OK")}, // past: gone
		{0, []string{"GET", "k"}, resp.NullBulk{}},

		// SET errors
		{0, []string{"SET", "k", "v", "EX"}, resp.Error("ERR syntax error")},
		{0, []string{"SET", "k", "v", "EX", "abc"}, resp.Error("ERR value is not an integer or out of range")},
		{0, []string{"SET", "k", "v", "EX", "9223372036854775808"}, resp.Error("ERR value is not an integer or out of range")},
		{0, []string{"SET", "k", "v", "EX", "0"}, resp.Error("ERR invalid expire time in 'set' command")},
		{0, []string{"SET", "k", "v", "PX", "-5"}, resp.Error("ERR invalid expire time in 'set' command")},
		{0, []string{"SET", "k", "v", "EX", "9223372036854775"}, resp.Error("ERR invalid expire time in 'set' command")},
		{0, []string{"SET", "k", "v", "EX", "10", "PX", "10"}, resp.Error("ERR syntax error")},
		{0, []string{"SET", "k", "v", "NX"}, resp.Error("ERR syntax error")},
		{0, []string{"GET", "k"}, resp.NullBulk{}}, // failed SETs stored nothing

		// EXPIRE / PEXPIRE / PERSIST
		{0, []string{"EXPIRE", "k", "10"}, resp.Integer(0)},
		{0, []string{"SET", "k", "v"}, resp.SimpleString("OK")},
		{0, []string{"PERSIST", "k"}, resp.Integer(0)},
		{0, []string{"EXPIRE", "k", "10"}, resp.Integer(1)},
		{0, []string{"TTL", "k"}, resp.Integer(10)},
		{0, []string{"PEXPIRE", "k", "2500"}, resp.Integer(1)},
		{0, []string{"PTTL", "k"}, resp.Integer(2500)},
		{0, []string{"PERSIST", "k"}, resp.Integer(1)},
		{0, []string{"TTL", "k"}, resp.Integer(-1)},
		{0, []string{"EXPIRE", "k", "0"}, resp.Integer(1)}, // non-positive deletes
		{0, []string{"GET", "k"}, resp.NullBulk{}},
		{0, []string{"EXPIRE", "k", "-1"}, resp.Integer(0)},

		// EXPIRE / TTL errors
		{0, []string{"EXPIRE", "k", "abc"}, resp.Error("ERR value is not an integer or out of range")},
		{0, []string{"SET", "k", "v"}, resp.SimpleString("OK")},
		{0, []string{"EXPIRE", "k", "9223372036854775"}, resp.Error("ERR invalid expire time in 'expire' command")},
		{0, []string{"EXPIRE", "k"}, resp.Error("ERR wrong number of arguments for 'expire' command")},
		{0, []string{"PEXPIRE", "k", "1", "2"}, resp.Error("ERR wrong number of arguments for 'pexpire' command")},
		{0, []string{"TTL"}, resp.Error("ERR wrong number of arguments for 'ttl' command")},
		{0, []string{"PERSIST", "a", "b"}, resp.Error("ERR wrong number of arguments for 'persist' command")},
	}

	clk := &fakeClock{t: time.UnixMilli(1_700_000_000_000)}
	s := server.New(cache.NewLRUCache(10, cache.WithClock(clk.Now)))
	for i, st := range steps {
		clk.Advance(st.advance)
		if got := s.Execute(st.args); got != st.want {
			t.Errorf("step %d: Execute(%q) = %#v; want %#v", i, st.args, got, st.want)
		}
	}
}

// TTLs survive save/load as absolute times; keys dead by load time vanish
func TestSnapshotKeepsTTL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dump.txt")
	clk := &fakeClock{t: time.UnixMilli(1_700_000_000_000)}

	src := server.New(cache.NewLRUCache(10, cache.WithClock(clk.Now)))
	for _, args := range [][]string{
		{"SET", "plain", "1"},
		{"SET", "long", "2", "EX", "100"},
		{"SET", "short", "3", "PX", "500"},
	} {
		src.Execute(args)
	}
	if err := src.SaveSnapshot(path); err != nil {
		t.Fatal(err)
	}

	// "downtime": 2s pass before restart; short died meanwhile
	clk.Advance(2 * time.Second)
	dst := server.New(cache.NewLRUCache(10, cache.WithClock(clk.Now)))
	if err := dst.LoadSnapshot(path); err != nil {
		t.Fatal(err)
	}
	for _, st := range []struct {
		args []string
		want resp.Reply
	}{
		{[]string{"TTL", "plain"}, resp.Integer(-1)},
		{[]string{"PTTL", "long"}, resp.Integer(98_000)}, // absolute: downtime counted
		{[]string{"GET", "long"}, resp.BulkString("2")},
		{[]string{"TTL", "short"}, resp.Integer(-2)},
	} {
		if got := dst.Execute(st.args); got != st.want {
			t.Errorf("after reload, Execute(%q) = %#v; want %#v", st.args, got, st.want)
		}
	}
}
