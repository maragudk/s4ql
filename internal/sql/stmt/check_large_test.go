//go:build s4ql_large_sql

package stmt_test

import (
	"errors"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/parser"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
)

// TestCheck_large exercises the real limit once with -tags s4ql_large_sql.
// The first byte is already a syntax error if the parser gets that far.
func TestCheck_large(t *testing.T) {
	src := strings.Repeat("!", parser.MaxLength+1)
	_, one := stmt.Check(src)
	parts, many := stmt.Split(src)
	is.Equal(t, 0, len(parts))
	for _, err := range []error{one, many} {
		got, ok := errors.AsType[*sqlerr.Error](err)
		is.True(t, ok)
		is.Equal(t, sqlerr.Error{Code: 18, ExtendedCode: 18, Message: "statement too long", Offset: -1}, *got)
	}
}
