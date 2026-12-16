package stmttest

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
)

func TestSequence_selectList(t *testing.T) {
	// refused reports whether err is a refusal of the pass that the faults of the area give, which
	// the sequence does not mark as supported.
	refused := func(err error) bool {
		for _, s := range []string{"column named twice", "alias after * in ORDER BY"} {
			if strings.Contains(err.Error(), s) {
				return true
			}
		}
		return false
	}
	// countsOf the selects, updates, and deletes of 10 sequences of the profile p, which must each be
	// the statement that the pass gives for its text, by what their select lists and WHEREs have.
	countsOf := func(t *testing.T, p *Profile) map[string]int {
		t.Helper()
		counts := map[string]int{}
		var walk func(e stmt.Expression, where string)
		walk = func(e stmt.Expression, where string) {
			switch e.Kind {
			case stmt.ExprCompare:
				counts["a comparison in "+where]++
			case stmt.ExprIsNull:
				counts["a test for NULL in "+where]++
			case stmt.ExprExists:
				counts["EXISTS in "+where]++
			case stmt.ExprParameter:
				counts["a parameter in "+where]++
			case stmt.ExprAdd, stmt.ExprSubtract, stmt.ExprMultiply, stmt.ExprDivide, stmt.ExprNegate:
				counts["arithmetic in "+where]++
			case stmt.ExprConcat, stmt.ExprCall:
				counts["text in "+where]++
			case stmt.ExprValue:
				if _, ok := e.Value.(stmt.Null); ok {
					counts["NULL in "+where]++
				}
			}
			for _, o := range e.Operands {
				walk(o, where)
			}
		}
		exists := func(cs []stmt.Condition, what string) {
			n := 0
			for _, c := range cs {
				if c.Operator == stmt.OpExists {
					n++
				}
			}
			switch {
			case n == 1 && len(cs) == 1:
				counts["EXISTS alone in the WHERE of "+what]++
			case n == 1:
				counts["EXISTS beside conditions in the WHERE of "+what]++
			case n > 1:
				counts["EXISTS twice in the WHERE of "+what]++
			}
		}
		checkSubqueries := func(s stmt.Statement, src string) {
			where, subs := whereOf(s)
			referenced := map[int]bool{}
			if sel, ok := s.(*stmt.Select); ok {
				for _, rc := range sel.Results {
					if rc.Value.Expression.Kind == stmt.ExprExists {
						referenced[rc.Value.Expression.Subquery] = true
					}
				}
			}
			for _, c := range where {
				if c.Value.Subquery > 0 {
					referenced[c.Value.Subquery] = true
				}
			}
			for i := range subs {
				is.True(t, referenced[i+1], fmt.Sprintf("%s: subquery %d not referenced", src, i+1))
			}
			for _, idx := range existsOf(s) {
				for _, rc := range subs[idx-1].Results {
					switch {
					case rc.Value.Parameter > 0:
						counts["a parameter in EXISTS"]++
					case rc.Value.Value != nil:
						counts["a literal in EXISTS"]++
						if _, ok := rc.Value.Value.(stmt.Null); ok {
							counts["NULL in EXISTS"]++
						}
					}
				}
			}
		}
		for k := range uint64(10) {
			q, err := newSequence(p.Seed(k), p)
			is.NotError(t, err)
			for range 400 {
				c := q.Next()
				got, err := stmt.Check(c.Src)
				switch {
				case !c.Supported && err != nil && refused(err):
					counts["refused by the pass"]++
					continue
				case !c.Supported:
					continue
				case err != nil:
					is.True(t, strings.Contains(err.Error(), "too long"), c.Src+": "+err.Error())
					continue
				}
				switch s := got.(type) {
				case *stmt.Select:
					checkSubqueries(s, c.Src)
					if s.Results == nil {
						continue
					}
					counts["a select list"]++
					if !s.HasTable() {
						counts["a select without FROM"]++
					}
					aliases := map[string]int{}
					for _, rc := range s.Results {
						switch {
						case rc.Star:
							counts["*"]++
						case rc.Column.Raw != "":
							counts["a column"]++
						case rc.Value.Parameter > 0:
							counts["a parameter in the select list"]++
						case rc.Value.Value != nil:
							counts["a literal"]++
							if _, ok := rc.Value.Value.(stmt.Null); ok {
								counts["NULL in the select list"]++
							}
						}
						walk(rc.Value.Expression, "the select list")
						if rc.Alias.Raw != "" {
							counts["an alias"]++
							aliases[rc.Alias.Fold()]++
							if aliases[rc.Alias.Fold()] == 2 {
								counts["two aliases of one name"]++
							}
						}
					}
					for _, o := range s.OrderBy {
						if o.Result > 0 {
							counts["ORDER BY an alias"]++
							if s.Limit.Value != nil || s.Limit.Parameter > 0 {
								counts["ORDER BY an alias with LIMIT"]++
							}
						}
					}
					exists(s.Where, "a select")
				case *stmt.Update:
					checkSubqueries(s, c.Src)
					exists(s.Where, "an update")
				case *stmt.Delete:
					checkSubqueries(s, c.Src)
					exists(s.Where, "a delete")
				}
			}
		}
		// The typed form of the generator, of statements of its own, as the pass reads them.
		for k := range uint64(10) {
			q, err := newSequence(p.Seed(k), p)
			is.NotError(t, err)
			for range 50 {
				q.Next()
			}
			for _, kind := range []Kind{KindSelect, KindUpdate, KindDelete} {
				for range 100 {
					q.step++
					q.inner, q.listed = nil, nil
					src, s, args := q.g.CallOf(kind)
					got, err := stmt.Check(src)
					if err != nil {
						is.True(t, refused(err), src+": "+err.Error())
						continue
					}
					is.Equal(t, fmt.Sprintf("%#v", s), fmt.Sprintf("%#v", got), src)
					is.Equal(t, got.Parameters(), len(args), src)
				}
			}
		}
		t.Log(counts)
		return counts
	}

	t.Run("should write the forms of the select list and EXISTS, which the pass reads as the generator typed them", func(t *testing.T) {
		counts := countsOf(t, SelectList)
		for _, kind := range []string{"a select list", "a select without FROM", "*", "a column", "a literal", "a parameter in the select list",
			"arithmetic in the select list", "text in the select list", "a comparison in the select list", "a test for NULL in the select list",
			"EXISTS in the select list", "NULL in the select list", "an alias", "two aliases of one name", "ORDER BY an alias", "ORDER BY an alias with LIMIT",
			"EXISTS alone in the WHERE of a select", "EXISTS beside conditions in the WHERE of a select", "EXISTS twice in the WHERE of a select",
			"EXISTS alone in the WHERE of an update", "EXISTS beside conditions in the WHERE of an update",
			"EXISTS alone in the WHERE of a delete", "EXISTS beside conditions in the WHERE of a delete",
			"a literal in EXISTS", "NULL in EXISTS", "a parameter in EXISTS"} {
			is.True(t, counts[kind] >= 10, kind)
		}
	})

	t.Run("should append one subquery per existsSelect call and emit plain literals and NULL", func(t *testing.T) {
		q, err := newSequence(SelectList.Seed(0), SelectList)
		is.NotError(t, err)
		table := nameOf(q.tables[0], 0)
		literals, nulls := 0, 0
		for range 400 {
			q.step++
			q.inner = nil
			idx := q.existsSelect(q.rSelectList, table)
			is.Equal(t, 1, idx)
			is.Equal(t, 1, len(q.inner))
			for _, rc := range q.inner[0].Results {
				is.True(t, rc.Value.Expression.Kind != stmt.ExprExists)
				if rc.Value.Expression.Kind == 0 && rc.Value.Value != nil {
					if _, ok := rc.Value.Value.(stmt.Null); ok {
						nulls++
					} else {
						literals++
					}
				}
			}
		}
		is.True(t, literals > 0, "plain literals in EXISTS")
		is.True(t, nulls > 0, "NULL in EXISTS")
	})

	t.Run("should prune a trailing expression-alias primary key in aliasOrder even when the key is uppercase", func(t *testing.T) {
		q, err := newSequence(SelectList.Seed(0), SelectList)
		is.NotError(t, err)
		table := nameOf("t", 0)
		q.shapes[table.Fold()] = []stmt.Column{
			{Name: nameOf("K", 0), Type: stmt.TypeInt, PrimaryKey: true},
			{Name: nameOf("a", 0), Type: stmt.TypeInt},
		}
		q.spelled["k"] = []string{"K", "k"}
		q.spelled["a"] = []string{"a"}
		q.listed = []stmt.ResultColumn{
			{Value: stmt.Term{Expression: operatorNode(stmt.ExprAdd, columnNode("a"), valueNode(stmt.Integer(1)))}, Alias: stmt.Name{Raw: "e"}},
			{Value: stmt.Term{Expression: operatorNode(stmt.ExprAdd, columnNode("a"), valueNode(stmt.Integer(2)))}, Alias: stmt.Name{Raw: "K"}},
		}
		q.atRow = "e"

		prunedNoLimit := 0
		for range 200 {
			q.step++
			got := q.aliasOrder(table, []stmt.OrderColumn{{Name: stmt.Name{Raw: "K"}}}, stmt.Term{})
			if len(got) == 1 && got[0].Name.Raw == "e" {
				prunedNoLimit++
			}
		}
		is.True(t, prunedNoLimit > 0, "without LIMIT")

		prunedWithLimit, keptWithLimit := 0, 0
		for range 200 {
			q.step++
			got := q.aliasOrder(table, []stmt.OrderColumn{{Name: stmt.Name{Raw: "a"}}}, stmt.Term{Value: stmt.Integer(1)})
			if len(got) == 2 && got[0].Name.Raw == "e" && got[1].Name.Raw == "a" {
				prunedWithLimit++
			}
			if len(got) == 3 && got[0].Name.Raw == "e" && got[1].Name.Raw == "a" && nameOf(got[2].Name.Raw, 0).Fold() == "k" {
				keptWithLimit++
			}
		}
		is.True(t, prunedWithLimit > 0, "with LIMIT pruned")
		is.True(t, keptWithLimit > 0, "with LIMIT kept by fault")
	})

	t.Run("should refuse every form of SelectListRefused as not supported and write plain forms as they are", func(t *testing.T) {
		for _, form := range SelectListRefused {
			src := form
			if strings.Contains(form, "%") {
				src = fmt.Sprintf(form, "t", "c")
			}
			is.True(t, !strings.Contains(src, "%!"), src)
			_, err := stmt.Check(src)
			is.True(t, err != nil && strings.Contains(err.Error(), "not supported"), fmt.Sprintf("%s: %v", src, err))
		}
		seen := map[string]bool{}
		for k := range uint64(40) {
			q, err := newSequence(SelectList.Seed(k), SelectList)
			is.NotError(t, err)
			for range 400 {
				c := q.Next()
				is.True(t, !strings.Contains(c.Src, "%!"), c.Src)
				if slices.Contains(SelectListRefused, c.Src) {
					seen[c.Src] = true
				}
			}
		}
		for _, form := range SelectListRefused {
			if !strings.Contains(form, "%") {
				is.True(t, seen[form], form)
			}
		}
	})
}

func TestSecondAggregateRefusal(t *testing.T) {
	t.Run("should refuse only an aggregate select whose WHERE holds aggregates with different names byte for byte", func(t *testing.T) {
		for _, c := range []struct {
			src, at string
		}{
			{"select count(*) from t where count(*) > 1", ""},
			{"select count(*) from t where a = count(*) and k = count(*)", ""},
			{`select count(*) from t where a = "count"(*) and k = count(*)`, ""},
			{"select k from t where a = count(*) and k = COUNT(*)", ""},
			{"select count(*) from t where a = count(*) and k = COUNT(*)", "COUNT"},
			{"select count(*) from t where COUNT(*) = a and count(*) = k", "count(*) = k"},
			{"select count(*) from t where count(*) = COUNT(*)", "COUNT"},
			{"select count(*) from t where k in (count(*), COUNT(*))", "COUNT"},
			{"select count(*) from t where count(*) + COUNT(*) = 1", "COUNT"},
		} {
			s, err := stmt.Check(c.src)
			is.NotError(t, err, c.src)
			want := ""
			if c.at != "" {
				want = fmt.Sprintf("s4ql: not supported: second aggregate with a different name in WHERE (at offset %v)", strings.Index(c.src, c.at))
			}
			is.Equal(t, want, SecondAggregateRefusal(s), c.src)
		}
	})
}
