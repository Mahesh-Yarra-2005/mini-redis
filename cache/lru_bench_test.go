package cache_test

import (
	"math/rand/v2"
	"testing"

	"mini-redis/cache"
)

const benchKeys = 10_000

// goroutine count = GOMAXPROCS; vary with -cpu 1,2,4,8
func BenchmarkGet(b *testing.B) {
	keys := makeKeys(benchKeys)
	c := cache.NewLRUCache(benchKeys)
	for _, k := range keys {
		c.Set(k, k)
	}
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		i := rand.IntN(benchKeys)
		for pb.Next() {
			c.Get(keys[i%benchKeys])
			i++
		}
	})
}

// keyspace 2x capacity: most sets evict
func BenchmarkSet(b *testing.B) {
	keys := makeKeys(2 * benchKeys)
	c := cache.NewLRUCache(benchKeys)
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		i := rand.IntN(len(keys))
		for pb.Next() {
			k := keys[i%len(keys)]
			c.Set(k, k)
			i++
		}
	})
}

// read-heavy cache load: 80% get, 20% set
func BenchmarkMixed(b *testing.B) {
	keys := makeKeys(benchKeys)
	c := cache.NewLRUCache(benchKeys)
	for _, k := range keys {
		c.Set(k, k)
	}
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		i := rand.IntN(benchKeys)
		for pb.Next() {
			k := keys[i%benchKeys]
			if i%5 == 0 {
				c.Set(k, k)
			} else {
				c.Get(k)
			}
			i++
		}
	})
}
