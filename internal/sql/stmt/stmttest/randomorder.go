package stmttest

import (
	"strings"

	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/parser"
)

// OrderedAtRandom reports whether the statement of src is a select with ORDER BY random(), which leaves the order of its rows open.
func OrderedAtRandom(src string) bool {
	if !strings.Contains(strings.ToLower(src), "random()") {
		return false
	}
	root, _, err := parser.Parse(src)
	if err != nil || root == nil {
		return false
	}
	c, ok := root.Cmd.(*ast.SelectCmd)
	if !ok {
		return false
	}
	s, ok := c.Select.First.(*ast.SimpleSelect)
	if !ok || s.OrderBy == nil || len(s.OrderBy.Terms) != 1 {
		return false
	}
	f, ok := s.OrderBy.Terms[0].X.(*ast.FuncCall)
	return ok && strings.EqualFold(f.Name.Text, "random")
}
