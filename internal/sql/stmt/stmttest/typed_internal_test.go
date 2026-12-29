package stmttest

import (
	"testing"

	"maragu.dev/is"
)

func TestTyped_Text_repeated(t *testing.T) {
	t.Run("should put a plain ? for a parameter, and not for the number of a second column of a name", func(t *testing.T) {
		y := Typed{statements: []typedStatement{{parameters: []typedParameter{{text: ":1"}, {text: "@name"}}}}}
		for s, want := range map[string]string{
			":1 , k INT":                    "? , k INT",
			"s TEXT, s:1 TEXT":              "s TEXT, s:1 TEXT",
			"k + :1 , k+:1 , k + @name:1 ":  "k + ? , k+? , k + ?:1 ",
			`near ":1": syntax error`:       `near "?": syntax error`,
			"lower(:1):1 , \"a b\":1 , x:2": "lower(?):1 , \"a b\":1 , x:2",
		} {
			is.Equal(t, want, y.Text(s), s)
		}
	})
}
