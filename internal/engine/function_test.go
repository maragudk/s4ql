package engine_test

import (
	"fmt"
	"math"
	"regexp"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
)

// functionSetUp has texts of one to four bytes for a character, with spaces at their ends, that begin with
// a number, and that are empty, blobs that are and are not valid UTF-8, both signs of numbers, and NULL in
// every column that takes it.
var functionSetUp = []string{
	"create table t (k int primary key, i int, r real, s text, b blob, n int not null) strict, without rowid",
	"create index t_s on t (s)",
	"insert into t values (1, 5, 2.5, '  Hello, World  ', x'68656c6c6f', 1)",
	"insert into t values (2, -7, -2.5, 'æøåÆØÅ', x'c3a6c3b8', 2)",
	"insert into t values (3, 0, 0.0, '', x'', 3)",
	"insert into t values (4, null, null, null, null, 4)",
	"insert into t values (5, 9223372036854775807, 1e300, '  -12.75e1abc', x'20313233', 5)",
	"insert into t values (6, -9223372036854775807, -0.125, 'a😀b€c', x'ff00fe', 6)",
	"insert into t values (7, 65, 1234567.891, 'xxabcxx', x'61', 7)",
	"insert into t values (8, 128512, 0.1, '0x1F', x'f09f9880', 8)",
	"create table u (k int primary key, s text, n int) strict, without rowid",
	"create index u_n on u (n)",
	"insert into u values (1, 'HELLO', 6)",
	"insert into u values (2, 'b', 7)",
	"insert into u values (3, null, 0)",
}

// TestEngine_function checks the functions that compute a value from their arguments, CAST, and min and max
// of several arguments in every place of a statement that takes an expression, against SQLite.
func TestEngine_function(t *testing.T) {
	type query struct {
		src  string
		args []any
	}

	t.Run("should give SQLite's values in a select list", func(t *testing.T) {
		d := newDuo(t, 0, functionSetUp...)
		for _, c := range []query{
			// The characters of a text, and the bytes of a blob.
			{"select k, length(s), length(b), octet_length(s), octet_length(b) from t order by k", nil},
			{"select length(?), length(?), octet_length(?)", []any{"æ€", []byte{1, 2}, "æ€"}},
			// The ASCII letters only.
			{"select k, upper(s), lower(s), upper(lower(s)) from t order by k", nil},
			// Places count from 1, 0 is before the first, and a negative one counts from the end.
			{"select k, substr(s, 2), substr(s, 0), substr(s, -3), substr(s, 2, 3), substr(s, 0, 3), substr(s, -3, 2), substr(s, 4, -2), substr(s, -2, -3), substr(s, 1, 0) from t order by k", nil},
			{"select k, substr(b, 2), substr(b, 0), substr(b, -3), substr(b, 2, 3), substring(b, 0, 3), substring(b, -3, 2), substr(b, 4, -2) from t order by k", nil},
			{"select k, substr(s, i), substr(s, i, n), substr(s, n, i), substring(b, n, i) from t order by k", nil},
			{"select substr('hello', ?, ?), substr('hello', ?), substr(?, 1)", []any{int64(math.MinInt64), int64(math.MaxInt64), int64(math.MaxInt64), "x"}},
			// Every occurrence from the left, and none of an empty pattern.
			{"select k, replace(s, 'x', 'yy'), replace(s, '', 'z'), replace(s, 'l', ''), replace(s, s, 'æ'), replace(s, 'a', s), replace('aaa', 'aa', 'b') from t order by k", nil},
			{"select replace('a', '', ?), replace('a', 'a', ?), replace(?, 'a', 'b')", []any{nil, nil, nil}},
			// Spaces, or a set of characters.
			{"select k, trim(s) || '|', ltrim(s) || '|', rtrim(s) || '|', trim(s, 'x') || '|', ltrim(s, ' H') || '|', rtrim(s, 'c€d ') || '|', trim(s, '') || '|', trim(s, 'æÅ') from t order by k", nil},
			{"select trim('  a  ', ?), trim(?)", []any{nil, "\t a \t"}},
			// In characters of a text, and in bytes of a blob.
			{"select k, instr(s, 'b'), instr(s, 'l'), instr(s, ''), instr(b, x'6c'), instr(b, x''), instr(s, s), instr(s, 'nosuch') from t order by k", nil},
			{"select k, abs(i), abs(r), abs(-r), abs(i + 0) from t order by k", nil},
			{"select k, round(r), round(r, 1), round(r, 2), round(i), round(i, -1), round(r, n), round(-2.5), round(2.675, 2), round(1e15 + 0.3, 40) from t order by k", nil},
			{"select k, unicode(s), char(n + 64), char(65, n + 66, 8364, 128512) from t order by k", nil},
			{"select char(1114112), char(-1), char(65, 1114111)", nil},
			{"select k, typeof(i), typeof(r), typeof(s), typeof(b), typeof(null), typeof(1), typeof(i + 0.5), typeof(coalesce(i, r, 'x')) from t order by k", nil},
			{"select typeof(?), typeof(?), typeof(?), typeof(?), typeof(?)", []any{nil, int64(1), 1.5, "a", []byte("a")}},
			// Values of several types, where nothing compares them.
			{"select k, length(coalesce(s, b)), length(iif(k > 5, b, s)), octet_length(iif(k > 5, b, s)), substr(iif(k > 5, b, s), 2, 2), abs(iif(k > 5, i, r)), round(iif(k > 5, i, r)), typeof(iif(k > 5, i, s)), cast(iif(k > 5, i, s) as text), cast(iif(k > 5, r, b) as blob) from t order by k", nil},
			// The one explicit conversion.
			{"select k, cast(i as integer), cast(r as integer), cast(s as integer), cast(b as integer), cast(null as integer) from t order by k", nil},
			{"select k, cast(i as real), cast(r as real), cast(s as real), cast(b as real), cast(r as int) from t order by k", nil},
			{"select k, cast(i as text), cast(r as text), cast(s as text), cast(i as blob), cast(r as blob), cast(s as blob), cast(b as blob) from t order by k", nil},
			{"select k, cast(b as text) from t where k in (1, 2, 3, 4, 7, 8) order by k", nil},
			{"select cast('0x10' as integer), cast('1e3' as integer), cast('99999999999999999999' as integer), cast(-1.9 as integer), cast(1e30 as integer), cast('.5' as real), cast('+3 ' as integer), cast(?  as integer)", []any{"  -7x"}},
			// The least and the greatest, NULL with one NULL, and equal values by their place.
			{"select k, min(i, n), max(i, n), min(s, 'b'), max(s, 'b', 'a'), min(b, x'61'), max(r, 0.0), min(0.0, -0.0), max(0.0, -0.0), max(?, k) from t order by k", []any{int64(3)}},
			// One inside another, beside operators, and in a choice.
			{"select k, length(trim(s)) * 2, upper(substr(s, 1, 1)) || substr(s, 2), -abs(i), substr(s, instr(s, 'l')), replace(upper(trim(s)), ' ', '_') from t order by k", nil},
			{"select k, coalesce(length(s), -1), case when length(s) > 5 then substr(s, 1, 5) || '...' else s end, iif(instr(s, 'l') > 0, 'l', typeof(s)) from t order by k", nil},
			{"select k, hex(substr(b, 1, 2)), hex(cast(s as blob)), 'n' || cast(i as text) from t order by k", nil},
		} {
			d.run(c.src, c.args...).ok()
		}
	})

	t.Run("should give the type of no column, and the text of the expression as its name", func(t *testing.T) {
		d := newDuo(t, 0, functionSetUp...)
		a := d.run("select length(s), CAST(i AS text), max(i, 1) as m from t where k = 1")
		is.Equal(t, "length(s) , CAST(i AS text) , m ", a.got.columns)
	})

	t.Run("should give SQLite's rows in WHERE, ON, GROUP BY, HAVING, ORDER BY of its alias, and an aggregate", func(t *testing.T) {
		d := newDuo(t, 0, functionSetUp...)
		for _, c := range []query{
			{"select k from t where length(s) > 5 order by k", nil},
			{"select k from t where length(s) = ? or instr(s, 'x') = 1 order by k", []any{int64(0)}},
			{"select k from t where upper(trim(s)) = 'HELLO, WORLD' order by k", nil},
			{"select k from t where k = length('ab') order by k", nil},
			{"select k from t where s = trim(' xxabcxx ') order by k", nil},
			{"select k from t where s = substr(?, 2) order by k", []any{"xxxabcxx"}},
			{"select k from t where k in (length('a'), abs(-3), cast('5' as integer)) order by k", nil},
			{"select k from t where typeof(s) = 'null' or typeof(i) = 'null' order by k", nil},
			{"select k from t where typeof(null) = 'null' and k < 3 order by k", nil},
			{"select k from t where cast(s as integer) <> 0 order by k", nil},
			{"select k from t where cast(i as text) > '5' and cast(r as integer) >= 0 order by k", nil},
			{"select k from t where round(r) = 3.0 or round(r) = -3.0 order by k", nil},
			{"select k from t where max(k, n, 3) = min(k, 4) order by k", nil},
			{"select k, length(s) as n from t order by n desc, k limit 4", nil},
			{"select k, lower(substr(s, 1, 1)) as c from t order by c, k", nil},
			{"select length(s) as n, count(*) from t group by length(s) order by n", nil},
			{"select substr(s, 1, 1), count(*), max(length(s)) from t group by substr(s, 1, 1) order by substr(s, 1, 1)", nil},
			{"select cast(r as integer) as c, count(*) from t group by cast(r as integer) order by c", nil},
			{"select typeof(s), count(*) from t group by typeof(s) having length(typeof(s)) = 4 order by typeof(s)", nil},
			{"select sum(length(s)), min(upper(s)), max(cast(k as text)), count(substr(b, 1)), avg(abs(r) order by k), sum(cast(s as real) order by k desc), sum(abs(n)), max(substr(b, 1, 1)) from t", nil},
			{"select length(max(s)), upper(min(s)), abs(sum(n)), round(avg(n), 1), max(max(n), 3), cast(count(*) as text) from t", nil},
			{"select distinct length(s), typeof(b) from t order by length(s), typeof(b)", nil},
			{"select count(distinct length(s)), count(distinct typeof(i)) from t", nil},
			{"select t.k, u.k from t join u on u.n = t.n where length(t.s) > length(u.s) order by t.k, u.k", nil},
			{"select t.k, u.k, length(u.s) from t left join u on u.n = t.k and upper(u.s) = 'B' order by t.k, u.k", nil},
			{"select k from t where n = (select max(length(s)) from u) order by k", nil},
			{"select k from t where exists (select * from u where length(s) = 1) order by k", nil},
		} {
			r := d.run(c.src, c.args...)
			is.Equal(t, "", r.got.err+r.got.message, c.src)
		}
	})

	t.Run("should write SQLite's values in an update, a delete, and an upsert", func(t *testing.T) {
		d := newDuo(t, 0, functionSetUp...)
		for _, c := range []query{
			{"update t set s = trim(s), n = length(s) where s is not null", nil},
			{"update t set s = upper(substr(s, 1, 1)) || substr(s, 2), i = instr(s, 'l')", nil},
			{"update t set i = cast(r as integer), r = cast(n as real), b = cast(s as blob)", nil},
			{"update t set r = round(r, 1), i = abs(-n), s = replace(s, 'l', 'L') where length(s) > 3", nil},
			{"update t set k = max(k, 5) + k * 100", nil},
			{"insert into t values (100, 1, 1.5, 'new', null, 1)", nil},
			{"insert into t values (100, 1, 1.5, 'Other', x'00', 9) on conflict (k) do update set n = max(n, excluded.n), s = s || ',' || lower(excluded.s), i = length(excluded.s)", nil},
			{"insert into t values (100, 1, 1.5, 'more', x'00', 3) on conflict (k) do update set n = max(n, excluded.n) where length(excluded.s) < length(s)", nil},
			{"delete from t where length(s) = 0 or typeof(s) = 'null'", nil},
		} {
			d.run(c.src, c.args...).ok()
			d.same()
		}
		d.run("update t set n = length(null + s) where k = 100").is("not supported")
		d.run("update t set n = instr(s, 'nosuch') / 1, i = unicode(substr(s, 1, 0))").ok()
		d.run("update t set n = unicode(substr(s, 1, 0))").is("19/1299: NOT NULL constraint failed: t.n")
		d.same()
	})

	t.Run("should use a value of a call as an argument, and never look up a column inside one", func(t *testing.T) {
		d := newDuo(t, 0, functionSetUp...)
		a := d.run("select k from t where s = trim(' xxabcxx ') order by k").got
		is.Equal(t, "t_s", a.access.Index)
		a = d.run("select s from t where k = cast('3' as integer)").got
		is.True(t, a.access.Point != nil, fmt.Sprintf("%+v", *a.access))
		a = d.run("select k from t where upper(s) = 'X' order by k").got
		is.Equal(t, "", a.access.Index)
		a = d.run("select s from t where cast(k as integer) = 3 order by k").got
		is.True(t, a.access.Point == nil, fmt.Sprintf("%+v", *a.access))
	})

	t.Run("should fail as SQLite does for a text that is too long and for abs of the smallest integer", func(t *testing.T) {
		long := strings.Repeat("0123456789", 90)
		d := newDuo(t, 1000, "create table t (k int primary key, s text) strict, without rowid", "insert into t values (1, 'short')", "insert into t values (2, '"+long+"')")
		for _, c := range []struct {
			src, want string
			args      []any
		}{
			{"select k, replace(s, '0', '12345') from t order by k", "18/18: string or blob too big", nil},
			{"update t set s = replace(s, '0', '12345')", "18/18: string or blob too big", nil},
			{"select k, abs(? - k) from t order by k", "1/1: integer overflow", []any{int64(math.MinInt64 + 2)}},
			{"select abs(-9223372036854775808)", "1/1: integer overflow", nil},
			{"select sum(abs(-9223372036854775807 - k)) from t", "1/1: integer overflow", nil},
			{"update t set k = abs(-9223372036854775808) where k = 1", "1/1: integer overflow", nil},
		} {
			d.run(c.src, c.args...).is(c.want)
			d.same()
		}
	})

	t.Run("should fail where SQLite gives a value that s4ql does not have", func(t *testing.T) {
		d := newDuo(t, 0, functionSetUp...)
		for _, c := range []struct {
			src, what, at string
			before        int
		}{
			{"select k, cast(b as text) from t order by k", "text that is not valid UTF-8 or has the character NUL in cast", "cast", 5},
			{"select char(65, 0)", "text that is not valid UTF-8 or has the character NUL in char", "char", 0},
			{"select char(55296)", "text that is not valid UTF-8 or has the character NUL in char", "char", 0},
			{"select cast('1e999' as real)", "real result that is not finite in cast", "cast", 0},
		} {
			a := d.i.query(c.src)
			is.Equal(t, evaluationError, a.err, c.src)
			is.Equal(t, fmt.Sprintf("s4ql: %v (at offset %v)", c.what, strings.Index(c.src, c.at)), a.message, c.src)
			is.Equal(t, c.before, len(a.before), c.src)
		}
	})

	t.Run("should give SQLite's error for a name inside a call and inside a CAST", func(t *testing.T) {
		d := newDuo(t, 0, functionSetUp...)
		for _, src := range []string{
			"select length(nosuch) from t", "select cast(nosuch as text) from t",
			"select k from t where length(nosuch) = nosuch2", "select k from t where cast(nosuch as integer) = nosuch2",
			"select k from t where replace(nosuch, nosuch2, nosuch3) = 'a' and nosuch4 = 1",
			"select k from t where cast(length(nosuch) as text) = nosuch2",
			"select k from t where cast(k as integer) = (select * from u)",
			"select k from t where cast(cast(k as text) as integer) = (select * from u)",
			"select k from t where length(s) = (select * from u)",
			"select k from t where cast(length(s) as integer) = (select * from u)",
			"select k from t where abs(count(*)) = 1", "select k from t where cast(count(*) as integer) = 1",
			"select k from t where max(count(*), nosuch) = 1",
			"update t set n = length(nosuch), i = nosuch2", "update t set n = cast(nosuch as integer), i = nosuch2",
			"delete from t where max(nosuch, 1) = 1",
		} {
			r := d.run(src)
			is.True(t, r.got.err != "" && r.got.err != "not supported", src+": "+r.got.err+r.got.message)
		}
	})

	t.Run("should give a column that an insert leaves out SQLite's value of its default, also after a restart with an empty cache", func(t *testing.T) {
		d := newDuo(t, 0,
			"create table d (k int primary key, a int default (length('æ€') + abs(-3)), b text default (upper(substr('hello', 2, 3)) || replace('a-b', '-', '+')), c real default (round(2.567, 1)), "+
				"e int not null default (cast('12abc' as integer)), f blob default (substr(x'010203', 2)), g text default (trim('xxaxx', 'x') || ltrim(' b') || rtrim('c ')), h text default (char(72, 105) || typeof(null) || typeof(1.5)), "+
				"i int default (max(1, 5, 3) + min(2, 4) + instr('hello', 'l') + unicode('A') + octet_length('æ')), j text default (cast(1.5 as text) || cast(x'61' as text)), l real default (cast('2.5x' as real)), m blob default (cast('ab' as blob)), "+
				"n int default (unicode('')), o text default (substring('hello', -3)), p blob default (substr(x'', 1)), q text default (replace('a', '', 'b'))) strict, without rowid",
			"insert into d (k) values (1)",
			"insert into d (k, a, h) values (2, null, 'x')",
			"insert into d (k, b) values (1, 'other') on conflict (k) do update set a = excluded.a + 1, b = upper(excluded.b)",
		)
		want := `1,6,"OTHER",real 2.6,12,x'0203',"abc","Hinullreal",77,"1.5a",real 2.5,x'6162',null,"llo",x'',"a" 2,null,"ELLa+b",real 2.6,12,x'0203',"abc","x",77,"1.5a",real 2.5,x'6162',null,"llo",x'',"a"`
		is.Equal(t, want, strings.Join(d.run("select * from d order by k").got.rows, " "))
		d.i.restart(true, engine.Options{})
		is.Equal(t, want, strings.Join(d.run("select * from d order by k").got.rows, " "))
		d.run("insert into d (k) values (3)").ok()
		d.same()
	})

	t.Run("should store a default whose type only NULL shows", func(t *testing.T) {
		d := newDuo(t, 0,
			"create table d (k int primary key, a int default (abs(coalesce(null, null))), b int default (min(1, abs(nullif(null, null)))), c int default (max(abs(iif(1 = 1, null, null)), 2))) strict, without rowid",
			"insert into d (k) values (1)",
		)
		is.Equal(t, "1,null,null,null", strings.Join(d.run("select * from d order by k").got.rows, " "))
		d.i.restart(true, engine.Options{})
		d.run("insert into d (k) values (2)").ok()
		d.same()
		// A text and arithmetic of NULL are of several types.
		a := d.i.exec("create table e (k int primary key, a text default (min('x', abs(coalesce(null, null))))) strict, without rowid")
		is.Equal(t, "s4ql: not supported: comparison of values of several types in a DEFAULT (at offset 51)", a.message)
	})

	t.Run("should fail before any row for an abs without a column in WHERE, where SQLite computes it on a row", func(t *testing.T) {
		d := newDuo(t, 0, functionSetUp...)
		src := "select k from t where i = abs(-9223372036854775808) and k = 77"
		is.Equal(t, "1/1: integer overflow", d.i.query(src).err)
		is.Equal(t, "", d.o.run(t, src).err)
		src = "update t set i = abs(-9223372036854775808) where k = 77"
		is.Equal(t, "1/1: integer overflow", d.i.exec(src).err)
		is.Equal(t, "", d.o.run(t, src).err)
		// SQLite puts the value in place of the column, and then computes abs before any row.
		src = "select k from t where i = -9223372036854775808 and abs(i) = 5 and k > 100 order by k"
		is.Equal(t, "", d.i.query(src).err)
		is.Equal(t, "1/1: integer overflow", d.o.run(t, src).err)
	})

	t.Run("should fail for abs of the smallest integer in the rows that it reads, where SQLite reads others", func(t *testing.T) {
		d := newDuo(t, 0, functionSetUp...)
		d.run("update t set i = -9223372036854775807 - 1 where k = 6").ok()
		src := "select k + 0 as n, abs(i) from t order by n desc, k limit 1"
		is.Equal(t, "8,128512", strings.Join(d.i.query(src).rows, " "))
		is.Equal(t, "1/1: integer overflow", d.o.run(t, src).err)
		// SQLite leaves out a right table that nothing reads.
		src = "select t.k from t left join t as u on u.k = t.k and abs(u.i) = 1 order by t.k"
		is.Equal(t, "1/1: integer overflow", d.i.query(src).err)
		is.Equal(t, "", d.o.run(t, src).err)
	})

	t.Run("should fail an insert whose default fails, as SQLite does, or as s4ql's own", func(t *testing.T) {
		d := newDuo(t, 0, "create table d (k int primary key, a int default (abs(-9223372036854775808)), b text default (cast(x'ff' as text)), c int not null default (unicode(''))) strict, without rowid")
		d.run("insert into d (k, b, c) values (1, 'b', 1)").is("1/1: integer overflow")
		d.run("insert into d (k, a, b) values (1, 1, 'b')").is("19/1299: NOT NULL constraint failed: d.c")
		is.Equal(t, "s4ql: text that is not valid UTF-8 or has the character NUL in cast in the DEFAULT of the column d.b", d.i.exec("insert into d (k, a, c) values (1, 1, 1)").message)
		d.same()
	})
}

// TestEngine_functionRefusals has each refusal of an argument and of a CAST.
func TestEngine_functionRefusals(t *testing.T) {
	d := newDuo(t, 0, functionSetUp...)
	one := []any{int64(12)}
	for _, c := range []struct {
		src, message string
		args         []any
	}{
		// A literal, an argument, a column, and an expression that is no text.
		{src: "select length(12.5)", message: "number as an argument (at offset 14)"},
		{src: "select length(1 + 2)", message: "number as an argument (at offset 14)"},
		{src: "select length(?)", message: "argument 1 in a call of length, which is an integer (at offset 14)", args: one},
		{src: "select k, length(r) from t order by k", message: "column of type REAL in a call of length (at offset 17)"},
		{src: "select k from t where instr(i, '7') > 0 order by k", message: "column of type INT in a call of instr (at offset 28)"},
		{src: "select k, upper(b) from t where k <> 6 order by k", message: "column of type BLOB in a call of upper (at offset 16)"},
		{src: "select upper(x'61')", message: "blob as an argument (at offset 13)"},
		{src: "select replace(1212, 1, '3')", message: "number as an argument (at offset 15)"},
		{src: "select k, instr(s, b) from t where k <> 6 order by k", message: "text and a blob in a call of instr (at offset 10)"},
		{src: "update t set n = octet_length(i) where i is not null", message: "column of type INT in a call of octet_length (at offset 30)"},
		// An integer.
		{src: "select substr('hello', '2')", message: "text as an argument (at offset 23)"},
		{src: "select substr('hello', 2.9)", message: "real as an argument (at offset 23)"},
		{src: "select substr('hello', x'32')", message: "blob as an argument (at offset 23)"},
		{src: "select k, substr('hello', r) from t order by k", message: "column of type REAL in a call of substr (at offset 26)"},
		{src: "select char(?, 66)", message: "argument 1 in a call of char, which is text (at offset 12)", args: []any{"65"}},
		{src: "select k, round(2.345, k / 2.0) from t order by k", message: "real in a call of round (at offset 23)"},
		{src: "select substr('abc', julianday('now') * 0.0 + 2.0)", message: "real in a call of substr (at offset 21)"},
		{src: "select substr('abc', julianday())", message: "real as an argument (at offset 21)"},
		{src: "select k, substr('abc', iif(k = 1, julianday(), 1)) from t order by k", message: "real as an argument (at offset 35)"},
		{src: "select upper(substr(x'c3a961', 3, 1))", message: "blob as an argument (at offset 13)"},
		{src: "select k, upper(substr(b, 1)) from t where k = 1", message: "blob in a call of upper (at offset 16)"},
		// A value that is compared, whose CAST goes around the comparison.
		{src: "select k, length(max(n, i)) from t order by k", message: "column of type INT in a call of length (at offset 21)"},
		{src: "select length(max(max(9, 5), min(10, 200)))", message: "number as an argument (at offset 22)"},
		{src: "select max(abs(min('1', '2')), 3.0)", message: "text as an argument (at offset 19)"},
		{src: "select length(max(9, 10))", message: "number as an argument (at offset 18)"},
		{src: "select upper(nullif(substr(x'61', 1), x'62'))", message: "blob as an argument (at offset 20)"},
		{src: "select substr('abc', min(?, 2.9))", message: "real as an argument (at offset 28)", args: []any{2.5}},
		{src: "select abs(coalesce(nullif(?, 'b'), '-3'))", message: "text as an argument (at offset 36)", args: []any{"-2"}},
		// A number.
		{src: "select abs('-5')", message: "text as an argument (at offset 11)"},
		{src: "select k, abs(s) from t order by k", message: "column of type TEXT in a call of abs (at offset 14)"},
		{src: "select k, round(s, 1) from t order by k", message: "column of type TEXT in a call of round (at offset 16)"},
		{src: "select round(x'312e35')", message: "blob as an argument (at offset 13)"},
		// NULL.
		{src: "select length(null), 1", message: "NULL as an argument (at offset 14)"},
		{src: "select k from t where s = substr('a', null)", message: "NULL as an argument (at offset 38)"},
		{src: "select abs(null)", message: "NULL as an argument (at offset 11)"},
		{src: "select k from t where i = abs(null) or k = 1", message: "NULL as an argument (at offset 30)"},
		{src: "update t set i = abs(null) where k = 8", message: "NULL as an argument (at offset 21)"},
		{src: "create table w (k int primary key, i int default (abs(null))) strict, without rowid", message: "NULL as an argument (at offset 54)"},
		{src: "select round(null)", message: "NULL as an argument (at offset 13)"},
		{src: "select substr(null, 1)", message: "NULL as an argument (at offset 14)"},
		{src: "select k from t where b = substr(null, 1) or k = 1", message: "NULL as an argument (at offset 33)"},
		{src: "select instr('a', null)", message: "NULL as an argument (at offset 18)"},
		{src: "select instr(x'61', null)", message: "NULL as an argument (at offset 20)"},
		{src: "select k, replace(s, 'l', null) from t order by k", message: "NULL as an argument (at offset 26)"},
		{src: "select k, replace(s, '', null) from t order by k", message: "NULL as an argument (at offset 25)"},
		{src: "select char()", message: "char without an argument (at offset 12)"},
		// The type of a CAST.
		{src: "select k, cast(s as bigint) from t order by k", message: "type of CAST other than INTEGER, REAL, TEXT, and BLOB (at offset 20)"},
		{src: "select k, cast(i as varchar(10)) from t order by k", message: "type of CAST other than INTEGER, REAL, TEXT, and BLOB (at offset 20)"},
		{src: "select k, cast(s as double precision) from t order by k", message: "type of CAST other than INTEGER, REAL, TEXT, and BLOB (at offset 20)"},
		{src: "select k, cast(s as longblob) from t order by k", message: "type of CAST other than INTEGER, REAL, TEXT, and BLOB (at offset 20)"},
		{src: "select cast('12' as numeric)", message: "type of CAST other than INTEGER, REAL, TEXT, and BLOB (at offset 20)"},
		{src: "select cast('1.5' as decimal(10, 2))", message: "type of CAST other than INTEGER, REAL, TEXT, and BLOB (at offset 21)"},
		// min and max of several types.
		{src: "select k, max(r, 0) from t where r > 0.0 order by k", message: "a real compared with an integer in a call of max (at offset 10)"},
	} {
		a := d.i.queryValues(c.src, values(c.args))
		if !strings.HasPrefix(c.src, "select") {
			a = d.i.execValues(c.src, values(c.args))
		}
		is.Equal(t, "s4ql: not supported: "+c.message, a.message, c.src)
	}
	d.same()
}

// TestEngine_castAtStart runs statements with a text over the length limit in a CAST, or beside LIKE, in RETURNING
// and in an OR: SQLite computes some of them before any row and the others where a row reaches them, and so does
// s4ql, also where no row does.
func TestEngine_castAtStart(t *testing.T) {
	setup := []string{
		"create table t (k int primary key, s text) strict, without rowid",
		"insert into t values (1, 'a'), (2, null)",
	}
	const long = "? || ?"
	half := strings.Repeat("a", 600)
	for _, src := range []string{
		"delete from t where k = 99 returning cast(" + long + " as text)",
		"delete from t where k = 99 returning cast(" + long + " as blob) as b",
		"update t set s = 'b' where k = 99 returning cast(cast(" + long + " as blob) as text)",
		"update t set s = 'b' where k = 99 returning s || cast(" + long + " as text)",
		"update t set s = 'b' where k = 99 returning cast(s || (" + long + ") as text)",
		"insert into t values (1, 'b') on conflict (k) do nothing returning cast(" + long + " as int)",
		"insert into t values (1, 'b') on conflict (k) do nothing returning cast(" + long + " as int) + 1",
		"delete from t where k = 99 returning length(" + long + ")",
		"delete from t where k = 99 returning cast(length(" + long + ") as real)",
		"delete from t where k = 99 returning length(cast(" + long + " as text))",
		"delete from t where k = 99 returning s in ('x', 'y', cast(" + long + " as text))",
		"delete from t where k = 99 returning s in ('x', 'y', cast((" + long + ") || 'x' as text))",
		"delete from t where k = 99 returning s in ('x', cast(" + long + " as text))",
		"delete from t where k = 99 returning s like cast(" + long + " as text)",

		"update t set s = 'b' where k > 0 or s like " + long,
		"update t set s = 'b' where k > 0 or s like cast(" + long + " as text)",
		"update t set s = 'b' where k > 0 or " + long + " like s",
		"update t set s = 'b' where k > 0 or cast(" + long + " as text) not like s",
		"update t set s = 'b' where k > 0 or s like 'a' escape " + long,
		"update t set s = 'b' where k > 0 or 'a' like s escape " + long,
		"update t set s = 'b' where k > 0 or " + long + " like 'a' escape s",
		"update t set s = 'b' where k > 0 or 'a' like " + long,
		"update t set s = 'b' where k > 0 or 'a' like cast(" + long + " as text)",
		"update t set s = 'b' where k > 0 or " + long + " like 'a'",
		"update t set s = 'b' where k > 0 or cast(" + long + " as text) not like 'a'",
		"update t set s = 'b' where k > 0 or 'a' like 'b' escape " + long,
		"update t set s = 'b' where k > 0 or upper(s) like " + long,
		"select k from t where k > 0 or 'a' like " + long + " order by k",
		"select k from t where k > 0 or " + long + " like s order by k",

		"select k from t where k in (select k from t where s = cast(" + long + " as text) and k = 99) order by k",
		"select k from t where k in (select k from t where s = 'x' and s = (cast(" + long + " as text) || 'x')) order by k",
		"select k from t where k > 0 or k in (select k from t where s = cast(" + long + " as text)) order by k",
		"select k from t where k > 0 or k in (select k from t where s like " + long + ") order by k",
		"select k from t where k > 0 or k in (select k from t where s like 'a' escape " + long + ") order by k",
		"select k from t where k > 0 or k in (select k from t where 'a' like " + long + ") order by k",
		"select k from t where k > 0 or k in (select k from t where " + long + " like 'a') order by k",
		"select k from t where k > 0 or k in (select k from t where " + long + " in ('a', 'b')) order by k",
		"select k from t where k > 0 or k in (select k from t where cast(" + long + " as text) in ('a')) order by k",
		"select k from t where k > 0 or k in (select k from t where s in ('a', cast(" + long + " as text))) order by k",
		"select k from t where k > 0 or k in (select k from t where s = upper(" + long + ")) order by k",
		"select n from (select k, s as n from t) as x where k = 99 and n = cast(" + long + " as text) order by k",
		"select n from (select k, s as n from t order by k limit 2) as x where k = 99 and n = cast(" + long + " as text) order by k",
	} {
		t.Run(src, func(t *testing.T) {
			d := newDuo(t, 1000, setup...)
			args := []any{half, half}
			want := d.o.run(t, src, oracleArgs(args)...)
			got := d.i.queryValues(src, values(args))
			is.Equal(t, want.String(), got.String())
			d.ordered("select * from t order by k")
		})
	}
}

// TestEngine_functionsBesideOthers runs the functions and CAST beside what else a statement can have, against
// SQLite: in VALUES for a key of several columns, in RETURNING, in LIKE, in joins, in groups by alias and
// position, and in a default.
func TestEngine_functionsBesideOthers(t *testing.T) {
	d := newDuo(t, 0,
		"create table t (k int primary key, i int, r real, s text, b blob) strict, without rowid",
		"create table w (a int, c text, v int default (length('abc') + cast('4x' as int)), q text default (upper(substr('xyz', 2))), primary key (a, c)) strict, without rowid",
		"insert into t values (1, 10, 1.5, 'abc', x'616263'), (2, -3, -0.0, 'ABC', x'3132'), (3, null, null, null, null), (4, 2, 100.0, ' 1e3 ', x'c3a9')",
		"insert into w (a, c) values (1, 'abc'), (2, 'ABC'), (3, 'b')",
	)
	for _, test := range []struct {
		src  string
		args []any
	}{
		{"insert into w (a, c, v) values (cast(? as int), upper(?), length(?)), (abs(-8), trim(' y '), null) returning a, c, cast(v as text), q", []any{"7x", "def", "æøå"}},
		{"insert into w values (cast('7' as int), upper('def'), 1, 'z') on conflict (a, c) do update set q = replace(excluded.q, 'z', q) || typeof(excluded.v) returning q, length(q)", nil},
		{"update w set c = lower(c), v = instr(c, 'E') where upper(c) like ? returning a, c like replace(?, 'x', '%'), v", []any{"DE%", "dx"}},
		{"delete from w where substr(c, 1, 1) = 'y' returning cast(a as real), cast(c as blob)", nil},
		{"select k from t where upper(s) like replace(?, 'x', '%') or cast(i as text) like '-_' order by k", []any{"Ax"}},
		{"select upper(s) as u, count(distinct cast(r as int)), max(length(s)) from t group by u order by u", nil},
		{"select cast(i as text), count(*) from t group by 1 having min(typeof(i)) = 'integer' order by 1 desc", nil},
		{"select t.k, x.a, y.a from t join w as x on x.a = t.k and upper(x.c) = upper(t.s) left join w as y on y.a = t.k and y.c not like trim(t.s) order by t.k, x.a, x.c, y.a, y.c", nil},
		{"select k, round(r), cast(r as int), abs(r), abs(-0.0), typeof(round(r)), cast(r as text) from t order by k", nil},
		{"select k, coalesce(cast(b as int), length(s), 0), case when typeof(r) = 'null' then cast(k as text) else trim(s) end, max(k, coalesce(i, 0), 3) from t order by k", nil},
		{"select * from w order by a, c", nil},

		{"with x as (select k, cast(b as text) as n from t where length(s) > 2) select k, upper(n), length(n) from x where n like '_b%' order by k", nil},
		{"with x as (select k, s from t) select upper(s) as u, count(*), max(length(s)) from x group by u order by u", nil},
		{"with x as (select k, s from t order by k limit 3) select upper(s) as u, count(*) from x group by u order by u", nil},
		{"select k, trim(n) as u from (select k, s || ? as n from t) as x where cast(n as real) >= 0.0 order by u, k", []any{" "}},
		{"with x as (select k, coalesce(i, 1.5) as n from t) select k, abs(n), round(n), typeof(n), length(cast(n as text)) from x order by k", nil},
		{"with x as (select k, coalesce(i, 'a') as n from t order by k limit 4) select k, typeof(n), upper(cast(n as text)), substr('abc', cast(n as integer)) from x order by k", nil},
		{"with x as (select k, case when k = 1 then null else s end as n from t) select k, upper(n), substr(n, 2) from x order by k", nil},
		{"with x as (select upper(s) as n, sum(i) as d from t group by upper(s)) select length(n), cast(d as text), abs(d) from x order by n", nil},
		{"select k from t where upper(s) in (select upper(c) from w where length(c) = ?) order by k", []any{3}},
		{"select k from t where cast(s as int) in (select cast(c as int) from w) order by k", nil},
		{"with x as (select k, s as n from t) select k from x where upper(n) not in (select upper(c) from w) order by k", nil},
		{"select upper(s) as u, count(*) from t group by u having length(max(s)) in (select length(c) from w) order by u", nil},
		{"delete from w where upper(c) in (select upper(s) from t) returning a, c", nil},
	} {
		want := d.o.run(t, test.src, oracleArgs(test.args)...)
		is.Equal(t, "", want.err, test.src)
		is.Equal(t, want.String(), d.i.queryValues(test.src, values(test.args)).String(), test.src)
	}

	t.Run("should refuse a column of a CTE whose values are of several types", func(t *testing.T) {
		const with = "with x as (select k, coalesce(i, %v) as n from t) select k, %v from x order by k"
		for _, test := range []struct{ other, call, name string }{
			{"1.5", "length(n)", "length"},
			{"'a'", "upper(n)", "upper"},
			{"'2'", "substr('abc', n)", "substr"},
			{"'a'", "length(n)", "length"},
			{"'a'", "abs(n)", "abs"},
		} {
			src := fmt.Sprintf(with, test.other, test.call)
			at := strings.Index(src, test.call) + strings.Index(test.call, "n)")
			is.Equal(t, fmt.Sprintf("s4ql: not supported: column of values of several types in a call of %v (at offset %v)", test.name, at), d.i.queryValues(src, nil).message)
		}
	})

	t.Run("should refuse a REAL column that a function in RETURNING chooses", func(t *testing.T) {
		const refusal = "REAL column as a value of CASE or of a function in RETURNING"
		for call, whole := range map[string]string{
			"min(r, 200.0)": "100", "max(r, 1.0)": "100", "max(1.0, r)": "100", "max(r, r)": "100", "coalesce(r, 1.0)": "100", "ifnull(r, 1.0)": "100",
			"nullif(r, 1.0)": "100", "iif(k = 4, r, 1.0)": "100", "if(k = 4, r, 1.0)": "100", "max(coalesce(r, 1.0), 1.0)": "100", "coalesce(min(r, 200.0), 1.0)": "100",
			"case when k = 4 then r end": "100", "case k when 4 then r end": "100",
		} {
			src := "update t set i = 1 where k = 4 returning " + call
			is.Equal(t, whole, d.o.run(t, src).rows[0], call)
			is.Equal(t, fmt.Sprintf("s4ql: not supported: %v (at offset %v)", refusal, 41+regexp.MustCompile(`\br\b`).FindStringIndex(call)[0]), d.i.queryValues(src, nil).message, call)
		}
	})

	t.Run("should run every other function of a REAL column in RETURNING, which gives the same as in a select", func(t *testing.T) {
		for _, call := range []string{"abs(r)", "round(r)", "round(r, 1)", "typeof(r)", "typeof(max(r, 1.0))", "cast(r as real)", "cast(r as text)", "cast(r as int)", "cast(r as blob)", "abs(max(r, 1.0))", "round(coalesce(r, 1.0))", "cast(max(r, 1.0) as text)", "max(r + 0.0, 1.0)"} {
			want := d.o.run(t, "select "+call+" from t where k = 4").rows
			src := "update t set i = 1 where k = 4 returning " + call
			is.EqualSlice(t, want, d.o.run(t, src).rows, call)
			is.EqualSlice(t, want, d.i.queryValues(src, nil).rows, call)
		}
	})
}
