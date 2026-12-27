package jsondoc_test

import (
	"errors"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/jsondoc"
)

func TestParsePath(t *testing.T) {
	t.Run("should refuse a path", func(t *testing.T) {
		tests := []struct{ path, reason string }{
			{path: ``, reason: "path without $"},
			{path: `a`, reason: "path without $"},
			{path: `a.b`, reason: "path without $"},
			{path: `1`, reason: "path without $"},
			{path: `[1]`, reason: "path without $"},
			{path: `a"b`, reason: "path without $"},
			{path: `$.`, reason: "path with a dot without a name"},
			{path: `$..a`, reason: "path with a dot without a name"},
			{path: `$.a b[0].c`, reason: "path with a name that needs quotes"},
			{path: `$.é`, reason: "path with a name that needs quotes"},
			{path: `$.a-b.x y`, reason: "path with a name that needs quotes"},
			{path: `$.1`, reason: "path with a name that needs quotes"},
			{path: `$.a\b`, reason: "path with a name that needs quotes"},
			{path: "$.a\tb", reason: "path with a name that needs quotes"},
			{path: "a\xffb", reason: "path without $"},
			{path: "$.a\xffb", reason: "path with a name that needs quotes"},
			{path: `$."a`, reason: "path with a name that does not end"},
			{path: `$."a\`, reason: "path with a name that does not end"},
			{path: `$."\q"`, reason: "path with a name in quotes that is no JSON string or has the character NUL"},
			{path: `$."\u0000"`, reason: "path with a name in quotes that is no JSON string or has the character NUL"},
			{path: `$."\ud83d"`, reason: "path with a name in quotes that is no JSON string or has the character NUL"},
			{path: `$[1`, reason: "path with an index that does not end"},
			{path: `$[]`, reason: "path with an index other than [n] or [#-n]"},
			{path: `$[-1]`, reason: "path with an index other than [n] or [#-n]"},
			{path: `$[ 1]`, reason: "path with an index other than [n] or [#-n]"},
			{path: `$[#-]`, reason: "path with an index other than [n] or [#-n]"},
			{path: `$[*]`, reason: "path with an index other than [n] or [#-n]"},
			{path: `$[#]`, reason: "path with [#], the place after the last element"},
			{path: `$[#-0]`, reason: "path with [#-0], the place after the last element"},
			{path: `$[01]`, reason: "path with an index with zeros before it"},
			{path: `$[00].a`, reason: "path with an index with zeros before it"},
			{path: `$.a[#-02]`, reason: "path with an index with zeros before it"},
			{path: `$[4294967296]`, reason: "path with an index beyond 32 bits"},
			{path: `$a`, reason: `path with a step other than .name, ."name", [n], or [#-n]`},
			{path: `$."a"b`, reason: `path with a step other than .name, ."name", [n], or [#-n]`},
			{path: `$ `, reason: `path with a step other than .name, ."name", [n], or [#-n]`},
		}
		for _, test := range tests {
			t.Run(test.path, func(t *testing.T) {
				_, err := jsondoc.ParsePath(test.path)
				pe, ok := errors.AsType[*jsondoc.PathError](err)
				is.True(t, ok)
				is.Equal(t, test.reason, pe.Reason)
			})
		}
	})

	t.Run("should refuse more than 100 steps", func(t *testing.T) {
		path := "$"
		for range 100 {
			path += "[0]"
		}
		_, err := jsondoc.ParsePath(path)
		is.NotError(t, err)
		_, err = jsondoc.ParsePath(path + ".a")
		is.Equal(t, "path of more than 100 steps", err.Error())
		// Without reading the rest of it, which is no path either.
		_, err = jsondoc.ParsePath(path + "..")
		is.Equal(t, "path of more than 100 steps", err.Error())
	})
}
