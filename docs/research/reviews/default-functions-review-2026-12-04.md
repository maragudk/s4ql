# Review of pull request #326: `strftime` and `randomblob` in a default

Reviewed: `git diff a5d4ca38..origin/default-functions` (branch `default-functions`, stacked on #323), on 2026-12-04. Nothing was changed on the branch; every planted fault and scratch test was taken out again (`git status` clean, `git diff origin/default-functions` empty).

**Verdict: merge as it is.** No wrong answer, no broken rule, no hole in the format. Three gaps in the tests (two of them cheap to close on the branch, with the test in the appendix), and six minor points.

## The format's two new values and the NULL rule

`FUNCTION_STRFTIME = 3` and `FUNCTION_RANDOMBLOB = 4` define their meanings by reference to SQLite 3.54.1 and list each place where s4ql deviates: the range error of the instant (and where it stands: after the format, before the specifiers), a length below 1, and SQLite's `string or blob too big` with the exact rule of the buffer. Every sentence I checked is true of `internal/expr/expr.go`, `internal/expr/strftime.go`, `internal/format/check.go`, and `internal/engine/default.go`. The NULL rule is true of the code. NULL comes only from `strftime`, since the reader refuses a NULL literal in a tree. It reaches only `||`, `lower`, `hex`, and `strftime`, because arithmetic and `randomblob` take no text. On every such path s4ql gives SQLite's value. Two points for later implementers:

- **Not written in the comment: NULL wins over a text that is too long.** A format whose text grows past the limit and then meets an unknown specifier or a trailing `%` gives NULL, as SQLite's `sqlite3_str_reset` in `strftimeFunc` does. The comment's reference to SQLite covers this. Spelling it out would cost one sentence, and the vectors do not pin it (G2).
- **Unreachable in a stored tree: `strftime` of a NULL format at an instant outside the range.** The code gives NULL. A tree cannot reach this, because the innermost `strftime` has a non-NULL format and fails first. The vectors file says so.

The reader takes `randomblob` of a literal 0 or -1, which means `ErrRandomLength` (documented). It refuses everything else I tried; see "Checked and sound".

## Findings

### Wrong answer, broken rule, or hole in the format

None found.

### Gaps in the tests

**G1. Two of the rule's "draws nothing" cases for upserts are not pinned.** The roadmap ("Order of rows and expressions") says that an insert "that is refused ... or that runs in a read-only transaction draws nothing". The engine handles both: `build.doUpdate` in `internal/engine/upsert.go` returns for `readOnly` before `row()`, and refuses the types of `set` before `row()`. The subtest of draws covers neither case for an upsert with DO UPDATE. Two planted faults pass every test of the engine (`-run 'default|Default|strftime|Strftime|randomblob|Randomblob|Pair'`) and of the driver check (`TestPair|TestSequences`):

- P19: `_ = row()` before the `readOnly` return. `insert into r (k, m) values (1, 'x') on conflict (k) do update set w = 2` in a read-only transaction draws twice.
- P20: `row()` before the refusal of the type of `set`. `... on conflict (k) do update set w = 'text'` draws twice before `not supported`.

A caller sees bytes drawn from the host's source. In the simulation, every later draw of the seed moves. The scratch test in the appendix, `TestReview_draws`, fails for both faults and passes on the branch. It also pins the draws of an insert that fails at NOT NULL, both from a default NULL and from a given NULL. The builder's tests counted those only for UNIQUE and for a range error. It also pins that a ticking clock gives two defaults of a row and the DO UPDATE one instant.

**G2. The vectors do not pin "NULL wins over a text that is too long".** Planted P17 changes the `default:` branch of `strftime` in `internal/expr/strftime.go` to `return "", long, long`: a format that is too long and then meets an unknown specifier gives `string or blob too big` in place of NULL. It passes `TestDefault_vectors`, `TestDefault_vectorsOfSQLite`, `TestDefault_meanings`, `TestDifferential_defaults`, and `TestEngine_defaultExpressions`. The same holds for a trailing `%` (P13). Only `TestBound_Eval_strftime` and `TestDifferential` of `internal/expr` catch the faults. Those tests follow what statements compute and may change with them, so they do not guard a stored meaning. The vectors are the guard, and they have no line of this edge. Their lines at the limits 32 and 100 never combine an overlong text with `%Q` or a trailing `%`. Suggested lines: at limit 32, `strftime('A' x 40 || '%Q')`, `strftime('%Y' x 20 || '%')`, and `strftime('%J%J%Q')`. Each is NULL in SQLite and in s4ql. Under the file's rule they go at the end of the second section, and the section has not been pushed to `main` yet.

**G3. Nothing bounds a vector line or the file.** The diary's step 7 records a 380 MB line that GitHub refused. The generator now draws small lengths. Neither `TestDefault_vectorsOfSQLite` nor `TestDefault_vectors` checks the length of a line or the size of the file. The longest line today is 2,071 bytes and the file is 1,023,620 bytes. One assertion would catch a repeat before it reaches git, for example each line at most 64 KiB and the file at most 4 MiB.

### Minor

- **m1.** `docs/roadmap.md` line 822, the status of "Default expressions" (#323), still says "the generated checks are not done". `TestDifferential_defaults` has existed since the review round of #323. This is the stale line the builder noted.
- **m2.** `internal/format/README.md`, under "A type is that of the values other than NULL": NULL comes "for a format with a specifier that SQLite 3.54.1 does not have". The README omits "or with a `%` at its end", which the proto comment has.
- **m3.** In `stmttest.JustifyDefault`, the early `return "", nil` for a text or blob default with `randomblob`, an overflow, and SQLite's `string or blob too big` comes before the check that SQLite reads the text as the pass does (`case "0"`). A misreading of such a default by the pass would not show there. The same happens with lengths below 1: the fixed stream is a function of the length, and SQLite turns every length below 1 into one byte, so two misread lengths below 1 compare equal. This is true on paper. The pass's reading is pinned by `TestCheck` against SQLite, so I would leave it and perhaps add a line to the comment. Otherwise the loose acceptance is sound. The walk, from SQLite's own results, still fixes the kind, the operator, and the column of the error, and `pair.checkDefault` compares them exactly. The quirk of the length becomes a valid blob in SQLite, so the whole value cannot be judged.
- **m4.** For `strftime` at an instant after 9999 on a NOT NULL column (`not null default (strftime('%Q'))`), and on a key that exists, SQLite gives `NOT NULL constraint failed` or `UNIQUE constraint failed`, and s4ql gives its range error. This follows the agreed rule ("s4ql gives the error for both forms", date-functions.md) and the order of an insert. It is the same kind of pre-emption that the docs record for an overflow ("cannot store REAL value"). "Where SQLite differs" in `docs/todo/default-expressions.md` records only the `0000` value case, and could add this one in one line.
- **m5.** "function that a DEFAULT does not take" (`recognize.go:1781`) is unreachable from SQL today. `TestRecognize_defaultFunctions` pins it by taking `hex` out of the list. It is two lines and a seam for the next function. Keep it.
- **m6.** P05 (the NULL guard in `insert.compute` accepting NULL from any tree) is caught by no test. It is equivalent: no tree that the reader accepts gives NULL without `strftime`, so the guard is only defensive. No action.

## Planted faults

Each fault was planted alone and taken out again. The suites run were the packages' own tests, not the long runs: `internal/expr`, `internal/format`, `internal/sql/stmt/...`, engine `-run 'default|Default|strftime|Strftime|randomblob|Randomblob|Pair'`, core `-run 'default|Default'`, root `-run 'default|Default|Strftime|Randomblob'`, and drivercheck `-run 'TestPair|TestSequences'`.

| # | Fault | Caught by |
| --- | --- | --- |
| P01 | `\|\|` with NULL gives the other operand | expr (5 tests), engine: `TestDefault_meanings`, `TestDefault_vectors`, `TestDefault_vectorsOfSQLite`, `TestDifferential_defaults`, `TestEngine_defaultExpressions`, `TestEngine_strftime`, `TestPair_upsert`; driver `TestPair` |
| P02 | `lower(NULL)` gives `''` | expr, engine (vectors, meanings, defaults, differential), driver |
| P03 | `hex(NULL)` of a computed operand gives NULL | expr, engine (vectors, meanings, `TestDifferential_defaults`, `TestEngine_defaultExpressions`) |
| P04 | NULL guard sees `strftime` only at the root (NULL under `lower`/`\|\|`/`hex` is an internal error) | `TestEngine_defaultExpressions`, `TestDifferential_defaults` |
| P05 | NULL guard accepts NULL from any tree | **none** (equivalent; see m6) |
| P06 | a default is also computed, and draws, for a column that the insert gives | `TestEngine_defaultExpressions` (draws subtest) |
| P07 | the defaults are computed before the refusal of a type | `TestEngine_defaultExpressions`, `TestPair_defaults`, driver `TestPair`, `TestSequences` |
| P08 | the proposed row of a DO UPDATE upsert gets its defaults after the parts of DO UPDATE | `TestEngine_defaultExpressions`, `TestPair_defaults`, `TestDifferential_defaults`, driver |
| P09 | `stmt.TypeOf` swaps the types of the two functions | stmt (`TestCheck`, `TestTypeOf`, …), engine `TestDefault_typings`, `TestStoredDefault`, …, root, driver |
| P10 | the format's signatures of `STRFTIME` and `RANDOMBLOB` swapped | format, engine `TestDefault_typings`, `TestDefault_vectors`, core, root |
| P11 | the length of `randomblob` computed once at `create table` and stored as a literal (`randomblob(8 * 2)` becomes `randomblob(16)`) | only `TestDifferential_defaults` (the tree in the state) |
| P12 | the vectors' `now=` field ignored | `TestDefault_vectors` |
| P13 | `strftime`: too long wins over NULL at a trailing `%` | only `internal/expr` (`TestBound_Eval_strftime`, `TestDifferential`); no test of defaults (G2) |
| P14 | `randomblob`: a length equal to the limit is too long | expr, engine (vectors, meanings, …) |
| P15 | a default's `randomblob` value kept from an earlier statement | `TestEngine_defaultExpressions`, root `TestStrftime` |
| P16 | `hex(strftime('%Q'))` in a default gives NULL (engine side) | `TestEngine_defaultExpressions`, `TestDifferential_defaults` |
| P17 | `strftime`: too long wins over NULL at an unknown specifier | **none** of the engine's tests (vectors, meanings, differential); see G2 |
| P18 | `strftime` of a NULL format at an instant out of range gives the range error | expr only; equivalent for a stored tree (unreachable) |
| P19 | an upsert with DO UPDATE in a read-only transaction draws its proposed row's defaults | **none** (G1); caught by the appendix's `TestReview_draws` |
| P20 | the proposed row draws before the refusal of a type of DO UPDATE's `set` | **none** (G1); caught by `TestReview_draws` |

Of the 20, 15 are caught by tests of defaults. P05 and P18 are equivalent for stored trees. P17, P19, and P20 are real gaps, and P13 is caught only outside the tests of defaults.

## Checked and found sound

- **The format as a format.** On a scratch test of `format.UnmarshalDefault`, the reader refuses `strftime` and `randomblob` on columns of another type: INT, INTEGER, and BLOB with `strftime`; REAL and TEXT with `randomblob`; BLOB with `hex(randomblob(4))`. It refuses a NULL literal as either argument, `randomblob(strftime(...))`, `strftime` of 3 arguments, and a format with NUL. It takes `strftime(strftime('%Q'))`, `hex(strftime('%Q'))`, `randomblob(0)`, and `randomblob(-1)`, as documented. `TestCommitReader` has the remaining cases: 0 or 2 arguments, a blob or an integer format, text, a real, or a blob as the length, `randomblob` as its own length, `strftime` in a sum, and `lower(randomblob)`. The statement pass refuses each corresponding SQL with the named message: `blob as the length of randomblob`, `NULL as an argument`, `number as an argument`, `text in arithmetic`, `DEFAULT of another type than its column`, `time value other than 'now'` for `' now'`, and so on. SQLite takes each of these declarations and converts or refuses the value per row. s4ql's refusal at `create table` follows "What is not supported is rejected".
- **My own differential.** I ran a scratch duo test in `internal/engine` with the test clock and `fixedrandom` on both sides, over 70 default expressions × {text, blob, int} × {nullable, NOT NULL} × {plain column, primary key} (172 accepted tables). Each accepted table got 5 clocks: the standing instant, 1970, the last millisecond of 9999, 10000-01-01 (out of range), and year 1. At each clock it ran inserts that leave the column out, give it, or give NULL; upserts with DO NOTHING and with DO UPDATE reading `excluded.c`, also in a WHERE; `returning *`; and an insert inside a transaction. It then compared the state, restarted on an empty cache and on the same cache at another clock, compared again, and inserted at a further instant. Values, types, error codes, and messages matched SQLite exactly everywhere except where s4ql's recorded rules give its own error: `ErrTimeRange` (302 calls, and 184 where SQLite gave NOT NULL or UNIQUE, m4), `ErrRandomLength` (420), and `integer overflow in +` where SQLite gives `string or blob too big` (170, recorded). The NULL cases all match SQLite. NULL is stored in a nullable column and gives `NOT NULL constraint failed` on a NOT NULL column and on the key, with or without `not null`, also for an upsert. `'a' || strftime('%Q')` and `lower(strftime('%Q'))` give NULL, `hex(strftime('%Q'))` gives `''`, and `excluded.c is null` holds.
- **The instant and the draws** (scratch `TestReview_draws`, on both the core and the memory instance). A ticking clock gives two defaults of a row, a `||` of two `strftime` calls, and the DO UPDATE's `strftime` one instant. The draw counts are exact: an insert that fails at NOT NULL draws 2, as does one that fails at UNIQUE; given values, also NULL, draw nothing; DO NOTHING on a conflict draws; a failing part of DO UPDATE fails after the draws; a refused DO UPDATE type draws 0; a read-only upsert draws 0. The builder's subtests cover the per-column, per-statement, transaction, upsert, and refused-statement draws, the one read of the clock per statement, the instant of the insert and not of `create table`, and a restart's own clock and stream.
- **Replay.** The builder's goqite subtest restarts on an empty cache and on the same cache at another clock and keeps the state exactly; so did my differential for every accepted table. The commit object holds only rows, so nothing in it depends on the reader's clock.
- **The vectors' rule.** `git diff a5d4ca38..HEAD -- internal/engine/testdata/default-vectors.txt | grep -c '^-[^-]'` is 0. Lines of the first section keep 4 fields. `TestDefault_vectors` requires the reads field exactly where the tree calls `strftime` or `randomblob`. `TestDefault_vectorsOfSQLite` still refuses, under `-vectors`, a vector line that moves, and without it requires the file to be exactly what the sections draw.
- **`IsDefaultMessage` and `ExpressionFailure`.** `IsDefaultMessage` adds `ErrTimeRange` to the kinds it recognises. In the driver check it only decides whether a message is shaped like a default's error. The kind and operator are judged by `pair.checkDefault` against the walk, so a wrong error does not pass through it (P07, P08 are caught there).
- `make check-browser` passes. `golangci-lint run` on `internal/engine`, `internal/expr`, `internal/format`, and `internal/sql/stmt` reports 0 issues. Baseline test runs of the touched packages pass.

## Not checked

- The long runs (`TestDifferential` at 400 sequences, `TestSimulation`, `TestDifferential_defaults` at 4,000 seeds, the fuzz targets), by the brief.
- `FuzzSQL`'s new seeds and the driver check's `FuzzSequence` seed, beyond their runs as seeds inside `go test`.
- The rebuilt history of the branch (diary step 7). I reviewed the final tree only.
- `internal/core` beyond its tests of defaults.

## Appendix: `TestReview_draws`

Worth keeping in `internal/engine/defaults_test.go`, as a subtest of `TestEngine_defaultExpressions`. It catches P19 and P20 and passes on the branch.

```go
func TestReview_draws(t *testing.T) {
	for _, i := range []*instance{newInstance(t, engine.Options{}), newMemoryInstance(t)} {
		is.Equal(t, "", i.exec("create table r (k int primary key, a blob default (randomblob(4)), m text not null default (strftime('%Q')), "+
			"w int, b text default (hex(randomblob(2)) || strftime('%s'))) strict, without rowid").err)
		is.Equal(t, "", i.exec("create table s (k int primary key, a blob default (randomblob(4)), m text not null, w int) strict, without rowid").err)
		i.random.count()
		drawn := func() int {
			n, _ := i.random.drawn()
			return n
		}
		type step struct {
			src   string
			err   string
			draws int
		}
		for _, c := range []step{
			// NOT NULL of a default that strftime makes NULL comes after both draws of the row.
			{"insert into r (k) values (1)", "19/1299: NOT NULL constraint failed: r.m", 2},
			// NOT NULL of a value that the statement gives NULL comes after the draws too.
			{"insert into s (k, m) values (1, null)", "19/1299: NOT NULL constraint failed: s.m", 1},
			{"insert into r (k, m) values (1, null)", "19/1299: NOT NULL constraint failed: r.m", 2},
			{"insert into r (k, m) values (1, 'x')", "", 2},
			// UNIQUE comes after the draws.
			{"insert into r (k, m) values (1, 'y')", "19/1555: UNIQUE constraint failed: r.k", 2},
			// Given values, also NULL, draw nothing for their columns.
			{"insert into r (k, m, a, b) values (2, 'x', null, null)", "", 0},
			{"insert into r (k, m, a, b) values (3, 'x', x'00', 'b')", "", 0},
			// A refusal of the type of a value of DO UPDATE comes before the defaults of the proposed row.
			{"insert into r (k, m) values (1, 'x') on conflict (k) do update set w = 'text'", "not supported", 0},
			{"insert into r (k, m) values (1, 'x') on conflict (k) do update set w = 1", "", 2},
			// A part of DO UPDATE that fails comes after the draws.
			{"insert into r (k, m) values (1, 'x') on conflict (k) do update set w = 1 / (3 - 3)", "evaluation error", 2},
			// DO NOTHING on a conflict draws.
			{"insert into r (k, m) values (1, 'x') on conflict (k) do nothing", "", 2},
		} {
			before := drawn()
			a := i.exec(c.src)
			is.Equal(t, c.err, a.err, c.src+" "+a.message)
			is.Equal(t, c.draws, drawn()-before, "draws of "+c.src)
		}
		// In a read-only transaction an upsert draws nothing.
		is.NotError(t, i.c.BeginReadOnly(t.Context()))
		before := drawn()
		a := i.exec("insert into r (k, m) values (1, 'x') on conflict (k) do update set w = 2")
		is.Equal(t, "8/8: attempt to write a readonly database", a.err)
		a = i.exec("insert into r (k, m) values (9, 'x') on conflict (k) do nothing")
		is.Equal(t, "8/8: attempt to write a readonly database", a.err)
		is.NotError(t, i.c.Commit(t.Context()))
		is.Equal(t, 0, drawn()-before, "read-only upserts draw")

		// A clock that moves at every read: two defaults of one row and the DO UPDATE see one instant.
		i.clock.set(time.Date(2026, 1, 2, 3, 4, 5, 6_000_000, time.UTC))
		i.clock.tick(time.Millisecond)
		is.Equal(t, "", i.exec("create table c (k int primary key, f text default (strftime('%f')), g text default (strftime('%f') || '|' || strftime('%f')), n text) strict, without rowid").err)
		a = i.query("insert into c (k) values (1) returning f, g")
		is.Equal(t, `["\"05.006\",\"05.006|05.006\""]`, fmt.Sprintf("%q", a.rows))
		a = i.query("insert into c (k) values (1) on conflict (k) do update set n = excluded.f || '|' || excluded.g || '|' || strftime('%f') returning n")
		is.Equal(t, `["\"05.007|05.007|05.007|05.007\""]`, fmt.Sprintf("%q", a.rows))
	}
}
```

(As run, the last two checks logged the rows `["05.006","05.006|05.006"]` and `["05.007|05.007|05.007|05.007"]`. They are written above as assertions of those values.)
