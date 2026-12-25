package stmttest

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
)

func TestAggregates(t *testing.T) {
	t.Run("should resolve grouped correlations through HAVING and distinguish outer calls before RETURNING", func(t *testing.T) {
		outer := []TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}}
		columns := func(name string) (string, []TableColumn) {
			return name, []TableColumn{{Name: "d", Type: "INT", PrimaryKey: true}}
		}
		for _, tc := range []struct {
			inner             string
			filter, returning bool
		}{
			{"select count(k+d) from detail where sum(d)>0", true, true},
			{"select count(k+d) from detail where sum(d)>0 group by d", false, false},
			{"select count(k) from detail where sum(d)>0 group by d", false, true},
			{"select count(k) from detail where sum(d)>0 group by missing", false, false},
			{"select count(*) from detail group by d having sum(k)>0", false, true},
			{"select count(*) from detail group by d having sum(k+d)>0", false, false},
			{"select d as a from detail group by d having sum(k+a)>0", false, false},
			{"select d as a from detail where a=1 group by d", false, false},
			{"select count(*) as a from detail where a=1 group by d", false, true},
			{"select count(*) from detail having sum(k+d)>0", false, true},
			{"select count(k)+sum(d) from detail group by d", false, true},
		} {
			src := "delete from batches where k=(" + tc.inner + ") returning missing"
			s, err := stmt.Check(src)
			is.NotError(t, err, src)
			is.Equal(t, tc.filter, CorrelatedAggregateFilter(outer, s, columns), src)
			is.Equal(t, tc.returning, CorrelatedAggregateReturning(outer, s, columns), src)
		}
	})

	t.Run("should repeat the setup as executable batches before reading totals", func(t *testing.T) {
		var sequences int
		for k := range uint64(30) {
			calls := sumSequence(newStream(Aggregates.Seed(k), areaAggregates, "totals"))
			if len(calls) == 0 {
				continue
			}
			sequences++
			var setup []string
			var batches int
			for _, c := range calls {
				if c.Query {
					break
				}
				if c.Statements == 0 {
					setup = append(setup, c.Src)
					continue
				}
				batches++
				parts, err := stmt.Split(c.Src)
				is.NotError(t, err)
				is.Equal(t, len(setup), len(parts))
				is.Equal(t, len(parts), c.Statements)
				is.Equal(t, len(parts), len(c.Supports))
				is.True(t, c.Each && !c.Supported && !slices.Contains(c.Supports, false))
				for i, part := range parts {
					b := part.Statement.Bounds()
					is.Equal(t, setup[i], strings.TrimSuffix(c.Src[b.Start:b.End], ";"))
				}
			}
			is.Equal(t, 2, batches)
		}
		is.True(t, sequences > 0)
	})

	t.Run("should only count bits exposed in the result", func(t *testing.T) {
		s, err := stmt.Check("select sum(r) * 0.0, max(r * 0.0) + 0.0 from t")
		is.NotError(t, err)
		rows := [][]any{{-1e100, math.Copysign(0, -1)}, {1.0, 0.0}, {1e100, 0.0}}
		kinds, err := NumericKinds(s.(*stmt.Select).Results, rows, Access{Full: true}, false, func(src string, _ []any) ([]string, error) {
			t.Fatalf("unexpected comparison of hidden bits: %v", src)
			return nil, nil
		})
		is.NotError(t, err)
		is.True(t, slices.Contains(kinds, "aggregates: expression over sum"))
		is.True(t, !slices.Contains(kinds, "aggregates: max tied signed zeros"))
	})

	t.Run("should distinguish reversed totals and a tied zero from a losing zero", func(t *testing.T) {
		st, err := stmt.Check("select sum(i), avg(j), min(r * 0.0), max(r * 0.0) from t")
		is.NotError(t, err)
		results := st.(*stmt.Select).Results
		rows := [][]any{
			{int64(-1), int64(math.MaxInt64), 0.0, 0.0},
			{int64(1), int64(1), math.Copysign(0, -1), math.Copysign(0, -1)},
			{int64(math.MaxInt64), int64(-1), -1.0, -1.0},
		}
		kinds, err := NumericKinds(results, rows, Access{Full: true}, false, nil)
		is.NotError(t, err)
		for _, kind := range []string{"sum fits but reverse overflows", "avg continues after integer overflow", "max tied signed zeros"} {
			is.True(t, slices.Contains(kinds, "aggregates: "+kind), kind)
		}
		is.True(t, !slices.Contains(kinds, "aggregates: min tied signed zeros"))
		is.True(t, !slices.Contains(kinds, "aggregates: avg after own writes"))
	})

	t.Run("should replace only aggregate subqueries and their arguments", func(t *testing.T) {
		src := "update t set i = ? where i < (select sum(k + ?) from t where i = ?) and k != ? /* ? */ and (select avg(?) from u) < r"
		s, err := stmt.Check(src)
		is.NotError(t, err)
		got, args := AggregateWrite(src, s, []any{1, 2, 3, 4, 5}, []any{int64(10), nil})
		is.Equal(t, "update t set i = ? where i < ? and k != ? /* ? */ and ? < r", strings.Join(strings.Fields(got), " "))
		is.EqualSlice(t, []any{1, int64(10), 4, nil}, args)
	})

	t.Run("should refuse every text in AggregateRefused as not supported", func(t *testing.T) {
		for _, form := range AggregateRefused {
			src := form
			if strings.Contains(form, "%") {
				src = fmt.Sprintf(form, "t1", "v1")
			}
			_, err := stmt.Check(src)
			if form == "select count(distinct %[2]v) from %[1]v" || form == "select count(*) over () from %[1]v" {
				is.NotError(t, err, src)
				continue
			}
			is.Equal(t, !returnsValue(src), errors.Is(err, stmt.ErrNotSupported), fmt.Sprintf("%q: %v", src, err))
			is.True(t, IsAggregateRefused(src), src)
			if strings.Contains(form, "%") {
				quoted := fmt.Sprintf(form, `"t ""1"""`, `"v 1"`)
				is.True(t, IsAggregateRefused(quoted), quoted)
			}
		}
		for _, unrelated := range []string{
			`select count(*) from t where (a = 1)`,
			`select * from t where s = 'count(' and (a = 1)`,
			`select count(*) from t where a = 1 + 'x'`,
			`select min(1, 2) from t`,
			`select * from t1 where exists (select count(*) from t2)`,
			`select count(*) from t1, t2`,
		} {
			is.True(t, !IsAggregateRefused(unrelated), unrelated)
		}
	})

	t.Run("should generate count(*), count(x), min, max, sum, avg, aggregate expressions, values beside aggregates, aggregate scalar subqueries, misuse, and refusals", func(t *testing.T) {
		var (
			single, multi, aliased, unaliased, noWhere, withWhere, withParam, withSubquery, withExists               int
			orderedGroups, limitedGroups                                                                             int
			withArith, withText, withRandom, withMisuse, withSecondAgg, withNonAggMisuse, refused                    int
			countStar, countArg, minAgg, maxAgg, sumAgg, avgAgg, nestedAgg, exprOverAgg, valueBesideAgg, repeatedAgg int
			aggSubSelect, aggSubUpdate, aggSubDelete, aggSubValueFirst, aggSubEmpty, aggSubInAggSelect               int
			aggArgConst, aggArgParam, aggArgExpr, aggArgRandom                                                       int
		)
		var walkAgg func(e stmt.Expression, inAgg bool)
		walkAgg = func(e stmt.Expression, inAgg bool) {
			if e.Kind == stmt.ExprAggregate {
				if inAgg {
					nestedAgg++
				}
				switch e.Aggregate {
				case stmt.AggCountStar:
					countStar++
				case stmt.AggCount:
					countArg++
				case stmt.AggMin:
					minAgg++
				case stmt.AggMax:
					maxAgg++
				case stmt.AggSum:
					sumAgg++
				case stmt.AggAvg:
					avgAgg++
				}
				if len(e.Operands) == 1 {
					arg := e.Operands[0]
					switch arg.Kind {
					case stmt.ExprValue:
						aggArgConst++
					case stmt.ExprParameter:
						aggArgParam++
					case stmt.ExprColumn:
					default:
						aggArgExpr++
						if arg.Random() {
							aggArgRandom++
						}
					}
					walkAgg(arg, true)
				}
				return
			}
			for _, o := range e.Operands {
				walkAgg(o, inAgg)
			}
		}
		var collectAggs func(e stmt.Expression, out *[]stmt.Expression)
		collectAggs = func(e stmt.Expression, out *[]stmt.Expression) {
			if e.Kind == stmt.ExprAggregate {
				*out = append(*out, e)
				return
			}
			for _, o := range e.Operands {
				collectAggs(o, out)
			}
		}
		countAggSubqueries := func(s stmt.Statement, isSelect, isUpdate, isDelete, outerAgg bool) {
			where, subs := whereOf(s)
			for _, cond := range where {
				if cond.Value.Subquery == 0 || cond.Operator == stmt.OpExists {
					continue
				}
				q := subs[cond.Value.Subquery-1]
				if !q.HasAggregate() {
					continue
				}
				switch {
				case isSelect:
					aggSubSelect++
					if outerAgg {
						aggSubInAggSelect++
					}
				case isUpdate:
					aggSubUpdate++
				case isDelete:
					aggSubDelete++
				}
				if cond.ValueFirst {
					aggSubValueFirst++
				}
				for _, ic := range q.Where {
					if ic.Operator == stmt.OpIsNull {
						aggSubEmpty++
					}
				}
			}
		}

		for k := range uint64(80) {
			q, err := NewSequence(Aggregates.Seed(k))
			is.NotError(t, err)
			for range 80 {
				c := q.Next()
				s, err := stmt.Check(c.Src)
				if !c.Supported {
					if IsAggregateRefused(c.Src) && (strings.HasPrefix(c.Src, "select count(distinct ") || strings.HasPrefix(c.Src, "select count(*) over ()")) {
						is.NotError(t, err, c.Src)
						continue
					}
					is.True(t, err != nil || returnsValue(c.Src), c.Src)
					if IsAggregateRefused(c.Src) {
						refused++
					}
					if err != nil && strings.Contains(err.Error(), ": second aggregate in WHERE") {
						withSecondAgg++
					}
					continue
				}
				is.NotError(t, err, c.Src)
				sel, ok := s.(*stmt.Select)
				if !ok {
					switch st := s.(type) {
					case *stmt.Update:
						countAggSubqueries(st, false, true, false, false)
						for _, a := range st.Set {
							if a.Value.Expression.HasAggregate() {
								withNonAggMisuse++
							}
						}
						for _, cond := range st.Where {
							if cond.Expression.HasAggregate() || cond.Value.Expression.HasAggregate() {
								withNonAggMisuse++
							}
						}
					case *stmt.Delete:
						countAggSubqueries(st, false, false, true, false)
						for _, cond := range st.Where {
							if cond.Expression.HasAggregate() || cond.Value.Expression.HasAggregate() {
								withNonAggMisuse++
							}
						}
					}
					continue
				}
				countAggSubqueries(sel, true, false, false, sel.HasAggregate())
				if !sel.HasAggregate() {
					for _, cond := range sel.Where {
						if cond.Expression.HasAggregate() || cond.Value.Expression.HasAggregate() {
							withNonAggMisuse++
						}
					}
					continue
				}
				if len(sel.GroupBy) == 0 {
					is.Equal(t, 0, len(sel.OrderBy), c.Src)
					is.True(t, !sel.Limited(), c.Src)
				} else if sel.Limited() {
					is.True(t, len(sel.OrderBy) > 0, c.Src)
					limitedGroups++
				} else if len(sel.OrderBy) > 0 {
					orderedGroups++
				}
				if len(sel.Results) == 1 {
					single++
				} else {
					multi++
				}
				var seen []stmt.Expression
				for _, rc := range sel.Results {
					e := rc.Value.Expression
					switch {
					case !e.HasAggregate():
						valueBesideAgg++
					case e.Kind != stmt.ExprAggregate:
						exprOverAgg++
					}
					walkAgg(e, false)
					var colAggs []stmt.Expression
					collectAggs(e, &colAggs)
					for _, a := range colAggs {
						for _, prev := range seen {
							if a.Equal(prev) {
								repeatedAgg++
								break
							}
						}
						seen = append(seen, a)
					}
					if rc.Alias.Raw != "" {
						aliased++
					} else {
						unaliased++
					}
				}
				if len(sel.Where) == 0 {
					noWhere++
				} else {
					withWhere++
				}
				if sel.Parameters() > 0 {
					withParam++
				}
				for _, cond := range sel.Where {
					if cond.Operator == stmt.OpExists {
						withExists++
					}
					if cond.Value.Subquery > 0 && cond.Operator != stmt.OpExists {
						withSubquery++
					}
					if cond.Expression.HasAggregate() || cond.Value.Expression.HasAggregate() {
						withMisuse++
					}
					if cond.Expression.Random() || cond.Value.Expression.Random() {
						withRandom++
					}
					if isText(cond.Expression) || isText(cond.Value.Expression) {
						withText++
					}
					if isArithmetic(cond.Expression) || isArithmetic(cond.Value.Expression) {
						withArith++
					}
				}
			}
		}
		for name, n := range map[string]int{
			"single": single, "multi": multi, "aliased": aliased, "unaliased": unaliased,
			"orderedGroups": orderedGroups, "limitedGroups": limitedGroups,
			"noWhere": noWhere, "withWhere": withWhere, "withParam": withParam,
			"withSubquery": withSubquery, "withExists": withExists, "withArith": withArith,
			"withText": withText, "withRandom": withRandom, "withMisuse": withMisuse,
			"withSecondAgg": withSecondAgg, "withNonAggMisuse": withNonAggMisuse, "refused": refused,
			"countStar": countStar, "countArg": countArg, "minAgg": minAgg, "maxAgg": maxAgg, "sumAgg": sumAgg, "avgAgg": avgAgg,
			"nestedAgg": nestedAgg, "exprOverAgg": exprOverAgg, "valueBesideAgg": valueBesideAgg,
			"repeatedAgg": repeatedAgg, "aggSubSelect": aggSubSelect, "aggSubUpdate": aggSubUpdate,
			"aggSubDelete": aggSubDelete, "aggSubValueFirst": aggSubValueFirst, "aggSubEmpty": aggSubEmpty,
			"aggSubInAggSelect": aggSubInAggSelect, "aggArgConst": aggArgConst, "aggArgParam": aggArgParam,
			"aggArgExpr": aggArgExpr, "aggArgRandom": aggArgRandom,
		} {
			is.True(t, n > 0, fmt.Sprintf("%v = %v", name, n))
		}
	})

	t.Run("should distinguish NameOK, NameMissing, and NameMisuse in MissingColumn and MissingName", func(t *testing.T) {
		cols := []TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "a", Type: "INT"}}
		for _, tc := range []struct {
			src    string
			status NameStatus
			want   string
		}{
			{`select * from t where k = 1`, NameOK, ""},
			{`select min(missing) from t`, NameMissing, "missing"},
			{`select min(max(k)) from t`, NameMisuse, ""},
			{`select min(max(missing)) from t`, NameMissing, "missing"},
			{`select min(missing) from t where other = 1`, NameMissing, "missing"},
			{`select min(max(k)) from t where other = 1`, NameMisuse, ""},
			{`select min(k) from t where other = 1`, NameMissing, "other"},
			{`select min(k) as m from t where min(m) = 1`, NameMisuse, ""},
			{`select min(k) as m from t where min(m + nope) = 1`, NameMisuse, ""},
			{`select 1 as m, min(k) as m from t where min(m + nope) = 1`, NameMissing, "nope"},
			{`select * from t where count(*) is null`, NameMisuse, ""},
			{`select * from t where count(*) is null and "nope" = 1`, NameMisuse, ""},
			{`select * from t where count(*) is null and "nope" is null`, NameMissing, "nope"},
			{`select * from t where "nope" is null and count(*) is null`, NameMisuse, ""},
			{`select * from t where count(*) > 0 and "nope" = 1`, NameMisuse, ""},
			{`select * from t where "nope" = 1 and count(*) > 0`, NameMissing, "nope"},
			{`select * from t where "nope" is null and count(*) > 0`, NameMissing, "nope"},
			{`select count(*) from t where count(*) > 0 and "nope" = 1`, NameMissing, "nope"},
			{`select count(*) from t where count(*) is null and "nope" is null`, NameMissing, "nope"},
			{`select * from t where "nope" is null and exists (select * from t)`, NameMissing, "nope"},
			{`select * from t where count(*) is null and exists (select * from t)`, NameMisuse, ""},
			{`select * from t where count(*) > 0 order by "nope"`, NameMisuse, ""},
		} {
			s, err := stmt.Check(tc.src)
			is.NotError(t, err, tc.src)
			sel := s.(*stmt.Select)
			name, status := MissingColumn(cols, sel)
			is.Equal(t, tc.status, status, tc.src)
			is.Equal(t, tc.want, name.Value, tc.src)
			if tc.status == NameMisuse {
				// ConditionRule must stop at NameMisuse instead of calling WhereRule (which panics on expressions).
				is.Equal(t, "", ConditionRule("t", cols, sel, nil), tc.src)
			}
		}
		// DeleteRule stops on NameMisuse without calling WhereRule.
		del, err := stmt.Check(`delete from t where count(*) > 0 returning nope`)
		is.NotError(t, err)
		is.Equal(t, "", DeleteRule("t", cols, del.(*stmt.Delete), nil))

		for _, tc := range []struct {
			src    string
			status NameStatus
			want   string
		}{
			{`select * from t where a + 1 = 1`, NameOK, ""},
			{`select * from t where count(*) = 1`, NameMisuse, ""},
			{`select * from t where count(*) + "nope" = 1`, NameMissing, "nope"},
			{`select * from t where count(*) + ("nope" + 1) = 1`, NameMisuse, ""},
			{`select * from t where "nope" + count(*) = 1`, NameMissing, "nope"},
			{`select * from t where lower("nope") = 'a'`, NameMissing, "nope"},
		} {
			s, err := stmt.Check(tc.src)
			is.NotError(t, err, tc.src)
			name, status := MissingName(cols, s.(*stmt.Select).Where[0].Expression)
			is.Equal(t, tc.status, status, tc.src)
			is.Equal(t, tc.want, name.Value, tc.src)
		}
	})

	t.Run("should report HasAggregateIn across SELECT, UPDATE, DELETE, and upsert", func(t *testing.T) {
		for _, tc := range []struct {
			src  string
			want bool
		}{
			{`select k from t where count(*) > 0`, true},
			{`select k from t where k = 1`, false},
			{`update t set a = count(*)`, true},
			{`update t set a = 1 where count(*) > 0`, true},
			{`update t set a = 1 where k = 1`, false},
			{`delete from t where count(*) > 0`, true},
			{`insert into t values (1, 1) on conflict (k) do update set a = count(*)`, true},
			{`insert into t values (1, 1) on conflict (k) do update set a = 2 where count(*) > 0`, true},
			{`insert into t values (1, 1) on conflict (k) do update set a = 2`, false},
		} {
			s, err := stmt.Check(tc.src)
			is.NotError(t, err, tc.src)
			is.Equal(t, tc.want, HasAggregateIn(s), tc.src)
		}
		is.True(t, !HasAggregateIn(nil))
	})

	t.Run("should predict aggregate classes and argument refusals in SelectListRefusals", func(t *testing.T) {
		cols := []TableColumn{
			{Name: "k", Type: "INT", PrimaryKey: true},
			{Name: "i", Type: "INT"},
			{Name: "r", Type: "REAL"},
			{Name: "s", Type: "TEXT"},
			{Name: "b", Type: "BLOB"},
		}
		lookup := func(string) (string, []TableColumn) { return "t", cols }
		for _, tc := range []struct {
			src  string
			args []any
			want string
		}{
			{"select min(s) = 'x' from t", nil, ""},
			{"select max(b) = x'01' from t", nil, ""},
			{"select min(r) = 1.5 from t", nil, ""},
			{"select min(0.0 * -1) from t", nil, ""},
			{"select min(r * ?) from t", []any{nil}, ""},
			{"select count(r * i) from t", nil, ""},
			{"select count(s + 1) from t", nil, "s4ql: not supported: column of type TEXT in arithmetic (at offset 13)"},
			{"select min(r * i) from t", nil, ""},
			{"select max(i * 1.0) from t", nil, ""},
			{"select min(s) + 1 from t", nil, "s4ql: not supported: aggregate of type text in arithmetic (at offset 7)"},
			{"select max(b) + 1 from t", nil, "s4ql: not supported: aggregate of type blob in arithmetic (at offset 7)"},
			{"select min(i) || 'x' from t", nil, "s4ql: not supported: aggregate of type integer in a concatenation (at offset 7)"},
			{"select lower(min(b)) from t", nil, "s4ql: not supported: aggregate of type blob in a call of lower (at offset 13)"},
			{"select hex(min(i)) from t", nil, "s4ql: not supported: aggregate of type integer in a call of hex (at offset 11)"},
			{"select randomblob(min(r)) from t", nil, "s4ql: not supported: aggregate of type real as the length of randomblob (at offset 18)"},
			{"select min(i) = max(r) from t", nil, "s4ql: not supported: an integer compared with a real (at offset 7)"},
			{"select min(i) = max(s) from t", nil, "s4ql: not supported: an integer compared with text (at offset 7)"},
			{"select min(i + ?) = 'x' from t", []any{nil}, "s4ql: not supported: arithmetic of NULL compared with text (at offset 7)"},
			{"select min(s || ?) = 1 from t", []any{nil}, "s4ql: not supported: text compared with an integer (at offset 7)"},
			{"select min(?) = 'x' from t", []any{int64(5)}, "s4ql: not supported: an integer compared with text (at offset 7)"},
		} {
			s, err := stmt.Check(tc.src)
			is.NotError(t, err, tc.src)
			got := SelectListRefusals("t", cols, s, tc.args, lookup)
			if tc.want == "" {
				is.Equal(t, 0, len(got), fmt.Sprintf("%s: %v", tc.src, got))
			} else {
				is.EqualSlice(t, []string{tc.want}, got, tc.src)
			}
		}

		// quirkCode handles 1-argument aggregates without panicking, and RowWalk.Values checks
		// every IN / NOT IN element's 1-column record length in text order before later elements.
		w := &walk{limit: 1000}
		sAgg, err := stmt.Check("select min(k) from t")
		is.NotError(t, err)
		code, bound := w.quirkCode(sAgg.(*stmt.Select).Results[0].Value.Expression, nil)
		is.Equal(t, "", code)
		is.Equal(t, 0, len(bound))

		for _, tc := range []struct {
			src       string
			wantBound int
		}{
			{"select 'b' in (?)", 2},
			{"select 'b' in (?, 'b')", 4},
			{"select 'b' in (?, 'b', 'c')", 6},
			{"select 'b' not in (?, 'b')", 4},
		} {
			sIn, err := stmt.Check(tc.src)
			is.NotError(t, err, tc.src)
			rw := NewRowWalk(1000)
			caseText, bound := rw.Values([]stmt.Expression{sIn.(*stmt.Select).Results[0].Value.Expression}, []any{"x"})
			is.True(t, strings.Contains(caseText, "then 997"), fmt.Sprintf("%s: %s", tc.src, caseText))
			is.Equal(t, tc.wantBound, len(bound), tc.src)
		}
	})

	t.Run("should walk aggregate terms, outer aggregate expressions, and aggregate subquery refusals", func(t *testing.T) {
		cols := []TableColumn{
			{Name: "k", Type: "INT", PrimaryKey: true},
			{Name: "i", Type: "INT"},
			{Name: "r", Type: "REAL"},
			{Name: "s", Type: "TEXT"},
		}
		lookup := func(string) (string, []TableColumn) { return "t", cols }

		// AggregateTerms deduplicates outermost 1-arg aggregates in text order and skips count(*).
		sel, err := stmt.Check("select count(*), min(i + 1) + max(r), min(i + 1), count(s) from t")
		is.NotError(t, err)
		terms := AggregateTerms(sel.(*stmt.Select).Results)
		is.Equal(t, 3, len(terms))
		text0, _ := ExpressionText(terms[0], nil)
		text1, _ := ExpressionText(terms[1], nil)
		text2, _ := ExpressionText(terms[2], nil)
		is.Equal(t, `("i" + ?)`, text0)
		is.Equal(t, `"r"`, text1)
		is.Equal(t, `"s"`, text2)

		// RowWalk.AggregateValues walks outer expressions over aggregates without descending into
		// aggregate arguments.
		sel2, err := stmt.Check("select min(1 / i) + 1, count(*) / (2 - 2) from t")
		is.NotError(t, err)
		var outerExprs []stmt.Expression
		for _, rc := range sel2.(*stmt.Select).Results {
			outerExprs = append(outerExprs, rc.Value.Expression)
		}
		rw := NewRowWalk(1000)
		caseText, _ := rw.AggregateValues(outerExprs, nil)
		is.True(t, strings.Contains(caseText, `min((? / "i"))`), caseText)
		is.True(t, !strings.Contains(caseText, `"i" = 0`), caseText)
		is.True(t, strings.Contains(caseText, `(? - ?) = 0`), caseText)

		// CompetingSubqueryRefusal handles two misused aggregate subqueries, misused + wide * on
		// UPDATE/DELETE, ignores wide * on SELECT, and yields to outer aggregate misuse.
		for _, tc := range []struct {
			src  string
			want string
		}{
			{
				"select k from t where i = (select count(*) from t where count(*) > 0) and k = (select min(i) from t where min(i) > 0)",
				"s4ql: not supported: competing subquery errors in WHERE (at offset 78)",
			},
			{
				"update t set i = 1 where i = (select count(*) from t where count(*) > 0) and k = (select * from t)",
				"s4ql: not supported: competing subquery errors in WHERE (at offset 81)",
			},
			{
				"delete from t where i = (select * from t) and k = (select count(*) from t where count(*) > 0)",
				"s4ql: not supported: competing subquery errors in WHERE (at offset 50)",
			},
			{
				"select k from t where i = (select count(*) from t where count(*) > 0) and k = (select * from t)",
				"",
			},
			{
				"select count(*) from t where i = (select count(*) from t where count(*) > 0) and k = (select min(i) from t where min(i) > 0) and count(*) > 0",
				"",
			},
		} {
			s, err := stmt.Check(tc.src)
			is.NotError(t, err, tc.src)
			is.Equal(t, tc.want, CompetingSubqueryRefusal(s, lookup), tc.src)
		}

		// Aggregate scalar subqueries report bind-time refusals for type mismatch and inner alias in WHERE.
		for _, tc := range []struct {
			src  string
			args []any
			want string
		}{
			{
				"select k from t where s = (select count(*) from t)",
				nil,
				"s4ql: not supported: subquery 1, of an expression of type integer, compared with the column t.s of type TEXT",
			},
			{
				"update t set i = 1 where s = (select min(r) from t)",
				nil,
				"s4ql: not supported: subquery 1, of an expression of type real, compared with the column t.s of type TEXT",
			},
			{
				"delete from t where i = (select min(r * 1.0) from t)",
				nil,
				"s4ql: not supported: subquery 1, of an expression of type real, compared with the column t.i of type INT",
			},
			{
				"select k from t where i = (select count(*) as n from t where n > 0)",
				nil,
				"s4ql: not supported: alias in WHERE (at offset 61)",
			},
			{
				"select k from t where i = (select min(?) from t)",
				[]any{nil},
				"",
			},
			{
				"select k from t where s = (select min(1 + ?) from t)",
				[]any{nil},
				"s4ql: not supported: subquery 1, of an expression of type null, compared with the column t.s of type TEXT",
			},
		} {
			s, err := stmt.Check(tc.src)
			is.NotError(t, err, tc.src)
			got := slices.Concat(
				ArithmeticRefusals("t", cols, s, tc.args, false, lookup, nil),
				SelectListRefusals("t", cols, s, tc.args, lookup),
			)
			if tc.want == "" {
				is.Equal(t, 0, len(got), fmt.Sprintf("%s: %v", tc.src, got))
			} else {
				is.True(t, slices.Contains(got, tc.want), fmt.Sprintf("%s: got %v, want %q", tc.src, got, tc.want))
			}
		}
	})

	t.Run("should classify AggregateKinds and AggregateSubqueryUsesIndex accurately", func(t *testing.T) {
		sel, err := stmt.Check("select count(*), count(i), min(i) + 1, max(s), min(i), 7 from t")
		is.NotError(t, err)
		res := sel.(*stmt.Select).Results

		// Empty result: no rows, expression over results, value beside aggregate, repeated aggregate.
		emptyKinds := AggregateKinds(res, 0, 0, false, nil)
		for _, want := range []string{
			"count(*): ok, 0 rows on an empty table",
			"aggregates: expression over results",
			"aggregates: value beside aggregate",
			"aggregates: repeated aggregate",
			"aggregates: count(x) no rows",
			"aggregates: min(x) no rows",
			"aggregates: max(x) no rows",
		} {
			is.True(t, slices.Contains(emptyKinds, want), fmt.Sprintf("missing %q in %v", want, emptyKinds))
		}

		// All NULL on passing rows.
		allNull := AggregateKinds(res, 2, 2, false, [][]any{{nil, nil, nil}, {nil, nil, nil}})
		for _, want := range []string{"aggregates: count(x) all NULL", "aggregates: min(x) all NULL", "aggregates: max(x) all NULL"} {
			is.True(t, slices.Contains(allNull, want), fmt.Sprintf("missing %q in %v", want, allNull))
		}

		// Winner in the middle for min(i) ([5, 1, 9, nil]), tie at winner for max(s) (["z", "a", "z", "b"]).
		mixed := AggregateKinds(res, 4, 5, true, [][]any{
			{int64(5), int64(5), "z"},
			{int64(1), int64(1), "a"},
			{int64(9), int64(9), "z"},
			{nil, nil, "b"},
		})
		for _, want := range []string{
			"count(*): ok, some rows",
			"aggregates: count(x) integer",
			"aggregates: count(x) with NULL left out",
			"aggregates: min(x) integer",
			"aggregates: min(x) with NULL left out",
			"aggregates: max(x) text",
			"aggregates: min/max winner in the middle",
			"aggregates: min/max tie at winner",
		} {
			is.True(t, slices.Contains(mixed, want), fmt.Sprintf("missing %q in %v", want, mixed))
		}

		// Winner first and winner last.
		selMinMax, err := stmt.Check("select min(i), max(i) from t")
		is.NotError(t, err)
		firstLast := AggregateKinds(selMinMax.(*stmt.Select).Results, 3, 3, false, [][]any{
			{int64(1), int64(1)},
			{int64(2), int64(2)},
			{int64(3), int64(3)},
		})
		is.True(t, slices.Contains(firstLast, "aggregates: min/max winner first"), fmt.Sprint(firstLast))
		is.True(t, slices.Contains(firstLast, "aggregates: min/max winner last"), fmt.Sprint(firstLast))

		// AggregateSubqueryUsesIndex checks that the index's used prefix covers the aggregate-subquery column.
		cols := []TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "a", Type: "INT"}, {Name: "b", Type: "INT"}}
		idxs := []TableIndex{{Name: "t_a", Columns: []IndexKeyColumn{{Position: 1}}}}
		sSub, err := stmt.Check("select k from t where a = (select max(a) from t)")
		is.NotError(t, err)
		is.True(t, AggregateSubqueryUsesIndex(sSub, Access{Index: "t_a", Pins: []any{int64(1)}}, cols, idxs))
		is.True(t, !AggregateSubqueryUsesIndex(sSub, Access{Full: true}, cols, idxs))
		sOther, err := stmt.Check("select k from t where a = 1 and b = (select max(b) from t)")
		is.NotError(t, err)
		is.True(t, !AggregateSubqueryUsesIndex(sOther, Access{Index: "t_a", Pins: []any{int64(1)}}, cols, idxs))
	})
}
