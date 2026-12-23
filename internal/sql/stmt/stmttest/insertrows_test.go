package stmttest_test

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// insertRows of the text src with args.
func insertRows(t *testing.T, src string, args ...any) []stmttest.InsertRow {
	t.Helper()
	s, err := stmt.Check(src)
	is.NotError(t, err)
	rows, err := stmttest.InsertRows(s.(*stmt.Insert), src, args)
	is.NotError(t, err)
	return rows
}

func TestInsertRows(t *testing.T) {
	t.Run("should give the insert of each row with its arguments and those behind the values", func(t *testing.T) {
		src := "insert into t (k, n) values (?, 1), /* c */ (2, ?) , (?, ?) on conflict (k) do update set n = ? where n > ? returning *"
		rows := insertRows(t, src, 10, 20, 30, 31, 40, 50)
		tail := " on conflict (k) do update set n = ? where n > ? returning *"
		is.Equal(t, 3, len(rows))
		for i, want := range []struct {
			values string
			args   []any
			twice  []any
		}{
			{"?, 1", []any{10, 40, 50}, []any{10, 10, 40, 50}},
			{"2, ?", []any{20, 40, 50}, []any{20, 20, 40, 50}},
			{"?, ?", []any{30, 31, 40, 50}, []any{30, 31, 30, 31, 40, 50}},
		} {
			r := rows[i]
			is.Equal(t, "insert into t (k, n) values ("+want.values+")"+tail, r.Src)
			is.Equal(t, "insert into t (k, n) values ("+want.values+"),("+want.values+")"+tail, r.Twice)
			is.EqualSlice(t, want.args, r.Args)
			is.EqualSlice(t, want.twice, r.TwiceArgs)
			is.Equal(t, strings.Index(src, "returning")+r.Shift, strings.Index(r.Src, "returning"))
			is.True(t, r.S.More == nil)
		}
	})
}

func TestWalkInsert(t *testing.T) {
	const table = "create table t (k int primary key, n int not null) strict, without rowid"
	const doNothing, doUpdate = " on conflict (k) do nothing", " on conflict (k) do update set n = n + excluded.n where excluded.n > 0"
	tests := []struct {
		name, src string
		stop      func(r stmttest.InsertRow) (bool, string)
		rows      string
		walk      stmttest.InsertWalk
	}{
		{name: "should give every row", src: "insert into t values (2, 2), (3, 3) returning k", rows: "2 3", walk: stmttest.InsertWalk{Changes: 2}},
		{name: "should fail on a row that meets an earlier one", src: "insert into t values (2, 2), (3, 3), (2, 4) returning k",
			walk: stmttest.InsertWalk{Failed: 3, Err: "sqlite: UNIQUE constraint failed: t.k (code 1555)", Met: 1}},
		{name: "should fail on the first row that fails", src: "insert into t values (2, null), (1, 3)", walk: stmttest.InsertWalk{Failed: 1, Err: "sqlite: NOT NULL constraint failed: t.n (code 1299)"}},
		{name: "should leave out the rows of a key of the table and of an earlier row", src: "insert into t values (1, 1), (2, 2), (2, 3)" + doNothing + " returning n", rows: "2",
			walk: stmttest.InsertWalk{Changes: 1, Met: 1}},
		{name: "should count the rows that DO UPDATE changes, each time", src: "insert into t values (2, 2), (2, 3), (1, 5), (2, 0)" + doUpdate + " returning k, n", rows: "2,2 2,5 1,15",
			walk: stmttest.InsertWalk{Changes: 3, Updated: 2, Met: 2}},
		{name: "should count no row that changed before the row that fails", src: "insert into t values (1, 5), (2, null)" + doUpdate, walk: stmttest.InsertWalk{Failed: 2, Err: "sqlite: NOT NULL constraint failed: t.n (code 1299)"}},
		{name: "should find the end of the values behind a parenthesis in a comment", src: "insert into t values (2, 2), (2, 3 /* ) */)" + doUpdate, walk: stmttest.InsertWalk{Changes: 2, Updated: 1, Met: 1}},
		{name: "should end where stop does", src: "insert into t values (2, 2), (3, 3), (1, 1)", stop: func(r stmttest.InsertRow) (bool, string) { return strings.Contains(r.Src, "(3"), "why" },
			walk: stmttest.InsertWalk{Failed: 2, Err: "why"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			query := walkQuery(t, table, "insert into t values (1, 10)")
			run := func(src string, args []any) ([]string, int64, string) {
				given, err := query(src, args)
				if err != nil {
					return nil, 0, err.Error()
				}
				n, err := query("select changes()", nil)
				is.NotError(t, err)
				changes, err := strconv.ParseInt(n[0], 10, 64)
				is.NotError(t, err)
				return given, changes, ""
			}
			w, err := stmttest.WalkInsert(insertRows(t, test.src), "k", run, test.stop)
			is.NotError(t, err)
			is.Equal(t, test.rows, strings.Join(w.Rows, " "))
			w.Rows = nil
			is.Equal(t, fmt.Sprintf("%+v", test.walk), fmt.Sprintf("%+v", w))
			left, err := query("select k, n from t", nil)
			is.NotError(t, err)
			is.EqualSlice(t, []string{"1,10"}, left)
		})
	}
}
