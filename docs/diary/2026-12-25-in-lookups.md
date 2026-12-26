# Diary: `in` of a list as lookups by key

`x in (list)` filtered the rows of the access that the rest of the `where` chose, so `id in (3 values)` read the whole table. This piece of work makes it look its values up by the key. The design is the study [key-lookups-2026-12-25.md](../research/key-lookups-2026-12-25.md), part A1.

## Step 1: the lookups in the engine and the storage core

**Author:** builder

### Prompt Context

**Verbatim prompt:** "Build only the list form (`x in (?, ?, 3)` and `a = ? and b in (...)` on a composite key or index, by the study's exact conditions). `in (select ...)`, `or`, `like`, and `min`/`max` are later steps for other builders: do not build them." And, for the rule: "the distinct non-NULL values of the list are looked up once each, in key order (turned for `desc` or a backward reading). Whether lookups are used is decided by the statement's text and the schema alone, never by the list's length, its values, or the data." The brief also asks for generated checks in a profile `inlookup` in slot 53, at least eight planted bugs, a search against SQLite, telemetry, records, and a review by two model families. During the work the lead added: "Locally run only the tests your change touches, one process at a time. For everything whole [...] push your branch, open a DRAFT pull request [...], and read its 42 checks with gh pr checks. Do not merge it; name it in your report."
**Interpretation:** A set of points is one scan of one key with gaps. It needs a place of its own in the access, since every rule for `=` reads the pinned columns as columns of one value.
**Inferred intent:** Stop the full scans of 44 statements of real applications without a new source of wrong answers.

### What I did

`condition.points` holds the sorted distinct values of a list that needs no row, and `chooseAccess` in `/internal/engine/access.go` fits an IN at the first column of a key that nothing pins. The access keeps the values in `points` and the pins after them in `after`, apart from `equal`. `access.scans` gives one scan of the storage for each value, forward or backward. For a sort, `/internal/core/index.go` takes `IndexScan.In` and reads the values in one scan. The event got `statement.in.lookups`. The models `ChosenAccess`, `JoinModel`, and `DistinctModel` got the same rule, written from the roadmap.

### Why

A set of points is a scan of a key with gaps. As a range it keeps the promised order, and nothing that reads the length of `equal` as "columns with one value" goes wrong.

### What worked

Keeping the IN in the filter. The access can then only leave rows out, and the binary search in the sorted values makes the second test cheap.

### What didn't work

`golangci-lint run ./internal/...` reported `internal/sql/stmt/stmttest/joinmodel.go:1208:4: SA4006: this value of value is never used`. My first fix took the value of every element first, and `TestDifferential` panicked with `stmttest.BoundValue of the term of an expression, which has no value of its own`: an element that is computed has none. The second computes the value only where there is one.

### What I learned

The study proposed the access `none` for a list of NULL alone. Then the plan would depend on the values of the arguments, so it is an access with no point instead.

### What was tricky

Which candidate wins. An IN that counts as less than a pin would leave `a = ? and b in (...)` on a key `(a, b)` behind an index on `a`. One that counts as a full pin would tie with a key that `=` holds whole. It counts as a pin, and loses a tie to a key without an IN.

### What warrants review

`fit`, `better`, and `place` in `/internal/engine/access.go`, and `table.checkScan` with the statement of a scan with `In` in `/internal/core/index.go`.

### Future work

IN of a subquery, `or`, `like`, `min`, and `max` by a key, which the study has.

## Step 2: the generated checks and the planted bugs

**Author:** builder

### Prompt Context

**Verbatim prompt:** as in step 1.
**Interpretation:** A profile whose statements reach every rule often enough that a fault in any of them is found, without moving another profile.
**Inferred intent:** The checks and not the reader should find the next fault here.

### What I did

The profile `inlookup` at slot 53 in `/internal/sql/stmt/stmttest/lookups.go`, its kinds and their floors in the four `testdata/reached` directories, nine seeds of `FuzzSQL`, and ten planted bugs, `pointsTwice` to `pointsTrusted`, in `/internal/engine/bugs.go`. `pair.againstScan` runs each query a second time by a scan of every row.

### Why

SQLite says whether the rows are right, and not whether the lookups ran. The models and the event say that.

### What worked

A script compared every digest and every count of the other 41 profiles with `main`: none moved.

### What didn't work

At first `pointsDescending` was found by 2 of 100 seeds, and `pointsTwice`, `pointsAsWritten`, and `pointsNull` only by an internal check of the core. The draws `along` and two INs on one column fixed the first, and the bugs now leave sorted scans alone.

### What I learned

An order that a sort restores hides every fault in the order of the lookups. Only an ORDER BY that the key itself delivers shows one.

### What was tricky

The merge with foreign keys, which had its own profile and counts in the same files. The rows of `inlookup` are written again from its own runs by a script, on top of those of `main`.

### What warrants review

The accepted symptoms of the ten bugs in `/internal/engine/simulation_test.go`.

### Future work

None.

## Step 3: the search against SQLite, and the oracle

**Author:** builder

### Prompt Context

**Verbatim prompt:** as in step 1.
**Interpretation:** Look for faults with statements that the profile does not write, and show that the checks report a fault.
**Inferred intent:** The worst fault of an earlier piece of work was found by running statements, and not by reading.

### What I did

A generator of its own, not committed, drew 540 databases with two tables of random keys, types, and indexes, and 18,537 statements on them, each query in several directions and by the forced accesses. 498 more were written by hand, where IN meets joins, `or`, correlated subqueries, bodies, `union`, groups, `limit`, upserts, and updates of the column that it looks up. Then three overlays: an engine that never looks values up, an oracle that fails on every IN of a list, and a model that leaves the last value out.

### Why

The profile and the engine have the same author, so what one forgets the other may too.

### What worked

No statement gave another answer than SQLite but for errors and refusals that existed before. Each of the three overlays was reported by `TestDifferential` and by `TestSimulation`.

### What didn't work

The first runs of the search reported differences that were its own: it bound arguments of a WHERE that it had thrown away, and compared the count of changes after a refusal.

### What I learned

`or` in the WHERE of DO UPDATE is refused, so an upsert with an IN needs no rule for it.

### What was tricky

Comparing rows before an error. SQLite gives `null` for a division by zero and goes on, so the rows before the engine's error are a prefix of SQLite's only where the order is total.

### What warrants review

Nothing in the tree.

### Future work

None.

## Step 4: the reviews, what CI found, and the merge

**Author:** builder

### Prompt Context

**Verbatim prompt:** as in step 1, and of the lead's later messages: "Merge origin/main and recount exactly once, as your last step before the final report, one process, nothing else running beside it."
**Interpretation:** Have a Claude and an OpenAI reviewer read the work, fix what is right, and leave the whole suites to CI.
**Inferred intent:** Trust in the answers, on a machine that many builders share.

### What I did

Three rounds of review. The first, on `c263e939`, had two Opus reviewers, since codex had no quota left. The second was codex on `44db7071`. The third was both, on everything after the first. None found an answer that differs from SQLite's.

What changed after them: lookups of whole primary keys ask for no index; the list of a sorted scan is filled with NULL and no longer with its last value, which bound a long blob thousands of times; the oracle of SQLite's plans no longer takes several values of a unique index for one row, nor one value after a pinned unique index for several; and both test doubles of the storage read `IndexScan.In`.

### Why

A reviewer that has not written the code sees what its author takes for granted.

### What worked

Codex found the padding and the oracle's fault, which two Opus reviewers had passed over. A run of 2,049 statements on 60 fresh databases after the change of the padding gave no difference.

### What didn't work

CI failed on `191b8643` in five jobs, from three causes. `keys_test.go:476: Expected "a scan with 1 pinned", but got "a scan with 1 pinned of 2 values"`, a test that states the access of such statements, which I had not run. `no such mutant: internal/core/index.go scanConditions swap arguments: ...`, since the list of equivalent mutants names expressions that the work rewrote. And `correlated reaches "reached: update WHERE that reads a scan of every row ok, rows changed" 0 times, and at least 6 were expected`.

The last one showed that my check that no other profile moved was too weak. It compared the count files with those of `main`, and I had recounted only my own profile, so it could not see what another profile no longer reaches. The updates of `correlated` with `k in (...)` read every row before and look their keys up now, so the row is gone from the file.

A run of the planted bugs at 1,000 seeds, stopped halfway for the load, had `pointsWrongColumn` found by `UNIQUE constraint failed: lines.a, lines.b`, a symptom that its row did not name.

After the merge, `pointsTwice` was found by a symptom without a name in its row too, `the event of the DISTINCT has statement.distinct.rows "3", and the model "2"`: a DISTINCT compares the row that the bug reads twice. With more seeds, one reported a difference without any bug: a sorted join with a LIMIT failed with `s4ql: division by zero` where the oracle gave a row. The engine was right. `JoinModel` left a first ORDER BY column of TEXT bare, so SQLite took the order of the loops for it, sorted one value at a time, and stopped at the LIMIT before the row that fails. That fault is as old as the model of joins and needs no IN; `TestJoinModel_Outcome` has it now.

The recount after the merge moved 2,453 rows of the simulation's cells of other profiles, those that write lists. With the lookups turned off in the engine and in the model, 13 profiles that I ran again gave every row of `main` exactly, so the lookups are the whole cause: the statements read other rows, and the schedule of a simulation follows its reads.

### What I learned

The count files hold a third of what a run reached, so an unchanged file does not show that a run reaches the same.

### What was tricky

Which IN of a statement with several serves its access cannot be told from the event. `stmttest.LookupKinds` now counts the kinds of the list only for a statement with an IN on one column.

### What warrants review

`wantPlans` in `/internal/engine/differential_test.go`, the first term of ORDER BY in `JoinModel.Query`, and the row that left `TestGenerated.tsv`.

### Future work

`where state in ('new', 'done') order by id limit 5` with an index on `state` reads every matching row and sorts, where the scan by `id` could stop early. It is in `/docs/todo/key-lookups.md`.
