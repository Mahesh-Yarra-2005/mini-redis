# MiniRedis: working agreement for Claude Code

This is Mahesh's learning project: a Redis-like server in Go, built to learn system design. Claude writes the code; Mahesh reviews it afterwards and learns from `NOTES.md`.

## Where things are

- `ROADMAP.md`: the six phases.
- `PLAN.md`: the current phase's plan. Older plans are in `plans/`.
- `NOTES.md`: starts with a **decision index** (every design decision, why, what was rejected), then one section per increment with what was built, key decisions, verification and check questions.
- `bench/`: raw benchmark results per phase.

## Current status (update this when it changes)

- Phases 1 to 4 are done. Phase 4 = 16-shard cache, persistence re-verified on shards, benchmarks and a mutex profile.
- Branch `4.3-measure` is pushed but **not merged** into `main` yet. Ask Mahesh before merging.
- Next: write the Phase 5 plan (observability and shipping: `INFO`/`STATS` counters, Dockerfile, GitHub Actions CI, deploy with persistent storage) into `PLAN.md`, archive the Phase 4 plan to `plans/phase-4.md`, and wait for approval before coding.
- Known bottleneck, left on purpose: the AOF's single lock limits writes (see `NOTES.md` 4.3).

## How we work

- **Keep it simple.** Prefer the simplest correct design; Mahesh must be able to understand everything. Avoid clever machinery unless clearly needed.
- **Record why.** Every design decision goes into `NOTES.md` with its reason and the rejected alternative, and into the decision index at the top.
- **Incremental.** One increment per branch (`<phase>.<n>-<name>`), merged only after Mahesh says so.
- **Plan first.** Each phase starts with a plan in `PLAN.md`; no code until Mahesh approves it.
- **Tests first.** Write the test, see it fail, then implement. Run `go vet ./...`, `gofmt -l .` and `go test -race ./...` (`-short` skips the 30 to 75 second crash test).
- **Mutation checks.** Break the code on purpose to prove a test catches it. Confirm the mutated code compiles before calling a surviving mutation a test gap.
- **Measure, don't assume.** Benchmarks with `benchstat` and enough runs; only on AC power, with no tests running at the same time.
- **Flag decisions briefly.** Mention key implementation decisions in one line; explain only if asked.
- **Learn bundles.** After each increment or phase plan, offer a prompt plus a bundled file on `~/Desktop` for Mahesh's separate learning chat (web Claude).
- **Honesty.** Report failures, my own mistakes and unexplained observations plainly in chat and in `NOTES.md`.

## Rules for commits, comments and shell

- Commits: short plain messages saying what changed and why. **No co-author lines, no "Generated with" lines.** Commits are authored as Mahesh.
- Push only to `origin` (the GitHub repo is **private**; it will be published later).
- Code comments: two lines at most, terse fragments.
- Docs, README, NOTES and commit text: normal clear English.
- Shell safety: guard every delete of a variable path with `"${VAR:?}"`; delete exact file names; never run unguarded `rm -rf $VAR`.
- Benchmarks and crash tests start servers on ports 8090 to 8095 and stop them with `pkill -INT -f "port 80xx"`.
