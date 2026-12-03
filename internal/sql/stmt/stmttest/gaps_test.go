package stmttest_test

import (
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestKnownGap(t *testing.T) {
	tests := []struct {
		name string
		src  string
		got  string
		want string
		gap  string
	}{
		{
			name: "should return empty when got is not a syntax error",
			src:  "create table t (a int) foo bar",
			got:  "no such table: t",
			want: "unknown table option: foo",
			gap:  "",
		},
		{
			name: "should return empty when got is empty",
			src:  "create table t (a int) foo bar",
			got:  "",
			want: "unknown table option: foo",
			gap:  "",
		},
		{
			name: "should return empty when got is not supported",
			src:  "create table t (a int) foo bar",
			got:  "s4ql: not supported: table option (at offset 23)",
			want: "unknown table option: foo",
			gap:  "",
		},
		{
			name: "should return empty when want is a syntax error",
			src:  "create table t (a int) foo bar",
			got:  `near "bar": syntax error`,
			want: `near "foo": syntax error`,
			gap:  "",
		},
		{
			name: "should return empty when want is incomplete input",
			src:  "select",
			got:  "incomplete input",
			want: "incomplete input",
			gap:  "",
		},
		{
			name: "should return empty when want is unrecognized token",
			src:  "select '",
			got:  `unrecognized token: "'"`,
			want: `unrecognized token: "'"`,
			gap:  "",
		},
		{
			name: "should match when SQLite stops early on an unknown table option before a syntax error",
			src:  "create table t (a int) foo, strict without rowid",
			got:  `near "without": syntax error`,
			want: "unknown table option: foo",
			gap:  "syntax error where SQLite does not say",
		},
		{
			name: "should match when SQLite stops early on a duplicate column name before a syntax error",
			src:  "create table t (a int, a int) )",
			got:  `near ")": syntax error`,
			want: "duplicate column name: a",
			gap:  "syntax error where SQLite does not say",
		},
		{
			name: "should match when SQLite gives an error about the database before s4ql's syntax error",
			src:  "create trigger tr after insert on t begin select from; end",
			got:  `near "from": syntax error`,
			want: "no such table: main.t",
			gap:  "error about the database before a syntax error",
		},
		{
			name: "should return empty when SQLite gives a different syntax error on a populated database",
			src:  "create trigger tr after insert on t begin select from; end",
			got:  "incomplete input",
			want: "no such table: main.t",
			gap:  "",
		},
		{
			name: "should return empty when SQLite says the statement parses",
			src:  "select * from t",
			got:  `near "from": syntax error`,
			want: "no such table: t",
			gap:  "",
		},
		{
			name: "should return empty when SQLite does not parse the text at all",
			src:  strings.Repeat(" ", 1_000_001),
			got:  `near "x": syntax error`,
			want: "string or blob too big",
			gap:  "",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			is.Equal(t, test.gap, stmttest.KnownGap(test.src, test.got, test.want))
		})
	}
}

func TestExistsAfterStart(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want string
		ok   bool
	}{
		{
			name: "should report true for a CREATE TABLE with a syntax error after the opening parenthesis",
			src:  "create table t1 (v int primary key) strict without rowid",
			want: "table t1 already exists",
			ok:   true,
		},
		{
			name: "should report true with leading semicolons and comments",
			src:  "; -- c\n ; /* x */ create table t1 (v int) strict without rowid",
			want: "table t1 already exists",
			ok:   true,
		},
		{
			name: "should report true after EXPLAIN",
			src:  "explain create table t1 (v int) strict without rowid",
			want: "table t1 already exists",
			ok:   true,
		},
		{
			name: "should report true after EXPLAIN QUERY PLAN",
			src:  "explain query plan create table t1 (v int) strict without rowid",
			want: "table t1 already exists",
			ok:   true,
		},
		{
			name: "should report true for a table in the main schema",
			src:  "create table main.t1 (v int) strict without rowid",
			want: "table t1 already exists",
			ok:   true,
		},
		{
			name: "should report true for a quoted main schema and quoted table name using the name as written",
			src:  `create table "MAIN"."t 1" (v int) strict without rowid`,
			want: `table "t 1" already exists`,
			ok:   true,
		},
		{
			name: "should report true for a backtick-quoted table name as written",
			src:  "create table `t1` (v int) strict without rowid",
			want: "table `t1` already exists",
			ok:   true,
		},
		{
			name: "should report true for a bracket-quoted table name as written",
			src:  "create table [t1] (v int) strict without rowid",
			want: "table [t1] already exists",
			ok:   true,
		},
		{
			name: "should report true for a single-quoted table name as written",
			src:  "create table 't1' (v int) strict without rowid",
			want: "table 't1' already exists",
			ok:   true,
		},
		{
			name: "should report true for CREATE TABLE AS with a syntax error after AS",
			src:  "create table t1 as select from",
			want: "table t1 already exists",
			ok:   true,
		},
		{
			name: "should report true for CREATE VIRTUAL TABLE with a syntax error after the opening parenthesis",
			src:  "create virtual table t1 using fts5(a) extra",
			want: "table t1 already exists",
			ok:   true,
		},
		{
			name: "should report true for incomplete input after the opening parenthesis",
			src:  "create table t1 (",
			want: "table t1 already exists",
			ok:   true,
		},
		{
			name: "should report false when want uses the dequoted name instead of the raw name",
			src:  `create table "t1" (v int) strict without rowid`,
			want: "table t1 already exists",
			ok:   false,
		},
		{
			name: "should report false when want names a different table",
			src:  "create table t1 (v int) strict without rowid",
			want: "table t2 already exists",
			ok:   false,
		},
		{
			name: "should report false when want is another error message",
			src:  "create table t1 (v int) strict without rowid",
			want: "no such table: t1",
			ok:   false,
		},
		{
			name: "should report false when the statement is valid",
			src:  "create table t1 (v int primary key) strict, without rowid",
			want: "table t1 already exists",
			ok:   false,
		},
		{
			name: "should report false when the statement is empty",
			src:  "   ; -- comment",
			want: "table t1 already exists",
			ok:   false,
		},
		{
			name: "should report false when the statement is not supported rather than a syntax error",
			src:  "create table t1 (v int)",
			want: "table t1 already exists",
			ok:   false,
		},
		{
			name: "should report false with IF NOT EXISTS",
			src:  "create table if not exists t1 (v int) strict without rowid",
			want: "table t1 already exists",
			ok:   false,
		},
		{
			name: "should report false for a TEMP table",
			src:  "create temp table t1 (v int) strict without rowid",
			want: "table t1 already exists",
			ok:   false,
		},
		{
			name: "should report false for a table in the temp schema",
			src:  "create table temp.t1 (v int) strict without rowid",
			want: "table t1 already exists",
			ok:   false,
		},
		{
			name: "should report false for a table in another schema",
			src:  "create table aux.t1 (v int) strict without rowid",
			want: "table t1 already exists",
			ok:   false,
		},
		{
			name: "should report false for a reserved sqlite_ table name",
			src:  "create table SQLITE_custom (v int) strict without rowid",
			want: "table SQLITE_custom already exists",
			ok:   false,
		},
		{
			name: "should report false for a quoted reserved sqlite_ table name",
			src:  `create table "sqlite_custom" (v int) strict without rowid`,
			want: `table "sqlite_custom" already exists`,
			ok:   false,
		},
		{
			name: "should report false when the syntax error comes before the opening parenthesis",
			src:  "create table t1 + (v int)",
			want: "table t1 already exists",
			ok:   false,
		},
		{
			name: "should report false for incomplete input before the opening parenthesis",
			src:  "create table t1",
			want: "table t1 already exists",
			ok:   false,
		},
		{
			name: "should report false when the syntax error is at the opening parenthesis of a non-table statement",
			src:  "drop table t1 (",
			want: "table t1 already exists",
			ok:   false,
		},
		{
			name: "should report false for CREATE VIRTUAL TABLE without an opening parenthesis",
			src:  "create virtual table t1 using fts5 )",
			want: "table t1 already exists",
			ok:   false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			is.Equal(t, test.ok, stmttest.ExistsAfterStart(test.src, test.want))
		})
	}
}
