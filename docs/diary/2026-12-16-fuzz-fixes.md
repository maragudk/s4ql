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
