package jsondoc_test

import (
	"errors"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/jsondoc"
	"maragu.dev/s4ql/internal/sqlite"
)

func TestParsePath(t *testing.T) {
	t.Run("should refuse a path, and name the one that gives the same in SQLite", func(t *testing.T) {
		tests := []struct{ path, reason, instead string }{
			{path: ``, reason: "path without $"},
			{path: `a`, reason: "path without $", instead: `$.a`},
			{path: `a.b`, reason: "path without $", instead: `$."a.b"`},
			{path: `1`, reason: "path without $", instead: `$."1"`},
			{path: `[1]`, reason: "path without $", instead: `$[1]`},
			{path: `a"b`, reason: "path without $"},
			{path: `$.`, reason: "path with a dot without a name"},
			{path: `$..a`, reason: "path with a dot without a name"},
			{path: `$.a b[0].c`, reason: "path with a name that needs quotes", instead: `$."a b"[0].c`},
			{path: `$.é`, reason: "path with a name that needs quotes", instead: `$."é"`},
			{path: `$.a-b.x y`, reason: "path with a name that needs quotes", instead: `$."a-b"."x y"`},
			{path: `$.1`, reason: "path with a name that needs quotes", instead: `$."1"`},
			{path: `$.a\b`, reason: "path with a name that needs quotes"},
			{path: "$.a\tb", reason: "path with a name that needs quotes", instead: `$."a\tb"`},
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
			{path: `$[01]`, reason: "path with an index with zeros before it", instead: `$[1]`},
			{path: `$[00].a`, reason: "path with an index with zeros before it", instead: `$[0].a`},
			{path: `$.a[#-02]`, reason: "path with an index with zeros before it", instead: `$.a[#-2]`},
			{path: `$[4294967296]`, reason: "path with an index beyond 32 bits"},
			{path: `$a`, reason: `path with a step other than .name, ."name", [n], or [#-n]`},
			{path: `$."a"b`, reason: `path with a step other than .name, ."name", [n], or [#-n]`},
			{path: `$ `, reason: `path with a step other than .name, ."name", [n], or [#-n]`},
		}
		conn, err := sqlite.Open(":memory:")
		is.NotError(t, err)
		t.Cleanup(func() { is.NotError(t, conn.Close()) })
		for _, test := range tests {
			t.Run(test.path, func(t *testing.T) {
				_, err := jsondoc.ParsePath(test.path)
				pe, ok := errors.AsType[*jsondoc.PathError](err)
				is.True(t, ok)
				is.Equal(t, test.reason, pe.Reason)
				is.Equal(t, test.instead, pe.Instead)
				if test.instead == "" {
					return
				}
				_, err = jsondoc.ParsePath(test.instead)
				is.NotError(t, err)
				s, err := conn.Prepare("select d -> ?1 is d -> ?2 and count(d -> ?1) over () > 0 from (select ?3 as d)")
				is.NotError(t, err)
				defer func() { _ = s.Finalize() }()
				// Each path of the test finds one of these.
				found := false
				for _, d := range []string{`{"a":1,"b":2}`, `{"a.b":1,"a":{"b":2}}`, `{"1":5}`, `[7,8,9]`, `{"a b":[{"c":1}],"é":2,"a-b":{"x y":3}}`, `[{"a":4}]`, `{"a":[1,2,3]}`, `{"a\tb":1}`} {
					is.NotError(t, s.Reset())
					is.NotError(t, s.BindText(1, test.path))
					is.NotError(t, s.BindText(2, test.instead))
					is.NotError(t, s.BindText(3, d))
					_, err := s.Step()
					is.NotError(t, err)
					found = found || s.ColumnInt64(0) == 1
				}
				is.True(t, found)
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
		_, err = jsondoc.ParsePath("$" + strings.Repeat(".a b", 101) + "..")
		is.Equal(t, "path of more than 100 steps", err.Error())
	})
}

func TestJoin(t *testing.T) {
	t.Run("should give one path to what the second finds in what the first finds", func(t *testing.T) {
		is.Equal(t, `$.a[0].b`, jsondoc.Join(`$.a`, `$[0].b`))
		is.Equal(t, `$.a`, jsondoc.Join(`$`, `$.a`))
	})
}
