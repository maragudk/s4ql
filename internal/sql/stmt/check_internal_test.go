package stmt

import (
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/parser"
	"maragu.dev/s4ql/internal/sql/sqlerr"
)

func TestCheck_lengthLimit(t *testing.T) {
	is.Equal(t, 1_000_000_000, parser.MaxLength)
	for _, src := range []string{"select 1", "select 'ø'", "select 1; select 2", "selec !"} {
		is.NotError(t, checkWhole(src, len(src)), src)
		want := &sqlerr.Error{Code: 18, ExtendedCode: 18, Message: "statement too long", Offset: -1}
		err := checkWhole(src, len(src)-1)
		if got, ok := err.(*sqlerr.Error); !ok || *got != *want {
			t.Fatalf("%q gives %v, want %+v", src, err, *want)
		}
	}
}
