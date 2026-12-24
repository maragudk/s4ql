package stmttest

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
)

func TestHasText(t *testing.T) {
	tests := []struct {
		src  string
		want bool
	}{
		{"select * from t where s in ('x', lower(s))", true},
		{"delete from t where s not in (s || 'x')", true},
		{"select * from t where k = (select k from u where s in (hex(b)))", true},
		{"update t set k = 1 where s in ('x', s)", false},
		{"select * from t where lower(s) = 'x'", true},
	}
	for _, test := range tests {
		t.Run(fmt.Sprintf("should report %v for text of ||, lower, or hex on a side or in an element of IN: %v", test.want, test.src), func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			is.Equal(t, test.want, hasText(s))
		})
	}
}

func TestSequence_text(t *testing.T) {
	// countsOf the statements with text of 10 sequences of the profile p, which must each be the
	// statement that the pass gives for its text, by what their text has and where.
	countsOf := func(t *testing.T, p *Profile) map[string]int {
		counts := map[string]int{}
		count := func(e stmt.Expression, where string) {
			if !isText(e) {
				return
			}
			counts[map[bool]string{true: "a text with a column in ", false: "a text without a column in "}[e.HasColumn()]+where]++
			var walk func(e stmt.Expression)
			walk = func(e stmt.Expression) {
				node := "a node " + e.Kind.String()
				if e.Function != 0 {
					node += " " + e.Function.String()
				}
				counts[node]++
				for _, o := range e.Operands {
					walk(o)
				}
			}
			walk(e)
		}
		for k := range uint64(10) {
			q, err := newSequence(p.Seed(k), p)
			is.NotError(t, err)
			for range 200 {
				c := q.Next()
				s, err := stmt.Check(c.Src)
				switch {
				case c.Supported && err == nil && s != nil && hasText(s):
					counts["a call with text"]++
				case !c.Supported && errors.Is(err, stmt.ErrNotSupported):
					counts["a text that the pass refuses"]++
				}
			}
			if q.textAgain == nil {
				continue
			}
			for i := range 300 {
				q.step++
				q.inner = nil
				kind := []Kind{KindSelect, KindUpdate, KindDelete}[i%3]
				src, s, args := q.g.CallOf(kind)
				got, err := stmt.Check(src)
				is.NotError(t, err, src)
				is.Equal(t, fmt.Sprintf("%#v", s), fmt.Sprintf("%#v", got), src)
				is.Equal(t, got.Parameters(), len(args), src)
				if !hasText(got) {
					continue
				}
				counts["a statement with text"]++
				if u, ok := got.(*stmt.Update); ok {
					for _, a := range u.Set {
						count(a.Value.Expression, "SET")
					}
				}
				where, subs := whereOf(got)
				for _, sub := range subs {
					for _, c := range sub.Where {
						count(c.Expression, "a subquery")
						count(c.Value.Expression, "a subquery")
					}
				}
				for _, c := range where {
					count(c.Expression, "a tested side")
					count(c.Value.Expression, "a value")
					if isText(c.Expression) && c.Value.Subquery > 0 {
						counts["a tested text with a subquery"]++
					}
					if isText(c.Expression) && !c.Value.Expression.Present() && c.Value.Subquery == 0 {
						counts["a tested text with a plain value"]++
					}
					if c.Expression.Kind != stmt.ExprColumn && c.Expression.Present() && !isText(c.Expression) || isArithmetic(c.Value.Expression) {
						counts["arithmetic beside text"]++
					}
				}
				for _, a := range args {
					switch a := a.(type) {
					case nil:
						counts["an argument NULL"]++
					case string:
						if len(a) >= LengthLimit-1 {
							counts["an argument at the length limit"]++
						}
					case []byte:
						counts["an argument that is a blob"]++
					}
				}
			}
		}
		t.Log(counts)
		return counts
	}

	t.Run("should write text in SET and on either side of a comparison, which the pass reads as the generator typed it", func(t *testing.T) {
		counts := countsOf(t, TextFunctions)
		for _, kind := range []string{"a statement with text", "a call with text", "a text that the pass refuses",
			"a text with a column in SET", "a text without a column in SET", "a text with a column in a value", "a text without a column in a value",
			"a text with a column in a tested side", "a text with a column in a subquery", "a text without a column in a subquery",
			"a node ||", "a node call lower", "a node call hex", "a node parameter", "a node value", "a node column",
			"a tested text with a plain value", "a tested text with a subquery", "arithmetic beside text",
			"an argument NULL", "an argument at the length limit", "an argument that is a blob"} {
			is.True(t, counts[kind] >= 10, kind)
		}
	})

	t.Run("should write text in mixed too", func(t *testing.T) {
		counts := countsOf(t, Mixed)
		for _, kind := range []string{"a statement with text", "a text with a column in a tested side", "a text without a column in a value"} {
			is.True(t, counts[kind] >= 3, kind)
		}
	})

	t.Run("should refuse each text of TextRefused in the pass", func(t *testing.T) {
		for _, form := range TextRefused {
			src := fmt.Sprintf(form, "t", "a")
			_, err := stmt.Check(src)
			is.Equal(t, !returnsValue(src), errors.Is(err, stmt.ErrNotSupported), src)
		}
	})

	t.Run("should record each edge of the length limit that a statement has a text written for, and none for a text that runs again", func(t *testing.T) {
		counts := map[TextEdge]int{}
		for k := range uint64(10) {
			q, err := newSequence(TextFunctions.Seed(k), TextFunctions)
			is.NotError(t, err)
			var last *Call
			for range 300 {
				c := q.Next()
				if last != nil && c.Src == last.Src && c.Supported {
					// The text that runs again, which the area draws before any statement.
					is.Equal(t, 0, len(c.TextEdges), c.Src)
				}
				for _, e := range c.TextEdges {
					counts[e]++
				}
				if c.Supported {
					last = &c
				}
			}
		}
		// The longest result of || that SQLite gives under the limit, and the longest arguments of lower
		// and of hex, each written out here and not taken from edgeLength.
		at := map[stmt.Function]int{0: LengthLimit, stmt.FuncLower: LengthLimit - 1, stmt.FuncHex: (LengthLimit - 1) / 2}
		for f, length := range at {
			for _, delta := range []int{-1, 0, 1} {
				e := TextEdge{Function: f, Length: length + delta}
				is.True(t, counts[e] >= 3, fmt.Sprint(e))
			}
		}
		for e := range counts {
			// Each a byte short of an edge, at it, or a byte over it.
			is.True(t, e.Length >= at[e.Function]-1 && e.Length <= at[e.Function]+1, fmt.Sprint(e))
		}
	})

	t.Run("should record a TextEdge only when the statement holds a matching edge expression", func(t *testing.T) {
		isLeaf := func(e stmt.Expression) bool {
			return e.Kind == stmt.ExprValue || e.Kind == stmt.ExprParameter
		}
		isColConcat := func(e stmt.Expression) bool {
			return e.Kind == stmt.ExprConcat && len(e.Operands) == 2 && e.Operands[0].Kind == stmt.ExprColumn && isLeaf(e.Operands[1])
		}
		edgeOp := func(e stmt.Expression) (stmt.Function, bool) {
			switch e.Kind {
			case stmt.ExprConcat:
				if isColConcat(e) || (len(e.Operands) == 2 && isLeaf(e.Operands[0]) && isLeaf(e.Operands[1])) {
					return 0, true
				}
			case stmt.ExprCall:
				if (e.Function == stmt.FuncLower || e.Function == stmt.FuncHex) && len(e.Operands) == 1 && (isLeaf(e.Operands[0]) || isColConcat(e.Operands[0])) {
					return e.Function, true
				}
			}
			return 0, false
		}
		leafInfo := func(e stmt.Expression, args []any) (n int, allE bool, ok bool) {
			switch e.Kind {
			case stmt.ExprValue:
				switch v := e.Value.(type) {
				case stmt.Text:
					return len(v), strings.Trim(string(v), "e") == "", true
				case stmt.Blob:
					return len(v), false, true
				}
			case stmt.ExprParameter:
				if e.Parameter < 1 || e.Parameter > len(args) {
					return 0, false, false
				}
				switch v := args[e.Parameter-1].(type) {
				case string:
					return len(v), strings.Trim(v, "e") == "", true
				case []byte:
					return len(v), false, true
				}
			}
			return 0, false, false
		}
		matchesEdge := func(e stmt.Expression, edge TextEdge, args []any, checkArgs bool) bool {
			f, ok := edgeOp(e)
			if !ok || f != edge.Function {
				return false
			}
			if !checkArgs {
				return true
			}
			if !e.HasColumn() {
				if f == 0 {
					n0, _, ok0 := leafInfo(e.Operands[0], args)
					n1, _, ok1 := leafInfo(e.Operands[1], args)
					return ok0 && ok1 && n0+n1 == edge.Length
				}
				n, _, ok := leafInfo(e.Operands[0], args)
				return ok && n == edge.Length
			}
			concat := e
			if f != 0 {
				concat = e.Operands[0]
			}
			pad, allE, ok := leafInfo(concat.Operands[1], args)
			return ok && allE && pad <= edge.Length && pad <= LengthLimit
		}
		opName := func(f stmt.Function) string {
			if f == 0 {
				return "||"
			}
			return f.String()
		}
		checked := 0
		for _, p := range []*Profile{TextFunctions, Mixed, Aggregates} {
			checkArgs := p.Around == [2]int{}
			var ks []uint64
			for k := range uint64(20) {
				ks = append(ks, k)
			}
			if p == Aggregates {
				// Seed 79027 (k=2469) replaces a SET text-edge expression with count(*).
				ks = append(ks, 2469)
			}
			for _, k := range ks {
				q, err := newSequence(p.Seed(k), p)
				is.NotError(t, err)
				for range 300 {
					c := q.Next()
					if len(c.TextEdges) == 0 {
						continue
					}
					checked++
					is.True(t, c.Supported, c.Src)
					s, err := stmt.Check(c.Src)
					is.NotError(t, err, c.Src)
					var exprs []stmt.Expression
					have := map[stmt.Function]int{}
					record := func(e stmt.Expression) {
						if f, ok := edgeOp(e); ok {
							exprs = append(exprs, e)
							have[f]++
						}
					}
					if u, ok := s.(*stmt.Update); ok {
						for _, a := range u.Set {
							record(a.Value.Expression)
						}
					}
					where, subs := whereOf(s)
					for _, sub := range subs {
						where = append(where[:len(where):len(where)], sub.Where...)
					}
					for _, cond := range where {
						record(cond.Expression)
						record(cond.Value.Expression)
					}
					if len(c.TextEdges) > len(exprs) {
						t.Errorf("%v seed %d: %d TextEdges %v exceed %d edge expressions in %s", p.Name, p.Seed(k), len(c.TextEdges), c.TextEdges, len(exprs), c.Src)
					}
					want := map[stmt.Function]int{}
					for _, e := range c.TextEdges {
						want[e.Function]++
					}
					for f, n := range want {
						if n > have[f] {
							t.Errorf("%v seed %d: %d TextEdges for %v (%v) exceed %d matching expressions in %s", p.Name, p.Seed(k), n, opName(f), c.TextEdges, have[f], c.Src)
						}
					}
					// Match each TextEdge to a distinct edge expression in the statement, sorting by
					// ascending Length and preferring constant-length matches before column-padding matches.
					edges := slices.Clone(c.TextEdges)
					slices.SortFunc(edges, func(a, b TextEdge) int {
						return cmp.Or(cmp.Compare(a.Function, b.Function), cmp.Compare(a.Length, b.Length))
					})
					used := make([]bool, len(exprs))
					for _, edge := range edges {
						matched := false
						for _, wantCol := range []bool{false, true} {
							for i, e := range exprs {
								if used[i] || e.HasColumn() != wantCol {
									continue
								}
								if matchesEdge(e, edge, c.Args, checkArgs) {
									used[i], matched = true, true
									break
								}
							}
							if matched {
								break
							}
						}
						if !matched {
							t.Errorf("%v seed %d: TextEdge %v (%v) has no matching edge expression in %s", p.Name, p.Seed(k), edge, opName(edge.Function), c.Src)
						}
					}
				}
			}
		}
		is.True(t, checked >= 50, "calls with TextEdges")
	})

	t.Run("should give a key of type TEXT to some tables of the profile", func(t *testing.T) {
		texts := 0
		for k := range uint64(20) {
			q, err := newSequence(TextFunctions.Seed(k), TextFunctions)
			is.NotError(t, err)
			for _, raw := range q.tables {
				for _, c := range q.shapeOf(nameOf(raw, 0)) {
					if c.PrimaryKey && c.Type == stmt.TypeText {
						texts++
					}
				}
			}
		}
		is.True(t, texts >= 20, "keys of type TEXT")
	})
}
