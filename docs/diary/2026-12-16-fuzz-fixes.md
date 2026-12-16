# Diary: Three older findings of `FuzzCheck`

Verify and fix three pre-existing `FuzzCheck` failures in `/internal/sql/stmt`, then run `FuzzCheck` for 10 minutes with nothing skipped and fix any further test gaps found.

## Step 1: Verify and fix the three older `FuzzCheck` findings, run 10-minute fuzzing, and self-review

**Author:** builder

### Prompt Context

**Verbatim prompt:**
> Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-fuzz-fixes/brief.md and carry it out.

Brief summary:
1. Verify and fix `CREATE INDEX A/**/oN"0"(A)/*;` (or `create index i on t(a)/*;`): drop one trailing `;` byte in `stmt.CreateIndex.SQL` when no `;` token ends the statement, check `indexTooBig` against SQLite right at the length limit, and refuse a `CREATE INDEX` whose kept text ends in an unclosed `/*` with a new vocabulary name in `/internal/sql/stmt/README.md` and `/docs/todo/sql-front-end.md`.
2. Verify and fix `CreAte tABle A(A int primArY keY defAult(0  ))striCt,without rowid`: determine whether the `pragma_table_xinfo` mismatch is only in the test reference or visible to a caller, and fix if only the reference (or stop and ask if caller-visible).
3. Verify and fix `UPDATE t1 SET x = randomblob(220416100)`: bound what the reference checks in `/internal/sql/stmt/stmt_test.go` compute without losing checks around the length limit, below 1, and of wrong types.
4. Run `FuzzCheck` for 10 minutes with nothing skipped; fix up to three further test-gap findings, or report any production fault.

**Interpretation:** Fix each of the three named findings in its own commit with a failing-before/passing-after fuzz seed, run `FuzzCheck` for 10 minutes to catch any additional gaps, self-review with competing reviewers, and validate across the repository.

**Inferred intent:** Make `FuzzCheck` run cleanly for extended fuzzing runs without tripping on known production edge cases or test-harness blind spots, while keeping s4ql strictly faithful to SQLite's behavior.

### What I did

I verified all three findings against SQLite and our vendored SQLite C source (`/internal/sqlite/c/sqlite3.c`), then fixed each in a commit of its own on branch `fuzz-fixes`:

1. **Commit `a688dbe3` — `CREATE INDEX` trailing `;` byte and unclosed `/*;`:**
   - Verified in `/internal/sqlite/c/sqlite3.c` (`sqlite3CreateIndex`) that when no `;` token ends a `CREATE INDEX`, `pParse->sLastToken` is the zero-length EOF token, yet SQLite executes `if (pName->z[n-1]==';') n--;`, dropping one final `;` byte from the kept SQL text. For a trailing three-byte comment `/*;`, dropping `;` leaves `/*`, which SQLite tokenizes as `/` and `*` and refuses on schema reload with `malformed database schema (A) - near "/": syntax error` (code 11). By contrast, `sqlite3EndTable` checks `if (pEnd2->z[0]!=';')` so `CREATE TABLE` is unaffected.
   - Updated `recognizer.createIndex` in `/internal/sql/stmt/recognize.go` to drop one final `;` byte from `stmt.CreateIndex.SQL` when `!r.tree.Semi.Present()` and `r.src[end-1] == ';'`, and added `trailingUnclosedComment` to re-tokenize the last trailing token after `c.RParen.End()` and refuse the statement as `comment /*; at the end of CREATE INDEX` (at offset `c.RParen.End()`) when dropping `;` turns the last token into a non-comment (so `/*;`, ` /*;`, and `/**//*;` are refused, while `/*x;`, `--;`, `--/*;`, `/*/*;`, `/*; `, and `/**/;` stay supported with exact `CreateIndex.SQL`).
   - Added seed `/internal/sql/stmt/testdata/fuzz/FuzzCheck/create-index-unclosed-comment`, unit tests in `/internal/sql/stmt/check_test.go` and `/internal/sql/stmt/split_test.go`, and length-limit boundary sweep forms (`/*x;`, ` -- end;`, `/*x; `) in `/internal/engine/index_test.go` to pin `indexTooBig` byte-for-byte against SQLite.
   - Recorded the new refusal in `/internal/sql/stmt/README.md` and `/docs/todo/sql-front-end.md`.

2. **Commit `3b874b58` — Vertical tab in `stmt.Default.Span`:**
   - Testing `CreAte tABle A(A int primArY keY defAult(0  ))striCt,without rowid` with two regular ASCII spaces passed `FuzzCheck` immediately. Checking `/docs/diary/2026-12-16-count-star.md`, `/internal/sqlite/c/sqlite3.c` (`sqlite3DbSpanDup` / `sqlite3CtypeMap`), and `/internal/sql/token/token.go` revealed the actual failing input had a space followed by a vertical tab (`0 \v`, `0x20 0x0b`), which rendered visually like two spaces in terminal output.
   - SQLite's tokenizer allows `\v` inside a `Space` token started by another whitespace character, and `sqlite3DbSpanDup` trims all six whitespace bytes (`' '`, `'\t'`, `'\n'`, `'\v'`, `'\f'`, `'\r'`). `isSpace` in `/internal/sql/stmt/recognize.go` omitted `'\v'` (unlike `recognize.go:2336`, which already trimmed `" \t\n\v\f\r"` for `ResultColumn.Text`).
   - Verified no caller of s4ql can observe `stmt.Default.Span` (`/internal/engine` and `/internal/core` never read `Default.Span`; only tests do). Added `'\v'` to `isSpace` in `/internal/sql/stmt/recognize.go`, added seed `/internal/sql/stmt/testdata/fuzz/FuzzCheck/default-vertical-tab`, and added test cases for trailing `\v`, leading `\v`, and UTF-8 BOM in `/internal/sql/stmt/check_test.go`.

3. **Commit `e93cd133` — Bound `SQLITE_LIMIT_LENGTH` during stepping in `stmt_test`:**
   - Added `stepLimit(src)` based on `stmttest.LengthLimit` (1,000 bytes) and `withLimit` in `/internal/sql/stmt/stmt_test.go` so that `PrepareFirst` and DDL still run at SQLite's full 1 GB limit (preventing false `SQLITE_TOOBIG` on long unaliased column names or 2,000-column DDL), while `Step()` runs under the lowered `SQLITE_LIMIT_LENGTH` in `checkExpressions`, `checkResults`, `checkWithoutFrom`, `checkUpsert`, `checkDefaults`, and `d.schema()`.
   - Handled `isTooBig` (code 18, `string or blob too big`) consistently across all five check functions so `randomblob(220416100)` (and exponential nested `hex(...)`) fails in SQLite before allocating, while lengths around the limit (`999`, `1000`, `1001`, `hex(randomblob(499))`, `hex(randomblob(500))`), below 1, and of wrong types are still compared byte-for-byte with SQLite.
   - Added seed `/internal/sql/stmt/testdata/fuzz/FuzzCheck/update-randomblob-huge` and `TestCheckMeaning_randomblobLimit` in `/internal/sql/stmt/stmt_test.go`.

4. **Commit `f6b6fe83` — First additional `FuzzCheck` finding (test oracle gap in `checkMisusedAggregate`):**
   - Running `FuzzCheck` for 10 minutes stopped at 64s (5,734,473 execs) on `"seleCt 0 from A where Count(*)=A And A=(seleCt*from A where A=0 And B=0)"` with `SQLite gives "row value misused", want "misuse of aggregate function <name>()" with one of map[Count:true]`.
   - Checked both `/internal/sqlite/c/sqlite3.c` (`resolveExprStep`) and `/internal/engine/operator.go` (`walkConditions`). `internal/engine` already matches SQLite here (it tracks `n.pending` and checks `in.width > 1` before returning `n.pending`); only the test oracle `checkMisusedAggregate` in `/internal/sql/stmt/stmt_test.go` broke early on any comparison containing an aggregate.
   - Updated `checkMisusedAggregate` to mirror SQLite's pending-error walk over `s.Where`, saved the seed as `/internal/sql/stmt/testdata/fuzz/FuzzCheck/misused-aggregate-row-value`, and added `TestCheckMeaning_misusedAggregate`.
   - Re-ran `go test -count=1 -run '^$' -fuzz '^FuzzCheck$' -fuzztime 10m ./internal/sql/stmt`: passed 10m 1s with 55,708,367 executions and 0 failures.

5. **Commit `39485ae1` — Code-review fixes:**
   - Dispatched two competing `lead` reviewers (`Model: "pro"`; `research` subagent type was unavailable in this harness) over `git diff main...HEAD`.
   - Addressed all five confirmed findings:
     - (Serious, Reviewer 1, verified against SQLite) Single-element constant `IN`/`NOT IN` with a function call (e.g. `count(*) in (hex('a'))`) is rewritten by SQLite to `= +e`, which stops on a pending error before visiting `hex('a')`. Added the `len(c.List) == 1 && !v.Expression.PerRow() && !v.Expression.HasAggregate() && pending` check in `checkMisusedAggregate` and pinned it with three tests.
     - (Serious, consensus) Removed the `64*1024` cap in `stepLimit(src)` (`max(stmttest.LengthLimit, 2*len(src))`) so literal `DEFAULT` values longer than 64 KiB still evaluate in `checkDefaults` without hitting `SQLITE_TOOBIG`, and added a 70,000-byte literal default test.
     - (Minor, consensus) Updated stale doc comment on `CreateIndex.SQL` in `/internal/sql/stmt/stmt.go`.
     - (Targeted `[constants]`, consensus) Inlined single-use `defaultLengthLimit` (`1_000_000_000`) inside `withLimit`.
     - (Targeted `[comments]`, Reviewer 1) Rewrote comments on `isSpace` and `checkMisusedAggregate` to describe SQLite's observable SQL/AST behavior without naming unexported C symbols.

### Why

All four bugs either caused production divergence from SQLite (`CREATE INDEX` ending in `/*;` and 1-byte-off `indexTooBig` on `/*x;` / `--;`) or stopped `FuzzCheck` from running continuously to hunt for real parser/recognizer bugs (`\v` in `Default.Span`, unbounded `randomblob` allocation in reference checks, and `checkMisusedAggregate` oracle mismatch).

### What worked

- Checking vendored `/internal/sqlite/c/sqlite3.c` directly made every SQLite quirk (`sqlite3CreateIndex` vs `sqlite3EndTable`, `sqlite3DbSpanDup` + `sqlite3CtypeMap`, `resolveExprStep` + `WRC_Prune`) immediately unambiguous.
- Setting `TMPDIR="${TMPDIR:-/tmp}/s4ql-cgo/sub"` allowed cgo's `#include "../c/sqlite3.h"` probe to work cleanly inside the macOS sandbox without bypassing it.
- Setting `SQLITE_LIMIT_LENGTH` only around `Step()` (after `PrepareFirst` and column-name inspection) prevented false `SQLITE_TOOBIG` failures on long unaliased expressions and wide DDL while keeping `randomblob` and nested `hex` completely bounded.
- Competing code review caught two real edge cases (`IN (hex('a'))` unary-plus rewrite and >64 KiB literal default cap) before handoff.

### What didn't work

- Running cgo tests with the default `TMPDIR` failed in the sandbox with:
  `internal/sqlite/clockvfs/clockvfs.go:18:10: fatal error: cannot open file '/var/folders/yz/4604vgr54fb4jnqf880y1jrr0000gp/T/../c/sqlite3.h': Operation not permitted`.
  Fixed by setting `TMPDIR="${TMPDIR:-/tmp}/s4ql-cgo/sub"`.
- Creating `~/scratch/s4ql/fuzz-fixes/tmp` failed in the sandbox with `mkdir: /Users/maragubot/scratch: Operation not permitted`.
- `rg` failed in the sandbox (`zsh:1: operation not permitted: rg`); used `git grep` instead.
- Initial `TestCheck` case `"create table t (k int primary key, v int default (\xef\xbb\xbf0\xef\xbb\xbf)) strict, without rowid"` failed with `unrecognized token: "0﻿"` because `0xef` is an `IdChar` immediately after `0`; changing it to `\xef\xbb\xbf0 \xef\xbb\xbf` made it valid SQLite and proved SQLite keeps both BOMs.
- Initial `TestCheckMeaning_misusedAggregate` case `lower(count(*) + 1)` was rejected by `stmt.Check` as `number as an argument`; changed to `randomblob(count(*) + 1)`.
- `make lint`'s final `lint-proto` step failed offline in the sandbox:
  `Get "https://proxy.golang.org/github.com/bufbuild/buf/cmd/buf/@v/v1.75.0.info": dial tcp: lookup proxy.golang.org: no such host`. All `golangci-lint` and `simlint` steps passed with 0 issues.
- The sandbox blocks loopback TCP connections (`dial tcp 127.0.0.1:...: connect: operation not permitted`), so tests that start `httptest.NewServer` or loopback TCP listeners could not pass inside this sandbox (`.`, `internal/store/s3store`, `internal/store/s3test`, `internal/chromium`, `internal/hostopen`, `internal/sqlite/browser`, `internal/sqlite/browser/update`, `internal/sqlite/internal/vendortool`, `internal/sqlite/update`, `internal/sqlite/crosscheck/drivercheck`). Every other package in `./...` and `internal/sqlite/crosscheck` passed in full (including `internal/core`, `internal/engine`, `internal/expr`, `internal/sql/...`, `internal/sqlite`).
- Invoking subagent type `research` failed with `subagent "research" not found or not allowed to be invoked`; used two `lead` subagents with `Model: "pro"` instead.

### What I learned

- In SQLite's tokenizer, `\v` (`0x0b`) cannot start a `Space` token (`ccIllegal`), but IS consumed inside an already-started `Space` token (`ctypeMap[0x0b] & 0x01 != 0`), and `sqlite3DbSpanDup` trims it. That explains why `default(0 \v)` is valid SQLite whose `dflt_value` is `"0"`, and why `\v` printed like a second space in the earlier fuzz log.
- `sqlite3CreateIndex` drops a trailing `;` byte unconditionally when `pName->z[n-1] == ';'`, even when no `;` token ended the statement, whereas `sqlite3EndTable` checks `pEnd2->z[0] != ';'` and does not.
- When testing `SELECT 0 FROM A WHERE count(*) IN (hex('a')) AND A = (SELECT * FROM A WHERE A = 0 AND B = 0)` during review, we noticed a pre-existing production difference in `/internal/engine/operator.go:1850-1863`: `walkConditions` does not model SQLite's single-element constant `IN` -> `= +e` rewrite during name resolution, so on a two-column table `a (a int primary key, b int) strict, without rowid`, `SELECT 0 FROM a WHERE count(*) IN (hex('a')) AND a = (SELECT * FROM a)` (and even without `count(*)`: `SELECT 0 FROM a WHERE nosuch IS NULL AND a IN (hex('a')) AND a = (SELECT * FROM a)`) gives `1/1: row value misused` in `internal/engine` where SQLite gives `1/1: misuse of aggregate function count()` (or `1/1: no such column: nosuch`). Left untouched in `/internal/engine` per brief and reported for follow-up.

### What was tricky

- Determining the exact root cause of finding 2 (`0  ` vs `0 \v`) required comparing `checkCreateTable`'s `is.Equal(t, expected, got)` argument order against the verbatim failure line in `/docs/diary/2026-12-16-count-star.md` and tracing `sqlite3DbSpanDup` and `token.Next`.
- Designing `trailingUnclosedComment` so it re-tokenizes the trailing comment instead of using `strings.HasSuffix(kept, "/*")` avoided falsely rejecting valid comments like `--/*;` and `/*/*;`.
- Avoiding `SQLITE_TOOBIG` on long unaliased column names and 2,000-column DDL while still bounding `randomblob` required applying `SetLengthLimit` strictly at `Step()` time and scaling `stepLimit(src)` as `max(stmttest.LengthLimit, 2*len(src))`.

### What warrants review

- `/internal/sql/stmt/recognize.go` (`createIndex` / `trailingUnclosedComment` and `isSpace`) and `/internal/sql/stmt/stmt.go` (`CreateIndex.SQL`).
- `/internal/sql/stmt/stmt_test.go` (`stepLimit`, `withLimit`, `tryValueAt`, `checkDefaults`, `checkUpsert`, `checkResults`, `checkWithoutFrom`, `checkExpressions`, and `checkMisusedAggregate`).
- Run the loopback-TCP packages outside the offline sandbox (`.`, `internal/store/s3store`, `internal/store/s3test`, `internal/hostopen`, `internal/sqlite/crosscheck/drivercheck`) and `make lint-proto` where network access is available.

### Future work

- **Pre-existing production difference in `/internal/engine/operator.go:1850-1863`:** `walkConditions` does not model SQLite's single-element constant `IN`/`NOT IN` unary-`+` rewrite when a pending error (`n.pending`, e.g. from `IS NULL` on a missing column or a misused aggregate) is active. Smallest reproductions on `CREATE TABLE a (a INT PRIMARY KEY, b INT) STRICT, WITHOUT ROWID`:
  - `SELECT 0 FROM a WHERE count(*) IN (hex('a')) AND a = (SELECT * FROM a)` — SQLite gives `1/1: misuse of aggregate function count()`; `internal/engine` gives `1/1: row value misused`.
  - `SELECT 0 FROM a WHERE nosuch IS NULL AND a IN (hex('a')) AND a = (SELECT * FROM a)` — SQLite gives `1/1: no such column: nosuch`; `internal/engine` gives `1/1: row value misused`.
- Notice `internal/sql/stmt/stmttest/stmttest.go:612` also has a copy of `isSpace` without `'\v'` (out of scope for this branch per brief, since `count-workload` edits `stmttest`).
- In `agy`, the `research` subagent referenced by fabrik's `code-review` skill is not registered; worth updating either the agent registry or `code-review/SKILL.md`.

## Step 2: Address review findings on PR #341 (`fuzz-fixes`)

**Author:** builder

### Prompt Context

**Verbatim prompt:**
> Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-fuzz-fixes-review/brief.md and carry it out.

Brief summary:
1. Redesign the lowered length limit in `/internal/sql/stmt/stmt_test.go` (Codex C1, C2, C3, and the second reviewer's finding) so values are compared wherever they were on `main` (except unreasonable memory), size errors are accepted only when both sides fail at the same row with equal preceding rows, and one input has a stated whole-result memory bound.
2. Update `checkMisusedAggregate` in `/internal/sql/stmt/stmt_test.go` (C4, C5, C6) to account for oversized `EXISTS` result lists, demand exact aggregate spelling wherever s4ql's rules fix it, and shorten its comment to SQL error precedence.
3. Fix the production difference in `walkConditions` (`/internal/engine/operator.go`) for single-element constant `IN`/`NOT IN` across `SELECT`, `UPDATE`, and `DELETE`, checking which elements SQLite counts as constant (parameters included), with tests against SQLite that fail before the fix.
4. Change the refusal `comment /*; at the end of CREATE INDEX` to report the start offset of that comment, and update both places in `/internal/sql/stmt/README.md`.
5. Add `'\v'` to `isSpace` in `/internal/sql/stmt/stmttest/stmttest.go` if the generator digests in `profile_internal_test.go` stay unchanged, touching nothing else in `stmttest`.

**Interpretation:** Verify every review finding against SQLite and the codebase, fix each confirmed issue in its own commit with TDD and fault-planting proofs for check fixes, self-review `git diff b03cbc29` with competing reviewers, run the full validation suite including a 10-minute `FuzzCheck`, and record what stays open in `docs/todo/`.

**Inferred intent:** Eliminate the test-oracle blind spots and false positives introduced in Step 1, bound per-input memory end-to-end across all reference checks, and close the production single-element constant `IN` error-precedence gap in `internal/engine`.

### What I did

1. **Commit `2d108a0f` — Vertical tab in `stmttest.isSpace`:**
   - Added `'\v'` and updated the doc comment on `isSpace` in `/internal/sql/stmt/stmttest/stmttest.go` (the only touch in `stmttest`). Verified `go test -count=1 ./internal/sql/stmt/stmttest/...` passed with all digests in `profile_internal_test.go` unchanged.

2. **Commit `485e3ec7` — Comment-start offset for `comment /*; at the end of CREATE INDEX`:**
   - Updated `trailingUnclosedComment` in `/internal/sql/stmt/recognize.go` to return `(int, bool)` with the start offset `last` of the `/*;` comment, and had `recognizer.createIndex` report `&NotSupportedError{What: "comment /*; at the end of CREATE INDEX", Offset: offset}`.
   - Updated both descriptions in `/internal/sql/stmt/README.md` to say the offset is the start of that comment, updated `/internal/sql/stmt/check_test.go` and `/internal/sql/stmt/split_test.go`, and updated `checkNotSupported` in `/internal/sql/stmt/check_test.go` to allow a `token.Comment` start offset specifically for `comment /*; at the end of CREATE INDEX`.

3. **Commit `95441aa9` — Single-element constant `IN`/`NOT IN` error precedence in `engine.build.walkConditions`:**
   - Verified in `/internal/sqlite/c/sqlite3.c` (`exprNodeIsConstant`, `exprNodeIsConstantFunction`, and parser case 223 `expr ::= expr in_op LP exprlist RP`) that SQLite rewrites `x IN (e)` / `x NOT IN (e)` to `x = +e` / `NOT (x = +e)` whenever `sqlite3ExprIsConstant(pParse, e)` holds: literals, parameters (`TK_VARIABLE` with `eCode == 1`), operators over constants, and scalar functions with `SQLITE_FUNC_CONSTANT` (`lower`, `hex`) or `SQLITE_FUNC_SLOCHNG` (`strftime`, defined via `PURE_DATE`) applied to constants. Columns, `excluded.c`, aggregates (`count`), and `VFUNCTION` (`randomblob`) are not constant.
   - Note on verification of the brief's second query: `select 0 from a where nosuch is null and a in (hex('a')) and a = (select * from a)` already matched SQLite before the fix because `walkConditions` returned `n.pending` at the start of `OpIn` (`/internal/engine/operator.go:1839`). The actual bug occurred whenever the pending error arose on the left side of `IN`/`NOT IN` (e.g., `count(*) in (hex('a'))` or `lower(nosuch) in (hex('a'))` followed by `a = (select * from a)` or `nosuch2 is null`).
   - Added 48 subtests against SQLite in `/internal/engine/in_test.go` covering `SELECT`, `UPDATE`, `DELETE`, and `INSERT ... ON CONFLICT DO UPDATE` with `IN`/`NOT IN`, parameters, `lower`, `hex`, `strftime`, `randomblob`, columns, aggregates, and multi-element lists; confirmed 28 constant single-element cases failed before the fix, then added the `len(c.List) == 1 && !arithmetic.Expression.PerRow() && !arithmetic.Expression.HasAggregate() && n.pending != nil` check in `/internal/engine/operator.go:1857` and confirmed all 48 passed.

4. **Commit `22e74d1b` — Tighten `checkMisusedAggregate` (C4, C5, C6):**
   - Extended `checkMisusedAggregate` in `/internal/sql/stmt/stmt_test.go` to check `resultCols(&q) > 2000` for every subquery of `*stmt.Select` before walking `WHERE`, and for `OpExists` in `UPDATE`/`DELETE` once reached with no earlier pending error (confirmed against SQLite and `selectExpander` that in `UPDATE`/`DELETE`, an earlier `count(*) is null` stops `selectExpander` before `too many columns in result set`).
   - Changed `pending` from `bool` to `string` (`e.Name.Value`), walked `SET` assignments before `WHERE` for `UPDATE` and `DO UPDATE`, and demanded the exact message `"misuse of aggregate function " + pending + "()"` for every non-aggregate statement (while keeping `aggNames` for aggregate `SELECT`s where SQLite's plan chooses among distinct spellings).
   - Shortened the comment to state SQL error precedence directly, and proved both C4 (failing before the fix on a 45-column x 45-star `EXISTS` query) and C5 (planting `pending == ""` in `ExprAggregate` and showing `count(*) = COUNT(*)` failed immediately).

5. **Commit `309b3bfa` — Result-memory budget and value-preserving step limits in `stmt_test` (C1, C2, C3, second reviewer):**
   - Replaced `stepLimit(src)` in `/internal/sql/stmt/stmt_test.go` with `resultBudget` (4 MiB per `db.run` call, returning `errBudgetExceeded` with all rows collected before the budget) and `exprStepLimit(random, cols, rows, ordered)`: `stmttest.LengthLimit` (1,000 bytes) only for expressions/statements calling `randomblob`, and otherwise up to 1 MiB per value, capped at `2 MiB / cols` per row and `8 MiB / rows` for `ORDER BY` sorters (floored at 1,000 bytes).
   - Fixed C1 in `checkResults` by ordering aliased result columns in `ref` by their 1-based ordinal in the expanded select list instead of repeating the expression and its parameters (removing now-unused `selectParameters`). Confirmed `SELECT hex(randomblob(300)) || hex(?) AS r FROM t ORDER BY r` failed before the fix and passed after.
   - Fixed C2 in `checkExpressions` (per-expression retry and whole-statement comparison) and `checkUpsert` so `isTooBig(err)` compares column names, all rows returned before the error, and the error itself.
   - Proved the non-`randomblob` value check (mutating `'a'` to `'b'` in `parenthesized` failed `hex^9('a')` by value), C2 (mutating `ExprMultiply` to `+` in `parenthesized` failed `UPDATE t1 SET x = randomblob(1 + 2 * 3 + v / 5000000000000000)` with `rows before size error differ` over 5 preceding rows), and C3 (added a direct `resultBudget` test over 100 rows x 1,000 `randomblob(1000)` columns plus wide `SELECT` cases).

6. **Commit `1fd58203` — Self-review fixes:**
   - Dispatched two competing `lead` reviewers (`Model: "pro"`) over `git diff b03cbc29`.
   - Fixed every confirmed finding:
     - (Consensus, serious) `checkWhere` -> `checkOrder` widened `Columns` to `*` and dropped `LIMIT` while asserting `is.NotError(t, err, sql)`, which falsely failed valid queries like `SELECT k FROM t WHERE a = '<600KB>' ORDER BY b` on `errBudgetExceeded`. Updated `checkOrder` to accept `errBudgetExceeded` while still checking ordering and prefix equality on rows within the budget, and added regression tests that failed before the fix.
     - (Consensus, minor) Fixed `checkChangeReturning` to update `returningReads` only when `err == nil`, matching `checkWhere`, `checkResults`, and `checkWithoutFrom`.
     - (Minor, Reviewer 1) Applied `resultBudget` to the remaining `db.run` reads in `checkChange` (`select *`) and `checkSubqueries` (subquery evaluation).
     - (Consensus, `[comments]`) Corrected and doclinked the memory-bounds comment in `/internal/sql/stmt/stmt_test.go`, and removed the stray `(C3)` review label from the test comment.

### Why

The Step 1 length limit fixed OOMs on `randomblob`, but over-lowered non-`randomblob` expressions (dropping value comparisons for `hex` nested 9+ deep), discarded preceding rows on `SQLITE_TOOBIG`, broke parameterized `ORDER BY` alias references, and left multi-column x multi-row Go allocations unbounded. Fixing these alongside `checkMisusedAggregate`, the `CREATE INDEX` refusal offset, `stmttest.isSpace`, and the `engine.build.walkConditions` production bug closes every review finding cleanly.

### What worked

- Checking `/internal/sqlite/c/sqlite3.c` directly pinned exact SQLite behavior for `sqlite3ExprIsConstant` (`PURE_DATE` for `strftime`, `VFUNCTION` for `randomblob`, `TK_VARIABLE` as constant) and for `selectExpander` aborting on an earlier `pParse->nErr` in `UPDATE`/`DELETE`.
- Using 1-based result-column ordinals in `checkResults` `ORDER BY` eliminated duplicated parameters and mismatched sorter record sizes in one stroke, while deleting 40 lines (`refArgs` + `selectParameters`).
- Competing code review caught a genuine false-failure bug in `checkWhere` -> `checkOrder` when widening `*` or dropping `LIMIT` crossed `resultBudget`.
- Full `go test -count=1 -timeout 30m ./internal/sql/... ./internal/engine/...` passed in 5m0s, and the 10-minute `FuzzCheck` run completed 42,283,339 executions (82 new interesting inputs, 0 failures, nothing skipped).

### What didn't work

- Moving `comment /*; at the end of CREATE INDEX` to the comment start initially failed `checkNotSupported` in `/internal/sql/stmt/check_test.go:188` (`"create index i on t (a) /*;": the offset 24 is neither the start nor the end of a token`) because `checkNotSupported` ignored `token.Comment` tokens. Resolved by explicitly allowing `token.Comment` start offsets for `comment /*; at the end of CREATE INDEX`.
- Initial `checkMisusedAggregate` check placed `OpExists` width checking ahead of `pending != ""`, which failed on `update t set ... where count(*) is null and exists (select *, ... from t)` (`SQLite gives "misuse of aggregate function count()", want "too many columns in result set"`). Checking `sqlite3SelectPrep` / `selectExpander` showed `selectExpander` aborts when `pParse->nErr != 0`; swapping the two checks fixed it.
- Initial `SELECT *, hex(randomblob(300)) || hex(?) AS r FROM t ORDER BY r` test case was refused by `stmt.Check` as `alias after * in ORDER BY`; changed to `SELECT hex(randomblob(300)) || hex(?) AS r, * FROM t ORDER BY r` and `SELECT a, hex(randomblob(300)) || hex(?) AS r FROM t ORDER BY r`.
- `golangci-lint` caught `ineffassign` on `want = nil` (replaced with a lexical block) and `staticcheck QF1001` on `!(errors.Is(...) && len(rows) > 0)` (rewritten with De Morgan's law).
- Offline sandbox restrictions remained the same as Step 1: `make lint-proto` failed fetching `github.com/bufbuild/buf/cmd/buf@v1.75.0` (`no such host`), and `internal/sqlite/crosscheck/drivercheck` timed out after 10m0s waiting in `core.(*DB).Wait` because loopback TCP to `httptest.Server` is blocked (all other packages in `internal/sqlite/crosscheck` — `crosscheck`, `mattnclock`, `mattnrandom` — passed in ~0.2s each).

### What I learned

- SQLite enforces `SQLITE_LIMIT_LENGTH` not only on individual string/blob values, but on every `OP_MakeRecord` record including `ORDER BY` sorter records — which is both why repeating an expression in `ORDER BY` caused C1 and why capping `SQLITE_LIMIT_LENGTH` at `8 MiB / rows` bounds the entire `ORDER BY` sorter to `<= 8 MiB`.
- In `UPDATE`/`DELETE`, `selectExpander` is deferred until `resolveExprStep` walks into a subquery, and aborts immediately if `pParse->nErr != 0`, unlike `SELECT` where `sqlite3SelectExpand` runs over all subqueries before name resolution.
- `stmttest.MissingColumn` (`/internal/sql/stmt/stmttest/rule.go:335-352`) also lacks the single-element constant `IN`/`NOT IN` pending-error stop; recorded as open in `/docs/todo/in-list.md` rather than editing `stmttest/rule.go` while `count-workload` is in flight.

### What was tricky

- Keeping `checkWhere` -> `checkOrder` sound under `resultBudget`: `src` can succeed within 4 MiB while `checkOrder`'s widened `SELECT *` or dropped `LIMIT` exceeds 4 MiB, so `checkOrder` must still check row ordering and prefix equality on the rows within the budget and skip only the total-count comparisons that require the full result.
- Ensuring plain literal `DEFAULT` values in `checkCreateTable`/`checkDefaults` never hit `SQLITE_TOOBIG` even in wide tables, while still bounding expression defaults (`randomblob` at 1,000 bytes, non-`randomblob` expressions at `min(1 MiB, 2 MiB / nDefaultExprs)`).

### What warrants review

- `/internal/sql/stmt/stmt_test.go` (`resultBudget`, `exprStepLimit`, `hasRandomblob`, `db.run`, `checkCreateTable`, `checkDefaults`, `checkUpsert`, `checkWhere`, `checkOrder`, `checkResults`, `checkMisusedAggregate`, `checkWithoutFrom`, `checkChange`, `checkChangeReturning`, `checkSubqueries`, `checkExpressions`).
- `/internal/engine/operator.go` (`walkConditions`, lines 1850-1865) and `/internal/engine/in_test.go`.
- `/internal/sql/stmt/recognize.go` (`createIndex`, `trailingUnclosedComment`) and `/internal/sql/stmt/README.md`.
- Run `internal/sqlite/crosscheck/drivercheck` and `make lint-proto` in CI / outside the offline sandbox.

### Future work

- Update `stmttest.MissingColumn` (`/internal/sql/stmt/stmttest/rule.go`) to stop a pending missing-column error on a single-element constant `IN`/`NOT IN` (recorded in `/docs/todo/in-list.md`; deferred to avoid conflicting with branch `count-workload`).
- Note that the 10-minute `FuzzCheck` run reached 42.3 million executions (vs 55.7 million in Step 1), primarily because non-`randomblob` expressions now run at up to 1 MiB and compare values rather than short-circuiting on `SQLITE_TOOBIG`, plus the extra row-prefix and exact-spelling checks.
