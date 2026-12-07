# Diary: closing the review's gaps in the tests of randomblob

An independent review of pull request #324 (`randomblob`) found no wrong answer and no broken rule, but five planted faults that no test caught (G1 to G5) and eight minor findings (m1 to m8). This round closes them with tests, records the lead's decision on the access, merges `main` into the branch, and lands the pull request. The earlier diary of the feature is `/docs/diary/2026-12-04-randomblob.md`.

## Step 1: the merge of main, and the tests of G1 to G5 and m1 to m5

**Author:** randomblob review-fixes builder

### Prompt Context

**Verbatim prompt:** (the lead's brief, abridged) "You close the gaps that an independent review found in the tests of one pull request of the Go project s4ql ... First: `git fetch origin`, then `git checkout -B randomblob-fixes origin/randomblob`, then `git merge origin/main` ... 1. The five uncaught faults (G1 to G5 in the review). For each, add a real test in the engine's tests of `randomblob` ... then plant the review's fault exactly as it describes it, see the test fail, and take the fault out ... 2. Minor findings: m1 ... m2 and m3 ... m4 ... m5 ... 3. Record the lead's decision on the builder's open question in `docs/todo/randomness.md` ... Landing ... Report ..."
**Interpretation:** merge main, turn the review's scratch tests into subtests of `TestEngine_randomblob` and lines of `TestCheck`, prove each against its planted fault, add the minor tests, a lint rule for `AddTestRandomblob`, and the decisions in the docs; then run the checks and merge #324.
**Inferred intent:** the guarantees that `docs/todo/randomness.md` writes down for an update that draws are held by tests, not by the code happening to be right.

### What I did

The merge of `origin/main` (#325, the planted bugs of the select list) conflicted in one place: `resultList.bind` in `/internal/engine/results.go`, where main planted `notNullIsNull` around `bindExpression(..., b.now)` and this branch had changed the argument to `b.env`. The resolution keeps main's planted bug and the branch's `b.env`. `operator.go` and `subquery.go` merged on their own; main's `existsComputesList` binds the select list of `exists` with the branch's `never` environment, which draws nothing.

Seven subtests in `/internal/engine/expression_test.go`, `TestEngine_randomblob`:

- G2, "should change the rows of an update that draws in SQLite's order": a table whose first row by `t_n` (k = 3: n = 2000, w NULL) fails in another way than its first row by the key (k = 1: s NULL), with the limit at 1000, against SQLite, alone and in a transaction.
- G1, "should check NOT NULL on each row that an update whose WHERE draws changes": `update t set h = null where u <> hex(randomblob(4))` and five more, on rows that match.
- G3, "should read the rows of an update that calls randomblob on the side of a condition with the column once": the counting host, four draws, on a core and a memory instance.
- m4, "should compute the WHERE of every row of an update that draws before it changes the first": 5 draws for an update that fails at its first row.
- G4, "should fail with SQLite's UNIQUE error where an update that draws gives two rows one key": a blob key, alone, and in a transaction with a change before and after, then a restart.
- m1, "should compare drawn blobs ... by their bytes, unsigned, and a prefix first": 23 statements against SQLite over 17 blobs on either side of `x'ec814c72'`, the fixed stream's `randomblob(4)`.
- m2 and m3: a call inside two others over four rows, and a query in a transaction.

G5 is four lines in `TestCheck` of `/internal/sql/stmt/check_test.go`. m5 is a rule of forbidigo in `/.golangci.yml`.

Each planted fault, alone, and the test that failed:

- G1 `perRow := false` in `update.newRow`: the NOT NULL subtest, and also the G3 and m4 counts (the internal error comes before the count).
- G2 `if o.by != nil {` in `update.run`: the order subtest only.
- G3 `if random(c.Value) {` in `draws`: the tested-side subtest.
- G4 an `upsert` in place of `uniqueFailed` when `u.draws`: the UNIQUE subtest.
- G5 `PerRow()` in `comparand.hasColumn`: all four new lines of `TestCheck`.
- m1 signed bytes in `compareScalars`: the comparison subtest (`b < randomblob(4)`) and the UNIQUE subtest; length before content: the comparison subtest.
- m2 a `Random` that looks one level down: the subtest of a call inside two others.
- m3 an `Env` whose `Random` does nothing in `Conn.queryIn`: the subtest of a query in a transaction.

### Why

The review's scratch tests were written to find faults, under scratch names and with a helper of their own; the package's style is subtests of `TestEngine_randomblob` with sentences for names, `duo` for SQLite, and the counting host where the count is the point.

### What worked

The review's statements carried over unchanged, and every plant failed a new test at the first try. The offsets of the four new lines of `TestCheck` were right as computed by hand.

### What didn't work

- A first plant of m3 that wrote `expr.Env{...}` into `/internal/engine/tx.go` did not build: `internal/engine/tx.go:521:90: undefined: expr`. Planted again as `env := r.moment.env(); env.Random = func([]byte) {}`.
- A scratch package created with a compound shell command was refused by the worktree's guard ("this command is too complex to verify that it stays inside the worktree"); I wrote the scratch file with the editor instead and ran the test alone.

### What I learned

- Every update, not only one that draws, adds the keys of all the rows that its `where` holds for to a key set before it changes the first (`changeRows`); "one pass" in the roadmap is about the outcome, the error that comes first, not about when the `where` is computed. That is why m4's count is 5 and not 1.
- The sort by an alias compares blobs with `compareKey`, not `compareScalars`, so the two plants of m1 do not reach it; the comparisons in `where` do.

### What was tricky

Choosing rows for m1 so that each plant changes an answer: `x'ec814c72'` starts above 0x7f, so `x'7f'` and `x'14'` flip under signed bytes, and `x'ff'` (shorter, bigger) and `x'0000000000'` (longer, smaller) flip under the length first. A prefix alone does not tell the length-first plant from the right order.

### What warrants review

The rule of forbidigo with `analyze-types`: it matches `sqlite.Conn.AddTestRandomblob` by its package path, does not flag the method's declaration or `AddTestFunctions`, and is turned off for `_test.go` files by an exclusion. I checked it with a scratch package that called the method both as a call and as a method value: both were flagged.

### Future work

None beyond what `/docs/todo/randomness.md` keeps open.

## Step 2: self-review and the runs

**Author:** randomblob review-fixes builder

### Prompt Context

**Verbatim prompt:** (the brief of step 1) "For self-review, use the `fabrik:code-review` skill over your own commits; if you spawn a reviewer for it, one, on Opus." and the list of runs "After the merge and your changes, once".
**Interpretation:** one Opus reviewer over the commits after the merge and the merge's resolution, then the runs of the brief, once.
**Inferred intent:** the pull request lands with its tests reviewed and the merged engine checked by the generated checks that the merge could affect.

### What I did

One Claude reviewer on Opus, with the skill's brief, in place of the skill's three-family panel, as the brief asked. It reasoned each test through against its planted fault and found the merge's resolution and the roadmap's sentence on `changeRows` right. I acted on three of its findings: the G3 subtest accepted any error, and now pins each statement's error (`evaluation error`, or `NOT NULL` of `h`), and a replant of G3 still fails it; the exclusion of forbidigo for `_test.go` files took every pattern, and now takes only `AddTestRandomblob` (`text:`); and `docs/todo/randomness.md` said the planted G3 fault draws 8 for every form (only the forms of `1 / (n - 4)` do, those that set NULL draw 1), called the call in `'m_' || lower(hex(randomblob(4)))` "two levels down" (it is inside two calls), and said a stream by position "could not be compared" where it could where both sides draw in one order. I left its nitpick that `inBoth` could become two methods of `duo` replacing older inline copies, which would touch tests outside this change.

The runs, on the merged code with the new tests:

- `go build ./...`; `go test -count=1 ./internal/sql/... ./internal/expr/...`: ok, `TestEquivalent` included (the merge moved no function that `equivalent.txt` names).
- `go test -count=1 -timeout 30m ./internal/engine/`: ok, 219 s.
- `S4QL_ENGINE_SIM_SEEDS=100 go test -count=1 -run '^TestSimulation$' ./internal/engine/`: ok, 211 s.
- The fifteen planted bugs of the select list and the seven of the upserts, `S4QL_ENGINE_SIM_SEEDS=200 go test -count=1 -v -run '^TestSimulation_plantedBugs$/^(...)$' ./internal/engine/`: ok, 383 s. Seeds of 200 that find each: unsortedAlias 28, descAscends 22, tiesForward 5, listBeforeLimit 24, keyFailsLate 22, nullComparesZero 50, notNullIsNull 75, existsAlways 188, existsComputesList 40, existsReadsOn 22, limitZeroComputes 38, subqueriesReversed 13, existsAgain 13, noFromTwice 150, aliasLost 197; nothingWrites 124, whereIgnored 122, excludedOld 116, countNoInsert 199, returnProposed 33, partsOnConflict 47, anyTarget 98 (the same seven counts as in `/docs/diary/2026-12-04-simulation-upserts-merge.md`).
- `FuzzSQL` for 90 s: ok, 407,925 execs.
- The root package with `-short`, and the module `internal/sqlite/crosscheck` with `-short` from its directory: ok.
- `TestEngine_randomblob` and the new lines of `TestCheck` with `-race -count=30`: ok.
- `make lint` (which lints the crosscheck module too) and `make check-browser`: ok.

### Why

The merge joined main's planted bugs and this branch's environment in the same files of the engine, so the simulation and the planted bugs that run through them are the check that both still hold.

### What worked

Every planted bug was found by its own violation at 200 seeds, and the upserts' counts are unchanged by the merge.

### What didn't work

Two shell commands were refused by the worktree's guard as too complex to verify (`git -C ... show --remerge-diff` with redirections, and `make check-browser` followed by `git status` in one line); I split them, and gave the reviewer the git commands to run itself.

### What I learned

A golangci-lint exclusion by path applies to every pattern of the linter it names; a `text:` key scopes it to one issue.

### What was tricky

Pairing the counts of `-v` output with the names of the subtests: the counts are logged before each subtest's PASS line, in the same order, which the seven unchanged counts of the upserts confirm.

### What warrants review

The pinned errors of the G3 subtest, and the decision recorded in `/docs/todo/randomness.md` under "Decided".

### Future work

None from this step.
