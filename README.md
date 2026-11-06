# MiniRedis

A Redis-inspired, in-memory key-value cache server — built from scratch in Go.

## What it does

MiniRedis is a small TCP server that behaves like a stripped-down Redis. You connect to it,
send commands in RESP (Redis's own wire protocol), and it talks back — same idea as the real
thing, just built from first principles instead of using a library.

It supports `PING`, `SET`, `GET`, `DEL`, and key expiry: `SET ... EX/PX/EXAT/PXAT`, `EXPIRE`,
`PEXPIRE`, `TTL`, `PTTL` and `PERSIST`, plus `SAVE` and `BGREWRITEAOF` for persistence, and `INFO` / `STATS`
for real-time metrics. Multiple clients can connect and use it at the same
time. Under the hood, it's a real LRU cache (not just a plain map), so old keys
get evicted once it's full — and if the server restarts, it remembers what was in the cache
before it shut down.

## Deployment

MiniRedis is deployed on an Azure VM running the full containerized build (multi-stage Docker image, persistent `/data` volume, AOF enabled).

> **Note:** The VM is currently paused to conserve Azure student credits. It can be restarted at any time — all data persists on the attached volume across stops and restarts.

To run it yourself locally instead, see **[Running it locally](#running-it-locally)** below.


## Architecture

```mermaid
flowchart TD
    subgraph Clients["Clients & Network Ingress"]
        C1["redis-cli"]
        C2["Go / Python / Node SDK"]
        C3["Raw TCP Client (nc)"]
    end

    subgraph Server["MiniRedis Server Process"]
        direction TD

        subgraph Ingress["1. Network & Protocol Layer"]
            Listener["TCP Listener (:8080)<br/>Main Accept Loop"]
            Goroutine["Client Goroutines<br/>(One per connection)"]
            RESP["RESP Protocol Parser<br/>(Buffered I/O & Pipelining)"]
            AuthCheck{"Auth Guard<br/>Constant-Time Compare"}
            Metrics["Metrics Engine<br/>Lock-Free Atomics (INFO/STATS)"]
        end

        subgraph ShardingEngine["2. 16-Way Sharded Cache Engine"]
            Router["FNV-1a Hash Router<br/>shard = fnv1a(key) % 16"]

            subgraph Shard0Box["Shard 0"]
                Lock0["sync.Mutex"]
                Map0["Hash Map (O(1) Lookup)"]
                List0["LRU Doubly Linked List"]
            end

            subgraph ShardMidBox["Shard 1 .. Shard 14"]
                MidDesc["14 Independent Shards<br/>(Isolated Locks & LRU State)"]
            end

            subgraph Shard15Box["Shard 15"]
                Lock15["sync.Mutex"]
                Map15["Hash Map (O(1) Lookup)"]
                List15["LRU Doubly Linked List"]
            end
        end

        subgraph Workers["3. Background Services"]
            Sweeper["Active Sweeper (10Hz)<br/>Deterministic Cursor TTL Purge"]
            FsyncWorker["AOF Fsync Worker<br/>1-sec Group Commit"]
            Compactor["BGREWRITEAOF Worker<br/>Atomic Snapshot Replay"]
        end
    end

    subgraph StorageBox["4. Durable Storage (Docker Volume /data)"]
        AOF[("appendonly.aof<br/>Write-Ahead Log")]
        TmpAOF[("appendonly.aof.tmp<br/>Compaction Temp")]
    end

    %% Client traffic
    C1 --> Listener
    C2 --> Listener
    C3 --> Listener
    Listener -->|"Accept & Spawn"| Goroutine
    Goroutine --> RESP
    RESP --> AuthCheck
    RESP -.->|"Record Command / Hit"| Metrics

    %% Auth & Routing
    AuthCheck -->|"Pre-Auth Block (-NOAUTH)"| Goroutine
    AuthCheck -->|"Authorized Command"| Router

    %% Cache Distribution
    Router -->|"hash % 16 == 0"| Lock0
    Router -->|"hash % 16 == 1..14"| MidDesc
    Router -->|"hash % 16 == 15"| Lock15
    Lock0 --- Map0 --- List0
    Lock15 --- Map15 --- List15

    %% Expiry
    Sweeper -.->|"Active Cursor Scan & Purge"| ShardingEngine

    %% Persistence & WAL
    Goroutine -->|"Append Record (SET / DEL)"| FsyncWorker
    FsyncWorker -->|"Flush & fsync (always / everysec)"| AOF
    Compactor -.->|"Consistent Snapshot"| ShardingEngine
    Compactor -->|"Stream Canonical State"| TmpAOF
    TmpAOF -.->|"fsync + POSIX Rename"| AOF
```

MiniRedis is engineered as a high-concurrency, durable in-memory storage engine composed of four decoupled subsystems:

1. **Network & Protocol Ingress**:
   - **Per-Client Goroutines**: Connections are accepted in a non-blocking loop and handed off to dedicated goroutines, allowing thousands of concurrent client connections without head-of-line network blocking.
   - **Zero-Dependency RESP Engine**: Custom streaming parser (`resp.Reader`) and serializer (`resp.Writer`) handling bulk strings, binary payloads, error types, inline commands, and command pipelining.
   - **Constant-Time Auth Gate**: Protects cloud deployments with password authentication (`AUTH`), verified using `crypto/subtle.ConstantTimeCompare` to eliminate timing attack vectors. Pre-auth requests only allow `PING` and `AUTH`.
   - **Lock-Free Observability**: Atomic counters (`sync/atomic`) track active connections, total commands, keyspace hits/misses, and auth failures on the hot path without lock overhead (`INFO` / `STATS`).

2. **16-Way Sharded Cache Core (LRU)**:
   - **FNV-1a Key Partitioning**: Keys are distributed across 16 independent shards using 64-bit FNV-1a hashing (`hash(key) % 16`).
   - **Lock Striping**: Each shard manages its own `sync.Mutex`, eliminating the single global lock bottleneck and scaling read throughput to ~14 million ops/sec across 8 CPU cores.
   - **True $O(1)$ LRU Eviction**: Each shard pairs a Go hash map with an intrusive doubly-linked list (`head` and `tail` pointers). When shard capacity is reached, the least-recently used tail node is evicted in $O(1)$ time.

3. **Hybrid Expiry Engine (Lazy + Active Sweeper)**:
   - **Absolute Timestamps (`PXAT`)**: Expiries are stored as millisecond unix timestamps, guaranteeing TTL accuracy across restarts and AOF replays without clock drift.
   - **Lazy Deletion**: Commands verify expiration during key access (`GET`, `SET`, `DEL`), purging expired keys on-the-fly.
   - **Active Cursor Sweeper**: A background goroutine ticking at 10Hz (every 100ms) runs deterministic cursor scans across shard node lists, sampling TTL keys and executing $O(1)$ swap-delete purges so unaccessed dead keys never leak memory.

4. **Durability & Atomic Compaction (WAL)**:
   - **Write-Ahead Log (`appendonly.aof`)**: Every mutating operation (`SET`, `DEL`) appends canonical state before acknowledging the client.
   - **Configurable Fsync**: Supports `always` (immediate sync), `everysec` (1-second background group commit with up to 24x SSD throughput improvement), and `no` (OS-managed flushing).
   - **Atomic Compaction (`BGREWRITEAOF`)**: Reads consistent shard snapshots into a temporary file (`appendonly.aof.tmp`), forces a complete disk fsync, and performs an atomic POSIX rename over `appendonly.aof` with directory fsync to eliminate torn-state corruptions during crashes.
   - **Automatic Torn-Tail Recovery**: On startup replay, gracefully recovers from un-fsynced partial trailing records while strictly aborting on internal log corruption.

## Features

- Real TCP server — handles raw socket connections, not an HTTP wrapper
- Speaks RESP, Redis's wire protocol — values can contain spaces, newlines or binary data,
  pipelined commands are handled correctly, and plain inline commands still work from `nc`
- Multiple clients at once, each handled by its own goroutine
- Thread-safe cache access: 16 independently locked shards, so unrelated keys don't block
  each other (no race conditions under concurrent load)
- A proper LRU cache — O(1) get/put/delete, backed by a hash map + doubly linked list,
  not just a plain map with no eviction
- Key expiry — keys can be given a time to live; expired keys are removed when accessed and
  by a background sweeper, and TTLs survive a restart
- Graceful shutdown — catches Ctrl+C / SIGTERM / SIGHUP, flushes the log before exiting
- Persistence — every write is logged before it is acknowledged, so state survives a crash,
  not just a clean restart; the log can be compacted with `BGREWRITEAOF`
- Observability — `INFO` and `STATS` return live server metrics (clients, command count, hit/miss ratios, AOF size, uptime) in standard Redis format
- Containerized — multi-stage `Dockerfile` producing a secure, non-root, ~7.5MB image with volume support (`/data`) and graceful `STOPSIGNAL SIGTERM` handling
- Automated CI — GitHub Actions pipeline runs `gofmt`, `go vet`, static compilation, and `go test -race` on every commit
- Clean package structure — cache logic (`cache`), network/command handling (`server`), persistence (`persist`), and wire protocol (`resp`) live in separate packages
- Thorough testing — unit, invariant, and fuzz tests run with the race detector (`go test -race ./...`),
  plus a crash test that kills the real server with `kill -9` mid-write 60 times and checks
  that no acknowledged write was lost (skipped with `go test -short ./...`)

## Running it locally

### Option A: Direct with Go

```bash
git clone https://github.com/Mahesh-Yarra-2005/mini-redis.git
cd mini-redis
go run .
```

### Option B: With Docker Compose (Persistent Storage)

```bash
docker compose up -d
```

This starts MiniRedis on port `8080` with a persistent Docker volume mounted to `/data`. All keys and write logs survive container restarts and upgrades.

To stop cleanly:

```bash
docker compose down
```

You should see:

```
TS : Starting the Redis-lite
TS : AOF loaded, logging every write, fsync everysec
TS : Listening on [::]:8080
TS : Waiting for the client..
```

Flags (all optional):

| Flag | Default | Meaning |
|------|---------|---------|
| `-port` | `8080` | TCP port; `0` picks a free one and prints it |
| `-dir` | `.` | directory for the snapshot file |
| `-capacity` | `100` | maximum number of keys before LRU eviction |
| `-appendonly` | `true` | log every write to `appendonly.aof` and rebuild state from it at startup |
| `-appendfsync` | `everysec` | when the log is forced to disk: `always`, `everysec` or `no` |
| `-requirepass` | `""` | password required from clients (can also be set via `MINIREDIS_PASSWORD`) |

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
INFO
STATS
```

### Password Authentication (`AUTH`)

When running on the cloud (e.g. Azure VM) or exposed environments, you can protect your instance with a password:

```bash
# Pass via flag
go run . -port 8080 -requirepass "mysecretpassword"

# Or pass via environment variable
MINIREDIS_PASSWORD="mysecretpassword" go run . -port 8080
```

When password protection is enabled:
- `PING` is allowed pre-authentication.
- All other commands return `-NOAUTH Authentication required.`.
- Authenticate with `AUTH <password>`:
  ```
  redis-cli -p 8080 -a "mysecretpassword" PING
  # Or interactively:
  AUTH mysecretpassword
  ```
- When `-requirepass` is left empty (default), authentication is disabled so tests and local evaluation run with zero friction.

The Go client prints replies the way `redis-cli` does (`OK`, `"mahesh"`, `(integer) 1`,
`(nil)`). With `nc` you see the raw RESP replies instead, such as `+OK` or `$6` followed by
`mahesh`.

### Monitoring & Metrics (`INFO`)

MiniRedis reports its internal health in standard Redis format:

```bash
redis-cli -p 8080 INFO
```

Output:
```text
# Server
redis_version:mini-redis-1.0
process_id:48123
uptime_in_seconds:3600
uptime_in_days:0
tcp_port:8080

# Clients
connected_clients:1
total_connections_received:12

# Stats
total_commands_processed:1540
keyspace_hits:1200
keyspace_misses:45
keyspace_hit_ratio:0.96

# Persistence
aof_enabled:1
aof_fsync:everysec
aof_current_size:20480

# Keyspace
keys:100
shards:16
```

You can also filter by section (`INFO server`, `INFO stats`, `INFO keyspace`, `INFO persistence`).

Press `Ctrl+C` on the server to shut it down — it'll cleanly flush and close the log,
so the next time you run it, all your data comes back.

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
completely unrelated keys still briefly block each other.

**One lock became sixteen.**
Measurements showed the single lock was a real problem: with 8 cores busy, the cache did about
3.4 million reads per second, five times fewer than with one core, because the cores spent
their time fighting over the lock. A read can't take a shared read-lock in an LRU cache,
because every read moves the key to the front of the list, which is a write.

So the keys are now split across 16 shards by a hash of the key, and each shard has its own
lock. On 8 cores that gives about 14 million reads per second, four times more. Each shard
evicts its own least recently used key, so eviction is "nearly LRU" rather than exact. 16
shards rather than more because the default capacity is only 100 keys: with 64 shards each
shard would hold one or two keys, and eviction would become almost random.

End to end the gain is smaller (up to +20% with pipelining) because the cache is only part of
each request's cost. With the append-only log on, writes barely improve: every write, in any
shard, still has to take the log's single lock, which a profile showed is now the main place
where writers wait. Splitting the log would be the next step; it is left for later to keep
the design simple.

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

**Persistent storage on container deployment.**
Persistence is fully implemented and verified locally, in Docker, and on Azure. The container
declares a persistent volume at `/data` (`VOLUME ["/data"]`). Attaching a persistent volume
to `/data` (via Docker Compose named volume or an Azure managed disk) ensures the
`appendonly.aof` log survives container restarts, redeployments, and updates.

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

## What's next (Phase 6 Stretch Goals)

- **Split the append-only log's lock** — writes in different shards still meet at the log's
  single lock, now the main bottleneck for writes when persistence is on
- **Multi-part AOF** — eliminate the 9ms pause during log compaction (as introduced in Redis 7)
- **Pub/Sub messaging** — support `SUBSCRIBE`, `PUBLISH`, and `PSUBSCRIBE`
- **Replication** — master-replica replication over TCP sockets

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
- Deploying a backend service — containerising with Docker, running on an Azure VM, managing
  persistent volumes, and securing public TCP access with password authentication
