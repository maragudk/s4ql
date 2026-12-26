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
	t.Run("should give docs/dialect.md as it is, so that the page lists every refusal with its advice", func(t *testing.T) {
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
			names += strings.Count(refusaltest.Page(clause), "**") / 2
		}
		is.Equal(t, len(stmt.Refusals), names)
	})

	t.Run("should give the statement of the message and what must hold for it", func(t *testing.T) {
		is.True(t, strings.Contains(refusaltest.Page(stmt.ClauseWhere),
			"  `select id from users where active = true` → `select id from users where active = 1`, if no table of it has a column named true or false\n"))
	})
}
