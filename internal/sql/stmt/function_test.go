package stmt_test

import (
	"fmt"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sqlite"
)

// arguments of f, n of them, as SQL writes them, with NULL at null, or -1 for none.
func arguments(f stmt.Function, n, null int) []string {
	samples := map[stmt.Argument]string{stmt.ArgText: "'a'", stmt.ArgTextOrBlob: "'a'", stmt.ArgInteger: "1", stmt.ArgNumber: "2", stmt.ArgAny: "1"}
	var texts []string
	for i := range n {
		text := samples[f.Argument(i)]
		switch {
		case i == null:
			text = "null"
		case f == stmt.FuncReplace && i == 1:
			// With an empty pattern, replace gives its text also for a NULL after it.
			text = "''"
		case f.ReadsJSON():
			text = `'"a"'`
			if i == 1 {
				text = "'$'"
			}
		}
		texts = append(texts, text)
	}
	return texts
}

func TestFunction_Computes(t *testing.T) {
	c, err := sqlite.Open(":memory:")
	is.NotError(t, err)
	t.Cleanup(func() { is.NotError(t, c.Close()) })
	// typeOf the value that SQLite gives the call, or the message of its error.
	typeOf := func(call string) string {
		s, err := c.Prepare("select typeof(" + call + ")")
		if err != nil {
			return err.Error()
		}
		defer func() { _ = s.Finalize() }()
		_, err = s.Step()
		is.NotError(t, err)
		return s.ColumnText(0)
	}

	// textOf a call of f, an operator of JSON as the function of its name, with any number of arguments.
	textOf := func(f stmt.Function, arguments []string) string {
		if f.ReadsJSON() {
			return `"` + f.String() + `"(` + strings.Join(arguments, ", ") + ")"
		}
		return f.Call(arguments...)
	}

	for f := stmt.FuncLower; f <= stmt.FuncMax; f++ {
		if !f.Computes() {
			continue
		}
		least, most := f.Arguments()
		t.Run(fmt.Sprintf("should have the arguments and the result of SQLite for %v", f.Call("x")), func(t *testing.T) {
			is.True(t, !f.Chooses() && !f.Current())
			want := map[stmt.Type]string{stmt.TypeInteger: "integer", stmt.TypeReal: "real", stmt.TypeText: "text", stmt.TypeBlob: "blob"}[f.Result()]
			if f.Result() == 0 {
				want = map[stmt.Argument]string{stmt.ArgTextOrBlob: "text", stmt.ArgNumber: "integer"}[f.Argument(0)]
			}
			for n := least; n <= max(most, least+2); n++ {
				call := textOf(f, arguments(f, n, -1))
				if most > 0 && n > most {
					if f.Cast() == 0 {
						is.True(t, strings.Contains(typeOf(call), "wrong number of arguments"), call)
					}
					continue
				}
				is.Equal(t, want, typeOf(call), call)
				for i := range n {
					call := textOf(f, arguments(f, n, i))
					is.Equal(t, f.GivesNull(i), typeOf(call) == "null", call)
				}
			}
			if least > 1 {
				call := textOf(f, arguments(f, least-1, -1))
				is.True(t, strings.Contains(typeOf(call), "wrong number of arguments"), call)
			}
		})
	}
}

func TestFunction_Cast(t *testing.T) {
	t.Run("should give the type of a cast, and none for another function", func(t *testing.T) {
		is.Equal(t, stmt.TypeInteger, stmt.FuncCastInteger.Cast())
		is.Equal(t, stmt.TypeReal, stmt.FuncCastReal.Cast())
		is.Equal(t, stmt.TypeText, stmt.FuncCastText.Cast())
		is.Equal(t, stmt.TypeBlob, stmt.FuncCastBlob.Cast())
		is.Equal(t, stmt.Type(0), stmt.FuncOctetLength.Cast())
		is.Equal(t, stmt.Type(0), stmt.FuncMin.Cast())
	})
}

func TestFunction_Call(t *testing.T) {
	t.Run("should write a call, and a cast with its type", func(t *testing.T) {
		is.Equal(t, "substr(v, 1)", stmt.FuncSubstr.Call("v, 1"))
		is.Equal(t, "cast(v as REAL)", stmt.FuncCastReal.Call("v"))
		is.Equal(t, "substr(v, 1)", stmt.FuncSubstr.Call("v", "1"))
		is.Equal(t, "(v ->> '$.a')", stmt.FuncJSONValue.Call("v", "'$.a'"))
	})
}
