# Diary: the mutants of the write, the load, and the open of a snapshot

The mutants of `/internal/core/snapshot.go` and `/internal/core/snapshot_open.go` that no test killed in the round over the snapshots: give each a test, remove its code, or list it as equivalent.

## Step 1: Work through 97 mutants without a kill

**Author:** snap-format

### Prompt Context

**Verbatim prompt:**

> # Brief: the mutation survivors in `internal/core/snapshot.go` and `internal/core/snapshot_open.go`
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/snap-format`, on the branch `snap-format`, new from `main` at 0b22137e. Work only there. Commit; push; open no pull request and start no workflow: the lead does. No attribution lines. Interact with no project outside this repository. Scratch: `~/scratch/s4ql/snap-format/` only; delete only that. One other builder works on this machine (`snap-task`: the same task for `snapshot_task.go`; it owns those files and their tests, you own yours; both of you append to `internal/sql/mutation/equivalent.txt`, which merges by lines): one test process at a time, with `GOMAXPROCS=4`; hold your runs when the lead asks. **Do not run the mutation tool over many mutants on this machine** (`AGENTS.md`: mutation rounds run in CI); planting single mutants by hand to check a test is what you do.
>
> Read `AGENTS.md` first (its Memory binds you: no test depends on timing or skips itself except under `-short`; **nothing for state that no writer produces**; compute is not free), then `internal/sql/mutation/README.md` and `docs/todo/mutation.md` (what "equivalent" means, how an entry is justified, how earlier survivors were worked through: pull request #483 is the last example), and `docs/todo/snapshots.md` (what snapshots must guarantee: its invariants, `TestSnapshot_faults`, the planted bugs, `internal/snapshotcheck`).
>
> ## The round
>
> Run 53119684910 of `mutation.yml`, on `main` at 0b22137e, over `internal/core/snapshot*.go`: 1,111 mutants, 652 killed, 46 timed out, 210 do not compile, **145 survived, 42 are not covered by any test, 16 have no result.** Get the report: `gh run download 53119684910 -n mutation-report -D ~/scratch/s4ql/snap-format/report` (`report.txt`, `summary.md`, `results.jsonl`). **Yours are the mutants of `internal/core/snapshot.go` and `internal/core/snapshot_open.go`.** Snapshots go on by default next (step 6 of the notes), and Markus's word on them is: "we need to trust the snapshot because our engine wrote it. But obviously, we need to test it very thoroughly."
>
> ## Do
>
> First **group your survivors by what they would break** (the same line or condition often has several mutants; one test kills a group), and write the groups into your diary. Then for each group, in this order of preference:
> 1. **A test is missing or too weak:** write the hand test, or strengthen an invariant of the simulations or `TestSnapshot_faults`, so the mutants die: plant one of the group by hand, show the test fails for the right reason, take it out. Prefer what a caller, the store, or a second instance can see (an instance that opens from the snapshot answers as one that replayed the log; a named snapshot is complete; a fault of the store at each request leaves a usable state) over a test of an internal. If a mutant shows **a real fault or dead code**, say so at the top of the report: remove dead code; a fault gets its test first.
> 2. **Equivalent** (no caller, store, second instance, or telemetry can tell): an entry in `equivalent.txt` with its reason. A mutant that only matters for a corrupt or hand-made object in the store is equivalent by the rule on state no writer produces: say so in its reason.
> 3. "Not worth a test" is not a category.
>
> The **not covered** ones of your files: a test that reaches the code, or the code is dead and goes. The **timed out** ones count as killed; look at five of them and say whether a hang is the right way for them to die or a test should fail faster. Mutants **without a result** in your files: treat them as survivors (read the mutant, decide as above).
>
> Record what the round showed for your files in `docs/todo/mutation.md` under a heading of your branch, and leave `round.txt` to the lead (two branches would conflict there).
>
> Checks: each new test under `-race -count=20`; the hand tests of `internal/core` and `internal/snapshotcheck`; the core's simulations and their planted bugs of snapshots at CI's size, and at 1,000 seeds where you changed an invariant or a model (its own violation by more than one in twenty); `TestEquivalent`; `TestJobs`; root package; lint. Review with fabrik's `code-review` (Claude **on Opus**, codex **on `gpt-6.3-astra`**, plain correctness wording). When merged with `origin/main` and pushed, write the report to `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-snap-format/report.md`, first line `STATUS: question`, second line `ready for premerge`, under 350 words: faults and dead code first; a table of the groups (what they would break, how many mutants, killed by which test / equivalent and why); the not covered and the timed out; what you could not settle; the review by family with model; commits. Then wait in your tab.

**Interpretation:** Settle 63 survivors, 24 uncovered mutants, and 10 without a result, by groups, and look at the 18 that timed out.

**Inferred intent:** Snapshots go on by default next. Their tests should notice any change of the code that matters.

### What I did

**The groups, by what the mutants would break.** The numbers are of the 97.

| What they would break | Mutants | Result |
| --- | ---: | --- |
| The error of a part does not say which table, part, and snapshot it is of | 6 | killed: the error of a missing or damaged object is compared with its names, and that in the event `snapshot_unusable` too |
| A failed read at the start of a write or between its tables hands over a head, or reads on | 5 | killed: each of the 42 reads of a write fails once; a write whose context has ended looks at no other table |
| `LoadSnapshot` drops the write-ahead log after a local failure, keeps it after another, or goes on after an open that failed | 3 | killed: each write, sync, read, and open of the cache fails once, and the files left behind are looked at |
| A busy or failing cache at the start of a load is taken for another position | 4 | killed: a read fails while another connection has changed the cache, and a busy event does not name the snapshot |
| A failed read of the schema after the rows or the index is taken for a broken snapshot, or panics | 4 | killed: a database whose rows and schema do not fit in SQLite's memory |
| A lost lease does not end the load at the next batch or index, or lets it start | 6 | killed: the lease is lost at each point where the load looks, and while the head is on its way |
| A failure of the cache within a part is taken for damage of the part, or the other way round | 8 | killed: the cache fails in the middle of a part, whose download breaks off after it; and the sub-journal cannot be read at the rollback to the savepoint |
| A rollback that leaves its transaction open does not stop the instance | 6 | killed: the writer's rollback fails once |
| A snapshot with a value above the limit of the cache is tried again for ever | 2 | killed: the open ends as the replay of the log does |
| Others with no result: a stale schema after a failed load, a position that is not set, no reason in the event | 3 | killed |
| The second checks of the error, the empty log, the schema, and the end of the transaction | 20 | the code is gone |
| Code of planted bugs | 9 | equivalent |
| Errors of SQLite that come only for want of memory | 10 | equivalent |
| The order of the attributes of an event | 6 | equivalent |
| Work and orders that change nothing | 5 | equivalent |

I planted one or more mutants of each group with `go test -overlay`, so the tree never held one, and read the failure, about 50 in all. The entries are at the end of `/internal/sql/mutation/equivalent.txt`.

**Dead code removed.** In `snapshotStart.load`, the check of `unusable` before `cacheError`, which passes such an error on. In `snapshotLoad.run`, two of three `c.forget()`: every transaction of an instance reads the schema again when its version is another. `Scratch.Read` did not, so it forgets the tables itself now. In `snapshotLoad.part`, the case for a transaction that SQLite has ended: the rollback to the savepoint fails then, and its error is now `errTxEnded`. In the write, the refusal of an empty log that `format.WriteSnapshot` gives too, and `snapshotHeader` and `snapshotTables` are one function, `beginSnapshot`, with one check of the transaction. In `setLoaded`, an error that the reader of the head has excluded.

### Why

The uncovered lines were nearly all paths of a failing cache. Where a fault could not reach one, a check before or after it did the same work.

### What worked

Faults of `faultvfs` with an increasing number of operations before them find the paths without naming a line. A count of the failures tells when the walk has passed the end.

### What didn't work

- To fail `c.loaded` after the rows, 30 small tables were not enough: their schema fits in the first page, which SQLite keeps pinned, so no read came. With 100 tables the first look-up read from the write-ahead log and the second did not, at any size of the rows, because `create index` ends with a scan of the schema. A default of 4 MB in the last table, more than SQLite's 2 MB, made the second read too.
- The fault of a read during the load first hit only the checkpoint. Another connection's `update s4ql_cache set head = head` left the instance's pages valid; a write that changes the row makes it read them again.
- A test that lost the lease by dropping its renewals saw five more ticks. The lease only counts as lost when another instance takes it or it runs out, so a second instance takes it in the hook.

### What I learned

A retry in a `synctest` bubble has no end that a clock bounds: a mutant that makes an error retryable ran until the memory limit of 3 GiB. `waitLong` waits for an hour of the bubble's time, so the test fails in seconds.

### What was tricky

Two conditions one after the other hide each other, as `unusable` before and within `cacheError` did, and it is easy to remove one that is needed. Two of my removals were wrong, and the tests passed with both. The review found them; each has a test now.

- I took the check of the lease before the load for a copy of the load's first tick. The first tick comes after the download of a part, and the head can be on its way while the lease is lost. The instance then made one request more, and took the write lock of a cache that another instance may serve from.
- I took the `c.forget()` of a failed load for needless, because the next transaction of an instance looks at the version of the schema. A read of a `Scratch` did not, and found the tables of the load that had failed.

The other findings that led to a change:

- `beginSnapshot` read the tables after the size of the log had failed, when SQLite may have ended the transaction, and dropped the head when the tables failed, from which the event of a failed snapshot takes its commits. Both are as before the change again.
- The tests of faults did not show that every kind of fault had hit, that a read failed in the load and not only after it, and that no head was handed over. They do now.
- An entry of `equivalent.txt` gave a wrong reason.

Left: a `Scratch` at an empty log gets its refusal from the format now. It is `ErrInvalid` still, with another text, and the check of a log never asks for it. The comments of the tests that say what SQLite keeps in memory stay, since they say why the sizes are what they are.

### What warrants review

The removals in `snapshotLoad.run` and `snapshotStart.load`, the `forget` in `Scratch.Read`, and the order of `errTxEnded` and the error of the rollback in `snapshotLoad.part`. To check a test, plant a mutant of its group.

### Future work

428 mutants of the two files were not in the round, because their declarations had not changed since 1821c3a5. `/docs/todo/mutation.md` names them.

## Step 2: Merge `snap-task`, and remove the last dead check

**Author:** snap-format

### Prompt Context

**Verbatim prompt:**

> Lead here. Good work. Before premerge, so that one run covers both branches: snap-task (head f5bb0daf, in CI now) lands before you. Merge origin/snap-task into your branch (equivalent.txt and docs/todo/mutation.md merge by lines; keep both). Then one thing it left for after both: lastSnapshotOf has a dead error whose removal changes a line of snapshot_open.go: remove it on the merged tree if it is dead there, with the check that shows it. Then on the merged tree: the hand tests of internal/core and internal/snapshotcheck, the core's simulations and planted bugs at CI's size, TestEquivalent, TestJobs, root, lint; push; update the report; wait with STATUS: question, ready for premerge. Also add to docs/todo/mutation.md which declarations of the snapshot files were outside this round (your 428), so the next round is aimed at them.

**Interpretation:** One tree with both branches, without the error of `lastSnapshotOf`, and a list of what no round has run.

**Inferred intent:** One run of `premerge` for both, and a next round that is aimed.

### What I did

I merged `origin/snap-task` at f5bb0daf. `/internal/sql/mutation/equivalent.txt` conflicted at its end, where both branches add entries, and keeps both. `lastSnapshotOf` in `/internal/core/snapshot_task.go` gives no error now, and its two entries in the list are gone. `/docs/todo/mutation.md` has a table of the 418 mutants that no round has run, and the expression that selects the 193 outside planted bugs.

### Why

The error was dead on the merged tree too. The function has three callers. Two take a head from `format.ReadSnapshot`, and the third one that `writeSnapshot` gives after `format.WriteSnapshot` took it. Both refuse a commit that is not 32 bytes, which the case "a commit that is no name" of `/internal/format/snapshot_test.go` checks for both.

### What worked

The keys of mutants hold no line number, so the entries of both branches stayed valid.

### What didn't work

Nothing failed in this step beyond the conflict.

### What I learned

The notes of `snap-task` said that the round ran every mutant of `snapshot*.go`. That holds for `snapshot_task.go`, which is new since 1821c3a5, and not for `snapshot.go`. The sentence says so now.

### What was tricky

10 of the 428 stood in `snapshotTables`, which this branch merged into `beginSnapshot`, so 418 are left.

### What warrants review

The three callers of `lastSnapshotOf`.

### Future work

The round over the 193 mutants.
