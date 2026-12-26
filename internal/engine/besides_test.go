package engine_test

import (
	"flag"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/sql/ast"
	"maragu.dev/s4ql/internal/sql/parser"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

var besides = flag.Int("besides", 2000, "joins with a CTE or a subquery in FROM whose advice TestEngine_besides follows")

// sameRows gives what differs between the rows got and want, with the names of their columns, in the order of
// the rows if ordered.
func sameRows(got, want answer, ordered bool) string {
	a, b := slices.Clone(got.rows), slices.Clone(want.rows)
	if !ordered {
		slices.Sort(a)
		slices.Sort(b)
	}
	if got.err != want.err || got.columns != want.columns || !slices.Equal(a, b) {
		return fmt.Sprintf("%v (%v), and SQLite gives %v (%v) for the refused one", got, got.columns, want, want.columns)
	}
	return ""
}

// followRewrite runs the statement that message, of the refusal of a body beside another table, says to write
// in place of src with the arguments args, on SQLite, and on the engine through query, if it is not nil. It
// gives false if the message names none, and what differs from the rows that SQLite gives for src, or "".
func followRewrite(t testing.TB, o *oracle, query func(src string, args []any) answer, message, src string, args []any, ordered bool) (bool, string) {
	t.Helper()
	rewrite, arguments, ok := stmttest.FollowRewrite(message, args)
	if !ok {
		return false, ""
	}
	want := o.run(t, src, oracleArgs(args)...)
	if strings.Contains(want.err, "no such table") {
		// The rewrite can name another table that is missing.
		return true, ""
	}
	fail := func(who, failure string) (bool, string) {
		return true, fmt.Sprintf("the refusal of %q with %#v says to write %q with %#v, for which %v gives %v", src, args, rewrite, arguments, who, failure)
	}
	written := o.run(t, rewrite, oracleArgs(arguments)...)
	columns := written.columns
	// As the message says, the names of the columns are those of the table, and not as the body spells them.
	written.columns, want.columns = strings.ToLower(columns), strings.ToLower(want.columns)
	if failure := sameRows(written, want, ordered); failure != "" {
		return fail("SQLite", failure)
	}
	if query == nil {
		return true, ""
	}
	want.columns = columns
	got := query(rewrite, arguments)
	if strings.Contains(got.message, " without a lookup on ") && strings.Contains(message, "; each JOIN needs a primary key or an index of its table that begins with a column that its ON compares by =, outside OR, with a value or a column of an earlier table") {
		// The message says that the join can need an index.
		return true, ""
	}
	if got.err == "not supported" {
		return fail("the engine", "the refusal "+got.message)
	}
	if failure := sameRows(got, want, ordered); failure != "" {
		return fail("the engine", failure)
	}
	return true, ""
}

// followApart does what the refusal of a body beside another table says where it names no statement to write: it
// runs the select of each body and one of each other table of b on the engine through query, puts the rows in
// tables of their own, and has SQLite run the rest of the statement over them, in the place of the
// application. It gives what differs from the rows that SQLite gives for the statement of b in o, or "".
func followApart(t testing.TB, o *oracle, query func(src string, args []any) answer, b stmttest.Besides) string {
	t.Helper()
	want := o.run(t, b.Src, oracleArgs(b.Args)...)
	if strings.Contains(want.err, "no such table") {
		return ""
	}
	application := newOracle(t)
	defer application.close()
	fill := func(table string, rows []string) {
		for _, row := range rows {
			row = strings.NewReplacer(`"`, "'", "real ", "").Replace(row)
			if a := application.run(t, fmt.Sprintf("insert into %v values (%v)", table, row)); a.err != "" {
				t.Fatalf("%q: %v", row, a.err)
			}
		}
	}
	// A subquery around the bodies reads tables too.
	for _, table := range o.run(t, "select name from sqlite_schema where type = 'table'").rows {
		rows := o.run(t, "select * from "+table)
		is.Equal(t, "", application.run(t, fmt.Sprintf("create table %v (%v)", table, readColumns(t, o, "select * from "+table))).err)
		fill(table, rows.rows)
	}
	for i, read := range b.Reads {
		// Every row of the table, or those with the values of an earlier one that the message names.
		if at := slices.IndexFunc(b.By, func(by stmttest.BesidesBy) bool { return by.Item == i }); at >= 0 {
			by := b.By[at]
			if keys := application.run(t, fmt.Sprintf("select distinct %[1]v from read%[2]v where %[1]v is not null", by.Value, by.Of)).rows; len(keys) > 0 {
				read.Src += fmt.Sprintf(" where %v in (%v)", by.Column, strings.Join(keys, ", "))
			}
		}
		rows := query(read.Src, read.Args)
		if rows.err != "" {
			return fmt.Sprintf("the refusal of %q says to run %q, for which the engine gives %v (%v)", b.Src, read.Src, rows.err, rows.message)
		}
		if a := application.run(t, fmt.Sprintf("create table read%v (%v)", i, readColumns(t, o, read.Src))); a.err != "" {
			t.Fatalf("%q: %v", read.Src, a.err)
		}
		fill(fmt.Sprintf("read%v", i), rows.rows)
	}
	got := application.run(t, b.Rest, oracleArgs(b.RestArgs)...)
	// The types that SQLite names for the columns are those of the application's tables.
	want.columns, got.columns = "", ""
	if failure := sameRows(got, want, b.Ordered); failure != "" {
		return fmt.Sprintf("the refusal of %q with %#v says to run it apart, which gives %v", b.Src, b.Args, failure)
	}
	return ""
}

// readColumns the select src for a CREATE TABLE. The second column of a name, which nothing can name, gets another.
func readColumns(t testing.TB, o *oracle, src string) string {
	t.Helper()
	s, _, err := o.c.PrepareFirst(src)
	is.NotError(t, err)
	defer func() { _ = s.Finalize() }()
	var columns []string
	for i := range s.ColumnCount() {
		name := `"` + strings.ReplaceAll(s.ColumnName(i), `"`, `""`) + `"`
		if slices.Contains(columns, name) {
			name = fmt.Sprintf(`"%v:1"`, i)
		}
		columns = append(columns, name)
	}
	return strings.Join(columns, ", ")
}

func TestEngine_besides(t *testing.T) {
	t.Run("should say to write a statement with the rows of the refused one, or to run the bodies apart", func(t *testing.T) {
		n := *besides
		if testing.Short() {
			n = min(n, 400)
		}
		named, apart := map[string]int{}, map[string]int{}
		failures := 0
		for i := 0; i < n; {
			r := rand.New(rand.NewPCG(uint64(i), 1))
			setup, _ := stmttest.CTESetup(r)
			// With these, the tables have an index for every join of a rewrite that DrawBesides draws.
			setup = append(setup, "create index items_by_h on items (h)", "create index owners_by_h on owners (h)")
			d := newDuo(t, 0, setup...)
			query := func(src string, args []any) answer {
				a := d.i.queryValues(src, values(args))
				if strings.Contains(a.message, " without a lookup on ") {
					t.Errorf("%q: %v", src, a.message)
				}
				return a
			}
			for range 100 {
				b := stmttest.DrawBesides(r, i%2 == 0)
				i++
				failure := ""
				got := query(b.Src, b.Args)
				ok, wrong := followRewrite(t, d.o, query, got.message, b.Src, b.Args, b.Ordered)
				switch {
				case wrong != "":
					failure = wrong
				case got.err != "not supported" || !strings.Contains(got.message, "beside another table"):
					failure = fmt.Sprintf("the engine gives %v (%v) for %q", got, got.message, b.Src)
				case ok != (b.Apart == ""):
					failure = fmt.Sprintf("the refusal of %q, with %q, is %v", b.Src, b.Apart, got.message)
				case ok:
					for _, form := range b.Bodies {
						named[form]++
					}
				default:
					apart[b.Apart]++
					failure = followApart(t, d.o, query, b)
				}
				if failure != "" {
					t.Error(failure)
					if failures++; failures > 20 {
						t.FailNow()
					}
				}
			}
		}
		t.Logf("a statement named for %v", named)
		t.Logf("apart for %v", apart)
		is.True(t, len(named) == 2 && len(apart) >= 12)
	})
}

// apartOf gives the statements that the advice to run the bodies of src apart leads to: the select of each body,
// with the other common table expressions, one of each other table, and src over their rows. The statement has
// no arguments.
func apartOf(t testing.TB, src string) stmttest.Besides {
	t.Helper()
	tree, _, err := parser.ParseAt(src, 0, len(src))
	is.True(t, err == nil, src)
	sel := tree.Cmd.(*ast.SelectCmd).Select
	core := sel.First.(*ast.SimpleSelect)
	text := func(n ast.Node) string { return src[n.Bounds().Start:n.Bounds().End] }
	b := stmttest.Besides{Src: src, Ordered: core.OrderBy != nil}
	at := core.Bounds().Start
	for i, item := range core.From.Items {
		read, name := "", fmt.Sprintf(" as read%v", i)
		if item.Alias.Present() {
			name = ""
		}
		switch source := item.Source.(type) {
		case *ast.SubquerySource:
			read = text(source.Select)
		case *ast.TableSource:
			read = "select * from " + text(source)
			if name != "" {
				name = " as " + text(source)
			}
			if sel.With != nil {
				var others []string
				for _, c := range sel.With.CTEs {
					if strings.EqualFold(c.Name.Text, source.Name.Name.Text) {
						read = text(c.Select)
						is.True(t, c.Columns == nil, src)
						continue
					}
					others = append(others, text(c))
				}
				if others != nil && !strings.HasPrefix(read, "select * from ") {
					read = "with " + strings.Join(others, ", ") + " " + read
				}
			}
		}
		b.Reads = append(b.Reads, stmttest.Call{Src: read})
		b.Rest += src[at:item.Source.Bounds().Start] + fmt.Sprintf("read%v", i) + name
		at = item.Source.Bounds().End
	}
	b.Rest += src[at:core.Bounds().End]
	return b
}

// TestEngine_besidesForms has the refusals of a body beside another table by hand, and does what each says.
func TestEngine_besidesForms(t *testing.T) {
	for _, tc := range []struct {
		name, refused string
		args          []any
		rewrite       string
		arguments     []any
	}{
		{name: "should write the table of a body, with its conditions in WHERE",
			refused: "with x as (select k, a from p where a = 1) select x.k, c.v from x join c on c.p = x.k",
			rewrite: "select x.k, c.v from p as x join c on c.p = x.k where x.a = 1"},
		{name: "should put the conditions of a body after LEFT JOIN in ON, in parentheses for an OR",
			refused: "SELECT p.k, x.v FROM p LEFT JOIN (SELECT p, v FROM c WHERE v = 'x' OR v IS NULL) AS x ON x.p = p.k",
			rewrite: "SELECT p.k, x.v FROM p LEFT JOIN c AS x ON x.p = p.k AND (x.v = 'x' OR x.v IS NULL)"},
		{name: "should put an OR of WHERE in parentheses, and keep the conditions of a body before LEFT JOIN out of ON",
			refused: "with x as (select k, a from p where a = 1 and s = 'x') select x.k, c.v from x left join c on c.p = x.k where v is null or x.k > 1",
			rewrite: "select x.k, c.v from p as x left join c on c.p = x.k where x.a = 1 and x.s = 'x' and (c.v is null or x.k > 1)"},
		{name: "should name the columns that a * shows, in its order",
			refused: "select * from p join (select v, p from c) as x on x.p = p.k",
			rewrite: "select p.*, x.v, x.p from p join c as x on x.p = p.k"},
		{name: "should keep * for a body that shows every column",
			refused: "with x as (select * from c where v = 'x') select * from p join x on x.p = p.k",
			rewrite: "select * from p join c as x on x.p = p.k where x.v = 'x'"},
		{name: "should keep the * of the other table",
			refused: "select p.*, x.v from p join (select p, v from c) as x on x.p = p.k",
			rewrite: "select p.*, x.v from p join c as x on x.p = p.k"},
		{name: "should write the table before a name that only the other table has",
			refused: "with x as (select p, v from c) select p.k, a, x.v from p join x on x.p = k where a = 1 order by p.k, x.v",
			rewrite: "select p.k, p.a, x.v from p join c as x on x.p = p.k where p.a = 1 order by p.k, x.v"},
		{name: "should give the arguments in the order of the new text",
			refused: "with x as (select p, v from c where v = ?) select ? as q, x.v from p join x on x.p = p.k and p.a = ? where p.k > ?", args: []any{"x", 5, 1, 0},
			rewrite: "select ? as q, x.v from p join c as x on x.p = p.k and p.a = ? where x.v = ? and p.k > ?", arguments: []any{5, 1, "x", 0}},
		{name: "should write the table of a body twice, with its argument for each",
			refused: "with x as (select k, p from c where v = ?) select x.k, y.k from x join x as y on y.p = x.p", args: []any{"x"},
			rewrite: "select x.k, y.k from c as x join c as y on y.p = x.p where x.v = ? and y.v = ?", arguments: []any{"x", "x"}},
		{name: "should name the columns by the table that the body names, and not by one around it of that name",
			refused: "select c.k, x.v from c join (select p, v from c where c.v = 'x') as x on x.p = c.p",
			rewrite: "select c.k, x.v from c join c as x on x.p = c.p where x.v = 'x'"},
		{name: "should keep names in quotes, comments, and text without spaces",
			refused: `with "x y"as(select"k","p"from c d/* the rest */where"d"."v"='x')select"x y".k from p join"x y"on"x y"."p"=p.k`,
			rewrite: `select"x y".k from p join c as "x y" on"x y"."p"=p.k where "x y"."v"='x'`},
		{name: "should group and total over the table of a body",
			refused: "with x as (select p, k from c) select x.p as v, count(*) from p join x on x.p = p.k group by x.p having count(*) > 0 order by count(*) desc, x.p",
			rewrite: "select x.p as v, count(*) from p join c as x on x.p = p.k group by x.p having count(*) > 0 order by count(*) desc, x.p"},
		{name: "should join three tables",
			refused: "select p.k, x.v, z.k from p left join (select p, v from c where v <> 'z') as x on x.p = p.k join (select k, a from p where a in (1, 2)) as z on z.k = p.k",
			rewrite: "select p.k, x.v, z.k from p left join c as x on x.p = p.k and x.v <> 'z' join p as z on z.k = p.k where z.a in (1, 2)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := distinctDuo(t, 0)
			query := func(src string, args []any) answer { return d.i.queryValues(src, values(args)) }
			got := query(tc.refused, tc.args)
			rewrite, arguments, ok := stmttest.FollowRewrite(got.message, tc.args)
			is.True(t, ok, got.message)
			is.Equal(t, tc.rewrite, rewrite)
			is.EqualSlice(t, tc.arguments, arguments)
			ok, failure := followRewrite(t, d.o, query, got.message, tc.refused, tc.args, strings.Contains(tc.refused, " order by "))
			is.True(t, ok)
			is.Equal(t, "", failure)
			is.True(t, len(d.o.run(t, tc.refused, oracleArgs(tc.args)...).rows) > 0)
		})
	}

	t.Run("should name each column as the table spells it", func(t *testing.T) {
		d := distinctDuo(t, 0)
		const refused = "select x.k, x.V from p join (select K, P, V from c) as x on x.p = p.k"
		message := d.i.query(refused).message
		is.True(t, strings.Contains(message, "gives the same rows, with each column named as its table spells it;"), message)
		rewrite, _, _ := stmttest.FollowRewrite(message, nil)
		is.Equal(t, "K INT, V TEXT", d.o.run(t, refused).columns)
		is.Equal(t, "k INT, v TEXT", d.o.run(t, rewrite).columns)
		is.Equal(t, "k INT, v TEXT", d.i.query(rewrite).columns)
	})

	t.Run("should say what an index and a LIMIT need", func(t *testing.T) {
		d := distinctDuo(t, 0)
		const refused = "with x as (select k, p, v from c) select p.k, x.v from p join x on x.k = p.a order by x.v limit 3"
		message := d.i.query(refused).message
		is.True(t, strings.Contains(message, "; each JOIN needs a primary key or an index of its table that begins with a column that its ON compares by =, outside OR, with a value or a column of an earlier table; LIMIT needs the primary key, or the columns of a unique index that are all NOT NULL, of each table in ORDER BY:\n"), message)
		rewrite, _, _ := stmttest.FollowRewrite(message, nil)
		full := func(src string) string { return strings.Replace(src, " limit ", ", p.k, x.k limit ", 1) }
		got := d.run(full(rewrite))
		got.ok()
		is.EqualSlice(t, d.o.run(t, full(refused)).rows, got.got.rows)
	})

	t.Run("should refuse what s4ql does not support in the body itself first", func(t *testing.T) {
		d := distinctDuo(t, 0)
		for refused, what := range map[string]string{
			"select p.k, x.g from p left join (select p, (select max(k) from c) + 1 as g from c) as x on x.p = p.k":                                   "subquery in an expression; ",
			"select p.k, x.m from p join (select p, coalesce(v, '') as g, max(k) as m from c group by p, lower(v)) as x on x.p = p.k where x.g = 'x'": "column outside GROUP BY",
			"select p.k, x.latest from p join (select p, v, max(k) as latest from c group by p) as x on x.p = p.k":                                    "column outside GROUP BY",
			"select p.k from p join (select p, k from c order by k) as x on x.p = p.k":                                                                "ORDER BY without LIMIT in a CTE or a subquery in FROM; ",
			"select x.k from (select k from p) as x join (values (1)) as y on y.column1 = x.k":                                                        "VALUES in a CTE or a subquery in FROM; ",
			"with x as (select k from p) select x.k from x join (select p from c where exists (select 1 from x)) as y on y.p = x.k":                   "CTE in a subquery; ",
			"select p.k from p join (values (1)) as x on x.column1 = p.k":                                                                             "VALUES in a CTE or a subquery in FROM; ",
		} {
			got := d.i.query(refused)
			is.True(t, strings.HasPrefix(got.message, "s4ql: not supported: "+what), got.message)
		}
	})

	t.Run("should name no statement to write where a correlated subquery is in the body or around it", func(t *testing.T) {
		d := distinctDuo(t, 0)
		for _, refused := range []string{
			"select p.k, x.k from p join (select k, p from c where exists (select 1 from p as o where o.k = c.p)) as x on x.p = p.k",
			"with x as (select k, p, (select max(o.k) from p as o where o.k = c.p) as m from c) select p.k, x.m from p left join x on x.p = p.k",
			"select p.k, x.k from p join (select k, p from c) as x on x.p = p.k where not exists (select 1 from c as o where o.p = x.k)",
			"select p.k, (select count(*) from c as o where o.p = x.p) from p left join (select k, p from c) as x on x.p = p.k",
			"with x as (select * from c) select p.k, x.k from p left join x on x.p = p.k and x.k in (select o.k from c as o where o.p = p.k)",
			"select p.k, x.k from p join (select k, p from c) as x on x.p = p.k order by (select count(*) from c as o where o.p = x.k)",
		} {
			is.Equal(t, "", d.o.run(t, refused).err, refused)
			got := d.i.query(refused)
			is.True(t, strings.HasPrefix(got.message, "s4ql: not supported: CTE or subquery in FROM beside another table; no rewrite as one statement is known"), refused, got.message)
		}
	})

	t.Run("should say to run a body apart that s4ql refuses only once it knows the table", func(t *testing.T) {
		d := distinctDuo(t, 0)
		for refused, body := range map[string]string{
			"with x as (select p, coalesce(p, 0) as o, max(k) as m from c where o > 1 group by p) select p.k from p join x on p.k = x.m": "select p, coalesce(p, 0) as o, max(k) as m from c where o > 1 group by p",
			"with x as (select p, lower(v) as s from c where s = '-') select p.k from p join x on x.p = p.k":                             "select p, lower(v) as s from c where s = '-'",
			"select p.k from p left join (select p, coalesce(v, '-') as s from c where s = '-') as x on x.p = p.k":                       "select p, coalesce(v, '-') as s from c where s = '-'",
		} {
			is.True(t, strings.Contains(d.i.query(refused).message, "no rewrite as one statement"), refused)
			is.True(t, strings.HasPrefix(d.i.query(body).message, "s4ql: not supported: alias in WHERE"), body)
		}
	})

	t.Run("should say to run any other body apart", func(t *testing.T) {
		d := distinctDuo(t, 0)
		query := func(src string, args []any) answer { return d.i.queryValues(src, values(args)) }
		for _, refused := range []string{
			// A computed text beside the elements of IN, and a condition of the list compared with 1.
			"with x as (select p, lower(v) as s from c) select p.k from p join x on x.p = p.k where x.s in ((p.k = 1), 'a')",
			"select p.k, x.s from p left join (select p, 'x' as s from c) as x on x.p = p.k where x.s in ((p.k = 1), 'x')",
			"select p.k from p join (select p, v = 'x' as big from c) as x on x.p = p.k where x.big = 1",
			"select p.k, x.v from p join (select p, v from c) as x on x.p = p.k order by p.k + 1, x.v",
			"with x as (select p, count(*) as n from c group by p) select x.n, max(x.p) from x join p on p.k = x.p group by x.n having x.n > 1",
			"select p.k from p join (select p from c union select k from c) as x on x.p = p.k",
			"with x as (select k, p from c union all select k, a from p) select p.k, x.p from p left join x on x.k = p.k",
			// The ON and the WHERE would fail for a row that the body leaves out.
			"with x as (select k, p from c where k < 3) select x.k from p join x on x.p = p.k where 9223372036854775805 + x.k > 0",
			"select p.k, x.k from p left join (select k, p from c where k < 3) as x on x.p = p.k where x.p > 0 and 9223372036854775805 + x.k > 0",
			"with x as (select k, p from c where k < 3) select x.k from p join x on x.p = p.k and 9223372036854775805 + x.k > 0",
			// A name in ORDER BY is the first column that a * shows under it, and an alias behind it is not.
			"select x.*, p.s as v from p join (select p, v from c) as x on x.p = p.k order by v, p.k, x.v, x.p",
			// A name of the list that the table of the body has too.
			"select p.s as k, count(*) from p join (select p from c) as x on x.p = p.k group by k",
			"with x as (select p, count(*) as n from c group by p) select p.k, p.a, n from p join x on x.p = p.k",
			"with x as (select p, count(*) as n from c group by p) select p.a, n from p join x on x.p = p.k",
			"select p.k, x.g from p left join (select k, coalesce(v, '-') as g from c) as x on x.k = p.k",
			"select p.k, x.g from p left join (select k, 1 as g from c) as x on x.k = p.k",
			"select p.k, x.g from p left join (select k, iif(v = 'x', 'yes', 'no') as g from c where v = 'x') as x on x.k = p.k",
			"select p.k, x.g from p left join (select k, case when v is null then 'none' else 'some' end as g from c) as x on x.k = p.k",
			"with x as (select p, coalesce(v, '-') as g from c) select p.k, g from p left join x on x.p = p.k where g = '-' or g like 'x'",
			"with x as (select p, 1 as g from c) select p.k from p left join x on x.p = p.k where g is null",
			"select p.k, g from p left join (select p, coalesce(v, '-') as g from c) as x on x.p = p.k where x.g is not null",
			"with x as (select p, coalesce(v, '-') as g from c) select p.k, g from p left join x on x.p = p.k and g = '-'",
			"with x as (select p, 1 as g from c) select p.a, count(g), g from p left join x on x.p = p.k group by p.a, g",
			"with y as (select p, coalesce(v, '-') as g from c), x as (select p as q, g from y) select p.k, x.g from p left join x on x.q = p.k",
			"select p.k, x.g from (select p, 1 as g from c where v = 'x') as x right join p on x.p = p.k",
			"select x.* from p join (select v, k + 1 as n from c where v = 'x') as x on p.k = 1",
			"with x as (select p, count(*) as n from c group by p) select p.k, x.n from p join x on x.p = p.k and x.n > 1",
			"with x as (select p, count(*) as n from c group by p) select p.k, x.n from x left join p on x.p = p.k where n > 1",
			"with x as (select k, p, coalesce(v, '-') as v from c) select x.k, x.v from p join x on x.p = p.k where x.v = '-'",
			"select p.k, x.v from p left join (select p, k as v from c) as x on x.p = p.k",
			"with x as (select p, coalesce(v, '-') as v from c) select v, count(*) from p join x on x.p = p.k group by v",
			"with x as (select p, max(k) as k from c group by p) select p.k, x.k from p join x on x.p = p.k",
			"with x as (select k, 1 as q from c) select x.k, p.k from x join p on p.k = x.q",
			"select p.k from p left join (select p, exists (select 1 from c) as g from c) as x on x.p = p.k where x.p is null",
			"select p.k from p left join (select p, v, coalesce(v, '-') as v from c) as x on x.p = p.k where x.v is null",
			"select p.k from p left join (select *, coalesce(v, '-') as v from c) as x on x.p = p.k where x.v is null",
			"with x as (select p, count(*) as n from c where v is not null group by p having count(*) > 1) select p.k, x.n from p join x on x.p = p.k",
			"with x as (select p, max(k) as k from c group by p) select c.k, c.v from c join x on c.k = x.k",
			"with x as (select p, max(k) as m from c group by p) select c.v from x join c on c.k = x.m order by c.k desc limit 2",
			"with x as (select p, coalesce(v, '-') as g from c) select x.g as v, count(*) from p join x on x.p = p.k group by v",
			"select p.k, x.k from p join (select k, p, coalesce(v, '-') as g from c) as x on (x.p = p.k) and p.s = x.g",
			"select p.k, coalesce(p.a, 0) as v from p join (select p from c) as x on x.p = p.k where v > 1",
			"with x as (select p, max(k) as latest from c group by p) select x.latest, c.v from c join x on c.k = x.latest",
			"select p.k, x.k from p left join (select k, p, coalesce(v, '-') as g from c) as x on x.p = p.k and x.g = '-'",
			"with x as (select p, count(*) as n from c group by p) select p.k, x.n from p join x on x.p = p.k where x.n > p.a",
			"with x as (select p, coalesce(v, '-') as g from c) select lower(x.g) as g, count(*) from p join x on x.p = p.k group by g",
			"select p.k, lower(p.s) as s from p join (select p from c) as x on x.p = p.k where s = 'x'",
			"with x as (select p, count(*) as n from c group by p) select p.k, x.n as total from p join x on x.p = p.k where total > 1",
			"select p.k, x.has as done from p left join (select p, 1 as has from c where v = 'x') as x on x.p = p.k where done is null",
			"select p.k, x.k from p left join (select k, p, coalesce(v, '-') as g from c) as x on x.p = p.k and x.g is not null",
			`with x as (select p, count(*) from c group by p) select p.k, x."count(*)" as n from p join x on x.p = p.k`,
			`select p.k, x."coalesce(v, '-')" as g from p left join (select p, coalesce(v, '-') from c) as x on x.p = p.k`,
			"select p.k, x.g, x.n from p join (select p, coalesce(p, 0) as g, count(*) as n from c group by 1) as x on x.p = p.k",
			`select p.k, "coalesce(v, '-')" as g from p left join (select p as o, coalesce(v, '-') from c) as x on x.o = p.k`,
			"select p.k, x.n from p join (select p, count(*) as n from c group by p, coalesce(v, '-')) as x on x.p = p.k where x.n > 1",
			"select p.k, x.g from p left join (select p, exists (select 1 from c where v = 'x') as g from c) as x on x.p = p.k",
			"with x as (select p, count(*) as n from c group by p) select x.p, p.k from x join p on p.k = x.n",
			"with x as (select k, p + 1 as q from c) select x.k, p.k from x join p on p.k = x.q",
			"select p.k from p left join (select p, coalesce(v, p) as g from c) as x on x.p = p.k where g is null",
			"select p.k from p join (select p, k + 1 as g from c) as x on x.p = p.k where g",
			"with x as (select k, p from c order by k limit 3) select count(*) from p join x on x.p = p.k",
			"with x as (select distinct p, v from c) select sum(p.a) from x join p on p.k = x.p",
			"with x as (select k, p from c order by k limit 3) select p.k, x.k from p join x on x.p = p.k order by p.k, x.k limit 1",
			"with x as (select k from c order by k limit 2) select p.k from x join p on p.k > x.k",
			"select p.k, y.k from p join (select p, k + 1 as g from c) as x on x.p = p.k join p as y on y.k = x.g",
			"select p.k, x.g from p left join (select p, coalesce(v, '-') like 'x%' as g from c) as x on x.p = p.k",
			"select p.a, x.k from p join (select k, p, 1 as g from c) as x on x.p = p.k order by x.g, x.k desc, p.k limit 1",
			"select p.a, x.k from p join (select k, p, 1 as g from c) as x on x.p = p.k order by x.g, x.k desc, p.k",
			"with x as (select p, count(*) as n from c group by p), y as (select a, count(*) as m from p group by a) select x.p, x.n, y.m from x join y on y.a = x.p",
			"with x as (select p, count(*) as n from c group by p) select x.p, y.n from x join x as y on y.p = x.p",
			"select x.p, x.n, y.k from (select p, count(*) as n from c group by p) as x join (select k, a from p order by k limit 2) as y on y.a = x.p",
			"select p.k from p left join (select *, coalesce(k, 1) as v from c) as x on x.p = p.k where x.v is null",
			"select p.k, x.k from p join (select k, coalesce(v, '-') as g from c where k = 1) as x on p.s = x.g",
			"with x as (select max(k) as m from c) select x.m, p.s from x left join p on p.k = x.m",
			"select p.k from p left join (select *, 1 as v from c) as x on x.p = p.k where x.v is null",
			"with x as (select p, max(k) as m from c group by 1) select c.v from c join x on c.k = x.m",
			"select p.k, v from p join (select *, k - 1 as o from c) as x on p.k = x.o",
			"select p.k, x.m from p join (select p, v as s, max(k) as m from c group by p, s) as x on x.p = p.k where x.s = 'x'",
			"select x.f as t, count(*) from p join (select p, 2 as f from c) as x on x.p = p.k group by t",
			"select p.k, x.n from p left join (select p, count(*) as n from c group by p) as x on x.p = p.k",
			"select p.k, x.k from p left join (select k, p from c order by k limit 2) as x on x.p = p.k",
			"with x as (select p, count(*) as n from c group by p) select x.p, p.k from x left join p on p.k = x.p and x.n > 1",
		} {
			if got := d.i.query(refused); !strings.Contains(got.message, "beside another table; no rewrite as one statement is known to give these rows; in one transaction, run its SELECT and a SELECT for each other table as statements of their own, and do the joins and the rest of this statement, such as WHERE, GROUP BY, ORDER BY, and LIMIT, on their rows in the application") {
				t.Errorf("%q: %v", refused, got.message)
				continue
			}
			if failure := followApart(t, d.o, query, apartOf(t, refused)); failure != "" {
				t.Error(failure)
			}
		}
	})
}

func TestFollowRewrite(t *testing.T) {
	const refused = "select p.k, x.v from p left join (select p, v from c where v = 'z') as x on x.p = p.k"
	for _, tc := range []struct{ name, message, differs string }{
		{"should take a statement with the rows of the refused one", "select p.k, x.v from p left join c as x on x.p = p.k and x.v = 'z'", ""},
		{"should fail for a statement with other rows", "select p.k, x.v from p left join c as x on x.p = p.k where x.v = 'z'", "for which SQLite gives"},
		{"should fail for a statement with other names of columns", "select p.k, x.v as w from p left join c as x on x.p = p.k and x.v = 'z'", "for which SQLite gives"},
		{"should fail for a statement that SQLite refuses", "select p.k, x.v from p left join d as x on x.p = p.k and x.v = 'z'", "for which SQLite gives"},
		{"should fail for a statement that the engine refuses", "select p.k, x.v from c as x right join p on x.p = p.k and x.v = 'z'", "for which the engine gives the refusal s4ql: not supported: RIGHT join"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := distinctDuo(t, 0)
			query := func(src string, args []any) answer { return d.i.queryValues(src, values(args)) }
			message := "s4ql: not supported: CTE or subquery in FROM beside another table; write this statement, which gives the same rows:\n" + tc.message + "\n (at offset 28)"
			ok, failure := followRewrite(t, d.o, query, message, refused, nil, false)
			is.True(t, ok)
			is.True(t, strings.Contains(failure, tc.differs) && (failure == "") == (tc.differs == ""), failure)
		})
	}

	t.Run("should find a rewrite that computes a value of the body in a row without a match", func(t *testing.T) {
		d := distinctDuo(t, 0)
		const refused = "select p.k, x.g from p left join (select p, coalesce(v, '-') as g from c) as x on x.p = p.k"
		is.True(t, strings.Contains(d.i.query(refused).message, "no rewrite as one statement"))
		_, err := stmt.Check(refused)
		ok, failure := followRewrite(t, d.o, nil, stmt.PlantBodyAdvice(refused, err).Error(), refused, nil, false)
		is.True(t, ok)
		is.True(t, strings.Contains(failure, `says to write "select p.k, coalesce(x.v, '-') as g from p left join c as x on x.p = p.k"`), failure)
	})
}
