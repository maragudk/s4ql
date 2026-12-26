package engine_test

import (
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"

	"maragu.dev/is"
	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/sqlite"
)

func joined(t *testing.T) *duo {
	t.Helper()
	return newDuo(t, 0,
		"create table a(k int primary key,g int,v text) strict, without rowid",
		"create table b(k int primary key,g int,x int) strict, without rowid",
		"create index bg on b(g)",
		"insert into a values(1,2,'1')", "insert into a values(2,null,'2')", "insert into a values(3,2,'3')", "insert into a values(4,4,'4')",
		"insert into b values(1,2,7)", "insert into b values(2,null,5)", "insert into b values(3,2,3)")
}

func checkJoin(t *testing.T, d *duo, q, oracle string, args ...any) {
	t.Helper()
	got := d.i.queryValues(q, values(args))
	want := d.o.runAsWritten(t, oracle, args...)
	is.Equal(t, want.err, got.err, q+" "+got.message)
	is.Equal(t, want.columns, got.columns, q)
	is.EqualSlice(t, want.rows, got.rows, q)
}

func TestJoinNames(t *testing.T) {
	d := joined(t)
	d.run("create table c(id int primary key) strict, without rowid").ok()
	for _, q := range []string{
		"select a.* from a order by a.k",
		"select z.k,z.v from a as z where z.k=1",
		"select a.k from a z", "select a.* from a z",
		"select a.k,b.k from a join b on a.k=b.k order by a.k,b.k",
		"select * from a join b on b.k=a.k order by k",
		"select * from a join b on b.k=a.k order by a.k,b.k",
		"select z.*, y.*, v, x from a z inner join b as y on z.k=y.k order by y.k",
		"select z.v, y.k from a z cross join a y on y.k=z.g order by z.k",
		"select k from a join b on b.k=a.k",
		"select a.k as k from a join b on b.k=a.k where k=1",
		"select a.k from a join b on b.k=a.k where a.k=(select k from c)",
		"select a.k,b.k from a join b on a.k=b.k order by k",
		"select * from a join a on a.k=a.k",
		"select a.* from A join a on a.k=a.k",
		"select x.* from a x join b x on x.k=x.k",
		"select x.k from a as x join b as y on y.k=x.k where k=1",
		"select x.k from a as x join b as y on y.k=x.k where x.v='1' order by x.k",
		"select a.k from a join a on a.k=a.k",
		"select a.k from a join b on missing=1 where nope=1",
		"select a.k,b.k from a join b on b.k=a.k and a.g=b.x+1 order by a.k,b.k",
		"select a.k,b.k from a join b on b.k=a.k where a.g in (b.x-5,b.x-1) order by a.k,b.k",
		"select a.k,b.k from a join b on b.k=a.k and a.g+1=3 order by a.k,b.k",
		"select a.k,b.k from a join b on b.k=a.k and a.k>0 and a.k>=a.g-1 and a.g<=a.k order by a.k,b.k",
	} {
		checkJoin(t, d, q, q)
	}
}

// The first two splitmix64 draws from each seed, in text order.
var joinDraws = []struct {
	seed         uint64
	outer, inner string
}{
	{2, "", ""}, {6, "", " desc"}, {0, " desc", ""}, {1, " desc", " desc"},
}

func TestJoinOrder(t *testing.T) {
	d := joined(t)
	d.run("create index ag on a(g)").ok()
	d.i.e.SetSeed(2)
	const pairs = "select a.k,b.k from a join b on a.g=b.g"
	checkJoin(t, d, pairs, pairs+" order by a.k,b.k")
	for _, draw := range joinDraws {
		for _, tc := range []struct{ on, where, outer, inner string }{
			{"b.g=a.g", "", "a.k", "b.k"},
			{"a.g=b.g", " where a.g=2", "a.k", "b.k"},
			{"a.g=b.g", " where a.g>=1", "a.g" + draw.outer + ",a.k", "b.k"},
			{"b.g=a.g", " where a.k>1", "a.k", "b.k"},
			{"a.g=b.g and b.k>1", " where a.k=1", "a.k", "b.k"},
			{"a.g=b.g and b.k>a.k", "", "a.k", "b.k"},
			{"b.k=a.k", "", "a.k", "b.k"},
			{"b.k=a.k", " where b.k is null", "a.k", "b.k"},
			{"b.k=a.k", " where b.g is not null", "a.k", "b.k"},
			{"a.k>b.k", " where b.g=2", "a.k", "b.k"},
			{"a.k=b.x", " where b.g=9", "a.k", "b.k"},
			{"a.g is null", " where b.g is null", "a.k", "b.k"},
			{"a.k>0", " where a.g=b.g", "a.k", "b.k"},
			{"a.g=b.g", " where b.x in (a.k,7)", "a.k", "b.k"},
			{"a.k=b.k", " where a.k=(select max(k) from b)", "a.k", "b.k"},
		} {
			q := "select a.k,b.k,v,x from a join b on " + tc.on + tc.where
			d.i.e.SetSeed(draw.seed)
			checkJoin(t, d, q, q+" order by "+tc.outer+draw.outer+","+tc.inner+draw.inner)
		}
		for _, order := range []string{"a.k", "a.k desc", "b.g", "b.x", "b.k desc", "a.g,b.g", "n desc"} {
			q := "select a.k,b.k,b.x+a.g as n from a cross join b on b.g=a.g order by " + order
			d.i.e.SetSeed(draw.seed)
			checkJoin(t, d, q, q+",a.k"+draw.outer+",b.k"+draw.inner)
		}
	}
	for _, order := range []string{"a.k,b.k desc", "b.k,a.k desc", "b.g,b.k desc,a.k", "n,a.k,b.k"} {
		for _, lim := range []string{"", " limit 0", " limit 1", " limit 3"} {
			q := "select a.k,b.k,a.k+b.k as n from a join b on a.g=b.g order by " + order + lim
			checkJoin(t, d, q, q)
		}
	}
}

func TestJoinGroup(t *testing.T) {
	d := joined(t)
	for _, q := range []string{
		"select count(*),count(b.x),sum(a.k),avg(x),min(v),max(b.g) from a join b on b.g=a.g",
		"select count(*),sum(x) from a join b on b.g=a.g where a.k=2",
		"select a.k,sum(x) from a join b on b.g=a.g group by a.k having sum(b.x)>0 order by a.k",
		"select a.k,b.g,count(*) from a join b on b.g=a.g group by a.k,b.g order by count(*) desc,b.g,a.k limit 1",
		"select a.k+b.k as n,min(x) from a join b on b.g=a.g group by a.k+b.k having a.k+b.k>2 order by n",
		"select a.g,b.k+1 as g,count(*) from a join b on b.g=a.g group by a.g,b.k+1 order by sum(b.x),a.g,g",
	} {
		checkJoin(t, d, q, q)
	}
	d.run("insert into b values(4,2,-1)").ok()
	d.run("update b set x=9223372036854775807 where k=1").ok()
	d.run("update b set x=1 where k=3").ok()
	for _, draw := range joinDraws {
		for _, list := range []string{"sum(x)", "avg(x)"} {
			d.i.e.SetSeed(draw.seed)
			q := " from a join b on a.g=b.g where a.k=1"
			checkJoin(t, d, "select "+list+q, "select "+list+" from (select x"+q+" order by a.k,b.k limit -1)")
		}
	}
}

func TestJoinRefusals(t *testing.T) {
	d := joined(t)
	for _, q := range []string{
		"select * from a join b on b.x=a.k",
		"select * from a join b on b.k>a.k",
		"select * from a join b on b.k=a.v",
		"select * from a join b on b.g=a.g limit 0",
		"select * from a join b on b.g=a.g order by a.k limit 1",
		"select * from a join b on b.g=a.g order by b.k limit 1",
		"select * from a join b on b.x=a.k where a.k=1/(1-1)",
	} {
		got := d.i.query(q)
		is.Equal(t, "not supported", got.err, q+got.message)
	}
	is.True(t, len(d.o.runAsWritten(t, "select * from a join b on b.k=a.v").rows) > 0)
	is.True(t, strings.Contains(d.i.query("select * from a join b on b.g=a.g order by a.k limit 1").message, "a.k, b.k"))
}

// TestJoinAdvice follows the advice of each refusal, by an index or by another statement, and requires
// SQLite's answer then.
func TestJoinAdvice(t *testing.T) {
	const (
		refused = "join without a lookup on b"
		index   = "; create an index on b(x)"
		reverse = " or write the tables in the other order"
		pin     = "; pin the first column of a key or index by equality with a column of the outer table or a constant"
		plain   = "; an expression of the outer row cannot supply the key; compare b.k with a column of the outer table alone or a constant"
	)
	for _, tc := range []struct {
		name, join, advice string
		// follow are the joins that the advice leads to without an index.
		follow []string
	}{
		{"should suggest both ways where the outer column is the primary key", "a join b on b.x=a.k", index + reverse, []string{"b join a on b.x=a.k"}},
		{"should suggest both ways where the outer column leads an index", "a join b on a.v=b.w", "; create an index on b(w)" + reverse, []string{"b join a on a.v=b.w"}},
		{"should suggest both ways where a later condition has the outer key", "a join b on b.x=5 and b.y=a.k", index + reverse, []string{"b join a on b.x=5 and b.y=a.k"}},
		{"should suggest an index alone where the outer column has none", "a join b on b.x=a.g", index, nil},
		{"should suggest an index alone where the outer column is second in an index", "a join b on b.x=a.h", index, nil},
		{"should suggest an index alone for a constant", "a join b on b.x=5", index, nil},
		{"should suggest an index alone for a test for NULL", "a join b on b.x is null", index, nil},
		{"should suggest an index alone where a range alone has the outer key", "a join b on b.x=5 and b.y>a.k", index, nil},
		{"should suggest an index alone where the outer key has a constant", "a join b on b.x=a.g and a.k=1", index, nil},
		{"should suggest a pin for a range", "a join b on b.k>a.k", pin, []string{"a join b on b.k>a.k and b.k=a.g", "a join b on b.k>a.k and b.k=3"}},
		{"should suggest a pin for a range by an expression", "a join b on b.k>a.k+1", pin, []string{"a join b on b.k>a.k+1 and b.k=a.g"}},
		{"should suggest a pin for an outer column that an expression equals", "a join b on a.k=b.k+1", pin, []string{"a join b on a.k=b.k+1 and b.k=a.g"}},
		{"should suggest a pin for conditions of the outer table", "a join b on a.k=1", pin, []string{"a join b on a.k=1 and b.k=a.g"}},
		{"should suggest a pin for a test for NULL that never holds", "a join b on b.k is null", pin, []string{"a join b on b.k is null and b.k=a.k"}},
		{"should suggest a pin for two columns of the inner table", "a join b on b.k=b.g", pin, []string{"a join b on b.k=b.g and b.k=a.k"}},
		{"should suggest a pin for an expression of the inner row", "a join b on b.k=b.g+a.k", pin, []string{"a join b on b.k=b.g+a.k and b.k=a.k"}},
		{"should suggest a pin for an expression that a column without a key equals", "a join b on b.x=a.k+1", pin, []string{"a join b on b.x=a.k+1 and b.k=a.k"}},
		{"should suggest a pin for an expression on both sides", "a join b on b.k+1=a.k+1", pin, []string{"a join b on b.k+1=a.k+1 and b.k=a.k"}},
		{"should suggest a pin for an expression of no row that is not constant", "a join b on b.z=hex(randomblob(2))", pin, []string{"a join b on b.z=hex(randomblob(2)) and b.k=a.k"}},
		{"should suggest a column alone for an expression of the outer row", "a join b on b.k=a.k+1", plain, []string{"a join b on b.k=a.k", "a join b on b.k=2"}},
		{"should suggest a column alone for an expression where an index leads with the column", "a join b on b.g=a.k+1", strings.Replace(plain, "compare b.k", "compare b.g", 1), []string{"a join b on b.g=a.k", "a join b on b.g=2"}},
		{"should suggest a column alone for an expression on the left", "a join b on 1+a.k=b.k", plain, []string{"a join b on a.k=b.k"}},
		{"should name the column of an expression by the alias of its table", "a join b as z on z.k=a.k+1", strings.Replace(plain, "compare b.k", "compare z.k", 1), []string{"a join b as z on z.k=a.k"}},
		{"should suggest an index before a column alone", "a join b on b.k=a.k+1 and b.x=a.g", index, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDuo(t, 0,
				"create table a(k int primary key,g int,h int,v text) strict, without rowid",
				"create table b(k int primary key,g int,x int,w text,y int,z text) strict, without rowid",
				"create index av on a(v,h)", "create index bg on b(g)", "create index bz on b(z)",
				"insert into a values(1,2,2,'1')", "insert into a values(2,5,5,'2')", "insert into a values(3,null,null,null)",
				"insert into b values(1,1,2,'1',2,null)", "insert into b values(2,2,5,'1',1,null)", "insert into b values(3,1,null,null,1,null)", "insert into b values(4,2,5,'2',null,null)")
			query := func(join string) string {
				if strings.Contains(join, "b as z") {
					return "select a.k,z.k from " + join + " order by a.k,z.k"
				}
				return "select a.k,b.k from " + join + " order by a.k,b.k"
			}
			got := d.i.query(query(tc.join))
			is.Equal(t, "not supported", got.err, got.message)
			_, message, _ := strings.Cut(got.message, refused)
			message, _, _ = strings.Cut(message, " (at offset")
			is.Equal(t, tc.advice, message)
			follow := func(join string) {
				is.Equal(t, "", d.o.runAsWritten(t, query(join)).err, join)
				checkJoin(t, d, query(join), query(join))
			}
			for _, join := range tc.follow {
				follow(join)
			}
			if _, on, ok := strings.Cut(tc.advice, "create an index on "); ok {
				on, _, _ = strings.Cut(on, " or ")
				d.run("create index bi on " + on).ok()
				follow(tc.join)
			}
		})
	}
}

// TestJoinAliasRefusal pins the clause that the refusal of an alias names.
func TestJoinAliasRefusal(t *testing.T) {
	d := joined(t)
	for _, tc := range []struct{ rest, want string }{
		{"on b.k=a.k and n=1", "alias in ON (at offset 51)"},
		{"on n=1 and b.k=a.k where n=2", "alias in ON (at offset 39)"},
		{"on b.k=a.k and 1 in (n)", "alias in ON (at offset 57)"},
		{"on b.k=a.k and n+1=2", "alias in ON (at offset 51)"},
		{"on b.k=a.k where n=1", "alias in WHERE (at offset 53)"},
		{"on b.k=a.k and b.x=1 where 1=n", "alias in WHERE (at offset 65)"},
		{"on b.k=a.k and b.x=(select max(k) as m from b where m=1)", "alias in WHERE (at offset 88)"},
	} {
		// Both operators are written with one length.
		for _, op := range []string{"cross join", "left  join"} {
			got := d.i.query("select a.k as n from a " + op + " b " + tc.rest)
			is.Equal(t, "s4ql: not supported: "+tc.want, got.message, op+" "+tc.rest)
		}
	}
}

// TestJoinAdviceQuotes follows advice whose names need quotes, as it stands in the message.
func TestJoinAdviceQuotes(t *testing.T) {
	d := newDuo(t, 0,
		`create table a(k int primary key,"g" int) strict, without rowid`,
		`create table "b-c"("order" int primary key,"parent-id" int,"say ""x""" int,"Key" int,næste int,"1st" int,"[x]" int,"`+"`x`"+`" int,"""x""" int,"True" int,"order by" int) strict, without rowid`,
		"insert into a values(1,1)", "insert into a values(2,3)",
		`insert into "b-c" values(1,1,1,1,1,1,1,1,1,1,1)`, `insert into "b-c" values(2,1,1,1,1,1,1,1,1,1,1)`)
	advice := func(q string) string {
		got := d.i.query(q)
		is.Equal(t, "not supported", got.err, q)
		_, message, _ := strings.Cut(got.message, "; ")
		message, _, _ = strings.Cut(message, " (at offset")
		return message
	}
	for i, tc := range []struct{ column, index string }{
		{`"parent-id"`, `"b-c"("parent-id")`},
		{`"say ""x"""`, `"b-c"("say ""x""")`},
		{`"Key"`, `"b-c"("Key")`},
		{"næste", `"b-c"(næste)`},
		{`"1st"`, `"b-c"("1st")`},
		{`"[x]"`, `"b-c"("[x]")`},
		{"\"`x`\"", "\"b-c\"(\"`x`\")"},
		{`"""x"""`, `"b-c"("""x""")`},
		{`"True"`, `"b-c"("True")`},
		{`"order by"`, `"b-c"("order by")`},
	} {
		for _, op := range []string{"join", "left join"} {
			q := fmt.Sprintf(`select a.k,b."order" from a %v "b-c" b on b.%v=a.g order by a.k,b."order"`, op, tc.column)
			message := advice(q)
			is.Equal(t, "create an index on "+tc.index, message)
			_, on, _ := strings.Cut(message, " on ")
			index := fmt.Sprint("i", i)
			d.run("create index " + index + " on " + on).ok()
			checkJoin(t, d, q, q)
			is.Equal(t, "", d.i.query(q).err, q)
			d.run("drop index " + index).ok()
		}
	}

	const compare = `an expression of the outer row cannot supply the key; compare "b-c"."order" with a column of the outer table alone or a constant`
	is.Equal(t, compare, advice(`select a.k from a join "b-c" on "b-c"."order"=a.k+1`))
	const move = `WHERE does not find rows of the right table; move the equality on "b c"."order" into ON, where it decides which rows match, or write JOIN for the same rows`
	is.Equal(t, move, advice(`select a.k from a left join "b-c" as "b c" on 1=1 where "b c"."order"=a.k`))
	for _, q := range []string{
		`select a.k from a join "b-c" on "b-c"."order"=a.k order by a.k`,
		`select a.k from a left join "b-c" as "b c" on 1=1 and "b c"."order"=a.k order by a.k`,
		`select a.k from a join "b-c" as "b c" on 1=1 where "b c"."order"=a.k order by a.k`,
	} {
		is.Equal(t, "", d.i.query(q).err, q)
		checkJoin(t, d, q, q)
	}
}

func TestJoinEmptyAndWrites(t *testing.T) {
	d := newDuo(t, 0, "create table a(k int primary key) strict, without rowid", "create table b(k int primary key) strict, without rowid")
	const q = "select * from a join b on a.k=b.k order by a.k,b.k"
	checkJoin(t, d, q, q)
	is.NotError(t, d.i.c.Begin(t.Context()))
	is.Equal(t, "", d.o.runAsWritten(t, "begin").err)
	for _, table := range []string{"a", "b"} {
		d.run("insert into " + table + " values(1)").ok()
		checkJoin(t, d, q, q)
	}
	is.NotError(t, d.i.c.Commit(t.Context()))
	is.Equal(t, "", d.o.runAsWritten(t, "commit").err)
	checkJoin(t, d, q, q)
}

func TestJoinErrors(t *testing.T) {
	d := newDuo(t, 1000, "create table a(k int primary key,y text) strict, without rowid", "create table b(k int primary key,v text) strict, without rowid", "insert into a values(1,null)", "insert into a values(2,null)", "insert into a values(3,null)", "insert into b values(1,'ok')", "insert into b values(2,'ok')")
	d.run("update b set v=? where k=2", strings.Repeat("x", 700)).ok()
	for _, draw := range joinDraws {
		for _, q := range []string{
			"select a.k from a cross join b on b.k=a.k and hex(b.v)<>''",
			"select a.k from a cross join b on b.k=a.k where hex(b.v)<>''",
			"select a.k from a cross join b on b.k=a.k and hex(b.v)<>'' and b.v=a.y",
			"select a.k from a cross join b on b.k=a.k and b.v=a.y and hex(b.v)<>''",
			"select hex(b.v) from a cross join b on b.k=a.k",
			"select a.k from a cross join b on b.k=a.k and hex(b.v)<>'' where lower(b.v)='ok'",
			"select a.k from a cross join b on b.k=a.k and lower(b.v)='ok' where hex(b.v)<>''",
		} {
			d.i.e.SetSeed(draw.seed)
			got := d.i.query(q)
			oracle := strings.Replace(q, "from a cross join b", "from (select * from a order by k"+draw.outer+" limit -1) a cross join b", 1)
			st, err := d.o.c.Prepare(oracle)
			is.NotError(t, err)
			var rows []string
			for {
				ok, err := st.Step()
				if err != nil {
					is.Equal(t, sqliteAnswer(t, err).err, got.err, q)
					is.EqualSlice(t, rows, got.before, q)
					break
				}
				if !ok {
					is.Equal(t, "", got.err, q)
					is.EqualSlice(t, rows, got.rows, q)
					break
				}
				if strings.HasPrefix(q, "select hex") {
					rows = append(rows, strconv.Quote(st.ColumnText(0)))
				} else {
					rows = append(rows, fmt.Sprint(st.ColumnInt64(0)))
				}
			}
			_ = st.Finalize()
		}
	}
	got := d.i.query("select * from a join b on b.k=a.k and 1/(a.k-3)>0")
	is.Error(t, expr.ErrDivisionByZero, got.eval)

	// A NULL in a comparison that gives the lookup nothing leaves the pair to the conditions before it.
	d.run("create table c(k int primary key,n int) strict, without rowid").ok()
	d.run("insert into c values(2,null)").ok()
	for _, tc := range []struct{ on, oracle string }{
		{"b.k=c.k and hex(b.v)<>'' and b.k=c.n", "b.k=c.k and hex(b.v)<>'' and +b.k=c.n"},
		{"b.k=c.k and hex(b.v)<>'' and b.k<>c.n", "b.k=c.k and hex(b.v)<>'' and b.k<>c.n"},
		{"b.k=c.k and hex(b.v)<>'' and b.k<c.n", "b.k=c.k and hex(b.v)<>'' and +b.k<c.n"},
	} {
		checkJoin(t, d, "select c.k from c cross join b on "+tc.on, "select c.k from c cross join b on "+tc.oracle)
	}
}

func TestJoinEvent(t *testing.T) {
	h := &events{}
	i := newInstance(t, engine.Options{Logger: slog.New(h)})
	for _, q := range []string{"create table t(k int primary key,g int) strict, without rowid", "create index tg on t(g)", "insert into t values(1,1)", "insert into t values(2,1)", "insert into t values(3,null)"} {
		is.Equal(t, "", i.exec(q).err)
	}
	i.e.SetSeed(6)
	q := "select a.k,b.k from t a join t b on a.g=b.g"
	is.Equal(t, "", i.query(q).err)
	ev, _ := h.last(t)
	for k, v := range map[string]string{"statement.access": "full_scan", "statement.join.table": "t", "statement.join.access": "index", "statement.join.index": "tg", "statement.join.lookups": "2", "statement.join.direction": "backward", "statement.direction": "forward"} {
		is.Equal(t, v, ev[k], k)
	}
	is.Equal(t, "", i.query(q+" order by b.k,a.k limit 1").err)
	ev, _ = h.last(t)
	is.Equal(t, "1", ev["statement.spool_rows"])
	is.Equal(t, "sorted", ev["statement.order"])
	is.Equal(t, "", i.query(q+" order by a.k,b.k").err)
	ev, _ = h.last(t)
	is.Equal(t, "", ev["statement.spool_rows"])
	is.Equal(t, "delivered", ev["statement.order"])
}

func TestJoinResolvedNames(t *testing.T) {
	d := joined(t)
	for _, q := range []string{
		"select k from a order by k,a.k",
		"select k from a group by k,a.k",
		"select min(randomblob(k)),min(randomblob(a.k)) from a",
		"select min(randomblob(x)),min(randomblob(b.x)) from a join b on a.k=b.k",
	} {
		t.Run(q, func(t *testing.T) {
			got := d.i.query(q)
			is.Equal(t, "not supported", got.err, got.message)
		})
	}
	// The refusal is at the second name, also after the alias of an expression or of a constant.
	for _, q := range []string{
		"select lower(a.v) as x from a join b on b.k=a.k order by x, a.v, v",
		"select 1 as x, k + 1 as y from a order by x, a.k, y, k",
	} {
		is.Equal(t, fmt.Sprintf("s4ql: not supported: column named twice in ORDER BY; leave out the later one (at offset %v)", len(q)-1), d.i.query(q).message, q)
	}
	got := d.i.query("select a.k from a join b on b.k=a.k where a.v=(select k from b)")
	is.Equal(t, "not supported", got.err)
	is.True(t, strings.Contains(got.message, "a.v"), got.message)
	is.True(t, !strings.ContainsRune(got.message, 0), got.message)
}

func TestJoinResultErrors(t *testing.T) {
	const maxColumns = 2000
	d := joined(t)
	for _, tc := range []struct{ name, q, want string }{
		{"should name the last table that is missing", "select x.*,y.* from a", "no such table: y"},
		{"should name it for a join too", "select x.*,b.*,y.*,a.* from a join b on b.k=a.k", "no such table: y"},
		{"should name it before a star that is ambiguous", "select *,y.* from a join a on a.k=a.k", "no such table: y"},
		{"should name it before a column that is missing", "select missing,x.* from a", "no such table: x"},
		{"should name the table of a subquery before it", "select x.*,exists (select * from y) from a", "no such table: y"},
		{"should name the table of a subquery of WHERE before it", "select x.* from a where 1=(select k from y)", "no such table: y"},
		{"should name it before the table of a later subquery", "select x.*,exists (select * from b) from a where 1=(select k from y)", "no such table: x"},
		{"should name the table of a subquery before a star that is ambiguous", "select * from a join a on a.k=a.k where 1=(select k from y)", "no such table: y"},
		{"should count the columns of the other stars first", "select " + strings.Repeat("a.*,", maxColumns) + "x.* from a", "too many columns in result set"},
		{"should count the columns before a star that is ambiguous", "select " + strings.Repeat("*,", maxColumns) + "a.k from a join a on a.k=a.k", "too many columns in result set"},
		{"should count the columns after a star that is ambiguous", "select *" + strings.Repeat(",a.k", maxColumns-5) + " from a join a on a.k=a.k", "too many columns in result set"},
		{"should count the values after a star of an ambiguous left join", "select *" + strings.Repeat(",1", maxColumns-5) + " from a left join a on a.k=a.k", "too many columns in result set"},
		{"should name an ambiguous star of the most columns", "select *" + strings.Repeat(",a.k", maxColumns-6) + " from a join a on a.k=a.k", "ambiguous column name: main.a.k"},
		{"should name a missing column before a later star that is ambiguous", "select missing,* from a join a on a.k=a.k", "no such column: missing"},
		{"should name a star that is ambiguous before a later missing column", "select 1,*,missing from a join a on a.k=a.k", "ambiguous column name: main.a.k"},
		{"should name an ambiguous column before a later star", "select k+1,a.* from a join a on a.k=a.k", "ambiguous column name: k"},
		{"should name a star alone that is ambiguous", "select  * from a join a on a.k=a.k", "ambiguous column name: main.a.k"},
		{"should name a qualified star that is ambiguous", "select 1, x . * from a x join b x on x.k=x.k", "ambiguous column name: main.x.k"},
		{"should name an ambiguous column of WHERE", "select a.k from a join b on b.k=a.k where g=1", "ambiguous column name: g"},
		{"should name an ambiguous column of ON", "select a.k from a join b on b.k=a.k and g=1", "ambiguous column name: g"},
		{"should name a missing column of ON", "select a.k from a join b on b.k=a.k and lower(b.nope)=a.v", "no such column: b.nope"},
		{"should name the table of a subquery of WHERE before one of ON", "select x.* from a join b on b.k=a.k and exists (select * from y) where 1=(select k from z)", "no such table: z"},
		{"should not look at a subquery of ON beside one of WHERE", "select x.* from a left join b on b.k=a.k and exists (select * from y) where exists (select * from b)", "no such table: x"},
		{"should name the table of a subquery of ON alone", "select x.* from a join b on b.k=a.k and exists (select * from y) where a.k=1", "no such table: y"},
		{"should name the table of a subquery of the select list before one of ON", "select x.*,exists (select * from z) from a join b on b.k=a.k and exists (select * from y)", "no such table: z"},
		{"should name an aggregate of ON of an aggregate query", "select count(*) from a join b on b.k=a.k and count(*)=1", "misuse of aggregate: count()"},
		{"should name one in a list of ON of a left join", "select count(*) from a left join b on b.k=a.k and 1 in (2,max(a.k)) group by a.k", "misuse of aggregate: max()"},
		{"should name an aggregate of WHERE of an aggregate query", "select count(*) from a join b on b.k=a.k where count(*)=1", "misuse of aggregate: count()"},
		{"should name a misused aggregate of ON", "select a.k from a join b on b.k=a.k and count(*)=1", "misuse of aggregate function count()"},
		{"should name a missing column of a subquery of ON at its place", "select a.k from a join b on b.k=a.k and b.x=(select nope from b)", "no such column: nope"},
		{"should name an ambiguous column of ORDER BY", "select a.v from a join b on b.k=a.k order by a.k, g", "ambiguous column name: g"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, want := d.i.query(tc.q), d.o.runAsWritten(t, tc.q)
			is.Equal(t, "1/1: "+tc.want, want.err)
			is.Equal(t, want.err, got.err)
			is.Equal(t, want.offset, got.offset, "the offset")
		})
	}
}

func TestJoinRecordLength(t *testing.T) {
	d := newDuo(t, 1000, "create table t(k int primary key,v text) strict, without rowid")
	d.run("insert into t values(1,?)", strings.Repeat("x", 800)).ok()
	for _, list := range []string{"a.v,b.v", "a.v,b.k", "a.v,lower(b.v)"} {
		q := "select " + list + " from t a cross join t b on a.k=b.k order by a.v"
		checkJoin(t, d, q, q)
	}
	// The loops deliver both orders, so no record of a sort holds the row of 1,600 bytes. SQLite gives
	// the row from the same loops under the outer key alone or one outer row, and sorts for both keys. That
	// is the plan of SQLite 3.55.0, and another version may choose another.
	const pairs = "select a.v,b.v from t a cross join t b on a.k=b.k"
	for _, tail := range []string{" order by a.k", " where a.k=1 order by a.k,b.k"} {
		checkJoin(t, d, pairs+tail, pairs+tail)
	}
	checkJoin(t, d, pairs+" order by a.k,b.k", pairs+" order by a.k")
	is.Equal(t, "18/18: string or blob too big", d.o.runAsWritten(t, pairs+" order by a.k,b.k").err)
}

// TestJoinDelivery checks which orders the two loops deliver without a sort, by the event, and their
// rows against SQLite in every draw of the directions.
func TestJoinDelivery(t *testing.T) {
	const on = "b.g=a.g"
	for _, tc := range []struct {
		name, index, on, by string
		sorted              bool
	}{
		{"should deliver both keys of an index on the pin", "b(g)", on, "a.k,b.k", false},
		{"should deliver both keys with the inner one descending", "b(g)", on, "a.k,b.k desc", false},
		{"should deliver both keys with the outer one descending", "b(g)", on, "a.k desc,b.k", false},
		{"should deliver both keys descending", "b(g)", on, "a.k desc,b.k desc", false},
		{"should deliver the outer key alone", "b(g)", on, "a.k desc", false},
		{"should deliver both keys of a descending pin", "b(g desc)", on, "a.k,b.k", false},
		{"should deliver both keys of an index that names the inner key", "b(g,k)", on, "a.k,b.k desc", false},
		{"should deliver the key that follows two pins", "b(g,x)", on + " and b.x=7", "a.k,b.k", false},
		{"should deliver both keys of a lookup by the primary key", "b(x)", "b.k=a.g", "a.k,b.k desc", false},
		{"should sort by a key that the index holds descending", "b(g,k desc)", on, "a.k,b.k", true},
		{"should sort descending by a key that the index holds descending", "b(g,k desc)", on, "a.k,b.k desc", true},
		{"should sort by both keys where the outer scan reads an index", "b(g)", on + " and a.g>=1", "a.k,b.k", true},
		{"should sort by the outer key where the outer scan reads an index", "b(g)", on + " and a.g>=1", "a.k", true},
		{"should sort where a column stands between the pin and the key", "b(g,x)", on, "a.k,b.k", true},
		{"should sort by another inner column", "b(g)", on, "a.k,b.x", true},
		{"should sort by another outer column", "b(g)", on, "a.h,b.k", true},
		{"should sort with the inner key first", "b(g)", on, "b.k,a.k", true},
		{"should sort by a column after both keys", "b(g)", on, "a.k,b.k,b.x", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &events{}
			d := &duo{t: t, i: newInstance(t, engine.Options{Logger: slog.New(h)}), o: newOracle(t)}
			for _, src := range []string{
				"create table a(k int primary key,g int,h int) strict, without rowid", "create index ag on a(g)",
				"create table b(k int primary key,g int,x int) strict, without rowid", "create index bi on " + tc.index,
				"insert into a values(1,2,3)", "insert into a values(2,1,1)", "insert into a values(3,2,2)", "insert into a values(4,null,4)",
				"insert into b values(1,2,7)", "insert into b values(2,1,7)", "insert into b values(3,2,3)", "insert into b values(4,2,7)", "insert into b values(5,1,2)",
			} {
				d.run(src).ok()
			}
			for _, draw := range joinDraws {
				d.i.e.SetSeed(draw.seed)
				q := "select a.k,b.k from a join b on " + tc.on + " order by " + tc.by
				oracle := q
				if !strings.Contains(tc.by, "b.k") {
					oracle += ",b.k" + draw.inner
				}
				checkJoin(t, d, q, oracle)
				ev, _ := h.last(t)
				want, direction := "delivered", ""
				if tc.sorted {
					want = "sorted"
				}
				if tc.sorted || !strings.Contains(tc.by, "b.") {
					direction = map[string]string{"": "forward", " desc": "backward"}[draw.inner]
				}
				is.Equal(t, want, ev["statement.order"])
				is.Equal(t, direction, ev["statement.join.direction"])
			}
		})
	}
}

// TestJoinRowsRead has queries whose conditions all serve an access. So they read the rows of the
// outer access and those that they give, and no other.
func TestJoinRowsRead(t *testing.T) {
	h := &events{}
	d := &duo{t: t, i: newInstance(t, engine.Options{Logger: slog.New(h)}), o: newOracle(t)}
	for _, src := range []string{
		"create table a(k int primary key,g int,h int) strict, without rowid",
		"create table b(k int primary key,g int,x int) strict, without rowid",
		"create index bx on b(x)", "create index bg on b(g)",
		"insert into a values(1,2,3)", "insert into a values(2,1,1)", "insert into a values(3,2,2)", "insert into a values(4,null,4)",
		"insert into b values(1,2,7)", "insert into b values(2,1,7)", "insert into b values(3,2,3)", "insert into b values(4,2,7)", "insert into b values(5,null,2)",
	} {
		d.run(src).ok()
	}
	for _, tc := range []struct {
		on    string
		outer int
		index string
	}{
		{"b.k=a.k", 4, ""},
		{"b.k=a.k and a.k=3", 1, ""},
		{"b.k=a.k and a.k>2", 2, ""},
		{"b.g=a.g", 4, "bg"},
		{"b.x=a.h", 4, "bx"},
		{"b.g is null", 4, "bg"},
		{"b.g=a.g and b.k>a.h", 4, "bg"},
		{"b.g=a.g and b.k>=a.h", 4, "bg"},
		{"b.g=a.g and b.k<a.h", 4, "bg"},
		{"b.g=a.g and b.k<=a.h", 4, "bg"},
		{"a.g=b.g and a.k<b.k", 4, "bg"},
		{"b.g=2 and b.k>3 and b.k>1", 4, "bg"},
	} {
		q := "select a.k,b.k from a join b on " + tc.on + " order by a.k,b.k"
		checkJoin(t, d, q, q)
		ev, _ := h.last(t)
		is.Equal(t, tc.index, ev["statement.join.index"], q)
		is.Equal(t, fmt.Sprint(tc.outer+len(d.i.query(q).rows)), ev["statement.rows_read"], q)
	}
}

func TestJoinSortKeys(t *testing.T) {
	d := newDuo(t, 0)
	var names, terms []string
	for _, table := range []string{"a", "b"} {
		var columns []string
		for i := range 499 {
			columns = append(columns, fmt.Sprintf("c%v int", i))
			names = append(names, fmt.Sprintf("%v.c%v", table, i))
		}
		names = append(names, table+".k")
		d.run("create table " + table + "(k int primary key," + strings.Join(columns, ",") + ") strict, without rowid").ok()
		d.run("insert into " + table + "(k,c1) values(1,2)").ok()
		d.run("insert into " + table + "(k,c1) values(2,1)").ok()
	}
	for i, name := range names {
		terms = append(terms, fmt.Sprintf("%v+1 as n%v", name, i))
	}
	aliases := func(n int) string {
		var by []string
		for i := range n {
			by = append(by, fmt.Sprintf("n%v", i))
		}
		return "select " + strings.Join(terms[:n], ",") + " from a join b on b.k=a.k order by " + strings.Join(by, ",")
	}
	columns := func(n int) string {
		return "select a.k from a join b on b.k=a.k order by " + strings.Join(names[:n], ",")
	}
	for name, query := range map[string]func(int) string{"columns": columns, "expressions": aliases} {
		t.Run("should take 999 sort keys that are "+name+" and refuse 1000", func(t *testing.T) {
			checkJoin(t, d, query(999), query(999))
			got := d.i.query(query(1000))
			is.Equal(t, "not supported", got.err)
			is.True(t, strings.Contains(got.message, "more than 999 join sort keys"), got.message)
		})
	}
}

func TestJoinIndexSuffix(t *testing.T) {
	d := joined(t)
	d.run("drop index bg").ok()
	d.run("create index bg on b(g,x desc,k desc)").ok()
	for _, draw := range joinDraws {
		for _, on := range []string{"a.g=b.g", "a.g=b.g and b.x>a.k", "a.g=b.g and b.x=7"} {
			q := "select a.k,b.k from a join b on " + on
			d.i.e.SetSeed(draw.seed)
			inner := "b.x desc,b.k desc"
			if draw.inner != "" {
				inner = "b.x,b.k"
			}
			checkJoin(t, d, q, q+" order by a.k"+draw.outer+","+inner)
			q += " order by a.k,b.k"
			checkJoin(t, d, q, q)
		}
	}
}

func TestJoinDescendingSuffix(t *testing.T) {
	for _, index := range []string{"b(g,k desc)", "b(g,k)", "b(g desc,k desc)"} {
		t.Run("should sort or read by an index on "+index, func(t *testing.T) {
			d := newDuo(t, 0,
				"create table a(k int primary key,g int) strict, without rowid",
				"create table b(k int primary key,g int) strict, without rowid",
				"create index bg on "+index,
				"insert into a values(1,2)", "insert into b values(1,2)", "insert into b values(3,2)")
			for _, draw := range joinDraws {
				for _, by := range []string{"a.k,b.k", "a.k,b.k desc", "a.k desc,b.k", "a.k desc,b.k desc"} {
					d.i.e.SetSeed(draw.seed)
					q := "select a.k,b.k from a join b on b.g=a.g order by " + by
					checkJoin(t, d, q, q)
				}
			}
		})
	}
}

// nested is the left join of a and b in SQLite as the loops of the engine run it, by
// [stmttest.NestedLoops]. The terms of on that serve the engine's lookup come first in on.
func nested(list, outer, inner, on string, where ...string) string {
	return "select " + list + stmttest.NestedLoops([]string{"select * from a order by " + outer, "select * from b order by " + inner}, [][]string{{on}}, where)
}

// before gives the rows that SQLite gives for q before its error.
func (o *oracle) before(t *testing.T, q string, args ...any) []string {
	t.Helper()
	var rows []string
	for n := 1; ; n++ {
		a := o.runAsWritten(t, fmt.Sprint(q, " limit ", n), args...)
		if a.err != "" {
			return rows
		}
		is.Equal(t, n, len(a.rows), q)
		rows = a.rows
	}
}

// checkNested compares q with oracle, a statement of [nested], up to the first error and with it.
func checkNested(t *testing.T, d *duo, q, oracle string, args ...any) {
	t.Helper()
	d.o.plan(t, oracle)
	got, want := d.i.queryValues(q, values(args)), d.o.runAsWritten(t, oracle, args...)
	is.Equal(t, want.err, got.err, q+" "+got.message)
	if want.err != "" {
		is.EqualSlice(t, d.o.before(t, oracle, args...), got.before, q)
		return
	}
	is.Equal(t, want.columns, got.columns, q)
	is.EqualSlice(t, want.rows, got.rows, q)
}

// plan fails the test unless SQLite runs q as a left join of a scan of a and a scan of b.
func (o *oracle) plan(t *testing.T, q string) {
	t.Helper()
	var plan []string
	for _, row := range o.runAsWritten(t, "explain query plan "+q).rows {
		// The columns are the node, its parent, a number, and the text. The scans of a subquery have a parent.
		if node := strings.SplitN(row, ",", 4); node[1] == "0" && strings.HasPrefix(node[3], `"SCAN `) {
			plan = append(plan, node[3])
		}
	}
	is.Equal(t, `"SCAN a" "SCAN b LEFT-JOIN"`, strings.Join(plan, " "), q)
}

func leftJoined(t *testing.T) *duo {
	t.Helper()
	d := newDuo(t, 0,
		"create table a(k int primary key,g int,x int not null,v text) strict, without rowid",
		"create table b(k int primary key,g int,x int not null,v text default 'd') strict, without rowid",
		"create index bg on b(g)",
		"insert into a values(1,1,10,'p')", "insert into a values(2,2,20,null)", "insert into a values(3,3,30,'r')", "insert into a values(4,null,40,'s')", "insert into a values(5,1,50,'t')",
		"insert into b values(1,1,5,'u')", "insert into b values(2,1,200,null)", "insert into b values(3,3,7,'z')", "insert into b values(4,null,9,'n')", "insert into b values(5,77,1,'q')")
	is.Equal(t, "", d.o.runAsWritten(t, "pragma automatic_index=off").err)
	return d
}

func TestLeftJoin(t *testing.T) {
	const pairs = "select a.k,b.k from a left join b on "
	const total = " order by a.k,b.k"
	for _, tc := range []struct{ name, q, rows string }{
		{"should give a row of NULLs where no row matches", pairs + "b.g=a.g" + total, "1,1 1,2 2,null 3,3 4,null 5,1 5,2"},
		{"should take the words of the operator in either order", "select a.k,b.k from a outer left join b on b.k=a.k and b.x>5" + total, "1,null 2,2 3,3 4,4 5,null"},
		{"should give the names and the types of an inner join", "select * from a left join b on b.g=a.g where a.k<3" + total, `1,1,10,"p",1,1,5,"u" 1,1,10,"p",2,1,200,null 2,2,20,null,null,null,null,null`},
		{"should give only NULLs for the star of the right table", "select b.* from a left join b on b.g=a.g where a.k=2", "null,null,null,null"},
		{"should join a table to itself", "select p.k,c.k,c.v from a p left join a as c on c.k=p.g" + " order by p.k,c.k", `1,1,"p" 2,2,null 3,3,"r" 4,null,null 5,1,"p"`},
		{"should keep a left row whose pairs all fail ON", pairs + "b.g=a.g and b.x>100" + total, "1,2 2,null 3,null 4,null 5,2"},
		{"should drop a left row whose pairs all fail WHERE", pairs + "b.g=a.g where b.x>100" + total, "1,2 5,2"},
		{"should keep a left row that a condition of ON on the left table fails", pairs + "a.x>15 and b.g=a.g" + total, "1,null 2,null 3,3 4,null 5,1 5,2"},
		{"should drop a left row that a condition of WHERE on the left table fails", pairs + "b.g=a.g where a.x>15" + total, "2,null 3,3 4,null 5,1 5,2"},
		{"should give the left rows without a match", pairs + "b.g=a.g where b.k is null" + total, "2,null 4,null"},
		{"should give them by a column that is NOT NULL", pairs + "b.g=a.g where b.x is null" + total, "2,null 4,null"},
		{"should give a matched row whose own value is NULL", pairs + "b.g=a.g where b.v is null" + total, "1,2 2,null 4,null 5,2"},
		{"should not give the row of NULLs after a match that WHERE fails", pairs + "b.g=a.g where b.k is null and a.k=1" + total, ""},
		{"should give the row of NULLs for each kind of WHERE that takes it", pairs + "b.g=a.g and b.x<100 where b.k is null and a.k>1" + total, "2,null 4,null"},
		{"should filter by a comparison of both tables in WHERE", pairs + "b.g=a.g where b.x<a.x" + total, "1,1 3,3 5,1"},
		{"should keep the matches that are not NULL", pairs + "b.g=a.g where b.k is not null" + total, "1,1 1,2 3,3 5,1 5,2"},
		{"should filter by the key after the lookup by an index", pairs + "b.g=a.g where b.k=a.k" + total, "1,1 3,3"},
		{"should filter by NOT IN, which NULL fails", pairs + "b.g=a.g where b.x not in (5,a.x)" + total, "1,2 3,3 5,2"},
		{"should not match a NULL of the left table with a NULL of the right table", "select a.k,b.k from a left join b on b.g=a.g where a.g is null" + total, "4,null"},
		{"should match NULL by IS NULL", pairs + "b.g is null and a.k>3" + total, "1,null 2,null 3,null 4,4 5,4"},
		{"should give no match for a constant NULL", pairs + "b.k=null" + total, "1,null 2,null 3,null 4,null 5,null"},
		{"should give no match for a NULL bound", pairs + "b.g=a.g and b.k>null" + total, "1,null 2,null 3,null 4,null 5,null"},
		{"should give no match for a NULL left value beside the lookup", pairs + "b.k=a.k and b.g=a.g" + total, "1,1 2,null 3,3 4,null 5,null"},
		{"should give no match for a constant that no row has", pairs + "b.k=9" + total, "1,null 2,null 3,null 4,null 5,null"},
		{"should give every match of a constant", pairs + "b.g=1 and a.k<3" + total, "1,1 1,2 2,1 2,2 3,null 4,null 5,null"},
		{"should give no match for an EXISTS of ON that finds nothing", pairs + "b.g=a.g and exists (select * from b where x=0)" + total, "1,null 2,null 3,null 4,null 5,null"},
		{"should give no row for an EXISTS of WHERE that finds nothing", pairs + "b.g=a.g where exists (select * from b where x=0)" + total, ""},
		{"should look up by a scalar subquery of ON", pairs + "b.k=(select max(k) from a where k<3)" + total, "1,2 2,2 3,2 4,2 5,2"},
		{"should give no match for a scalar subquery of ON that is NULL", pairs + "b.k=(select max(k) from a where k>9)" + total, "1,null 2,null 3,null 4,null 5,null"},
		{"should test IS NOT NULL of the left table in ON on each pair", pairs + "b.k=a.k and a.v is not null" + total, "1,1 2,null 3,3 4,4 5,5"},
		{"should compute the result columns of the row of NULLs", "select a.k,b.x+1,-b.x,b.x is null,hex(b.v),lower(b.v),b.v||'!',b.x=1,b.x/2,b.x in (1,2) from a left join b on b.g=a.g where a.k=2", `2,null,null,1,"",null,null,null,null,null`},
		{"should call every function on the row of NULLs", "select hex(b.v),lower(b.v),strftime(b.v,'now'),b.v||a.v,-b.x*2-1 from a left join b on b.k=9 where hex(b.v)='' and a.k=1", `"",null,null,null,null`},
		{"should put the row of NULLs first ascending", pairs + "b.g=a.g order by b.k,a.k", "2,null 4,null 1,1 5,1 1,2 5,2 3,3"},
		{"should put the row of NULLs last descending", pairs + "b.g=a.g order by b.k desc,a.k", "3,3 1,2 5,2 1,1 5,1 2,null 4,null"},
		{"should sort real NULLs and rows of NULLs alike", "select a.k,b.k,b.v from a left join b on b.g=a.g order by b.v desc,a.k,b.k", `3,3,"z" 1,1,"u" 5,1,"u" 1,2,null 2,null,null 4,null,null 5,2,null`},
		{"should count a row of NULLs under LIMIT", pairs + "b.g=a.g" + total + " limit 3", "1,1 1,2 2,null"},
		{"should give rows of NULLs alone under LIMIT", pairs + "b.g=a.g order by b.k,a.k limit 1", "2,null"},
		{"should drop rows of NULLs under LIMIT", pairs + "b.g=a.g order by b.k desc,a.k limit 5", "3,3 1,2 5,2 1,1 5,1"},
		{"should give nothing for LIMIT 0", pairs + "b.g=a.g" + total + " limit 0", ""},
		{"should read the loops backward for a descending order", pairs + "b.g=a.g order by a.k desc,b.k desc", "5,2 5,1 4,null 3,3 2,null 1,2 1,1"},
		{"should count rows and values", "select count(*),count(b.k),count(b.v),sum(b.x),avg(b.x),min(b.x),max(b.v),count(a.k) from a left join b on b.g=a.g", `7,5,3,417,real 83.4,5,"z",7`},
		{"should aggregate a row of NULLs alone", "select count(*),count(b.k),sum(b.x),avg(b.x),min(b.x),max(b.v) from a left join b on b.g=a.g where a.k=2", "1,0,null,null,null,null"},
		{"should aggregate no row", "select count(*),count(b.k),sum(b.x) from a left join b on b.g=a.g where a.k>9", "0,0,null"},
		{"should aggregate for each left row", "select a.k,count(*),count(b.x),sum(b.x) from a left join b on b.g=a.g group by a.k order by a.k", "1,2,2,205 2,1,0,null 3,1,1,7 4,1,0,null 5,2,2,205"},
		{"should group rows of NULLs with real NULLs", "select b.v,count(*),count(b.k) from a left join b on b.g=a.g group by b.v order by b.v", `null,4,2 "u",2,2 "z",1,1`},
		{"should put the group of NULL last descending", "select b.g,count(*) from a left join b on b.g=a.g group by b.g order by b.g desc", "3,1 1,4 null,2"},
		{"should test HAVING on a group of NULL", "select b.g,count(b.k) as n from a left join b on b.g=a.g group by b.g having count(b.k)=0 order by n,b.g", "null,0"},
		{"should group by an expression of the right table", "select b.x+1 as n,count(*) from a left join b on b.g=a.g group by b.x+1 order by n limit 2", "null,2 6,2"},
		{"should rank groups by an aggregate that is NULL", "select a.k from a left join b on b.g=a.g group by a.k order by sum(b.x),a.k limit 3", "2 4 3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := leftJoined(t)
			for _, draw := range joinDraws {
				d.i.e.SetSeed(draw.seed)
				checkJoin(t, d, tc.q, tc.q)
				is.Equal(t, tc.rows, strings.Join(d.i.query(tc.q).rows, " "))
			}
		})
	}
}

func TestLeftJoinNames(t *testing.T) {
	d := joined(t)
	for _, q := range []string{
		"select * from a left join b on b.k=a.k order by k",
		"select x.*,y.*,v,x from a x left join b as y on x.k=y.k order by x.k,y.k",
		"select k from a left join b on b.k=a.k",
		"select a.k from a left join b on missing=1 where nope=1",
		"select a.k from a left join b on missing=1",
		"select a.k from a left join b on b.k=a.k and b.v=1",
		"select a.k from a left join b on b.k=a.k where b.v is null",
		"select a.k from a left join a on a.k=a.k",
		"select a.k from a left join nope on a.k=nope.k",
		"select a.k from nope left join b on b.k=nope.k",
		"select a.k,b.k from a left join b on b.k=a.k order by k",
		"select count(*) from a left join b on b.k=a.k and count(*)=1",
	} {
		checkJoin(t, d, q, q)
	}
}

func TestLeftJoinOrder(t *testing.T) {
	d := leftJoined(t)
	d.run("create index ag on a(g)").ok()
	for _, draw := range joinDraws {
		for _, tc := range []struct{ on, where, outer string }{
			{"b.g=a.g", "", "a.k"},
			{"b.k=a.k", "", "a.k"},
			{"a.k=b.k", " where b.v is null", "a.k"},
			{"b.g=a.g", " where a.g>=1", "a.g" + draw.outer + ",a.k"},
			{"b.g=a.g and a.g>=2", "", "a.k"},
			{"b.g=a.g and b.k>a.k", "", "a.k"},
			{"b.g=a.g and b.k>1", " where b.k is null", "a.k"},
			{"b.g=a.g", " where b.x>5", "a.k"},
			{"b.g is null", " where a.k>1", "a.k"},
			{"b.g=1", " where a.k=1", "a.k"},
		} {
			q := "select a.k,b.k,a.v,b.x from a left join b on " + tc.on + tc.where
			d.i.e.SetSeed(draw.seed)
			checkJoin(t, d, q, q+" order by "+tc.outer+draw.outer+",b.k"+draw.inner)
		}
		for _, order := range []string{"a.k", "a.k desc", "b.g", "b.g desc", "b.v", "b.x", "b.k desc", "a.g,b.g", "n", "n desc"} {
			q := "select a.k,b.k,b.x+a.x as n from a left join b on b.g=a.g order by " + order
			d.i.e.SetSeed(draw.seed)
			checkJoin(t, d, q, q+",a.k"+draw.outer+",b.k"+draw.inner)
		}
	}
}

// TestLeftJoinSums has sums that overflow in one order of the rows and not in another.
func TestLeftJoinSums(t *testing.T) {
	d := leftJoined(t)
	d.run("update b set x=9223372036854775807 where k=1").ok()
	d.run("update b set x=1 where k=2").ok()
	d.run("insert into b values(6,1,-1,null)").ok()
	for _, by := range []string{"a.k,b.k", "a.k,b.k desc"} {
		q := "select sum(b.x) from (select b.x from a left join b on b.g=a.g where a.k<3 order by " + by + " limit -1) b"
		is.Equal(t, by == "a.k,b.k", d.o.runAsWritten(t, q).err != "", q)
	}
	for _, draw := range joinDraws {
		for _, list := range []string{"sum(b.x)", "avg(b.x)", "count(b.x)"} {
			for _, where := range []string{"a.k<3", "a.k>1", "a.k=2", "a.k<3 and b.k is null"} {
				d.i.e.SetSeed(draw.seed)
				const from = " from a left join b on b.g=a.g where "
				checkJoin(t, d, "select "+list+from+where, "select "+list+" from (select b.x"+from+where+" order by a.k,b.k limit -1) b")
			}
		}
	}
}

// leftFailing has texts that hex() makes too long: a.v for the keys 2, 4, and 5, and b.v for the key 2.
func leftFailing(t *testing.T) *duo {
	t.Helper()
	d := newDuo(t, 1000,
		"create table a(k int primary key,g int,v text) strict, without rowid",
		"create table b(k int primary key,g int,v text) strict, without rowid", "create index bg on b(g)",
		"insert into a values(1,1,'ok')", "insert into a values(2,2,null)", "insert into a values(3,3,'ok')", "insert into a values(4,3,'ok')", "insert into a values(5,null,'ok')",
		"insert into b values(1,1,'ok')", "insert into b values(2,1,null)", "insert into b values(3,3,'ok')", "insert into b values(4,3,'ok')")
	is.Equal(t, "", d.o.runAsWritten(t, "pragma automatic_index=off").err)
	long := strings.Repeat("x", 700)
	d.run("update a set v=? where k=2", long).ok()
	d.run("update a set v=? where k=5", long).ok()
	d.run("update a set v=? where k=4", long).ok()
	d.run("update b set v=? where k=2", long).ok()
	return d
}

func TestLeftJoinErrors(t *testing.T) {
	d := leftFailing(t)
	const failA, failB = "hex(a.v)<>'x'", "hex(b.v)<>'x'"
	for _, tc := range []struct {
		name, list, on string
		where          []string
	}{
		{"should test ON on the left table for a pair alone", "a.k,b.k", "b.g=a.g and " + failA, nil},
		{"should give rows where only rows without a pair would fail", "a.k,b.k", "b.g=a.g and " + failA, []string{"a.k<4"}},
		{"should test WHERE on the left table for each left row", "a.k,b.k", "b.g=a.g", []string{failA}},
		{"should guard the pairs by WHERE on the left table", "a.k,b.k", "b.g=a.g and " + failA, []string{"a.k<>4"}},
		{"should fail in ON for a pair", "a.k,b.k", "b.g=a.g and " + failB, nil},
		{"should guard ON by ON before it", "a.k,b.k", "b.g=a.g and b.k<>2 and " + failB, nil},
		{"should not guard ON by ON after it", "a.k,b.k", "b.g=a.g and " + failB + " and b.k<>2", nil},
		{"should guard WHERE by ON", "a.k,b.k", "b.g=a.g and b.k<>2", []string{failB}},
		{"should not guard ON by WHERE", "a.k,b.k", "b.g=a.g and " + failB, []string{"b.k<>2"}},
		{"should not guard ON by a WHERE that NULL passes", "a.k,b.k", "b.g=a.g and " + failB, []string{"b.k is null"}},
		{"should guard WHERE by WHERE before it", "a.k,b.k", "b.g=a.g", []string{"b.k<>2", failB}},
		{"should not guard WHERE by WHERE after it", "a.k,b.k", "b.g=a.g", []string{failB, "b.k<>2"}},
		{"should fail in WHERE for a value of the left table beside a row of NULLs", "a.k,b.k", "b.g=a.g and b.k<>2", []string{"hex(b.v)||hex(a.v)<>'x'"}},
		{"should fail in WHERE for the row of NULLs of pairs that ON fails", "a.k,b.k", "b.g=a.g and b.k<0", []string{"hex(b.v)||hex(a.v)<>'x'"}},
		{"should fail in the select list of a pair", "a.k,hex(b.v)", "b.g=a.g", nil},
		{"should fail in the select list for a value of the left table beside a row of NULLs", "a.k,b.k,hex(a.v)", "b.g=a.g and b.k<>2", nil},
		{"should not compute the select list of a pair that ON fails", "a.k,hex(b.v)", "b.g=a.g and b.k<>2", nil},
		{"should not compute the select list of a pair that WHERE fails", "a.k,hex(b.v)", "b.g=a.g", []string{"b.k<>2"}},
		{"should fail in ON of a lookup by the key", "a.k,b.k", "b.k=a.k and " + failA, nil},
		{"should fail in ON for a row of a constant lookup", "a.k,b.k", "b.g=1 and a.k>2 and " + failB, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := "select " + tc.list + " from a left join b on " + tc.on
			if tc.where != nil {
				q += " where " + strings.Join(tc.where, " and ")
			}
			for _, draw := range joinDraws {
				d.i.e.SetSeed(draw.seed)
				checkNested(t, d, q, nested(tc.list, "k"+draw.outer, "k"+draw.inner, tc.on, tc.where...))
			}
			for _, list := range []string{"count(*)", "count(hex(b.v))", "count(hex(a.v))"} {
				q := "select " + list + q[len("select "+tc.list):]
				checkNested(t, d, q, nested(list, "k", "k", tc.on, tc.where...))
			}
		})
	}

	t.Run("should place the engine's own errors by the same rule", func(t *testing.T) {
		for _, tc := range []struct{ q, before string }{
			{"select a.k,b.k from a left join b on b.g=a.g and 1/(a.k-2)<>9 order by a.k,b.k", "1,1 1,2 2,null 3,3 3,4 4,3 4,4 5,null"},
			{"select a.k,b.k from a left join b on b.g=a.g and b.k<9 where 1/(a.k-2)<>9 order by a.k,b.k", "1,1 1,2 fails"},
			{"select a.k,b.k from a left join b on b.g=a.g and 1/(b.k-3)<>9 order by a.k,b.k", "1,1 1,2 2,null fails"},
			{"select a.k,b.k from a left join b on b.g=a.g where b.k is null and 1/(b.k-3)<>9 order by a.k,b.k", ""},
			{"select a.k,b.k from a left join b on b.g=a.g where 1/(b.k-3)<>9 order by a.k,b.k", "1,1 1,2 fails"},
			{"select a.k,b.k from a left join b on b.g=a.g where b.k is null and b.k<>1/(a.k-5) order by a.k,b.k", "fails"},
			{"select a.k,b.k/(a.k-2) from a left join b on b.g=a.g and b.k>2 order by a.k,b.k", "1,null 2,null 3,3 3,4 4,1 4,2 5,null"},
			{"select a.k,b.k is null,1/(a.k-2) from a left join b on b.g=a.g and b.k>2 order by a.k,b.k", "1,1,-1 fails"},
		} {
			got := d.i.query(tc.q)
			rows := strings.Join(got.rows, " ")
			if got.err != "" {
				is.True(t, got.eval != nil && errors.Is(got.eval, expr.ErrDivisionByZero), tc.q+got.message)
				rows = strings.TrimSpace(strings.Join(got.before, " ") + " fails")
			}
			is.Equal(t, tc.before, rows, tc.q)
		}
	})

	// SQLite gives one byte for randomblob(null), which the engine refuses for every NULL.
	t.Run("should fail for the length NULL of randomblob on the row of NULLs", func(t *testing.T) {
		for q, before := range map[string]string{
			"select a.k,hex(randomblob(b.k)) is null from a left join b on b.k=a.k and b.k<3 order by a.k,b.k":        "1,0 2,0",
			"select a.k,b.k from a left join b on b.k=a.k and b.k<3 where hex(randomblob(b.k))<>'x' order by a.k,b.k": "1,1 2,2",
			"select a.k,b.k from a left join b on b.k=a.k and b.k<3 and hex(randomblob(b.k))='x' order by a.k,b.k":    "1,null 2,null 3,null 4,null 5,null",
		} {
			got := d.i.query(q)
			is.Equal(t, strings.HasPrefix(before, "1,null"), got.err == "", q+got.message)
			is.Equal(t, before, strings.Join(append(got.before, got.rows...), " "), q)
		}
	})

	t.Run("should compute a constant of ON before any row", func(t *testing.T) {
		for _, on := range []string{"b.g=a.g and a.k<1/(1-1)", "b.g=a.g and b.k=1/(1-1)"} {
			got := d.i.query("select a.k from a left join b on " + on + " where a.k>9")
			is.True(t, got.eval != nil && errors.Is(got.eval, expr.ErrDivisionByZero), on+got.message)
		}
	})
}

// TestLeftJoinValues has conditions between values. One in ON decides which pairs match, so it leaves
// every left row, and one in WHERE leaves all rows or none.
func TestLeftJoinValues(t *testing.T) {
	conditions := []struct {
		src  string
		args []any
		// holds reports whether the condition is true, and not false or NULL.
		holds bool
	}{
		{"1=1", nil, true}, {"1=0", nil, false}, {"null=1", nil, false}, {"1+1>3", nil, false}, {"'a'||'b'='ab'", nil, true},
		{"?=1", []any{int64(1)}, true}, {"?=1", []any{int64(2)}, false}, {"?=1", []any{nil}, false}, {"1<>?", []any{nil}, false},
		{"?='x'", []any{"x"}, true}, {"lower(?)='x'", []any{"Y"}, false}, {"?>x'01'", []any{[]byte{2}}, true}, {"?<1.5", []any{2.5}, false},
		{"? is null", []any{nil}, true}, {"? is null", []any{int64(1)}, false}, {"? is not null", []any{""}, true}, {"? is not null", []any{nil}, false},
		{"? in (1,2)", []any{int64(2)}, true}, {"? in (1,null)", []any{int64(3)}, false}, {"3 not in (1,?)", []any{int64(3)}, false}, {"3 not in (1,2)", nil, true},
		{"(select count(*) from b)>0", nil, true}, {"0=(select count(*) from b)", nil, false}, {"(select x from b where k=99)=1", nil, false},
		{"(select x from b where k=99) is null", nil, true}, {"(select max(k) from a)=(select max(k) from b)", nil, true}, {"(select min(k) from b) in (5,?)", []any{int64(7)}, false},
		{"randomblob(1)<>x''", nil, true}, {"x''=randomblob(1)", nil, false}, {"x'' in (randomblob(1))", nil, false}, {"randomblob(1)=?", []any{nil}, false},
		{"exists (select * from b where 1=0)", nil, false}, {"exists (select * from b where ?=1)", []any{int64(1)}, true},
	}
	d := leftJoined(t)
	lists := []struct{ list, tail string }{
		{"a.k,b.k", " order by a.k,b.k"},
		{"a.k,b.k,b.v,b.x+1", " order by b.k desc,a.k limit 3"},
		{"count(*),count(b.x),sum(b.x),max(b.v),min(a.k)", ""},
		{"a.k,count(*),count(b.k)", " group by a.k order by a.k"},
		{"b.g,count(*),count(b.x)", " group by b.g having count(*)>0 order by b.g desc"},
	}
	for _, c := range conditions {
		t.Run(fmt.Sprint("should give SQLite's rows for ", c.src, " with ", c.args), func(t *testing.T) {
			for _, l := range lists {
				for _, draw := range joinDraws {
					check := func(q, other string) {
						t.Helper()
						d.i.e.SetSeed(draw.seed)
						checkJoin(t, d, q, q, c.args...)
						is.EqualSlice(t, d.o.runAsWritten(t, other).rows, d.o.runAsWritten(t, q, c.args...).rows, q)
					}
					query := func(on, where string) string {
						return "select " + l.list + " from a left join b on " + on + where + l.tail
					}
					// One that is not true leaves the row of NULLs of every left row, as a lookup of nothing does.
					for on, other := range map[string]string{
						"b.g=a.g and %v":           "b.g=a.g",
						"%v and b.g=a.g":           "b.g=a.g",
						"b.g=a.g and %v and b.x>5": "b.g=a.g and b.x>5",
						"a.x>15 and %v and b.k=2":  "a.x>15 and b.k=2",
					} {
						for _, where := range []string{"", " where a.k>1", " where b.k is null"} {
							if !c.holds {
								other = "b.k=99"
							}
							check(query(fmt.Sprintf(on, c.src), where), query(other, where))
						}
					}
					for where, other := range map[string]string{
						" where %v":                             "",
						" where %v and b.k is null":             " where b.k is null",
						" where a.x>15 and %v and b.x in (5,7)": " where a.x>15 and b.x in (5,7)",
					} {
						if !c.holds {
							other = " where a.k=99"
						}
						check(query("b.g=a.g", fmt.Sprintf(where, c.src)), query("b.g=a.g", other))
					}
				}
			}
		})
	}
}

// TestLeftJoinValueErrors pins where a condition between values stands among those that can fail.
func TestLeftJoinValueErrors(t *testing.T) {
	d := leftFailing(t)
	const failA, failB = "hex(a.v)<>'x'", "hex(b.v)<>'x'"
	for _, tc := range []struct {
		name, list, on string
		where          []string
		args           []any
		fails          bool
	}{
		{"should not test ON after a false constant", "a.k,b.k", "b.g=a.g and 1=0 and " + failB, nil, nil, false},
		{"should not test ON after a NULL", "a.k,b.k", "b.g=a.g and null=1 and " + failB, nil, nil, false},
		{"should not test ON after a false argument", "a.k,b.k", "b.g=a.g and ?=1 and " + failB, nil, []any{int64(0)}, false},
		{"should not test ON after a subquery that is NULL", "a.k,b.k", "b.g=a.g and (select k from b where k=99)=1 and " + failB, nil, nil, false},
		{"should test ON before a false constant on each pair", "a.k,b.k", "b.g=a.g and " + failB + " and 1=0", nil, nil, true},
		{"should test ON before a NULL on each pair", "a.k,b.k", "b.g=a.g and " + failB + " and null=1", nil, nil, true},
		{"should test ON before a false argument on each pair", "a.k,b.k", "b.g=a.g and " + failB + " and ?=1", nil, []any{int64(0)}, true},
		{"should test ON before a test for NULL that is false", "a.k,b.k", "b.g=a.g and " + failB + " and ? is null", nil, []any{int64(0)}, true},
		{"should test ON before an IN that is false", "a.k,b.k", "b.g=a.g and " + failB + " and ? in (1,2)", nil, []any{int64(0)}, true},
		{"should test ON before a false subquery on each pair", "a.k,b.k", "b.g=a.g and " + failB + " and (select count(*) from b)=0", nil, nil, true},
		{"should test ON on the left table before a false constant", "a.k,b.k", "b.g=a.g and " + failA + " and 1=0", nil, nil, true},
		{"should test ON after a true constant", "a.k,b.k", "1=1 and b.g=a.g and " + failB, nil, nil, true},
		{"should not test ON before a false constant without a pair", "a.k,b.k", "b.k=99 and " + failA + " and 1=0", nil, nil, false},
		{"should compute the select list of the rows of NULLs under a false constant", "a.k,b.k,hex(a.v)", "b.g=a.g and 1=0", nil, nil, true},
		{"should compute no right value of the select list under a false constant", "a.k,hex(b.v)", "b.g=a.g and 1=0", nil, nil, false},
		{"should test WHERE on the row of NULLs under a false constant", "a.k,b.k", "b.g=a.g and 1=0", []string{"hex(b.v)||hex(a.v)<>'x'"}, nil, true},
		{"should test WHERE on the left table under a false constant", "a.k,b.k", "b.g=a.g and 1=0", []string{failA}, nil, true},
		{"should test no right value of WHERE under a false constant", "a.k,b.k", "b.g=a.g and ?=1", []string{failB}, []any{nil}, false},
		{"should fail in randomblob for a pair alone", "a.k,b.k", "b.g=a.g and randomblob(1001)=x''", nil, nil, true},
		{"should not call randomblob after a false constant", "a.k,b.k", "b.g=a.g and 1=0 and randomblob(1001)=x''", nil, nil, false},
		{"should call randomblob before a false constant", "a.k,b.k", "b.g=a.g and randomblob(1001)=x'' and 1=0", nil, nil, true},
		{"should not call randomblob without a pair", "a.k,b.k", "b.k=99 and randomblob(1001)=x''", nil, nil, false},
		{"should test nothing of ON under a false constant of WHERE", "a.k,b.k", "b.g=a.g and " + failB, []string{"1=0"}, nil, false},
		{"should test nothing of WHERE under a false constant of WHERE", "a.k,b.k", "b.g=a.g", []string{failA, "?=1"}, []any{int64(0)}, false},
		{"should test nothing of ON under a false subquery of WHERE", "a.k,b.k", "b.g=a.g and " + failB, []string{"(select count(*) from b)=0"}, nil, false},
		{"should test WHERE on the left table before a false subquery of WHERE", "a.k,b.k", "b.g=a.g", []string{failA, "(select count(*) from b)=0"}, nil, true},
		{"should not test WHERE on the left table after a false subquery of WHERE", "a.k,b.k", "b.g=a.g", []string{"(select count(*) from b)=0", failA}, nil, false},
		{"should test a false subquery of WHERE before WHERE on the right table", "a.k,b.k", "b.g=a.g", []string{failB, "(select count(*) from b)=0"}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := "select " + tc.list + " from a left join b on " + tc.on
			if tc.where != nil {
				q += " where " + strings.Join(tc.where, " and ")
			}
			for _, draw := range joinDraws {
				d.i.e.SetSeed(draw.seed)
				checkNested(t, d, q, nested(tc.list, "k"+draw.outer, "k"+draw.inner, tc.on, tc.where...), tc.args...)
				is.Equal(t, tc.fails, d.i.queryValues(q, values(tc.args)).err == tooBig, q)
			}
		})
	}

	t.Run("should fail for a condition before a false constant where SQLite, by its index, tests the constant first", func(t *testing.T) {
		q := "select a.k,b.k from a left join b on b.g=a.g and " + failB + " and 1=0"
		is.Equal(t, tooBig, d.i.query(q).err)
		is.Equal(t, "", d.o.runAsWritten(t, q).err)
	})

	t.Run("should compute a subquery of ON once for all pairs, and randomblob of ON for each", func(t *testing.T) {
		for _, tc := range []struct {
			on    string
			draws int
		}{
			{"b.g=a.g and (select k from b where k=1 and randomblob(4)<>x'')=1", 1},
			{"b.k=99 and (select k from b where k=1 and randomblob(4)<>x'')=1", 1},
			// Rows 1, 3, and 4 of a have two pairs each.
			{"b.g=a.g and randomblob(4)<>x''", 6},
			{"b.g=a.g and randomblob(4)<>x'' and 1=0", 6},
			{"b.g=a.g and 1=0 and randomblob(4)<>x''", 0},
			{"b.k=99 and randomblob(4)<>x''", 0},
		} {
			before, _ := d.i.random.drawn()
			q := "select a.k,b.k from a left join b on " + tc.on + " order by a.k,b.k"
			is.Equal(t, "", d.i.query(q).err, q)
			after, _ := d.i.random.drawn()
			is.Equal(t, tc.draws, after-before, q)
		}
	})

	t.Run("should compute every constant and every subquery of ON before any row", func(t *testing.T) {
		long := strings.Repeat("y", 600)
		for _, tc := range []struct {
			on   string
			args []any
			err  string
		}{
			{"b.k=a.k and 1=0 and 1/?=1", []any{int64(0)}, evaluationError},
			{"b.k=a.k and 1=0 and ?||?=''", []any{long, long}, tooBig},
			{"b.k=a.k and 1=0 and (select k from b)=1", nil, evaluationError},
			{"b.k=a.k and 1=0 and (select max(hex(v)) from b) is null", nil, tooBig},
		} {
			for _, where := range []string{"", " where a.k>99"} {
				if got := d.i.queryValues("select a.k from a left join b on "+tc.on+where, values(tc.args)); got.err != tc.err {
					t.Errorf("%v%v: got %v %v", tc.on, where, got, got.message)
				}
			}
		}
	})
}

// TestLeftJoinValueLookup pins that a condition between values in ON leaves the right table to be read,
// since the conditions of ON before it can fail. One in WHERE that is not true reads nothing, unless it
// has a subquery and a condition before it computes a value of the left row.
func TestLeftJoinValueLookup(t *testing.T) {
	h := &events{}
	d := &duo{t: t, i: newInstance(t, engine.Options{Logger: slog.New(h)}), o: newOracle(t)}
	for _, src := range []string{
		"create table a(k int primary key,g int) strict, without rowid",
		"create table b(k int primary key,g int) strict, without rowid", "create index bg on b(g)",
		"insert into a values(1,1)", "insert into a values(2,2)", "insert into a values(3,null)",
		"insert into b values(1,1)", "insert into b values(2,1)",
	} {
		d.run(src).ok()
	}
	for _, tc := range []struct {
		name, on, where, access  string
		args                     []any
		read, lookups, unmatched int
	}{
		{"should read under a true constant", "b.g=a.g and 1=1", "", "full_scan", nil, 3 + 2, 2, 2},
		{"should read under a false constant", "b.g=a.g and 1=0", "", "full_scan", nil, 3 + 2, 2, 3},
		{"should read under a false constant that comes first", "1=0 and b.g=a.g", "", "full_scan", nil, 3 + 2, 2, 3},
		{"should read under a NULL", "b.g=a.g and ?=1", "", "full_scan", []any{nil}, 3 + 2, 2, 3},
		{"should read under a false subquery", "b.g=a.g and (select count(*) from b where k=99)=1", "", "full_scan", nil, 3 + 2, 2, 3},
		{"should read under a true subquery", "b.g=a.g and (select count(*) from b)=2", "", "full_scan", nil, 3 + 2 + 2, 2, 2},
		{"should read nothing for a false constant in WHERE", "b.g=a.g", " where 1=0", "none", nil, 0, 0, 0},
		{"should read nothing for a NULL in WHERE", "b.g=a.g", " where b.k is null and ?=1", "none", []any{nil}, 0, 0, 0},
		{"should read the left table for a computed condition before a false subquery in WHERE", "b.g=a.g", " where a.k+1>0 and (select count(*) from b where k=99)=1", "full_scan", nil, 3, 0, 0},
		{"should read nothing for a false subquery in WHERE", "b.g=a.g", " where (select count(*) from b where k=99)=1", "none", nil, 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := "select a.k,b.k from a left join b on " + tc.on + tc.where + " order by a.k,b.k"
			checkJoin(t, d, q, q, tc.args...)
			ev, _ := h.last(t)
			for k, v := range map[string]string{
				"statement.access": tc.access, "statement.join.kind": "left", "statement.rows_read": fmt.Sprint(tc.read),
				"statement.join.lookups": fmt.Sprint(tc.lookups), "statement.join.unmatched": fmt.Sprint(tc.unmatched),
			} {
				is.Equal(t, v, ev[k], k)
			}
		})
	}
}

// TestLeftJoinLookup checks that WHERE neither supplies nor narrows the lookup, by the rows read.
func TestLeftJoinLookup(t *testing.T) {
	h := &events{}
	d := &duo{t: t, i: newInstance(t, engine.Options{Logger: slog.New(h)}), o: newOracle(t)}
	for _, src := range []string{
		"create table a(k int primary key,g int) strict, without rowid",
		"create table b(k int primary key,g int,x int) strict, without rowid",
		"create index bg on b(g)", "create index bx on b(x)",
		"insert into a values(1,1)", "insert into a values(2,2)", "insert into a values(3,null)", "insert into a values(4,1)",
		"insert into b values(1,1,1)", "insert into b values(2,1,2)", "insert into b values(3,1,3)", "insert into b values(4,null,4)",
	} {
		d.run(src).ok()
	}
	for _, tc := range []struct {
		name, on, where, access, index string
		read, lookups, unmatched       int
	}{
		{"should skip the lookup for a NULL", "b.g=a.g", "", "index", "bg", 4 + 6, 3, 2},
		{"should read a range of ON", "b.g=a.g and b.k>1", "", "index", "bg", 4 + 4, 3, 2},
		{"should not read a range of WHERE", "b.g=a.g", " where b.k>1", "index", "bg", 4 + 6, 3, 2},
		{"should not look up by a key that WHERE pins", "b.g=a.g", " where b.k=a.k", "index", "bg", 4 + 6, 3, 2},
		{"should not pin the outer access by ON", "b.g=a.g and a.k=1", "", "index", "bg", 4 + 6, 3, 3},
		{"should pin the outer access by WHERE", "b.g=a.g", " where a.k=1", "index", "bg", 1 + 3, 1, 0},
		{"should count a left row whose pairs all fail ON", "b.k=a.k and b.x>1", "", "primary_key", "", 4 + 4, 4, 1},
		{"should not count a left row whose pairs fail WHERE", "b.k=a.k", " where b.x>9", "primary_key", "", 4 + 4, 4, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := "select a.k,b.k from a left join b on " + tc.on + tc.where + " order by a.k,b.k"
			checkJoin(t, d, q, q)
			ev, _ := h.last(t)
			for k, v := range map[string]string{
				"statement.join.kind": "left", "statement.join.access": tc.access, "statement.join.index": tc.index,
				"statement.rows_read": fmt.Sprint(tc.read), "statement.join.lookups": fmt.Sprint(tc.lookups), "statement.join.unmatched": fmt.Sprint(tc.unmatched),
			} {
				is.Equal(t, v, ev[k], k)
			}
		})
	}
	is.Equal(t, "", d.i.query("select a.k from a join b on b.g=a.g").err)
	ev, _ := h.last(t)
	is.Equal(t, "inner", ev["statement.join.kind"])
	_, ok := ev["statement.join.unmatched"]
	is.True(t, !ok)
}

// TestLeftJoinAdvice follows the advice of each refusal, as [TestJoinAdvice] does.
func TestLeftJoinAdvice(t *testing.T) {
	const (
		index = "; create an index on b(x)"
		pin   = "; pin the first column of a key or index by equality in ON with a column of the left table or a constant"
		plain = "; an expression of the left row cannot supply the key; compare b.k with a column of the left table alone or a constant"
		where = "; WHERE does not find rows of the right table; move the equality on b.k into ON, where it decides which rows match, or write JOIN for the same rows"
	)
	for _, tc := range []struct {
		name, on, where, advice string
		// follow are the rests of the statement after "a" that the advice leads to without an index.
		follow []string
		// same is the one among follow that gives the rows of the refused statement.
		same string
	}{
		{"should suggest an index and not the other order of the tables", "b.x=a.k", "", index, nil, ""},
		{"should suggest an index for a constant", "b.x=5", "", index, nil, ""},
		{"should suggest an index for a test for NULL", "b.x is null", "", index, nil, ""},
		{"should suggest a pin for a range", "b.k>a.k", "", pin, []string{"left join b on b.k>a.k and b.k=a.g"}, ""},
		{"should suggest a pin for a condition on the left table", "a.k=1", "", pin, []string{"left join b on a.k=1 and b.k=a.k"}, ""},
		{"should suggest a pin where WHERE has an equality without a key", "b.y>0", " where b.x=a.g", pin, []string{"left join b on b.y>0 and b.k=a.k where b.x=a.g"}, ""},
		{"should suggest a pin where WHERE has a test for NULL", "b.y>0", " where b.g is null", pin, []string{"left join b on b.y>0 and b.k=a.k where b.g is null"}, ""},
		{"should suggest a pin where WHERE has an expression", "b.y>0", " where b.k=a.k+1", pin, []string{"left join b on b.y>0 and b.k=a.k where b.k=a.k+1"}, ""},
		{"should suggest a column alone for an expression", "b.k=a.k+1", "", plain, []string{"left join b on b.k=a.k", "left join b on b.k=2"}, ""},
		{"should suggest ON or JOIN for a key in WHERE", "b.y>0", " where b.k=a.k", where, []string{"left join b on b.y>0 and b.k=a.k", "join b on b.y>0 where b.k=a.k"}, "join b on b.y>0 where b.k=a.k"},
		{"should suggest ON or JOIN for a constant in WHERE", "b.y>0", " where 2=b.k", where, []string{"left join b on b.y>0 and 2=b.k", "join b on b.y>0 where 2=b.k"}, "join b on b.y>0 where 2=b.k"},
		{"should suggest ON or JOIN for an index in WHERE", "b.y>0", " where b.x>0 and a.g=b.g", strings.Replace(where, "b.k", "b.g", 1), []string{"left join b on b.y>0 and a.g=b.g where b.x>0", "join b on b.y>0 where b.x>0 and a.g=b.g"}, "join b on b.y>0 where b.x>0 and a.g=b.g"},
		{"should suggest a pin beside a false constant", "1=0", "", pin, []string{"left join b on 1=0 and b.k=a.k"}, ""},
		{"should suggest a pin beside a constant of WHERE", "b.y>0", " where 1=1", pin, []string{"left join b on b.y>0 and b.k=a.k where 1=1"}, ""},
		{"should suggest an index beside a false constant", "1=0 and b.x=a.k", "", index, nil, ""},
		{"should suggest ON or JOIN beside a false constant in ON", "1=0", " where b.k=a.k", where, []string{"left join b on 1=0 and b.k=a.k", "join b on 1=0 where b.k=a.k"}, "join b on 1=0 where b.k=a.k"},
		{"should suggest ON or JOIN beside a false constant in WHERE", "1=1", " where 1=0 and b.k=a.k", where, []string{"left join b on 1=1 and b.k=a.k where 1=0", "join b on 1=1 where 1=0 and b.k=a.k"}, "join b on 1=1 where 1=0 and b.k=a.k"},
		{"should suggest ON or JOIN before an index", "b.x=a.g", " where b.k=a.k", where, []string{"left join b on b.x=a.g and b.k=a.k", "join b on b.x=a.g where b.k=a.k"}, "join b on b.x=a.g where b.k=a.k"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDuo(t, 0,
				"create table a(k int primary key,g int) strict, without rowid",
				"create table b(k int primary key,g int,x int,y int) strict, without rowid", "create index bg on b(g)",
				"insert into a values(1,2)", "insert into a values(2,5)", "insert into a values(3,null)", "insert into a values(5,1)",
				"insert into b values(1,1,2,2)", "insert into b values(2,2,5,1)", "insert into b values(3,1,null,1)", "insert into b values(4,null,5,1)", "insert into b values(6,1,1,null)")
			query := func(join string) string { return "select a.k,b.k from a " + join + " order by a.k,b.k" }
			refused := query("left join b on " + tc.on + tc.where)
			got := d.i.query(refused)
			is.Equal(t, "not supported", got.err, got.message)
			_, message, _ := strings.Cut(got.message, "left join without a lookup on b")
			message, _, _ = strings.Cut(message, " (at offset")
			is.Equal(t, tc.advice, message)
			for _, join := range tc.follow {
				is.Equal(t, "", d.i.query(query(join)).err, join)
				checkJoin(t, d, query(join), query(join))
				if join == tc.same {
					checkJoin(t, d, query(join), refused)
				}
			}
			if tc.advice == index {
				d.run("create index bi on b(x)").ok()
				is.Equal(t, "", d.i.query(refused).err)
				checkJoin(t, d, refused, refused)
			}
		})
	}
}

func TestLeftJoinRefusals(t *testing.T) {
	d := leftJoined(t)
	for _, q := range []string{
		"select * from a left join b on b.k=a.v",
		"select a.k from a left join b on b.g=a.g limit 1",
		"select a.k from a left join b on b.g=a.g order by a.k limit 1",
		"select a.k from a left join b on b.k=a.k order by a.k limit 1",
		"select a.k from a left join b on b.g=a.g order by b.k limit 1",
	} {
		got := d.i.query(q)
		is.Equal(t, "not supported", got.err, q+got.message)
	}
	is.True(t, strings.Contains(d.i.query("select a.k from a left join b on b.k=a.k order by a.k limit 1").message, "a.k, b.k"))
}

func TestLeftJoinEmpty(t *testing.T) {
	d := newDuo(t, 0, "create table a(k int primary key,v int) strict, without rowid", "create table b(k int primary key,v int default 7) strict, without rowid")
	check := func(rows string) {
		t.Helper()
		const q = "select a.k,b.k,b.v from a left join b on a.k=b.k order by a.k,b.k"
		checkJoin(t, d, q, q)
		is.Equal(t, rows, strings.Join(d.i.query(q).rows, " "))
		for _, q := range []string{"select count(*),count(b.k),sum(b.v) from a left join b on a.k=b.k", "select b.v,count(*) from a left join b on a.k=b.k group by b.v order by b.v"} {
			checkJoin(t, d, q, q)
		}
	}
	check("")
	d.run("insert into b values(1,1)").ok()
	check("")
	d.run("delete from b").ok()
	is.NotError(t, d.i.c.Begin(t.Context()))
	is.Equal(t, "", d.o.runAsWritten(t, "begin").err)
	d.run("insert into a values(1,1)").ok()
	d.run("insert into a values(2,2)").ok()
	check("1,null,null 2,null,null")
	d.run("insert into b values(2,2)").ok()
	check("1,null,null 2,2,2")
	is.NotError(t, d.i.c.Commit(t.Context()))
	is.Equal(t, "", d.o.runAsWritten(t, "commit").err)
	check("1,null,null 2,2,2")
}

// joinRows runs src on SQLite and gives its rows up to an error, and the error, as a
// [stmttest.JoinQuery] does.
func (o *oracle) joinRows(t testing.TB) stmttest.JoinQuery {
	return func(src string, args []any) ([]string, error) {
		t.Helper()
		// The length limit is that of the values of the statement, not of the text of its model.
		if o.limit != 0 {
			is.NotError(t, o.c.SetLengthLimit(math.MaxInt32))
		}
		s, err := o.c.Prepare(src)
		if o.limit != 0 {
			is.NotError(t, o.c.SetLengthLimit(o.limit))
		}
		if err != nil {
			t.Fatalf("SQLite does not prepare the model of a join, %q: %v", src, err)
		}
		defer func() { _ = s.Finalize() }()
		for i, a := range args {
			switch a := a.(type) {
			case int64:
				err = s.BindInt64(i+1, a)
			case string:
				err = s.BindText(i+1, a)
			case float64:
				err = s.BindDouble(i+1, a)
			case []byte:
				err = s.BindBlob(i+1, a)
			case nil:
				err = s.BindNull(i + 1)
			default:
				t.Fatalf("%q: an argument of type %T of a join", src, a)
			}
			is.NotError(t, err)
		}
		var rows []string
		for {
			ok, err := s.Step()
			if err != nil {
				return rows, errors.New(sqliteAnswer(t, err).err)
			}
			if !ok {
				return rows, nil
			}
			values := make([]string, s.ColumnCount())
			for i := range values {
				switch s.ColumnType(i) {
				case sqlite.TypeInteger:
					values[i] = fmt.Sprint(s.ColumnInt64(i))
				case sqlite.TypeFloat:
					values[i] = realText(s.ColumnDouble(i))
				case sqlite.TypeText:
					values[i] = strconv.Quote(s.ColumnText(i))
				case sqlite.TypeNull:
					values[i] = "null"
				default:
					values[i] = fmt.Sprintf("x'%x'", s.ColumnBlob(i))
				}
			}
			rows = append(rows, strings.Join(values, ","))
		}
	}
}

// joinOutcome of the answer got, with the attributes of the event of its statement.
func joinOutcome(got answer, event map[string]string) stmttest.JoinOutcome {
	o := stmttest.JoinOutcome{Rows: got.rows, Err: got.err, Event: event}
	if got.err != "" {
		o.Rows = got.before
	}
	switch {
	case got.err == "not supported":
		o.Err, o.Refused = "", strings.TrimPrefix(got.message, "s4ql: not supported: ")
	case got.eval == nil:
	case got.eval.Kind == stmttest.ErrSubqueryRows:
		o.Err = fmt.Sprintf("%v (at offset %v)", stmttest.JoinTwoRows, got.eval.Span.Start)
	default:
		o.Err = got.eval.Error()
	}
	return o
}

// outcome is [joinOutcome] for the select s, with what its subqueries need on o.
func (o *oracle) outcome(t testing.TB, s *stmt.Select, got answer, event map[string]string) stmttest.JoinOutcome {
	t.Helper()
	outcome := joinOutcome(got, event)
	outcome.Needs = o.subqueryNeeds(t, s)
	return outcome
}

// countNeeds counts, for the select what that runs, how many unique indexes its orders need by the event.
func countNeeds(what string, got answer, event map[string]string, count func(string)) {
	needs := event[engine.AttrOrderUnique]
	if count == nil || needs == "" || got.err != "" {
		return
	}
	count("an order of " + what + " that needs " + map[bool]string{true: "several unique indexes", false: "a unique index"}[strings.Contains(needs, ",")])
}

// subqueryNeeds is [stmttest.SubqueryNeeds] of s on o.
func (o *oracle) subqueryNeeds(t testing.TB, s *stmt.Select) string {
	t.Helper()
	return stmttest.SubqueryNeeds(s, func(n stmt.Name) stmttest.JoinTable { return o.joinTable(t, n) })
}

// joinTable gives the columns and the indexes of the table n of o, or none for the inner table of a
// select of one.
func (o *oracle) joinTable(t testing.TB, n stmt.Name) stmttest.JoinTable {
	t.Helper()
	if n.Raw == "" {
		return stmttest.JoinTable{}
	}
	table, columns := o.columns(t, n.Value)
	_, indexes := o.tableIndexes(t, table, columns)
	return stmttest.JoinTable{Columns: columns, Indexes: indexes, Reals: o.reals, Others: func(n stmt.Name) stmttest.JoinTable { return o.joinTable(t, n) }}
}

// joinTables gives those of the tables of the join s, in the order of the text.
func (o *oracle) joinTables(t testing.TB, s *stmt.Select) []stmttest.JoinTable {
	t.Helper()
	tables := []stmttest.JoinTable{o.joinTable(t, s.Table)}
	for _, j := range s.Joins {
		tables = append(tables, o.joinTable(t, j.Table))
	}
	return tables
}

// modelled reports whether [stmttest.JoinModel] can judge the last answer of the pair, to the call c of
// the join s that no profile drew: it holds the statement, which ran through Query, and the engine did
// not refuse it for a type, an argument, or a subquery.
func (p *pair) modelled(c stmttest.Call, s *stmt.Select) bool {
	p.t.Helper()
	if kind, _ := checkArguments(c, p.last); !c.Query || kind != "" || p.last.err == "not supported" && !stmttest.JoinRefusal(p.last.message) {
		return false
	}
	args := oracleArgs(c.Args)
	if want := p.o.run(p.t, c.Src, args...); want.err != "" && p.last.err == want.err {
		return false
	}
	_, err := stmttest.PlanJoin(p.o.named(p.t, s), args, p.o.joinTables(p.t, s), nil, p.o.joinRows(p.t))
	return err == nil
}

// unmodelled judges what a comparison of the rows with SQLite's as a multiset leaves open, for the answer a
// to the select of c that no model holds: the order of the rows, where ORDER BY is total, and that the
// text has an operator, a sum, or an abs that can fail as a fails.
func (p *pair) unmodelled(c stmttest.Call, a answer, total bool) string {
	p.t.Helper()
	fails := true
	switch {
	case a.err == "1/1: integer overflow":
		src := strings.ToLower(c.Src)
		fails = strings.Contains(src, "sum") || strings.Contains(src, "abs")
	case a.eval != nil && a.eval.Kind == expr.ErrDivisionByZero:
		fails = strings.Contains(c.Src, "/")
	case a.eval != nil && a.eval.Kind == expr.ErrOverflow:
		fails = strings.ContainsAny(c.Src, "+-*/")
	case a.eval != nil && a.eval.Kind == expr.ErrNotFinite:
		src := strings.ToLower(c.Src)
		fails = strings.ContainsAny(src, "+-*/") || strings.Contains(src, "sum(") || strings.Contains(src, "avg(") || strings.Contains(src, "as real")
	case a.eval != nil && a.eval.Kind == expr.ErrTimeRange:
		// No statement runs at a time outside the range.
		fails = false
	case a.eval != nil && (slices.Contains(stmttest.JSONKinds, a.eval.Kind) || (a.eval.Kind == expr.ErrNotFinite || a.eval.Kind == expr.ErrInvalidText) && strings.Contains(c.Src, "->")):
		fails = strings.Contains(c.Src, "->")
		if s, _ := stmt.Check(c.Src); fails && s != nil {
			sel := s.(*stmt.Select)
			// The rules hold the statements of [stmttest.JSON] alone.
			why := ""
			if sel.Table.Value == "docs" && joins(sel) {
				why = p.joinFailure(c, sel, a)
			} else if sel.Table.Value == "docs" {
				why = stmttest.RowFailure(sel, oracleArgs(c.Args), a.eval, p.finds)
			}
			if why != "" {
				return fmt.Sprintf("%q with %#v: the engine gives %v (%v), which is %v", c.Src, c.Args, a, a.message, why)
			}
		}
	case a.err == "" && c.Query && total:
		if want := p.o.run(p.t, c.Src, oracleArgs(c.Args)...); want.err == "" && !slices.Equal(a.rows, want.rows) {
			return fmt.Sprintf("%q with %#v: the engine gives the rows %q in order, and SQLite %q", c.Src, c.Args, a.rows, want.rows)
		}
	}
	if !fails {
		return fmt.Sprintf("%q with %#v: the engine gives %v, and nothing in the text can fail so", c.Src, c.Args, a)
	}
	return ""
}

// judgeJoin compares the answer got of the engine to the call c of the join s, and the event of the
// statement, or nil, with SQLite by [stmttest.JoinModel], on the database of o. A path that the
// engine is forced to is forced. It counts what the join reached with count, unless it is nil, and gives
// what differs, or "".
func judgeJoin(t testing.TB, o *oracle, c stmttest.Call, s *stmt.Select, got answer, event map[string]string, forced *stmttest.Access, count func(string)) string {
	t.Helper()
	fail := func(format string, args ...any) string {
		return fmt.Sprintf("%q with %#v: %v", c.Src, c.Args, fmt.Sprintf(format, args...))
	}
	// SQLite's own answer to the text has the names and the types of the columns. Its rows are those of
	// the model as a multiset, where both give rows, so that the model cannot drift from the text.
	args := oracleArgs(c.Args)
	text := o.run(t, c.Src, args...)
	names := "names: "
	if len(s.Joins) > 1 {
		names = "chain: names: "
	}
	// The model has s4ql's refusal of an ON that names a later table, which SQLite refuses too under a left join,
	// and the error of a subquery of IN with several columns.
	if se := o.prepare(t, c.Src); se != nil && !strings.HasSuffix(se.Message, "ON clause references tables to its right") &&
		(!stmttest.HasSet(s) && !lateral(t, o, s) || !strings.HasPrefix(se.Message, "sub-select returns ")) {
		if got.err != text.err {
			return fail("the engine gives %v, and SQLite %v", got, text)
		}
		if c.Names && count != nil {
			if kind := stmttest.NameErrorKind(c.Src, se.Message, se.Offset); kind != "" {
				count(names + kind)
			}
		}
		return ""
	}
	if subqueries := *s; subqueries.Subqueries != nil {
		// The model does not judge the order of a subquery under its LIMIT, which comes before that of the select.
		subqueries.Limit = stmt.Term{}
		switch rule := orderRule(t, o, &subqueries); {
		case rule == "":
		case got.err == "":
			return fail("the engine runs it, and the rules refuse it with %v", rule)
		case got.message == rule:
			if failure := judgeAdvice(c, got, count); failure != "" {
				return fail("%v", failure)
			}
			return ""
		}
	}
	tables := o.joinTables(t, s)
	columns := stmttest.ColumnsOf(tables)
	if c.Names && count != nil && got.err == "" {
		for _, kind := range stmttest.NameKinds(c.Src, s, columns...) {
			count(names + kind)
		}
	}
	s = stmttest.Named(s, columns...)
	m, err := stmttest.PlanJoin(s, args, tables, forced, o.joinRows(t))
	if err != nil {
		return fail("the model of joins does not hold the statement: %v", err)
	}
	failure, err := m.Judge(o.outcome(t, s, got, event), count)
	if got.err == "" && text.err == tooBig && s.OrderBy != nil && stmttest.HasSet(s) && !stmttest.HasSetInOr(s) {
		// The known difference of slice 13: SQLite refuses the record of what it sorts of a row, as
		// [pair.sortTooBig] says, so its rows are those without the length limit.
		text = o.unlimited(t, c.Src, args...)
	}
	sum := ""
	if o.reals && got.err == "" && text.String() != got.String() {
		if text.err == "" && otherZero(t, o, c.Src, args, s, got, text) {
			sum = otherZeroKind
		} else {
			sum = ordersOtherwise(t, o, c.Src, args, s, got, text)
		}
	}
	switch {
	case err != nil:
		return fail("the model of joins fails: %v", err)
	case failure != "":
		return fail("%v", failure)
	case got.err == "" && text.err == "18/18: string or blob too big" && stmttest.HasSetInOr(s):
		// SQLite tests IN of a subquery after its neighbours in an OR, and so computes a text that the order of
		// the text leaves out.
	case sum != "":
		if count != nil {
			count(sum)
		}
	case got.err == "" && text.err == "" && text.String() != got.String(), got.err == "" && text.err != "" && stmttest.HasSet(s):
		return fail("the engine gives %v, and SQLite for the text %v", got, text)
	case got.err == "" && likeFailed(text.err):
		if always := failsAlways(t, o, s, args, false); always != "" {
			return fail("the engine gives %v, without the error %v of a LIKE for every row", got, always)
		}
		if count != nil {
			count("LIKE that SQLite fails in its own order")
		}
	}
	if got.err == "not supported" {
		if failure := judgeAdvice(c, got, count); failure != "" {
			return fail("%v", failure)
		}
	} else if countNeeds(map[bool]string{true: "a join", false: "a select"}[joins(s)], got, event, count); c.Follows != "" && count != nil {
		count("advice followed: " + c.Follows)
	}
	return ""
}

// judgeAdvice of the refusal got of the join of the call c, as [stmttest.Call.JudgeAdvice] says.
func judgeAdvice(c stmttest.Call, got answer, count func(string)) string {
	refused := ""
	if got.err == "not supported" {
		refused = got.message
	}
	return c.JudgeAdvice(refused, count)
}

// checkJoinModel runs the call c of the join s on both instances of the pair and compares each with
// SQLite, as [judgeJoin] says: the other instance reads every row of the outer table.
func (p *pair) checkJoinModel(c stmttest.Call, s *stmt.Select) string {
	p.t.Helper()
	prefix, what := "joins: ", "join"
	if p.forward {
		prefix, what = "forward: ", "select"
	} else if p.correlated {
		prefix, what = "correlated: ", "select"
	} else if form := stmttest.FormOf(s); form != "" {
		prefix, what = form, "select"
	} else if p.uniques {
		prefix, what = "unique: ", "select"
	} else if p.renames {
		prefix, what = "renames: ", "select"
	} else if p.foreigns {
		prefix, what = p.advice, "select"
	} else if p.uniqueOrders {
		prefix, what = p.advice, "select"
	} else if p.lookups {
		prefix, what = "inlookup: ", "select"
	} else if p.keys {
		prefix, what = "keys: ", "select"
	}
	return p.checkModel(c, prefix, what, func(got answer, event map[string]string, forced *stmttest.Access, count func(string)) string {
		failure := judgeJoin(p.t, p.o, c, s, got, event, forced, count)
		if se := p.o.prepare(p.t, c.Src); failure == "" && se != nil && c.Names && got.offset != se.Offset {
			return fmt.Sprintf("%q: the engine gives %v at the offset %v, and SQLite at %v", c.Src, got, got.offset, se.Offset)
		}
		return failure
	})
}

// checkModel runs the call c on both instances of the pair and has judge compare each answer, with the
// event of the statement and the access that the instance is forced to. It counts under prefix what the
// statement, a what, reached.
func (p *pair) checkModel(c stmttest.Call, prefix, what string, judge func(got answer, event map[string]string, forced *stmttest.Access, count func(string)) string) string {
	t := p.t
	t.Helper()
	// looked is the answer by the rules of a sequence of lookups by IN.
	var looked answer
	for n, i := range []*instance{p.i, p.other} {
		var forced *stmttest.Access
		if n == 1 {
			i.e.SetPath(engine.Path{Full: true})
		}
		if i.e.ScansAll() {
			forced = &stmttest.Access{Full: true}
		}
		if i.events != nil {
			i.events.keep(true)
		}
		var got answer
		if c.Query {
			got = i.queryValues(c.Src, values(c.Args))
		} else {
			got = i.execValues(c.Src, values(c.Args))
		}
		var event map[string]string
		if i.events != nil {
			if event = i.events.keep(false); event == nil {
				return fmt.Sprintf("%q with %#v: the %v logs no event", c.Src, c.Args, what)
			}
		}
		count := func(kind string) { p.count(prefix + kind) }
		if n == 0 {
			p.last = got
			p.y.add(c.Src, got)
		} else {
			count = nil
		}
		if len(c.Src) > p.o.limit && p.o.limit != 0 {
			// The name of a result column can be longer than the length limit, and the model names none.
			if err := p.o.prepare(t, c.Src); err != nil {
				if want := sqliteAnswer(t, err).err; got.err != want {
					return fmt.Sprintf("%q: the engine gives %v, and SQLite %v", c.Src, got, want)
				}
				continue
			}
		}
		if failure := judge(got, event, forced, count); failure != "" {
			return failure
		}
		if !p.lookups {
			continue
		}
		s, _ := stmt.Check(c.Src)
		if n == 0 {
			looked = got
			p.reachLookups(s, c, got, event)
		} else if failure := p.againstScan(s, c, looked, got); failure != "" {
			return failure
		}
	}
	if p.inTx && p.last.err == "" {
		where := map[bool]string{true: "a read-only transaction", false: "a write transaction"}[p.readOnly]
		if p.wrote {
			where += " after a change of rows"
		}
		p.count(prefix + what + " in " + where)
	}
	p.y.compared()
	p.prev, _ = p.o.changes(t)
	return ""
}

func TestPair_unmodelled(t *testing.T) {
	t.Run("should judge the order and the errors of a join that the model does not hold", func(t *testing.T) {
		p := newPair(t, newMemoryInstance(t), nil)
		for _, src := range []string{
			"create table a(k int primary key) strict, without rowid", "create table b(k int primary key, g int) strict, without rowid",
			"insert into a values(1)", "insert into a values(2)", "insert into b values(1, 5)", "insert into b values(2, 5)",
		} {
			is.Equal(t, "", p.step(stmttest.Call{Src: src}))
		}
		for _, tc := range []struct {
			tail  string
			total bool
		}{
			{"order by a.k, b.k", true},
			{"order by b.k desc, a.k desc", true},
			{"group by b.g, a.k order by a.k, b.g", true},
			{"order by b.g, a.k", false},
			{"group by b.g, a.k order by a.k", false},
		} {
			c := stmttest.Call{Src: "select a.k from a join b on b.k = a.k where a.k < (select sum(k) from b) " + tc.tail, Query: true}
			is.Equal(t, "", p.step(c), c.Src)
			is.Equal(t, 2, len(p.last.rows), c.Src)
			s, err := stmt.Check(c.Src)
			is.NotError(t, err)
			sel := s.(*stmt.Select)
			is.True(t, !p.modelled(c, sel), c.Src)
			total := stmttest.TotalJoinOrder(sel, p.o.joinTables(t, sel))
			is.Equal(t, tc.total, total, c.Src)
			wrong := p.last
			wrong.rows = []string{wrong.rows[1], wrong.rows[0]}
			is.Equal(t, tc.total, p.unmodelled(c, wrong, total) != "", c.Src)
			for _, kind := range []error{expr.ErrDivisionByZero, expr.ErrOverflow} {
				is.True(t, p.unmodelled(c, answer{err: evaluationError, eval: &expr.Error{Kind: kind}}, total) != "", c.Src)
			}
			is.Equal(t, "", p.unmodelled(c, answer{err: "1/1: integer overflow"}, total), c.Src)
		}
	})

	t.Run("should take a real that is not finite from an operator, a sum, an average, or a cast alone", func(t *testing.T) {
		p := newPair(t, newMemoryInstance(t), nil)
		is.Equal(t, "", p.step(stmttest.Call{Src: "create table a(k int primary key, r real) strict, without rowid"}))
		for _, tc := range []struct {
			src   string
			fails bool
		}{
			{"select max(r) from a", false},
			{"select count(r) from a", false},
			{"select r from a where r > 1.0", false},
			{"select sum(r) from a", true},
			{"select AVG(r) from a", true},
			{"select r * 2.0 from a", true},
			{"select cast('9e999' as real) from a", true},
		} {
			c := stmttest.Call{Src: tc.src, Query: true}
			failure := p.unmodelled(c, answer{err: evaluationError, eval: &expr.Error{Kind: expr.ErrNotFinite}}, false)
			is.Equal(t, tc.fails, failure == "", tc.src)
		}
	})
}

// drawn gives a seed from which the engine draws the directions of backward, one for each table of a query.
func drawn(backward ...bool) uint64 {
	for seed := uint64(0); ; seed++ {
		draws, same := seed, true
		for _, b := range backward {
			draws += 0x9e3779b97f4a7c15
			z := draws
			z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
			z = (z ^ (z >> 27)) * 0x94d049bb133111eb
			same = same && (z^(z>>31))&1 == 1 == b
		}
		if same {
			return seed
		}
	}
}

// chainDraws are the directions of three tables, as ORDER BY writes them, with a seed that draws them.
func chainDraws() map[[3]string]uint64 {
	draws := map[[3]string]uint64{}
	words := map[bool]string{true: " desc"}
	for i := range 8 {
		a, b, c := i&1 > 0, i&2 > 0, i&4 > 0
		draws[[3]string{words[a], words[b], words[c]}] = drawn(a, b, c)
	}
	return draws
}

// chained has rows of a without a row of b, rows of b without a row of c, NULLs in every column that
// joins, and several matches at each join.
func chained(t *testing.T) *duo {
	t.Helper()
	d := newDuo(t, 0,
		"create table a(k int primary key,g int,x int not null,v text) strict, without rowid",
		"create table b(k int primary key,g int,h int,x int not null,v text) strict, without rowid",
		"create table c(k int primary key,g int,x int not null,v text,only int) strict, without rowid",
		"create index bg on b(g)", "create index cg on c(g)",
		"insert into a values(1,1,10,'p')", "insert into a values(2,2,20,null)", "insert into a values(3,3,30,'r')", "insert into a values(4,null,40,'s')", "insert into a values(5,1,50,'t')",
		"insert into b values(1,1,1,5,'u')", "insert into b values(2,1,2,200,null)", "insert into b values(3,3,null,7,'z')", "insert into b values(4,null,1,9,'n')", "insert into b values(5,1,9,1,'q')",
		"insert into c values(1,1,3,'e',1)", "insert into c values(2,1,60,null,2)", "insert into c values(3,2,8,'f',null)", "insert into c values(4,null,2,'g',4)", "insert into c values(5,3,70,'h',5)")
	is.Equal(t, "", d.o.runAsWritten(t, "pragma automatic_index=off").err)
	return d
}

func TestJoinChain(t *testing.T) {
	const keys, total = "select a.k,b.k,c.k from a ", " order by a.k,b.k,c.k"
	for _, tc := range []struct{ name, q, rows string }{
		{"should join each table to the one before it", keys + "join b on b.g=a.g join c on c.g=b.h" + total, "1,1,1 1,1,2 1,2,3 5,1,1 5,1,2 5,2,3"},
		{"should join two tables to the first", keys + "join b on b.g=a.g join c on c.g=a.g" + total, "1,1,1 1,1,2 1,2,1 1,2,2 1,5,1 1,5,2 3,3,5 5,1,1 5,1,2 5,2,1 5,2,2 5,5,1 5,5,2"},
		{"should give NULLs again for a row of NULLs", keys + "left join b on b.g=a.g left join c on c.g=b.h" + total, "1,1,1 1,1,2 1,2,3 1,5,null 2,null,null 3,3,null 4,null,null 5,1,1 5,1,2 5,2,3 5,5,null"},
		{"should remove a row of NULLs by an inner join on it", keys + "left join b on b.g=a.g join c on c.g=b.h" + total, "1,1,1 1,1,2 1,2,3 5,1,1 5,1,2 5,2,3"},
		{"should keep a row of NULLs that an inner join on another table matches", keys + "left join b on b.k=a.k and b.x>5 join c on c.k=a.k" + total, "1,null,1 2,2,2 3,3,3 4,4,4 5,null,5"},
		{"should keep a row of NULLs that a left join on another table matches", keys + "left join b on b.g=a.g left join c on c.g=a.g" + total, "1,1,1 1,1,2 1,2,1 1,2,2 1,5,1 1,5,2 2,null,3 3,3,5 4,null,null 5,1,1 5,1,2 5,2,1 5,2,2 5,5,1 5,5,2"},
		{"should match a row of NULLs by IS NULL", keys + "left join b on b.g=a.g left join c on c.k=1 and b.k is null" + total, "1,1,null 1,2,null 1,5,null 2,null,1 3,3,null 4,null,1 5,1,null 5,2,null 5,5,null"},
		{"should give NULLs after an inner join", keys + "join b on b.g=a.g left join c on c.g=b.h" + total, "1,1,1 1,1,2 1,2,3 1,5,null 3,3,null 5,1,1 5,1,2 5,2,3 5,5,null"},
		{"should not match the NULL of a row of NULLs with a NULL", keys + "left join b on b.g=a.g left join c on c.g=b.g where b.k is null" + total, "2,null,null 4,null,null"},
		{"should find a later table by columns of two tables", keys + "join b on b.g=a.g join c on c.g=a.g and c.k=b.k" + total, "1,1,1 1,2,2 5,1,1 5,2,2"},
		{"should find a later table by a constant", keys + "left join b on b.k=a.k and a.k<3 left join c on c.k=4" + total, "1,1,4 2,2,4 3,null,4 4,null,4 5,null,4"},
		{"should find a later table by WHERE", keys + "join b on b.g=a.g join c on c.x>5 where c.g=b.h" + total, "1,1,2 1,2,3 5,1,2 5,2,3"},
		{"should find a table by the ON of a later inner join", keys + "join b on b.x<100 join c on c.g=b.h and b.g=a.g" + total, "1,1,1 1,1,2 5,1,1 5,1,2"},
		{"should filter the first table by a later ON of an inner join", keys + "join b on b.g=a.g join c on c.g=b.h and a.k>1" + total, "5,1,1 5,1,2 5,2,3"},
		{"should filter the middle table by a later ON of an inner join", keys + "left join b on b.g=a.g join c on c.k=a.k and b.x>100" + total, "1,2,1 5,2,5"},
		{"should decide a match by a later ON on the first table alone", keys + "join b on b.g=a.g left join c on c.g=b.h and a.k>1" + total, "1,1,null 1,2,null 1,5,null 3,3,null 5,1,1 5,1,2 5,2,3 5,5,null"},
		{"should decide a match by a later ON on the middle table alone", keys + "join b on b.g=a.g left join c on c.g=b.h and b.x<100" + total, "1,1,1 1,1,2 1,2,null 1,5,null 3,3,null 5,1,1 5,1,2 5,2,null 5,5,null"},
		{"should decide a match by all three tables", keys + "join b on b.g=a.g left join c on c.g=b.h and c.x>a.x+b.x" + total, "1,1,2 1,2,null 1,5,null 3,3,null 5,1,2 5,2,null 5,5,null"},
		{"should filter by a WHERE on the middle table that NULL passes", keys + "left join b on b.g=a.g left join c on c.g=a.g where b.k is null" + total, "2,null,3 4,null,null"},
		{"should filter by a WHERE on the middle table that NULL fails", keys + "left join b on b.g=a.g left join c on c.g=b.h where b.x>100" + total, "1,2,3 5,2,3"},
		{"should filter by a WHERE on the last table that NULL passes", keys + "left join b on b.g=a.g left join c on c.g=b.h where c.k is null" + total, "1,5,null 2,null,null 3,3,null 4,null,null 5,5,null"},
		{"should filter by a WHERE on all tables", keys + "left join b on b.g=a.g left join c on c.g=b.h where a.x+b.x>c.x" + total, "1,1,1 1,2,3 5,1,1 5,2,3"},
		{"should empty a statement by a false constant of a later inner join", keys + "left join b on b.g=a.g join c on c.g=b.h and 1=0" + total, ""},
		{"should give NULLs under a false constant of a later left join", keys + "join b on b.g=a.g left join c on c.g=b.h and 1=0" + total, "1,1,null 1,2,null 1,5,null 3,3,null 5,1,null 5,2,null 5,5,null"},
		{"should give NULLs under a NULL of an earlier left join", keys + "left join b on b.g=a.g and null=1 join c on c.k=a.k" + total, "1,null,1 2,null,2 3,null,3 4,null,4 5,null,5"},
		{"should join a table to itself twice", "select p.k,q.k,r.k from b p join b q on q.k=p.h left join b as r on r.k=q.h order by p.k,q.k,r.k", "1,1,1 2,2,2 4,1,1"},
		{"should join a table to itself around another", "select p.k,b.k,q.k from a p join b on b.g=p.g join a q on q.k=b.h order by p.k,b.k,q.k", "1,1,1 1,2,2 5,1,1 5,2,2"},
		{"should give the columns of every table for a star", "select * from a join b on b.k=a.k left join c on c.k=b.h where a.k in (1,3)" + total, `1,1,10,"p",1,1,1,5,"u",1,1,3,"e",1 3,3,30,"r",3,3,null,7,"z",null,null,null,null,null`},
		{"should give the columns of the middle table for its star", "select b.*,only from a left join b on b.g=a.g left join c on c.k=b.h where a.k=2" + total, "null,null,null,null,null,null"},
		{"should put rows of NULLs first ascending", keys + "left join b on b.g=a.g left join c on c.g=b.h order by c.k,b.k,a.k", "2,null,null 4,null,null 3,3,null 1,5,null 5,5,null 1,1,1 5,1,1 1,1,2 5,1,2 1,2,3 5,2,3"},
		{"should limit the sorted rows", keys + "left join b on b.g=a.g left join c on c.g=b.h order by c.k desc,b.k,a.k limit 4", "1,2,3 5,2,3 1,1,2 5,1,2"},
		{"should limit rows in the order of the loops", keys + "left join b on b.g=a.g left join c on c.g=b.h" + total + " limit 5", "1,1,1 1,1,2 1,2,3 1,5,null 2,null,null"},
		{"should give nothing for LIMIT 0", keys + "join b on b.g=a.g join c on c.g=b.h" + total + " limit 0", ""},
		{"should aggregate every row", "select count(*),count(b.k),count(c.k),sum(a.k),max(c.x),min(b.v) from a left join b on b.g=a.g left join c on c.g=b.h", `11,9,6,33,60,"q"`},
		{"should aggregate for each row of the first table", "select a.k,count(b.k),count(c.k),sum(c.x) from a left join b on b.g=a.g left join c on c.g=b.h group by a.k order by a.k", "1,4,3,71 2,0,0,null 3,1,0,null 4,0,0,null 5,4,3,71"},
		{"should group by columns of two tables", "select b.h,c.v,count(*) as n from a join b on b.g=a.g left join c on c.g=b.h group by b.h,c.v having count(*)>1 order by n,b.h,c.v", `1,null,2 1,"e",2 2,"f",2 9,null,2`},
		{"should join four tables", "select a.k,b.k,c.k,d.k from a left join b on b.k=a.g join c on c.k=a.k left join a d on d.k=b.h and d.k<>c.k order by a.k,b.k,c.k,d.k", "1,1,1,null 2,2,2,null 3,3,3,null 4,null,4,null 5,1,5,1"},
		{"should join eight tables", "select a.k,b.k,c.k,d.k,e.k,f.k,g.k,h.k from a join b on b.k=a.k left join c on c.k=b.h join a d on d.k=a.k left join b e on e.k=c.g join c f on f.k=d.k left join a g on g.k=e.k left join b h on h.k=g.k order by a.k,b.k,c.k,d.k,e.k,f.k,g.k,h.k", "1,1,1,1,1,1,1,1 2,2,2,2,1,2,1,1 3,3,null,3,null,3,null,null 4,4,1,4,1,4,1,1 5,5,null,5,null,5,null,null"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := chained(t)
			for _, seed := range chainDraws() {
				d.i.e.SetSeed(seed)
				checkJoin(t, d, tc.q, tc.q)
				is.Equal(t, tc.rows, strings.Join(d.i.query(tc.q).rows, " "))
			}
		})
	}
}

func TestJoinChainNames(t *testing.T) {
	d := chained(t)
	const on = " from a join b on b.k=a.k join c on c.k=b.k"
	for _, tc := range []struct{ name, q, err string }{
		{"should resolve a bare name that one table has", "select only,h" + on + " and only>0 where h>0 order by only", ""},
		{"should order by the first of the columns of a star", "select *" + on + " order by k", ""},
		{"should find a name of three tables ambiguous", "select k" + on, "ambiguous column name: k"},
		{"should find it ambiguous in ON", "select a.k" + on + " and k=1", "ambiguous column name: k"},
		{"should find it ambiguous in WHERE", "select a.k" + on + " where x=1", "ambiguous column name: x"},
		{"should find it ambiguous in GROUP BY", "select count(*)" + on + " group by g", "ambiguous column name: g"},
		{"should find a table that is there three times ambiguous", "select a.k from a join a on a.k=a.k join a on a.k=a.k", "ambiguous column name: a.k"},
		{"should find the star of it ambiguous", "select * from a join b on b.k=a.k join a on a.k=b.k", "ambiguous column name: main.a.k"},
		{"should name the last table that is missing", "select a.k from a join b on b.k=a.k join nope on nope.k=b.k", "no such table: nope"},
		{"should name the first table that is missing", "select a.k from a join nope on nope.k=a.k join never on never.k=a.k", "no such table: nope"},
		{"should name a missing column of a later ON", "select a.k" + on + " and c.nope=1", "no such column: c.nope"},
		{"should name one of WHERE before one of ON", "select a.k from a join b on b.nope=1 join c on c.nope=1 where a.nope=1", "no such column: a.nope"},
		{"should name one of an inner ON before one of a later left ON", "select a.k from a join b on b.nope=1 left join c on c.nope=1", "no such column: b.nope"},
		{"should name one of a left ON before one of a later inner ON", "select a.k from a left join b on b.nope=1 join c on c.nope=1", "no such column: b.nope"},
		{"should name one of WHERE before one of a left ON", "select a.k from a left join b on b.nope=1 join c on c.k=1 where a.nope=1", "no such column: a.nope"},
		{"should name the table of a subquery of a later ON", "select a.k" + on + " and c.x=(select k from nope)", "no such table: nope"},
		{"should name the table of a star before that of a subquery of ON", "select nope.*" + on + " and c.x=(select k from never) where exists (select * from a)", "no such table: nope"},
		{"should name the table of the first of two subqueries of ON", "select nope.* from a join b on b.k=(select k from never) join c on c.k=(select k from none)", "no such table: never"},
		{"should name an aggregate of a later ON", "select count(*)" + on + " and count(*)=1", "misuse of aggregate: count()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, want := d.i.query(tc.q), d.o.runAsWritten(t, tc.q)
			if tc.err != "" {
				tc.err = "1/1: " + tc.err
			}
			is.Equal(t, tc.err, want.err)
			is.Equal(t, want.err, got.err, got.message)
			is.Equal(t, want.offset, got.offset, "the offset")
			is.EqualSlice(t, want.rows, got.rows)
		})
	}
}

func TestJoinChainOrder(t *testing.T) {
	d := chained(t)
	d.run("create index ag on a(g)").ok()
	for draw, seed := range chainDraws() {
		for _, tc := range []struct{ joins, outer string }{
			{"join b on b.g=a.g join c on c.g=a.g", "a.k"},
			{"join b on b.g=a.g left join c on c.g=b.h", "a.k"},
			{"left join b on b.g=a.g join c on c.g=a.g", "a.k"},
			{"left join b on b.g=a.g left join c on c.g=b.h", "a.k"},
			{"left join b on b.g=a.g left join c on c.k>b.k and c.g=1", "a.k"},
			{"join b on b.g=a.g join c on c.g=a.g where a.g>=1", "a.g" + draw[0] + ",a.k"},
			{"left join b on b.g=1 left join c on c.g=a.g where b.x<100", "a.k"},
		} {
			q := "select a.k,b.k,c.k,a.v,b.x,only from a " + tc.joins
			d.i.e.SetSeed(seed)
			checkJoin(t, d, q, q+" order by "+tc.outer+draw[0]+",b.k"+draw[1]+",c.k"+draw[2])
		}
		// Each order leaves rows tied, which stay in the order of the loops.
		for _, order := range []string{"a.k", "a.k desc", "a.k desc,b.k", "a.k,b.k desc", "b.k", "b.h", "c.k desc", "b.k,c.k", "a.k,c.k desc", "c.x,a.g", "n", "n desc,b.v"} {
			q := "select a.k,b.k,c.k,b.x+c.x as n from a left join b on b.g=a.g left join c on c.g=a.g order by " + order
			d.i.e.SetSeed(seed)
			checkJoin(t, d, q, q+",a.k"+draw[0]+",b.k"+draw[1]+",c.k"+draw[2])
		}
	}
}

// TestJoinChainDelivery checks which orders the loops deliver without a sort, and the directions that the
// engine still draws then.
func TestJoinChainDelivery(t *testing.T) {
	h := &events{}
	d := &duo{t: t, i: newInstance(t, engine.Options{Logger: slog.New(h)}), o: newOracle(t)}
	for _, src := range []string{
		"create table t(k int primary key,g int,h int) strict, without rowid", "create index tg on t(g)", "create index th on t(h,k desc)",
		"insert into t values(1,1,1)", "insert into t values(2,1,1)", "insert into t values(3,2,1)", "insert into t values(4,1,2)", "insert into t values(5,null,null)",
	} {
		d.run(src).ok()
	}
	const byKey, byIndex, byOther = "left join t b on b.g=a.g left join t c on c.k=b.k", "join t b on b.g=a.g join t c on c.g=a.g", "join t b on b.h=a.h join t c on c.g=b.g"
	for _, tc := range []struct{ name, joins, by, order, drawn string }{
		{"should deliver every key", byIndex, "a.k,b.k,c.k", "delivered", ""},
		{"should deliver every key in a direction of its own", byIndex, "a.k,b.k desc,c.k", "delivered", ""},
		{"should deliver the first key alone and draw the others", byIndex, "a.k desc", "delivered", "both"},
		{"should deliver the first two keys and draw the last", byIndex, "a.k desc,b.k", "delivered", "last"},
		{"should deliver a key that ends the lookup", byKey, "a.k,b.k desc,c.k desc", "delivered", ""},
		{"should sort where a key is left out", byIndex, "a.k,c.k", "sorted", "both"},
		{"should sort where the keys are in another order", byIndex, "a.k,c.k,b.k", "sorted", "both"},
		{"should sort where a column follows every key", byIndex, "a.k,b.k,c.k,c.g", "sorted", "both"},
		{"should sort where the middle index holds its key descending", byOther, "a.k,b.k,c.k", "sorted", "both"},
		{"should deliver the first key before such an index", byOther, "a.k", "delivered", "both"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for draw, seed := range chainDraws() {
				word := func(i int) string { return map[string]string{"": "forward", " desc": "backward"}[draw[i]] }
				d.i.e.SetSeed(seed)
				q := "select a.k,b.k,c.k from t a " + tc.joins + " order by " + tc.by
				oracle := q
				for i, k := range []string{"a.k", "b.k", "c.k"} {
					if !strings.Contains(tc.by, k) {
						turned := draw[i]
						if i == 1 && tc.joins == byOther {
							turned = map[string]string{"": " desc", " desc": ""}[turned]
						}
						oracle += "," + k + turned
					}
				}
				checkJoin(t, d, q, oracle)
				ev, _ := h.last(t)
				is.Equal(t, tc.order, ev["statement.order"])
				is.Equal(t, map[string]string{"": "", "both": word(1) + "," + word(2), "last": "," + word(2)}[tc.drawn], ev["statement.join.direction"])
			}
		})
	}
}

// chain is the join of a, b, and c in SQLite as the loops of the engine run it, by
// [stmttest.NestedLoops], with the conditions of ON of a left join in on, those that filter in where, and
// those that every row of an inner join passes among the first of where.
func chain(list string, draw [3]string, onB, onC string, where ...string) string {
	reads := []string{"select * from a order by k" + draw[0], "select * from b order by k" + draw[1], "select * from c order by k" + draw[2]}
	var on [][]string
	for _, terms := range []string{onB, onC} {
		// SQLite computes both sides of an AND within COALESCE.
		on = append(on, []string{"coalesce(" + strings.ReplaceAll(terms, " and ", ",0) and coalesce(") + ",0)"})
	}
	return "select " + list + stmttest.NestedLoops(reads, on, where)
}

// TestJoinChainErrors pins at which loop each condition is tested, by the rows before an error, and which of
// two errors comes first. SQLite runs every join as a left join in the oracle, and drops the rows of NULLs of
// an inner one there.
func TestJoinChainErrors(t *testing.T) {
	d := newDuo(t, 1000,
		"create table a(k int primary key,g int,v text) strict, without rowid",
		"create table b(k int primary key,g int,v text) strict, without rowid", "create index bg on b(g)",
		"create table c(k int primary key,g int,v text) strict, without rowid", "create index cg on c(g)",
		"insert into a values(1,1,'ok')", "insert into a values(2,2,null)", "insert into a values(3,3,'ok')", "insert into a values(4,4,'ok')",
		"insert into b values(1,1,'ok')", "insert into b values(2,1,'ok')", "insert into b values(3,3,'ok')", "insert into b values(4,4,'ok')",
		"insert into c values(1,1,'ok')", "insert into c values(2,2,'ok')", "insert into c values(3,2,'ok')", "insert into c values(4,4,'ok')")
	is.Equal(t, "", d.o.runAsWritten(t, "pragma automatic_index=off").err)
	long := strings.Repeat("x", 700)
	d.run("update a set v=? where k=3", long).ok()
	d.run("update b set v=? where k=2", long).ok()
	d.run("update c set v=? where k=3", long).ok()
	const failA, failB, failC = "hex(a.v)<>'x'", "hex(b.v)<>'x'", "hex(c.v)<>'x'"
	const isB, isC = "b.k is not null", "c.k is not null"
	for _, tc := range []struct {
		name, joins, where string
		// onB, onC, and filters are the statement in the oracle.
		onB, onC string
		filters  []string
	}{
		{"should test a WHERE on the first table before any join", "join b on b.k=99 join c on c.k=b.k", failA, "b.k=99", "c.k=b.k", []string{isB, isC, failA}},
		{"should test a later inner ON on the first table before any join", "join b on b.k=99 join c on c.k=b.k and " + failA, "", "b.k=99", "c.k=b.k", []string{isB, isC, failA}},
		{"should test a later left ON on the first table for a pair alone", "join b on b.k=99 left join c on c.k=a.k and " + failA, "", "b.k=99", "c.k=a.k and " + failA, []string{isB}},
		{"should test a WHERE on the middle table before the last join", "join b on b.g=a.g join c on c.k=99", failB, "b.g=a.g", "c.k=99", []string{isB, isC, failB}},
		{"should test a WHERE on the middle table before a later ON", "join b on b.g=a.g join c on c.k=b.k and c.k<>2", failB, "b.g=a.g", "c.k=b.k", []string{isB, isC, failB, "c.k<>2"}},
		{"should test a later inner ON on the middle table before its join", "join b on b.g=a.g join c on c.k=99 and " + failB, "", "b.g=a.g", "c.k=99", []string{isB, isC, failB}},
		{"should test a later left ON on the middle table for a pair alone", "join b on b.g=a.g left join c on c.k=99 and " + failB, "", "b.g=a.g", "c.k=99 and " + failB, []string{isB}},
		{"should test the ON of a left join before a WHERE on its table", "left join b on b.g=a.g and b.k<>2 join c on c.k=a.k", failB, "b.g=a.g and b.k<>2", "c.k=a.k", []string{isC, failB}},
		{"should test the ON of a left join before a later inner ON on its table", "left join b on b.g=a.g and " + failB + " join c on c.k=a.k and b.k<>2", "", "b.g=a.g and " + failB, "c.k=a.k", []string{isC, "b.k<>2"}},
		{"should test WHERE before a later inner ON on the same table", "join b on b.g=a.g join c on c.k=a.k and " + failB, "b.k<>2", "b.g=a.g", "c.k=a.k", []string{isB, isC, "b.k<>2", failB}},
		{"should test an inner ON before the ON of a later join on the same table", "join b on b.g=a.g and b.k<>2 join c on c.k=a.k and " + failB, "", "b.g=a.g", "c.k=a.k", []string{isB, isC, "b.k<>2", failB}},
		{"should not guard an earlier inner ON by a later one", "join b on b.g=a.g and " + failB + " join c on c.k=a.k and b.k<>2", "", "b.g=a.g", "c.k=a.k", []string{isB, isC, failB, "b.k<>2"}},
		{"should not guard a middle table by the last join", "left join b on b.g=a.g left join c on c.k=99", failB + " and c.k is null", "b.g=a.g", "c.k=99", []string{failB, "c.k is null"}},
		{"should finish the pairs of one row before the next row fails", "join b on b.g=a.g left join c on c.g=b.k", failC, "b.g=a.g", "c.g=b.k", []string{isB, failC}},
		{"should give the error of the last table of an earlier row first", "join b on b.g=a.g left join c on c.k=3 and " + failC, failA, "b.g=a.g", "c.k=3 and " + failC, []string{isB, failA}},
		{"should test the row of NULLs of the last join by WHERE", "join b on b.g=a.g left join c on c.k=99", "hex(b.v)||hex(c.v)='x'", "b.g=a.g", "c.k=99", []string{isB, "hex(b.v)||hex(c.v)='x'"}},
		{"should test the row of NULLs of the middle join by a later ON", "left join b on b.k=99 left join c on c.k=a.k and hex(b.v)||hex(a.v)<>'x'", "", "b.k=99", "c.k=a.k and hex(b.v)||hex(a.v)<>'x'", nil},
		{"should not test a later ON for a row of NULLs that finds no row", "left join b on b.k=99 left join c on c.k=b.k and " + failA, "", "b.k=99", "c.k=b.k and " + failA, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for draw, seed := range chainDraws() {
				for _, list := range []string{"a.k,b.k,c.k", "a.k,c.k,hex(c.v)", "a.k,hex(b.v)", "count(*)", "count(hex(c.v))"} {
					turned := draw
					if strings.HasPrefix(list, "count") {
						turned = [3]string{}
					}
					q := "select " + list + " from a " + tc.joins
					if tc.where != "" {
						q += " where " + tc.where
					}
					oracle := chain(list, turned, tc.onB, tc.onC, tc.filters...)
					d.i.e.SetSeed(seed)
					got, want := d.i.query(q), d.o.runAsWritten(t, oracle)
					is.Equal(t, want.err, got.err, q+" "+got.message)
					if want.err != "" {
						want.rows, got.rows = d.o.before(t, oracle), got.before
					}
					is.EqualSlice(t, want.rows, got.rows, q)
				}
			}
		})
	}

	t.Run("should compute every constant and every subquery of every ON before any row", func(t *testing.T) {
		for _, joins := range []string{
			"join b on b.g=a.g join c on c.k=b.k and c.k<1/(1-1)",
			"left join b on b.g=a.g left join c on c.k=b.k and 1=0 and c.k<1/(1-1)",
			"left join b on b.g=a.g and 1/(1-1)=1 join c on c.k=99",
			"left join b on b.k=99 join c on c.k=b.k and c.g=(select k from b)",
		} {
			for _, where := range []string{"", " where a.k>99"} {
				got := d.i.query("select a.k from a " + joins + where)
				is.True(t, got.eval != nil, joins+where+got.message)
				is.Equal(t, 0, len(got.before), joins)
			}
		}
	})
}

// TestJoinChainSums has sums that overflow in one order of the rows and not in another. An aggregate reads
// every table forward, whatever the engine draws.
func TestJoinChainSums(t *testing.T) {
	d := newDuo(t, 0, "create table t(k int primary key,g int,x int) strict, without rowid", "create index tg on t(g)",
		"insert into t values(1,1,9223372036854775807)", "insert into t values(2,1,3)", "insert into t values(3,1,-5)")
	const from = " from t a left join t b on b.k=a.k left join t c on c.g=b.g where a.k=1"
	for by, overflow := range map[string]string{"c.k": "1/1: integer overflow", "c.k desc": ""} {
		is.Equal(t, overflow, d.o.runAsWritten(t, "select sum(x) from (select c.x"+from+" order by "+by+" limit -1)").err)
	}
	for _, seed := range chainDraws() {
		for _, tail := range []string{"", " group by a.g", " group by a.g order by a.g desc"} {
			for _, x := range []string{"c.x", "c.x-1", "-c.x"} {
				d.i.e.SetSeed(seed)
				got := d.i.query("select sum(" + x + ")" + from + tail)
				is.Equal(t, "1/1: integer overflow", got.err, x+tail+got.message)
			}
		}
	}
}

func TestJoinChainRefusals(t *testing.T) {
	const later = ", a table after its join; "
	const pin = "pin the first column of a key or index by equality with a column of an earlier table or a constant"
	for _, tc := range []struct {
		name, joins, message string
		// follow is the rest of the statement that the advice leads to, or "" for the same after index.
		follow, index string
		// other is set where the advice asks another question.
		other bool
	}{
		{"should move an inner ON on a later table into WHERE", "join b on b.g=a.g and b.k=c.k join c on c.g=a.g", "ON that names c" + later + "move the condition into WHERE for the same rows", "join b on b.g=a.g join c on c.g=a.g where b.k=c.k", "", false},
		{"should move one before a left join too", "join b on b.g=a.g and c.k is null left join c on c.k=b.h", "ON that names c" + later + "move the condition into WHERE for the same rows", "join b on b.g=a.g left join c on c.k=b.h where c.k is null", "", false},
		{"should name the alias of the later table", `join b on b.g=a.g and "or".k=1 join c "or" on "or".k=a.g`, `ON that names "or"` + later + "move the condition into WHERE for the same rows", `join b on b.g=a.g join c "or" on "or".k=a.g where "or".k=1`, "", false},
		{"should join the later table of an inner ON first where nothing else is in it", "join b on b.k=c.k join c on c.k=a.k", "ON that names c" + later + "join c before b", "join c on c.k=a.k join b on b.k=c.k", "", false},
		{"should join a later left table first", "join b on b.k=c.k and b.x>0 left join c on c.g=a.g", "ON that names c" + later + "join c before b", "left join c on c.g=a.g join b on b.k=c.k and b.x>0", "", false},
		{"should join a later table first past another", "join b on b.k=d.k join c on c.g=b.h join a d on d.k=a.k", "ON that names d" + later + "join d before b", "join a d on d.k=a.k join b on b.k=d.k join c on c.g=b.h", "", false},
		{"should put the conditions of the later table where its order has them", "join b on c.k=a.k and c.x>1 join c on c.g=b.g", "ON that names c" + later + "join c before b; of the conditions in their two ONs, write each that names b in the ON of b, each other that names c in the ON of c, and the rest in WHERE", "join c on c.k=a.k and c.x>1 join b on c.g=b.g", "", false},
		{"should ask for a lookup where neither table can be first", "join b on b.k=c.k join c on c.g=b.g", "ON that names c" + later + "find the rows of b by an equality of the first column of a key or index with a column of an earlier table or a constant, which can give other rows", "join b on b.g=a.g join c on c.g=b.g where b.k=c.k", "", true},
		{"should ask for a lookup where a left join needs the table before it", "join b on c.k=a.k left join c on c.g=b.h", "ON that names c" + later + "find the rows of b by an equality of the first column of a key or index with a column of an earlier table or a constant, which can give other rows", "join b on b.g=a.g left join c on c.g=b.h where c.k=a.k", "", true},
		{"should not count an equality of the later left join for the table", "join b on b.x>c.x left join c on c.g=a.g and b.g=1", "ON that names c" + later + "find the rows of b by an equality of the first column of a key or index with a column of an earlier table or a constant, which can give other rows", "join b on b.g=1 left join c on c.g=a.g and b.g=1 where b.x>c.x", "", true},
		{"should take the sides of an equality in either order", "join b on a.g=b.g and b.k=c.k join c on c.g=a.g", "ON that names c" + later + "move the condition into WHERE for the same rows", "join b on a.g=b.g join c on c.g=a.g where b.k=c.k", "", false},
		{"should not count an expression for the table", "join b on b.k=a.k+1 and b.g=c.g join c on c.g=a.g", "ON that names c" + later + "join c before b", "join c on c.g=a.g join b on b.k=a.k+1 and b.g=c.g", "", false},
		{"should count a constant for the table", "join b on b.g=1 and b.k<>c.k join c on c.g=a.g", "ON that names c" + later + "move the condition into WHERE for the same rows", "join b on b.g=1 join c on c.g=a.g where b.k<>c.k", "", false},
		{"should count a test for NULL for the table", "join b on b.g is null and b.k<>c.k join c on c.g=a.g", "ON that names c" + later + "move the condition into WHERE for the same rows", "join b on b.g is null join c on c.g=a.g where b.k<>c.k", "", false},
		{"should keep an equality of WHERE that is all that finds the rows", "join b on b.x<c.x join c on c.g=b.g where b.g=a.g", "ON that names c" + later + "move the condition into WHERE, and repeat the equality that finds the rows of b in its ON, for the same rows", "join b on b.g=a.g join c on c.g=b.g where b.g=a.g and b.x<c.x", "", false},
		{"should keep one of a later ON", "join b on b.k=c.k join c on c.x>0 and b.k=a.k and c.g=1", "ON that names c" + later + "move the condition into WHERE, and repeat the equality that finds the rows of b in its ON, for the same rows", "join b on b.k=a.k join c on c.x>0 and b.k=a.k and c.g=1 where b.k=c.k", "", false},
		{"should keep one that is all that a later ON has", "join b on b.k=c.k join c on b.k=a.k", "ON that names c" + later + "move the condition into WHERE, and repeat the equality that finds the rows of b in its ON, for the same rows", "join b on b.k=a.k join c on b.k=a.k where b.k=c.k", "", false},
		{"should keep one that is all that the ON of a third join has", "join b on b.k=c.k join c on c.k=a.k join a d on b.g=a.g where d.k=a.k", "ON that names c" + later + "move the condition into WHERE, and repeat the equality that finds the rows of b in its ON, for the same rows", "join b on b.g=a.g join c on c.k=a.k join a d on b.g=a.g where d.k=a.k and b.k=c.k", "", false},
		{"should keep an equality of WHERE before a left join", "join b on b.x>c.x left join c on c.k=a.k and c.g=b.g where b.g=a.g", "ON that names c" + later + "move the condition into WHERE, and repeat the equality that finds the rows of b in its ON, for the same rows", "join b on b.g=a.g left join c on c.k=a.k and c.g=b.g where b.g=a.g and b.x>c.x", "", false},
		{"should not take the equality of another left join for the later table", "join b on b.k=c.k join c on c.g=b.g left join a d on d.k=a.k and c.k=a.k", "ON that names c" + later + "find the rows of b by an equality of the first column of a key or index with a column of an earlier table or a constant, which can give other rows", "join b on b.g=a.g join c on c.g=b.g left join a d on d.k=a.k and c.k=a.k where b.k=c.k", "", true},
		{"should not join a later table first that finds no rows there", "join b on b.k=c.k join c on c.x>0 where c.g=b.g", "ON that names c" + later + "find the rows of b by an equality of the first column of a key or index with a column of an earlier table or a constant, which can give other rows", "join b on b.g=a.g join c on c.x>0 where c.g=b.g and b.k=c.k", "", true},
		{"should not leave a table in the middle without its ON", "join b on d.k=a.k join c on c.k=b.k join a d on d.x=c.x", "ON that names d" + later + "find the rows of b by an equality of the first column of a key or index with a column of an earlier table or a constant, which can give other rows", "join b on b.g=a.g join c on c.k=b.k join a d on d.k=a.k and d.x=c.x", "", true},
		{"should move a condition of a left join into the ON of the later table that needs it", "left join b on b.g=a.g and b.x<c.x left join c on c.g=b.g", "ON of a left join that names c" + later + "move the condition into the ON of c, where it decides which rows of c match", "left join b on b.g=a.g left join c on c.g=b.g and b.x<c.x", "", true},
		{"should count an equality in WHERE for the table", "join b on b.x>1 and b.x>c.x join c on c.g=a.g where b.g=a.g", "ON that names c" + later + "move the condition into WHERE for the same rows", "join b on b.x>1 join c on c.g=a.g where b.g=a.g and b.x>c.x", "", false},
		{"should join the later table of a left ON first", "left join b on b.g=a.g and b.k=c.k join c on c.k=a.k", "ON of a left join that names c" + later + "join c before b", "join c on c.k=a.k left join b on b.g=a.g and b.k=c.k", "", true},
		{"should repeat an equality of WHERE where it is all that the later table has", "join b on b.k=c.k join c on c.g=b.g where c.k=a.k", "ON that names c" + later + "join c before b; repeat the equality that finds the rows of c in its ON; of the conditions in their two ONs, write each that names b in the ON of b, each other that names c in the ON of c, and the rest in WHERE", "join c on c.k=a.k join b on b.k=c.k and c.g=b.g where c.k=a.k", "", false},
		{"should suggest an index that the later table lacks when it is first", "join b on b.k=c.k join c on c.x=a.k", "ON that names c" + later + "create an index on c(x), and join c before b", "join c on c.x=a.k join b on b.k=c.k", "c(x)", false},
		{"should suggest an index that the table lacks after the later one", "join b on b.x=c.k join c on c.k=a.k", "ON that names c" + later + "create an index on b(x), and join c before b", "join c on c.k=a.k join b on b.x=c.k", "b(x)", false},
		{"should suggest an index for both", "join b on b.x=c.k join c on c.x=a.k", "ON that names c" + later + "create an index on c(x) and one on b(x), and join c before b", "join c on c.x=a.k join b on b.x=c.k", "c(x) b(x)", false},
		{"should suggest an index for the table in its place", "join b on b.x=a.k and b.k>c.k join c on c.g=1", "ON that names c" + later + "create an index on b(x), and move the condition into WHERE for the same rows", "join b on b.x=a.k join c on c.g=1 where b.k>c.k", "b(x)", false},
		{"should suggest an index that the later table lacks in its place", "join b on b.g=a.g and b.k>c.k join c on c.x=a.g", "ON that names c" + later + "create an index on c(x), and move the condition into WHERE for the same rows", "join b on b.g=a.g join c on c.x=a.g where b.k>c.k", "c(x)", false},
		{"should suggest an index for both in their places", "join b on b.x=a.k and b.k>c.k join c on c.x=b.k", "ON that names c" + later + "create an index on b(x) and one on c(x), and move the condition into WHERE for the same rows", "join b on b.x=a.k join c on c.x=b.k where b.k>c.k", "b(x) c(x)", false},
		{"should suggest one index for two tables of the same name", "join b on b.x=c.k join b c on c.x=a.k", "ON that names c" + later + "create an index on b(x), and join c before b", "join b c on c.x=a.k join b on b.x=c.k", "b(x)", false},
		{"should count the condition that moves into a left ON for the later table", "left join b on b.g=a.g and b.k=c.k left join c on c.x>b.x", "ON of a left join that names c" + later + "move the condition into the ON of c, where it decides which rows of c match", "left join b on b.g=a.g left join c on c.x>b.x and b.k=c.k", "", true},
		{"should ask for an equality of a later table without one", "join b on b.g=a.g and b.k>c.k join c on c.x>0", "ON that names c" + later + "move the condition into WHERE, and find the rows of c by an equality in its ON of the first column of a key or index with a column of an earlier table or a constant, which can give other rows", "join b on b.g=a.g join c on c.x>0 and c.k=1 where b.k>c.k", "", true},
		{"should leave an equality that a left join does not use to the next refusal", "join b on b.g=a.g and b.k>c.k left join c on c.x>0 where c.k=a.k", "ON that names c" + later + "move the condition into WHERE for the same rows", "join b on b.g=a.g join c on c.x>0 where c.k=a.k and b.k>c.k", "", false},
		{"should ask for an equality in the ON of a left join", "left join b on b.k=c.k join c on c.g=b.g", "ON of a left join that names c" + later + "find the rows of b by an equality in its ON of the first column of a key or index with a column of an earlier table or a constant, which can give other rows", "left join b on b.g=a.g join c on c.g=b.g and b.k=c.k", "", true},
		{"should ask for an equality of a later table that only another left join pins", "join b on b.g=a.g and b.k>c.k join c on c.x>0 left join a d on d.k=a.k and c.k=a.k", "ON that names c" + later + "move the condition into WHERE, and find the rows of c by an equality in its ON of the first column of a key or index with a column of an earlier table or a constant, which can give other rows", "join b on b.g=a.g join c on c.x>0 and c.k=1 left join a d on d.k=a.k and c.k=a.k where b.k>c.k", "", true},
		{"should ask for an equality of a later left table that WHERE pins without an index", "join b on b.g=a.g and b.k>c.k left join c on c.x>0 where c.x=a.k", "ON that names c" + later + "move the condition into WHERE, and find the rows of c by an equality in its ON of the first column of a key or index with a column of an earlier table or a constant, which can give other rows", "join b on b.g=a.g left join c on c.x>0 and c.k=1 where c.x=a.k and b.k>c.k", "", true},
		{"should ask for an equality of a later left table that WHERE finds NULL", "join b on b.g=a.g and b.k>c.k left join c on c.x>0 where c.g is null", "ON that names c" + later + "move the condition into WHERE, and find the rows of c by an equality in its ON of the first column of a key or index with a column of an earlier table or a constant, which can give other rows", "join b on b.g=a.g left join c on c.x>0 and c.k=1 where c.g is null and b.k>c.k", "", true},
		{"should ask for an equality of a later left table that only another left join pins", "join b on b.g=a.g and b.k>c.k left join c on c.x>0 left join a d on d.k=a.k and c.k=a.k", "ON that names c" + later + "move the condition into WHERE, and find the rows of c by an equality in its ON of the first column of a key or index with a column of an earlier table or a constant, which can give other rows", "join b on b.g=a.g left join c on c.x>0 and c.k=1 left join a d on d.k=a.k and c.k=a.k where b.k>c.k", "", true},
		{"should leave an equality in a later inner ON to the next refusal", "join b on b.g=a.g and b.k>c.k left join c on c.x>0 join a d on d.k=a.k and c.k=a.k", "ON that names c" + later + "move the condition into WHERE for the same rows", "join b on b.g=a.g join c on c.x>0 join a d on d.k=a.k and c.k=a.k where b.k>c.k", "", false},
		{"should ask for an equality and for one to be repeated", "join b on b.k>c.k join c on c.x>0 where b.g=a.g", "ON that names c" + later + "move the condition into WHERE, and repeat the equality that finds the rows of b in its ON, and find the rows of c by an equality in its ON of the first column of a key or index with a column of an earlier table or a constant, which can give other rows", "join b on b.g=a.g join c on c.x>0 and c.k=1 where b.g=a.g and b.k>c.k", "", true},
		{"should ask for an equality where a condition moves into the ON of a later table", "left join b on b.k>c.k and b.x=a.k join c on c.x>0", "ON of a left join that names c" + later + "create an index on b(x), and move the condition into the ON of c, where it decides which rows of c match, and find the rows of c by an equality in its ON of the first column of a key or index with a column of an earlier table or a constant, which can give other rows", "left join b on b.x=a.k join c on c.x>0 and b.k>c.k and c.k=1", "b(x)", true},
		{"should prefer a rewrite that needs no index", "left join b on b.g=a.g and b.k=c.k join c on c.x=a.k and c.g=1", "ON of a left join that names c" + later + "join c before b", "join c on c.x=a.k and c.g=1 left join b on b.g=a.g and b.k=c.k", "", true},
		{"should keep the ON of a left join whole where an index allows it", "left join b on b.g=a.g and b.k=c.k join c on c.x=a.k", "ON of a left join that names c" + later + "create an index on c(x), and join c before b", "join c on c.x=a.k left join b on b.g=a.g and b.k=c.k", "c(x)", true},
		{"should not join the later table first for a range of the other", "join b on b.k>c.k join c on c.k=a.k", "ON that names c" + later + "find the rows of b by an equality of the first column of a key or index with a column of an earlier table or a constant, which can give other rows", "join b on b.g=a.g join c on c.k=a.k where b.k>c.k", "", true},
		{"should not leave a later join without an ON", "left join b on b.x>0 join c on b.k=a.k where c.k=a.k", "left join without a lookup on b; the ON of a later join does not find rows of the right table; write JOIN for the same rows", "join b on b.x>0 join c on b.k=a.k where c.k=a.k", "", false},
		{"should suggest an index for the last table", "join b on b.g=a.g join c on c.x=b.x", "join without a lookup on c; create an index on c(x)", "", "c(x)", false},
		{"should suggest an index alone where an earlier table has the key", "join b on b.g=a.g join c on c.x=a.k", "join without a lookup on c; create an index on c(x)", "", "c(x)", false},
		{"should suggest an index for the last table of a left join", "left join b on b.g=a.g left join c on c.x=a.k", "left join without a lookup on c; create an index on c(x)", "", "c(x)", false},
		{"should suggest the other order of the first two tables", "join b on b.x=a.k join c on c.g=a.g", "join without a lookup on b; create an index on b(x) or write the first two tables in the other order", "", "b(x)", false},
		{"should name the first table without a lookup", "join b on b.x>a.k join c on c.x>a.k", "join without a lookup on b; pin the first column of a key or index by equality with a column of the outer table or a constant", "join b on b.x>a.k and b.g=a.g join c on c.x>a.k and c.k=1", "", true},
		{"should suggest a pin with an earlier table", "join b on b.g=a.g join c on c.k>b.k", "join without a lookup on c; " + pin, "join b on b.g=a.g join c on c.k>b.k and c.g=a.g", "", true},
		{"should suggest a pin in ON with an earlier table", "join b on b.g=a.g left join c on c.k>b.k", "left join without a lookup on c; " + strings.Replace(pin, "equality", "equality in ON", 1), "join b on b.g=a.g left join c on c.k>b.k and c.g=b.g", "", true},
		{"should suggest a column alone for an expression of two tables", "join b on b.g=a.g join c on c.k=a.k+b.k", "join without a lookup on c; an expression of an earlier row cannot supply the key; compare c.k with a column of an earlier table alone or a constant", "join b on b.g=a.g join c on c.k=a.k", "", true},
		{"should not find a left table by WHERE", "left join b on b.x>0 join c on c.k=a.k where b.k=a.k", "left join without a lookup on b; WHERE does not find rows of the right table; move the equality on b.k into ON, where it decides which rows match, or write JOIN for the same rows", "join b on b.x>0 join c on c.k=a.k where b.k=a.k", "", false},
		{"should not find a left table by a later ON", "left join b on b.x>0 join c on c.k=a.k and b.k=a.k", "left join without a lookup on b; the ON of a later join does not find rows of the right table; move the equality on b.k into its own ON, where it decides which rows match, or write JOIN for the same rows", "join b on b.x>0 join c on c.k=a.k and b.k=a.k", "", false},
		{"should ask for every key under LIMIT", "join b on b.g=a.g left join c on c.k=b.h order by a.k,b.k limit 3", "LIMIT on a join without ORDER BY on all primary keys; include a.k, b.k, c.k", "join b on b.g=a.g left join c on c.k=b.h order by a.k,b.k,c.k limit 3", "", false},
		{"should ask for every key under LIMIT without ORDER BY", "join b on b.k=a.k join c on c.k=b.k limit 3", "LIMIT on a join without ORDER BY on all primary keys; include a.k, b.k, c.k", "join b on b.k=a.k join c on c.k=b.k order by a.k,b.k,c.k limit 3", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := chained(t)
			query := func(joins string) string {
				// The advice on an order keeps the statement's own.
				list, tail := "select a.k,b.k from a ", ""
				if !strings.Contains(joins, "limit") {
					tail = " order by a.k,b.k"
				}
				return list + joins + tail
			}
			got := d.i.query(query(tc.joins))
			is.Equal(t, "not supported", got.err, got.message)
			message, _, _ := strings.Cut(strings.TrimPrefix(got.message, "s4ql: not supported: "), " (at offset")
			is.Equal(t, tc.message, message)
			for n, index := range strings.Fields(tc.index) {
				d.run(fmt.Sprintf("create index followed%v on %v", n, index)).ok()
			}
			if tc.follow == "" {
				tc.follow = tc.joins
			}
			followed := query(tc.follow)
			is.Equal(t, "", d.i.query(followed).err, followed)
			checkJoin(t, d, followed, followed)
			if !tc.other {
				is.EqualSlice(t, d.o.runAsWritten(t, query(tc.joins)).rows, d.i.query(followed).rows, "the rows of the refused statement")
			}
		})
	}

	t.Run("should name the columns where a * would follow the new order of the tables", func(t *testing.T) {
		d := chained(t)
		const joins, by = " from a join b on b.k=c.k join c on c.k=a.k", " order by only"
		for list, advice := range map[string]string{
			"*": "join c before b, and write a.*, b.*, c.* in place of * (at", "a.*,b.*,c.*": "join c before b (at", "a.k,only": "join c before b (at",
		} {
			got := d.i.query("select " + list + joins + by)
			is.True(t, strings.Contains(got.message, "; "+advice), got.message)
		}
		got := d.i.query("select a.*,b.*,c.* from a join c on c.k=a.k join b on b.k=c.k" + by)
		is.Equal(t, "", got.err, got.message)
		is.EqualSlice(t, d.o.runAsWritten(t, "select *"+joins+by).rows, got.rows)
	})

	t.Run("should not write a star for a name that two tables have", func(t *testing.T) {
		d := chained(t)
		d.run("create table e(ek int primary key) strict, without rowid").ok()
		d.run("insert into e values(1)").ok()
		got := d.i.query("select * from e x join b on b.k=X.k join c X on X.k=x.ek")
		is.True(t, strings.Contains(got.message, "; join X before b, and write the columns in the order that they have now in place of * (at"), got.message)
		const joins = " from e x join c X on X.k=x.ek join b on b.k=X.k"
		followed := d.i.query("select x.ek,b.*,X.k,X.g,X.x,X.v,X.only" + joins)
		is.Equal(t, "", followed.err, followed.message)
		is.EqualSlice(t, d.o.runAsWritten(t, "select * from e x join b on b.k=X.k join c X on X.k=x.ek").rows, followed.rows)
	})

	t.Run("should write the key of one table for a LIMIT as the statement can", func(t *testing.T) {
		d := chained(t)
		d.run(`create table "p q"("a-b" int primary key,x int) strict, without rowid`).ok()
		for list, key := range map[string]string{`"a-b"`: `"a-b"`, `"p q".x`: `"p q"."a-b"`} {
			src := "select " + list + ` from "p q"`
			got := d.i.query(src + " limit 1")
			is.True(t, strings.Contains(got.message, "such as its primary key "+key+" (at"), got.message)
			is.Equal(t, "", d.i.query(src+" order by "+key+" limit 1").err)
		}
	})

	t.Run("should write the keys for a LIMIT as the statement can", func(t *testing.T) {
		d := chained(t)
		const src = "select x.k from a x join a \"or\" on \"or\".k=x.k join a z on z.k=x.k"
		_, keys, ok := strings.Cut(d.i.query(src+" limit 1").message, "; include ")
		is.True(t, ok)
		keys, _, _ = strings.Cut(keys, " (at")
		is.Equal(t, "x.k, \"or\".k, z.k", keys)
		checkJoin(t, d, src+" order by "+keys+" limit 1", src+" order by "+keys+" limit 1")
	})

	t.Run("should follow the other order of the first two tables", func(t *testing.T) {
		d := chained(t)
		const list, tail = "select a.k,b.k,c.k from ", " join c on c.g=a.g order by a.k,b.k,c.k"
		checkJoin(t, d, list+"b join a on b.x=a.k"+tail, list+"a join b on b.x=a.k"+tail)
	})

	// In the ON of the left join, the condition on b would decide what matches there.
	t.Run("should keep a condition on an earlier table out of a left join when two others change places", func(t *testing.T) {
		d := chained(t)
		const list, order = "select a.k,b.k,c.k,d.k from a left join b on b.k=a.k ", " order by a.k,b.k,c.k,d.k"
		refused := d.i.query(list + "join c on d.k=a.k and b.x=5 join a d on c.k=d.k" + order)
		is.True(t, strings.Contains(refused.message, "join d before c; of the conditions in their two ONs, write each that names c in the ON of c, each other that names d in the ON of d, and the rest in WHERE"), refused.message)
		checkJoin(t, d, list+"join a d on d.k=a.k join c on c.k=d.k where b.x=5"+order, list+"join c on d.k=a.k and b.x=5 join a d on c.k=d.k"+order)
	})

	t.Run("should not take random bytes for a value that finds the rows", func(t *testing.T) {
		d := chained(t)
		d.run("create index bv on b(v)").ok()
		const list, on, order = "select a.k,b.k,c.k from a ", "join b on b.k=c.k and b.v=hex(randomblob(2))", " order by a.k,b.k,c.k"
		refused := d.i.query(list + on + " join c on c.k=a.k" + order)
		is.True(t, strings.Contains(refused.message, "names c, a table after its join; join c before b (at"), refused.message)
		got := d.i.query(list + "join c on c.k=a.k " + on + order)
		is.Equal(t, "", got.err, got.message)
	})

	t.Run("should refuse what SQLite refuses for an ON to its right", func(t *testing.T) {
		d := chained(t)
		for _, q := range []string{
			"select a.k from a left join b on b.g=a.g and b.k=c.k left join c on c.k=a.k",
			// Not even where WHERE rejects the row of NULLs, so that an inner join would give the same rows.
			"select a.k from a left join b on b.g=a.g and b.k=c.k join c on c.k=a.k where b.k=1",
		} {
			is.Equal(t, "1/1: ON clause references tables to its right", d.o.runAsWritten(t, q).err, q)
			is.Equal(t, "not supported", d.i.query(q).err, q)
		}
	})
}

// TestJoinChainAdvice follows the advice of the refusals of the statement pass for forms that have a chain
// instead.
func TestJoinChainAdvice(t *testing.T) {
	d := chained(t)
	const total = " order by a.k,b.k,c.k"
	for _, tc := range []struct{ refused, start, follow string }{
		{"select a.k,b.k,c.k from a join (b join c on c.g=b.h) on b.g=a.g" + total, "join in parentheses; write the tables one after another without them, and the ON that follows them after their first table (at", "select a.k,b.k,c.k from a join b on b.g=a.g join c on c.g=b.h" + total},
		{"select a.k,b.k,c.k from a join (b left join c on c.g=b.h) on b.g=a.g" + total, "join in parentheses; write the tables one after another without them, and the ON that follows them after their first table (at", "select a.k,b.k,c.k from a join b on b.g=a.g left join c on c.g=b.h" + total},
		{"select a.k,b.k,c.k from (a left join b on b.g=a.g) left join c on c.g=b.h" + total, "join in parentheses; write the tables one after another without them (at", "select a.k,b.k,c.k from a left join b on b.g=a.g left join c on c.g=b.h" + total},
		{"select a.k,b.k,c.k from ((a join b on b.g=a.g) join c on c.g=b.h)" + total, "join in parentheses; write the tables one after another without them (at", "select a.k,b.k,c.k from a join b on b.g=a.g join c on c.g=b.h" + total},
		{"select a.k,b.k,c.k from a join (b right join c on c.k=b.k) on c.g=a.g" + total, "RIGHT join; ", "select a.k,b.k,c.k from a join c on c.g=a.g left join b on c.k=b.k" + total},
	} {
		_, err := stmt.Check(tc.refused)
		is.True(t, err != nil && strings.HasPrefix(err.Error(), "s4ql: not supported: "+tc.start), fmt.Sprint(tc.refused, err))
		got, want := d.i.query(tc.follow), d.o.runAsWritten(t, tc.refused)
		is.Equal(t, "", got.err+want.err, tc.follow)
		is.EqualSlice(t, want.rows, got.rows, tc.follow)
	}

	t.Run("should follow two refusals where the ON after the parentheses names their second table", func(t *testing.T) {
		const list, refused = "select a.k,b.k,c.k from a ", "join (b join c on c.x=b.k) on c.g=a.g"
		first, second := d.i.query(list+refused+total), d.i.query(list+"join b on c.g=a.g join c on c.x=b.k"+total)
		is.True(t, strings.Contains(first.message, "and the ON that follows them after their first table"), first.message)
		is.True(t, strings.Contains(second.message, "ON that names c, a table after its join; join c before b; of the conditions in their two ONs, write each that names b in the ON of b, each other that names c in the ON of c"), second.message)
		got := d.i.query(list + "join c on c.g=a.g join b on c.x=b.k" + total)
		is.Equal(t, "", got.err, got.message)
		is.EqualSlice(t, d.o.runAsWritten(t, list+refused+total).rows, got.rows)
	})

	t.Run("should read a subquery with a join first, and write its value", func(t *testing.T) {
		for _, tc := range []struct{ before, sub, after string }{
			{"select k from a where g=(", "select b.g from b join c on c.k=b.h where c.k=2", ") order by k"},
			{"select k from a where g=(", "select max(b.h) from b join c on c.k=b.h", ") order by k"},
			{"select k from a where exists (", "select b.k from b join c on c.k=b.h where c.k=2", ") order by k"},
			{"select k from a where g=(", "select b.g from b join c on c.k=b.h where c.k=99", ") order by k"},
			{"select k from a where exists (", "select b.k from b join c on c.k=b.h where c.k=1", ") order by k"},
			{"select k from a where exists (", "select b.k from b join c on c.k=b.h where c.k=99", ") order by k"},
			{"delete from a where g=(", "select b.g from b join c on c.k=b.h where c.k=2", ")"},
			{"update a set x=7 where exists (", "select b.k from b join c on c.k=b.h where c.k=2", ")"},
		} {
			refused := tc.before + tc.sub + tc.after
			_, err := stmt.Check(refused)
			is.True(t, err != nil && strings.Contains(err.Error(), "; run the subquery first as a SELECT of its own in the same transaction, and write a parameter for the value of its only row, NULL without a row, or ? = 1 for EXISTS"), fmt.Sprint(refused, err))
			d := chained(t)
			first := d.i.query(tc.sub)
			is.Equal(t, "", first.err, tc.sub)
			before, exists := strings.CutSuffix(tc.before, "exists (")
			follow, args := before+"? = 1"+strings.TrimPrefix(tc.after, ")"), []any{int64(min(len(first.rows), 1))}
			if !exists {
				follow, args = strings.TrimSuffix(tc.before, "(")+"?"+strings.TrimPrefix(tc.after, ")"), []any{nil}
				if len(first.rows) > 0 {
					args = []any{number(t, first.rows[0])}
				}
			}
			got, want := d.i.queryValues(follow, values(args)), d.o.runAsWritten(t, refused)
			is.Equal(t, "", got.err+want.err, follow, got.message)
			is.EqualSlice(t, want.rows, got.rows, follow)
			d.run("select * from a order by k").ok()
		}
	})

	t.Run("should read the keys for a subquery that names a table outside it", func(t *testing.T) {
		d := chained(t)
		const joined = "select a.k from a join b on b.g=a.g join c on c.g=b.h order by a.k"
		for _, tc := range []struct{ refused, keys, follow string }{
			{"select a.k, exists (select b.k from b join c on c.g=b.h where b.g=a.g) from a order by a.k", joined, "select k, k in (?) from a order by k"},
			{"select a.k from a where 2<(select count(*) from b join c on c.g=b.h where b.g=a.g) order by a.k",
				"select a.k from a join b on b.g=a.g join c on c.g=b.h group by a.k having count(*)>2 order by a.k", "select k from a where k in (?) order by k"},
			{"select a.k from a where 0=(select count(*) from b join c on c.g=b.h where b.g=a.g) order by a.k",
				"select a.k from a left join b on b.g=a.g left join c on c.g=b.h group by a.k having count(c.k)=0 order by a.k", "select k from a where k in (?) order by k"},
			{"update a set x=8 where 0<(select count(*) from b join c on c.g=b.h where b.g=a.g)", joined, "update a set x=8 where k in (?)"},
			{"delete from a where 0<(select count(*) from b join c on c.g=b.h where b.g=a.g)", joined, "delete from a where k in (?)"},
		} {
			_, err := stmt.Check(tc.refused)
			is.True(t, err != nil && strings.Contains(err.Error(), " that names a table outside it; read the rows of the statement around it first, in the same transaction, without any LIMIT, DISTINCT, GROUP BY, or aggregate, run the subquery for each of them with the columns of the row as arguments, and decide and compute with its value in the application"), fmt.Sprint(tc.refused, err))
			first := d.i.query(tc.keys)
			is.Equal(t, "", first.err, tc.keys)
			is.True(t, len(first.rows) > 0, tc.keys)
			var args []int64
			for _, row := range first.rows {
				args = append(args, number(t, row))
			}
			follow := strings.Replace(tc.follow, "?", strings.TrimSuffix(strings.Repeat("?,", len(args)), ","), 1)
			got, want := d.i.query(follow, args...), d.o.runAsWritten(t, tc.refused)
			is.Equal(t, "", got.err+want.err, follow, got.message)
			is.EqualSlice(t, want.rows, got.rows, tc.follow)
			d.run("select * from a order by k").ok()
		}
	})

	t.Run("should read the tables around a right join after another by two statements", func(t *testing.T) {
		const refused = "select a.k,b.k,c.k from a join b on b.g=a.g right join c on c.g=b.h order by c.k,a.k,b.k"
		_, err := stmt.Check(refused)
		is.True(t, err != nil && strings.Contains(err.Error(), "RIGHT join after another join; read its table in a SELECT of its own, and the others in a second SELECT of the same transaction, by the keys that this one gives"))
		var rows []string
		for _, row := range d.i.query("select k,g from c order by k").rows {
			k, g, _ := strings.Cut(row, ",")
			n := len(rows)
			if g != "null" {
				second := d.i.query("select a.k,b.k from a join b on b.g=a.g where b.h=" + g + " order by a.k,b.k")
				is.Equal(t, "", second.err)
				for _, pair := range second.rows {
					rows = append(rows, pair+","+k)
				}
			}
			if len(rows) == n {
				rows = append(rows, "null,null,"+k)
			}
		}
		is.EqualSlice(t, d.o.runAsWritten(t, refused).rows, rows)
	})

	t.Run("should read a ninth table by a second statement", func(t *testing.T) {
		from, eighth := " from a t1", ""
		for i := 2; i <= 9; i++ {
			eighth = from
			from += fmt.Sprintf(" join a t%v on t%[1]v.k=t%v.k", i, i-1)
		}
		_, err := stmt.Check("select t9.v" + from)
		is.True(t, err != nil && strings.Contains(err.Error(), "join the first 8, and read the others in a second SELECT of the same transaction, by the keys that this one gives"))
		var rows []string
		for _, k := range d.i.query("select t8.k" + eighth + " order by t8.k").rows {
			rows = append(rows, d.i.query("select v from a where k="+k).rows...)
		}
		is.EqualSlice(t, d.o.runAsWritten(t, "select t9.v"+from+" order by t9.k").rows, rows)
	})

	// The keys that the first statement gives find the rest, and the application puts the two together.
	t.Run("should read the tables of a left join in parentheses by a second statement", func(t *testing.T) {
		both := d.o.runAsWritten(t, "select a.k,b.k,c.k from a left join (b join c on c.g=b.h) on b.g=a.g where a.k<4"+total)
		first := d.i.query("select k,g from a where k<4 order by k")
		second := d.i.query("select b.g,b.k,c.k from b join c on c.g=b.h where b.g in (1,2,3) order by b.k,c.k")
		is.Equal(t, "", first.err+second.err, second.message)
		var rows []string
		for _, row := range first.rows {
			k, g, _ := strings.Cut(row, ",")
			n := len(rows)
			for _, pair := range second.rows {
				if by, keys, _ := strings.Cut(pair, ","); by == g {
					rows = append(rows, k+","+keys)
				}
			}
			if len(rows) == n {
				rows = append(rows, k+",null,null")
			}
		}
		is.EqualSlice(t, both.rows, rows)
	})
}

// number of a row of one integer.
func number(t *testing.T, row string) int64 {
	t.Helper()
	var n int64
	_, err := fmt.Sscan(row, &n)
	is.NotError(t, err)
	return n
}

func TestJoinChainEvent(t *testing.T) {
	h := &events{}
	d := &duo{t: t, i: newInstance(t, engine.Options{Logger: slog.New(h)}), o: newOracle(t)}
	for _, src := range []string{
		"create table a(k int primary key,g int) strict, without rowid", "create table b(k int primary key,g int) strict, without rowid",
		"create index bg on b(g)", "insert into a values(1,1)", "insert into a values(2,2)", "insert into a values(3,null)", "insert into a values(4,1)",
		"insert into b values(1,1)", "insert into b values(2,1)", "insert into b values(3,9)",
	} {
		d.run(src).ok()
	}
	for _, tc := range []struct {
		name, q string
		want    map[string]string
	}{
		{"should name each join and count the lookups and the rows without a match of all", "select a.k,b.k,c.k from a left join b on b.g=a.g left join a c on c.k=b.k", map[string]string{
			"statement.table": "a", "statement.access": "full_scan", "statement.direction": "forward", "statement.join.kind": "left,left", "statement.join.table": "b,a",
			"statement.join.access": "index,primary_key", "statement.join.index": "bg,", "statement.join.direction": "backward,forward",
			"statement.join.lookups": "7", "statement.join.table_lookups": "3,4", "statement.join.unmatched": "4", "statement.rows_read": "12"}},
		{"should count the rows without a match of the left joins alone", "select a.k,b.k,c.k from a join b on b.g=a.g left join a c on c.k=b.g and c.k>1 order by c.k,b.k,a.k limit 2", map[string]string{
			"statement.join.kind": "inner,left", "statement.join.table_lookups": "3,4", "statement.join.unmatched": "4", "statement.order": "sorted", "statement.spool_rows": "2"}},
		{"should not count rows without a match without a left join", "select count(*) from a join b on b.g=a.g join b c on c.k=b.k", map[string]string{
			"statement.join.kind": "inner,inner", "statement.join.lookups": "7", "statement.join.table_lookups": "3,4", "statement.join.unmatched": "", "statement.join.direction": "", "statement.direction": ""}},
		{"should leave out a direction that ORDER BY fixes", "select a.k from a join b on b.g=a.g join b c on c.g=b.g order by a.k,b.k", map[string]string{
			"statement.order": "delivered", "statement.direction": "", "statement.join.direction": ",forward", "statement.join.index": "bg,bg", "statement.spool_rows": ""}},
		{"should look nothing up for a first table without rows", "select a.k from a join b on b.g=a.g join b c on c.g=b.g where 1=0", map[string]string{
			"statement.access": "none", "statement.join.lookups": "0", "statement.join.table_lookups": "0,0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d.i.e.SetSeed(drawn(false, true, false))
			is.Equal(t, "", d.i.query(tc.q).err)
			ev, _ := h.last(t)
			for k, v := range tc.want {
				is.Equal(t, v, ev[k], k)
			}
		})
	}
	is.Equal(t, "", d.i.query("select a.k from a join b on b.g=a.g").err)
	ev, _ := h.last(t)
	_, ok := ev["statement.join.table_lookups"]
	is.True(t, !ok)
}

func TestJoinChainEmptyAndWrites(t *testing.T) {
	d := newDuo(t, 0, "create table a(k int primary key) strict, without rowid", "create table b(k int primary key,g int) strict, without rowid", "create table c(k int primary key,g int) strict, without rowid", "create index bg on b(g)")
	check := func(rows string) {
		t.Helper()
		const from, total = " from a left join b on b.g=a.k left join c on c.k=b.k", " order by a.k,b.k,c.k"
		checkJoin(t, d, "select a.k,b.k,c.g"+from+total, "select a.k,b.k,c.g"+from+total)
		is.Equal(t, rows, strings.Join(d.i.query("select a.k,b.k,c.g"+from+total).rows, " "))
		for _, q := range []string{
			"select count(*),count(b.k),sum(c.g)" + from,
			"select c.g,count(*)" + from + " group by c.g order by c.g",
			"select a.k,b.k,c.k from a join b on b.g=a.k join c on c.k=b.k" + total,
			"select a.k,b.k,c.k from a left join b on b.g=a.k join c on c.k=b.k" + total,
			"select a.k,b.k,c.k from a join b on b.g=a.k left join c on c.k=b.k" + total,
		} {
			checkJoin(t, d, q, q)
		}
	}
	check("")
	d.run("insert into c values(1,1)").ok()
	d.run("insert into b values(1,1)").ok()
	check("")
	d.run("delete from c").ok()
	is.NotError(t, d.i.c.Begin(t.Context()))
	is.Equal(t, "", d.o.runAsWritten(t, "begin").err)
	d.run("insert into a values(1)").ok()
	d.run("insert into a values(2)").ok()
	check("1,1,null 2,null,null")
	d.run("insert into c values(1,7)").ok()
	check("1,1,7 2,null,null")
	d.run("update b set g=2").ok()
	check("1,null,null 2,1,7")
	is.NotError(t, d.i.c.Commit(t.Context()))
	is.Equal(t, "", d.o.runAsWritten(t, "commit").err)
	check("1,null,null 2,1,7")
}

func TestJoinChainRecordLength(t *testing.T) {
	d := newDuo(t, 1000, "create table t(k int primary key,v text) strict, without rowid")
	d.run("insert into t values(1,?)", strings.Repeat("x", 400)).ok()
	const from = " from t a join t b on b.k=a.k left join t c on c.k=b.k order by "
	for list, fails := range map[string]bool{"a.v,b.k,c.v": false, "a.v,b.v,c.v": true, "a.v,b.v,lower(c.v)": true} {
		q := "select " + list + from + "c.k,b.k,a.k"
		checkJoin(t, d, q, q)
		is.Equal(t, fails, d.i.query(q).err == "18/18: string or blob too big", q)
	}
	// The loops deliver this order, so no record of a sort holds the three texts.
	is.Equal(t, "", d.i.query("select a.v,b.v,c.v"+from+"a.k,b.k,c.k").err)
}

// TestJoinChainRowsRead checks that each table is found by all the columns that an ON pins, of whichever
// earlier tables, and by a bound from an earlier row.
func TestJoinChainRowsRead(t *testing.T) {
	h := &events{}
	d := &duo{t: t, i: newInstance(t, engine.Options{Logger: slog.New(h)}), o: newOracle(t)}
	for _, src := range []string{
		"create table a(k int primary key,g int) strict, without rowid", "create table b(k int primary key,g int) strict, without rowid",
		"create table c(k int primary key,x int,y int) strict, without rowid", "create index cxy on c(x,y)",
		"insert into a values(1,1)", "insert into a values(2,2)", "insert into a values(3,null)",
		"insert into b values(1,1)", "insert into b values(2,2)", "insert into b values(3,1)",
		"insert into c values(1,1,1)", "insert into c values(2,1,2)", "insert into c values(3,2,2)", "insert into c values(4,2,null)", "insert into c values(5,1,1)", "insert into c values(6,null,1)",
	} {
		d.run(src).ok()
	}
	for _, tc := range []struct {
		on, where    string
		lookups      string
		access, name string
		read         int
	}{
		{"c.x=a.g and c.y=b.g", "", "3,2", "primary_key,index", ",cxy", 3 + 3 + 3},
		{"c.y=b.g and c.x=a.g", "", "3,2", "primary_key,index", ",cxy", 3 + 3 + 3},
		{"c.x=a.g", "", "3,2", "primary_key,index", ",cxy", 3 + 3 + 5},
		{"c.x=a.g and c.y>b.g", "", "3,2", "primary_key,index", ",cxy", 3 + 3 + 1},
		{"c.x=1 and c.y=b.g", "", "3,3", "primary_key,index", ",cxy", 3 + 3 + 5},
		{"c.k=b.k and a.k>1", "", "2,2", "primary_key,primary_key", "", 2 + 2 + 2},
		{"c.k=b.k and b.k<>2", "", "3,2", "primary_key,primary_key", "", 3 + 3 + 2},
		{"c.k=b.k", "b.k<>2", "3,2", "primary_key,primary_key", "", 3 + 3 + 2},
		{"c.k=b.k", "a.k>1", "2,2", "primary_key,primary_key", "", 2 + 2 + 2},
	} {
		q := "select a.k,b.k,c.k from a join b on b.k=a.k join c on " + tc.on
		if tc.where != "" {
			q += " where " + tc.where
		}
		q += " order by a.k,b.k,c.k"
		checkJoin(t, d, q, q)
		ev, _ := h.last(t)
		is.Equal(t, tc.lookups, ev["statement.join.table_lookups"], q)
		is.Equal(t, tc.access, ev["statement.join.access"], q)
		is.Equal(t, tc.name, ev["statement.join.index"], q)
		is.Equal(t, fmt.Sprint(tc.read), ev["statement.rows_read"], q)
	}
}

// TestJoinChainDifferences pins the errors that the engine gives where a plan of SQLite never computes
// them. Its rows are SQLite's in each.
func TestJoinChainDifferences(t *testing.T) {
	d := newDuo(t, 1000, "create table a(k int primary key,v text) strict, without rowid", "create table b(k int primary key,v text) strict, without rowid", "create index bv on b(v)", "create table empty(k int primary key) strict, without rowid")
	for _, table := range []string{"a", "b"} {
		d.run("insert into " + table + " values(1,'ok')").ok()
		d.run("insert into "+table+" values(2,?)", strings.Repeat("x", 700)).ok()
	}
	for _, tc := range []struct{ name, q, rows string }{
		{"should test every row of the first table where SQLite stops for an empty table at the end", "select a.k from a join b on b.v=a.v join empty e on e.k=b.k where hex(a.v)<>'x'", ""},
		{"should run a left join in the middle that SQLite leaves out", "select a.k,c.k from a left join b on b.k=a.k and hex(b.v)<>'x' left join a c on c.k=a.k order by a.k,c.k", "1,1 2,2"},
		{"should test every row of the first table where SQLite finds its row by a constant of a later one", "select a.k,c.k from a join b on b.k=1 and b.k=a.k left join a c on c.k=b.k where hex(a.v)<>'x'", "1,1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			is.Equal(t, "18/18: string or blob too big", d.i.query(tc.q).err)
			got := d.o.runAsWritten(t, tc.q)
			is.Equal(t, "", got.err)
			is.Equal(t, tc.rows, strings.Join(got.rows, " "))
		})
	}
	d.run("select a.k,c.k from a join b on b.k=1 and b.k=a.k left join a c on c.k=b.k where hex(a.v)<>'x' and a.k=1").ok()
}
