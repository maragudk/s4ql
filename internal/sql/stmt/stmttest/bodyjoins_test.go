package stmttest_test

import (
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestSequence_bodyJoins(t *testing.T) {
	t.Run("should write joins of bodies that the statement pass takes, and each refusal with its advice", func(t *testing.T) {
		forms, refused, followed := map[string]int{}, map[string]int{}, map[string]int{}
		for k := range uint64(40) {
			q, err := stmttest.NewSequence(stmttest.BodyJoins.Seed(k))
			is.NotError(t, err)
			for range 200 {
				c := q.Next()
				s, err := stmt.Check(c.Src)
				if c.Refusal != "" {
					refused[c.Refusal]++
					if !c.Supported {
						is.True(t, err != nil && strings.Contains(err.Error(), c.Advice), c.Src)
					}
				}
				if c.Supported {
					is.NotError(t, err, c.Src)
				}
				if c.Follows != "" {
					followed[c.Follows]++
				}
				sel, ok := s.(*stmt.Select)
				if !ok || !sel.JoinsBody() {
					continue
				}
				for i, b := range sel.Bodies() {
					if b == nil {
						continue
					}
					switch {
					case i == 0:
						forms["the first item"]++
					case sel.Joins[i-1].Left:
						forms["the right of a left join"]++
					default:
						forms["a later item"]++
					}
					if b.Shared {
						forms["shared"]++
					}
				}
			}
		}
		for _, form := range []string{"the first item", "the right of a left join", "a later item", "shared"} {
			is.True(t, forms[form] >= 500, form, forms[form])
		}
		is.Equal(t, 7, len(refused))
		is.Equal(t, 7, len(followed))
	})
}
