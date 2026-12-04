# Diary: merge main into simulation-upserts (#320)

Pull request #320 (upserts in the engine's simulation, seven planted bugs of upserts) conflicted with `main` after #311 (`strftime` of the current time) handed the statement's instant through the engine's builders.

## Step 1: resolve the conflict and check the merge

**Author:** builder (simulation-upserts-merge)

### Prompt Context

**Verbatim prompt:** "`git merge origin/main` and resolve the conflicts so that both changes hold completely: every planted bug's branch as the pull request has it, and the statement's instant handed on exactly as `main` has it (for example where the pull request builds a `build{...}` value with `bugs: planted` for `doUpdate`, `main`'s new fields of that value must be kept)."
**Interpretation:** merge `origin/main` into the branch, keep both sides of each conflict, check, push, and land #320.
**Inferred intent:** land the simulation of upserts without losing the instant of #311 or a planted bug.

### What I did

`git merge origin/main` conflicted in one place, `/internal/engine/operator.go` in `buildSink`: the pull request builds `build{..., bugs: planted}` for `doUpdate`, and `main` added `now: now` to the same literal. The resolution keeps the pull request's lines (the comment, `planted := bugs{partsOnConflict: b.partsOnConflict}`) and adds `now: now`. `/internal/engine/tx.go` and `/internal/engine/upsert.go` merged on their own; their diff against the pull request is exactly `main`'s change (`r.moment.now` to `buildSink` and `buildQuery`, `b.now` to `bind` and `bindExpression`).

### Why

Without `now`, `DO UPDATE SET x = strftime(...)` would bind the current time as zero.

### What worked

All checks passed: `go build ./... && go vet ./internal/engine/`; `go test -count=1 -timeout 30m ./internal/engine/` (196 s); `TestEngine_strftime|TestEngine_upsert`; `S4QL_ENGINE_SIM_SEEDS=100` `TestSimulation` (263 s); `go test ./internal/sql/...`; `make lint`; `make check-browser`. The seven new planted bugs at `S4QL_ENGINE_SIM_SEEDS=200` (`-run '^TestSimulation_plantedBugs$/^(nothingWrites|...)$'`, 169 s), found by seeds of 200: nothingWrites 124, whereIgnored 122, excludedOld 116, countNoInsert 199, returnProposed 33, partsOnConflict 47, anyTarget 98, none by a foreign violation.

### What didn't work

Nothing failed.

### What I learned

The subtests of `TestSimulation_plantedBugs` are named after the bugs, so `-run '^TestSimulation_plantedBugs$/^name$'` selects one.

### What was tricky

Nothing; the one conflict was mechanical.

### What warrants review

The `build{...}` literal for `doUpdate` in `buildSink` in `/internal/engine/operator.go`: it must carry both `now` and `bugs: planted`.

### Future work

None.
