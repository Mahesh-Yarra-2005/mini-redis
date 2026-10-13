package cache_test

import (
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"mini-redis/cache"
)

// fakeClock: tests move time instantly, never sleep
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{t: time.UnixMilli(1_700_000_000_000)}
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

func newTTLCache(capacity int) (*cache.LRUCache, *fakeClock) {
	clk := newFakeClock()
	return cache.NewLRUCache(capacity, cache.WithClock(clk.Now)), clk
}

func TestExpiryBoundary(t *testing.T) {
	c, clk := newTTLCache(2)
	c.SetWithExpiry("a", "1", clk.Now().Add(10*time.Second))

	clk.Advance(10 * time.Second) // exactly at expiry: still alive
	if _, ok := c.Get("a"); !ok {
		t.Fatal("key gone at its expiry time; want alive until clock passes it")
	}
	clk.Advance(time.Millisecond)
	if v, ok := c.Get("a"); ok {
		t.Errorf("Get after expiry = %q, true; want absent", v)
	}
}

func TestSetClearsExpiry(t *testing.T) {
	c, clk := newTTLCache(2)
	c.SetWithExpiry("a", "1", clk.Now().Add(time.Second))
	c.Set("a", "2")
	clk.Advance(time.Hour)
	if v, ok := c.Get("a"); !ok || v != "2" {
		t.Errorf("Get = %q, %v; want \"2\", true (plain Set clears TTL)", v, ok)
	}
}

func TestSetWithPastExpiry(t *testing.T) {
	c, clk := newTTLCache(1)
	c.Set("b", "keep")
	c.SetWithExpiry("c", "dead", clk.Now().Add(-time.Second))
	if _, ok := c.Get("c"); ok {
		t.Error("key set with past expiry is readable")
	}
	if _, ok := c.Get("b"); !ok {
		t.Error("dead key evicted a live one")
	}

	// existing key + past expiry: key removed
	c.SetWithExpiry("b", "x", clk.Now().Add(-time.Second))
	if _, ok := c.Get("b"); ok {
		t.Error("existing key still readable after set with past expiry")
	}
}

func TestExpireAndPersist(t *testing.T) {
	c, clk := newTTLCache(4)
	at := clk.Now().Add(time.Minute)

	if c.Expire("missing", at) {
		t.Error("Expire(missing) = true; want false")
	}
	if c.Persist("missing") {
		t.Error("Persist(missing) = true; want false")
	}

	c.Set("a", "1")
	if c.Persist("a") {
		t.Error("Persist of key without TTL = true; want false")
	}
	if !c.Expire("a", at) {
		t.Fatal("Expire(a) = false; want true")
	}
	if got, ok := c.ExpireTime("a"); !ok || !got.Equal(at) {
		t.Errorf("ExpireTime = %v, %v; want %v, true", got, ok, at)
	}
	if !c.Persist("a") {
		t.Error("Persist of key with TTL = false; want true")
	}
	if got, ok := c.ExpireTime("a"); !ok || !got.IsZero() {
		t.Errorf("ExpireTime after Persist = %v, %v; want zero time, true", got, ok)
	}

	// expiry in the past deletes now, still reports true
	if !c.Expire("a", clk.Now().Add(-time.Second)) {
		t.Error("Expire with past time = false; want true")
	}
	if _, ok := c.Get("a"); ok {
		t.Error("key readable after Expire with past time")
	}
}

func TestExpireTimeMissingKey(t *testing.T) {
	c, clk := newTTLCache(2)
	if _, ok := c.ExpireTime("x"); ok {
		t.Error("ExpireTime(missing) ok = true; want false")
	}
	c.SetWithExpiry("a", "1", clk.Now().Add(time.Second))
	clk.Advance(2 * time.Second)
	if _, ok := c.ExpireTime("a"); ok {
		t.Error("ExpireTime(expired) ok = true; want false")
	}
}

func TestExpireTimeDoesNotRefreshRecency(t *testing.T) {
	c, _ := newTTLCache(2)
	c.Set("a", "1")
	c.Set("b", "2")
	c.ExpireTime("a") // look only
	c.Set("c", "3")
	if _, ok := c.Get("a"); ok {
		t.Error("ExpireTime refreshed recency: a survived eviction")
	}
}

func TestDelOfExpiredKey(t *testing.T) {
	c, clk := newTTLCache(2)
	c.SetWithExpiry("a", "1", clk.Now().Add(time.Second))
	clk.Advance(2 * time.Second)
	if c.Del("a") {
		t.Error("Del of expired key = true; want false")
	}
}

func TestExpiredKeyFreesSlotWhenTouched(t *testing.T) {
	c, clk := newTTLCache(2)
	c.SetWithExpiry("a", "1", clk.Now().Add(time.Second))
	c.Set("b", "2")
	clk.Advance(2 * time.Second)
	c.Get("a") // lazy delete
	c.Set("c", "3")
	if _, ok := c.Get("b"); !ok {
		t.Error("b evicted; dead key a should have freed its slot")
	}
}

func TestEntriesSkipsExpired(t *testing.T) {
	c, clk := newTTLCache(4)
	c.Set("live", "1")
	c.SetWithExpiry("dead", "2", clk.Now().Add(time.Second))
	clk.Advance(2 * time.Second)

	got := c.Entries()
	if len(got) != 1 || got[0].Key != "live" {
		t.Errorf("Entries = %+v; want only live", got)
	}
}

func TestEntriesCarryExpiry(t *testing.T) {
	c, clk := newTTLCache(4)
	at := clk.Now().Add(time.Minute)
	c.Set("plain", "1")
	c.SetWithExpiry("ttl", "2", at)

	got := map[string]time.Time{}
	for _, e := range c.Entries() {
		got[e.Key] = e.ExpireAt
	}
	if !got["plain"].IsZero() {
		t.Errorf("plain key expiry = %v; want zero time", got["plain"])
	}
	if !got["ttl"].Equal(at) {
		t.Errorf("ttl key expiry = %v; want %v", got["ttl"], at)
	}
}

// copy, not a view: later changes don't leak into it
func TestEntriesIsACopy(t *testing.T) {
	c, _ := newTTLCache(4)
	c.Set("a", "1")
	snap := c.Entries()
	c.Set("a", "2")
	c.Del("a")
	if len(snap) != 1 || snap[0].Value != "1" {
		t.Errorf("snapshot = %+v; want [a=1] unchanged", snap)
	}
}

// random ops incl. TTLs: list, data, expires stay consistent
func TestInvariantsUnderRandomOps(t *testing.T) {
	c, clk := newTTLCache(8)
	keys := makeKeys(20)
	r := rand.New(rand.NewPCG(1, 2))

	for i := 0; i < 20_000; i++ {
		k := keys[r.IntN(len(keys))]
		ttl := time.Duration(r.IntN(2000)-200) * time.Millisecond // some past
		switch r.IntN(7) {
		case 0:
			c.Set(k, k)
		case 1:
			c.SetWithExpiry(k, k, clk.Now().Add(ttl))
		case 2:
			c.Get(k)
		case 3:
			c.Del(k)
		case 4:
			c.Expire(k, clk.Now().Add(ttl))
		case 5:
			c.Persist(k)
		case 6:
			clk.Advance(time.Duration(r.IntN(100)) * time.Millisecond)
		}
		if err := c.CheckInvariants(); err != nil {
			t.Fatalf("after op %d: %v", i, err)
		}
	}
}
