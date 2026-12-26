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
		for _, name := range []string{"BETWEEN", "blob in sum", "NULL in arithmetic", "the named argument …", "row value; …"} {
			found := false
			for _, m := range messages {
				found = found || m.Text == name
			}
			is.True(t, found, name)
		}
		is.True(t, len(messages) > 700)
	})

	t.Run("should have advice for every refusal, its own or that of its entry", func(t *testing.T) {
		for _, m := range messages {
			if name, _, _ := strings.Cut(m.Text, "; "); strings.Trim(name, " "+refusaltest.Hole) == "" || strings.HasPrefix(name, " ") {
				// A part of another message.
				continue
			}
			r := stmt.RefusalOf(m.Text)
			switch {
			case r == nil:
				t.Errorf("%v: %q has no entry in stmt.Refusals: add one with what to write instead", m.At, m.Text)
			case !strings.Contains(m.Text, "; ") && r.Advice == "":
				t.Errorf("%v: %q has no advice, neither after \"; \" nor in its entry %q in stmt.Refusals", m.At, m.Text, r.Name)
			}
		}
	})

	t.Run("should have no entry that no refusal has, and no advice that no refusal gives", func(t *testing.T) {
		used, without := map[string]bool{}, map[string]bool{}
		for _, m := range messages {
			if r := stmt.RefusalOf(m.Text); r != nil {
				used[r.Name] = true
				without[r.Name] = without[r.Name] || !strings.Contains(m.Text, "; ")
			}
		}
		for _, r := range stmt.Refusals {
			switch {
			case !used[r.Name]:
				t.Errorf("no refusal has the name of the entry %q", r.Name)
			case r.Advice != "" && !without[r.Name]:
				t.Errorf("every refusal of the name of the entry %q has advice of its own, and the entry has some too", r.Name)
			}
		}
	})
}
