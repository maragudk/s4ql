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
	// is the plan of SQLite 3.54.1, and another version may choose another.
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
	return "select " + list + stmttest.NestedLoops("select * from a order by "+outer, "select * from b order by "+inner, []string{on}, where)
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

// joinTable gives the columns and the indexes of the table n of o, or none for the inner table of a
// select of one.
func (o *oracle) joinTable(t testing.TB, n stmt.Name) stmttest.JoinTable {
	t.Helper()
	if n.Raw == "" {
		return stmttest.JoinTable{}
	}
	table, columns := o.columns(t, n.Value)
	_, indexes := o.tableIndexes(t, table, columns)
	return stmttest.JoinTable{Columns: columns, Indexes: indexes}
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
	_, err := stmttest.PlanJoin(p.o.named(p.t, s), args, p.o.joinTable(p.t, s.Table), p.o.joinTable(p.t, s.Join.Table), nil, p.o.joinRows(p.t))
	return err == nil
}

// unmodelled judges what a comparison of the rows with SQLite's as a multiset leaves open, for the answer a
// to the select of c that no model holds: the order of the rows, where ORDER BY is total, and that the
// text has an operator or a sum that can fail as a fails.
func (p *pair) unmodelled(c stmttest.Call, a answer, total bool) string {
	p.t.Helper()
	fails := true
	switch {
	case a.err == "1/1: integer overflow":
		fails = strings.Contains(strings.ToLower(c.Src), "sum")
	case a.eval != nil && a.eval.Kind == expr.ErrDivisionByZero:
		fails = strings.Contains(c.Src, "/")
	case a.eval != nil && a.eval.Kind == expr.ErrOverflow:
		fails = strings.ContainsAny(c.Src, "+-*/")
	case a.eval != nil && a.eval.Kind == expr.ErrTimeRange:
		// No statement runs at a time outside the range.
		fails = false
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
	if se := o.prepare(t, c.Src); se != nil {
		if got.err != text.err {
			return fail("the engine gives %v, and SQLite %v", got, text)
		}
		if c.Names && count != nil {
			if kind := stmttest.NameErrorKind(c.Src, se.Message, se.Offset); kind != "" {
				count("names: " + kind)
			}
		}
		return ""
	}
	outer := o.joinTable(t, s.Table)
	inner := o.joinTable(t, s.Join.Table)
	if c.Names && count != nil && got.err == "" {
		for _, kind := range stmttest.NameKinds(c.Src, s, outer.Columns, inner.Columns) {
			count("names: " + kind)
		}
	}
	s = stmttest.Named(s, outer.Columns, inner.Columns)
	if forced != nil && forced.Index != "" && !slices.ContainsFunc(outer.Indexes, func(ix stmttest.TableIndex) bool { return ix.Name == forced.Index }) {
		// A path by the name of an index that the table does not have leaves the rules in place.
		forced = nil
	}
	m, err := stmttest.PlanJoin(s, args, outer, inner, forced, o.joinRows(t))
	if err != nil {
		return fail("the model of joins does not hold the statement: %v", err)
	}
	failure, err := m.Judge(joinOutcome(got, event), count)
	switch {
	case err != nil:
		return fail("the model of joins fails: %v", err)
	case failure != "":
		return fail("%v", failure)
	case got.err == "" && text.err == "" && text.String() != got.String():
		return fail("the engine gives %v, and SQLite for the text %v", got, text)
	}
	if got.err == "not supported" {
		if failure := judgeAdvice(c, got, count); failure != "" {
			return fail("%v", failure)
		}
	} else if c.Follows != "" && count != nil {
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
	if stmttest.HasOr(s) {
		prefix, what = "or: ", "select"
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
			total := stmttest.TotalJoinOrder(sel, p.o.joinTable(t, sel.Table), p.o.joinTable(t, sel.Join.Table))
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
}
