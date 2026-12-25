package stmttest_test

import (
	"fmt"
	"math/rand/v2"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestFollowStatement(t *testing.T) {
	const same = "; write this statement, which gives the same rows"
	for _, test := range []struct {
		name, message, src, want string
		args, wantArgs           []any
		none                     bool
	}{
		{name: "should give nothing for a message in words", message: "s4ql: not supported: GLOB; write LIKE (at offset 3)", none: true},
		{name: "should give the statement with the arguments as they are", message: "BETWEEN" + same + ":\nselect ?\n (at offset 3)", want: "select ?", args: []any{1}, wantArgs: []any{1}},
		{name: "should put the arguments in the order of the message", message: "x" + same + " if y, with the arguments in the order 2, 1, 2; it is refused in turn for z:\nselect ?, ?, ?\n (at offset 3)",
			want: "select ?, ?, ?", args: []any{"a", "b"}, wantArgs: []any{"b", "a", "b"}},
		{name: "should put named arguments in the order of the message", message: "x" + same + ", with the arguments in the order :b, @a:\nselect ?, ?\n (at offset 3)",
			src: "select @a, :b", want: "select ?, ?", args: []any{"a", "b"}, wantArgs: []any{"b", "a"}},
		{name: "should number a name after the parameters before it", message: "x" + same + ", with the arguments in the order :x, 2:\nselect ?, ?\n (at offset 3)",
			src: "select ?, ?3, :x, :x", want: "select ?, ?", args: []any{"a", "b", "c", "d"}, wantArgs: []any{"d", "b"}},
		{name: "should give no arguments where the message says none", message: "x" + same + ", with the arguments in the order none:\nselect 1\n (at offset 3)", want: "select 1", args: []any{"a"}},
		{name: "should give nothing for an argument that there is not", message: "x" + same + ", with the arguments in the order 3:\nselect ?\n (at offset 3)", args: []any{"a"}, none: true},
		{name: "should name the primary key, and set every other column", message: "x" + same + ", with the columns of the primary key in place of <primary key>:\ninsert into people (p) values (1) on conflict (<primary key>) do update set p = excluded.p returning p\n (at offset 3)",
			want: `insert into people (p) values (1) on conflict (p) do update set k = excluded.k, name = excluded.name, "order" = excluded."order" returning p`},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, args, ok := stmttest.FollowStatement(test.message, test.src, test.args)
			is.Equal(t, !test.none, ok)
			is.Equal(t, test.want, got)
			is.Equal(t, fmt.Sprint(test.wantArgs), fmt.Sprint(args))
		})
	}
}

func TestDrawRefused(t *testing.T) {
	t.Run("should draw statements that the statement pass refuses, of every form", func(t *testing.T) {
		r := rand.New(rand.NewPCG(1, 0))
		forms := map[string]int{}
		for range 5000 {
			c := stmttest.DrawRefused(r)
			_, err := stmt.Check(c.Src)
			is.Error(t, stmt.ErrNotSupported, err)
			for _, form := range c.Forms {
				forms[form]++
			}
		}
		for form, n := range forms {
			is.True(t, n >= 10, fmt.Sprintf("%v: %v", form, n))
		}
		is.Equal(t, 38, len(forms))
	})
}

func TestNamesMissingTable(t *testing.T) {
	for _, test := range []struct {
		name, src, failed string
		want              bool
	}{
		{"should tell the missing table that the refused statement names", "select not (0 and exists (select 1 from [People])) from t", "1/1: no such table: people", true},
		{"should not tell a missing table that only the other statement names", "select k from t", "1/1: no such table: people", false},
		{"should not tell a missing table whose name only a column has", "select people from jobs", "1/1: no such table: people", false},
		{"should not tell a missing table whose name only a later column has", "select k, people from jobs", "1/1: no such table: people", false},
		{"should not tell a missing table whose name only a sort key has", "select k from jobs order by k, people", "1/1: no such table: people", false},
		{"should tell the missing table after a comma", "select 1 from jobs as a,people", "1/1: no such table: people", true},
		{"should not tell another error", "select k from people", "1/1: no such column: people", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			is.Equal(t, test.want, stmttest.NamesMissingTable(test.src, test.failed))
		})
	}
}
