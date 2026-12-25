package jsondoc_test

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/jsondoc"
	"maragu.dev/s4ql/internal/jsondoc/jsondoctest"
	"maragu.dev/s4ql/internal/sqlite"
)

func TestFind(t *testing.T) {
	const doc = ` { "a" : [ 1 , 2.50 , "x\u0041" , null ] , "b.c" : { "d" : true } , "" : -0 , "\u00e9" : { } } `

	t.Run("should give the value at the path", func(t *testing.T) {
		tests := []struct {
			path string
			kind jsondoc.Kind
			json string
		}{
			{path: `$`, kind: jsondoc.Object, json: `{"a":[1,2.50,"x\u0041",null],"b.c":{"d":true},"":-0,"\u00e9":{}}`},
			{path: `$.a`, kind: jsondoc.Array, json: `[1,2.50,"x\u0041",null]`},
			{path: `$.a[0]`, kind: jsondoc.Integer, json: `1`},
			{path: `$.a[1]`, kind: jsondoc.Real, json: `2.50`},
			{path: `$.a[2]`, kind: jsondoc.String, json: `"x\u0041"`},
			{path: `$.a[#-1]`, kind: jsondoc.Null, json: `null`},
			{path: `$.a[#-4]`, kind: jsondoc.Integer, json: `1`},
			{path: `$."b.c".d`, kind: jsondoc.Boolean, json: `true`},
			{path: `$.""`, kind: jsondoc.Integer, json: `-0`},
			{path: `$."é"`, kind: jsondoc.Object, json: `{}`},
		}
		for _, test := range tests {
			t.Run(test.path, func(t *testing.T) {
				p, err := jsondoc.ParsePath(test.path)
				is.NotError(t, err)
				v, ok, err := jsondoc.Find(doc, p)
				is.NotError(t, err)
				is.True(t, ok)
				is.Equal(t, test.kind, v.Kind)
				is.Equal(t, test.json, v.JSON())
			})
		}
	})

	t.Run("should find nothing where the document has no value at the path", func(t *testing.T) {
		for _, path := range []string{`$.b`, `$.a[4]`, `$.a[#-5]`, `$.a.b`, `$[0]`, `$."b.c"[0]`, `$.A`} {
			p, err := jsondoc.ParsePath(path)
			is.NotError(t, err)
			_, ok, err := jsondoc.Find(doc, p)
			is.NotError(t, err)
			is.True(t, !ok, path)
		}
	})

	t.Run("should refuse a text that is no strict document, wherever its fault is", func(t *testing.T) {
		p, err := jsondoc.ParsePath(`$.a`)
		is.NotError(t, err)
		tests := []struct {
			doc string
			err error
		}{
			{doc: ``, err: jsondoc.ErrMalformed},
			{doc: `nope`, err: jsondoc.ErrMalformed},
			{doc: `{"a":1`, err: jsondoc.ErrMalformed},
			{doc: `{"a":1} x`, err: jsondoc.ErrMalformed},
			{doc: strings.Repeat("[", 1001) + strings.Repeat("]", 1001), err: jsondoc.ErrMalformed},
			{doc: `{"a":1,}`, err: jsondoc.ErrJSON5},
			{doc: `{a:1}`, err: jsondoc.ErrJSON5},
			{doc: `{"a":1} // x`, err: jsondoc.ErrJSON5},
			{doc: `{"a":1,"a":1}`, err: jsondoc.ErrDuplicateName},
			{doc: `{"a":1,"b":[{"c":1,"\u0063":1}]}`, err: jsondoc.ErrDuplicateName},
			{doc: `{"a":1,"b":"\ud83d"}`, err: jsondoc.ErrSurrogate},
			{doc: `{"a":1,"\udc00":1}`, err: jsondoc.ErrSurrogate},
			{doc: `{"a":1,"b\u0000c":1}`, err: jsondoc.ErrNULName},
		}
		for _, test := range tests {
			t.Run(test.doc[:min(len(test.doc), 40)], func(t *testing.T) {
				_, _, err := jsondoc.Find(test.doc, p)
				is.Error(t, test.err, err)
			})
		}
	})

	t.Run("should tell the name U+99999, written as an escape, from the empty one", func(t *testing.T) {
		j := newJudge(t)
		const doc = `{"\uda26\udd99":1,"":2}`
		for path, want := range map[string]string{`$.""`: "2", `$."\uda26\udd99"`: "1"} {
			p, err := jsondoc.ParsePath(path)
			is.NotError(t, err)
			v, _, err := jsondoc.Find(doc, p)
			is.NotError(t, err)
			is.Equal(t, want, v.JSON())
			is.NotError(t, j.step(t, j.arrow, doc, path))
			is.Equal(t, want, j.arrow.ColumnText(0))
		}
	})

	t.Run("should take a document of 1,000 levels", func(t *testing.T) {
		_, ok, err := jsondoc.Find(strings.Repeat("[", 1000)+strings.Repeat("]", 1000), jsondoc.Path{})
		is.NotError(t, err)
		is.True(t, ok)
	})

	t.Run("should give what SQLite gives, or an error of a document that is not strict", func(t *testing.T) {
		j := newJudge(t)
		r := rand.New(rand.NewPCG(1, 2))
		kinds := []jsondoctest.Kind{jsondoctest.Strict, jsondoctest.Strict, jsondoctest.Duplicate, jsondoctest.Odd, jsondoctest.JSON5, jsondoctest.JSON5, jsondoctest.Mutated, jsondoctest.Mutated, jsondoctest.Mutated}
		n := 40_000
		if testing.Short() {
			n = 10_000
		}
		reached := map[string]int{}
		for range n {
			kind := kinds[r.IntN(len(kinds))]
			if r.IntN(200) == 0 {
				kind = jsondoctest.Kind(int(jsondoctest.Broken) + r.IntN(2))
			}
			reached[j.compare(t, jsondoctest.Document(r, kind), jsondoctest.Path(r))]++
		}
		t.Log(reached)
		for _, reason := range []string{"found", "missing", jsondoctest.ReasonMalformed, jsondoctest.ReasonJSON5, jsondoctest.ReasonDuplicate, jsondoctest.ReasonSurrogate, jsondoctest.ReasonNUL} {
			is.True(t, reached[reason] >= 20, reason)
		}
	})
}

func TestValue(t *testing.T) {
	find := func(t *testing.T, doc string) jsondoc.Value {
		t.Helper()
		v, ok, err := jsondoc.Find(doc, jsondoc.Path{})
		is.NotError(t, err)
		is.True(t, ok)
		return v
	}

	t.Run("should decode the escapes of a string", func(t *testing.T) {
		s, ok := find(t, `"a\u00e9\n\"\ud83d\ude42\/"`).Text()
		is.True(t, ok)
		is.Equal(t, "aé\n\"🙂/", s)
	})

	t.Run("should give no text for a string with NUL or with an escape that SQLite drops", func(t *testing.T) {
		for _, doc := range []string{`"a\u0000"`, `"\uda26\udd99"`} {
			_, ok := find(t, doc).Text()
			is.True(t, !ok, doc)
		}
	})

	t.Run("should give an integer of 64 bits only", func(t *testing.T) {
		i, ok := find(t, `-9223372036854775808`).Integer()
		is.True(t, ok)
		is.Equal(t, int64(-9223372036854775808), i)
		_, ok = find(t, `9223372036854775808`).Integer()
		is.True(t, !ok)
	})
}

func TestIsCompact(t *testing.T) {
	t.Run("should be true for what JSON gives, and false for anything else", func(t *testing.T) {
		for _, s := range []string{`1`, `"x"`, `[]`, `{"a":[1,null]}`, `null`} {
			is.True(t, jsondoc.IsCompact(s), s)
		}
		for _, s := range []string{``, `x`, ` 1`, `[1, 2]`, `'x'`, `{"a":1,"a":1}`} {
			is.True(t, !jsondoc.IsCompact(s), s)
		}
	})
}

// judge compares [jsondoc.Find] with SQLite.
type judge struct {
	arrow, value, reason *sqlite.Stmt
}

func newJudge(t testing.TB) *judge {
	t.Helper()
	conn, err := sqlite.Open(":memory:")
	is.NotError(t, err)
	t.Cleanup(func() { is.NotError(t, conn.Close()) })
	prepare := func(src string) *sqlite.Stmt {
		s, err := conn.Prepare(src)
		is.NotError(t, err)
		t.Cleanup(func() { _ = s.Finalize() })
		return s
	}
	return &judge{
		arrow:  prepare("select ?1 -> ?2, json_type(?1, ?2)"),
		value:  prepare("select ?1 ->> ?2"),
		reason: prepare("select " + jsondoctest.Reason("?1")),
	}
}

// step s to its row, with args bound, or give SQLite's error.
func (j *judge) step(t testing.TB, s *sqlite.Stmt, args ...string) error {
	t.Helper()
	// It gives the error of the step before.
	_ = s.Reset()
	for i, a := range args {
		is.NotError(t, s.BindText(i+1, a))
	}
	_, err := s.Step()
	return err
}

// compare the value at the path in doc, and say what was compared.
func (j *judge) compare(t testing.TB, doc, path string) string {
	t.Helper()
	defer func() {
		if t.Failed() {
			t.Fatalf("document %q, path %q", doc, path)
		}
	}()
	p, err := jsondoc.ParsePath(path)
	is.NotError(t, err)
	v, ok, err := jsondoc.Find(doc, p)

	is.NotError(t, j.step(t, j.reason, doc))
	reason := ""
	if j.reason.ColumnType(0) != sqlite.TypeNull {
		reason = j.reason.ColumnText(0)
	}
	arrowErr := j.step(t, j.arrow, doc, path)
	if reason != "" {
		want := map[string]error{jsondoctest.ReasonMalformed: jsondoc.ErrMalformed, jsondoctest.ReasonJSON5: jsondoc.ErrJSON5, jsondoctest.ReasonSurrogate: jsondoc.ErrSurrogate,
			jsondoctest.ReasonDuplicate: jsondoc.ErrDuplicateName, jsondoctest.ReasonNUL: jsondoc.ErrNULName}[reason]
		is.Error(t, want, err, reason)
		// SQLite fails for exactly the text that is malformed.
		is.Equal(t, reason == jsondoctest.ReasonMalformed, arrowErr != nil)
		if arrowErr != nil {
			is.Equal(t, "malformed JSON", errorOf(arrowErr))
		}
		return reason
	}
	is.NotError(t, err)
	is.NotError(t, arrowErr)
	is.Equal(t, j.arrow.ColumnType(0) != sqlite.TypeNull, ok)
	if !ok {
		return "missing"
	}
	is.Equal(t, j.arrow.ColumnText(0), v.JSON())
	is.Equal(t, map[string]jsondoc.Kind{"null": jsondoc.Null, "true": jsondoc.Boolean, "false": jsondoc.Boolean, "integer": jsondoc.Integer, "real": jsondoc.Real,
		"text": jsondoc.String, "array": jsondoc.Array, "object": jsondoc.Object}[j.arrow.ColumnText(1)], v.Kind)

	is.NotError(t, j.step(t, j.value, doc, path))
	switch v.Kind {
	case jsondoc.String:
		if s, ok := v.Text(); ok {
			is.Equal(t, s, j.value.ColumnText(0))
		}
	case jsondoc.Integer:
		i, ok := v.Integer()
		is.Equal(t, j.value.ColumnType(0) == sqlite.TypeInteger, ok)
		if ok {
			is.Equal(t, j.value.ColumnInt64(0), i)
		}
	case jsondoc.Boolean:
		is.Equal(t, j.value.ColumnInt64(0) == 1, v.True())
	case jsondoc.Null:
		is.Equal(t, sqlite.TypeNull, j.value.ColumnType(0))
	}
	return "found"
}

func errorOf(err error) string {
	if se, ok := errors.AsType[*sqlite.Error](err); ok {
		return se.Message
	}
	return fmt.Sprint(err)
}

func FuzzFind(f *testing.F) {
	r := rand.New(rand.NewPCG(3, 4))
	for i := range 200 {
		f.Add(jsondoctest.Document(r, jsondoctest.Kind(i%6)), jsondoctest.Path(r))
	}
	j := newJudge(f)
	f.Fuzz(func(t *testing.T, doc, path string) {
		// A text of a row is UTF-8 without NUL, and so is a path.
		if strings.ToValidUTF8(doc, "") != doc || strings.Contains(doc, "\x00") || len(doc) > 10_000 {
			return
		}
		if strings.ToValidUTF8(path, "") != path || strings.Contains(path, "\x00") {
			return
		}
		if strings.Contains(strings.ToLower(doc), `\udd99`) {
			// The judge takes such a name for a shorter one.
			return
		}
		if _, err := jsondoc.ParsePath(path); err != nil {
			path = "$"
		}
		j.compare(t, doc, path)
	})
}
