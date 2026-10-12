# Phase 2: Key lifecycle

Outcome: keys can be given a time to live, expire on their own, and keep their expiry across a restart. Commands behave as in Redis, so `redis-cli` works unchanged. Keys without a TTL cost nothing extra.

Phase 1's plan is archived in `plans/phase-1.md`.

Commands added in this phase:

| Command | Reply |
|---------|-------|
| `SET k v EX s` / `PX ms` | `+OK`; key expires after s seconds / ms milliseconds |
| `SET k v EXAT t` / `PXAT t` | `+OK`; key expires at Unix time t (seconds / milliseconds) |
| `SET k v` | `+OK`; clears any existing TTL, as in Redis |
| `EXPIRE k s` / `PEXPIRE k ms` | `:1` if the key exists, `:0` if not; a time of 0 or less deletes the key |
| `TTL k` / `PTTL k` | remaining seconds / milliseconds; `-1` if no TTL; `-2` if no key |
| `PERSIST k` | `:1` if a TTL was removed, `:0` otherwise |

## Design decisions for the whole phase

These are the choices that shape every increment. Each one is explained in the learn session before it is built.

- **Absolute expiry time.** Each entry stores the moment it dies (Unix milliseconds), not "seconds remaining". A remaining time would silently extend the key's life every time it is saved and reloaded. Redis does the same.
- **Near-zero cost without a TTL.** An expiry of 0 means "never". The clock is only read when an entry actually has an expiry. Measured in 2.1: `Get` is unchanged (+0.4 ns); `Set` is about 4.6% slower, because the node grew from 48 to 56 bytes and Go's allocator rounds that up to 64.
- **Injected clock.** The cache reads time through a function it is given (`cache.WithClock`). Tests pass a fake clock and move it forward instantly, so no test sleeps and no test is flaky.
- **Two ways to expire, as in Redis.** Lazy: every access checks the expiry and treats a dead key as missing. Active: a background sweeper removes dead keys nobody reads, which would otherwise hold memory forever.
- **Sampling, not a heap, for the sweeper.** Redis samples 20 keys with a TTL, deletes the dead ones, and repeats while more than 25% were dead. A min-heap ordered by expiry time would be exact, but every TTL change would cost O(log n) plus heap bookkeeping, and stale heap entries would need cleanup. Sampling is O(1) per key and bounds the CPU spent per tick; the price is that a dead key can linger briefly, which lazy expiry hides. This is the main design choice to question in the learn session.
- **Secondary index.** Sampling needs random access to keys that have a TTL, so the cache keeps a second map, `expires`, holding only those keys. Every path that sets, clears, deletes or evicts a key must keep both maps consistent. Redis keeps the same `expires` dictionary.
- **Recency.** Commands that change a key (`SET`, `EXPIRE`, `PERSIST`) count as a use and refresh its LRU position. `TTL` and `PTTL` only look, as in Redis.

## 2.1 Expiry in the cache, lazy deletion

Learn: why TTLs exist (sessions, rate limits, cache freshness); absolute vs relative time; Unix time and milliseconds; wall clock vs monotonic clock; dependency injection of a clock; functional options in Go.

Design:
- `Node` gains `expireAt int64` (Unix ms, 0 = never). The cache gains `now func() time.Time` and the `expires` map.
- `NewLRUCache(capacity, opts...)`, with option `WithClock(func() time.Time)`. Existing callers compile unchanged.
- New methods: `SetWithExpiry(key, value, at time.Time)`, `Expire(key, at) bool`, `Persist(key) bool`, `ExpireTime(key) (time.Time, bool)` (zero time means no expiry; does not refresh recency).
- `Set` clears an existing expiry. `Get`, `Del` and the new methods remove a dead key first and then behave as if it were missing. `Del` of a dead key returns false.

Tradeoffs: 8 more bytes per entry; one extra map update for keys with a TTL. Dead keys that are never touched stay in memory until 2.3.

Done:
- Fake-clock tests: a key is readable at its expiry time and gone 1 ms later (Redis treats a key as dead only once the clock passes its expiry); setting a key with an expiry already in the past stores nothing and evicts nothing; `Set` clears a TTL; `Expire` and `Persist` return values; `ExpireTime` does not change LRU order; a dead key does not count as present for `Del`.
- `expires` stays consistent: after random operations, every key in `expires` exists in `data` with a non-zero expiry, and vice versa (checked by a test-only helper or by the concurrency test).
- `go test -race ./...` clean.

## 2.2 TTL commands

Learn: Redis option parsing (`SET` takes optional arguments in any order); integer parsing and overflow; how Redis reports TTL states with -1 and -2; seconds vs milliseconds rounding.

Design:
- `SET` parses `EX`, `PX`, `EXAT`, `PXAT`. All four become one absolute expiry time.
- New commands `EXPIRE`, `PEXPIRE`, `TTL`, `PTTL`, `PERSIST`, with the replies in the table above.
- Errors match Redis: a non-number gives `ERR value is not an integer or out of range`; zero or negative in `SET` gives `ERR invalid expire time in 'set' command`; two expiry options or an unknown option gives `ERR syntax error`.
- `TTL` rounds to the nearest second, as Redis does.
- The server's clock is the cache's clock, so command tests also use the fake clock.

Tradeoffs: the `Execute` switch grows from 4 to 9 commands. That is the point where a command table (name to handler and argument count) becomes cleaner than a switch. The switch is kept for this increment, and the comment that says "only 4 commands" is updated. A command table can follow as its own refactor if it starts to hurt.

Done:
- Table tests for every command, option combination and error message.
- `TestRedisCLI` gains `SET k v EX 100`, `TTL k`, `PERSIST k`.
- `go test -race ./...` clean.

## 2.3 Active expiry

Learn: why lazy expiry alone leaks memory; Redis's sampling algorithm and why it is probabilistic; Go's randomized map iteration; `time.Ticker`; goroutine lifecycle and leaks; `context.Context` for cancellation.

Design:
- `cache.DeleteExpired(sample int) int`: one round. It looks at up to `sample` keys from `expires` and deletes the dead ones, returning how many it deleted. It takes the lock once per round.
- `cache.RunExpiry(ctx, interval)`: every `interval` (100 ms, i.e. 10 times a second, as in Redis), run rounds of 20 while more than 25% of the sample was dead, up to a fixed limit of rounds per tick so one tick cannot hold the lock for long. Returns when `ctx` is cancelled.
- `main.go` creates a context cancelled on shutdown and starts the sweeper before accepting clients.

Tradeoffs: Go's map iteration starts at a random point but is not a uniform random sample. It is close enough for a heuristic and costs nothing. The lock is held during each round, briefly blocking clients; the round size and round limit bound that pause.

Done:
- Fake-clock test: 1,000 keys with a TTL plus 1,000 without; after the clock passes the expiry, repeated `DeleteExpired` calls remove all dead keys and none of the live ones.
- Test that `RunExpiry` returns promptly after its context is cancelled (no leaked goroutine).
- `go test -race ./...` clean, including the sweeper running alongside the concurrency test.

## 2.4 TTL in the snapshot, regression check

Learn: why the snapshot must store absolute times; what happens to a key that expired while the server was down; how to compare benchmarks statistically with `benchstat`.

Design:
- `Each` also passes each entry's expiry and skips dead entries.
- `SaveSnapshot` writes `SET k v PXAT <ms>` for keys with a TTL and plain `SET k v` otherwise. `LoadSnapshot` needs no change: it replays commands, and 2.2 taught `SET` the `PXAT` option.
- A key whose `PXAT` time passed while the server was down is gone after loading.
- Benchmarks re-run with `-count 10` and compared with `bench/baseline-1.2.txt` using `benchstat`. Results saved as `bench/phase-2.txt`.

Tradeoffs: none new; the snapshot is still only written at graceful shutdown (crash safety is Phase 3).

Done:
- Snapshot round trip with a fake clock: a live TTL key keeps the same expiry time; a key past its expiry is not restored; a key without a TTL stays without one.
- `benchstat` shows no significant regression for `Get`, `Set` and `Mixed` on keys without a TTL.
- README updated: TTL commands, the two expiry mechanisms, and the "What's next" list.

## Exit criteria for Phase 2

- All four increments merged, one branch each.
- `go vet ./...`, `gofmt -l .` and `go test -race ./...` clean.
- `redis-cli` can run every new command against the server.
- `NOTES.md` has an entry with check questions per increment.
