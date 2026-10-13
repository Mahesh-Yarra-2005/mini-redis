# Roadmap

Goal: learn system design by building MiniRedis in Go, one tested increment at a time.

Working model: incremental. Each increment goes through learn, design, test, implement, verify, review, merge. An increment is done only when tests pass under `go test -race ./...`, benchmarks show no regression, `NOTES.md` is updated, and the author can answer the check questions.

| Phase | Theme | Increments |
|-------|-------|------------|
| 1 | Foundation and protocol | Test baseline, benchmark baseline, testable layout, RESP parser, RESP server, redis-cli compatibility |
| 2 | Key lifecycle | Expiry in the cache with lazy deletion, TTL commands (`SET ... EX/PX/EXAT/PXAT`, `EXPIRE`, `TTL`, `PERSIST`), active expiry sweeper, TTL in the snapshot |
| 3 | Durability | Atomic snapshot (temp file, fsync, rename), append-only file with state-setting records, startup replay with torn-tail recovery, fsync policies, SIGKILL crash test, AOF rewrite |
| 4 | Concurrency at scale | Sharded cache with per-shard locks and LRU, server on shards with persistence re-verified, benchmarks and profiling with pprof |
| 5 | Observability and shipping | `INFO` and `STATS` counters, Dockerfile, GitHub Actions CI, deploy with a persistent volume |
| 6 | Stretch | Multi-part AOF without a stop-the-world rewrite, power-loss testing, request collapsing, pub/sub, replication |

Order rationale: tests first so changes are safe, protocol next because it fixes a framing bug and unlocks real Redis tooling, TTL before the AOF so the log format handles expiry from the start, and sharding after durability so it is justified by measurements.
