# Phase 3: Durability

Outcome: every acknowledged write survives a process crash, and survives power loss within the chosen fsync policy. State is rebuilt exactly on restart. Each increment is tested for crash behavior, not only correctness.

Earlier plans are archived in `plans/`.

Problems this phase fixes:
- `SaveSnapshot` truncates `dump.txt` in place, so a crash mid-write destroys the only copy.
- It writes the file while `cache.Each` holds the cache read lock, so writers wait on disk I/O.
- `main.go` saves while clients are still writing, so a `SET` acknowledged during shutdown can be lost.
- A crash (kill -9, power loss) loses everything since the last clean exit.

A first draft of this plan was reviewed specifically for crash windows and replay bugs. The review found three ways to lose acknowledged writes. The design below avoids them by construction. `NOTES.md` explains each one as it becomes relevant.

## Design decisions for the whole phase

- **Every log record sets a key's whole state.** The append-only file (AOF) has only two record types: `SET k v [PXAT abs]` and `DEL k`.
  - `SET ... EX/PX`, `EXPIRE` and `PEXPIRE` are logged as `SET k v PXAT <abs>` with the current value.
  - `PERSIST` is logged as `SET k v`.
  - `EXPIRE` with 0 or less, a successful `DEL` and an LRU eviction are logged as `DEL k`.
  - Each record fixes the key's state no matter what came before it, so replaying the file with the real clock after downtime is correct. Logging `PERSIST k` as-is would fail: on replay, the earlier `SET k v PXAT <now past>` stores nothing, and `PERSIST` then finds no key.
  - Expiry deletions (lazy and sweeper) are not logged: replay reproduces those deaths.
  - Assumption: the wall clock does not go backward across restarts.
- **The cache lock decides log order.**
  - The cache emits a change record (`cache.Change{Key, Value, ExpireAt, Deleted}`) from inside its critical section, through a logger installed once after loading.
  - The log order therefore always equals the order in which changes were applied, even with many clients.
  - The cache stays ignorant of RESP and files.
  - Lock order: cache lock first, then the AOF's lock.
- **Write before reply.**
  - Encoded records go to an in-memory buffer.
  - Before a connection writes a reply, the log is made durable according to the policy:
    - `no` / `everysec`: hand the bytes to the OS.
    - `always`: fsync up to the current end of the log.
  - fsync never runs under the cache lock. Concurrent `always` writers share one fsync (group commit).
  - Reads can see a write that is not durable yet; Redis has the same behavior in `everysec` mode.
- **Replay never appends.** The file is loaded before the logger is installed.
- **Strict replay.**
  - AOF records must be RESP arrays; inline text is rejected, so stale bytes left after a power loss cannot parse as commands.
  - Only a legacy `dump.txt` keeps inline parsing.
- **Failure policy.**
  - A failed write or fsync truncates the file back to the last good record if possible, logs and exits.
  - An fsync is never retried (on Linux a failed fsync may already have dropped the data).
- **One source of truth.**
  - With AOF on, `appendonly.aof` wins and `dump.txt` is not written at shutdown.
  - First start with AOF on and no AOF: load a legacy `dump.txt` if present, then immediately write the AOF from memory.

## 3.1 Plumbing and atomic snapshot

Learn: what "durable" means; the page cache; `write` vs `fsync`; why replacing a file in place is unsafe; write-temp-then-rename and why the directory needs an fsync too; copy-on-write and Redis's `fork()`; why copying Go strings is cheap; command-line flags; shutdown ordering.

Design:
- Flags in `main.go`: `-dir`, `-port` (0 allowed), `-capacity`, `-appendonly` (default yes), `-appendfsync` (default everysec). The server prints its actual address once ready.
- `cache.Entries()` copies live entries under the read lock. Only string headers are copied, not the bytes, so this is a cheap stand-in for `fork()`. Snapshots write from the copy, so no disk I/O happens under the lock.
- New package `persist` with `WriteFileAtomic(dir, name, write)`:
  - Steps: create a temp file in the same directory, write, fsync, close, rename over the target, fsync the directory.
  - On macOS, Go's `Sync` uses `F_FULLFSYNC`. Whether that works on a directory is checked here, with a fallback to plain `fsync`.
  - Leftover temp files are removed at startup.
- `SaveSnapshot` uses it.
- New `SAVE` command.
- Shutdown order: stop accepting clients, stop the sweeper, block further writes, then save or flush and exit.

Tradeoffs: the copy briefly doubles the memory for string headers (not values); fsync makes `SAVE` slower but safe.

Done:
- A failure while writing, and a failed rename, both leave the old file untouched with no temp file left.
- A slow snapshot write does not block `SET`.
- Directory fsync works on this machine.
- With AOF off, behavior is unchanged.

## 3.2 Change records, AOF append, replay

Learn: write-ahead logging; idempotent and state-setting records; why log order must match apply order; torn writes and how to recover from a truncated tail; why garbage in the middle of a log is fatal while garbage at the end is not; byte offsets in a buffered reader.

Design:
- The cache emits `Change` records at `set` (an eviction first emits `Deleted` for the evicted key), and at `Del`, `Expire` and `Persist` when they change something. The shared `remove()` does not emit, so expiry deletions stay silent.
- `persist.AOF` opens `appendonly.aof` with `O_APPEND`. Methods: `Append(Change)`, `Flush`, `End`, `Close`. It reaches the file through a small interface so tests can fake it.
- The connection loop flushes the log before writing replies (policy `no` in this increment).
- Startup replay:
  - A strict reader that tracks the byte offset of the last complete command.
  - A torn tail is truncated at that offset, fsynced and reported.
  - A protocol error in the middle of the file stops startup with a clear error.
- Legacy `dump.txt` migration as described above.

Tradeoffs: `EXPIRE` and `PERSIST` rewrite the value into the log, which costs bytes but removes a class of replay bugs. Recency (LRU order) is not logged, so replay rebuilds the keys and values but not exact recency; Redis does not persist it either.

Done:
- Replay-equivalence property test, the key test of the phase: seeded random operations at capacity 4 on a fake clock, replayed into a fresh server at a later time. Includes every `SET` option, `DEL`, `EXPIRE` with 0 or less, `PERSIST`, `GET`, sweeper rounds and clock jumps. Live keys, values and expiry times must match.
- Named regression cases: `PERSIST` after a short TTL plus downtime; an eviction next to an expired key.
- Exhaustive torn tail: for every byte offset of a valid AOF, loading succeeds, the state equals the prefix of complete commands, and the file is truncated exactly there.
- A byte flipped in the middle of the file stops startup.
- Loading does not change the file's size.
- An eviction appears as `DEL` before its `SET`.

## 3.3 fsync policies

Learn: what `fsync` guarantees; why it is slow; `F_FULLFSYNC` vs `fsync` on macOS; group commit; the three Redis policies and what each loses on power loss.

Design:
- `always`: before each reply is written, fsync up to the end of the log. This happens before every reply, not once per batch, because the reply buffer can flush on its own mid-batch.
- `everysec`: a goroutine fsyncs once a second and stops on the shutdown context.
- `no`: never fsync; the OS decides.
- Errors exit the server.

Tradeoffs: `always` is safest and slowest; `everysec` can lose about a second on power loss; `no` can lose more. A process crash loses nothing under any policy, because data reaches the OS before the reply.

Done:
- A fake file records the order of writes, syncs and replies. In `always` mode no reply is sent before its sync, including a pipelined batch larger than the reply buffer.
- The `everysec` goroutine exits on cancel.
- A sync error makes the server exit.
- `redis-benchmark` results for AOF off / no / everysec / always, with and without pipelining, recorded in `bench/phase-3.txt` and explained.

## 3.4 SIGKILL crash test

Learn: what a crash test can and cannot prove; the difference between a process crash and a power loss; testing with real processes in Go.

Design: an integration test builds the server binary, runs it on a random port and a temp directory, has several clients pipeline writes while recording which were acknowledged, kills it with SIGKILL at a random moment, restarts it, and checks the data. It runs 20 rounds and is skipped under `go test -short`.

Tradeoffs: SIGKILL leaves the OS page cache intact, so this proves write-before-reply, not fsync, and all three policies pass alike. Testing power loss needs a fault-injecting file layer or a virtual machine; that is an optional stretch.

Done:
- Every acknowledged write is present with that value or a later one.
- For each client, the keys present form a prefix of what it sent.
- No value appears that was never sent.
- 20 rounds pass for every policy.

## 3.5 AOF rewrite (compaction)

Learn: why logs grow without bound; compaction; stop-the-world vs background rewrites; how Redis 7's multi-part AOF avoids stopping the world.

Design: a `BGREWRITEAOF` command, stop-the-world, which is fine at the default capacity of 100:
1. Under the cache lock, write `appendonly.aof.tmp` with one `SET` per live key.
2. fsync, rename, fsync the directory.
3. Switch appends to the new file.

A crash leaves either the old file or the new one.

Tradeoffs: clients wait during the rewrite, so this does not scale to large caches. Redis 7's multi-part AOF with a manifest removes the pause and stays in Phase 6 as a stretch.

Done:
- A failure injected at each step leaves the old AOF valid and still receiving appends.
- After a rewrite the file is smaller and replays to the same state.
- Writes concurrent with a rewrite are not lost (`-race`).
- The README documents persistence modes, flags and the guarantee of each policy.

## Exit criteria for Phase 3

- All five increments merged, one branch each.
- `go vet ./...`, `gofmt -l .` and `go test -race ./...` clean; the crash test passes without `-short`.
- Manual check:
  1. `go run . -appendfsync always`
  2. Write with `redis-cli`, including TTLs.
  3. `kill -9`, restart, verify.
  4. `BGREWRITEAOF`, restart, verify.
- `NOTES.md` has an entry with check questions per increment.
