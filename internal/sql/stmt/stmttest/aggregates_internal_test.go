package stmttest

import (
	"fmt"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
)

func TestAggregates(t *testing.T) {
	t.Run("should refuse every text in AggregateRefused as not supported", func(t *testing.T) {
		for _, form := range AggregateRefused {
			src := form
			if strings.Contains(form, "%") {
				src = fmt.Sprintf(form, "t1", "v1")
			}
			_, err := stmt.Check(src)
			is.True(t, err != nil, src)
			is.True(t, strings.HasPrefix(err.Error(), "s4ql: not supported:"), fmt.Sprintf("%q: %v", src, err))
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

	t.Run("should generate count(*) selects over every WHERE form, aliases, misuse, and refusals", func(t *testing.T) {
		var single, multi, aliased, unaliased, noWhere, withWhere, withParam, withSubquery, withExists, withArith, withText, withRandom, withMisuse, withSecondAgg, withNonAggMisuse, refused int
		for k := range uint64(30) {
			q, err := NewSequence(Aggregates.Seed(k))
			is.NotError(t, err)
			for range 60 {
				c := q.Next()
				s, err := stmt.Check(c.Src)
				if !c.Supported {
					is.True(t, err != nil, c.Src)
					if IsAggregateRefused(c.Src) {
						refused++
					}
					if strings.Contains(err.Error(), ": second aggregate in WHERE") {
						withSecondAgg++
					}
					continue
				}
				is.NotError(t, err, c.Src)
				sel, ok := s.(*stmt.Select)
				if !ok {
					switch st := s.(type) {
					case *stmt.Update:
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
						for _, cond := range st.Where {
							if cond.Expression.HasAggregate() || cond.Value.Expression.HasAggregate() {
								withNonAggMisuse++
							}
						}
					}
					continue
				}
				if !sel.HasAggregate() {
					for _, cond := range sel.Where {
						if cond.Expression.HasAggregate() || cond.Value.Expression.HasAggregate() {
							withNonAggMisuse++
						}
					}
					continue
				}
				is.Equal(t, 0, len(sel.OrderBy), c.Src)
				is.True(t, !sel.Limited(), c.Src)
				if len(sel.Results) == 1 {
					single++
				} else {
					multi++
				}
				for _, rc := range sel.Results {
					is.Equal(t, stmt.ExprAggregate, rc.Value.Expression.Kind, c.Src)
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
			"noWhere": noWhere, "withWhere": withWhere, "withParam": withParam,
			"withSubquery": withSubquery, "withExists": withExists, "withArith": withArith,
			"withText": withText, "withRandom": withRandom, "withMisuse": withMisuse,
			"withSecondAgg": withSecondAgg, "withNonAggMisuse": withNonAggMisuse, "refused": refused,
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
			{"select min(r * i) from t", nil, "s4ql: not supported: real expression in min or max (at offset 7)"},
			{"select max(i * 1.0) from t", nil, "s4ql: not supported: real expression in min or max (at offset 7)"},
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
}
