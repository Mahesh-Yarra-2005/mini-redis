package server_test

import (
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"sync"
	"testing"
	"time"

	"mini-redis/cache"
	"mini-redis/resp"
	"mini-redis/server"
)

// newAOFServer starts a server logging to dir/appendonly.aof
func newAOFServer(t *testing.T, path string, capacity int, clk *fakeClock) *server.Server {
	t.Helper()
	return startAOF(t, path, cache.NewLRUCache(capacity, cache.WithClock(clk.Now)))
}

func startAOF(t *testing.T, path string, store server.Store) *server.Server {
	t.Helper()
	s := server.New(store)
	if err := s.EnableAOF(path); err != nil {
		t.Fatalf("EnableAOF: %v", err)
	}
	return s
}

// stores to run persistence tests against: same capacity semantics
// on every restart, so replay can be compared exactly
var storeKinds = []struct {
	name string
	make func(clk *fakeClock) server.Store
}{
	{"single", func(clk *fakeClock) server.Store { return cache.NewLRUCache(4, cache.WithClock(clk.Now)) }},
	{"sharded", func(clk *fakeClock) server.Store { return cache.NewSharded(8, 4, cache.WithClock(clk.Now)) }},
}

// state = live keys -> value + expiry, read without touching anything
func state(s *server.Server) map[string]cache.Entry {
	m := map[string]cache.Entry{}
	for _, e := range s.Entries() {
		m[e.Key] = e
	}
	return m
}

func fileSize(t *testing.T, path string) int64 {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Size()
}

// The key test: random history, then restart after random downtime.
// Replayed state must equal the original's state at that moment.
func TestAOFReplayEquivalence(t *testing.T) {
	for _, kind := range storeKinds {
		t.Run(kind.name, func(t *testing.T) { replayEquivalence(t, kind.make) })
	}
}

func replayEquivalence(t *testing.T, makeStore func(*fakeClock) server.Store) {
	keys := []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l"}
	for seed := uint64(0); seed < 200; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			r := rand.New(rand.NewPCG(seed, 7))
			path := filepath.Join(t.TempDir(), "appendonly.aof")
			clk := &fakeClock{t: time.UnixMilli(1_700_000_000_000)}
			orig := startAOF(t, path, makeStore(clk))

			for i := 0; i < 300; i++ {
				k := keys[r.IntN(len(keys))]
				n := strconv.Itoa(r.IntN(3000) - 500) // some <= 0
				pos := strconv.Itoa(r.IntN(3000) + 1)
				nowMs := clk.Now().UnixMilli()
				abs := strconv.FormatInt(nowMs+int64(r.IntN(4000)-1000), 10) // some past
				switch r.IntN(13) {
				case 0, 1:
					orig.Execute([]string{"SET", k, n})
				case 2:
					orig.Execute([]string{"SET", k, n, "EX", "2"})
				case 3:
					orig.Execute([]string{"SET", k, n, "PX", pos})
				case 4:
					orig.Execute([]string{"SET", k, n, "PXAT", abs})
				case 5:
					orig.Execute([]string{"SET", k, n, "EXAT", strconv.FormatInt(nowMs/1000+2, 10)})
				case 6:
					orig.Execute([]string{"DEL", k, keys[r.IntN(len(keys))]})
				case 7:
					orig.Execute([]string{"EXPIRE", k, strconv.Itoa(r.IntN(4) - 1)})
				case 8:
					orig.Execute([]string{"PEXPIRE", k, n})
				case 9:
					orig.Execute([]string{"PERSIST", k})
				case 10:
					orig.Execute([]string{"GET", k})
				case 11:
					orig.DeleteExpired()
				case 12:
					clk.Advance(time.Duration(r.IntN(800)) * time.Millisecond)
				}
			}
			if err := orig.CloseAOF(); err != nil {
				t.Fatal(err)
			}
			size := fileSize(t, path)

			clk.Advance(time.Duration(r.IntN(5000)) * time.Millisecond) // downtime
			want := state(orig)
			replayed := startAOF(t, path, makeStore(clk))
			if got := state(replayed); !reflect.DeepEqual(got, want) {
				t.Fatalf("replayed state differs\n got %+v\nwant %+v", got, want)
			}
			// replay must not append to the log it reads; close first so
			// anything wrongly buffered during replay reaches the file
			if err := replayed.CloseAOF(); err != nil {
				t.Fatal(err)
			}
			if got := fileSize(t, path); got != size {
				t.Errorf("file grew during load: %d -> %d", size, got)
			}
		})
	}
}

// review bug 1: PERSIST after short TTL, then downtime
func TestAOFPersistSurvivesDowntime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "appendonly.aof")
	clk := &fakeClock{t: time.UnixMilli(1_700_000_000_000)}
	s := newAOFServer(t, path, 4, clk)
	s.Execute([]string{"SET", "k", "v", "PX", "10000"})
	clk.Advance(5 * time.Second)
	s.Execute([]string{"PERSIST", "k"})
	s.CloseAOF()

	clk.Advance(time.Minute)
	got := newAOFServer(t, path, 4, clk)
	if r := got.Execute([]string{"TTL", "k"}); r != resp.Integer(-1) {
		t.Errorf("TTL after replay = %#v; want -1 (key kept, no expiry)", r)
	}
}

// review bug 2: evicting next to a key the sweeper removed unlogged
func TestAOFEvictionNextToExpiredKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "appendonly.aof")
	clk := &fakeClock{t: time.UnixMilli(1_700_000_000_000)}
	s := newAOFServer(t, path, 2, clk)
	s.Execute([]string{"SET", "b", "1"})
	s.Execute([]string{"SET", "a", "1", "PX", "10"})
	clk.Advance(20 * time.Millisecond)
	s.DeleteExpired()
	s.Execute([]string{"SET", "c", "1"})
	want := state(s)
	s.CloseAOF()

	got := newAOFServer(t, path, 2, clk)
	if !reflect.DeepEqual(state(got), want) {
		t.Errorf("replayed %+v; want %+v (b must survive)", state(got), want)
	}
}

// exact log contents: whole-state records only, no-ops absent
func TestAOFRecordFormat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "appendonly.aof")
	clk := &fakeClock{t: time.UnixMilli(1_700_000_000_000)}
	s := newAOFServer(t, path, 1, clk)
	for _, args := range [][]string{
		{"SET", "a", "1", "EX", "10"}, // -> SET a 1 PXAT t+10s
		{"PERSIST", "a"},              // -> SET a 1
		{"EXPIRE", "a", "5"},          // -> SET a 1 PXAT t+5s
		{"GET", "a"},                  // nothing
		{"DEL", "nope"},               // nothing
		{"SET", "b", "2"},             // capacity 1: DEL a, SET b 2
		{"EXPIRE", "b", "0"},          // -> DEL b
	} {
		s.Execute(args)
	}
	s.CloseAOF()

	var want []byte
	for _, rec := range [][]string{
		{"SET", "a", "1", "PXAT", "1700000010000"},
		{"SET", "a", "1"},
		{"SET", "a", "1", "PXAT", "1700000005000"},
		{"DEL", "a"},
		{"SET", "b", "2"},
		{"DEL", "b"},
	} {
		want = resp.AppendArray(want, rec...)
	}
	got, _ := os.ReadFile(path)
	if string(got) != string(want) {
		t.Errorf("AOF =\n%q\nwant\n%q", got, want)
	}
}

// crash mid-append at every possible byte: load keeps the complete
// prefix and truncates exactly at the last whole record
func TestAOFTornTailEveryOffset(t *testing.T) {
	records := [][]string{
		{"SET", "a", "1"},
		{"SET", "b", "hello world"},
		{"DEL", "a"},
		{"SET", "c", "x", "PXAT", "9999999999999"},
	}
	var full []byte
	var ends []int // byte offset where each record ends
	for _, rec := range records {
		full = resp.AppendArray(full, rec...)
		ends = append(ends, len(full))
	}

	for cut := 0; cut <= len(full); cut++ {
		complete, boundary := 0, 0
		for complete < len(ends) && ends[complete] <= cut {
			boundary = ends[complete]
			complete++
		}
		path := filepath.Join(t.TempDir(), "appendonly.aof")
		os.WriteFile(path, full[:cut], 0o644)

		// expected: apply only the complete records
		ref := server.New(cache.NewLRUCache(10))
		for _, rec := range records[:complete] {
			ref.Execute(rec)
		}
		clk := &fakeClock{t: time.UnixMilli(1_700_000_000_000)}
		s := newAOFServer(t, path, 10, clk)
		if got, want := state(s), state(ref); !reflect.DeepEqual(got, want) {
			t.Errorf("cut %d: state %+v; want %+v", cut, got, want)
		}
		if got := fileSize(t, path); got != int64(boundary) {
			t.Errorf("cut %d: file size %d after load; want %d", cut, got, boundary)
		}
		s.CloseAOF()
	}
}

// garbage in the middle is not a torn tail: refuse to start
func TestAOFCorruptionStopsLoad(t *testing.T) {
	var data []byte
	data = resp.AppendArray(data, "SET", "a", "1")
	mid := len(data)
	data = resp.AppendArray(data, "SET", "b", "2")
	data = resp.AppendArray(data, "SET", "c", "3")

	for name, corrupt := range map[string][]byte{
		"flipped type byte": append(append(append([]byte{}, data[:mid]...), 'X'), data[mid+1:]...),
		"inline line":       append(append(append([]byte{}, data[:mid]...), "SET x 1\r\n"...), data[mid:]...),
		"unknown command":   append(resp.AppendArray(nil, "FLUSHALL"), data...),
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "appendonly.aof")
			os.WriteFile(path, corrupt, 0o644)
			s := server.New(cache.NewLRUCache(10))
			if err := s.EnableAOF(path); err == nil {
				t.Fatal("EnableAOF on corrupt file = nil; want error")
			}
			if got, _ := os.ReadFile(path); string(got) != string(corrupt) {
				t.Error("corrupt file was modified; must be left for inspection")
			}
		})
	}
}

// first start with AOF: legacy dump.txt becomes the log's base
func TestAOFMigratesLegacySnapshot(t *testing.T) {
	dir := t.TempDir()
	dump := filepath.Join(dir, "dump.txt")
	os.WriteFile(dump, []byte("SET old 1\n"), 0o644) // pre-RESP inline format
	path := filepath.Join(dir, "appendonly.aof")

	s := server.New(cache.NewLRUCache(10), server.WithSnapshotFile(dump))
	if err := s.EnableAOF(path); err != nil {
		t.Fatal(err)
	}
	s.CloseAOF()

	// next start: AOF alone must hold the key
	os.Remove(dump)
	again := server.New(cache.NewLRUCache(10))
	if err := again.EnableAOF(path); err != nil {
		t.Fatal(err)
	}
	if got := again.Execute([]string{"GET", "old"}); got != resp.BulkString("1") {
		t.Errorf("GET old = %#v; want \"1\" (migrated into AOF)", got)
	}
}

// reply reaches client only after its record reached the OS
func TestAOFWriteBeforeReply(t *testing.T) {
	path := filepath.Join(t.TempDir(), "appendonly.aof")
	s := server.New(cache.NewLRUCache(100))
	if err := s.EnableAOF(path); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go s.Serve(ln)
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	r := resp.NewReader(conn)

	want := []byte{}
	for i := 0; i < 50; i++ {
		v := strconv.Itoa(i)
		conn.Write(resp.AppendArray(nil, "SET", "k"+v, v))
		if _, err := r.ReadReply(); err != nil {
			t.Fatal(err)
		}
		want = resp.AppendArray(want, "SET", "k"+v, v)
		// no Close/flush from the test: file must already hold it
		if got, _ := os.ReadFile(path); string(got) != string(want) {
			t.Fatalf("after reply %d, AOF has %d bytes; want %d", i, len(got), len(want))
		}
	}
}

// many writers, many shards, evictions and TTLs at once: shards log in
// parallel, so per-key order is all that holds the log together
func TestAOFConcurrentShardedReplay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "appendonly.aof")
	clk := &fakeClock{t: time.UnixMilli(1_700_000_000_000)}
	mk := func() server.Store { return cache.NewSharded(40, 8, cache.WithClock(clk.Now)) }
	s := startAOF(t, path, mk())

	var wg sync.WaitGroup
	for w := 0; w < 16; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := rand.New(rand.NewPCG(uint64(w), 3))
			for i := 0; i < 1000; i++ {
				k := fmt.Sprint("k", r.IntN(120)) // > 40: evictions
				v := fmt.Sprint(w, ":", i)
				switch r.IntN(6) {
				case 0:
					s.Execute([]string{"DEL", k})
				case 1:
					s.Execute([]string{"SET", k, v, "PX", fmt.Sprint(1 + r.IntN(50))})
				case 2:
					s.Execute([]string{"EXPIRE", k, fmt.Sprint(r.IntN(3) - 1)})
				case 3:
					s.Execute([]string{"PERSIST", k})
				default:
					s.Execute([]string{"SET", k, v})
				}
				if i%100 == 0 {
					clk.Advance(10 * time.Millisecond)
				}
			}
		}()
	}
	wg.Wait()
	want := state(s)
	if err := s.CloseAOF(); err != nil {
		t.Fatal(err)
	}
	if got := state(startAOF(t, path, mk())); !reflect.DeepEqual(got, want) {
		t.Errorf("sharded replay differs\n got %+v\nwant %+v", got, want)
	}
}
