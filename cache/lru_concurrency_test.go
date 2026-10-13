package cache_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"sync"
	"testing"
	"time"
)

// many goroutines, small cache: races + evictions
func TestConcurrentAccess(t *testing.T) {
	const (
		goroutines = 50
		opsEach    = 2000
		capacity   = 20
		keyspace   = 100
	)
	c, clk := newTTLCache(capacity)
	keys := makeKeys(keyspace)

	// sweeper competes with clients for the lock
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go c.RunExpiry(ctx, time.Millisecond)

	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := rand.New(rand.NewPCG(uint64(g), 0))
			for i := 0; i < opsEach; i++ {
				k := keys[r.IntN(keyspace)]
				ttl := time.Duration(r.IntN(50)) * time.Millisecond
				switch r.IntN(7) {
				case 0:
					c.Set(k, k)
				case 1:
					if v, ok := c.Get(k); ok && v != k {
						t.Errorf("Get(%q) = %q; want %q", k, v, k)
					}
				case 2:
					c.Del(k)
				case 3:
					c.SetWithExpiry(k, k, clk.Now().Add(ttl))
				case 4:
					c.Expire(k, clk.Now().Add(ttl))
				case 5:
					c.Persist(k)
				case 6:
					clk.Advance(time.Millisecond)
				}
			}
		}()
	}
	wg.Wait()

	if err := c.CheckInvariants(); err != nil {
		t.Fatal(err)
	}

	present := 0
	for _, k := range keys {
		if _, ok := c.Get(k); ok {
			present++
		}
	}
	if present > capacity {
		t.Errorf("%d keys present; capacity is %d", present, capacity)
	}
}

func makeKeys(n int) []string {
	keys := make([]string, n)
	for i := range keys {
		keys[i] = fmt.Sprintf("key:%d", i)
	}
	return keys
}
