package stmt_test

import (
	"errors"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/stmt"
)

func TestJSON(t *testing.T) {
	t.Run("should read -> and ->> as calls of a document and a path", func(t *testing.T) {
		s, err := stmt.Check(`select a, d -> '$.a', cast(? ->> '$."b c"[#-1]' as text), d ->> '$' is not null from t where d ->> '$.a' is null and 'x' = cast(d ->> '$.b' as text)`)
		is.NotError(t, err)
		sel := s.(*stmt.Select)
		is.Equal(t, stmt.FuncJSON, sel.Results[1].Value.Expression.Function)
		is.Equal(t, stmt.Value(stmt.Text("$.a")), sel.Results[1].Value.Expression.Operands[1].Value)
		is.Equal(t, 10, sel.Results[1].Value.Expression.Span.Start)
		is.Equal(t, stmt.TypeText, stmt.TypeOf(sel.Results[1].Value.Expression))
		cast := sel.Results[2].Value.Expression
		is.Equal(t, stmt.FuncCastText, cast.Function)
		is.Equal(t, stmt.FuncJSONValue, cast.Operands[0].Function)
		is.Equal(t, 1, cast.Operands[0].Operands[0].Parameter)
		is.Equal(t, stmt.FuncJSONValue, sel.Results[3].Value.Expression.Operands[0].Function)
		is.Equal(t, stmt.OpIsNull, sel.Where[0].Operator)
		is.Equal(t, stmt.FuncJSONValue, sel.Where[0].Expression.Function)
	})

	t.Run("should take the forms wherever an expression of text stands", func(t *testing.T) {
		for _, src := range []string{
			"select lower(d -> '$.a') || (e -> '$.b') || 'x' from t",
			"select d -> '$.a' || 'x' from t",
			"select (d || e) -> '$.a' from t",
			"select cast(d ->> '$.a' as text) -> '$.b' from t",
			"select coalesce(cast(d ->> '$.a' as integer), 0) + 1 from t",
			"select sum(cast(d ->> '$.n' as real)), max(d -> '$.s') from t group by d -> '$.k' having d -> '$.k' = '1'",
			"select * from t join u on cast(t.d ->> '$.id' as integer) = u.id where u.d -> '$.a' in ('true', '\"x\"', '[1,2]')",
			"select case when d -> '$.a' = 'null' then 1 when d ->> '$.a' is null then 2 end from t",
			"select case d -> '$.a' when '[]' then 1 end, nullif(d -> '$.a', '{}') from t",
			"update t set d = d -> '$.a', n = cast(? ->> '$.n' as int) where ? ->> '$.x' is not null",
			"insert into t values (1, cast(? ->> '$.a' as text), ? -> '$')",
			"insert into t values (1) on conflict (k) do update set d = excluded.d -> '$.a' where excluded.d ->> '$.b' is null",
			"delete from t where d -> '$.a' = '[]' returning d -> '$.a', cast(d ->> '$.b' as text)",
			"select k from t where d -> '$.a' is not null",
			"select cast(d -> '$.a' as blob) from t",
			"select k from t where d -> '$.a' like '%x%'",
		} {
			_, err := stmt.Check(src)
			is.NotError(t, err, src)
		}
	})

	t.Run("should refuse every other form, and say what to write", func(t *testing.T) {
		const (
			bare      = "->> without a CAST directly around it; write CAST(x ->> '$.a' AS TEXT), AS INTEGER, or AS REAL, by the type of the field"
			number    = "-> as a number, which gives the text of JSON; write CAST(x ->> '$.a' AS INTEGER), or AS REAL"
			chain     = "-> or ->> after another, which reads JSON within the same document; write one with "
			inString  = "-> or ->> after ->>, which reads a string as a document of its own; write CAST(x ->> '$.a' AS TEXT) -> '$.b' where the field is a string that holds a document, and one path, as in x -> '$.a.b', where it is an object or an array"
			valueIn   = "-> or ->> after ->>, which reads a string as a document of its own; write CAST(x ->> '$.a' AS TEXT) ->> '$.b' where the field is a string that holds a document, and one path, as in x ->> '$.a.b', where it is an object or an array"
			value     = "-> compared with another value than a text of JSON in the statement; write CAST(x ->> '$.a' AS TEXT) = 'x', AS INTEGER, or AS REAL, or, for an object, an array, a boolean, or null, its text, as in x -> '$.a' = '[]' or x -> '$.a' = 'true'"
			condition = "->> as a condition; write CAST(x ->> '$.a' AS INTEGER) <> 0 for a boolean or an integer, CAST(x ->> '$.a' AS REAL) <> 0.0 for another number, or x ->> '$.a' IS NOT NULL for whether there is a value"
			ofText    = "-> as a condition, whose text SQLite reads as a number, 0 also for 'true'; write CAST(x ->> '$.a' AS INTEGER) <> 0 for a boolean or an integer, CAST(x ->> '$.a' AS REAL) <> 0.0 for another number, or x ->> '$.a' IS NOT NULL for whether there is a value"
			order     = "-> compared by its order, which is that of the text of JSON, where '10' is below '9'; write CAST(x ->> '$.a' AS INTEGER), AS REAL, or AS TEXT"
			noString  = "JSON path that is no string in the statement; write the path in its text, such as '$.a', and where the application chooses the name, a statement for each name"
			paths     = `; write a path such as '$.a', '$."a b"', '$.a[0]', or '$.a[#-1]' for the last element`
			extract   = "json_extract; write CAST(x ->> '$.a' AS TEXT), AS INTEGER, or AS REAL, by the type of the field, nullif(x -> '$.a', 'null') for the text of an object or an array, or x ->> '$.a' IS NULL"
			each      = "json_each or json_tree, for which SQL has nothing else; write x IN (?, ?) for a list of values that the application has, or select the document and walk it in the application"
			change    = "json_set, json_insert, json_replace, json_remove, json_patch, or json_array_insert, for which SQL has nothing else; select the document, change it in the application, and write it whole as a ?, in one transaction"
			build     = "json_array, json_object, json_quote, or json_pretty, for which SQL has nothing else; select the values, and build the JSON in the application"
			valid     = "json_valid or json_error_position, for which SQL has nothing else; check the document in the application before it is written"
			group     = "json_group_array or json_group_object, for which SQL has nothing else; select the rows, and build the JSON in the application"
			needless  = "parentheses; leave them out, which gives the same value"
			inDef     = "-> or ->> in a DEFAULT; leave the DEFAULT out, read the document in the application, and pass the value as a ? in each INSERT"
		)
		for _, test := range []struct{ src, what, at string }{
			{"select d ->> '$.a' from t", bare, "d ->>"},
			{"select k from t where d ->> '$.a' = 'x'", bare, "d ->>"},
			{"select coalesce(d ->> '$.a', 1) from t", bare, "d ->>"},
			{"select (d ->> '$.a') || 'x' from t", bare, "d ->>"},
			{"select max(d ->> '$.a') from t", bare, "d ->>"},
			{"update t set v = d ->> '$.a'", bare, "d ->>"},
			{"insert into t values (? ->> '$.a')", bare, "? ->>"},
			{"select cast((d ->> '$.a') as text) from t", needless, "(d"},
			{"select (d ->> '$.a') is null from t", needless, "(d"},
			{"select k from t where (d ->> '$.a') is null", needless, "(d"},
			{"select cast(d ->> '$.a' as blob) from t", "CAST of ->> to BLOB; write CAST(CAST(x ->> '$.a' AS TEXT) AS BLOB) for a string", "d ->>"},
			{"select cast(d ->> '$.a' as any) from t", "type of CAST around ->> other than TEXT, INTEGER, and REAL; write TEXT for a string, INTEGER for a number without a fraction or a boolean, or REAL for any number", "d ->>"},
			{"select cast(d -> '$.a' as text) from t", "CAST of -> to TEXT; write CAST(x ->> '$.a' AS TEXT) for a string, or leave out the CAST for the text of JSON", "d ->"},
			{"select cast(d -> '$.a' as integer) from t", "CAST of -> to a number; write CAST(x ->> '$.a' AS INTEGER), or AS REAL", "d ->"},
			{"select k from t where cast(d ->> '$.a' as text) is null", "CAST of ->> tested for NULL; write x ->> '$.a' IS NULL, or IS NOT NULL", "cast"},
			{"select 1 + (d -> '$.a') from t", number, "d ->"},
			{"select -(d -> '$.a') from t", number, "d ->"},
			{"select substr('abc', d -> '$.a') from t", number, "d ->"},
			{"select round(d -> '$.a') from t", number, "d ->"},
			{"select d -> '$.a' -> '$.b' from t", chain + "this path: '$.a.b'", "d ->"},
			{"select cast(d -> '$.a' ->> '$[0]' as text) from t", chain + "this path: '$.a[0]'", "d ->"},
			{"select (d -> '$.a''b') -> '$.b' from t", chain + `this path: '$."a''b".b'`, "(d"},
			{"select (d -> '$.a') -> 0 from t", chain + "this path: '$.a[0]'", "(d"},
			{"select cast(d -> 'a' -> '$[1]' -> '$.b' ->> -1 as int) from t", chain + "this path: '$.a[1].b[#-1]'", "d ->"},
			{"select d -> s -> '$.b' from t", chain + "one path, such as '$.a.b'", "d ->"},
			{`select (d -> '$."a''b"') -> '$.b' from t`, chain + `this path: '$."a''b".b'`, "(d"},
			{"select d ->> 'a' ->> 'b' from t", bare, "d ->>"},
			{"select d ->> '$.a' -> '$.b' from t", inString, "d ->>"},
			{"select cast((d ->> '$.a') ->> '$.b' as text) from t", valueIn, "(d"},
			{"select k from t where d ->> '$.a' ->> '$.b' is null", valueIn, "d ->>"},
			{"select d ->> '$.a' -> '$.b' -> '$.c' from t", inString, "d ->>"},
			{"select d -> '$.a' ->> '$.b' -> '$.c' from t", inString, "d ->"},
			{"select k from t where d ->> '$.a'", condition, "d ->>"},
			{"select k from t where k = 1 and (d ->> '$.a')", condition, "(d"},
			{"select k from t left join u on u.d ->> '$.a' where k = 1", condition, "u.d"},
			{"select k from t where k = 1 or d -> '$.a'", ofText, "d ->"},
			{"delete from t where d -> '$.a'", ofText, "d ->"},
			{"select count(*) from t having max(d) ->> '$.a'", condition, "max("},
			{"select count(*) from t having count(*) > 1 and max(d) -> '$.a'", ofText, "max(d)"},
			{"select case when d ->> '$.a' then 1 end from t", condition, "d ->>"},
			{"select iif(d -> '$.a', 1, 2) from t", ofText, "d ->"},
			{"select k from t where cast(d ->> '$.a' as integer) is 1", "CAST", "cast"},
			{"select k from t where cast(d ->> '$.a' as integer) is not ?", "CAST", "cast"},
			{"select k from t where (d -> '$.a') is null", needless, "(d"},
			{"select k from t where ((d -> '$.a')) is not null", needless, "((d"},
			{"select 'a' || d -> '$.a' from t", "concatenation before -> or ->>, which reads the whole of it as the document; write parentheses around the operator and its document, or around the concatenation if it gives the document", "'a'"},

			{"select d -> 'a' from t", "JSON path without $; write this path: '$.a'", "'a'"},
			{"select d -> 'a b' from t", `JSON path without $; write this path: '$."a b"'`, "'a b'"},
			{"select d -> '$.a b' from t", `JSON path with a name that needs quotes; write this path: '$."a b"'`, "'$"},
			{"select d -> 2 from t", "JSON path that is an integer; write this path: '$[2]'", "2"},
			{"select d -> -1 from t", "JSON path that is an integer; write this path: '$[#-1]'", "-1"},
			{"select d -> ? from t", noString, "?"},
			{"select d -> p from t", noString, "p from"},
			{"select d -> ('$.a') from t", noString, "('$"},
			{"select d -> '$[#]' from t", "JSON path with [#], the place after the last element" + paths, "'$"},
			{"select d -> '$.' from t", "JSON path with a dot without a name" + paths, "'$"},
			{"select d -> '' from t", "JSON path without $" + paths, "''"},
			{"select d -> '$" + strings.Repeat("[0]", 101) + "' from t", "JSON path of more than 100 steps; read a part of the document with a shorter path, and the rest of the way in the application", "'$"},
			{"select d -> '" + strings.Repeat("a", 300) + "' from t", "JSON path without $" + paths, "'a"},

			{"select k from t where d -> '$.a' = 'x'", value, "d ->"},
			{"select k from t where 'x' <> d -> '$.a'", value, "'x'"},
			{"select k from t where d -> '$.a' = '[1, 2]'", value, "d ->"},
			{"select k from t where d -> '$.a' = 1", value, "d ->"},
			{"select k from t where d -> '$.a' = ?", value, "d ->"},
			{"select k from t where d -> '$.a' = s", value, "d ->"},
			{"select k from t where d -> '$.a' = (d -> '$.b')", value, "d ->"},
			{"select k from t where d -> '$.a' in ('1', 'x')", value, "d ->"},
			{"select k from t where s in ('1', d -> '$.a')", value, "s in"},
			{"select k from t where d -> '$.a' in (select s from u)", value, "d ->"},
			{"select d -> '$.a' = 'x' from t", value, "d ->"},
			{"select d -> '$.a' in ('x') from t", value, "d ->"},
			{"select case d -> '$.a' when '1' then 1 when 'x' then 2 end from t", value, "d ->"},
			{"select nullif(d -> '$.a', 'x') from t", value, "d ->"},
			{"select k from t where d -> '$.a' > '1'", order, "d ->"},
			{"select d -> '$.a' <= '1' from t", order, "d ->"},

			{"select json_extract(d, '$.a') from t", extract, "json_"},
			{"select jsonb_extract(d, '$.a') from t", extract, "jsonb_"},
			{"select k from t where json_extract(d, '$.a') is not null", extract, "json_"},
			{"select k from t where JSON_EXTRACT(d, '$.a') = 1", extract, "JSON_"},
			{"select json_extract(d, '$.a', '$.b') from t", "json_extract of several paths; write an expression for each of them, such as CAST(x ->> '$.a' AS TEXT)", "json_"},
			{"select json(d) from t", "json; write x -> '$', which gives the document without the space between its tokens, or build a document in the application and pass it as a ?", "json"},
			{"select jsonb(d) from t", "jsonb, SQLite's own binary form of JSON; store the document as text, and read it with x -> '$.a'", "jsonb"},
			{"select json_type(d, '$.a') from t", `json_type; write x -> '$.a' = 'null', x -> '$.a' IN ('true', 'false'), or substr(x -> '$.a', 1, 1) = '[' for an array, '{' for an object, and '"' for a string`, "json_"},
			{"select json_array_length(d) from t", "json_array_length; write x -> '$.a' = '[]' for whether the array is empty, and count its elements in the application", "json_"},
			{"select k from t where json_valid(d)", valid, "json_"},
			{"select case when json_valid(d) then 1 end from t", valid, "json_"},
			{"select json_error_position(d) from t", valid, "json_"},
			{"select json_object('a', 1)", build, "json_"},
			{"select json_array(k), k from t", build, "json_"},
			{"select json_quote(s) from t", build, "json_"},
			{"update t set d = json_set(d, '$.a', 1)", change, "json_"},
			{"update t set d = json_patch(d, ?)", change, "json_"},
			{"update t set d = jsonb_remove(d, '$.a')", change, "jsonb_"},
			{"select json_group_array(k) from t", group, "json_"},
			{"select json_group_object(k, s) from t", group, "json_"},
			{"select * from json_each(?)", each, "json_"},
			{"select value from t, json_each(t.d, '$.l')", each, ","},
			{"select * from t join json_tree(t.d) as j on j.key = t.k", each, "json_"},
			{"select k from t where k in (select value from json_each(?))", each, "json_"},
			{"create table t (k int primary key, v int default (case when '{}' ->> '$.a' then 1 end)) strict, without rowid", inDef, "'{}'"},
			{"create table t (k int primary key, v text default ('{}' -> '$.a')) strict, without rowid", inDef, "'{}'"},
			{"create table t (k int primary key, v text default (cast('{}' ->> '$.a' as text))) strict, without rowid", inDef, "'{}'"},
			{"create table t (k int primary key, v text default ('{}' ->> '$.a')) strict, without rowid", inDef, "'{}'"},
			{"create table t (k int primary key, v text default (cast('{}' -> '$.a' as text))) strict, without rowid", inDef, "'{}'"},
			{"create table t (k int primary key, v text default (cast('{}' ->> '$.a' as blob))) strict, without rowid", inDef, "'{}'"},
			{"create table t (k int primary key, v text default (1 + ('{}' -> '$.a'))) strict, without rowid", inDef, "'{}'"},
			{"create table t (k int primary key, v text default (nullif('{}' -> '$.a', 1))) strict, without rowid", inDef, "'{}'"},
			{"create table t (k int primary key, v text default (case when '{}' -> '$.a' < 'x' then 1 end)) strict, without rowid", inDef, "'{}'"},
			{"create table t (k int primary key, v text default (length('{}' ->> '$.a'))) strict, without rowid", inDef, "'{}'"},
			{"create table t (k int primary key, v text default (cast(('{}' ->> '$.a') as text))) strict, without rowid", inDef, "'{}'"},
			{"create table t (k int primary key, v text default (json_object())) strict, without rowid", "function of JSON in a DEFAULT; leave the DEFAULT out, compute the value in the application, and pass it as a ? in each INSERT", "json_"},
		} {
			t.Run(test.src[:min(len(test.src), 80)], func(t *testing.T) {
				_, err := stmt.Check(test.src)
				ne, ok := errors.AsType[*stmt.NotSupportedError](err)
				is.True(t, ok)
				is.Equal(t, test.what, ne.What)
				is.Equal(t, strings.Index(test.src, test.at), ne.Offset)
				checkNotSupported(t, test.src, err, ne)
			})
		}
	})
}
