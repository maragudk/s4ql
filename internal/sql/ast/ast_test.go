package ast_test

import (
	"runtime/debug"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/token"
)

func TestToken(t *testing.T) {
	t.Run("should be absent as the zero value", func(t *testing.T) {
		is.True(t, !ast.Token{}.Present())
		is.Equal(t, "<absent>", ast.Token{}.String())
	})

	t.Run("should end after its text", func(t *testing.T) {
		tok := ast.Token{Kind: token.ID, Offset: 7, Text: `"a b"`}
		is.True(t, tok.Present())
		is.Equal(t, 12, tok.End())
		is.Equal(t, `"a b"`, tok.String())
	})
}

func TestWalk(t *testing.T) {
	t.Run("should visit every node in depth-first order, and skip the children when told", func(t *testing.T) {
		stmt, _ := parse(t, "select a + 1, b from t")
		var kinds []string
		ast.Walk(stmt, func(n ast.Node) bool {
			kinds = append(kinds, typeName(n))
			_, isBinary := n.(*ast.Binary)
			return !isBinary
		})
		is.EqualSlice(t, []string{"Statement", "SelectCmd", "Select", "SimpleSelect", "ResultColumn", "Binary",
			"ResultColumn", "ColumnRef", "From", "FromItem", "TableSource"}, kinds)
	})

	t.Run("should visit a chain of operators in bounded stack, however long it is, and its nodes in the order of the text's tree", func(t *testing.T) {
		// A stack that overflows ends the process.
		defer debug.SetMaxStack(debug.SetMaxStack(8 << 20))
		const n = 300_000
		leaf := func(i int) ast.Expr { return &ast.Literal{Value: ast.Token{Kind: token.Integer, Offset: i}} }
		x := leaf(0)
		for i := range n {
			x = &ast.Binary{X: x, Op: ast.Token{Kind: token.Plus}, Y: leaf(i + 1)}
		}
		var binaries, leaves int
		ast.Walk(x, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.Binary:
				is.Equal(t, 0, leaves)
				binaries++
			case *ast.Literal:
				is.Equal(t, leaves, n.Value.Offset)
				leaves++
			}
			return true
		})
		is.Equal(t, n, binaries)
		is.Equal(t, n+1, leaves)
	})

	t.Run("should give the tokens of the whole tree in order", func(t *testing.T) {
		stmt, read := parse(t, "select a + 1 from t;")
		is.EqualSlice(t, read, ast.AllTokens(stmt))
		is.Equal(t, 1, len(ast.Tokens(stmt)))
		is.Equal(t, ";", ast.Tokens(stmt)[0].Text)
		children := ast.Children(stmt.Cmd.(*ast.SelectCmd).Select.First)
		is.Equal(t, 2, len(children))
		is.Equal(t, "ResultColumn", typeName(children[0]))
		is.Equal(t, "From", typeName(children[1]))
	})

	t.Run("should visit nothing from a nil node", func(t *testing.T) {
		ast.Walk(nil, func(ast.Node) bool {
			t.Fatal("visited")
			return true
		})
	})

	t.Run("should leave out a nil element of a list of nodes", func(t *testing.T) {
		row := &ast.Row{Exprs: []ast.Expr{nil, &ast.Literal{Value: ast.Token{Kind: token.Integer, Offset: 1, Text: "1"}}}}
		is.Equal(t, 1, len(ast.Children(row)))
		is.Equal(t, "Row{Exprs: [nil, Literal{Value: 1}]}", ast.Dump(row))
	})

	t.Run("should give the own tokens of a node by offset, whatever the order of its fields", func(t *testing.T) {
		// A Limit with its operands swapped by hand: the comma comes before the LIMIT in the text.
		l := &ast.Limit{
			Limit: ast.Token{Kind: token.Limit, Offset: 10, Text: "limit"},
			Sep:   ast.Token{Kind: token.Comma, Offset: 2, Text: ","},
		}
		tokens := ast.Tokens(l)
		is.Equal(t, 2, len(tokens))
		is.Equal(t, ",", tokens[0].Text)
		is.Equal(t, "limit", tokens[1].Text)
	})
}

func TestDump(t *testing.T) {
	t.Run("should write the fields that are present, structs that are not nodes in braces", func(t *testing.T) {
		stmt, _ := parse(t, "drop table if exists s.t")
		is.Equal(t, "Statement{Cmd: Drop{Drop: drop, Object: table, IfExists: {If: if, Exists: exists}, Name: {Schema: s, Dot: ., Name: t}}}", ast.Dump(stmt))
	})
}

func typeName(n ast.Node) string {
	d := ast.Dump(n)
	for i, c := range d {
		if c == '{' {
			return d[:i]
		}
	}
	return d
}
