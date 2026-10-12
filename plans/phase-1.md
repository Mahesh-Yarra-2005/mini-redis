# Phase 1: Foundation and protocol

Outcome: the server speaks RESP, passes a test suite under the race detector, and has a benchmark baseline. `redis-cli` and `redis-benchmark` work against it.

Known problems this phase fixes:
- No tests exist.
- `conn.Read` assumes one command per read. TCP is a byte stream, so pipelined or split commands break.
- The plain-text protocol splits on spaces, so values containing spaces cannot be stored.
- Command logic lives in `server.go` behind a global cache variable, which makes it hard to test.
- `NewLRUCache(0)` followed by `Set` panics: eviction runs on an empty list and unlinks the dummy head node.
- The snapshot stores `SET key value` lines, so it will break once values can contain spaces or newlines.

Each increment lists what to learn first, the design, the tradeoffs, and what done means.

## 1.1 Test baseline for the LRU cache

Learn: what a unit test is, Go's `testing` package, table-driven tests.

Design: add `cache/lru_test.go`. Cover Set/Get/Del, overwrite, eviction order, capacity limit, and that Get refreshes recency.

Tradeoffs: tests written after the code lock in current behavior, including any bugs. We accept that and fix bugs in separate commits.

Bug found while reading: capacity below 1 panics on the first `Set`. Fix in its own commit: the constructor rejects capacity below 1 with a clear panic message, because a cache that can hold nothing is a programmer error, not a runtime condition.

Done: tests pass; a deliberate bug in `lru.go` makes at least one test fail; the capacity bug has a test and a fix.

## 1.2 Concurrency test and benchmark baseline

Learn: data races, the race detector (`-race`), what a benchmark measures (ns/op, ops/sec).

Design: add a test with many goroutines doing mixed Set/Get/Del, and `testing.B` benchmarks for Get, Set and a mixed workload at several goroutine counts.

Tradeoffs: benchmark numbers vary by machine and noise. We record them in `NOTES.md` as a baseline for comparison, not as absolute truth.

Done: `go test -race ./...` is clean; baseline numbers are recorded in `NOTES.md`. There is no earlier baseline, so the "no regression" rule starts applying from 1.3.

## 1.3 Testable layout

Learn: packages and dependency direction in Go, why globals hurt testing.

Design: move command dispatch out of `server.go` into a `server` package. The dispatcher takes the cache as a dependency instead of using a global. `main.go` only wires things together. The snapshot loader currently replays lines through the dispatcher, so it moves with it. The run command changes from `go run server.go` to `go run .`, so the README is updated.

Tradeoffs: more files for a small codebase, in exchange for code that can be tested without a network.

Done: dispatcher unit tests pass for PING, SET, GET, DEL and error cases; behavior over TCP is unchanged; `gofmt -l .` is empty.

## 1.4 RESP parser

Learn: how TCP is a stream with no message boundaries, framing, length-prefixed formats, the RESP format.

Design: new `resp` package with a reader that parses arrays of bulk strings from a `bufio.Reader`. It handles partial reads and back-to-back commands.

Tradeoffs: parsing is harder than `strings.Fields`, but values may now contain any bytes, including spaces and newlines.

Done: table tests cover valid commands, values with spaces, split input, pipelined input and malformed input without panics.

## 1.5 RESP responses and server integration

Learn: the five RESP reply types and which command uses which.

Design: a writer for simple strings, errors, integers, bulk strings and null. The server reads with the parser and replies in RESP. The old plain-text path is removed. Command names become case-insensitive and wrong argument counts are rejected, as in Redis (1.3 tests currently pin the opposite). The snapshot is written as RESP commands, so the loader reuses the same parser and values with spaces or newlines survive a restart. An old `dump.txt` still loads, because its `SET k v` lines parse as inline commands.

Tradeoffs: the bundled `client/client.go` and the README examples stop working with raw `nc` text and must be updated. The live Railway demo keeps running the old protocol until it is redeployed in Phase 5.

Done: an end-to-end test starts the server on a random port, sends RESP, and checks replies; a snapshot containing a value with spaces and a newline round-trips.

## 1.6 redis-cli compatibility and pipelining

Learn: how real clients behave, what pipelining is and why it improves throughput.

Design: no new feature code. We verify with the real `redis-cli` and `redis-benchmark`, fix any gaps found, and record a baseline with the real tool.

Tradeoffs: depends on having Redis tools installed locally (`brew install redis`). The automated test skips when `redis-cli` is missing.

Done: `redis-cli` runs PING/SET/GET/DEL correctly; `redis-benchmark -t set,get` completes without errors; results are in `NOTES.md`.

## Exit criteria for Phase 1

- All six increments merged, one branch each.
- `go vet ./...` and `go test -race ./...` clean.
- `NOTES.md` has the baseline numbers and a short note per increment.
- README updated for RESP.
