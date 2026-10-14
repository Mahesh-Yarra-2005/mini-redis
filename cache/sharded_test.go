package cache_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"reflect"
	"sync"
	"testing"
	"time"

	"mini-redis/cache"
)

// published FNV-1a 64-bit test vectors: our hash is the real one
func TestFNV1aVectors(t *testing.T) {
	for in, want := range map[string]uint64{
		"":       0xcbf29ce484222325,
		"a":      0xaf63dc4c8601ec8c,
		"foobar": 0x85944171f73967e8,
	} {
		if got := cache.FNV1a(in); got != want {
			t.Errorf("fnv1a(%q) = %#x; want %#x", in, got, want)
		}
	}
}

// routing must never change between builds: replay depends on it
func TestShardRoutingIsStable(t *testing.T) {
	s := cache.NewSharded(1000, 16)
	// golden values from Go's standard hash/fnv, frozen: a change in
	// routing would silently break replay of existing logs
	want := map[string]int{"": 5, "a": 12, "foobar": 8, "user:42": 2}
	for k, w := range want {
		if got := s.ShardOf(k); got != w {
			t.Errorf("ShardOf(%q) = %d; want %d", k, got, w)
		}
	}
	// and the spread is reasonable: 16k keys, every shard within 20% of fair
	counts := make([]int, 16)
	for _, k := range makeKeys(16_000) {
		counts[s.ShardOf(k)]++
	}
	for i, n := range counts {
		if n < 800 || n > 1200 {
			t.Errorf("shard %d got %d of 16000 keys; want about 1000", i, n)
		}
	}
}

func TestShardCapacitiesSumExactly(t *testing.T) {
	for _, tc := range []struct{ capacity, shards, wantShards int }{
		{100, 16, 16}, {10, 4, 4}, {16, 16, 16}, {3, 16, 3}, {1, 8, 1},
	} {
		s := cache.NewSharded(tc.capacity, tc.shards)
		caps := s.ShardCapacities()
		sum, lo, hi := 0, caps[0], caps[0]
		for _, c := range caps {
			sum += c
			lo, hi = min(lo, c), max(hi, c)
		}
		if len(caps) != tc.wantShards || sum != tc.capacity || hi-lo > 1 {
			t.Errorf("NewSharded(%d, %d): caps %v; want %d shards summing to %d, differing by <= 1",
				tc.capacity, tc.shards, caps, tc.wantShards, tc.capacity)
		}
	}
}

// Differential test: with room for every key (no eviction), sharded and
// single cache must agree on every return value and on final state.
func TestShardedMatchesSingleCache(t *testing.T) {
	clk := newFakeClock()
	one := cache.NewLRUCache(1000, cache.WithClock(clk.Now))
	many := cache.NewSharded(1000, 16, cache.WithClock(clk.Now))
	keys := makeKeys(50)
	r := rand.New(rand.NewPCG(3, 4))

	asMap := func(es []cache.Entry) map[string]cache.Entry {
		m := map[string]cache.Entry{}
		for _, e := range es {
			m[e.Key] = e
		}
		return m
	}
	for i := 0; i < 20_000; i++ {
		k := keys[r.IntN(len(keys))]
		at := clk.Now().Add(time.Duration(r.IntN(3000)-500) * time.Millisecond)
		var a, b any
		switch r.IntN(9) {
		case 0:
			one.Set(k, k)
			many.Set(k, k)
		case 1:
			one.SetWithExpiry(k, "t", at)
			many.SetWithExpiry(k, "t", at)
		case 2:
			v1, ok1 := one.Get(k)
			v2, ok2 := many.Get(k)
			a, b = [2]any{v1, ok1}, [2]any{v2, ok2}
		case 3:
			a, b = one.Del(k), many.Del(k)
		case 4:
			a, b = one.Expire(k, at), many.Expire(k, at)
		case 5:
			a, b = one.Persist(k), many.Persist(k)
		case 6:
			t1, ok1 := one.ExpireTime(k)
			t2, ok2 := many.ExpireTime(k)
			a, b = [2]any{t1, ok1}, [2]any{t2, ok2}
		case 7:
			one.DeleteExpired(20)
			many.DeleteExpired(20)
		case 8:
			clk.Advance(time.Duration(r.IntN(200)) * time.Millisecond)
		}
		if a != b {
			t.Fatalf("op %d on %q: single %v, sharded %v", i, k, a, b)
		}
	}
	if got, want := asMap(many.Entries()), asMap(one.Entries()); !reflect.DeepEqual(got, want) {
		t.Errorf("final state differs\n sharded %+v\n  single %+v", got, want)
	}
	if err := many.CheckInvariants(); err != nil {
		t.Fatal(err)
	}
}

// eviction is per shard: a full shard evicts its own LRU key only
func TestShardedEvictsWithinShard(t *testing.T) {
	s := cache.NewSharded(8, 4) // 2 keys per shard
	var same []string           // keys of shard 0
	other := ""
	for _, k := range makeKeys(200) {
		switch {
		case s.ShardOf(k) == 0 && len(same) < 3:
			same = append(same, k)
		case s.ShardOf(k) == 1 && other == "":
			other = k
		}
	}
	s.Set(other, "x")
	s.Set(same[0], "1")
	s.Set(same[1], "2")
	s.Get(same[0])      // same[1] is now shard 0's LRU
	s.Set(same[2], "3") // shard 0 full: evicts same[1]

	if _, ok := s.Get(same[1]); ok {
		t.Error("shard's least recently used key survived")
	}
	for _, k := range []string{same[0], same[2], other} {
		if _, ok := s.Get(k); !ok {
			t.Errorf("%q evicted; only shard 0's LRU key should go", k)
		}
	}
}

func TestShardedConcurrentInvariants(t *testing.T) {
	clk := newFakeClock()
	s := cache.NewSharded(64, 8, cache.WithClock(clk.Now))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.RunExpiry(ctx, time.Millisecond)

	keys := makeKeys(200)
	var wg sync.WaitGroup
	for g := 0; g < 32; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := rand.New(rand.NewPCG(uint64(g), 9))
			for i := 0; i < 2000; i++ {
				k := keys[r.IntN(len(keys))]
				switch r.IntN(6) {
				case 0, 1:
					s.Set(k, k)
				case 2:
					s.SetWithExpiry(k, k, clk.Now().Add(time.Duration(r.IntN(20))*time.Millisecond))
				case 3:
					s.Get(k)
				case 4:
					s.Del(k)
				case 5:
					clk.Advance(time.Millisecond)
				}
			}
		}()
	}
	wg.Wait()
	if err := s.CheckInvariants(); err != nil {
		t.Fatal(err)
	}
	if n := s.Len(); n > 64 {
		t.Errorf("%d keys stored; capacity is 64", n)
	}
}

// Exclusive freezes every shard; two at once must not deadlock
func TestShardedExclusive(t *testing.T) {
	s := cache.NewSharded(100, 8)
	for _, k := range makeKeys(20) {
		s.Set(k, k)
	}

	inside := make(chan struct{})
	release := make(chan struct{})
	go s.Exclusive(func(es []cache.Entry) error {
		if len(es) != 20 {
			t.Errorf("Exclusive saw %d entries; want 20", len(es))
		}
		close(inside)
		<-release
		return nil
	})
	<-inside
	set := make(chan struct{})
	go func() { s.Set("blocked", "1"); close(set) }()
	select {
	case <-set:
		t.Error("Set completed while Exclusive held every shard")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	<-set

	// lock order is fixed: concurrent Exclusive + writers finish
	done := make(chan struct{})
	go func() {
		var wg sync.WaitGroup
		for i := 0; i < 16; i++ {
			wg.Add(2)
			go func() {
				defer wg.Done()
				for range 50 {
					s.Exclusive(func([]cache.Entry) error { return nil })
				}
			}()
			go func() {
				defer wg.Done()
				for j := range 50 {
					s.Set(fmt.Sprint("w", i, ":", j), "v")
				}
			}()
		}
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("deadlock: concurrent Exclusive calls never finished")
	}
}

func TestShardedLoggerAndNow(t *testing.T) {
	clk := newFakeClock()
	s := cache.NewSharded(100, 8, cache.WithClock(clk.Now))
	if !s.Now().Equal(clk.Now()) {
		t.Error("Now does not use the injected clock")
	}
	var mu sync.Mutex
	got := map[string]bool{}
	s.SetLogger(func(ch cache.Change) { mu.Lock(); got[ch.Key] = true; mu.Unlock() })
	for _, k := range makeKeys(50) {
		s.Set(k, k)
	}
	if len(got) != 50 {
		t.Errorf("logger saw %d keys; want 50 (every shard logs)", len(got))
	}
}
