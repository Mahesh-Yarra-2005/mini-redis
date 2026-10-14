# Notes

Shared log between the build and learn sessions. One entry per increment: what was built, why, and the key decisions to understand.

## Decision index

Every design decision so far, in one place, in plain words. Each row says what was chosen, why, and what was rejected. The increment number points to the full explanation further down.

### Protocol and server

| Decision | Why | Rejected | Where |
|----------|-----|----------|-------|
| Speak RESP, Redis's wire protocol | Real tools (`redis-cli`, `redis-benchmark`) work, and values can hold any bytes | The old space-separated text: a value with a space broke it | 1.4 |
| Read with length prefixes (`$5` then 5 bytes) | TCP delivers a stream, not messages; the length says where a value ends | One `Read` per command: breaks when TCP splits or joins messages | 1.4 |
| Still accept plain text lines | `nc` keeps working for quick manual tests | RESP only | 1.4 |
| Reply after each batch, not each command | 100 pipelined commands cost 1 network write instead of 100 | Flushing after every reply (measured 2.25x slower) | 1.5, 1.6 |
| `Execute` returns a typed reply | Command logic decides *what* to answer, `resp` decides *how* to encode it | Building reply strings inside each command | 1.5 |
| Cache passed into the server, not a global | Each test builds its own cache | A global variable shared by every test | 1.3 |

### Key expiry

| Decision | Why | Rejected | Where |
|----------|-----|----------|-------|
| Store the moment a key dies, not "seconds left" | Saving and reloading cannot extend a key's life | Relative time | 2.1 |
| Delete dead keys when touched (lazy) | Clients never see a dead key; costs nothing for untouched keys | Checking every key on a timer only | 2.1 |
| Also sweep in the background (active) | Dead keys nobody reads would otherwise hold memory forever | Lazy only | 2.3 |
| Sweep with a saved cursor over a list | Every key is checked once per pass; measured 7 ticks to clear the test load | Sampling random keys from a Go map: Go's map order is not really random, the sweeper stalled for up to 53 s | 2.3 |
| Inject the clock | Tests jump time instantly, never sleep, never flake | Real time plus `sleep` in tests | 2.1 |
| Reject expiry numbers that overflow | A silent `OK` for a key that is gone at once is a bug | Copying real Redis, which accepts it | 2.2 |

### Durability

| Decision | Why | Rejected | Where |
|----------|-----|----------|-------|
| Write snapshots to a temp file, fsync, rename | A crash leaves the old file or the new one, never half of each | Overwriting `dump.txt` in place | 3.1 |
| Copy entries, then write without the lock | Clients never wait for the disk | Writing the file while holding the lock | 3.1 |
| Log every change before replying (AOF) | A server crash loses no acknowledged write | Snapshot only: a crash lost everything since the last clean exit | 3.2 |
| Log only `SET k v [PXAT]` and `DEL k` | Each record states a key's full state, so replay after downtime is right | Logging commands as sent: `PERSIST` after downtime lost the key | 3.2 |
| Produce records inside the cache lock | Log order is the same as the order changes happened | Logging after the lock: records of one key could swap | 3.2 |
| Cut off a broken last record, refuse a broken middle | Only the end can be damaged by a crash during an append | Accepting any damage, or refusing any damage | 3.2 |
| Three fsync policies, `everysec` by default | Choose safety vs speed; `everysec` is nearly as fast as no fsync | One fixed policy | 3.3 |
| Group commit | Clients waiting at the same time share one fsync (24x faster with 50 clients) | One fsync per write: 261 writes per second | 3.3 |
| Never retry a failed fsync; stop the server | A retry can falsely succeed after the data was dropped | Retrying | 3.3 |
| Compact the log while pausing all clients | Simple and correct at this size (about 9 ms) | Redis 7's multi-file log without a pause: correct but far more complex | 3.5 |

### Concurrency

| Decision | Why | Rejected | Where |
|----------|-----|----------|-------|
| 16 shards, each with its own lock | Different keys stop waiting for each other: 4x faster on 8 cores | One lock for everything: 8 cores were 5x slower than 1 | 4.1, 4.3 |
| 16 rather than 64 shards | With capacity 100, 64 shards hold 1 or 2 keys each, so eviction becomes almost random | 64 shards (a little faster in the benchmark) | 4.3 |
| Hash with FNV-1a, no random seed | A key must land in the same shard on every start, or replay could evict differently | Go's `maphash`, which picks a new random seed each run | 4.1 |
| Lock all shards in index order for a rewrite | A fixed order makes deadlock impossible | Any order | 4.1 |
| Encode log records under the log's own lock | Many shards log at once; a shared buffer was a data race (1,297 found) | One shared scratch buffer | 4.2 |
| Leave the log's single lock as is, for now | It is now the main wait point for writes, but splitting it adds real complexity | Per-shard log buffers merged at flush time | 4.3 |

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

## 1.4 RESP parser

Built:
- `resp/reader.go`: `NewReader(io.Reader)` and `ReadCommand() ([]string, error)`. It reads RESP arrays of bulk strings (what `redis-cli` sends) and inline commands (a plain text line, what `nc` sends). It is not wired into the server yet; that is 1.5.
- `resp/reader_test.go`: 13 valid inputs, each run twice (whole, and one byte per `Read`), 13 error cases, and two fuzz tests.

The format, for `SET k hello world`:
```
*3\r\n            array of 3 elements
$3\r\nSET\r\n     bulk string, 3 bytes
$1\r\nk\r\n
$11\r\nhello world\r\n
```
The reader learns how many bytes to expect before reading them. That is length-prefixed framing: it answers "where does this message end?" without scanning for a delimiter, so a value can contain spaces, `\r\n` or any binary byte.

Key decisions:
- TCP is a byte stream, not a message stream. One `Read` can return half a command or two commands. The parser therefore reads through a `bufio.Reader` and uses `io.ReadFull` for values, which loops until exactly N bytes arrive.
- Inline commands are still accepted, as in real Redis, so `nc` keeps working. Inline lines are framed by `\n`, so they are safe to split too, but their values cannot contain spaces.
- Untrusted lengths are capped as in Redis: 64 KB per line, 1M arguments, 512 MB per value. The 64 KB line cap comes for free: the `bufio.Reader` buffer is 64 KB, and `ReadSlice` fails with `ErrBufferFull` on a longer line. The argument slice is preallocated for at most 64 entries, so a header claiming a million arguments does not allocate memory for them upfront.
- Known limit: each value is allocated at its declared size before the bytes arrive, so a client that claims a 512 MB value and then sends nothing makes the server allocate 512 MB. Real Redis grows the buffer as data arrives. Acceptable for now; noted for later hardening.
- Error contract: `io.EOF` means the stream ended cleanly between commands. `io.ErrUnexpectedEOF` means it ended mid-command. Anything malformed wraps `ErrProtocol`, so callers check with `errors.Is`. In 1.5 the server replies `-ERR Protocol error` and closes the connection, as Redis does.
- `readLine` returns a slice into the bufio buffer, which the next read overwrites. Every caller converts or parses it immediately.

Verified:
- `go test -race ./...` passes.
- Fuzzing: `FuzzReader` ran 3.8M random byte inputs (no panics, only the three known error kinds) and `FuzzRoundTrip` ran 5.6M random argument pairs (encode then parse always gives the same pair back), 45 seconds each.
- Mutation check: replacing `io.ReadFull` with a single `Read` fails all 8 split cases that contain array input, plus one truncation case, while the whole-input cases still pass. That is exactly the framing bug in today's server.

Check questions:
1. Why do the whole-input tests pass with the buggy single `Read`, and only the split tests catch it?
2. How does the parser know where a value ends if the value itself contains `\r\n`?
3. Why is a client-supplied length dangerous, and what does the parser do about it?

## 1.5 RESP responses and server integration

Built:
- `resp/reply.go`: reply types `SimpleString` (`+OK`), `Error` (`-ERR ...`), `Integer` (`:2`), `BulkString` (`$5\r\nhello\r\n`) and `NullBulk` (`$-1`, Redis's "nil"); `Append` to encode a reply, `AppendArray` to encode a command, and `ReadReply` to parse replies (used by the client and tests).
- `server`: `Execute(args []string) resp.Reply`; the connection loop now reads with `resp.Reader` and writes RESP; `SaveSnapshot` writes RESP; `LoadSnapshot` reads with the same parser.
- `cache`: `Snapshot` was replaced by `Each`, which visits entries least recent first. The cache no longer knows about files or formats.
- `client/client.go` sends RESP arrays and prints replies like `redis-cli`.

Command behavior now matches Redis:

| Command | Reply |
|---------|-------|
| `PING` | `+PONG` |
| `PING msg` | bulk `msg` |
| `SET k v` | `+OK` (exactly 3 args) |
| `GET k` | bulk value, or `$-1` (nil) if missing |
| `DEL k1 k2 ...` | integer: how many existed |
| wrong arg count | `-ERR wrong number of arguments for 'set' command` |
| unknown | `-ERR unknown command 'FOO'` |
| malformed bytes | `-ERR protocol error: ...`, then the connection closes |

Command names are case-insensitive; keys and values are not.

Key decisions:
- Typed replies: `Execute` returns a value, not bytes. Command logic decides what to say; the `resp` package decides how to encode it. Tests compare values, not byte strings. The `Reply` interface has an unexported method, so only `resp`'s own types can be replies: the compiler rejects anything that cannot be encoded.
- Pipelining flush: replies go into a `bufio.Writer`, flushed only when `Buffered() == 0`, meaning no further command bytes are waiting. A batch of 100 pipelined commands gets one `write` syscall instead of 100. A single command is still flushed immediately, so latency does not suffer.
- Encoding guarantees framing: `SimpleString` and `Error` must be one line, so `Append` replaces any `\r` or `\n` inside them with spaces. An unknown command name containing a newline cannot corrupt the stream.
- Layering: the cache only offers `Each`; the server owns the snapshot format. Formats change (RESP now, AOF in Phase 3) without touching the cache.
- The snapshot keeps the name `dump.txt`. Old plain dumps still load, because `SET k v` lines parse as inline commands.
- Old bug fixed in passing: the old `Snapshot` ignored the error from `Flush` (it ran in a `defer`), so a failed write could go unnoticed. `SaveSnapshot` returns errors from `Flush` and `Close`.
- The log line printed for every command was removed: printing on every request would dominate the benchmarks in 1.6.

Verified:
- `go vet`, `gofmt` and `go test -race -count=2 ./...` are clean.
- End-to-end tests over TCP: pipelined commands in one write (mixing RESP and inline), a command sent one byte per write, and a protocol error that replies and closes.
- Snapshot round trip with values containing spaces, `\r\n` and the empty string, plus loading an old-format dump.
- Manual run: the Go client, `nc` with inline commands, and an old dump loaded at startup.
- Mutation check: removing the `Flush` after a protocol error fails the protocol-error test.

Check questions:
1. Why flush only when `Buffered() == 0`, and why doesn't that delay a single command's reply?
2. Why does `Execute` return a `resp.Reply` instead of a string or bytes?
3. How does the same parser read both a new RESP snapshot and an old `SET k v` snapshot?

## 1.6 redis-cli compatibility and pipelining

Built:
- `server/rediscli_test.go`: runs the real `redis-cli` against the server for PING, SET with a value containing a space and a newline, GET, DEL and a missing key. It skips itself when `redis-cli` is not installed, so the suite still passes elsewhere.
- No server code changed: everything worked on the first try.

Tools: `brew install redis` installed `redis-cli` and `redis-benchmark` 8.10.2 (and `redis-server`, which does not start by itself).

Commands to repeat the checks (server running with `go run .`):
```
redis-cli -p 8080 PING
redis-cli -p 8080 SET name "hello world"
redis-cli -p 8080                                   # interactive prompt
redis-benchmark -p 8080 -t set,get -n 200000 -c 50 -q
redis-benchmark -p 8080 -t set,get -n 1000000 -c 50 -P 16 -q
```
`-p` is the port (real Redis uses 6379), `-t` the commands to test, `-n` total requests, `-c` parallel clients, `-P` commands per pipeline batch, `-q` summary only.

Findings:
- On connect, interactive `redis-cli` sends `COMMAND DOCS` (seen by capturing its bytes with `nc -l`). The server replies "unknown command"; `redis-cli` ignores the error and works normally.
- `redis-benchmark` sends `CONFIG GET` at start and prints "Could not fetch server CONFIG". Harmless.
- Testing gotcha: driving interactive `redis-cli` from a script hangs, because it asks the terminal for the cursor position (`ESC[6n`) and waits for an answer. `TERM=dumb` disables that line editing.

Results (Apple M1; client and server on the same machine; requests/sec):

| Server | No pipelining | `-P 16` |
|--------|---------------|---------|
| MiniRedis | GET 85.5k, SET 88.4k | GET 1.00M, SET 997k |
| MiniRedis, flushing after every reply | – | GET 450k, SET 438k |
| Real Redis 8.10.2 | GET 103k, SET 99.7k | GET 924k, SET 712k |

What the numbers say:
- Without pipelining, every request waits a full network round trip, so throughput is limited by round trips, not by the server. Both servers land near 100k.
- Pipelining sends 16 commands per round trip, so throughput rises about 11.5 times.
- The flush-once-per-batch rule from 1.5 is worth about 2.25 times under pipelining: flushing after every reply means one `write` syscall per reply.
- Do not read "faster than Redis" into this. The benchmark uses one fixed key unless `-r` is given, our cache holds only 100 keys, the benchmark client competes for the same CPU, and real Redis does far more work per command (expiry, memory accounting, statistics, persistence hooks). The useful conclusion is that the protocol layer is not a bottleneck.

Check questions:
1. Why are both servers stuck near 100k requests/sec without pipelining?
2. What does the 450k vs 1M result prove about the flush rule?
3. Why does an independent client catch bugs that our own tests cannot?

## 2.1 Expiry in the cache, lazy deletion

Built:
- `Node.expireAt` (Unix milliseconds, 0 = never) and a second map, `expires`, holding only keys that have a TTL.
- `NewLRUCache(capacity, opts...)` with `WithClock(func() time.Time)`; the default clock is `time.Now`.
- New methods: `SetWithExpiry`, `Expire`, `Persist`, `ExpireTime`. `Set` now clears an existing TTL. `Get`, `Del`, `Expire`, `Persist` and `ExpireTime` delete a dead key on access and then act as if it were missing (lazy expiry). `Each` skips dead keys, so they never reach the snapshot.
- `cache/export_test.go`: `CheckInvariants`, a test-only method that verifies the list, `data` and `expires` agree.
- `cache/lru_ttl_test.go`: 11 tests on a fake clock, including 20,000 random operations with an invariant check after each one. The concurrency test now also mixes in TTL operations and checks invariants at the end.

Key decisions:
- One removal path: every deletion (Del, eviction, lazy expiry, a past expiry) goes through `remove`, which updates the list and both maps together. With two maps, a forgotten `delete` is the classic bug; a single path makes it impossible to forget one place.
- `setExpiry` is the only code that changes `expireAt`, for the same reason.
- Boundary: a key is alive at exactly its expiry time and dead 1 ms later, as in Redis (`now > expireAt`).
- Setting a key with an expiry already in the past stores nothing. Otherwise a dead key could evict a live one when the cache is full.
- `ExpireTime` only looks and does not refresh recency, but it still takes the write lock, because looking may lazily delete a dead key.
- `export_test.go` is a standard Go trick: a file in package `cache` ending in `_test.go` is compiled only during tests, so it can expose internals to the black-box tests without exposing them to real callers.
- Functional options (`opts ...Option`): adding a parameter without breaking existing callers. `cache.NewLRUCache(100)` still compiles.

Performance (investigated, not guessed):
- The first version made `Get` 7.7% slower for keys without a TTL. `go build -gcflags=-m=2 ./cache` showed why: the new `lookup` and `pastDue` helpers exceeded the compiler's inlining budget (cost 133 and 112, budget 80), so each `Get` paid two function calls.
- Fixes: callers check `expireAt != 0` before calling `pastDue`; the rare expiry branch moved to `lookupExpiring`; `Get` does the map lookup and the zero check itself; `setExpiry` skips the `expires` map when nothing changes (previously every new key paid a map delete).
- Result versus before 2.1 (`benchstat`, 8 runs, 1 core): `Get` +0.96% (+0.4 ns), `Set` +4.6% (+12 ns).
- The remaining `Set` cost is memory: the node grew from 48 to 56 bytes, and Go's allocator serves it from the 64-byte size class, so each key now uses 16 more bytes. Redis avoids this by storing expiry times only in its separate `expires` dictionary; the price there is a second map lookup on every access once any key has a TTL.
- Known limit: when the cache is full, eviction removes the least recently used key even if dead keys are sitting elsewhere. Active expiry in 2.3 reduces how often that happens.

Verified:
- `go vet`, `gofmt` and `go test -race -count=3 ./...` are clean.
- Mutation checks: removing the `expires` cleanup from `remove` fails the invariant tests; changing `>` to `>=` fails the boundary test.

Check questions:
1. Why does every deletion go through one `remove` function?
2. Why must `SetWithExpiry` with a past time not insert the key?
3. Why did adding a small helper function make `Get` slower, and how did the fix avoid it?

## 2.2 TTL commands

Built:
- `server/ttl.go`: `SET` with `EX`, `PX`, `EXAT`, `PXAT`; `EXPIRE`, `PEXPIRE`, `TTL`, `PTTL`; shared parsing, overflow checks and Redis error messages. `PERSIST` is a one-liner in the `Execute` switch.
- `cache.Now()`: the server reads time from the cache's clock, so there is a single time source and command tests can use a fake clock.
- `server/ttl_test.go`: 47 steps on a fake clock covering every command, option, rounding case and error. `TestRedisCLITTL` runs `SET ... EX`, `TTL` and `PERSIST` through the real `redis-cli`.

Key decisions:
- All four `SET` options become one absolute Unix-millisecond time. `expireOption` maps each option to two facts (milliseconds per unit, absolute or relative), so one code path handles all four.
- `Execute` is still a switch with 9 commands, but larger commands live in their own functions, so each switch case is one line. A command table is the next step if the list keeps growing.
- `EXPIRE` with 0 or a negative number deletes the key immediately (returns 1 if it existed), as in Redis. It calls `Del` instead of computing a past time.
- `TTL` rounds to the nearest second: `(ms + 500) / 1000`. 8.5 seconds left shows as 9, as in Redis.
- `TTL` reads the expiry and then the clock in two steps. On a real clock time can move between them, so a negative remainder is clamped to 0, as Redis does.
- Overflow: a client-supplied number multiplied by 1000 and added to the current time can exceed int64. Both steps are checked, and an overflow gives `ERR invalid expire time`.
- One 1.5 test changed on purpose: `SET a 1 extra` now replies `ERR syntax error` (unknown option), which is what Redis says, instead of "wrong number of arguments".

Deliberate difference from Redis, found by comparing with a real `redis-server`:
- Real Redis 8.10.2 replies `OK` to `SET k v EX 9223372036854775` and then has no key (`TTL k` gives -2). It checks that seconds times 1000 fits in int64 but not the addition of the current time, so the expiry wraps to a time in the past and the key dies instantly. `EXPIRE k 9223372036854775` correctly returns an error.
- MiniRedis returns `ERR invalid expire time in 'set' command` for both. A silent `OK` for a key that was never stored is a bug, not behavior worth copying. The mutation check confirmed it: removing the addition check makes MiniRedis reply `OK` exactly like Redis.

Verified:
- `go vet`, `gofmt` and `go test -race -count=2 ./...` are clean, including both `redis-cli` tests.
- Mutation checks: removing the addition overflow check fails 2 steps; removing TTL rounding fails 1 step.

Check questions:
1. Why does `SET k v EX 10` store an absolute time instead of "10 seconds"?
2. Where can the expiry calculation overflow, and what happens in real Redis when it does?
3. Why does `TTL` need to clamp a negative remainder to 0?

## 2.3 Active expiry

Built:
- `cache/expiry.go`: `DeleteExpired(sample) (deleted, sampled)` runs one round; `expireCycle` runs one tick (rounds of 20 while more than 25% were dead, at most 16 rounds); `RunExpiry(ctx, interval)` ticks until the context is cancelled.
- The 2.1 `expires` map was replaced by an `expiring` slice plus a `cursor`. Each node stores its slot in `expIdx`.
- `main.go`: `signal.NotifyContext` gives one context that is cancelled on Ctrl+C, SIGTERM or SIGHUP. The sweeper runs every 100 ms and stops on that same cancel; the main goroutine then saves the snapshot.
- `cache/expiry_test.go`: sweep correctness and coverage, the 25% rule, and that `RunExpiry` exits after cancel. The concurrency test now runs the sweeper alongside 50 client goroutines.

What went wrong first, and why it matters:
- The first version followed the plan: sample 20 keys by ranging over a Go map, since Go starts map iteration at a random point.
- A measurement with 1,000 dead keys among 2,000 TTL keys showed the sweeper left 53 to 70% of the dead keys after 10 ticks (one second) and needed 270 to 530 ticks to clear them. The ideal is about 7.
- Cause: Go randomizes only where iteration starts, not the order after that. Repeated samples kept hitting regions the sweeper had already cleaned, saw mostly live keys, and the 25% rule ended each tick early. The rule assumes each sample is a fair, uniformly random sample. Biased samples break it.
- Redis hit a similar limit. Older versions sampled random keys; Redis 6 and later scan the expiry table with a saved cursor instead, so each tick continues where the last stopped.
- Fix: a cursor scan over a slice. Result: 7 ticks, every time. A test now enforces that one pass over n TTL keys takes at most n/20 rounds.

Key decisions:
- Slice with swap-delete: removing element i moves the last element into slot i and pops the end, O(1). The moved node's `expIdx` is updated. The vacated last slot is set to nil so the garbage collector can free the removed node.
- After a deletion the cursor does not advance, because the slot now holds the element that used to be last, which has not been checked yet. The mutation check confirms this matters: advancing anyway skips elements and one pass took 209 rounds instead of at most 100.
- Memory: `expIdx` grew the node from 56 to 64 bytes, which is still Go's 64-byte size class, so keys cost nothing more. The slice uses 8 bytes per TTL key, far less than a map entry.
- `expIdx` is only meaningful when `expireAt != 0`, so no sentinel value such as -1 is needed.
- The lock is taken once per round, not once per tick, so clients can run between rounds. The clock is read once per round, not once per key.
- `signal.NotifyContext` replaces the signal channel. One cancellation reaches every goroutine that watches the context, and stopping more background work later only needs another `ctx` parameter.

Verified:
- `go vet`, `gofmt` and `go test -race -count=3 ./...` are clean.
- Manual run: `SET short v PX 300`, then `TTL short` is 0 (300 ms rounds down) and -2 after 500 ms; Ctrl+C exits cleanly and the snapshot holds only the live key.
- Mutation check: advancing the cursor after a deletion fails the coverage test (209 rounds instead of at most 100).

Check questions:
1. Why did random-start map iteration make the 25% rule stop too early?
2. Why must the cursor stay in place after a deletion?
3. Why does `RunExpiry` take a context instead of running forever?

## 2.4 TTL in the snapshot, regression check

Built:
- `Each(fn func(key, value string, expireAt time.Time))`: also passes the expiry (zero time if none).
- `SaveSnapshot` writes `SET k v PXAT <unix-ms>` for keys with a TTL and plain `SET k v` otherwise. `LoadSnapshot` did not change: it replays commands, and `SET` has understood `PXAT` since 2.2.
- Tests: `TestEachPassesExpiry` (cache) and `TestSnapshotKeepsTTL` (server). The server test saves, advances the fake clock by 2 seconds of "downtime", and reloads: a 100-second key has 98 seconds left, a 500 ms key is gone, and a key without a TTL still has none.
- README: the command list, a feature bullet, and a design section on lazy plus active expiry; TTL removed from "What's next".
- `bench/phase-2.txt` (Phase 2 code) and `bench/baseline-1.2-n10.txt` (Phase 1 code re-run with the same settings), 10 runs each.

Key decisions:
- Absolute time in the snapshot. Downtime counts against the TTL: a key with 60 seconds left that is saved, then reloaded 3 seconds later, has 57 seconds left. Saving "seconds remaining" would hand every key free extra life on every restart.
- A key whose `PXAT` passed while the server was down is not stored at load time, because `SET` with a past expiry stores nothing (2.1). No special code in the loader.
- Benchmark method: the Phase 1 baseline had only 5 runs and was very noisy for `Set`, so comparing against it showed swings from -41% to +39% that no code change explains. The Phase 1 commit was checked out in a separate `git worktree`, its benchmarks re-run with the same flags and 10 runs, and the two compared with `benchstat`. Tests were not run while benchmarks ran, since they compete for the CPU.

Regression check (Phase 1 code vs Phase 2 code, Apple M1, 10 runs each):

| Benchmark | 1 core | Comment |
|-----------|--------|---------|
| Get | -0.7% | unchanged |
| Set | +1.8% | 48 to 64 bytes per key (size class) |
| Mixed | +0.6% | unchanged |
| geomean, all core counts | +0.28% | no regression |

- Multi-core results move in both directions (`Get-4` -23%, `Set-2` +44%) and `Set-2` varies by ±43% between runs. Keys without a TTL take the same code path at every core count, so these swings are lock-contention noise, not the code. The single-core numbers are the clean signal.
- Memory: `Set` allocates 64 instead of 48 bytes per new key (+33%), exactly as predicted in 2.1.

Verified:
- `go vet`, `gofmt` and `go test -race -count=2 ./...` are clean.
- Mutation check: writing plain `SET` without `PXAT` fails two reload checks (the TTL is lost and the dead key comes back to life).
- Manual run: `SET s v EX 60`, Ctrl+C, the dump shows `SET s v PXAT 1791899682052`, restart about 3 seconds later, `TTL s` is 57.

Check questions:
1. Why must the snapshot store `PXAT` (absolute) rather than `PX` (relative)?
2. Why did the loader need no changes to support TTLs?
3. Why was the old 5-run baseline not good enough to judge a regression?

## Phase 2 summary

Keys can expire. `SET ... EX/PX/EXAT/PXAT`, `EXPIRE`, `PEXPIRE`, `TTL`, `PTTL` and `PERSIST` behave as in Redis (with one deliberate difference: an expiry that overflows is rejected instead of silently accepted). Dead keys are removed on access and by a cursor-based background sweeper, and TTLs survive restarts. Keys without a TTL are as fast as before; each key uses 16 more bytes.

Two findings came from measuring instead of assuming: the inlining regression in 2.1, and the biased map sampling in 2.3. Both were invisible in tests that only checked correctness.

## Phase 3 design review

Before any Phase 3 code, the first draft of the design was reviewed specifically for crash windows and replay bugs. It found three ways to lose writes that had already been acknowledged to a client:

1. **Replay after downtime.**
   - The draft logged commands roughly as sent. Logged: `SET k v PXAT <t+10s>`, then `PERSIST k` (k now lives forever).
   - Restart one minute later. Replaying the `SET` stores nothing, because its expiry is now in the past. `PERSIST k` then finds no key.
   - k is gone, although the client was told it was permanent.
   - Fix: every record sets the key's complete state (`SET k v [PXAT]` or `DEL k`), so a record never depends on the ones before it.
2. **A rewrite window.**
   - The draft's multi-file rewrite switched new writes to a new file before the index file (the manifest) pointed to it.
   - A crash in between would lose every write since the switch.
   - Fix: a much simpler single-file rewrite; the multi-file design moves to Phase 6 with a two-step commit.
3. **Deleting before the directory is durable.**
   - Old files were deleted before the directory change that replaced them was fsynced.
   - After a power loss the old manifest could reappear, pointing at deleted files.
   - The simpler design avoids this, and every rename is followed by a directory fsync.

The review also shaped several smaller decisions that appear in the increments below: strict parsing of the log, exiting on fsync errors, syncing before each reply in `always` mode, and the shutdown order.

## 3.1 Plumbing and atomic snapshot

Built:
- `persist/atomic.go` (new package):
  - `WriteFileAtomic(dir, name, write)`: write a temp file in the same directory, flush, `Sync`, close, rename over the target, then `SyncDir`.
  - `SyncDir(dir)`: fsync a directory, with a fallback for filesystems that reject a full sync on directories.
  - `RemoveTemp(dir, name)`: delete temp files a crash left behind.
- `cache.Entries()`: copies all live entries (least recent first) under the read lock and returns them. It replaces `Each`.
- `server`:
  - `SaveSnapshot` uses `WriteFileAtomic` and writes from the `Entries` copy.
  - New `SAVE` command.
  - `WithSnapshotFile` option.
  - `Shutdown()` stops accepting, closes every client connection and waits for in-flight commands to finish.
- `main.go`:
  - Flags `-dir`, `-port` (0 = any free port), `-capacity`.
  - Removes stale temp files at startup and prints the real listening address.
  - New shutdown order: `Shutdown()` first, then the snapshot. A failed snapshot exits with status 1.

Why each step of the atomic write exists:
1. **Temp file in the same directory.** The real file is never opened for writing, so it is never half-written. Same directory, because `rename` is only atomic within one filesystem.
2. **`Sync` the temp file before renaming.** Otherwise, after a power loss, the new name could point to a file whose data never reached the disk.
3. **`rename`.** It atomically swaps which file the name points to: any reader sees the old file or the new one, never a mix.
4. **`SyncDir` after the rename.** A rename is a change to the directory, not to the file. Until the directory is fsynced, a power loss can undo the rename.

Key decisions:
- Copy, then write. `Entries` holds the read lock only while copying. All disk I/O happens after the lock is released, so writers never wait for the disk.
  - The copy is cheap: Go strings are immutable, so copying an entry copies two string headers (pointer and length), not the bytes.
  - This is Go's stand-in for Redis's `fork()`, where the OS shares memory pages copy-on-write between the parent and a child that writes the snapshot.
- `Entries` replaced `Each`. `Each` ran a callback while holding the lock, which is how the old snapshot ended up doing disk writes under the lock. Returning a copy makes that mistake impossible.
- Shutdown works like Go's `http.Server.Shutdown`:
  - The server tracks its listeners and connections.
  - Closing a connection makes its blocked `Read` fail, so its goroutine exits after finishing the current command.
  - `Shutdown` waits for all of them with a `sync.WaitGroup`. After it returns no write can land, so the snapshot cannot miss an acknowledged write.
  - This costs nothing per command. The alternative, a lock checked on every command, would add contention on every request.
- A connection accepted just as shutdown begins is closed immediately. The `closing` flag is checked under the same mutex that Shutdown uses.
- Only `-dir`, `-port` and `-capacity` were added now. The AOF flags come in 3.2 and 3.3, when they do something; a flag that is accepted but ignored would mislead.
- `SyncDir` on this Mac: Go's `File.Sync` issues `F_FULLFSYNC`, and APFS accepts it on a directory (checked with a small program). The fallback to plain `fsync` is kept for other filesystems.

Verified:
- `go vet`, `gofmt` and `go test -race -count=3 ./...` are clean.
- `persist` tests:
  - A write that fails halfway and a failed rename (target is a non-empty directory) both leave the old file untouched and no temp file behind.
  - Temp-file cleanup removes only matching files.
- Server tests:
  - `SET` completes while a snapshot is stuck writing (a writer that blocks until released).
  - `SAVE` round trip, arity error, and errors when unconfigured or when the directory is missing.
  - `Shutdown` returns with an idle client connected, closes it, and the snapshot contains the acknowledged write.
- Mutation checks:
  - Writing straight to the target file fails the write-failure test.
  - Not closing client connections makes `Shutdown` hang, and the test reports it.
- Manual run with `-dir <tmp> -port 0`: a planted `dump.txt.999.tmp` was removed at startup, the real port was printed, `SAVE` and Ctrl+C both produced a correct dump.

Check questions:
1. Why does the temp file have to be in the same directory as the target?
2. Why fsync the directory after the rename, when the file was already fsynced?
3. How does closing a connection let `Shutdown` know that no more writes can arrive?

## 3.2 Change records, AOF append, replay

Built:
- `cache`:
  - `Change{Key, Value, ExpireAt, Deleted}` and `SetLogger(fn)`.
  - `logSet` and `logDel` are called inside the lock from `set` (including evictions and past-expiry removals), `Del`, `Expire` and `Persist`, only when something actually changed.
  - The shared `remove()` does not log, so lazy and sweeper expiry deletions stay silent.
- `persist/aof.go`:
  - `AOF` with `Append` (copy into an in-memory buffer), `Flush` (write the buffer to the OS), `End` and `Close` (flush, fsync, close).
  - It reaches the file through a `File` interface so tests can fake a failing disk.
  - Errors are sticky: after one failed write, every later flush fails.
- `resp`: `NewStrictReader` (RESP arrays only) and `Offset()` (bytes consumed by complete commands).
- `server/aof.go`:
  - `EnableAOF(path)`: replay or migrate, open the log, then install the logger.
  - `replayAOF`: truncates a partial last record and refuses on damage earlier in the file.
  - `logChange` encodes records; `logBeforeReply` flushes; `CloseAOF`.
- `server/conn.go`: the log is flushed before replies leave.
- `main.go`: new flag `-appendonly` (default true). With it, startup loads the AOF and shutdown flushes, fsyncs and closes it instead of writing `dump.txt`.

The log format, for this history (capacity 1):
```
SET a 1 EX 10   ->  SET a 1 PXAT 1700000010000
PERSIST a       ->  SET a 1
EXPIRE a 5      ->  SET a 1 PXAT 1700000005000
GET a           ->  (nothing)
DEL nope        ->  (nothing)
SET b 2         ->  DEL a        (eviction)
                    SET b 2
EXPIRE b 0      ->  DEL b
```
Every record says what a key is now, never how it changed. So replaying a record doesn't depend on the records before it, which makes replay after any amount of downtime correct (see "Phase 3 design review", bug 1).

Key decisions:
- Log order = apply order:
  - Records are produced inside the cache's lock, the same critical section that applies the change.
  - Two clients writing the same key can never have their records swapped in the log.
  - No extra server-wide lock is needed.
- Layers:
  - The cache produces `Change` values.
  - The server turns them into RESP bytes, with a scratch buffer that is safe because only the lock holder uses it.
  - `persist` writes bytes.
  - None of them knows the other's job.
- Write before reply, batched:
  - Replies collect in the connection's 4 KB `bufio.Writer`. The log is flushed to the OS right before that buffer goes out: at the end of a pipelined batch, or earlier if the next reply would overflow the buffer (`len(out) > w.Available()`).
  - So a client never sees `+OK` for a write the OS doesn't have yet, and a batch costs one log write, not one per command.
- Replay never logs:
  - The logger is installed only after replay finishes.
  - Not a flag that gets switched on and off: a "skip logging" flag that one path forgets to set is exactly how a replay ends up appending to the file it reads.
- Torn tail vs corruption:
  - A crash during an append can only damage the end of the file, so a partial last record (`io.ErrUnexpectedEOF`) is cut off at the last complete record, the truncation is fsynced, and startup continues.
  - Anything malformed before that cannot come from a crash during an append, so startup stops and leaves the file untouched for inspection.
- Strict parsing:
  - After a power loss some filesystems leave stale or zeroed bytes past the old end of the file.
  - A stray line like `SET x 1` must not be replayed as a command, so log files accept only RESP arrays. Old inline `dump.txt` files are still read with the normal parser.
- Byte offset:
  - `bufio` reads ahead, so "bytes read from the file" is not "bytes parsed".
  - The reader counts bytes pulled from the file and subtracts what is still sitting unparsed in the buffer.
- A failed write:
  - It may leave half a record in the file. `Flush` truncates back to the last good size and marks the log broken.
  - The server then calls its fatal hook and exits: memory already holds a change the log does not, and carrying on would let them drift apart silently.
- Migration: with no AOF yet, the server loads `dump.txt` if there is one and writes the whole state as the first content of the AOF (atomically). Otherwise, on the next start the AOF would win and those keys would be gone.
- Not logged: recency. Replay rebuilds keys, values and expiry times, not LRU order. Redis does not persist it either.

Bugs found while building:
- A failing write-before-reply test turned out to be a test bug: its cache held 10 keys, so the 11th `SET` evicted `k0`, and the server correctly logged `DEL k0`. The test's expectation was wrong, not the server.
- A mutation check found a test gap:
  - Installing the logger before replay was not caught, because the wrongly logged records were still in the in-memory buffer when the test measured the file.
  - The property test now closes the replayed server's log before comparing the size, and catches it.
- A 3.1 test was flaky:
  - A client that connects just before `Shutdown` may still be in the kernel's accept queue. Closing the listener then resets its connection (`connection reset by peer`) instead of closing it cleanly (EOF).
  - Both mean "closed". The test now accepts either and still fails if the connection stays open.

Verified:
- `go vet`, `gofmt` and `go test -race -count=2 ./...` are clean.
- Replay-equivalence property test, the key test:
  - 200 random seeds of 300 operations each on a fake clock at capacity 4, mixing every SET option, past `PXAT`, `DEL` of several keys, `EXPIRE` with 0 and negatives, `PEXPIRE`, `PERSIST`, `GET`, sweeper rounds and clock jumps.
  - Then up to 5 seconds of downtime and a replay into a new server: the state matches exactly every time, and the file does not grow.
- Named regression tests for both review scenarios (`PERSIST` after downtime, eviction next to an expired key).
- Torn tail at every byte offset of a 4-record, 142-byte log (143 cut positions, 0 through 142): the state equals the complete records, and the file is truncated exactly at the last one.
- Corruption tests: a flipped byte, an inline line or an unknown command in the middle of the file each stop startup and leave the file unchanged.
- Migration test, record-format test, and a TCP test that reads the AOF after each reply.
- Mutation checks, each caught:

| Mutation | Caught by |
|----------|-----------|
| eviction not logged | property test, record-format test |
| `PERSIST` not logged | `PERSIST`-after-downtime test, property test, record-format test |
| torn tail not truncated | torn-tail test |
| logger installed before replay | property test (after the fix above) |
| no log flush before the reply | write-before-reply test |

- Manual run:
  1. Start with a legacy `dump.txt`.
  2. Write a value with a space, a TTL key, a `PERSIST`ed key and a deleted key.
  3. `kill -9`, restart.
  4. All correct: the legacy key was migrated and the TTL continued from 60 to 58.

Cost (`redis-benchmark -t set`, 50 clients, random keys, capacity 100,000; fsync not involved yet):

| | no pipelining | `-P 16` |
|---|---|---|
| AOF off | 76.7k/s | 711k/s |
| AOF on | 62.5k/s (-18%) | 461k/s (-35%) |

Pipelined throughput suffers more because all 50 clients now take turns on the log's lock and each batch makes its own `write` system call. 3.3 measures the fsync policies on top of this.

Small observation: the AOF file is created with permissions 0600 (owner only), because `os.CreateTemp` uses that mode. Stricter than before, and reasonable for a data file.

Check questions:
1. Why is `PERSIST k` logged as `SET k v`, and what breaks if it is logged as `PERSIST k`?
2. Why must log records be produced inside the cache lock rather than after it?
3. Why is a damaged last record repaired, but a damaged middle record fatal?

## 3.3 fsync policies

Built:
- `persist.AOF`:
  - `SyncUpTo(offset)`: makes the first `offset` bytes durable, with group commit.
  - `RunSyncEvery(ctx, interval, onErr)`: the `everysec` background loop.
  - A `synced` counter. `Close` now also takes the sync lock.
- `server`:
  - `Fsync` type (`FsyncEverySec` is the zero value and the default, `FsyncAlways`, `FsyncNo`), plus `ParseFsync`, `WithFsync` and `RunAOFSync(ctx)`.
  - `logBeforeReply` fsyncs under `always` and only writes to the OS otherwise.
- `main.go`: flag `-appendfsync always|everysec|no`. An unknown value exits with status 2. The `everysec` loop runs until shutdown.

What `fsync` really costs on this Mac (64-byte append plus sync, 200 times):

| Call | Time per sync |
|------|---------------|
| `F_FULLFSYNC` (what Go's `File.Sync` does on macOS) | 3.7 ms |
| plain `fsync(2)` | 0.1 ms |

- On macOS, plain `fsync` only pushes data to the drive, which may keep it in its own volatile cache. That is not safe against power loss.
- `F_FULLFSYNC` also flushes the drive's cache, which is the real guarantee and 38 times slower.
- Go chooses the safe one. As a result, `always` without group commit would cap at about 1 / 3.7 ms, roughly 270 durable writes per second, no matter how fast the CPU is.

Group commit (`SyncUpTo`):
- Only one fsync runs at a time (`syncMu`). A writer that wants its bytes durable takes that lock.
- If an earlier fsync already covered its offset, it returns immediately. Otherwise it flushes everything buffered and fsyncs once.
- While one fsync runs (3.7 ms), other writers queue up. The next fsync covers all of them at once.
- In the unit test, 50 concurrent writers on a disk with a 20 ms sync needed only 2 fsyncs.
- The fsync itself runs outside the buffer lock (`mu`), so other clients keep appending to the buffer, under the cache lock, while the disk works.

Key decisions:
- Under `always`, the sync happens once per reply batch, not once per reply.
  - This is safe because no reply byte leaves the process before `logBeforeReply` runs: at the end of a batch, or when the next reply would overflow the 4 KB reply buffer (the check from 3.2).
  - The mutation check proved this check necessary: without it, replies left mid-batch before their records were logged, under all three policies.
- `SyncUpTo(End())` syncs everything appended so far, not just this client's record. Finding "my record's offset" would need extra bookkeeping, and syncing a little more costs nothing extra: it is one fsync either way.
- `everysec` syncs only bytes already written to the OS (`written`), never touching the in-memory buffer. That keeps it off the reply path.
- A failed fsync is never retried:
  - On Linux, a failed fsync may already have dropped the dirty pages and cleared the error, so a retry can "succeed" without the data ever reaching the disk. This was found by PostgreSQL in 2018 ("fsyncgate").
  - The error is sticky and calls the fatal hook, which exits the server.
- `FsyncEverySec` is the zero value, so a server built without `WithFsync` gets Redis's default behavior.

What each policy can lose (also in the README):

| Policy | Process crash | Power loss |
|--------|---------------|------------|
| `always` | nothing | nothing acknowledged |
| `everysec` | nothing | about the last second |
| `no` | nothing | whatever the OS had not yet written |

A process crash loses nothing under any policy, because records reach the OS before the reply.

Verified:
- `go vet`, `gofmt` and `go test -race -count=2 ./...` are clean.
- `persist` tests:
  - `SyncUpTo` makes bytes durable and skips an already covered offset.
  - Group commit: 50 writers, 2 fsyncs.
  - A failed fsync is sticky.
  - `RunSyncEvery` syncs and exits on cancel.
- Server test: one client pipelines 1,000 `SET`s in a single write (5,000 bytes of replies, more than the 4 KB buffer). For every reply received, its record must already be fsynced (`always`) or written (`everysec`, `no`). It runs on a fake disk with a slow sync to widen race windows.
- A failing fsync reaches the fatal hook; `ParseFsync` accepts the three names and rejects others.
- Mutation checks:

| Mutation | Caught by |
|----------|-----------|
| `always` writes but does not fsync | reply-ordering test (`always`) |
| no flush when a reply would overflow the buffer | reply-ordering test, all three policies |
| fsync error not sticky (retry allowed) | sticky-error test |

- Manual run: each policy starts, logs a key and shuts down cleanly; after three restarts with different policies, all three keys are there.

Benchmark (`redis-benchmark -t set`, random keys, capacity 100,000, Apple M1 on AC power; raw output in `bench/phase-3.txt`). The first run was postponed because the machine was on battery at 11%, which throttles the CPU.

| Configuration | 50 clients | 50 clients, `-P 16` | p50 latency (no pipelining) |
|---------------|-----------|---------------------|-----------------------------|
| AOF off | 81.6k/s | 820k/s | 0.32 ms |
| `no` | 67.2k/s | 526k/s | 0.74 ms |
| `everysec` | 66.2k/s | 458k/s | 0.79 ms |
| `always` | 6.3k/s | 99.5k/s | 7.6 ms |
| `always`, 1 client | 261/s | – | 3.96 ms |

What the numbers say:
- One client under `always` gets 261 writes per second, matching the prediction from the measured 3.7 ms `F_FULLFSYNC` (about 270). Every write waits for its own full fsync.
- 50 clients under `always` get 6,300 writes per second, 24 times more, on the same disk. That is group commit: each fsync covers about 23 writes that queued up while the previous one ran. The p50 latency of 7.6 ms is about two fsyncs: wait for the one in progress, then the one that covers you.
- With pipelining, each client sends 16 commands per batch and the server syncs once per batch, so one fsync covers hundreds of writes: about 100k durable writes per second.
- `everysec` costs almost nothing over `no` without pipelining (66.2k vs 67.2k), because the once-a-second fsync is off the reply path. With pipelining it costs 13% (458k vs 526k): the background fsync briefly competes with the batches for the log's locks.
- Logging itself (`no` vs AOF off) costs 18% without pipelining and 36% with it, as measured in 3.2.
- This is why `everysec` is Redis's default: nearly the speed of no fsync, losing at most about a second on power loss.

Check questions:
1. Why is `always` capped near 270 writes per second for a single client on this Mac?
2. How does group commit let 50 clients share one fsync without any of them getting a reply too early?
3. Why must a failed fsync never be retried?

## 3.4 SIGKILL crash test

Built:
- `crash_test.go` (package `main`, at the module root). `TestCrashRecovery`:
  1. Builds the real server binary into a temp directory.
  2. Starts it with `-port 0` and a temp `-dir`, and waits for its "Listening on" line to learn the port.
  3. Runs 4 clients that pipeline batches of 50 `SET`s, each client recording how many writes were sent and how many got `+OK`.
  4. After a random 20 to 200 ms, sends SIGKILL, restarts the server and verifies.
  5. Repeats 20 times for each of `always`, `everysec` and `no`, all in the same data directory, so every restart also replays the logs of all earlier rounds.
- It is skipped under `go test -short`, because it takes about 75 seconds.

What it checks, per client and round:
- Every acknowledged write is present.
- Every value is exactly what was sent.
- The keys present form an unbroken prefix of what was sent: if write 500 is there, writes 0 to 499 are too. A gap would mean the log order differs from the order the server applied them.
- After a restart, the server prints no error.

Why "present" may exceed "acknowledged":
- A write the server applied and logged just before the kill, whose `+OK` never reached the client, is present but not acknowledged. That is allowed.
- The opposite, acknowledged but missing, is the bug the test exists to catch.

Results (one run, Apple M1):

| Policy | Acknowledged | Present after 20 crashes |
|--------|-------------|--------------------------|
| `always` | 52,650 | 54,850 |
| `everysec` | 2,377,750 | 2,378,368 |
| `no` | 1,883,800 | 1,884,377 |

No acknowledged write was lost under any policy.

Key decisions:
- Real processes, not simulated crashes:
  - SIGKILL cannot be caught, so no shutdown code runs: no final flush, no `CloseAOF`. That is exactly the situation the log must survive.
  - A simulated crash inside one process would still share memory with the test.
- The test lives in package `main` at the module root because it tests the program as a whole, flags and startup included.
- The kill delay comes from a seeded random generator, so a failing run can be reproduced.
- Clients use separate keys so each client's writes form one ordered sequence on one connection. That makes the prefix property checkable.
- The capacity is set to 1,000,000 so nothing is evicted. An eviction would remove keys legitimately and confuse the check.

What this test proves, and what it cannot:
- It proves write-before-reply: under every policy, a record reaches the operating system before its client sees `+OK`.
- It cannot test fsync. SIGKILL ends the process, but the OS page cache survives, and the kernel writes those pages to disk later. So `no`, `everysec` and `always` all pass the same way.
- Proving the fsync policies needs a power-loss simulation: a file layer that drops every byte not yet fsynced when a "crash" is triggered, or a virtual machine whose power is cut. That is listed as a Phase 6 stretch. The fsync ordering itself is covered by the 3.3 unit test with a fake disk.

Verified:
- `go vet` and `gofmt` are clean; all three policies pass 20 rounds.
- Mutation check: sending the reply first and writing the log after it is caught.
  - With an extra 1 ms delay between the two steps, it is caught in round 1: each client lost a batch of 50 acknowledged writes.
  - Without any delay, the window is only microseconds, and it was still caught in round 2. Thousands of batches per second mean a random kill soon lands inside the window.

Check questions:
1. Why can this test not tell `always` and `no` apart?
2. Why may more writes be present after a crash than were acknowledged, but never fewer?
3. What would a gap in a client's keys (write 500 present, write 499 missing) reveal about the server?

## 3.5 AOF rewrite (compaction)

Built:
- `persist.AOF.Rewrite(path, write)`: writes the new log to a temp file, fsyncs it, opens it for appending, renames it over the log, switches appends to it, then fsyncs the directory.
- `cache.Exclusive(fn)`: runs `fn` on a copy of the live entries while holding the cache's write lock, so no change can happen until `fn` returns. `Entries` and `Exclusive` share `entriesLocked`.
- `server`:
  - New `BGREWRITEAOF` command.
  - `writeEntries` is shared by the snapshot and the rewrite, so both files have the same format and the same loader reads both.
- The crash test now runs one `BGREWRITEAOF` per round at a random moment before the kill, and counts kills that landed mid-rewrite.

The rewrite, step by step, and what a crash at each point leaves behind:

| Step | If the process dies here |
|------|--------------------------|
| 1. Write all live keys to `appendonly.aof.<random>.tmp` | old log intact; the temp file is deleted at the next start |
| 2. fsync the temp file | same |
| 3. Open the temp file again, for appending | same |
| 4. Rename the temp file over `appendonly.aof` | the name points to the old file or to the new one, never a mix |
| 5. Switch appends to the new file handle | new log in place, complete |
| 6. fsync the directory | the rename is now durable even against power loss |

Key decisions:
- Stop-the-world:
  - All cache operations, reads included, wait while the new file is written and fsynced (about 9 ms on this Mac, mostly two `F_FULLFSYNC` calls).
  - That is what makes it simple: the copied state and the switch of files happen with no change in between, so no write can land in the wrong file.
  - Fine at a capacity of 100. For large caches, Redis 7's multi-part AOF avoids the pause; it stays a Phase 6 stretch.
- The new file is opened for appending before the rename:
  - A file handle refers to the file itself, not to its name. After the rename, that handle already points at the live log, under its new name.
  - The order (open, rename, switch) means there is never a moment when the live name points at a file nobody can append to.
- Records still in the in-memory buffer at the switch are dropped, not written to the old file:
  - Their changes are already in the new file, because they were applied before the lock was taken.
  - Their replies have not been sent, because a reply waits for a flush.
  - After the rename, nobody will ever read the old file again.
  - (The first version flushed them to the old file, "to keep it complete". That was useless, and a failed write there would have marked the new log broken.)
- Failure before the rename (writing, fsync, rename): the temp file is deleted and the old log stays in use, untouched.
- Failure after the rename (the directory fsync): the new log is already live, so the error makes the log sticky-broken, and the next write stops the server, like any failed fsync.
- `BGREWRITEAOF` replies `+OK` when it is done. Real Redis replies immediately ("Background append only file rewriting started") because it rewrites in a child process; here the rewrite is synchronous, so `+OK` is honest.

Mistakes caught while building:
- The first compaction test reported "0 bytes before". Commands run directly through `Execute` don't flush the log (only the connection loop does), so the records were still in memory. The test now flushes first.
- The concurrency test ran rewrites back to back: 1,344 rewrites in 12 seconds, each pausing the whole cache for about 9 ms. A 1 ms gap between rewrites keeps the interleaving (98 rewrites during 4,000 writes) in about a second.
- A mutation check first seemed to survive. In fact the mutated code did not compile (an unused variable), and the check only looked for failing tests. Lesson: a surviving mutation must be confirmed to build before it counts as a test gap.
- A manual check reported 0 benchmark keys after a restart. In fact `redis-benchmark` stores the value `VXK`, not `xxx`; the keys were all there.

Verified:
- `go vet`, `gofmt` and `go test -race ./...` are clean, with the crash test on.
- `persist`:
  - A rewrite replaces the content, and later appends land in the new file; no temp file is left.
  - An injected failure while writing, after the fsync, or at the rename leaves the old log live and still receiving appends.
- `server`:
  - 500 overwrites of 10 keys, plus TTLs, a delete and a key already expired, compact from 19,275 to 330 bytes (58 times smaller) and replay to the same state. The expired key is not written.
  - 8 writers mixing `SET`, `SET ... EX`, `DEL` and evictions, alongside 98 rewrites: the replay matches exactly.
- Crash test: 60 kills, 28 of them mid-rewrite (a temp file was left behind), no acknowledged write lost.

| Policy | Acknowledged | Present | Kills mid-rewrite |
|--------|-------------|---------|-------------------|
| `always` | 49,300 | 51,400 | 3 of 20 |
| `everysec` | 1,262,400 | 1,262,800 | 11 of 20 |
| `no` | 915,150 | 915,636 | 14 of 20 |

- Mutation check: after the rename, keep appending to the old file handle. Both server rewrite tests fail, because the key written after the rewrite is gone on replay.
- Manual run:
  1. 20,000 `SET`s over 10 keys, then `BGREWRITEAOF`: the log went from 900,059 bytes to 509.
  2. Write one more key, `kill -9`, restart.
  3. The new key and the TTL key (60 to 59 seconds) were back.

Check questions:
1. Why is the new file opened before the rename instead of after it?
2. Why is it safe to drop records that are still in the buffer during a rewrite?
3. What makes the rewrite "stop-the-world", and what does Redis 7 do instead?

## Phase 3 summary

MiniRedis no longer loses acknowledged writes when it crashes:
- Every change is logged as a whole-state record (`SET k v [PXAT]` or `DEL k`), produced inside the cache lock and written to the OS before the client's reply.
- Startup replays the log, repairing a torn last record and refusing to start on damage earlier in the file.
- fsync policies `always`, `everysec` and `no` trade speed for power-loss safety. Group commit makes `always` 24 times faster with many clients.
- `BGREWRITEAOF` compacts the log atomically.
- The snapshot is written atomically too, and the shutdown order guarantees nothing acknowledged is missed.

Three kinds of evidence back it:
- A replay-equivalence property test over random histories with downtime.
- A torn-tail test at every byte offset.
- A crash test that killed the real server 60 times, 28 of them mid-compaction, without losing an acknowledged write.

What is not proven: behavior on real power loss, because a killed process still leaves its data in the OS page cache. That needs a simulated disk that drops unsynced bytes, listed for Phase 6.

The design review before coding found three write-loss bugs in the first draft (see "Phase 3 design review"). All three were avoided by changing the design, not by patching it.

## 4.1 Sharded cache

Built:
- `cache/sharded.go`: `Sharded` holds N `*LRUCache` shards.
  - Each key goes to shard `fnv1a(key) mod N`.
  - Every per-key method (`Get`, `Set`, `SetWithExpiry`, `Del`, `Expire`, `Persist`, `ExpireTime`) forwards to the key's shard.
  - `Entries` copies shard by shard.
  - `Exclusive` locks every shard in index order, copies once, runs `fn`, unlocks in reverse.
  - `SetLogger` installs the logger on every shard.
  - `DeleteExpired` runs a round on every shard; `RunExpiry` runs one cycle per shard per tick.
- `NewSharded(capacity, n, opts...)` splits the capacity exactly: shard i gets `capacity / n`, plus 1 for the first `capacity mod n` shards. With capacity below n, it uses `capacity` shards of one key each.
- `cache/sharded_test.go`:
  - FNV-1a test vectors and frozen routing.
  - Capacity split, a differential test against the single cache, per-shard eviction, concurrent invariants with the sweeper running.
  - `Exclusive` blocking and deadlock freedom, the logger on every shard.

Key decisions:
- FNV-1a, 64-bit, no seed:
  - Simple (multiply and XOR per byte), fast, allocation-free when computed inline, and the same on every run and every machine.
  - Determinism is required: Phase 3's replay assumes each key returns to the same shard with the same capacity. Go's `hash/maphash` uses a random seed per process, so it cannot be used here.
  - Price: someone who knows the hash can craft many keys for one shard (hash flooding).
- Exact capacity split, not "round up": with rounding up, 100 keys over 16 shards would allow 112. Now the total is exactly `capacity`, and shards differ by at most one key.
- `Entries` locks one shard at a time. Each key is consistent, but the copy is not one global instant. Fine for `SAVE`, because multi-key commands were never atomic across keys.
- `Exclusive` locks all shards in index order, which prevents deadlock:
  - If one caller locked shard 3 then 5 while another locked 5 then 3, each could hold one lock and wait forever for the other's.
  - With one fixed order, whoever gets shard 0 first gets all of them; the other waits at shard 0 holding nothing.
- The logger is now called from several shards at the same time. The server's shared scratch buffer was only safe while there was a single lock holder, so 4.2 must fix it before the server switches to shards.

The differential test:
- One `LRUCache` and one 16-shard `Sharded`, same fake clock, capacity large enough that nothing is evicted.
- 20,000 random operations (every write, `Get`, `ExpireTime`, sweeper rounds, clock jumps). Every return value must match, and so must the final state.
- With eviction ruled out, sharding must be invisible; eviction is the one place where the two are allowed to differ, and it has its own test.

Mistakes caught while building:
- The first routing test computed its expected shard numbers with the function under test, so it could never fail. The golden values were then computed independently with Go's standard-library `hash/fnv` and frozen. One of my guessed placeholders (`user:42` in shard 3) turned out wrong: it is shard 2.
- The first lock-order mutation used `time.Now().UnixNano() % 8` as a "random" offset. The clock on this Mac ticks in whole microseconds (multiples of 1000, which are multiples of 8), so the offset was always 0 and the order never changed. The mutation, not the test, was broken.
- With a real random offset, the deadlock test caught it in only 1 of 3 runs: too few concurrent `Exclusive` calls to make an unlucky interleaving likely. Strengthened to 16 goroutines doing 50 calls each, mixed with writers: caught 5 of 5.

Verified:
- `go vet`, `gofmt` and `go test -race -count=2 ./cache` are clean.
- Routing spread: 16,000 keys over 16 shards, every shard within 20% of 1,000.
- Mutation checks:

| Mutation | Caught by |
|----------|-----------|
| lock shards from a random starting index | deadlock test, 5 of 5 runs |
| round shard capacity up | capacity-split test |
| change FNV's starting constant | test vectors, frozen routing |
| `Exclusive` locks only shard 0 | `Exclusive` blocking test |

Check questions:
1. Why can the shard hash not use a random seed in this project?
2. How does locking shards in a fixed order make deadlock impossible?
3. With 16 shards, why can the cache start evicting before it holds `capacity` keys?

## 4.2 Server on shards, persistence re-verified

Built:
- `server.Store`: an interface listing exactly the cache methods the server calls. Both `*cache.LRUCache` and `*cache.Sharded` satisfy it, and `server.New` takes a `Store`.
- `persist.AOF.AppendWith(fn)`: runs `fn` under the log's lock to encode a record straight into the log's buffer.
- `logChange` uses `AppendWith`. The shared `scratch` buffer is gone.
- `cache.DefaultShards = 16`. `main.go` now builds `cache.NewSharded(capacity, DefaultShards)`.
- Tests:
  - The replay-equivalence property test runs on a single cache (capacity 4) and on a 4-shard cache (capacity 8, so 2 keys per shard), 200 seeds each.
  - The rewrite race test runs on 1 and 8 shards.
  - New `TestAOFConcurrentShardedReplay`: 16 writers on an 8-shard cache with capacity 40 and 120 keys (constant evictions), mixing `SET`, `SET ... PX`, `DEL`, `EXPIRE` (including 0 and negatives) and `PERSIST` while the clock moves. Then a replay that must match exactly.

The bug the tests found first:
- In 3.2 the server encoded records into one shared `scratch` buffer. That was safe because the logger only ran under the single cache lock, so only one goroutine could use the buffer at a time.
- With shards, each shard has its own lock, so several loggers run at the same moment and write into the same buffer.
- Before the fix, `go test -race` on the new tests reported 1,297 data races, all in `logChange`, and both tests failed: records came out corrupted.
- Fix: encode into the log's own buffer under the log's own lock (`AppendWith`). One lock, no shared scratch space, and no extra copy, because the record is built directly where it will be written from.
- This is the bug predicted in 4.1. Writing the tests before the fix proved it real instead of assumed.

Why the log stays correct with shards (the argument the tests check):
- A key always lives in one shard, and its records are produced under that shard's lock, in the order its changes were applied. So for any one key, the log holds its records in the right order.
- Records for keys in different shards can interleave in any order. That is harmless, because every record states one key's complete state: the final state of a key depends only on that key's last record, not on other keys' records.
- An eviction's `DEL` is logged under the same shard lock as the `SET` that caused it, so a replay never finds a shard fuller than the original did.
- Replay relies on each key going back to the same shard with the same capacity, which is why the hash has no random seed and the shard count is a constant.
- Mutation check: calling the logger in a new goroutine (after the shard lock is released) breaks per-key order, and the concurrent replay test fails.

Key decisions:
- An interface in the server package, not in the cache package. In Go, the code that uses a set of methods usually defines the interface ("accept interfaces"). The cache doesn't need to know about the server.
- The interface costs an indirect call per operation. 4.3 measures whether that matters.
- The shard count is a constant, not a flag. Changing it remaps keys, so an existing log could replay into differently sized shards and evict differently. Changing it safely means migrating: start with the old count, run `BGREWRITEAOF`, then start with the new count. That works because the rewritten log has at most `capacity` keys, and the total capacity is unchanged.

Verified:
- `go vet`, `gofmt` and `go test -race -count=1 ./...` are clean, crash test included (the binary now runs 16 shards).
- Crash test with the sharded server, no acknowledged write lost:

| Policy | Acknowledged | Present | Kills mid-rewrite |
|--------|-------------|---------|-------------------|
| `always` | 49,350 | 51,427 | 2 of 20 |
| `everysec` | 1,633,750 | 1,634,172 | 1 of 20 |
| `no` | 1,123,150 | 1,123,472 | 1 of 20 |

- Two observations from that run, not yet explained:
  - More writes were acknowledged under `everysec` and `no` than in 3.5 (1.26M and 0.92M then). It's a hint that sharding helps, but it's a single noisy run; 4.3 measures properly.
  - Fewer kills landed mid-rewrite than in 3.5 (3, 11 and 14 of 20 then). The kill timing is random, so this may be chance. The cause has not been confirmed, and the crash test's mid-rewrite coverage should be rechecked over several runs in 4.3.

Check questions:
1. Why was the shared scratch buffer safe in 3.2 but a data race in 4.2?
2. Why is it enough that each key's records are in order, when records of different keys interleave freely?
3. How would you safely change the shard count of a server that already has a log?

## 4.3 Measure and profile

Built:
- `cache/sharded_bench_test.go`: `BenchmarkShardedGet` and `BenchmarkShardedMixed` with 1, 4, 16 and 64 shards.
- `server/bench_test.go`: `BenchmarkServerPipelinedSet`, the whole server over TCP with 8 clients pipelining 16 `SET`s at a time, with the AOF off and on.
- `bench/phase-4.txt`: all raw results.
- The crash test now fires 3 rewrites per round instead of 1 (see "Open question" below).
- README: architecture, a "One lock became sixteen" section, and an updated "What's next".

### 1. The cache alone (`go test -bench Sharded`, operations per second)

| Shards | 1 core | 8 cores |
|--------|--------|---------|
| 1 | 17.4M Get/s | 3.4M Get/s |
| 4 | 17.8M | 7.1M |
| 16 | 18.1M | 14.2M |
| 64 | 16.8M | 17.6M |

What it means:
- With one lock, 8 cores are 5 times *slower* than 1 core: they spend their time waiting for each other.
- More shards, less waiting: 16 shards on 8 cores are 4 times faster than one lock.
- Still not 8 times faster than one core: two cores sometimes want the same shard, and the CPU still has to move lock data between cores.

Why 16 shards (the decision):
- 64 shards were a bit faster here, but the server's default capacity is 100 keys.
- With 64 shards, each shard holds 1 or 2 keys, and "evict the oldest key of this shard" becomes close to evicting a random key. 16 shards hold 6 or 7 keys each.
- Speed vs eviction quality: 16 is the balance. With a much bigger capacity, more shards would make sense.

A cost spotted on the way: even one shard is slower than the old cache on one core (57 ns vs 45 ns per `Get`). That is the hash and the extra layer, about 12 ns per operation. It does not matter at 8 cores, where waiting dominates, but it is real.

### 2. The whole server, before vs after (`redis-benchmark`, 50 clients, requests per second)

| Test | Phase 3 (1 lock) | Phase 4 (16 shards) | Change |
|------|------------------|---------------------|--------|
| SET, no pipelining | 79k | 81k | none |
| SET, `-P 16`, AOF off | 792k | 952k | +20% |
| GET, `-P 16`, AOF off | 811k | 909k | +12% |
| SET, `-P 16`, AOF `everysec` | 521k | 536k | +3% |
| GET, `-P 16`, AOF `everysec` | 845k | 946k | +12% |

What it means:
- Without pipelining nothing changes: each client waits for a network round trip per request, so the cache was never the slow part.
- With pipelining the cache matters more, and sharding gives +12% to +20%. Far less than the 4x above, because each request also costs network system calls, parsing and writing replies, and `redis-benchmark` itself shares the same 8 cores. Speeding up one part only speeds up the whole by that part's share (Amdahl's law).
- With the AOF on, writes barely improve (+3%). Part 3 shows why.

### 3. The profile: where do writers wait now?

Go can record how long goroutines wait for each lock (`go test -mutexprofile`, read with `go tool pprof -top`). The server benchmark, 8 clients pipelining `SET`s:

| | Throughput | Total lock waiting |
|---|---|---|
| AOF off | 1,090 ns per SET (about 917k/s) | 2.2 s |
| AOF on | 1,668 ns per SET (about 600k/s) | 17.9 s |

How to read it:
- With the AOF on, 78% of the waiting showed up at the shard locks and 19% at the AOF's lock. At first sight the shards are still the problem.
- But a log record is added to the AOF *while the shard lock is held* (it must be, to keep each key's records in order). So a writer waiting for the AOF's lock keeps its shard locked, and other writers then queue at that shard.
- The test: turn the AOF off. If the shards were the problem, the waiting would stay. Instead it dropped 8 times (17.9 s to 2.2 s).
- Conclusion: every write, in any shard, must pass through the AOF's one lock. That lock is the new bottleneck for writes.

Decision: leave it for now.
- A fix exists: one log buffer per shard, merged when the log is flushed. But it changes how ordering works and adds real complexity.
- 600k durable writes per second, with full crash safety, is a reasonable place to stop in a learning project. It is recorded in the README's "What's next".

### Open question: fewer kills mid-rewrite

- In 3.5, 28 of 60 crash-test kills landed mid-rewrite. After sharding, only 0 to 2 per policy, over three runs. So it was not chance.
- A measurement under write load: `BGREWRITEAOF` takes about 110 ms with 16 shards vs about 80 ms with one lock. So the rewrite did not get shorter.
- Unconfirmed guess: more of the time goes to collecting all 16 shard locks *before* the temp file exists, and a kill only counts as "mid-rewrite" while the temp file exists.
- Crash safety itself was never affected; every round passed. Only the test's coverage of that window dropped.
- Simple fix for the test: fire 3 rewrites per round instead of 1. Next run: 18 of 60 kills mid-rewrite, all passing.

Verified:
- `go vet`, `gofmt` and `go test -race ./...` are clean, crash test included.
- All benchmarks ran on AC power, with nothing else running during measurement.

Check questions:
1. Why does a single lock make 8 cores slower than 1 core?
2. Why did the 4x cache gain become only +12% to +20% for the whole server?
3. The profile blamed the shard locks, yet the real bottleneck was the AOF's lock. How did one experiment tell them apart?

## Phase 4 summary

- The cache is split into 16 shards with independent locks. On 8 cores, reads are 4 times faster than with one lock, and the whole server gains up to 20% with pipelining.
- Durability still holds: the replay property test, the concurrent replay test and the crash test all pass on shards. A data race that only existed with shards (the shared log buffer) was found by writing the tests first.
- The next bottleneck is known and measured: the append-only log's single lock, for writes. It was left in place on purpose, to keep the design simple.
