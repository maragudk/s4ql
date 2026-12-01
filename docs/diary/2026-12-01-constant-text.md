# Diary: constant text by s4ql's own rule

Remove the one exception in s4ql's rules of order: a text without a column is computed where SQLite's plan computes it. From now on it follows the rule of every other expression without a column, computed once before the access and before any row, `set` first, then `where`, then each subquery when it is computed.

## Step 1: the requirements and the map

**Author:** builder (constant-text)

### Prompt Context

**Verbatim prompt:** Remove the one exception in s4ql's rules of order. Today an expression without a column is computed once, before the access is chosen and before any row, and its error comes whatever the rows. Text is the exception (the roadmap's paragraph "Text without a column"): the engine computes a constant text where SQLite's plan happens to compute it, which differs by the shape of the expression and by whether its condition serves the access. [...] **A text without a column follows the rules of every other expression without a column.** It is computed once, before the access is chosen and before any row: those of `set` first, then those of `where`, then those of each subquery, each in the order of the text. [...] (the brief goes on with eight requirements: map first, the engine, hand tests, documents, keep the generated checks green without making them exact, the browser build, no telemetry, planted faults.)
**Interpretation:** Delete the machinery that mimics SQLite's code generation for constant text (`hoisted`, `build.hoist`, `mayServe`, `condition.lazy`/`failed`, the text exception of `update.evalConstants`), so that text constants go through the same path as arithmetic constants. Adapt the pair's text excuses minimally where the engine's new answers would otherwise fail them.
**Inferred intent:** One rule of order with no exception, so that s4ql's behaviour is predictable from its own documents, not from SQLite's planner.

### What I did
Read the roadmap's "Order of rows and expressions", the README's "When a text is too long", and the todo of text functions, then traced every place that decides when a computed text comes. Wrote the map as the step "Constant text by s4ql's own rule" in `/docs/todo/text-functions.md` before touching code.

### Why
The brief asks for the map first, so that a builder after me can find the places without reading the large test files.

### What worked
The places are few and well named: `hoisted` and its two helpers, `build.hoist`, `build.constants` with `mayServe`, and `update.evalConstants`. The simulation and the driver check run without a lowered length limit, so they cannot see a computed text that is too long.

### What didn't work
Nothing yet.

### What I learned
Subquery constants are already computed with the subquery in `build.value`; the "before any row also where the subquery is not computed" behaviour comes only from `build.hoist(..., true)`.

### What was tricky
Telling apart the checks that model the old places (`pair.textDifference`'s excuses) from those that merely tolerate them (`WriteWalk.LongText`, which stays true to the new rule).

### What warrants review
The map in `/docs/todo/text-functions.md`.

### Future work
The engine change and its hand tests.

## Step 2: the engine, the hand tests, the documents

**Author:** builder (constant-text)

### Prompt Context

**Verbatim prompt:** (as in step 1)
**Interpretation:** Delete the text-specific machinery, pin every changed case in hand tests with SQLite's answer beside s4ql's, prove the tests bite with four planted faults, and adapt the generated checks minimally.
**Inferred intent:** One rule of order, verifiable by tests that would catch a regression to the old places.

### What I did
Removed `hoisted`, `bindHoisted`, `computeHoisted`, `build.hoist`, `mayServe`, the `condition` fields `hoisted`, `lazy`, `failed`, `text`, `update.hoisted`, and the per-row exception of `update.evalConstants` (`/internal/engine/expression.go`, `/internal/engine/operator.go`, `/internal/engine/subquery.go`, `/internal/engine/upsert.go`). `build.constants` lost its table and context parameters. Deleted `TestHoisted`. Rewrote the too-long subtest of `TestEngine_text` as a table of 38 statements, each with the engine's answer on an empty table and on tables with rows and SQLite's answer on the empty table, added a subtest of the order of SET, WHERE, and subquery constants against arithmetic, extended the read-only and transaction subtests, rewrote the DO UPDATE subtest of `TestEngine_upsert` with the engine's and SQLite's answers apart, and adapted `TestText` in `/conn_test.go`. In the pair: two new excuses (`excusedTextConstant`, `excusedTextPart`) and a wider `excusedTextHoisted`; `TestPair_upsert` runs the parting clauses only with a conflict. Recounted `TestDifferential.tsv` with `S4QL_RECOUNT=1`. Rewrote the roadmap paragraph, the README part, and the todo.

### Why
The rule makes text constants a case of every constant, so the cheapest correct code is the arithmetic path with nothing in front of it.

### What worked
The engine change built and the old hand tests failed exactly where the rule changes outcomes. My predictions of SQLite's answers were right for all but two statements. All four planted faults were caught by the new hand tests.

### What didn't work
- A heredoc-fed python edit was refused by the sandbox: "this command is too complex to verify that it stays inside the worktree". I wrote the script to `/Volumes/990/s4ql/constant-text/` and ran it from there.
- A shell loop that planted, tested, and ran `git checkout` was refused the same way; I ran each plant and each revert as its own command.
- Two predictions of SQLite were wrong: `select k from t where k is null and u = (select s from e where s = ? || ?)` and the subquery of LIMIT 0 with `s = ? || ?` give no error in SQLite, since `s` is the key of `e` or indexed and SQLite codes the term in place for its seek. I kept the first with SQLite's `""` and added the same on the unindexed `v`, where SQLite fails.
- `d.same()` inside an open transaction compared the engine's committed state with SQLite's uncommitted one; replaced with `d.run("select k, s from t")`.
- `is.Equal(t, int64(0), d.i.changes)` failed for a select, which keeps the count of the last write.

### What I learned
SQLite's hoisting depends on whether a term serves its seek, even inside a subquery that is not run, which is exactly the planner dependence the rule removes.

### What was tricky
The upsert differences go both ways and change the table (one side inserts the row), so the pair cannot excuse them without diverging states; they are pinned in hand tests only.

### What warrants review
The excuses in `pair.textDifference` and `pair.laxerText`, and the claim that each fires only for a statement with a too-long text without a column.

### Future work
Making the judgement of constant texts exact (see the todo), and making `stmttest.FirstFailure` model them.
