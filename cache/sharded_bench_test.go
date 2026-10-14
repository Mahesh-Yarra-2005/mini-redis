package cache_test

import (
	"fmt"
	"math/rand/v2"
	"testing"

	"mini-redis/cache"
)

// same workloads as lru_bench_test.go, at several shard counts;
// shards=1 is the old single-lock cache behind the same API
func benchSharded(b *testing.B, mixed bool) {
	for _, n := range []int{1, 4, 16, 64} {
		b.Run(fmt.Sprintf("shards=%d", n), func(b *testing.B) {
			keys := makeKeys(benchKeys)
			c := cache.NewSharded(benchKeys, n)
			for _, k := range keys {
				c.Set(k, k)
			}
			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				i := rand.IntN(benchKeys)
				for pb.Next() {
					k := keys[i%benchKeys]
					if mixed && i%5 == 0 {
						c.Set(k, k)
					} else {
						c.Get(k)
					}
					i++
				}
			})
		})
	}
}

func BenchmarkShardedGet(b *testing.B)   { benchSharded(b, false) }
func BenchmarkShardedMixed(b *testing.B) { benchSharded(b, true) }
