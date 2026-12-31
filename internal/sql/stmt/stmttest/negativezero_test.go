package stmttest_test

import (
	"errors"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/sqlite"
)

func TestNegativeZeroChecks(t *testing.T) {
	c, err := sqlite.Open(":memory:")
	is.NotError(t, err)
	t.Cleanup(func() { _ = c.Close() })

	t.Run("should have SQLite refuse a -0.0 in each REAL column of a table, and say which", func(t *testing.T) {
		for _, src := range []string{
			`create table t (k int primary key, r real not null default 0.5, "Current_Time" /* c */ REAL, s text default ('real'), "a ""b" real) strict, without rowid`,
			"alter table t add column z real", "/* c */ ALTER TABLE t ADD y real default 1.5;",
		} {
			is.NotError(t, c.Exec(stmttest.NegativeZeroChecks(src)))
		}
		for _, column := range []string{"r", `"Current_Time"`, `"a ""b"`, "z", "y"} {
			err := c.Exec("insert into t (k, " + column + ") values (1, -0.0)")
			se, ok := errors.AsType[*sqlite.Error](err)
			is.True(t, ok, column)
			got, ok := stmttest.NegativeZeroColumn(se.Message)
			is.True(t, ok, se.Message)
			is.Equal(t, map[string]string{`"Current_Time"`: "Current_Time", `"a ""b"`: `a "b`}[column]+map[bool]string{true: column}[len(column) == 1], got)
		}
	})

	t.Run("should take 0.0, NULL, and the smallest reals of both signs", func(t *testing.T) {
		is.NotError(t, c.Exec(stmttest.NegativeZeroChecks("create table u (k int primary key, r real) strict, without rowid")))
		is.NotError(t, c.Exec("insert into u values (1, 0.0), (2, null), (3, 5e-324), (4, -5e-324), (5, 0), (6, -0.0 + 0.0)"))
	})

	t.Run("should leave every other text as it is", func(t *testing.T) {
		for _, src := range []string{"", ";", "select 1", "create table t (k int primary key) strict, without rowid", "insert into t values (-0.0)", "alter table t rename to u", "alter table t drop column r", "create index i on t (r)", "alter table t rename a to real"} {
			is.Equal(t, src, stmttest.NegativeZeroChecks(src))
		}
	})
}

func TestWithoutNegativeZeroChecks(t *testing.T) {
	t.Run("should give the text of the table before the checks", func(t *testing.T) {
		for _, src := range []string{"create table t (k int primary key, r real not null, z REAL) strict, without rowid", "alter table t add r real", "select 1"} {
			is.Equal(t, src, stmttest.WithoutNegativeZeroChecks(stmttest.NegativeZeroChecks(src)))
		}
	})
}

func TestWrittenTable(t *testing.T) {
	t.Run("should give the table that an insert or an update writes, and none for another text", func(t *testing.T) {
		for src, want := range map[string]string{
			`insert into "a b" values (1)`: "a b", "with x as (select 1) insert into t select * from x": "t", "update T as x set r = 1.0": "T",
			"delete from t": "", "select 1 from t": "", "insert int": "",
		} {
			is.Equal(t, want, stmttest.WrittenTable(src), src)
		}
	})
}
