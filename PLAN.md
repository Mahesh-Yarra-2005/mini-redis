# Phase 4: Concurrency at scale

Outcome: clients touching different keys stop blocking each other, so throughput grows with cores instead of shrinking, and the durability guarantees of Phase 3 still hold. Every claim is measured, and the next bottleneck is found with a profiler rather than guessed.

Earlier plans are archived in `plans/`.

Why now: the 1.2 baseline showed `Get` falling from about 22M operations per second on one core to about 3.7M on eight. Every operation takes one exclusive lock, and `Get` cannot use a read lock because it moves the key to the front of the LRU list. Extra cores only add contention.

## Design decisions for the whole phase

- **Shards.**
  - The keyspace is split across N independent shards, each a complete LRU cache with its own lock, list, TTL index and sweeper cursor.
  - A key always belongs to the same shard: `shard = hash(key) mod N`.
  - Operations on keys in different shards never wait for each other.
- **Fixed, deterministic hashing.**
  - The hash is FNV-1a with no random seed, and N is a constant, not a flag.
  - Reason: replay correctness from Phase 3 relies on each key landing in the same shard, with the same per-shard capacity, on every start. If assignments changed between runs, a shard could overflow during replay and evict a key the original server kept.
  - The cost: an attacker who knows the hash can craft keys that all land in one shard (hash flooding). Redis avoids this for its hash tables with a randomly seeded SipHash, but Redis does not shard its keyspace. Noted, not fixed.
- **Per-shard LRU is approximate global LRU.**
  - Eviction removes the least recently used key of the shard the new key belongs to, not of the whole cache.
  - Each shard holds `capacity / N` keys (rounded up), so an uneven spread can evict before the total reaches `capacity`.
  - The reference project and memcached-style caches make the same trade.
- **The AOF stays correct without a global lock.**
  - Each record is still produced under the lock of the shard that owns the key, so records for any one key stay in apply order.
  - Records for different keys may interleave in any order, which does not matter: every record states one key's full state, and a key's final state depends only on its own records.
  - Eviction `DEL`s are logged under the same shard lock as the `SET` that caused them.
  - The replay-equivalence property test is rerun with shards to check this argument rather than trust it.
- **Operations that need the whole cache lock every shard, always in index order.**
  - `BGREWRITEAOF` locks shards 0, 1, 2, … and only then copies, so the rewritten state is a single consistent moment. A fixed order means two such operations can never deadlock.
  - `Entries` for `SAVE` copies one shard at a time: each key is consistent, but the snapshot is not one global instant. That is acceptable because multi-key commands (`DEL a b`) were never atomic across keys anyway.
- **Measure, then profile.**
  - Go benchmarks compare one shard against several shard counts on 1, 2, 4 and 8 cores.
  - End-to-end runs with `redis-benchmark` (AOF off and on) show what clients actually gain.
  - Go's profiler (`pprof`), with CPU and mutex profiles, shows where time and lock waiting go next. The expected answer: with the cache lock split, the AOF's single lock becomes the bottleneck for writes.

## 4.1 Sharded cache

Learn: lock contention and why splitting a lock helps; hashing for partitioning; FNV-1a; why the hash must be deterministic here; approximate vs exact LRU; lock ordering and deadlock.

Design:
- `cache.Sharded`, holding N `*LRUCache` shards. It offers the same methods the server uses today: `Get`, `Set`, `SetWithExpiry`, `Del`, `Expire`, `Persist`, `ExpireTime`, `Entries`, `Exclusive`, `SetLogger`, `RunExpiry`, `DeleteExpired`, `Now`.
- Routing: FNV-1a over the key, computed inline without allocating.
- `NewSharded(capacity, shards, opts...)`, with `WithClock` applied to every shard.
- `Exclusive` locks all shards in index order and unlocks in reverse.
- `RunExpiry` runs one cycle per shard per tick. `DeleteExpired` takes a round from each shard.

Tradeoffs: a little more memory (N lists, N maps); approximate LRU; one hash per operation (a few nanoseconds).

Done:
- The existing cache behavior tests run against both one shard and many shards, except the ones that assume exact global LRU order, which are documented and replaced by per-shard versions.
- The invariant check runs per shard after random and concurrent operations.
- Routing is stable: a fixed list of keys always maps to the same shards (guards against an accidental change of hash).
- `Exclusive` blocks every shard; concurrent `Exclusive` calls do not deadlock (`-race`).

## 4.2 Server on shards, persistence re-verified

Learn: why per-key ordering is enough for this log; what breaks if shard assignment changes between runs; consistent snapshots across many locks.

Design:
- The server uses `cache.Sharded` with a fixed shard count (a constant in `cache`; `-capacity` stays the total).
- Nothing else in the server changes: commands, log format and replay stay the same.
- `BGREWRITEAOF` uses the all-shards `Exclusive`.

Tradeoffs: the shard count can only change with a migration (rewrite the log under the old count, then start with the new one). Documented as a known limit.

Done:
- The replay-equivalence property test passes with shards: random histories, downtime, replay, equal state, unchanged file size.
- A concurrent version of it: several writers on different shards, then a replay that must match.
- `BGREWRITEAOF` racing writers on many shards: replay matches.
- The crash test passes for all three policies.
- `redis-cli` checks still pass.

## 4.3 Measure and profile

Learn: reading `benchstat` output; Amdahl's law; CPU profiles and flame graphs; mutex profiles; where the next bottleneck is and why.

Design:
- Go benchmarks: `Get`, `Set` and `Mixed` for 1, 4, 16, 64 shards on 1, 2, 4, 8 cores, 10 runs each, compared with `benchstat`.
- The shard count is chosen from the data and recorded with the reasoning.
- End-to-end `redis-benchmark` with AOF off and on (`everysec`), with and without pipelining, against the Phase 3 numbers.
- CPU and mutex profiles of the server under load (`go test -cpuprofile` / `-mutexprofile` on a server benchmark, read with `go tool pprof`), with the findings written down: where the time goes, which lock now waits most.

Tradeoffs: none in code; this increment produces evidence. If the profile shows a cheap, safe fix, it becomes a separate, measured follow-up, not a silent change.

Done:
- `bench/phase-4.txt` with the raw results.
- `NOTES.md` explains the scaling curve, the chosen shard count, the end-to-end gain (expected to be smaller than the micro-benchmark gain), and the profile findings.
- README updated: architecture and the sharding tradeoffs.

## Exit criteria for Phase 4

- All three increments merged, one branch each.
- `go vet ./...`, `gofmt -l .` and `go test -race ./...` clean, crash test included.
- Micro-benchmarks show the cache scaling with cores instead of slowing down.
- `NOTES.md` has an entry with check questions per increment.
