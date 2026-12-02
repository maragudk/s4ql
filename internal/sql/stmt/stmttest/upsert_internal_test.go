package stmttest

import (
	"fmt"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
)

func TestSequence_upsert(t *testing.T) {
	// countsOf the upserts of 10 sequences of the profile p, which must each be the statement that the
	// pass gives for its text, by what their clauses have.
	countsOf := func(t *testing.T, p *Profile) map[string]int {
		t.Helper()
		counts := map[string]int{}
		var walk func(e stmt.Expression, where string)
		walk = func(e stmt.Expression, where string) {
			switch e.Kind {
			case stmt.ExprExcluded:
				counts["excluded in "+where]++
			case stmt.ExprParameter:
				counts["a parameter in "+where]++
			case stmt.ExprAdd, stmt.ExprSubtract, stmt.ExprMultiply, stmt.ExprDivide, stmt.ExprNegate:
				counts["arithmetic in "+where]++
			case stmt.ExprConcat, stmt.ExprCall:
				counts["text in "+where]++
			}
			for _, o := range e.Operands {
				walk(o, where)
			}
		}
		for k := range uint64(10) {
			q, err := newSequence(p.Seed(k), p)
			is.NotError(t, err)
			for range 100 {
				q.Next()
			}
			for range 300 {
				q.step++
				q.inner = nil
				src, s, args := q.g.CallOf(KindInsert)
				got, err := stmt.Check(src)
				is.NotError(t, err, src)
				is.Equal(t, fmt.Sprintf("%#v", s), fmt.Sprintf("%#v", got), src)
				is.Equal(t, got.Parameters(), len(args), src)
				insert := got.(*stmt.Insert)
				c := insert.Conflict
				if !c.Present() {
					counts["an insert"]++
					continue
				}
				counts["an upsert"]++
				counts[c.Action.String()]++
				if insert.Returning.Present() {
					counts["RETURNING"]++
				}
				if len(c.Where) > 0 {
					counts["DO UPDATE with WHERE"]++
				}
				for _, a := range c.Set {
					if a.Value.Parameter > 0 {
						counts["a parameter in SET"]++
					}
					walk(a.Value.Expression, "SET")
				}
				for _, w := range c.Where {
					if w.Value.Parameter > 0 {
						counts["a parameter in WHERE"]++
					}
					walk(w.Expression, "WHERE")
					walk(w.Value.Expression, "WHERE")
				}
			}
		}
		t.Log(counts)
		return counts
	}

	t.Run("should write upserts of both actions, with excluded, arithmetic, text, and parameters, which the pass reads as the generator typed them", func(t *testing.T) {
		counts := countsOf(t, Upserts)
		for _, kind := range []string{"an insert", "an upsert", "DO NOTHING", "DO UPDATE", "DO UPDATE with WHERE", "RETURNING",
			"excluded in SET", "excluded in WHERE", "arithmetic in SET", "arithmetic in WHERE", "text in SET", "text in WHERE",
			"a parameter in SET", "a parameter in WHERE"} {
			is.True(t, counts[kind] >= 20, kind)
		}
	})

	t.Run("should write upserts in mixed too", func(t *testing.T) {
		counts := countsOf(t, Mixed)
		for _, kind := range []string{"an insert", "DO NOTHING", "DO UPDATE", "excluded in SET"} {
			is.True(t, counts[kind] >= 10, kind)
		}
	})
}
