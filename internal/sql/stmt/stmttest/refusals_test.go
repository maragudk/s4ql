package stmttest_test

import (
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

func TestSequence_refusals(t *testing.T) {
	t.Run("should write refused statements with their advice, and the statement of a message after it", func(t *testing.T) {
		refused := map[string]int{}
		var followed, named int
		for k := range uint64(20) {
			q, err := stmttest.NewSequence(stmttest.Refusals.Seed(k))
			is.NotError(t, err)
			var last stmttest.Call
			for range 200 {
				c := q.Next()
				if last.Refused != nil && last.Refusal == "with a statement" {
					named++
					src, _, ok := stmttest.FollowStatement(messageOf(t, last.Src), last.Src, last.Args)
					is.True(t, ok, last.Src)
					if src == c.Src {
						followed++
					}
				}
				last = c
				if c.Refused == nil {
					continue
				}
				refused[c.Refusal]++
				is.True(t, strings.Contains(messageOf(t, c.Src), c.Advice), c.Src)
			}
		}
		is.Equal(t, 3, len(refused))
		is.True(t, named > 0 && followed == named)
	})
}

// messageOf the refusal of src.
func messageOf(t testing.TB, src string) string {
	t.Helper()
	_, err := stmt.Check(src)
	is.Error(t, stmt.ErrNotSupported, err)
	return err.Error()
}
