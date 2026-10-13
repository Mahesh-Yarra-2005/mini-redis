package cache_test

import (
	"reflect"
	"testing"
	"time"

	"mini-redis/cache"
)

func recordChanges(c *cache.LRUCache) *[]cache.Change {
	var got []cache.Change
	c.SetLogger(func(ch cache.Change) { got = append(got, ch) })
	return &got
}

func set(k, v string) cache.Change { return cache.Change{Key: k, Value: v} }
func setAt(k, v string, at time.Time) cache.Change {
	return cache.Change{Key: k, Value: v, ExpireAt: at}
}
func del(k string) cache.Change { return cache.Change{Key: k, Deleted: true} }

// every record carries the key's full state; no-ops emit nothing
func TestChangeRecords(t *testing.T) {
	c, clk := newTTLCache(2)
	got := recordChanges(c)
	t0 := clk.Now()
	later := t0.Add(time.Minute)

	c.Set("a", "1")
	c.SetWithExpiry("a", "2", later)
	c.Expire("a", t0.Add(time.Hour)) // logged as full SET with new expiry
	c.Persist("a")                   // logged as SET without expiry
	c.Persist("a")                   // no TTL: no-op
	c.Expire("missing", later)       // no key: no-op
	c.Del("missing")                 // no-op
	c.Get("a")                       // reads never emit
	c.ExpireTime("a")
	c.Set("b", "1")
	c.Set("c", "1")                                 // full: evicts a, DEL first
	c.Expire("b", t0.Add(-time.Second))             // past: deletes
	c.SetWithExpiry("c", "x", t0.Add(-time.Second)) // past: removes existing
	c.SetWithExpiry("d", "x", t0.Add(-time.Second)) // past, absent: no-op
	c.Set("e", "1")
	c.Del("e")

	want := []cache.Change{
		set("a", "1"),
		setAt("a", "2", later),
		setAt("a", "2", t0.Add(time.Hour)),
		set("a", "2"),
		set("b", "1"),
		del("a"), set("c", "1"),
		del("b"),
		del("c"),
		set("e", "1"),
		del("e"),
	}
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("changes:\n got %+v\nwant %+v", *got, want)
	}
}

// expiry deletions are silent: replay reproduces them
func TestExpiryDeletionsEmitNothing(t *testing.T) {
	c, clk := newTTLCache(4)
	c.SetWithExpiry("lazy", "1", clk.Now().Add(time.Second))
	c.SetWithExpiry("swept", "1", clk.Now().Add(time.Second))
	got := recordChanges(c)
	clk.Advance(2 * time.Second)

	c.Get("lazy")
	c.DeleteExpired(20)
	if len(*got) != 0 {
		t.Errorf("expiry deletions emitted %+v; want nothing", *got)
	}
}
