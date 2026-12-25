package stmttest

import (
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/parser"
	"maragu.dev/s4ql/internal/sql/stmt"
)

func TestSpelledGroups(t *testing.T) {
	t.Run("should write a grouping column in both ways, and give every clause", func(t *testing.T) {
		seen := map[string]int{}
		for k := range uint64(300) {
			c := spelledBatches(newStream(Aggregates.Seed(k), areaAggregates, "spelled"))
			s, err := stmt.Check(c.Src)
			is.Equal(t, c.Supported, err == nil, c.Src)
			if err != nil {
				is.True(t, strings.Contains(err.Error(), "column named twice in GROUP BY; leave out the later one"), c.Src)
				seen["twice"]++
				continue
			}
			for _, kind := range NameKinds(c.Src, s.(*stmt.Select), []TableColumn{{Name: "k"}, {Name: "g"}, {Name: "h"}, {Name: "j"}, {Name: "s"}, {Name: "b"}, {Name: "v"}}) {
				seen[kind]++
			}
		}
		for _, kind := range []string{
			"twice", "GROUP BY a position", "GROUP BY an alias", "the select list a grouping term in another writing for one table",
			"HAVING a grouping term in another writing for one table", "ORDER BY a grouping term in another writing for one table",
		} {
			is.True(t, seen[kind] >= 3, kind)
		}
	})

	t.Run("should write a table and a column whose names are words of SQL so that they are read as names", func(t *testing.T) {
		for k := range uint64(1000) {
			q, _ := NewSequence(SelectList.Seed(k))
			c := q.spelledSelect(newStream(SelectList.Seed(k), areaSelectList, "spelled"))
			_, _, err := parser.Parse(c.Src)
			is.NotError(t, err, c.Src)
			_, err = stmt.Check(c.Src)
			is.Equal(t, c.Supported, err == nil, c.Src)
		}
	})
}
