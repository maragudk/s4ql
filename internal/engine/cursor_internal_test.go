package engine

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"iter"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/core/coretest"
	"maragu.dev/s4ql/internal/host"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sim"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/store/simstore"
)

// pulledQueries are queries on the tables of [newStepped], of every operator that a query with a cursor can
// have, each with a row at least but where it says otherwise.
var pulledQueries = []string{
	"select * from t order by k",
	"select k from t where v > 10 order by k",
	"select * from t where v > 1000 order by k",
	"select v from t where k = 3",
	"select v from t where k = 30",
	"select v from t where k in (1, 3, 5) order by k",
	"select v from t where k = 1 and k = 2",
	"select k from t order by k limit 2",
	"select k from t order by k limit 6",
	"select k from t order by k limit 0",
	"select k + 1 from t where v > 10 order by k limit 2",
	// The fourth row fails, in the WHERE, in the list, and in the key of a sort.
	"select k from t where 10 / (k - 4) < 99 order by k",
	"select 10 / (k - 4) from t order by k",
	"select 10 / (k - 4) as x from t order by x",
	"select -k as x from t order by x",
	"select -k as x from t where k < 5 order by x limit 2",
	"select k from t order by random()",
	"select v, count(*) as n from t group by v order by n, v",
	"select v, sum(k) as s from t group by v order by s desc, v limit 2",
	"select t.k, u.k + 1 as x from t join u on u.k = t.v order by x, t.k",
	"select k from t union all select k from u order by 1",
	"select count(*), max(v) from t",
	"select sum(10 / (k - 4)) from t",
	"select count(*) from t having count(*) > 100",
	"select 1, 'a'",
	"select k from (select k, count(*) as n from t group by k) order by k",
	// An index holds every column that the query uses, an OR is ranges of one key, and the value is at the end of one.
	"select g, v from i where g = 1 order by v",
	"select v from i where g = 1 and v > 10 or g = 2 order by g, v, k",
	"select v from i where g = 2 or g = 1 and v < 30 order by g desc, v desc, k desc",
	"select v from i where g = 1 and v > 10 or g = 2 order by v, k",
	"select w from i where k < 3 or k > 4 order by k",
	"select max(v) from i where g = 1",
	"select min(v) from i where g = 1 and w > 100",
	"insert into t (k, v) values (7, 70), (8, 80), (9, 90) returning k, v",
	"insert into t (k, v) values (9, 90), (7, 70), (8, 80), (7, 71) on conflict (k) do update set v = excluded.v returning k, v",
	"insert into t (k, v) select k + 10, v from t order by k desc returning k",
	// Groups in the order of a key, with one that WHERE empties, one that HAVING leaves out, and an error in the
	// last row of a group, in the first of the next one, in HAVING, in the list, and in a call.
	"select v, count(*) from t group by v order by v",
	"select v, count(*), max(k) from t where k <> 3 group by v order by v desc",
	"select k, count(*) from t where k > 100 group by k order by k",
	"select g, count(*), sum(v), min(w), max(w) from i group by g order by g",
	"select g, v, count(*) as n from i where w > 100 group by g, v order by g, v",
	"select g, count(*) from i group by g having count(*) < 3 order by g",
	"select g from i group by g having count(*) > 100 order by g",
	"select g, sum(v) from i group by g order by g limit 2",
	"select g, sum(v) from i group by g order by g limit 3",
	"select g, count(*) from i where 10 / (k - 3) < 99 group by g order by g",
	"select g, count(*) from i where 10 / (k - 4) < 99 group by g order by g",
	"select g, count(*) from i group by g having 10 / (count(*) - 2) < 99 order by g",
	"select g, 10 / (count(*) - 2) from i group by g order by g",
	"select g, sum(10 / (k - 5)) from i group by g order by g",
	"select g, count(distinct w), count(distinct v) from i group by g order by g",
	"select g, count(distinct 10 / (k - 5)) from i group by g order by g",
	"select g, avg(v * 0.5 order by k) from i group by g order by g",
	"select g, avg(v * 0.5 order by k), count(distinct w) from i group by g having avg(v * 0.5 order by k) > 6.0 order by g limit 1",
	"select -v as x, count(*) from t group by -v order by -v",
	"select k / 3, sum(v) from t group by k / 3 order by k / 3 limit 1",
	"select 10 / (k - 4), count(*) from t group by 10 / (k - 4) order by 1",
	"select t.v, count(*) from t join u on u.k = t.v group by t.v order by t.v",
	"select x, count(*) from (select v as x from t union all select k from u) group by x order by x",
	// The rows of a DISTINCT in the order of a key, and of one, and of a UNION, that a spool sorts.
	"select distinct k from t order by k",
	"select distinct g from i order by g",
	"select distinct g from i order by g desc limit 2",
	"select distinct g, v from i where w < 200 order by g, v",
	"select distinct g, 10 / (k - 5) as x, k from i order by g, k",
	"select distinct v from t order by v",
	"select distinct v from t order by v desc limit 2",
	"select distinct w from i where v < 1000 order by w limit 1",
	"select distinct 10 / (k - 4) as x from t order by x",
	"select distinct t.v from t join u on u.k = t.v order by t.v",
	"select v from t union select k from u order by 1",
	"select v from t union select k from u order by 1 limit 3",
	// Rows that tie and have 0.0 and -0.0, of which the first query shows both in its second tie.
	"select k / 3 as g, (k - 4) * 0.0 as z from t order by g, z",
	"select k / 3 as g, (k - 4) * 0.0 as z from t order by g, z limit 2",
	"select k / 3 as g, (k - 4) * 0.0 as z from t order by g, z limit 3",
	"select k / 3 as g, (k - 4) * 0.0 as z from t where 10 / (k - 6) < 99 order by g, z",
	"select min((k - 4) * 0.0) as z from t group by v order by z",
	"select min(case when k < 2 then -1.0 else (k - 4) * 0.0 end) as z from t group by v order by z limit 3",
	"select min(case when k < 2 then -1.0 else (k - 4) * 0.0 end) as z from t group by v order by z limit 1",
	"select min(case when k < 2 then -1.0 else (k - 3) * 0.0 end) as z from t where k <> 2 group by v order by z limit 3",
	"select (k - 3) * 0.0 as z from t order by z",
	"select (k - 3) * 0.0 as z from t order by z limit 2",
	"select (k - 3) * 0.0 as z from t where k > 2 order by z",
	"select (k - 3) * 0.0 + v as z from t order by z",
	"select (k - 3) * 0.0, count(*) from t group by (k - 3) * 0.0 order by 1",
	"select distinct (k - 3) * 0.0 as z from t order by z",
	"select (k - 3) * 0.0 as z from t where k < 3 union select k * 1.0 from u order by 1",
	"update t set k = 100 - k where k > 2 returning k",
	"update t set v = v + 1 where k > 2 returning v",
	"delete from t where k > 2 returning k",
}

// oneGroup reports whether the query of [pulledQueries] is an aggregate without GROUP BY.
func oneGroup(src string) bool {
	return slices.ContainsFunc([]string{"select count(*)", "select sum(", "select max(", "select min("}, func(s string) bool { return strings.HasPrefix(src, s) })
}

// stepped is an engine on a fake with three tables, whose spools are those of a real core.
type stepped struct {
	f *fake
	c *Conn
	// events of the statements, and spools that the engine opened.
	events recorder
	spools []*core.ReadSpool
	cancel context.CancelFunc
	ctx    context.Context
}

// spoolLimit of the statements of [newStepped].
const spoolLimit = 1 << 20

// spoolCore is a core for the spools of [newStepped].
func spoolCore(t *testing.T) *core.DB {
	t.Helper()
	h := sim.NewFree(sim.Buggify{})
	d, err := core.Open(t.Context(), h, simstore.New(h, simstore.Options{}).Client("a", nil), filepath.Join(t.TempDir(), "a.db"), "db", coretest.SyncOff(core.Options{SpoolLimit: spoolLimit}))
	is.NotError(t, err)
	t.Cleanup(func() { is.NotError(t, d.Close(context.WithoutCancel(t.Context()))) })
	is.NotError(t, d.Wait(t.Context()))
	return d
}

// newStepped engine with the planted bugs b, whose queries read their rows by a loop if loop, and by a cursor,
// where they have one, otherwise.
func newStepped(t *testing.T, d *core.DB, b bugs, loop bool) *stepped {
	t.Helper()
	p := &stepped{f: newFake().
		with("t", []string{"k", "v"}, []int64{1, 10}, []int64{2, 20}, []int64{3, 20}, []int64{4, 30}, []int64{5, 30}, []int64{6, 40}).
		with("u", []string{"k"}, []int64{10}, []int64{20}, []int64{30}).
		with("i", []string{"k", "g", "v", "w"}, []int64{1, 1, 10, 100}, []int64{2, 1, 20, 200}, []int64{3, 1, 30, 100}, []int64{4, 2, 10, 100}, []int64{5, 2, 20, 200}, []int64{6, 3, 10, 100}).
		index("i_gv", "i", 1, 2)}
	forms := &Forms{}
	forms.Force(&loop)
	o := Options{bugs: b, Logger: slog.New(&p.events)}
	o.Forms(forms)
	e := newEngine(p.f, &countingHost{Host: host.New()}, o)
	// Every row of a spool is in its database, which counts its bytes until it is closed.
	e.sortBuffer = 0
	e.newBufferedSpool = func(ctx context.Context, descending []bool, usage *core.SpoolUsage, limit int64, compare func(a, b *s4qlpb.Value) (int, error)) (*core.ReadSpool, error) {
		s, err := d.NewBufferedReadSpool(ctx, descending, usage.Repeated(), limit, compare)
		p.spools = append(p.spools, s)
		return s, err
	}
	e.newSpool = func(ctx context.Context, descending []bool, usage *core.SpoolUsage) (*core.ReadSpool, error) {
		s, err := d.NewReadSpool(ctx, descending, usage.Repeated())
		p.spools = append(p.spools, s)
		return s, err
	}
	e.newValueSet = func(usage *core.SpoolUsage, limit int64) (*core.ValueSet, error) {
		// An empty spool of the same budget, which has no database, tells whether the set holds bytes.
		usage = usage.Repeated()
		s, err := d.NewBufferedReadSpool(t.Context(), nil, usage, spoolLimit, compareKey)
		is.NotError(t, err)
		p.spools = append(p.spools, s)
		return d.NewValueSet(usage, limit)
	}
	e.newRowTable, e.newReturning = d.NewRowTable, d.NewReturningSpool
	e.returningMemory = math.MaxInt64
	p.c = e.Conn()
	p.ctx, p.cancel = context.WithCancel(t.Context())
	t.Cleanup(p.cancel)
	return p
}

// countingHost is a host whose random numbers are the same in every run.
type countingHost struct {
	host.Host
	n uint64
}

func (h *countingHost) Uint64() uint64 {
	h.n++
	return h.n * 0x9e3779b97f4a7c15
}

// spoolsOpen is the number of the spools that hold rows.
func (p *stepped) spoolsOpen() int {
	n := 0
	for _, s := range p.spools {
		if s != nil && s.KeyLimit(0) < spoolLimit {
			n++
		}
	}
	return n
}

// sighting is what a call of the rows gave, and what the rows hold after it.
type sighting struct {
	call, row, err, panicked    string
	open, scans, spools, events int
	given                       int64
	// busy is whether the rows hold their connection, which then does not close.
	busy bool
}

// is reports whether a cursor looks as a loop does. An aggregate without GROUP BY, which one tells, has ended
// its scan when it gives an error, where the loop stands in it until the next call.
func (s sighting) is(loop sighting, one bool) bool {
	if one && s.scans < loop.scans {
		s.scans = loop.scans
	}
	return s == loop
}

func (p *stepped) at(call string, row []*s4qlpb.Value, err error, panicked any) sighting {
	m := sighting{call: call, row: rowText(row), open: p.f.open, scans: p.f.scans, spools: p.spoolsOpen(), events: len(p.events.events), given: p.f.rowsGiven}
	m.busy = p.c.rows != nil && p.c.rows.reading
	if err != nil {
		m.err = err.Error()
	}
	if panicked != nil {
		m.panicked = fmt.Sprint(panicked)
	}
	return m
}

// read the rows of src by the given number of calls, one row for each, and then close them. between runs before
// the call of its number. It gives a sighting for each call.
func (p *stepped) read(src string, calls int, between map[int]func(*stepped)) []sighting {
	var rows *Rows
	var ms []sighting
	// guarded runs f as the call of the name, and records what it gives, or its panic.
	guarded := func(call string, f func() ([]*s4qlpb.Value, error)) {
		var row []*s4qlpb.Value
		var err error
		var v any
		func() {
			defer func() { v = recover() }()
			row, err = f()
		}()
		ms = append(ms, p.at(call, row, err, v))
	}
	guarded("query", func() (_ []*s4qlpb.Value, err error) { rows, err = p.c.Query(p.ctx, src); return nil, err })
	if rows == nil {
		return ms
	}
	next, stop := rows.Next, rows.Stop
	if !rows.Pulls() {
		// One row at a time from the loop, which stands still between two calls.
		pull, end := iter.Pull2(rows.All())
		next = func() ([]*s4qlpb.Value, error) {
			row, err, _ := pull()
			return row, err
		}
		stop = end
	}
	for i := range calls {
		if f := between[i]; f != nil {
			f(p)
		}
		guarded("next", next)
	}
	if f := between[calls]; f != nil {
		f(p)
	}
	guarded("stop", func() ([]*s4qlpb.Value, error) { stop(); return nil, nil })
	guarded("close", func() ([]*s4qlpb.Value, error) { return nil, rows.Close() })
	return ms
}

func TestRows_Next(t *testing.T) {
	d := spoolCore(t)
	const most = 8

	// trials are what happens to the reading of the rows, by how it is set up.
	type trial struct {
		name string
		// before the query, and between the calls.
		before  func(f *fake)
		between func(at int) map[int]func(*stepped)
	}
	at := func(f func(*stepped)) func(int) map[int]func(*stepped) {
		return func(i int) map[int]func(*stepped) { return map[int]func(*stepped){i: f} }
	}
	trials := []trial{
		{name: "nothing"},
		{name: "a scan that fails at its third row", before: func(f *fake) { f.scanFails = 2 }},
		{name: "a scan that panics at its third row", before: func(f *fake) { f.scanPanics = 2 }},
		{name: "an end of the read that fails", before: func(f *fake) { f.endFails = errors.New("the end fails") }},
		{name: "an end of the read that panics", before: func(f *fake) { f.endPanics = true }},
		{name: "a context that ends", between: at(func(p *stepped) { p.cancel() })},
		{name: "an instance that stops", between: at(func(p *stepped) { p.f.stop = fmt.Errorf("%w: a local failure", core.ErrStopped) })},
		{name: "an instance that is closed", between: at(func(p *stepped) { p.f.stop = fmt.Errorf("%w: %w", core.ErrStopped, core.ErrClosed) })},
	}
	// differs gives the first difference between the two forms of the rows of a query, with the planted bugs of
	// the cursors.
	differs := func(t *testing.T, b bugs, src string, tr trial, calls, event int, tx bool) string {
		t.Helper()
		var both [2][]sighting
		for i, loop := range []bool{true, false} {
			p := newStepped(t, d, b, loop)
			if tr.before != nil {
				tr.before(p.f)
			}
			var between map[int]func(*stepped)
			if tr.between != nil {
				between = tr.between(event)
			}
			if tx {
				is.NotError(t, p.c.Begin(p.ctx))
			}
			both[i] = p.read(src, calls, between)
			if tx {
				_ = p.c.Rollback(context.WithoutCancel(p.ctx))
			}
			both[i] = append(both[i], p.at("end", nil, nil, nil))
		}
		for i := range both[0] {
			if i >= len(both[1]) || !both[1][i].is(both[0][i], oneGroup(src)) {
				return fmt.Sprintf("%q with %v at %v, %v calls, in a transaction: %v: call %v: by a loop\n%+v\nand by a cursor\n%+v", src, tr.name, event, calls, tx, i, both[0], both[1])
			}
		}
		return ""
	}
	// first difference of all the trials.
	first := func(t *testing.T, b bugs, queries []string) string {
		t.Helper()
		for _, src := range queries {
			for _, tr := range trials {
				for calls := range most + 1 {
					// What happens comes before one of the first calls, or after the last.
					events := []int{calls}
					if tr.between != nil {
						events = slices.Compact([]int{0, min(1, calls), min(3, calls), calls})
					}
					for _, event := range events {
						for _, tx := range []bool{false, true} {
							if failure := differs(t, b, src, tr, calls, event, tx); failure != "" {
								return failure
							}
						}
					}
				}
			}
		}
		return ""
	}

	t.Run("should give at each call the row, the error, or the panic that a loop over the rows gives, and hold the read transaction, the scan, and the spool, and log the statement, at the same calls, wherever the reading stops", func(t *testing.T) {
		is.Equal(t, "", first(t, bugs{}, pulledQueries))
	})

	for _, b := range []struct {
		name string
		bugs cursorBugs
		// from is in the first query that is read.
		from string
	}{
		{"cursorDropsLast", cursorBugs{cursorDropsLast: true}, ""},
		{"cursorLimitMore", cursorBugs{cursorLimitMore: true}, " limit "},
		{"cursorErrorEarly", cursorBugs{cursorErrorEarly: true}, ""},
		{"cursorSortStops", cursorBugs{cursorSortStops: true}, " as x "},
		{"cursorKeepsRead", cursorBugs{cursorKeepsRead: true}, ""},
		{"cursorKeepsSpool", cursorBugs{cursorKeepsSpool: true}, " as x "},
		{"cursorGroupEarly", cursorBugs{cursorGroupEarly: true}, "group by v order by v"},
		{"cursorGroupSkips", cursorBugs{cursorGroupSkips: true}, "group by v order by v"},
		{"cursorDistinctForgets", cursorBugs{cursorDistinctForgets: true}, "select distinct"},
		{"cursorKeepsGroup", cursorBugs{cursorKeepsGroup: &keptGroup{}}, "group by v order by v"},
	} {
		t.Run("should find the planted bug "+b.name+" by a call that differs", func(t *testing.T) {
			from := slices.IndexFunc(pulledQueries, func(src string) bool { return strings.Contains(src, b.from) })
			failure := first(t, bugs{cursorBugs: b.bugs}, pulledQueries[from:])
			t.Log(failure)
			is.True(t, failure != "")
		})
	}

	t.Run("should end with ErrTxDone at the next row, once the transaction of the rows has ended, and end the transaction then, as a loop does", func(t *testing.T) {
		for _, src := range pulledQueries {
			for _, commit := range []bool{false, true} {
				for after := range 4 {
					var both, ends [2][]sighting
					for i, loop := range []bool{true, false} {
						p := newStepped(t, d, bugs{}, loop)
						is.NotError(t, p.c.Begin(p.ctx))
						both[i] = p.read(src, 5, map[int]func(*stepped){after: func(p *stepped) {
							end := p.c.Rollback
							if commit {
								end = p.c.Commit
							}
							err := end(p.ctx)
							ends[i] = append(ends[i], p.at("end of the transaction", nil, err, nil))
						}})
						is.Equal(t, 0, p.f.open, src)
						is.Equal(t, 1, len(ends[i]), src)
					}
					is.True(t, ends[1][0].is(ends[0][0], oneGroup(src)), fmt.Sprintf("%q after %v: %+v and by a cursor %+v", src, after, ends[0], ends[1]))
					is.True(t, slices.EqualFunc(both[1], both[0], func(s, loop sighting) bool { return s.is(loop, oneGroup(src)) }), fmt.Sprintf("%q after %v: %+v and by a cursor %+v", src, after, both[0], both[1]))
				}
			}
		}
	})

	t.Run("should give no rows on rows that have ended, or that a loop reads, and leave rows that are not read alone at a stop", func(t *testing.T) {
		p := newStepped(t, d, bugs{}, false)
		rows, err := p.c.Query(p.ctx, "select k from t order by k")
		is.NotError(t, err)
		rows.Stop()
		is.Equal(t, 1, p.f.open)
		n := 0
		for row, err := range rows.All() {
			is.NotError(t, err)
			is.Equal(t, fmt.Sprint(n+1), rowText(row))
			n++
			// A stop is for rows that Next reads, and Close ends the loop at its next row.
			rows.Stop()
			is.Equal(t, 1, p.f.open)
			nested, err := rows.Next()
			is.NotError(t, err)
			is.True(t, nested == nil)
			if n == 3 {
				is.NotError(t, rows.Close())
			}
		}
		is.Equal(t, 3, n)
		is.Equal(t, 0, p.f.open)
		row, err := rows.Next()
		is.NotError(t, err)
		is.True(t, row == nil)
	})
}

// givenCursor gives one row and one error at each call.
type givenCursor struct {
	rows [][]*s4qlpb.Value
	errs []error
	n    int
}

func (c *givenCursor) next() ([]*s4qlpb.Value, error) {
	c.n++
	return c.rows[c.n-1], c.errs[c.n-1]
}

func (c *givenCursor) close(bool) {}

func TestPassCursor(t *testing.T) {
	t.Run("should give the error of a source and not the row beside it, as a lookup that fails after its row gives both", func(t *testing.T) {
		failure := errors.New("the lookup fails")
		src := &givenCursor{rows: [][]*s4qlpb.Value{{integer(1)}, nil}, errs: []error{failure, nil}}
		row, err := (&passCursor{ctx: t.Context(), p: &limit{n: 2}, src: src}).next()
		is.Equal(t, 0, len(row))
		is.Error(t, failure, err)
	})

	t.Run("should not keep the row that begins the next group once it is closed", func(t *testing.T) {
		src := &givenCursor{rows: [][]*s4qlpb.Value{{integer(1)}, {integer(2)}}, errs: []error{nil, nil}}
		c := &passCursor{ctx: t.Context(), p: &aggregate{group: []int{0}, terms: []aggInput{{agg: stmt.AggCountStar, col: -1}}}, src: src}
		row, err := c.next()
		is.NotError(t, err)
		is.Equal(t, "1,1", rowText(row))
		is.True(t, c.row != nil)
		c.close(false)
		is.True(t, c.row == nil)
	})
}

func TestCursorOf(t *testing.T) {
	d := spoolCore(t)
	pulls := func(t *testing.T, src string) bool {
		t.Helper()
		p := newStepped(t, d, bugs{}, false)
		rows, err := p.c.Query(p.ctx, src)
		is.NotError(t, err, src)
		defer func() { is.NotError(t, rows.Close()) }()
		return rows.Pulls()
	}

	t.Run("should give a cursor over a table, a sort, one row, and a RETURNING, below operators that give their rows as they read", func(t *testing.T) {
		for _, src := range pulledQueries {
			is.True(t, pulls(t, src), src)
		}
	})

	t.Run("should give none for a query with another operator that gives its rows as it reads", func(t *testing.T) {
		for _, src := range []string{
			"select t.k, u.k from t join u on u.k = t.v order by t.k, u.k",
			"select t.k, u.k from t left join u on u.k = t.v order by t.k, u.k",
			"select k, row_number() over (order by k) from t order by k",
		} {
			is.True(t, !pulls(t, src), src)
		}
	})
}

// forks gives what the package in files breaks of the rule that an operator with a cursor has one
// implementation of the work on its rows: the push form of each type that [cursorOf] knows only calls
// [passRows], or [cursorRows] on its own cursor, and holds no loop, but for one whose only cursor runs the push
// form itself, a [wholeCursor]; and only [passRows] and [passCursor] start the work of a [passer].
func forks(files []*ast.File) []string {
	rows := map[string]*ast.FuncDecl{}
	var rule *ast.FuncDecl
	var broken []string
	for _, f := range files {
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			on := ""
			if fn.Recv != nil {
				on = namedType(fn.Recv.List[0].Type)
			}
			if fn.Name.Name == "cursorOf" && on == "" {
				rule = fn
			}
			if fn.Name.Name == "rows" && on != "" {
				rows[on] = fn
			}
			// The planted bugs of the cursors are around the work.
			if on != "passCursor" && on != "cursorGroups" && fn.Name.Name != "passRows" && callsFunc(fn, "pass") {
				broken = append(broken, fmt.Sprintf("%v %v starts the work of a passer", on, fn.Name.Name))
			}
		}
	}
	if rule == nil {
		return append(broken, "there is no cursorOf")
	}
	types := 0
	ast.Inspect(rule, func(n ast.Node) bool {
		c, ok := n.(*ast.CaseClause)
		if !ok {
			return true
		}
		for _, x := range c.List {
			types++
			name := namedType(x)
			fn := rows[name]
			whole := slices.ContainsFunc(c.Body, func(s ast.Stmt) bool { return namesIdent(s, "wholeCursor") }) &&
				!slices.ContainsFunc(c.Body, func(s ast.Stmt) bool { return namesIdent(s, "passCursorOf") })
			switch {
			case fn == nil && name == "named":
				// Its rows are those of the source that it embeds.
			case fn == nil:
				broken = append(broken, name+" has no push form of its own")
			case whole:
			case !callsFunc(fn, "passRows") && !callsFunc(fn, "cursorRows"):
				broken = append(broken, name+" has a push form beside its cursor")
			case hasLoop(fn):
				broken = append(broken, name+" has a loop in its push form")
			}
		}
		return true
	})
	if types == 0 {
		broken = append(broken, "cursorOf knows no operator")
	}
	return broken
}

// namedType is the name of the type x, without its pointer.
func namedType(x ast.Expr) string {
	if p, ok := x.(*ast.StarExpr); ok {
		x = p.X
	}
	if id, ok := x.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

func namesIdent(n ast.Node, name string) (found bool) {
	ast.Inspect(n, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		found = found || ok && id.Name == name
		return true
	})
	return found
}

func hasLoop(n ast.Node) (found bool) {
	ast.Inspect(n, func(n ast.Node) bool {
		switch n.(type) {
		case *ast.ForStmt, *ast.RangeStmt:
			found = true
		}
		return true
	})
	return found
}

func callsFunc(n ast.Node, name string) (found bool) {
	ast.Inspect(n, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch f := c.Fun.(type) {
		case *ast.Ident:
			found = found || f.Name == name
		case *ast.SelectorExpr:
			found = found || f.Sel.Name == name
		}
		return true
	})
	return found
}

func TestCursorOf_oneImplementation(t *testing.T) {
	parse := func(t *testing.T, sources ...string) []*ast.File {
		t.Helper()
		var files []*ast.File
		for _, src := range sources {
			f, err := parser.ParseFile(token.NewFileSet(), "x.go", "package engine\n"+src, 0)
			is.NotError(t, err)
			files = append(files, f)
		}
		return files
	}

	t.Run("should have one implementation of the work on a row for the two forms of each operator that has both", func(t *testing.T) {
		names, err := fs.Glob(os.DirFS("."), "*.go")
		is.NotError(t, err)
		var files []*ast.File
		for _, name := range names {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
			is.NotError(t, err)
			files = append(files, f)
		}
		is.True(t, len(files) > 10)
		is.EqualSlice(t, nil, forks(files))
	})

	t.Run("should find an operator whose push form does not go through the work that its cursor shares", func(t *testing.T) {
		const rule = "func cursorOf(src source) cursor { switch s := src.(type) { case *a: return s.cursor(); case *b: return passCursorOf(s); case c: return &wholeCursor{src: s} }; return nil }\n"
		const b, c = "func (b *b) rows() { return passRows(b) }\n", "func (c c) rows() { for { yield() } }\n"
		is.EqualSlice(t, nil, forks(parse(t, rule, "func (a *a) rows() { return cursorRows(a.cursor()) }\n", b, c)))
		for _, test := range []struct{ a, want string }{
			{"func (a *a) rows() { for { yield() } }\n", "a has a push form beside its cursor"},
			{"func (a *a) rows() { if x { return cursorRows(a.cursor()) }; for range x { yield() } }\n", "a has a loop in its push form"},
			{"", "a has no push form of its own"},
			{"func (a *a) rows() { return cursorRows(a.cursor()) }\nfunc (a *a) next() { a.pass() }\n", "a next starts the work of a passer"},
		} {
			is.EqualSlice(t, []string{test.want}, forks(parse(t, rule, test.a, b, c)))
		}
		is.EqualSlice(t, []string{"there is no cursorOf"}, forks(parse(t, b)))
		// A cursor of its own for some rows of the operator does not free the push form of the others.
		const both = "func cursorOf(src source) cursor { switch s := src.(type) { case *a: if s.one { return &wholeCursor{src: s} }; return passCursorOf(s) }; return nil }\n"
		is.EqualSlice(t, []string{"a has a push form beside its cursor"}, forks(parse(t, both, "func (a *a) rows() { for { yield() } }\n")))
	})
}
