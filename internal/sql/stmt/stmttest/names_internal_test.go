package stmttest

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/token"
)

func TestJoinDraw_named(t *testing.T) {
	t.Run("should draw joins and selects that the statement pass takes", func(t *testing.T) {
		for k := range uint64(200) {
			r := newStream(Joins.Seed(k), "joins", "names")
			s := newJoinSequence(r)
			for range 20 {
				c := newJoinDraw(r, s).named()
				_, err := stmt.Check(c.Src)
				is.NotError(t, err, c.Src)
			}
		}
	})
}

func TestChainDraw_named(t *testing.T) {
	t.Run("should draw joins that the statement pass takes, some with a wrong name in two ONs", func(t *testing.T) {
		both := 0
		for k := range uint64(200) {
			r := newStream(Joins3.Seed(k), "chains", "names")
			s := newChainSequence(r)
			for range 40 {
				c := newChainDraw(r, s).statement()
				if !c.Names {
					continue
				}
				_, err := stmt.Check(c.Src)
				is.NotError(t, err, c.Src)
				on := 0
				for _, clause := range clausesOf(c.Src) {
					if clause.name == "ON" && slices.ContainsFunc(clause.terms[0], func(t token.Token) bool {
						return slices.Contains([]string{"nope", "missing", "gone", "lost"}, t.Text(c.Src))
					}) {
						on++
					}
				}
				if on > 1 {
					both++
				}
			}
		}
		is.True(t, both > 20, both)
	})
}

func TestNamedGroups(t *testing.T) {
	t.Run("should draw selects that the statement pass takes", func(t *testing.T) {
		for k := range uint64(200) {
			for _, c := range namedGroups(newStream(Aggregates.Seed(k), areaAggregates, "groups")) {
				if !c.Supported {
					// A term of GROUP BY twice.
					_, err := stmt.Check(c.Src)
					is.True(t, strings.Contains(fmt.Sprint(err), "column named twice in GROUP BY"), c.Src)
					continue
				}
				_, err := stmt.Check(c.Src)
				is.NotError(t, err, c.Src)
			}
		}
	})
}
