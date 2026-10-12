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
