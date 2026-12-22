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
	is.True(t, strings.Contains(d.i.query("select * from a join b on b.x=a.k").message, "index on b(x)"))
	is.True(t, strings.Contains(d.i.query("select * from a join b on b.g=a.g order by a.k limit 1").message, "a.k, b.k"))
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
