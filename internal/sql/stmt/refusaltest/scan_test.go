package refusaltest_test

import (
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/refusaltest"
)

// packages whose code gives refusals.
var packages = []string{"maragu.dev/s4ql/internal/sql/stmt", "maragu.dev/s4ql/internal/expr", "maragu.dev/s4ql/internal/engine", "maragu.dev/s4ql"}

func TestScan(t *testing.T) {
	messages, err := refusaltest.Scan(".", packages...)
	is.NotError(t, err)

	t.Run("should find the refusals of every package", func(t *testing.T) {
		for _, name := range []string{"BETWEEN", "blob in sum", "NULL in arithmetic", "the argument named … of type []byte, which is nil", "row value", "correlated subquery in HAVING"} {
			found := false
			for _, m := range messages {
				found = found || m.Text == name
			}
			is.True(t, found, name)
		}
		is.True(t, len(messages) > 700)
	})

	used := map[string]bool{}
	t.Run("should find no refusal without an entry in stmt.Refusals", func(t *testing.T) {
		for _, m := range messages {
			if r := stmt.RefusalOf(m.Text); r != nil {
				used[r.Name] = true
			} else if !unreachable(m.Text) {
				t.Errorf("%v: %q has no entry in stmt.Refusals", m.At, m.Text)
			}
		}
	})

	t.Run("should find a refusal for every entry of stmt.Refusals", func(t *testing.T) {
		for _, r := range stmt.Refusals {
			if !used[r.Name] {
				t.Errorf("no refusal has the name of the entry %q", r.Name)
			}
		}
	})

	t.Run("should find no refusal that says more than what is not supported", func(t *testing.T) {
		for _, m := range messages {
			is.True(t, !strings.Contains(m.Text, ";"), m.At, m.Text)
		}
	})
}

// unreachable reports whether no statement leads to the text, which a part that the code computes leaves out, or is a
// part alone, or which has two parts that never meet.
func unreachable(text string) bool {
	return strings.Trim(text, refusaltest.Hole) == "" || text == "NOT "+refusaltest.Hole ||
		strings.HasPrefix(text, " ") || strings.HasSuffix(text, " ") || strings.Contains(text, "  ") ||
		strings.HasSuffix(text, "at the root") || strings.HasPrefix(text, "subquery in the ON of a LEFT JOIN") && strings.Contains(text, "a table outside it")
}
