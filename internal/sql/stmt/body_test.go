package stmt_test

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sqlite"
)

// selectOf the text src, which s4ql supports.
func selectOf(t *testing.T, src string) *stmt.Select {
	t.Helper()
	s, err := stmt.Check(src)
	is.NotError(t, err, src)
	return s.(*stmt.Select)
}

// checkBodies is [checkMeaning] of a select with a body, with a common table expression that nothing
// reads, or with an error of their names. Every name of it stands in the text where it says, and its
// parameters have the numbers of their order in the text, with those of [stmt.Select.Unread]. SQLite
// gives one answer to the text and to its canonical text, on tables of the names that the innermost
// selects read. For an error of the names, it is SQLite's.
func checkBodies(t testing.TB, open func(testing.TB) *db, src string, s *stmt.Select) {
	t.Helper()
	if e := s.WithError(); e != nil {
		var got *sqlite.Error
		if err := open(t).exec(src); !errors.As(err, &got) || got.Message != e.Message || got.Offset != e.Offset || int(got.Code) != e.Code {
			t.Fatalf("%q: gives %v, SQLite gives %v", src, e, err)
		}
		return
	}
	type parameter struct{ number, at int }
	var parameters []parameter
	var tables []string
	columns := map[string]stmt.Column{}
	// read are the bodies that were walked: several arms can read one.
	read := map[*stmt.Body]bool{}
	var walk func(v reflect.Value)
	walk = func(v reflect.Value) {
		switch v.Kind() {
		case reflect.Pointer:
			if b, ok := v.Interface().(*stmt.Body); ok {
				if read[b] {
					return
				}
				read[b] = true
			}
			if !v.IsNil() {
				walk(v.Elem())
			}
		case reflect.Slice:
			for i := range v.Len() {
				walk(v.Index(i))
			}
		case reflect.Struct:
			switch x := v.Interface().(type) {
			case stmt.Name:
				if x.Raw == "" {
					return
				}
				if x.Offset+len(x.Raw) > len(src) || src[x.Offset:x.Offset+len(x.Raw)] != x.Raw {
					t.Fatalf("%q: the name %q at %v", src, x.Raw, x.Offset)
				}
				x.Qualifier = ""
				columns[x.Fold()] = stmt.Column{Name: x, Type: stmt.TypeInt}
				return
			case stmt.OrderColumn:
				if at := x.Name.Offset; x.Name.Raw != "" && at < len(src) && '0' <= src[at] && src[at] <= '9' {
					// The position of a column that the select lists, whose name is there too.
					return
				}
			case stmt.Term:
				if x.Parameter > 0 {
					parameters = append(parameters, parameter{x.Parameter, x.Span.Start})
				}
				walk(reflect.ValueOf(x.Expression))
				return
			case stmt.Expression:
				if x.Parameter > 0 {
					parameters = append(parameters, parameter{x.Parameter, x.Span.Start})
				}
			case stmt.Select:
				if x.Body == nil && x.Table.Raw != "" {
					tables = append(tables, x.Table.Value)
				}
				for _, j := range x.Joins {
					tables = append(tables, j.Table.Value)
				}
			}
			for i := range v.NumField() {
				if v.Type().Field(i).IsExported() && v.Type().Field(i).Name != "GroupExtremum" {
					walk(v.Field(i))
				}
			}
		}
	}
	walk(reflect.ValueOf(s))
	slices.SortFunc(parameters, func(a, b parameter) int { return a.at - b.at })
	numbers := slices.Clone(s.Unread)
	for i, p := range parameters {
		if i > 0 && p.number <= parameters[i-1].number || src[p.at] != '?' {
			t.Fatalf("%q: the parameter %v at %v", src, p.number, p.at)
		}
		numbers = append(numbers, p.number)
	}
	slices.Sort(numbers)
	for i, n := range numbers {
		is.Equal(t, i+1, n, src)
	}
	is.Equal(t, len(numbers), s.Parameters(), src)

	text := canonical(s)
	c, err := stmt.Check(text)
	is.NotError(t, err, src)
	is.Equal(t, text, canonical(c), src)
	// A common table expression that several arms read is in the text once for each.
	parametersOfText := c.Parameters()

	all := slices.SortedFunc(maps.Values(columns), func(a, b stmt.Column) int { return strings.Compare(a.Name.Fold(), b.Name.Fold()) })
	if len(all) == 0 {
		all = intColumns([]string{"s4ql c"}, 0)
	}
	all[0].PrimaryKey = true
	answer := func(sql string, parameters int) (int, [][]stmt.Value, string) {
		d := open(t)
		made := map[string]bool{}
		for _, table := range tables {
			if fold := (stmt.Name{Value: table}).Fold(); !made[fold] {
				made[fold] = true
				d.must(createColumns(table, all))
				for k := range 3 {
					d.must("insert into " + quote(table) + " values (" + strings.Repeat(fmt.Sprint(k, ", "), len(all)-1) + fmt.Sprint(k) + ")")
				}
			}
		}
		if st, _, err := d.c.PrepareFirst(sql); err == nil {
			_ = st.Finalize()
			is.Equal(t, parameters, d.parameters(sql), sql)
		}
		args := make([]stmt.Value, parameters)
		for i := range args {
			args[i] = stmt.Integer(2)
		}
		names, rows, err := d.run(sql, args)
		if err != nil {
			// An error names what it is about as the text spells it, which the canonical text quotes.
			return len(names), rows, strings.ToLower(strings.Map(func(r rune) rune {
				if strings.ContainsRune("\"`[] .", r) {
					return -1
				}
				return r
			}, strings.ReplaceAll(err.Error(), " - should this be a string literal in single-quotes?", "")))
		}
		return len(names), rows, ""
	}
	if hasRandomblob(s) {
		return
	}
	width, rows, message := answer(src, s.Parameters())
	width2, rows2, message2 := answer(text, parametersOfText)
	if width != width2 || message != message2 || fmt.Sprint(rows) != fmt.Sprint(rows2) {
		t.Fatalf("%q: gives %v columns, %v, and the error %q, and the canonical text %q gives %v, %v, and %q", src, width, rows, message, text, width2, rows2, message2)
	}
}

func TestBody(t *testing.T) {
	for _, src := range []string{
		"with x as (select k, v + 1 as w from t where v > ?) select w from x as y where y.w = ? limit ?",
		"select w from (select k, v + 1 as w from t where v > ?) as y where y.w = ? limit ?",
		"select w from (select k, v + 1 as w from t where v > ?) y where y.w = ? limit ?",
	} {
		s := selectOf(t, src)
		is.True(t, s.HasTable(), src)
		is.Equal(t, 3, s.Parameters(), src)
		is.Equal(t, "y", s.Alias.Value, src)
		is.Equal(t, 1, len(s.Where), src)
		is.Equal(t, 2, s.Where[0].Value.Parameter, src)
		body := s.Body.Select
		is.Equal(t, "t", body.Table.Value, src)
		is.Equal(t, 1, body.Where[0].Value.Parameter, src)
		is.True(t, body.Body == nil && s.Qualified && !body.Qualified, src)
		is.Equal(t, "select k, v + 1 as w from t where v > ?", src[body.Span.Start:body.Span.End])
	}

	t.Run("should keep the name of a CTE as the table, and the names of its column list", func(t *testing.T) {
		s := selectOf(t, "with X(A, b) as (select k, v from t) select * from x")
		is.Equal(t, "x", s.Table.Value)
		is.Equal(t, 2, len(s.Body.Columns))
		is.Equal(t, "A", s.Body.Columns[0].Value)
		is.Equal(t, "b", s.Body.Columns[1].Value)
	})

	t.Run("should read each CTE from the one that it names, before or after it", func(t *testing.T) {
		for _, src := range []string{
			"with a as (select k from t), b as (select k from a), c as (select k from b) select k from c",
			"with c as (select k from b), b as (select k from a), a as (select k from t) select k from c",
			"select k from (select k from (select k from (select k from t) as a) as b) as c",
			"with c as (with b as (with a as (select k from t) select k from a) select k from b) select k from c",
		} {
			s, names := selectOf(t, src), ""
			for s.Body != nil {
				names += s.Table.Value
				s = s.Body.Select
			}
			is.True(t, names == "cba" || names == "", src)
			is.Equal(t, "t", s.Table.Value, src)
		}
	})

	t.Run("should take the innermost CTE of a name, and none for the table that it shadows", func(t *testing.T) {
		s := selectOf(t, "with t as (select k from u), x as (with t as (select k from v) select k from t) select k from x")
		is.Equal(t, "v", s.Body.Select.Body.Select.Table.Value)
		s = selectOf(t, "with t as (select k from u), x as (select k from t) select k from x")
		is.Equal(t, "u", s.Body.Select.Body.Select.Table.Value)
	})

	t.Run("should keep the subqueries of a body with the body", func(t *testing.T) {
		s := selectOf(t, "select exists (select 1 from a where p = ?) as e, k from (select k from t where k = (select max(k) from b where p = ?) and exists (select 1 from c)) as x where k = (select max(k) from d where p = ?)")
		is.Equal(t, 2, len(s.Subqueries))
		is.Equal(t, "a", s.Subqueries[0].Table.Value)
		is.Equal(t, "d", s.Subqueries[1].Table.Value)
		is.Equal(t, 2, len(s.Body.Select.Subqueries))
		is.Equal(t, "b", s.Body.Select.Subqueries[0].Table.Value)
		is.Equal(t, 1, s.Body.Select.Where[0].Value.Subquery)
		is.Equal(t, 3, s.Parameters())
	})

	t.Run("should count the parameters of a CTE that nothing reads", func(t *testing.T) {
		s := selectOf(t, "with a as (select k from t where k = ? and v = ?), b as (select nope from nowhere where k = ?), c as (select ?) select k from b where k = ?")
		is.Equal(t, 5, s.Parameters())
		is.EqualSlice(t, []int{1, 2, 4}, s.Unread)
		is.Equal(t, 5, s.Where[0].Value.Parameter)
		s = selectOf(t, "with x as (select ? as k), y as (select k from x) select ?")
		is.EqualSlice(t, []int{1}, s.Unread)
		is.Equal(t, 2, s.Parameters())
		s = selectOf(t, "with u as (with q as (with r as (select ?) select ? as z) select z from q where z = ?) select k from t where k = ?")
		is.EqualSlice(t, []int{1, 2, 3}, s.Unread)
		is.Equal(t, 4, s.Parameters())
	})

	t.Run("should keep nothing of a statement whose CTEs have an error but the numbers of its parameters", func(t *testing.T) {
		for _, src := range []string{
			"with x as (select k from t where k = ?), x as (select ?) select * from x where k = ? limit ?",
			"with x as (select * from x where k = ? and v = ?) select ? from x where k = ?",
			"with x as (select ?), x as (select 2) select * from (select ? as k) as y where k = ? order by k limit ?",
		} {
			s := selectOf(t, src)
			is.True(t, s.WithError() != nil, src)
			is.True(t, s.Body == nil && !s.HasTable() && s.Where == nil && s.OrderBy == nil && !s.Limited(), src)
			is.EqualSlice(t, []int{1, 2, 3, 4}, s.Unread, src)
			is.Equal(t, 4, s.Parameters(), src)
		}
	})

	t.Run("should take a CTE of a select without FROM and a body without FROM", func(t *testing.T) {
		is.True(t, selectOf(t, "with x as (select 1 as a) select 2").Body == nil)
		s := selectOf(t, "with x as (select 1 as a) select a from x")
		is.True(t, !s.Body.Select.HasTable())
	})
}

// prepareError that SQLite gives for sql when it prepares it in a database with the tables t, u, and v,
// or nil.
func prepareError(t *testing.T, sql string) *sqlite.Error {
	t.Helper()
	c, err := sqlite.Open(":memory:")
	is.NotError(t, err)
	defer func() { is.NotError(t, c.Close()) }()
	for _, create := range []string{"create table t (k, v)", "create table u (k, v)", "create table v (k)"} {
		is.NotError(t, c.Exec(create))
	}
	s, err := c.Prepare(sql)
	var e *sqlite.Error
	if errors.As(err, &e) {
		return e
	}
	is.NotError(t, err)
	is.NotError(t, s.Finalize())
	return nil
}

func TestSelect_WithError(t *testing.T) {
	for _, tc := range []struct{ sql, message string }{
		{"with x as (select k from t), X as (select 1) select * from x", "duplicate WITH table name: X"},
		{`with x as (select k from t), y as (select 1), "x" as (select 1) select * from t`, "duplicate WITH table name: x"},
		{"with x as (select k from t), y as (with z as (select 1), z as (select 2) select 1), x as (select 1) select 1", "duplicate WITH table name: z"},
		{"with x as (select * from x), x as (select 1) select * from x", "duplicate WITH table name: x"},
		{"with x as (select * from x) select * from x", "circular reference: x"},
		{"with T as (select * from t) select * from t", "circular reference: T"},
		{"with a as (select * from b), b as (select k from a) select * from a", "circular reference: a"},
		{"with a as (select * from b), b as (select k from a) select * from b", "circular reference: b"},
		{"with a as (select * from b), b as (with c as (select k from a) select * from c) select * from (select * from a)", "circular reference: a"},
	} {
		e := selectOf(t, tc.sql).WithError()
		is.True(t, e != nil, tc.sql)
		is.Equal(t, sqlerr.Error{Code: 1, ExtendedCode: 1, Message: tc.message, Offset: -1}, *e, tc.sql)
		want := prepareError(t, tc.sql)
		is.True(t, want != nil, tc.sql)
		is.Equal(t, tc.message, want.Message, tc.sql)
		is.Equal(t, -1, want.Offset, tc.sql)
	}
	for _, sql := range []string{
		"with a as (select * from b), b as (select k from a) select k from t",
		"with t as (select k from main.t) select * from t",
	} {
		s, err := stmt.Check(sql)
		if err == nil {
			is.True(t, s.(*stmt.Select).WithError() == nil, sql)
		}
		is.True(t, prepareError(t, sql) == nil, sql)
	}
}

func TestBody_refusals(t *testing.T) {
	const (
		recursive = "WITH RECURSIVE; leave out RECURSIVE where no CTE reads itself, and read a tree level by level from the application, with the keys of one level in parent IN (?, ?) for the next"
		recursion = "CTE that reads itself; read a tree level by level from the application, with the keys of one level in parent IN (?, ?) for the next"
		except    = "EXCEPT; write SELECT a FROM (SELECT a, 1 AS select_no FROM ... UNION SELECT a, 2 FROM ...) GROUP BY a HAVING max(select_no) = 1, with the name of each result column in place of a, or, for one column of one type without NULL, SELECT DISTINCT a FROM ... WHERE a NOT IN (SELECT a FROM ...); where several SELECTs stand before the EXCEPT, the first of the two is all of them, in a subquery in FROM"
		values    = "VALUES in a CTE or a subquery in FROM; write SELECT with the values of one row, without FROM"
		hint      = "MATERIALIZED; leave out the hint, which changes no row"
		order     = "ORDER BY without LIMIT in a CTE or a subquery in FROM; move it to the SELECT that reads the rows, and add its columns to the list of the body, or leave it out where that SELECT has DISTINCT, an aggregate, or GROUP BY"
		random    = "randomblob in a CTE or a subquery in FROM; call it in the SELECT that reads the rows"
		unread    = "part of a CTE that nothing reads; leave out the CTE"
		beside    = "CTE or subquery in FROM beside another table; "
		plain     = beside + "write its table in its place, with its conditions in WHERE"
		plainOn   = beside + "write its table in its place, with its conditions in ON"
		groups    = beside + "join its table to the other, and GROUP BY the primary key of the other, the columns that it groups by, and those that the SELECT names"
		groupsOn  = beside + "run its SELECT and the rest as two statements, and put their rows together in the application"
		rows      = beside + "run its SELECT in a statement of its own, and give what it reads as arguments, as in k IN (?, ?)"
		inCTE     = "CTE in a subquery; run the subquery in a statement of its own, with its CTE before it, and give its value as an argument, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments"
		inFrom    = "subquery in FROM of a subquery; run the outer subquery in a statement of its own, and give its value as an argument, or, if it names a column of the statement around it, run it for each row with the values of the row as arguments"
		write     = "WITH clause; run its SELECT as a statement of its own and give what it reads as arguments"
	)
	for _, tc := range []struct{ sql, at, what string }{
		{"with recursive x as (select k from t) select * from x", "recursive", recursive},
		{"with x as (select k from t union all select k + 1 from x) select * from x", "union", recursion},
		{"select * from (select k from t except select k from u) as x", "except", except},
		{"with x as (values (1), (2)) select * from x", "values", values},
		{"select * from (values (1))", "values", values},
		{"with x as materialized (select k from t) select * from x", "materialized", hint},
		{"with x as not materialized (select k from t) select * from x", "not", hint},
		{"with x as (select k from t order by v) select * from x", "order", order},
		{"select * from (select k from t order by v)", "order", order},
		{"with x as (select k, hex(randomblob(4)) as r from t) select * from x", "randomblob", random},
		{"with x as (select k from t where hex(randomblob(4)) > 'a') select * from x", "randomblob", random},
		{"with x as (select k from t where exists (select 1 from u where hex(randomblob(4)) > 'a')) select * from x", "randomblob", random},
		{"with x as (select nosuch(k) from t) select k from t", "nosuch", unread},
		{"with x as (select k from t order by k) select k from t", "order", unread},
		{"with x as (select k from t where k = :a) select k from t", ":a", unread},
		{"with x as (select k from t) select k from t where k = (select max(k) from x)", "x)", inCTE},
		{"with x as (select k from t) select k from t where exists (select 1 from x)", "x)", inCTE},
		{"select k from t where k = (select max(k) from (select k from u))", "(select k from u", inFrom},
		{"update t set v = 1 where k = (select max(k) from (select k from u))", "(select k from u", inFrom},
		{"with x as (select k from t) update t set v = 1", "with", write},
		{"select k from t where k = (with x as (select k from t) select k from x)", "with", write},
		{"with x as (select k, v from t where v > 1) select * from x join u on u.k = x.k", "x join", plain},
		{"with x as (select k, v from t where v > 1) select * from u join x on u.k = x.k", "x on", plain},
		{"with x as (select k, v from t where v > 1) select * from x left join u on u.k = x.k", "x left", plain},
		{"select * from u left join (select k, v from t where v > 1) as x on u.k = x.k", "(select", plainOn},
		{"with x as (select v, count(*) as n from t group by v) select * from u join x on u.k = x.v", "x on", groups},
		{"with x as (select v, count(*) as n from t group by v) select sum(n) from u join x on u.k = x.v", "x on", groupsOn},
		{"with x as (select v, count(*) as n from t group by v) select distinct u.v, n from u join x on u.k = x.v", "x on", groupsOn},
		{"with x as (select v, count(*) as n from t group by v) select u.v from x join u on u.k = x.v group by u.v", "x join", groupsOn},
		{"with x as (select v, count(*) as n from t group by v) select * from u left join x on u.k = x.v", "x on", groupsOn},
		{"with x as (select k from t order by k limit 2) select * from x join u on u.k = x.k", "x join", rows},
		{"with x as (select distinct v from t) select * from x, u", "x, u", rows},
		{"with x as (select count(*) as n from t) select * from u join x on u.k > x.n", "x on", rows},
		{"with x as (select k, count(*) over () as n from t) select * from x join u on u.k = x.k", "x join", groupsOn},
		{"with x as (select k, row_number() over (order by k) as n from t) select * from u left join x on u.k = x.k", "x on", groupsOn},
		{"with y as (select k, count(*) over () as n from t), x as (select k from y where n > 1) select * from x join u on u.k = x.k", "x join", groupsOn},
		{"select * from (select k from (select k, count(*) over () as n from t)) as x join u on u.k = x.k", "(select k from (", groupsOn},
		{"with x as (select t.k, u.v from t join u on u.k = t.k) select * from x join v on v.k = x.k", "x join", groupsOn},
		{"with x as (select t.k, count(*) as n from t join u on u.k = t.k group by t.k) select * from x join v on v.k = x.k", "x join", groupsOn},
		{"with x as (select k from t order by k) select u.k from u join x on x.k = u.k", "order", order},
		{"with x as (select k from t order by k) select k from u where k = (select max(k) from x)", "order", order},
		{"with x as (select k from t order by k) select k from u where k in x", "order", order},
		{"select * from (select distinct k from t order by v)", "order", "ORDER BY without LIMIT in a CTE or a subquery in FROM; move it to the SELECT that reads the rows, or leave it out where that SELECT has DISTINCT, an aggregate, or GROUP BY, and for an ORDER BY k outside the list of the DISTINCT, write GROUP BY in place of the DISTINCT, with min(k) in the list"},
		{"with x as (select k from t union select k from u) select k from u where exists (select 1 from X)", "X", inCTE},
		{"with x as (values (1)) select k from u union select * from x", "values", values},
		{"with x as (select k from t order by k), y as (select k from x) select k from u", "order", order},
	} {
		_, err := stmt.Check(tc.sql)
		var refused *stmt.NotSupportedError
		is.True(t, errors.As(err, &refused), tc.sql)
		is.Equal(t, tc.what, refused.What, tc.sql)
		is.Equal(t, strings.LastIndex(tc.sql, tc.at), refused.Offset, tc.sql)
		checkNotSupported(t, tc.sql, err, refused)
	}

	t.Run("should refuse more than 100 bodies, each read by the next", func(t *testing.T) {
		nested := func(n int) string {
			return strings.Repeat("select * from (", n) + "select k from t" + strings.Repeat(")", n)
		}
		selectOf(t, nested(100))
		_, err := stmt.Check(nested(101))
		is.Equal(t, "s4ql: not supported: more than 100 CTEs and subqueries in FROM, each read by the next (at offset 0)", err.Error())
	})
}
