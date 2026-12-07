package shapetest

import (
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/parser"
)

func TestObserve(t *testing.T) {
	t.Run("should probe the table in the database attached under the empty name, not the table of the same name in main", func(t *testing.T) {
		conn, err := openMemConn()
		is.NotError(t, err)
		defer func() { _ = conn.Close() }()
		is.NotError(t, conn.Exec(`attach ':memory:' as ""`))
		is.NotError(t, conn.Exec("create table main.t (a integer, b varchar(10), c blob)"))

		src := `create table "".t as select a, b, c from main.t`
		stmt, _, err := parser.Parse(src)
		is.NotError(t, err)
		sd := side{text: func(n ast.Node) string { return src[n.Bounds().Start:n.Bounds().End] }, masks: map[string]string{}}

		obs, err := observe(conn, stmt.Cmd, sd)
		is.NotError(t, err)

		// CREATE TABLE ... AS declares each column by its affinity, so the table in "" has the types
		// INT, TEXT, and none, where main.t has integer, varchar(10), and blob.
		var types []string
		for _, o := range obs {
			if line, ok := strings.CutPrefix(o, "column "); ok {
				types = append(types, strings.Split(line, "|")[2])
			}
		}
		is.EqualSlice(t, []string{"text:INT", "text:TEXT", "text:"}, types)
	})
}

func TestChecker_expr(t *testing.T) {
	t.Run("should not hit the cache when the same normalized text has a different printed AST", func(t *testing.T) {
		var c Checker
		defer c.Close()

		src1 := "select a + b * c"
		stmt1, _, err := parser.Parse(src1)
		is.NotError(t, err)
		eo1 := topExprs(stmt1)[0]

		r1, fault1 := c.expr(src1, eo1, eo1)
		is.Equal(t, "", fault1)
		is.True(t, !r1.Duplicate)
		is.True(t, r1.Bytecode)
		is.True(t, r1.Values > 0)

		src2 := "select x + y * z"
		stmt2, _, err := parser.Parse(src2)
		is.NotError(t, err)
		eo2 := topExprs(stmt2)[0]
		b2 := eo2.(*ast.Binary)
		rhs := b2.Y.(*ast.Binary)
		wrong := &ast.Binary{
			X:  &ast.Binary{X: b2.X, Op: b2.Op, Y: rhs.X},
			Op: rhs.Op,
			Y:  rhs.Y,
		}

		r2, fault2 := c.expr(src2, eo2, wrong)
		is.True(t, !r2.Duplicate)
		is.True(t, fault2 != "")
	})

	t.Run("should hit the cache when normalized text and printed AST match, preserving Forms", func(t *testing.T) {
		var c Checker
		defer c.Close()

		src1 := "select a + b"
		stmt1, _, err := parser.Parse(src1)
		is.NotError(t, err)
		eo1 := topExprs(stmt1)[0]

		r1, fault1 := c.expr(src1, eo1, eo1)
		is.Equal(t, "", fault1)
		is.True(t, !r1.Duplicate)
		is.True(t, r1.Bytecode)
		is.True(t, r1.Values > 0)
		is.EqualSlice(t, []string{"Binary +"}, r1.Forms)

		src2 := "select x + y"
		stmt2, _, err := parser.Parse(src2)
		is.NotError(t, err)
		eo2 := topExprs(stmt2)[0]

		r2, fault2 := c.expr(src2, eo2, eo2)
		is.Equal(t, "", fault2)
		is.True(t, r2.Duplicate)
		is.Equal(t, r1.Bytecode, r2.Bytecode)
		is.Equal(t, r1.Values, r2.Values)
		is.Equal(t, r1.Errors, r2.Errors)
		is.Equal(t, r1.Skipped, r2.Skipped)
		is.EqualSlice(t, []string{"Binary +"}, r2.Forms)

		wrapped := &ast.Paren{X: eo2}
		ast.SetSpan(wrapped, eo2.Bounds())

		r3, fault3 := c.expr(src2, wrapped, eo2)
		is.Equal(t, "", fault3)
		is.True(t, r3.Duplicate)
		is.Equal(t, r1.Bytecode, r3.Bytecode)
		is.Equal(t, r1.Values, r3.Values)
		is.Equal(t, r1.Errors, r3.Errors)
		is.Equal(t, r1.Skipped, r3.Skipped)
		is.EqualSlice(t, []string{"Binary +", "Paren"}, r3.Forms)

		// Also verify non-zero Errors and Skipped are copied on cache hits.
		errSrc1, errSrc2 := "select a + abs(-9223372036854775808)", "select x + abs(-9223372036854775808)"
		errStmt1, _, err := parser.Parse(errSrc1)
		is.NotError(t, err)
		errStmt2, _, err := parser.Parse(errSrc2)
		is.NotError(t, err)
		errExpr1, errExpr2 := topExprs(errStmt1)[0], topExprs(errStmt2)[0]
		er1, ef1 := c.expr(errSrc1, errExpr1, errExpr1)
		is.Equal(t, "", ef1)
		is.True(t, !er1.Duplicate)
		is.True(t, er1.Errors > 0)
		er2, ef2 := c.expr(errSrc2, errExpr2, errExpr2)
		is.Equal(t, "", ef2)
		is.True(t, er2.Duplicate)
		is.Equal(t, er1.Errors, er2.Errors)

		skipSrc1, skipSrc2 := "select a + random()", "select x + random()"
		skipStmt1, _, err := parser.Parse(skipSrc1)
		is.NotError(t, err)
		skipStmt2, _, err := parser.Parse(skipSrc2)
		is.NotError(t, err)
		skipExpr1, skipExpr2 := topExprs(skipStmt1)[0], topExprs(skipStmt2)[0]
		sr1, sf1 := c.expr(skipSrc1, skipExpr1, skipExpr1)
		is.Equal(t, "", sf1)
		is.True(t, !sr1.Duplicate)
		is.True(t, sr1.Skipped != "")
		sr2, sf2 := c.expr(skipSrc2, skipExpr2, skipExpr2)
		is.Equal(t, "", sf2)
		is.True(t, sr2.Duplicate)
		is.Equal(t, sr1.Skipped, sr2.Skipped)
	})
}
