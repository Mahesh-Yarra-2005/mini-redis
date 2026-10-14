package server_test

import (
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"mini-redis/cache"
	"mini-redis/resp"
	"mini-redis/server"
)

func TestBGRewriteAOF(t *testing.T) {
	path := filepath.Join(t.TempDir(), "appendonly.aof")
	clk := &fakeClock{t: time.UnixMilli(1_700_000_000_000)}
	s := newAOFServer(t, path, 100, clk)
	// churn: 500 overwrites of 10 keys, some TTLs, some deletes
	for i := 0; i < 500; i++ {
		k := fmt.Sprint("k", i%10)
		s.Execute([]string{"SET", k, fmt.Sprint(i)})
		if i%7 == 0 {
			s.Execute([]string{"EXPIRE", k, "100"})
		}
	}
	s.Execute([]string{"DEL", "k3"})
	s.Execute([]string{"SET", "short", "x", "PX", "10"})
	clk.Advance(time.Second) // short is dead: must not be rewritten
	if err := s.FlushAOF(); err != nil {
		t.Fatal(err)
	}
	before := fileSize(t, path)

	if got := s.Execute([]string{"BGREWRITEAOF"}); got != resp.SimpleString("OK") {
		t.Fatalf("BGREWRITEAOF = %#v; want OK", got)
	}
	after := fileSize(t, path)
	if after >= before/10 {
		t.Errorf("log %d -> %d bytes; want at least 10x smaller", before, after)
	}

	s.Execute([]string{"SET", "after", "rewrite"}) // appends to new file
	want := state(s)
	s.CloseAOF()
	got := newAOFServer(t, path, 100, clk)
	if !reflect.DeepEqual(state(got), want) {
		t.Errorf("replayed %+v\nwant %+v", state(got), want)
	}
	t.Logf("log %d -> %d bytes", before, after)
}

func TestBGRewriteAOFErrors(t *testing.T) {
	s := server.New(cache.NewLRUCache(10))
	if got := s.Execute([]string{"BGREWRITEAOF"}); got != resp.Error("ERR append only file is disabled") {
		t.Errorf("without AOF = %#v", got)
	}
	if got := s.Execute([]string{"BGREWRITEAOF", "x"}); got != resp.Error("ERR wrong number of arguments for 'bgrewriteaof' command") {
		t.Errorf("with argument = %#v", got)
	}
}

// writers and repeated rewrites at once: nothing lost or reordered
func TestBGRewriteAOFConcurrentWrites(t *testing.T) {
	for _, shards := range []int{1, 8} {
		t.Run(fmt.Sprint(shards, "shards"), func(t *testing.T) { rewriteConcurrent(t, shards) })
	}
}

func rewriteConcurrent(t *testing.T, shards int) {
	path := filepath.Join(t.TempDir(), "appendonly.aof")
	clk := &fakeClock{t: time.UnixMilli(1_700_000_000_000)}
	mk := func() server.Store { return cache.NewSharded(50, shards, cache.WithClock(clk.Now)) }
	s := startAOF(t, path, mk())

	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := rand.New(rand.NewPCG(uint64(w), 1))
			for i := 0; i < 500; i++ {
				k := fmt.Sprint("k", r.IntN(80)) // >50: evictions too
				switch r.IntN(4) {
				case 0:
					s.Execute([]string{"DEL", k})
				case 1:
					s.Execute([]string{"SET", k, fmt.Sprint(i), "EX", "50"})
				default:
					s.Execute([]string{"SET", k, fmt.Sprint(w, ":", i)})
				}
			}
		}()
	}
	stop, done := make(chan struct{}), make(chan struct{})
	rewrites := 0
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				if got := s.Execute([]string{"BGREWRITEAOF"}); got != resp.SimpleString("OK") {
					t.Errorf("BGREWRITEAOF = %#v", got)
				}
				rewrites++
				time.Sleep(time.Millisecond) // let writers in between

			}
		}
	}()
	wg.Wait()
	close(stop)
	<-done

	want := state(s)
	if err := s.CloseAOF(); err != nil {
		t.Fatal(err)
	}
	got := startAOF(t, path, mk())
	if !reflect.DeepEqual(state(got), want) {
		t.Errorf("replay after concurrent rewrites differs\n got %+v\nwant %+v", state(got), want)
	}
	t.Logf("%d rewrites during 4000 writes", rewrites)
}
