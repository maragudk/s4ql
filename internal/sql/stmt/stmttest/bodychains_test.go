package stmttest_test

import (
	"fmt"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestSequence_bodyChains(t *testing.T) {
	t.Run("should write statements that the statement pass takes, over chains of each length", func(t *testing.T) {
		forms := map[string]int{}
		for k := range uint64(20) {
			q, err := stmttest.NewSequence(stmttest.BodyChain.Seed(k))
			is.NotError(t, err)
			for range 200 {
				c := q.Next()
				if c.Statements > 1 {
					// The setup, whose statements are of no form.
					continue
				}
				s, err := stmt.Check(c.Src)
				is.NotError(t, err, c.Src)
				if form := stmttest.BodyChainForm(s); form != "" {
					forms[form]++
				}
			}
		}
		for form, n := range map[string]int{
			"read": 300, "insert of the parents": 40, "insert over 2 bodies": 130, "insert over 3 bodies": 60, "insert over 4 bodies": 25, "insert over 5 bodies": 10, "insert over more bodies": 3,
			"select over 2 bodies": 200, "select over 3 bodies": 350, "select over 4 bodies": 190, "select over 5 bodies": 80, "select over more bodies": 45,
		} {
			is.True(t, forms[form] >= n, fmt.Sprint(form, ": ", forms[form]))
			delete(forms, form)
		}
		is.Equal(t, 0, len(forms))
	})
}

func TestBodiesTiedRefusals(t *testing.T) {
	for _, test := range []struct {
		name, src string
		// limits are the texts of the counts of the limits, each of which stands once in src.
		limits []string
	}{
		{"should refuse a LIMIT over a body", "select k from (select k from t) order by k limit 7", []string{"7"}},
		{"should refuse one in a body, and in an arm", "select k from (select k from (select k from t) order by k limit 7) union all select k from (select k from (select k from t) limit 8)", []string{"7", "8"}},
		{"should refuse one in a common table expression once", "with x as (select k from (select k from t) order by k limit 7) select k from x union all select k from x", []string{"7"}},
		{"should refuse one in the select of an insert", "insert into t select k from (select k from t) order by k limit 7", []string{"7"}},
		{"should refuse none over a table or of a compound", "select k from (select k from t order by k limit 7) union select k from (select k from t) order by 1 limit 8", nil},
		{"should refuse none without a LIMIT", "select k from (select k from t) order by k", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			var want []string
			for _, n := range test.limits {
				want = append(want, fmt.Sprintf("s4ql: not supported: %v (at offset %v)", stmttest.BodiesTied, strings.LastIndex(test.src, n)))
			}
			is.EqualSlice(t, want, stmttest.BodiesTiedRefusals(s))
		})
	}
}
