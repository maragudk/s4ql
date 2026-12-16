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
					refused++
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
				if SecondAggregateRefusal(sel) != "" {
					withSecondAgg++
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

	t.Run("should handle count(*) in MissingColumn and MissingName without panicking or masking aggregate misuse", func(t *testing.T) {
		cols := []TableColumn{{Name: "k", Type: "INT", PrimaryKey: true}, {Name: "a", Type: "INT"}}
		for _, tc := range []struct {
			src  string
			want string
		}{
			{`select * from t where count(*) is null`, ""},
			{`select * from t where count(*) is null and "nope" = 1`, ""},
			{`select * from t where count(*) is null and "nope" is null`, "nope"},
			{`select * from t where "nope" is null and count(*) is null`, ""},
			{`select * from t where count(*) > 0 and "nope" = 1`, ""},
			{`select * from t where "nope" = 1 and count(*) > 0`, "nope"},
			{`select * from t where "nope" is null and count(*) > 0`, "nope"},
			{`select count(*) from t where count(*) > 0 and "nope" = 1`, "nope"},
			{`select count(*) from t where count(*) is null and "nope" is null`, "nope"},
			{`select * from t where "nope" is null and exists (select * from t)`, "nope"},
			{`select * from t where count(*) is null and exists (select * from t)`, ""},
		} {
			s, err := stmt.Check(tc.src)
			is.NotError(t, err, tc.src)
			name, missing := MissingColumn(cols, s.(*stmt.Select))
			if tc.want == "" {
				is.True(t, !missing, fmt.Sprintf("%q: got missing %q", tc.src, name.Value))
			} else {
				is.True(t, missing, tc.src)
				is.Equal(t, tc.want, name.Value, tc.src)
			}
		}
		for _, tc := range []struct {
			src  string
			want string
		}{
			{`select * from t where count(*) + "nope" = 1`, "nope"},
			{`select * from t where count(*) + ("nope" + 1) = 1`, ""},
			{`select * from t where "nope" + count(*) = 1`, "nope"},
			{`select * from t where lower("nope") = 'a'`, "nope"},
		} {
			s, err := stmt.Check(tc.src)
			is.NotError(t, err, tc.src)
			name, missing := MissingName(cols, s.(*stmt.Select).Where[0].Expression)
			if tc.want == "" {
				is.True(t, !missing, fmt.Sprintf("%q: got missing %q", tc.src, name.Value))
			} else {
				is.True(t, missing, tc.src)
				is.Equal(t, tc.want, name.Value, tc.src)
			}
		}
	})
}
