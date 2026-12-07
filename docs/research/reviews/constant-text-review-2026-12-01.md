# Review of PR #262 (`constant-text`), 2026-12-01

Reviewed at 38ffc976 (origin/constant-text). Read-only: nothing pushed, nothing commented. Every planted fault and throwaway test is gone and the worktree is clean.

## Must fix before the merge

**None in the production engine.** I found no case where the engine breaks the new rule, and no answer that differs from SQLite's without an error that the roadmap's rules do not explain.

**One fix in the pair, cheap enough to do before the merge: the third hole in the excuses.** File `internal/engine/expression_test.go`, `pair.textDifference`, the branch where SQLite fails and the engine does not (`laxerText`).

None of the laxer excuses checks that the statement has no text without a column, too long on its own, that the rule computes before any row. By the new rule every such statement must fail. So an engine that wrongly gives no row is excused whenever any other laxer cause is also present. Before this PR a too-long constant with a call was deferred, so the hole was smaller; the rule makes it a real gap, and the PR widened `excusedTextHoisted` and added `excusedTextPart`.

I reproduced it by calling `p.textDifference` with a wrong empty engine answer (`answer{}`) and SQLite's real `string or blob too big`. The setup was `TestPair_text`'s tables, a limit of 1,000, and arguments of 600 bytes. In every case below the real engine correctly gives `string or blob too big`, and in every case SQLite also fails:

| Statement (arguments) | The wrong empty answer is excused as |
|---|---|
| `select k from t where v = lower(? \|\| ?) and u = ?` (a, b, NULL) | `excusedTextNull` |
| `select k from t where v = ? \|\| ? and u = ?` (a, b, NULL) | `excusedTextNull` |
| `delete from t where v = lower(? \|\| ?) and u = ?` (a, b, NULL) | `excusedTextNull` |
| `select k from t where v = ? \|\| ? and u = (select u from t where u = ? \|\| ?) order by k limit 0` | `excusedTextHoisted` |
| same with `v = lower(? \|\| ?)` | `excusedTextHoisted` |
| `delete from t where k = 99 and ? \|\| ? \|\| s = 'x' and v = ? \|\| ?` | `excusedTextPart` |
| `update t set u = ? \|\| ? where k = 99 and ? \|\| ? \|\| s = 'x'` | `excusedTextPart` |
| `select k from e where u = 'q' and u \|\| ? = 'x' and v = lower(? \|\| ?)` (1,000 bytes, a, b) | `excusedTextPropagated` |

`excusedTextNull` is the worst: it returns before `noneUnlimited`, so it needs nothing more than a NULL comparison.

**Fix:** at the top of the laxer branch, return "" when some site of `stmttest.ArithmeticSites(s)` is a text without a column that is too long alone (`isTextExpression(site.Root) && !site.Root.HasColumn() && p.tooLongAlone(site.Root, args)`) and does not sit in a subquery that the rules of order skip (`p.uncomputed`). This is the same loop that already grants `excusedTextConstant`, so it can be one helper used by both branches. Pin it with these statements in the "should name no difference" subtest of `TestPair_text`.

## Acceptable for now

- **Uncomputed subqueries are found only by LIMIT 0.** `excusedTextConstant` and `excusedTextHoisted` find a subquery that the rules do not compute only by LIMIT 0, not beside a condition that is never true. The builder recorded this as open. Planted fault (d) showed the same blind spot for arithmetic: `TestDifferential` passed, and `TestConn_differential` failed only on a pinned count. It counted 139 against 138 for "evaluation error that SQLite's result of its operator justifies", so that excuse accepted the engine's division by zero from a subquery that should not have been computed. The hand tests caught it. This predates the PR for arithmetic; note it beside the open item.
- **Constants with a call in `excusedTextOrder` and `excusedTextAccess`.** `pair.textTooLongWithin` still treats a text without a column but with a call as computed on the rows of its guard. That makes `excusedTextOrder` laxer than the rule, as the builder recorded, and `excusedTextAccess` too. The fix above covers the `excusedTextAccess` side.
- **The update and DO UPDATE refuse SET's type in different orders.** See question 6. Recorded as open; it predates the PR for arithmetic.
- **The laxer cases where the tables differ** (DO UPDATE without a conflict). They follow from the stated rules; see question 5.

## Questions 1 and 2

The engine follows the rule in everything I tried. I ran these through the duo, under a limit of 1,000 with arguments of 600 bytes, on an empty table and on a table with one row:

- `select`, `update`, `delete`, and DO UPDATE, with SET, WHERE, and subqueries, `||`, `lower`, and `hex`, and with `returning`.
- The same statement three times with other arguments (too long, then short, then too long): the error does not stick, and the short run gives SQLite's rows.
- Read-only transaction: an upsert, an update with a subquery, and DO UPDATE give `attempt to write a readonly database`, as SQLite does. A `select` there still computes its constants and fails, as SQLite does.
- `ExecAll`: `update ... where k = 1; update t set u = ? || ? where k = 99; update t set u = 'r'`. The first statement stays, the second fails with `Changes 0, SetsChanges true`, and the third does not run.
- A transaction that goes on after a failed statement: the hand test covers it.

The only answers that differ from SQLite's without an error are the ones listed in question 5. Every other difference is the engine failing where SQLite gives an answer, which the spec allows.

Conditions without a column on both sides (`? || ? = 'x'`, `lower(?) = lower(?)`, `u is ? || ?`) are refused with "not supported", so they never reach the rule.

**Work done once.** `select k from t where u = lower(? || ?)` over 4,000 rows (571 match), 30 runs, three times:

| Engine | lower(? \|\| ?) per query | `u = 'x3'` per query |
|---|---|---|
| this branch | 2.38–2.40 ms | 2.35–2.41 ms |
| `origin/main`'s engine files | 2.38–2.41 ms | 2.36–2.40 ms |

Equal on both, so the constant is computed once per statement and not once per row. Each constant of a condition is computed only in `build.constants`, once for each run of `compute`, and a subquery's constants once in `build.value`. Nothing is computed twice except under the planted bug `ownChanges`.

**The access is unchanged.** The access subtest of `TestEngine_text` is the same on `origin/main` and passes against `origin/main`'s engine files. It covers `id = 'm_' || ?` reading by the key, `v = lower(?)` reading by the index, and `id = ? || ?` with NULL reading nothing. `mayServe` only ever decided the error path, so a constant that serves still serves.

## Question 5: where SQLite fails and s4ql does not

I confirmed all three, under a limit of 1,000:

- **A part without a column inside an expression with a column.** `update t set u = ? || ? || s` (also with `returning k`) on an empty table: s4ql changes nothing and gives no error, SQLite fails. `select k from t where k = 99 and ? || ? || u = 'x'`: s4ql gives no row, SQLite fails. This follows from the roadmap: "A part without a column inside it ... is computed with it on each row".
- **A subquery's constant where the subquery is not computed.** `select k from t where k is null and u = (select s from t where v = ? || ?)`: s4ql gives no row, SQLite fails. This follows from "the constants of a subquery are computed only when the subquery is", together with Slice 15's rule of when a subquery is computed.
- **DO UPDATE without a conflict.** `insert into t values (4, 'a', 'b', 'c', 1) on conflict (k) do update set u = ? || ? || excluded.u` with no row of key 4: s4ql inserts the row (changes 1) and SQLite fails (changes 0). **The tables differ afterwards.** This follows from the general rule for parts, plus the upsert rule, which computes only whole expressions without a column before the insert. Judged "as SQLite's for that order" (spec), it is allowed.

**Smallest change of rule that removes the case where the tables differ:**

- **Narrow:** "In DO UPDATE, every part without a column of SET and of WHERE is computed before the insert, in the order of the text, with its expressions without a column."
  - *Cost:* a walker that binds each largest subtree without a column of a SET or WHERE expression with a column, against `combinedTable`. That is about 25 lines. It runs in `build.doUpdate`, interleaved in text order with `update.evalConstants` and `build.constants`, plus hand tests and a line in the roadmap.
  - The part is then computed again on the row of the conflict. That is harmless, because the first run has already failed if it fails. Storing the value would avoid the second run but needs more plumbing.
  - Arithmetic parts follow too: `set n = (1 / ?) + t.n` with 0 would then fail without a conflict, where SQLite inserts. That is an error, so the spec allows it.
- **General:** "every part without a column, also inside a larger expression, is computed once before any row."
  - It removes the DO UPDATE case and the empty-table update and select cases. It does not remove the subquery case, which comes from the subquery rule.
  - *Cost:* it rewrites the roadmap's arithmetic sentence about `(2 / ?) / (k - i)` and the arithmetic hand tests. `stmttest.FirstFailure`/`WriteWalk` need a new step model for parts. It also needs the same walker in `build.arithmetic`/`update.bind`, with the parts' values ordered into the one sequence.
  - It makes s4ql stricter than SQLite for parts with a call (SQLite computes `lower(? || ?) || u` per row). That is allowed.
  - The narrow change is enough to keep the tables the same.

## Question 6: order of the type refusal

Confirmed:

| Statement | `update` | `do update` | SQLite |
|---|---|---|---|
| `set n = ? \|\| ?` (too long, into INT) | `string or blob too big` | `not supported` | fails |
| `set s = ? / ?` (zero, into TEXT) | evaluation error | `not supported` | 3 changes / 1 change |

`update` checks SET's types in `update.check` (`checkTypes`), when the sink runs: after `evalConstants`, after WHERE's constants and the access, and after NOT NULL, which reads a row. `doUpdate` calls `u.checkTypes()` at build time, before `evalConstants`.

The rest of the engine refuses before it computes anything:

- WHERE's types (`build.types`) come before the constants in both `select` and `update`: `update t set n = ? || ? where u = 1` gives "not supported", not too big.
- The refusal of a LIMIT without ORDER BY (`totalOrder`) comes before `compute`.
- DO UPDATE refuses SET's types first.

So the update's SET refusal is the odd one out, and moving it ahead of `evalConstants` matches the rest. The catch: `update.check` puts NOT NULL (once a row is found) before the type refusal, while DO UPDATE puts the type refusal before NOT NULL. That is a second split to settle in the same change.

## Question 7: documents

The roadmap's section states the rule with no exception left. "hoist", "exception", "mayServe", and "lazy" appear only in `docs/todo/text-functions.md`, in the map that records the code from before the step, and that map says the code is gone.

A reader can predict every hand case except one: the place of the SET type refusal. `update t set n = ? || ?` failing with too big before "not supported" is pinned in `TestEngine_text` but not stated in the roadmap. Add a clause or settle question 6 first.

`internal/engine/README.md` "When a text is too long" and "Where text differs from SQLite" match the code.

## Planted faults

Each fault was planted alone in the production code and taken out again. "Hand" means the `TestEngine_*`, `TestPair_*`, and `TestConn_*` tests apart from the long ones. "Generated" means `TestDifferential` and `TestConn_differential` at default size.

| Fault | Hand tests that failed | Generated |
|---|---|---|
| (a) WHERE constants before SET | TestEngine_text, TestEngine_arithmetic (order subtests), TestPair_arithmetic | TestDifferential (seed mismatch), TestConn_differential |
| (b) arithmetic before text, not one sequence | TestEngine_text (order), TestEngine_upsert (DO UPDATE order) | **missed** (passed) |
| (c) WHERE constant not computed with LIMIT 0 | TestEngine_text, TestEngine_arithmetic, TestPair_text (LIMIT 0), TestPair_arithmetic | TestDifferential (seeds), TestConn_differential |
| (d) subquery constants computed though no subquery is | TestEngine_text, TestEngine_arithmetic, TestPair_text (two excusedTextHoisted cases) | TestDifferential **missed**; TestConn_differential failed only on a pinned count (an excuse accepted the error) |
| (e) part inside an expression with a column computed once before any row | TestEngine_text (rule, read-only), TestEngine_upsert, TestPair_text (two excusedTextPart cases) | **missed** |
| (f) DO UPDATE SET constants only when a row has the key | TestEngine_upsert (two subtests), TestPair_upsert (two subtests) | **missed** (passed) |
| (g) write in a read-only transaction computes its constants | TestEngine_text, TestEngine_arithmetic (read-only), TestPair_arithmetic | TestConn_differential |
| (h) count of changes not 0 after a failed write | TestEngine_text (rule, transaction), TestEngine_upsert, TestPair_text | TestDifferential |
| (i) too-long WHERE constant gives no row instead of the error | TestEngine_text, TestPair_text (seven cases), TestPair_arithmetic | TestDifferential (many seeds) |

The hand tests caught every fault. The generated checks missed (b), (d), (e), and (f), as expected while the walk keeps constant texts loose (`writeOrderLongText`) and the generators write no DO UPDATE text. The missed (i)-like fault of the excuse hole above is shown directly, not by a plant.

## What I did not look at

- The changes to `stmttest/arithmetic.go` and the recount of `TestDifferential.tsv`, line by line.
- `conn_test.go`, beyond its diff stat.
- The driver check and the simulation.
- The diary, beyond its first step.
- Any run at the nightly's sizes, mutation testing, fuzzing, or `make test-asan`.
- The order of the DO UPDATE constants against the insert's record-length check.
- Tests through `database/sql`: the root package cannot lower the length limit, so a too-long text would need 1 GB. The cases ran through the engine's `Conn` (Exec, Query, ExecAll, Begin, BeginReadOnly) instead.
