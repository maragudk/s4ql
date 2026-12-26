package stmt_test

import (
	"errors"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
)

func TestAdvised(t *testing.T) {
	for _, test := range []struct{ name, what, want string }{
		{"should add the advice of the entry", "BETWEEN", "BETWEEN; " + stmt.RefusalOf("BETWEEN").Advice},
		{"should add the advice of an entry with a wildcard", "a text in sum", "a text in sum; " + stmt.RefusalOf("a text in sum").Advice},
		{"should leave a refusal with advice of its own as it is", "BETWEEN; write it so", "BETWEEN; write it so"},
		{"should leave a text without an entry as it is", "no such form of any kind", "no such form of any kind"},
	} {
		t.Run(test.name, func(t *testing.T) {
			is.Equal(t, test.want, stmt.Advised(test.what))
		})
	}
}

func TestNotSupported(t *testing.T) {
	t.Run("should match ErrNotSupported and give the form with its advice", func(t *testing.T) {
		err := stmt.NotSupported("%v literal for the column %v of type INT", "a string", "t.k")
		is.True(t, errors.Is(err, stmt.ErrNotSupported))
		is.Equal(t, "s4ql: not supported: a string literal for the column t.k of type INT; "+stmt.RefusalOf("a string literal for the column t.k of type INT").Advice, err.Error())
	})
}

func TestPlain(t *testing.T) {
	plain := func(src string) string {
		_, err := stmt.Check(src)
		is.True(t, errors.Is(err, stmt.ErrNotSupported), src)
		return stmt.Plain(err.Error())
	}
	for _, test := range []struct{ name, got, want string }{
		{"should leave out the advice of the entry and the statement", plain("select k from t where k between 1 and 2"), "s4ql: not supported: BETWEEN (at offset 22)"},
		{"should leave out the statement that is in the reason itself", plain("select t.k from t join (select k from u) as u on u.k = t.k"), "s4ql: not supported: CTE or subquery in FROM beside another table (at offset 23)"},
		{"should give a text that is no refusal as it is", stmt.Plain("no such table: t"), "no such table: t"},
		{"should keep what a caller puts before the message", stmt.Plain("exec: s4ql: not supported: BETWEEN; " + stmt.RefusalOf("BETWEEN").Advice), "exec: s4ql: not supported: BETWEEN"},
	} {
		t.Run(test.name, func(t *testing.T) {
			is.Equal(t, test.want, test.got)
		})
	}
}

func TestKindOf(t *testing.T) {
	for _, test := range []struct {
		name, src, want string
		rewrite         bool
	}{
		{"should give the name of the entry, and that a statement follows", "select k from t where k between 1 and 2", "BETWEEN", true},
		{"should give the name of the entry, and that none follows", "select k from t where k glob 'x'", "GLOB", false},
		{"should give no word of the statement", "select k from t where cast(s as decimal) = 1", "type of CAST other than INTEGER, REAL, TEXT, and BLOB", false},
		{"should give no name for SQLite's error", "select from", "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := stmt.Check(test.src)
			name, rewrite := stmt.KindOf(err.Error())
			is.Equal(t, test.want, name)
			is.Equal(t, test.rewrite, rewrite)
		})
	}
}
