# Diary: Smaller samples for the generated checks

## Step 1: Requirements

**Author:** lower-sizes

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-lower-sizes/brief.md and carry it out. You are in a linked git worktree: git add and git commit write to the main checkout's .git directory, which your sandbox blocks, so run them with escalated permissions.

**Interpretation:** Try the twelve former sample sizes in /docs/todo/ci.md after #467. Keep the examples on the same checks, account for the floors and the rates at 1,000 seeds, and measure what CI and the nightly stand to save.

**Inferred intent:** Avoid paying for a large sample on every run to reach a few rare cases.

### What I did

Read #466 and #467, compared their examples, and started a recount of the eight profiles at the smaller sizes with every floor intact.

### Why

The order checks of #467 changed the sequences that #466 had measured.

### What worked

The ordinary checks already add each pinned seed outside the sample once. The hand tests check its own tally.

### What didn't work

`GOMAXPROCS=4 make recount PROFILES=limittext,forward,uniqueorder,bodyanswers,keys,windows,addcolumn,aggregates` failed at setup with `operation not permitted` opening Go’s build cache. I reran it with access to that cache.

### What I learned

The planted bugs take their seeds independently of the size of the simulation cells.

### What was tricky

The hammer sample of aggregates doubles after the reduction for a slow run. Its former size of 25 gives 50 seeds in a plain run.

### What warrants review

Check each shortfall against a replay of the seed that makes it up. Count the extra pins when estimating costs.

### Future work

Compare the estimates with the first runs of the smaller samples.
