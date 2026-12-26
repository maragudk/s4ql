package stmttest_test

import (
	"fmt"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestSequence_insertSelects(t *testing.T) {
	t.Run("should write inserts of the rows of a select that the statement pass takes, and each refusal with its advice", func(t *testing.T) {
		inserts, refused, followed := map[string]int{}, map[string]int{}, map[string]int{}
		for k := range uint64(40) {
			q, err := stmttest.NewSequence(stmttest.InsertSelect.Seed(k))
			is.NotError(t, err)
			for range 200 {
				c := q.Next()
				s, err := stmt.Check(c.Src)
				if c.Refusal != "" {
					refused[c.Refusal]++
					is.True(t, c.Supported || err != nil && strings.Contains(err.Error(), c.Advice), c.Src)
				}
				if c.Supported {
					is.NotError(t, err, c.Src)
				}
				if c.Follows != "" {
					followed[c.Follows]++
				}
				insert, ok := s.(*stmt.Insert)
				if !ok || insert.Select == nil {
					continue
				}
				inserts["all"]++
				if insert.Conflict.Present() {
					inserts["ON CONFLICT"]++
				}
				if insert.Returning.Present() {
					inserts["RETURNING"]++
				}
				if insert.Select.Compound {
					inserts["compound"]++
				}
				if insert.Select.Body != nil {
					inserts["body"]++
				}
			}
		}
		for _, form := range []string{"ON CONFLICT", "RETURNING", "compound", "body"} {
			is.True(t, inserts[form]*20 >= inserts["all"], form)
		}
		is.True(t, inserts["all"] > 3000, fmt.Sprint(inserts))
		is.True(t, len(refused) > 4, fmt.Sprint(refused, followed))
		is.Equal(t, len(refused), len(followed))
	})
}
