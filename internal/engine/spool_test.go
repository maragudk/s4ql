package engine_test

import (
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/s4qlpb"
)

// sortBuffers are limits of a sort in Go with which it holds every row and none.
var sortBuffers = []int64{math.MaxInt64, 0}

// aliasSorts draws selects ordered by the alias of an expression over the table of [TestEngine_sortBuffer].
type aliasSorts struct{ r *rand.Rand }

func pick[T any](r *rand.Rand, of ...T) T { return of[r.IntN(len(of))] }

// inserts of n rows with few values in each column, so that many rows tie.
func (a aliasSorts) inserts(n int) []string {
	var srcs []string
	for _, k := range a.r.Perm(n) {
		srcs = append(srcs, fmt.Sprintf("insert into t values(%d,%s,%s,%s,%s)", k-n/3,
			pick(a.r, "null", "0", "1", "-1", "2", "300", "9223372036854775807", "-9223372036854775808"),
			pick(a.r, "null", "0.0", "1.5", "-1.5", "1e300", "-1e-300", "5e-324"),
			pick(a.r, "null", "''", "'a'", "'A'", "'ab'", "'é'", "'"+strings.Repeat("long", 12)+"'"),
			pick(a.r, "null", "x''", "x'00'", "x'0000'", "x'00ff'", "x'ff'")))
	}
	return srcs
}

// draw a select without the order of its ties, and whether that order is total.
func (a aliasSorts) draw() (string, bool) {
	expressions := []string{"k + 1", "-k", "r * -1", "-r", "s || 'x'", "lower(s)", "hex(b)", "i is null", "k > 2", "s || s", "k - k", "r + 0.5"}
	if a.r.IntN(8) == 0 {
		// Some rows fail.
		expressions = append(expressions, "i + 1", "7 / (k - 3)", "-i")
	}
	fields := []string{"k", "i", "r", "s", "b"}
	a.r.Shuffle(len(fields), func(i, j int) { fields[i], fields[j] = fields[j], fields[i] })
	fields = fields[:1+a.r.IntN(5)]
	var order []string
	plain := []string{"i", "r", "s", "b"}
	a.r.Shuffle(len(plain), func(i, j int) { plain[i], plain[j] = plain[j], plain[i] })
	dir := func(s string) string { return s + pick(a.r, "", " asc", " desc") }
	for i := range 1 + a.r.IntN(3) {
		alias := fmt.Sprint("n", i)
		fields = append(fields, pick(a.r, expressions...)+" as "+alias)
		order = append(order, dir(alias))
		if a.r.IntN(4) == 0 {
			order = append(order, dir(plain[i]))
		}
	}
	q := "select " + strings.Join(fields, ", ") + " from t" + pick(a.r, "", " where k >= 0", " where i is not null", " where k > 1 and s >= 'a'", " where k > 1000")
	if a.r.IntN(2) == 0 {
		return q + " order by " + strings.Join(order, ", "), false
	}
	order = slices.Insert(order, a.r.IntN(len(order)+1), dir("k"))
	return q + " order by " + strings.Join(order, ", ") + fmt.Sprint(" limit ", pick(a.r, 0, 1, 2, 5, 40)), true
}

// drain the rows of the query src, each as its values, up to its error.
func (i *instance) drain(src string) (all []string, err error) {
	rows, err := i.c.Query(i.t.Context(), src)
	if err != nil {
		return nil, err
	}
	for row, err := range rows.All() {
		if err != nil {
			return all, err
		}
		values := make([]string, len(row))
		for j, v := range row {
			values[j] = valueText(i.t, v)
		}
		all = append(all, strings.Join(values, ","))
	}
	return all, nil
}

func (a aliasSorts) path() engine.Path {
	p := pick(a.r, engine.Path{Full: true}, engine.Path{Primary: true}, engine.Path{Index: "ti"}, engine.Path{Index: "ts"})
	p.Backward = a.r.IntN(2) == 0
	p.Forward = !p.Backward
	return p
}

// TestEngine_sortBuffer runs the same sorts with every row in Go, with none, and with the first few,
// and requires the same rows, errors, refusals, and counts, and those of SQLite.
func TestEngine_sortBuffer(t *testing.T) {
	var sorted, refused, failed, spilled int
	for seed, spoolLimit := range []int64{0, 0, 120, 700, 2000} {
		a := aliasSorts{rand.New(rand.NewPCG(uint64(seed), 7))}
		h := &events{}
		d := &duo{t: t, i: newInstance(t, engine.Options{}), o: newOracle(t)}
		d.i.spoolLimit = spoolLimit
		d.i.restart(true, engine.Options{Logger: slog.New(h)})
		for _, src := range append([]string{
			"create table t(k int primary key, i int, r real, s text, b blob) strict, without rowid",
			"create index ti on t(i desc, k)",
			"create index ts on t(s)",
		}, a.inserts(10+seed*9)...) {
			d.run(src).ok()
		}
		for range 60 {
			q, total := a.draw()
			path := a.path()
			d.i.e.SetPath(path)
			run := func(buffer int64) (rows []string, bytes int64, text string, err error) {
				d.i.e.SetSortBuffer(buffer)
				rows, err = d.i.drain(q)
				ev, _ := h.last(t)
				_, _ = fmt.Sscan(ev["statement.spool_bytes"], &bytes)
				return rows, bytes, fmt.Sprintf("%q %v %v %v", rows, err, ev["statement.spool_rows"], ev["statement.spool_bytes"]), err
			}
			rows, bytes, want, err := run(0)
			buffers := []int64{math.MaxInt64, 1 + a.r.Int64N(600)}
			if bytes > 0 {
				// One byte under what the statement ends with, that, and one over.
				buffers = append(buffers, bytes-1, bytes, bytes+1)
				spilled++
			}
			for _, buffer := range buffers {
				_, _, got, _ := run(buffer)
				is.Equal(t, want, got, fmt.Sprint(q, " with ", buffer, " via ", path, ", spool limit ", spoolLimit))
			}
			if err != nil {
				is.Equal(t, 0, len(rows))
				var evaluation *expr.Error
				switch {
				case errors.Is(err, core.ErrSpoolLimit):
					is.True(t, spoolLimit > 0, q)
					refused++
				case errors.As(err, &evaluation):
					failed++
				default:
					is.NotError(t, err, q)
				}
				continue
			}
			tie := ""
			if !total {
				tie = ", k"
				if path.Backward {
					tie = ", k desc"
				}
			}
			oracle := d.o.runAsWritten(t, q+tie)
			is.Equal(t, "", oracle.err, q)
			is.EqualSlice(t, oracle.rows, rows, q)
			sorted++
		}
	}
	is.True(t, sorted > 150 && refused > 20 && failed > 5 && spilled > 150, fmt.Sprint(sorted, refused, failed, spilled))
}

// TestEngine_sortBufferRandom checks that a sort draws one value for each row, which orders the row
// and is its result, also if the rows move out of Go between.
func TestEngine_sortBufferRandom(t *testing.T) {
	d := newDuo(t, 0, "create table t(k int primary key) strict, without rowid")
	for k := range 9 {
		d.run(fmt.Sprintf("insert into t values(%d)", k)).ok()
	}
	d.i.random.count()
	for _, tail := range []string{"n", "n desc", "n, k limit 5"} {
		for _, buffer := range []int64{0, 1, 100, 200, math.MaxInt64} {
			d.i.e.SetSortBuffer(buffer)
			before, _ := d.i.random.drawn()
			got := d.i.query("select hex(randomblob(4)) as n from t order by " + tail)
			after, _ := d.i.random.drawn()
			is.Equal(t, "", got.err, got.message)
			is.Equal(t, 9, after-before, tail)
			// Each draw gives its number, the lowest byte first.
			var want []string
			for draw := before + 1; draw <= after; draw++ {
				want = append(want, fmt.Sprintf(`"%02X%02X0000"`, byte(draw), byte(draw>>8)))
			}
			slices.Sort(want)
			switch tail {
			case "n desc":
				slices.Reverse(want)
			case "n, k limit 5":
				want = want[:5]
			}
			is.EqualSlice(t, want, got.rows, fmt.Sprint(tail, " with ", buffer))
		}
	}
}

// TestEngine_wideSortLimit sorts by more terms than the spool has columns for, so that they are
// packed into one key. A key that the budget has no room for is not built whole. It fails the
// statement only if its row would be kept.
func TestEngine_wideSortLimit(t *testing.T) {
	const size, spoolLimit = 8 << 20, 6 << 20
	i := newInstance(t, engine.Options{})
	i.spoolLimit = spoolLimit
	i.restart(true, engine.Options{})
	is.Equal(t, "", i.exec("create table t(k int primary key,b blob) strict, without rowid").err)
	insert := func(k int64, b []byte) {
		is.Equal(t, "", i.execValues("insert into t values(?,?)", values([]any{k, b})).err)
	}
	insert(0, []byte("b"))
	insert(1, make([]byte, size))
	insert(2, []byte("b"))
	// Each of these packed keys takes half of the limit, so only one row fits at a time, and the last
	// two differ at their ends alone.
	zeros := string(make([]byte, spoolLimit/4))
	insert(3, []byte("d"+zeros))
	insert(4, []byte("c"+zeros+"b"))
	insert(5, []byte("c"+zeros+"a"))
	var fields, order strings.Builder
	for x := range 1000 {
		fmt.Fprintf(&fields, "k - k as x%d, ", x)
		fmt.Fprintf(&order, "x%d, ", x)
	}
	allocated := func(q string) (int64, error) {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, err := i.drain(q)
		runtime.ReadMemStats(&after)
		return int64(after.TotalAlloc - before.TotalAlloc), err
	}
	i.e.SetPath(engine.Path{Forward: true})
	for _, buffer := range sortBuffers {
		i.e.SetSortBuffer(buffer)
		sorted := func(where, tail string) string {
			return "select " + fields.String() + "k from t where " + where + " order by " + order.String() + tail
		}
		for _, tail := range []string{"b, k", "b, k limit 1", "k, b limit 1"} {
			// The same statement reads the row and drops it before the sort, so the difference is the
			// sort's alone, without the thousand terms, whose cost depends on the build.
			unsorted, err := allocated(sorted("k = 1 and b = x'00'", tail))
			is.NotError(t, err)
			n, err := allocated(sorted("k = 1", tail))
			is.Error(t, core.ErrSpoolLimit, err)
			// The key would hold each zero byte of b as two bytes.
			is.True(t, n < unsorted+size, fmt.Sprint(n, " bytes allocated, and ", unsorted, " without the sort"))
		}
		is.Equal(t, 1, len(i.query(sorted("k = 2", "b, k")).rows))
		// Row 0 comes first, and the long key of row 1 loses to it.
		for _, tail := range []string{"k, b limit 1", "b desc, k limit 1"} {
			got := i.query(sorted("k <= 1", tail))
			is.Equal(t, "", got.err, got.message)
			is.Equal(t, 1, len(got.rows))
			is.True(t, strings.HasSuffix(got.rows[0], "0"), got.rows[0])
		}
		_, err := i.drain(sorted("k <= 1", "b, k limit 1"))
		is.Error(t, core.ErrSpoolLimit, err)
		got := i.query(sorted("k > 2", "b, k limit 1"))
		is.Equal(t, "", got.err, got.message)
		is.Equal(t, 1, len(got.rows))
		is.True(t, strings.HasSuffix(got.rows[0], "5"), got.rows[0])
		_, err = i.drain(sorted("k > 2", "b, k"))
		is.Error(t, core.ErrSpoolLimit, err)
	}
}

// SQLite's record of a row that it sorts for a GROUP BY has a value once for each term of the text, also where a body
// gives several terms one value.
func TestEngine_repeatedGroupTerms(t *testing.T) {
	const tooBig = "18/18: string or blob too big"
	setup := []string{
		"create table t (k int primary key, s text, n int) strict, without rowid", "insert into t values (1, '" + strings.Repeat("x", 1400) + "', 1), (2, 'b', 2)",
	}
	for _, src := range []string{
		"select count(*) from (select s, s as r, s as q from t) group by s, r, q",
		"select n, r, s, max(n) from (select s, s as r, s as q, n from t) group by q, s, n, r",
		"select count(*) from (select a, a as b, r from (select s as r, s as a from t)) group by a, b, r",
		"select min(s) from (select s, s as r, n from t) group by s, r, n order by count(*), n, s, r",
		"select max(s), min(s), max(r) from (select k, s, s as r from t) group by s, r, k order by k",
		"select max(s), min(s), max(s) from (select k + 1.0 as a, k + 1.00 as b, s from t) group by a, b order by b, a",
		"select a, max(a) from (select s as a, s as b from t) group by a, b order by b",
		"select count(*) from (select k, s as a, s as b, s as c from t) group by k order by max(a), max(b), max(c)",
		"select count(*) from (select k, s as a, s as b, s as c from t) group by k order by max(a), max(b), max(c), k limit 1",
		"select k from (select k, s as a, s as b, s as c from t) group by k order by max(a), max(b), max(c), k desc limit 2",
		"select max(q.s), min(q.s) from t as q join t as j on j.k = q.k group by q.s, q.k order by q.s, q.k",
	} {
		t.Run("should fail for the length of "+src, func(t *testing.T) {
			d := newDuo(t, 3000, setup...)
			is.Equal(t, tooBig, d.o.run(t, src).err)
			got := d.i.query(src)
			is.Equal(t, tooBig, got.err, got.String()+got.message)
		})
	}
	t.Run("should fail as SQLite does for some order of the groups, after the groups before", func(t *testing.T) {
		d := newDuo(t, 2000, "create table g (k int primary key, n int not null, s text) strict, without rowid", "create index gn on g (n, s)", "insert into g values (1, 1, 'a'), (2, 2, '"+strings.Repeat("x", 1200)+"')")
		got := d.i.query("select n, s, count(*), s, max(k) from g group by n, s order by n, s")
		is.Equal(t, tooBig, got.err, got.message)
		is.EqualSlice(t, []string{`1,"a",1,"a",1`}, got.before)
	})
	for _, src := range []string{
		"select count(*) from (select s, s as r from t) group by s, r",
		"select count(*) from (select s, s as r, s as q from t where k = 2) group by s, r, q",
		"select count(*) from (select n, n as m, s from t) group by n, m, s",
		"select count(*) from (select s, s as r from t) group by s, r order by s, r",
	} {
		t.Run("should give the groups of "+src, func(t *testing.T) {
			d := newDuo(t, 3000, setup...)
			d.draws(false, src)
		})
	}
}

func TestEngine_groupedMemory(t *testing.T) {
	const rows, length = 128, 1 << 16
	i := newInstance(t, engine.Options{})
	i.e.SetSortBuffer(math.MaxInt64)
	is.Equal(t, "", i.exec("create table t1 (v1 int primary key, v2 int not null, v3 text not null) strict, without rowid").err)
	for n := range int64(rows) {
		text := fmt.Sprintf("%04d", n) + strings.Repeat("a", length)
		is.Equal(t, "", i.execValues("insert into t1 (v1, v2, v3) values (?1, ?1, ?2)", []*s4qlpb.Value{
			s4qlpb.Value_builder{Integer: new(n)}.Build(), s4qlpb.Value_builder{Text: new(text)}.Build(),
		}).err)
	}
	held := func() int64 {
		runtime.GC()
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	for _, sql := range []string{
		"select v2 + 1, sum(v1) from t1 group by v2 + 1",
		"select substr(v3, 1, 4), sum(v1) from t1 group by substr(v3, 1, 4)",
		"select v2, sum(v1) from t1 group by v2 order by sum(v1)",
		"select substr(max(v3), 1, 4), sum(v1) from t1 group by v2 order by sum(v1)",
		"select v2, row_number() over (order by v2, v1) from t1 order by v2, v1",
	} {
		t.Run("should hold what it sorts, and not the rows that those values are from: "+sql, func(t *testing.T) {
			got, err := i.c.Query(t.Context(), sql)
			is.NotError(t, err)
			var during int64
			for _, err := range got.All() {
				is.NotError(t, err)
				if during == 0 {
					// Every row is sorted by now, and all but one are still to come.
					during = held()
				}
			}
			more := during - held()
			is.True(t, more < rows*length/4, fmt.Sprintf("%v bytes", more))
		})
	}
}
