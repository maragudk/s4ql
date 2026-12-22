# Diary: Room for the engine's sanitizer job

CI's job `asan-engine (1)` timed out now and then on commits that could not have broken it. The task was to find out why from CI's logs, and to give every shard clear room.

## Step 1: Measure, and split the job into four shards

**Author:** asan-shards

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-asan-shards/brief.md and carry it out.

**Interpretation:** Take the time of each `go test` of the sanitizer shards from the logs of recent runs, rebalance the shards by the times of the tests, set limits at twice the slowest time or more, and say what it costs. Change only the Makefile, `ci.yml`, and `docs/todo/ci.md`.

**Inferred intent:** A red check should mean a fault again, without paying for more runners than that takes.

### What I did

I read the logs of the engine, browser, and sanitizer jobs of 40 runs with `gh run view --job <id> --log`, and took the time of each `go test` from them. CI does not run verbosely, so I built the engine's test binary with `-asan` in a `golang:1.27.3` container and ran it once with `-test.v`, in two processes, for the time of each test and each planted bug.

In `/Makefile`, `ASANGROUPS` replaces `ASANLAST`: the k-th group runs in shard k+1, and the first shard runs every test in no group, as `RACEGROUPS` does for the race detector. The engine's groups are in `ASANENGINEGROUPS`, and the core has none. In `/.github/workflows/ci.yml`, `asan-engine` has four shards instead of two, and a go test timeout of 20 minutes instead of 15. The numbers are in `/docs/todo/ci.md`.

I also measured the C coverage of `TestSimulation_plantedBugs` against the other tests with gcov, to see whether the sanitizer needs it.

### Why

The planted bugs are two thirds of the job's test time and split by index, so only more shards make their part smaller. Three shards would have left a `go test` of about 660 s on a slow runner, which wants a timeout of 22 minutes.

### What worked

The logs contradicted the brief's guess at once: the first `go test` of the shard, the ordinary tests, always passed, in 412 s at the most. The one that timed out was the second. In all four timeouts the goroutine dump names `FuzzTypes_core` or `FuzzSQL_core`, which run after the planted bugs, so the shard was nearly done.

Each of the four shards passed once in the container through `make asan-test`, and `make asan-test` refuses a wrong number of shards, an unknown name, a name given twice, and a name that is also in `ASANSHARDED`.

### What didn't work

`gh run list` in a scratch directory outside the repository failed with "failed to determine base repo: failed to run git: fatal: not a git repository", until `GH_REPO` was set.

My first edit of the Makefile was a Python script in a heredoc, and the lead declined the command, since neither the permission check nor a reader could follow all of it. The Edit tool did the same in small steps.

In the binaries instrumented for gcov, `TestSorterLimit` of `internal/core` and `TestTempBudget` of `internal/sqlite` failed with `sqlite: disk I/O error (code 1546)`, a failed truncate. Both passed five times under the sanitizer without gcov in the same image, so I took the failure for an effect of the instrumentation and did not find its cause.

### What I learned

Runners differ by nearly a factor of two on the same tests: the same `go test` took 485 s on one and more than 900 s on another. A limit set from a median says little.

The planted bugs do reach C code that the other tests do not: 219 lines of `sqlite3.c` beyond the engine's other tests, and 58 beyond those of the core and the binding too. All of it is SQLite's code, and none is s4ql's own C.

### What was tricky

A Go program exits without running `atexit`, so gcov wrote nothing by itself. A small C file, added to the build with `-overlay`, writes the counters every second from a thread.

The Mac Mini ran at a load of 20 to 58 throughout, so the local times are good for the proportions between tests and not for a prediction of CI's times. Those are the local times scaled by what CI took for the same sets of tests.

### What warrants review

The estimate that the longest `go test` takes about 560 s on a slow runner is a calculation. The first runs in CI show whether it holds: no `go test` of the four jobs should pass 600 s, and the four should take about as long as each other.

### Future work

Whether the planted bugs stay under the sanitizer is an open item in `/docs/todo/ci.md`. `/docs/todo/slice-13.md` still describes the two shards and `ASANLAST`.
