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
