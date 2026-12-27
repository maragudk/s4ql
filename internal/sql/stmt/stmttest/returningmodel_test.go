package stmttest_test

import (
	"fmt"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestPlanReturning(t *testing.T) {
	for _, test := range []struct {
		name, src string
		args      []any
		// rows of the text in SQLite, or its error, which is that of [stmttest.ReturningWrite.Early] if early.
		rows  []string
		err   string
		early bool
	}{
		{"should write an insert whose rows SQLite gives", "insert into n (k, i, s) values (7, ?, 'A'), (8, 2, null) returning k + ?, hex(s) || 'x', n.i, *", []any{int64(1), int64(5)},
			[]string{"12,41x,1,7,1,A", "13,x,2,8,2,null"}, "", false},
		{"should write an upsert with its WHERE", "insert into n (k, i) values (1, 9) on conflict (k) do update set i = excluded.i where i < excluded.i returning -i as x, i in (9, null)", nil, []string{"-9,1"}, "", false},
		{"should read the row after an update", "update n set i = i * 2 where k = ? or i > 100 returning i / 2, k <> 2", []any{int64(2)}, []string{"3,0"}, "", false},
		{"should read the row that a delete takes away", "delete from n where i = (select max(i) from n) returning i - 1", nil, []string{"4"}, "", false},
		{"should raise a division by zero of the second row", "update n set i = k - 2 returning 10 / i, i", nil, nil, "s4ql: division by zero in / (at offset 33)", false},
		{"should raise the overflow of a negation", "update n set i = ? where k = 2 returning 1, -i", []any{int64(-1 << 63)}, nil, "s4ql: integer overflow in - (at offset 44)", false},
		{"should raise a real that is not finite", "delete from n returning 1e308 * 10.0 + 0.0, i", nil, nil, "s4ql: real result that is not finite in * (at offset 24)", true},
		{"should raise a length below 1", "delete from n where k = 1 returning randomblob(i - 5)", nil, nil, "s4ql: length of randomblob that is NULL or below 1 in randomblob (at offset 36)", false},
		{"should find a part without a column before the first row", "delete from n where k = 99 returning k + (9223372036854775807 + ?)", []any{int64(1)}, nil, "s4ql: integer overflow in + (at offset 42)", true},
		{"should find no part of a call before the first row", "delete from n where k = 99 returning hex('a' || 'b') || hex(randomblob(1 - 1))", nil, []string{}, "", false},
		{"should compute only the operand of a CASE or a function that a row takes", "delete from n returning case when k = 1 then coalesce(s, 1 / (1 - 1)) else 6 / (k - 1) end, nullif(k, 1)", nil, []string{"a,null", "6,2"}, "", false},
		{"should raise the error of the operand that a row takes", "delete from n returning iif(k = 1, 0, 6 / (k - 2))", nil, nil, "s4ql: division by zero in / (at offset 38)", false},
		{"should find a part of a CASE that every row computes before the first row, and no other", "delete from n where k = 99 returning case when k = 7 then 1 / (1 - 1) end, case when k = 2 / (1 - 1) and s = 'a' then 1 end", nil, nil, "s4ql: division by zero in / (at offset 89)", true},
		{"should compute a LIKE without a column with the first row", "delete from n where k = 99 returning 'a' like 'a' escape 'ab'", nil, []string{}, "", false},
		{"should raise the error of a LIKE with the first row", "delete from n returning 'a' like 'a' escape 'ab'", nil, nil, "sqlite: ESCAPE expression must be a single character (code 1)", false},
		{"should take the rows that a LIKE of WHERE passes", "delete from n where s like 'B%' returning lower(s)", nil, []string{"b"}, "", false},
		{"should compute a LIKE of columns and an argument", "delete from n returning s like ?, s not like 'b%', i like null", []any{"A"}, []string{"1,1,null", "0,0,null"}, "", false},
		{"should compute SET before RETURNING", "update n set i = 1 / (k - k) where k = 1 returning i + 9223372036854775807", nil, nil, "s4ql: division by zero in / (at offset 17)", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			is.True(t, stmttest.HoldsReturning(s))
			query := joinQuery(t, "create table n (k int primary key, i int, s text) strict, without rowid", "insert into n values (1, 5, 'a'), (2, 3, 'b')")
			w, err := stmttest.PlanReturning(test.src, s, test.args, query)
			is.NotError(t, err)
			if test.early {
				is.Equal(t, test.err, w.Early)
				return
			}
			is.Equal(t, "", w.Early)
			rows, err := query(w.Text, nil)
			got := ""
			if err != nil {
				got = stmttest.ReturningError(err.Error())
			}
			is.Equal(t, test.err, got, w.Text)
			is.Equal(t, strings.Join(test.rows, " "), strings.Join(rows, " "), w.Text)
		})
	}
}

func TestWholeRealRule(t *testing.T) {
	columns := []stmttest.TableColumn{{Name: "k", Type: "INT"}, {Name: "R", Type: "REAL"}, {Name: "s", Type: "TEXT"}}

	t.Run("should refuse a real column that a CASE or a function gives in RETURNING of an insert and an update, at its first place", func(t *testing.T) {
		for _, src := range []string{
			"insert into n (k, r) values (1, 2.0) returning k, coalesce(@r, 0.5)",
			"insert into n (k, r) values (1, 2.0) on conflict (k) do update set r = 1.0 returning ifnull(null, @n.r), coalesce(r, 0.5)",
			"update n set k = 2 returning case when r > 1.0 then 0.5 else @r end",
			"update n set k = 2 returning case r when 1.0 then @r end",
			"update n set k = 2 returning iif(r > 1.0, coalesce(null, @r), 0.5)",
			"update n set k = 2 returning nullif(@r, 0.5)",
		} {
			at := strings.Index(src, "@")
			s, err := stmt.Check(strings.Replace(src, "@", "", 1))
			is.NotError(t, err, src)
			is.True(t, stmttest.WholeRealRule(columns, s) == fmt.Sprintf("s4ql: not supported: REAL column as a value of CASE or of a function in RETURNING (at offset %v)", at), src)
		}
	})

	t.Run("should refuse nothing where SQLite gives the real, or no real", func(t *testing.T) {
		for _, src := range []string{
			"delete from n returning coalesce(r, 0.5)",
			"update n set k = 2 returning r, r + 0.0, coalesce(r + 0.0, 0.5), nullif(0.5, r), case when r > 1.0 then 1 end, coalesce(k, 1), r like '1%'",
			"insert into n (k, r) values (1, coalesce(null, 2.0)) returning *",
		} {
			s, err := stmt.Check(src)
			is.NotError(t, err, src)
			is.Equal(t, "", stmttest.WholeRealRule(columns, s), src)
		}
	})
}

func TestReturningDraws(t *testing.T) {
	t.Run("should count each call of randomblob in RETURNING and in SET for each row, and the default of each row of an insert", func(t *testing.T) {
		for src, want := range map[string]int{
			"update n set b = randomblob(4) returning randomblob(1), k, hex(randomblob(2)) || hex(randomblob(k))": 8,
			"update n set b = randomblob(4) where b <> randomblob(4) returning k + 1":                             2,
			"delete from n returning *": 0,
			"insert into n (k) values (1), (2), (3) on conflict (k) do nothing returning randomblob(1)": 5,
		} {
			s, err := stmt.Check(src)
			is.NotError(t, err, src)
			is.Equal(t, want, stmttest.ReturningDraws(s, 2), src)
		}
	})
}
