package cache

import (
	"context"
	"fmt"
	"time"
)

// DefaultShards is the server's shard count. A constant on purpose:
// changing it remaps keys, so existing logs could replay differently.
const DefaultShards = 16

// Sharded splits keys across independent LRU shards, each with its
// own lock: operations on different shards never wait for each other.
type Sharded struct {
	shards []*LRUCache
}

// NewSharded splits capacity exactly across n shards (fewer if
// capacity < n). LRU is per shard: approximate global LRU.
func NewSharded(capacity, n int, opts ...Option) *Sharded {
	if capacity < 1 || n < 1 {
		panic(fmt.Sprintf("cache: need capacity and shards >= 1, got %d, %d", capacity, n))
	}
	n = min(n, capacity) // every shard holds at least one key
	s := &Sharded{shards: make([]*LRUCache, n)}
	for i := range s.shards {
		// first capacity%n shards take one extra: sum is exact
		c := capacity / n
		if i < capacity%n {
			c++
		}
		s.shards[i] = NewLRUCache(c, opts...)
	}
	return s
}

// fnv1a is 64-bit FNV-1a: no seed, so a key maps to the same shard
// on every run. Replay depends on that.
func fnv1a(s string) uint64 {
	h := uint64(14695981039346656037)
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= 1099511628211
	}
	return h
}

func (s *Sharded) shard(key string) *LRUCache {
	return s.shards[fnv1a(key)%uint64(len(s.shards))]
}

func (s *Sharded) Get(key string) (string, bool) { return s.shard(key).Get(key) }
func (s *Sharded) Set(key, value string)         { s.shard(key).Set(key, value) }
func (s *Sharded) Del(key string) bool           { return s.shard(key).Del(key) }
func (s *Sharded) Persist(key string) bool       { return s.shard(key).Persist(key) }

func (s *Sharded) SetWithExpiry(key, value string, at time.Time) {
	s.shard(key).SetWithExpiry(key, value, at)
}

func (s *Sharded) Expire(key string, at time.Time) bool {
	return s.shard(key).Expire(key, at)
}

func (s *Sharded) ExpireTime(key string) (time.Time, bool) {
	return s.shard(key).ExpireTime(key)
}

// Now is the shared clock (every shard got the same option).
func (s *Sharded) Now() time.Time { return s.shards[0].Now() }

// KeyCount returns the total number of keys across all shards.
func (s *Sharded) KeyCount() int {
	total := 0
	for _, sh := range s.shards {
		total += sh.KeyCount()
	}
	return total
}

// ShardCount returns the number of shards.
func (s *Sharded) ShardCount() int {
	return len(s.shards)
}

// Entries copies live keys shard by shard: each key consistent, not
// one global instant. LRU order kept within each shard.
func (s *Sharded) Entries() []Entry {
	var out []Entry
	for _, sh := range s.shards {
		out = append(out, sh.Entries()...)
	}
	return out
}

// Exclusive locks every shard, always in index order (two callers can
// never deadlock), then runs fn on one consistent copy.
func (s *Sharded) Exclusive(fn func([]Entry) error) error {
	for _, sh := range s.shards {
		sh.mu.Lock()
	}
	defer func() {
		for i := len(s.shards) - 1; i >= 0; i-- {
			s.shards[i].mu.Unlock()
		}
	}()
	var all []Entry
	for _, sh := range s.shards {
		all = append(all, sh.entriesLocked()...)
	}
	return fn(all)
}

// SetLogger installs fn on every shard. Shards log in parallel:
// fn must be safe for concurrent use.
func (s *Sharded) SetLogger(fn func(Change)) {
	for _, sh := range s.shards {
		sh.SetLogger(fn)
	}
}

// DeleteExpired runs one sweep round on each shard.
func (s *Sharded) DeleteExpired(sample int) (deleted, sampled int) {
	for _, sh := range s.shards {
		d, n := sh.DeleteExpired(sample)
		deleted += d
		sampled += n
	}
	return deleted, sampled
}

// RunExpiry runs one sweeper cycle per shard every interval.
func (s *Sharded) RunExpiry(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			for _, sh := range s.shards {
				sh.expireCycle()
			}
		}
	}
}
