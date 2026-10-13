# MiniRedis

A Redis-inspired, in-memory key-value cache server — built from scratch in Go.

## What it does

MiniRedis is a small TCP server that behaves like a stripped-down Redis. You connect to it,
send commands in RESP (Redis's own wire protocol), and it talks back — same idea as the real
thing, just built from first principles instead of using a library.

It supports `PING`, `SET`, `GET`, `DEL`, and key expiry: `SET ... EX/PX/EXAT/PXAT`, `EXPIRE`,
`PEXPIRE`, `TTL`, `PTTL` and `PERSIST`, plus `SAVE` and `BGREWRITEAOF` for persistence. Multiple clients can connect and use it at the same
time. Under the hood, it's a real LRU cache (not just a plain map), so old keys
get evicted once it's full — and if the server restarts, it remembers what was in the cache
before it shut down.

## Try it live

It's actually running right now — connect to it from your own terminal:

```bash
nc tramway.proxy.rlwy.net 35387
```
Then just start typing commands:

```
PING
SET name mahesh
GET name
DEL name
```

The live deployment still runs the earlier plain-text version; it will be updated to RESP on
the next redeploy.


## Architecture

<img width="2720" height="2224" alt="miniredis_floorplan" src="https://github.com/user-attachments/assets/985ede4c-f650-486f-9bd3-fd08a48f313b" />

One process, one main goroutine accepting connections, and one goroutine per connected
client. Every client goroutine shares the same LRU cache instance (hash map + doubly
linked list), protected by a mutex so concurrent reads/writes stay safe without blocking
unrelated clients for longer than a single operation. On shutdown, the cache's state is
saved to `dump.txt`; on startup, that file is loaded back in before the server starts
accepting clients again.

## Features

- Real TCP server — handles raw socket connections, not an HTTP wrapper
- Speaks RESP, Redis's wire protocol — values can contain spaces, newlines or binary data,
  pipelined commands are handled correctly, and plain inline commands still work from `nc`
- Multiple clients at once, each handled by its own goroutine
- Thread-safe cache access using mutexes (no race conditions under concurrent load)
- A proper LRU cache — O(1) get/put/delete, backed by a hash map + doubly linked list,
  not just a plain map with no eviction
- Key expiry — keys can be given a time to live; expired keys are removed when accessed and
  by a background sweeper, and TTLs survive a restart
- Graceful shutdown — catches Ctrl+C / SIGTERM / SIGHUP, saves a snapshot before exiting
- Persistence — every write is logged before it is acknowledged, so state survives a crash,
  not just a clean restart; the log can be compacted with `BGREWRITEAOF`
- Clean package structure — cache logic (`cache`) and command handling (`server`) live in
  separate Go packages; `main.go` only wires them together
- Unit, concurrency and end-to-end tests, run with the race detector (`go test -race ./...`),
  plus a crash test that kills the real server with `kill -9` mid-write 60 times and checks
  that no acknowledged write was lost (about 75 seconds; skipped with `go test -short ./...`)

## Running it locally

Clone the repo and run the server:

```bash
git clone https://github.com/Mahesh-Yarra-2005/mini-redis.git
cd mini-redis
go run .
```

You should see:

```
TS : Starting the Redis-lite
TS : Snapshot loaded (if one existed)
TS : Listening on [::]:8080
```

Flags (all optional):

| Flag | Default | Meaning |
|------|---------|---------|
| `-port` | `8080` | TCP port; `0` picks a free one and prints it |
| `-dir` | `.` | directory for the snapshot file |
| `-capacity` | `100` | maximum number of keys before LRU eviction |
| `-appendonly` | `true` | log every write to `appendonly.aof` and rebuild state from it at startup |
| `-appendfsync` | `everysec` | when the log is forced to disk: `always`, `everysec` or `no` |

With `-appendonly` (the default), every change is appended to `appendonly.aof` before the
client gets its reply, so a crash of the server process loses no acknowledged write. On
startup the log is replayed; if the last record was only half-written when the process died,
it is cut off, while damage anywhere earlier stops the server with an error. On the first start
with the log enabled, an existing `dump.txt` is imported into the log.

What each `-appendfsync` policy can lose:

| Policy | Server process crashes | Machine loses power |
|--------|------------------------|---------------------|
| `always` | nothing | nothing acknowledged |
| `everysec` | nothing | about the last second |
| `no` | nothing | whatever the OS had not yet written (can be tens of seconds) |

A process crash never loses an acknowledged write under any policy, because the record reaches
the operating system before the reply is sent. The policies differ only in when the OS is forced
to put it on the disk itself.

`SAVE` writes a snapshot on demand. The snapshot is always written to a temporary file,
fsynced and renamed over the old one, so a crash during a save never leaves a half-written
file.

Then, in another terminal, connect to it. You can either use `nc` directly:

```bash
nc localhost 8080
```

Or move into the `client` folder and run the included Go client instead:

```bash
cd client
go run client.go
```

Either way, you can now type commands (names are case-insensitive):

```
PING
SET name mahesh
GET name
DEL name
```

The Go client prints replies the way `redis-cli` does (`OK`, `"mahesh"`, `(integer) 1`,
`(nil)`). With `nc` you see the raw RESP replies instead, such as `+OK` or `$6` followed by
`mahesh`.

Press `Ctrl+C` on the server to shut it down — it'll save a snapshot (`dump.txt`) automatically,
so the next time you run it, your data comes back.

## Design decisions

A few choices worth explaining, since they were deliberate tradeoffs, not oversights.

**Concurrency, via goroutines.**
Every client connection is handled by its own goroutine, so multiple clients can talk to
the server at the same time instead of queuing behind each other.

**Concurrency brings race conditions — solved with a mutex.**
The moment multiple goroutines can touch the same cache at the same time, you get race
conditions — two clients could corrupt the underlying map/list if they write to it
simultaneously. The cache is guarded by a single `RWMutex`, so all reads/writes to it are
safe. The tradeoff: it's one lock for the whole cache, not per-key, so two clients touching
completely unrelated keys still briefly block each other. Splitting the keyspace into
independently locked shards would be the natural next step for heavier concurrent load.

**Persistence — snapshot, append-only log, and compaction.**
There were two real options here: log every write forever (AOF), or periodically save just
the final state of the cache (snapshot).

Logging every write and replaying all of it on restart has a real cost: if you `SET a 1`,
then `SET a 2`, then `SET a 3` — 500 times — a full replay redoes all 500 operations just to
land on the same single value. All that actually matters on restart is the *final* state of
the cache, not the history of how it got there.

A snapshot alone, though, only helps for a *graceful* shutdown, since we know exactly when
it's about to happen. Against an unexpected crash, anything since the last snapshot is lost.

So the project now does what Redis does and combines the two ideas:
- Every change is appended to the log before the client is told it succeeded, so a crash
  loses no acknowledged write. Each log record states a key's complete new state
  (`SET key value [PXAT expiry]` or `DEL key`), so replaying it after any amount of downtime
  gives the right result.
- `BGREWRITEAOF` compacts the log back down to one record per live key — the snapshot idea
  applied to the log. The 500 overwrites above become a single `SET`. The new log is written
  to a temporary file, fsynced and renamed over the old one, so a crash during compaction
  leaves either the old log or the new one, never a broken mix. In this project the rewrite
  briefly pauses all clients; Redis 7 avoids that pause with a multi-part log, which is on the
  stretch list.
- With `-appendonly=false`, the original snapshot-on-shutdown mode remains, now written
  atomically too.

A crash test kills the real server with `kill -9` 60 times while clients are writing (and
sometimes while the log is being compacted) and checks that every acknowledged write survived.

**Ephemeral storage on the current cloud deployment.**
Persistence is fully implemented and verified locally — restart the server, your data comes
back. On the current hosting (Railway), the container's filesystem doesn't survive a
redeploy, so the data files reset each time new code ships. Attaching a persistent volume (or
moving to a VM-based host) would close this gap for a production deployment.

**Key expiry — lazy plus active, as in Redis.**
Each key stores the absolute moment it expires, not "seconds remaining", so a snapshot can be
saved and reloaded without silently extending anyone's TTL. Expired keys are removed two
ways. Lazily: every command that touches a key checks its expiry first and treats a dead key
as missing. Actively: a background sweeper runs 10 times a second and checks keys that have a
TTL in rounds of 20, running another round while more than 25% of the last one was dead.
Without the sweeper, expired keys that nobody reads would hold memory forever.

The sweeper walks the keys with a saved cursor, so each tick continues where the last one
stopped and every key is checked once per pass. A first version sampled keys by iterating a
Go map, whose iteration starts at a random point. Measurement showed that this is far from a
random sample: the sweeper kept revisiting already-cleaned regions and left most dead keys
behind for tens of seconds. The cursor scan, which is what Redis 6 and later do, clears the
same workload in under a second.

Keys without a TTL pay almost nothing: the clock is only read for keys that have an expiry.

## What's next

Things I know are missing, in rough order of priority:

- **Sharded locking** — split the keyspace across multiple locks instead of one global
  mutex, so unrelated keys stop blocking each other
- **Persistent storage on deploy** — attach a volume (or move to a VM) so data survives
  a redeploy, not just a local restart

  ## What I learned

**Concepts I already knew, and got to actually apply for the first time:**
- LRU cache design (hash map + doubly linked list) — knew it from DSA practice, this was
  the first time building it inside a real, running system instead of solving it as an
  isolated problem
- Concurrency and race conditions — knew the theory from OS coursework, applied it
  practically with real concurrent clients hitting shared state
- Mutexes / locking — same story, theory to first hands-on use in an actual multi-client
  program

**Genuinely new to me on this project:**
- Building a TCP server from scratch — sockets, `Accept()`, reading and writing raw bytes
  over a connection
- Go itself — goroutines, channels, multiple return values, `defer`, structuring code into
  packages
- Graceful shutdown using OS signals (`SIGINT` / `SIGTERM` / `SIGHUP`)
- Designing snapshot-based persistence — figuring out *when* and *what* to save, not just
  writing to a file
- Deploying a backend service — the PaaS model, TCP proxying, and the practical difference
  between that and managing a VM directly
