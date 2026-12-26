package stmttest_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// planValues of the insert src with args on the table t, which has the row 1, 10, 'a'.
func planValues(t *testing.T, limit int, src string, args ...any) *stmttest.ValuesPlan {
	t.Helper()
	query := walkQuery(t, "create table t (k int primary key, n int not null default (2 * 3), s text) strict, without rowid", "insert into t values (1, 10, 'a')")
	s, err := stmt.Check(src)
	is.NotError(t, err)
	columns := []stmttest.TableColumn{
		{Name: "k", Type: "INT", PrimaryKey: true},
		{Name: "n", Type: "INT", Default: "2 * 3"},
		{Name: "s", Type: "TEXT", Nullable: true},
	}
	// The savepoints that are open, for a value that is too big: SQLite then rolls the transaction back for a
	// statement of one row, which is as the first savepoint found it.
	var open []string
	plan, err := stmttest.PlanValues(src, s.(*stmt.Insert), args, "t", columns, limit, query, func(src string, args []any) ([]string, int64, string) {
		if strings.HasPrefix(src, "savepoint ") {
			open = append(open, src)
		} else if strings.HasPrefix(src, "release ") {
			open = open[:len(open)-1]
		}
		rows, err := query(src, args)
		if err != nil && strings.Contains(err.Error(), "string or blob too big") {
			if _, err := query("begin", nil); err == nil {
				for _, sql := range append([]string{"commit"}, open...) {
					_, err := query(sql, nil)
					is.NotError(t, err)
				}
			}
		}
		if err != nil {
			return nil, 0, err.Error()
		}
		n, err := query("select changes()", nil)
		is.NotError(t, err)
		changes, err := strconv.ParseInt(n[0], 10, 64)
		is.NotError(t, err)
		return rows, changes, ""
	})
	is.NotError(t, err)
	rows, err := query("select k, n from t", nil)
	is.NotError(t, err)
	is.EqualSlice(t, []string{"1,10"}, rows)
	return plan
}

func TestPlanValues(t *testing.T) {
	const doUpdate = " on conflict (k) do update set n = excluded.n / (n - 10), s = excluded.s"
	tests := []struct {
		name, src string
		args      []any
		limit     int
		// right is an answer that the plan takes, and wrong are answers that it does not.
		right string
		wrong []string
		// failed is the row that the event names, and rows are those of RETURNING.
		failed int
		rows   []string
	}{
		{name: "should give the rows of the values that SQLite computes", src: "insert into t (k, n) values (1 + ?, -?), (3, 4) returning k, n", args: []any{int64(1), int64(5)},
			wrong: []string{"s4ql: integer overflow in + (at offset 32)", "s4ql: not supported: argument 1 in arithmetic, which is text (at offset 32)"}, rows: []string{"2,-5", "3,4"}},
		{name: "should give the evaluation error of a later row after the rows before it", src: "insert into t (k, n) values (2, 1), (3, 1 / ?)", args: []any{int64(0)},
			right: "s4ql: division by zero in / (at offset 40)", wrong: []string{"", "s4ql: division by zero in / (at offset 42)", "s4ql: integer overflow in / (at offset 40)", "sqlite: UNIQUE constraint failed: t.k (code 1555)"}, failed: 2},
		{name: "should give the error of a constraint of an earlier row first", src: "insert into t (k, n) values (0 + 1, 1), (3, 1 / ?)", args: []any{int64(0)},
			right: "sqlite: UNIQUE constraint failed: t.k (code 1555)", wrong: []string{"", "s4ql: division by zero in / (at offset 44)"}, failed: 1},
		{name: "should give the expressions of every row first with RETURNING", src: "insert into t (k, n) values (0 + 1, 1), (3, 1 / ?) returning k", args: []any{int64(0)},
			right: "s4ql: division by zero in / (at offset 44)", wrong: []string{"", "sqlite: UNIQUE constraint failed: t.k (code 1555)"}, failed: 2},
		{name: "should refuse an operand of another type before an evaluation error of the same row", src: "insert into t (k, n) values (1 / ?, 1 + ?)", args: []any{int64(0), "a"},
			right: "s4ql: not supported: argument 2 in arithmetic, which is text (at offset 40)", wrong: []string{"", "s4ql: division by zero in / (at offset 29)"}},
		{name: "should take the operators of DO UPDATE on the value of excluded", src: "insert into t (k, n) values (0 + 1, 1)" + doUpdate,
			right: "s4ql: division by zero in / (at offset 73)", wrong: []string{"", "s4ql: division by zero in / (at offset 71)"}, failed: 1},
		{name: "should give NULL and not the default for an expression that is NULL", src: "insert into t (k, n) values (2, ? + 1)", args: []any{nil},
			right: "sqlite: NOT NULL constraint failed: t.n (code 1299)", wrong: []string{""}, failed: 1},
		{name: "should give a text that is longer than the limit", src: "insert into t (k, s) values (2, ? || ?)", args: []any{strings.Repeat("a", 60), strings.Repeat("a", 60)}, limit: 100,
			right: "sqlite: string or blob too big (code 18)", wrong: []string{"", "sqlite: UNIQUE constraint failed: t.k (code 1555)"}, failed: 1},
		{name: "should give a text that is longer than SQLite's own limit", src: "insert into t (k, s) values (2, hex(randomblob(1000000001)))",
			right: "sqlite: string or blob too big (code 18)", wrong: []string{""}, failed: 1},
		{name: "should give no row for one that DO NOTHING passes over", src: "insert into t (k, n) values (0 + 1, 1) on conflict (k) do nothing returning k"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			plan := planValues(t, test.limit, test.src, test.args...)
			is.Equal(t, "", plan.Judge(stmttest.ValuesAnswer{Err: test.right, Rows: test.rows, Read: true}))
			is.Equal(t, test.right == "", plan.Succeeds())
			is.Equal(t, test.failed, plan.Failed)
			for _, wrong := range test.wrong {
				is.True(t, plan.Judge(stmttest.ValuesAnswer{Err: wrong, Rows: test.rows, Read: true}) != "", wrong)
			}
		})
	}
}

func TestValuesPlan_Judge(t *testing.T) {
	t.Run("should refuse other rows, another count of changes, and another event", func(t *testing.T) {
		plan := planValues(t, 0, "insert into t (k, n) values (1 + 1, 5), (0 + 1, 6) on conflict (k) do update set n = excluded.n returning k, n")
		event := func(rows, failed, updated string) map[string]string {
			return map[string]string{"statement.insert.rows": rows, "statement.insert.failed_row": failed, "statement.insert.updated": updated}
		}
		backward := true
		right := stmttest.ValuesAnswer{Rows: []string{"2,5", "1,6"}, Read: true, Changes: new(int64(2)), Event: event("2", "", "1")}
		is.Equal(t, "", plan.Judge(right))
		reversed := right
		reversed.Rows, reversed.Backward = []string{"1,6", "2,5"}, &backward
		is.Equal(t, "", plan.Judge(reversed))
		for name, change := range map[string]func(a *stmttest.ValuesAnswer){
			"the rows in another order": func(a *stmttest.ValuesAnswer) { a.Rows = []string{"1,6", "2,5"} },
			"another value":             func(a *stmttest.ValuesAnswer) { a.Rows = []string{"2,5", "1,5"} },
			"a row too few":             func(a *stmttest.ValuesAnswer) { a.Rows = []string{"2,5"} },
			"no row":                    func(a *stmttest.ValuesAnswer) { a.Rows = nil },
			"another count":             func(a *stmttest.ValuesAnswer) { a.Changes = new(int64(1)) },
			"another number of rows":    func(a *stmttest.ValuesAnswer) { a.Event = event("1", "", "1") },
			"a row that failed":         func(a *stmttest.ValuesAnswer) { a.Event = event("2", "2", "1") },
			"no row updated":            func(a *stmttest.ValuesAnswer) { a.Event = event("2", "", "0") },
		} {
			wrong := right
			change(&wrong)
			is.True(t, plan.Judge(wrong) != "", name)
		}
	})

	t.Run("should refuse a row of RETURNING where the insert writes none", func(t *testing.T) {
		plan := planValues(t, 0, "insert into t (k, n) values (0 + 1, 1) on conflict (k) do nothing returning k")
		is.Equal(t, "", plan.Judge(stmttest.ValuesAnswer{Read: true}))
		is.True(t, plan.Judge(stmttest.ValuesAnswer{Read: true, Rows: []string{"1"}}) != "")
		is.Equal(t, "", plan.Judge(stmttest.ValuesAnswer{Rows: []string{"1"}}))
	})
}

func TestValuesPlan_Kinds(t *testing.T) {
	t.Run("should count the shape and the outcome, what each expression computes, and what the rows met", func(t *testing.T) {
		kinds := func(src string, args ...any) map[string]int {
			got := map[string]int{}
			planValues(t, 0, src, args...).Kinds(func(kind string) { got[kind]++ })
			return got
		}
		for _, test := range []struct {
			src   string
			args  []any
			kinds []string
		}{
			{"insert into t (k, s) values (1 + ?, lower('A') || current_date), (1 + 1, hex(randomblob(2))), (7, 'a') on conflict (k) do update set s = excluded.s", []any{int64(1)},
				[]string{"do update of several rows: ok", "computed: +", "computed: a parameter in an expression", "computed: lower", "computed: ||", "computed: the current time", "computed: hex", "computed: randomblob",
					"computed key", "a row without an expression beside one with one", "a row that meets an earlier row of its statement", "excluded.c of a computed value"}},
			{"insert into t (k, s) values (2, lower(?))", []any{nil}, []string{"insert of one row: ok", "NULL of an expression for a column without a default"}},
			{"insert into t (k, n) values (2, 1), (3, 1 / ?)", []any{int64(0)}, []string{"insert of several rows: evaluation error", "a later row fails: evaluation error", "evaluation error: division by zero"}},
			{"insert into t (k, n) values (0 + 1, 1), (3, 1)", nil, []string{"insert of several rows: UNIQUE constraint failed", "the first row fails: UNIQUE constraint failed"}},
			{"insert into t (k, n) values (0 + 2, null) returning k", nil, []string{"insert with RETURNING of one row: NOT NULL constraint failed"}},
			{"insert into t (k, n) values (1 + ?, 1) on conflict (k) do nothing", []any{"a"}, []string{"do nothing of one row: refused"}},
			{"insert into t (k, n) values (2, 1 + 1), (0 + 1, 4) on conflict (k) do update set n = excluded.n", nil, []string{"do update of several rows: ok"}},
		} {
			got := kinds(test.src, test.args...)
			is.Equal(t, slices.Contains(test.kinds, "excluded.c of a computed value"), got["excluded.c of a computed value"] > 0, test.src)
			for _, kind := range test.kinds {
				is.True(t, got[kind] > 0, test.src, kind)
			}
		}
	})
}

func TestValuesPlan_Draws(t *testing.T) {
	t.Run("should count each call of randomblob in each row, and give none for a refused insert", func(t *testing.T) {
		n, known := planValues(t, 0, "insert into t (k, s) values (2, hex(randomblob(2)) || hex(randomblob(2))), (3, hex(randomblob(2)))").Draws()
		is.True(t, known)
		is.Equal(t, 3, n)
		n, known = planValues(t, 0, "insert into t (k, s) values (2, hex(randomblob(2)) || ?)", int64(1)).Draws()
		is.True(t, known)
		is.Equal(t, 0, n)
		_, known = planValues(t, 0, "insert into t (k, s) values (1, hex(randomblob(2)))").Draws()
		is.True(t, !known)
		_, known = planValues(t, 0, "insert into t (k, s) values (0 + 1, 'x') on conflict (k) do update set s = excluded.s where s in (hex(randomblob(1)))").Draws()
		is.True(t, !known)
		_, known = planValues(t, 0, "insert into t (k, s) values (0 + 1, 'x') on conflict (k) do update set s = excluded.s where hex(randomblob(1)) in ('00')").Draws()
		is.True(t, !known)
	})
}
