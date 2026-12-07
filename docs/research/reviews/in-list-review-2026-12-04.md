# Review of PR #327, IN of a list (branch `in-list`), 2026-12-04

Reviewed `git diff origin/main...origin/in-list` (32 files). One sub-reviewer (Claude on Opus) took the judges in `internal/sql/stmt/stmttest` and the engine's test helpers. I checked its findings against the code myself, by running or by reading as marked. Nothing on the branch was changed or pushed.

**Verdict: merge after fixes, all of them in the tests.** I found no wrong answer and no broken rule in the engine, the evaluator, the statement pass, or the driver. Five planted faults that break the roadmap's rules for IN pass every test of the packages, and several judges in `stmttest` and the engine's tests still ignore `Condition.List`. One of those judges panics on an update with IN, which is the kind of panic that the PR set out to remove.

## Findings: wrong answer or broken rule

None found. Details of what I checked are below.

## Findings: gaps in the tests

### G1. The order of two elements that fail on a row is not tested (planted fault F9, not caught)

Planted: `condition.in` in `internal/engine/operator.go` walks `slices.Backward(c.list)`. The `-short` tests of the engine all pass. The fault is visible:

```sql
select k from t where a in (c + 9223372036854775800, a / (k - 1)) and k = 1
```

Correct: `integer overflow in + (at offset 28)`, the first element. With the fault: `division by zero in / (at offset 53)`. The rule ("compute ... every element, in the order of the text") is broken, and nothing notices. `TestEngine_in` tests one failing element with a column at a time. `TestBound_Eval_in` covers the order in the evaluator only, which serves the select list. Fix: add a pair of statements with two failing elements with a column, in both orders, to `TestEngine_in`.

### G2. A refusal after an IN with a failing constant element is not tested (planted fault F11, not caught)

Planted: `build.types` computes `b.constants(c.list)` right after it binds the elements of an IN, before the later conditions are checked. No test catches it. The fault is visible:

```sql
select k from t where a in (? + 9223372036854775807) and s in (1)   -- arg 1
delete from t where a in (? + 9223372036854775807) and b in ('x')   -- arg 1
select k from t where a in (? + 9223372036854775807) and s = 1      -- arg 1
```

Correct: `not supported: an integer literal compared with the column t.s of type TEXT` (and so on). With the fault: `integer overflow in +`. That breaks "A refusal comes first". `TestReviewRefusalFirst` in the appendix has 14 such statements, with a count of draws. All pass on the branch.

### G3. DO UPDATE: the constant part of an element with a column is not tested (planted fault F15, not caught)

Planted: `build.parts` in `upsert.go` goes back to `[]Expr{c.Value}`, so it leaves out `c.List`. No test catches it. The fault is visible:

```sql
insert into t values (8, 7, 1.0, 'p', x'04', 1, 1, 'q') on conflict (k)
  do update set a = 1 where a in (excluded.a + (? + 9223372036854775807))   -- arg 1, no row has k = 8
```

Correct by the roadmap's rule of an upsert: `integer overflow in +` before the insert, whether or not a row has the key. With the fault, the insert succeeds. A whole constant element, as in `a in (1, ? + 9223372036854775807)`, still fails in both, because it is a condition constant.

### G4. `draws` with `randomblob` in an IN list is not tested (planted fault F14, not caught)

Planted: `|| slices.ContainsFunc(c.List, random)` is removed from `draws` in `operator.go`. No test catches it. The fault is visible in the count of draws:

```sql
update t set n = null where b in (randomblob(1), x'01')   -- n is NOT NULL, 7 rows
```

Correct: the update evaluates the `where` on every row that it reads before it changes the first, so it draws 7 times and then gives `NOT NULL constraint failed: t.n`. With the fault, the early NOT NULL check finds a row after one draw (1 draw), and the update may be replayed in another order. This breaks the roadmap's rule for an update that calls `randomblob`. Fix: a test of the count of draws for an update with `randomblob` in an IN, as `TestEngine_in` already has for a select.

### G5. `excluded.c` as an element of IN in DO UPDATE is not tested (planted fault F7, not caught)

Planted: `combinedConditions` leaves the elements of `c.List` as they are (`list[i] = e`). No test catches it. With the fault, `... do update set a = 99 where a in (excluded.a, 7)` gives `internal error: an expression of kind 11`. On the branch it gives SQLite's answer, and I checked that the tables are the same. `TestEngine_in` has `excluded.a` only as the tested side, and `excluded.a + ...` nowhere in a list.

### G6. Judges that ignore `Condition.List` (from the sub-reviewer; checked as marked)

No generated statement has IN, so these are reached only when fuzzing mutates a seed that has IN. Then they give false alarms or panics, and in one case they could pass a fault.

- **`renumbered`** (`internal/sql/stmt/stmttest/rule.go:1022`) does not renumber the elements of `c.List`. **Verified by running:** `SelectOf` and then `SelectText` of `update t set a = ? where k in (?, ?)` panic with `index out of range [2] with length 2`. The same happens for `in (?, ?, ?)` and for two `?` in `set`. With other layouts of parameters, it binds the wrong argument. It is reached from `differential_test.go` (the check of the order around line 2225, and `WhereCases`/`KeyAccess` around line 3235), `expression_test.go:408`, and drivercheck. Fix: renumber `Parameter` and `Expression` of each element.
- **`walk.leaves`** (`stmttest/arithmetic.go` around line 1410) adds `c.Expression` and `c.Value` but not `c.List`. **Verified by reading:** the loop at lines 1410 to 1417. The sub-reviewer ran it: `FirstFailure` of `delete from v where s in (?) and i = 9223372036854775807 + 1`, with an argument above the limit, gives "integer overflow", where the rule, and the engine, give `string or blob too big`. I confirmed that the engine gives `18/18: string or blob too big` there, like SQLite. So the judge would flag a correct engine, and would pass one that skips the length check of an element.
- **`MissingColumn`**, through `inComparisons`, reports the wrong missing name. **Verified by running:** for `a in (lower(nosuch1), lower(nosuch2))`, `lower(nosuch0) in (lower(nosuch1), lower(nosuch2))`, and `a in (lower(nosuch1), nosuch2)`, the model gives `nosuch1`. SQLite 3.54.1 and the engine both give `nosuch2`. Only the name is wrong, not whether a name is missing, so drivercheck's checks of the name would raise false alarms. Fix: walk the side and then every element as one walk.
- **Engine test helpers that were not touched,** and that also skip `c.List`. **Verified by reading:** `conditionTerms` (`expression_test.go:65`), `parametersIn`/`conditionColumns` (`subquery_test.go` around lines 1352 to 1361), and `stmttest.hasText` (`text.go:28`; the sub-reviewer also names `textIn` at `expression_test.go:2822`). Effects: the subquery call's `flatten` binds the wrong arguments when IN has parameters, `correlatedRule` misses a column of an element, and the rules of text, such as the `tooBig` excuse, do not apply to text in an element.

## Findings: minor

- **`docs/todo/in-list.md`, lines 37 and 71,** describe `randomblob(2000000000)` as an element as "the one exception" and as "another answer than SQLite's error". The lead settled that s4ql's empty result is SQLite's answer for s4ql's order (SQLite also gives no row when it scans), under the spec's entry on the plan. The two lines should say so, not that s4ql breaches the rule.
- **Messages of refusal that disagree with each other and with the todo.** `where k in (1) is null` gives `not supported: IN`, but `select k in (1) is null from t` and `where a = (k in (1))` give `IN as an operand`. `update t set a = (k in (1))` gives `IN as an operand`, while the todo says "IN in `set` ...: "IN"" (that holds without the parentheses). All are refusals before any value is computed, so only the wording is affected.
- **`internal/engine/README.md`** has the bullet "Every element is computed for each row, in `condition.in`". An element without a column is computed once, before the access, as the bullet above it and the roadmap say. Suggested wording: "every element is compared for each row".
- **`ArithmeticSites`** now gives the two sides of a `ValueFirst` condition whose two sides are both expressions in the order of the text: before the change it gave `k+1` before `2*3` for `2*3 < k+1`. The sub-reviewer found 747 of 438,571 statements without IN whose sites come in this new order, with the same set of sites and the same guards. Every caller asks only whether some site matches, so no verdict changes. The new order is arguably the right one.

## Planted faults

Each was planted alone and run with the `-short` tests of the package or packages named. "Caught by" is the first test that failed under `-failfast`.

| # | Fault | Where | Caught | By |
|---|---|---|---|---|
| F1 | NOT IN with a NULL element and no match gives true | engine `condition.in` | yes | `TestEngine_in` |
| F2 | NOT IN on a NULL x gives true (no NULL elements) | engine `condition.in` | yes | `TestEngine_in` |
| F3 | NOT IN with a NULL element in the select list gives 1 | expr `Bound.in` | yes | `TestBound_Eval_in`, `TestEngine_in` |
| F4 | only the last element's type is checked (select list) | expr `typeOf` | yes | `TestCheck_in` (engine passes) |
| F5 | a later element that differs undoes an earlier match | expr `Bound.in` | yes | `TestBound_Eval_in`, `TestEngine_in` |
| F6 | the static type of IN is never NULL | expr `typeOf` | yes | `TestCheck_in` (engine passes) |
| F7 | DO UPDATE elements not combined (`excluded.c` element) | engine `combinedConditions` | **no** | (G5) |
| F8 | an element that is a column reads the tested column | engine `condition.element` | yes | `TestEngine_in` |
| F9 | elements with a column computed in reverse order | engine `condition.in` | **no** | (G1) |
| F10 | IN computed for rows that an earlier condition dropped | engine `filter.holds` | yes | `FuzzSQL` seed 507 (not `TestEngine_in`) |
| F11 | IN's constant elements computed before later refusals | engine `build.types` | **no** | (G2) |
| F12 | `not in` parsed as `in` | stmt `inList` | yes | `TestCheck_corpus` |
| F13 | the parameters of the elements not counted | stmt `conditionParameters` | yes | `TestCheck` |
| F14 | `draws` ignores `randomblob` in a list | engine `draws` | **no** | (G4) |
| F15 | DO UPDATE parts of elements not computed before the insert | engine `build.parts` | **no** | (G3) |

10 of 15 were caught. The builder's own list was not repeated.

## What I checked and found sound

- **My own differential check** (`TestReviewIn`, in the appendix), on a table with a column of every type and with NULLs, the key, an index on `a`, an index on `s`, a composite index `(n, a)` whose second column is `a`, and a column `c` without an index. Its rows hold 9007199254740993, 9223372036854775807, -0.0 and 0.0, 'Y' and 'y', and x''. It generates IN and NOT IN of 1 to 4 elements, with duplicates, NULL, arguments of every kind and nil (now and then of the wrong type), columns, arithmetic, `lower`, `||`, `hex`, `strftime('%Y','now')`, overflowing constants, and per-row overflow. Each IN stands alone or with `and` on either side and with conditions that choose the access. The statements: selects with `order by k` or `desc`, `limit 0`, 1, and 2; `order by` other columns; result columns, also with `order by` an alias; selects without `from`; updates of `a`, of `k`, of `s`, with a failing `set`, and of `r`; deletes; `exists` and scalar subqueries; and `do update ... where` with `excluded`. Seeds 0 to 599, 25 statements each: **9,151 statements compared** for exact rows in order, column names and declared types, error codes and messages, tables after each write, and the count of changes, with **no difference**. 593 gave s4ql's evaluation error where SQLite gave an answer (overflow, division by zero), which the rules allow; 18 gave it where SQLite also failed. The rest were refused by type, in each case with the message of the comparison `x = element`.
- **NULL in every position,** with targeted probes: `null in (1)`, `1 in (null)`, `1 in (1, null)` gives 1, `1 not in (1, null)` gives 0, `1 in (2, null)` and `1 not in (2, null)` give NULL, `null not in (null, 1)`, nil arguments in both places, and NULL columns as the side and as an element. All the same as SQLite.
- **Integer and real:** `1 in (1.0)`, `9007199254740993 in (9007199254740992.0)`, an INT column against a real argument, and a REAL column against an integer argument are all refused, as `=` refuses them. `r in (0.0)` and `r in (-0.0)` match both zeros, as in SQLite. Text compares case-sensitively. Blob against text and text against blob are refused. `x'78' in (x'78', null)` gives 1. A side whose type depends on an argument (`k * ? in (?, 3.0)`, `s || ? in (?, 'yy')`) matches SQLite, or is refused where the argument makes a real against an integer.
- **Parameters:** `?1`, `?2`, and `:x` are refused as numbered or named parameters, as everywhere else. Too few arguments, or too many, give s4ql's "wrong number of arguments". In the driver a nil `[]byte` is refused (`argument 1 of type []byte, which is nil`), and an empty `[]byte` and nil work.
- **Syntax errors** (`x in`, `x in (`, `x in (1,)`, `x in (,1)`, `x not in`, `x in 1`, `x in (1) (2)`, `not in (1)`, `x in (1 2)`, `x not not in (1)`, `x in (select)`, `select a in`, `select 1 in (1,)`) all give SQLite's exact code and message.
- **Refusals,** each with s4ql's own error: `((1))` (parentheses), `x in (1) in (2)`, `in ()`, `nosuch in ()`, `in (select ...)`, `in u`, `in json_each(...)`, a subquery as an element (also after a sign, and in parentheses), row values, a value before IN in a `where`, IN as an operand, in `set`, `values`, `order by`, and `returning`, COLLATE, and correlated subqueries with IN. A missing column gives the same name as SQLite in every order I tried, also with `lower(...)` elements.
- **A refusal comes before any value** (14 statements, `TestReviewRefusalFirst`): a failing constant element, `randomblob` elements, an `exists` with a failing constant, set constants, DO UPDATE, and a bad `limit` argument. Every one was refused, with 0 draws.
- **The rules of order** (probes): a constant element fails before any row, also on an empty table, with `k > 100`, and with `order by k limit 0`. Its error comes before that of a per-row condition before it, as `=` behaves. `set` constants come before `where` constants. An element with a column is computed only for rows that reach IN (`k > 100 and a in (1, c + big)` gives no error), and after a failing condition before it, the error of that condition comes. The side comes before the elements, and the elements before a later condition and before a result column. A select-list IN is computed with its row (no rows gives no error). In every case the error is one that SQLite gives, or s4ql's own evaluation error, which the rules allow.
- **The judges on statements without IN** (sub-reviewer, by running old against new over the statements of `NewSequence(0..3999)`, 438,571 of them): `WhereRule`, `whereRefusals`, `MissingColumn`, `conditionNames`, `ChosenAccess`, `KeyAccess`, `WhereCases`, `whereText`, `ExpressionText`, `SelectListRefusals`, `UpsertClause`, and `UpsertSites` are unchanged. `ArithmeticSites` changes order only (see minor). `quirkCode`, `leafTooLong`, `reducedSelectOf`, and the guard of `quirkRows` are unchanged (read). For statements with IN, IN is never a bound or a key in `ChosenAccess`, `KeyAccess`, `reducedSelectOf`, or `quirkRows`, and the guard of an element's site is the conditions before IN.
- **Test runs:** `go test -short` of `./internal/engine/`, `./internal/expr/`, and `./internal/sql/...` pass. So do the root package's `TestIn` and `TestSelectList` (`-short`), `drivercheck` (`-short`, in its own module), and `make check-browser`.

## What I did not check

- The long runs (`TestDifferential` at 400 sequences, `TestSimulation`, the fuzz runs of 90 seconds), as the brief said.
- The depth limits beyond what `TestCheck` pins. I relied on the builder's edge tests.
- The longest list (32,766 parameters), beyond the builder's test.
- Telemetry (`rows_read`, access) beyond the builder's test.
- G6's `textIn` and the effects of `conditionTerms` and `parametersIn` were read, not run.

## Appendix: the differential scratch test

This is `internal/engine/zz_review_in_test.go` (package `engine_test`). It uses the engine's test helpers `newDuo`, `values`, `oracleArgs`, and `evaluationError`. Run it with `REVIEW_SEEDS=600 go test -run '^TestReviewIn$' ./internal/engine/`. It found nothing, but it may be worth keeping as a seedable check until IN enters the generated statements. The probes that show G1 to G5 are given inline above. Each one would make a test case for `TestEngine_in`.

```go
package engine_test

import (
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"testing"
)

var reviewSetUp = []string{
	"create table t (k int primary key, a int, r real, s text, b blob, n int not null, c int, d text) strict, without rowid",
	"create index t_a on t (a)",
	"create index t_s on t (s)",
	"create index t_na on t (n, a)",
	"insert into t values (1, 10, 1.5, 'x', x'01', 1, 9007199254740993, '2020-01-02')",
	"insert into t values (2, 20, -0.0, 'y', x'02', 1, null, null)",
	"insert into t values (3, 30, null, 'Y', x'', 2, 0, '2021-05-06')",
	"insert into t values (4, null, 4.5, null, null, 2, -3, 'x')",
	"insert into t values (5, 10, 5.5, 'z', x'05', 3, 10, '')",
	"insert into t values (6, 9223372036854775807, 0.0, '', x'00', 3, 2, 'Y')",
	"insert into t values (7, -3, 1.5, 'X', x'01', 1, 30, 'y')",
	"create table u (k int primary key, a int, s text) strict, without rowid",
	"insert into u values (1, 10, 'x')",
	"insert into u values (2, null, null)",
	"insert into u values (3, 30, 'Y')",
}

type rgen struct {
	r    *rand.Rand
	args []any
}

func (g *rgen) pick(xs ...string) string { return xs[g.r.IntN(len(xs))] }

// arg of the class cl, or now and then nil or another class.
func (g *rgen) arg(cl string) string {
	switch g.r.IntN(12) {
	case 0:
		g.args = append(g.args, nil)
		return "?"
	case 1:
		cl = g.pick("int", "real", "text", "blob")
	}
	switch cl {
	case "int":
		g.args = append(g.args, []int64{1, 2, 10, 20, 30, -3, 0, 9007199254740993, 9223372036854775807}[g.r.IntN(9)])
	case "real":
		g.args = append(g.args, []float64{1.5, -0.0, 0.0, 4.5, 5.5, 9007199254740992.0}[g.r.IntN(6)])
	case "text":
		g.args = append(g.args, []string{"x", "y", "Y", "", "z", "X"}[g.r.IntN(6)])
	case "blob":
		g.args = append(g.args, [][]byte{{1}, {}, {2}, {0}}[g.r.IntN(4)])
	}
	return "?"
}

func (g *rgen) side(cl string, column bool) string {
	switch cl {
	case "int":
		if column {
			return g.pick("k", "a", "n", "c", "a + 1", "k * 2", "-k", "n - 1", "a / 2", "c + 9223372036854775800")
		}
		return g.pick("1", "10", "null", "1 + 1", "-3")
	case "real":
		if column {
			return g.pick("r", "r * 2", "-r", "r + 0.5")
		}
		return g.pick("1.5", "-0.0", "null")
	case "text":
		if column {
			return g.pick("s", "d", "lower(s)", "s || 'x'", "hex(b)", "strftime('%Y', 'now') || s")
		}
		return g.pick("'x'", "'Y'", "null", "lower('Y')")
	}
	if column {
		return "b"
	}
	return g.pick("x'01'", "null")
}

func (g *rgen) element(cl string) string {
	switch g.r.IntN(10) {
	case 0:
		return "null"
	case 1, 2:
		return g.arg(cl)
	case 3:
		return g.side(cl, true)
	}
	switch cl {
	case "int":
		return g.pick("1", "2", "10", "20", "30", "-3", "0", "9007199254740993", "9223372036854775807", "k + 1", "n * 10", "? + 1", "1 / 0", "9223372036854775807 + 1", "a * 2", "2 - 1", "1.0", "'10'")
	case "real":
		return g.pick("1.5", "-0.0", "0.0", "4.5", "5.5", "r * 2", "1.5 + 1.0", "1")
	case "text":
		return g.pick("'x'", "'y'", "'Y'", "''", "'z'", "lower('X')", "lower(s)", "'2020'", "strftime('%Y', 'now')", "s || ''", "x'01'")
	}
	return g.pick("x'01'", "x''", "x'02'", "x'00'", "'x'")
}

func (g *rgen) in(column bool) string {
	cl := g.pick("int", "int", "real", "text", "text", "blob")
	x := g.side(cl, column)
	n := 1 + g.r.IntN(4)
	var es []string
	for range n {
		es = append(es, g.element(cl))
	}
	if g.r.IntN(5) == 0 {
		es = append(es, es[0])
	}
	return fmt.Sprintf("%s %sin (%s)", x, g.pick("", "not "), strings.Join(es, ", "))
}

func (g *rgen) other() string {
	return g.pick("k > 2", "k = 3", "n = 1", "a = 10", "s = 'x'", "s > 'a'", "k >= 1", "n = 2 and a > 5", "a > 15", "k < ?", "k = 9")
}

func (g *rgen) where() string {
	w := g.in(true)
	switch g.r.IntN(4) {
	case 0:
		w = g.other() + " and " + w
	case 1:
		w = w + " and " + g.other()
	case 2:
		w = g.other() + " and " + w + " and " + g.in(true)
	}
	if strings.Contains(w, "k < ?") {
		// append the argument in order: rebuild args is hard, so replace by a literal
		w = strings.ReplaceAll(w, "k < ?", "k < 6")
	}
	return w
}

func (g *rgen) statement() (string, bool) {
	switch g.r.IntN(12) {
	case 0, 1, 2:
		lim := g.pick("", "", " limit 2", " limit 0", " limit 1")
		return "select k from t where " + g.where() + " order by k" + g.pick("", " desc") + lim, true
	case 3:
		return "select k, " + g.in(g.r.IntN(3) > 0) + " as v from t order by v, k", true
	case 4:
		return "select k, " + g.in(g.r.IntN(3) > 0) + ", " + g.in(true) + " from t order by k", true
	case 5:
		return "select " + g.in(false), true
	case 6:
		return "update t set " + g.pick("a = a + 1", "k = k + 100", "s = s || 'q'", "c = 1 / (k - 3)", "r = r * 2") + " where " + g.where(), false
	case 7:
		return "delete from t where " + g.where(), false
	case 8:
		return "select k from t where exists (select * from u where " + g.pick("a", "k", "s", "a + 1") + " " + g.pick("", "not ") + "in (" + g.pick("10, ?", "1, 3", "null, 30", "'x', 'Y'", "a, 1") + ")) order by k", true
	case 9:
		return "select k from t where a = (select a from u where k " + g.pick("", "not ") + "in (" + g.pick("1, 3", "1", "2, 1", "3, null") + ") order by k limit 1) order by k", true
	case 10:
		return "insert into t values (" + g.pick("3", "5", "8") + ", 7, 1.0, 'p', x'04', 1, 1, 'q') on conflict (k) do update set a = " + g.pick("99", "excluded.a", "a + 1") + " where " + g.pick("excluded.a", "a", "excluded.n", "a + excluded.a") + " " + g.pick("", "not ") + "in (" + g.pick("a, 7", "1, 2", "7", "null, 7", "excluded.a, 30", "10, 1 / 0", "?, 1") + ")" + g.pick("", " and s not in ('p')", " and a > 0"), false
	case 11:
		return "select k from t where " + g.where() + " order by " + g.pick("a, k", "s, k", "n, a, k", "a desc, k") + g.pick("", " limit 3"), true
	}
	panic("no")
}

func TestReviewIn(t *testing.T) {
	seeds := 300
	if s := os.Getenv("REVIEW_SEEDS"); s != "" {
		fmt.Sscan(s, &seeds)
	}
	var stats = map[string]int{}
	var diffs []string
	for seed := range seeds {
		d := newDuo(t, 0, reviewSetUp...)
		g := &rgen{r: rand.New(rand.NewPCG(uint64(seed), 7))}
		for range 25 {
			g.args = nil
			src, query := g.statement()
			// The exists/scalar/upsert forms may use ? in fixed text: fill args.
			for strings.Count(src, "?") > len(g.args) {
				g.args = append(g.args, int64(10))
			}
			var got answer
			if query {
				got = d.i.queryValues(src, values(g.args))
			} else {
				got = d.i.execValues(src, values(g.args))
			}
			switch got.err {
			case "not supported":
				stats["not supported: "+notSupportedWhat(got.message)]++
				continue
			}
			want := d.o.run(t, src, oracleArgs(g.args)...)
			if !query {
				want.columns, want.rows = "", nil
			}
			if got.err == evaluationError {
				stats["eval error; sqlite "+fmt.Sprint(want.err != "")]++
				if !query {
					if want.err == "" {
						break
					}
					if d.o.state(t) != d.i.state() {
						diffs = append(diffs, fmt.Sprintf("seed %d: %s %v: eval error %q, states differ after", seed, src, g.args, got.message))
						break
					}
				}
				continue
			}
			stats["compared"]++
			gs, ws := got.String(), want.String()
			if query && got.err == "" && want.err == "" {
				gs, ws = strings.Join(got.rows, "|"), strings.Join(want.rows, "|")
				if strings.Contains(src, "order by v, k") || strings.Contains(src, "order by k") && !strings.Contains(src, "exists") || true {
					// rows in order: every order by of these statements is total
				}
				gs += " cols " + got.columns
				ws += " cols " + want.columns
			}
			if gs != ws {
				diffs = append(diffs, fmt.Sprintf("seed %d: %s %v:\n  s4ql   %s (%s)\n  sqlite %s", seed, src, g.args, gs, got.message, ws))
				break
			}
			if !query {
				if a, b := d.o.state(t), d.i.state(); a != b {
					diffs = append(diffs, fmt.Sprintf("seed %d: %s %v: states differ\n  s4ql %s\n  sqlite %s", seed, src, g.args, b, a))
					break
				}
				ch, _ := d.o.changes(t)
				if got.err == "" && ch != d.i.changes {
					diffs = append(diffs, fmt.Sprintf("seed %d: %s: changes %d vs %d", seed, src, d.i.changes, ch))
					break
				}
			}
		}
	}
	for k, v := range stats {
		t.Logf("%6d %s", v, k)
	}
	for _, d := range diffs {
		t.Error(d)
	}
}

func notSupportedWhat(m string) string {
	if i := strings.Index(m, "not supported"); i >= 0 {
		m = m[i:]
	}
	if j := strings.Index(m, " (at offset"); j >= 0 {
		m = m[:j]
	}
	if len(m) > 70 {
		m = m[:70]
	}
	return m
}
```
