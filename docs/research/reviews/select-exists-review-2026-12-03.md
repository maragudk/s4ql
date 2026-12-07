# Review of #305, step 3 of the select list (comparisons and EXISTS as values)

Branch `select-exists` at 995511a1, against `origin/main`. Every result below comes from a statement run against the oracle (SQLite 3.54.1 through the engine's `selectListTrio`) and both engines (by key and scan all). I used a scratch test that is now deleted. I changed nothing on the branch, and the tree is clean.

## Verdict

**Merge after named fixes.** I found no wrong row, value, type, name, or set of changed rows in any statement that both sides run. The comparison values agree with SQLite on every operator, for every pair of types that is not refused, with NULL on either side. That includes 9007199254740993 against 9007199254740992, -0.0 against 0.0, text with different case and trailing spaces, empty text and blobs, and blob prefixes. The rule for the order of subqueries is a different matter: it copies cases of SQLite's planner, the code does not match the roadmap, and in writes the rule gives no error where SQLite gives one (M1). Fix these before merging:

1. Replace the order rule with the simple rule of Part A, in the code (`build.compute`), in the roadmap, and in `docs/todo/select-list.md`. Rewrite the tests that pin the planner cases: `TestEngine_subquery`, subtest "should compute EXISTS once, before the first row, ...", lines 987-1041. This fixes M1 and M2.
2. Add a test that a refusal of a later result column comes before EXISTS is computed in a select without FROM (M3).

## Part A: the order of the subqueries

### 1. The rule as the code has it, and as the roadmap states it

The code (`build.compute`, `internal/engine/subquery.go:561`; `build.withoutTable`, `results.go`):

1. After every check, the expressions without a column of the WHERE are computed (`b.constants`), so their errors come first.
2. No subquery is computed, and all are NULL, in three cases: a select with LIMIT 0; the sink of a write in a read-only transaction; or another non-subquery condition is never true by `never`, meaning a comparison with a NULL value or IS NULL of a **primary-key** column, *and* the statement is a write or one of those conditions is an IS NULL on a primary-key column.
3. Otherwise **every** EXISTS of the WHERE is computed, in text order. The first error stops it. The loop does not stop at an EXISTS that gives 0.
4. If another condition is never true (only a select reaches this point, such as `k = null`), or any EXISTS of the WHERE is not 1, nothing else is computed.
5. Otherwise the scalar subqueries of the WHERE are computed in text order, then the EXISTS of the select list in text order. All of this happens before the first row, even where no row passes the WHERE.
6. A select without FROM computes the EXISTS of its list in text order, after all of its checks.

The roadmap ("Order of rows and expressions", line 59; and step 3, line 799) says: "the `exists` of its `where`, then the scalar subqueries of its `where`, then the `exists` of its select list, each kind in the order of the text. Where an `exists` of the `where` gives 0, no other subquery is computed". It also says: "With `limit 0`, or beside a test for `null` of a column that takes none, it computes no subquery".

**They disagree in three places:**

- **(a) EXISTS after an EXISTS of 0.** The code computes the remaining EXISTS of the WHERE after one gives 0, and the roadmap says no other is computed. With `u` holding a row of 600 bytes and the length limit at 1000, `select k from t where exists (select * from u where k > 9) and exists (select * from u where hex(x) = '')` fails in s4ql with `string or blob too big`. SQLite gives no row.
- **(b) Which test for NULL counts.** The roadmap says "a column that takes none", but `never` knows only the primary key. A NOT NULL column that is not in the key still makes the select compute its subqueries. SQLite folds such a test too.
- **(c) "SQLite's order" is not SQLite's order in writes.** See M1.

### 2. What was the rule before, and what is new

Before this pull request (`git show origin/main:docs/roadmap.md`, slice 15; `docs/todo/subquery-rows.md` line 40): subqueries were computed in the order of the text, once, before any row, after the constants. None were computed with LIMIT 0, for a write in a read-only transaction, or beside another condition that is never true by `never` (a comparison with NULL, or IS NULL of a key column). That last skip was already a guess at SQLite's planner ("as SQLite runs none").

New with EXISTS:
- (i) The order goes by kind (EXISTS of the WHERE, then scalar subqueries, then EXISTS of the list) instead of by the text.
- (ii) An EXISTS of 0 in the WHERE stops the rest.
- (iii) Selects and writes are split. In a select, a comparison with NULL no longer stops the EXISTS of the WHERE, but IS NULL on a key column still does. Writes keep the old skip.
- (iv) An EXISTS of the select list is computed before the first row, also when no row passes. This follows the old rule.

### 3. A rule of s4ql's own, or a copy of the planner?

(i) and (iii) copy SQLite's planner, and a reader cannot predict them from the text. Each case below was checked against the oracle:

| Shape | SQLite's planner | Statement | SQLite's outcome |
|---|---|---|---|
| Select | Hoists an EXISTS of the WHERE before its loop | `select k from t where k = 99 and exists (select * from u where hex(x) = '')` | fails |
| Delete | Computes the same EXISTS inside its loop | `delete from t where k = 99 and exists (select * from u where hex(x) = '')` | no error |
| Select | Folds `k is null` on a NOT NULL column while it resolves names | `select k from t where k is null and exists (... hex(x) = '')` | no error, also with the two conditions swapped |
| Select | Does not fold `k = null` | `select k from t where k = null and exists (...)` | fails |
| Write | Computes a scalar subquery that serves its access (a seek key) before the loop, so before the EXISTS | `delete from t where exists (select * from u where k > 9) and k = (select k from u where hex(x) = '')` | fails |
| Write | Same, through the index `ti` | `... and i = (select k ...)` | fails |
| Write | Evaluates a scalar subquery that is not a key per row, in the order of the text | `delete from t where s = (select x from u where hex(x) = '') and exists (select * from u where k > 9)` | fails |
| Write | Same, other way round | `delete from t where exists (...) and s = (...)` | no error |

These depend on the kind of statement, on the indexes, and on which condition SQLite's planner takes for its access. None of that is in s4ql's rules, and any of it can change with SQLite's version or the shape of a statement. The rule as built matches SQLite only for selects, and even there only for the shapes the tests try.

### 4. The simplest rule, and what it costs

**S1:** "A statement computes each of its subqueries, scalar and of EXISTS, once, in the order of the text, after every check and before its first row. It computes none with LIMIT 0, and a write in a read-only transaction computes none."

S1 computes everything that SQLite might compute, so s4ql can no longer give rows or changes where SQLite fails in a subquery.

It costs this:
- More errors where SQLite gives rows. Examples: an EXISTS of 0 next to a failing scalar subquery in a select; `k = null` or `k is null` next to a failing subquery; a write that finds no row. "SQLite's answer or an error" allows all of these.
- Sometimes a different error. Where one subquery fails with an evaluation error of s4ql's own and SQLite's order reaches another that fails with `string or blob too big` (SQLite's only error at run time here), s4ql gives its own error. The roadmap already accepts this ("the first error ends it", result columns in the order of the text). It is judged as SQLite's for s4ql's order, in which SQLite would have taken the overflow or the division and gone on.
- S1 drops the `never` skip of slice 15, so the models of the generated checks change (`pair.computesNone` in the engine's pair, in drivercheck, and in the simulation). That skip is wrong today in a shape that has nothing to do with EXISTS (M4), which S1 fixes.

**S2:** the rule of slice 15 as it stands, with EXISTS counted as one more subquery: text order, the `never` skip kept, no stop at an EXISTS of 0, no split between selects and writes. It adds no rule. What it leaves: `select k from t where k = null and exists (... too long ...)` gives no row where SQLite fails, plus M4. The order clause of the spec allows both once the rule is written down.

**Did the self-review fix a real difference in an answer?**

- **Rows, values, changes:** no. Wherever both sides succeed, the first version gave the same rows, values, and changes.
- **One class of answer against SQLite's error:** it fixed `select ... where k = null and exists (... too long ...)`. Before, s4ql gave no rows where SQLite gave `string or blob too big`. The order clause of the spec allowed this under the first version's written rule.
- **Which error comes:** it changed this in the other cases, for example the overflow of a scalar subquery against the `string or blob too big` of an EXISTS.
- **The reverse class in writes:** it introduced it, through the stop at an EXISTS of 0 (M1).

**Recommendation:** simplify before merging. S1 is preferred. S2 is fine if the lead does not want to touch the models of slice 15 in this pull request. In both, record the rule in the roadmap in s4ql's own words, without "SQLite's order". Do it before merging, because this pull request writes the rule into the roadmap and pins its planner cases in tests (`subquery_test.go` lines 987-1041), and those tests would have to be rewritten anyway.

## Findings

### High

None. I found no wrong rows, values, types, names, or changed rows where both sides run, and no reachable panic.

### Medium

- **M1. A write whose EXISTS of the WHERE gives 0 changes nothing where SQLite fails** (`build.compute`, `subquery.go:624-628`).
  - The statements: `delete from t where exists (select * from u where k > 9) and k = (select k from u where hex(x) = '')`. Also the same with `i = (...)` (through the index `ti`), with the conditions the other way round, `delete from t where s = (select x from u where hex(x) = '') and exists (select * from u where k > 9)`, and the same as `update`.
  - SQLite gives `18/18: string or blob too big`, and s4ql changes nothing without an error.
  - The written rule ("an EXISTS of 0 stops the others") makes this "SQLite's for that order" in the letter of the spec. But the roadmap calls that order SQLite's, and for writes it is not.
  - The first version, which computed everything in the order of the text, gave SQLite's error here. Fixed by Part A.
- **M2. Code and roadmap disagree** (Part A 1a and 1b): the remaining EXISTS of the WHERE are computed after an EXISTS of 0, and only IS NULL of a key column stops the subqueries.
- **M3. Test gap: a value computed before a refusal in a select without FROM.**
  - I planted a fault in `build.withoutTable` (`results.go`) that computes the EXISTS of the list before the lengths and types of the list. No test failed.
  - With it, `select exists (select * from u where 10 / (k - 1) > 0), 1 = 1.0` gives an evaluation error in place of the refusal "an integer compared with a real".
  - The code as built is right.
- **M4 (from before this pull request, slice 15; it bears on Part A).** `select k from t where s = null and i = (select k from u where hex(x) = '')`, and the same `delete`: s4ql gives no row, while SQLite fails with `string or blob too big`.
  - SQLite computes the subquery as the seek key of the index `ti` despite `s = null`, so the skip by `never` ("as SQLite runs none", `docs/todo/subquery-rows.md:40`) is not SQLite's behaviour there.
  - S1 removes it.

### Low

- **L1. Untested: an EXISTS of 0 reads by no access.** Planting `never` to ignore `OpExists` (`access.go:272`) failed no test. Its effect is real but shows only in two places:
  - an evaluation error of a condition before the EXISTS in the text: `select k from t where 10 / (k - 1) > 0 and exists (select * from u where k > 9)` then fails on the engine by key, where it gives no row now and SQLite gives no row;
  - the telemetry, which `TestEngine_report` checks with no case of EXISTS.
- **L2. Two EXISTS of a select list with FROM are caught only by the driver test.** Giving the second EXISTS the first one's value failed only `TestSelectList` in `conn_test.go`. The engine's tests have two EXISTS with different values only without FROM, a path of its own.
- **L3. Comment lines longer than the file's width:** `access.go` (comment of `never`), `expression.go` (comment of `resolver`), `telemetry.go` (`attrRowsRead`), and `drivercheck_test.go:2571`.
- **L4. An error matched by its message.** `build.withoutTable` recognises `too many columns in result set` by its message, through the package constant `tooMany`, which works but is fragile. A sentinel, or a check in `inner.find`, would be sturdier.
- **L5. Two small readability points:**
  - The comment of `resultList.orderKeys` does not say that an alias of EXISTS orders nothing (the `default: continue` path), as an alias of a literal does.
  - `subqueries.existsAt` sets `in.exists = true` as a side effect of a getter, and `subqueries.names` depends on it having been called first.
- **L6.** The new type `sort` in `internal/expr` shadows the name of the standard library's package `sort`.
- **L7.** The comment check and the constant check of the code-review skill found nothing else: no comment that looks outward and no constant used in one place. `tooMany` is used in two functions.

### Checked and found right

- **Comparison values.** Every comparison value agrees with SQLite: every operator on INT, INTEGER, REAL, TEXT, and BLOB columns, on literals, arguments (also NULL), and expressions; `is null` and `is not null` of expressions; the same comparison as a value and as a condition; ORDER BY a comparison's alias.
- **EXISTS against SQLite.** EXISTS agrees with SQLite:
  - over an empty table, and with a WHERE that passes no row or compares with NULL;
  - over a table changed earlier in the transaction (the builder's tests);
  - in an update or a delete of the table it reads (computed once, before any change; SQLite also computes it before the first change);
  - with arguments before, inside, and after it, two EXISTS in one statement, and an EXISTS beside a scalar subquery;
  - with LIMIT and ORDER BY inside, also `order by k desc limit 1`. SQLite drops that ORDER BY too, so s4ql's forward read reaches the same rows.
- **Refusals before SQLite's errors.** SQLite's name errors against s4ql's refusals are in SQLite's order, or the refusal comes first where the statement pass refuses (allowed by the spec since bf4063f3).
- **Refused forms.** `collate`, `like`, `between`, `in (...)`, `is 'a'`, `isnull`, `not null`, `+10`, `(10)`, `exists ... = 1`, an alias in the WHERE, `u.k` inside EXISTS, and `main.u` are all refused, never answered differently.

### The two changed entries of `internal/sql/mutation/equivalent.txt`

Both are still equivalent mutants:

- **`build.ordered condition: f != nil => true #3`.** This is `f != nil || b.list.existsItems() != nil` (operator.go:1367). With `f` nil and no EXISTS in the list, the statement has no subqueries, because a scalar subquery stands only in the WHERE. So `b.subs` is nil, and `compute` runs `b.constants(nil)`, which does nothing, and then returns.
- **`inner.lengths condition: err != nil => true #3`.** This is the third `err != nil` of `inner.lengths`, the one of `checkLength`, which is its last statement before `return nil`.

## Planted faults

Each was planted alone and taken out with `git checkout`. They were run against `TestEngine_selectList` and `TestEngine_subquery`, the seeds of `FuzzSQL`, `TestBound_Eval_comparison` and `TestCheck_comparison`, `TestSelectList` (root), and `TestSequences/...comparisons_and_EXISTS` plus the seeds of `FuzzSequence` (drivercheck).

| # | Fault | Caught by |
|---|---|---|
| P1 | `>=` as `>` for reals only (`expr.compare`) | `TestEngine_selectList` (values), `TestBound_Eval_comparison` |
| P2 | `is not null` gives `is null` as a value | engine values, 4 cases of expr, `TestSelectList`, drivercheck sequence and `FuzzSequence` seed |
| P3 | EXISTS passes a row whose WHERE gives NULL | `TestEngine_subquery` (1 and 0) |
| P4 | `=` on reals gives the real 1.0 or 0.0 | engine values, expr (`0.0` and `-0.0`) |
| P5 | The second EXISTS of a select list with FROM takes the first one's value | only `TestSelectList` (driver); **not by the engine's tests** (L2) |
| P6 | EXISTS in an update or a delete ignored when joined by `and` | `TestEngine_subquery` (update and delete) |
| P7 | EXISTS with `limit 0` gives 1 | `TestEngine_subquery` (1 and 0) |
| P8 | Integers compared as float64 | only `TestBound_Eval_comparison` |
| P9 | Text compared without its case | engine values, expr (2 cases) |
| P10 | EXISTS looks only at the first row of its access | three subtests of `TestEngine_subquery`, drivercheck |
| P11 | EXISTS in a write's WHERE computed again after each change | `TestEngine_subquery` (update and delete); the `FuzzSQL` seeds then ran without end |
| P12 | A select without FROM computes EXISTS before the lengths and types of its list | **not caught** (M3) |
| P13 | A select with FROM computes an EXISTS of its list during the type check, before later refusals and LIMIT 0 | `TestEngine_subquery` (compute once), by its LIMIT 0 case rather than by a refusal |
| P14 | `never` ignores an EXISTS of 0 (the access is not `none`) | **not caught** (L1) |

12 of 14 were caught, and two were not: P12 and P14.

## Point 3: the excuses of the fuzzed pairs

- **`excusedExists`.** It is in `subquery_test.go:1197` (engine) and in `drivercheck_test.go:2577` and `2639`. It applies only where SQLite succeeds, so it never hides a wrong value, wrong rows, a wrong count of changes, or an error that differs from one SQLite gives. Two sides were checked:
  - A write that s4ql performs is compared as usual.
  - A write that is excused is rolled back in SQLite, or probed without its changes.

  What it lets through is any refusal, evaluation error, or `string or blob too big` from s4ql where SQLite gives rows. So a wrong engine passes the fuzzed pairs in each of these ways:
  - it refuses every EXISTS;
  - it computes the select list of EXISTS whenever that fails;
  - it reads past the first passing row into a row that fails;
  - it runs an EXISTS of the list once per row;
  - it computes the subqueries in a wrong order;
  - it gives errors in M1's or M2's direction.

  Only the hand-written tests guard these.
- **`excusedExistsRefusal`.** It is in `subquery_test.go:1196` and `drivercheck_test.go:2601`. It needs s4ql to refuse, with "not supported", so it cannot hide a write that s4ql performs wrongly. It can hide a refusal that a regression adds to a write that SQLite fails on a row it writes (UNIQUE, NOT NULL, `string or blob too big`, `cannot store`). The spec allows such a refusal, but the pairs would not notice the loss of support.

  In the engine's pair, "too long" counts as a row failure even where SQLite's error comes from computing a subquery, not from writing a row. That is harmless, since a refusal that comes first is allowed.
