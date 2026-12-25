package engine_test

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// jsonSetUp has tables whose documents hold every kind of value, in several spellings, with and without space, and
// a table bad with one text for each way of being no strict document.
var jsonSetUp = []string{
	"create table t (k int primary key, d text, n int, s text) strict, without rowid",
	"create index t_n on t (n)",
	"create index t_s on t (s)",
	`insert into t values (1, '{"a":"x","n":3,"r":1.5,"b":true,"l":[1,2,3],"o":{"p":"q"}}', 1, 'x')`,
	`insert into t values (2, ' { "a" : "\u0078" , "n" : 3 , "r" : 1.50 , "b" : false , "l" : [ ] , "o" : { } } ', 2, 'y')`,
	`insert into t values (3, '{"a":null,"n":null,"r":null,"b":null,"l":null,"o":null}', 1, null)`,
	`insert into t values (4, null, null, 'x')`,
	`insert into t values (5, '{}', 3, '[]')`,
	`insert into t values (6, '{"a":"it''s \"é\" \ud83d\ude42","n":-7,"r":1e2,"b":true,"l":["x",{"y":[0]}],"o":{"p":null},"a b":1,"a.b":2,"a[0]":3}', 5, 'true')`,
	`insert into t values (7, '{"n":9223372036854775807,"r":3,"l":[[]],"a":""}', 5, '')`,
	"create table u (k int primary key, d text not null) strict, without rowid",
	`insert into u values (1, '{"t":1,"tag":"a"}'), (2, '{"t":1,"tag":"b"}'), (3, '{"t":6}'), (4, '{"tag":"c"}'), (5, '[]')`,
	"create table bad (k int primary key, d text, why text) strict, without rowid",
	`insert into bad values (1, '{"a":1}', 'none'), (2, '{a:1}', 'JSON5'), (3, '{"a":1,"a":2}', 'twice'), (4, '{"a":1,"b":"\ud83d"}', 'surrogate'), (5, '{"a":1,"x\u0000":2}', 'NUL'), (6, '{"a":1', 'malformed'), (7, '', 'empty'), (8, '{"a":[]}', 'type')`,
	"create table empty (k int primary key, d text) strict, without rowid",
}

func TestEngine_json(t *testing.T) {
	t.Run("should give SQLite's rows for the operators in every place", func(t *testing.T) {
		d := newDuo(t, 0, jsonSetUp...)
		for _, src := range []string{
			"select k, d -> '$' from t order by k",
			"select k, d -> '$.a', d -> '$.l', d -> '$.o', d -> '$.b', d -> '$.r' from t order by k",
			"select k, cast(d ->> '$.a' as text), cast(d ->> '$.n' as integer), cast(d ->> '$.r' as real), cast(d ->> '$.b' as integer) from t order by k",
			`select k, d -> '$."a b"', d -> '$."a.b"', d -> '$."a[0]"', d -> '$.l[0]', d -> '$.l[#-1]', d -> '$.l[1].y[0]', d -> '$.l[3]' from t order by k`,
			"select k, d ->> '$.a' is null, d ->> '$.a' is not null, d -> '$.a' is null from t order by k",
			"select k from t where d ->> '$.a' is null order by k",
			"select k from t where d ->> '$.a' is not null order by k desc",
			"select k from t where d -> '$.a' is null order by k",
			"select k from t where d -> '$.a' is not null and n = 5 order by k",
			"select k from t where cast(d ->> '$.a' as text) = 'x' order by k",
			"select k from t where 'x' = cast(d ->> '$.a' as text) or d ->> '$.n' is null order by k",
			"select k from t where cast(d ->> '$.a' as text) = s order by k",
			"select k from t where cast(d ->> '$.n' as integer) > 0 and cast(d ->> '$.r' as real) < 2.0 order by k",
			"select k from t where cast(d ->> '$.n' as integer) in (3, -7) order by k limit 2",
			"select k from t where d -> '$.l' = '[]' order by k",
			"select k from t where d -> '$.b' in ('true', 'null') order by k",
			"select k from t where d -> '$.b' <> 'true' order by k",
			"select k, d -> '$.l' = '[]', d -> '$.b' not in ('true') from t order by k",
			"select k, case d -> '$.b' when 'true' then 'yes' when 'null' then 'none' end, nullif(d -> '$.l', '[]') from t order by k",
			"select k, coalesce(cast(d ->> '$.n' as integer), 0) - 1, 'n: ' || (d -> '$.n') from t order by k",
			"select k from t where d -> '$.l' like '%1%' order by k",
			"select d -> '$.b' as b, count(*), max(cast(d ->> '$.n' as integer)) from t group by d -> '$.b' order by b",
			"select cast(d ->> '$.a' as text) as a, count(*) from t group by cast(d ->> '$.a' as text) having count(d -> '$.a') > 0 order by a",
			"select n, max(d -> '$.a') from t group by n having max(d -> '$.a') is not null order by n",
			"select sum(cast(d ->> '$.r' as real)), min(d -> '$.r'), count(cast(d ->> '$.b' as integer)) from t",
			"select u.k, t.k from u join t on t.k = u.k and cast(u.d ->> '$.t' as integer) = 1 and t.d -> '$.b' = 'true' order by u.k",
			"select t.k, u.k from t left join u on u.k = t.k and cast(u.d ->> '$.t' as integer) = 1 order by t.k, u.k",
			"select t.k, u.k from t left join u on u.k = t.k and u.d ->> '$.tag' is not null order by t.k",
			"select k from t where k = (select max(cast(d ->> '$.t' as integer)) from u where cast(d ->> '$.tag' as text) = 'b')",
			"select k, exists (select 1 from u where cast(u.d ->> '$.t' as integer) = t.k) from t order by k",
			"select k from t where k in (select cast(d ->> '$.t' as integer) from u) order by k",
			"select x.a from (select d -> '$.a' as a, k from t) as x where x.a is not null order by x.k",
			"select x.a, count(*) from (select cast(d ->> '$.a' as text) as a from t) as x group by x.a order by x.a",
			"with x as (select k, d -> '$.l' as l from t) select k, l -> '$[0]' from x where l -> '$[0]' is not null order by k",
			"select k, d -> '$.a' as v from t union all select k, d -> '$.tag' from u order by k, v",
			"select '{\"a\":[1,2]}' -> '$.a[#-1]', cast('[\"x\"]' ->> '$[0]' as text), '1' ->> '$' is null",
			"select k from t where '{\"a\":1}' ->> '$.a' is not null and k < 3 order by k",
			"select k, row_number() over (order by k) from t where d -> '$.a' is null order by k",
			"select distinct d -> '$.b' as b from t order by b",
		} {
			d.ordered(src)
		}
	})

	t.Run("should take arguments as the document and beside the value", func(t *testing.T) {
		d := newDuo(t, 0, jsonSetUp...)
		for _, c := range []struct {
			src  string
			args []any
		}{
			{"select ? -> '$.a', cast(? ->> '$.a' as text)", []any{`{"a":[1, 2]}`, `{"a":"é"}`}},
			{"select k from t where cast(d ->> '$.a' as text) = ? order by k", []any{"x"}},
			{"select k from t where ? ->> '$.a' is null order by k", []any{nil}},
			{"select k from t where cast(? ->> '$.k' as integer) = k", []any{`{"k":3}`}},
			{"select k from t where ? -> '$' is not null order by k", []any{"{}"}},
		} {
			d.ordered(c.src, c.args...)
		}
	})

	t.Run("should write what SQLite writes", func(t *testing.T) {
		d := newDuo(t, 0, jsonSetUp...)
		for _, src := range []string{
			`insert into t values (20, '{"a": 1}' -> '$', cast('{"a": 1}' ->> '$.a' as integer), cast('{"a":"\u0041"}' ->> '$.a' as text))`,
			"update t set s = cast(d ->> '$.a' as text), n = cast(d ->> '$.n' as integer) where k < 20 returning k, s, n",
			"update t set d = d -> '$.o' where d ->> '$.a' is not null and k < 100",
			`insert into u values (1, '{"t": 9}') on conflict (k) do update set d = excluded.d -> '$' where d ->> '$.t' is not null returning d -> '$.t', cast(d ->> '$.t' as integer)`,
			"delete from u where cast(d ->> '$.tag' as text) = 'b' returning k, d -> '$.t'",
			"delete from t where d -> '$.l' = '[]'",
		} {
			d.run(src).ok()
			is.Equal(t, "", d.huntState(), src)
		}
	})
}

func TestEngine_jsonErrors(t *testing.T) {
	t.Run("should give the error of the first row with a bad document or a value of another type, where SQLite gives a value or its own error", func(t *testing.T) {
		const (
			json5     = "s4ql: document that is JSON5 and no JSON in "
			twice     = "s4ql: document with a name twice in one object in "
			surrogate = "s4ql: document with an unpaired surrogate in "
			nul       = "s4ql: document with the character NUL in a name in "
		)
		for _, c := range []struct {
			src  string
			args []any
			// want of the engine, and of SQLite where it fails.
			want, sqlite string
			// before are the rows before the error.
			before int
		}{
			{"select k, d -> '$.a' from bad where k in (1, 2) order by k", nil, json5 + "-> (at offset 10)", "", 1},
			{"select k, cast(d ->> '$.a' as integer) from bad where k in (1, 3) order by k", nil, twice + "->> (at offset 15)", "", 1},
			{"select k from bad where d ->> '$.b' is null and k < 5 order by k", nil, json5 + "->> (at offset 24)", "", 1},
			{"select k from bad where k = 4 and d -> '$.a' = '1'", nil, surrogate + "-> (at offset 34)", "", 0},
			{"select k from bad where k = 5 and d ->> '$.a' is not null", nil, nul + "->> (at offset 34)", "", 0},
			{"select k, d -> '$.a' from bad where k in (1, 6) order by k", nil, "malformed JSON", "1/1: malformed JSON", 1},
			{"select k from bad where k = 7 and d ->> '$.a' is null", nil, "malformed JSON", "1/1: malformed JSON", 0},
			{"select cast(d ->> '$.a' as integer) from bad where k = 8", nil, "s4ql: an array at $.a in a CAST to INTEGER, which takes a number of 64 bits without a fraction or an exponent, or a boolean (at offset 7)", "", 0},
			{"select cast(? ->> '$[0].\"a b\"' as text)", []any{`[{"a b":1}]`}, `s4ql: an integer at $[0]."a b" in a CAST to TEXT, which takes a string (at offset 7)`, "", 0},
			{"select max(cast(d ->> '$.a' as text)) from bad where k = 1", nil, "s4ql: an integer at $.a in a CAST to TEXT, which takes a string (at offset 11)", "", 0},
			{"select '{a:1}' -> '$.a'", nil, json5 + "-> (at offset 7)", "", 0},
			{"select '{' -> '$.a'", nil, "malformed JSON", "1/1: malformed JSON", 0},
			{"select n, count(*) from t where k in (select cast(d ->> '$.a' as integer) from bad where k = 2) group by n", nil, json5 + "->> (at offset 50)", "", 0},
			{"update bad set k = k + 10 where d -> '$.a' = '1'", nil, json5 + "-> (at offset 32)", "1/1: malformed JSON", 0},
			{"update bad set why = d -> '$.a' where k in (1, 3)", nil, twice + "-> (at offset 21)", "", 0},
			{"delete from bad where k < 4 and cast(d ->> '$.a' as integer) = 1", nil, json5 + "->> (at offset 37)", "", 0},
			{"insert into bad values (20, '{\"a\":1,\"a\":1}' -> '$.a', '')", nil, twice + "-> (at offset 28)", "", 0},
			{"insert into bad values (20, '1,' -> '$.a', '')", nil, "malformed JSON", "1/1: malformed JSON", 0},
		} {
			d := newDuo(t, 0, jsonSetUp...)
			var got answer
			if huntQuery(c.src) {
				got = d.i.queryValues(c.src, values(c.args))
			} else {
				got = d.i.execValues(c.src, values(c.args))
			}
			is.Equal(t, c.want, got.message, c.src)
			is.Equal(t, c.before, len(got.before), c.src)
			if c.sqlite == "" {
				is.Equal(t, "evaluation error", got.err, c.src)
			} else if c.sqlite != "" && c.want == "malformed JSON" {
				is.Equal(t, c.sqlite, got.err, c.src)
			}
			// A write that fails changes nothing.
			is.EqualSlice(t, d.o.run(t, "select * from bad order by k").rows, d.i.query("select * from bad order by k").rows, c.src)
			is.Equal(t, c.sqlite, d.o.run(t, c.src, oracleArgs(c.args)...).err, c.src)
		}
	})

	t.Run("should not read the document of a row that an earlier condition leaves out, or of no row", func(t *testing.T) {
		d := newDuo(t, 0, jsonSetUp...)
		for _, src := range []string{
			"select k from bad where why = 'none' and d -> '$.a' = '1'",
			"select k from bad where k = 1 and cast(d ->> '$.a' as integer) = 1",
			"select k, case when k = 1 then d -> '$.a' end from bad order by k",
			"select k, coalesce(why, d -> '$.a') from bad order by k",
			"select d -> '$.a' from empty",
			"select '{' -> '$.a' from empty",
			"select k from bad where k < 1 or k > 0 or d -> '$.a' = '1' order by k",
		} {
			d.ordered(src)
		}
	})

	t.Run("should fail for a document without a column also where no row needs it", func(t *testing.T) {
		d := newDuo(t, 0, jsonSetUp...)
		update := "update t set s = '{' -> '$.a' where k = 99"
		is.Equal(t, "", d.o.run(t, update).err)
		is.Equal(t, malformedJSON, d.i.exec(update).err)
		for _, src := range []string{"select k from t where k = 99 and '{' ->> '$.a' is null", "delete from t where k = 99 and '{' -> '$.a' = '1'"} {
			d.run(src)
		}
	})

	t.Run("should give SQLite's error of a name in the document", func(t *testing.T) {
		d := newDuo(t, 0, jsonSetUp...)
		for _, src := range []string{
			"select z -> '$.a' from t", "select cast(z ->> '$.a' as text) from t", "select k from t where z ->> '$.a' is null",
			"select k from t where z -> '$.a' = '1'", "select k from t where cast(\"z\" ->> '$.a' as text) = 'x'", "select z.d -> '$.a' from t",
			"select count(*) from t group by z -> '$.a'", "update t set d = z -> '$.a'", "insert into t (k, d) values (90, z -> '$.a')",
			"select k from t where max(d) -> '$.a' = '1'",
		} {
			got := d.run(src)
			is.True(t, got.got.err != "" && got.got.err != "not supported", src)
		}
	})
}

func TestEngine_jsonEvent(t *testing.T) {
	h := &events{}
	i := newInstance(t, engine.Options{Logger: slog.New(h)})
	for _, src := range jsonSetUp {
		is.Equal(t, "", i.exec(src).err, src)
	}
	for _, c := range []struct{ src, want, access string }{
		{"select k, d -> '$.a' from t where n = 1", "", "index"},
		{"select k from t where cast(d ->> '$.a' as text) = 'x'", "1", "full_scan"},
		{"select k from t where d ->> '$.a' is not null", "1", "full_scan"},
		{"select k from t where n = 1 and d -> '$.b' = 'true'", "1", "index"},
		{"select k from t where d -> '$.b' in ('true', 'null') or cast(d ->> '$.a' as text) = 'x' and 3 = cast(d ->> '$.n' as integer)", "3", "full_scan"},
		{"select k from t where k = (select k from u where cast(d ->> '$.t' as integer) = 6)", "1", "primary_key"},
		{"select n from t group by n having max(d -> '$.a') is not null and n > 0", "1", "index"},
		{"select k from t where s in (cast(d ->> '$.a' as text), 'y')", "1", "full_scan"},
		{"select k from t where cast(coalesce(d -> '$.o', '{}') ->> '$.p' as text) = 'q'", "2", "full_scan"},
		{"update t set n = 9 where d -> '$.b' = 'true' returning k", "1", "full_scan"},
		{"delete from t where d ->> '$.a' is null", "1", "full_scan"},
		{"select k from bad where d -> '$.a' = '1' order by k", "1", "full_scan"},
	} {
		if strings.HasPrefix(c.src, "delete") {
			i.exec(c.src)
		} else {
			i.query(c.src)
		}
		e, _ := h.last(t)
		is.Equal(t, c.want, e["statement.json_reads"], c.src)
		is.Equal(t, c.access, e["statement.access"], c.src)
	}
}

// TestEngine_jsonAdvice follows the advice of each refusal of JSON, and requires SQLite's rows of the refused
// statement of the rewrite, or, where SQLite's are not what the statement looks for, those of what it means.
func TestEngine_jsonAdvice(t *testing.T) {
	const (
		bare  = "->> without a CAST directly around it; write CAST(x ->> '$.a' AS TEXT), AS INTEGER, or AS REAL, by the type of the field"
		value = "-> compared with another value than a text of JSON in the statement; write CAST(x ->> '$.a' AS TEXT) = 'x', AS INTEGER, or AS REAL, or, for an object, an array, a boolean, or null, its text, as in x -> '$.a' = '[]' or x -> '$.a' = 'true'"
		typ   = `json_type; write x -> '$.a' = 'null', x -> '$.a' IN ('true', 'false'), or substr(x -> '$.a', 1, 1) = '[' for an array, '{' for an object, and '"' for a string`
	)
	const (
		inString = "-> or ->> after ->>, which reads a string as a document of its own; write CAST(x ->> '$.a' AS TEXT) -> '$.b' where the field is a string that holds a document, and one path, as in x -> '$.a.b', where it is an object or an array"
		nonzero  = "write CAST(x ->> '$.a' AS INTEGER) <> 0 for a boolean or an integer, CAST(x ->> '$.a' AS REAL) <> 0.0 for another number, or x ->> '$.a' IS NOT NULL for whether there is a value"
	)
	// outside gives the rows whose text after the first comma, the string value of each, f makes another of.
	outside := func(f func(k, v string) string) func(rows []string) []string {
		return func(rows []string) []string {
			var got []string
			for _, row := range rows {
				k, v, _ := strings.Cut(row, ",")
				if s, err := strconv.Unquote(v); err == nil {
					v = s
				}
				if g := f(k, v); g != "" {
					got = append(got, g)
				}
			}
			return got
		}
	}
	for _, c := range []struct {
		refused, want, rewrite string
		// means is what the refused statement looks for, in SQLite, where that is not what it gives there.
		means   string
		args    []any
		outside func(rows []string) []string
	}{
		{refused: "select k, d ->> '$.a' from t", want: bare, rewrite: "select k, cast(d ->> '$.a' as text) from t"},
		{refused: "select k from t where d ->> '$.n' = 3", want: bare, rewrite: "select k from t where cast(d ->> '$.n' as integer) = 3"},
		{refused: "select k from t where d ->> '$.a' = ?", want: bare, rewrite: "select k from t where cast(d ->> '$.a' as text) = ?", args: []any{"x"}},
		{refused: "select sum(d ->> '$.r') from t", want: bare, rewrite: "select sum(cast(d ->> '$.r' as real)) from t"},
		{refused: "select k, d ->> '$.a' as a from t order by a, k", want: bare, rewrite: "select k, cast(d ->> '$.a' as text) as a from t order by a, k"},
		{refused: "select k, cast(d ->> '$.a' as blob) from t", want: "CAST of ->> to BLOB; write CAST(CAST(x ->> '$.a' AS TEXT) AS BLOB) for a string", rewrite: "select k, cast(cast(d ->> '$.a' as text) as blob) from t"},
		{refused: "select k, cast(d ->> '$.n' as numeric) from t", want: "type of CAST around ->> other than TEXT, INTEGER, and REAL; write TEXT for a string, INTEGER for a number without a fraction or a boolean, or REAL for any number", rewrite: "select k, cast(d ->> '$.n' as integer) from t"},
		{refused: "select k, cast(d -> '$.l' as text) from t", want: "CAST of -> to TEXT; write CAST(x ->> '$.a' AS TEXT) for a string, or leave out the CAST for the text of JSON", rewrite: "select k, d -> '$.l' from t"},
		{refused: "select k, cast(d -> '$.a' as text) from t", want: "CAST of -> to TEXT; ", rewrite: "select k, cast(d ->> '$.a' as text) from t", means: "select k, cast(d ->> '$.a' as text) from t"},
		{refused: "select k, cast(d -> '$.n' as integer) from t where k < 3", want: "CAST of -> to a number; write CAST(x ->> '$.a' AS INTEGER), or AS REAL", rewrite: "select k, cast(d ->> '$.n' as integer) from t where k < 3"},
		{refused: "select k, (d -> '$.n') + 1 from t where k < 3", want: "-> as a number, which gives the text of JSON; ", rewrite: "select k, cast(d ->> '$.n' as integer) + 1 from t where k < 3"},
		{refused: "select k from t where cast(d ->> '$.a' as text) is null", want: "CAST of ->> tested for NULL; write x ->> '$.a' IS NULL, or IS NOT NULL", rewrite: "select k from t where d ->> '$.a' is null"},
		{refused: "select k from t where cast(d ->> '$.a' as text) is not null", want: "CAST of ->> tested for NULL; ", rewrite: "select k from t where d ->> '$.a' is not null"},
		{refused: "select '{\"x\":' || cast(k as text) || '}' -> '$.x' from t", want: "concatenation before -> or ->>, which reads the whole of it as the document; write parentheses around the operator and its document, or around the concatenation if it gives the document", rewrite: "select ('{\"x\":' || cast(k as text) || '}') -> '$.x' from t"},
		{refused: "select k, d -> ? from t", want: "JSON path that is no string in the statement; write the path in its text, such as '$.a', and where the application chooses the name, a statement for each name", args: []any{"$.a"}, rewrite: "select k, d -> '$.a' from t"},

		{refused: "select k, '{\"a\":\"{\\\"b\\\":[1]}\"}' ->> '$.a' -> '$.b' from t", want: inString, rewrite: "select k, cast('{\"a\":\"{\\\"b\\\":[1]}\"}' ->> '$.a' as text) -> '$.b' from t"},
		{refused: "select k, d ->> '$.o' -> '$.p' from t", want: inString, rewrite: "select k, d -> '$.o.p' from t"},
		{refused: "select k from t where d ->> '$.o' ->> '$.p' is null", want: "-> or ->> after ->>, which reads a string as a document of its own; write CAST(x ->> '$.a' AS TEXT) ->> '$.b' where the field is a string that holds a document, and one path, as in x ->> '$.a.b', ", rewrite: "select k from t where d ->> '$.o.p' is null"},
		{refused: "select k from t where '{\"a\":\"{\\\"b\\\":null}\"}' ->> '$.a' ->> '$.b' is null", want: "-> or ->> after ->>, ", rewrite: "select k from t where cast('{\"a\":\"{\\\"b\\\":null}\"}' ->> '$.a' as text) ->> '$.b' is null"},
		{refused: "select k from t where d ->> '$.r'", want: "->> as a condition; " + nonzero, rewrite: "select k from t where cast(d ->> '$.r' as real) <> 0.0"},
		{refused: "select k from t where d ->> '$.b'", want: "->> as a condition; " + nonzero, rewrite: "select k from t where cast(d ->> '$.b' as integer) <> 0"},
		{refused: "select k, case when d ->> '$.n' then 1 else 2 end from t", want: "->> as a condition; " + nonzero, rewrite: "select k, case when cast(d ->> '$.n' as integer) <> 0 then 1 else 2 end from t"},
		{refused: "select k from t where d ->> '$.a'", want: "->> as a condition; " + nonzero, rewrite: "select k from t where d ->> '$.a' is not null", means: "select k from t where json_extract(d, '$.a') is not null"},
		{refused: "select k from t where d -> '$.n'", want: "-> as a condition, whose text SQLite reads as a number, 0 also for 'true'; " + nonzero, rewrite: "select k from t where cast(d ->> '$.n' as integer) <> 0"},
		{refused: "select k from t where d -> '$.a' = 'x'", want: value, rewrite: "select k from t where cast(d ->> '$.a' as text) = 'x'", means: "select k from t where json_extract(d, '$.a') = 'x'"},
		{refused: "select k from t where d -> '$.n' = 3", want: value, rewrite: "select k from t where cast(d ->> '$.n' as integer) = 3", means: "select k from t where json_extract(d, '$.n') = 3"},
		{refused: "select k from t where d -> '$.r' = 1.5", want: value, rewrite: "select k from t where cast(d ->> '$.r' as real) = 1.5", means: "select k from t where json_extract(d, '$.r') = 1.5"},
		{refused: "select k from t where d -> '$.l' = ?", want: value, rewrite: "select k from t where d -> '$.l' = '[]'", args: []any{"[]"}},
		{refused: "select k from t where d -> '$.b' <> true", want: value, rewrite: "select k from t where d -> '$.b' <> 'true'", means: "select k from t where json_type(d, '$.b') <> 'true'"},
		{refused: "select k from t where d -> '$.n' > '2'", want: "-> compared by its order, which is that of the text of JSON, where '10' is below '9'; write CAST(x ->> '$.a' AS INTEGER), AS REAL, or AS TEXT", rewrite: "select k from t where cast(d ->> '$.n' as integer) > 2", means: "select k from t where json_extract(d, '$.n') > 2"},

		{refused: "select k, json_extract(d, '$.a') from t", want: "json_extract; write CAST(x ->> '$.a' AS TEXT), AS INTEGER, or AS REAL, by the type of the field, nullif(x -> '$.a', 'null') for the text of an object or an array, or x ->> '$.a' IS NULL", rewrite: "select k, cast(d ->> '$.a' as text) from t"},
		{refused: "select k, json_extract(d, '$.b') from t", want: "json_extract; ", rewrite: "select k, cast(d ->> '$.b' as integer) from t"},
		{refused: "select k, json_extract(d, '$.l') from t", want: "json_extract; ", rewrite: "select k, nullif(d -> '$.l', 'null') from t"},
		{refused: "select k from t where json_extract(d, '$.a') is null", want: "json_extract; ", rewrite: "select k from t where d ->> '$.a' is null"},
		{refused: "select k, json_extract(d, '$.a', '$.n') from t where k < 3", want: "json_extract of several paths; write an expression for each of them, such as CAST(x ->> '$.a' AS TEXT)", rewrite: "select k, d -> '$.a', d -> '$.n' from t where k < 3",
			outside: func(rows []string) []string {
				var got []string
				for _, row := range rows {
					v := strings.Split(row, ",")
					a, _ := strconv.Unquote(v[1])
					n, _ := strconv.Unquote(v[2])
					got = append(got, v[0]+","+strconv.Quote("["+a+","+n+"]"))
				}
				return got
			}},
		{refused: "select k, json(d) from t", want: "json; write x -> '$', which gives the document without the space between its tokens, or build a document in the application and pass it as a ?", rewrite: "select k, d -> '$' from t"},
		{refused: "select k, json(jsonb(d)) from t", want: "json; ", rewrite: "select k, d -> '$' from t"},
		{refused: "select k, jsonb(d) -> '$.a' from t", want: "jsonb, SQLite's own binary form of JSON; store the document as text, and read it with x -> '$.a'", rewrite: "select k, d -> '$.a' from t"},
		{refused: "select k from t where json_type(d, '$.a') = 'null'", want: typ, rewrite: "select k from t where d -> '$.a' = 'null'"},
		{refused: "select k from t where json_type(d, '$.b') in ('true', 'false')", want: typ, rewrite: "select k from t where d -> '$.b' in ('true', 'false')"},
		{refused: "select k from t where json_type(d, '$.l') = 'array'", want: typ, rewrite: "select k from t where substr(d -> '$.l', 1, 1) = '['"},
		{refused: "select k from t where json_type(d, '$.o') = 'object'", want: typ, rewrite: "select k from t where substr(d -> '$.o', 1, 1) = '{'"},
		{refused: "select k from t where json_type(d, '$.a') = 'text'", want: typ, rewrite: "select k from t where substr(d -> '$.a', 1, 1) = '\"'"},
		{refused: "select k from t where json_array_length(d, '$.l') = 0 and k in (1, 2, 7)", want: "json_array_length; write x -> '$.a' = '[]' for whether the array is empty, and count its elements in the application", rewrite: "select k from t where d -> '$.l' = '[]' and k in (1, 2, 7)"},
		{refused: "select k, json_array_length(d, '$.l') from t where k in (1, 2, 7)", want: "json_array_length; ", rewrite: "select k, d -> '$.l' from t where k in (1, 2, 7)", outside: outside(func(k, v string) string {
			var l []any
			if err := json.Unmarshal([]byte(v), &l); err != nil {
				return err.Error()
			}
			return fmt.Sprint(k, ",", len(l))
		})},
		{refused: "select k from bad where json_valid(d)", want: "json_valid or json_error_position, for which SQL has nothing else; check the document in the application before it is written", rewrite: "select k, d from bad where k in (1, 2, 6, 7, 8)", means: "select k from bad where json_valid(d) and k in (1, 2, 6, 7, 8)", outside: outside(func(k, v string) string {
			if !jsontext.Value(v).IsValid() {
				return ""
			}
			return k
		})},
		{refused: "select k, json_quote(s) from t where s is not null", want: "json_array, json_object, json_quote, or json_pretty, for which SQL has nothing else; select the values, and build the JSON in the application", rewrite: "select k, s from t where s is not null", outside: outside(func(k, v string) string {
			b, err := json.Marshal(v)
			return k + "," + strconv.Quote(string(b)) + fmt.Sprint(err)[5:]
		})},
		{refused: "select json_group_array(k) from u", want: "json_group_array or json_group_object, for which SQL has nothing else; select the rows, and build the JSON in the application", rewrite: "select k from u order by k", outside: func(rows []string) []string {
			return []string{strconv.Quote("[" + strings.Join(rows, ",") + "]")}
		}},
		{refused: "select value from t, json_each(t.d, '$.l') where t.k = 1", want: "json_each or json_tree, for which SQL has nothing else; write x IN (?, ?) for a list of values that the application has, or select the document and walk it in the application", rewrite: "select k, d -> '$.l' from t where k = 1", outside: func(rows []string) []string {
			var l []any
			_, v, _ := strings.Cut(rows[0], ",")
			v, _ = strconv.Unquote(v)
			_ = json.Unmarshal([]byte(v), &l)
			var got []string
			for _, e := range l {
				got = append(got, fmt.Sprint(e))
			}
			return got
		}},
		{refused: "select k from t where k in (select value from json_each('[1,5]'))", want: "json_each or json_tree, ", rewrite: "select k from t where k in (1, 5)"},
	} {
		d := newDuo(t, 0, jsonSetUp...)
		got := d.i.queryValues(c.refused, values(c.args))
		is.True(t, strings.HasPrefix(got.message, "s4ql: not supported: "+c.want), c.refused+": "+got.message)
		src := c.refused
		if c.means != "" {
			src = c.means
		}
		args := c.args
		want := d.o.run(t, src, oracleArgs(args)...)
		is.Equal(t, "", want.err, src)
		if !strings.Contains(c.rewrite, "?") {
			args = nil
		}
		rewritten := d.i.queryValues(c.rewrite, values(args))
		is.Equal(t, "", rewritten.message, c.rewrite)
		rows := rewritten.rows
		if c.outside != nil {
			rows = c.outside(rows)
		}
		is.True(t, len(rows) > 0, c.rewrite)
		is.EqualSlice(t, slices.Sorted(slices.Values(want.rows)), slices.Sorted(slices.Values(rows)), c.refused)
	}

	t.Run("should advise a path that gives what SQLite gives for the refused one", func(t *testing.T) {
		d := newDuo(t, 0, jsonSetUp...)
		for _, src := range []string{
			"select k, d -> 'a' from t", "select k, d -> 'a b' from t", "select k, d -> 'a.b' from t", "select k, d -> '$.a b' from t", "select k, (d -> '$.l') -> 0 from t",
			"select k, d -> '$.l' -> '$[1]' from t", "select k, d -> '$.l' -> '$[#-1]' from t", "select k, (d -> '$.o') -> '$.p' from t", "select k, cast(d -> '$.o' ->> '$.p' as text) from t",
			"select k from t where d -> '$.o' ->> '$.p' is null", "select k, d -> '$.l' -> '$[1]' -> '$.y' -> '$[0]' from t", "select k, '[1,2,3]' -> 1 from t", "select k, '[1,2,3]' -> -1 from t",
		} {
			want := d.o.run(t, src)
			is.Equal(t, "", want.err, src)
			rewrite := src
			for range 4 {
				got := d.i.query(rewrite)
				if got.err != "not supported" {
					is.Equal(t, "", got.err, rewrite)
					is.EqualSlice(t, slices.Sorted(slices.Values(want.rows)), slices.Sorted(slices.Values(got.rows)), rewrite)
					rewrite = ""
					break
				}
				before, path, ok := strings.Cut(got.message, "this path: ")
				is.True(t, ok, rewrite+": "+got.message)
				path = path[:strings.LastIndex(path, " (at offset ")]
				from := strings.LastIndex(got.message, " (at offset ") + len(" (at offset ")
				at, err := strconv.Atoi(strings.TrimSuffix(got.message[from:], ")"))
				is.NotError(t, err)
				rewrite = withPath(rewrite, at, path, strings.Contains(before, "after another"))
			}
			is.Equal(t, "", rewrite, src)
		}
	})

	t.Run("should advise a write that gives what SQLite's functions write", func(t *testing.T) {
		d := newDuo(t, 0, jsonSetUp...)
		const refused = "update t set d = json_set(d, '$.n', 4) where k = 1"
		is.True(t, strings.HasPrefix(d.i.exec(refused).message, "s4ql: not supported: json_set, json_insert, json_replace, json_remove, json_patch, or json_array_insert, for which SQL has nothing else; "+
			"select the document, change it in the application, and write it whole as a ?, in one transaction (at offset "))
		doc := d.i.query("select d from t where k = 1").rows[0]
		doc, err := strconv.Unquote(doc)
		is.NotError(t, err)
		is.Equal(t, "", d.i.execValues("update t set d = ? where k = 1", values([]any{strings.Replace(doc, `"n":3`, `"n":4`, 1)})).err)
		is.Equal(t, "", d.o.run(t, refused).err)
		is.Equal(t, "", d.huntState())

		const inDefault = `create table v (k int primary key, s text default ('{"a": [1]}' -> '$.a')) strict, without rowid`
		is.True(t, strings.HasPrefix(d.i.exec(inDefault).message, "s4ql: not supported: -> or ->> in a DEFAULT; leave the DEFAULT out, read the document in the application, and pass the value as a ? in each INSERT (at offset "))
		is.Equal(t, "", d.i.exec("create table v (k int primary key, s text) strict, without rowid").err)
		is.Equal(t, "", d.i.execValues("insert into v values (1, ?)", values([]any{"[1]"})).err)
		is.Equal(t, "", d.o.run(t, inDefault).err)
		is.Equal(t, "", d.o.run(t, "insert into v (k) values (1)").err)
		is.EqualSlice(t, d.o.run(t, "select * from v").rows, d.i.query("select * from v").rows)
	})
}

// chainOfJSON are the operators and the paths of a chain, after its document, which a parenthesis can close.
var chainOfJSON = regexp.MustCompile(`^(?:\)? (->>?) (?:'[^']*'|-?[0-9]+))+`)

// withPath gives src with the path in place of the one at the offset at, or, for a chain, in place of
// every path after the document at the offset at, or after a parenthesis there, as a person reads it.
func withPath(src string, at int, path string, chain bool) string {
	if !chain {
		return src[:at] + path + src[at+endOfPath(src[at:]):]
	}
	op := at + strings.Index(src[at:], " ->")
	m := chainOfJSON.FindStringSubmatch(src[op:])
	return src[:at] + strings.TrimPrefix(src[at:op], "(") + " " + m[1] + " " + path + src[op+len(m[0]):]
}

// endOfPath is the length of the path that s starts with: a string without a quote in it, or an integer.
func endOfPath(s string) int {
	if s[0] == '\'' {
		return strings.IndexByte(s[1:], '\'') + 2
	}
	return strings.IndexAny(s, " )")
}

// stepJSON is [pair.step] for a call of [stmttest.JSON], whose event [judgeJSON] judges too, and whose joins
// [pair.joinFailure] does.
func (p *pair) stepJSON(c stmttest.Call) string {
	p.t.Helper()
	s, _ := stmt.Check(c.Src)
	if s == nil || p.i.events == nil {
		return p.stepAlone(c)
	}
	defer func() {
		if p.last.eval != nil {
			p.count("json: error: " + strings.TrimPrefix(p.last.eval.Kind.Error(), "s4ql: "))
		}
	}()
	p.i.events.follow(true)
	failure := p.stepAlone(c)
	event := p.i.events.follow(false)[p.i.typed(c.Src, values(c.Args)).src]
	if failure == "" && event == nil {
		failure = fmt.Sprintf("%q logs no event", c.Src)
	}
	if failure == "" {
		failure = judgeJSON(c, s, p.last, event)
	}
	if sel, ok := s.(*stmt.Select); failure == "" && ok && joins(s) {
		failure = p.joinFailure(c, sel, p.last)
	}
	return failure
}

// joinFailure judges the answer a to the join s of the call c by [stmttest.JoinFailure].
func (p *pair) joinFailure(c stmttest.Call, s *stmt.Select, a answer) string {
	p.t.Helper()
	if a.err != "" && a.eval == nil || s.HasAggregate() || p.o.prepare(p.t, c.Src) != nil {
		return ""
	}
	if why := stmttest.JoinFailure(s, p.o.joinTables(p.t, s), oracleArgs(c.Args), a.eval, p.finds); why != "" {
		return fmt.Sprintf("%q with %#v: the engine gives %v (%v), which is %v", c.Src, c.Args, a, a.message, why)
	}
	return ""
}

// judgeJSON judges the answer got to the call c of the statement s of [stmttest.JSON]: no value that a sound
// one reads fails it, and its event, unless it is nil, has the number of -> and ->> in the conditions of its text.
func judgeJSON(c stmttest.Call, s stmt.Statement, got answer, event map[string]string) string {
	if c.Sound && got.eval != nil {
		return fmt.Sprintf("%q with %#v: the engine gives %q, and no value that it reads fails it", c.Src, c.Args, got.message)
	}
	if _, insert := s.(*stmt.Insert); insert || event == nil {
		return ""
	}
	want := ""
	if n := jsonReadsOf(c.Src); n > 0 {
		want = fmt.Sprint(n)
	}
	if got := event["statement.json_reads"]; got != want {
		return fmt.Sprintf("%q: the event has %q as statement.json_reads, and the conditions of the text have %q", c.Src, got, want)
	}
	return ""
}

// jsonReadsOf is the number of -> and ->> in the conditions of the text src: after WHERE, ON, and HAVING up to
// the next clause, in the parentheses that they open too, and the same in each subquery.
func jsonReadsOf(src string) int {
	n := 0
	in := []bool{false}
	for _, token := range regexp.MustCompile(`'(?:[^']|'')*'|"[^"]*"|->>?|[()]|[a-z_]+`).FindAllString(strings.ToLower(src), -1) {
		last := len(in) - 1
		switch token {
		case "(":
			in = append(in, in[last])
		case ")":
			in = in[:last]
		case "where", "on", "having":
			in[last] = true
		case "select", "from", "group", "order", "limit", "returning", "set", "union", "left", "join":
			in[last] = false
		case "->", "->>":
			if in[last] {
				n++
			}
		}
	}
	return n
}

func TestPair_finds_json(t *testing.T) {
	t.Run("should justify an error by a row that computes the operator, and by no other", func(t *testing.T) {
		p := &pair{t: t, o: newOracle(t)}
		for _, src := range []string{
			"create table docs (k int primary key, d text, n int) strict, without rowid",
			"create table tags (k int primary key, doc int, d text) strict, without rowid",
			`insert into docs values (1, '{"n":1}', 7), (2, '{"n":"x"}', 5), (3, '{"n":3}', 6)`,
			`insert into tags values (1, 1, '{"n":1}'), (2, 9, '{"n":"x"}')`,
		} {
			is.Equal(t, "", p.o.run(t, src).err, src)
		}
		const read = "cast(d ->> '$.n' as integer)"
		justified := func(src string) string {
			s, err := stmt.Check(src)
			is.NotError(t, err, src)
			sel := s.(*stmt.Select)
			e := &expr.Error{Kind: expr.ErrJSONType, Op: stmt.ExprCall, Function: stmt.FuncCastInteger, Span: stmt.Span{Start: strings.Index(src, "cast(")}}
			if joins(s) {
				return stmttest.JoinFailure(sel, p.o.joinTables(t, sel), nil, e, p.finds)
			}
			return stmttest.RowFailure(s, nil, e, p.finds)
		}
		for src, want := range map[string]bool{
			"select k, " + read + " from docs":                                                                                true,
			"select k, " + read + " from docs where k <> 2":                                                                   false,
			"select k, " + read + " from docs order by k limit 1":                                                             false,
			"select k, " + read + " from docs order by k limit 2":                                                             true,
			"select k, " + read + " from docs order by n, k limit 1":                                                          true,
			"select k, " + read + " from docs order by n desc, k limit 2":                                                     false,
			"select k, " + read + " from docs where k > 1 order by k limit 1":                                                 true,
			"select k, " + read + " as x from docs order by x, k limit 1":                                                     true,
			"select x.k, cast(x.d ->> '$.n' as integer) from docs as x left join tags as y on y.doc = x.k":                    true,
			"select x.k from docs as x left join tags as y on y.doc = x.k and cast(y.d ->> '$.n' as integer) = 1":             false,
			"select x.k from docs as x left join tags as y on y.k = x.k and cast(y.d ->> '$.n' as integer) = 1":               true,
			"select x.k from docs as x left join tags as y on y.doc = x.k and cast(x.d ->> '$.n' as integer) = 1":             false,
			"select x.k from docs as x left join tags as y on y.k = x.k and cast(x.d ->> '$.n' as integer) = 1":               true,
			"select x.k from docs as x left join tags as y on y.k = x.k and y.k = 1 where cast(y.d ->> '$.n' as integer) = 1": false,
			"select x.k from docs as x join tags as y on y.k = x.k and y.k = 1 where cast(y.d ->> '$.n' as integer) = 1":      true,
			"select k, n - 5 as x, " + read + " from docs order by x, k limit 1":                                              true,
			"select k, n + 5 as x, " + read + " from docs order by x desc, k limit 2":                                         false,
			"select x.k from docs as x left join tags as y on y.doc = x.k where cast(y.d ->> '$.n' as integer) = 1":           false,
			"select x.k from docs as x left join tags as y on y.doc = x.k where cast(x.d ->> '$.n' as integer) = 1":           true,
		} {
			why := justified(src)
			is.Equal(t, want, why == "", src+": "+why)
		}
		// A row whose WHERE fails in SQLite, for a text that is no JSON, does not hide the row that shows the error.
		is.Equal(t, "", p.o.run(t, "update docs set d = 'a' where k = 1").err)
		is.Equal(t, "", p.o.run(t, "update tags set d = 'a' where k = 1").err)
		for _, src := range []string{
			"select k, " + read + " from docs where d ->> '$.a' is null",
			"select x.k, cast(x.d ->> '$.n' as integer) from docs as x left join tags as y on y.k = x.k where y.d ->> '$.a' is null",
		} {
			is.Equal(t, "", justified(src), src)
		}
	})
}

func TestJSONReadsOf(t *testing.T) {
	t.Run("should count the operators of conditions alone", func(t *testing.T) {
		for src, want := range map[string]int{
			"select d -> '$' from t where k = 1 order by d -> '$'":                                                                       0,
			"select k from t where cast(coalesce(d, '->') ->> '$' as int) = 1 and d -> '$' is null":                                      2,
			"select k from t left join u on u.k = t.k and u.d -> '$' is null join v on v.k = 1 where v.d -> '$' is null":                 2,
			"select k from t where k in (select cast(d ->> '$' as int) from u where d -> '$' is null) and d -> '$' is null limit 3":      2,
			"with x as (select d -> '$' as v from t where d -> '$' is null) select v from x where v -> '$' is null":                      2,
			"update t set s = d -> '$' where d -> '$' = '(' returning d -> '$'":                                                          1,
			"select max(d -> '$') from t group by d -> '$' having max(d -> '$') = '1' and max(d) ->> '$' is null order by max(d) -> '$'": 2,
		} {
			is.Equal(t, want, jsonReadsOf(src), src)
		}
	})
}
