package engine_test

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/expr"
)

var negativeZero = math.Copysign(0, -1)

// zeroTables are tables with a REAL column alone, in an index, in a UNIQUE, and in a key, and one that gives -0.0 from
// the column i, where it is 0.
var zeroTables = []string{
	"create table t (k int primary key, r real, n int not null, u real unique) strict, without rowid",
	"create index t_r on t (r)",
	"create table p (r real primary key, v int) strict, without rowid",
	"create table s (k int primary key, r real, i int) strict, without rowid",
	"insert into s values (1, 0.0, 0), (2, 1.5, -1), (3, null, 0)",
}

func TestEngine_negativeZero(t *testing.T) {
	const (
		ofR = "s4ql: negative zero for the REAL column t.r"
		ofU = "s4ql: negative zero for the REAL column t.u"
		ofP = "s4ql: negative zero for the REAL column p.r"
	)

	t.Run("should fail every way to write -0.0 into a REAL column, and store nothing of the statement", func(t *testing.T) {
		tests := []struct {
			name, src string
			args      []any
			err       string
		}{
			{"a literal", "insert into t values (1, -0.0, 1, null)", nil, ofR},
			{"a literal too small for a real", "insert into t values (1, -1e-400, 1, null)", nil, ofR},
			{"a parameter", "insert into t values (1, ?, 1, null)", []any{negativeZero}, ofR},
			{"an expression", "insert into t values (1, 0.0 * -1, 1, null)", nil, ofR},
			{"an expression of a parameter", "insert into t values (1, ? * -1, 1, null)", []any{0.0}, ofR},
			{"a cast of a text", "insert into t values (1, cast('-0.0' as real), 1, null)", nil, ofR},
			{"a value that is too small", "insert into t values (1, -1e-300 * 1e-300, 1, null)", nil, ofR},
			{"a unique column", "insert into t values (1, 0.0, 1, -0.0)", nil, ofU},
			{"the first of two columns", "insert into t (u, k, n, r) values (-0.0, 1, 1, -0.0)", nil, ofR},
			{"a key", "insert into p values (-0.0, 1)", nil, ofP},
			{"a later row", "insert into t values (1, 0.0, 1, null), (2, -0.0, 1, null)", nil, ofR},
			{"a row with RETURNING", "insert into t values (1, 0.0, 1, null), (2, -0.0, 1, null) returning r", nil, ofR},
			{"the rows of a select", "insert into t (k, r, n) select k, r * -1, 1 from s", nil, ofR},
			{"rows that tie with both zeros", "insert into t (k, r, n) select 1, 0.0, 1 union all select 1, -0.0, 1 order by 1, 2, 3", nil, ofR},
			{"rows that tie with both zeros, with RETURNING", "insert into t (k, r, n) select 1, 0.0, 1 union all select 1, -0.0, 1 order by 1, 2, 3 returning k", nil, ofR},
			{"rows of a table that tie with both zeros, with RETURNING", "insert into t (k, r, n) select 5 as a, (k - 2) * 0.0 as b, 1 as c from s where k < 3 order by a, b, c returning k", nil, ofR},
			{"the row that a LIMIT takes from a tie with both zeros, with RETURNING", "insert into t (k, r, n) select 1, 0.0, 1 union all select 1, -0.0, 1 order by 1, 2, 3 limit 1 returning k", nil, openZero},
			{"an update to a literal", "update s set r = -0.0 where k = 2", nil, "s4ql: negative zero for the REAL column s.r"},
			{"an update to a parameter", "update s set r = ?", []any{negativeZero}, "s4ql: negative zero for the REAL column s.r"},
			{"an update to an expression", "update s set r = r * -1", nil, "s4ql: negative zero for the REAL column s.r"},
			{"an update of a key", "update p set r = v * -0.0", nil, ofP},
			{"DO UPDATE to a literal", "insert into t values (9, 1.0, 1, null) on conflict (k) do update set r = -0.0", nil, ofR},
			{"DO UPDATE to an expression", "insert into t values (9, 1.0, 1, null) on conflict (k) do update set u = excluded.r * -0.0", nil, ofU},
			{"a proposed row that DO UPDATE does not store", "insert into p values (-0.0, 1) on conflict (r) do update set v = 2", nil, ofP},
			{"a proposed row that DO NOTHING leaves out", "insert into p values (-0.0, 1) on conflict do nothing", nil, ofP},
		}
		for _, test := range tests {
			t.Run(test.name, func(t *testing.T) {
				d := newDuo(t, 0, append(zeroTables, "insert into p values (2.5, 7), (0.0, 8)", "insert into t values (9, 1.0, 1, null)")...)
				before := d.same()
				d.run(test.src, test.args...).is(test.err)
				is.Equal(t, before, d.same())
			})
		}
	})

	t.Run("should give an error that is one of an evaluation, and of its own kind", func(t *testing.T) {
		d := newDuo(t, 0, zeroTables...)
		_, err := d.i.c.Exec(t.Context(), "insert into t values (1, -0.0, 1, null)")
		is.True(t, errors.Is(err, engine.ErrNegativeZero))
		is.True(t, errors.Is(err, expr.ErrEvaluation))
	})

	t.Run("should check a row for -0.0 after its NOT NULL and before its key, and a row after the one before it", func(t *testing.T) {
		d := newDuo(t, 0, append(zeroTables, "insert into t values (1, 0.0, 1, 0.0)")...)
		d.run("insert into t values (2, -0.0, null, null)").is("19/1299: NOT NULL constraint failed: t.n")
		d.run("insert into t values (1, -0.0, 1, null)").is(ofR)
		d.run("insert into t values (2, 0.0, 1, 0.0), (3, -0.0, 1, null)").is("19/2067: UNIQUE constraint failed: t.u")
		d.run("update t set r = -0.0, n = null").is("19/1299: NOT NULL constraint failed: t.n")
		d.run("update t set r = -0.0 where k = 9").ok()
		d.run("insert into t values (1, 0.0, 1, null) on conflict (k) do update set r = -0.0, n = null").is("19/1299: NOT NULL constraint failed: t.n")
		d.run("insert into t values (1, 0.0, 1, null) on conflict (k) do update set r = -0.0 where n = 2").ok()
		d.same()
	})

	t.Run("should name the column as the table has it", func(t *testing.T) {
		d := newDuo(t, 0, `create table "T ""x" (k int primary key, "a ""b" real, "Current_Time" REAL, r real) strict, without rowid`)
		d.run(`insert into "t ""X" values (1, -0.0, null, null)`).is(`s4ql: negative zero for the REAL column T "x.a "b`)
		d.run(`insert into "t ""X" (k, CURRENT_TIME) values (1, -0.0)`).is(`s4ql: negative zero for the REAL column T "x.Current_Time`)
		d.run(`alter table "t ""X" rename column r to "New"`).ok()
		d.run(`alter table "t ""X" add column late real not null default 0.5`).ok()
		d.run(`insert into "t ""X" (k, new) values (1, -0.0)`).is(`s4ql: negative zero for the REAL column T "x.New`)
		d.run(`insert into "t ""X" (k, late) values (1, -0.0)`).is(`s4ql: negative zero for the REAL column T "x.late`)
		d.same()
	})

	t.Run("should refuse a DEFAULT that is negative zero, and fail the insert that computes one", func(t *testing.T) {
		d := newDuo(t, 0, "create table t (k int primary key, r real not null default (0.0 * -1), v int) strict, without rowid")
		d.run("create table u (k int primary key, r real default -0.0) strict, without rowid").is("not supported")
		d.run("alter table t add column z real default (-0.0)").is("not supported")
		const err = "s4ql: negative zero for the REAL column t.r"
		d.run("insert into t (k) values (1)").is(err)
		d.run("insert into t (k, r) values (1, 0.0), (2, 1.0)").ok()
		d.run("insert into t (k, v) select k + 5, 1 from t").is(err)
		d.run("insert into t (k) values (1) on conflict do nothing").is(err)
		d.same()
	})

	t.Run("should store the 0.0 of every expression that gives it", func(t *testing.T) {
		d := newDuo(t, 0, zeroTables...)
		d.run("insert into t values (1, -0, 1, null)").is("not supported")
		d.run("insert into t (k, r, n) values (1, 0.0 + -0.0, 1), (2, -0.0 + 0.0, 1), (3, abs(-0.0), 1), (4, 1.5 - 1.5, 1), (5, 0.0, 1)").ok()
		d.run("insert into t (k, r, n) select k + 5, r * -1 + 0.0, 1 from s").ok()
		is.Equal(t, "", d.run("select r from t order by k").got.err)
	})
}

// TestEngine_givesNegativeZero computes every operator and function that can give a real over operands of every kind, and pins those that
// give -0.0 for some operands that s4ql takes, as SQLite does.
func TestEngine_givesNegativeZero(t *testing.T) {
	operands := []string{"0.0", "-0.0", "0", "1", "-1", "1.5", "-1.5", "0.04", "-0.04", "5e-324", "-5e-324", "9223372036854775807", "-9223372036854775808", "1e308", "null"}
	texts := []string{"'0'", "'-0'", "'0.0'", "'-0.0'", "' -0.0 '", "'-1e-400'", "'-0.0x'", "'-.0'", "'x'", "''"}
	documents := []string{`'{"a": 0.0}'`, `'{"a": -0.0}'`, `'{"a": -0}'`, `'{"a": -1e-400}'`, `'{"a": 0}'`}
	const table = "create table e (k int primary key, x real, y int) strict, without rowid"
	const rows = "insert into e values (1, 0.0, 0), (2, 0.0, -1), (3, -5e-324, 1), (4, 1.5, null)"
	d := newDuo(t, 0, table, rows)
	i := d.i
	for _, test := range []struct {
		form string
		// first are the operands of the first %s, and second those of the second.
		first, second []string
		gives         bool
	}{
		{"-%s", []string{"0.0", "1.0", "1e-400", ".0", "0"}, nil, true},
		{"-(%s) from e where k = 1", []string{"x", "x + 0.0", "x * -1", "y"}, nil, false},
		{"-(0.0 + %s)", operands, nil, false},
		{"%s + %s", operands, operands, true},
		{"%s - %s", operands, operands, true},
		{"%s * %s", operands, operands, true},
		{"%s / %s", operands, operands, true},
		{"cast(%s as real)", append(slices.Clone(operands), texts...), nil, true},
		{"cast(%s ->> '$.a' as real)", documents, nil, true},
		{"coalesce(%s, %s)", operands, operands, true},
		{"ifnull(%s, %s)", operands, operands, true},
		{"nullif(%s, %s)", operands, operands, true},
		{"iif(1 = 1, %s, %s)", operands, operands, true},
		{"if(1 = 2, %s, %s)", operands, operands, true},
		{"min(%s, %s)", operands, operands, true},
		{"max(%s, %s)", operands, operands, true},
		{"case when 1 = 1 then %s else %s end", operands, operands, true},
		{"%s + 0.0", operands, nil, false},
		{"%s + 0", operands, nil, false},
		{"0.0 - %s", operands, nil, false},
		{"abs(%s)", operands, nil, false},
		{"round(%s)", operands, nil, false},
		{"round(%s, %s)", operands, []string{"0", "1", "2", "15"}, false},
		{"julianday(%s)", []string{"'-4713-11-24 12:00:00'", "'now'", "'2026-12-29'"}, nil, false},
		{"cast(cast(%s as text) as real)", operands, nil, false},
		{"min(x * %s) from e where k = 3", operands, nil, true},
		{"max(x * %s) from e where k = 3", operands, nil, true},
		{"avg(x * %s order by k) from e where k in (1, 3)", operands, nil, true},
		{"sum(x * %s order by k) from e where k in (1, 3)", operands, nil, false},
		{"total(x * %s order by k) from e where k in (1, 3)", operands, nil, false},
		{"min(x) from e", []string{""}, nil, false},
		{"avg(x order by k) from e where k in (1, 3)", []string{""}, nil, true},
	} {
		t.Run(test.form, func(t *testing.T) {
			d.t = t
			second := test.second
			if second == nil {
				second = []string{""}
			}
			ran, given := 0, ""
			for _, first := range test.first {
				for _, second := range second {
					var src string
					switch strings.Count(test.form, "%s") {
					case 0:
						src = "select " + test.form
					case 1:
						src = "select " + fmt.Sprintf(test.form, first)
					default:
						src = "select " + fmt.Sprintf(test.form, first, second)
					}
					if i.query(src).err != "" {
						continue
					}
					got := d.run(src).got
					ran++
					if len(got.rows) == 1 && got.rows[0] == "real -0" {
						given = src
					}
				}
			}
			t.Log(ran, given)
			is.True(t, ran > 0, "nothing ran")
			is.Equal(t, test.gives, given != "", given)
		})
	}
	d.same()
}
