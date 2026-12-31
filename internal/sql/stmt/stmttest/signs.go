package stmttest

import (
	"slices"
	"strings"

	"maragu.dev/s4ql/internal/sql/ast"
)

// signColumn is the column of a table with 1 or -1, by which a statement gives the zeros of a real column a sign: the column
// itself holds 0.0 alone.
const signColumn = "sg"

// storedSign gives the value of a real column and that of the [signColumn] of its row, for a value that can be -0.0.
func storedSign(real string) (stored, sign string) {
	if real == "-0.0" {
		return "0.0", "-1"
	}
	return real, "1"
}

// signedCall gives the call c with the reads of [signedReads] three times in four, and one time in six for a write, which fails for a -0.0.
func signedCall(r Rand, c Call, tables map[string]string) Call {
	if c.Query && r.IntN(4) > 0 || !c.Query && c.Statements == 0 && r.IntN(6) == 0 {
		c.Src = signedReads(c.Src, tables)
	}
	return c
}

// signedReads gives the statement src, in which each select reads the real column of a table times its [signColumn]: in its list, its
// GROUP BY, its HAVING, and with the name of the table in its ORDER BY. Its conditions read the column alone. tables gives the real
// column of each table that has a sign.
func signedReads(src string, tables map[string]string) string {
	e := editsOf(src)
	if e == nil {
		return src
	}
	ast.Walk(e.root, func(n ast.Node) bool {
		if core, ok := n.(*ast.SimpleSelect); ok && core.From != nil {
			e.sign(core, tables)
		}
		return true
	})
	return e.text(ast.Span{Start: 0, End: len(src)})
}

// signedItem is a table of a FROM: its name there, and its real column.
type signedItem struct{ name, column string }

// sign the columns that the select core itself reads.
func (e *edits) sign(core *ast.SimpleSelect, tables map[string]string) {
	var items []signedItem
	for _, i := range core.From.Items {
		s, ok := i.Source.(*ast.TableSource)
		if !ok {
			continue
		}
		name := unquoted(s.Name.Name.Text)
		column, ok := tables[name]
		if !ok {
			continue
		}
		if i.Alias.Present() {
			name = unquoted(i.Alias.Text)
		}
		items = append(items, signedItem{name, column})
	}
	// product gives the text of the column c times the sign, or "".
	product := func(c *ast.ColumnRef) string {
		at := slices.IndexFunc(items, func(i signedItem) bool {
			return i.column == unquoted(c.Column.Text) && (!c.Table.Present() || unquoted(c.Table.Text) == i.name)
		})
		switch {
		case at < 0:
			return ""
		case c.Table.Present():
			return e.text(c.Bounds()) + " * " + c.Table.Text + "." + signColumn
		}
		return e.text(c.Bounds()) + " * " + signColumn
	}
	var within func(n, parent ast.Node, ordered bool)
	within = func(n, parent ast.Node, ordered bool) {
		switch n := n.(type) {
		case *ast.Select:
			return
		case *ast.ColumnRef:
			if text := product(n); text != "" && (!ordered || n.Table.Present()) {
				switch parent.(type) {
				case *ast.Binary, *ast.Unary:
					text = "(" + text + ")"
				}
				e.replace(n.Bounds(), text)
			}
			return
		}
		for _, c := range ast.Children(n) {
			within(c, n, ordered)
		}
	}
	for _, r := range core.Columns {
		if c, ok := r.Expr.(*ast.ColumnRef); ok {
			if text := product(c); text != "" {
				if !r.Alias.Present() {
					text += " as " + c.Column.Text
				}
				e.replace(c.Bounds(), text)
			}
			continue
		}
		within(r, core, false)
	}
	if core.GroupBy != nil {
		within(core.GroupBy, core, false)
	}
	if core.Having != nil {
		within(core.Having, core, false)
	}
	if core.OrderBy != nil {
		within(core.OrderBy, core, true)
	}
}

// unsignedZeros gives the insert or the literal src with 0.0 in place of -0.0, which no REAL column takes.
func unsignedZeros(src string) string { return strings.ReplaceAll(src, "-0.0", "0.0") }
