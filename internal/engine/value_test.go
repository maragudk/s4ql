package engine_test

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// valueStatements is how many statements [TestEngine_valueSearch] draws.
var valueStatements = flag.Int("value-statements", 4000, "the statements between values that TestEngine_valueSearch draws")

// valueSetUp is the tables of the comparisons between values: t with an index on each type and rows
// with NULL, u for the subqueries, and e without a row.
var valueSetUp = []string{
	"create table t (k int primary key, a int, r real, s text, b blob, n int not null) strict, without rowid",
	"create index t_a on t (a)",
	"create index t_s on t (s)",
	"create index t_na on t (n, a)",
	"insert into t values (1, 10, 1.5, 'x', x'01', 1)",
	"insert into t values (2, 20, -0.0, 'y', x'02', 1)",
	"insert into t values (3, 30, null, 'Y', x'', 2)",
	"insert into t values (4, null, 4.5, null, null, 2)",
	"insert into t values (5, 10, 5.5, 'z', x'05', 3)",
	"create table u (k int primary key, a int, r real, s text, b blob) strict, without rowid",
	"insert into u values (1, 10, 1.5, 'x', x'01')",
	"insert into u values (2, null, 0.0, null, x'')",
	"insert into u values (3, 30, null, 'y', null)",
	"create table e (k int primary key, a int, r real, s text, b blob, n int not null) strict, without rowid",
}

// valuePaths are the ways to read t of [valueSetUp] that a test can force, the rules' own first.
var valuePaths = []engine.Path{{}, {Full: true}, {Primary: true}, {Index: "t_a"}, {Index: "t_s"}, {Index: "t_na"}}

func TestEngine_values(t *testing.T) {
	// The values of each class: literals, parameters, expressions, and subqueries of one row, of none,
	// and of a NULL. A parameter is written as a ? and its argument.
	type value struct {
		src  string
		args []any
	}
	null := []value{{"null", nil}, {"?", []any{nil}}}
	classes := map[string][]value{
		"integer": {{"1", nil}, {"?", []any{int64(2)}}, {"-1 + 2", nil}, {"(select count(*) from u where a is not null)", nil}, {"(select a from u where k = 2)", nil}, {"(select k from u where k = 9)", nil}, {"(select max(k) from u where k < ?)", []any{int64(3)}}},
		"real":    {{"1.5", nil}, {"?", []any{math.Copysign(0, -1)}}, {"0.0", nil}, {"0.5 + 1.0", nil}, {"(select r from u where k = 1)", nil}, {"(select avg(a) from u where k = 9)", nil}},
		"text":    {{"'x'", nil}, {"?", []any{"y"}}, {"lower(?)", []any{"X"}}, {"'x' || ''", nil}, {"(select s from u where k = 1)", nil}, {"(select max(s) from e)", nil}},
		"blob":    {{"x'01'", nil}, {"?", []any{[]byte{}}}, {"(select b from u where k = 1)", nil}, {"randomblob(1)", nil}},
	}
	operators := []string{"=", "==", "<>", "!=", "<", "<=", ">", ">="}

	t.Run("should give SQLite's rows for every comparison of two values of one class, by every access", func(t *testing.T) {
		d := newDuo(t, 0, valueSetUp...)
		for _, vs := range classes {
			vs := slices.Concat(vs, null)
			for i, a := range vs {
				for j, b := range vs {
					op := operators[(i+j)%len(operators)]
					for k, src := range []string{
						"select k from t where %v",
						"select k from t where a = 10 and %v",
						"select k from t where %v and s >= 'x' order by k desc limit 2",
						"select count(*) from t where %v and n = 2",
					} {
						d.i.e.SetPath(valuePaths[(i+j+k)%len(valuePaths)])
						for _, op := range []string{op, operators[(i+j+k+3)%len(operators)]} {
							d.run(fmt.Sprintf(src, a.src+" "+op+" "+b.src), slices.Concat(a.args, b.args)...).ok()
						}
					}
				}
			}
		}
	})

	t.Run("should give SQLite's rows for the truth of every operator, at every access", func(t *testing.T) {
		d := newDuo(t, 0, valueSetUp...)
		for _, path := range valuePaths {
			d.i.e.SetPath(path)
			for _, op := range operators {
				for _, b := range []any{int64(1), int64(2), int64(3), nil} {
					got := d.run("select k from t where ? "+op+" 2", b)
					got.ok()
					is.True(t, len(got.got.rows) == 0 || len(got.got.rows) == 5)
					is.True(t, b != nil || len(got.got.rows) == 0, "NULL compared with 2 is not true")
				}
			}
			for _, c := range []struct {
				src  string
				args []any
				rows int
			}{
				{"? is null", []any{nil}, 5}, {"? is null", []any{int64(0)}, 0}, {"? is not null", []any{""}, 5}, {"? is not null", []any{nil}, 0},
				{"(select a from u where k = 2) is null", nil, 5}, {"(select a from u where k = 9) is null", nil, 5}, {"(select a from u where k = 1) is null", nil, 0},
				{"(select sum(a) from u) is not null", nil, 5}, {"(select k from u where k = ?) is not null", []any{int64(4)}, 0},
				{"? in (1, 2)", []any{int64(2)}, 5}, {"? in (1, 2)", []any{int64(3)}, 0}, {"? in (1, null)", []any{int64(3)}, 0}, {"? not in (1, null)", []any{int64(3)}, 0},
				{"? not in (1, 2)", []any{int64(3)}, 5}, {"null in (1)", nil, 0}, {"null not in (1)", nil, 0}, {"'x' || '' in ('y', lower('X'))", nil, 5},
				{"(select count(*) from u) in (3)", nil, 5}, {"(select a from u where k = 9) not in (3)", nil, 0},
				// A list with a column is tested for each row.
				{"10 in (a, 7)", nil, 2}, {"10 not in (a, 7)", nil, 2}, {"(select max(k) from u) in (k, a)", nil, 1}, {"2 in (k + 1, n)", nil, 3},
			} {
				got := d.run("select k from t where "+c.src, c.args...)
				got.ok()
				is.Equal(t, c.rows, len(got.got.rows), c.src)
			}
		}
	})

	t.Run("should test a condition between values in every place that takes a comparison, as SQLite does", func(t *testing.T) {
		d := newDuo(t, 0, valueSetUp...)
		for _, truth := range []struct {
			src  string
			args []any
		}{
			{"1 = 1", nil}, {"1 = 0", nil}, {"null = 1", nil}, {"? = 1", []any{int64(1)}}, {"? = 1", []any{nil}}, {"? is null", []any{nil}}, {"2 not in (1, ?)", []any{int64(2)}},
		} {
			for _, src := range []string{
				"select k from t where %v and k >= 2",
				"select n, count(*) from t group by n having %v and count(*) > 1 order by n",
				"select count(*) from t having %v",
				"select o.k, i.k from t o join u i on i.k = o.n and %v",
				"select o.k, i.k from t o join u i on i.k = o.n where %v and o.k > 1",
				"select k from t where k = (select max(k) from u where %v)",
				"select k from t where exists (select k from u where %v)",
				"insert into t values (1, 1, 1.0, 'n', x'', 1) on conflict (k) do update set s = s || 'u' where %v and n = 1",
				"update t set s = s || 'v' where %v",
				"update t set k = k + 10 where k < 3 and %v",
				"delete from t where k > 4 and %v",
				"delete from t where %v",
			} {
				d.run(fmt.Sprintf(src, truth.src), truth.args...).ok()
				d.same()
			}
			d = newDuo(t, 0, valueSetUp...)
		}
	})

	t.Run("should count no change, and commit nothing, for a write whose condition is not true, as for one that finds no row", func(t *testing.T) {
		h := &events{}
		i := newInstance(t, engine.Options{Logger: slog.New(h)})
		for _, src := range valueSetUp {
			is.Equal(t, "", i.exec(src).err, src)
		}
		before, commits := i.state(), len(readLog(i.store))
		event := func(src string) map[string]string {
			got := i.exec(src)
			is.Equal(t, "", got.err, src)
			is.True(t, got.result.SetsChanges, src)
			is.Equal(t, int64(0), got.result.Changes, src)
			is.Equal(t, commits, len(readLog(i.store)), src)
			is.Equal(t, before, i.state(), src)
			e, _ := h.last(t)
			is.Equal(t, "0", e[engine.AttrRowsRead], src)
			delete(e, "duration.total")
			delete(e, "statement.sql")
			delete(e, engine.AttrAccess)
			return e
		}
		for _, change := range []string{"update t set a = 1", "delete from t"} {
			want := event(change + " where k = 99")
			for _, condition := range []string{"1 = 0", "null = 1", "null in (1)", "k = 1 and 'a' > 'b'", "2 < 1 and k + 9223372036854775807 > 0"} {
				is.Equal(t, fmt.Sprint(want), fmt.Sprint(event(change+" where "+condition)), change+condition)
			}
		}
	})

	t.Run("should read no row for a condition that is not true, wherever it stands, by every access, and leave the access of the other conditions where it is true", func(t *testing.T) {
		h := &events{}
		i := newInstance(t, engine.Options{Logger: slog.New(h)})
		for _, src := range valueSetUp {
			is.Equal(t, "", i.exec(src).err, src)
		}
		access := func(src string) string {
			got := i.query(src)
			is.Equal(t, "", got.err, src)
			e, _ := h.last(t)
			return fmt.Sprint(e[engine.AttrAccess], " ", e[engine.AttrIndex], " ", e[engine.AttrRowsRead], " ", e[engine.AttrRows])
		}
		for _, others := range []string{"k = 2", "k > 2", "a = 10", "s >= 'x'", "n = 1 and a = 10", "n = 1", "b is not null", "k in (1, 2)", "a + 1 = 11"} {
			for _, order := range []string{"", " order by a, k", " order by k limit 2"} {
				want := access("select * from t where " + others + order)
				for _, c := range []string{"%v and 1 = 1", "2 > 1 and %v", "%v and 'a' in ('b', 'a')"} {
					is.Equal(t, want, access("select * from t where "+fmt.Sprintf(c, others)+order), others+order)
				}
			}
			for _, path := range valuePaths {
				i.e.SetPath(path)
				for _, c := range []string{"%v and 1 = 0", "null = 1 and %v"} {
					is.Equal(t, "none  0 0", access("select * from t where "+fmt.Sprintf(c, others)), others)
				}
			}
			i.e.SetPath(engine.Path{})
		}
		// The join looks nothing up.
		is.Equal(t, "none  0 0", access("select o.k from t o join u i on i.k = o.n and 1 = 0"))
		e, _ := h.last(t)
		is.Equal(t, "0", e["statement.join.lookups"])
	})

	t.Run("should compute the subquery of a condition between values once, before any row, and test the condition once", func(t *testing.T) {
		h := &events{}
		i := newInstance(t, engine.Options{Logger: slog.New(h)})
		for _, src := range valueSetUp {
			is.Equal(t, "", i.exec(src).err, src)
		}
		for _, c := range []struct{ src, read, subqueries, rows string }{
			// Five rows of t, and three of u for each subquery.
			{"select k from t where (select count(*) from u) > 0", "8", "3", "5"},
			{"select k from t where 0 < (select count(*) from u)", "8", "3", "5"},
			{"select k from t where (select count(*) from u) = (select count(k) from u)", "11", "6", "5"},
			{"select k from t where (select sum(k) from u) is not null", "8", "3", "5"},
			{"select k from t where (select count(*) from u) in (2, 3)", "8", "3", "5"},
			{"select k from t where (select count(*) from u) = 0", "3", "3", "0"},
			{"select k from t where 1 = 0 and (select count(*) from u) = 3", "3", "3", "0"},
			{"select k from e where (select count(*) from u) = 3", "3", "3", "0"},
			{"select k from t where (select count(*) from u) = 3 order by k limit 0", "0", "", "0"},
			// A condition that is not true inside the subquery reads none of its rows.
			{"select k from t where (select count(*) from u where 1 = 0) = 0", "5", "0", "5"},
		} {
			is.Equal(t, "", i.query(c.src).err, c.src)
			e, _ := h.last(t)
			is.Equal(t, c.read, e[engine.AttrRowsRead], c.src)
			is.Equal(t, c.subqueries, e["statement.subqueries.rows_read"], c.src)
			is.Equal(t, c.rows, e[engine.AttrRows], c.src)
		}
	})

	t.Run("should compute every constant and every subquery before it tests a condition between values, so that their errors come whatever the rows", func(t *testing.T) {
		const more = "evaluation error"
		d := newDuo(t, 1000, valueSetUp...)
		long := strings.Repeat("a", 600)
		for _, table := range []string{"t", "e"} {
			for _, c := range []struct {
				where string
				args  []any
				err   string
			}{
				{"9223372036854775807 + 1 > 0", nil, more},
				{"9223372036854775807 + 1 > 0 and 1 = 0", nil, more},
				{"1 = 0 and 9223372036854775807 + 1 > 0", nil, more},
				{"1 = 0 and 1 / ? = 1", []any{int64(0)}, more},
				{"1 in (1, 1 / ?)", []any{int64(0)}, more},
				{"k = 99 and 1 / ? = 1", []any{int64(0)}, more},
				{"? || ? = ''", []any{long, long}, tooBig},
				{"1 = 0 and ? || ? = ''", []any{long, long}, tooBig},
				{"(select a from u) = 10", nil, more},
				{"1 = 0 and (select a from u) is null", nil, more},
				{"1 = (select k from u where k = 1 / ?)", []any{int64(0)}, more},
				{"(select sum(k + 9223372036854775804) from u) > 0", nil, "1/1: integer overflow"},
				// A condition that is not true guards every condition that is tested for each row, wherever
				// it stands.
				{"1 = 0 and k / (k - k) = 1", nil, ""},
				{"k / (k - k) = 1 and 1 = 0", nil, ""},
				{"k + 9223372036854775807 > 0 and null = 1", nil, ""},
				{"randomblob(1001) = x'' and 1 = 0", nil, ""},
				{"k in (1, 1 / (k - k)) and ? is null", []any{int64(1)}, ""},
			} {
				for _, src := range []string{"select k from " + table + " where ", "select count(*) from " + table + " where ", "select k from " + table + " where %v order by k limit 0",
					"update " + table + " set a = 0 where ", "delete from " + table + " where "} {
					if !strings.Contains(src, "%v") {
						src += "%v"
					} else if strings.Contains(c.where, "(select") {
						// LIMIT 0 computes no subquery.
						continue
					}
					src := fmt.Sprintf(src, c.where)
					before := d.i.state()
					got := d.i.execOrQuery(src, c.args)
					is.Equal(t, c.err, got.err, src)
					is.Equal(t, before, d.i.state(), src)
				}
			}
		}
	})

	t.Run("should test a condition with a subquery after the conditions before it in the text, as SQLite does on each row, and any other before every row", func(t *testing.T) {
		h := &events{}
		d := &duo{t: t, i: newInstanceLimited(t, engine.Options{Logger: slog.New(h)}, nil, 1000), o: newOracleLimited(t, 1000)}
		for _, src := range valueSetUp {
			d.run(src).ok()
		}
		long := strings.Repeat("a", 600)
		for _, c := range []struct {
			src  string
			args []any
			err  string
			none bool
		}{
			{"select k from t where s || ? || ? = '' and (select count(*) from u) > 5", []any{long, long}, tooBig, false},
			{"select k from t where s || ? || ? = '' and ? = (select count(*) from u)", []any{long, long, int64(1)}, tooBig, false},
			{"select k from t where s || ? || ? = '' and (select a from u where k = 9) is not null", []any{long, long}, tooBig, false},
			{"select k from t where s in (s || ? || ?) and (select a from u where k = 9) is not null", []any{long, long}, tooBig, false},
			{"select k from t where randomblob(1001) = x'' and (select a from u where k = 9) is not null", nil, tooBig, false},
			{"select count(*) from t where s || ? || ? = '' and (select count(*) from u) in (7, 8)", []any{long, long}, tooBig, false},
			{"select o.k from t o join u i on i.k = o.n and (select count(*) from u) > 5 where o.s || ? || ? = ''", []any{long, long}, tooBig, false},
			{"delete from t where s || ? || ? = '' and (select count(*) from u) > 5", []any{long, long}, tooBig, false},
			{"update t set a = 1 where s || ? || ? = '' and (select count(*) from u) > 5", []any{long, long}, tooBig, false},
			// No row reaches the text.
			{"select k from e where s || ? || ? = '' and (select count(*) from u) > 5", []any{long, long}, "", false},
			{"select k from t where k = 99 and s || ? || ? = '' and (select count(*) from u) > 5", []any{long, long}, "", false},
			// The first condition that is not true ends them.
			{"select k from t where (select count(*) from u) > 5 and s || ? || ? = ''", []any{long, long}, "", true},
			{"delete from t where (select count(*) from u) > 5 and s || ? || ? = ''", []any{long, long}, "", true},
			{"select k from t where k > 1 and (select count(*) from u) > 5 and s || ? || ? = ''", []any{long, long}, "", true},
			{"select k from t where s || ? || ? = '' and 1 = 0", []any{long, long}, "", true},
			{"select k from t where s || ? || ? = '' and (select count(*) from u) > 5 and ? is null", []any{long, long, int64(1)}, "", true},
			{"select o.k from t o join u i on i.k = o.n and (select count(*) from u) > 5 where i.s || ? || ? = ''", []any{long, long}, "", true},
		} {
			got := d.run(c.src, c.args...)
			got.is(c.err)
			if e, _ := h.last(t); c.err == "" {
				is.Equal(t, c.none, e[engine.AttrAccess] == "none", c.src)
			}
			d.same()
		}
	})

	t.Run("should test no condition of a write in a read-only transaction, which fails with SQLite's error of a write", func(t *testing.T) {
		d := newDuo(t, 1000, valueSetUp...)
		// The text fits, and the record of it in the list of IN does not.
		long := strings.Repeat("a", 999)
		is.NotError(t, d.i.c.BeginReadOnly(t.Context()))
		for _, src := range []string{"delete from t where 'a' in (?, 'b')", "update t set a = 1 where ? in ('a', 'b')", "delete from t where ? = 'a'", "delete from t where ? = 'a' and (select count(*) from u) in (3)"} {
			is.Equal(t, "8/8: attempt to write a readonly database", d.i.execValues(src, values([]any{long})).err, src)
		}
	})

	t.Run("should call randomblob in a condition between values for each row that reaches it, in the order of the text", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		for _, src := range valueSetUp {
			is.Equal(t, "", i.exec(src).err, src)
		}
		for _, c := range []struct {
			src   string
			draws int
			rows  int
		}{
			{"select k from t where randomblob(4) <> randomblob(4)", 10, 5},
			{"select k from t where x'' <> randomblob(4)", 5, 5},
			{"select k from t where k > 3 and hex(randomblob(4)) <> ''", 2, 2},
			{"select k from t where 1 = 0 and randomblob(4) <> x''", 0, 0},
			{"select k from t where randomblob(4) <> x'' and 1 = 0", 0, 0},
			{"select k from t where randomblob(4) in (x'', randomblob(4))", 10, 0},
			{"select k from t where x'' in (randomblob(4), x'')", 5, 5},
			{"select k from e where randomblob(4) <> x''", 0, 0},
		} {
			i.random.count()
			before, _ := i.random.drawn()
			got := i.query(c.src)
			is.Equal(t, "", got.err, c.src)
			after, _ := i.random.drawn()
			is.Equal(t, c.draws, after-before, c.src)
			is.Equal(t, c.rows, len(got.rows), c.src)
		}
	})

	t.Run("should refuse two values of different classes, by the types alone, as it refuses them beside a column", func(t *testing.T) {
		d := newDuo(t, 0, valueSetUp...)
		for _, c := range []struct {
			where string
			args  []any
			want  string
		}{
			{"1 = '1'", nil, "a string literal compared with an integer literal"},
			{"'1' = 1", nil, "an integer literal compared with a string literal"},
			{"1 = 1.0", nil, "a real literal compared with an integer literal"},
			{"? = 1", []any{"1"}, "an integer literal compared with argument 1, which is text"},
			{"? < ?", []any{int64(1), 1.0}, "argument 2, which is a real, compared with argument 1, which is an integer"},
			{"1 + 1 = 'a'", nil, "a string literal compared with an expression of type integer"},
			{"lower('A') > 1 + 1", nil, "an expression of type integer compared with an expression of type text"},
			{"x'01' in (x'02', 'a')", nil, "a string literal compared with a blob literal"},
			{"1 in (s)", nil, "the column t.s of type TEXT compared with an integer literal"},
			{"randomblob(4) = 'a'", nil, "a string literal compared with an expression of type blob"},
			{"(select count(*) from u) = '3'", nil, "a string literal compared with subquery 1, of an expression of type integer"},
			{"(select s from u) = (select k from u)", nil, "subquery 2, of the column u.k of type INT, compared with subquery 1, of the column u.s of type TEXT"},
			{"1 = 0 and ? = 'a'", []any{[]byte{1}}, "a string literal compared with argument 1, which is a blob"},
		} {
			for _, src := range []string{"select k from t where ", "select k from e where ", "update t set a = 1 where ", "delete from e where "} {
				got := d.run(src+c.where, c.args...)
				got.is("not supported")
				if strings.Contains(src, " t ") {
					is.Equal(t, "s4ql: not supported: "+c.want, got.got.message, src+c.where)
				}
			}
		}
		d.same()
	})

	t.Run("should refuse the forms beside a value that are not supported, with their own messages", func(t *testing.T) {
		d := newDuo(t, 0, valueSetUp...)
		for _, c := range []struct{ src, want string }{
			{"select k from t where 1 is null", "value before IS (at offset 22)"},
			{"select k from t where null is not null", "value before IS (at offset 22)"},
			{"select k from t where 1 + 1 is null", "binary operator (at offset 22)"},
			{"select k from t where -? is null", "value before IS (at offset 22)"},
			{"select k from t where ? is 1", "IS with a value other than NULL (at offset 27)"},
			{"select k from t where (select * from u) = 1", "subquery of * of more than one column beside a value (at offset 22)"},
			{"select k from t where 1 = (select * from u)", "subquery of * of more than one column beside a value (at offset 26)"},
			{"select k from t where (select * from u) = (select * from u)", "subquery of * of more than one column beside a value (at offset 22)"},
			{"select k from t where (select * from u) is null", "subquery of * of more than one column beside a value (at offset 22)"},
			{"update t set a = 1 where (select * from u) = (select * from u)", "subquery of * of more than one column beside a value (at offset 25)"},
			{"delete from t where (select * from u) in (1)", "subquery of * of more than one column beside a value (at offset 20)"},
			{"select n, count(*) from t group by n having (select count(*) from u) > 0", "subquery in HAVING; write the SELECT with its GROUP BY, without this condition, any window function, DISTINCT, ORDER BY, and LIMIT, as a subquery in FROM, with those in the SELECT around it, as in SELECT * FROM (SELECT ... GROUP BY ...) AS x WHERE x.v = (SELECT ...) (at offset 44)"},
			{"insert into t values (1, 1, 1.0, 'n', x'', 1) on conflict (k) do update set a = 1 where (select count(*) from u) > 0", "subquery in DO UPDATE; write one INSERT for each row, and before each, in the same transaction, run the subquery as a statement of its own, with the values of its row for the columns of excluded and those of the row that it meets, read by its key, for the columns of the table, as arguments, and write a ? for its value, NULL if it gives no row (at offset 88)"},
		} {
			got := d.i.execOrQuery(c.src, make([]any, strings.Count(c.src, "?")))
			is.Equal(t, "not supported", got.err, c.src)
			is.Equal(t, "s4ql: not supported: "+c.want, got.message, c.src)
		}
	})

	t.Run("should give SQLite's error for the first name that the text looks up", func(t *testing.T) {
		d := newDuo(t, 0, valueSetUp...)
		for _, c := range []struct{ where, want string }{
			{"1 = 0 and x = 1", "x"}, {"x = 1 and 1 = 0", "x"}, {"(select x from u) > 0 and y = 1", "x"}, {"1 = (select x from u) and y = 1", "x"},
			{"(select x from u) is null and y = 1", "x"}, {"x = 1 and (select y from u) is null", "x"}, {"x is null and (select y from u) = 1", "x"},
			{"x is null and 1 = 1", "x"}, {"x is null and 1 in (1)", "x"}, {"x is null and ? is null", "x"},
			{"(select x from u) = (select y from u)", "x"}, {"(select x from u) in (y, 1)", "x"}, {"1 in (x, y)", "x"}, {"(select count(*) from u where x = 1) = y", "x"},
		} {
			for _, src := range []string{"select k from t where ", "update t set a = 1 where ", "delete from t where "} {
				got := d.run(src+c.where, make([]any, strings.Count(c.where, "?"))...)
				got.is("1/1: no such column: " + c.want)
			}
		}
		// SQLite goes on after a column under IS NULL, and then into a subquery under IS NULL in a select.
		d.run("select k from t where x is null and (select y from u) is null").is("1/1: no such column: y")
		d.run("delete from t where x is null and (select y from u) is null").is("1/1: no such column: x")
		d.run("select k from t where (select k from nosuch) = 1").is("1/1: no such table: nosuch")
		d.run("select k from t where count(*) = 1 and 1 = 1").is("1/1: misuse of aggregate function count()")
	})
}

// execOrQuery runs src by its kind.
func (i *instance) execOrQuery(src string, args []any) answer {
	i.t.Helper()
	if strings.HasPrefix(src, "select") {
		return i.queryValues(src, values(args))
	}
	return i.execValues(src, values(args))
}

// valueDraw draws statements with comparisons between values.
type valueDraw struct {
	*rand.Rand
	args []any
	// alone leaves the subqueries out, as inside a subquery and in DO UPDATE.
	alone bool
}

func (d *valueDraw) pick(of ...string) string { return of[d.IntN(len(of))] }

// arg writes a parameter for one of the values, with its number, which [valueDraw.bound] takes out.
func (d *valueDraw) arg(of ...any) string {
	d.args = append(d.args, of[d.IntN(len(of))])
	return fmt.Sprintf("?%v?", len(d.args)-1)
}

// bound gives src with a plain ? for each parameter, and the arguments of those that it holds.
func (d *valueDraw) bound(src string) (string, []any) {
	parts := strings.Split(src, "?")
	var args []any
	for i := 1; i < len(parts); i += 2 {
		n, err := strconv.Atoi(parts[i])
		if err != nil {
			panic(err)
		}
		args = append(args, d.args[n])
		parts[i] = "?"
	}
	return strings.Join(parts, ""), args
}

// value of the class without a column of the table of the statement.
func (d *valueDraw) value(class string) string {
	table := d.pick("u", "u", "t", "e")
	if !d.alone && d.IntN(3) == 0 {
		return d.subquery(class, table)
	}
	switch class {
	case "integer":
		switch d.IntN(7) {
		case 0:
			return d.pick("0", "1", "2", "-1", "10", "null", "9223372036854775807")
		case 1, 2:
			return d.arg(int64(0), int64(1), int64(2), int64(10), nil)
		case 3:
			return d.pick("1", "2", d.arg(int64(1), nil)) + " + " + d.pick("1", "9223372036854775807")
		case 4:
			return "1 / " + d.arg(int64(0), int64(1), int64(2), nil)
		}
		return d.pick("0", "1", "2")
	case "real":
		if d.IntN(2) == 0 {
			return d.arg(0.0, 1.5, 2.5, nil)
		}
		return d.pick("0.0", "-0.0", "1.5", "0.5 + 1.0", "null")
	case "text":
		switch d.IntN(5) {
		case 0:
			return d.arg("x", "y", "", nil)
		case 1:
			return "lower(" + d.arg("X", "Y", strings.Repeat("a", 600), nil) + ")"
		case 2:
			return d.arg("x", strings.Repeat("a", 600)) + " || " + d.arg("", strings.Repeat("b", 600))
		}
		return d.pick("'x'", "'y'", "''")
	}
	switch d.IntN(4) {
	case 0:
		return d.arg([]byte{1}, []byte{}, nil)
	case 1:
		return "randomblob(" + d.pick("1", "2", "1001") + ")"
	}
	return d.pick("x'01'", "x''", "x'02'")
}

var valueColumns = map[string]string{"integer": "a", "real": "r", "text": "s", "blob": "b"}

func (d *valueDraw) subquery(class, table string) string {
	d.alone = true
	defer func() { d.alone = false }()
	column := valueColumns[class]
	result := column
	if class == "integer" {
		result = d.pick("a", "k", "count(*)", "count(*)", "count(a)", "max(a)", "min(k)", "sum(k)", "sum(a + 9223372036854775800)")
	} else if d.IntN(2) == 0 {
		result = d.pick("max(", "min(") + column + ")"
	}
	where := " where k = " + d.pick("1", "2", "3", "9", d.arg(int64(1), int64(9)))
	if strings.Contains(result, "(") && d.IntN(2) == 0 || d.IntN(12) == 0 {
		where = ""
	}
	if d.IntN(3) == 0 {
		where += map[bool]string{true: " where ", false: " and "}[where == ""] + d.between()
	}
	return "(select " + result + " from " + table + where + ")"
}

// between two values, a condition.
func (d *valueDraw) between() string {
	classes := []string{"integer", "integer", "integer", "real", "text", "text", "blob"}
	class := d.pick(classes...)
	left := d.value(class)
	if d.IntN(40) == 0 {
		class = d.pick(classes...)
	}
	switch d.IntN(8) {
	case 0:
		if left[0] == '(' || left[0] == '?' && strings.Count(left, "?") == 2 && strings.HasSuffix(left, "?") {
			return left + d.pick(" is null", " is not null")
		}
	case 1:
		list := d.value2(class)
		for d.IntN(2) == 0 {
			list += ", " + d.value2(class)
		}
		return left + d.pick(" in (", " not in (") + list + ")"
	}
	return left + d.pick(" = ", " == ", " != ", " <> ", " < ", " <= ", " > ", " >= ") + d.value(class)
}

// value2 is a value for an element of IN, which takes no subquery.
func (d *valueDraw) value2(class string) string {
	alone := d.alone
	d.alone = true
	defer func() { d.alone = alone }()
	if d.IntN(8) == 0 && !alone {
		return valueColumns[class]
	}
	return d.value(class)
}

// column compares a column, or fails on some rows.
func (d *valueDraw) column() string {
	switch d.IntN(10) {
	case 0:
		return "k = " + d.arg(int64(1), int64(3), int64(9), nil)
	case 1:
		return "k > " + d.pick("0", "2")
	case 2:
		return "a = " + d.pick("10", "20", "null")
	case 3:
		return "s >= " + d.arg("x", "a")
	case 4:
		return "a is null"
	case 5:
		return "s || " + d.arg(strings.Repeat("a", 1000), "b") + " <> 'x'"
	case 6:
		return "10 / (k - " + d.pick("1", "3", "7") + ") <> 0"
	case 7:
		return "n = " + d.pick("1", "2")
	case 8:
		return "a + " + d.pick("1", "9223372036854775790") + " > 0"
	}
	return d.pick("k >= 1", "r < 5.0", "b is not null")
}

func (d *valueDraw) where() string {
	conditions := []string{}
	n := 1 + d.IntN(3)
	at := d.IntN(n)
	for i := range n {
		if i == at || d.IntN(4) == 0 {
			conditions = append(conditions, d.between())
		} else {
			conditions = append(conditions, d.column())
		}
	}
	return strings.Join(conditions, " and ")
}

// statement of one kind. An ORDER BY of it orders every row.
func (d *valueDraw) statement() string {
	table := d.pick("t", "t", "t", "e")
	switch d.IntN(12) {
	case 0:
		return "select count(*), sum(k), max(s) from " + table + " where " + d.where()
	case 1:
		return "select n, count(*) from " + table + " where " + d.where() + " group by n having " + d.pick("count(*) > 0", "1 = 1", "n > 1") + " order by n"
	case 2:
		return "select k, a from " + table + " where " + d.where() + " order by k limit " + d.pick("0", "1", "3")
	case 3:
		return "select k from " + table + " where " + d.where() + " order by " + d.pick("a, k", "s desc, k", "n, k desc", "k")
	case 4:
		return "select k, -k as m from " + table + " where " + d.where() + " order by m, k"
	case 5:
		return "select o.k, i.k from " + table + " o join u i on i.k = o.n and " + d.between() + " where " + d.between()
	case 6, 7:
		set := d.pick("a = 7", "a = a + 1", "k = k + 10", "n = null", "s = s || 'q'", "n = n + 1")
		return "update " + table + " set " + set + " where " + d.where() + d.pick("", "", " returning k, a")
	case 8:
		return "delete from " + table + " where " + d.where() + d.pick("", "", " returning *")
	case 9:
		d.alone = true
		defer func() { d.alone = false }()
		return "insert into " + table + " values (" + d.pick("1", "3", "8") + ", 5, 0.5, 'c', x'09', 4) on conflict (k) do update set " +
			d.pick("a = 6", "s = excluded.s || 'd'", "n = excluded.n + 1") + " where " + d.where()
	}
	return "select * from " + table + " where " + d.where()
}

// TestEngine_valueSearch runs statements with comparisons between values, drawn from a seed, on the
// engine and on SQLite, by every access.
func TestEngine_valueSearch(t *testing.T) {
	t.Run("should give SQLite's rows, its errors, and its state for statements with comparisons between values, or an error of its own", func(t *testing.T) {
		const limit = 1000
		counts := map[string]int{}
		var d *duo
		for n := range *valueStatements {
			if n%200 == 0 {
				d = newDuo(t, limit, valueSetUp...)
			}
			draw := &valueDraw{Rand: rand.New(rand.NewPCG(uint64(n), 7))}
			text := draw.statement()
			src, args := draw.bound(text)
			d.i.e.SetPath(valuePaths[draw.IntN(len(valuePaths))])
			c := stmttest.Call{Src: src, Args: args, Query: strings.HasPrefix(src, "select") || strings.Contains(src, "returning")}
			counts[searchValue(t, d, n, c)]++
			d.i.e.SetPath(engine.Path{})
		}
		t.Log(counts)
	})
}

// searchValue runs the call c of the number n on both sides of d, and gives what became of it.
func searchValue(t *testing.T, d *duo, n int, c stmttest.Call) string {
	t.Helper()
	s, err := stmt.Check(c.Src)
	is.NotError(t, err, c.Src)
	before, commits := d.i.state(), len(readLog(d.i.store))
	var computed []*s4qlpb.Value
	d.i.e.ObserveSubqueries(func(_ context.Context, vs []*s4qlpb.Value) []*s4qlpb.Value {
		computed = vs
		return vs
	})
	defer d.i.e.ObserveSubqueries(nil)
	var got answer
	if c.Query {
		got = d.i.queryValues(c.Src, values(c.Args))
	} else {
		got = d.i.execValues(c.Src, values(c.Args))
	}
	kind, failure := judgeValues(t, d.i, d.o, c, s, got, computed, true)
	if failure != "" {
		t.Errorf("statement %v: %v", n, failure)
	}
	after := d.i.state()
	is.Equal(t, d.o.state(t), after, c.Src)
	if _, ok := s.(*stmt.Select); !ok {
		// A write that changes no row, as with a condition that is false, commits nothing.
		changed := got.err == "" && got.result.Changes > 0
		is.Equal(t, changed, len(readLog(d.i.store)) > commits, c.Src)
		is.True(t, changed || before == after, c.Src)
		if kind == "" {
			return fmt.Sprintf("a write, error %v, changes rows: %v", got.err != "", changed)
		}
	}
	if kind == "" {
		return fmt.Sprintf("a select, error %v, gives rows: %v", got.err != "", len(got.rows) > 0)
	}
	return kind
}

// testsValue reports whether the select, the update, the delete, or the upsert s has a condition that
// tests a value without a column, in its WHERE or ON, in the WHERE of a subquery, or in that of DO UPDATE.
func testsValue(s stmt.Statement) bool {
	var where []stmt.Condition
	switch s := s.(type) {
	case *stmt.Select, *stmt.Update, *stmt.Delete:
		where = onAndWhere(s)
	case *stmt.Insert:
		where = s.Conflict.Where
	}
	for _, q := range subqueriesIn(s) {
		where = append(where[:len(where):len(where)], q.Where...)
	}
	return slices.ContainsFunc(where, stmt.Condition.TestsValue)
}

// joins reports whether s reads two tables or more.
func joins(s stmt.Statement) bool {
	sel, ok := s.(*stmt.Select)
	return ok && sel.Joins != nil
}

// checkValues runs the call c of the statement s, a join or one which [testsValue] reports, on the instances of the
// pair and in SQLite, and gives what differs, or "". It compares the two instances, one of which reads
// every row, and then the answer with SQLite's, as [judgeValues] says.
func (p *pair) checkValues(c stmttest.Call, s stmt.Statement) string {
	t := p.t
	t.Helper()
	run := func(i *instance) (got answer, computed []*s4qlpb.Value) {
		i.e.ObserveSubqueries(func(_ context.Context, vs []*s4qlpb.Value) []*s4qlpb.Value {
			computed = slices.Clone(vs)
			return vs
		})
		defer i.e.ObserveSubqueries(nil)
		if c.Query {
			return i.queryValues(c.Src, values(c.Args)), computed
		}
		return i.execValues(c.Src, values(c.Args)), computed
	}
	got, computed := run(p.i)
	p.last = got
	p.y.add(c.Src, got)
	path := engine.Path{}
	if _, ok := s.(*stmt.Select); ok {
		path.Full = true
	}
	p.other.e.SetPath(path)
	other := got
	if _, ok := s.(*stmt.Select); ok || !p.walking {
		// A write of a text of several runs on the other instance only with the text.
		other, _ = run(p.other)
	}
	if own := (got.err == evaluationError || got.err == tooBig || other.err == evaluationError || other.err == tooBig); !own && other.String() != got.String() {
		return fmt.Sprintf("%q with %#v: the engine gives %v, and by the path %+v %v", c.Src, c.Args, got, path, other)
	}
	if kind, failure := checkArguments(c, got); kind != "" {
		if failure == "" {
			p.y.excused(kind)
		}
		return failure
	}
	kind, failure := judgeValues(t, p.i, p.o, c, s, got, computed, false)
	if kind != "" {
		p.y.excused(kind)
	} else {
		p.y.compared()
	}
	p.prev, _ = p.o.changes(t)
	return failure
}

// likeFailed reports whether err is one of the two errors of LIKE itself.
func likeFailed(err string) bool {
	return err == "1/1: ESCAPE expression must be a single character" || err == "1/1: LIKE or GLOB pattern too complex"
}

// failsAlways gives the error of the first LIKE of the statement s whose pattern or escape character fails
// for every row, as SQLite gives it on o, or "": s4ql gives it whatever the rows are. If later, it is one of
// a subquery in an OR, which s4ql gives where a row reaches the subquery.
func failsAlways(t testing.TB, o *oracle, s stmt.Statement, args []any, later bool) string {
	t.Helper()
	texts, bound := stmttest.LikeConstants(s, args, later)
	for i, text := range texts {
		if got := o.run(t, "select "+text, bound[i]...); got.err != "" {
			return got.err
		}
	}
	return ""
}

// judgeValues compares the answer got of the instance i to the call c of the statement s, whose
// scalar subqueries had the values computed, or nil where it computed none, with SQLite's on o,
// which it leaves in the state of the instance. It gives the kind of the excuse of an answer that
// SQLite does not give, or "", and what differs, or "". If strict, a statement that SQLite fails must
// have SQLite's answer with its conditions in the order that s4ql tests them in, as [inTextOrder]
// writes them, which reads only a text without OR and with every AND between two conditions.
func judgeValues(t testing.TB, i *instance, o *oracle, c stmttest.Call, s stmt.Statement, got answer, computed []*s4qlpb.Value, strict bool) (kind, failure string) {
	t.Helper()
	const (
		excusedValueClass = "a condition between values that the rule of exact types refuses"
		excusedValueError = "an error of s4ql's own of a statement with a condition between values"
	)
	// The errors of an evaluation in SQLite, which come only where it computes the value.
	evaluated := func(err string) bool { return err == tooBig || err == "1/1: integer overflow" }
	src, args := c.Src, oracleArgs(c.Args)
	what := fmt.Sprintf("%v %.60q", src, args)
	differs := func(format string, a ...any) (string, string) {
		return "", what + ": " + fmt.Sprintf(format, a...)
	}
	// counted leaves the count of changes of the engine, whose statement SQLite did not run to its end.
	counted := func() { o.setChanges(t, i.changes) }
	if got.err == "not supported" {
		counted()
		for _, part := range []string{" compared with ", "correlated subquery", " in a subquery; write ", " outside a subquery ", " beside a value ", " for the column ", ": alias in WHERE ", ": values of several types in "} {
			if strings.Contains(got.message, part) {
				return excusedValueClass, ""
			}
		}
		if strings.Contains(got.message, " outside the list of SELECT DISTINCT; leave out ORDER BY, which decides nothing in a subquery without LIMIT ") &&
			slices.ContainsFunc(subqueriesIn(s), func(q stmt.Select) bool { return q.Distinct && q.OrderBy != nil && !q.Limited() }) {
			return "an ORDER BY of a DISTINCT in IN outside its list", ""
		}
		if joins(s) {
			return "a refusal of a join, which no rule of the tests predicts", ""
		}
		if stmttest.ArithmeticRefusal(got.message) {
			return excusedValueClass, ""
		}
		return differs("the engine does not support it: %v", got.message)
	}
	if got.err == evaluationError {
		counted()
		return excusedValueError, ""
	}
	subqueries := len(subqueriesIn(s)) > 0
	run := func() answer {
		is.Equal(t, "", o.run(t, "savepoint s4ql_values").err)
		want := o.run(t, src, args...)
		if got.err != "" || want.err != "" {
			is.Equal(t, "", o.run(t, "rollback to s4ql_values").err)
		}
		is.Equal(t, "", o.run(t, "release s4ql_values").err)
		return want
	}
	want := run()
	sel, isSelect := s.(*stmt.Select)
	if got.err != "" {
		counted()
		switch {
		case got.err == want.err:
			return "", ""
		case want.err == "" && computed == nil && subqueries && evaluated(got.err) && (!strict || subqueryFails(t, o, src, args, s, got.err)):
			// s4ql computes every subquery, also behind a condition that is not true.
			return excusedValueError, ""
		case want.err == "" && computed == nil && subqueries && likeFailed(got.err) && (!isSelect || !limitZero(sel.Limit, c.Args)) && subqueryFails(t, o, src, args, s, got.err):
			// An error of LIKE is one of a row of the subquery, or of all.
			return excusedValueError, ""
		case got.err == tooBig:
			return excusedValueError, ""
		case (want.err == "" || evaluated(want.err) || likeFailed(want.err) || strings.Contains(want.err, " constraint failed: ")) && (failsAlways(t, o, s, args, false) == got.err || failsAlways(t, o, s, args, true) == got.err):
			// s4ql checks a pattern and an escape character without a column before any row.
			return "an error of a LIKE that no row of SQLite reaches", ""
		case computed == nil && subqueries && evaluated(got.err) && evaluated(want.err) && (!strict || subqueryFails(t, o, src, args, s, got.err)):
			// s4ql gives the error of the first subquery in the text that fails. SQLite computes the
			// constants of a later one before it runs that, and tests the conditions before it first.
			return "an error of a subquery, where SQLite gives that of another or of a condition", ""
		}
		return differs("the engine gives %v (%v), and SQLite %v", got, got.message, want)
	}
	if always := failsAlways(t, o, s, args, false); always != "" {
		return differs("the engine gives %v, without the error %v of a LIKE for every row", got, always)
	}
	if want.err != "" && computed == nil && subqueries {
		counted()
		if isSelect && evaluated(want.err) && stmttest.HasOr(s) || likeFailed(want.err) && got.result.Changes == 0 && stmttest.LikeInOr(s) {
			// SQLite tests a side with a subquery after the others. [stmttest.JoinModel] judges the order of
			// the sides for each select that it holds, before this one.
			return "SQLite's error of a side of an OR that s4ql does not reach", ""
		}
		if !isSelect || !limitZero(sel.Limit, c.Args) || !evaluated(want.err) && want.err != evaluationError {
			return differs("the engine gives %v without computing its subqueries, and SQLite %v", got, want)
		}
		return "SQLite's error in a subquery that s4ql does not compute for LIMIT 0", ""
	}
	if want.err != "" && strict {
		// SQLite's plan tests some conditions before those that come first in the text.
		src, args = inTextOrder(&subqueryCall{src: src, s: s, args: args}, computed)
		what += " as " + src
		want = run()
	} else if want.err != "" && conditionsOf(s) > 1 && evaluated(want.err) {
		// A write that changes rows without this error of SQLite is a fault to look at. So is a select
		// with rows, but where another condition may have left out the row that fails in SQLite.
		if _, ok := s.(*stmt.Select); !ok && got.result.Changes > 0 {
			return differs("the engine changes %v rows, and SQLite gives %v", got.result.Changes, want)
		}
		counted()
		return "SQLite's error of a condition that it tests before one that is not true", ""
	}
	if want.err != "" {
		return differs("the engine gives %v, and SQLite %v", got, want)
	}
	if !c.Query {
		want.columns, want.rows = "", nil
	}
	if got.String() != want.String() {
		return differs("the engine gives\n%v\nand SQLite\n%v", got, want)
	}
	if sel, ok := s.(*stmt.Select); ok && c.Query && sel.OrderBy != nil && (strict || sel.Limited()) && !slices.Equal(got.rows, want.rows) {
		return differs("the engine gives the rows %q in order, and SQLite %q", got.rows, want.rows)
	}
	if changes, _ := o.changes(t); changes != i.changes {
		return differs("the engine counts %v changes, and SQLite %v", i.changes, changes)
	}
	return "", ""
}

// subqueryFails reports whether a scalar subquery of the statement s of the text src, which has a ?
// for each parameter and in no literal, with the arguments args, fails alone in SQLite with err.
func subqueryFails(t testing.TB, o *oracle, src string, args []any, s stmt.Statement, err string) bool {
	t.Helper()
	return slices.ContainsFunc(subqueriesIn(s), func(q stmt.Select) bool {
		text, before := src[q.Span.Start:q.Span.End], strings.Count(src[:q.Span.Start], "?")
		return o.run(t, text, args[before:before+strings.Count(text, "?")]...).err == err
	})
}

// conditionsOf the statement s, their number, those of its subqueries with them.
func conditionsOf(s stmt.Statement) int {
	n := 0
	if insert, ok := s.(*stmt.Insert); ok {
		return len(insert.Conflict.Where)
	}
	_, where := tableWhere(s)
	n += len(where)
	if sel, ok := s.(*stmt.Select); ok {
		n += len(sel.On())
	}
	for _, q := range subqueriesIn(s) {
		n += len(q.Where)
	}
	return n
}

// inTextOrder gives the statement of sc and its arguments, with each subquery replaced by its value,
// of computed, and with its WHERE as a CASE that makes SQLite test the constant conditions first, then
// those that may serve the access, which never fail, and then the others in the order of the text,
// those with a subquery among them.
func inTextOrder(sc *subqueryCall, computed []*s4qlpb.Value) (string, []any) {
	src, args := sc.src, sc.args
	of := map[string]bool{}
	if computed != nil {
		// The places of the values among the arguments, told by a value that no argument has.
		mark := "the value of a subquery"
		marks := make([]*s4qlpb.Value, len(computed))
		for i := range marks {
			marks[i] = s4qlpb.Value_builder{Text: new(mark)}.Build()
		}
		_, marked := sc.flatten(marks)
		for i, v := range marked {
			of[fmt.Sprint("?", i+1)] = v == mark
		}
		src, args = sc.flatten(computed)
	}
	n := 0
	src = regexp.MustCompile(`\?`).ReplaceAllStringFunc(src, func(string) string {
		n++
		return fmt.Sprint("?", n)
	})
	src = regexp.MustCompile(` where (.*?)( group by| order by| returning|$)`).ReplaceAllStringFunc(src, func(where string) string {
		parts := regexp.MustCompile(` where (.*?)( group by| order by| returning|$)`).FindStringSubmatch(where)
		conditions := strings.Split(parts[1], " and ")
		perRow := regexp.MustCompile(`\b[karsbn]\b|randomblob`)
		serves := regexp.MustCompile(`^[karsbn] (is null|is not null|[=<>]+ (null|[0-9.]+|\?[0-9]+))$`)
		rank := func(c string) int {
			switch {
			case !perRow.MatchString(c) && !slices.ContainsFunc(regexp.MustCompile(`\?[0-9]+`).FindAllString(c, -1), func(p string) bool { return of[p] }):
				return 0
			case serves.MatchString(c):
				return 1
			}
			return 2
		}
		slices.SortStableFunc(conditions, func(a, b string) int { return rank(a) - rank(b) })
		return " where case when " + strings.Join(conditions, " then case when ") + " then 1 " + strings.Repeat("end ", len(conditions)) + parts[2]
	})
	return src, args
}
