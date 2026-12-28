package stmttest_test

import (
	"fmt"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestSequence_limitTexts(t *testing.T) {
	t.Run("should write statements that the statement pass takes, of every form by each thing that decides it, with each refusal and the statement that follows it", func(t *testing.T) {
		decided, refused, followed := map[string]int{}, map[string]int{}, map[string]int{}
		for k := range uint64(80) {
			q, err := stmttest.NewSequence(stmttest.LimitText.Seed(k))
			is.NotError(t, err)
			for range 200 {
				c := q.Next()
				if c.Statements > 0 {
					continue
				}
				s, err := stmt.Check(c.Src)
				is.NotError(t, err, c.Src)
				is.Equal(t, s.Parameters(), len(c.Args), c.Src)
				is.True(t, c.Supported, c.Src)
				is.True(t, c.Decided == "" || c.Refusal == "", c.Src)
				if c.Refusal != "" {
					refused[c.Refusal]++
				}
				if c.Follows != "" {
					followed[c.Follows]++
					is.True(t, c.Decided != "" || strings.HasPrefix(c.Follows, "groups: "), c.Src)
				}
				if c.Decided != "" {
					decided[c.Decided]++
				}
			}
		}
		how := []string{"an order", "a pin of a key", "a pin of a part of a key", "a pin of a unique set", "a pin of a part of a unique set"}
		for _, form := range []string{"select", "join", "subquery", "subquery of IN", "correlated subquery", "body", "window", "number", "distinct"} {
			for _, what := range how {
				is.True(t, decided[form+": "+what] > 0, fmt.Sprint(form, ": ", what))
			}
		}
		for _, form := range []string{"select", "join", "subquery", "subquery of IN", "correlated subquery", "distinct"} {
			is.True(t, decided[form+": a list"] > 0, form)
		}
		is.True(t, decided["EXISTS: no value of a row"] > 0)
		is.True(t, decided["correlated subquery: a column of the statement around it"] > 0)
		is.Equal(t, len(refused), len(followed))
		for _, why := range []string{"pin outside of an OR", "compare with = in place of IN", "compare with = in place of IS NULL", "compare with = in place of a range", "compare with a value in place of a column",
			"add the rest of a key or a unique set to the order", "list what the order or a condition decides", "list no REAL"} {
			is.True(t, refused["select: "+why] > 0, why)
		}
		is.True(t, refused["join: pin in WHERE in place of the ON of a left join"] > 0)
		is.True(t, refused["body: pin around the body in place of in it"] > 0)
	})
}
