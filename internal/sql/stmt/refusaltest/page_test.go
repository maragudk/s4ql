package refusaltest_test

import (
	"flag"
	"os"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/refusaltest"
)

var update = flag.Bool("update", false, "write the generated parts of docs/dialect.md anew")

func TestDocument(t *testing.T) {
	t.Run("should give docs/dialect.md as it is, so that the page lists every refusal", func(t *testing.T) {
		const name = "../../../../docs/dialect.md"
		b, err := os.ReadFile(name)
		is.NotError(t, err)
		page, err := refusaltest.Document(string(b))
		is.NotError(t, err)
		if *update {
			is.NotError(t, os.WriteFile(name, []byte(page), 0o644))
			return
		}
		is.True(t, page == string(b), "docs/dialect.md is not what internal/sql/stmt/refusals.go says: run go test ./internal/sql/stmt/refusaltest -run TestDocument -update")
	})

	t.Run("should give an error for a page without the part of a clause", func(t *testing.T) {
		_, err := refusaltest.Document("<!-- tables -->\n<!-- end -->\n")
		is.Equal(t, `no marker "refused: Statements"`, err.Error())
	})
}

func TestPage(t *testing.T) {
	t.Run("should name every refusal of every clause once", func(t *testing.T) {
		var names int
		for _, clause := range stmt.Clauses {
			names += strings.Count("\n"+refusaltest.Page(clause), "\n- ")
		}
		is.Equal(t, len(stmt.Refusals), names)
	})

	t.Run("should give the form with its example, and the form alone without one", func(t *testing.T) {
		is.True(t, strings.Contains(refusaltest.Page(stmt.ClauseWhere), "- BETWEEN: `select id from posts where views between 5 and 20`\n"))
		is.True(t, strings.Contains(refusaltest.Page(stmt.ClauseSelect), "- alias in ON\n"))
	})
}
