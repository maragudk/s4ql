package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"testing"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/host"
)

// newTestConn of a new engine on the fake f.
func newTestConn(f *fake, b bugs) *Conn {
	return newEngine(f, host.New(), Options{bugs: b}).Conn()
}

// newLoggedConn of a new engine on the fake f, whose events h records, each as its attributes.
func newLoggedConn(f *fake, b bugs, h *recorder) *Conn {
	return newEngine(f, host.New(), Options{bugs: b, Logger: slog.New(h)}).Conn()
}

// recorder of events, each as its attributes, with its message under "msg".
type recorder struct {
	events []map[string]string
}

func (h *recorder) Enabled(context.Context, slog.Level) bool { return true }
func (h *recorder) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *recorder) WithGroup(string) slog.Handler            { return h }

func (h *recorder) Handle(_ context.Context, r slog.Record) error {
	m := map[string]string{"msg": r.Message}
	r.Attrs(func(a slog.Attr) bool {
		m[a.Key] = a.Value.String()
		return true
	})
	h.events = append(h.events, m)
	return nil
}

// last event, without its duration, its SQL text, and the direction that the engine drew from its
// host, which [newLoggedConn] does not fix.
func (h *recorder) last() string {
	e := maps.Clone(h.events[len(h.events)-1])
	delete(e, attrDuration)
	delete(e, attrDirection)
	delete(e, attrSQL)
	return fmt.Sprint(e)
}

// ticking is a host whose monotonic clock moves by a second at each reading.
type ticking struct {
	host.Host
	now time.Duration
}

func (h *ticking) Monotonic() time.Duration {
	h.now += time.Second
	return h.now
}

func TestEngine_report(t *testing.T) {
	t.Run("should log one event for a syntax error through Query", func(t *testing.T) {
		h := &recorder{}
		_, err := newLoggedConn(newFake(), bugs{}, h).Query(t.Context(), "selec")
		is.Equal(t, `near "selec": syntax error`, err.Error())
		is.Equal(t, 1, len(h.events))
		is.Equal(t, "sqlite_error", h.events[0][attrOutcome])
	})

	t.Run("should log one event for a write through Query", func(t *testing.T) {
		h := &recorder{}
		f := newFake().with("t1", []string{"v1"})
		rows, err := newLoggedConn(f, bugs{}, h).Query(t.Context(), "drop table t1")
		is.NotError(t, err)
		is.NotError(t, rows.Close())
		is.Equal(t, 1, len(h.events))
		is.Equal(t, "drop_table", h.events[0][attrKind])
		is.Equal(t, "ok", h.events[0][attrOutcome])
	})

	t.Run("should log one event with the outcome internal_error for a panic in the end of the read transaction of a query", func(t *testing.T) {
		for _, end := range []string{"last row", "close"} {
			h := &recorder{}
			f := newFake().with("t1", []string{"v1"}, []int64{1})
			f.endPanics = true
			rows, err := newLoggedConn(f, bugs{}, h).Query(t.Context(), "select * from t1")
			is.NotError(t, err)
			func() {
				defer func() { is.Equal(t, any("the end panics"), recover()) }()
				if end == "close" {
					_ = rows.Close()
					return
				}
				for _, err := range rows.All() {
					is.NotError(t, err)
				}
			}()
			is.Equal(t, 1, len(h.events), end)
			is.Equal(t, "internal_error", h.events[0][attrOutcome], end)
		}
	})

	t.Run("should log one event with the outcome internal_error at Error for a panic in the engine, and an early stop for a panic of the consumer", func(t *testing.T) {
		cases := []struct {
			name, src, panic string
			set              func(f *fake)
			query            bool
			outcome          string
		}{
			{name: "build of a query, through Query", src: "select * from t1", panic: "the lookup panics", set: func(f *fake) { f.tablePanics = true }, query: true},
			{name: "build of a query, through Exec", src: "select * from t1", panic: "the lookup panics", set: func(f *fake) { f.tablePanics = true }},
			{name: "build of a write, through Exec", src: "drop table t1", panic: "the lookup panics", set: func(f *fake) { f.tablePanics = true }},
			{name: "write, through Exec", src: "insert into t1 (v1) values (3)", panic: "the insert panics", set: func(f *fake) { f.insertPanics = true }},
			{name: "write, through Query", src: "insert into t1 (v1) values (3)", panic: "the insert panics", set: func(f *fake) { f.insertPanics = true }, query: true},
			{name: "scan before its first row, through Query", src: "select * from t1", panic: "the scan panics", set: func(f *fake) { f.scanPanics = 0 }, query: true},
			{name: "scan before its second row, through Query", src: "select * from t1", panic: "the scan panics", set: func(f *fake) { f.scanPanics = 1 }, query: true},
			{name: "scan, through Exec", src: "select * from t1", panic: "the scan panics", set: func(f *fake) { f.scanPanics = 1 }},
			{name: "consumer, through Query", src: "select * from t1", panic: "the consumer", set: func(*fake) {}, query: true, outcome: "ok"},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				h := &recorder{}
				f := newFake().with("t1", []string{"v1"}, []int64{1}, []int64{2})
				c.set(f)
				conn := newLoggedConn(f, bugs{}, h)
				func() {
					defer func() { is.Equal(t, any(c.panic), recover()) }()
					if !c.query {
						_, _ = conn.Exec(t.Context(), c.src)
						return
					}
					rows, err := conn.Query(t.Context(), c.src)
					is.NotError(t, err)
					for _, err := range rows.All() {
						is.NotError(t, err)
						if c.panic == "the consumer" {
							panic("the consumer")
						}
					}
				}()
				is.Equal(t, 0, f.open)
				is.Equal(t, 1, len(h.events))
				outcome := cmp.Or(c.outcome, "internal_error")
				is.Equal(t, outcome, h.events[0][attrOutcome])
				if outcome == "internal_error" {
					is.Equal(t, "s4ql: internal error: the statement panicked", h.events[0][attrError])
					_, ok := h.events[0][attrSQL]
					is.True(t, !ok, "the text at Error")
				}
			})
		}
	})

	t.Run("should give the duration from the start of the statement to its end, the kind of a drop, and no text at Warn", func(t *testing.T) {
		h := &recorder{}
		f := newFake().with("t1", []string{"v1"})
		clock := &ticking{Host: host.New(), now: time.Hour}
		conn := newEngine(f, clock, Options{Logger: slog.New(h)}).Conn()
		_, err := conn.Exec(t.Context(), "drop table T1")
		is.NotError(t, err)
		last := h.events[len(h.events)-1]
		is.Equal(t, "1s", last[attrDuration])
		is.Equal(t, "drop_table", last[attrKind])
		is.Equal(t, "T1", last[attrTable])
		is.Equal(t, "drop table T1", last[attrSQL])

		f.beginFails = core.ErrBusy
		_, err = conn.Exec(t.Context(), "drop table t1")
		is.True(t, errors.Is(err, core.ErrBusy))
		last = h.events[len(h.events)-1]
		is.Equal(t, "core_error", last[attrOutcome])
		_, ok := last[attrSQL]
		is.True(t, !ok, "the text at Warn")
	})

	empty := format.EmptyLog.String()
	t.Run("should give the position, the rows, and the outcome of each path in the event", func(t *testing.T) {
		h := &recorder{}
		f := newFake().with("t1", []string{"v1"}, []int64{1}, []int64{2})
		conn := newLoggedConn(f, bugs{}, h)

		_, _ = conn.Exec(t.Context(), "create table t1 (")
		is.Equal(t, "map[error:incomplete input msg:statement outcome:sqlite_error sqlite.code:1 sqlite.extended_code:1 statement.rows:0]", h.last())

		rows, err := conn.Query(t.Context(), "select * from t1")
		is.NotError(t, err)
		for _, err := range rows.All() {
			is.NotError(t, err)
		}
		is.Equal(t, fmt.Sprintf("map[msg:statement outcome:ok statement.access:full_scan statement.kind:select statement.position:%v statement.rows:2 statement.rows_read:2 statement.table:t1]", empty), h.last())

		// The scan read one row before it failed.
		f.scanFails = 1
		_, err = conn.Exec(t.Context(), "select * from t1")
		is.Equal(t, "the scan fails", err.Error())
		is.Equal(t, fmt.Sprintf("map[error:the scan fails msg:statement outcome:core_error statement.access:full_scan statement.kind:select statement.position:%v statement.rows:1 statement.rows_read:1 statement.table:t1]", empty), h.last())

		f.scanFails, f.endFails = 1, errors.New("the end fails")
		_, err = conn.Exec(t.Context(), "select * from t1")
		is.Equal(t, "the scan fails", err.Error())
		is.Equal(t, "the scan fails", h.events[len(h.events)-1][attrError])

		f.scanFails = -1
		rows, err = conn.Query(t.Context(), "select * from t1")
		is.NotError(t, err)
		var last error
		for _, err := range rows.All() {
			last = err
		}
		is.Equal(t, "the end fails", last.Error())
		is.Equal(t, "the end fails", h.events[len(h.events)-1][attrError])

		_, err = conn.Exec(t.Context(), "select * from nosuch")
		is.Equal(t, "no such table: nosuch", err.Error())
		is.Equal(t, "no such table: nosuch", h.events[len(h.events)-1][attrError])
		f.endFails = nil

		f.annotateFails = errors.New("annotate fails")
		_, err = conn.Exec(t.Context(), "insert into t1 (v1) values (3)")
		is.Equal(t, "annotate fails", err.Error())
		is.Equal(t, fmt.Sprintf("map[commit.parent:%[1]v error:annotate fails msg:statement outcome:core_error statement.insert.rows:1 statement.kind:insert statement.position:%[1]v statement.rows:0 statement.table:t1]", empty), h.last())
		f.annotateFails = nil

		f.readFails = core.ErrNoLease
		_, err = conn.Query(t.Context(), "select * from t1")
		is.True(t, errors.Is(err, core.ErrNoLease))
		is.Equal(t, "map[error:no valid lease msg:statement outcome:refused statement.kind:select statement.rows:0 statement.table:t1]", h.last())
		f.readFails = nil

		f.commitFails = core.ErrOutcomeUnknown
		_, err = newLoggedConn(f, bugs{ackUnknown: true}, h).Exec(t.Context(), "insert into t1 (v1) values (4)")
		is.NotError(t, err)
		is.Equal(t, "1", h.events[len(h.events)-1][attrRows])
	})

	t.Run("should read a select without FROM in a read transaction, refused without the lease, and give its event the empty table and no access", func(t *testing.T) {
		h := &recorder{}
		f := newFake().with("t1", []string{"v1"}, []int64{1})
		conn := newLoggedConn(f, bugs{}, h)

		rows, err := conn.Query(t.Context(), "select 1 as n")
		is.NotError(t, err)
		is.Equal(t, 1, f.open)
		n := 0
		for _, err := range rows.All() {
			is.NotError(t, err)
			n++
		}
		is.Equal(t, 1, n)
		is.Equal(t, 0, f.open)
		is.Equal(t, fmt.Sprintf("map[msg:statement outcome:ok statement.kind:select statement.position:%v statement.rows:1 statement.table:]", empty), h.last())

		f.readFails = core.ErrNoLease
		_, err = conn.Query(t.Context(), "select 1")
		is.True(t, errors.Is(err, core.ErrNoLease))
		is.Equal(t, "map[error:no valid lease msg:statement outcome:refused statement.kind:select statement.rows:0 statement.table:]", h.last())
		_, err = conn.Exec(t.Context(), "select 1")
		is.True(t, errors.Is(err, core.ErrNoLease))
		f.readFails = nil

		_, err = conn.Exec(t.Context(), "select *")
		is.Equal(t, "no tables specified", err.Error())
		is.Equal(t, 0, f.open)
		is.Equal(t, fmt.Sprintf("map[error:no tables specified msg:statement outcome:sqlite_error sqlite.code:1 sqlite.extended_code:1 statement.kind:select statement.position:%v statement.rows:0 statement.table:]", empty), h.last())
	})

	t.Run("should give the number of subqueries, those that found a row, their rows read, their access, index, and order in the event, and the rows that they read among those of the statement", func(t *testing.T) {
		// reading of the event e: its attributes of the reading of its subqueries and of its own.
		reading := func(e map[string]string) string {
			var parts []string
			for _, key := range []string{attrSubqueries, attrSubqueriesFound, attrSubqueriesRowsRead, attrSubqueriesAccess, attrSubqueriesIndex, attrSubqueriesOrder, attrAccess, attrRowsRead, attrRows, attrOutcome} {
				if v, ok := e[key]; ok {
					parts = append(parts, strings.TrimPrefix(key, "statement.")+":"+v)
				}
			}
			return strings.Join(parts, " ")
		}
		// The table t has the primary key k and the index i on w, which two rows have 20 in.
		newTable := func() *fake {
			return newFake().with("t", []string{"k", "w"}, []int64{1, 10}, []int64{2, 20}, []int64{3, 30}, []int64{4, 20}).index("i", "t", 1)
		}
		for _, c := range []struct{ src, want string }{
			// An aggregate reads all passing rows and gives one row even for an empty range.
			{src: "select * from t where w = (select max(w) from t)",
				want: "subqueries:1 subqueries.found:1 subqueries.rows_read:4 subqueries.access:full_scan access:index rows_read:5 rows:1 outcome:ok"},
			{src: "select * from t where k = (select min(k) from t where w = 99)",
				want: "subqueries:1 subqueries.found:1 subqueries.rows_read:0 subqueries.access:index subqueries.index:i access:none rows_read:0 rows:0 outcome:ok"},
			// A subquery reads by the access that the rules choose for it, up to its second row, or up
			// to its first with LIMIT 1, and its rows count among those of the statement. One that finds a
			// second row fails, and its statement's event has the number of its subqueries only.
			{src: "select * from t where k = (select k from t where w = 20 order by k)", want: "subqueries:1 rows:0 outcome:evaluation_error"},
			{src: "select * from t where k = (select k from t where w = 20 order by k desc limit 2)", want: "subqueries:1 rows:0 outcome:evaluation_error"},
			{src: "select * from t where k = (select k from t)", want: "subqueries:1 rows:0 outcome:evaluation_error"},
			{src: "select * from t where k = (select k from t where w = 20 order by k desc limit 1)",
				want: "subqueries:1 subqueries.found:1 subqueries.rows_read:1 subqueries.access:index subqueries.index:i subqueries.order:delivered access:primary_key rows_read:2 rows:1 outcome:ok"},
			{src: "select * from t where k = (select k from t where w > 25)",
				want: "subqueries:1 subqueries.found:1 subqueries.rows_read:1 subqueries.access:index subqueries.index:i access:primary_key rows_read:2 rows:1 outcome:ok"},
			{src: "select * from t where k = (select k from t where w != 10 and w != 20)",
				want: "subqueries:1 subqueries.found:1 subqueries.rows_read:4 subqueries.access:full_scan access:primary_key rows_read:5 rows:1 outcome:ok"},
			{src: "select * from t where k <= (select k from t order by w desc, k desc limit 1)",
				want: "subqueries:1 subqueries.found:1 subqueries.rows_read:1 subqueries.access:index subqueries.index:i subqueries.order:delivered access:primary_key rows_read:4 rows:3 outcome:ok"},
			// Without a LIMIT, the ORDER BY decides nothing and is not built: the range of the key wins
			// over the index that would deliver the order, and nothing is sorted.
			{src: "select * from t where k = (select k from t where k > 3 order by w)",
				want: "subqueries:1 subqueries.found:1 subqueries.rows_read:1 subqueries.access:primary_key access:primary_key rows_read:2 rows:1 outcome:ok"},
			{src: "select * from t where k = (select w from t where k > 3 order by w, k desc)",
				want: "subqueries:1 subqueries.found:1 subqueries.rows_read:1 subqueries.access:primary_key access:primary_key rows_read:1 rows:0 outcome:ok"},
			// A sorted subquery with LIMIT 1 reads as many rows as the select of its text does.
			{src: "select * from t where k = (select w from t where k > 1 order by w, k desc limit 1)",
				want: "subqueries:1 subqueries.found:1 subqueries.rows_read:1 subqueries.access:primary_key subqueries.order:sorted access:primary_key rows_read:1 rows:0 outcome:ok"},
			{src: "select w from t where k > 1 order by w, k desc limit 1", want: "access:primary_key rows_read:1 rows:1 outcome:ok"},
			// No row, NULL, and LIMIT 0, which reads nothing; the statement then reads no row.
			{src: "select * from t where k = (select k from t where w = 99)",
				want: "subqueries:1 subqueries.found:0 subqueries.rows_read:0 subqueries.access:index subqueries.index:i access:none rows_read:0 rows:0 outcome:ok"},
			{src: "select * from t where k = (select k from t where k = 9)",
				want: "subqueries:1 subqueries.found:0 subqueries.rows_read:0 subqueries.access:primary_key access:none rows_read:0 rows:0 outcome:ok"},
			{src: "select * from t where k = (select k from t order by k limit 0)",
				want: "subqueries:1 subqueries.found:0 subqueries.rows_read:0 subqueries.access:none access:none rows_read:0 rows:0 outcome:ok"},
			// Rows that the subquery reads and its filter rejects, as a receive of goqite on a queue with
			// messages of which none is due: it reads them, and finds none.
			{src: "select * from t where k = (select k from t where w = 20 and k != 2 and k != 4)",
				want: "subqueries:1 subqueries.found:0 subqueries.rows_read:2 subqueries.access:index subqueries.index:i access:none rows_read:2 rows:0 outcome:ok"},
			{src: "update t set w = 50 where k = (select k from t where w = 20 and k != 2 and k != 4 order by w, k limit 1)",
				want: "subqueries:1 subqueries.found:0 subqueries.rows_read:2 subqueries.access:index subqueries.index:i subqueries.order:delivered access:none rows_read:2 rows:0 outcome:ok"},
			{src: "delete from t where (select k from t where w != 10 and w != 20 and w != 30) = k",
				want: "subqueries:1 subqueries.found:0 subqueries.rows_read:4 subqueries.access:full_scan access:none rows_read:4 rows:0 outcome:ok"},
			// Two subqueries, in the order of the text.
			{src: "select * from t where k >= (select k from t where k = 2) and w = (select w from t where w > 15 order by w, k limit 1)",
				want: "subqueries:2 subqueries.found:2 subqueries.rows_read:2 subqueries.access:primary_key,index subqueries.index:,i subqueries.order:,delivered access:index rows_read:4 rows:2 outcome:ok"},
			// An update and a delete.
			{src: "update t set w = 50 where k = (select k from t where w = 20 order by k limit 1)",
				want: "subqueries:1 subqueries.found:1 subqueries.rows_read:1 subqueries.access:index subqueries.index:i subqueries.order:delivered access:primary_key rows_read:3 rows:1 outcome:ok"},
			{src: "delete from t where k = (select k from t where w = 30)",
				want: "subqueries:1 subqueries.found:1 subqueries.rows_read:1 subqueries.access:index subqueries.index:i access:primary_key rows_read:2 rows:1 outcome:ok"},
			// A select with LIMIT 0 computes no subquery.
			{src: "select * from t where w = (select w from t order by w) order by k limit 0", want: "subqueries:1 access:none rows_read:0 rows:0 outcome:ok"},
			// Beside a condition that is never true, the subqueries are computed, and the statement then
			// reads no row.
			{src: "select * from t where k = null and w = (select w from t where k = 2)",
				want: "subqueries:1 subqueries.found:1 subqueries.rows_read:1 subqueries.access:primary_key access:none rows_read:1 rows:0 outcome:ok"},
			{src: "delete from t where k is null and w = (select w from t where k = 3)",
				want: "subqueries:1 subqueries.found:1 subqueries.rows_read:1 subqueries.access:primary_key access:none rows_read:1 rows:0 outcome:ok"},
			// The subqueries are computed and listed in the order of the text, scalar and of EXISTS, the
			// select list before the WHERE, also after an EXISTS that gives 0, which then makes the
			// statement read no row.
			{src: "select exists (select * from t where k = 3) as e from t where k = (select k from t where w = 20 order by k limit 1)",
				want: "subqueries:2 subqueries.found:2 subqueries.rows_read:2 subqueries.access:primary_key,index subqueries.index:,i subqueries.order:,delivered access:primary_key rows_read:3 rows:1 outcome:ok"},
			{src: "select * from t where exists (select * from t where k = 9) and k = (select k from t where w = 30)",
				want: "subqueries:2 subqueries.found:1 subqueries.rows_read:1 subqueries.access:primary_key,index subqueries.index:,i access:none rows_read:1 rows:0 outcome:ok"},
			// A statement that failed before its access was chosen has the number of its subqueries only.
			{src: "select * from t where k = (select x from t)", want: "subqueries:1 rows:0 outcome:sqlite_error"},
			{src: "select * from t where k = (select k from t limit ?)", want: "subqueries:1 rows:0 outcome:wrong_arguments"},
			// A LIMIT whose order can tie is refused once the names are looked up.
			{src: "select * from t where k = (select k from t order by w limit 1)", want: "subqueries:1 rows:0 outcome:not_supported"},
			{src: "select * from t limit 1", want: "rows:0 outcome:not_supported"},
			{src: "select * from t where k = 1", want: "access:primary_key rows_read:1 rows:1 outcome:ok"},
		} {
			h := &recorder{}
			_, _ = newLoggedConn(newTable(), bugs{}, h).Exec(t.Context(), c.src)
			is.Equal(t, 1, len(h.events), c.src)
			is.Equal(t, c.want, reading(h.events[0]), c.src)
		}

		// A write in a read-only transaction is refused after its names, as in SQLite, and its
		// subqueries read nothing.
		h := &recorder{}
		conn := newLoggedConn(newTable(), bugs{}, h)
		is.NotError(t, conn.BeginReadOnly(t.Context()))
		_, err := conn.Exec(t.Context(), "update t set w = 1 where k = (select k from t order by w desc)")
		is.Equal(t, "attempt to write a readonly database", err.Error())
		is.Equal(t, "subqueries:1 access:none rows_read:0 rows:0 outcome:sqlite_error", reading(h.events[0]))
		is.NotError(t, conn.Rollback(t.Context()))
	})

	t.Run("should give the access, the index of an access by one, and the rows read of a select, an update, and a delete in the event, and neither an access nor rows read for a statement that reads no rows of a table and for one that failed before its access was chosen", func(t *testing.T) {
		// reading of the event e: its attributes of the reading that it has, its rows, and its outcome.
		reading := func(e map[string]string) string {
			var parts []string
			for _, key := range []string{attrAccess, attrIndex, attrRowsRead, attrRows, attrOutcome} {
				if v, ok := e[key]; ok {
					parts = append(parts, key+":"+v)
				}
			}
			return strings.Join(parts, " ")
		}
		// The table t has the primary key k and the index i on w, which two rows have 20 in. Neither
		// column takes NULL. The numbers do not depend on the direction that the engine draws for a
		// select, since each statement reads its rows to the end.
		newTable := func() *fake {
			return newFake().with("t", []string{"k", "w"}, []int64{1, 10}, []int64{2, 20}, []int64{3, 30}, []int64{4, 20}).index("i", "t", 1)
		}
		for _, c := range []struct{ src, want string }{
			// A select reads the rows of its access, whether or not the other conditions hold for them.
			{src: "select * from t", want: "statement.access:full_scan statement.rows_read:4 statement.rows:4 outcome:ok"},
			{src: "select * from t where w != 20", want: "statement.access:full_scan statement.rows_read:4 statement.rows:2 outcome:ok"},
			{src: "select * from t where k = 2", want: "statement.access:primary_key statement.rows_read:1 statement.rows:1 outcome:ok"},
			{src: "select * from t where k = 2 and w = 30", want: "statement.access:primary_key statement.rows_read:1 statement.rows:0 outcome:ok"},
			{src: "select * from t where k = 9", want: "statement.access:primary_key statement.rows_read:0 statement.rows:0 outcome:ok"},
			{src: "select * from t where k > 2", want: "statement.access:primary_key statement.rows_read:2 statement.rows:2 outcome:ok"},
			{src: "select w from t where w = 20", want: "statement.access:index statement.index:i statement.rows_read:2 statement.rows:2 outcome:ok"},
			{src: "select * from t where w = 20 and k != 2", want: "statement.access:index statement.index:i statement.rows_read:2 statement.rows:1 outcome:ok"},
			{src: "select * from t where k > 2 and w = 20", want: "statement.access:index statement.index:i statement.rows_read:1 statement.rows:1 outcome:ok"},
			{src: "select * from t where w > 10 and w < 30", want: "statement.access:index statement.index:i statement.rows_read:2 statement.rows:2 outcome:ok"},
			// CASE and coalesce serve no access, so that the event shows a column inside one as a full scan.
			{src: "select * from t where coalesce(w, 0) = 20", want: "statement.access:full_scan statement.rows_read:4 statement.rows:2 outcome:ok"},
			{src: "select k, case when w > 20 then 1 / (w - 30) end from t where k = 3", want: "statement.access:primary_key statement.rows_read:1 statement.rows:0 outcome:evaluation_error"},
			{src: "select k, case when w > 20 then 1 / (w - 30) end from t where k = 2", want: "statement.access:primary_key statement.rows_read:1 statement.rows:1 outcome:ok"},
			// A function and CAST serve none either. SQLite's own failure of abs is an error of SQLite, and
			// a value that s4ql does not give is an evaluation error.
			{src: "select * from t where length(cast(w as text)) = 2 and abs(k) = 2", want: "statement.access:full_scan statement.rows_read:4 statement.rows:1 outcome:ok"},
			{src: "select abs(-9223372036854775807 - (k - 2)) from t where k = 3", want: "statement.access:primary_key statement.rows_read:1 statement.rows:0 outcome:sqlite_error"},
			{src: "select char(55295 + k) from t where k = 1", want: "statement.access:primary_key statement.rows_read:1 statement.rows:0 outcome:evaluation_error"},
			{src: "select * from t where k is null", want: "statement.access:none statement.rows_read:0 statement.rows:0 outcome:ok"},
			{src: "select * from t where w = null", want: "statement.access:none statement.rows_read:0 statement.rows:0 outcome:ok"},
			// An update reads the rows of its access, and then the row of each key that it changes.
			{src: "update t set w = 50", want: "statement.access:full_scan statement.rows_read:8 statement.rows:4 outcome:ok"},
			{src: "update t set w = 50 where k = 2", want: "statement.access:primary_key statement.rows_read:2 statement.rows:1 outcome:ok"},
			{src: "update t set w = 50 where k = 9", want: "statement.access:primary_key statement.rows_read:0 statement.rows:0 outcome:ok"},
			{src: "update t set w = 50 where k >= 2 and w != 30", want: "statement.access:primary_key statement.rows_read:5 statement.rows:2 outcome:ok"},
			{src: "update t set w = 50 where w = 20", want: "statement.access:index statement.index:i statement.rows_read:4 statement.rows:2 outcome:ok"},
			{src: "update t set w = 50 where k is null", want: "statement.access:none statement.rows_read:0 statement.rows:0 outcome:ok"},
			// An update that sets NULL in a column that does not take it reads one row in its check, which
			// fails it if there is one.
			{src: "update t set w = null where k = 2", want: "statement.access:primary_key statement.rows_read:1 statement.rows:0 outcome:sqlite_error"},
			{src: "update t set w = null where w = 20", want: "statement.access:index statement.index:i statement.rows_read:1 statement.rows:0 outcome:sqlite_error"},
			{src: "update t set w = null", want: "statement.access:full_scan statement.rows_read:1 statement.rows:0 outcome:sqlite_error"},
			{src: "update t set w = null where k = 9", want: "statement.access:primary_key statement.rows_read:0 statement.rows:0 outcome:ok"},
			// A delete reads the rows of its access.
			{src: "delete from t", want: "statement.access:full_scan statement.rows_read:4 statement.rows:4 outcome:ok"},
			{src: "delete from t where k = 2", want: "statement.access:primary_key statement.rows_read:1 statement.rows:1 outcome:ok"},
			{src: "delete from t where k < 3 and w != 10", want: "statement.access:primary_key statement.rows_read:2 statement.rows:1 outcome:ok"},
			{src: "delete from t where k < 3 and w = 10", want: "statement.access:index statement.index:i statement.rows_read:1 statement.rows:1 outcome:ok"},
			{src: "delete from t where w = 20", want: "statement.access:index statement.index:i statement.rows_read:2 statement.rows:2 outcome:ok"},
			{src: "delete from t where w != 20", want: "statement.access:full_scan statement.rows_read:4 statement.rows:2 outcome:ok"},
			{src: "delete from t where k = null", want: "statement.access:none statement.rows_read:0 statement.rows:0 outcome:ok"},
			// No rows of a table are read.
			{src: "insert into t values (5, 50)", want: "statement.rows:1 outcome:ok"},
			{src: "insert into t values (1, 50)", want: "statement.rows:0 outcome:sqlite_error"},
			{src: "create table u (k int primary key) strict, without rowid", want: "statement.rows:0 outcome:ok"},
			{src: "drop table t", want: "statement.rows:0 outcome:ok"},
			// A create index and a drop index name their index, which is no access.
			{src: "create index j on t (w)", want: "statement.index:j statement.rows:0 outcome:ok"},
			{src: "drop index i", want: "statement.index:i statement.rows:0 outcome:ok"},
			// The statement failed before its access was chosen.
			{src: "select * from nosuch where k = 1", want: "statement.rows:0 outcome:sqlite_error"},
			{src: "select x from t where k = 1", want: "statement.rows:0 outcome:sqlite_error"},
			{src: "select * from t where x = 1", want: "statement.rows:0 outcome:sqlite_error"},
			{src: "select * from t where k = 'a'", want: "statement.rows:0 outcome:not_supported"},
			{src: "select * from t where k = ?", want: "statement.rows:0 outcome:wrong_arguments"},
			{src: "update t set x = 1 where k = 1", want: "statement.rows:0 outcome:sqlite_error"},
			{src: "update t set w = 1 where k = 'a'", want: "statement.rows:0 outcome:not_supported"},
			{src: "update t set w = 'a' where k = 2", want: "statement.rows:0 outcome:not_supported"},
			{src: "delete from nosuch", want: "statement.rows:0 outcome:sqlite_error"},
			{src: "delete from t where x is null", want: "statement.rows:0 outcome:sqlite_error"},
			{src: "selec", want: "statement.rows:0 outcome:sqlite_error"},
		} {
			h := &recorder{}
			_, _ = newLoggedConn(newTable(), bugs{}, h).Exec(t.Context(), c.src)
			is.Equal(t, 1, len(h.events), c.src)
			is.Equal(t, c.want, reading(h.events[0]), c.src)
		}

		// A loop that stops at its first row has read that row only.
		h := &recorder{}
		rows, err := newLoggedConn(newTable(), bugs{}, h).Query(t.Context(), "select * from t where w = 20")
		is.NotError(t, err)
		for _, err := range rows.All() {
			is.NotError(t, err)
			break
		}
		is.Equal(t, "statement.access:index statement.index:i statement.rows_read:1 statement.rows:1 outcome:ok", reading(h.events[0]))
	})

	t.Run("should give the direction that the engine drew for a query in the event, and none for a statement that drew none", func(t *testing.T) {
		newTable := func() *fake {
			return newFake().with("t", []string{"k", "w"}, []int64{1, 10}, []int64{2, 20}).index("i", "t", 1)
		}
		// query src on a connection of the engine of the host and the options, and give its event.
		query := func(h host.Host, o Options, src string) map[string]string {
			t.Helper()
			r := &recorder{}
			o.Logger = slog.New(r)
			rows, err := newEngine(newTable(), h, o).Conn().Query(t.Context(), src)
			is.NotError(t, err)
			for _, err := range rows.All() {
				is.NotError(t, err)
			}
			is.Equal(t, 1, len(r.events))
			return r.events[0]
		}

		// The host gives an even number, forward, and then an odd one, backward, for every access.
		h := &drawHost{Host: host.New(), draws: []uint64{2, 7}}
		is.Equal(t, "forward", query(h, Options{}, "select * from t")[attrDirection])
		is.Equal(t, "backward", query(h, Options{}, "select * from t where w = 20")[attrDirection])
		is.Equal(t, "forward", query(h, Options{}, "select * from t where k = 1")[attrDirection])
		is.Equal(t, "backward", query(h, Options{}, "select * from t where k is null")[attrDirection])

		// A query of an engine with a seed has the direction of the first draw of the seed.
		want := map[bool]string{false: "forward", true: "backward"}[newEngine(nil, h, Options{Directions: new(uint64(3))}).reading(true).backward]
		is.Equal(t, want, query(h, Options{Directions: new(uint64(3))}, "select * from t")[attrDirection])

		// A query whose path forces a direction draws none.
		_, ok := query(h, Options{path: path{direction: directionBackward}}, "select * from t")[attrDirection]
		is.True(t, !ok)

		// A select that Exec runs is a query too, and draws.
		r := &recorder{}
		_, err := newEngine(newTable(), h, Options{Logger: slog.New(r)}).Conn().Exec(t.Context(), "select * from t")
		is.NotError(t, err)
		is.Equal(t, "forward", r.events[0][attrDirection])

		// An update, a delete, and a statement that reads no rows draw none.
		for _, src := range []string{"update t set w = 30 where k = 1", "delete from t where k = 2", "insert into t values (3, 30)"} {
			r := &recorder{}
			_, _ = newLoggedConn(newTable(), bugs{}, r).Exec(t.Context(), src)
			is.Equal(t, 1, len(r.events), src)
			_, ok := r.events[0][attrDirection]
			is.True(t, !ok, src)
		}

		// In a write transaction and in a read-only one, a query draws, and an update and a delete
		// draw none, so the queries take the draws in turn.
		for _, readOnly := range []bool{false, true} {
			r := &recorder{}
			h := &drawHost{Host: host.New(), draws: []uint64{2, 7}}
			c := newEngine(newTable(), h, Options{Logger: slog.New(r)}).Conn()
			begin := map[bool]func(context.Context) error{false: c.Begin, true: c.BeginReadOnly}[readOnly]
			is.NotError(t, begin(t.Context()))
			var directions []string
			for _, src := range []string{"update t set w = 30 where k = 1", "select * from t where w = 20", "delete from t where k = 2", "select * from t"} {
				if strings.HasPrefix(src, "select") {
					rows, err := c.Query(t.Context(), src)
					is.NotError(t, err)
					for _, err := range rows.All() {
						is.NotError(t, err)
					}
				} else {
					_, _ = c.Exec(t.Context(), src)
				}
				directions = append(directions, r.events[len(r.events)-1][attrDirection])
				// Every statement of the transaction reads by an access, which its event names.
				is.True(t, r.events[len(r.events)-1][attrAccess] != "", src)
			}
			is.NotError(t, c.Rollback(t.Context()))
			is.Equal(t, "[ forward  backward]", fmt.Sprint(directions), fmt.Sprint("read-only: ", readOnly))
			is.Equal(t, 2, h.drawn)
		}
	})
}

// beginCounter is a fake that counts the write transactions that begin.
type beginCounter struct {
	*fake
	begins int
}

func (b *beginCounter) begin(ctx context.Context) (writeTx, error) {
	b.begins++
	return b.fake.begin(ctx)
}

// busyReader is a reader whose read transaction is open, so every read fails with
// [core.ErrReaderBusy].
type busyReader struct{}

func (busyReader) read(context.Context) (readTx, error) {
	return nil, fmt.Errorf("busy: %w", core.ErrReaderBusy)
}

func (busyReader) close(context.Context) error {
	return nil
}

func TestEngine_write(t *testing.T) {
	t.Run("should annotate and commit a statement that succeeds, and roll back one that fails, at each step", func(t *testing.T) {
		f := newFake()
		conn := newTestConn(f, bugs{})
		_, err := conn.Exec(t.Context(), "; "+t1+" ; -- x")
		is.NotError(t, err)
		is.Equal(t, "[table t1 create t1 annotate "+t1+" ; commit]", fmt.Sprint(f.calls))

		f.calls = nil
		_, err = conn.Exec(t.Context(), t1)
		is.Equal(t, "table t1 already exists", err.Error())
		is.Equal(t, "[table t1 rollback]", fmt.Sprint(f.calls))

		f.calls, f.insertFails = nil, errors.New("insert fails")
		_, err = conn.Exec(t.Context(), "insert into t1 (v1) values (1)")
		is.Equal(t, "insert fails", err.Error())
		is.Equal(t, "[table t1 insert t1 1 rollback]", fmt.Sprint(f.calls))

		f.calls, f.insertFails, f.annotateFails = nil, nil, errors.New("annotate fails")
		_, err = conn.Exec(t.Context(), "insert into t1 (v1) values (1)")
		is.Equal(t, "annotate fails", err.Error())
		is.Equal(t, "[table t1 insert t1 1 annotate insert into t1 (v1) values (1) rollback]", fmt.Sprint(f.calls))

		f.calls, f.annotateFails, f.commitFails = nil, nil, core.ErrOutcomeUnknown
		res, err := conn.Exec(t.Context(), "insert into t1 (v1) values (2)")
		is.True(t, errors.Is(err, core.ErrOutcomeUnknown))
		is.Equal(t, Result{SetsChanges: true}, res)
		is.Equal(t, "commit", f.calls[len(f.calls)-1])
		is.Equal(t, 0, f.open)
	})

	t.Run("should look up a statement of its own that does nothing on a reader of its own while the reader of the connection is busy, and never begin a write transaction", func(t *testing.T) {
		d := &beginCounter{fake: newFake().with("t1", []string{"v1"})}
		h := &recorder{}
		conn := newEngine(d, host.New(), Options{Logger: slog.New(h)}).Conn()
		// The reader of the connection is held, as by the rows of an earlier query.
		conn.rd = busyReader{}
		for _, src := range []string{"create table if not exists t1 (v1 int primary key) strict, without rowid", "drop table if exists nosuch"} {
			_, err := conn.Exec(t.Context(), src)
			is.NotError(t, err, src)
		}
		is.Equal(t, 0, d.begins, "the write transactions")
		is.Equal(t, 2, d.opened, "the readers opened")
		is.Equal(t, 0, d.readers, "the readers open")
		is.Equal(t, 0, d.open, "the transactions open")
		// It wrote nothing, so its event has the position of the read transaction and no parent.
		is.Equal(t, fmt.Sprintf("map[msg:statement outcome:ok statement.kind:drop_table statement.nothing:true statement.position:%v statement.rows:0 statement.table:nosuch]", format.EmptyLog), h.last())

		// A statement that has work to do still takes the write path.
		_, err := conn.Exec(t.Context(), "drop table if exists t1")
		is.NotError(t, err)
		is.Equal(t, 1, d.begins, "the write transactions")

		// Where the read cannot begin for another reason, the write transaction looks, finds nothing to
		// do, and rolls back without an annotation or a commit.
		d.readFails, d.calls = errors.New("the read fails"), nil
		_, err = conn.Exec(t.Context(), "drop table if exists nosuch")
		is.NotError(t, err)
		is.Equal(t, 2, d.begins, "the write transactions")
		is.Equal(t, "[table nosuch rollback]", fmt.Sprint(d.calls))
		// It wrote nothing, so its event has the position of the write transaction and no parent.
		is.Equal(t, fmt.Sprintf("map[msg:statement outcome:ok statement.kind:drop_table statement.nothing:true statement.position:%v statement.rows:0 statement.table:nosuch]", format.EmptyLog), h.last())

		// And where the reader of its own cannot be opened.
		d.readFails, d.readerFails, d.calls = nil, errors.New("the reader cannot be opened"), nil
		_, err = conn.Exec(t.Context(), "drop table if exists nosuch")
		is.NotError(t, err)
		is.Equal(t, 3, d.begins, "the write transactions")
		is.Equal(t, "[table nosuch rollback]", fmt.Sprint(d.calls))
	})

	t.Run("should fail with the stop of the instance for a statement of its own that does nothing when the end of its read transaction meets it, and with any other failure of that end", func(t *testing.T) {
		d := &beginCounter{fake: newFake().with("t1", []string{"v1"})}
		conn := newEngine(d, host.New(), Options{}).Conn()
		d.endFails = fmt.Errorf("%w: local I/O failure", core.ErrStopped)
		for _, src := range []string{"create table if not exists t1 (v1 int primary key) strict, without rowid", "drop table if exists nosuch"} {
			_, err := conn.Exec(t.Context(), src)
			is.True(t, errors.Is(err, core.ErrStopped), src)
		}
		is.Equal(t, 0, d.begins, "the write transactions")

		d.endFails = errors.New("the end fails")
		_, err := conn.Exec(t.Context(), "drop table if exists nosuch")
		is.Equal(t, "the end fails", err.Error())
		is.Equal(t, 0, d.begins, "the write transactions")

		// An end that succeeds still gives the stop, which the instance had before it.
		d.endFails = nil
		d.stop = fmt.Errorf("%w: local I/O failure", core.ErrStopped)
		_, err = conn.Exec(t.Context(), "drop table if exists nosuch")
		is.True(t, errors.Is(err, core.ErrStopped), fmt.Sprint(err))
		is.Equal(t, 0, d.begins, "the write transactions")
	})

	t.Run("should report a statement whose commit got through before the stop as committed, of its own and at the commit of its transaction", func(t *testing.T) {
		stop := fmt.Errorf("%w: local I/O failure", core.ErrStopped)
		f := newFake().with("t1", []string{"v1"})
		f.stopAtCommit = stop
		conn := newTestConn(f, bugs{})
		res, err := conn.Exec(t.Context(), "insert into t1 (v1) values (1)")
		is.NotError(t, err)
		is.Equal(t, int64(1), res.Changes)
		is.True(t, errors.Is(f.stop, core.ErrStopped), "the stop came after the commit")

		// A statement without RETURNING run as a query gives empty rows, which close without the stop.
		f.stop = nil
		rows, err := conn.Query(t.Context(), "insert into t1 (v1) values (2)")
		is.NotError(t, err)
		is.True(t, errors.Is(f.stop, core.ErrStopped), "the stop came after the commit")
		for row, err := range rows.All() {
			t.Fatal("a row:", row, err)
		}
		is.NotError(t, rows.Close())

		f.stop = nil
		is.NotError(t, conn.Begin(t.Context()))
		_, err = conn.Exec(t.Context(), "insert into t1 (v1) values (3)")
		is.NotError(t, err)
		is.NotError(t, conn.Commit(t.Context()))
		is.True(t, errors.Is(f.stop, core.ErrStopped), "the stop came after the commit")
	})

	t.Run("should fail with the stop of the instance when closing empty rows of an uncommitted statement in a transaction, and succeed outside a transaction", func(t *testing.T) {
		stop := fmt.Errorf("%w: local I/O failure", core.ErrStopped)
		f := newFake().with("t1", []string{"v1"})
		conn := newTestConn(f, bugs{})

		outside, err := conn.Query(t.Context(), "insert into t1 (v1) values (1)")
		is.NotError(t, err)
		is.True(t, !outside.Holds())
		is.Equal(t, 0, len(outside.Columns()))

		is.NotError(t, conn.Begin(t.Context()))
		inTx, err := conn.Query(t.Context(), "insert into t1 (v1) values (2)")
		is.NotError(t, err)
		is.True(t, !inTx.Holds())
		is.Equal(t, 0, len(inTx.Columns()))

		f.stop = stop
		for row, err := range inTx.All() {
			t.Fatal("a row:", row, err)
		}
		is.True(t, errors.Is(inTx.Close(), core.ErrStopped), "uncommitted statement in a transaction")
		is.NotError(t, outside.Close(), "committed statement outside a transaction")

		// A stop by the close of the database is no failure.
		f.stop = fmt.Errorf("%w: %w", core.ErrStopped, core.ErrClosed)
		is.NotError(t, inTx.Close())

		// The keepRead planted bug does not hide the stop on empty rows that hold no read transaction.
		f2 := newFake().with("t1", []string{"v1"})
		c2 := newTestConn(f2, bugs{keepRead: true})
		is.NotError(t, c2.Begin(t.Context()))
		r2, err := c2.Query(t.Context(), "insert into t1 (v1) values (2)")
		is.NotError(t, err)
		f2.stop = stop
		is.True(t, errors.Is(r2.Close(), core.ErrStopped))
	})

	t.Run("should fail with the stop of the instance for a statement of its own that does nothing in its write transaction", func(t *testing.T) {
		d := &beginCounter{fake: newFake().with("t1", []string{"v1"})}
		conn := newEngine(d, host.New(), Options{}).Conn()
		// The read of the statement fails, so it looks in its write transaction.
		d.readFails = errors.New("the read fails")
		d.stop = fmt.Errorf("%w: local I/O failure", core.ErrStopped)
		_, err := conn.Exec(t.Context(), "create table if not exists t1 (v1 int primary key) strict, without rowid")
		is.True(t, errors.Is(err, core.ErrStopped), fmt.Sprint(err))
		is.Equal(t, 1, d.begins, "the write transactions")
		is.Equal(t, "rollback", d.calls[len(d.calls)-1])
		is.Equal(t, 0, d.open)

		d.stop = fmt.Errorf("%w: %w", core.ErrStopped, core.ErrClosed)
		_, err = conn.Exec(t.Context(), "create table if not exists t1 (v1 int primary key) strict, without rowid")
		is.NotError(t, err)
	})

	t.Run("should roll back when an operator panics", func(t *testing.T) {
		f := newFake().with("t1", []string{"v1"})
		f.insertPanics = true
		conn := newTestConn(f, bugs{})
		func() {
			defer func() { is.Equal(t, "the insert panics", recover()) }()
			_, _ = conn.Exec(t.Context(), "insert into t1 (v1) values (1)")
		}()
		is.Equal(t, "rollback", f.calls[len(f.calls)-1])
		is.Equal(t, 0, f.open)
	})

	t.Run("should pass on the error of a begin", func(t *testing.T) {
		f := newFake()
		f.beginFails = core.ErrNoLease
		_, err := newTestConn(f, bugs{}).Exec(t.Context(), t1)
		is.True(t, errors.Is(err, core.ErrNoLease))
		_, err = newTestConn(f, bugs{}).Query(t.Context(), t1)
		is.True(t, errors.Is(err, core.ErrNoLease))
	})

	t.Run("should acknowledge a commit of unknown outcome, and leave a failed transaction open, with the planted bugs", func(t *testing.T) {
		f := newFake().with("t1", []string{"v1"})
		f.commitFails = core.ErrOutcomeUnknown
		res, err := newTestConn(f, bugs{ackUnknown: true}).Exec(t.Context(), "insert into t1 (v1) values (1)")
		is.NotError(t, err)
		is.Equal(t, Result{Changes: 1, SetsChanges: true}, res)
		f.commitFails = core.ErrNoLease
		_, err = newTestConn(f, bugs{ackUnknown: true}).Exec(t.Context(), "insert into t1 (v1) values (2)")
		is.True(t, errors.Is(err, core.ErrNoLease))
		f.commitFails = nil

		f = newFake()
		_, err = newTestConn(f, bugs{keepOpen: true}).Exec(t.Context(), "drop table t")
		is.True(t, err != nil)
		is.Equal(t, 1, f.open)

		f = newFake().with("t1", []string{"v1"})
		rows, err := newTestConn(f, bugs{keepRead: true}).Query(t.Context(), "select * from t1")
		is.NotError(t, err)
		is.NotError(t, rows.Close())
		is.Equal(t, 1, f.open)
		rows, err = newTestConn(f, bugs{keepRead: true}).Query(t.Context(), "drop table t1")
		is.NotError(t, err)
		is.NotError(t, rows.Close())
	})

	t.Run("should check an insert in a read transaction of its own, and write without the check, with the planted bug", func(t *testing.T) {
		f := newFake().with("t1", []string{"v1"})
		_, err := newTestConn(f, bugs{checkOutside: true}).Exec(t.Context(), "insert into t1 (v1) values (1)")
		is.NotError(t, err)
		is.Equal(t, "[table t1 get t1 1 end table t1 upsert t1 1 annotate insert into t1 (v1) values (1) commit]", fmt.Sprint(f.calls))
		_, err = newTestConn(f, bugs{checkOutside: true}).Exec(t.Context(), "insert into t1 (v1) values (1)")
		is.Equal(t, "UNIQUE constraint failed: t1.v1", err.Error())
		_, err = newTestConn(f, bugs{checkOutside: true}).Exec(t.Context(), "insert into t2 (v1) values (1)")
		is.Equal(t, "no such table: t2", err.Error())
		f.readFails = core.ErrNoLease
		_, err = newTestConn(f, bugs{checkOutside: true}).Exec(t.Context(), "insert into t1 (v1) values (1)")
		is.True(t, errors.Is(err, core.ErrNoLease))
		is.Equal(t, 0, f.open)
		// Only an insert is checked so.
		_, err = newTestConn(f, bugs{checkOutside: true}).Exec(t.Context(), "drop table t1")
		is.NotError(t, err)
	})
}

// replaying is a [replayer] on the transaction tx whose run reads a row, writes the table "run", and
// fails with err, and whose replay reads two rows, sees whether the table "run" is there, and gives
// replayed. It may replay if may, and replays an error that matches errReplayed.
type replaying struct {
	tx            *memTx
	may           bool
	err, replayed error
	// saved reports whether a savepoint was open during the run, and sawRun whether the replay saw the
	// change of the run.
	saved, sawRun bool
	replayCount   int
}

var errReplayed = errors.New("a row fails")

// failingTx is a [memTx] whose savepoint, release, and roll back to the savepoint fail with fails
// where they say so.
type failingTx struct {
	*memTx
	fails                                       error
	savepointFails, releaseFails, rollbackFails bool
}

func (x *failingTx) savepoint(ctx context.Context) error {
	if x.savepointFails {
		return x.fails
	}
	return x.memTx.savepoint(ctx)
}

func (x *failingTx) release(ctx context.Context) error {
	if x.releaseFails {
		return x.fails
	}
	return x.memTx.release(ctx)
}

func (x *failingTx) rollbackTo(ctx context.Context) error {
	if x.rollbackFails {
		return x.fails
	}
	return x.memTx.rollbackTo(ctx)
}

func (s *replaying) check(context.Context) error { return nil }
func (s *replaying) mayReplay() bool             { return s.may }
func (s *replaying) replays(err error) bool      { return errors.Is(err, errReplayed) }

func (s *replaying) run(context.Context) (int64, error) {
	s.saved = s.tx.saved != nil
	s.tx.read++
	s.tx.tables["run"] = &memTable{}
	return 1, s.err
}

func (s *replaying) replay(context.Context) (int64, error) {
	s.replayCount++
	s.tx.read += 2
	_, s.sawRun = s.tx.tables["run"]
	return 2, s.replayed
}

func TestRunSink(t *testing.T) {
	// newReplaying on a transaction of a new memory, and a report of what it reads, in the
	// transaction of its own if own, and otherwise in one with a savepoint open.
	newReplaying := func(t *testing.T, own bool, err, replayed error) (*replaying, *report, int64, error) {
		t.Helper()
		m := &memory{tables: map[string]*memTable{}}
		w, begun := m.begin(t.Context())
		is.NotError(t, begun)
		tx := w.(*memTx)
		s := &replaying{tx: tx, may: true, err: err, replayed: replayed}
		r := &report{}
		r.reader, r.before = tx, tx.rowsRead()
		if own {
			n, err := runSavepointed(t.Context(), r, tx, s)
			return s, r, n, err
		}
		is.NotError(t, tx.savepoint(t.Context()))
		n, err := runSink(t.Context(), r, tx, s)
		return s, r, n, err
	}

	for _, own := range []bool{false, true} {
		t.Run(fmt.Sprint("should give the error of a replay on the state before the run, and leave its reads out of the report, of its own: ", own), func(t *testing.T) {
			sqlites := errors.New("SQLite's error")
			s, r, _, err := newReplaying(t, own, errReplayed, sqlites)
			is.Equal(t, sqlites, err)
			is.Equal(t, 1, s.replayCount)
			is.True(t, s.saved, "a savepoint during the run")
			is.True(t, !s.sawRun, "the replay sees the change of the run")
			is.Equal(t, int64(1), r.reader.rowsRead()-r.before, "the rows read")
			// A savepoint is open after the replay in a transaction, whose statement then rolls back to
			// it, and none after a statement of its own.
			is.Equal(t, !own, s.tx.saved != nil, "a savepoint after the replay")
		})

		t.Run(fmt.Sprint("should give an internal error for a replay that succeeds, of its own: ", own), func(t *testing.T) {
			_, _, _, err := newReplaying(t, own, errReplayed, nil)
			is.True(t, errors.Is(err, ErrInternal), fmt.Sprint(err))
		})

		t.Run(fmt.Sprint("should succeed with the planted bug evalStops when the replay stops, of its own: ", own), func(t *testing.T) {
			_, _, n, err := newReplaying(t, own, errReplayed, errStopped)
			is.NotError(t, err)
			is.Equal(t, int64(2), n)
		})

		t.Run(fmt.Sprint("should not replay a run that succeeds, or that fails with an error that it does not replay, of its own: ", own), func(t *testing.T) {
			s, _, n, err := newReplaying(t, own, nil, nil)
			is.NotError(t, err)
			is.Equal(t, int64(1), n)
			other := errors.New("the cache fails")
			s2, _, _, err := newReplaying(t, own, other, nil)
			is.Equal(t, other, err)
			is.Equal(t, 0, s.replayCount+s2.replayCount)
		})
	}

	t.Run("should give the errors of the savepoint, of its release, and of the roll back to it", func(t *testing.T) {
		sqlites, fails := errors.New("SQLite's error"), errors.New("the call fails")
		for _, c := range []struct {
			name string
			// savepoint, release, and rollbackTo are the calls that fail, and err the run's error.
			savepoint, release, rollbackTo bool
			err                            error
			want                           error
			replays                        int
		}{
			{name: "a savepoint before the run", savepoint: true, want: fails},
			{name: "a release after a run that succeeds", release: true, want: fails},
			{name: "a release after a replay, which gives the replay's error", release: true, err: errReplayed, want: sqlites, replays: 1},
			{name: "a roll back before the replay", rollbackTo: true, err: errReplayed, want: fails},
		} {
			t.Run(c.name, func(t *testing.T) {
				m := &memory{tables: map[string]*memTable{}}
				w, err := m.begin(t.Context())
				is.NotError(t, err)
				tx := &failingTx{memTx: w.(*memTx), fails: fails, savepointFails: c.savepoint, releaseFails: c.release, rollbackFails: c.rollbackTo}
				s := &replaying{tx: tx.memTx, may: true, err: c.err, replayed: sqlites}
				_, err = runSavepointed(t.Context(), &report{}, tx, s)
				is.Equal(t, c.want, err)
				is.Equal(t, c.replays, s.replayCount)
			})
		}
	})

	t.Run("should take no savepoint for a statement of its own that may not replay", func(t *testing.T) {
		m := &memory{tables: map[string]*memTable{}}
		w, err := m.begin(t.Context())
		is.NotError(t, err)
		s := &replaying{tx: w.(*memTx), err: errReplayed}
		_, err = runSavepointed(t.Context(), &report{}, w, s)
		is.Equal(t, errReplayed, err)
		is.True(t, !s.saved, "a savepoint during the run")
		is.Equal(t, 0, s.replayCount)
	})
}

func TestEngine_query(t *testing.T) {
	t.Run("should end the read transaction when building the query panics", func(t *testing.T) {
		f := newFake()
		f.tablePanics = true
		conn := newTestConn(f, bugs{})
		for _, src := range []string{"select * from t1", "select * from T1"} {
			func() {
				defer func() { is.Equal(t, "the lookup panics", recover()) }()
				_, _ = conn.Query(t.Context(), src)
			}()
			is.Equal(t, 0, f.open)
		}
	})

	t.Run("should give a failure of the end of the read transaction from Close after an early stop, once", func(t *testing.T) {
		f := newFake().with("t1", []string{"v1"}, []int64{1}, []int64{2})
		f.endFails = errors.New("the end fails")
		rows, err := newTestConn(f, bugs{}).Query(t.Context(), "select * from t1")
		is.NotError(t, err)
		for _, err := range rows.All() {
			is.NotError(t, err)
			break
		}
		is.Equal(t, "the end fails", rows.Close().Error())
		is.NotError(t, rows.Close())

		rows, err = newTestConn(f, bugs{}).Query(t.Context(), "select * from t1")
		is.NotError(t, err)
		var last error
		for _, err := range rows.All() {
			last = err
		}
		is.Equal(t, "the end fails", last.Error())
		is.NotError(t, rows.Close())
	})

	t.Run("should end a loop that reads the rows to their end with the stop of the instance when the end of the read transaction meets it", func(t *testing.T) {
		f := newFake().with("t1", []string{"v1"}, []int64{1}, []int64{2})
		f.endFails = fmt.Errorf("%w: local I/O failure", core.ErrStopped)
		rows, err := newTestConn(f, bugs{}).Query(t.Context(), "select * from t1")
		is.NotError(t, err)
		var n int
		var last error
		for row, err := range rows.All() {
			if err != nil {
				last = err
				continue
			}
			is.True(t, row != nil)
			n++
		}
		is.Equal(t, 2, n)
		is.True(t, errors.Is(last, core.ErrStopped))
		is.Equal(t, 0, f.open)

		// A query that finds no row ends with the stop too, and not as an empty answer.
		rows, err = newTestConn(f, bugs{}).Query(t.Context(), "select * from t1 where v1 = 9")
		is.NotError(t, err)
		last = nil
		for _, err := range rows.All() {
			last = err
		}
		is.True(t, errors.Is(last, core.ErrStopped))
		is.Equal(t, 0, f.open)
	})

	t.Run("should give the stop of the instance from Close, also during a loop and after the end of the rows, but not after the close of the database", func(t *testing.T) {
		stop := fmt.Errorf("%w: local I/O failure", core.ErrStopped)
		f := newFake().with("t1", []string{"v1"}, []int64{1}, []int64{2})
		conn := newTestConn(f, bugs{})

		// Rows read to their end before the stop.
		rows, err := conn.Query(t.Context(), "select * from t1")
		is.NotError(t, err)
		for _, err := range rows.All() {
			is.NotError(t, err)
		}
		f.stop = stop
		is.True(t, errors.Is(rows.Close(), core.ErrStopped))

		// Rows closed before their first row.
		f.stop = nil
		rows, err = conn.Query(t.Context(), "select * from t1")
		is.NotError(t, err)
		f.stop = stop
		is.True(t, errors.Is(rows.Close(), core.ErrStopped))
		is.Equal(t, 0, f.open)

		// Rows closed during a loop, which ends at its next row.
		f.stop = nil
		rows, err = conn.Query(t.Context(), "select * from t1")
		is.NotError(t, err)
		var n int
		for _, err := range rows.All() {
			is.NotError(t, err)
			n++
			f.stop = stop
			is.True(t, errors.Is(rows.Close(), core.ErrStopped))
		}
		is.Equal(t, 1, n)
		is.Equal(t, 0, f.open)

		// A stop by the close of the database is no failure.
		f.stop = fmt.Errorf("%w: %w", core.ErrStopped, core.ErrClosed)
		rows, err = conn.Query(t.Context(), "select * from t1")
		is.NotError(t, err)
		is.NotError(t, rows.Close())
		f.stop = nil
	})

	t.Run("should give the rows of a RETURNING outside a transaction and close them without the stop of the instance, and give the stop for those of a RETURNING in a transaction", func(t *testing.T) {
		stop := fmt.Errorf("%w: local I/O failure", core.ErrStopped)
		f := newFake().with("t1", []string{"v1"})
		conn := newTestConn(f, bugs{})
		rows, err := conn.Query(t.Context(), "insert into t1 (v1) values (1) returning v1")
		is.NotError(t, err)
		// The statement is committed: its rows are its answer, and no read.
		f.stop = stop
		var n int
		for _, err := range rows.All() {
			is.NotError(t, err)
			n++
		}
		is.Equal(t, 1, n)
		is.NotError(t, rows.Close())

		f.stop = nil
		is.NotError(t, conn.Begin(t.Context()))
		rows, err = conn.Query(t.Context(), "insert into t1 (v1) values (2) returning v1")
		is.NotError(t, err)
		f.stop = stop
		var last error
		n = 0
		for _, err := range rows.All() {
			if err != nil {
				last = err
				continue
			}
			n++
		}
		is.Equal(t, 0, n)
		is.True(t, errors.Is(last, core.ErrStopped))
		is.True(t, errors.Is(rows.Close(), core.ErrStopped))
		f.stop = nil
		is.NotError(t, conn.Rollback(t.Context()))
	})

	t.Run("should end the read transaction when the query cannot be built, and pass on the error of a read", func(t *testing.T) {
		f := newFake()
		conn := newTestConn(f, bugs{})
		_, err := conn.Query(t.Context(), "select * from t1")
		is.Equal(t, "no such table: t1", err.Error())
		is.Equal(t, "[table t1 end]", fmt.Sprint(f.calls))
		f.readFails = core.ErrStopped
		_, err = conn.Query(t.Context(), "select * from t1")
		is.True(t, errors.Is(err, core.ErrStopped))
		_, err = conn.Exec(t.Context(), "select * from t1")
		is.True(t, errors.Is(err, core.ErrStopped))
		is.Equal(t, 0, f.open)
	})

	t.Run("should end the read transaction once, after an error in the middle", func(t *testing.T) {
		f := newFake().with("t1", []string{"v1"}, []int64{1}, []int64{2})
		f.scanFails = 1
		conn := newTestConn(f, bugs{})
		rows, err := conn.Query(t.Context(), "select * from t1")
		is.NotError(t, err)
		var last error
		for _, err := range rows.All() {
			last = err
		}
		is.Equal(t, "the scan fails", last.Error())
		is.NotError(t, rows.Close())
		is.Equal(t, 0, f.open)
		_, err = conn.Exec(t.Context(), "select * from t1")
		is.Equal(t, "the scan fails", err.Error())
		is.Equal(t, 0, f.open)
	})

	t.Run("should keep the read transaction when Close is called during the loop, until the loop ends", func(t *testing.T) {
		f := newFake().with("t1", []string{"v1"}, []int64{1}, []int64{2})
		rows, err := newTestConn(f, bugs{}).Query(t.Context(), "select * from t1")
		is.NotError(t, err)
		n := 0
		for _, err := range rows.All() {
			is.NotError(t, err)
			n++
			is.NotError(t, rows.Close())
			is.Equal(t, 1, f.open)
			is.Equal(t, 1, f.scans)
		}
		is.Equal(t, 1, n)
		is.Equal(t, 0, f.open)
	})

	t.Run("should give each row once, and nothing in a second loop", func(t *testing.T) {
		f := newFake().with("t1", []string{"v1"}, []int64{1}, []int64{2})
		rows, err := newTestConn(f, bugs{}).Query(t.Context(), "select * from t1")
		is.NotError(t, err)
		is.Equal(t, "[{v1 INT}]", fmt.Sprint(rows.Columns()))
		n := 0
		for _, err := range rows.All() {
			is.NotError(t, err)
			for _, err := range rows.All() {
				t.Fatal("a row in a loop inside the loop", err)
			}
			n++
		}
		for _, err := range rows.All() {
			t.Fatal("a row in a second loop", err)
		}
		is.Equal(t, 2, n)
		is.Equal(t, 0, f.open)
	})
}

func TestEngine_syntaxError(t *testing.T) {
	t.Run("should give the syntax error without a transaction, whatever the database holds", func(t *testing.T) {
		f := newFake().with("t1", []string{"v1"})
		f.readFails, f.beginFails = core.ErrNoLease, core.ErrNoLease
		conn := newTestConn(f, bugs{})
		_, err := conn.Exec(t.Context(), "create table T1 (v1 int primary key) strict without rowid")
		is.Equal(t, `near "without": syntax error`, err.Error())
		_, err = conn.Query(t.Context(), "create table t1 (")
		is.Equal(t, "incomplete input", err.Error())
		is.Equal(t, 0, len(f.calls))
	})
}

func TestConn(t *testing.T) {
	const query = "select * from t1"
	// read the rows of the query on c to their end.
	read := func(t *testing.T, c *Conn) {
		t.Helper()
		rows, err := c.Query(t.Context(), query)
		is.NotError(t, err)
		for _, err := range rows.All() {
			is.NotError(t, err)
		}
	}

	t.Run("should open no reader for a connection that only writes, one at its first read, and keep that one until it is closed", func(t *testing.T) {
		f := newFake().with("t1", []string{"v1"})
		c := newTestConn(f, bugs{})
		_, err := c.Exec(t.Context(), "insert into t1 (v1) values (1)")
		is.NotError(t, err)
		_, err = c.Exec(t.Context(), "selec")
		is.True(t, err != nil)
		is.Equal(t, 0, f.opened)

		read(t, c)
		_, err = c.Exec(t.Context(), query)
		is.NotError(t, err)
		rows, err := c.Query(t.Context(), query)
		is.NotError(t, err)
		is.NotError(t, rows.Close())
		is.Equal(t, 1, f.opened)
		is.Equal(t, 1, f.readers)

		is.NotError(t, c.Close(t.Context()))
		is.Equal(t, 0, f.readers)
		is.Equal(t, 0, f.open)
		is.NotError(t, c.Close(t.Context()))
		is.Equal(t, 0, f.readers)
	})

	t.Run("should give each connection of an engine a reader of its own", func(t *testing.T) {
		f := newFake().with("t1", []string{"v1"}, []int64{1})
		e := newEngine(f, host.New(), Options{})
		first, second := e.Conn(), e.Conn()
		read(t, first)
		read(t, second)
		read(t, first)
		is.Equal(t, 2, f.opened)
		is.NotError(t, first.Close(t.Context()))
		is.Equal(t, 1, f.readers)
		read(t, second)
		is.NotError(t, second.Close(t.Context()))
		is.Equal(t, 0, f.readers)
	})

	t.Run("should fail the statement whose reader cannot be opened, with one event, and open a reader for the next statement that reads", func(t *testing.T) {
		h := &recorder{}
		f := newFake().with("t1", []string{"v1"}, []int64{1})
		c := newLoggedConn(f, bugs{}, h)
		f.readerFails = core.ErrBusy
		_, err := c.Query(t.Context(), query)
		is.True(t, errors.Is(err, core.ErrBusy))
		_, err = c.Exec(t.Context(), query)
		is.True(t, errors.Is(err, core.ErrBusy))
		is.Equal(t, 2, len(h.events))
		is.Equal(t, "core_error", h.events[1][attrOutcome])
		is.Equal(t, 0, f.opened)
		is.Equal(t, 0, f.open)

		// A write needs no reader.
		_, err = c.Exec(t.Context(), "insert into t1 (v1) values (2)")
		is.NotError(t, err)

		f.readerFails = nil
		read(t, c)
		is.Equal(t, 1, f.opened)
		is.NotError(t, c.Close(t.Context()))
	})

	t.Run("should stay open when its reader is in use, and be closed with the error of any other close of its reader", func(t *testing.T) {
		f := newFake().with("t1", []string{"v1"}, []int64{1})
		c := newTestConn(f, bugs{})
		read(t, c)
		f.closeFails = fmt.Errorf("close: %w", core.ErrReaderInUse)
		is.True(t, errors.Is(c.Close(t.Context()), core.ErrReaderInUse))
		is.Equal(t, 1, f.readers)
		read(t, c)
		is.Equal(t, 1, f.opened)

		f.closeFails = errors.New("the close fails")
		is.Equal(t, "the close fails", c.Close(t.Context()).Error())
		is.Equal(t, 0, f.readers)
		is.NotError(t, c.Close(t.Context()))
	})

	t.Run("should be closed without the stop of the instance that the close of its reader gives", func(t *testing.T) {
		f := newFake().with("t1", []string{"v1"}, []int64{1})
		c := newTestConn(f, bugs{})
		read(t, c)
		f.closeFails = fmt.Errorf("%w: local I/O failure", core.ErrStopped)
		is.NotError(t, c.Close(t.Context()))
		is.Equal(t, 0, f.readers)
	})

	t.Run("should refuse a statement on a connection that is closed with an internal error, and open no reader for it", func(t *testing.T) {
		f := newFake().with("t1", []string{"v1"}, []int64{1})
		c := newTestConn(f, bugs{})
		read(t, c)
		is.NotError(t, c.Close(t.Context()))
		_, err := c.Query(t.Context(), query)
		is.True(t, errors.Is(err, ErrInternal))
		_, err = c.Exec(t.Context(), query)
		is.True(t, errors.Is(err, ErrInternal))
		_, err = c.Exec(t.Context(), "insert into t1 (v1) values (2)")
		is.True(t, errors.Is(err, ErrInternal))
		is.Equal(t, 1, f.opened)
		is.Equal(t, 0, f.open)
	})
}
