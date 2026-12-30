package engine_test

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// checkUpsert of the call c of the upsert s, with the arguments args as SQLite binds them, whose
// answer of the engine is got, against s4ql's rules for an upsert, independently of the engine. A
// statement that SQLite does not prepare gets SQLite's error, which the caller compares. Otherwise:
//
//   - "Not supported" must be a refusal of [stmttest.UpsertRefusals]: the engine may give any of
//     them, since their order is the engine's own, which its own tests pin. A refusal comes before
//     anything is computed, so where one is due nothing else may come but SQLite's `string or blob too
//     big` of a literal or an argument, which the engine measures before some of the refusals, as
//     [pair.leafTooLong] says.
//   - Where no refusal is due, a part without a column of DO UPDATE that fails comes before the
//     insert, whether or not a row has the key, and the engine must give its failure, as
//     [pair.upsertParts] says.
//   - An evaluation error must be justified by SQLite: SQLite's result of the failing operator alone,
//     on its operands, must show the quirk that s4ql refuses, for its one value where the operator
//     has no column, also inside an expression with a column, since the documented rule computes it
//     before the insert, and otherwise on the row of the conflict that the rule evaluates it on, as
//     [stmttest.UpsertQuirkQuery] gives the query. In a read-only transaction the engine
//     computes nothing, so it never has one.
//   - Where the engine gives no error, or `NOT NULL constraint failed` outside a read-only
//     transaction, no refusal and no evaluation error was due: SQLite's result of no operator of DO
//     UPDATE may show a quirk where the rule evaluates it.
//
// It gives the kind of excuse if the rule decides the call, or "", and what differs, or "".
func (p *pair) checkUpsert(c stmttest.Call, s *stmt.Insert, args []any, got answer) (excuse, failure string) {
	t, o := p.t, p.o
	t.Helper()
	if len(args) != s.Parameters() || o.prepare(t, c.Src) != nil {
		return "", ""
	}
	table, columns := o.columns(t, s.Table.Value)
	refusals := stmttest.UpsertRefusals(table, columns, s, args, p.readOnly)
	if len(refusals) > 0 && got.err != "not supported" && !p.refusedForLength(s, args, got) {
		return "", fmt.Sprintf("%q with the arguments %#v: the engine gives %v, and the rules refuse it first with one of %q", c.Src, args, got, refusals)
	}
	if kind, failure := p.upsertParts(c, s, args, got, len(refusals) > 0); kind != "" {
		return kind, failure
	}
	switch {
	case got.err == "not supported":
		if !slices.Contains(refusals, got.message) {
			return excusedUpsertType, fmt.Sprintf("%q with the arguments %#v: the engine gives %q, and the rules %q", c.Src, args, got.message, refusals)
		}
		return excusedUpsertType, ""
	case got.err == evaluationError:
		if p.readOnly {
			return excusedEvaluation, fmt.Sprintf("%q with the arguments %#v: the engine gives %q in a read-only transaction", c.Src, args, got.message)
		}
		if !p.upsertQuirk(c.Src, s, columns, args, got.eval) {
			return excusedEvaluation, fmt.Sprintf("%q with the arguments %#v: the engine gives %q, which SQLite's result of its operator justifies for no value that the rule evaluates", c.Src, args, got.message)
		}
		return excusedEvaluation, ""
	case got.err == "", !p.readOnly && strings.Contains(got.err, "NOT NULL constraint failed"):
		if p.upsertQuirk(c.Src, s, columns, args, nil) {
			return "", fmt.Sprintf("%q with the arguments %#v: the engine gives %v, and SQLite shows the quirk of an operator of DO UPDATE where the rule evaluates it", c.Src, args, got)
		}
	}
	return "", ""
}

// excusedUpsertPart is an upsert whose DO UPDATE has a part without a column that fails, which the
// rules compute before the insert, whether or not a row has the key, and which the engine gave, as
// [pair.upsertParts] judges it.
const excusedUpsertPart = "part without a column of DO UPDATE that fails before the insert, checked against s4ql's rule"

// upsertParts judges the call c of the upsert s with DO UPDATE, with the arguments args, whose answer
// of the engine is got, by s4ql's rule of an upsert: every part without a column of the SET and of the
// WHERE of DO UPDATE is computed before the insert, in the order of the text, as
// [stmttest.UpsertPartsFailure] gives the first failure among them. Where one fails, the engine must
// give that failure, `string or blob too big` for a text that is too long, which carries no operator,
// or the evaluation error at its operator, whatever SQLite does: SQLite computes such a part only on
// the row of the conflict, so without a conflict it may insert the row. It gives [excusedUpsertPart]
// where the rule decides the call, with what is wrong, or "". It decides nothing where a refusal is
// due, in a read-only transaction, which refuses the write first, and where a literal or an argument
// is too long, which fails before anything is computed, as [pair.leafTooLong] says; nor, counted,
// where SQLite refuses a query of the walk.
func (p *pair) upsertParts(c stmttest.Call, s *stmt.Insert, args []any, got answer, refused bool) (excuse, failure string) {
	if refused || p.readOnly || s.Conflict.Action != stmt.DoUpdate || p.leafTooLong(s, args) {
		return "", ""
	}
	walkRefused := false
	f, err := stmttest.UpsertPartsFailure(s, args, p.o.limit, p.walkQuery(&walkRefused))
	if err != nil && walkRefused {
		p.count(writeOrderRefused)
		return "", ""
	}
	if err != nil {
		p.t.Fatalf("the parts of %q with %#v: %v", c.Src, args, err)
	}
	switch {
	case f == nil:
		return "", ""
	case !gave(got, f):
		return excusedUpsertPart, fmt.Sprintf("%q with the arguments %#v: the engine gives %v, and by the rules of order the first failure is %v, before the insert", c.Src, args, got, f)
	}
	return excusedUpsertPart, ""
}

// upsertQuirk reports whether SQLite shows the quirk of an operator of DO UPDATE of the upsert s of
// the text src, into a table of the columns, with the arguments args, where the rule evaluates it, as
// [stmttest.UpsertQuirkQuery] says: of the operator of the evaluation error ee, of its kind, or, for
// a nil ee, of any operator, of any kind. Of two operators of one spelling whose nodes start at one
// offset, which the message of the error does not tell apart, either justifies the error.
//
// Of an insert of several rows, it is an operator of the first row for which one shows a quirk, on the
// table as the rows before it leave it, as [pair.rowsQuirk] says.
func (p *pair) upsertQuirk(src string, s *stmt.Insert, columns []stmttest.TableColumn, args []any, ee *expr.Error) bool {
	t, o := p.t, p.o
	t.Helper()
	if s.More != nil {
		return p.rowsQuirk(src, s, columns, args, ee)
	}
	key := stmttest.KeyNames(columns)
	probe := p.upsertProbe
	// The probes write, which sets SQLite's count of changes, so the count is set back once they have
	// run.
	before, _ := o.changes(t)
	defer o.setChanges(t, before)
	// The rule evaluates an operator with a column or a call of randomblob only on a conflict: where the table has a row of
	// the key of the proposed row, and SQLite takes the row, as the engine has checked it before it
	// computes such an operator. An operator without a column, also inside an expression with one, is
	// computed before the row is checked, also of a row that SQLite refuses.
	conflict := false
	if slices.ContainsFunc(stmttest.UpsertSites(s.Conflict), func(site stmttest.ArithmeticSite) bool { return site.Root.PerRow() }) {
		a, inserted := probe(stmttest.UpsertConflictQuery(s, src, key, args))
		conflict = a.err == "" && inserted == 0
	}
	for _, site := range stmttest.UpsertSites(s.Conflict) {
		for _, n := range stmttest.Operators(site.Root) {
			if !conflict && !stmttest.Once(site.Root, n) {
				continue
			}
			kinds := stmttest.KindsOf(n)
			if ee != nil {
				if n.Span.Start != ee.Span.Start || n.Kind.String() != ee.Op.String() {
					continue
				}
				kinds = []error{ee.Kind}
			}
			for _, kind := range kinds {
				q, bound := stmttest.UpsertQuirkQuery(s, src, key, site, n, kind, args)
				a, _ := probe(q, bound)
				if a.err != "" {
					t.Fatalf("%q: SQLite gives %v", q, a.err)
				}
				if len(a.rows) > 0 {
					return true
				}
			}
		}
	}
	return false
}

// upsertProbe runs the statement q with the arguments args on SQLite in a savepoint that it rolls
// back, and gives its answer and SQLite's count of changes after it. The probe writes, which sets
// SQLite's count of changes.
func (p *pair) upsertProbe(q string, args []any) (answer, int64) {
	t, o := p.t, p.o
	t.Helper()
	is.Equal(t, "", o.run(t, "savepoint s4ql_quirk").err)
	a := o.run(t, q, args...)
	changes, _ := o.changes(t)
	is.Equal(t, "", o.run(t, "rollback to s4ql_quirk").err)
	is.Equal(t, "", o.run(t, "release s4ql_quirk").err)
	return a, changes
}

// reachUpsert counts what the call c of the upsert s, whose answer of the engine is got, reaches, on
// the database of SQLite before the call: for an upsert whose arguments the engine refuses, or that
// SQLite does not prepare, its outcome; otherwise its outcome by whether its row meets a row of the
// table, as [stmttest.UpsertConflictQuery] asks SQLite, SQLite refuses the row, or the call runs in a
// read-only transaction, and by that and its action and whether its DO UPDATE has a WHERE; a DO
// UPDATE on a conflict in a write transaction; a DO UPDATE on a conflict that changes no row, whose
// WHERE is false; the outcome of one with RETURNING, and whether its query gives a row; and, on a
// conflict, where DO UPDATE runs, the outcome of one with excluded.c, with a parameter, with
// arithmetic, and with text in DO UPDATE. A refusal is told apart by whether the rule of the proposed
// row, [stmttest.UpsertRowRule], gives it, and an evaluation error by its kind.
func (p *pair) reachUpsert(c stmttest.Call, s *stmt.Insert, got answer) {
	t, o := p.t, p.o
	t.Helper()
	if s.More != nil {
		// [pair.checkWalk] counts what an insert of several rows reaches.
		return
	}
	outcome := "ok"
	switch {
	case got.err == evaluationError && got.eval != nil:
		outcome = "evaluation error: " + strings.TrimPrefix(got.eval.Kind.Error(), "s4ql: ")
	case got.err != "":
		outcome = messageKind(got.err)
	}
	args := oracleArgs(c.Args)
	if len(args) != s.Parameters() || slices.ContainsFunc(args, func(a any) bool { return refusal(a) != "" }) {
		p.count("upsert whose arguments the engine refuses " + outcome)
		return
	}
	table, columns := o.columns(t, s.Table.Value)
	if columns == nil || o.prepare(t, c.Src) != nil {
		p.count("upsert that SQLite does not prepare " + outcome)
		return
	}
	if got.err == "not supported" {
		outcome = "refused for DO UPDATE"
		if got.message == stmttest.UpsertRowRule(table, columns, s, args) {
			outcome = "refused for the proposed row"
		}
	}
	form := "do nothing"
	if s.Conflict.Action == stmt.DoUpdate {
		form = "do update"
		if len(s.Conflict.Where) > 0 {
			form = "do update with WHERE"
		}
	}
	situation := "in a read-only transaction"
	conflict := false
	if !p.readOnly {
		before, _ := o.changes(t)
		q, qArgs := stmttest.UpsertConflictQuery(s, c.Src, stmttest.KeyNames(columns), args)
		a, inserted := p.upsertProbe(q, qArgs)
		o.setChanges(t, before)
		switch {
		case a.err != "":
			situation = "whose row SQLite refuses"
		case inserted == 0:
			situation, conflict = "on a conflict", true
		default:
			situation = "without a conflict"
		}
	}
	p.count("upsert " + form + " " + situation + " " + outcome)
	p.count("upsert " + situation + " " + outcome)
	if conflict && s.Conflict.Action == stmt.DoUpdate && p.inTx {
		// DO UPDATE reads the row of the key through the write transaction.
		p.count("upsert do update on a conflict in a write transaction " + outcome)
	}
	if conflict && s.Conflict.Action == stmt.DoUpdate && got.err == "" && p.i.changes == 0 {
		p.count("upsert do update on a conflict whose WHERE is false")
	}
	if s.Returning.Present() {
		p.count("upsert with RETURNING " + situation + " " + outcome)
		if c.Query && got.err == "" {
			p.count(map[bool]string{true: "upsert with RETURNING that gives a row", false: "upsert with RETURNING that gives no row"}[len(got.rows) > 0])
		}
	}
	var excluded, parameter, arithmetic, text bool
	var walk func(e stmt.Expression)
	walk = func(e stmt.Expression) {
		switch e.Kind {
		case stmt.ExprExcluded:
			excluded = true
		case stmt.ExprParameter:
			parameter = true
		case stmt.ExprAdd, stmt.ExprSubtract, stmt.ExprMultiply, stmt.ExprDivide, stmt.ExprNegate:
			arithmetic = true
		case stmt.ExprConcat, stmt.ExprCall:
			text = true
		}
		for _, o := range e.Operands {
			walk(o)
		}
	}
	for _, a := range s.Conflict.Set {
		parameter = parameter || a.Value.Parameter > 0
		walk(a.Value.Expression)
	}
	for _, w := range s.Conflict.Where {
		parameter = parameter || w.Value.Parameter > 0
		walk(w.Expression)
		walk(w.Value.Expression)
	}
	for what, ok := range map[string]bool{"excluded.c": excluded, "a parameter": parameter, "arithmetic": arithmetic, "text": text} {
		// Only on a conflict does DO UPDATE run.
		if ok && conflict {
			p.count("upsert with " + what + " in DO UPDATE " + outcome)
		}
	}
}

// upsertSetUp is the database of the tests of upserts: a table of a column of each type, one that
// does not take NULL, and one with a default, with an index, and its rows.
var upsertSetUp = []string{
	"create table t (k int primary key, v int, w real, s text, b blob, n int not null, d int default 7) strict, without rowid",
	"create index t_v on t (v)",
	"insert into t values (1, 10, 1.5, 'a', x'01', 1, 2)",
	"insert into t values (2, 20, 2.5, 'b', x'02', 2, 3)",
	"insert into t values (3, null, null, null, null, 3, null)",
}

// upsertStep is a statement of a test of upserts, with its arguments.
type upsertStep struct {
	src  string
	args []any
}

// runUpserts runs the statements of setup and then the steps on the instance i and on SQLite, o, each
// through Query where it has RETURNING and through Exec otherwise, and requires of each step the
// answer of SQLite, with the offset of its error, SQLite's count of changes, and SQLite's state. A
// step "begin read only" begins a read-only transaction on both, and "rollback" ends it. It gives the
// answer of each step as the test writes it: its error, or its rows in the order of the key, or ""
// for a statement without rows, and the count of changes after it.
func runUpserts(t *testing.T, i *instance, o *oracle, setup []string, steps []upsertStep) []string {
	t.Helper()
	for _, s := range setup {
		is.Equal(t, "", i.exec(s).err, s)
		is.Equal(t, "", o.run(t, s).err, s)
	}
	var got []string
	for _, step := range steps {
		switch step.src {
		case "begin read only", "rollback":
			readOnly := step.src != "rollback"
			if readOnly {
				is.NotError(t, i.c.BeginReadOnly(t.Context()))
			} else {
				is.NotError(t, i.c.Rollback(t.Context()))
			}
			for _, s := range map[bool][]string{true: oracleBegin(true), false: oracleEnd(true, false)}[readOnly] {
				is.Equal(t, "", o.run(t, s).err, s)
			}
			continue
		}
		s, _ := stmt.Check(step.src)
		query := false
		if insert, ok := s.(*stmt.Insert); ok {
			query = insert.Returning.Present()
		}
		var a answer
		if query {
			a = i.queryValues(step.src, values(step.args))
		} else {
			a = i.execValues(step.src, values(step.args))
		}
		want := o.run(t, step.src, oracleArgs(step.args)...)
		if !query {
			want.columns, want.rows = "", nil
		}
		is.Equal(t, want.String(), a.String(), step.src)
		is.Equal(t, want.offset, a.offset, "the offset of SQLite's error and of the engine's: "+step.src)
		changes, _ := o.changes(t)
		is.Equal(t, changes, i.changes, "the count of changes: "+step.src)
		is.Equal(t, o.state(t), i.state(), step.src)
		text := a.err
		if a.err == "" {
			text = strings.Join(a.rows, " ")
		}
		got = append(got, fmt.Sprint(text, "; ", i.changes))
	}
	return got
}

func TestEngine_upsert(t *testing.T) {
	t.Run("should insert, do nothing, or update as SQLite does, with its rows of RETURNING and its count of changes, on the core and in memory, and replay", func(t *testing.T) {
		steps := []upsertStep{
			// No conflict: the insert, with the default and NULL of the columns that the list leaves out.
			{"insert into t (k, n) values (4, 4) on conflict (k) do nothing returning *", nil},
			{"insert into t (k, n) values (5, 5) on conflict (k) do update set v = 1 returning *", nil},
			{"insert into t values (6, ?, ?, ?, ?, ?, ?) on conflict (k) do update set v = excluded.v", []any{int64(60), 6.5, "f", []byte{6}, int64(6), nil}},
			// DO NOTHING on a conflict changes nothing, and gives no row.
			{"insert into t (k, n) values (1, 9) on conflict (k) do nothing returning *", nil},
			{"insert into t (k, n) values (1, 9) on conflict (k) do nothing", nil},
			// DO UPDATE on a conflict changes the row of the key, and gives it after the change.
			{"insert into t (k, n) values (1, 9) on conflict (k) do update set n = excluded.n returning *", nil},
			{"insert into t values (2, 21, 3.5, 'c', x'03', 22, 23) on conflict (k) do update set v = excluded.v, w = excluded.w, s = excluded.s, b = excluded.b, d = excluded.d returning k, s, d", nil},
			// A column that the list leaves out is its default in excluded, or NULL.
			{"insert into t (k, n) values (2, 0) on conflict (k) do update set d = excluded.d, v = excluded.v returning v, d", nil},
			// The columns of the row that the table holds, before the change.
			{"insert into t (k, n) values (1, 100) on conflict (k) do update set n = n + excluded.n, v = n returning n, v", nil},
			// WHERE that holds, and WHERE that does not, which changes nothing.
			{"insert into t (k, n) values (1, 1) on conflict (k) do update set v = 7 where n > excluded.n returning v", nil},
			{"insert into t (k, n) values (1, 1) on conflict (k) do update set v = 8 where n < excluded.n returning v", nil},
			{"insert into t (k, n) values (1, 1) on conflict (k) do update set v = 8 where excluded.v is null and v = 7 and excluded.n = 1 returning v", nil},
			{"insert into t (k, n) values (1, 1) on conflict (k) do update set v = 9 where excluded.v is not null", nil},
			{"insert into t (k, n) values (3, 1) on conflict (k) do update set v = 9 where v = excluded.v", nil},
			{"insert into t (k, n) values (3, 1) on conflict (k) do update set v = 9 where v is null and s is null", nil},
			// Arithmetic with excluded.c, on both sides of a condition.
			{"insert into t (k, v, w, n) values (2, 5, 0.5, 1) on conflict (k) do update set v = v * excluded.v + 1, w = excluded.w / 2 where excluded.v + 1 > 2 and 0.0 < excluded.w returning v, w", nil},
			{"insert into t (k, v, n) values (?, ?, 1) on conflict (k) do update set v = -excluded.v + ? where ? < excluded.v + v", []any{int64(1), int64(3), int64(1000), int64(0)}},
			// Text and blobs, copied and compared.
			{"insert into t (k, s, b, n) values (1, 'z', x'ff', 1) on conflict (k) do update set s = excluded.s, b = excluded.b where s < excluded.s and excluded.b > b returning s, b", nil},
			// Names in another case and in double quotes.
			{`insert into T (K, "N") values (1, 3) on conflict ("k") do update set "V" = EXCLUDED."N" + Excluded.n returning v`, nil},
			// The key of the target, also where the list of columns names it last.
			{"insert into t (n, k) values (5, 3) on conflict (k) do update set n = excluded.n returning *", nil},
		}
		for _, memory := range []bool{false, true} {
			i := newInstance(t, engine.Options{})
			if memory {
				i = newMemoryInstance(t)
			}
			got := runUpserts(t, i, newOracle(t), upsertSetUp, steps)
			is.EqualSlice(t, []string{
				"4,null,null,null,null,4,7; 1",
				"5,null,null,null,null,5,7; 1",
				"; 1",
				"; 0",
				"; 0",
				`1,10,real 1.5,"a",x'01',9,2; 1`,
				`2,"c",23; 1`,
				"null,7; 1",
				"109,9; 1",
				"7; 1",
				"; 0",
				"8; 1",
				"; 0",
				"; 0",
				"; 1",
				"null,real 0.25; 1",
				"; 1",
				`"z",x'ff'; 1`,
				"6; 1",
				"3,9,null,null,null,5,null; 1",
			}, got)
			if !memory {
				want := i.state()
				i.restart(true, engine.Options{})
				is.Equal(t, want, i.state(), "after a replay into an empty cache")
			}
		}
	})

	t.Run("should write no commit object for an upsert that changes nothing, as for an update or a delete that changes no row, keep its annotation beside other writes of a transaction, and replay", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		is.Equal(t, "", i.exec("create table t (k int primary key, v int) strict, without rowid").err)
		is.Equal(t, "", i.exec("insert into t (k, v) values (1, 10)").err)
		commits := len(logAnnotations(t, i.store))
		nothing := "insert into t (k, v) values (1, 11) on conflict (k) do nothing"
		whereFalse := "insert into t (k, v) values (1, 12) on conflict (k) do update set v = excluded.v where v = 0"
		noRow := "update t set v = 13 where k = 5"

		// Of its own: each changes no row, and writes no commit object.
		for _, src := range []string{nothing, whereFalse, nothing + " returning *", noRow, "delete from t where k = 5"} {
			a := i.exec(src)
			is.Equal(t, "", a.err, src)
			is.Equal(t, int64(0), i.changes, src)
		}
		is.Equal(t, commits, len(logAnnotations(t, i.store)), "the commit objects after the statements that change nothing")

		// Alone in a transaction: no commit object either.
		for _, src := range []string{nothing, whereFalse, noRow} {
			is.NotError(t, i.c.Begin(t.Context()))
			is.Equal(t, "", do(t, i.c, src), src)
			is.NotError(t, i.c.Commit(t.Context()))
		}
		is.Equal(t, commits, len(logAnnotations(t, i.store)), "the commit objects after the transactions that change nothing")

		// Beside a write of a transaction: its annotation is in the commit object, as that of an update
		// that changes no row, and the rows are those of the write alone.
		is.NotError(t, i.c.Begin(t.Context()))
		is.Equal(t, "", do(t, i.c, "insert into t (k, v) values (2, 20)"))
		is.Equal(t, "", do(t, i.c, nothing))
		is.Equal(t, "", do(t, i.c, whereFalse))
		is.Equal(t, "", do(t, i.c, noRow))
		is.NotError(t, i.c.Commit(t.Context()))
		annotations := logAnnotations(t, i.store)
		is.Equal(t, commits+1, len(annotations))
		is.Equal(t, fmt.Sprint([]string{"insert into t (k, v) values (2, 20)", nothing, whereFalse, noRow}), fmt.Sprint(annotations[len(annotations)-1]))

		want := "t (k INT, v INT NULL): 1,10 2,20\n"
		is.Equal(t, want, i.state())
		i.restart(true, engine.Options{})
		is.Equal(t, want, i.state(), "after a replay into an empty cache")
		is.Equal(t, commits+1, len(logAnnotations(t, i.store)))
	})

	t.Run("should give SQLite's errors of the names in SQLite's order, at SQLite's offsets, whether the key exists or not", func(t *testing.T) {
		var steps []upsertStep
		for _, key := range []string{"1", "9"} {
			for _, clause := range []string{
				// The target: each column, and then whether it is the key.
				"on conflict (z) do nothing",
				`on conflict ("z") do nothing`,
				"on conflict (v) do nothing",
				"on conflict (k, v) do nothing",
				"on conflict (v, z) do nothing",
				"on conflict (z, y) do nothing",
				"on conflict (z) do update set zz = yy",
				"on conflict (v) do update set zz = yy",
				// SET in the order of the text, each value before its column.
				"on conflict (k) do update set zz = yy",
				"on conflict (k) do update set zz = 1, v = yy",
				"on conflict (k) do update set v = 1, zz = 1",
				`on conflict (k) do update set "zz" = 1`,
				"on conflict (k) do update set v = excluded.zz",
				"on conflict (k) do update set v = EXCLUDED.zz",
				`on conflict (k) do update set v = "excluded".zz`,
				`on conflict (k) do update set v = excluded."ZZ"`,
				"on conflict (k) do update set v = excluded.rowid",
				"on conflict (k) do update set v = rowid",
				`on conflict (k) do update set v = "yy"`,
				`on conflict (k) do update set v = 1 + "yy" * excluded.zz`,
				"on conflict (k) do update set v = excluded.v + yy, zz = 1",
				"on conflict (k) do update set v = yy where zz = 1 returning xx",
				// WHERE, after SET, and before RETURNING.
				"on conflict (k) do update set v = 1 where zz = 1",
				"on conflict (k) do update set v = 1 where excluded.zz = 1",
				"on conflict (k) do update set v = 1 where 1 = excluded.zz",
				"on conflict (k) do update set v = 1 where v = excluded.zz + yy",
				"on conflict (k) do update set v = 1 where excluded.v + yy = 1 and zz = 1",
				"on conflict (k) do update set v = 1 where 1 + yy < excluded.zz",
				"on conflict (k) do update set v = 1 where zz is null and yy = 1",
				"on conflict (k) do update set v = 1 where zz is null",
				"on conflict (k) do update set v = 1 where v = 1 and zz is null and yy is null",
				"on conflict (k) do update set v = 1 where excluded.zz is null and yy = 1",
				"on conflict (k) do update set v = 1 where excluded.zz is null",
				"on conflict (k) do update set v = 1 where zz is null and excluded.yy = 1",
				"on conflict (k) do update set v = 1 where zz is null and excluded.yy is not null",
				"on conflict (k) do update set v = 1 where excluded.zz is null and yy is null",
				"on conflict (k) do update set v = 1 where zz is null and excluded.v = yy",
				"on conflict (k) do update set v = 1 where zz is null returning yy",
				"on conflict (k) do update set v = 1 where v = 1 returning zz",
				"on conflict (k) do nothing returning zz",
			} {
				steps = append(steps, upsertStep{fmt.Sprint("insert into t (k, n) values (", key, ", 1) ", clause), nil})
			}
		}
		steps = append(steps,
			// The table, and the list and the number of the values, before the clause.
			upsertStep{"insert into nosuch values (1) on conflict (z) do nothing", nil},
			upsertStep{"insert into t (k, zz) values (1, 2) on conflict (z) do update set yy = 1", nil},
			upsertStep{"insert into t values (1, 2) on conflict (z) do nothing", nil},
			upsertStep{"insert into t (k, n) values (1) on conflict (z) do nothing", nil},
		)
		got := runUpserts(t, newInstance(t, engine.Options{}), newOracle(t), upsertSetUp, steps)
		var want []string
		for range 2 {
			want = append(want,
				"1/1: no such column: z; 1",
				`1/1: no such column: "z" - should this be a string literal in single-quotes?; 1`,
				"1/1: ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint; 1",
				"1/1: ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint; 1",
				"1/1: no such column: z; 1",
				"1/1: no such column: z; 1",
				"1/1: no such column: z; 1",
				"1/1: ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint; 1",
				"1/1: no such column: yy; 1",
				"1/1: no such column: zz; 1",
				"1/1: no such column: zz; 1",
				"1/1: no such column: zz; 1",
				"1/1: no such column: excluded.zz; 1",
				"1/1: no such column: EXCLUDED.zz; 1",
				"1/1: no such column: excluded.zz; 1",
				"1/1: no such column: excluded.ZZ; 1",
				"1/1: no such column: excluded.rowid; 1",
				"1/1: no such column: rowid; 1",
				`1/1: no such column: "yy" - should this be a string literal in single-quotes?; 1`,
				`1/1: no such column: "yy" - should this be a string literal in single-quotes?; 1`,
				"1/1: no such column: yy; 1",
				"1/1: no such column: yy; 1",
				"1/1: no such column: zz; 1",
				"1/1: no such column: excluded.zz; 1",
				"1/1: no such column: excluded.zz; 1",
				"1/1: no such column: excluded.zz; 1",
				"1/1: no such column: yy; 1",
				"1/1: no such column: yy; 1",
				"1/1: no such column: zz; 1",
				"1/1: no such column: zz; 1",
				"1/1: no such column: yy; 1",
				"1/1: no such column: excluded.zz; 1",
				"1/1: no such column: excluded.zz; 1",
				"1/1: no such column: zz; 1",
				"1/1: no such column: excluded.yy; 1",
				"1/1: no such column: yy; 1",
				"1/1: no such column: zz; 1",
				"1/1: no such column: zz; 1",
				"1/1: no such column: zz; 1",
				"1/1: no such column: zz; 1",
			)
		}
		want = append(want,
			"1/1: no such table: nosuch; 1",
			"1/1: table t has no column named zz; 1",
			"1/1: table t has 7 columns but 2 values were supplied; 1",
			"1/1: 1 values for 2 columns; 1",
		)
		is.EqualSlice(t, want, got)
	})

	t.Run("should fail as SQLite does for NULL where the table takes none, and in a read-only transaction", func(t *testing.T) {
		steps := []upsertStep{
			// NOT NULL of the row that the insert proposes, also where DO NOTHING would change nothing.
			{"insert into t (k) values (1) on conflict (k) do nothing", nil},
			{"insert into t (k, n) values (1, null) on conflict (k) do update set v = 1", nil},
			{"insert into t (k, n) values (null, 1) on conflict (k) do nothing", nil},
			{"insert into t (k, n) values (?, 1) on conflict (k) do nothing", []any{nil}},
			// NOT NULL of the row that DO UPDATE changes, only where it changes one.
			{"insert into t (k, n) values (1, 1) on conflict (k) do update set n = null", nil},
			{"insert into t (k, n) values (9, 1) on conflict (k) do update set n = null", nil},
			{"insert into t (k, n) values (1, 1) on conflict (k) do update set n = null where v = 0", nil},
			{"insert into t (k, n) values (1, 1) on conflict (k) do update set n = excluded.v", nil},
			{"insert into t (k, n) values (1, 1) on conflict (k) do update set n = excluded.v + 1, v = 3", nil},
			{"insert into t (k, n) values (1, 1) on conflict (k) do update set n = ?", []any{nil}},
			{"insert into t (k, n) values (1, 1) on conflict (k) do update set n = d + n", nil},
			{"insert into t (k, n) values (3, 1) on conflict (k) do update set n = d + n", nil},
			{"select * from t order by k", nil},
			// A read-only transaction refuses the write once the names are found, also where it would
			// change nothing.
			{"begin read only", nil},
			{"insert into t (k, n) values (1, 1) on conflict (k) do nothing", nil},
			{"insert into t (k, n) values (9, 1) on conflict (k) do nothing", nil},
			{"insert into t (k, n) values (1, 1) on conflict (k) do update set v = 1 where v = 0", nil},
			{"insert into t (k) values (1) on conflict (k) do update set v = excluded.s", nil},
			{"insert into t (k, n) values (1, 1) on conflict (k) do update set v = 9223372036854775807 + 1", nil},
			{"insert into t (k, n) values (1, 1) on conflict (zz) do nothing", nil},
			{"insert into t (k, n) values (1, 1) on conflict (k) do update set v = 1 returning zz", nil},
			{"rollback", nil},
		}
		got := runUpserts(t, newInstance(t, engine.Options{}), newOracle(t), upsertSetUp, steps)
		is.EqualSlice(t, []string{
			"19/1299: NOT NULL constraint failed: t.n; 0",
			"19/1299: NOT NULL constraint failed: t.n; 0",
			"19/1299: NOT NULL constraint failed: t.k; 0",
			"19/1299: NOT NULL constraint failed: t.k; 0",
			"19/1299: NOT NULL constraint failed: t.n; 0",
			"; 1",
			"; 0",
			"19/1299: NOT NULL constraint failed: t.n; 0",
			"19/1299: NOT NULL constraint failed: t.n; 0",
			"19/1299: NOT NULL constraint failed: t.n; 0",
			"; 1",
			"19/1299: NOT NULL constraint failed: t.n; 0",
			"; 0",
			"8/8: attempt to write a readonly database; 0",
			"8/8: attempt to write a readonly database; 0",
			"8/8: attempt to write a readonly database; 0",
			"8/8: attempt to write a readonly database; 0",
			"8/8: attempt to write a readonly database; 0",
			"1/1: no such column: zz; 0",
			"1/1: no such column: zz; 0",
		}, got)

		// NOT NULL of the row that DO UPDATE changes is checked in the order of the table, not of SET.
		steps = []upsertStep{
			{"insert into u values (1, 2, 2) on conflict (k) do update set b = null, a = null", nil},
			{"insert into u values (1, 2, 2) on conflict (k) do update set b = ?, a = ?", []any{nil, nil}},
			{"insert into u values (1, 2, 2) on conflict (k) do update set b = null, a = 3", nil},
		}
		got = runUpserts(t, newInstance(t, engine.Options{}), newOracle(t),
			[]string{"create table u (k int primary key, a int not null, b int not null) strict, without rowid", "insert into u values (1, 1, 1)"}, steps)
		is.EqualSlice(t, []string{
			"19/1299: NOT NULL constraint failed: u.a; 0",
			"19/1299: NOT NULL constraint failed: u.a; 0",
			"19/1299: NOT NULL constraint failed: u.b; 0",
		}, got)
	})

	t.Run("should fail as SQLite does for a value and a record longer than the length limit, the record of the proposed row also where the key exists", func(t *testing.T) {
		const limit = 1000
		long, half := strings.Repeat("x", limit+1), strings.Repeat("y", 520)
		steps := []upsertStep{
			{"insert into u values (1, ?, ?) on conflict (k) do nothing", []any{half, half}},
			{"insert into u values (1, ?, ?) on conflict (k) do update set a = 'c' where a = 'z'", []any{half, half}},
			{"insert into u values (1, ?, 'b') on conflict (k) do update set b = excluded.a, a = excluded.a", []any{half}},
			{"insert into u values (2, ?, ?) on conflict (k) do nothing", []any{half, half}},
			{"insert into u values (1, ?, 'b') on conflict (k) do nothing", []any{long}},
			{"insert into u values (1, 'a', 'b') on conflict (k) do update set a = ?", []any{long}},
			{"insert into u values (9, 'a', 'b') on conflict (k) do update set a = ?", []any{long}},
			{"insert into u values (1, 'a', 'b') on conflict (k) do update set a = 'c' where b = ?", []any{long}},
			{"insert into u values (1, ?, 'b') on conflict (k) do update set a = 'c' returning *", []any{half}},
		}
		got := runUpserts(t, newInstanceLimited(t, engine.Options{}, nil, limit), newOracleLimited(t, limit),
			[]string{"create table u (k int primary key, a text, b text) strict, without rowid", "insert into u values (1, 'x', 'y')"}, steps)
		is.EqualSlice(t, []string{
			"18/18: string or blob too big; 0",
			"18/18: string or blob too big; 0",
			"18/18: string or blob too big; 0",
			"18/18: string or blob too big; 0",
			"18/18: string or blob too big; 0",
			"18/18: string or blob too big; 0",
			"18/18: string or blob too big; 0",
			"18/18: string or blob too big; 0",
			`1,"c","y"; 1`,
		}, got)

		// An argument of arithmetic, in SET and in WHERE, which SQLite measures when it binds it, also
		// without a conflict, and where the expression has a column.
		blob := []byte(long)
		steps = []upsertStep{
			{"insert into w values (1, 2, 0.5) on conflict (k) do update set v = v + ?", []any{blob}},
			{"insert into w values (9, 2, 0.5) on conflict (k) do update set v = v + ?", []any{blob}},
			{"insert into w values (1, 2, 0.5) on conflict (k) do update set r = excluded.r * ?", []any{long}},
			{"insert into w values (1, 2, 0.5) on conflict (k) do update set v = 1, r = 1 + ?", []any{blob}},
			{"insert into w values (1, 2, 0.5) on conflict (k) do update set v = 1 where v + ? = 1", []any{blob}},
			{"insert into w values (1, 2, 0.5) on conflict (k) do update set v = 1 where 1 < excluded.v * ?", []any{long}},
			{"insert into w values (1, 2, 0.5) on conflict (k) do update set v = 1 where v = excluded.v + ?", []any{blob}},
			{"insert into w values (1, 2, 0.5) on conflict (k) do update set v = v + ? returning *", []any{int64(1)}},
		}
		got = runUpserts(t, newInstanceLimited(t, engine.Options{}, nil, limit), newOracleLimited(t, limit),
			[]string{"create table w (k int primary key, v int, r real) strict, without rowid", "insert into w values (1, 1, 1.5)"}, steps)
		is.EqualSlice(t, []string{
			"18/18: string or blob too big; 1",
			"18/18: string or blob too big; 1",
			"18/18: string or blob too big; 1",
			"18/18: string or blob too big; 1",
			"18/18: string or blob too big; 1",
			"18/18: string or blob too big; 1",
			"18/18: string or blob too big; 1",
			"1,2,real 1.5; 1",
		}, got)
	})

	t.Run("should refuse by the rule of exact types, for excluded.c as for a column of its type, and give the evaluation errors of arithmetic, whether the key exists or not, and change nothing", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		for _, src := range upsertSetUp {
			is.Equal(t, "", i.exec(src).err, src)
		}
		before := i.state()
		for _, key := range []string{"1", "9"} {
			for _, c := range []struct {
				clause string
				args   []any
				want   string
			}{
				// The proposed row, as an insert.
				{"(k, n, v) values (#, 1, 'x') on conflict (k) do nothing", nil, "s4ql: not supported: a string literal for the column t.v of type INT"},
				{"(k, n, w) values (#, 1, 1) on conflict (k) do update set v = 1", nil, "s4ql: not supported: an integer literal for the column t.w of type REAL"},
				{"(k, n, s) values (#, 1, ?) on conflict (k) do nothing", []any{[]byte("x")}, "s4ql: not supported: argument 1, which is a blob, for the column t.s of type TEXT"},
				// SET, with excluded.c alone and in arithmetic.
				{"(k, n) values (#, 1) on conflict (k) do update set v = excluded.s", nil, "s4ql: not supported: the column excluded.s of type TEXT for the column t.v of type INT"},
				{"(k, n) values (#, 1) on conflict (k) do update set v = excluded.w", nil, "s4ql: not supported: the column excluded.w of type REAL for the column t.v of type INT"},
				{"(k, n) values (#, 1) on conflict (k) do update set b = excluded.s", nil, "s4ql: not supported: the column excluded.s of type TEXT for the column t.b of type BLOB"},
				{"(k, n) values (#, 1) on conflict (k) do update set w = excluded.v + 1", nil, "s4ql: not supported: an expression of type integer for the column t.w of type REAL"},
				{"(k, n) values (#, 1) on conflict (k) do update set v = excluded.s + 1", nil, "s4ql: not supported: column of type TEXT in arithmetic (at offset 69)"},
				{"(k, n) values (#, 1) on conflict (k) do update set v = 1.5", nil, "s4ql: not supported: a real literal for the column t.v of type INT"},
				{"(k, n) values (#, 1) on conflict (k) do update set v = ?", []any{"x"}, "s4ql: not supported: argument 1, which is text, for the column t.v of type INT"},
				{"(k, n) values (#, 1) on conflict (k) do update set v = excluded.v * ?", []any{"x"}, "s4ql: not supported: argument 1 in arithmetic, which is text (at offset 82)"},
				// WHERE, with excluded.c on either side.
				{"(k, n) values (#, 1) on conflict (k) do update set v = 1 where excluded.s = 1", nil, "s4ql: not supported: an integer literal compared with the column excluded.s of type TEXT"},
				{"(k, n) values (#, 1) on conflict (k) do update set v = 1 where v = excluded.s", nil, "s4ql: not supported: the column excluded.s of type TEXT compared with the column t.v of type INT"},
				{"(k, n) values (#, 1) on conflict (k) do update set v = 1 where excluded.v < w + 1", nil, "s4ql: not supported: an expression of type real compared with the column excluded.v of type INT"},
				{"(k, n) values (#, 1) on conflict (k) do update set v = 1 where excluded.v + 1 = 1.5", nil, "s4ql: not supported: a real literal compared with an expression of type integer"},
				// SET before WHERE, and DO UPDATE before the proposed row, which an insert checks when it runs.
				{"(k, n, v) values (#, 1, 'x') on conflict (k) do update set v = 1.5 where s = 1", nil, "s4ql: not supported: a real literal for the column t.v of type INT"},
				{"(k, n, v) values (#, 1, 'x') on conflict (k) do update set v = 1 where s = 1", nil, "s4ql: not supported: an integer literal compared with the column t.s of type TEXT"},
				{"(k) values (#) on conflict (k) do update set v = excluded.s", nil, "s4ql: not supported: the column excluded.s of type TEXT for the column t.v of type INT"},
				// Evaluation errors of an expression without a column, which is computed once, also where no
				// row changes.
				{"(k, n) values (#, 1) on conflict (k) do update set v = 9223372036854775807 + 1", nil, "s4ql: integer overflow in + (at offset 69)"},
				{"(k, n) values (#, 1) on conflict (k) do update set v = 1 where v = 9223372036854775807 * 2", nil, "s4ql: integer overflow in * (at offset 81)"},
				{"(k, n) values (#, 1) on conflict (k) do update set v = 9223372036854775807 + 1 where v = 9223372036854775807 * 2", nil, "s4ql: integer overflow in + (at offset 69)"},
				// Text, with excluded.c as a column of its type: its class meets only TEXT, NULL, and text,
				// and a number or a blob inside it is the evaluator's refusal, at its offset.
				{"(k, n) values (#, 1) on conflict (k) do update set v = lower(excluded.s)", nil, "s4ql: not supported: an expression of type text for the column t.v of type INT"},
				{"(k, n) values (#, 1) on conflict (k) do update set b = hex(excluded.b)", nil, "s4ql: not supported: an expression of type text for the column t.b of type BLOB"},
				{"(k, n) values (#, 1) on conflict (k) do update set v = lower(?)", []any{nil}, "s4ql: not supported: an expression of type text for the column t.v of type INT"},
				{"(k, n) values (#, 1) on conflict (k) do update set s = excluded.v || 'a'", nil, "s4ql: not supported: column of type INT in a concatenation (at offset 69)"},
				{"(k, n) values (#, 1) on conflict (k) do update set s = lower(excluded.b)", nil, "s4ql: not supported: column of type BLOB in a call of lower (at offset 75)"},
				{"(k, n) values (#, 1) on conflict (k) do update set s = hex(excluded.w) || s", nil, "s4ql: not supported: column of type REAL in a call of hex (at offset 73)"},
				{"(k, n) values (#, 1) on conflict (k) do update set s = ? || excluded.s", []any{int64(1)}, "s4ql: not supported: argument 1 in a concatenation, which is an integer (at offset 69)"},
				{"(k, n) values (#, 1) on conflict (k) do update set v = 1 where lower(excluded.b) = s", nil, "s4ql: not supported: column of type BLOB in a call of lower (at offset 83)"},
				{"(k, n) values (#, 1) on conflict (k) do update set v = 1 where s = hex(?)", []any{1.5}, "s4ql: not supported: argument 1 in a call of hex, which is a real (at offset 85)"},
				{"(k, n) values (#, 1) on conflict (k) do update set v = 1 where lower(excluded.s) = 1", nil, "s4ql: not supported: an integer literal compared with an expression of type text"},
				{"(k, n) values (#, 1) on conflict (k) do update set v = 1 where lower(s) = ?", []any{int64(1)}, "s4ql: not supported: argument 1, which is an integer, compared with an expression of type text"},
				{"(k, n) values (#, 1) on conflict (k) do update set v = 1 where excluded.v = s || 'a'", nil, "s4ql: not supported: an expression of type text compared with the column excluded.v of type INT"},
				{"(k, n) values (#, 1) on conflict (k) do update set v = 1 where excluded.s || s = excluded.v + 1", nil, "s4ql: not supported: an expression of type integer compared with an expression of type text"},
				{"(k, n) values (#, 1) on conflict (k) do update set v = 1 where hex(b) = excluded.w", nil, "s4ql: not supported: an expression of type real compared with an expression of type text"},
				// SET before WHERE for text too.
				{"(k, n) values (#, 1) on conflict (k) do update set v = lower(s) where excluded.s = 1", nil, "s4ql: not supported: an expression of type text for the column t.v of type INT"},
			} {
				src := "insert into t " + strings.Replace(c.clause, "#", key, 1)
				is.Equal(t, c.want, i.execValues(src, values(c.args)).message, src)
			}
		}
		// The evaluation errors of an expression with a column, only where the row changes.
		for _, c := range []struct{ src, want string }{
			{"insert into t (k, n, v) values (1, 1, 9223372036854775807) on conflict (k) do update set v = excluded.v + v", "s4ql: integer overflow in + (at offset 93)"},
			{"insert into t (k, n, v) values (1, 1, 0) on conflict (k) do update set v = 1 where v / excluded.v = 1", "s4ql: division by zero in / (at offset 83)"},
			{"insert into t (k, n, v) values (1, 1, 0) on conflict (k) do update set v = 1 where v = 11 and v / excluded.v = 1", ""},
			{"insert into t (k, n, v) values (8, 1, 0) on conflict (k) do update set v = 1 / excluded.v", ""},
		} {
			is.Equal(t, c.want, i.exec(c.src).message, c.src)
		}
		is.Equal(t, "", i.exec("delete from t where k = 8 and v = 0").err)
		is.Equal(t, 1, i.changes)
		is.Equal(t, before, i.state())
	})

	t.Run("should refuse the types of DO UPDATE and of the proposed row before it computes anything, and the types before NOT NULL, whether the key exists or not", func(t *testing.T) {
		d := newDuo(t, 1000, upsertSetUp...)
		a60, b60 := strings.Repeat("a", 600), strings.Repeat("b", 600)
		for _, key := range []string{"1", "9"} {
			conflict := key == "1"
			for _, c := range []struct {
				clause       string
				args         []any
				want, sqlite string
			}{
				// SQLite computes SET only on a conflict: there a text that is too long fails, and a division by
				// zero is NULL, which it stores in s.
				{"(k, n) values (#, 1) on conflict (k) do update set v = ? || ?", []any{a60, b60},
					"an expression of type text for the column t.v of type INT", map[bool]string{true: "18/18: string or blob too big"}[conflict]},
				{"(k, n) values (#, 1) on conflict (k) do update set s = ? / ?", []any{int64(1), int64(0)},
					"an expression of type integer for the column t.s of type TEXT", ""},
				// The proposed row: its types after those of DO UPDATE, before the parts of DO UPDATE are computed,
				// and before its own NOT NULL. SQLite stores 1 in w as a real, and checks the NOT NULL of n before
				// it looks for the key.
				{"(k, n, w) values (#, 1, 1) on conflict (k) do update set v = ? / ?", []any{int64(1), int64(0)},
					"an integer literal for the column t.w of type REAL", ""},
				{"(k, n, w) values (#, 1, 1) on conflict (k) do update set v = 1 where v = ? * 2", []any{int64(math.MaxInt64)},
					"an integer literal for the column t.w of type REAL", ""},
				{"(k, w) values (#, 1) on conflict (k) do update set v = ? / ?", []any{int64(1), int64(0)},
					"an integer literal for the column t.w of type REAL", "19/1299: NOT NULL constraint failed: t.n"},
				{"(k, n, w) values (#, 1, 1) on conflict (k) do update set v = 1.5", nil,
					"a real literal for the column t.v of type INT", map[bool]string{true: "19/3091: cannot store REAL value in INT column t.v"}[conflict]},
			} {
				src := "insert into t " + strings.Replace(c.clause, "#", key, 1)
				got := d.i.execValues(src, values(c.args))
				is.Equal(t, "s4ql: not supported: "+c.want, got.message, src)
				is.Equal(t, "", d.o.run(t, "savepoint s").err)
				is.Equal(t, c.sqlite, d.o.run(t, src, oracleArgs(c.args)...).err, "SQLite: "+src)
				is.Equal(t, "", d.o.run(t, "rollback to s").err)
				is.Equal(t, "", d.o.run(t, "release s").err)
			}
		}
		// The proposed row of DO NOTHING computes nothing, and keeps the order of an insert: NOT NULL first.
		d.run("insert into t (k, w) values (9, 1) on conflict (k) do nothing").is("19/1299: NOT NULL constraint failed: t.n")
		d.same()
	})

	t.Run("should compute text in SET and WHERE of DO UPDATE as SQLite does, with excluded.c as a column of its type, and NULL in every position", func(t *testing.T) {
		steps := []upsertStep{
			// Text of both rows, in both orders.
			{"insert into t (k, s, n) values (1, 'z', 1) on conflict (k) do update set s = s || excluded.s returning s", nil},
			{"insert into t (k, s, n) values (2, 'z', 1) on conflict (k) do update set s = excluded.s || s || excluded.s returning s", nil},
			// NULL of the row that the table holds, of the proposed row, and of an argument.
			{"insert into t (k, s, n) values (3, 'z', 1) on conflict (k) do update set s = s || excluded.s returning s", nil},
			{"insert into t (k, n) values (2, 1) on conflict (k) do update set s = excluded.s || s returning s", nil},
			{"insert into t (k, s, n) values (2, 'a', 1) on conflict (k) do update set s = excluded.s || ? returning s", []any{nil}},
			{"insert into t (k, n) values (1, 1) on conflict (k) do update set s = lower(excluded.s) returning s", nil},
			{"insert into t (k, n) values (1, 1) on conflict (k) do update set s = hex(excluded.b) returning s", nil},
			{"insert into t (k, n) values (3, 1) on conflict (k) do update set s = hex(b) || hex(excluded.s) returning s", nil},
			// The calls, of both rows.
			{"insert into t (k, s, b, n) values (2, 'AbC', x'00ff', 1) on conflict (k) do update set s = lower(excluded.s) || '-' || hex(excluded.b) || hex(b) returning s", nil},
			{"insert into t (k, s, n) values (?, ?, 1) on conflict (k) do update set s = 'm_' || lower(hex(?)) returning s", []any{int64(1), "q", []byte{0xab, 0xcd}}},
			// No conflict: the proposed row, and SET is not computed.
			{"insert into t (k, s, n) values (?, ?, 1) on conflict (k) do update set s = 'm_' || lower(hex(?)) returning *", []any{int64(5), "q", []byte{0xab, 0xcd}}},
			// WHERE, on either side, with NULL that compares with nothing.
			{"insert into t (k, s, n) values (2, 'B', 1) on conflict (k) do update set v = 21 where lower(excluded.s) || '-' = s || '-' returning v", nil},
			{"insert into t (k, s, n) values (2, 'ABC-00FF02', 1) on conflict (k) do update set v = 22 where s = lower(excluded.s) returning v", nil},
			{"insert into t (k, s, n) values (2, 'abc', 1) on conflict (k) do update set v = 23 where excluded.s || '-00FF02' = s returning v", nil},
			{"insert into t (k, s, n) values (2, 'abc', 1) on conflict (k) do update set v = 24 where s || excluded.s = ? returning v", []any{nil}},
			{"insert into t (k, n) values (2, 1) on conflict (k) do update set v = 25 where lower(excluded.s) = s returning v", nil},
			{"insert into t (k, n) values (3, 1) on conflict (k) do update set v = 26 where hex(excluded.b) = hex(b) returning v", nil},
			{"insert into t (k, n) values (3, 1) on conflict (k) do update set v = 27 where s || excluded.s = '' returning v", nil},
			{"insert into t (k, s, n) values (1, 'a', 1) on conflict (k) do update set v = 28 where excluded.s || 'b' > s and s = ? || '' returning v", []any{"m_abcd"}},
			{"insert into t (k, s, n) values (1, 'z', 1) on conflict (k) do update set v = 29 where excluded.s || 'b' > s and s = ? || '' returning v", []any{"m_abcd"}},
			// A text key, and NOT NULL of a column that a NULL of text sets.
			{"insert into q (id, a) values ('m_1', 'b') on conflict (id) do update set a = a || excluded.id || excluded.a returning *", nil},
			{"insert into q (id, a) values ('m_1', 'b') on conflict (id) do update set a = c || excluded.a", nil},
			{"insert into q (id, a) values ('m_1', 'b') on conflict (id) do update set a = lower(excluded.c)", nil},
			{"insert into q (id, a) values ('m_1', 'b') on conflict (id) do update set a = hex(excluded.c) returning *", nil},
			{"insert into q (id, a) values ('m_2', 'b') on conflict (id) do update set a = c || excluded.a returning *", nil},
		}
		setUp := append(slices.Clone(upsertSetUp),
			"create table q (id text primary key, a text not null, c text) strict, without rowid",
			"insert into q values ('m_1', 'a', null)")
		for _, memory := range []bool{false, true} {
			i := newInstance(t, engine.Options{})
			if memory {
				i = newMemoryInstance(t)
			}
			got := runUpserts(t, i, newOracle(t), setUp, steps)
			is.EqualSlice(t, []string{
				`"az"; 1`,
				`"zbz"; 1`,
				"null; 1",
				"null; 1",
				"null; 1",
				"null; 1",
				`""; 1`,
				`""; 1`,
				`"abc-00FF02"; 1`,
				`"m_abcd"; 1`,
				`5,null,null,"q",null,1,7; 1`,
				"; 0",
				"; 0",
				"23; 1",
				"; 0",
				"; 0",
				"26; 1",
				"; 0",
				"; 0",
				"29; 1",
				`"m_1","am_1b",null; 1`,
				"19/1299: NOT NULL constraint failed: q.a; 0",
				"19/1299: NOT NULL constraint failed: q.a; 0",
				`"m_1","",null; 1`,
				`"m_2","b",null; 1`,
			}, got)
			if !memory {
				want := i.state()
				i.restart(true, engine.Options{})
				is.Equal(t, want, i.state(), "after a replay into an empty cache")
			}
		}
	})

	t.Run("should give SQLite's errors of the names inside a call of DO UPDATE in SQLite's order, at SQLite's offsets, whether the key exists or not", func(t *testing.T) {
		var steps []upsertStep
		for _, key := range []string{"1", "9"} {
			for _, clause := range []string{
				// SET, each value a walk of its own, a missing column inside a call pending until the walk
				// ends or a later one replaces it.
				"set s = lower(zz) || yy",
				"set s = lower(excluded.zz) || yy",
				"set s = lower(zz) || excluded.yy",
				"set s = lower(excluded.zz), yy = 1",
				"set s = hex(zz) || s, v = yy",
				"set s = hex(EXCLUDED.zz) || excluded.s",
				"set s = lower(zz) || lower(yy)",
				"set s = lower(lower(zz) || yy)",
				"set s = lower(zz) where yy = 1",
				"set s = hex(zz) || excluded.s || yy",
				// WHERE, one walk, after SET.
				"set s = 'x' where hex(excluded.zz) = yy",
				"set s = 'x' where hex(zz) = excluded.s",
				"set s = 'x' where hex(zz) = s",
				"set s = 'x' where lower(zz) = s and excluded.yy is null",
				"set s = 'x' where lower(zz) = 'a' and yy is null",
				"set s = 'x' where hex(zz) || s || excluded.xx = 'a'",
				"set s = 'x' where lower(zz) = s and yy = 1",
				"set s = 'x' where 'a' = lower(zz) and yy = 1",
				"set s = 'x' where s = lower(excluded.zz) returning xx",
				"set s = 'x' where s = lower(zz) and lower(yy) = s",
				"set s = 'x' where lower(zz) = lower(yy)",
				"set s = 'x' where lower(zz) = 'a' || s",
				"set s = 'x' where hex(zz) || excluded.s = yy",
				"set s = 'x' where lower(zz) = s and s is null",
				"set s = 'x' where zz || 'a' = yy",
				"set s = 'x' where 'a' = lower(zz) and yy is null",
			} {
				steps = append(steps, upsertStep{fmt.Sprint("insert into t (k, n) values (", key, ", 1) on conflict (k) do update ", clause), nil})
			}
		}
		got := runUpserts(t, newInstance(t, engine.Options{}), newOracle(t), upsertSetUp, steps)
		var want []string
		for range 2 {
			for _, name := range []string{
				"yy", "yy", "excluded.yy", "excluded.zz", "zz", "EXCLUDED.zz", "yy", "yy", "zz", "yy",
				"yy", "zz", "zz", "excluded.yy", "zz", "excluded.xx", "zz", "zz", "excluded.zz", "zz", "yy", "zz", "yy", "zz", "zz", "yy",
			} {
				want = append(want, "1/1: no such column: "+name+"; 1")
			}
		}
		is.EqualSlice(t, want, got)
	})

	t.Run("should compute a text without a column of DO UPDATE and every part without a column before the insert, SET before WHERE, also without a conflict", func(t *testing.T) {
		const limit = 1000
		x, y, long := strings.Repeat("x", 600), strings.Repeat("y", 600), strings.Repeat("z", limit+1)
		const failed, none, one = "18/18: string or blob too big; 0", "; 0", "; 1"
		// Each clause runs with a conflict, on the key '1', and without one, on the key '9', and then a
		// delete of the key '9': conflict and inserted are the answers of the upsert in the engine, and
		// sqlite those of SQLite, conflict before inserted, where SQLite computes a text elsewhere. An
		// argument that is too long fails when SQLite binds it, which leaves the count of changes of the
		// delete before.
		cases := []struct {
			clause             string
			args               []any
			conflict, inserted string
			sqlite             [2]string
		}{
			// A text without a column, of SET or of WHERE, is computed before the insert, whatever the
			// key. SQLite computes a side without a call there too, and a value of SET and a side with a
			// call on the row of the conflict.
			{"set a = 'q' where a = ? || ?", []any{x, y}, failed, failed, [2]string{failed, failed}},
			{"set a = 'q' where excluded.a = ? || ?", []any{x, y}, failed, failed, [2]string{failed, failed}},
			{"set a = ? || ?", []any{x, y}, failed, failed, [2]string{failed, one}},
			{"set a = lower(? || ?)", []any{x, y}, failed, failed, [2]string{failed, one}},
			{"set a = 'q' where a = lower(? || ?)", []any{x, y}, failed, failed, [2]string{failed, one}},
			{"set a = 'q' where b = lower(? || ?)", []any{x, y}, failed, failed, [2]string{failed, one}},
			{"set a = 'q' where id = lower(? || ?)", []any{x, y}, failed, failed, [2]string{failed, one}},
			// Also behind a condition that is false for the row of the conflict.
			{"set a = 'q' where a = 'q' and b = lower(? || ?)", []any{x, y}, failed, failed, [2]string{none, one}},
			{"set a = 'q' where b = lower(? || ?) and a = 'q'", []any{x, y}, failed, failed, [2]string{failed, one}},
			{"set a = ? || ? where a = 'nomatch'", []any{x, y}, failed, failed, [2]string{none, one}},
			{"set a = lower(? || ?) where a = 'nomatch'", []any{x, y}, failed, failed, [2]string{none, one}},
			// A part without a column of an expression with a column is computed before the insert too,
			// whatever the key. SQLite computes a concatenation without a call there before the insert,
			// and one with a call on the row of the conflict.
			{"set a = ? || ? || a", []any{x, y}, failed, failed, [2]string{failed, failed}},
			{"set a = a || (? || ?)", []any{x, y}, failed, failed, [2]string{failed, failed}},
			{"set a = excluded.a || (? || ?)", []any{x, y}, failed, failed, [2]string{failed, failed}},
			{"set a = 'q' where ? || ? || a = 'x'", []any{x, y}, failed, failed, [2]string{failed, failed}},
			{"set a = 'q' where lower(? || ?) || a = 'x'", []any{x, y}, failed, failed, [2]string{failed, one}},
			// A text with a column, on the row of the conflict, in the order of WHERE.
			{"set a = excluded.b || excluded.b || excluded.b", nil, failed, one, [2]string{failed, one}},
			{"set a = 'q' where excluded.b || excluded.b || excluded.b = 'x'", nil, failed, one, [2]string{failed, one}},
			{"set a = 'q' where a = 'q' and excluded.b || excluded.b || excluded.b = 'x'", nil, none, one, [2]string{none, one}},
			{"set a = excluded.b || excluded.b || excluded.b where a = 'nomatch'", nil, none, one, [2]string{none, one}},
			// Under the limit, and an argument longer than the limit.
			{"set a = excluded.b || ? returning id", []any{strings.Repeat("v", 500)}, `"1"` + one, `"9"` + one, [2]string{`"1"` + one, `"9"` + one}},
			{"set a = ? || a", []any{long}, "18/18: string or blob too big; 0", "18/18: string or blob too big; 1", [2]string{"18/18: string or blob too big; 0", "18/18: string or blob too big; 1"}},
			{"set a = 'q' where a = lower(?)", []any{long}, "18/18: string or blob too big; 0", "18/18: string or blob too big; 0", [2]string{"18/18: string or blob too big; 0", "18/18: string or blob too big; 0"}},
		}
		var steps []upsertStep
		var want, wantSQLite []string
		for k, key := range []string{"1", "9"} {
			for _, c := range cases {
				src := "insert into q (id, a, b) values ('" + key + "', 'p', '" + strings.Repeat("w", 400) + "') on conflict (id) do update " + c.clause
				steps = append(steps, upsertStep{src, c.args}, upsertStep{"delete from q where id = '9'", nil})
				for _, w := range []struct {
					list   *[]string
					answer string
				}{{&want, map[bool]string{true: c.conflict, false: c.inserted}[key == "1"]}, {&wantSQLite, c.sqlite[k]}} {
					// The delete changes a row only where the upsert inserted it.
					if key == "1" || strings.HasPrefix(w.answer, "18/") {
						*w.list = append(*w.list, w.answer, none)
					} else {
						*w.list = append(*w.list, w.answer, one)
					}
				}
			}
		}
		setUp := []string{"create table q (id text primary key, a text, b text) strict, without rowid", "create index q_b on q (b)", "insert into q values ('1', 'x', 'y')"}
		i, o := newInstanceLimited(t, engine.Options{}, nil, limit), newOracleLimited(t, limit)
		for _, src := range setUp {
			is.Equal(t, "", i.exec(src).err, src)
			is.Equal(t, "", o.run(t, src).err, src)
		}
		var got, gotSQLite []string
		for _, step := range steps {
			query := strings.Contains(step.src, "returning")
			var a answer
			if query {
				a = i.queryValues(step.src, values(step.args))
			} else {
				a = i.execValues(step.src, values(step.args))
			}
			got = append(got, fmt.Sprint(map[bool]string{true: a.err, false: strings.Join(a.rows, " ")}[a.err != ""], "; ", i.changes))
			w := o.run(t, step.src, oracleArgs(step.args)...)
			changes, _ := o.changes(t)
			gotSQLite = append(gotSQLite, fmt.Sprint(map[bool]string{true: w.err, false: strings.Join(map[bool][]string{true: w.rows}[query], " ")}[w.err != ""], "; ", changes))
		}
		is.EqualSlice(t, want, got)
		is.EqualSlice(t, wantSQLite, gotSQLite)
		is.Equal(t, o.state(t), i.state())

		// In a read-only transaction, SQLite refuses the write before it computes anything.
		got = runUpserts(t, newInstanceLimited(t, engine.Options{}, nil, limit), newOracleLimited(t, limit), setUp, []upsertStep{
			{"begin read only", nil},
			{"insert into q (id, a) values ('1', 'p') on conflict (id) do update set a = ? || ? || a", []any{x, y}},
			{"insert into q (id, a) values ('1', 'p') on conflict (id) do update set a = 'q' where a = ? || ?", []any{x, y}},
			{"insert into q (id, a) values ('9', 'p') on conflict (id) do update set a = lower(? || ?)", []any{x, y}},
			{"insert into q (id, a) values ('1', 'p') on conflict (id) do update set a = ? || a", []any{int64(1)}},
			{"rollback", nil},
		})
		readOnly := "8/8: attempt to write a readonly database; 0"
		is.EqualSlice(t, []string{readOnly, readOnly, readOnly, readOnly}, got)

		// SET before WHERE, text and arithmetic as one sequence, before the insert.
		i = newInstanceLimited(t, engine.Options{}, nil, limit)
		is.Equal(t, "", i.exec("create table n (id text primary key, a text, m int) strict, without rowid").err)
		for _, c := range []struct {
			clause string
			args   []any
			want   string
		}{
			{"set a = ? || ? where m = ? / ?", []any{x, y, int64(1), int64(0)}, "18/18: string or blob too big"},
			{"set m = ? / ? where a = ? || ?", []any{int64(1), int64(0), x, y}, "evaluation error"},
			{"set a = ? || ?, m = ? / ?", []any{x, y, int64(1), int64(0)}, "18/18: string or blob too big"},
			{"set m = ? / ?, a = ? || ?", []any{int64(1), int64(0), x, y}, "evaluation error"},
		} {
			src := "insert into n values ('9', 'p', 1) on conflict (id) do update " + c.clause
			is.Equal(t, c.want, i.execValues(src, values(c.args)).err, src)
		}
		is.Equal(t, 0, len(i.queryValues("select id from n order by id", nil).rows))

		// Stricter than SQLite, as for an update: a literal longer than the limit inside a call fails
		// when it is bound, also without a conflict, where SQLite computes it with the call on the row
		// of the conflict and inserts the row.
		i = newInstanceLimited(t, engine.Options{}, nil, limit)
		is.Equal(t, "", i.exec("create table q (id text primary key, a text) strict, without rowid").err)
		a := i.exec("insert into q values ('9', 'p') on conflict (id) do update set a = lower('" + long + "')")
		is.Equal(t, "string or blob too big", a.message)
		is.Equal(t, 0, len(i.queryValues("select id from q order by id", nil).rows))
	})

	t.Run("should compute every part without a column of DO UPDATE before the insert, in the order of the text with its expressions without a column, whether a row has the key or not", func(t *testing.T) {
		const limit = 1000
		x, y := strings.Repeat("x", 600), strings.Repeat("y", 600)
		setUp := []string{"create table n (id text primary key, a text, m int) strict, without rowid", "insert into n values ('1', 'p', 1)"}
		const tooBig = "18/18: string or blob too big; 0"

		// A concatenation without a call inside a text with a column, of SET or of WHERE: SQLite computes
		// it before the insert too, so the engine gives SQLite's error, its count of changes, and its
		// table, with a conflict and without one.
		got := runUpserts(t, newInstanceLimited(t, engine.Options{}, nil, limit), newOracleLimited(t, limit), setUp, []upsertStep{
			{"insert into n values ('9', 'q', 2) on conflict (id) do update set a = ? || ? || excluded.a", []any{x, y}},
			{"insert into n values ('1', 'q', 2) on conflict (id) do update set a = ? || ? || excluded.a", []any{x, y}},
			{"insert into n values ('9', 'q', 2) on conflict (id) do update set a = 'r' where ? || ? || excluded.a = 'x'", []any{x, y}},
			{"insert into n values ('9', 'q', 2) on conflict (id) do update set a = a || (? || ?)", []any{x, y}},
		})
		is.EqualSlice(t, []string{tooBig, tooBig, tooBig, tooBig}, got)

		// Arithmetic: SQLite computes 2 / 0 as NULL on the row of the conflict, and does not compute it
		// without one, where the engine gives the division by zero before the insert, an error where
		// SQLite gives an answer.
		i, o := newInstanceLimited(t, engine.Options{}, nil, limit), newOracleLimited(t, limit)
		for _, src := range setUp {
			is.Equal(t, "", i.exec(src).err, src)
			is.Equal(t, "", o.run(t, src).err, src)
		}
		for _, c := range []struct{ key, sqlite string }{{"9", `columns "id TEXT, a TEXT, m INT", rows ["\"1\",\"p\",1" "\"9\",\"q\",2"]; 1`}, {"1", `columns "id TEXT, a TEXT, m INT", rows ["\"1\",\"p\",null" "\"9\",\"q\",2"]; 1`}} {
			src := "insert into n values ('" + c.key + "', 'q', 2) on conflict (id) do update set m = (2 / ?) + excluded.m"
			a := i.execValues(src, values([]any{int64(0)}))
			is.Equal(t, "s4ql: division by zero in / (at offset 71)", a.message, src)
			is.Equal(t, "", o.run(t, src, int64(0)).err, src)
			changes, _ := o.changes(t)
			is.Equal(t, c.sqlite, fmt.Sprint(o.run(t, "select id, a, m from n order by id").String(), "; ", changes), src)
		}
		is.Equal(t, `columns "id TEXT, a TEXT, m INT", rows ["\"1\",\"p\",1"]`, i.queryValues("select id, a, m from n order by id", nil).String())

		// One sequence in the order of the text, SET before WHERE: two parts, and a part against an
		// expression without a column.
		i = newInstanceLimited(t, engine.Options{}, nil, limit)
		for _, src := range setUp {
			is.Equal(t, "", i.exec(src).err, src)
		}
		for _, c := range []struct {
			clause string
			args   []any
			want   string
		}{
			{"set a = ? || ? || a, m = (2 / ?) + m", []any{x, y, int64(0)}, "18/18: string or blob too big"},
			{"set m = (2 / ?) + m, a = ? || ? || a", []any{int64(0), x, y}, "evaluation error"},
			{"set a = ? || ? || a where m = (2 / ?) + m", []any{x, y, int64(0)}, "18/18: string or blob too big"},
			{"set m = (2 / ?) + m where a = ? || ? || a", []any{int64(0), x, y}, "evaluation error"},
			{"set a = ? || ? || a, m = 2 / ?", []any{x, y, int64(0)}, "18/18: string or blob too big"},
			{"set m = 2 / ?, a = ? || ? || a", []any{int64(0), x, y}, "evaluation error"},
			{"set a = ? || ? where (2 / ?) + m = 1", []any{x, y, int64(0)}, "18/18: string or blob too big"},
			{"set m = 2 / ? where ? || ? || a = 'x'", []any{int64(0), x, y}, "evaluation error"},
			{"set a = 'r' where ? || ? || a = 'x' and m = 2 / ?", []any{x, y, int64(0)}, "18/18: string or blob too big"},
			{"set a = 'r' where m = (2 / ?) + m and ? || ? || a = 'x'", []any{int64(0), x, y}, "evaluation error"},
		} {
			for _, key := range []string{"1", "9"} {
				src := "insert into n values ('" + key + "', 'q', 2) on conflict (id) do update " + c.clause
				is.Equal(t, c.want, i.execValues(src, values(c.args)).err, src)
			}
		}
		is.Equal(t, `columns "id TEXT, a TEXT, m INT", rows ["\"1\",\"p\",1"]`, i.queryValues("select id, a, m from n order by id", nil).String())

		// In a read-only transaction, SQLite refuses the write before it computes anything.
		got = runUpserts(t, newInstanceLimited(t, engine.Options{}, nil, limit), newOracleLimited(t, limit), setUp, []upsertStep{
			{"begin read only", nil},
			{"insert into n values ('9', 'q', 2) on conflict (id) do update set a = ? || ? || a", []any{x, y}},
			{"insert into n values ('9', 'q', 2) on conflict (id) do update set m = (2 / ?) + m", []any{int64(0)}},
			{"rollback", nil},
		})
		readOnly := "8/8: attempt to write a readonly database; 0"
		is.EqualSlice(t, []string{readOnly, readOnly}, got)

		// In a write transaction the statement fails, changes nothing, and the transaction goes on.
		i, o = newInstanceLimited(t, engine.Options{}, nil, limit), newOracleLimited(t, limit)
		for _, src := range setUp {
			is.Equal(t, "", i.exec(src).err, src)
			is.Equal(t, "", o.run(t, src).err, src)
		}
		is.NotError(t, i.c.Begin(t.Context()))
		is.Equal(t, "", o.run(t, oracleBegin(false)[0]).err)
		for _, step := range []upsertStep{
			{"insert into n values ('2', 'b', 2)", nil},
			{"insert into n values ('9', 'q', 2) on conflict (id) do update set a = ? || ? || excluded.a", []any{x, y}},
			{"insert into n values ('3', 'c', 3)", nil},
		} {
			is.Equal(t, o.run(t, step.src, oracleArgs(step.args)...).err, i.execValues(step.src, values(step.args)).err, step.src)
		}
		is.NotError(t, i.c.Commit(t.Context()))
		is.Equal(t, "", o.run(t, oracleEnd(false, true)[0]).err)
		is.Equal(t, `columns "id TEXT, a TEXT, m INT", rows ["\"1\",\"p\",1" "\"2\",\"b\",2" "\"3\",\"c\",3"]`, i.queryValues("select id, a, m from n order by id", nil).String())
		is.Equal(t, o.state(t), i.state())
	})

	t.Run("should plan an upsert with its clause, and print it", func(t *testing.T) {
		for _, c := range []struct{ src, want string }{
			{"insert into t (k, v) values (1, ?) on conflict (k) do nothing", "insert into t (k, v) on conflict (k) do nothing\n  values (1, ?1)\n"},
			{"insert into t values (1, 2) on conflict (K) do update set v = excluded.v + v, w = 1 where Excluded.v is null and v < excluded.\"V\" * 2 returning *",
				"insert into t on conflict (K) do update set v = (excluded.v + v), w = 1 where Excluded.v IS NULL and v < (excluded.\"V\" * 2) returning *\n  values (1, 2)\n"},
		} {
			s, err := stmt.Check(c.src)
			is.NotError(t, err)
			is.Equal(t, c.want, engine.Format(engine.NewPlan(s)), c.src)
		}
	})
}

// upsertCases of the differential test of upserts, run in their order on the rows of
// [upsertSetUp], each through Query where it has RETURNING and through Exec otherwise. A call whose
// text is "begin", "begin read only", "commit", or "rollback" begins or ends a transaction of the
// pair.
var upsertCases = []stmttest.Call{
	{Src: "insert into t (k, n) values (4, 4) on conflict (k) do nothing returning *"},
	{Src: "insert into t (k, n) values (4, 5) on conflict (k) do nothing returning *"},
	{Src: "insert into t (k, n) values (1, 9) on conflict (k) do update set n = excluded.n + n, v = excluded.d returning *"},
	{Src: "insert into t (k, v, n) values (?, ?, ?) on conflict (k) do update set v = excluded.v * ?, s = s where v < excluded.v + 100", Args: []any{int64(2), int64(5), int64(1), int64(3)}},
	{Src: "insert into t (k, v, n) values (?, ?, ?) on conflict (k) do update set v = excluded.v * ? where v is not null", Args: []any{int64(7), int64(5), int64(1), int64(3)}},
	{Src: "insert into t (k, w, n) values (2, 0.5, 1) on conflict (k) do update set w = w / excluded.w, b = excluded.b, s = excluded.s returning w, b, s"},
	// Refusals, of the proposed row and of DO UPDATE.
	{Src: "insert into t (k, n, v) values (1, 1, 'x') on conflict (k) do nothing"},
	{Src: "insert into t (k, n) values (1, 1) on conflict (k) do update set v = excluded.w"},
	{Src: "insert into t (k, n) values (1, 1) on conflict (k) do update set v = excluded.s * 2"},
	{Src: "insert into t (k, n) values (1, 1) on conflict (k) do update set v = 1 where excluded.s = 2"},
	{Src: "insert into t (k, n) values (1, 1) on conflict (k) do update set s = lower(excluded.s)"},
	// Text of both rows, with NULL, and its refusals, as in an update.
	{Src: "insert into t (k, s, n) values (2, 'z', 1) on conflict (k) do update set s = s || excluded.s returning s"},
	{Src: "insert into t (k, n) values (3, 1) on conflict (k) do update set s = lower(excluded.s) || hex(b) where s is null returning s"},
	{Src: "insert into t (k, s, b, n) values (?, ?, ?, 1) on conflict (k) do update set s = 'm_' || lower(hex(excluded.b)) where excluded.s || '' = ? and lower(s) = s returning s", Args: []any{int64(2), "q", []byte{0xab}, "q"}},
	{Src: "insert into t (k, s, b, n) values (?, ?, ?, 1) on conflict (k) do update set s = 'm_' || lower(hex(excluded.b)) returning s", Args: []any{int64(10), "q", []byte{0xab}}},
	{Src: "insert into t (k, n) values (2, 1) on conflict (k) do update set v = lower(excluded.s)"},
	{Src: "insert into t (k, n) values (9, 1) on conflict (k) do update set s = excluded.v || 'a'"},
	{Src: "insert into t (k, n) values (2, 1) on conflict (k) do update set s = 'a' where lower(excluded.s) = 1"},
	{Src: "insert into t (k, n) values (2, 1) on conflict (k) do update set s = ? || s", Args: []any{int64(1)}},
	{Src: "insert into t (k, n) values (2, 1) on conflict (k) do update set s = 'a' where hex(?) = s", Args: []any{1.5}},
	// Evaluation errors, of a constant and on the row of the conflict, and none where the rule
	// evaluates nothing.
	{Src: "insert into t (k, n) values (9, 1) on conflict (k) do update set v = 9223372036854775807 + 1"},
	// A constant is computed before the proposed row is checked, also of a row that SQLite refuses.
	{Src: "insert into t (k) values (1) on conflict (k) do update set v = 9223372036854775807 + 1, w = w * 2.0"},
	{Src: "insert into t (k, n, v) values (1, 1, 'x') on conflict (k) do update set v = 9223372036854775807 + 1"},
	{Src: "insert into t (k, n, v) values (1, 1, 9223372036854775807) on conflict (k) do update set v = excluded.v + v"},
	{Src: "insert into t (k, n, v) values (8, 1, 9223372036854775807) on conflict (k) do update set v = excluded.v + v returning *"},
	{Src: "insert into t (k, n, v) values (1, 1, 0) on conflict (k) do update set v = 1 where v / excluded.v = 1"},
	{Src: "insert into t (k, n, v) values (1, 1, 0) on conflict (k) do update set v = 1 where v = 99 and v / excluded.v = 1"},
	{Src: "insert into t (k, n, w) values (1, 1, 1e308) on conflict (k) do update set w = excluded.w * 10.0 where excluded.w > 0.0"},
	// Errors of SQLite.
	{Src: "insert into t (k, n) values (1, 1) on conflict (v) do nothing"},
	{Src: "insert into t (k, n) values (1, 1) on conflict (k) do update set v = excluded.zz"},
	{Src: "insert into t (k, n) values (1, 1) on conflict (k) do update set s = lower(excluded.zz) || yy"},
	{Src: "insert into t (k, n) values (1, 1) on conflict (k) do update set s = 'a' where hex(excluded.zz) = s and yy is null"},
	{Src: "insert into t (k) values (1) on conflict (k) do nothing"},
	{Src: "insert into t (k, n) values (1, 1) on conflict (k) do update set n = null"},
	// In a transaction, which a roll back takes back, and in a read-only one.
	{Src: "begin"},
	{Src: "insert into t (k, n) values (1, 1) on conflict (k) do update set n = 100 returning n"},
	{Src: "insert into t (k, n) values (20, 1) on conflict (k) do nothing"},
	{Src: "insert into t (k, n) values (1, 1) on conflict (k) do update set n = null"},
	{Src: "rollback"},
	{Src: "begin read only"},
	{Src: "insert into t (k, n) values (1, 1) on conflict (k) do nothing"},
	{Src: "insert into t (k, n) values (1, 1) on conflict (k) do update set v = excluded.s"},
	{Src: "insert into t (k, n) values (1, 1) on conflict (k) do update set s = s || excluded.s where lower(s) = ?", Args: []any{int64(1)}},
	{Src: "insert into t (k, n) values (1, 1) on conflict (zz) do nothing"},
	{Src: "rollback"},
	{Src: "begin"},
	{Src: "insert into t (k, n) values (1, 1) on conflict (k) do update set n = 200"},
	{Src: "commit"},
}

func TestPair_upsert(t *testing.T) {
	t.Run("should give SQLite's answer, a refusal of s4ql's rules, or a justified error, for each case, on the core and in memory", func(t *testing.T) {
		for _, memory := range []bool{false, true} {
			i := newInstance(t, engine.Options{})
			if memory {
				i = newMemoryInstance(t)
			}
			y := tally{}
			p := newPair(t, i, y)
			for _, src := range upsertSetUp {
				is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
			}
			var log []string
			for _, c := range upsertCases {
				log = append(log, c.Src)
				if p.runTxCommand(c.Src) {
					continue
				}
				s, _ := stmt.Check(c.Src)
				c.Query = s.(*stmt.Insert).Returning.Present()
				if failure := p.step(c); failure != "" {
					t.Fatalf("after\n%v\n%v", strings.Join(log[:len(log)-1], "\n"), failure)
				}
			}
			want := p.o.state(t)
			is.Equal(t, want, i.state())
			is.Equal(t, want, p.other.state())
			for _, kind := range []string{"excused: " + excusedUpsertType, "excused: " + excusedEvaluation, comparedWithSQLite} {
				is.True(t, y[kind] > 0, kind)
			}
		}
	})

	t.Run("should count what an upsert reaches by whether its row meets a row, its action, and its outcome, and what DO UPDATE uses only where it runs", func(t *testing.T) {
		tests := []struct {
			src        string
			want, none []string
		}{
			{
				src:  "insert into t (k, v, n) values (1, 11, 5) on conflict (k) do update set s = lower(excluded.s)",
				want: []string{"upsert do update on a conflict ok", "upsert on a conflict ok", "upsert with excluded.c in DO UPDATE ok", "upsert with text in DO UPDATE ok"},
			},
			{
				src:  "insert into t (k, v, n) values (9, 11, 5) on conflict (k) do update set v = excluded.v + 1",
				want: []string{"upsert do update without a conflict ok", "upsert without a conflict ok"},
				none: []string{"upsert with arithmetic in DO UPDATE ok", "upsert with excluded.c in DO UPDATE ok"},
			},
			{
				src:  "insert into t (k, v, n) values (2, 21, 5) on conflict (k) do update set v = excluded.v where v = excluded.v",
				want: []string{"upsert do update with WHERE on a conflict ok", "upsert do update on a conflict whose WHERE is false"},
			},
			{
				src:  "insert into t (k, v, n) values (3, 1, 5) on conflict (k) do update set v = excluded.s",
				want: []string{"upsert do update on a conflict refused for DO UPDATE", "upsert with excluded.c in DO UPDATE refused for DO UPDATE"},
			},
			{
				// The row is refused by its type before its NULL for n, with DO UPDATE.
				src:  "insert into t (k, v, n) values (1, 'x', null) on conflict (k) do update set v = excluded.v",
				want: []string{"upsert do update whose row SQLite refuses refused for the proposed row"},
				none: []string{"upsert whose row SQLite refuses refused for DO UPDATE"},
			},
			{
				src:  "insert into t (k, v, n) values (2, 5, 5) on conflict (k) do nothing returning k",
				want: []string{"upsert do nothing on a conflict ok", "upsert with RETURNING on a conflict ok", "upsert with RETURNING that gives no row"},
			},
		}
		for _, test := range tests {
			y := tally{}
			p := newPair(t, newInstance(t, engine.Options{}), y)
			for _, src := range upsertSetUp {
				is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
			}
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			is.Equal(t, "", p.step(stmttest.Call{Src: test.src, Supported: true, Query: s.(*stmt.Insert).Returning.Present()}), test.src)
			for _, kind := range test.want {
				is.Equal(t, 1, y["reached: "+kind], fmt.Sprint(test.src, ": ", kind, " in ", y))
			}
			for _, kind := range test.none {
				is.Equal(t, 0, y["reached: "+kind], fmt.Sprint(test.src, ": ", kind))
			}
		}
	})

	t.Run("should require the rules' error of a text of DO UPDATE longer than the length limit, with a conflict and without one, and give SQLite's answer for a text with a column", func(t *testing.T) {
		const limit = 1000
		x, y := strings.Repeat("x", 600), strings.Repeat("y", 600)
		y2 := tally{}
		p := newPair(t, newInstanceLimited(t, engine.Options{}, nil, limit), y2)
		for _, src := range []string{"create table q (id text primary key, a text, b text) strict, without rowid", "create index q_b on q (b)", "insert into q values ('1', 'x', 'y')"} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		// Each clause, and whether a part without a column of it fails, which the rules compute before
		// the insert, whether or not a row has the key: the engine must fail with the rules' error, also
		// where SQLite computes a constant or a part with a call on the row of the conflict and inserts
		// the row without one, so that the pair runs no such call in SQLite. A text with a column is
		// compared with SQLite.
		for _, key := range []string{"1", "9"} {
			for _, clause := range []struct {
				c    stmttest.Call
				part bool
			}{
				{stmttest.Call{Src: "insert into q (id, a) values (?, 'p') on conflict (id) do update set a = ? || ? || a", Args: []any{key, x, y}}, true},
				{stmttest.Call{Src: "insert into q (id, a) values (?, 'p') on conflict (id) do update set a = 'q' where excluded.a = ? || ?", Args: []any{key, x, y}}, true},
				{stmttest.Call{Src: "insert into q (id, a) values (?, 'p') on conflict (id) do update set a = lower(? || ?)", Args: []any{key, x, y}}, true},
				{stmttest.Call{Src: "insert into q (id, a) values (?, 'p') on conflict (id) do update set a = 'q' where b = lower(? || ?)", Args: []any{key, x, y}}, true},
				{stmttest.Call{Src: "insert into q (id, a) values (?, 'p') on conflict (id) do update set a = 'q' where id = lower(? || ?)", Args: []any{key, x, y}}, true},
				{stmttest.Call{Src: "insert into q (id, a) values (?, 'p') on conflict (id) do update set a = 'q' where ? || ? || a = 'x'", Args: []any{key, x, y}}, true},
				{stmttest.Call{Src: "insert into q (id, a) values (?, 'p') on conflict (id) do update set a = 'q' where lower(? || ?) || a = 'x'", Args: []any{key, x, y}}, true},
				{stmttest.Call{Src: "insert into q (id, a, b) values (?, 'p', ?) on conflict (id) do update set a = excluded.b || excluded.b", Args: []any{key, x}}, false},
				{stmttest.Call{Src: "insert into q (id, a) values (?, 'p') on conflict (id) do update set a = excluded.a || ? returning *", Args: []any{key, x}}, false},
			} {
				c := clause.c
				c.Query = strings.Contains(c.Src, "returning")
				before := y2["excused: "+excusedUpsertPart]
				is.Equal(t, "", p.step(c), c.Src)
				is.Equal(t, clause.part, y2["excused: "+excusedUpsertPart] == before+1, c.Src)
				is.Equal(t, "", p.step(stmttest.Call{Src: "delete from q where id = '9'"}))
			}
		}
		for kind := range y2 {
			is.True(t, kind == "excused: "+excusedUpsertPart || !strings.HasPrefix(kind, "excused: "), kind)
		}
		is.Equal(t, 3+2*9+2*2, y2[comparedWithSQLite])

		// A literal longer than the limit inside a call, which the engine refuses when it binds it, where
		// SQLite computes it with the call: the rule of the pair takes the refusal, of an upsert with a
		// conflict and without one, and of an update, and only the refusal.
		long := strings.Repeat("z", limit+1)
		for _, src := range []string{
			"insert into q (id, a) values ('1', 'p') on conflict (id) do update set a = lower('" + long + "')",
			"insert into q (id, a) values ('9', 'p') on conflict (id) do update set a = lower('" + long + "')",
			"insert into q (id, a) values ('9', 'p') on conflict (id) do update set a = 'q' where a = lower('" + long + "')",
			"update q set a = lower('" + long + "') where id = 'nosuch'",
		} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src}), src)
			s, err := stmt.Check(src)
			is.NotError(t, err)
			excuse, failure := p.checkLength(stmttest.Call{Src: src}, answer{})
			is.Equal(t, "", excuse+failure, src)
			_, ok := s.(*stmt.Update)
			is.Equal(t, 1, y2["excused: "+map[bool]string{false: excusedLong, true: excusedLongChange}[ok]], src)
			delete(y2, "excused: "+excusedLong)
			delete(y2, "excused: "+excusedLongChange)
		}
	})

	t.Run("should keep SQLite's count of changes in sync with the engine after an excused too-long part of DO UPDATE", func(t *testing.T) {
		const limit = 1000
		x, y := strings.Repeat("x", 600), strings.Repeat("y", 600)
		counts := tally{}
		p := newPair(t, newInstanceLimited(t, engine.Options{}, nil, limit), counts)
		for _, src := range []string{
			"create table q (id text primary key, a text, b text) strict, without rowid",
			"insert into q values ('1', 'x', 'y')",
		} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		is.Equal(t, int64(1), p.i.changes)

		// With a conflict, via Exec: the too-long part of DO UPDATE is excused and sets changes to 0,
		// so an immediate SELECT and a following error see matching counts of changes.
		c := stmttest.Call{
			Src:  "insert into q (id, a) values ('1', 'p') on conflict (id) do update set a = ? || ? || a",
			Args: []any{x, y},
		}
		is.Equal(t, "", p.step(c), c.Src)
		is.Equal(t, 1, counts["excused: "+excusedUpsertPart])
		is.Equal(t, int64(0), p.i.changes)
		is.Equal(t, "", p.step(stmttest.Call{Src: "select * from q order by id", Query: true, Supported: true}))
		is.Equal(t, int64(0), p.prev)
		changes, rowid := p.o.changes(t)
		is.Equal(t, int64(0), changes)
		is.Equal(t, int64(0), rowid)
		is.Equal(t, "", p.step(stmttest.Call{Src: "select * from nosuch", Query: true, Supported: true}))

		// Without a conflict, via Query (RETURNING): inserting a row first leaves changes at 1, and an
		// immediate SELECT after the excused upsert sees matching counts of changes.
		is.Equal(t, "", p.step(stmttest.Call{Src: "insert into q values ('2', 'x', 'y')", Supported: true}))
		is.Equal(t, int64(1), p.i.changes)
		c = stmttest.Call{
			Src:   "insert into q (id, a) values ('9', 'p') on conflict (id) do update set a = lower(? || ?) returning *",
			Args:  []any{x, y},
			Query: true,
		}
		is.Equal(t, "", p.step(c), c.Src)
		is.Equal(t, 2, counts["excused: "+excusedUpsertPart])
		is.Equal(t, int64(0), p.i.changes)
		is.Equal(t, "", p.step(stmttest.Call{Src: "select * from q order by id", Query: true, Supported: true}))
		is.Equal(t, int64(0), p.prev)
		changes, rowid = p.o.changes(t)
		is.Equal(t, int64(0), changes)
		is.Equal(t, int64(0), rowid)
		is.Equal(t, p.o.state(t), p.i.state())
	})

	t.Run("should fail a refusal that is none of the rules', a refusal that was due and not given, and an evaluation error that SQLite does not justify", func(t *testing.T) {
		i := newMemoryInstance(t)
		p := newPair(t, i, tally{})
		for _, src := range upsertSetUp {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		// check runs checkUpsert of the call of src with the arguments, whose answer of the engine is got,
		// and requires that it fails where fails, and that it decides the call.
		check := func(src string, args []any, got answer, fails bool) {
			t.Helper()
			s, err := stmt.Check(src)
			is.NotError(t, err, src)
			excuse, failure := p.checkUpsert(stmttest.Call{Src: src, Args: args}, s.(*stmt.Insert), oracleArgs(args), got)
			is.Equal(t, fails, failure != "", fmt.Sprint(src, " with the arguments ", args, " and the answer ", got, " ", got.message, ": ", failure))
			if !fails && got.err != "" {
				is.True(t, excuse != "", src)
			}
		}
		const refused = "insert into t (k, n) values (1, 1) on conflict (k) do update set v = excluded.w"
		refusal := i.execValues(refused, nil)
		is.Equal(t, "s4ql: not supported: the column excluded.w of type REAL for the column t.v of type INT", refusal.message)
		check(refused, nil, refusal, false)

		// A refusal that is none of the rules', of a statement that the rules refuse, and of one that
		// they take.
		check(refused, nil, answer{err: "not supported", message: "s4ql: not supported: the column excluded.s of type TEXT for the column t.v of type INT"}, true)
		check("insert into t (k, n) values (1, 1) on conflict (k) do update set v = excluded.v", nil, refusal, true)

		// No error where a refusal was due, also where the table has no row of the key.
		check(refused, nil, answer{}, true)
		check("insert into t (k, n) values (9, 1) on conflict (k) do update set v = excluded.w", nil, answer{}, true)
		check("insert into t (k, n, v) values (9, 1, 'x') on conflict (k) do nothing", nil, answer{}, true)

		// An evaluation error of an expression with a column, which SQLite justifies on the row of the
		// conflict and not for another value or where the table has no row of the key, and of a constant.
		const onRow = "insert into t (k, v, n) values (?, ?, 1) on conflict (k) do update set v = excluded.v + v"
		overflow := i.execValues(onRow, values([]any{int64(1), int64(math.MaxInt64)}))
		is.Equal(t, "s4ql: integer overflow in + (at offset 75)", overflow.message)
		check(onRow, []any{int64(1), int64(math.MaxInt64)}, overflow, false)
		check(onRow, []any{int64(1), int64(1)}, overflow, true)
		check(onRow, []any{int64(9), int64(math.MaxInt64)}, overflow, true)
		const constant = "insert into t (k, v, n) values (9, 1, 1) on conflict (k) do update set v = ? + 1"
		overflow = i.execValues(constant, values([]any{int64(math.MaxInt64)}))
		is.Equal(t, evaluationError, overflow.err)
		check(constant, []any{int64(math.MaxInt64)}, overflow, false)
		check(constant, []any{int64(1)}, overflow, true)

		// An evaluation error of a part without a column of an expression with a column, which the rule
		// computes before the insert: justified also where the table has no row of the key, and behind a
		// condition of WHERE that is false for the row of the conflict, and due wherever SQLite shows the
		// quirk of the part.
		const part = "insert into t (k, v, n) values (?, 1, 1) on conflict (k) do update set v = (2 / ?) + excluded.v"
		division := i.execValues(part, values([]any{int64(9), int64(0)}))
		is.Equal(t, "s4ql: division by zero in / (at offset 76)", division.message)
		check(part, []any{int64(9), int64(0)}, division, false)
		check(part, []any{int64(1), int64(0)}, division, false)
		check(part, []any{int64(9), int64(1)}, division, true)
		check(part, []any{int64(9), int64(0)}, answer{}, true)
		const guarded = "insert into t (k, n) values (1, 1) on conflict (k) do update set v = 1 where v = 99 and (2 / ?) + v = 1"
		division = i.execValues(guarded, values([]any{int64(0)}))
		is.Equal(t, evaluationError, division.err)
		check(guarded, []any{int64(0)}, division, false)
		check(guarded, []any{int64(0)}, answer{}, true)

		// No error where an evaluation error was due.
		check(onRow, []any{int64(1), int64(math.MaxInt64)}, answer{}, true)

		// An evaluation error in a read-only transaction, which computes nothing.
		p.readOnly = true
		check(onRow, []any{int64(1), int64(math.MaxInt64)}, i.execValues(onRow, values([]any{int64(1), int64(math.MaxInt64)})), true)
		p.readOnly = false

		// Text, by the rules of text in an update: a refusal that the rules give is taken, one that they
		// do not give is not, and a success where a refusal of the class of text, or of a number inside
		// it, was due fails, also where the table has no row of the key.
		const text = "insert into t (k, n) values (1, 1) on conflict (k) do update set v = lower(excluded.s)"
		refusal = i.execValues(text, nil)
		is.Equal(t, "s4ql: not supported: an expression of type text for the column t.v of type INT", refusal.message)
		check(text, nil, refusal, false)
		check(text, nil, answer{err: "not supported", message: "s4ql: not supported: column of type TEXT in a call of lower (at offset 75)"}, true)
		check(text, nil, answer{}, true)
		check("insert into t (k, n) values (9, 1) on conflict (k) do update set v = lower(excluded.s)", nil, answer{}, true)
		const inside = "insert into t (k, n) values (9, 1) on conflict (k) do update set s = 'a' where excluded.v || s = 'b'"
		refusal = i.execValues(inside, nil)
		is.Equal(t, "s4ql: not supported: column of type INT in a concatenation (at offset 79)", refusal.message)
		check(inside, nil, refusal, false)
		check(inside, nil, answer{}, true)
		check("insert into t (k, n) values (1, 1) on conflict (k) do update set s = s || ?", []any{int64(1)}, answer{}, true)
		check("insert into t (k, n) values (1, 1) on conflict (k) do update set s = s || ?", []any{"a"}, refusal, true)
		check("insert into t (k, n) values (1, 1) on conflict (k) do update set s = s || ?", []any{"a"}, answer{}, false)
	})

	t.Run("should fail NOT NULL constraint failed when a per-row evaluation error was due, and accept it otherwise", func(t *testing.T) {
		i := newMemoryInstance(t)
		p := newPair(t, i, tally{})
		for _, src := range upsertSetUp {
			is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}), src)
		}
		notNull := answer{err: "19/1299: NOT NULL constraint failed: t.n", message: "NOT NULL constraint failed: t.n"}
		tests := []struct {
			name     string
			src      string
			readOnly bool
			fails    bool
		}{
			{
				name:  "SET assigns NULL to NOT NULL column alongside a failing per-row expression",
				src:   "insert into t (k, n, v) values (1, 1, 0) on conflict (k) do update set n = null, v = 1 / excluded.v",
				fails: true,
			},
			{
				name:  "SET assigns a failing per-row expression directly to a NOT NULL column",
				src:   "insert into t (k, n, v) values (1, 1, 0) on conflict (k) do update set n = 1 / excluded.v",
				fails: true,
			},
			{
				name:  "WHERE has a failing per-row expression before SET",
				src:   "insert into t (k, n, v) values (1, 1, 0) on conflict (k) do update set n = null where v / excluded.v = 1",
				fails: true,
			},
			{
				name:  "SET has no failing per-row expression",
				src:   "insert into t (k, n, v) values (1, 1, 2) on conflict (k) do update set n = null, v = 1 / excluded.v",
				fails: false,
			},
			{
				name:  "proposed row gives explicit NULL to a NOT NULL column",
				src:   "insert into t (k, n, v) values (1, null, 0) on conflict (k) do update set v = 1 / excluded.v",
				fails: false,
			},
			{
				name:  "proposed row omits a NOT NULL column",
				src:   "insert into t (k, v) values (1, 0) on conflict (k) do update set v = 1 / excluded.v",
				fails: false,
			},
			{
				name:  "WHERE is false so SET does not run",
				src:   "insert into t (k, n, v) values (1, 1, 0) on conflict (k) do update set n = null, v = 1 / excluded.v where v = 99",
				fails: false,
			},
			{
				name:  "earlier WHERE condition is false before a failing WHERE expression",
				src:   "insert into t (k, n, v) values (1, 1, 0) on conflict (k) do update set n = null where v = 99 and v / excluded.v = 1",
				fails: false,
			},
			{
				name:  "no conflict so DO UPDATE does not run",
				src:   "insert into t (k, n, v) values (9, 1, 0) on conflict (k) do update set n = null, v = 1 / excluded.v",
				fails: false,
			},
			{
				name:     "read-only transaction does not probe DO UPDATE",
				src:      "insert into t (k, n, v) values (1, 1, 0) on conflict (k) do update set n = null, v = 1 / excluded.v",
				readOnly: true,
				fails:    false,
			},
		}
		for _, test := range tests {
			t.Run(test.name, func(t *testing.T) {
				s, err := stmt.Check(test.src)
				is.NotError(t, err, test.src)
				p.readOnly = test.readOnly
				defer func() { p.readOnly = false }()
				excuse, failure := p.checkUpsert(stmttest.Call{Src: test.src}, s.(*stmt.Insert), nil, notNull)
				is.Equal(t, "", excuse, test.src)
				is.Equal(t, test.fails, failure != "", fmt.Sprint(test.src, ": ", failure))
			})
		}
	})
}
