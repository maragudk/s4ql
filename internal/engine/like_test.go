package engine_test

import (
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// likeSetUp has a table whose text and blob hold what LIKE treats in a way of its own: both cases of
// ASCII letters and of others, the wildcards and the escape characters themselves, characters of several
// bytes, bytes that are no UTF-8, and NUL.
var likeSetUp = []string{
	"create table t (k int primary key, a int, n int not null, r real, s text, b blob, p text, e text) strict, without rowid",
	"create index t_n on t (n)",
	"create index t_s on t (s)",
	"insert into t values (1, 10, 1, 1.5, 'abc', x'616263', 'A%', 'x')",
	"insert into t values (2, -10, 1, -0.0, 'ABC', x'414243', '%b_', '!')",
	"insert into t values (3, 100, 2, 1e100, '', x'', '', '%')",
	"insert into t values (4, null, 2, null, null, null, null, null)",
	"insert into t values (5, 9223372036854775807, 3, 0.1, 'Æble', x'c386626c65', 'æ%', 'æ')",
	"insert into t values (6, 0, 0, 12345678.9, 'æble', x'c3', '_ble', 'Æ')",
	"insert into t values (7, 5, 0, 100.0, '10% off', x'3130', '10!% %', '!')",
	"insert into t values (8, 1, 3, -2.5, 'a_c', x'ff61', 'a\\_c', '\\')",
	"insert into t values (9, 7, 1, 3e-7, '日本語', x'e697a5', '__語', '_')",
	"insert into t values (10, 8, 2, 9.0, 'k', x'e284aa', 'K', 'k')",
	"create table u (k int primary key, a int, s text, p text) strict, without rowid",
	"insert into u values (1, 10, 'abc', 'a%')",
	"insert into u values (2, null, null, null)",
	"insert into u values (3, 30, 'Z', '%z%')",
	"insert into u values (5, 9, 'æ', '%BLE')",
	"create table empty (k int primary key, s text) strict, without rowid",
}

// ordered runs src with args on both, as [duo.run] does, and fails the test unless both succeed and give the
// rows in the same order.
func (d *duo) ordered(src string, args ...any) {
	d.t.Helper()
	got := d.run(src, args...)
	got.ok()
	is.EqualSlice(d.t, d.o.run(d.t, src, oracleArgs(args)...).rows, got.got.rows, src)
}

func TestEngine_like(t *testing.T) {
	// conditions hold for the table t.
	conditions := []struct {
		where string
		args  []any
	}{
		// The wildcards, and the two cases of ASCII letters.
		{"s like 'abc'", nil},
		{"s LIKE 'AbC'", nil},
		{"s like 'a%'", nil},
		{"s like '%C'", nil},
		{"s like '%b%'", nil},
		{"s like 'a_c'", nil},
		{"s like '___'", nil},
		{"s like '%'", nil},
		{"s like ''", nil},
		{"s like '%%_'", nil},
		{"s like '_%_'", nil},
		{"s like 'a%b%c%'", nil},
		{"s not like 'a%'", nil},
		{"s not like '%'", nil},
		{"s not like ''", nil},
		// Letters that are not ASCII keep their case, and _ takes a whole character.
		{"s like 'æ%'", nil},
		{"s like 'Æ%'", nil},
		{"s like '_ble'", nil},
		{"s like '__ble'", nil},
		{"s like '_本_'", nil},
		{"s like ?", []any{"K"}},
		{"s like ?", []any{"\u212a"}},
		{"b like ?", []any{"K"}},
		// The escape character.
		{"s like '10!%%' escape '!'", nil},
		{"s like '10%' escape '%'", nil},
		{"s like 'a\\_c' escape '\\'", nil},
		{"s like 'a!_c' escape '!'", nil},
		{"s like 'axbc' escape 'x'", nil},
		{"s like 'aXbc' escape 'x'", nil},
		{"s like 'abc!' escape '!'", nil},
		{"s like 'æÆble' escape 'æ'", nil},
		{"s like '__c' escape '_'", nil},
		{"s not like '10!%%' escape '!'", nil},
		{"s like p escape e", nil},
		{"s not like p escape e", nil},
		{"s like p escape '!'", nil},
		{"s like ? escape ?", []any{"10_%%", "_"}},
		// NULL in each place.
		{"s like null", nil},
		{"s not like null", nil},
		{"null like s", nil},
		{"s like 'a%' escape null", nil},
		{"s not like 'a%' escape null", nil},
		{"s like ?", []any{nil}},
		{"? not like s", []any{nil}},
		// Columns, literals, parameters, and expressions on either side.
		{"s like p", nil},
		{"p like s", nil},
		{"s like s", nil},
		{"s not like p", nil},
		{"'abc' like p", nil},
		{"'abc' not like p", nil},
		{"? like p", []any{"ABC"}},
		{"lower(s) like p", nil},
		{"lower(s) like lower(p)", nil},
		{"s like p || '%'", nil},
		{"s like '%' || ? || '%'", []any{"b"}},
		{"s || 'x' like '%cx'", nil},
		{"s || p like '%a%'", nil},
		{"s like ? || ?", []any{"a", "%"}},
		{"s like '10' || ? || '%' escape ?", []any{"!%", "!"}},
		// Numbers and blobs, as their text.
		{"a like '1%'", nil},
		{"a like 10", nil},
		{"a like 10.0", nil},
		{"a like '-10'", nil},
		{"a like '%807'", nil},
		{"a not like '1%'", nil},
		{"r like '%.0'", nil},
		{"r like '1.5'", nil},
		{"r like 1.5", nil},
		{"r like '0.0'", nil},
		{"r like '-0.0'", nil},
		{"r like '%e%'", nil},
		{"r like '1.0e+100'", nil},
		{"r like '3.0e-07'", nil},
		{"a - 1 like '9%'", nil},
		{"100 like a", nil},
		{"b like 'ab%'", nil},
		{"b like ?", []any{[]byte("A%")}},
		{"s like b", nil},
		{"b like b", nil},
		{"b like '_'", nil},
		{"b like ?", []any{[]byte{0xff, 'A'}}},
		{"b like ?", []any{"\ufffd"}},
		{"? like s", []any{int64(10)}},
		{"? like '1_'", []any{int64(10)}},
		{"? like '1.5'", []any{1.5}},
		{"s like ? escape ?", []any{"a1_c", int64(1)}},
		{"s like ? escape ?", []any{"a!_c", []byte("!")}},
		// NUL ends either text.
		{"s like ?", []any{[]byte("abc\x00d")}},
		{"? like 'a%c'", []any{[]byte("abc\x00d")}},
		{"b like ?", []any{[]byte("\x00")}},
		{"b like ?", []any{[]byte("a%\x00z")}},
		// Between values, which hold for every row or for none.
		{"'a' like 'A'", nil},
		{"'a' like 'b'", nil},
		{"'a' not like 'b'", nil},
		{"null like 'b'", nil},
		{"? like ? and n = 1", []any{"abc", "a%"}},
		{"? like ? and n = 1", []any{"abc", "b%"}},
		{"(? is null or s like ?) and k < 6", []any{nil, "a%"}},
		{"(? is null or s like ?) and k < 6", []any{"a%", "a%"}},
		// With AND, OR, parentheses, and conditions that serve an access.
		{"s like 'a%' and s not like '%c'", nil},
		{"s like 'a%' or s like '%e'", nil},
		{"s like 'a%' or n = 2 and p like '%'", nil},
		{"(s like 'a%' or a like '1%') and n = 1", nil},
		{"((s like 'a%'))", nil},
		{"n = 1 and s like 'a%'", nil},
		{"s like 'a%' and k > 1", nil},
		{"s = 'abc' and s like 'A%'", nil},
		{"s >= 'a' and s < 'b' and s like 'a%'", nil},
		{"k = 5 and s not like 'a%'", nil},
		{"exists (select * from u where s like 'A%') and s like 'a%'", nil},
		{"k = (select max(k) from u where s like '%') and s like '%'", nil},
		{"k = (select max(k) from u where s not like '%z%' or p like 'a%')", nil},
	}
	t.Run("should give SQLite's rows for LIKE and NOT LIKE with every kind of operand", func(t *testing.T) {
		d := newDuo(t, 0, likeSetUp...)
		for _, c := range conditions {
			for _, rest := range []string{" order by k", " order by a desc, k limit 2", " order by k desc limit 1"} {
				d.ordered("select k, s from t where "+c.where+rest, c.args...)
			}
			d.run("select count(*), max(a), min(s) from t where "+c.where, c.args...).ok()
			d.ordered("select n, count(*) from t where "+c.where+" group by n order by n", c.args...)
		}
	})

	t.Run("should give 1, 0, or NULL in the select list and as a key of GROUP BY", func(t *testing.T) {
		d := newDuo(t, 0, likeSetUp...)
		for _, src := range []string{
			"select k, s like 'a%', s not like 'a%', s like p as matches, null like s, 'a' like 'A' from t order by k",
			"select s like p escape '!', b like '%', a like r, r not like a from t order by k",
			"select k, s like 'a%' as m from t order by m, k",
			"select k, s not like 'a%' as m from t where p like '%\\%%' escape '\\' order by m desc, k limit 3",
			"select s like '%b%', count(*) from t group by s like '%b%' order by s like '%b%'",
			"select s like '%b%', count(*) from t group by s like '%b%' having s like '%b%' order by s like '%b%'",
			"select distinct s like '%b%' as m from t order by m",
			"select t.k, u.k, t.s like u.p from t left join u on u.k = t.k order by t.k, u.k",
			"select 'abc' like 'A%', 'abc' not like 'A%', 'a%' like 'a!%' escape '!'",
		} {
			d.ordered(src)
		}
	})

	t.Run("should keep the row of the aggregate that SQLite reads last, which is that of the operand before LIKE", func(t *testing.T) {
		// The rows of the one group have zeros of the two signs.
		d := newDuo(t, 0, "create table t (k int primary key, v int not null) strict, without rowid", "insert into t values (1, -1), (2, 1), (3, 1)")
		for _, value := range []string{"min(k) like max(k)", "max(k) like min(k)", "min(k) not like max(k)", "count(*) like min(k) escape max(k)", "min(k) like count(*) escape max(k)"} {
			d.run("select v * 0.0, v * 0.0, " + value + " from t group by v * 0.0").ok()
		}
	})

	t.Run("should test the groups of HAVING", func(t *testing.T) {
		d := newDuo(t, 0, likeSetUp...)
		for _, having := range []string{"max(s) like '%c'", "max(s) not like '%c'", "min(s) like max(p)", "count(*) like '3'", "count(*) > 2 and min(s) like '%'", "min(s) like 'a%' or n = 2", "n like '1' or n not like '%'", "'a' like 'A'", "'a' like 'b'", "sum(a) like '1%' or avg(r) like '%.%'"} {
			d.ordered("select n, count(*) from t where k <> 5 group by n having " + having + " order by n")
		}
	})

	t.Run("should change the rows that it finds, and give them to RETURNING", func(t *testing.T) {
		d := newDuo(t, 0, likeSetUp...)
		for _, w := range []struct {
			src  string
			args []any
		}{
			{"update t set a = a + 1 where s like 'a%' and k < 9", nil},
			{"update t set s = s || '!' where s not like '%!' and p like ? || '%'", []any{"a"}},
			{"update t set s = 'zz' where s like '%b%' or s like 'zz'", nil},
			{"update t set p = null where p like p escape 'q'", nil},
			{"delete from t where s like ? escape '!'", []any{"10!%%"}},
			{"delete from t where s not like 'z%'", nil},
			{"insert into t (k, n, s) values (1, 1, 'new') on conflict (k) do update set s = excluded.s where s like 'z%'", nil},
			{"insert into t (k, n, s) values (1, 1, 'newer') on conflict (k) do update set s = excluded.s where excluded.s not like 'new%'", nil},
			{"insert into t (k, n, s) values (1, 1, 'newest') on conflict (k) do update set s = excluded.s where excluded.s like s || '%' escape '!'", nil},
		} {
			d.run(w.src, w.args...).ok()
			d.same()
		}
		d = newDuo(t, 0, likeSetUp...)
		got := d.i.query("update t set a = 1 where s like 'a%' returning k")
		is.EqualSlice(t, []string{"1", "2", "8"}, slices.Sorted(slices.Values(got.rows)))
		got = d.i.query("delete from t where s not like '%b%' returning k")
		is.EqualSlice(t, []string{"10", "3", "7", "8", "9"}, slices.Sorted(slices.Values(got.rows)))
	})

	t.Run("should filter in ON and in WHERE of a join", func(t *testing.T) {
		d := newDuo(t, 0, likeSetUp...)
		for _, on := range []string{"t.s like u.p", "u.s like 'a%'", "t.s not like 'a%'", "u.s not like t.p", "'a' like 'A'", "'a' like 'b'", "(t.s like u.p or u.s like 'z')"} {
			for _, where := range []string{"", " where t.s like '%b%'", " where u.p like '%'", " where u.p like '%' or u.k is null", " where t.p not like u.s"} {
				for _, op := range []string{"join", "left join"} {
					d.ordered("select t.k, u.k from t " + op + " u on u.k = t.k and " + on + where + " order by t.k, u.k")
					d.run("select count(*), count(u.k) from t " + op + " u on " + on + " and u.k = t.k" + where).ok()
				}
			}
		}
	})

	t.Run("should serve no access, and leave it to the conditions beside it", func(t *testing.T) {
		h := &events{}
		i := newInstance(t, engine.Options{Logger: slog.New(h)})
		for _, src := range likeSetUp {
			is.Equal(t, "", i.exec(src).err, src)
		}
		for _, c := range []struct{ where, want string }{
			{"s like 'a%'", "full_scan reads 10 gives 1 2 8"},
			{"s like 'abc'", "full_scan reads 10 gives 1 2"},
			{"s >= 'a' and s < 'b' and s like 'a%'", "index t_s reads 2 gives 1 8"},
			{"n = 1 and s like 'a%'", "index t_n reads 3 gives 1 2"},
			{"k = 1 and s like 'a%'", "primary_key reads 1 gives 1"},
			{"'a' like 'b'", "none reads 0 gives "},
			{"null like 'b' and s like 'a%'", "none reads 0 gives "},
			{"'a' like 'A' and k = 1", "primary_key reads 1 gives 1"},
		} {
			src := "select k from t where " + c.where
			got := i.query(src)
			is.Equal(t, "", got.err, src)
			e, _ := h.last(t)
			access := e[engine.AttrAccess]
			if e[engine.AttrIndex] != "" {
				access += " " + e[engine.AttrIndex]
			}
			is.Equal(t, c.want, fmt.Sprint(access, " reads ", e[engine.AttrRowsRead], " gives ", strings.Join(slices.Sorted(slices.Values(got.rows)), " ")), src)
		}
	})

	t.Run("should compute the values again for each run of a statement", func(t *testing.T) {
		d := newDuo(t, 0, likeSetUp...)
		const src = "select k from t where s like ? || '%' escape ? order by k"
		for _, args := range [][]any{{"a", "!"}, {"10!%", "!"}, {nil, "!"}, {"a", nil}, {"a", "!"}} {
			d.run(src, args...).ok()
		}
	})
}

func TestEngine_likeErrors(t *testing.T) {
	const likeEscape = "1/1: ESCAPE expression must be a single character"
	t.Run("should give SQLite's error of the escape character and of the pattern where a row reaches the LIKE, with the rows before it", func(t *testing.T) {
		d := newDuo(t, 0, likeSetUp...)
		long, longest := "%"+strings.Repeat("a", 50000), strings.Repeat("a", 50000)
		const complexPattern = "1/1: LIKE or GLOB pattern too complex"
		for _, c := range []struct {
			src  string
			args []any
			want string
		}{
			{"select k from t where s like 'a' escape 'ab' order by k", nil, likeEscape},
			{"select k from t where s like 'a' escape '' order by k", nil, likeEscape},
			{"select k from t where s like 'a' escape 10 order by k", nil, likeEscape},
			{"select k from t where s like null escape 'ab' order by k", nil, likeEscape},
			{"select k from t where null like s escape 'ab' order by k", nil, likeEscape},
			{"select k from t where s like ? escape ? order by k", []any{"a", []byte("\x00")}, likeEscape},
			{"select k from t where s like ? escape ? order by k", []any{"a", []byte("ab")}, likeEscape},
			{"select k from t where s like 'a' escape 'æ' order by k", nil, ""},
			{"select k from t where s like ? order by k", []any{long}, complexPattern},
			{"select k from t where s like ? order by k", []any{longest}, ""},
			{"select k from t where s like ? escape null order by k", []any{long}, complexPattern},
			{"select k from t where null like ? order by k", []any{long}, complexPattern},
			{"select k from t where s like ? || ? order by k", []any{longest, "%"}, complexPattern},
			{"select k, s like p escape 'ab' from t order by k", nil, likeEscape},
			{"select k from t where k > 3 and s like p escape p order by k", nil, likeEscape},
			{"select k, s from t where k < 7 or s like 'a' escape 'ab' order by k", nil, likeEscape},
			{"select k, s from t where k < 7 or s like 'a' escape 'ab' order by k limit 3", nil, ""},
			{"select max(s) like 'a' escape 'ab' from t", nil, likeEscape},
			{"select n from t group by n having max(s) like 'a' escape 'ab' order by n", nil, likeEscape},
			{"select 'a' like 'a' escape 'ab'", nil, likeEscape},
			// No row reaches it, and its pattern or its escape is that of a row, or it is a side of an OR.
			{"select k from t where k > 100 and s like 'a' escape p order by k", nil, ""},
			{"select k from empty where s like 'a' escape s order by k", nil, ""},
			{"select k from t where k > 0 or s like 'a' escape 'ab' order by k", nil, ""},
			{"select k from t where 'a' like 'a' escape 'ab' order by k", nil, likeEscape},
			{"select k from empty where 'a' like 'a' escape 'ab' order by k", nil, likeEscape},
			{"select k from t where 'a' like 'a' escape 'ab' and 'a' like 'b' order by k", nil, likeEscape},
			{"select t.k, u.k from t left join u on u.k = t.k and 'a' like 'a' escape 'ab' order by t.k, u.k", nil, likeEscape},
			{"select t.k, u.k from t join u on u.k = t.a and 'a' like 'a' escape 'ab' order by t.k, u.k", nil, likeEscape},
			// A write that fails changes nothing.
			{"update t set a = 1 where k < 5 or s like 'a' escape 'ab'", nil, likeEscape},
			{"delete from t where k < 5 or s like 'a' escape 'ab'", nil, likeEscape},
			// SQLite puts the value of an equality in the place of its column, and then computes LIKE before any row.
			{"select k from t where s = 'zzz' and s like 'a' escape 'ab'", nil, likeEscape},
			{"select k from empty where s = 'zzz' and lower(s) like 'a' escape 'ab'", nil, likeEscape},
			{"select k from t where k = (select max(k) from u where s = 'zz' and s like 'a' escape 'ab')", nil, likeEscape},
		} {
			d.run(c.src, c.args...).is(c.want)
		}
		d.same()
		got := d.i.query("select k, s from t where k < 7 or s like 'a' escape 'ab' order by k")
		want := d.o.run(t, "select k, s from t where k < 7 order by k")
		is.EqualSlice(t, want.rows, got.before)
	})

	t.Run("should give the error of an escape character and of a pattern without a column before any row, as that of every constant, also where SQLite gives none", func(t *testing.T) {
		d := newDuo(t, 0, likeSetUp...)
		long := []byte(strings.Repeat("a", 50001))
		for _, c := range []struct {
			src    string
			args   []any
			strict bool
		}{
			{"select k from t where s like 'a' escape 'ab'", nil, false},
			{"select k from t where k > 100 and s like 'a' escape 'ab'", nil, true},
			{"select k from empty where s like 'a' escape 'ab'", nil, true},
			{"select k from empty where s like s escape lower('AB')", nil, true},
			{"select k from empty where s like ?", []any{long}, true},
			{"select k from t where s like 'a' escape 'ab' order by k limit 0", nil, true},
			{"select k from t where a = null and s like 'a' escape 'ab'", nil, true},
			{"select k from t where 'a' like 'b' and 'a' like 'a' escape 'ab'", nil, true},
			{"select t.k from t left join u on u.k = t.a and u.a > 50 and t.s like 'a' escape 'ab'", nil, true},
			{"select t.k from t join u on u.k = t.k and 'a' like 'a' escape 'ab' where 'a' like 'b'", nil, true},
			{"select k from t where k = (select max(k) from empty where s like 'a' escape '')", nil, true},
			{"update t set a = 1 where k > 100 and s like 'a' escape 'ab'", nil, true},
			{"delete from empty where s like 'a' escape 'ab'", nil, true},
			// Not where a row has to reach it, or where nothing is wrong.
			{"select k from empty where s like 'a' escape null", nil, false},
			{"select k from empty where s like s escape '\\'", nil, false},
			// SQLite inserts the row, so this one is the last.
			{"insert into empty values (1, 'a') on conflict (k) do update set s = 'b' where excluded.s like 'a' escape 'ab'", nil, true},
		} {
			want := d.o.run(t, c.src, oracleArgs(c.args)...)
			if c.strict {
				is.Equal(t, "", want.err, c.src)
				want.err = likeEscape
				if c.args != nil {
					want.err = "1/1: LIKE or GLOB pattern too complex"
				}
			}
			got := d.i.queryValues
			if !strings.HasPrefix(c.src, "select") {
				got = d.i.execValues
			}
			is.Equal(t, want.err, got(c.src, values(c.args)).err, c.src)
		}
		is.EqualSlice(t, nil, d.i.query("select * from empty").rows)
	})

	t.Run("should give the error of the first row in the order of the text, where SQLite's plan tests another condition or reads another table first", func(t *testing.T) {
		d := newDuo(t, 0,
			"create table t (k int primary key, n int, s text, p text) strict, without rowid",
			"create index t_n on t (n)",
			"insert into t values (1, 1, 'apple', '%e'), (2, 1, 'banana', '%a'), (3, 2, 'cherry', '%y')",
			"create table u (k int primary key, s text) strict, without rowid",
			"insert into u values (1, 'apple'), (2, 'pear')",
		)
		for _, src := range []string{
			"select k from t where s like 'a' escape p and n = 2 and k <> 3",
			"select t.k, u.k from t join u on u.k = t.n where t.s like 'a' escape t.p and u.s = 'kiwi'",
		} {
			want := d.o.run(t, src)
			is.Equal(t, "", want.err, src)
			is.EqualSlice(t, nil, want.rows)
			is.Equal(t, likeEscape, d.i.query(src).err, src)
		}
		// With a HAVING that is no aggregate, SQLite reads the rows of t in the same order.
		d.run("select n, count(*) from t where s not like '%z' escape p group by n having n not like '%'").is(likeEscape)
		// The error comes in SQLite alone where an equality puts a value in the place of every column of LIKE, or
		// of an OR with one.
		for _, src := range []string{
			"select k from t where s = 'kiwi' and s like 'a' escape s",
			"select k from t where s = 'kiwi' and p = 'ab' and s like 'a' escape p",
			"select k from t where s = 'kiwi' and (s like 'a' escape 'ab' or s = 'lime')",
		} {
			is.Equal(t, likeEscape, d.o.run(t, src).err, src)
			got := d.i.query(src)
			is.Equal(t, "", got.err, src)
			is.EqualSlice(t, nil, got.rows)
		}
		// SQLite sorts the pairs before it gives one.
		got := d.run("select t.k, u.k from t left join u on u.k = t.k where t.s not like 'a' escape t.k + 8 order by t.k, u.k")
		got.is(likeEscape)
		is.EqualSlice(t, []string{"1,1"}, got.got.before)
	})

	t.Run("should give string or blob too big for an operand that is too long, before its own errors", func(t *testing.T) {
		d := newDuo(t, 1000, likeSetUp...)
		y := strings.Repeat("y", 600)
		for _, c := range []struct {
			src  string
			args []any
			want string
		}{
			{"select k from t where s like hex(?) escape 'ab' order by k", []any{y}, tooBig},
			{"select k from t where hex(?) like s escape 'ab' order by k", []any{y}, tooBig},
			{"select k from t where s like ? || ? order by k", []any{y, y}, tooBig},
			{"select k from t where s || ? like ? || s order by k", []any{y, y}, ""},
			{"select k, s like hex(?) from t order by k", []any{y}, tooBig},
			{"select k from empty where s || ? || ? like 'a' order by k", []any{y, y}, ""},
		} {
			d.run(c.src, c.args...).is(c.want)
		}
	})
}

// TestEngine_likeNames has names that SQLite does not find: it looks up those of the pattern before those
// of the operand before LIKE.
func TestEngine_likeNames(t *testing.T) {
	d := newDuo(t, 0, likeSetUp...)
	for _, src := range []string{
		"select k from t where nosuch like 'a'",
		"select k from t where s like nosuch",
		"select k from t where s like 'a' escape nosuch",
		"select k from t where nosuch like nosuch2",
		"select k from t where nosuch like nosuch2 escape nosuch3",
		"select k from t where nosuch like 'a' escape nosuch3",
		"select k from t where nosuch not like nosuch2",
		"select k from t where nosuch like 'a' and nosuch2 not like 'a'",
		"select k from t where nosuch = 1 and nosuch2 like 'a'",
		"select k from t where nosuch like 'a' and nosuch2 = 1",
		"select k from t where a = 1 and lower(nosuch) like lower(nosuch2)",
		"select k from t where s like t.nosuch",
		"select k from t where s like nosuch.s",
		"select nosuch like nosuch2 from t",
		"select k, s not like nosuch2 from t",
		"select k from t where 'a' like nosuch",
		"select k from t where count(*) like 'a'",
		"select k from t where s like count(*)",
		"select n from t group by n having nosuch like nosuch2",
		"select k from t where k = (select k from u where nosuch like nosuch2)",
		"select t.k from t join u on u.k = t.k and s like 'a'",
		"select t.k from t join u on u.k = t.k and u.nosuch like t.nosuch2",
		"select k from nosuch where s like 'a'",
		"update t set a = 1 where nosuch like nosuch2",
		"delete from t where nosuch not like nosuch2 escape nosuch3",
	} {
		is.True(t, d.run(src).got.err != "", src)
	}
}

func TestEngine_likeEvent(t *testing.T) {
	h := &events{}
	i := newInstance(t, engine.Options{Logger: slog.New(h)})
	for _, src := range likeSetUp {
		is.Equal(t, "", i.exec(src).err, src)
	}
	for _, c := range []struct{ src, want string }{
		{"select k, s like 'a' from t where a = 10", ""},
		{"select k from t where s like 'a%'", "1"},
		{"select k from t where s like 'a%' or s not like 'b%' and (p like 'a' or k = 1)", "3"},
		{"select k from t where k = (select k from u where s like 'a%' limit 1)", "1"},
		{"select n from t where s like 'a%' group by n having max(s) like 'a%' or n = 1", "2"},
		{"select t.k from t left join u on u.k = t.k and u.s like 'a%' where t.s like 'a%'", "2"},
		{"select k from t where s like 'a%' escape 'ab'", "1"},
		{"update t set a = 11 where s like 'a%' returning k", "1"},
		{"delete from t where s like 'x%'", "1"},
	} {
		if strings.HasPrefix(c.src, "delete") {
			i.exec(c.src)
		} else {
			i.query(c.src)
		}
		e, _ := h.last(t)
		is.Equal(t, c.want, e["statement.likes"], c.src)
	}
}

// TestEngine_likeAdvice follows the advice of each refusal beside LIKE, and requires SQLite's rows of the
// refused statement of the rewrite, or, of a condition that SQLite has no function for, those that the
// condition would leave.
func TestEngine_likeAdvice(t *testing.T) {
	const (
		cases = ", which takes the two cases of an ASCII letter as one, and test the rest in the application"
		all   = "; read the rows without the condition, and test it in the application"
		sum   = "; in a statement of its own, count the rows with the condition in WHERE, which gives 0 where SUM gives NULL, and no group without a row"
		alone = "; write it as a condition of its own, or its opposite where the comparison needs it false"
	)
	// text of the second value of a row, and whether it is one.
	text := func(row string) (string, bool) {
		_, v, _ := strings.Cut(row, ",")
		s, err := strconv.Unquote(v)
		return s, err == nil
	}
	having := func(holds func(s string) bool) func(rows []string) []string {
		return func(rows []string) []string {
			return slices.DeleteFunc(rows, func(row string) bool {
				s, ok := text(row)
				return !ok || !holds(s)
			})
		}
	}
	starts := having(func(s string) bool { return strings.HasPrefix(s, "a") })
	startsNot := having(func(s string) bool { return !strings.HasPrefix(s, "a") })
	each := func(value func(v []string) string) func(rows []string) []string {
		return func(rows []string) []string {
			var got []string
			for _, row := range rows {
				got = append(got, value(strings.Split(row, ",")))
			}
			return got
		}
	}
	for _, c := range []struct {
		refused, want, rewrite string
		// outside is the part of the application, or nil.
		outside func(rows []string) []string
	}{
		{"select k, s from t where s glob 'a*'", "GLOB; write LIKE with % for *, and _ for ? and for a class such as [a-z]" + cases + ", or, for a prefix, write its range, as in v >= 'ab' AND v < 'ac'", "select k, s from t where s like 'a%'", starts},
		{"select k, s from t where s glob 'a*'", "GLOB; ", "select k, s from t where s >= 'a' and s < 'b'", nil},
		{"select k, s from t where glob('a?c', s)", "GLOB; ", "select k, s from t where s like 'a_c'", starts},
		{"select k, s from t where s glob '[a-b]*'", "GLOB; ", "select k, s from t where s like '_%'", having(func(s string) bool { return s != "" && (s[0] == 'a' || s[0] == 'b') })},
		{"select k, s from t where s not glob 'a*'", "NOT GLOB" + all + ", or, for a prefix, write the texts outside its range, as in v < 'ab' OR v >= 'ac'", "select k, s from t", startsNot},
		{"select k, s from t where s not glob 'a*'", "NOT GLOB; ", "select k, s from t where s < 'a' or s >= 'b'", nil},
		{"select k, s from t where like('a%', s)", "function like; write the operator, as in v LIKE p for like(p, v)", "select k, s from t where s like 'a%'", nil},
		{"select k, like(p, s, e) from t where k < 3", "function like; ", "select k, s like p escape e from t where k < 3", nil},
		{"select k, s from t where s like 'A%' collate binary", "COLLATE beside LIKE; leave it out, since LIKE compares the same with every collation", "select k, s from t where s like 'A%'", nil},
		{"select k, s from t where s collate nocase like 'æ%'", "COLLATE beside LIKE; ", "select k, s from t where s like 'æ%'", nil},
		{"select k from t where (s like 'a%') = 1", "LIKE as an operand" + alone, "select k from t where s like 'a%'", nil},
		{"select k from t where (s like 'a%') = 0", "LIKE as an operand" + alone, "select k from t where s not like 'a%'", nil},
		{"select k from t where s like p is null", "LIKE tested for NULL; test each operand, the escape character too, as in v IS NULL OR p IS NULL, or v IS NOT NULL AND p IS NOT NULL", "select k from t where s is null or p is null", nil},
		{"select k from t where (s like p escape e) is null", "LIKE tested for NULL; ", "select k from t where s is null or p is null or e is null", nil},
		{"select k from t where s not like p is not null", "LIKE tested for NULL; ", "select k from t where s is not null and p is not null", nil},
		{"select k, (s like 'a%') + (p like 'a%') from t", "LIKE as an operand; select each condition as a result column of its own", "select k, s like 'a%', p like 'a%' from t",
			each(func(v []string) string {
				if v[1] == "null" || v[2] == "null" {
					return v[0] + ",null"
				}
				return v[0] + "," + map[string]string{"00": "0", "01": "1", "10": "1", "11": "2"}[v[1]+v[2]]
			})},
		{"select sum(s like 'a%') from t", "LIKE as an operand" + sum, "select count(*) from t where s like 'a%'", nil},
		{"select sum(case when s like 'a%' then n end) from t", "LIKE in a condition of CASE or iif; write a statement for each value, with the LIKE in its WHERE", "select sum(n) from t where s like 'a%'", nil},
		{"select k from t where case when s like 'a%' then 1 else 2 end = 2", "LIKE in a condition of CASE or iif; write a statement for each value, with the LIKE in its WHERE", "select k from t where s not like 'a%' or s is null", nil},
		{"select count(s like 'a%') from t", "LIKE as an operand; select each condition as a result column of its own, and group and aggregate the rows outside the statement", "select k, s like 'a%' from t",
			func(rows []string) []string {
				return []string{fmt.Sprint(len(slices.DeleteFunc(rows, func(row string) bool { return strings.HasSuffix(row, "null") })))}
			}},
		{"select count(*) from t where s is not null group by (s like 'a%') + 1", "LIKE as an operand; group by each condition as a key of its own, and combine the groups", "select count(*) from t where s is not null group by s like 'a%'", nil},
		{"select k from t where not s like 'a%'", "NOT operator; write NOT LIKE for LIKE, and LIKE for NOT LIKE", "select k from t where s not like 'a%'", nil},
		{"select k from t where not s not like 'a%'", "NOT operator; write NOT LIKE for LIKE, and LIKE for NOT LIKE", "select k from t where s like 'a%'", nil},
	} {
		d := newDuo(t, 0, likeSetUp...)
		got := d.i.query(c.refused)
		is.True(t, strings.HasPrefix(got.message, "s4ql: not supported: "+c.want), c.refused+": "+got.message)
		want := d.o.run(t, c.refused)
		is.Equal(t, "", want.err, c.refused)
		rewritten := d.i.query(c.rewrite)
		is.Equal(t, "", rewritten.err, c.rewrite)
		rows := rewritten.rows
		if c.outside != nil {
			rows = c.outside(rows)
		}
		is.EqualSlice(t, slices.Sorted(slices.Values(want.rows)), slices.Sorted(slices.Values(rows)), c.refused)
	}

	t.Run("should advise the rows that a condition without a function in SQLite is for", func(t *testing.T) {
		d := newDuo(t, 0, likeSetUp...)
		for _, c := range []struct {
			refused, want, err, rewrite string
			outside                     func(rows []string) []string
			rows                        []string
		}{
			{"select k, s from t where s regexp '^a.c$'", "REGEXP, for which SQLite has no function; write LIKE with % and _" + cases, "1/1: no such function: regexp", "select k, s from t where s like 'a_c'", starts, []string{`1,"abc"`, `8,"a_c"`}},
			{"select k, s from t where s not regexp '^a'", "NOT REGEXP, for which SQLite has no function" + all, "1/1: no such function: regexp", "select k, s from t where k < 4", startsNot, []string{`2,"ABC"`, `3,""`}},
			{"select k, s from t where s match 'b'", "MATCH, which SQLite has for full-text search only; write LIKE '%word%'" + cases, "1/1: unable to use function MATCH in the requested context", "select k, s from t where s like '%b%' and k < 5", starts, []string{`1,"abc"`}},
			{"select k, s from t where s not match 'b'", "NOT MATCH, which SQLite has for full-text search only" + all, "1/1: unable to use function MATCH in the requested context", "select k, s from t where k < 3", startsNot, []string{`2,"ABC"`}},
		} {
			got := d.i.query(c.refused)
			is.True(t, strings.HasPrefix(got.message, "s4ql: not supported: "+c.want+" (at offset "), c.refused+": "+got.message)
			is.Equal(t, c.err, d.o.run(t, c.refused).err, c.refused)
			rewritten := d.i.query(c.rewrite)
			is.Equal(t, "", rewritten.err, c.rewrite)
			is.EqualSlice(t, c.rows, slices.Sorted(slices.Values(c.outside(rewritten.rows))), c.rewrite)
		}
	})

	t.Run("should sort groups by a value that has a LIKE outside the statement", func(t *testing.T) {
		d := newDuo(t, 0, likeSetUp...)
		const refused = "select n, count(*) from t group by n order by (max(s) like 'a%') + 1, n"
		got := d.i.query(refused)
		is.True(t, strings.Contains(got.message, "LIKE as an operand; select each condition as a result column of its own, and sort by the whole value outside the statement, without LIMIT (at offset "), got.message)
		rewritten := d.i.query("select n, count(*), max(s) like 'a%' from t group by n order by n")
		is.Equal(t, "", rewritten.err)
		rows := rewritten.rows
		slices.SortStableFunc(rows, func(a, b string) int {
			return strings.Compare(a[strings.LastIndex(a, ","):], b[strings.LastIndex(b, ","):])
		})
		for i := range rows {
			rows[i] = rows[i][:strings.LastIndex(rows[i], ",")]
		}
		is.EqualSlice(t, d.o.run(t, refused).rows, rows)
	})

	t.Run("should pass the value of a subquery as an argument", func(t *testing.T) {
		d := newDuo(t, 0, likeSetUp...)
		const refused = "select k from t where s like (select p from u where k = 1) order by k"
		got := d.i.query(refused)
		is.True(t, strings.HasPrefix(got.message, "s4ql: not supported: subquery beside LIKE; run it as a statement of its own first, and give its value as an argument, or, where it names a column of the statement, select it in a subquery in FROM, and compare with its alias in the SELECT around it, which also has any aggregate, GROUP BY, window function, DISTINCT, ORDER BY, and LIMIT, as in SELECT * FROM (SELECT ..., (SELECT ...) AS p FROM ...) AS x WHERE x.s LIKE x.p, which also gives the keys for an UPDATE or a DELETE (at offset "), got.message)
		is.EqualSlice(t, []string{`"a%"`}, d.i.query("select p from u where k = 1").rows)
		is.EqualSlice(t, d.o.run(t, refused).rows, d.i.queryValues("select k from t where s like ? order by k", values([]any{"a%"})).rows)
	})

	const upsert = "insert into t (k, n) values (1, 7) on conflict (k) do update set "
	for _, c := range []struct {
		refused, want string
		rewrite       []string
	}{
		{"update t set n = s like 'a%' where s is not null", "LIKE in SET; select the keys of the rows for each value first, then write one UPDATE for each value, with its keys in WHERE, in one transaction", []string{
			"select k from t where s is not null and s like 'a%'", "select k from t where s is not null and s not like 'a%'",
			"update t set n = 1 where k in (KEYS)", "update t set n = 0 where k in (KEYS)",
		}},
		{upsert + "n = s like 'a%'", "LIKE in SET; compute it from a SELECT of the row of that key, in the same transaction, and write the value, 0, 1, or NULL", []string{
			"select s like 'a%' from t where k = 1", upsert + "n = KEYS",
		}},
		{"insert into t (k, n) values (50, 'abc' like 'A%')", "LIKE in VALUES; select it in a statement of its own first, and pass its value as a ?", []string{
			"select 'abc' like 'A%'", "insert into t (k, n) values (50, KEYS)",
		}},
		{"insert into t (k, n) values (50, case when 'abc' like 'A%' then 3 end)", "LIKE in VALUES; select it in a statement of its own first, and pass its value as a ?", []string{
			"select 'abc' like 'A%'", "insert into t (k, n) values (50, case when KEYS = 1 then 3 end)",
		}},
		{"create table v (k int primary key, v int default ('abc' like 'A%')) strict, without rowid", "LIKE in a DEFAULT; write the value that it gives, 0, 1, or NULL", []string{
			"create table v (k int primary key, v int default 1) strict, without rowid", "insert into v (k) values (1)",
		}},
	} {
		d := newDuo(t, 0, likeSetUp...)
		got := d.i.exec(c.refused)
		is.True(t, strings.HasPrefix(got.message, "s4ql: not supported: "+c.want+" (at offset "), c.refused+": "+got.message)
		is.Equal(t, "", d.o.run(t, c.refused).err, c.refused)
		var keys []string
		for _, src := range c.rewrite {
			if strings.HasPrefix(src, "select") {
				keys = append(keys, strings.Join(d.i.query(src).rows, ", "))
				continue
			}
			if strings.Contains(src, "KEYS") {
				src, keys = strings.Replace(src, "KEYS", keys[0], 1), keys[1:]
			}
			is.Equal(t, "", d.i.exec(src).err, src)
		}
		table := "t"
		if strings.HasPrefix(c.refused, "create") {
			table = "v"
			is.Equal(t, "", d.o.run(t, c.rewrite[1]).err)
		}
		q := "select * from " + table + " order by k"
		is.EqualSlice(t, d.o.run(t, q).rows, d.i.query(q).rows, c.refused)
	}
}

// TestJudgeValues_like gives the judge of the statements that no model holds answers that s4ql must not give.
func TestJudgeValues_like(t *testing.T) {
	const likeEscape = "1/1: ESCAPE expression must be a single character"
	d := newDuo(t, 0, likeSetUp...)
	for _, c := range []struct {
		src, err string
		accepted bool
	}{
		{"delete from empty where s like 'a' escape 'ab'", likeEscape, true},
		{"delete from empty where s like 'a' escape 'ab'", "", false},
		{"update t set a = 1 where k > 100 and s like 'a' escape 'ab'", "", false},
		{"insert into empty values (1, 'a') on conflict (k) do update set s = 'b' where excluded.s like 'a' escape 'ab'", "", false},
		{"select k from t where k = (select max(k) from u where s like 'a' escape 'ab') order by k limit 0", likeEscape, false},
		{"select k from t where k = (select max(k) from u where s like 'a' escape 'ab') order by k limit 0", "", true},
		{"select k from empty where k = 1 or k = (select max(k) from u where s like 'a' escape 'ab')", "", true},
		{"delete from empty where k = 1 or k = (select max(k) from u where s like 'a' escape 'ab')", "", true},
		{"delete from t where (k = 1 or k = 2) and k = (select max(k) from t where s like 'a' escape s)", "", false},
		{"delete from empty where (k = 1 or k = (select max(k) from u where s like 'a' escape 'ab')) and exists (select * from u)", "", true},
		{"delete from u where k = 1 and s like 'a' escape s and (k = 1 or exists (select * from empty))", "", false},
		{"select k, exists (select * from empty where s like 'a' escape 'ab') from t", likeEscape, true},
		{"select k, exists (select * from u where s like 'a' escape s) from empty", likeEscape, true},
		{"insert into t (k, n) values (20, null) on conflict (k) do update set s = 'b' where excluded.s like 'a' escape 'ab'", likeEscape, true},
	} {
		t.Run(fmt.Sprintf("should accept (%v) the error %q of %v", c.accepted, c.err, c.src), func(t *testing.T) {
			s, err := stmt.Check(c.src)
			is.NotError(t, err)
			got := answer{err: c.err}
			if c.err != "" {
				got.offset = -1
			}
			query := strings.HasPrefix(c.src, "select")
			if query && c.err == "" {
				got = d.i.query(c.src)
			}
			if !query && c.accepted && c.err == "" {
				got = d.i.exec(c.src)
			}
			failure := settleText(t, d.i, d.o, stmttest.Call{Src: c.src, Query: query}, s, got)
			is.Equal(t, c.accepted, failure == "", failure)
		})
	}
}

// LIKE in RETURNING, in a group that is named by its alias, in the ON of three tables, and on the
// columns of a key of several, gives what SQLite gives.
func TestEngine_likeBesideOthers(t *testing.T) {
	d := newDuo(t, 0, append(slices.Clone(likeSetUp),
		"create table w (a int, c text, q text, primary key (a, c)) strict, without rowid",
		"insert into w values (1, 'abc', 'a%'), (1, 'ABC', '%C'), (1, 'b', null), (2, 'abd', '_b_'), (3, 'æ', 'Æ')")...)
	for _, test := range []struct {
		src  string
		args []any
	}{
		{"select a, c from w where c like 'AB%' order by a, c", nil},
		{"select a, c from w where a = 1 and c like 'ab%' order by a desc, c desc", nil},
		{"select c like q as m, count(*) from w group by m order by m", nil},
		{"select c like ? as m, max(c) from w group by 1 having max(c) not like 'b%' order by m", []any{"ab%"}},
		{"select t.k, w.c, v.c from t join w on w.a = t.k and w.c = t.s left join w as v on v.a = w.a and v.c not like w.c order by t.k, w.a, w.c, v.a, v.c", nil},
		{"insert into w values (4, 'x' || 'Y', coalesce(null, 'X%')) returning c like q, c like ?, q like null", []any{"xy"}},
		{"update w set q = 'æ' where a = 3 returning c like q as m, c not like '_'", nil},
		{"delete from w where a = 2 returning a, c like ? escape '!'", []any{"!abd"}},
		{"select * from w order by a, c", nil},
	} {
		want := d.o.run(t, test.src, oracleArgs(test.args)...)
		is.Equal(t, "", want.err, test.src)
		is.Equal(t, want.String(), d.i.queryValues(test.src, values(test.args)).String(), test.src)
	}
}

// TestEngine_likeInReturning runs a LIKE of a RETURNING, which SQLite computes as the call that it is: one
// without a column when the first row reaches it, with what is inside it, and not before the statement.
func TestEngine_likeInReturning(t *testing.T) {
	const bad = "'a' like 'a' escape 'ab'"
	steps := []string{
		"delete from t where k = 2 returning " + bad,
		"delete from t where k = 2 returning k, 'a' not like 'a' escape 'ab'",
		"delete from t where k = 2 returning lower('A') like 'a' escape 'ab'",
		"delete from t where k = 2 returning 1 + 9223372036854775807 like 'b'",
		"delete from t where k = 2 returning 'a' like 'b' escape 1 + 9223372036854775807",
		"update t set s = 'x' where k = 2 returning " + bad,
		"insert into t values (1, 'z') on conflict (k) do nothing returning " + bad,
		"insert into t values (1, 'z') on conflict (k) do update set s = 'q' where k = 9 returning " + bad,
		// A row reaches it, and the statement changes nothing.
		"delete from t where k = 1 returning " + bad,
		"update t set s = 'x' where k = 1 returning " + bad,
		"insert into t values (4, 'z') returning " + bad,
		"insert into t values (1, 'z') on conflict (k) do update set s = 'q' returning " + bad,
		"delete from t where k = 2 returning s like 'a' escape 'ab'",
		"delete from t where k = 1 returning s like 'a' escape 'ab'",
		// Calls inside of it, of the clock, of random bytes, and with an argument.
		"update t set s = 'New' where k = 1 returning s like lower(?), lower(?) like s, unixepoch() like unixepoch(), hex(randomblob(2)) like '____', s like unixepoch()",
		"insert into t values (5, 'AB'), (6, 'cd') returning s like lower(?), lower(?) not like 'new', current_timestamp like datetime(), randomblob(1) like null",
		"delete from t where s like lower(?) returning k, s like lower(?)",
		"delete from t where unixepoch() like '1%' and hex(randomblob(1)) like '__' returning k, 'x' like lower('X')",
	}
	d := newDuo(t, 0)
	is.Equal(t, "", d.hunt(huntStep{src: "create table t (k int primary key, s text) strict, without rowid"}, false))
	is.Equal(t, "", d.hunt(huntStep{src: "insert into t values (1, 'a'), (3, 'c')"}, false))
	for _, src := range steps {
		args := slices.Repeat([]any{"NEW"}, strings.Count(src, "?"))
		is.Equal(t, "", d.hunt(huntStep{src: src, args: args}, false), src)
	}
}
