package drivercheck_test

import (
	"fmt"
	"strings"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// reachRename counts what the statement s of the text src, whose outcome is got, does with a name: a rename by its
// outcome, and a statement that names what a rename named.
func (p *pair) reachRename(src string, s stmt.Statement, got outcome) {
	p.tb.Helper()
	outcome := "ok"
	if got.failed != "" {
		outcome = messageKind(got.err)
	}
	what := ""
	switch s.(type) {
	case *stmt.RenameColumn:
		what = "rename of a column"
	case *stmt.RenameTable:
		what = "rename of a table"
	default:
		if !stmttest.NamesRenamed(src) {
			return
		}
		what = strings.ToLower(strings.TrimPrefix(fmt.Sprintf("%T", s), "*stmt.")) + " that names what a rename named"
	}
	p.y.reached("renames: " + what + ": " + outcome)
}
