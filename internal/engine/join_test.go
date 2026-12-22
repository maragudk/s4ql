package engine_test

import (
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"testing"

	"maragu.dev/is"
	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/expr"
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

func checkJoin(t *testing.T, d *duo, q, oracle string) {
	t.Helper()
	got := d.i.query(q)
	want := d.o.runAsWritten(t, oracle)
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
