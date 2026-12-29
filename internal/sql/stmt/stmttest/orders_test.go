package stmttest_test

import (
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestInTotalOrder(t *testing.T) {
	for _, test := range []struct{ name, src, want string }{
		{"should add the key", "select g from a", `select g from a order by "a"."k"`},
		{"should add it after the terms that are there, and before the LIMIT", "select k, g from a order by g desc limit 2", `select k, g from a order by g desc, "a"."k" limit 2`},
		{"should add a key of each table of a join that does not lead to it", "select a.k, b.k from a join b on b.g = a.k", `select a.k, b.k from a join b on b.g = a.k order by "a"."k", "b"."k"`},
		{"should add every term of a GROUP BY", "select g, n, count(*) from a group by g, n", "select g, n, count(*) from a group by g, n order by g, n"},
		{"should add every column of a compound", "select k, g from a union select k, g from b", `select k, g from a union select k, g from b order by "k", "g"`},
		{"should leave a total order", "select g from a order by k desc", "select g from a order by k desc"},
		{"should leave one row", "select count(*) from a", "select count(*) from a"},
		{"should leave a random order", "select k from a order by random()", "select k from a order by random()"},
		{"should leave a compound whose zeros no term tells apart", "select r from a union all select r from b", "select r from a union all select r from b"},
		{"should leave what is no select", "delete from a", "delete from a"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := stmttest.InTotalOrder(test.src, tiesTable, nil)
			is.Equal(t, test.want, got)
			if test.want != test.src {
				refusal, err := stmttest.OpenRefusal(selected(t, got), tiesTable, nil)
				is.NotError(t, err)
				is.Equal(t, "", refusal)
			}
		})
	}
}
