# Diary: a random value in the header of every commit object

Every commit object gets 16 random bytes in its header, so that its name, the checksum of its bytes, belongs to one transaction. Agreed with Markus on 2026-11-26 after the adversarial review of the storage core found that two transactions with the same change, parent, and commit time wrote the same bytes, and `Tx.inLog` then acknowledged both.

## Step 1: the field, the draw, the tests, and the floors that moved

**Author:** builder (branch `commit-random`)

### Prompt Context

**Verbatim prompt:** "You build one agreed change to the commit format of the Go repository `maragudk/s4ql` [...] In short: every commit object holds 16 random bytes in its header, drawn once for a transaction's commit object from the host's source of randomness (`internal/host`; the simulation drives it), plain bytes and not a UUID. [...] With the random value every commit object's name is unique." (The full brief lists five parts: the field, the version, the failing test of `adversarial-core`, the simulation and the browser, and the notes, plus the long runs at the nightly's sizes.)

**Interpretation:** add `random` to `Header`, write it from a single draw per commit, refuse any other length as malformed, bring the failing test over, add tests for length, uniqueness, retries, and determinism, and run the simulations at the nightly's sizes, adjusting floors and symptoms only with evidence.

**Inferred intent:** close the last confirmed fault of the adversarial review without disturbing anything else, and leave a record that a reviewer can check against runs.

### What I did

- `/proto/s4ql/v1/commit.proto`: `bytes random = 4` in `Header`, regenerated with `make generate`. `/internal/format/format.go` has `type Random [16]byte`; `NewCommitWriter` takes it as a fourth argument; `checkHeader` in `/internal/format/check.go` refuses a header without it ("has no random value") or with another length ("is N bytes, not 16") as `ErrMalformed`. The samples in `/internal/format/testdata` were written again with `-update`, each with a value of its own.
- `/internal/core/tx.go`: `Tx.spoolCommit` passes `d.commitRandom()`, two `Uint64` draws of the host. The three writers that only validate a create table, a create index, or an annotation pass `format.Random{}`.
- Tests: reader refusals for a missing, empty, 15-, 17-, and 32-byte value; the writer writes other bytes and another name for another value; the fuzz test of the writer checks the value read back. In core, `TestAdversarial_identicalCommits` became the subtest "should not take another instance's commit object of the same change, parent, and commit time for its own" of `TestTx_Commit_unknownOutcome`, and `TestTx_Commit_random` has three subtests (16 bytes, all different over 11 commits; every attempt of upload and swap sends the same object; the same seed draws the same values, another seed others). `scriptStore` records the contents of its creates.
- Floors: six minimums of the core's `TestSimulation` in `/internal/core/workloads_test.go`; a recount of `/internal/engine/testdata/reached/TestSimulation.tsv` and one total of `TestSimulation.kinds` (41 to 39); one symptom of the planted bug `skipUnreadable`; the seed of the buggify case of `TestRun_faults` in `/internal/simulator/run_test.go` (5 to 1).
- Notes: the item in `/docs/todo/storage-formats.md` now says what was built; the open item in `/docs/todo/storage-core-tests.md` is gone; `/internal/format/README.md` has a section "The random value".

### Why

The draw sits in `spoolCommit` because the spool file is what every upload attempt sends and the name it computes is what every swap names, so one draw there covers every retry by construction. The version stays 0: `docs/spec.md` says the drafts store version 0, and raising it to 1 would declare the format settled.

### What worked

- Red first: with `return format.Random{}` in `commitRandom`, the ported test failed exactly as on `adversarial-core`: `tx_test.go:894: Expected "no valid lease" (type *errors.errorString), but got "<nil>"`. With the draw it passes, also `-race -count=50`.
- Comparing with `main` over more seeds settled each floor quickly: an export of `origin/main` into `/Volumes/990/s4ql/commit-random/main` with `git archive`, and the same command on both.

### What didn't work

- The first full run of `go test -count=1 ./internal/core/` failed in `TestSimulation`: `the workload reached "event lease/renewed/unknown" 3 times, and must reach it 6 times at least`, and also "failed commits" 0 of 1, "reads refused by a clock" 0 of 1, "transactions refused at start" 2 of 4 (single), "event catch_up/failed" 0 of 1 (idle), "upserts with a blob key" 19 of 22 (full). Over 200 seeds (`S4QL_SIM_SEEDS=200`, 25 s to 87 s per workload) main and branch reach these kinds about equally: 99/70, 13/10, 25/19, 108/76, 20/16, 354/313. The minimums were set from the default run, and those reached zero times left their workload, with the numbers in the comments.
- The engine's `TestSimulation` failed on 43 rows of its counts. `S4QL_RECOUNT=1` then refused: `the runs reach "statements with a correlated subquery, refused" 39 times in all, and testdata/reached/TestSimulation.kinds requires 41`. With `S4QL_ENGINE_SIM_SEEDS=100` main reached 248 and the branch 210, of 26,256 and 26,263 statements with subqueries, so the number was lowered by hand with that reason, as on 2026-11-26 for the hardening of the core.
- `S4QL_SIM_SEEDS=1000 go test -count=1 -run '^TestSimulation_plantedBugs$' -timeout 150m -v ./internal/core/` (24 minutes) failed once: `seed 301 found something else: [a transaction read the row r-1.5 of "t0" as r-1.5,"é", and its own writes make it r-1.5,"ÿ"]` for `skipUnreadable`. The replay (`-replay 301 -bug skipUnreadable`) shows the download of the commit object 2b00a386, which upserts r-1.5,"ÿ", damaged at 1m44.94 during a2's catch-up, and the violation at 1m49.48; `-clean` gives no violation. The symptom "a transaction read the row" joined the bug's list. The rerun of that bug at 1000 seeds (3.5 minutes): 595 seeds find it, 31 by the new symptom, 0 find anything without the bug.
- `go test -tags s4ql_browser ./internal/simulator/...` failed: `run_test.go:501: an event buggify/fired`. Seed 5 reaches no buggify point any more; seeds 1, 3, 7, and 8 do; the case now runs seed 1.
- Two shell commands were refused by the harness as too complex to verify inside the worktree (a Python here-document with `\\n`, and a command that ended in `git diff --stat`); split into a script file and plain commands.

### What I learned

Any new draw from the seeded host in a hot path moves every seed of every simulation in the repository: the core's minimums, the engine's recounted rows and totals, a planted bug's symptoms, and the site simulator's chosen seeds. Expect all four when a change adds draws, and budget the runs at the nightly's sizes for each.

### What was tricky

Telling a moved draw from a lost path. The per-kind comparison over more seeds on `main` and the branch is what makes the difference visible; the default run alone cannot.

### What warrants review

- `Tx.spoolCommit` is called once per `Tx.Commit`, and nothing re-spools on a retry; the subtest of retries checks the bytes of three upload attempts and three swaps.
- The lowered floors and the new symptom, against the numbers in their comments.
- The validators that pass the zero value: they only check a change and write to `io.Discard`.

### Future work

- `make test-browser` (headless Chromium) was not run; `make check-browser` and the native run of the simulator's tests were.
- The tests against a real bucket were not run (`TestClient_conformance` and `TestClient_core` of `internal/store/s3store` fail without credentials, and `-skip realBucket` does not match their names).
