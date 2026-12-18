# Diary: Generating sums and averages

## Step 1: Inputs that distinguish scan orders

**Author:** sum-avg-workload

### Prompt Context

**Verbatim prompt:** “Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-sum-avg-workload/brief.md and carry it out. You are in a linked git worktree: git add and git commit write to the main checkout's .git directory, which your sandbox blocks, so run them with escalated permissions.”

**Interpretation:** Extend the aggregates profile, its four SQLite comparisons, required kinds, and planted faults. Measure the effect on the nightly shards. Stop on a production discrepancy and report a minimal example.

**Inferred intent:** Check exact results, including the bits of reals and errors, for the order the engine chose, even inside a transaction or subquery.

### What I did

I extended the random expressions, misuse cases, and subqueries of /internal/sql/stmt/stmttest/aggregates.go. One in three sequences starts with six rows in a separate table. A secondary index puts them in reverse order. Inserts rotate and the queries run in shuffled order.

### Why

An integer total can cross the limit and come back. The real inputs of TestEngine_sumOrder cancel with different low bits in opposite orders. Independent draws seldom keep these six rows together.

### What worked

`go test -count=1 -run '^(TestNewSequence|TestAggregates|TestProfiles)$' ./internal/sql/stmt/stmttest` passed. Only the aggregates digest moved, to 2278823a040af468.

### What didn't work

`go test -run '^TestAggregates$' .` in the package first failed opening the Go build cache with `operation not permitted`. With cache access it gave `sumAgg = 0`. The first run with the new forms failed at `select sum('abc') from t1`. I moved that case to binding. A repeated refused sum used as text then gave `s4ql: not supported: number in a concatenation (at offset 121)`. Its outer uses now expect a number.

### What I learned

The statement pass recognizes a sum as numeric even when binding will refuse its argument.

### What was tricky

A transaction may undo a setup call, so the checks have to measure actual values and order.

### What warrants review

Check the ordered inputs, including the sign of zero after multiplication, and the digest of each profile.

### Future work

Order SQLite's scans and check each finalization before outer expressions.
