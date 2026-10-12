# Notes

Shared log between the build and learn sessions. One entry per increment: what was built, why, and the key decisions to understand.

## 1.1 Test baseline for the LRU cache

Built:
- `cache/lru_test.go`: a table-driven test of 11 scenarios (get, overwrite, eviction order, recency refresh, del, capacity one), plus tests for `Del`'s return value, snapshot order and capacity validation.
- A fix in `cache/lru.go`: `NewLRUCache` panics when capacity is below 1.

Key decisions:
- Tests live in package `cache_test` (black-box). They use only the public API, so they test behavior, not internals, and survive refactors such as sharding in Phase 4.
- Table-driven style: each scenario is data (steps plus expected keys), and one loop runs them all. Adding a case is one entry, not a new function.
- Capacity below 1 panics instead of returning an error. It is a programmer mistake, like `make([]int, -1)`, and returning an error would change every caller for a case that should never happen.

Verified:
- `go test -race ./...` passes.
- Mutation check: removing the recency refresh in `Get` makes two tests fail, so the tests do detect real bugs.

Known, not fixed here: `gofmt -l .` lists `cache/lru.go`, `server.go` and `client/client.go`. Formatting will be cleaned up in 1.3, when those files move.

Check questions:
1. Why does "overwrite does not use a new slot" need a third key to detect the bug it targets?
2. Why does the snapshot write the least recently used key first?
3. What is the risk of a test you have never seen fail?

## 1.2 Concurrency test and benchmark baseline

Built:
- `cache/lru_concurrency_test.go`: 50 goroutines each run 2,000 random Set/Get/Del calls on a cache of capacity 20 over 100 keys, so evictions happen constantly. Afterwards no more than 20 keys may be present.
- `cache/lru_bench_test.go`: `BenchmarkGet` (all hits), `BenchmarkSet` (keyspace twice the capacity, so most sets evict) and `BenchmarkMixed` (80% get, 20% set).
- `bench/baseline-1.2.txt`: raw benchmark output, kept so later increments can compare with `benchstat bench/baseline-1.2.txt new.txt`.

Key decisions:
- Benchmarks use `b.RunParallel`, which runs one goroutine per `GOMAXPROCS`. The goroutine count is varied with `-cpu 1,2,4,8` instead of being hard-coded.
- Keys are generated before the timer starts, so the benchmark measures the cache, not `fmt.Sprintf`.
- Each goroutine starts at a random offset so they do not all hit the same key in lockstep.
- The random generator in the concurrency test is seeded per goroutine, so a failure can be replayed.

Verified:
- `go test -race -count=3 ./...` passes.
- Removing the lock from `Get` makes the race detector report 17 data races, so the test does exercise concurrent access.

Baseline (Apple M1, 8 cores, median of 5 runs):

| Benchmark | 1 core | 2 cores | 4 cores | 8 cores |
|-----------|--------|---------|---------|---------|
| Get | 45 ns/op | 126 ns/op | 258 ns/op | 269 ns/op |
| Set | 262 ns/op | 236 ns/op | 715 ns/op | 372 ns/op |
| Mixed | 45 ns/op | 124 ns/op | 249 ns/op | 391 ns/op |

How to read it: with `RunParallel`, ns/op is wall-clock time divided by total operations across all goroutines. More cores should make it smaller. Here it gets larger: `Get` handles about 22M ops/sec on one core and about 3.7M ops/sec on eight.

Why: every operation takes the same exclusive lock. `Get` cannot use `RLock` because it moves the node to the front of the list, which is a write. So the `RWMutex` gives no read parallelism, and extra cores only add contention, as cores fight over the lock and the cache line holding it. This is the measurement that justifies sharding in Phase 4.

Noise: the Set numbers vary a lot between runs (for example 548 to 811 ns/op at 4 cores), so use them only for rough comparison. Five runs are below the six that `benchstat` needs for a confidence interval; later comparisons should use `-count 10`.

Check questions:
1. Why does ns/op go up, not down, as cores are added?
2. Why can't `Get` take a read lock, even though it only reads a value?
3. Why does the race detector need the concurrency test to find anything?

## 1.3 Testable layout

Built:
- `server.go` was renamed to `main.go`, which now only wires things up: create the cache, create the server, load the snapshot, listen, wait for a signal, save the snapshot.
- New `server` package. `server/server.go` holds `Server`, `New`, `Execute` (the old `executeCommand`) and `LoadSnapshot`. `server/conn.go` holds `Serve` (the accept loop) and the per-client read/reply loop.
- `server/server_test.go`: dispatcher tests, snapshot loading tests, and an end-to-end test over a real TCP socket on a random port.
- `gofmt` applied to every file. The README run command is now `go run .`.

Key decisions:
- Dependency injection: `Server` receives the cache in `New` instead of reading a global variable. Each test builds its own cache, so tests are isolated and can run in parallel. This is the main reason for the refactor.
- Dependency direction: `main` imports `server` and `cache`; `server` imports `cache`; `cache` imports nothing from this module. Lower layers never know about higher ones.
- Characterization tests: the tests pin current behavior, including oddities (commands are case-sensitive, extra arguments are silently ignored). They were written before the move and failed to compile; the refactor is correct because they pass unchanged. 1.5 changes both oddities on purpose.
- `Serve` takes a `net.Listener` instead of creating one. Tests pass a listener on port 0 (the OS picks a free port), so tests never clash over port 8080.
- One small behavior change: when the listener is closed, `Serve` now returns. The old loop retried `Accept` forever and would have spun at full CPU.

Verified:
- `go vet ./...`, `gofmt -l .` and `go test -race -count=3 ./...` are clean.
- Manual run of the real binary: PING, SET, GET over `nc`, then Ctrl+C, restart, and the key is still there.
- Benchmarks were not re-run: the `cache` package changed only in formatting, so there is nothing to regress.

Check questions:
1. Why was the global `cacheObj` the thing that blocked testing?
2. What does listening on port 0 do, and why do the tests use it?
3. Why must `cache` never import `server`?
