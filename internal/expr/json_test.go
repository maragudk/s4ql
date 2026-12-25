package expr_test

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/jsondoc/jsondoctest"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite"
)

// jsonRow is a row of the columns of [schema] whose text column s has the document doc.
func jsonRow(doc *s4qlpb.Value) []*s4qlpb.Value {
	r := []*s4qlpb.Value{integer(1), null(), float(0.5), null(), null(), null(), null(), null()}
	for i, c := range schema {
		if c.name == "s" {
			r[i] = doc
		}
	}
	return r
}

// parsed expression src, checked, and the offset at which it starts in its statement.
func parsed(t testing.TB, src string) (*expr.Program, int) {
	t.Helper()
	e, _, err := parseValue(src)
	is.NotError(t, err, src)
	x, err := expr.Check(e, resolve)
	is.NotError(t, err, src)
	return x, e.Span.Start
}

func TestBound_Eval_json(t *testing.T) {
	const integers = " in a CAST to INTEGER, which takes a number of 64 bits without a fraction or an exponent, or a boolean (at offset 0)"
	const reals = " in a CAST to REAL, which takes a number (at offset 0)"
	const texts = " in a CAST to TEXT, which takes a string (at offset 0)"
	i, r, s, none := expr.IntegerValue, expr.RealValue, expr.TextValue, expr.Value{}
	tests := []struct {
		src, doc string
		// sqlite is what SQLite gives, and s4ql too without an err.
		sqlite expr.Value
		err    error
		// message of the error.
		message string
	}{
		{src: "s -> '$.a'", doc: `{ "a" : [ 1.50 , "\u0041" ] }`, sqlite: s(`[1.50,"\u0041"]`)},
		{src: "s -> '$.a'", doc: `{"a":null}`, sqlite: s("null")},
		{src: "s -> '$.b'", doc: `{"a":null}`, sqlite: none},
		{src: "s ->> '$.a' is null", doc: `{"a":null}`, sqlite: i(1)},
		{src: "s ->> '$.b' is null", doc: `{"a":null}`, sqlite: i(1)},
		{src: "s ->> '$.a' is null", doc: `{"a":[]}`, sqlite: i(0)},
		{src: "s ->> '$.a' is not null", doc: `{"a":"\u0000"}`, sqlite: i(1)},

		// The 24 cells of three types and eight kinds of value.
		{src: "cast(s ->> '$.a' as integer)", doc: `{"a":{"b":1}}`, sqlite: i(0), err: expr.ErrJSONType, message: "s4ql: an object at $.a" + integers},
		{src: "cast(s ->> '$.a' as integer)", doc: `{"a":[7]}`, sqlite: i(0), err: expr.ErrJSONType, message: "s4ql: an array at $.a" + integers},
		{src: "cast(s ->> '$.a' as integer)", doc: `{"a":"12"}`, sqlite: i(12), err: expr.ErrJSONType, message: "s4ql: a string at $.a" + integers},
		{src: "cast(s ->> '$.a' as integer)", doc: `{"a":42}`, sqlite: i(42)},
		{src: "cast(s ->> '$.a' as integer)", doc: `{"a":1.0}`, sqlite: i(1), err: expr.ErrJSONType, message: "s4ql: a real at $.a" + integers},
		{src: "cast(s ->> '$.a' as integer)", doc: `{"a":true}`, sqlite: i(1)},
		{src: "cast(s ->> '$.a' as integer)", doc: `{"a":false}`, sqlite: i(0)},
		{src: "cast(s ->> '$.a' as integer)", doc: `{"a":null}`, sqlite: none},
		{src: "cast(s ->> '$.a' as real)", doc: `{"a":{}}`, sqlite: r(0), err: expr.ErrJSONType, message: "s4ql: an object at $.a" + reals},
		{src: "cast(s ->> '$.a' as real)", doc: `{"a":[1]}`, sqlite: r(0), err: expr.ErrJSONType, message: "s4ql: an array at $.a" + reals},
		{src: "cast(s ->> '$.a' as real)", doc: `{"a":"1.5"}`, sqlite: r(1.5), err: expr.ErrJSONType, message: "s4ql: a string at $.a" + reals},
		{src: "cast(s ->> '$.a' as real)", doc: `{"a":42}`, sqlite: r(42)},
		{src: "cast(s ->> '$.a' as real)", doc: `{"a":-1.5e1}`, sqlite: r(-15)},
		{src: "cast(s ->> '$.a' as real)", doc: `{"a":true}`, sqlite: r(1), err: expr.ErrJSONType, message: "s4ql: a boolean at $.a" + reals},
		{src: "cast(s ->> '$.a' as real)", doc: `{"a":null}`, sqlite: none},
		{src: "cast(s ->> '$.a' as text)", doc: `{"a":{"b": 1}}`, sqlite: s(`{"b":1}`), err: expr.ErrJSONType, message: "s4ql: an object at $.a" + texts},
		{src: "cast(s ->> '$.a' as text)", doc: `{"a":[1]}`, sqlite: s("[1]"), err: expr.ErrJSONType, message: "s4ql: an array at $.a" + texts},
		{src: "cast(s ->> '$.a' as text)", doc: `{"a":"\u00e9\n"}`, sqlite: s("é\n")},
		{src: "cast(s ->> '$.a' as text)", doc: `{"a":42}`, sqlite: s("42"), err: expr.ErrJSONType, message: "s4ql: an integer at $.a" + texts},
		{src: "cast(s ->> '$.a' as text)", doc: `{"a":1.50}`, sqlite: s("1.5"), err: expr.ErrJSONType, message: "s4ql: a real at $.a" + texts},
		{src: "cast(s ->> '$.a' as text)", doc: `{"a":true}`, sqlite: s("1"), err: expr.ErrJSONType, message: "s4ql: a boolean at $.a" + texts},
		{src: "cast(s ->> '$.a' as text)", doc: `{"a":null}`, sqlite: none},
		{src: "cast(s ->> '$.b' as text)", doc: `{"a":null}`, sqlite: none},

		// The limits within a cell.
		{src: "cast(s ->> '$' as integer)", doc: "9223372036854775807", sqlite: i(math.MaxInt64)},
		{src: "cast(s ->> '$' as integer)", doc: "-9223372036854775808", sqlite: i(math.MinInt64)},
		{src: "cast(s ->> '$' as integer)", doc: "9223372036854775808", sqlite: i(math.MaxInt64), err: expr.ErrJSONType, message: "s4ql: an integer beyond 64 bits at $" + integers},
		{src: "cast(s ->> '$' as real)", doc: "9223372036854775808", sqlite: r(9223372036854775808)},
		{src: "cast(s ->> '$' as real)", doc: "-0", sqlite: r(0)},
		{src: "cast(s ->> '$' as real)", doc: "-0.0", sqlite: r(math.Copysign(0, -1))},
		{src: "cast(s ->> '$' as real)", doc: "1e999", sqlite: r(math.Inf(1)), err: expr.ErrNotFinite, message: "s4ql: real result that is not finite in cast (at offset 0)"},
		{src: "cast(s ->> '$' as text)", doc: `"a\u0000b"`, sqlite: s("a\x00b"), err: expr.ErrInvalidText, message: "s4ql: text that is not valid UTF-8 or has the character NUL in cast (at offset 0)"},

		// A document that is not strict, wherever its fault is.
		{src: "s -> '$.a'", doc: `{"a":1,}`, sqlite: s("1"), err: expr.ErrJSON5, message: "s4ql: document that is JSON5 and no JSON in -> (at offset 0)"},
		{src: "s -> '$.a'", doc: `{"a":1,"a":2}`, sqlite: s("1"), err: expr.ErrJSONDuplicate, message: "s4ql: document with a name twice in one object in -> (at offset 0)"},
		{src: "s ->> '$.a' is null", doc: `{"a":1,"b":[{"c":1,"c":2}]}`, sqlite: i(0), err: expr.ErrJSONDuplicate, message: "s4ql: document with a name twice in one object in ->> (at offset 0)"},
		{src: "s -> '$.a'", doc: `{"a":1,"b":"\ud83d"}`, sqlite: s("1"), err: expr.ErrJSONSurrogate, message: "s4ql: document with an unpaired surrogate in -> (at offset 0)"},
		{src: "s -> '$.a'", doc: `{"a\u0000b":1}`, sqlite: s("1"), err: expr.ErrJSONName, message: "s4ql: document with the character NUL in a name in -> (at offset 0)"},
		{src: "cast(s ->> '$.b' as text)", doc: `{a:1}`, sqlite: none, err: expr.ErrJSON5, message: "s4ql: document that is JSON5 and no JSON in ->> (at offset 5)"},

		// Around and within other expressions.
		{src: "coalesce(cast(s ->> '$.n' as integer), 7) + 1", doc: "{}", sqlite: i(8)},
		{src: "cast(cast(s ->> '$.a' as text) as integer)", doc: `{"a":"12"}`, sqlite: i(12)},
		{src: "cast(s ->> '$.a' as text) -> '$.b'", doc: `{"a":"{\"b\": [1]}"}`, sqlite: s("[1]")},
		{src: "'<' || (s -> '$') || '>'", doc: " [ ] ", sqlite: s("<[]>")},
		{src: "case when s -> '$.a' in ('true', '1') then 'y' else 'n' end", doc: `{"a":true}`, sqlite: s("y")},
	}
	o := newOracle(t)
	for _, test := range tests {
		t.Run(test.src+" of "+test.doc, func(t *testing.T) {
			row := jsonRow(text(test.doc))
			v, err := o.value(test.src, row, nil, maxLength)
			is.NotError(t, err)
			is.Equal(t, test.sqlite, v)
			x, start := parsed(t, test.src)
			bound, err := x.Bind(nil, maxLength, expr.Env{})
			is.NotError(t, err)
			v, err = bound.Eval(row)
			if test.err != nil {
				is.Error(t, test.err, err)
				is.Error(t, expr.ErrEvaluation, err)
				message, offset, _ := strings.Cut(test.message, " (at offset ")
				var within int
				_, err := fmt.Sscan(strings.TrimSuffix(offset, ")"), &within)
				is.NotError(t, err)
				is.Equal(t, fmt.Sprintf("%v (at offset %v)", message, start+within), evalError(bound, row))
				return
			}
			is.NotError(t, err)
			is.Equal(t, test.sqlite, v)
		})
	}

	t.Run("should give NULL for a document that is NULL", func(t *testing.T) {
		for _, src := range []string{"s -> '$'", "cast(s ->> '$.a' as text)"} {
			x, _ := parsed(t, src)
			bound, err := x.Bind(nil, maxLength, expr.Env{})
			is.NotError(t, err)
			v, err := bound.Eval(jsonRow(null()))
			is.NotError(t, err)
			is.True(t, v.Null())
		}
	})

	t.Run("should fail for a text that is no JSON, as SQLite does", func(t *testing.T) {
		for _, src := range []string{"s -> '$'", "cast(s ->> '$.a' as text)", "s ->> '$.a' is null"} {
			row := jsonRow(text(`{"a":1`))
			_, err := o.value(src, row, nil, maxLength)
			se, ok := errors.AsType[*sqlite.Error](err)
			is.True(t, ok)
			is.Equal(t, "malformed JSON", se.Message)
			is.Equal(t, 1, int(se.Code))
			x, _ := parsed(t, src)
			bound, err := x.Bind(nil, maxLength, expr.Env{})
			is.NotError(t, err)
			_, err = bound.Eval(row)
			is.Error(t, expr.ErrJSONMalformed, err)
		}
	})

	t.Run("should refuse an argument that is no text", func(t *testing.T) {
		p, _ := parsed(t, "? -> '$'")
		for _, arg := range []*s4qlpb.Value{integer(1), float(1), blob([]byte{1})} {
			_, err := p.Bind([]*s4qlpb.Value{arg}, maxLength, expr.Env{})
			is.True(t, strings.HasPrefix(fmt.Sprint(err), "s4ql: not supported: argument 1 in a call of ->, which is "), fmt.Sprint(err))
		}
	})
}

// evalError gives the message of the error of bound on the row.
func evalError(bound expr.Bound, row []*s4qlpb.Value) string {
	_, err := bound.Eval(row)
	return fmt.Sprint(err)
}

func TestDifferential_json(t *testing.T) {
	t.Run("should give SQLite's value, or an error for each value and each document that has none", func(t *testing.T) {
		o := newOracle(t)
		r := rand.New(rand.NewPCG(7, 8))
		n := 8_000
		if testing.Short() {
			n = 2_000
		}
		tally := map[string]int{}
		for range n {
			kind := []jsondoctest.Kind{jsondoctest.Strict, jsondoctest.Strict, jsondoctest.Strict, jsondoctest.Odd, jsondoctest.Odd, jsondoctest.Duplicate, jsondoctest.JSON5, jsondoctest.Mutated}[r.IntN(8)]
			doc, path := jsondoctest.Document(r, kind), strings.ReplaceAll(jsondoctest.Path(r), "'", "''")
			row := jsonRow(text(doc))
			to := []string{"integer", "real", "text", "", "null"}[r.IntN(5)]
			src := "cast(s ->> '" + path + "' as " + to + ")"
			switch to {
			case "":
				src = "s -> '" + path + "'"
			case "null":
				src = "s ->> '" + path + "' is null"
			}
			// What SQLite itself says decides which of the two it must be.
			ask := func(q string) expr.Value {
				v, err := o.value(q, row, nil, maxLength)
				is.NotError(t, err, q+" of "+doc)
				return v
			}
			want := ""
			reason, _ := ask(jsondoctest.Reason("s")).Text()
			var value expr.Value
			if reason != jsondoctest.ReasonMalformed {
				value = ask(src)
			}
			if reason == "" && to != "" && to != "null" {
				typ, _ := ask("json_type(s, '" + path + "')").Text()
				of, _ := ask("typeof(s ->> '" + path + "')").Text()
				infinite, _ := ask("coalesce(s ->> '" + path + "' in (9e999, -9e999), 0)").Integer()
				nul, _ := ask("coalesce(instr(cast(s ->> '" + path + "' as blob), x'00'), 0)").Integer()
				dropped := strings.Contains(strings.ToLower(doc), `\udd99`)
				switch {
				case typ == "" || typ == "null":
				case to == "text" && typ == "text":
					if nul > 0 || dropped {
						want = expr.ErrInvalidText.Error()
					}
				case to == "integer" && (typ == "true" || typ == "false" || typ == "integer" && of == "integer"):
				case to == "real" && (typ == "integer" || typ == "real"):
					if infinite == 1 {
						want = expr.ErrNotFinite.Error()
					}
				default:
					want = expr.ErrJSONType.Error()
				}
			}
			if reason != "" {
				want = map[string]error{jsondoctest.ReasonMalformed: expr.ErrJSONMalformed, jsondoctest.ReasonJSON5: expr.ErrJSON5, jsondoctest.ReasonSurrogate: expr.ErrJSONSurrogate,
					jsondoctest.ReasonDuplicate: expr.ErrJSONDuplicate, jsondoctest.ReasonNUL: expr.ErrJSONName}[reason].Error()
			}
			x, _ := parsed(t, src)
			bound, err := x.Bind(nil, maxLength, expr.Env{})
			is.NotError(t, err)
			got, err := bound.Eval(row)
			if ee, ok := errors.AsType[*expr.Error](err); ok {
				is.Equal(t, want, ee.Kind.Error(), src+" of "+doc)
				tally[want]++
				continue
			}
			if want == expr.ErrInvalidText.Error() && strings.Contains(strings.ToLower(doc), `\udd99`) {
				// The document has the escape elsewhere.
				want = ""
			}
			is.NotError(t, err)
			is.Equal(t, want, "", src+" of "+doc)
			is.Equal(t, value, got, src+" of "+doc)
			switch {
			case got.Null():
				tally["NULL"]++
			default:
				tally["value "+to]++
			}
		}
		t.Log(tally)
		is.True(t, len(tally) >= 11)
	})
}
