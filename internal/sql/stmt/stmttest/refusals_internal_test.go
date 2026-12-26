package stmttest

import (
	"testing"

	"maragu.dev/is"
)

func TestRefusedWith(t *testing.T) {
	tests := []struct {
		message, start string
		// wrong are other messages with the same start.
		wrong []string
	}{
		{message: "LIMIT under an ORDER BY that can tie; add k to the ORDER BY, so that it holds the primary key k of items", start: "LIMIT under an ORDER BY that can tie; "},
		{message: `LIMIT without ORDER BY; add an ORDER BY that holds the columns of a unique key of items, such as its primary key "a b", k`, start: "LIMIT without ORDER BY; "},
		{message: "LIMIT on SELECT DISTINCT without ORDER BY; add ORDER BY lower(s), g + 1", start: "LIMIT on SELECT DISTINCT without ORDER BY; ", wrong: []string{"LIMIT on SELECT DISTINCT without ORDER BY; add ORDER BY lower(s), g + 1 limit 0"}},
		{message: "LIMIT on SELECT DISTINCT without ORDER BY; write g + 1 before the *, and add ORDER BY g + 1, x.k, with x as the alias of the subquery", start: "LIMIT on SELECT DISTINCT without ORDER BY; "},
		{message: "LIMIT on SELECT DISTINCT under an ORDER BY that can tie; add a.k, b.k to the ORDER BY", start: "LIMIT on SELECT DISTINCT under an ORDER BY that can tie; "},
		{message: "ORDER BY h outside the list of SELECT DISTINCT; add h to the list, and drop the duplicates in the application, or write GROUP BY in place of DISTINCT and ORDER BY min(h) desc, g", start: "ORDER BY h outside the list of SELECT DISTINCT; ", wrong: []string{"ORDER BY h outside the list of SELECT DISTINCT; ", "ORDER BY h outside the list of SELECT DISTINCT; , or ", "ORDER BY h outside the list of SELECT DISTINCT; add h to the list, and drop the duplicates in the application, or "}},
		{message: "join without a lookup on b; pin the first column of a key or index by equality with a column of the outer table or a constant", start: "join without a lookup on b; ", wrong: []string{"join without a lookup on b; create an index on b(h)"}},
		{message: "ORDER BY h outside the list of SELECT DISTINCT; leave out ORDER BY, which decides nothing for one row", start: "ORDER BY h outside the list of SELECT DISTINCT; "},
		{message: "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY; order by g, x.k too, with x as the alias of the subquery", start: "LIMIT over a CTE or a subquery in FROM "},
		{message: "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY; add k to its list, under a name of its own, and order by it and g too", start: "LIMIT over a CTE or a subquery in FROM "},
		{message: "join without a lookup on b; create an index on b(h) or write the tables in the other order", start: "join without a lookup on b; create an index on b(h)", wrong: []string{"join without a lookup on b; create an index on b(k)", "join without a lookup on b; create an index on zzz(h)"}},
		{message: "left join without a lookup on b; create an index on b(h)", start: "left join without a lookup on b; create an index on b(h)", wrong: []string{"left join without a lookup on b; create an index on b(h) or write the tables in the other order"}},
		{message: "LIMIT on a join without ORDER BY on both primary keys; include a.k, b.k", start: "LIMIT on a join without ORDER BY on both primary keys; include a.k, b.k (at offset ", wrong: []string{"LIMIT on a join without ORDER BY on both primary keys; include a.k", "LIMIT on a join without ORDER BY on both primary keys; include a.k, b.h"}},
		{message: "row_number under an ORDER BY that can tie; add p.k to the ORDER BY of its window; p.e, which with p.a is unique and NOT NULL, does in place of p.k; p.n is unique too, but several rows can have NULL there", start: "row_number under an ORDER BY that can tie; ", wrong: []string{"row_number under an ORDER BY that can tie; add p.k to the ORDER BY of its window; p.n is unique too"}},
		{message: "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY; order by k too; b, c do not count, since NULL is allowed there", start: "LIMIT over a CTE or a subquery in FROM "},
	}
	for _, test := range tests {
		t.Run("should take "+test.message+", and no other advice", func(t *testing.T) {
			is.True(t, refusedWith("s4ql: not supported: "+test.message+" (at offset 9)", test.start))
			is.True(t, !refusedWith("s4ql: not supported: "+test.message, test.start), "without its offset")
			for _, wrong := range append(test.wrong, test.message+", or leave the condition out", test.message+"; do whatever") {
				is.True(t, !refusedWith("s4ql: not supported: "+wrong+" (at offset 9)", test.start), wrong)
			}
		})
	}
}
