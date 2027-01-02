package engine_test

import (
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"iter"
	"log/slog"
	"maps"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"
	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/core/coretest"
	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/host"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sim"
	"maragu.dev/s4ql/internal/sql/sqlerr"
	"maragu.dev/s4ql/internal/sql/stmt"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/sqlite"
	"maragu.dev/s4ql/internal/store"
	"maragu.dev/s4ql/internal/store/simstore"
	"maragu.dev/s4ql/internal/testshard"
)

// hostRand is the [stmttest.Rand] of a host, for what the callers of a simulation draw for
// themselves: their waits, their transactions, and how they read the rows of a query. The statements
// come from the sequence of the seed, whatever the scheduler does.
type hostRand struct {
	h host.Host
}

func (r hostRand) IntN(n int) int { return int(r.h.Uint64() % uint64(n)) }
func (r hostRand) Uint64() uint64 { return r.h.Uint64() }

// workload of engine statements that callers run against instances of one database, under the
// scheduler, while the store fails, hangs, and loses requests: the environment of a simulation. Its
// statements are those of the sequence of the seed, with the profile of the seed, as
// [stmttest.ProfileOf] gives it, so a simulation is an environment and a profile, and a test runs an
// environment on the seeds of the profiles that it names. One turn of a caller in
// [stmttest.Profile.Transactions] is a transaction that spans statements instead of a statement of
// its own: see [run.transaction].
type workload struct {
	// instances that run at the start, each with its own cache and its callers.
	instances int
	callers   int
	// ops is the number of statements of each caller.
	ops int
	// think is the longest time that a caller waits before each statement, and timeout the timeout of
	// each statement.
	think, timeout time.Duration
	// durations of the lease, of which each instance draws one.
	durations []time.Duration
	faults    simstore.Faults
	// crashes of a random instance, each followed by a new instance on a copy of its cache or on an
	// empty cache. Under the address sanitizer there are none: see [run.crash].
	crashes int
	// closes of a random instance, each followed by opening it again on its cache.
	closes int
	// turns gives one caller on each of two live engines alternating bursts.
	turns bool
	// bugs planted in the engine or its storage core.
	bugs []string
	// once leaves out [run.determined], so that a planted bug that another check is there to find is not found by
	// that one first.
	once bool
	// idlers is the number of callers of each instance that hold a write transaction open and idle
	// across a cut-off of their instance from the store, for up to idle, and leave the last one open
	// after the end of the workload: see [run.idler].
	idlers int
	idle   time.Duration
	// held makes an idler hold the rows of an ORDER BY open while its transaction sits idle, and cuts the
	// instance off always: see [run.heldRows].
	held bool
}

// hammerWorkload has one instance whose callers hardly wait between their statements, so that two
// statements of one instance often run at once.
var hammerWorkload = &workload{
	instances: 1,
	callers:   4,
	ops:       30,
	think:     200 * time.Millisecond,
	timeout:   5 * time.Second,
	durations: []time.Duration{30 * time.Second},
	faults:    simstore.AllFaults(),
}

// defaultWorkload has two instances that compete for the lease, two callers on each, a crash and a
// close, and every fault of the store.
var defaultWorkload = &workload{
	instances: 2,
	callers:   2,
	ops:       20,
	think:     10 * time.Second,
	timeout:   5 * time.Second,
	durations: []time.Duration{20 * time.Second, 30 * time.Second},
	faults:    simstore.AllFaults(),
	crashes:   1,
	closes:    1,
}

// turnsWorkload keeps both engines and their readers across handovers.
// The partitions and failed fetches are drawn in [run.handover].
var turnsWorkload = &workload{
	instances: 2,
	turns:     true,
	timeout:   10 * time.Second,
	durations: []time.Duration{5 * time.Second, 8 * time.Second},
}

// idleWorkload is the default workload with an idler on each instance, whose write transactions sit
// idle while the instance is cut off from the store: see [run.idler].
var idleWorkload = func() workload {
	w := *defaultWorkload
	w.idlers, w.idle = 1, time.Minute
	return w
}()

// heldWorkload is [idleWorkload] whose idlers hold the rows of a query open: see [run.heldRows]. Only a
// planted bug runs it. Its transactions sit idle longer, since one ends for the lease only once another instance has taken it.
var heldWorkload = func() workload {
	w := idleWorkload
	w.held, w.idle = true, 3*time.Minute
	return w
}()

// attemptState of a statement, as its caller saw it.
type attemptState int

const (
	// pending is a statement whose call did not return, because its instance crashed.
	pending attemptState = iota
	// succeeded is a statement that succeeded: a write that succeeded, whose commit returned outside a
	// transaction that spans statements, or a query that gave its rows.
	succeeded
	// sqliteFailed is a statement that failed with SQLite's error.
	sqliteFailed
	// failed is a statement that failed with an error of the core or of the context that means that
	// it did nothing.
	failed
	// unknown is a write whose commit had an unknown outcome.
	unknown
	// skipped is a text that is not supported or holds no statement, or a call whose arguments the
	// engine refuses.
	skipped
	// notRun is a statement of a text of several statements after the one that failed, which did not
	// run, and so did nothing.
	notRun
)

// attempt of a statement.
type attempt struct {
	id   uint64
	node string
	src  string
	// ran is the text that ran in place of src, with its parameters written with numbers or names, as
	// [typedOf] says, or "" for src itself.
	ran string
	// typed is the call as it ran.
	typed typedCall
	// args are the arguments that the caller gave, as values of the engine.
	args  []*s4qlpb.Value
	query bool
	// reads is the number of times that the statement read the clock, by [attemptClock].
	reads int
	// write is true for a statement that changes the database if it succeeds.
	write bool
	// unchanged is set for an update or a delete that succeeded and found no row, and for an upsert that
	// succeeded and changed no row, by the engine's count, which changes nothing, so that a transaction
	// of it alone leaves no commit object. The engine's word is not taken for it: [run.verify] runs each
	// such statement of its own in SQLite.
	unchanged bool
	// nothing is set for a statement of IF NOT EXISTS or IF EXISTS that did nothing, by its event (see
	// [engine.AttrNothing]): it writes nothing, is not annotated, and is in no commit object. The
	// engine's word is not taken for it either: [run.verify] and [run.verifyTxs] run it in SQLite,
	// where it must change nothing.
	nothing bool
	// changes is the engine's count of changes of an update, a delete, or an upsert that succeeded,
	// which [run.verify] and [run.verifyTxs] compare with SQLite's.
	changes int64
	state   attemptState
	// answer of the statement: SQLite's error of a statement that failed with it, "not supported",
	// "no statement", or [wrongArguments] for one that was skipped, and the rows of a query that
	// succeeded.
	answer answer
	// position is the state that the statement saw, from its event.
	position string
	// access is how the statement read the rows of its table, and index the name of the index that it
	// read by, or that a create index or a drop index names, from its event: see [engine.AttrAccess]
	// and [engine.AttrIndex].
	access, index string
	// committed is the number of writes whose commit had returned when the statement started, or, for a
	// statement of a transaction that spans statements, when the begin of the transaction was called.
	committed int
	// partial is set for a query whose rows were not read to their end.
	partial bool
	// typeRefused is set for an insert, or a select with WHERE, that the engine refused as "not
	// supported" for a value of another type than its column, for a select with LIMIT that it refused so
	// for the argument of the LIMIT, and for a statement that it refused for a LIMIT whose ORDER BY can
	// tie, as [typeRule] says for all three; and for every refusal of an upsert, which [run.upsert]
	// judges.
	typeRefused bool
	// reason why a statement failed: no lease, stopped, timeout, or canceled.
	reason string
	// refusal distinguishes clock expiry, loss, and catch-up in turns.
	refusal string
	// tx is the transaction that spans statements that the statement ran in, or nil for a statement
	// of its own.
	tx *txRecord
	// gen is the generation of the engine of the node that ran the statement, and start and stop
	// the numbers of the run's clock of events when its call began and returned.
	gen         int
	start, stop uint64
	// subqueries are the values of the scalar subqueries of the statement, of slice 15, in the order of
	// the text, as the engine computed them the last time that it ran the statement, which its hook
	// gives the run (see [run.open]), or nil for a statement whose subqueries it did not compute.
	subqueries []*s4qlpb.Value
	// newer is set for a statement of a transaction that spans statements that started after a write
	// was committed since the begin of the transaction, which it must not see.
	newer bool
	// text is the text of several statements that the statement is of, or nil for a statement that
	// ran alone: see [run.several].
	text *severalText
	// call is the call of a join of the profile of joins, and event the attributes of its last event,
	// which [run.model] judges, or [run.rows] for an insert of several rows.
	call  stmttest.Call
	event map[string]string
	// logged are the attributes of its last event in every profile, for [run.strayed].
	logged map[string]string
}

// txRecord is a transaction that spans statements, as its caller saw it.
type txRecord struct {
	id       uint64
	node     string
	gen      int
	readOnly bool
	// stmts of the transaction, in their order.
	stmts []*attempt
	// adds is whether [run.leaveOpen] added a column in it.
	adds bool
	// committed is the number of writes whose commit had returned when the begin was called.
	committed int
	// start, began, ending, and stop are the numbers of the run's clock of events when the begin was
	// called, the begin returned, the commit or roll back was called, and it returned; 0 for what did
	// not happen.
	start, began, ending, stop uint64
	// commit is true if the caller called the commit, and not the roll back.
	commit bool
	// lost is set when a call of the transaction failed because its instance ended it for the lease.
	lost bool
	// end of the transaction: "" while it is open or its end did not return, because its instance
	// crashed, and otherwise "not begun", "committed", "unknown", "not committed", or "rolled back".
	end string
}

// writes of the transaction that succeeded, which its commit object must hold, in order: not those
// that did nothing.
func (t *txRecord) writes() []*attempt {
	var ws []*attempt
	for _, a := range t.stmts {
		if a.write && a.state == succeeded && !a.nothing {
			ws = append(ws, a)
		}
	}
	return ws
}

// position of the state that the statements of the transaction saw, from the first of them that
// saw one, or "" if none did.
func (t *txRecord) position() string {
	for _, a := range t.stmts {
		if a.position != "" {
			return a.position
		}
	}
	return ""
}

// idKey is the key of the context of a statement that holds its attempt.
type idKey struct{}

// node is one process: an instance of the host, its cache, its database, and its engine.
type node struct {
	name      string
	inst      *sim.Instance
	path      string
	lease     time.Duration
	client    *simstore.Client
	turnStore *turnStore
	lost      atomic.Bool
	// sources are what each catch-up of the node that ended well started from, as its event says. Guarded by mu.
	sources []string

	callers atomic.Int64
	// running is the number of statements that the node's callers run, and between the number of
	// texts of several statements that they run after a statement of the text succeeded.
	running   atomic.Int64
	between   atomic.Int64
	reopening atomic.Bool

	mu sync.Mutex
	d  *core.DB
	e  *engine.Engine
	// gen counts the opens of the node's database, so that it tells its engines apart.
	gen int
	// clients are the callers of the node, each with its connection.
	clients []*client
	// kept is the write transaction that an idler left open at its end, or nil: see [run.idler].
	kept *keptTx
}

// keptTx is a write transaction that an idler left open and idle at the end of the workload, on the
// connection c of the engine of the generation gen.
type keptTx struct {
	tx  *txRecord
	c   *engine.Conn
	gen int
}

func (n *node) current() (*core.DB, *engine.Engine) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.d, n.e
}

// generation of the engine e of the node, or -1 if it is not the current one.
func (n *node) generation(e *engine.Engine) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.e != e {
		return -1
	}
	return n.gen
}

// client is a caller of a node, which owns one connection of the engine, as a connection of a pool
// is one: every statement of the caller runs on it. When the node has opened its database again,
// the client closes the connection, whose database is closed, and takes one of the new engine.
type client struct {
	e *engine.Engine
	c *engine.Conn
}

// newClient of the node.
func (n *node) newClient() *client {
	c := &client{}
	n.mu.Lock()
	n.clients = append(n.clients, c)
	n.mu.Unlock()
	return c
}

// conn of the client on the engine e.
func (c *client) conn(ctx context.Context, r *run, e *engine.Engine) *engine.Conn {
	if c.e != e {
		c.close(ctx, r)
		c.e, c.c = e, e.Conn()
	}
	return c.c
}

// close the connection of the client, if it has one. No loop over its rows runs, so the close fails
// for nothing.
func (c *client) close(ctx context.Context, r *run) {
	if c.c == nil {
		return
	}
	if err := c.c.Close(ctx); err != nil {
		r.violate(ctx, "close of a connection: %v", err)
	}
	c.e, c.c = nil, nil
}

// do f as a task of the node's instance, and wait until it has returned.
func (n *node) do(ctx context.Context, name string, f func(ctx context.Context)) {
	_ = n.inst.Go(ctx, name, f).Wait(ctx)
}

// run is one run of a workload under the scheduler.
type run struct {
	// committing is the commit of the log whose statements [run.verify] runs, or nil, and chosen holds what
	// [run.insertSelect] ran for an insert of the log, by the ID of its attempt.
	committing *logCommit
	chosen     map[uint64]flatInsert
	budget     spoolSample
	t          testing.TB
	w          workload
	world      *sim.Scheduler
	// seed of the scheduler, from which each engine gets the seed of the orders of the rows of RETURNING.
	seed uint64
	// forms of the rows of the queries of its engines.
	forms engine.Forms
	store *simstore.Store
	dir   string

	mu         sync.Mutex
	nodes      []*node
	attempts   map[uint64]*attempt
	order      []*attempt
	committed  []uint64
	violations []string
	nextID     uint64
	// txs are the transactions that span statements, in the order of their begins.
	txs []*txRecord
	// texts of several statements that ran through ExecAll, in the order of their calls.
	texts  []*severalText
	nextTx uint64
	// clock of events of the run, which numbers the begins and ends of calls, so that their order
	// can be compared.
	clock uint64
	// q is the sequence of statements that every caller takes its next statement from, so that
	// they meet at the same tables.
	q *sequence
	// crashed databases, whose files [simulate] closes after the run: see [run.crash].
	crashed []*core.DB
	// checks is the number of integrity checks of caches: see [run.checkCache].
	checks int
	// ways in which the engines read their rows, by the node and the generation of each engine: "rules",
	// "every row", or "index" and the name of the index of its path, as [run.open] chooses them.
	ways map[string]string
	// engines by the node and the generation of each, as for ways, for the judgement of a statement by
	// its engine's path: see [run.listed].
	engines map[string]*engine.Engine
	// events of the run that are not statements: crashes, closes, and restarts, by kind.
	events map[string]int
	// wide is the number of rows of tables of several columns in the log, nulls the number of NULL
	// values in its rows, defaults the number of values in its rows that are the default of their
	// column, NULL apart, defaultTables the number of its create tables with a default,
	// expressionTables the number of those with a default that is an expression, and computedDefaults the
	// number of its commits of an insert that leaves out a column whose default is an expression, as
	// [run.verifyRows] counts them.
	wide, nulls, defaults, defaultTables, expressionTables, computedDefaults int
	// endedForLease are the numbers of the run's clock of events at which an instance ended a write
	// transaction because it lost its lease, by the node and the generation of its engine, as the
	// event of the storage core says: see [run.verifyOverlaps].
	endedForLease map[string][]uint64
	// timed holds the attempt that runs in each goroutine, by its ID, in a run of [stmttest.Time], of
	// [stmttest.ReturningExprs], or of [stmttest.ValuesExprs]: see [attemptClock].
	timed map[uint64]*attempt
	// snaps are the snapshots of a run of [stmttest.Snapshots], or nil.
	snaps *snapshots
}

// attemptClock is the host of an engine of a run of [stmttest.Time], of [stmttest.ReturningExprs], or of
// [stmttest.ValuesExprs], whose wall clock gives the statement that reads it the time of its call,
// [stmttest.Call.At], and a millisecond more at each later read of the statement, so that a statement that
// reads the clock twice gets two times where SQLite's clock, which stands at the time of the call, gives
// one. Statements run at once on one engine, and one waits between its start and its read, so the goroutine
// of a read tells whose it is: no task of the run runs in another goroutine than its own.
type attemptClock struct {
	clocked
	r *run
}

func (h attemptClock) Wall() time.Time {
	h.r.mu.Lock()
	defer h.r.mu.Unlock()
	a := h.r.timed[goroutine()]
	if a == nil || a.call.At.IsZero() {
		return standing
	}
	a.reads++
	return a.call.At.Add(time.Duration(a.reads-1) * time.Millisecond)
}

// goroutine is the ID of the calling goroutine, from the first line of its stack trace, "goroutine 123
// [running]:".
func goroutine() uint64 {
	var buf [64]byte
	id, _, _ := strings.Cut(strings.TrimPrefix(string(buf[:runtime.Stack(buf[:], false)]), "goroutine "), " ")
	n, err := strconv.ParseUint(id, 10, 64)
	if err != nil {
		panic("no goroutine ID in the stack trace: " + err.Error())
	}
	return n
}

// recomputeValues is the planted bug valuesRecomputed of a replay: it puts the values of the expressions
// of VALUES into the rows of a commit object in place of those of the log, for a commit of one insert of
// one row without DO UPDATE into a table of [stmttest.ValuesExprs]. It computes those without a
// parameter, whose argument the log does not hold, at a time a second after [standing].
func recomputeValues(annotations []string, rows *s4qlpb.UpsertRows) {
	if len(annotations) != 1 || len(rows.GetRows()) != 1 {
		return
	}
	s, _ := stmt.Check(annotations[0])
	insert, ok := s.(*stmt.Insert)
	if !ok || insert.More != nil || insert.Conflict.Set != nil {
		return
	}
	columns := map[string][]string{"v": {"k", "n", "r", "s", "b", "at", "m"}, "w": {"s", "n", "sec"}}[rows.GetTable()]
	env := expr.Env{Now: func() time.Time { return standing.Add(time.Second) }, Random: func(p []byte) {
		for i := range p {
			p[i] = 0xee
		}
	}}
	for i, v := range insert.Values {
		if i >= len(insert.Columns) || !v.Expression.Present() {
			continue
		}
		at := slices.Index(rows.GetColumns(), uint32(slices.Index(columns, insert.Columns[i].Fold())))
		program, err := expr.Check(v.Expression, nil)
		if at < 0 || err != nil {
			continue
		}
		if _, ok := program.Type(); !ok {
			continue
		}
		bound, err := program.Bind(nil, stmttest.LengthLimit, env)
		if err != nil {
			continue
		}
		if value, err := bound.Eval(nil); err == nil {
			rows.GetRows()[0].GetValues()[at] = value.Proto()
		}
	}
}

// timing the attempt a, which runs in the calling goroutine from now on, by [attemptClock], and
// give the function that ends that. The caller holds r.mu.
func (r *run) timing(a *attempt) func() {
	id := goroutine()
	before := r.timed[id]
	r.timed[id] = a
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.timed[id] = before
	}
}

// at has o judge the attempt a, at the time at which it ran, if its call has one.
func (o *oracle) at(a *attempt) {
	if a != nil && !a.call.At.IsZero() {
		o.setClock(a.call.At)
	}
	o.zeroed, o.engine = "", nil
}

// coreHandler of the events of the storage core of one engine, of the node and the generation that
// key names: it records the ends of write transactions for the lease, and writes them into the
// trace. In turns it also records when the holder observes the loss.
type coreHandler struct {
	n   *node
	r   *run
	key string
}

func (h coreHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= slog.LevelInfo
}
func (h coreHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h coreHandler) WithGroup(string) slog.Handler      { return h }

func (h coreHandler) Handle(ctx context.Context, rec slog.Record) error {
	if h.r.w.turns && rec.Message == "lease" {
		rec.Attrs(func(a slog.Attr) bool {
			if a.Key == "lease.transition" && a.Value.String() == "lost" {
				h.n.lost.Store(true)
			}
			return true
		})
	}
	switch rec.Message {
	case "catch_up":
		var outcome, source string
		rec.Attrs(func(a slog.Attr) bool {
			switch a.Key {
			case "outcome":
				outcome = a.Value.String()
			case "catch_up.source":
				source = a.Value.String()
			}
			return true
		})
		if outcome == "caught_up" {
			h.n.mu.Lock()
			h.n.sources = append(h.n.sources, source)
			h.n.mu.Unlock()
			// Of the node at the end of the run, [run.checkSource] requires it.
			if source == "snapshot" && h.n.name != "opened" {
				h.r.event("snapshots: open from the snapshot that the manifest names")
			}
		}
		return nil
	case "snapshot_unusable":
		rec.Attrs(func(a slog.Attr) bool {
			if a.Key == "error" {
				// The store of a run damages and loses no object, so the snapshot itself is wrong.
				h.r.violate(ctx, "the snapshot that the manifest names cannot be used: %v", a.Value)
			}
			return true
		})
		return nil
	case "transaction_ended":
	default:
		return nil
	}
	h.r.mu.Lock()
	h.r.endedForLease[h.key] = append(h.r.endedForLease[h.key], h.r.tick())
	h.r.mu.Unlock()
	var b strings.Builder
	rec.Attrs(func(a slog.Attr) bool {
		fmt.Fprint(&b, " ", a.Key, "=", a.Value)
		return true
	})
	h.r.world.Trace(ctx, "core %v:%v", rec.Message, b.String())
	return nil
}

// tick the run's clock of events, and give its new number. The caller holds r.mu.
func (r *run) tick() uint64 {
	r.clock++
	return r.clock
}

// event of the run of the kind, which [run.events] counts.
func (r *run) event(kind string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events[kind]++
}

func (r *run) violate(ctx context.Context, format string, args ...any) {
	r.world.Trace(ctx, "VIOLATION: "+format, args...)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.violations = append(r.violations, fmt.Sprintf(format, args...))
}

// handler of the events of the engines: it writes them into the trace, and records the position of
// each statement in its attempt.
type handler struct {
	r *run
}

func (h handler) Enabled(context.Context, slog.Level) bool { return true }
func (h handler) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h handler) WithGroup(string) slog.Handler            { return h }

func (h handler) Handle(ctx context.Context, rec slog.Record) error {
	var b strings.Builder
	b.WriteString(rec.Message)
	var position, access, index string
	var nothing bool
	var ev severalEvent
	var event map[string]string
	logged := map[string]string{}
	if p := h.r.q.Profile(); p.DrawsJoins() || p == stmttest.Distinct || p == stmttest.Inserts || p == stmttest.CountDistinct || p == stmttest.CTE || p == stmttest.Union || p == stmttest.BodyJoins || p == stmttest.ReturningExprs || p == stmttest.ValuesExprs || p == stmttest.DropColumns || p == stmttest.InsertErrors || p == stmttest.AddColumns || p == stmttest.Windows || p == stmttest.Schema || p == stmttest.Params || p == stmttest.InsertSelect || p == stmttest.Forward || p == stmttest.BodyAnswers || p == stmttest.Ordered {
		event = logged
	}
	rec.Attrs(func(a slog.Attr) bool {
		if a.Key != engine.AttrSQL {
			fmt.Fprint(&b, " ", a.Key, "=", a.Value)
		}
		logged[a.Key] = a.Value.String()
		switch a.Key {
		case engine.AttrSQL:
			ev.sql = true
			if m := idPattern.FindStringSubmatch(a.Value.String()); m != nil {
				ev.id, _ = strconv.ParseUint(m[1], 10, 64)
			}
		case engine.AttrOutcome:
			ev.outcome = a.Value.String()
		case engine.AttrRows:
			ev.rows = a.Value.Int64()
		case engine.AttrPosition:
			position = a.Value.String()
		case engine.AttrAccess:
			access = a.Value.String()
		case engine.AttrIndex:
			index = a.Value.String()
		case engine.AttrNothing:
			nothing = a.Value.Bool()
		}
		return true
	})
	h.r.world.Trace(ctx, "%v", b.String())
	if id, ok := ctx.Value(idKey{}).(uint64); ok && rec.Message == engine.EventStatement {
		h.r.mu.Lock()
		a := h.r.attempts[id]
		a.position, a.access, a.index, a.nothing, a.event, a.logged = position, access, index, nothing, event, logged
		h.r.mu.Unlock()
	}
	if text, ok := ctx.Value(severalKey{}).(*severalText); ok && rec.Message == engine.EventStatement {
		h.r.mu.Lock()
		if k := len(text.events); k < len(text.attempts) && h.r.q.Profile() == stmttest.DropColumns {
			// An ALTER TABLE of a text is judged with its event, as one alone.
			text.attempts[k].event = event
		}
		if k := len(text.events); k < len(text.attempts) && k < len(text.calls) && h.r.q.Profile() == stmttest.Params {
			text.attempts[k].event, text.attempts[k].call = event, text.calls[k]
		}
		h.r.logged(text, ev, position, access, index, nothing, event)
		h.r.mu.Unlock()
	}
	return nil
}

// open the database of n on its cache, with its engine.
func (r *run) open(ctx context.Context, n *node) error {
	n.mu.Lock()
	key := fmt.Sprint(n.name, "/", n.gen+1)
	// Every second engine of a node reads its rows another way than by the rules, so that the checks
	// of the statements against SQLite see more ways of reading rows, also across crashes and closes:
	// every row of a table, or by one of the names of the indexes of the sequence, in a table that has
	// an index of the name, and by the rules in another.
	other := n.gen%2 == 1
	generation := n.gen
	n.mu.Unlock()
	// A crash copies the files of the cache as the operating system holds them, and no sync fails,
	// so syncs of the cache would check nothing.
	opts := coretest.SyncOff(core.Options{
		LengthLimit:   r.lengthLimit(),
		SpoolLimit:    r.budget.limit(),
		BusyTimeout:   time.Minute,
		ObjectTimeout: 10 * time.Second,
		Lease:         n.lease,
		Logger:        slog.New(coreHandler{r: r, key: key, n: n}),
	})
	var options engine.Options
	for _, bug := range r.w.bugs {
		if bug == "valuesRecomputed" {
			coretest.PlantRecompute(&opts, recomputeValues)
			continue
		}
		if bug == "foreignActionsLost" || bug == "updateLost" {
			coretest.PlantHandover(&opts, "cacheActs")
		}
		if !coretest.PlantReadSpool(&opts, bug) && !coretest.PlantHandover(&opts, bug) && !coretest.PlantColumn(&opts, bug) && !coretest.PlantSnapshot(&opts, bug, r.commitBefore) {
			options.Plant(bug)
		}
	}
	opts = coretest.SpoolMemoryOf(opts, r.seed+uint64(generation))
	var storage store.Store = n.client
	if r.w.turns {
		opts.Watch = 500 * time.Millisecond
		// Let a commit swap wait out the lease and the peer's watch.
		opts.StoreTimeout = 20 * time.Second
		n.turnStore = &turnStore{Client: n.client, r: r, n: n}
		storage = n.turnStore
	}
	if r.snaps != nil {
		// The holder writes and names snapshots now and then, but not at the end of the run, where the replay
		// of the whole log knows of none.
		opts = coretest.SnapshotPart(opts, r.snaps.partSize)
		switch n.name {
		case "replay":
			storage = coretest.LogAlone(storage, "db")
		case "loaded", "opened":
		default:
			// The seeds of a profile are 32 apart.
			opts.SnapshotCommits = 1 + int(r.seed/32%4)
		}
	}
	d, err := core.Open(ctx, n.inst, storage, n.path, "db", opts)
	if err != nil {
		return err
	}
	// Whether and which other way an engine reads by is drawn from a seed of its own, which the seed of
	// the run, the node, and the number of its engine fix, and not from the host, so that the draws of the
	// scheduler are those of a run without them, and a replay of the seed reads in the same way.
	engineSeed := r.seed*1_000_003 + uint64(generation)*7919
	for _, b := range []byte(n.name) {
		engineSeed = engineSeed*31 + uint64(b)
	}
	// It is one engine in two of each, and not
	// by the number of the engine, since a node rarely opens its database more than twice. The seed is
	// mixed first, as splitmix64 does, since its last bit follows the parities of the seed of the run
	// and of the node's name.
	draw := (engineSeed ^ engineSeed>>30) * 0xbf58476d1ce4e5b9
	draw = (draw ^ draw>>27) * 0x94d049bb133111eb
	draw ^= draw >> 31
	way := "rules"
	// A sequence of a profile without indexes has no name of an index to force a path of.
	names := r.q.IndexNames()
	if r.w.turns {
		// Neither node reopens. Give the second one a different path.
		other = n.name == "b"
		names = []string{"relay_v"}
	}
	if other && (draw%2 == 0 || len(names) == 0) {
		way = "every row"
		options.ScanAll()
	} else if other {
		index := names[draw/2%uint64(len(names))]
		way = "index " + index
		options.Path(engine.Path{Index: index})
	}
	r.mu.Lock()
	r.ways[key] = way
	r.mu.Unlock()
	options.Logger = slog.New(handler{r})
	// The clock of strftime and the bytes of randomblob are those of every oracle, as in the
	// differential tests: a clock that stands at [standing], and the bytes of fixedrandom.Fill, so that
	// SQLite computes what the engine computed when it runs a statement of the log again. The engine
	// reads every moment of its own from that clock, a span's start too; the core and the scheduler
	// keep the instance's clock and stream, so no draw of the scheduler moves with a call of randomblob.
	inst := clocked{Host: n.inst, c: &clock{at: standing}, r: &randomness{}}
	var h host.Host = inst
	if p := r.q.Profile(); p == stmttest.Time || p == stmttest.ReturningExprs || p == stmttest.ValuesExprs {
		h = attemptClock{clocked: inst, r: r}
	}
	options.Forms(&r.forms)
	e := engine.New(d, h, options)
	e.SetSortBuffer(engine.SortBufferOf(draw >> 32))
	e.SetReturningMemory(engine.ReturningMemoryOf(draw >> 32))
	r.mu.Lock()
	r.engines[key] = e
	r.mu.Unlock()
	// The values that the engine computes for the subqueries of a statement, by the attempt of its
	// context, which [run.flattened] checks against the rows that SQLite finds for each subquery, and
	// SQLite then runs with.
	e.ObserveSubqueries(func(ctx context.Context, vs []*s4qlpb.Value) []*s4qlpb.Value {
		if id, ok := ctx.Value(idKey{}).(uint64); ok {
			r.mu.Lock()
			if a := r.attempts[id]; a != nil {
				a.subqueries = slices.Clone(vs)
			}
			r.mu.Unlock()
		}
		if text, ok := ctx.Value(severalKey{}).(*severalText); ok {
			// They are of the statement after those whose events are logged, which runs now, also if its
			// instance crashes before its event.
			r.mu.Lock()
			if k := len(text.events); k < len(text.attempts) {
				text.attempts[k].subqueries = slices.Clone(vs)
			}
			r.mu.Unlock()
		}
		return vs
	})
	n.mu.Lock()
	n.d, n.e = d, e
	n.gen++
	n.mu.Unlock()
	return nil
}

// close the database of n. A close that does not end within five minutes is a violation.
func (r *run) close(ctx context.Context, n *node) {
	ctx, cancel := n.inst.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	d, _ := n.current()
	if err := d.Close(ctx); err != nil {
		r.world.Trace(ctx, "close of %v: %v", n.name, err)
	}
	if ctx.Err() != nil {
		r.violate(ctx, "the close of %v did not end", n.name)
	}
}

// idPattern finds the ID that a statement's text carries.
var idPattern = regexp.MustCompile(`/\* id (\d+) \*/`)

// withID puts the comment of the ID into the text of a statement that the pass supports, after its
// first token, where the annotation keeps it.
func withID(src string, id uint64) string {
	at := idPlace(src)
	if at < 0 {
		return src
	}
	return src[:at] + idComment(id) + src[at:]
}

// idPlace is the offset at which [withID] puts the comment of the ID into the text src, or -1 for none.
func idPlace(src string) int {
	s, err := stmt.Check(src)
	if err != nil || s == nil {
		return -1
	}
	at := s.Bounds().Start
	for at < len(src) && ('a' <= src[at]|0x20 && src[at]|0x20 <= 'z') {
		at++
	}
	return at
}

func idComment(id uint64) string { return fmt.Sprint(" /* id ", id, " */ ") }

// statement runs the call, of the sequence of the run or of the workload, on the connection c of a
// caller of n, whose engine has the generation gen, records it, and gives it. It runs in the
// transaction tx that spans statements, or on its own if tx is nil.
func (r *run) statement(ctx context.Context, n *node, c *engine.Conn, gen int, call stmttest.Call, tx *txRecord) *attempt {
	if call.Statements > 0 && !call.Query {
		return r.several(ctx, n, c, gen, call, tx)
	}
	query := call.Query
	r.mu.Lock()
	a := r.newAttempt(n, gen, call.Src, values(call.Args), query, tx)
	call.Src = a.src
	a.call = call
	typed := typedOf(a.src, a.args, 0)
	switch y := call.Typed; {
	case call.Wrong != "":
		typed = typedCall{src: a.src, names: call.Named, args: a.args}
	case y != nil && y.Arguments() == len(a.args) && idPlace(y.Plain) >= 0:
		typed = forcedCall(y.Insert(idPlace(y.Plain), idComment(a.id)), a.args)
	}
	if typed.typed != nil {
		a.ran = typed.src
	}
	a.typed = typed
	if !call.At.IsZero() {
		defer r.timing(a)()
	}
	r.mu.Unlock()
	ctx = context.WithValue(ctx, idKey{}, a.id)
	n.running.Add(1)
	defer n.running.Add(-1)

	var got answer
	var err error
	var res engine.Result
	if query {
		var rows *engine.Rows
		rows, err = c.QueryNamed(ctx, typed.src, typed.names, typed.args...)
		if rows != nil {
			res = rows.Result()
		}
		readAll := func(open func()) {
			got, err = readRows(typed.src, rows, open)
		}
		if err == nil && r.w.turns {
			// Compare every row across handovers and leave the index in
			// place for the next statement to drop.
			readAll(nil)
		} else if err == nil {
			// One query in four is not read to its end: its loop stops at the first row, it is closed
			// unread, or its consumer panics. Its rows are then not compared. The others are read to
			// their end, and the index that one reads by is dropped while its rows are open.
			switch (hostRand{n.inst}).IntN(12) {
			case 0:
				for _, err := range rows.All() {
					_ = err
					break
				}
				a.partial = true
			case 1:
				err = rows.Close()
				a.partial = true
			case 2:
				func() {
					const consumer = "the consumer"
					defer func() {
						if v := recover(); v != nil && v != consumer {
							panic(v)
						}
					}()
					for _, err := range rows.All() {
						_ = err
						panic(consumer)
					}
				}()
				a.partial = true
			default:
				readAll(func() { r.dropUnder(ctx, n, gen, rows, tx) })
			}
		}
	} else {
		res, err = c.ExecNamed(ctx, typed.src, typed.names, typed.args...)
	}
	err = typed.err(err)
	if typed.typed != nil {
		got.columns = typed.typed.Text(got.columns)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	a.stop = r.tick()
	r.classify(ctx, a, call, res, got, err, 0)
	return a
}

// severalKey is the key of the context of a call of [engine.Conn.ExecAll] that holds its text.
type severalKey struct{}

// severalText is a text of several statements that a caller ran in one call of
// [engine.Conn.ExecAll], as its caller saw it: an attempt for each of its statements, as SQLite reads
// them, or one attempt of the whole text that s4ql's rules refuse before any statement runs.
type severalText struct {
	n  *node
	tx *txRecord
	// between is set once a statement of the text succeeded that another follows, until the call
	// returns, while the text counts in [node.between].
	between bool
	// refused is set for a text that the rules refuse before any statement runs, with the answer want.
	refused bool
	want    answer
	// attempts of the statements, in their order, and calls, the call of each as a statement alone,
	// with its own arguments, as [checkArguments] judges it. base is where the text of each starts
	// in the text that ran, and few the error of each that gets fewer arguments than it has
	// parameters, as the rule of ExecAll writes it, or "".
	attempts []*attempt
	calls    []stmttest.Call
	base     []int
	few      []string
	// events of statements that the engine logged in the call, in their order, and failedAt the
	// number of the first of them whose outcome was not ok, or -1.
	events   []severalEvent
	failedAt int
	// returned is set when the call returned, with err.
	returned bool
	err      error
}

// severalEvent is an event of a statement that the engine logged in a call of ExecAll: whether it has
// its text, the ID that the text carries, or 0, its outcome, and its number of rows.
type severalEvent struct {
	sql     bool
	id      uint64
	outcome string
	rows    int64
}

// several runs the call of a text of several statements, which is not a query, on the connection c
// of a caller of n, whose engine has the generation gen, through [engine.Conn.ExecAll], in the
// transaction tx that spans statements, or on its own if tx is nil, and records each statement as an
// attempt of its own, as if it ran alone: the statements of [sqliteParts], each with the comment of
// its ID, as many of the arguments as it has parameters, in order, and the text with its spaces,
// comments, and empty statements before it as its text, as [pair.several] runs it. A text that the
// rules refuse before any statement runs, as [refusedBefore] says, is one attempt, which must be
// refused so. The events that the engine logs for the statements tell which ran, in order: each
// event is of the statement in its place, every statement before the first whose event is not ok
// succeeded, and outside a transaction it is committed then, by its event, which the engine logs
// after its commit returned, as for a statement of its own, also if the call does not return because
// its instance crashed and its caller never learns of it; the statement of that event ended with the
// error of the call; and the statements after it did not run. It gives the attempt of the statement
// that failed, or of the last.
func (r *run) several(ctx context.Context, n *node, c *engine.Conn, gen int, call stmttest.Call, tx *txRecord) *attempt {
	parts := sqliteParts(call.Src)
	want, why := refusedBefore(call.Src, len(call.Args), parts)
	text := &severalText{n: n, tx: tx, refused: why != "", want: want, failedAt: -1}
	src := call.Src
	if !utf8.ValidString(src) || strings.ContainsRune(src, 0) {
		// The generator writes no such text.
		r.violate(ctx, "the oracle has no rule of the text %q, which is not valid UTF-8 or holds NUL", src)
	}
	r.mu.Lock()
	if text.refused || !utf8.ValidString(src) || strings.ContainsRune(src, 0) {
		// The text writes nothing, so it needs no ID.
		text.refused = true
		a := r.newAttempt(n, gen, src, values(call.Args), false, tx)
		text.attempts, text.calls, text.base, text.few = []*attempt{a}, []stmttest.Call{call}, []int{0}, []string{""}
	} else {
		var b strings.Builder
		used := 0
		for j, part := range parts {
			piece := call.Src[part.span.Start:part.span.End]
			take, few := call.Args[used:], ""
			if s, err := stmt.Check(piece); err == nil && s != nil {
				take = call.Args[used:min(len(call.Args), used+s.Parameters())]
				if len(take) < s.Parameters() {
					// The offset of the statement in the text that runs, with the IDs before it.
					at := b.Len() + part.statement.Start - part.span.Start
					few = fmt.Sprintf("s4ql: wrong number of arguments: %v for a text whose statements up to the one at offset %v have %v %v", len(call.Args), at, used+s.Parameters(), parameterNoun(used+s.Parameters()))
				}
			}
			a := r.newAttempt(n, gen, piece, values(take), false, tx)
			supported := j < len(call.Supports) && call.Supports[j]
			text.attempts, text.base, text.few = append(text.attempts, a), append(text.base, b.Len()), append(text.few, few)
			var mistyped []int
			for _, i := range call.Mistyped {
				if i > used && i <= used+len(take) {
					mistyped = append(mistyped, i-used)
				}
			}
			text.calls = append(text.calls, stmttest.Call{Src: a.src, Args: take, Supported: supported, Mistyped: mistyped})
			used += len(take)
			b.WriteString(a.src)
		}
		src = b.String()
	}
	for _, a := range text.attempts {
		a.text = text
	}
	r.texts = append(r.texts, text)
	r.mu.Unlock()
	if !text.refused {
		// The comments of the IDs are inside statements, after their first token, and must leave the
		// statements where SQLite reads them.
		again := sqliteParts(src)
		same := len(again) == len(parts)
		for j := range again {
			same = same && again[j].span.Start == text.base[j]
		}
		if !same {
			r.violate(ctx, "SQLite reads the text %q otherwise with the IDs of its statements, %q", call.Src, src)
		}
	}
	ctx = context.WithValue(ctx, severalKey{}, text)
	n.running.Add(1)
	defer n.running.Add(-1)
	typed := typedOf(src, values(call.Args), 0)
	if typed.typed != nil && !text.refused {
		r.mu.Lock()
		for j, part := range sqliteParts(typed.src) {
			text.attempts[j].ran = typed.src[part.span.Start:part.span.End]
		}
		r.mu.Unlock()
	}
	res, err := c.ExecAllNamed(ctx, typed.src, typed.names, typed.args...)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.q.Profile() == stmttest.Params && typed.typed != nil && err == nil {
		r.events["params: several statements, "+typed.typed.Kind+": ok"]++
	}
	typed.failedIn(text.failedAt)
	err = typed.err(err)
	text.returned, text.err = true, err
	if text.between {
		n.between.Add(-1)
	}
	return r.severalEnded(ctx, text, res, err)
}

// logged the event ev of a statement of the text, which the engine logged in its call of ExecAll,
// and record what it says in the attempt in its place, as [run.several] says; the values of its
// subqueries are there already, from the observer of [run.open]. The caller holds r.mu.
func (r *run) logged(text *severalText, ev severalEvent, position, access, index string, nothing bool, event map[string]string) {
	text.events = append(text.events, ev)
	k := len(text.events) - 1
	if k >= len(text.attempts) {
		return
	}
	a := text.attempts[k]
	a.position, a.access, a.index, a.nothing = position, access, index, nothing
	if _, _, _, ok := renames(stmtOf(a.src)); ok {
		// [run.rename] judges it.
		a.event = event
	}
	a.stop = r.tick()
	if text.failedAt >= 0 || ev.outcome != "ok" {
		if text.failedAt < 0 {
			text.failedAt = k
		}
		return
	}
	a.state = succeeded
	if s, _ := stmt.Check(a.src); isChange(s) || isUpsert(s) {
		a.changes, a.unchanged = ev.rows, ev.rows == 0
	} else if severalRows(s) || stmttest.HasValueExpressions(s) {
		a.changes = ev.rows
	}
	if a.write && !a.nothing && a.tx == nil {
		r.committed = append(r.committed, a.id)
	}
	if k+1 < len(text.attempts) && !text.between {
		text.between = true
		text.n.between.Add(1)
	}
	if k+1 < len(text.attempts) {
		next := text.attempts[k+1]
		next.start = r.tick()
		if next.tx == nil {
			next.committed = len(r.committed)
		} else {
			next.newer = len(r.committed) > next.tx.committed
		}
	}
}

// severalEnded is the end of the call of ExecAll of the text, which returned res and err: it checks
// the events of the call against how a text runs, as [run.several] says, and its result, which is
// that of the last statement that sets the count of changes, by its event, also when it fails;
// classifies the statement that failed with err; and marks the statements after it as not run. It
// gives the attempt of the statement that failed, or of the last. The caller holds r.mu.
func (r *run) severalEnded(ctx context.Context, text *severalText, res engine.Result, err error) *attempt {
	var failures []string
	evs, as := text.events, text.attempts
	if len(evs) > len(as) {
		failures = append(failures, fmt.Sprintf("ExecAll logs %v events of statements for the text %q of %v", len(evs), as[0].src, len(as)))
	}
	for j, ev := range evs {
		// A statement that s4ql does not support carries no ID, and the text of its event, the rest of
		// the text from it on, can hold the IDs of the statements after it. An event above Debug has no
		// text.
		if j < len(as) && ev.sql && ev.id != as[j].id && idPattern.MatchString(as[j].src) {
			failures = append(failures, fmt.Sprintf("ExecAll logs the event of the statement %v in the place of the statement %v", ev.id, as[j].id))
		}
	}
	if k := text.failedAt; k >= 0 && len(evs) > k+1 {
		failures = append(failures, fmt.Sprintf("ExecAll runs %v statements after the statement %v, which failed", len(evs)-k-1, as[min(k, len(as)-1)].id))
	}
	at := text.failedAt
	switch {
	case err == nil && (at >= 0 || len(evs) != len(as)):
		failures = append(failures, fmt.Sprintf("ExecAll succeeds with the text of the statements %v, and logs %v events of statements, of which the first that is not ok is %v", as[0].id, len(evs), at))
	case err != nil && at < 0:
		failures = append(failures, fmt.Sprintf("ExecAll fails with %v, and the events of its %v statements that ran are ok", err, len(evs)))
		at = len(evs)
	}
	for j, a := range as {
		if a.state != succeeded || j >= len(text.calls) {
			continue
		}
		if kind, failure := checkArguments(text.calls[j], answer{}); kind != "" {
			failures = append(failures, fmt.Sprintf("the statement %v succeeded: %v", a.id, failure))
		}
	}
	var failedOne *attempt
	if err != nil && at < len(as) {
		a := as[at]
		failedOne = a
		switch {
		case text.refused:
			got := answer{err: "not supported", message: err.Error()}
			switch {
			case errors.Is(err, engine.ErrArguments):
				got.err = wrongArguments
			case errors.Is(err, engine.ErrNoStatement):
				got.err = "no statement"
			}
			a.state, a.answer = skipped, got
			if got.err != text.want.err || got.message != text.want.message || len(evs) != 1 {
				failures = append(failures, fmt.Sprintf("ExecAll of %q, which the rules refuse before any statement runs with %v (%q), gives %v (%q) and logs %v events", a.src, text.want, text.want.message, got, got.message, len(evs)))
			}
		case text.few[at] != "":
			a.state, a.answer = skipped, answer{err: wrongArguments, message: err.Error()}
			if !errors.Is(err, engine.ErrArguments) || err.Error() != text.few[at] {
				failures = append(failures, fmt.Sprintf("the statement %v, %q, gets fewer arguments than it has parameters, and ExecAll gives %v, where the rule gives %q", a.id, a.src, err, text.few[at]))
			}
		default:
			r.classify(ctx, a, text.calls[at], engine.Result{}, answer{}, err, text.base[at])
		}
	}
	// The result is that of the last statement that sets the count of changes, by the event of each
	// that succeeded, also of a call that failed. An insert, update, or delete that failed after it
	// began to write sets the count to 0, and one that failed before, as for a table that is not there
	// or without the lease, leaves it; the simulation cannot tell the two from SQLite's error or one of
	// the core, so it takes either, and the differential tests check which. One that s4ql refused
	// before it ran, as not supported, for its arguments, or for an evaluation error of arithmetic,
	// which is skipped, leaves it.
	ran := len(evs)
	if err != nil {
		ran = min(at, ran)
	}
	var want engine.Result
	for j, a := range as[:min(ran, len(as))] {
		s, _ := stmt.Check(a.src)
		if _, insert := s.(*stmt.Insert); isChange(s) || insert {
			want = engine.Result{Changes: evs[j].rows, SetsChanges: true}
		}
	}
	wants := []engine.Result{want}
	if failedOne != nil && failedOne.state != skipped {
		s, _ := stmt.Check(failedOne.src)
		if _, insert := s.(*stmt.Insert); isChange(s) || insert {
			wants = append(wants, engine.Result{SetsChanges: true})
		}
	}
	if !slices.Contains(wants, res) {
		failures = append(failures, fmt.Sprintf("ExecAll of the text of the statements %v gives the result %+v and the error %v, and the events of its statements give one of %+v", as[0].id, res, err, wants))
	}
	for j, a := range as {
		if a.state == pending && (err == nil || j > at) {
			a.state, a.stop = notRun, r.tick()
		}
	}
	r.mu.Unlock()
	for _, f := range failures {
		r.violate(ctx, "%v", f)
	}
	r.mu.Lock()
	if failedOne != nil {
		return failedOne
	}
	return as[len(as)-1]
}

// newAttempt of a statement of the text src, with the arguments args, as a query if query is set,
// on n, whose engine has the generation gen, in the transaction tx that spans statements, or on its
// own if tx is nil: it records the attempt, and gives it, with the comment of its ID in its text, as
// [withID] puts it there. The caller holds r.mu.
func (r *run) newAttempt(n *node, gen int, src string, args []*s4qlpb.Value, query bool, tx *txRecord) *attempt {
	r.nextID++
	a := &attempt{id: r.nextID, node: n.name, query: query, committed: len(r.committed), args: args, tx: tx, gen: gen, start: r.tick()}
	if tx != nil {
		// A statement of a transaction must see what was committed before the transaction began.
		a.committed, a.newer = tx.committed, len(r.committed) > tx.committed
		tx.stmts = append(tx.stmts, a)
	}
	a.src = withID(src, a.id)
	if s, _ := stmt.Check(a.src); s != nil {
		_, isSelect := s.(*stmt.Select)
		a.write = !isSelect
	}
	r.attempts[a.id] = a
	r.order = append(r.order, a)
	return a
}

// classify the attempt a of the call, which ended with the result res, the rows got of a query, and
// err, by what its caller was told, and check what it was told against the rules of its arguments
// and of its refusals. The offsets in the error of a statement of a text of several statements are in
// the whole text, and base is where the text of a starts in it, so that they are in the text of a
// alone. The caller holds r.mu.
func (r *run) classify(ctx context.Context, a *attempt, call stmttest.Call, res engine.Result, got answer, err error, base int) {
	tx := a.tx
	var se *sqlerr.Error
	switch {
	case call.Wrong != "" && (err == nil || errors.Is(err, engine.ErrArguments) || errors.Is(err, stmt.ErrNotSupported) || errors.As(err, &se)):
		a.state, a.answer = skipped, answer{err: wrongArguments, message: fmt.Sprint(err)}
		if failure := judgeWrong(call, err); failure != "" {
			r.mu.Unlock()
			r.violate(ctx, "the statement %v: %v", a.id, failure)
			r.mu.Lock()
		}
	case err == nil:
		a.state, a.answer = succeeded, got
		if s, _ := stmt.Check(a.src); res.SetsChanges && (isChange(s) || isUpsert(s) || insertsSelect(s)) {
			a.changes, a.unchanged = res.Changes, res.Changes == 0
		} else if severalRows(s) || stmttest.HasValueExpressions(s) {
			a.changes = res.Changes
		}
		// A write of a transaction is committed with its transaction, and a statement that did nothing wrote
		// nothing.
		if a.write && !a.nothing && tx == nil {
			r.committed = append(r.committed, a.id)
		}
		// A call that the rule for arguments refuses must not succeed. One with a value of another
		// type than its column must not either, which [run.verify] checks on the log.
		if kind, failure := checkArguments(call, answer{}); kind != "" {
			r.mu.Unlock()
			r.violate(ctx, "the statement %v succeeded: %v", a.id, failure)
			r.mu.Lock()
		}
	case errors.As(err, &se):
		a.state, a.answer = sqliteFailed, unshifted(answer{err: fmt.Sprint(se.Code, "/", se.ExtendedCode, ": ", se.Message), offset: se.Offset, access: got.access, before: got.before}, base)
	case errors.Is(err, engine.ErrNegativeZero):
		// The checks of the oracle give this error for SQLite, with its message.
		a.state, a.answer = sqliteFailed, answer{err: err.Error(), access: got.access, before: got.before}
	case errors.Is(err, engine.ErrOpenZero):
		// [run.sums] judges it by the orders of the rows.
		a.state, a.answer = sqliteFailed, answer{err: openZero, message: err.Error(), access: got.access, before: got.before}
	case errors.Is(err, expr.ErrEvaluation):
		// An evaluation error of arithmetic does nothing, and [run.arithmetic] checks it against SQLite's
		// result of its operator on the state that the statement saw. The error of a subquery that found
		// a second row does nothing either, and [run.subqueryRows] checks it against SQLite's rows of
		// the subqueries on that state.
		// The rows that a query gave before the error, and its access, which [run.listed] judges.
		a.state, a.answer = skipped, answer{err: evaluationError, message: err.Error(), access: got.access, before: got.before}
		a.answer.eval, _ = errors.AsType[*expr.Error](err)
		a.answer.dflt, _ = errors.AsType[*engine.DefaultError](err)
		if errors.Is(err, engine.ErrSubqueryRows) {
			ee, ok := stmttest.EvaluationOf(err.Error())
			if !ok || ee.Kind != stmttest.ErrSubqueryRows {
				r.mu.Unlock()
				r.violate(ctx, "the statement %v, %q: the engine gives %q, which stmttest does not read as the error of a subquery", a.id, a.src, err)
				r.mu.Lock()
			} else {
				a.answer.eval = ee
			}
		}
		a.answer = unshifted(a.answer, base)
	case errors.Is(err, stmt.ErrNotSupported), errors.Is(err, engine.ErrNoStatement), errors.Is(err, engine.ErrArguments):
		a.state, a.answer = skipped, unshifted(answer{err: "not supported", message: err.Error(), before: got.before}, base)
		switch {
		case errors.Is(err, engine.ErrNoStatement):
			a.answer.err = "no statement"
		case errors.Is(err, engine.ErrArguments):
			a.answer.err = wrongArguments
		}
		// A call that s4ql refuses for its arguments must be refused by its rule, and a statement of
		// the generator, and every other that the pass supports, with the arguments that it takes must
		// run.
		kind, failure := checkArguments(call, a.answer)
		s, _ := stmt.Check(a.src)
		supported := call.Supported || s != nil
		if kind == "" && supported && a.answer.err == "not supported" && (typeRefusal(a.src, a.answer.message) || strings.Contains(a.answer.message, ", for LIMIT, which takes ") || subqueryRefused(s, a.answer.message) ||
			stmttest.OrderRefusal(a.answer.message) || opens(a.answer) || ordersMoved(s, a.answer) || s != nil && expressed(s) && stmttest.ArithmeticRefusal(a.answer.message) || isUpsert(s) || stmttest.HasValueExpressions(s) || listedStatement(s) || r.q.Profile().JudgedByText() || r.modelled(s) || r.returnsMore(s) || r.judged(s) || r.filterChange(s) && (stmttest.HasSet(s) || r.q.Profile() == stmttest.CorrelatedSubqueries) || r.keyed(s) || r.q.Profile() == stmttest.Nested) {
			// The refusal of a value of another type than its column, after the insert or the select
			// found its table and its columns, or of an argument of LIMIT, of slice 13, after those, or of
			// a scalar subquery, of slice 15, as [subqueryRefused] says, or of a LIMIT whose ORDER BY can
			// tie, or of a select whose rows have more than one order, after all of those, which [run.verify] checks against SQLite on the state that it saw,
			// by [typeRule], or of an order that names a column twice, by [run.orderedTwice], or of the types of arithmetic, which it checks by [run.arithmetic], or any
			// refusal of an upsert, which it checks against [stmttest.UpsertRefusals] by [run.upsert], or of
			// an insert with expressions in VALUES, which it checks by [run.insertValues], or
			// of a statement of the select list, which it checks by [run.listed], or of a join or a
			// DISTINCT, which it checks by [run.model], or of an expression of RETURNING, which it checks by
			// [run.returningWrite], or of a column that is added, which it checks by [run.addColumn], or of a
			// subquery of IN in a write, by [run.filterWrite], or of a statement on the schema for a foreign
			// key, by [run.keyRefusal], or of a statement of the profile of nested names, by [run.nested].
			kind, a.typeRefused = excusedType, true
		}
		if kind == "" && (supported || a.answer.err == wrongArguments) {
			failure = fmt.Sprintf("the statement %v, %q, with %v arguments: %v", a.id, a.src, len(call.Args), err)
		}
		if failure != "" {
			r.mu.Unlock()
			r.violate(ctx, "%v", failure)
			r.mu.Lock()
		}
	case errors.Is(err, core.ErrOutcomeUnknown):
		a.state = unknown
		if tx != nil {
			r.mu.Unlock()
			r.violate(ctx, "the statement %v of the transaction %v has an unknown outcome, and commits nothing", a.id, tx.id)
			r.mu.Lock()
		}
	case errors.Is(err, core.ErrNoLease):
		a.state, a.reason = failed, "no lease"
		if r.w.turns {
			a.refusal = strings.TrimPrefix(err.Error(), core.ErrNoLease.Error()+": ")
		}
		if tx != nil && errors.Is(err, core.ErrTxLeaseLost) {
			tx.lost = true
		}
	case errors.Is(err, core.ErrStopped):
		a.state, a.reason = failed, "stopped"
	case errors.Is(err, context.DeadlineExceeded):
		a.state, a.reason = failed, "timeout"
	case errors.Is(err, context.Canceled):
		a.state, a.reason = failed, "canceled"
	default:
		a.state = failed
		prefix := ""
		if tx != nil && !tx.readOnly {
			if s, _ := stmt.Check(a.src); hasAggregateSubquery(s) {
				prefix = "aggregate subquery in a write transaction: "
			}
		}
		r.mu.Unlock()
		r.violate(ctx, "%vstatement %v, %q: %v", prefix, a.id, a.src, err)
		r.mu.Lock()
	}
	r.world.Trace(ctx, "statement %v ends as %v: %v", a.id, a.state, err)
}

// unshifted answer a of a statement whose text starts at the offset base of a text of several
// statements: with the offset that the message of s4ql's own error says, and the span of an
// evaluation error, in the text of the statement alone, as [shifted] moves them the other way.
func unshifted(a answer, base int) answer {
	if base == 0 {
		return a
	}
	if strings.Contains(a.err, "/") && a.offset >= 0 {
		a.offset -= base
	}
	if m := atOffset.FindStringSubmatchIndex(a.message); m != nil {
		n, err := strconv.Atoi(a.message[m[2]:m[3]])
		if err != nil {
			panic(err)
		}
		a.message = a.message[:m[2]] + fmt.Sprint(n-base) + a.message[m[3]:]
	}
	if a.eval != nil {
		e := *a.eval
		e.Span.Start -= base
		e.Span.End -= base
		a.eval = &e
	}
	return a
}

// subqueryKinds of the attempt a of the statement s with scalar subqueries, of slice 15, a select,
// an update, or a delete, which kind names in the plural, for [tallyOf]: the statement, by its kind
// and how it ended, of its own or in a transaction, whether the engine computed its subqueries, with
// two of them, with RETURNING that gave rows, by the rows that it changed, by the refusal of s4ql,
// and by its error of a subquery that found a second row.
func subqueryKinds(a *attempt, s stmt.Statement, kind string) []string {
	kinds := []string{"statements with subqueries"}
	in := map[bool]string{true: " of their own", false: " in a transaction"}[a.tx == nil]
	switch a.state {
	case succeeded:
		kinds = append(kinds, kind+" with subqueries that succeeded", kind+" with subqueries that succeeded"+in)
		if a.subqueries == nil {
			kinds = append(kinds, "statements with subqueries that succeeded, whose subqueries the engine did not compute")
		} else {
			kinds = append(kinds, kind+" with subqueries that succeeded, whose subqueries the engine computed"+in)
		}
		if len(subqueriesIn(s)) > 1 {
			kinds = append(kinds, "statements with two subqueries or more that succeeded")
		}
		if hasReturning(a.src) && a.query && len(a.answer.rows) > 0 {
			kinds = append(kinds, kind+" with subqueries and RETURNING that gave rows")
		}
		if isChange(s) && !a.unchanged {
			kinds = append(kinds, kind+" with subqueries that changed rows"+in)
		}
		if a.query && len(a.answer.rows) > 0 {
			kinds = append(kinds, kind+" with subqueries that gave rows")
		}
		if a.tx != nil && a.tx.readOnly && a.subqueries != nil && a.newer {
			// A write was committed after the begin of the read-only transaction and before the
			// statement, so that the newest state is not the one that its subqueries must read.
			kinds = append(kinds, kind+" with subqueries that the engine computed in a read-only transaction after a write was committed")
			if a.query && len(a.answer.rows) > 0 {
				kinds = append(kinds, kind+" with subqueries that gave rows in a read-only transaction after a write was committed")
			}
		}
	case sqliteFailed:
		kinds = append(kinds, kind+" with subqueries with SQLite's error")
	case skipped:
		switch m := a.answer.message; {
		case subqueryRowsOf(a.answer):
			kinds = append(kinds, kind+" with subqueries that failed with ErrSubqueryRows")
		case stmttest.IsCorrelatedRefusal(m):
			kinds = append(kinds, "statements with a correlated subquery, refused")
		case strings.Contains(m, ": subquery ") && strings.Contains(m, " compared with the column "):
			kinds = append(kinds, "statements with a subquery of another type than its column, refused")
		case strings.Contains(m, ", for LIMIT, which takes "):
			kinds = append(kinds, "statements with subqueries and an argument of LIMIT that s4ql refuses")
		default:
			kinds = append(kinds, "statements with subqueries refused otherwise")
		}
	case unknown:
		kinds = append(kinds, "statements with subqueries whose outcome is unknown")
	case failed:
		kinds = append(kinds, "statements with subqueries that failed: "+a.reason)
	}
	return kinds
}

// arithmeticKinds of the attempt a of a statement with arithmetic, a select, an update, or a
// delete, which kind names in the plural, for [tallyOf]: the statement by how it ended, of its own or
// in a transaction, an evaluation error by its kind, a refusal of its types, and an update or a delete
// that changed rows.
func arithmeticKinds(a *attempt, kind string) []string {
	in := map[bool]string{true: " of their own", false: " in a transaction"}[a.tx == nil]
	kinds := []string{"statements with arithmetic"}
	switch {
	case a.state == succeeded:
		kinds = append(kinds, kind+" with arithmetic that succeeded"+in)
		if !a.unchanged && a.write {
			kinds = append(kinds, kind+" with arithmetic that changed rows"+in)
		}
	case a.answer.eval != nil:
		kinds = append(kinds, "statements with arithmetic that failed: "+a.answer.eval.Kind.Error()+in)
	case a.typeRefused:
		kinds = append(kinds, "statements with arithmetic refused for its types"+in)
	case a.state == sqliteFailed:
		kinds = append(kinds, "statements with arithmetic with SQLite's error")
	}
	return kinds
}

// arithmeticFinds are the violations by which [TestSimulation_plantedBugs] finds a planted bug of
// arithmetic that gives a wrong value or a wrong row, own, the bug's own, first: the rows that differ
// from SQLite's, and the states, the commits, the counts of changes, the rows of RETURNING, and the
// evaluation errors that no row justifies that follow from a write that changed rows wrongly.
func arithmeticFinds(own string) []string {
	finds := []string{own}
	for _, f := range []string{", and in SQLite", "which began at commit", "the replay of the log holds", "for its key after the statements of the commit", "for it after the statements of the commit", "fails in SQLite", "rows in SQLite, and its caller was told",
		"justifies it for no row", "gives the rows of RETURNING", "is in no commit, and changes"} {
		if f != own {
			finds = append(finds, f)
		}
	}
	return finds
}

// subqueryFinds are the violations by which [TestSimulation_plantedBugs] finds a planted bug of the
// scalar subqueries of slice 15, own, the bug's own, first: a value that is not among SQLite's
// candidates, and the answers, the counts of changes, and the states that follow from a wrong value.
func subqueryFinds(own string) []string {
	finds := []string{own}
	for _, f := range []string{"gives the subquery", ", and in SQLite", "rows in SQLite, and its caller was told", "the replay of the log holds", "which began at commit",
		"gives the rows of RETURNING", "fails in SQLite", "is in no commit, and changes"} {
		if f != own {
			finds = append(finds, f)
		}
	}
	return finds
}

// subqueryRefused reports whether message is s4ql's refusal of the statement s with a scalar
// subquery, of slice 15, that the rule of [subqueryRule] gives by the state of the database beside
// the refusals of a type: of a name outside its subquery, and of a second subquery of * of more than one
// column in an update or a delete.
func subqueryRefused(s stmt.Statement, message string) bool {
	return s != nil && subqueried(s) && (stmttest.IsCorrelatedRefusal(message) || strings.Contains(message, ": second subquery of * of more than one column (at offset "))
}

// hasClause reports whether s is a create table or a create index with IF NOT EXISTS, or a drop
// table or a drop index with IF EXISTS, of slice 10.
func hasClause(s stmt.Statement) bool {
	switch s := s.(type) {
	case *stmt.CreateTable:
		return s.IfNotExists
	case *stmt.DropTable:
		return s.IfExists
	case *stmt.CreateIndex:
		return s.IfNotExists
	case *stmt.DropIndex:
		return s.IfExists
	}
	return false
}

// hasValueFirst reports whether s is a select, an update, or a delete with a comparison whose value
// is on the left of its column, of slice 12.
func hasValueFirst(s stmt.Statement) bool {
	var where []stmt.Condition
	switch s := s.(type) {
	case *stmt.Select:
		where = s.Where
	case *stmt.Update:
		where = s.Where
	case *stmt.Delete:
		where = s.Where
	}
	return slices.ContainsFunc(where, func(c stmt.Condition) bool { return c.ValueFirst })
}

// hasReturning reports whether the text src is an insert, an update, or a delete with RETURNING, of
// slice 14.
func hasReturning(src string) bool {
	switch s, _ := stmt.Check(src); s := s.(type) {
	case *stmt.Insert:
		return s.Returning.Present()
	case *stmt.Update:
		return s.Returning.Present()
	case *stmt.Delete:
		return s.Returning.Present()
	}
	return false
}

// isChange reports whether s is an update or a delete.
func isChange(s stmt.Statement) bool {
	switch s.(type) {
	case *stmt.Update, *stmt.Delete:
		return true
	}
	return false
}

// isUpsert reports whether s is an insert with ON CONFLICT, which changes no row where DO NOTHING
// meets a row of its key or the WHERE of DO UPDATE does not hold for it, and then writes nothing, as
// an update or a delete that finds no row.
func isUpsert(s stmt.Statement) bool {
	insert, ok := s.(*stmt.Insert)
	return ok && insert.Conflict.Present()
}

// reasonOf an error that means that a call did nothing: no lease, stopped, timeout, or canceled, and
// "" for another error.
func reasonOf(err error) string {
	switch {
	case errors.Is(err, core.ErrNoLease):
		return "no lease"
	case errors.Is(err, core.ErrStopped):
		return "stopped"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	return ""
}

// transaction runs a transaction that spans statements on the connection c of a caller of n, whose
// engine has the generation gen, records it, and gives the reason of [reasonOf] why it did not begin,
// ended early, or did not commit: "no lease" or "stopped" if a call of it was refused so, "timeout"
// or "canceled" if its begin or its commit ran out of time, and otherwise "". One transaction in
// four is read-only.
// It has two to six statements of the sequence of the run, a short wait before each, and each call
// has a timeout of up to the workload's. It ends with a commit, or one time in four with a roll
// back, and with a roll back after a refusal. A transaction of an idler is a write transaction that
// then sits idle, maybe while its instance is cut off from the store, and runs one more statement,
// or stays open if keep is set: see [run.idler].
func (r *run) transaction(ctx context.Context, n *node, c *engine.Conn, gen int, rnd hostRand) string {
	return r.transactionOf(ctx, n, c, gen, rnd, false, false)
}

// transactionOf is [run.transaction], for an idler if idle is set, which leaves the transaction
// open if keep is set too.
func (r *run) transactionOf(ctx context.Context, n *node, c *engine.Conn, gen int, rnd hostRand, idle, keep bool) string {
	timeout := func() (context.Context, context.CancelFunc) {
		return n.inst.WithTimeout(ctx, time.Duration(1+rnd.IntN(int(r.w.timeout/time.Millisecond)))*time.Millisecond)
	}
	r.mu.Lock()
	r.nextTx++
	tx := &txRecord{id: r.nextTx, node: n.name, gen: gen, readOnly: !idle && rnd.IntN(4) == 0, committed: len(r.committed), start: r.tick()}
	r.txs = append(r.txs, tx)
	r.mu.Unlock()
	kind := map[bool]string{false: "write", true: "read-only"}[tx.readOnly]
	r.world.Trace(ctx, "%v transaction %v begins", kind, tx.id)

	bctx, cancel := timeout()
	var err error
	if tx.readOnly {
		err = c.BeginReadOnly(bctx)
	} else {
		err = c.Begin(bctx)
	}
	cancel()
	r.mu.Lock()
	tx.began = r.tick()
	if err != nil {
		tx.began, tx.end = 0, "not begun"
	}
	r.mu.Unlock()
	if err != nil {
		r.world.Trace(ctx, "transaction %v does not begin: %v", tx.id, err)
		reason := reasonOf(err)
		if reason == "" {
			r.violate(ctx, "the begin of the transaction %v: %v", tx.id, err)
		}
		return reason
	}

	var reason string
	for range 2 + rnd.IntN(5) {
		_ = n.inst.Sleep(ctx, time.Duration(rnd.IntN(500))*time.Millisecond)
		sctx, cancel := timeout()
		a := r.statement(sctx, n, c, gen, r.q.NextOfColumns(), tx)
		cancel()
		if a.reason == "no lease" || a.reason == "stopped" {
			reason = a.reason
			break
		}
	}
	if idle && reason == "" {
		// The transaction sits idle, and the instance is cut off from the store meanwhile, for long
		// enough that another instance can take the lease, always before a transaction that is kept.
		cutOff := func() {
			if !keep && !r.w.held && rnd.IntN(2) != 0 {
				return
			}
			cut := time.Duration(30_000+rnd.IntN(30_000)) * time.Millisecond
			if keep {
				cut = 2 * time.Minute
			}
			r.world.Trace(ctx, "%v is cut off for %v while the transaction %v sits idle", n.name, cut, tx.id)
			n.client.CutOff(ctx, cut)
		}
		if keep {
			cutOff()
			_ = n.inst.Sleep(ctx, 3*time.Minute)
			r.world.Trace(ctx, "the transaction %v stays open", tx.id)
			n.mu.Lock()
			n.kept = &keptTx{tx: tx, c: c, gen: gen}
			n.mu.Unlock()
			return ""
		}
		sit := func() {
			cutOff()
			_ = n.inst.Sleep(ctx, time.Duration(rnd.IntN(int(r.w.idle/time.Millisecond)))*time.Millisecond)
		}
		if r.w.held {
			r.heldRows(ctx, c, tx, sit)
		} else {
			sit()
		}
		sctx, cancel := timeout()
		if a := r.statement(sctx, n, c, gen, r.q.NextOfColumns(), tx); a.reason == "no lease" || a.reason == "stopped" {
			reason = a.reason
		}
		cancel()
	}

	r.mu.Lock()
	tx.commit = reason == "" && rnd.IntN(4) != 0
	tx.ending = r.tick()
	r.mu.Unlock()
	cctx, cancel := timeout()
	if tx.commit {
		err = c.Commit(cctx)
	} else {
		err = c.Rollback(cctx)
	}
	cancel()
	r.mu.Lock()
	defer r.mu.Unlock()
	tx.stop = r.tick()
	var unexpected bool
	switch {
	case !tx.commit:
		tx.end = "rolled back"
		// A roll back on an instance that lost its lease or was closed returns nil too.
		unexpected = err != nil
	case err == nil:
		tx.end = "committed"
		for _, a := range tx.writes() {
			r.committed = append(r.committed, a.id)
		}
	case errors.Is(err, core.ErrOutcomeUnknown):
		tx.end = "unknown"
	default:
		tx.end = "not committed"
		if reason == "" {
			reason = reasonOf(err)
		}
		unexpected = reasonOf(err) == ""
		tx.lost = tx.lost || errors.Is(err, core.ErrTxLeaseLost)
	}
	if tx.lost {
		r.events["transactions ended for the lease"]++
	}
	r.world.Trace(ctx, "transaction %v ends as %v: %v", tx.id, tx.end, err)
	if unexpected {
		r.mu.Unlock()
		r.violate(ctx, "the end of the transaction %v: %v", tx.id, err)
		r.mu.Lock()
	}
	return reason
}

// heldRows runs a query with an ORDER BY in the open transaction tx on c, whose rows the engine holds once
// it has read them all, and calls sit after the first. No row comes once the instance has ended the
// transaction for the lease.
func (r *run) heldRows(ctx context.Context, c *engine.Conn, tx *txRecord, sit func()) {
	rows, err := c.Query(ctx, "select 1 as n union select 2 union select 3 order by n desc")
	var sat, ended bool
	if err == nil {
		for _, rowErr := range rows.All() {
			if err = rowErr; err != nil {
				break
			}
			if ended {
				r.violate(ctx, "a query of the transaction %v gave a row after its instance had ended the transaction for the lease", tx.id)
				break
			}
			if !sat {
				sit()
			}
			sat = true
			r.mu.Lock()
			ended = slices.ContainsFunc(r.endedForLease[fmt.Sprint(tx.node, "/", tx.gen)], func(at uint64) bool { return at > tx.began })
			r.mu.Unlock()
		}
		err = errors.Join(err, rows.Close())
	}
	r.world.Trace(ctx, "the held rows of the transaction %v end: %v", tx.id, err)
	if err != nil && reasonOf(err) == "" {
		r.violate(ctx, "the held query of the transaction %v: %v", tx.id, err)
	}
}

// dropUnder drops the index that the rows of a query read by, if they read by one, with a statement
// of its own on a new connection of the engine of n of the generation gen, while the rows are open,
// so that the check of the rows against SQLite on the state that the query saw shows that the drop
// leaves the rows of an open query as they are: see [run.droppedUnder]. The rows of a write
// transaction tx are left alone, since the drop would wait for its place of the writer.
func (r *run) dropUnder(ctx context.Context, n *node, gen int, rows *engine.Rows, tx *txRecord) {
	access, ok := rows.Access()
	if !ok || access.Index == "" || (tx != nil && !tx.readOnly) {
		return
	}
	_, e := n.current()
	if n.generation(e) != gen {
		return
	}
	r.world.Trace(ctx, "the index %q is dropped while the rows of a query that reads by it are open", access.Index)
	c := e.Conn()
	sctx, cancel := n.inst.WithTimeout(ctx, r.w.timeout)
	r.statement(sctx, n, c, gen, stmttest.Call{Src: `drop index "` + strings.ReplaceAll(access.Index, `"`, `""`) + `"`, Supported: true}, nil)
	cancel()
	if err := c.Close(ctx); err != nil {
		r.violate(ctx, "close of the connection of a drop index: %v", err)
	}
}

// readRows of the query src to their end, and call open, if it is not nil, before the first row, while the
// rows are open. The answer has the access of the rows, as [engine.Rows.Access] gives it, and, where
// the rows fail, the access and the rows given before the failure in before, and nothing else.
func readRows(src string, rows *engine.Rows, open func()) (answer, error) {
	if open != nil {
		open()
	}
	a := answer{open: stmttest.OrderedAtRandom(src)}
	var columns []string
	for _, c := range rows.Columns() {
		columns = append(columns, c.Name+" "+c.DeclType)
	}
	a.columns = strings.Join(columns, ", ")
	if access, ok := rows.Access(); ok {
		a.access = &access
	}
	for row, err := range rows.All() {
		if err != nil {
			return answer{access: a.access, before: a.rows}, err
		}
		values := make([]string, len(row))
		for j, v := range row {
			text, ok := valueString(v)
			switch {
			case !ok:
				return answer{}, fmt.Errorf("the engine gives %v", text)
			case v.HasBlob() && v.GetBlob() == nil:
				return answer{}, errors.New("the engine gives a blob that is nil")
			}
			values[j] = text
		}
		a.rows = append(a.rows, strings.Join(values, ","))
	}
	return a, nil
}

func (s attemptState) String() string {
	return [...]string{"pending", "succeeded", "SQLite's error", "failed", "unknown", "skipped", "not run"}[s]
}

// waitServing waits until the database of n serves, for up to two minutes, also across a close
// and open of n, and reports whether it does. The caller of an instance that does not serve waits so,
// and then stops, as the client of an application behind a check of its health would turn to
// another instance, so that most statements reach a transaction.
func (r *run) waitServing(ctx context.Context, n *node) bool {
	ctx, cancel := n.inst.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	for {
		d, _ := n.current()
		if d.Wait(ctx) == nil {
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		// The database stopped: the node opens it again, or a close has done so meanwhile.
		_ = n.inst.Sleep(ctx, time.Second)
	}
}

// start a node with its callers and the task that opens its database again when it stops.
func (r *run) start(ctx context.Context, name, path string) (*node, []host.Task) {
	inst := r.world.NewInstance(name)
	n := &node{name: name, inst: inst, path: path, lease: r.w.durations[r.world.Uint64()%uint64(len(r.w.durations))]}
	n.client = r.store.Client(name, inst)
	rnd := hostRand{inst}
	if err := r.open(ctx, n); err != nil {
		r.violate(ctx, "open %v: %v", name, err)
		return n, nil
	}
	r.mu.Lock()
	r.nodes = append(r.nodes, n)
	r.mu.Unlock()
	if r.w.turns {
		// Give the first instance the lease before opening its peer.
		if len(r.nodes) == 1 {
			n.do(ctx, "initial", func(ctx context.Context) {
				if !r.waitServing(ctx, n) {
					r.violate(ctx, "%v did not take the initial lease", name)
				}
			})
		}
		return n, nil
	}
	var tasks []host.Task
	n.callers.Store(int64(r.w.callers))
	for i := range r.w.callers {
		// The connection of a caller stays open when the caller ends, for the check that no statement
		// left a read transaction open on it: see [run.readsFree].
		c := n.newClient()
		tasks = append(tasks, inst.Go(ctx, fmt.Sprint("caller-", i), func(ctx context.Context) {
			defer n.callers.Add(-1)
			for range r.w.ops {
				_ = inst.Sleep(ctx, time.Duration(rnd.IntN(int(r.w.think/time.Millisecond)))*time.Millisecond)
				_, e := n.current()
				if e == nil {
					return
				}
				// Every statement has a timeout, as a request of an application has, of up to timeout, so
				// that a commit can end with its outcome unknown.
				conn := c.conn(ctx, r, e)
				gen := n.generation(e)
				var reason string
				if txs := r.q.Profile().Transactions; txs > 0 && rnd.IntN(txs) == 0 {
					reason = r.transaction(ctx, n, conn, gen, rnd)
				} else {
					sctx, cancel := inst.WithTimeout(ctx, time.Duration(1+rnd.IntN(int(r.w.timeout/time.Millisecond)))*time.Millisecond)
					reason = r.statement(sctx, n, conn, gen, r.q.NextOfColumns(), nil).reason
					cancel()
				}
				if reason == "no lease" && !r.waitServing(ctx, n) {
					return
				}
			}
		}))
	}
	for i := range r.w.idlers {
		c := n.newClient()
		n.callers.Add(1)
		tasks = append(tasks, inst.Go(ctx, fmt.Sprint("idler-", i), func(ctx context.Context) {
			defer n.callers.Add(-1)
			r.idler(ctx, n, c, rnd)
		}))
	}
	if r.snaps != nil {
		tasks = append(tasks, inst.Go(ctx, "snapshooter", func(ctx context.Context) { r.snapshooter(ctx, n, rnd) }))
	}
	tasks = append(tasks, inst.Go(ctx, "supervisor", func(ctx context.Context) {
		for n.callers.Load() > 0 {
			d, _ := n.current()
			if d == nil {
				return
			}
			select {
			case <-d.Done():
				if n.reopening.CompareAndSwap(false, true) {
					r.violate(ctx, "%v stopped: %v", n.name, d.Err())
					r.close(ctx, n)
					if err := r.open(ctx, n); err != nil {
						r.violate(ctx, "open %v again: %v", n.name, err)
					}
					n.reopening.Store(false)
				}
			default:
			}
			_ = inst.Sleep(ctx, 2*time.Second)
		}
	}))
	if r.w.closes > 0 {
		tasks = append(tasks, inst.Go(ctx, "restarter", func(ctx context.Context) {
			for range r.w.closes {
				if rnd.IntN(2) == 0 {
					continue
				}
				_ = inst.Sleep(ctx, time.Duration(5_000+rnd.IntN(60_000))*time.Millisecond)
				if n.callers.Load() == 0 || !n.reopening.CompareAndSwap(false, true) {
					return
				}
				r.world.Trace(ctx, "%v is closed and opened again", n.name)
				r.event("close and open")
				r.close(ctx, n)
				if err := r.open(ctx, n); err != nil {
					r.violate(ctx, "open %v again: %v", n.name, err)
				}
				n.reopening.Store(false)
			}
		}))
	}
	return n, tasks
}

// idler is a caller of n that runs two write transactions on the connection of the client c, each of
// which sits idle after its statements, while n is cut off from the store for long enough, often,
// that another instance can take the lease: see [run.transactionOf]. The second is cut off always,
// and stays open after the end of the workload, so that the end of the workload checks that n
// serves again while it sits idle: see [run.endKept] and [run.readsFree]. An instance that has lost
// its lease ends such a transaction, so that it can take the lease back.
func (r *run) idler(ctx context.Context, n *node, c *client, rnd hostRand) {
	for i := range 2 {
		_ = n.inst.Sleep(ctx, time.Duration(rnd.IntN(int(r.w.think/time.Millisecond)))*time.Millisecond)
		_, e := n.current()
		if e == nil || (i == 1 && !r.waitServing(ctx, n)) {
			return
		}
		_, e = n.current()
		r.transactionOf(ctx, n, c.conn(ctx, r, e), n.generation(e), rnd, true, i == 1)
	}
}

// endKept is the write of the end of the workload on n, on the connection of the transaction that an
// idler kept open, if it is on the engine e of n. It reports whether the write ran, which it does if
// the transaction is open and n serves, and it ends the transaction if n has ended it for the lease,
// or if it is of an engine before e. ok is false if n has no such transaction.
func (r *run) endKept(ctx context.Context, n *node, e *engine.Engine) (served, ok bool) {
	n.mu.Lock()
	k := n.kept
	n.mu.Unlock()
	if k == nil {
		return false, false
	}
	var err error
	if n.generation(e) == k.gen {
		_, err = k.c.Exec(ctx, `drop table "no such table"`)
		if se := (*sqlerr.Error)(nil); errors.As(err, &se) {
			return true, true
		}
		if !errors.Is(err, core.ErrTxLeaseLost) {
			// The instance does not serve now, and has not ended the transaction.
			return false, true
		}
	}
	// The transaction ended: for the lease, or with the close of its engine.
	r.mu.Lock()
	k.tx.ending = r.tick()
	k.tx.lost = k.tx.lost || errors.Is(err, core.ErrTxLeaseLost)
	r.mu.Unlock()
	rollbackErr := k.c.Rollback(ctx)
	r.mu.Lock()
	k.tx.stop, k.tx.end = r.tick(), "rolled back"
	if k.tx.lost {
		r.events["transactions ended for the lease"]++
		r.events["kept transactions ended for the lease"]++
	}
	r.mu.Unlock()
	r.world.Trace(ctx, "the transaction %v that was kept open ends as rolled back: %v, after: %v", k.tx.id, rollbackErr, err)
	if rollbackErr != nil {
		r.violate(ctx, "the roll back of the transaction %v that was kept open: %v", k.tx.id, rollbackErr)
	}
	n.mu.Lock()
	n.kept = nil
	n.mu.Unlock()
	return false, true
}

// crash a random live node, and start a new node on a copy of what its cache left on disk, or on an
// empty cache. The crashed database stays open until the end of the run, when [simulate] closes its
// files, as the operating system would. The address sanitizer runs no crashes.
func (r *run) crash(ctx context.Context, i int) []host.Task {
	// The victim is a node that runs a statement, if one does within ten seconds, so that a crash
	// often cuts a statement. In the profile of several statements, it is first a node that runs a
	// text of several statements after a statement of it succeeded, if one does within ten seconds,
	// so that a crash often cuts a text between its statements or in a later one.
	var live []*node
	for range 200 {
		if r.q.Profile() != stmttest.Several {
			break
		}
		r.mu.Lock()
		for _, n := range r.nodes {
			if !n.inst.Crashed() && n.between.Load() > 0 {
				live = append(live, n)
			}
		}
		r.mu.Unlock()
		if len(live) > 0 {
			break
		}
		_ = r.world.Sleep(ctx, 50*time.Millisecond)
	}
	aimed := len(live) > 0
	for range 200 {
		if aimed {
			break
		}
		live = nil
		var running []*node
		r.mu.Lock()
		for _, n := range r.nodes {
			if !n.inst.Crashed() {
				live = append(live, n)
				if n.running.Load() > 0 {
					running = append(running, n)
				}
			}
		}
		r.mu.Unlock()
		if len(running) > 0 {
			live = running
			break
		}
		_ = r.world.Sleep(ctx, 50*time.Millisecond)
	}
	if len(live) == 0 {
		return nil
	}
	victim := live[r.world.Uint64()%uint64(len(live))]
	victim.inst.Crash()
	d, _ := victim.current()
	r.mu.Lock()
	r.crashed = append(r.crashed, d)
	r.mu.Unlock()
	name := fmt.Sprint(victim.name, i+2)
	path := filepath.Join(r.dir, name+".db")
	empty := r.world.Uint64()%2 == 0
	r.world.Trace(ctx, "%v crashes, and %v starts on %v", victim.name, name, map[bool]string{true: "an empty cache", false: "a copy of its cache"}[empty])
	r.event(map[bool]string{true: "crash, then an empty cache", false: "crash, then a copy of the cache"}[empty])
	r.checkCache(ctx, victim.path, "integrity checks after a crash")
	if empty && indexesAtEnd(readLog(r.store)) > 0 {
		// The new node replays a log that leaves an index, at least as far as the log is now.
		r.event("crash, then an empty cache, of a log with an index")
	}
	if !empty {
		if err := copyCache(victim.path, path); err != nil {
			r.violate(ctx, "copy of the cache: %v", err)
			return nil
		}
	} else if r.snaps != nil && r.namesSnapshot(ctx) && r.world.Uint64()%3 == 0 {
		// The new node starts from the snapshot by itself.
		r.event("snapshots: crash, then an empty cache with a manifest that names a snapshot")
	} else if r.loadSnapshot(ctx, path) {
		r.event("snapshots: crash, then a cache that a snapshot is loaded into")
	}
	_, tasks := r.start(ctx, name, path)
	return tasks
}

// copyCache at from to to, with its write-ahead log, as a crashed process leaves them, without the
// shared-memory index, which SQLite rebuilds from the log.
func copyCache(from, to string) error {
	for _, suffix := range []string{"", "-wal"} {
		data, err := os.ReadFile(from + suffix)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if err := os.WriteFile(to+suffix, data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// checkCache runs SQLite's integrity check on a copy of the cache at path, with its write-ahead
// log, as [copyCache] makes it, so that the cache itself, on which a new node may start, is never
// opened by it. A fault that the check finds, such as an index that does not hold what its table
// holds, is a violation. The check counts as an event of the kind.
func (r *run) checkCache(ctx context.Context, path, kind string) {
	r.mu.Lock()
	r.checks++
	at := filepath.Join(r.dir, fmt.Sprint("check-", r.checks, ".db"))
	r.mu.Unlock()
	r.event(kind)
	if _, err := os.Stat(path); err != nil {
		r.violate(ctx, "the cache at %v to check: %v", path, err)
		return
	}
	if err := copyCache(path, at); err != nil {
		r.violate(ctx, "copy of the cache at %v to check: %v", path, err)
		return
	}
	faults, err := integrityCheck(at)
	switch {
	case err != nil:
		r.violate(ctx, "the integrity check of the cache at %v: %v", path, err)
	case len(faults) > 0:
		r.violate(ctx, "the integrity check of the cache at %v, %v: %v", path, kind, strings.Join(faults, "; "))
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(at + suffix)
	}
}

// integrityCheck of the database at path: the faults that `pragma integrity_check` gives, and a row without
// the row that its foreign key references, as `pragma foreign_key_check` finds it whether or not the database
// enforces the key, or none.
func integrityCheck(path string) (faults []string, err error) {
	c, err := sqlite.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, c.Close()) }()
	for _, check := range []string{"select integrity_check from pragma_integrity_check where integrity_check <> 'ok'",
		`select 'a row of the table ' || "table" || ' lacks its parent in ' || parent from pragma_foreign_key_check`} {
		s, err := c.Prepare(check)
		if err != nil {
			return nil, err
		}
		for {
			ok, err := s.Step()
			if err != nil {
				return nil, errors.Join(err, s.Finalize())
			}
			if !ok {
				break
			}
			faults = append(faults, s.ColumnText(0))
		}
		if err := s.Finalize(); err != nil {
			return nil, err
		}
	}
	return faults, nil
}

// turnStore can interrupt a fetch during catch-up or delay a commit swap.
// The other environments use the unwrapped client.
type turnStore struct {
	*simstore.Client
	r          *run
	fault      atomic.Bool
	firstFetch atomic.Int64
	n          *node
}

func (s *turnStore) Get(ctx context.Context, key string) (io.ReadCloser, store.Version, error) {
	if !strings.HasPrefix(key, "db/commits/") {
		return s.Client.Get(ctx, key)
	}
	s.firstFetch.CompareAndSwap(0, int64(s.r.world.Monotonic()))
	cut := s.fault.Swap(false)
	if cut {
		s.CutOff(ctx, 200*time.Millisecond)
		// Hold this fetch while another connection tries both entry points.
		s.r.probeCatchUp(ctx, s.n)
	}
	body, version, err := s.Client.Get(ctx, key)
	if cut && err != nil {
		s.r.event("turns: store fault fetching a commit during catch-up")
	}
	return body, version, err
}

// delayedSwap marks just the commit call whose swap must arrive after
// takeover. The store records whether the old version was refused.
type delayedSwap struct{}

func (s *turnStore) Swap(ctx context.Context, key string, from store.Version, content io.ReadSeeker, sum *store.Checksum) (store.Version, error) {
	refused, delay := ctx.Value(delayedSwap{}).(*bool)
	if !delay || *refused {
		// A swap that a commit sends after a refusal, as the planted bug staleSwap does, is not delayed.
		return s.Client.Swap(ctx, key, from, content, sum)
	}
	if err := s.n.inst.Sleep(ctx, 12*time.Second); err != nil {
		return "", err
	}
	version, err := s.Client.Swap(ctx, key, from, content, sum)
	*refused = errors.Is(err, store.ErrChanged)
	return version, err
}

func (r *run) probeCatchUp(ctx context.Context, n *node) {
	c := n.newClient().conn(ctx, r, n.e)
	for _, call := range []stmttest.Call{{Src: "select * from relay order by 1", Query: true, Supported: true}, {Src: "delete from relay", Supported: true}} {
		sctx, cancel := n.inst.WithTimeout(ctx, time.Second)
		a := r.statement(sctx, n, c, n.gen, call, nil)
		cancel()
		if a.refusal != "not_caught_up" {
			r.violate(ctx, "%v admitted or blocked %q during catch-up: %v (%v) %v", n.name, call.Src, a.state, a.reason, a.refusal)
			return
		}
	}
	r.event("turns: incoming holder refused a read and a write during catch-up")
}

// relay is the schema and the last committed key of the table shared by
// both callers. An empty key name means the table is gone.
type relay struct {
	key   string
	last  int64
	value int
	index bool
}

// takeTurns keeps a caller on each engine. Only the holder loses access
// for a whole lease. The peer must take over before its caller proceeds.
func (r *run) takeTurns(ctx context.Context) {
	rnd := hostRand{r.world}
	clients := []*client{r.nodes[0].newClient(), r.nodes[1].newClient()}
	var table relay
	turns := 10 + rnd.IntN(4)
	turn := func(i int) bool {
		n, c := r.nodes[i%2], clients[i%2]
		ok := false
		n.do(ctx, "turn", func(ctx context.Context) {
			ok = r.turn(ctx, n, c.conn(ctx, r, n.e), i, &table, rnd)
		})
		return ok
	}
	if !turn(0) {
		return
	}
	for i := 1; i < turns; i++ {
		n, peer := r.nodes[1-i%2], r.nodes[i%2]
		c := clients[1-i%2]
		var tx *txRecord
		if table.key != "" && rnd.IntN(3) == 0 {
			n.do(ctx, "leave open", func(ctx context.Context) {
				tx = r.leaveOpen(ctx, n, c.c, table.key)
			})
			if tx == nil {
				return
			}
		}
		reconnect, tx, taken := r.handover(ctx, n, peer, rnd, c.c, tx, &table)
		if !taken || !turn(i) {
			return
		}
		// Probe before healing on some turns, and again after healing on
		// others. An open transaction has a separate connection for probes.
		probe := c
		if tx != nil {
			probe = n.newClient()
		}
		before := r.world.Monotonic() < reconnect && rnd.IntN(2) == 0
		if before {
			r.probeSpare(ctx, n, probe, reconnect, rnd.IntN(2) == 0)
		}
		if left := reconnect - r.world.Monotonic(); left > 0 {
			_ = r.world.Sleep(ctx, left)
		}
		if !before || rnd.IntN(2) == 0 {
			// Wait for the lease task to read the changed manifest.
			for range 120 {
				if n.lost.Load() {
					break
				}
				_ = r.world.Sleep(ctx, time.Second)
			}
			r.probeSpare(ctx, n, probe, reconnect, rnd.IntN(2) == 0)
		}
		if tx != nil {
			n.do(ctx, "lost transaction", func(ctx context.Context) {
				r.checkLost(ctx, n, c.c, tx)
			})
		}
	}
}

// turn first checks what the peer left, before any local write. Draw
// where to change the schema among the generated calls, or leave it alone.
func (r *run) turn(ctx context.Context, n *node, c *engine.Conn, i int, t *relay, rnd hostRand) bool {
	ok := true
	call := func(q stmttest.Call) *attempt {
		sctx, cancel := n.inst.WithTimeout(ctx, r.w.timeout)
		defer cancel()
		return r.statement(sctx, n, c, n.gen, q, nil)
	}
	exec := func(src string) {
		if a := call(stmttest.Call{Src: src, Supported: true}); a.state != succeeded {
			r.violate(ctx, "%v failed to %v on turn %v: %v (%v): %v", n.name, src, i, a.state, a.reason, a.answer)
			ok = false
		}
	}
	read := func() {
		a := call(stmttest.Call{Src: "select * from relay where v >= 0 order by v, " + cmp.Or(t.key, "k"), Query: true, Supported: true})
		if t.key == "" {
			if a.state != sqliteFailed || a.answer.err != "1/1: no such table: relay" {
				r.violate(ctx, "%v expected a missing relay: %v (%v): %v", n.name, a.state, a.reason, n.d.Err())
				ok = false
			} else {
				r.event("turns: read after the other instance removed the table")
			}
			return
		}
		if a.state != succeeded {
			r.violate(ctx, "%v failed to read relay: %v (%v): %v", n.name, a.state, a.reason, n.d.Err())
			ok = false
		} else if want := t.index && r.way(a) != "every row"; want != (a.access == "index" && a.index == "relay_v") {
			r.violate(ctx, "%v wrong access to relay: %v %q, want index %v", n.name, a.access, a.index, want)
			ok = false
		}
	}
	create := func() {
		t.key = []string{"k", "p"}[rnd.IntN(2)]
		add := rnd.IntN(100)
		t.value = i*100 + add
		cols := fmt.Sprintf("v int default (%d + %d)", i*100, add)
		if t.key == "k" {
			cols = "k int primary key, " + cols
		} else {
			cols += ", p int primary key"
		}
		cols += fmt.Sprintf(", c%d text", i)
		if rnd.IntN(2) == 0 {
			cols += ", extra int"
		}
		exec("create table relay (" + cols + ") strict, without rowid")
	}
	insert := func() {
		t.last++
		exec(fmt.Sprintf("insert into relay (%s) values (%d)", t.key, t.last))
	}
	if i > 0 {
		read()
		if !ok {
			return false
		}
	}
	if t.key == "" {
		create()
	} else {
		// When the key moves, v takes its old place. An obsolete key
		// turns this equality into a point lookup for the wrong row.
		match := call(stmttest.Call{Src: fmt.Sprintf("select v from relay where v = %d", t.value), Query: true, Supported: true})
		if match.state != succeeded || len(match.answer.rows) == 0 {
			r.violate(ctx, "%v missed the peer's default by equality: %q: %v (%v): %v", n.name, match.src, match.state, match.reason, match.answer)
			return false
		}
		// Exercise the peer's last row with generated bounds or a change.
		src := []string{"select v from relay where %s = %d", "select * from relay where %[1]s <= %[2]d order by %[1]s", "update relay set v = v + 1 where %s = %d"}[rnd.IntN(3)]
		a := call(stmttest.Call{Src: fmt.Sprintf(src, t.key, t.last), Query: strings.HasPrefix(src, "select"), Supported: true})
		if a.state != succeeded || a.query && len(a.answer.rows) == 0 || !a.query && a.changes != 1 {
			r.violate(ctx, "%v failed to use the peer's row: %q: %v (%v): %v", n.name, a.src, a.state, a.reason, a.answer)
			return false
		}
	}
	insert()
	calls := 4 + rnd.IntN(5)
	change := []int{0, calls / 2, calls, -1}[rnd.IntN(4)]
	for j := 0; j <= calls && ok; j++ {
		if j == change && r.q.Profile() == stmttest.AddColumns && t.key != "" && rnd.IntN(4) > 0 {
			// The peer holds rows of the table from before the column, and reads and writes it next.
			exec(fmt.Sprintf("alter table relay add column a%d int not null default %d", i, i))
			r.event("turns: column added to the table of both instances")
		} else if j == change {
			switch draw := rnd.IntN(5); {
			case draw < 2 || t.index && draw == 2:
				if t.index {
					exec("drop index relay_v")
				} else {
					exec("create index relay_v on relay (v)")
				}
				t.index = !t.index
			default:
				exec("drop table relay")
				t.key, t.index = "", false
				if rnd.IntN(4) != 0 {
					create()
				}
			}
		}
		if j < calls {
			call(r.q.NextOfColumns())
		}
	}
	// A later local DDL can flush the schema of any table. Warm both
	// sides after the last generated call, even on a turn without DDL.
	if ok && t.key != "" {
		insert()
		read()
	}
	return ok
}

// handover lets a short partition race the watch. If renewal wins,
// cut the same holder off again for long enough to make progress.
// Return the end of the cut (zero for a delayed swap without a cut)
// and any transaction still open for [run.checkLost].
func (r *run) handover(ctx context.Context, n, peer *node, rnd hostRand, c *engine.Conn, open *txRecord, table *relay) (time.Duration, *txRecord, bool) {
	n.lost.Store(false)
	peer.turnStore.firstFetch.Store(0)
	peer.turnStore.fault.Store(rnd.IntN(3) == 0)
	short := rnd.IntN(2) == 0
	late := open != nil && !short && rnd.IntN(3) == 0
	for {
		cut := time.Duration(45+rnd.IntN(16)) * time.Second
		wait := 2 * time.Minute
		if short {
			cut = n.lease + time.Duration(rnd.IntN(3001)-500)*time.Millisecond
			wait = 20 * time.Second
		}
		reconnect := r.world.Monotonic() + cut
		var start int
		if short {
			start = len(r.store.History())
		}
		if late {
			adds := open.adds
			n.do(ctx, "commit across takeover", func(ctx context.Context) {
				ctx, cancel := n.inst.WithTimeout(ctx, 30*time.Second)
				defer cancel()
				var refused bool
				err := r.commitTurn(context.WithValue(ctx, delayedSwap{}, &refused), c, open)
				if !refused || !errors.Is(err, core.ErrNoLease) || errors.Is(err, core.ErrTxLeaseLost) {
					r.violate(ctx, "%v commit across takeover: swap refused %v, commit %v", n.name, refused, err)
				} else {
					r.event("turns: commit swap refused after takeover")
					if adds {
						r.event("turns: commit swap of an added column refused after takeover")
					}
				}
			})
			open = nil
			reconnect = 0 // The commit was delayed without a partition.
		} else {
			n.client.CutOff(ctx, cut)
		}
		var err error
		peer.do(ctx, "take", func(ctx context.Context) {
			wctx, cancel := peer.inst.WithTimeout(ctx, wait)
			defer cancel()
			err = peer.d.Wait(wctx)
		})
		if short && errors.Is(err, context.DeadlineExceeded) {
			renewed := false
			for _, w := range r.store.History()[start:] {
				if w.Client == peer.name {
					r.violate(ctx, "%v wrote %v while %v renewed", peer.name, w.Key, n.name)
					return 0, nil, false
				}
				if w.Time >= reconnect && w.Client == n.name && w.Key == "db/manifest.json" {
					renewed = true
				}
			}
			if !renewed {
				r.violate(ctx, "%v timed out without a renewal by %v", peer.name, n.name)
				return 0, nil, false
			}
			r.event("turns: old holder renewed after a short cut")
			n.do(ctx, "renewed", func(ctx context.Context) {
				r.checkRenewal(ctx, n, c, open, table)
			})
			open = nil
			short = false
			continue
		}
		if err != nil {
			r.violate(ctx, "%v did not take the lease: %v", peer.name, err)
			return 0, nil, false
		}
		if short {
			r.event("turns: takeover after a cut near expiry")
			first := time.Duration(peer.turnStore.firstFetch.Load())
			if first > 0 && first <= reconnect && reconnect < r.world.Monotonic() {
				r.event("turns: partition healed during catch-up")
			}
		}
		r.event("turns: lease taken from a live holder")
		return reconnect, open, true
	}
}

func (r *run) checkRenewal(ctx context.Context, n *node, c *engine.Conn, tx *txRecord, table *relay) {
	key := table.key
	ctx, cancel := n.inst.WithTimeout(ctx, r.w.timeout)
	defer cancel()
	call := func(src string, query bool) *attempt {
		a := r.statement(ctx, n, c, n.gen, stmttest.Call{Src: src, Query: query, Supported: true}, tx)
		if a.state != succeeded {
			r.violate(ctx, "%v failed %q after renewal: %v (%v) %v", n.name, src, a.state, a.reason, a.answer)
		}
		return a
	}
	if tx != nil {
		a := call(fmt.Sprintf("select * from relay where %s = -%d", key, tx.id), true)
		err := r.commitTurn(ctx, c, tx)
		if len(a.answer.rows) != 1 || err != nil {
			r.violate(ctx, "%v lost its open write after renewal: %v, commit %v", n.name, a.answer, err)
			return
		}
		r.event("turns: open write committed after renewal")
		return
	}
	if key == "" {
		call("select 1", true)
		call("create table renewed (k int primary key) strict, without rowid", false)
		call("drop table renewed", false)
	} else {
		call("select * from relay order by "+key, true)
		table.last++
		call(fmt.Sprintf("insert into relay (%s) values (%d)", key, table.last), false)
	}
	r.event("turns: read and write after renewal")
}

// commitTurn records the outcome for the checks of the log and its rows.
func (r *run) commitTurn(ctx context.Context, c *engine.Conn, tx *txRecord) error {
	r.mu.Lock()
	tx.commit, tx.ending = true, r.tick()
	r.mu.Unlock()
	err := c.Commit(ctx)
	r.mu.Lock()
	defer r.mu.Unlock()
	tx.stop, tx.end = r.tick(), "not committed"
	if err == nil {
		tx.end = "committed"
		for _, a := range tx.writes() {
			r.committed = append(r.committed, a.id)
		}
	}
	return err
}

func (r *run) probeSpare(ctx context.Context, n *node, c *client, reconnect time.Duration, write bool) {
	connected := r.world.Monotonic() >= reconnect
	n.do(ctx, "spare", func(ctx context.Context) {
		sctx, cancel := n.inst.WithTimeout(ctx, r.w.timeout)
		defer cancel()
		conn := c.conn(ctx, r, n.e)
		// The spare can still have the table with the key that it had before the other instance made it anew, so its rows come at random.
		a := r.statement(sctx, n, conn, n.gen, stmttest.Call{Src: "select * from relay order by random()", Query: true, Supported: true}, nil)
		want := "lease_expired_monotonic"
		if connected {
			want = "not_holder"
		}
		if a.refusal != want {
			r.violate(ctx, "%v spare read after another instance committed: %v (%v) %v", n.name, a.state, a.refusal, a.answer.err)
		} else {
			r.event("turns: spare refused a read")
			r.event("turns: spare refused a read: " + a.refusal)
			if connected && reconnect != 0 {
				r.event("turns: spare refused a read after healing")
			}
		}
		if write {
			a = r.statement(sctx, n, conn, n.gen, stmttest.Call{Src: "delete from relay", Supported: true}, nil)
			if a.refusal != want {
				r.violate(ctx, "%v spare write after takeover: %v (%v)", n.name, a.state, a.refusal)
			} else {
				r.event("turns: spare refused a write")
				r.event("turns: spare refused a write: " + a.refusal)
			}
		}
	})
}

// leaveOpen inserts a distinct negative key so that a later turn can
// commit another such row after a renewal.
func (r *run) leaveOpen(ctx context.Context, n *node, c *engine.Conn, key string) *txRecord {
	r.mu.Lock()
	r.nextTx++
	tx := &txRecord{id: r.nextTx, node: n.name, gen: n.gen, committed: len(r.committed), start: r.tick()}
	r.txs = append(r.txs, tx)
	r.mu.Unlock()
	ctx, cancel := n.inst.WithTimeout(ctx, r.w.timeout)
	defer cancel()
	if err := c.Begin(ctx); err != nil {
		r.violate(ctx, "%v failed to leave a write open: %v", n.name, err)
		return nil
	}
	r.mu.Lock()
	tx.began = r.tick()
	r.mu.Unlock()
	if r.q.Profile() == stmttest.AddColumns && tx.id%2 == 0 {
		// The peer that takes over must never see the column, unless the transaction commits first.
		if a := r.statement(ctx, n, c, n.gen, stmttest.Call{Src: fmt.Sprintf("alter table relay add column o%d int not null default %d", tx.id, tx.id), Supported: true}, tx); a.state != succeeded {
			r.violate(ctx, "%v failed to add a column to relay in an open transaction: %v", n.name, a.state)
			_ = c.Rollback(ctx)
			return nil
		}
		tx.adds = true
	}
	a := r.statement(ctx, n, c, n.gen, stmttest.Call{Src: fmt.Sprintf("insert into relay (%s) values (-%d)", key, tx.id), Supported: true}, tx)
	if a.state != succeeded {
		r.violate(ctx, "%v failed to insert into relay in an open transaction: %v", n.name, a.state)
		_ = c.Rollback(ctx)
		return nil
	}
	return tx
}

func (r *run) checkLost(ctx context.Context, n *node, c *engine.Conn, tx *txRecord) {
	// Expiry by the clocks alone need not abort a transaction. Wait
	// for the instance to observe the loss and end it on its own.
	key := fmt.Sprint(n.name, "/", n.gen)
	for range 120 {
		r.mu.Lock()
		ended := slices.ContainsFunc(r.endedForLease[key], func(at uint64) bool { return at > tx.began })
		r.mu.Unlock()
		if ended {
			break
		}
		_ = n.inst.Sleep(ctx, time.Second)
	}
	ctx, cancel := n.inst.WithTimeout(ctx, r.w.timeout)
	defer cancel()
	a := r.statement(ctx, n, c, n.gen, stmttest.Call{Src: "delete from relay", Supported: true}, tx)
	err := r.commitTurn(ctx, c, tx)
	if !tx.lost || a.reason != "no lease" || !errors.Is(err, core.ErrTxLeaseLost) {
		r.violate(ctx, "%v did not discard its open transaction: statement %v (%v), commit %v", n.name, a.state, a.reason, err)
		return
	}
	r.event("turns: open write lost across takeover")
}

// do the workload, and check what happened: see [run.verify].
func (w workload) do(ctx context.Context, world *sim.Scheduler, seed uint64, dir string, t testing.TB) *run {
	r := &run{t: t, w: w, world: world, seed: seed, forms: engine.Forms{Seed: seed}, dir: dir, attempts: map[uint64]*attempt{}, events: map[string]int{}, endedForLease: map[string][]uint64{}, timed: map[uint64]*attempt{}, ways: map[string]string{}, engines: map[string]*engine.Engine{},
		store: simstore.New(world, simstore.Options{Latency: 50 * time.Millisecond, Faults: w.faults}), q: newSequence(t, seed)}
	switch r.q.Profile() {
	case stmttest.Aggregates:
		r.budget = drawSpoolSample(seed)
	case stmttest.Joins, stmttest.Joins3, stmttest.Distinct, stmttest.CountDistinct, stmttest.CTE, stmttest.Union, stmttest.Windows, stmttest.BodyJoins, stmttest.CorrelatedSubqueries, stmttest.InsertSelect, stmttest.BodyAnswers:
		// The probes of these have no use for the sample of the sorter. A sort of their rows takes more
		// space than one of the rows of a table, so that the ordinary calls need wider rows here to fit.
		if s := drawSpoolSample(seed); !s.sorter {
			s.width *= 8
			r.budget = s
		}
	}
	if r.q.Profile() == stmttest.Snapshots {
		r.snaps = newSnapshots(seed)
	}
	var tasks []host.Task
	for i := range w.instances {
		name := string(rune('a' + i))
		_, nodeTasks := r.start(ctx, name, filepath.Join(dir, name+".db"))
		tasks = append(tasks, nodeTasks...)
	}
	if w.turns && len(r.nodes) == 2 {
		r.takeTurns(ctx)
	}
	if w.crashes > 0 && !asanEnabled {
		tasks = append(tasks, world.Go(ctx, "crasher", func(ctx context.Context) {
			var restarted []host.Task
			for i := range w.crashes {
				_ = world.Sleep(ctx, time.Duration(10_000+world.Uint64()%60_000)*time.Millisecond)
				restarted = append(restarted, r.crash(ctx, i)...)
			}
			for _, task := range restarted {
				_ = task.Wait(ctx)
			}
		}))
	}
	for _, task := range tasks {
		_ = task.Wait(ctx)
	}
	r.store.Calm(ctx)

	var live []*node
	for _, n := range r.nodes {
		if !n.inst.Crashed() {
			live = append(live, n)
		}
	}
	// Some live instance must run a write transaction soon: the store is calm, and nothing crashes.
	// A drop of a table that does not exist runs one and changes nothing.
	served, determined := false, r.w.once
	for ended := world.Monotonic(); (!served || !determined) && world.Monotonic()-ended < 10*time.Minute; {
		for _, n := range live {
			n.do(ctx, "end", func(ctx context.Context) {
				whole := ctx
				ctx, cancel := n.inst.WithTimeout(ctx, w.timeout)
				defer cancel()
				if served {
					determined = determined || r.determined(whole, n)
					return
				}
				_, e := n.current()
				// The transaction that an idler kept open holds the place of the writer while it is
				// open, so the write runs in it.
				if ran, ok := r.endKept(ctx, n, e); ok {
					served = served || ran
					return
				}
				// A connection that only writes has no reader to close.
				var se *sqlerr.Error
				if _, err := e.Conn().Exec(ctx, `drop table "no such table"`); errors.As(err, &se) {
					served = served || r.budget.rows == 0 || r.checkSpoolBudget(ctx, n)
				}
				determined = determined || served && r.determined(whole, n)
			})
		}
		if !served || !determined {
			_ = world.Sleep(ctx, time.Second)
		}
	}
	if !served && len(live) > 0 {
		r.violate(ctx, "no instance runs a write ten minutes after the end of the workload")
	}
	if r.snaps != nil {
		for _, n := range live {
			n.do(ctx, "snapshot", func(ctx context.Context) { r.snapshot(ctx, n, n.name) })
		}
	}
	if !determined && served {
		r.violate(ctx, "no instance runs the queries of the run again after the end of the workload")
	}
	r.readsFree(ctx, live)
	// Each live node is closed now. The cache of a node that crashed was checked at its crash.
	for _, n := range live {
		r.checkCache(ctx, n.path, "integrity checks at the end")
	}
	if err := r.store.Wait(ctx); err != nil {
		r.violate(ctx, "wait for the store: %v", err)
	}
	r.verify(ctx)
	return r
}

// determined runs every select of the run again after the store calms, on the database of n, in one read-only
// transaction, with every read forward and then with every one backward where its access delivers no order, and
// gives what [differentAnswers] says of the two answers as a violation. The engine is one of its own, which has the
// planted bugs and logs nothing. An answer that depends on it is one of rows whose order the statement leaves open. It gives false if the lease ends before it is done, as a request
// from before the calm can still end it.
func (r *run) determined(ctx context.Context, n *node) bool {
	d, _ := n.current()
	var options engine.Options
	options.PlantAny(r.w.bugs)
	options.Forms(&r.forms)
	e := engine.New(d, clocked{Host: n.inst, c: &clock{at: standing}, r: &randomness{}}, options)
	c := e.Conn()
	defer func() { _ = c.Close(ctx) }()
	if err := c.BeginReadOnly(ctx); err != nil {
		return false
	}
	r.mu.Lock()
	order := slices.Clone(r.order)
	r.mu.Unlock()
	count := 0
	for _, a := range order {
		s, promises := determinedSelect(a.call)
		shuffled := s == nil && a.call.Query && a.answer.err == "" && a.call.Wrong == "" && a.call.Statements == 0 && stmttest.OrderedAtRandom(a.src)
		if s == nil && !shuffled || a.answer.err == "not supported" {
			continue
		}
		run := func(path engine.Path) (got answer, ok bool) {
			e.SetPath(path)
			rows, err := c.QueryNamed(ctx, a.typed.src, a.typed.names, a.typed.args...)
			if err == nil {
				got, err = readRows(a.typed.src, rows, nil)
			}
			if errors.Is(err, core.ErrNoLease) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, core.ErrTxLeaseLost) {
				return got, false
			}
			if err != nil {
				got = answer{err: "an error", message: err.Error(), rows: got.before}
			}
			return got, true
		}
		first, ok := run(engine.Path{Forward: true})
		if !ok {
			return false
		}
		if shuffled {
			// Of so many different rows, four random orders are the same once in 10^8 times.
			const runs, least = 4, 6
			if len(slices.Compact(slices.Sorted(slices.Values(first.rows)))) < least {
				continue
			}
			same := 1
			for ; same < runs; same++ {
				again, ok := run(engine.Path{Forward: true})
				if !ok {
					return false
				}
				if !slices.Equal(again.rows, first.rows) {
					break
				}
			}
			if r.event("random: selects run again in another order"); same == runs {
				r.violate(ctx, "%q with %v, at the end of the workload: %v runs give one order in place of a random one: %v", a.src, a.call.Args, runs, first)
			}
			continue
		}
		second, ok := run(engine.Path{Backward: true})
		if !ok {
			return false
		}
		answers := []answer{first, second}
		if failure := differentAnswers(answers, promises); failure != "" {
			r.violate(ctx, "%q with %v, at the end of the workload: %v", a.src, a.call.Args, failure)
		}
		count++
	}
	if count > 0 && r.q.Profile() == stmttest.Forward {
		r.event("forward: selects run again in each direction")
	}
	_ = c.Rollback(ctx)
	return true
}

// spoolSample bounds the space by the size of the text alone. The
// extra quarter covers the narrow keys, sequence and record headers.
// One copy fits, two cannot. The ordinary calls all fit as well.
type spoolSample struct {
	rows, width int
	sorter      bool
}

func (s spoolSample) limit() int64 { return int64(s.rows * s.width * 5 / 4) }

func drawSpoolSample(seed uint64) spoolSample {
	// Keep draws off the scheduler's stream. Only the rarer sorter
	// sample needs enough data for a spill in the cache.
	r := rand.New(rand.NewPCG(seed, 1))
	switch r.IntN(16) {
	case 0, 5, 6:
		return spoolSample{rows: 40 + r.IntN(5), width: 64000 + r.IntN(1024), sorter: true}
	case 1, 2, 3, 4:
		return spoolSample{rows: 10 + r.IntN(5), width: 1024 + r.IntN(512)}
	default:
		return spoolSample{}
	}
}

// checkSpoolBudget runs after the store calms, on the holder's cache
// with its original limit and planted core faults. Give these probes
// their own engine so faults of aggregate evaluation cannot mask a
// budget violation. Roll back the whole setup to keep it out of the log.
// It reports whether the probes are done. A request from before the calm
// can still end the lease or the time of the transaction, and then the
// caller has to probe again.
func (r *run) checkSpoolBudget(ctx context.Context, n *node) bool {
	d, _ := n.current()
	var options engine.Options
	for _, bug := range []string{"joinUncharged", "distinctEveryRow", "bodyUncharged", "windowUncharged", "unionUncharged", "joinedUncharged", "lateralUncharged", "lateralKeepsCharge", "selectedUncharged"} {
		// The planted bugs of the engine that break nothing but the budget.
		if slices.Contains(r.w.bugs, bug) {
			options.Plant(bug)
		}
	}
	e := engine.New(d, n.inst, options)
	c := e.Conn()
	ended := false
	end := func(err error) bool {
		ended = ended || errors.Is(err, core.ErrNoLease) || errors.Is(err, context.DeadlineExceeded)
		return ended
	}
	defer func() {
		if err := c.Close(ctx); err != nil && !end(err) {
			r.violate(ctx, "closing budget probe: %v", err)
		}
	}()
	if err := c.Begin(ctx); err != nil {
		if end(err) {
			return false
		}
		r.violate(ctx, "beginning budget probe: %v", err)
		return true
	}
	o := newOracle(r.t)
	defer o.close()
	exec := func(src string, args ...any) bool {
		if ended {
			return false
		}
		_, err := c.Exec(ctx, src, values(args)...)
		if end(err) {
			return false
		}
		if a := o.run(r.t, src, args...); err != nil || a.err != "" {
			r.violate(ctx, "budget setup %q: engine %v, SQLite %v", src, err, a.err)
			return false
		}
		return true
	}
	if !exec("create table spool_probe(k int primary key, g text) strict, without rowid") {
		return !ended
	}
	s := r.budget
	pad := strings.Repeat("x", s.width-2)
	for i := range s.rows {
		prefix := i
		if s.sorter {
			// A scan in either direction must differ from the sort.
			prefix = (i + s.rows/2) % s.rows
		}
		if !exec("insert into spool_probe values(?,?)", int64(i), fmt.Sprintf("%02d", prefix)+pad) {
			return !ended
		}
	}
	// SQLite must answer every statement. A refusal must precede all
	// rows and change nothing. Credit each control only after comparing
	// the ordered rows.
	var kinds []string
	check := func(src, kind string, refuse bool) {
		if ended {
			return
		}
		if refuse {
			is.Equal(r.t, "", o.run(r.t, "savepoint probe").err)
		}
		want := o.run(r.t, src)
		if refuse {
			is.Equal(r.t, "", o.run(r.t, "rollback to probe").err)
			is.Equal(r.t, "", o.run(r.t, "release probe").err)
		}
		if want.err != "" || len(want.rows) == 0 {
			r.violate(ctx, "budget probe %q: SQLite gave %v", src, want)
			return
		}
		var got answer
		rows, err := c.Query(ctx, src)
		if err == nil {
			got, err = readRows(src, rows, nil)
		}
		if end(err) {
			return
		}
		equal := err == nil && slices.Equal(got.rows, want.rows)
		switch {
		case refuse && equal:
			r.violate(ctx, "%q: %s exceeded %d bytes but returned SQLite's rows", src, kind, s.limit())
		case refuse && errors.Is(err, core.ErrSpoolLimit) && len(got.before) == 0, !refuse && equal:
			kinds = append(kinds, kind)
		case !refuse && errors.Is(err, core.ErrSpoolLimit):
			r.violate(ctx, "%q: %s fits but was refused: %v", src, kind, err)
		default:
			short := func(rows []string) string { return strings.ReplaceAll(fmt.Sprint(rows), pad, "...") }
			why := ""
			back := slices.Clone(want.rows)
			slices.Reverse(back)
			if err == nil && slices.Equal(got.rows, back) {
				why = ", matches rows reversed"
			}
			if err == nil && strings.HasSuffix(src, " limit 2") {
				// The first arrival stays, and the others replace each other.
				worst := o.run(r.t, strings.NewReplacer("by n desc,", "by n,", "by n,", "by n desc,", " limit 2", " limit 1").Replace(src))
				if slices.Equal(got.rows, append(want.rows[:1:1], worst.rows...)) {
					why = ", matches best winner evicted"
				}
			}
			r.violate(ctx, "budget probe %q: %s got %v before %v, error %v, want rows %v, refusal %v%s", src, kind, short(got.rows), short(got.before), err, short(want.rows), refuse, why)
		}
	}
	if r.q.Profile() == stmttest.Joins {
		checkJoinSpools(check)
	} else if r.q.Profile() == stmttest.Joins3 {
		checkChainSpools(check)
	} else if r.q.Profile() == stmttest.Distinct {
		checkDistinctSpools(check)
	} else if r.q.Profile() == stmttest.CountDistinct {
		checkCountDistinctSpools(check)
	} else if r.q.Profile() == stmttest.Windows {
		checkWindowSpools(check)
	} else if r.q.Profile() == stmttest.CTE {
		checkBodySpools(check)
	} else if r.q.Profile() == stmttest.BodyAnswers {
		checkCarriedSpools(check)
	} else if r.q.Profile() == stmttest.Union {
		checkCompoundSpools(check)
	} else if r.q.Profile() == stmttest.BodyJoins {
		checkBodyJoinSpools(check)
	} else if r.q.Profile() == stmttest.CorrelatedSubqueries {
		checkLateralSpools(check)
	} else if r.q.Profile() == stmttest.InsertSelect {
		checkSelectedSpools(check)
	} else if s.sorter {
		// The cache sorts g while the rank spool keeps one copy
		// of g as a tie-breaker. An index removes only the sort.
		const group = "select min(k) from spool_probe group by g order by count(*), g"
		check("select k from spool_probe order by g, k", "sorter alone", false)
		check(group, "sorter and spool", true)
		if !exec("create index spool_probe_g on spool_probe(g)") {
			return !ended
		}
		check(group, "indexed spool", false)
	} else {
		// The input holds g for max, the result holds it as a
		// sort key. LIMIT 1 replaces that key on every arrival.
		const group = "select k+1 from spool_probe group by k+1"
		const ranked = group + " order by max(g) desc, k+1"
		check(group+" having max(g) is not null order by k+1", "input spool alone", false)
		check("select k from spool_probe group by k order by max(g) desc, k", "result spool alone", false)
		check(ranked, "two read spools", true)
		check(ranked+" limit 1", "retained winner", false)
		r.checkSmallSpools(e, s, check)
		// This row has more text than the limit, so no result can hold it.
		// Every narrow winner is evicted before it arrives, and to free
		// their charge twice would make room for it.
		if !exec("insert into spool_probe values(1000,?)", "99"+strings.Repeat("x", s.rows*s.width*4/3)) {
			return !ended
		}
		check("select k from spool_probe group by k order by max(g) desc, k limit 1", "late wide winner", true)
		e.SetPath(engine.Path{Forward: true})
		for _, m := range s.memories() {
			if m.name == "moved" {
				// One narrow row does not reach the size of the move.
				continue
			}
			m.set(e)
			check("select k, g || 'x' as n from spool_probe order by n desc, k limit 1", "late wide winner of an alias sort "+m.name, true)
		}
		e.SetPath(engine.Path{})
	}
	// The refusal must leave the transaction serving with all
	// earlier writes visible. A new write must work too.
	if exec("insert into spool_probe values(-1,'after')") {
		check("select k from spool_probe order by k", "write after refusal", false)
	}
	if err := c.Rollback(ctx); err != nil && !end(err) {
		r.violate(ctx, "rolling back budget probe: %v", err)
	}
	if ended {
		return false
	}
	for _, kind := range kinds {
		r.event("budget: " + kind)
	}
	return true
}

// spoolMemory is how much of a sort by an alias or a RETURNING stays in Go.
type spoolMemory struct {
	name  string
	bytes int64
}

func (m spoolMemory) set(e *engine.Engine) {
	e.SetSortBuffer(m.bytes)
	e.SetReturningMemory(m.bytes)
}

// memories puts every row of a probe in Go, none, or the first few. Half the
// limit holds a row or more of each statement and never a whole refused one.
func (s spoolSample) memories() []spoolMemory {
	return []spoolMemory{{"in Go", math.MaxInt64}, {"moved", s.limit() / 2}, {"in a database", 0}}
}

// checkSmallSpools probes the spools that start in Go, with all their rows
// there, some, or none. A refused statement has a result of two copies of the
// text. A sort of g || g holds at most five for each row: the input, and the
// result with its key. So two rows of it fit.
func (r *run) checkSmallSpools(e *engine.Engine, s spoolSample, check func(src, kind string, refuse bool)) {
	for _, m := range s.memories() {
		m.set(e)
		const sorted = "select k, g || g as n from spool_probe"
		check(sorted+" order by n, k", "alias sort "+m.name, true)
		check(sorted+" where k < 2 order by n, k", "small alias sort "+m.name, false)
		// Read the worst row first, so that every later one evicts a winner.
		e.SetPath(engine.Path{Backward: true})
		check(sorted+" order by n, k limit 2", "winners of an alias sort "+m.name, false)
		e.SetPath(engine.Path{Forward: true})
		check(sorted+" order by n desc, k limit 2", "winners of an alias sort "+m.name, false)
		e.SetPath(engine.Path{})
		const update = "update spool_probe set g = g || 'y' returning "
		check(update+"g, g", "returning "+m.name, true)
		check("select k, g from spool_probe order by k", "rows after a refused returning "+m.name, false)
		check(update+"g", "small returning "+m.name, false)
	}
}

// checkJoinSpools probes the spools of joins. A sort by b.k holds the text of each pair as often as the
// select list names it. A grouped join holds each text of its pairs once in its input, and a sort by
// max holds it again.
func checkJoinSpools(check func(src, kind string, refuse bool)) {
	for _, op := range []string{"join", "left join"} {
		from := " from spool_probe as a " + op + " spool_probe as b on b.k = a.k"
		check("select a.k, b.g"+from+" order by b.k desc, a.k", "sort of a "+op, false)
		check("select a.k, a.g, b.g"+from+" order by b.k desc, a.k", "sort of a "+op+" with two texts", true)
		check("select a.k, a.g, b.g"+from+" order by b.k desc, a.k limit 2", "winners of a "+op, false)
		check("select a.k, max(b.g)"+from+" group by a.k order by a.k", "input spool of a grouped "+op, false)
		check("select a.k"+from+" group by a.k order by max(b.g) desc, a.k", "two spools of a grouped "+op, true)
	}
}

// checkChainSpools probes the spools of joins of three tables, as [checkJoinSpools] does.
func checkChainSpools(check func(src, kind string, refuse bool)) {
	for _, op := range []string{"join", "left join"} {
		from, by, chain := " from spool_probe as a "+op+" spool_probe as b on b.k = a.k "+op+" spool_probe as c on c.k = b.k", " order by c.k desc, b.k, a.k", "chain of "+op+"s"
		check("select a.k, c.g"+from+by, "sort of a "+chain, false)
		check("select a.k, b.g, c.g"+from+by, "sort of a "+chain+" with two texts", true)
		check("select a.k, a.g, c.g"+from+by+" limit 2", "winners of a "+chain, false)
		check("select a.k, max(c.g)"+from+" group by a.k order by a.k", "input spool of a grouped "+chain, false)
		check("select a.k"+from+" group by a.k order by max(c.g) desc, a.k", "two spools of a grouped "+chain, true)
	}
}

// checkDistinctSpools probes the spools of DISTINCT. A spool holds one row of each group, so a text that
// a join repeats in every row takes the space of one, also under a LIMIT, and texts that all differ take
// more than the limit, but for those of a LIMIT.
func checkDistinctSpools(check func(src, kind string, refuse bool)) {
	const repeated = "select distinct b.g from spool_probe as a join spool_probe as b on b.k = 1"
	check(repeated, "repeated text of a DISTINCT", false)
	check(repeated+" order by b.g limit 5", "repeated text of a DISTINCT with LIMIT", false)
	check("select distinct g from spool_probe order by g", "texts of a DISTINCT", true)
	check("select distinct g from spool_probe order by g desc limit 2", "winners of a DISTINCT", false)
}

// checkCountDistinctSpools probes the values that count(distinct x) holds. A text that a join repeats in
// every row takes the space of one, also beside another aggregate, two copies of texts that all differ take
// more than the limit, and a group gives the space of its text back to the next.
func checkCountDistinctSpools(check func(src, kind string, refuse bool)) {
	const repeated = " from spool_probe as a join spool_probe as b on b.k = 1"
	check("select count(distinct b.g)"+repeated, "repeated text of a count(distinct x)", false)
	check("select count(distinct b.g), count(b.g), count(distinct b.k)"+repeated, "repeated text of one of two count(distinct x)", false)
	// Two copies of every text exceed the limit, which one does not.
	const copies = "select count(distinct g), count(distinct g || 'x') from spool_probe"
	check("select count(distinct g) from spool_probe", "one copy of the texts of a count(distinct x)", false)
	check(copies, "two copies of the texts of a count(distinct x)", true)
	check(copies+" group by k order by k", "two copies of the texts of a count(distinct x) in groups", false)
}

// checkWindowSpools probes the rows that the window functions hold: each sort and the last spool have a
// copy of each text that the statement reads, and none of one that it does not. The rows fit once, and
// not twice, and a LIMIT leaves the last spool its rows alone.
func checkWindowSpools(check func(src, kind string, refuse bool)) {
	check("select k, count(*) over () from spool_probe order by k", "keys beside a count over a window", false)
	check("select k, g, count(*) over () from spool_probe order by k limit 3", "rows of a LIMIT beside a count over a window", false)
	check("select k, g, row_number() over (order by k) from spool_probe order by k limit 1", "texts of one sort of a window", false)
	check("select k, g, row_number() over (order by k desc) from spool_probe order by k", "texts of a window and of its statement", true)
	check("select k, g, row_number() over (order by k), row_number() over (order by k desc) from spool_probe order by k limit 1", "texts of two windows", true)
	const latest = "(select k, g, row_number() over (order by k desc) as n from spool_probe) where n = 1"
	check("select k from "+latest, "texts of a window in a body and of the body", true)
}

// checkBodySpools probes the spools of a streamed body, which count with those of the select around it.
func checkBodySpools(check func(src, kind string, refuse bool)) {
	const sorted, groups = "(select k, g || g as n from spool_probe order by n, k limit ", "(select k + 1 as n, max(g) as m from spool_probe group by k + 1) as x"
	check("select k from "+sorted+"100) as x order by k", "sort in a body", true)
	check("select k from "+sorted+"2) as x order by k", "winners in a body", false)
	check("select count(*) from "+groups, "input spool of a body", false)
	check("select n from "+groups+" order by m, n", "spools of a body and around it", true)
	check("select n from "+groups+" order by m, n limit 2", "spool of a body and winners around it", false)
	check("with x as (select k, g from spool_probe order by k limit 100) select k from x order by g, k", "sort of the rows of a body", false)
}

// checkCarriedSpools probes the sort of the rows of a window function, which holds a value of a body where the list or
// the ORDER BY has it alone, and only its length counts where it is an operand.
func checkCarriedSpools(check func(src, kind string, refuse bool)) {
	const body = " from (select k, g || g as n from spool_probe) as x"
	check("select k, count(*) over ()"+body+" order by k", "rows of a window function without a value of a body", false)
	check("select coalesce(k, length(n)), count(*) over ()"+body+" order by k", "a value of a body in an expression beside a window function", false)
	check("select n, count(*) over ()"+body+" order by k", "a value of a body beside a window function", true)
	check("select k, count(*) over ()"+body+" order by n, k", "a value of a body that orders beside a window function", true)
}

// checkLateralSpools probes the spools of correlated subqueries. Those of one run count with those of the
// statement, and give their space back to the next run.
func checkLateralSpools(check func(src, kind string, refuse bool)) {
	const others = "g || 'x' not in (select b.g from spool_probe as b where b.k <> a.k)"
	check("select k from spool_probe as a where g in (select b.g || '' from spool_probe as b where b.k = a.k) order by k", "a text of each run of a subquery", false)
	check("select k from spool_probe as a where "+others+" order by k", "the texts of each run of a subquery", false)
	check("select k from spool_probe as a where k not in (select b.k from spool_probe as b where b.k <> a.k group by b.k order by max(b.g) desc, b.k limit 5) order by k", "the sort of each run of a subquery", false)
	check("select k from spool_probe as a where g || g not in (select b.g || b.g from spool_probe as b where b.k <> a.k) order by k", "two copies of the texts of a run of a subquery", true)
	const ranked = " group by k order by max(g) desc, k"
	check("select k from spool_probe as a"+ranked, "the texts of the statement around a subquery", false)
	check("select k from spool_probe as a where "+others+ranked, "spools of a run of a subquery and of the statement", true)
	check("select k, (select count(distinct b.g) from spool_probe as b where b.k <= a.k) as n from spool_probe as a order by k", "the texts of a count(distinct x) in a subquery", false)
}

// checkCompoundSpools probes the spools of a compound, which count with those of its arms.
func checkCompoundSpools(check func(src, kind string, refuse bool)) {
	const all = "select k, g from spool_probe union all select k + 1000, g from spool_probe"
	const groups = "select k, g from spool_probe where k < 0 union all select k + 1, max(g) from spool_probe group by k + 1"
	check("select count(*) from ("+all+")", "UNION ALL that keeps nothing", false)
	check(all+" order by g, k", "sort of the rows of two arms", true)
	check(all+" order by g, k limit 2", "winners of the rows of two arms", false)
	check("select k from spool_probe union select k from spool_probe order by k", "distinct rows of a UNION", false)
	check("select k, g from spool_probe union select k + 1000, g from spool_probe order by g, k", "rows of a UNION", true)
	check("select count(*) from ("+groups+")", "input spool of an arm", false)
	check("select k from (select k, g from spool_probe union all select k + 1, g from spool_probe where k < 0) order by g, k", "sort around the arms", false)
	check("select k from ("+groups+") order by g, k", "spools of an arm and around it", true)
}

// checkSelectedSpools probes the spool that holds the rows of the select of an insert, which counts with those of the select.
func checkSelectedSpools(check func(src, kind string, refuse bool)) {
	const upsert = " on conflict (k) do update set g = excluded.g returning k"
	check("insert into spool_probe select k, g from spool_probe order by k"+upsert, "rows of the select of an insert", false)
	check("insert into spool_probe select k + 1, max(g) from spool_probe group by k + 1 order by k + 1"+upsert, "rows of the select of an insert and its groups", true)
	check("insert into spool_probe select k + 1, g || g from spool_probe order by k"+upsert, "wide rows of the select of an insert", true)
	check("insert into spool_probe select k, max(g) from spool_probe where k < 2 group by k order by k"+upsert, "some rows of the select of an insert", false)
}

// checkBodyJoinSpools probes the rows of the bodies of a join, which count with the spools of the select around them.
func checkBodyJoinSpools(check func(src, kind string, refuse bool)) {
	const all = "select k, g from spool_probe union all select k, g from spool_probe where k < 0"
	const twice = " from (" + all + ") as x join (" + all + ") as y on y.k = x.k"
	check("select a.k from spool_probe as a join ("+all+") as x on x.k = a.k order by a.k", "held body of a join", false)
	check("select count(*)"+twice, "streamed body beside a held one", false)
	check("select count(*)"+twice+" join ("+all+") as z on z.k = y.k", "held bodies of a join", true)
	check("with x as ("+all+") select count(*) from x join x as y on y.k = x.k", "held body that a join reads twice", false)
	check("select a.k from spool_probe as a join ("+all+") as x on x.k = a.k order by x.g, a.k", "held body and the sort of its join", true)
}

// readsFree requires of each live instance that no statement of the workload left a read
// transaction open, and closes it: every connection of its callers that is on its engine must run
// a query, which fails on a connection whose read transaction is open. The query is of a table that
// does not exist, which SQLite's error says once the query has its read transaction. An instance
// runs a query only while it holds the lease, so each instance whose connections have all run
// theirs is closed, which releases the lease for the next. An instance that has not run them
// within ten minutes is a violation.
func (r *run) readsFree(ctx context.Context, live []*node) {
	errs := map[*node]error{}
	for start := r.world.Monotonic(); len(live) > 0 && r.world.Monotonic()-start < 10*time.Minute; {
		var left []*node
		for _, n := range live {
			free := false
			n.do(ctx, "reads", func(ctx context.Context) {
				_, e := n.current()
				// A transaction kept open that the instance has ended since is rolled back, so that its
				// connection runs the query outside it.
				_, _ = r.endKept(ctx, n, e)
				n.mu.Lock()
				clients := slices.Clone(n.clients)
				n.mu.Unlock()
				for _, c := range clients {
					// The connection of a caller that ran its last statement before the node opened its
					// database again is of a database that is closed.
					if c.e != e {
						continue
					}
					wait, cancel := n.inst.WithTimeout(ctx, r.w.timeout)
					_, err := c.c.Query(wait, `select * from "no such table"`)
					cancel()
					if se, ok := errors.AsType[*sqlerr.Error](err); !ok || se.Message != "no such table: no such table" {
						errs[n] = err
						return
					}
				}
				free = true
				for _, c := range clients {
					c.close(ctx, r)
				}
				r.close(ctx, n)
			})
			// A read transaction that is left open stays open, so the instance is not asked again.
			if !free && !errors.Is(errs[n], core.ErrReaderBusy) {
				left = append(left, n)
				continue
			}
			if !free {
				r.violate(ctx, "%v has a connection of a caller with a read transaction left open after the end of the workload: %v", n.name, errs[n])
				n.do(ctx, "closer", func(ctx context.Context) { r.close(ctx, n) })
			}
		}
		if live = left; len(live) > 0 {
			_ = r.world.Sleep(ctx, time.Second)
		}
	}
	for _, n := range live {
		n.mu.Lock()
		k := n.kept
		n.mu.Unlock()
		if k != nil {
			// The other instances are closed, so n could take the lease.
			r.violate(ctx, "%v, where the write transaction %v is open and idle, does not serve ten minutes after the end of the workload: %v", n.name, k.tx.id, errs[n])
		} else {
			r.violate(ctx, "%v does not run a query on each connection of its callers ten minutes after the end of the workload: %v", n.name, errs[n])
		}
		n.do(ctx, "closer", func(ctx context.Context) { r.close(ctx, n) })
	}
	if crossed := r.forms.Crossed.Load(); crossed > 0 {
		r.violate(ctx, "%v scans of a join ended before one that started after them", crossed)
	}
}

// logCommit is a commit object of the log: its name, its changes, and the texts of its annotations.
type logCommit struct {
	name    format.Name
	changes []*s4qlpb.Change
	notes   []string
	// size of the commit object, in bytes.
	size uint64
}

// noteOf the annotation of the log whose text is note: the attempt of the statement whose ID the text
// carries, and the arguments that its caller gave, which the annotation does not hold; or nil and no
// arguments for a text that carries the ID of no attempt. Each attempt has an ID of its own, which
// the run wrote into the text of its statement, so a note that is the own text of an attempt leads
// to the one call of its statement.
func (r *run) noteOf(note string) (*attempt, []*s4qlpb.Value) {
	m := idPattern.FindStringSubmatch(note)
	if m == nil {
		return nil, nil
	}
	id, _ := strconv.ParseUint(m[1], 10, 64)
	a := r.attempts[id]
	if a == nil {
		return nil, nil
	}
	return a, a.args
}

// readLog gives the log of the store of the run, each annotation that is the text that an attempt ran in
// place of its own, as [attempt.ran] says, as its own.
func (r *run) readLog() []logCommit {
	log := readLog(r.store)
	for _, c := range log {
		for i, note := range c.notes {
			if a, _ := r.noteOf(note); a != nil && a.ran != "" && note == ownText(a.ran) {
				c.notes[i] = ownText(a.src)
			}
		}
	}
	return log
}

// ownText of the statement of the text src, from its first token to its end, which is the text of its
// annotation, or src if [stmt.Check] refuses it.
func ownText(src string) string {
	s, err := stmt.Check(src)
	if err != nil || s == nil {
		return src
	}
	span := s.Bounds()
	return src[span.Start:span.End]
}

// commitRows checks the changes of the commit c of the log against SQLite, which has run the
// statements of c with the arguments that their callers gave: each row that c upserts is the row of
// its key there, and each key that c deletes has no row there. A table that a later change of c
// creates or drops is left out, since SQLite holds it as that change leaves it. So a statement that
// ran with other arguments than its caller gave is found at its commit, also where a later commit
// changes the row again. defs holds the tables of the log before c, and gets those after it. It gives
// what differs.
func commitRows(t testing.TB, o *oracle, c logCommit, defs map[string]*s4qlpb.CreateTable) []string {
	t.Helper()
	var failures []string
	for i, ch := range c.changes {
		var table string
		var rows [][]*s4qlpb.Value
		switch {
		case ch.HasCreateTable():
			defs[fold(ch.GetCreateTable().GetTable())] = ch.GetCreateTable()
			continue
		case ch.HasDropTable():
			delete(defs, fold(ch.GetDropTable().GetTable()))
			continue
		case ch.HasAddColumn():
			table := fold(ch.GetAddColumn().GetTable())
			defs[table] = withColumn(defs[table], ch.GetAddColumn())
			continue
		case ch.HasDropColumn():
			table := fold(ch.GetDropColumn().GetTable())
			defs[table] = withoutColumn(defs[table], ch.GetDropColumn())
			continue
		case ch.HasRenameColumn(), ch.HasRenameTable():
			renameIn(defs, ch)
			continue
		case ch.HasUpsertRows():
			table = ch.GetUpsertRows().GetTable()
			for _, row := range ch.GetUpsertRows().GetRows() {
				rows = append(rows, row.GetValues())
			}
		case ch.HasDeleteRows():
			table = ch.GetDeleteRows().GetTable()
		default:
			continue
		}
		def := defs[fold(table)]
		later := slices.ContainsFunc(c.changes[i+1:], func(l *s4qlpb.Change) bool {
			return l.HasCreateTable() && fold(l.GetCreateTable().GetTable()) == fold(table) ||
				l.HasDropTable() && fold(l.GetDropTable().GetTable()) == fold(table)
		})
		if def == nil || later {
			// [run.verifyRows] reports an upsert of a table that the log does not have.
			continue
		}
		var where []string
		for _, p := range def.GetPrimaryKey() {
			where = append(where, stmttest.Quote(def.GetColumns()[p].GetName())+" = ?")
		}
		read := "select * from " + stmttest.Quote(table) + " where " + strings.Join(where, " and ")
		for _, values := range rows {
			if len(values) != len(def.GetColumns()) {
				// [run.verifyRows] reports a row that does not hold every column.
				continue
			}
			var key []*s4qlpb.Value
			for _, p := range def.GetPrimaryKey() {
				key = append(key, values[p])
			}
			var texts []string
			for _, v := range values {
				text, _ := valueString(v)
				texts = append(texts, text)
			}
			if got := o.run(t, read, oracleValues(key)...); got.err != "" || len(got.rows) != 1 || got.rows[0] != strings.Join(texts, ",") {
				failures = append(failures, fmt.Sprintf("it upserts the row %v of the table %v, and SQLite holds %v for its key after the statements of the commit", strings.Join(texts, ","), table, got))
			}
		}
		for _, key := range ch.GetDeleteRows().GetPrimaryKeys() {
			if got := o.run(t, read, oracleValues(key.GetValues())...); got.err != "" || len(got.rows) != 0 {
				failures = append(failures, fmt.Sprintf("it deletes the key %v of the table %v, and SQLite holds %v for it after the statements of the commit", valuesText(key.GetValues()), table, got))
			}
		}
	}
	return failures
}

// withColumn gives the table t with the column of ac after its own.
func withColumn(t *s4qlpb.CreateTable, ac *s4qlpb.AddColumn) *s4qlpb.CreateTable {
	if t == nil {
		return nil
	}
	t = proto.CloneOf(t)
	t.SetColumns(append(t.GetColumns(), ac.GetColumn()))
	return t
}

// verifyRows checks the rows of the changes of the log against the tables of the log before them:
// each row that a commit upserts is of a table that exists there, has a value for every column of
// the table, in the order of the table, and each value has the type of its column, or is NULL in a
// column that takes NULL. The replay of the
// log in SQLite runs its statements, and not its rows, so it does not see a row that holds the
// values of a statement in other columns. It counts the rows of tables of several columns, the NULL
// values in the rows, the values that are the default of their column, which is not NULL, the
// create tables with a default, of slice 11, those with a default that is an expression, and the
// commits of an insert that leaves out a column whose default is an expression, in r.
func (r *run) verifyRows(ctx context.Context, log []logCommit) {
	tables := map[string]*s4qlpb.CreateTable{}
	// dropped holds the commit that dropped a column, by the names of its table and of itself.
	dropped := map[string]int{}
	expression := func(c *s4qlpb.Column) bool { return c.HasDefault() && !c.GetDefault().HasLiteral() }
	for k, c := range log {
		for _, ch := range c.changes {
			switch {
			case ch.HasCreateTable():
				tables[fold(ch.GetCreateTable().GetTable())] = ch.GetCreateTable()
				if slices.ContainsFunc(ch.GetCreateTable().GetColumns(), (*s4qlpb.Column).HasDefault) {
					r.defaultTables++
				}
				if slices.ContainsFunc(ch.GetCreateTable().GetColumns(), expression) {
					r.expressionTables++
				}
			case ch.HasDropTable():
				delete(tables, fold(ch.GetDropTable().GetTable()))
			case ch.HasAddColumn():
				table := fold(ch.GetAddColumn().GetTable())
				if tables[table] == nil {
					r.violate(ctx, "commit %v adds a column to the table %q, which the log does not have there", k+1, table)
					continue
				}
				tables[table] = withColumn(tables[table], ch.GetAddColumn())
				name := table + "." + fold(ch.GetAddColumn().GetColumn().GetName())
				if at, ok := dropped[name]; ok {
					r.event("alterdrop: the name of a dropped column added again in " + map[bool]string{true: "its commit", false: "a later commit"}[at == k])
					delete(dropped, name)
				}
			case ch.HasDropColumn():
				table := fold(ch.GetDropColumn().GetTable())
				def := tables[table]
				if tables[table] = withoutColumn(def, ch.GetDropColumn()); tables[table] == nil {
					r.violate(ctx, "commit %v drops the column %v of the table %q, which the log does not have there or which its key holds", k+1, ch.GetDropColumn().GetColumn(), table)
					continue
				}
				dropped[table+"."+fold(def.GetColumns()[ch.GetDropColumn().GetColumn()].GetName())] = k
				if slices.ContainsFunc(c.changes, func(o *s4qlpb.Change) bool { return o.HasUpsertRows() && fold(o.GetUpsertRows().GetTable()) == table }) {
					r.event("alterdrop: a drop beside rows of its table in a commit")
				}
			case ch.HasRenameColumn(), ch.HasRenameTable():
				if !renameIn(tables, ch) {
					r.violate(ctx, "commit %v renames what the log does not have there: %v", k+1, ch)
				}
			case ch.HasUpsertRows():
				u := ch.GetUpsertRows()
				t := tables[fold(u.GetTable())]
				if t == nil {
					r.violate(ctx, "commit %v upserts rows of the table %q, which the log does not have there", k+1, u.GetTable())
					continue
				}
				columns := t.GetColumns()
				all := make([]uint32, len(columns))
				for i := range all {
					all[i] = uint32(i)
				}
				if !slices.Equal(u.GetColumns(), all) {
					r.violate(ctx, "commit %v upserts rows of the table %v for the columns %v, and not for each of its %v columns in their order", k+1, t.GetTable(), u.GetColumns(), len(columns))
					continue
				}
				for _, row := range u.GetRows() {
					values := row.GetValues()
					if len(values) != len(columns) {
						r.violate(ctx, "commit %v holds a row of the table %v of %v values for %v columns", k+1, t.GetTable(), len(values), len(columns))
						continue
					}
					if len(columns) > 1 {
						r.wide++
					}
					for i, v := range values {
						if d := columns[i].GetDefault().GetLiteral(); columns[i].GetDefault().HasLiteral() && !d.HasNull() && proto.Equal(d, v) {
							r.defaults++
						}
						if v.HasNull() {
							r.nulls++
							// NULL has no type. The core refuses it for a column that does not take
							// it, so this finds a fault of the engine and of the core together.
							if !columns[i].GetNullable() {
								r.violate(ctx, "commit %v holds a row of the table %v with NULL in the column %v, which does not take NULL", k+1, t.GetTable(), columns[i].GetName())
							}
							continue
						}
						if !holds(columns[i].GetType(), v) {
							r.violate(ctx, "commit %v holds a row of the table %v whose value %v of the column %v is of another type than its column, %v", k+1, t.GetTable(), valuesText([]*s4qlpb.Value{v}), columns[i].GetName(), declType(columns[i].GetType()))
						}
					}
				}
			}
		}
		// A commit of an insert that leaves out a column whose default is an expression, by the tables
		// of the log after the commit, which the replay in SQLite computes again.
		if slices.ContainsFunc(c.notes, func(note string) bool { return computesDefault(r, note, tables) }) {
			r.computedDefaults++
		}
	}
}

// copiesColumn reports whether the annotation note of the log is of an update that copies a column alone.
func copiesColumn(note string) bool {
	u, ok := stmtOf(note).(*stmt.Update)
	return ok && slices.ContainsFunc(u.Set, func(a stmt.Assignment) bool { return a.Value.Expression.Kind == stmt.ExprColumn })
}

// computesDefault reports whether the annotation note of the log of the run r is of an insert that
// leaves out a column whose default is an expression, by the tables of the log, by their names
// folded.
func computesDefault(r *run, note string, tables map[string]*s4qlpb.CreateTable) bool {
	a, _ := r.noteOf(note)
	if a == nil {
		return false
	}
	insert, ok := stmtOf(a.src).(*stmt.Insert)
	if !ok || tables[insert.Table.Fold()] == nil {
		return false
	}
	var columns []stmttest.TableColumn
	for _, col := range tables[insert.Table.Fold()].GetColumns() {
		columns = append(columns, stmttest.TableColumn{Name: col.GetName()})
	}
	positions, ok := stmttest.Positions(columns, insert)
	if !ok {
		return false
	}
	for at, col := range tables[insert.Table.Fold()].GetColumns() {
		if col.HasDefault() && !col.GetDefault().HasLiteral() && !slices.Contains(positions, at) {
			return true
		}
	}
	return false
}

// randomSites of the statement s, or none for nil, as [stmttest.RandomSites] gives them.
func randomSites(s stmt.Statement) (set, where bool) {
	if s == nil {
		return false, false
	}
	return stmttest.RandomSites(s)
}

// stmtOf the text src, as the statement pass reads it, or nil.
func stmtOf(src string) stmt.Statement {
	s, _ := stmt.Check(src)
	return s
}

// holds reports whether a column of the type t holds the value v: an integer for INT and INTEGER, a
// real for REAL, text for TEXT, and a blob for BLOB.
func holds(t s4qlpb.Type, v *s4qlpb.Value) bool {
	switch t {
	case s4qlpb.Type_TYPE_INT, s4qlpb.Type_TYPE_INTEGER:
		return v.HasInteger()
	case s4qlpb.Type_TYPE_REAL:
		return v.HasReal()
	case s4qlpb.Type_TYPE_TEXT:
		return v.HasText()
	case s4qlpb.Type_TYPE_BLOB:
		return v.HasBlob()
	}
	return false
}

// fold a name as SQLite compares names.
func fold(name string) string {
	return stmt.Name{Value: name}.Fold()
}

// verify what happened in the run against SQLite and the log:
//
//   - Every commit object of the log holds the statements of one call. A statement of its own is
//     of an attempt that succeeded, whose outcome is unknown, or whose instance crashed while it
//     ran. A transaction that spans statements is a write transaction whose caller called its
//     commit, and whose commit succeeded, had an unknown outcome, or did not return because its
//     instance crashed; the commit object holds exactly the statements of the transaction that
//     succeeded and that write, in order, and its parent is the state that the transaction began
//     from, so no commit landed while it was open. No attempt and no transaction is in the log
//     twice. The annotation of each statement is its own text, from its first token to its end.
//     It holds no arguments, so those that its caller gave come from the attempt whose ID the text
//     carries, as [run.noteOf] says.
//   - Every write that was committed is in the log: a statement of its own when it succeeded,
//     and the writes of a transaction when its commit succeeded.
//   - The statements of the log, run in SQLite in their order with the arguments that their callers
//     gave, each succeed, the value of each insert has the type of its column there, which SQLite
//     would convert or refuse otherwise, as [typeRule] says, and after the statements of a commit
//     SQLite holds each row that the commit upserts and none that it deletes, as [commitRows] says.
//   - Each insert of its own that the engine refused for the type of its value is refused so by
//     [typeRule] in SQLite on the state that it saw.
//   - Each statement of its own that failed with SQLite's error gives that error in SQLite on the
//     state that it saw, and each query that succeeded gives its rows there: the state after a
//     commit of the log, which holds every write that was committed before the statement
//     started.
//   - Each statement of a transaction that spans statements gives in SQLite what it gave, on the
//     state that the transaction began from, which holds every write that was committed before
//     the begin, after the statements of the transaction before it, and under `pragma query_only =
//     1` for a read-only transaction: see [run.verifyTxs]. So no statement sees a write that is
//     not committed, of its own transaction excepted.
//   - Two write transactions on one engine are never open at once, and no statement of its own
//     commits on it while one is: see [run.verifyOverlaps].
//   - Each text that the engine does not support is one that SQLite prepares on an empty database
//     without a syntax error, as in [pair.step].
//   - A new instance with an empty cache replays the log to the state that SQLite has after it, its
//     indexes included, and SQLite's integrity check of its cache finds no fault, as it finds none in
//     the cache of a node after its crash or at the end of the workload: see [run.checkCache].
func (r *run) verify(ctx context.Context) {
	log := r.readLog()
	r.verifyRows(ctx, log)
	index := map[string]int{format.EmptyLog.String(): 0}
	inLog := map[uint64]int{}
	txInLog := map[uint64]int{}
	for k, c := range log {
		index[c.name.String()] = k + 1
		var ids []uint64
		for _, note := range c.notes {
			m := idPattern.FindStringSubmatch(note)
			if m == nil {
				r.violate(ctx, "commit %v holds the statement %q, of no attempt", k+1, note)
				ids = nil
				break
			}
			id, _ := strconv.ParseUint(m[1], 10, 64)
			if r.attempts[id] == nil {
				r.violate(ctx, "commit %v holds the statement %v, of no attempt", k+1, id)
				ids = nil
				break
			}
			ids = append(ids, id)
		}
		if len(ids) == 0 {
			if len(c.notes) == 0 {
				r.violate(ctx, "commit %v holds no statement", k+1)
			}
			continue
		}
		first := r.attempts[ids[0]]
		if tx := first.tx; tx == nil {
			a := first
			switch {
			case len(ids) != 1:
				r.violate(ctx, "commit %v holds %v statements, and the first, %v, is a statement of its own", k+1, len(ids), a.id)
			case a.state != succeeded && a.state != unknown && a.state != pending:
				r.violate(ctx, "the statement %v is in commit %v, and its caller was told %v", a.id, k+1, a.state)
			}
		} else {
			var want []uint64
			for _, a := range tx.writes() {
				want = append(want, a.id)
			}
			parent := format.EmptyLog.String()
			if k > 0 {
				parent = log[k-1].name.String()
			}
			switch {
			case slices.ContainsFunc(ids, func(id uint64) bool { return r.attempts[id].tx != tx }):
				r.violate(ctx, "commit %v holds the statements %v, which are not all of the transaction %v", k+1, ids, tx.id)
			case txInLog[tx.id] > 0:
				r.violate(ctx, "the transaction %v is in commit %v and commit %v", tx.id, txInLog[tx.id], k+1)
			case tx.readOnly:
				r.violate(ctx, "commit %v holds the read-only transaction %v", k+1, tx.id)
			case !tx.commit:
				r.violate(ctx, "the transaction %v is in commit %v, and its caller rolled it back", tx.id, k+1)
			case tx.end != "committed" && tx.end != "unknown" && tx.end != "":
				r.violate(ctx, "the transaction %v is in commit %v, and its caller was told %v", tx.id, k+1, tx.end)
			case !slices.Equal(ids, want):
				r.violate(ctx, "commit %v holds the statements %v of the transaction %v, whose statements that succeeded and write are %v", k+1, ids, tx.id, want)
			case tx.position() != parent:
				r.violate(ctx, "the transaction %v began at %q, and its commit %v follows %q: another commit landed while it was open", tx.id, tx.position(), k+1, parent)
			}
			txInLog[tx.id] = k + 1
		}
		for i, id := range ids {
			a := r.attempts[id]
			if inLog[id] > 0 {
				r.violate(ctx, "the statement %v is in commit %v and commit %v", id, inLog[id], k+1)
			}
			if a.nothing {
				r.violate(ctx, "the statement %v, %q, did nothing, and is in commit %v", id, a.src, k+1)
			}
			if want := ownText(a.src); c.notes[i] != want {
				r.violate(ctx, "commit %v holds the text %q of the statement %v, whose own text is %q", k+1, c.notes[i], id, want)
			}
			inLog[id] = k + 1
		}
	}
	r.verifyTexts(ctx, inLog)
	// The observations of each state of the log: the statements of their own that saw it.
	seen := map[int][]*attempt{}
	// refused are the inserts and the selects of their own that the engine refused for the type of a
	// value, by the state of the log that each saw.
	refused := map[int][]*attempt{}
	empty := newOracle(r.t)
	defer empty.close()
	for _, a := range r.order {
		if r.q.Profile() == stmttest.Ordered && !a.partial && (a.state == succeeded || a.typeRefused || a.answer.eval != nil) {
			got := a.answer
			if !a.query {
				got.rows = nil
			}
			if failure := orderedReached(a.call, got, r.event); failure != "" {
				r.violate(ctx, "the statement %v, %q: %v", a.id, a.src, failure)
			}
		}
		if a.call.Decided != "" && a.state == succeeded {
			r.event(r.q.Profile().RefusalKind() + a.call.Decided)
		}
		if !a.call.At.IsZero() && (a.state == succeeded || a.answer.eval != nil) {
			timeReached(a.call, a.answer, func(kind string) { r.event("time: " + kind) })
		}
		if s, _ := stmt.Check(a.src); s != nil && r.q.Profile() == stmttest.JSON && (a.state == succeeded || a.answer.eval != nil) {
			failure := judgeJSON(a.call, s, a.answer, a.logged)
			if failure == "" && a.logged == nil && a.text == nil {
				failure = "it logs no event"
			}
			if failure != "" {
				r.violate(ctx, "the statement %v, %q: %v", a.id, a.src, failure)
			}
			if a.answer.eval != nil {
				r.event("json: error: " + strings.TrimPrefix(a.answer.eval.Kind.Error(), "s4ql: "))
			}
		}
		if s, _ := stmt.Check(a.src); s == nil && (a.state == skipped || a.state == succeeded || a.state == sqliteFailed) {
			// [run.model] judges the refusal of a statement that the pass supports.
			prefix := r.modelNames(nil).prefix
			if p := r.q.Profile(); stmttest.FormsOf(p.RefusalKind()) != nil {
				prefix = p.RefusalKind()
			}
			if failure := judgeForm(a.call, a.answer, func(kind string) { r.event(a.call.RefusalKind(prefix, kind)) }); failure != "" {
				r.violate(ctx, "the statement %v, %q: %v", a.id, a.src, failure)
			}
		}
		if a.state == skipped && (a.answer.err == "not supported" || a.answer.err == evaluationError) {
			if a.answer.err == "not supported" {
				// A text of several statements is refused for where it splits, or for one of its statements, and by
				// a call that runs one statement for the second.
				parts, why := stmt.Split(a.src)
				_, alone := stmt.Check(a.src)
				if why == nil && len(parts) == 1 {
					why = alone
				}
				if why != nil && why.Error() != a.answer.message && (alone == nil || alone.Error() != a.answer.message) {
					r.violate(ctx, "the engine refuses the statement %v, %q, with %q, and the pass with %v", a.id, a.src, a.answer.message, why)
				}
			}
			if m := syntaxOfNotSupported(r.t, empty, a.src); a.answer.err == "not supported" && m != "" {
				r.violate(ctx, "the engine does not support the statement %v, %q, and SQLite gives %v", a.id, a.src, m)
			}
			if (a.typeRefused || a.answer.err == evaluationError) && a.tx == nil {
				if at, ok := index[a.position]; ok {
					refused[at] = append(refused[at], a)
				} else {
					r.violate(ctx, "the statement %v, %q, is refused for the type of its value, and saw the state %q, which the log does not have", a.id, a.src, a.position)
				}
			}
			continue
		}
		if r.q.Profile() == stmttest.InsertErrors && a.event == nil && (a.state == succeeded || a.state == sqliteFailed) {
			r.violate(ctx, "the statement %v, %q, logs no event", a.id, a.src)
			continue
		}
		// The statements that are compared with SQLite on the state that they saw: those that failed with
		// SQLite's error, the queries that succeeded and were read to their end, the updates, deletes,
		// and upserts that succeeded and changed no row by the engine's count, and the statements that
		// did nothing, which are in no commit object, as the renames of a column to the name that it has.
		if a.state != sqliteFailed && (a.state != succeeded || !a.query || a.write || a.partial) && (a.state != succeeded || !a.unchanged && !a.nothing && (inLog[a.id] > 0 || !renamesToSame(a.src))) && !r.listedExec(a) {
			continue
		}
		if a.position == "" {
			// A statement that saw no state is a syntax error, which is the one that SQLite gives on an
			// empty database, whatever the database holds.
			if want := empty.run(r.t, a.src); a.answer.err == "" || a.answer.String() != want.String() {
				r.violate(ctx, "the statement %v, %q, saw no state, and gives %v, and SQLite on an empty database %v", a.id, a.src, a.answer, want)
			}
			continue
		}
		if a.tx != nil {
			// See [run.verifyTxs].
			continue
		}
		at, ok := index[a.position]
		if !ok {
			r.violate(ctx, "the statement %v saw the state %q, which the log does not have", a.id, a.position)
			continue
		}
		for _, id := range r.committed[:a.committed] {
			if inLog[id] > at {
				r.violate(ctx, "the statement %v saw commit %v, and the statement %v, in commit %v, was committed before it started", a.id, at, id, inLog[id])
			}
		}
		seen[at] = append(seen[at], a)
	}
	o := r.newOracle()
	// defs are the tables of the log before the commit that SQLite runs, for [commitRows].
	defs := map[string]*s4qlpb.CreateTable{}
	for k := 0; k <= len(log); k++ {
		r.checkSnapshots(ctx, log, k, func() string { return o.state(r.t) })
		for _, a := range seen[k] {
			o.at(a)
			s, _ := stmt.Check(a.src)
			if failure := r.errorPlace(o, a); failure != "" {
				r.violate(ctx, "the statement %v, %q, at commit %v: %v", a.id, a.src, k, failure)
			}
			if failure, done := r.sums(o, a); done {
				if failure != "" {
					r.violate(ctx, "the statement %v, %q, at commit %v: %v", a.id, a.src, k, failure)
				}
				continue
			}
			if r.modelled(s) {
				names := r.modelNames(s)
				if failure := r.model(o, a, s.(*stmt.Select)); failure != "" {
					r.violate(ctx, "the %v %v at commit %v: %v", names.one, a.id, k, failure)
				}
				r.event(names.many + " of their own compared with SQLite")
				continue
			}
			if r.stray(o, a, s) {
				// It changed nothing in the engine, and SQLite stays at the state of the log.
				is.Equal(r.t, "", o.run(r.t, "savepoint s4ql_seen").err)
				if failure := r.strayed(o, a, s, a.src, oracleValues(a.args), false); failure != "" {
					r.violate(ctx, "the statement %v, %q, at commit %v: %v", a.id, a.src, k, failure)
				}
				is.Equal(r.t, "", o.run(r.t, "rollback to s4ql_seen").err)
				is.Equal(r.t, "", o.run(r.t, "release s4ql_seen").err)
				continue
			}
			if r.returnsMore(s) {
				// It changed nothing in the engine, and SQLite stays at the state of the log.
				is.Equal(r.t, "", o.run(r.t, "savepoint s4ql_seen").err)
				if failure := r.returningWrite(o, a, s, a.src, oracleValues(a.args), false, "of its own that changes nothing"); failure != "" {
					r.violate(ctx, "the write %v, %q, at commit %v: %v", a.id, a.src, k, failure)
				}
				is.Equal(r.t, "", o.run(r.t, "rollback to s4ql_seen").err)
				is.Equal(r.t, "", o.run(r.t, "release s4ql_seen").err)
				continue
			}
			if r.judged(s) {
				// It changed nothing in the engine, and SQLite stays at the state of the log.
				is.Equal(r.t, "", o.run(r.t, "savepoint s4ql_seen").err)
				before := ""
				if a.state == succeeded && renamesToSame(a.src) {
					before = o.state(r.t)
				}
				if failure := r.judgedWrite(o, a, s, a.src, oracleValues(a.args), false, "of its own that changes nothing"); failure != "" {
					r.violate(ctx, "the write %v, %q, at commit %v: %v", a.id, a.src, k, failure)
				}
				if before != "" && o.state(r.t) != before {
					r.violate(ctx, "the committed statement %v, %q, is not in the log, and changes SQLite's database at commit %v", a.id, a.src, k)
				}
				is.Equal(r.t, "", o.run(r.t, "rollback to s4ql_seen").err)
				is.Equal(r.t, "", o.run(r.t, "release s4ql_seen").err)
				continue
			}
			listed := s != nil && listedStatement(s)
			var aggSubEmpty, aggSubIndex bool
			if listed {
				var failure string
				var overflow bool
				if failure, aggSubEmpty, aggSubIndex, overflow = r.listedInfo(o, a, s, false); failure != "" {
					r.violate(ctx, "the statement %v, %q, at commit %v: %v", a.id, a.src, k, failure)
				}
				// SQLite already failed when the ordered walk finalized sum.
				// Running the outer text could skip the subquery or reorder its rows.
				if overflow {
					continue
				}
			} else if failure := r.dueRefusal(o, a, false); failure != "" {
				r.violate(ctx, "the statement %v, %q, at commit %v: %v", a.id, a.src, k, failure)
			}
			if failure := r.rows(o, a, false); failure != "" {
				r.violate(ctx, "the statement %v at commit %v: %v", a.id, k, failure)
			}
			// A write here changed nothing in the engine, so it runs in a savepoint that is rolled back,
			// and SQLite stays at the state of the log.
			if a.write {
				is.Equal(r.t, "", o.run(r.t, "savepoint s4ql_seen").err)
			}
			var before string
			if a.nothing {
				before = o.state(r.t)
			}
			// Replay aggregate subqueries with the values checked by the ordered walk.
			src, args := a.src, oracleValues(a.args)
			if listed && hasAggregateSubquery(s) {
				src, args = r.aggregateWrite(a, s, src, args)
			} else if !listed {
				var failure string
				if src, args, failure = r.flattened(o, a, a.src, oracleValues(a.args), "of their own"); failure != "" {
					r.violate(ctx, "the statement %v at commit %v: %v", a.id, k, failure)
				}
			}
			want := r.runWrite(ctx, o, src, args, false, true)
			changes, _ := o.changes(r.t)
			if a.nothing {
				if after := o.state(r.t); want.err == "" && after != before {
					r.violate(ctx, "the statement %v, %q, at commit %v does nothing, is in no commit, and changes SQLite's database from\n%v\nto\n%v", a.id, a.src, k, before, after)
				}
				r.event("statements that do nothing, compared with SQLite")
			}
			if a.write {
				is.Equal(r.t, "", o.run(r.t, "rollback to s4ql_seen").err)
				is.Equal(r.t, "", o.run(r.t, "release s4ql_seen").err)
			}
			if !a.query || a.partial {
				// A write through Query whose rows were not read to their end, as one with RETURNING, is
				// compared by its error alone.
				want.columns, want.rows = "", nil
			}
			// The rows of a select of the select list that succeeded are judged by [run.listed], in the
			// order of the rules.
			if got := a.answer.String(); (!listed || a.write || a.state != succeeded) && differs(r.t, o, a, src, args, want) {
				difference := ""
				if a.answer.err == "" && want.err == "" && a.answer.columns != want.columns {
					difference = "different result columns: "
				} else if uniqueSpelling(a.answer.err, want.err) {
					difference = "different spelling in UNIQUE: "
				}
				r.violate(ctx, "%vthe statement %v, %q, at commit %v gives %v, and in SQLite %v", difference, a.id, a.src, k, got, want)
			}
			if a.unchanged && want.err == "" && changes != 0 {
				r.violate(ctx, "the statement %v, %q, at commit %v changes no row, is in no commit, and changes %v rows in SQLite", a.id, a.src, k, changes)
			}
			if a.unchanged {
				s, _ := stmt.Check(a.src)
				r.event(map[bool]string{false: "updates and deletes that change no row, compared with SQLite", true: "upserts that change no row, compared with SQLite"}[isUpsert(s)])
				if a.state == succeeded && want.err == "" && !a.partial && hasAggregateSubquery(s) {
					r.countAggregateSubqueryWrite(a, s, aggSubEmpty, aggSubIndex)
				}
			}
			r.countWhere(a, "of their own")
		}
		for _, a := range refused[k] {
			o.at(a)
			if s, _ := stmt.Check(a.src); ordersMoved(s, a.answer) {
				if failure := r.orderedTwice(o, a, s.(*stmt.Select)); failure != "" {
					r.violate(ctx, "the statement %v, %q, at commit %v %v", a.id, a.src, k, failure)
				}
				continue
			}
			if failure, done := r.sums(o, a); done {
				if failure != "" {
					r.violate(ctx, "the statement %v, %q, at commit %v: %v", a.id, a.src, k, failure)
				}
				continue
			}
			if s, _ := stmt.Check(a.src); a.answer.err == "not supported" && r.keyed(s) {
				if failure := r.keyRefusal(o, a, s); failure != "" {
					r.violate(ctx, "the statement %v, %q, at commit %v %v", a.id, a.src, k, failure)
				}
				continue
			}
			if s, _ := stmt.Check(a.src); r.modelled(s) {
				names := r.modelNames(s)
				if failure := r.model(o, a, s.(*stmt.Select)); failure != "" {
					r.violate(ctx, "the %v %v at commit %v: %v", names.one, a.id, k, failure)
				}
				r.event(names.many + " of their own refused or failed, checked by the rules")
				continue
			}
			if s, _ := stmt.Check(a.src); r.stray(o, a, s) {
				if failure := r.strayed(o, a, s, a.src, oracleValues(a.args), false); failure != "" {
					r.violate(ctx, "the statement %v, %q, at commit %v: %v", a.id, a.src, k, failure)
				}
				continue
			}
			if s, _ := stmt.Check(a.src); r.returnsMore(s) {
				if failure := r.returningWrite(o, a, s, a.src, oracleValues(a.args), false, "of its own that fails"); failure != "" {
					r.violate(ctx, "the write %v, %q, at commit %v: %v", a.id, a.src, k, failure)
				}
				continue
			}
			if s, _ := stmt.Check(a.src); r.judged(s) {
				if failure := r.judgedWrite(o, a, s, a.src, oracleValues(a.args), false, "of its own that fails"); failure != "" {
					r.violate(ctx, "the write %v, %q, at commit %v: %v", a.id, a.src, k, failure)
				}
				continue
			}
			if s, _ := stmt.Check(a.src); s != nil && listedStatement(s) {
				// A statement of the select list that was refused or failed did nothing.
				if failure := r.listed(o, a, s, false); failure != "" {
					r.violate(ctx, "the statement %v, %q, at commit %v: %v", a.id, a.src, k, failure)
				}
				r.event("statements of the select list of their own refused or failed, checked by the rules")
				continue
			}
			if subqueryRowsOf(a.answer) {
				if failure := r.subqueryRows(o, a, false); failure != "" {
					r.violate(ctx, "the statement %v, %q, at commit %v: %v", a.id, a.src, k, failure)
				}
				r.event("subqueries of their own: subquery that gave ErrSubqueryRows")
				continue
			}
			// Each value that the engine computed for a subquery must be SQLite's first. Only a statement that
			// failed with an evaluation error on a row can have one: a refused statement computed none.
			if _, _, failure := r.flattened(o, a, a.src, oracleValues(a.args), "failed of their own"); failure != "" {
				r.violate(ctx, "the statement %v at commit %v: %v", a.id, k, failure)
			}
			if failure := r.rows(o, a, false); failure != "" {
				r.violate(ctx, "the statement %v at commit %v: %v", a.id, k, failure)
			}
			if s, _ := stmt.Check(a.src); isDefaulted(s) {
				if decided, failure := r.defaulted(o, a, s.(*stmt.Insert), false); decided {
					if failure != "" {
						r.violate(ctx, "the statement %v, %q, at commit %v: %v", a.id, a.src, k, failure)
					}
					continue
				}
			}
			if s, _ := stmt.Check(a.src); isUpsert(s) {
				if failure := r.upsert(o, a, s.(*stmt.Insert), false); failure != "" {
					r.violate(ctx, "the statement %v, %q, at commit %v: %v", a.id, a.src, k, failure)
				}
				continue
			}
			if s, _ := stmt.Check(a.src); s != nil && (expressed(s) || r.beyondRules(s)) {
				if failure := r.arithmetic(o, a, false); failure != "" {
					r.violate(ctx, "the statement %v, %q, at commit %v: %v", a.id, a.src, k, failure)
				}
				continue
			}
			if want := typeRule(r.t, o, a.src, oracleValues(a.args)); a.answer.message != want {
				r.violate(ctx, "the statement %v, %q, at commit %v gives %q, and the rule for the type of a value %q", a.id, a.src, k, a.answer.message, want)
			}
		}
		if k < len(log) {
			o.fill(r.t)
			r.committing = &log[k]
			for _, note := range log[k].notes {
				of, given := r.noteOf(note)
				o.at(of)
				if of != nil && of.call.Wrong != "" {
					// It is there only by a fault, which its own check reports, and has no value for each parameter.
					continue
				}
				if s, _ := stmt.Check(note); r.stray(o, of, s) {
					own := of
					if of != nil && of.tx != nil {
						// [run.verifyTxs] checks the answer of a statement of a transaction.
						own = nil
					}
					if failure := r.strayed(o, own, s, note, oracleValues(given), false); failure != "" {
						r.violate(ctx, "commit %v, %q: %v", k+1, note, failure)
					}
					continue
				}
				if s, _ := stmt.Check(note); r.judged(s) || r.returnsMore(s) {
					own := of
					if of != nil && of.tx != nil {
						// [run.verifyTxs] checks the answer of a statement of a transaction.
						own = nil
					}
					write := r.judgedWrite
					if r.returnsMore(s) {
						write = r.returningWrite
					}
					if failure := write(o, own, s, note, oracleValues(given), false, "of the log"); failure != "" {
						r.violate(ctx, "commit %v, %q: %v", k+1, note, failure)
					}
					continue
				}
				// The value of an insert of the log has the type of its column, which SQLite would
				// convert or refuse otherwise.
				if s, _ := stmt.Check(note); !r.beyondRules(s) {
					if want := typeRule(r.t, o, note, oracleValues(given)); want != "" {
						r.violate(ctx, "commit %v, %q, stores a value of another type than its column: %v", k+1, note, want)
					}
				}
				if s, _ := stmt.Check(note); s != nil && expressed(s) && !r.beyondRules(s) && len(given) == s.Parameters() {
					// A note of no attempt, or with more parameters than its attempt has arguments, has no
					// arguments to judge its arithmetic by; the check of the IDs above reports it.
					if refusals := arithmeticRefusals(r.t, o, s, oracleValues(given), false); len(refusals) > 0 {
						r.violate(ctx, "commit %v, %q, has arithmetic that the rules of its types refuse: %q", k+1, note, refusals)
					}
					r.event("writes with arithmetic in the log")
				}
				if s, _ := stmt.Check(note); isDefaulted(s) && of != nil && of.tx == nil {
					// An insert of its own in the log, an upsert too, succeeded, or has an unknown outcome
					// and is committed, so no evaluation error of a default was due on the state before it,
					// which SQLite's replay below would not see where SQLite stores NULL or an infinity.
					if _, failure := r.defaulted(o, &attempt{src: of.src, args: of.args}, s.(*stmt.Insert), false); failure != "" {
						r.violate(ctx, "commit %v, %q: %v", k+1, note, failure)
					}
				}
				if s, _ := stmt.Check(note); isUpsert(s) && of != nil && of.tx == nil {
					// An upsert of its own in the log succeeded, or has an unknown outcome and is
					// committed, so no refusal and no evaluation error was due on the state before it. Those
					// of a transaction are judged with their transaction, by [run.verifyTxs].
					if failure := r.upsert(o, &attempt{src: of.src, args: of.args}, s.(*stmt.Insert), false); failure != "" {
						r.violate(ctx, "commit %v, %q: %v", k+1, note, failure)
					}
					r.event("upserts of their own in the log, checked by the rules")
				}
				if of != nil && of.tx == nil && of.state == succeeded {
					if failure := r.rows(o, of, false); failure != "" {
						r.violate(ctx, "commit %v: %v", k+1, failure)
					}
				}
				s, _ := stmt.Check(note)
				listed := s != nil && listedStatement(s)
				var aggSubEmpty, aggSubIndex bool
				if listed && of != nil && of.tx == nil {
					// A statement of the select list of its own in the log succeeded, or has an unknown
					// outcome and is committed, so no refusal and no failure was due on the state before it.
					// Those of a transaction are judged with their transaction, by [run.verifyTxs].
					judged := *of
					judged.answer = answer{}
					var failure string
					if failure, aggSubEmpty, aggSubIndex, _ = r.listedInfo(o, &judged, s, false); failure != "" {
						r.violate(ctx, "commit %v, %q: %v", k+1, note, failure)
					}
					r.event("statements of the select list of their own in the log, checked by the rules")
				}
				src, args := note, oracleValues(given)
				if listed && hasAggregateSubquery(s) {
					src, args = r.aggregateWrite(of, s, src, args)
				} else if !listed {
					var failure string
					if src, args, failure = r.flattened(o, of, note, oracleValues(given), "of the log"); failure != "" {
						r.violate(ctx, "commit %v: %v", k+1, failure)
					}
				}
				ran := r.runWrite(ctx, o, src, args, false, true)
				if ran.err != "" {
					r.violate(ctx, "commit %v, %q, fails in SQLite: %v", k+1, note, ran.err)
				}
				// The count of changes of an update, a delete, or an upsert of its own, which its caller was
				// given.
				changes, _ := o.changes(r.t)
				if a := of; a != nil && a.tx == nil && a.state == succeeded && a.query && !a.partial && hasReturning(a.src) {
					// The rows of RETURNING that the caller of a statement of its own read are those of the
					// change that the log holds, as SQLite gives them on the state before it.
					if failure := returnedAs(a.answer, ran); failure != "" {
						r.violate(ctx, "commit %v, %q: %v", k+1, note, failure)
					} else if a.answer.String() != ran.String() {
						difference := ""
						if returningSpelling(a.answer, ran) {
							difference = "different spelling in RETURNING: "
						}
						r.violate(ctx, "%vcommit %v, %q, gives the rows of RETURNING %v in SQLite, and its caller read %v", difference, k+1, note, ran, a.answer)
					}
					r.event("statements with RETURNING of their own whose rows are compared with the log")
				}
				if a := of; a != nil && a.tx == nil && a.state == succeeded && a.write {
					if s, _ := stmt.Check(a.src); isChange(s) || isUpsert(s) {
						if a.changes != changes {
							r.violate(ctx, "commit %v, %q, changes %v rows in SQLite, and its caller was told %v", k+1, note, changes, a.changes)
						}
						r.event(map[bool]string{false: "updates and deletes of their own whose count of changes is compared with SQLite", true: "upserts of their own whose count of changes is compared with SQLite"}[isUpsert(s)])
						if ran.err == "" && !a.partial && hasAggregateSubquery(s) {
							r.countAggregateSubqueryWrite(a, s, aggSubEmpty, aggSubIndex)
						}
					}
				}
			}
			for _, failure := range commitRows(r.t, o, log[k], defs) {
				detail := ""
				switch notes := log[k].notes; {
				case len(notes) == 1 && computesDefault(r, notes[0], defs):
					detail = "insert computing a default: "
				case slices.ContainsFunc(notes, copiesColumn):
					// One of the statements of the commit.
					detail = "update copying a column: "
				}
				r.violate(ctx, "commit %v: %v%v", k+1, detail, failure)
			}
			r.committing = nil
			// The commit is over: a statement of its own finds a table that it emptied without rows, and no more.
			o.filled = nil
		}
	}
	for _, a := range r.order {
		if a.call.Refusal != "" && r.q.Profile() == stmttest.Params && (a.state == succeeded || a.state == sqliteFailed || a.state == skipped) && stmttest.RefusedForm(a.answer.message) != a.call.Form {
			r.violate(ctx, "the statement %v, %q, whose parameters the rule refuses with %q: the engine gives %v (%q)", a.id, a.src, a.call.Form, a.answer, a.answer.message)
		}
	}
	nothing := r.verifyTxs(ctx, log, index, inLog)
	for _, id := range r.committed {
		// An update, a delete, or an upsert that changed no row changes nothing, and is in the log only if
		// the transaction that ran it changed something else. A rename of a column to the name that it has
		// changes nothing either, which the state that it saw has shown above.
		if inLog[id] == 0 && !nothing[id] && !r.attempts[id].unchanged && (r.attempts[id].tx != nil || !renamesToSame(r.attempts[id].src)) {
			r.violate(ctx, "the committed statement %v, %q, is not in the log", id, r.attempts[id].src)
		}
	}
	r.verifyOverlaps(ctx)

	// A new instance replays the whole log into an empty cache.
	var replayed format.Name
	n := &node{name: "replay", inst: r.world.NewInstance("replay"), path: filepath.Join(r.dir, "replay.db"), lease: time.Minute}
	n.client = r.store.Client("replay", n.inst)
	n.do(ctx, "replay", func(ctx context.Context) {
		if err := r.open(ctx, n); err != nil {
			r.violate(ctx, "open the replay: %v", err)
			return
		}
		defer r.close(ctx, n)
		ctx, cancel := n.inst.WithTimeout(ctx, 10*time.Minute)
		defer cancel()
		d, _ := n.current()
		if err := d.Wait(ctx); err != nil {
			r.violate(ctx, "the replay does not serve: %v", err)
			return
		}
		r.checkSource(ctx, n, "log")
		got, err := coreState(ctx, d)
		if err != nil {
			r.violate(ctx, "the state of the replay: %v", err)
		} else if want := o.state(r.t); got != want {
			r.violate(ctx, "the replay of the log holds\n%v\nand SQLite\n%v", got, want)
		}
		if r.snaps == nil || len(log) == 0 {
			return
		}
		r.snaps.checked = len(r.snaps.taken)
		if replayed, err = r.snaps.write(ctx, d, "the replay"); err != nil {
			r.violate(ctx, "the snapshot of the replay: %v", err)
			return
		}
		r.checkSnapshots(ctx, log, len(log), func() string { return o.state(r.t) })
	})
	r.checkCache(ctx, n.path, "integrity checks after the replay")
	if replayed != (format.Name{}) {
		r.verifySnapshots(ctx, log, o.state(r.t), replayed)
	}
	if indexesAtEnd(log) > 0 {
		r.event("replays of a log with an index")
	}
}

// runWrite runs the text src with the arguments args on the database of o, in a read-only transaction if
// readOnly, and gives SQLite's answer, or for an update of the profile of uniqueness that of s4ql's order of
// rows, as [pair.runUpdate] says.
//
// It counts what the text did to unique sets if counted is set, which it is not for a write that builds a
// state again that another check has built.
func (r *run) runWrite(ctx context.Context, o *oracle, src string, args []any, readOnly, counted bool) answer {
	r.t.Helper()
	if s, _ := stmt.Check(src); r.q.Profile().HasForeignKeys() || r.keyed(s) {
		return r.runKeyed(o, src, args, readOnly, counted)
	}
	if r.q.Profile() != stmttest.Unique {
		return o.run(r.t, src, args...)
	}
	s, _ := stmt.Check(src)
	var want answer
	if u, ok := s.(*stmt.Update); ok {
		// The access of the rules depends on the columns that the text names, and o can have judged another text before.
		o.judged = src
		var failure string
		var byRule bool
		if want, byRule, failure = (&pair{t: r.t, i: &instance{}, o: o, readOnly: readOnly}).runUpdate(u, src, args); failure != "" {
			r.violate(ctx, "%v", failure)
		}
		if byRule && counted {
			r.event("unique: update that the order of its rows decides, " + map[bool]string{true: "which succeeds", false: "which fails"}[want.err == ""])
		}
	} else {
		want = o.run(r.t, src, args...)
	}
	if !counted {
		return want
	}
	changes, _ := o.changes(r.t)
	if what := o.uniqueWrite(r.t, s, want, changes); what != "" {
		r.event("unique: " + what)
	}
	return want
}

// keyed reports whether the foreign keys of the moment can refuse the statement s, in the profiles of foreign
// keys: one that creates or drops a table, adds a column, or drops an index, and an update, whose cascades can
// give another primary key to a row that it has yet to change. In the profile of the columns that are dropped,
// [run.addColumn] judges a column without a key.
func (r *run) keyed(s stmt.Statement) bool {
	if r.q.Profile() == stmttest.DropColumns {
		return keyedSchema(s)
	}
	switch s.(type) {
	case *stmt.CreateTable, *stmt.AddColumn, *stmt.DropTable, *stmt.DropIndex:
		return r.q.Profile().HasForeignKeys()
	case *stmt.Update:
		return r.q.Profile() == stmttest.KeyUpdates
	}
	return false
}

// ordersMoved reports whether a is the refusal of an order of s that names a column twice, where the table tells which: s is a select
// of every column of one table, by the number of one and the name of another. The generator writes these for the table that its
// statements lead to, and those of another caller can have moved its columns since.
func ordersMoved(s stmt.Statement, a answer) bool {
	sel, ok := s.(*stmt.Select)
	return ok && strings.HasPrefix(a.message, "s4ql: not supported: column named twice in ORDER BY (at offset ") && len(sel.Joins) == 0 && !sel.Compound &&
		slices.ContainsFunc(sel.OrderBy, func(c stmt.OrderColumn) bool { return c.Position > 0 }) &&
		slices.ContainsFunc(sel.OrderBy, func(c stmt.OrderColumn) bool { return c.Position == 0 && c.Result == 0 && c.Name.Raw != "" })
}

// orderedTwice checks the refusal of the attempt a of s, of which [ordersMoved] is true, on the database of o, the state that it saw. It
// gives what is wrong, or "".
func (r *run) orderedTwice(o *oracle, a *attempt, s *stmt.Select) string {
	r.t.Helper()
	columns := o.joinTable(r.t, s.Table).Columns
	seen := map[int]bool{}
	for _, c := range s.OrderBy {
		at := c.Position - 1
		if c.Position == 0 {
			at = slices.IndexFunc(columns, func(of stmttest.TableColumn) bool { return stmt.Name{Value: of.Name}.Fold() == c.Name.Fold() })
		}
		if seen[at] {
			r.event("orders that name a column twice since its table changed, checked by the rules")
			return ""
		}
		seen[at] = true
	}
	return fmt.Sprintf("is refused with %q, and its order names no column of %v twice", a.answer.message, columns)
}

// keyRefusal checks the refusal of the attempt a of s, a statement on the schema, against [stmttest.KeyRefusal] on
// the database of o, the state that it saw. It gives what is wrong, or "".
func (r *run) keyRefusal(o *oracle, a *attempt, s stmt.Statement) string {
	r.t.Helper()
	rule, message := stmttest.KeyRefusal(s, keyed{r.t, o})
	if _, ok := s.(*stmt.Update); ok {
		is.Equal(r.t, "", o.run(r.t, "savepoint s4ql_refused").err)
		before, _ := o.changes(r.t)
		k := o.keyed(r.t, s, a.src, oracleValues(a.args), false)
		if rule, message = k.rule, k.refusal; k.moved != "" {
			rule, message = movesFound, k.moved
		}
		is.Equal(r.t, "", o.run(r.t, "rollback to s4ql_refused").err)
		is.Equal(r.t, "", o.run(r.t, "release s4ql_refused").err)
		o.setChanges(r.t, before)
	}
	if rule == "" || a.answer.message != message {
		return fmt.Sprintf("is refused with %q, and the rule of foreign keys gives %q", a.answer.message, message)
	}
	r.event(r.q.Profile().KeyRefusalKind() + "refused: " + rule)
	return ""
}

// runKeyed is [run.runWrite] for the profile of foreign keys: SQLite's answer as [oracle.keyed] gives it, and
// "not supported" for a statement that s4ql refuses by its rules.
func (r *run) runKeyed(o *oracle, src string, args []any, readOnly, counted bool) answer {
	r.t.Helper()
	s, _ := stmt.Check(src)
	k := o.keyed(r.t, s, src, args, readOnly)
	if k.rule != "" {
		return answer{err: "not supported", message: k.refusal}
	}
	if counted && k.kind != "" {
		r.event(r.q.Profile().KeyKind() + k.kind)
		for _, kind := range k.cascades {
			r.event(r.q.Profile().KeyKind() + kind)
		}
	}
	return k.want
}

// verifyTexts checks the statements of each text of several statements outside a transaction in the
// log, whose commit of each statement inLog gives: they are there as running them one after another
// leaves them, each in a commit of its own, in their order, and a statement is there only if every
// statement before it in the text succeeded, so that a crash or a failure between two statements
// leaves the earlier ones alone. [run.verify] checks that each statement that was committed is
// there, and that one that failed or did not run is not. Those of a transaction are in its commit
// object, which it checks as it checks every transaction.
func (r *run) verifyTexts(ctx context.Context, inLog map[uint64]int) {
	for _, text := range r.texts {
		if text.tx != nil {
			continue
		}
		last, of := 0, uint64(0)
		for j, a := range text.attempts {
			at := inLog[a.id]
			if at == 0 {
				continue
			}
			if k := slices.IndexFunc(text.attempts[:j], func(b *attempt) bool { return b.state != succeeded }); k >= 0 {
				r.violate(ctx, "the statement %v of a text of several statements is in commit %v, and the statement %v before it in the text ended as %v", a.id, at, text.attempts[k].id, text.attempts[k].state)
			}
			if at <= last {
				r.violate(ctx, "the statement %v of a text of several statements is in commit %v, and the statement %v before it in the text in commit %v", a.id, at, of, last)
			}
			last, of = at, a.id
		}
	}
}

// verifyTxs checks what each statement of a transaction that spans statements gave. The statements
// of a transaction must all have seen one state, the one that it began from, which must be a state
// of the log that holds every write that was committed before the begin. SQLite then runs the
// log up to that state, under `pragma query_only = 1` for a read-only transaction, and each
// statement of the transaction that succeeded or failed with SQLite's error, in their order, and
// must give what the engine gave: for a write transaction, the state of its beginning and its own
// writes so far; for a read-only one, the state of its beginning, whatever committed meanwhile. A
// statement that failed otherwise, or was refused, did nothing, and is not run; an insert refused for
// the type of its value must be refused so by [typeRule] there, and never in a read-only
// transaction, which refuses the write first, and an upsert is judged by [run.upsert].
//
// A write transaction whose net effect is nothing writes no commit object: one whose writes that
// succeeded are all of tables that were not there when it began and are not there at its end, whose
// writes must not be in the log. One whose rows SQLite has at its end as at its beginning may write
// none either, as one that inserted a row and deleted it. The count of changes of each update,
// delete, and upsert that succeeded must be SQLite's. verifyTxs gives the IDs of the writes of such
// transactions, which are committed and need not be in the log.
func (r *run) verifyTxs(ctx context.Context, log []logCommit, index map[string]int, inLog map[uint64]int) (nothing map[uint64]bool) {
	nothing = map[uint64]bool{}
	for _, tx := range r.txs {
		position := tx.position()
		if position == "" {
			continue
		}
		kind := map[bool]string{false: "write", true: "read-only"}[tx.readOnly]
		var states []string
		for _, a := range tx.stmts {
			if a.position != "" && !slices.Contains(states, a.position) {
				states = append(states, a.position)
			}
		}
		if len(states) > 1 {
			// The statements are still compared with SQLite on the state of the first.
			r.violate(ctx, "the statements of the %v transaction %v saw the states %q", kind, tx.id, states)
		}
		at, ok := index[position]
		if !ok {
			r.violate(ctx, "the transaction %v saw the state %q, which the log does not have", tx.id, position)
			continue
		}
		for _, id := range r.committed[:tx.committed] {
			if inLog[id] > at {
				r.violate(ctx, "the transaction %v saw commit %v, and the statement %v, in commit %v, was committed before it began", tx.id, at, id, inLog[id])
			}
		}
		o := r.newOracle()
		for _, c := range log[:at] {
			for _, note := range c.notes {
				// [run.verify] checks the values of the subqueries of the log on the same states.
				of, given := r.noteOf(note)
				o.at(of)
				if of != nil && of.call.Wrong != "" {
					// As in [run.verify].
					continue
				}
				src, args := note, oracleValues(given)
				if s, _ := stmt.Check(note); r.stray(o, nil, s) {
					_ = r.strayed(o, nil, s, src, args, false)
					continue
				} else if r.returnsMore(s) {
					_ = r.returningWrite(o, nil, s, src, args, false, "of the log before a transaction")
					continue
				} else if r.judged(s) {
					// [run.verify] checks the write on the same state.
					_ = r.judgedWrite(o, nil, s, src, args, false, "of the log before a transaction")
					continue
				} else if s != nil && hasAggregateSubquery(s) {
					src, args = r.aggregateWrite(of, s, src, args)
				} else {
					src, args, _ = r.flattened(o, of, note, args, "")
				}
				r.runWrite(ctx, o, src, args, false, false)
			}
		}
		if tx.readOnly {
			o.run(r.t, "pragma query_only = 1")
		}
		o.fill(r.t)
		before, beforeState := o.tables(r.t), o.state(r.t)
		for _, a := range tx.stmts {
			o.at(a)
			s, _ := stmt.Check(a.src)
			if failure := r.errorPlace(o, a); failure != "" {
				r.violate(ctx, "the statement %v, %q, of the transaction %v (%v), which began at commit %v: %v", a.id, a.src, tx.id, kind, at, failure)
			}
			if s, _ := stmt.Check(a.src); ordersMoved(s, a.answer) {
				if failure := r.orderedTwice(o, a, s.(*stmt.Select)); failure != "" {
					r.violate(ctx, "the statement %v, %q, of the transaction %v (%v), which began at commit %v, %v", a.id, a.src, tx.id, kind, at, failure)
				}
				continue
			}
			if failure, done := r.sums(o, a); done {
				if failure != "" {
					r.violate(ctx, "the statement %v, %q, of the transaction %v (%v), which began at commit %v: %v", a.id, a.src, tx.id, kind, at, failure)
				}
				continue
			}
			if a.answer.err == "not supported" && r.keyed(s) {
				if failure := r.keyRefusal(o, a, s); failure != "" {
					r.violate(ctx, "the statement %v, %q, of the transaction %v (%v), which began at commit %v, %v", a.id, a.src, tx.id, kind, at, failure)
				}
				continue
			}
			if r.modelled(s) {
				if a.position == "" || a.partial || a.state != succeeded && a.state != sqliteFailed && !a.typeRefused && a.answer.err != evaluationError {
					continue
				}
				names := r.modelNames(s)
				if failure := r.model(o, a, s.(*stmt.Select)); failure != "" {
					r.violate(ctx, "the %v %v of the transaction %v (%v), which began at commit %v: %v", names.one, a.id, tx.id, kind, at, failure)
				}
				r.event(names.many + " in a " + kind + " transaction compared with SQLite")
				continue
			}
			if r.stray(o, a, s) {
				if a.position == "" || a.state != succeeded && a.state != sqliteFailed && !a.typeRefused && a.answer.err != evaluationError {
					continue
				}
				if failure := r.strayed(o, a, s, a.src, oracleValues(a.args), tx.readOnly); failure != "" {
					r.violate(ctx, "the statement %v, %q, of the transaction %v (%v), which began at commit %v: %v", a.id, a.src, tx.id, kind, at, failure)
				}
				continue
			}
			if r.returnsMore(s) {
				if a.position == "" || a.state != succeeded && a.state != sqliteFailed && !a.typeRefused && a.answer.err != evaluationError {
					continue
				}
				if failure := r.returningWrite(o, a, s, a.src, oracleValues(a.args), tx.readOnly, "in a "+kind+" transaction"); failure != "" {
					r.violate(ctx, "the write %v, %q, of the transaction %v (%v), which began at commit %v: %v", a.id, a.src, tx.id, kind, at, failure)
				}
				continue
			}
			if r.judged(s) {
				if a.position == "" || a.state != succeeded && a.state != sqliteFailed && !a.typeRefused && a.answer.err != evaluationError {
					continue
				}
				if failure := r.judgedWrite(o, a, s, a.src, oracleValues(a.args), tx.readOnly, "in a "+kind+" transaction"); failure != "" {
					r.violate(ctx, "the write %v, %q, of the transaction %v (%v), which began at commit %v: %v", a.id, a.src, tx.id, kind, at, failure)
				}
				continue
			}
			listed := s != nil && listedStatement(s)
			aggWritePrefix := ""
			if !tx.readOnly {
				if hasAggregateSubquery(s) {
					aggWritePrefix += "aggregate subquery in a write transaction: "
				}
				if sel, ok := s.(*stmt.Select); ok && (sel.HasAggregate() || sel.GroupBy != nil || sel.Having != nil) {
					aggWritePrefix += "aggregate query in a write transaction: "
				}
			}
			if listed && (a.typeRefused || a.answer.err == evaluationError) {
				// A statement of the select list that was refused or failed did nothing, and the
				// transaction goes on with the state before it.
				if failure := r.listed(o, a, s, tx.readOnly); failure != "" {
					r.violate(ctx, "the statement %v, %q, of the transaction %v (%v), which began at commit %v: %v%v", a.id, a.src, tx.id, kind, at, aggWritePrefix, failure)
				}
				r.event("statements of the select list refused or failed in a transaction, checked by the rules")
				continue
			}
			if subqueryRowsOf(a.answer) {
				// It did nothing, and the transaction goes on with the state before it.
				if failure := r.subqueryRows(o, a, tx.readOnly); failure != "" {
					r.violate(ctx, "the statement %v, %q, of the transaction %v (%v), which began at commit %v: %v%v", a.id, a.src, tx.id, kind, at, aggWritePrefix, failure)
				}
				r.event("subqueries in a transaction: subquery that gave ErrSubqueryRows")
				continue
			}
			if a.typeRefused || a.answer.err == evaluationError || a.position != "" && (a.state == succeeded || a.state == sqliteFailed) {
				if failure := r.rows(o, a, tx.readOnly); failure != "" {
					r.violate(ctx, "the statement %v of the transaction %v (%v), which began at commit %v: %v", a.id, tx.id, kind, at, failure)
				}
			}
			if a.typeRefused || a.answer.err == evaluationError {
				// A read-only transaction refuses an insert before it looks at its value, and runs a
				// select. The values that the engine computed must be SQLite's, as for a statement of its
				// own that failed; a refused statement computed none.
				if _, _, failure := r.flattened(o, a, a.src, oracleValues(a.args), "failed in a transaction"); failure != "" {
					r.violate(ctx, "the statement %v of the transaction %v (%v), which began at commit %v: %v", a.id, tx.id, kind, at, failure)
				}
				if s, _ := stmt.Check(a.src); isDefaulted(s) {
					// An insert that computes a default and was refused or failed did nothing, and the
					// transaction goes on with the state before it.
					if decided, failure := r.defaulted(o, a, s.(*stmt.Insert), tx.readOnly); decided {
						if failure != "" {
							r.violate(ctx, "the statement %v, %q, of the transaction %v (%v), which began at commit %v: %v", a.id, a.src, tx.id, kind, at, failure)
						}
						continue
					}
				}
				if s, _ := stmt.Check(a.src); isUpsert(s) {
					// An upsert that was refused or failed did nothing, and the transaction goes on with the
					// state before it.
					if failure := r.upsert(o, a, s.(*stmt.Insert), tx.readOnly); failure != "" {
						r.violate(ctx, "the statement %v, %q, of the transaction %v (%v), which began at commit %v: %v", a.id, a.src, tx.id, kind, at, failure)
					}
					continue
				}
				if s, _ := stmt.Check(a.src); s != nil && (expressed(s) || r.beyondRules(s)) {
					// A statement of arithmetic that was refused or failed did nothing, and the transaction
					// goes on with the state before it.
					if failure := r.arithmetic(o, a, tx.readOnly); failure != "" {
						r.violate(ctx, "the statement %v, %q, of the transaction %v (%v), which began at commit %v: %v", a.id, a.src, tx.id, kind, at, failure)
					}
					r.event("statements with arithmetic refused or failed in a transaction, checked by the rules")
					continue
				}
				want := typeRule(r.t, o, a.src, oracleValues(a.args))
				if tx.readOnly {
					want = readOnlyRule(r.t, o, a.src, oracleValues(a.args))
				}
				if a.answer.message != want {
					r.violate(ctx, "the statement %v, %q, of the transaction %v (%v), which began at commit %v, gives %q, and the rule for the type of a value %q", a.id, a.src, tx.id, kind, at, a.answer.message, want)
				}
				continue
			}
			if a.position == "" || (a.state != succeeded && a.state != sqliteFailed) {
				continue
			}
			var aggSubEmpty, aggSubIndex bool
			if listed {
				var failure string
				var overflow bool
				if failure, aggSubEmpty, aggSubIndex, overflow = r.listedInfo(o, a, s, tx.readOnly); failure != "" {
					r.violate(ctx, "the statement %v, %q, of the transaction %v (%v), which began at commit %v: %v%v", a.id, a.src, tx.id, kind, at, aggWritePrefix, failure)
				}
				// SQLite already failed when the ordered walk finalized sum.
				// Running the outer text could skip the subquery or reorder its rows.
				if overflow {
					continue
				}
			} else if failure := r.dueRefusal(o, a, tx.readOnly); failure != "" {
				r.violate(ctx, "the statement %v, %q, of the transaction %v (%v), which began at commit %v: %v", a.id, a.src, tx.id, kind, at, failure)
			}
			var stateBefore string
			if a.nothing {
				stateBefore = o.state(r.t)
			}
			src, args := a.src, oracleValues(a.args)
			if listed && hasAggregateSubquery(s) {
				src, args = r.aggregateWrite(a, s, src, args)
			} else if !listed {
				var failure string
				if src, args, failure = r.flattened(o, a, a.src, oracleValues(a.args), "in a transaction"); failure != "" {
					r.violate(ctx, "the statement %v of the transaction %v (%v), which began at commit %v: %v", a.id, tx.id, kind, at, failure)
				}
			}
			want := r.runWrite(ctx, o, src, args, tx.readOnly, true)
			changes, _ := o.changes(r.t)
			if a.nothing {
				if after := o.state(r.t); want.err == "" && after != stateBefore {
					r.violate(ctx, "the statement %v, %q, of the transaction %v (%v), which began at commit %v, does nothing, and changes SQLite's database from\n%v\nto\n%v", a.id, a.src, tx.id, kind, at, stateBefore, after)
				}
				r.event("statements that do nothing in a transaction, compared with SQLite")
			}
			if a.partial {
				continue
			}
			if !a.query {
				want.columns, want.rows = "", nil
			}
			if failure := returnedAs(a.answer, want); hasReturning(a.src) && a.query && a.state == succeeded && failure != "" {
				r.violate(ctx, "the statement %v, %q, of the transaction %v (%v), which began at commit %v: %v", a.id, a.src, tx.id, kind, at, failure)
			} else if got := a.answer.String(); (!listed || a.write || a.state != succeeded) && differs(r.t, o, a, src, args, want) {
				if aggWritePrefix != "" {
					r.violate(ctx, "the statement %v, %q, of the transaction %v (%v), which began at commit %v: %vgives %v, and in SQLite %v", a.id, a.src, tx.id, kind, at, aggWritePrefix, got, want)
				} else {
					r.violate(ctx, "the statement %v, %q, of the transaction %v (%v), which began at commit %v, gives %v, and in SQLite %v", a.id, a.src, tx.id, kind, at, got, want)
				}
			}
			if a.query && a.state == succeeded && hasReturning(a.src) {
				r.event("statements with RETURNING in a transaction whose rows are compared with SQLite")
			}
			if s, _ := stmt.Check(a.src); a.state == succeeded && (isChange(s) || isUpsert(s)) {
				if want.err == "" && a.changes != changes {
					r.violate(ctx, "the statement %v, %q, of the transaction %v (%v), which began at commit %v: %vchanges %v rows in SQLite, and its caller was told %v", a.id, a.src, tx.id, kind, at, aggWritePrefix, changes, a.changes)
				}
				r.event(map[bool]string{false: "updates and deletes in a transaction whose count of changes is compared with SQLite", true: "upserts in a transaction whose count of changes is compared with SQLite"}[isUpsert(s)])
				if want.err == "" && hasAggregateSubquery(s) {
					r.countAggregateSubqueryWrite(a, s, aggSubEmpty, aggSubIndex)
				}
			}
			r.countWhere(a, "in a transaction")
		}
		after := o.tables(r.t)
		afterState := o.state(r.t)
		o.close()
		writes := tx.writes()
		if tx.readOnly || len(writes) == 0 {
			continue
		}
		// A transaction whose writes that succeeded are all of tables that were not there when it began
		// and are not there at its end writes no commit object. One whose rows SQLite has as they were
		// when it began may write none either: the core commits nothing for a key whose row was not
		// there before and is not there after, as for a row that the transaction inserted and deleted,
		// and commits the row of a key that it wrote, also with the values that it had.
		ofTables := !slices.ContainsFunc(writes, func(a *attempt) bool {
			// A drop index names no table, and is of a table that is there.
			if s, _ := stmt.Check(a.src); s != nil {
				if _, ok := s.(*stmt.DropIndex); ok {
					return true
				}
				if s, ok := s.(*stmt.RenameTable); ok && (before[s.New.Fold()] || after[s.New.Fold()]) {
					return true
				}
			}
			name := tableOf(a.src)
			return before[name] || after[name]
		})
		if !ofTables && afterState != beforeState {
			continue
		}
		for _, a := range writes {
			nothing[a.id] = true
			if ofTables && inLog[a.id] > 0 {
				r.violate(ctx, "the statement %v of the transaction %v, whose net effect is nothing, is in commit %v", a.id, tx.id, inLog[a.id])
			}
		}
	}
	return nothing
}

// arithmetic checks the attempt a of a statement with arithmetic, which s4ql refused for its types or
// which failed with an evaluation error, on the database of o, the state that it saw, in a read-only
// transaction if readOnly, against s4ql's rules for arithmetic: a refusal must be one of
// [arithmeticRefusals], and an evaluation error must be justified by SQLite's own result of its
// operator, as [stmttest.Justify] says, with the values that the engine computed for its
// subqueries, and never of an update or a delete in a read-only transaction, which computes nothing.
// It gives what is wrong, or "".
func (r *run) arithmetic(o *oracle, a *attempt, readOnly bool) string {
	s, _ := stmt.Check(a.src)
	args := oracleValues(a.args)
	if s == nil || len(args) != s.Parameters() {
		return fmt.Sprintf("gives %q, and has another number of arguments than parameters", a.answer.message)
	}
	if r.beyondRules(s) {
		if a.answer.err == "not supported" {
			return fmt.Sprintf("is refused with %q", a.answer.message)
		}
		if _, isSelect := s.(*stmt.Select); readOnly && !isSelect {
			return fmt.Sprintf("gives %q in a read-only transaction, which computes nothing for a write", a.answer.message)
		}
		p := &pair{t: r.t, o: o}
		if why := stmttest.RowFailure(s, args, a.answer.eval, p.finds); why != "" {
			return fmt.Sprintf("gives %q, which is %v", a.answer.message, why)
		}
		return ""
	}
	if err := o.prepare(r.t, a.src); err != nil {
		// An update or a delete with two subqueries of `*` of more than one column, which SQLite does not
		// prepare, is refused by the rule of [subqueryRule], whatever arithmetic it has.
		if want := subqueryRule(r.t, o, a.src, s, args, readOnly); want != "" && a.answer.message == want {
			return ""
		}
		return fmt.Sprintf("gives %q, and SQLite gives %v", a.answer.message, sqliteText(r.t, err))
	}
	refusals := arithmeticRefusals(r.t, o, s, args, readOnly)
	if a.answer.err != evaluationError {
		if !slices.Contains(refusals, a.answer.message) {
			return fmt.Sprintf("gives %q, and the rules of the types of arithmetic %q", a.answer.message, refusals)
		}
		r.event("statements with arithmetic refused by the rules of its types")
		return ""
	}
	if len(refusals) > 0 {
		// A refusal comes before anything is computed.
		return fmt.Sprintf("gives %q, and the rules of the types of arithmetic refuse it first with one of %q", a.answer.message, refusals)
	}
	ee := a.answer.eval
	if ee == nil {
		return fmt.Sprintf("gives %q, which is no evaluation error of the evaluator", a.answer.message)
	}
	if _, isSelect := s.(*stmt.Select); readOnly && !isSelect {
		return fmt.Sprintf("gives %q in a read-only transaction, which computes nothing for a write", a.answer.message)
	}
	var computed []stmt.Term
	for _, v := range r.computed(a) {
		computed = append(computed, valueTerm(v))
	}
	rows := func(src string, args []any) bool {
		got := o.run(r.t, src, args...)
		if got.err != "" {
			r.t.Fatalf("%q: SQLite gives %v", src, got.err)
		}
		return len(got.rows) > 0
	}
	if why := stmttest.Justify(s, args, ee.Kind, ee.Op, ee.Span.Start, computed, rows); why != "" {
		return fmt.Sprintf("gives %q, which %v", a.answer.message, why)
	}
	r.event("evaluation errors that SQLite's result of their operator justifies")
	return ""
}

// subqueryRows checks the attempt a, whose engine gave [engine.ErrSubqueryRows], on the database of
// o, the state that it saw, in a read-only transaction if readOnly, against the rule of a subquery
// used as a value: the error must be at the first subquery, in the order of the conditions, that
// finds two rows or more after its LIMIT on that state, as [subqueryCall.rowsError] says, where
// SQLite gives the value of the first of them; and no rule of a refusal may give anything, since
// every refusal comes before the engine computes a subquery: neither [subqueryRule], also of the SET
// of an update, nor, for a statement with arithmetic, any of [arithmeticRefusals]. An update or a
// delete in a read-only transaction computes nothing, so it never has the error. It gives what is
// wrong, or "".
func (r *run) subqueryRows(o *oracle, a *attempt, readOnly bool) string {
	s, _ := stmt.Check(a.src)
	args := oracleValues(a.args)
	if s == nil || !subqueried(s) || len(args) != s.Parameters() {
		return fmt.Sprintf("gives %q, and has no subquery, or another number of arguments than parameters", a.answer.message)
	}
	if _, isSelect := s.(*stmt.Select); readOnly && !isSelect {
		return fmt.Sprintf("gives %q in a read-only transaction, which computes nothing for a write", a.answer.message)
	}
	if err := o.prepare(r.t, a.src); err != nil {
		return fmt.Sprintf("gives %q, and SQLite gives %v", a.answer.message, sqliteText(r.t, err))
	}
	if expressed(s) {
		if refusals := arithmeticRefusals(r.t, o, s, args, readOnly); len(refusals) > 0 {
			return fmt.Sprintf("gives %q, and the rules of the types of arithmetic refuse it first with one of %q", a.answer.message, refusals)
		}
	} else if rule := subqueryRule(r.t, o, a.src, s, args, readOnly); rule != "" {
		return fmt.Sprintf("gives %q, and the rule for the type of a value %q comes first", a.answer.message, rule)
	}
	if why := newSubqueryCall(r.t, o, a.src, s, args).rowsError(a.answer.eval.Span.Start); why != "" {
		return fmt.Sprintf("gives %q, which %v", a.answer.message, why)
	}
	return ""
}

// beyondRules reports whether s, of the profile of JSON, has a condition between values, or an OR or a LIKE,
// which the rules of the types and of arithmetic do not hold. Its generator draws none that s4ql refuses.
// [stmttest.RowFailure] judges an evaluation error of one, but for an upsert, for which only [judgeJSON] does.
func (r *run) beyondRules(s stmt.Statement) bool {
	return r.q != nil && r.q.Profile() == stmttest.JSON && s != nil && (testsValue(s) || stmttest.FormOf(s) != "")
}

// dueRefusal checks the attempt a, which succeeded or failed with SQLite's error, on the database
// of o, the state that it saw, in a read-only transaction if readOnly, against the refusals that
// s4ql's rules require before any row is read or written: [typeRule] (or [readOnlyRule] in a
// read-only transaction), for a statement with arithmetic [wideRule] and [arithmeticRefusals], and
// for an upsert the rules of [run.upsert]. It gives what is wrong, or "".
func (r *run) dueRefusal(o *oracle, a *attempt, readOnly bool) string {
	r.t.Helper()
	s, _ := stmt.Check(a.src)
	args := oracleValues(a.args)
	if s == nil || len(args) != s.Parameters() || r.beyondRules(s) {
		return ""
	}
	if isDefaulted(s) {
		if decided, failure := r.defaulted(o, a, s.(*stmt.Insert), readOnly); decided {
			return failure
		}
	}
	if insert, ok := s.(*stmt.Insert); ok && insert.Conflict.Present() {
		return r.upsert(o, a, insert, readOnly)
	}
	if expressed(s) {
		if err := o.prepare(r.t, a.src); err != nil {
			if want := wideRule(r.t, o, s, err); want != "" {
				return fmt.Sprintf("gives %v, and the rule for the type of a value %q comes first", a.answer, want)
			}
			return ""
		}
		if refusals := arithmeticRefusals(r.t, o, s, args, readOnly); len(refusals) > 0 {
			return fmt.Sprintf("gives %v, and the rules of the types of arithmetic refuse it first with one of %q", a.answer, refusals)
		}
		return ""
	}
	var want string
	if readOnly {
		want = readOnlyRule(r.t, o, a.src, args)
	} else {
		want = typeRule(r.t, o, a.src, args)
	}
	if want != "" {
		return fmt.Sprintf("gives %v, and the rule for the type of a value %q comes first", a.answer, want)
	}
	return ""
}

// isDefaulted reports whether s is an insert, also an upsert, which may compute a default.
func isDefaulted(s stmt.Statement) bool {
	_, ok := s.(*stmt.Insert)
	return ok
}

// defaulted checks the attempt a of the insert s on the database of o, the state that it saw, in a
// read-only transaction if readOnly, by s4ql's rule of an insert that computes a default, as
// [pair.checkDefault] judges a call of the differential test, and reports whether the rule decides
// the attempt: a refusal of a type of such an insert, an evaluation error of the first default that
// fails, and no error of a default where none fails. Where it does not decide, the other rules of an
// insert or an upsert judge the attempt. It gives what is wrong, or "".
func (r *run) defaulted(o *oracle, a *attempt, s *stmt.Insert, readOnly bool) (bool, string) {
	r.t.Helper()
	// An empty instance has no length limit of its own, as the engines of the simulation.
	p := &pair{t: r.t, i: &instance{}, o: o, readOnly: readOnly}
	excuse, failure := p.checkDefault(stmttest.Call{Src: a.src}, s, oracleValues(a.args), a.answer)
	if excuse != "" && failure == "" {
		r.event("inserts that compute a default judged by the rules")
	}
	return excuse != "", failure
}

// upsert checks the attempt a of the upsert s on the database of o, the state that it saw, in a
// read-only transaction if readOnly, by s4ql's rules for an upsert, as [pair.checkUpsert] judges a
// call of the differential test: a refusal must be one of [stmttest.UpsertRefusals], an evaluation
// error must be one that the rules compute first or that SQLite's result of its operator justifies,
// and an upsert that succeeded, or failed with SQLite's error, was due neither. A refusal or an
// evaluation error of a text that SQLite does not prepare is wrong, since SQLite's errors of the
// names come first, and so is an upsert that succeeded in a read-only transaction. It gives what is
// wrong, or "".
func (r *run) upsert(o *oracle, a *attempt, s *stmt.Insert, readOnly bool) string {
	r.t.Helper()
	args := oracleValues(a.args)
	if a.answer.err == "not supported" || a.answer.err == evaluationError {
		if len(args) != s.Parameters() {
			return fmt.Sprintf("gives %q, and has another number of arguments than parameters", a.answer.message)
		}
		if err := o.prepare(r.t, a.src); err != nil {
			return fmt.Sprintf("gives %q, and SQLite gives %v", a.answer.message, sqliteText(r.t, err))
		}
	}
	if readOnly && a.answer.err == "" {
		return "succeeds in a read-only transaction, where SQLite refuses the write"
	}
	if r.beyondRules(s) {
		if a.answer.err == "not supported" {
			return fmt.Sprintf("is refused with %q", a.answer.message)
		}
		return ""
	}
	// An empty instance has no length limit of its own, as the engines of the simulation.
	p := &pair{t: r.t, i: &instance{}, o: o, readOnly: readOnly}
	excuse, failure := p.checkUpsert(stmttest.Call{Src: a.src}, s, args, a.answer)
	if excuse != "" && failure == "" {
		r.event("upserts judged by the rules: " + excuse)
	}
	return failure
}

// listed checks the attempt a of the statement s, which [listedStatement] reports, a select with a
// value or an alias in its select list, or a select, an update, or a delete with EXISTS, on the
// database of o, the state that it saw, in a read-only transaction if readOnly, by s4ql's rules, as
// [pair.checkListed] judges a call of the differential test, with the engine that ran it, by its path:
//
//   - A refusal or an evaluation error of a text that SQLite does not prepare is wrong, since
//     SQLite's errors come first, but for s4ql's deliberate prepare-time refusals (a name in WHERE
//     before SQLite's `string or blob too big` of a result-column name or `misuse of aggregate: ...`),
//     and a select may not succeed. Another answer to such a text is compared with SQLite's error by its
//     caller.
//   - Where the rules refuse it, as [stmttest.ArithmeticRefusals] and [stmttest.SelectListRefusals]
//     say, the engine must refuse it with one of their refusals, and where they do not, it must not. A
//     refusal comes before anything is computed, so a refused statement has no values of subqueries.
//   - A write in a read-only transaction gives SQLite's error, which its caller compares, and nothing
//     else.
//   - Otherwise the answer must be what [pair.listedOutcome] says: the expressions without a column,
//     then the subqueries in the order of the text, with the values that the engine computed for its
//     scalar ones, and then, for a select read to its end or failed, its rows and columns in the order
//     of its access, and for an update or a delete the first failure of its walk.
//
// A write that succeeded, or failed with SQLite's error, is compared with SQLite by its caller. It
// gives what is wrong, or "".
func (r *run) listed(o *oracle, a *attempt, s stmt.Statement, readOnly bool) string {
	failure, _, _, _ := r.listedInfo(o, a, s, readOnly)
	return failure
}

func (r *run) listedInfo(o *oracle, a *attempt, s stmt.Statement, readOnly bool) (string, bool, bool, bool) {
	r.t.Helper()
	o.judged = a.src
	args := oracleValues(a.args)
	refusedOrFailed := a.answer.err == "not supported" || a.answer.err == evaluationError
	if len(args) != s.Parameters() {
		// [checkArguments] judges the call when it ends.
		if refusedOrFailed {
			return fmt.Sprintf("gives %q, and has another number of arguments than parameters", a.answer.message), false, false, false
		}
		return "", false, false, false
	}
	r.mu.Lock()
	e := r.engines[fmt.Sprint(a.node, "/", a.gen)]
	r.mu.Unlock()
	if e == nil {
		r.t.Fatalf("the statement %v, %q, ran on no engine of the run", a.id, a.src)
	}
	y := tally{}
	wrote := a.tx != nil && !a.tx.readOnly && txChangedRowsBefore(a.tx, a)
	p := &pair{t: r.t, i: &instance{e: e}, o: o, readOnly: readOnly, inTx: a.tx != nil, wrote: wrote, y: y}
	defer func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		for kind, n := range y {
			name := strings.TrimPrefix(kind, "reached: ")
			switch {
			case strings.HasPrefix(name, "aggregates: "), strings.HasPrefix(name, "groups: "), strings.HasPrefix(name, "names: "):
				r.events[name] += n
			case strings.HasPrefix(name, "count(*): ok, "):
				// Recorded below as "count(*) selects: ..." to match existing TestSimulation kinds.
			default:
				r.events["statements of the select list judged by the rules, "+name] += n
			}
		}
	}()
	c := stmttest.Call{Src: a.src, Args: args, Query: a.query, Names: a.call.Names}
	if a.answer.err == "not supported" && len(r.computed(a)) > 0 {
		return fmt.Sprintf("the engine computed %v subqueries of the statement, which it refused, where a refusal comes before anything is computed", len(r.computed(a))), false, false, false
	}
	if se := o.prepare(r.t, a.src); se != nil {
		if kind := stmttest.NameErrorKind(a.src, se.Message, se.Offset); kind != "" && c.Names {
			y["reached: names: "+kind]++
		}
		if a.state == succeeded && !a.write {
			// The caller compares no select of the select list that succeeded with SQLite.
			return fmt.Sprintf("succeeds, and SQLite gives %v", sqliteText(r.t, se)), false, false, false
		}
		if refusals := prepareRefusals(r.t, o, s, args, readOnly, se.Message); len(refusals) > 0 {
			if a.answer.err != "not supported" || !slices.Contains(refusals, a.answer.message) {
				return fmt.Sprintf("gives %v (%q), and the rules %q", a.answer, a.answer.message, refusals), false, false, false
			}
			if se.Message == "string or blob too big" {
				y["reached: refused by a name before SQLite's error of a long name"]++
			} else if strings.Contains(a.answer.message, ": competing subquery errors in WHERE") {
				y["reached: refused for competing subquery errors in WHERE"]++
				y["reached: aggregates: refused for competing subquery errors in WHERE"]++
			} else {
				y["reached: refused before SQLite's aggregate misuse error"]++
			}
			return "", false, false, false
		}
		if !refusedOrFailed {
			return "", false, false, false
		}
		return fmt.Sprintf("gives %q, and SQLite gives %v", a.answer.message, sqliteText(r.t, se)), false, false, false
	}
	refusals := slices.Concat(arithmeticRefusals(r.t, o, s, args, readOnly), listedRefusals(r.t, o, s, args))
	if sel, ok := s.(*stmt.Select); ok && sel.HasTable() {
		// Only the table tells what a term after a * stands for, and that t.g and g are one column.
		_, columns := o.tableOf(r.t, sel)
		if rule := stmttest.TwiceRule(columns, sel); rule != "" {
			refusals = append(refusals, rule)
		}
	}
	if len(refusals) > 0 || a.answer.err == "not supported" {
		if a.answer.err != "not supported" || !slices.Contains(refusals, a.answer.message) {
			return fmt.Sprintf("gives %v (%q), and the rules %q", a.answer, a.answer.message, refusals), false, false, false
		}
		y["reached: refused by the rules"]++
		return "", false, false, false
	}
	if a.partial && (!a.write || !hasAggregateSubquery(s)) {
		// Unread results need no row comparison. A write still needs its
		// aggregate scalars checked before replay uses them.
		return "", false, false, false
	}
	if _, isSelect := s.(*stmt.Select); readOnly && !isSelect {
		if a.answer.err == "" || refusedOrFailed {
			return fmt.Sprintf("gives %v (%q) in a read-only transaction, where SQLite refuses the write", a.answer, a.answer.message), false, false, false
		}
		return "", false, false, false
	}
	if why := p.listedOutcome(c, s, args, a.answer, r.computed(a), false); why != "" {
		return fmt.Sprintf("with the arguments %#v, on an engine that reads by %v, gives %v (%q), and %v", args, r.way(a), a.answer, a.answer.message, why), false, false, false
	}
	if sel, ok := s.(*stmt.Select); ok && len(sel.GroupBy) == 0 && sel.HasAggregate() && a.state == succeeded && a.query && len(a.answer.rows) == 1 {
		if _, hasCountStar, _, _, _ := stmttest.AggregateCalls(sel.Results); hasCountStar {
			table, _ := o.columns(r.t, sel.Table.Value)
			if totalAns := o.unlimited(r.t, "select count(*) from "+stmttest.Quote(table)); totalAns.err == "" && len(totalAns.rows) == 1 {
				if total, err := strconv.ParseInt(totalAns.rows[0], 10, 64); err == nil {
					r.event("count(*) selects: " + stmttest.AggregateCountBucket(p.aggMatched, total, sel.Where != nil))
				}
			}
		}
		if a.answer.access != nil {
			r.event("count(*) selects by " + stmttest.AggregateAccessKind(accessOf(*a.answer.access)))
		}
		if a.tx != nil {
			if a.tx.readOnly {
				r.event("count(*) selects in a read-only transaction")
			} else if wrote {
				r.event("count(*) selects in a write transaction after its own writes")
			}
		}
	}
	return "", p.aggSubEmpty, p.aggSubIndex, p.aggOverflow
}

// countAggregateSubqueryWrite records coverage events for a compared UPDATE or DELETE with an
// aggregate scalar subquery, after its changes and any RETURNING rows were compared with SQLite.
func (r *run) countAggregateSubqueryWrite(a *attempt, s stmt.Statement, empty, usedIndex bool) {
	switch s.(type) {
	case *stmt.Update:
		r.event("aggregates: subquery in UPDATE")
	case *stmt.Delete:
		r.event("aggregates: subquery in DELETE")
	default:
		return
	}
	if !empty {
		stmttest.GroupScalarKinds(s, false, a.tx != nil && !a.tx.readOnly && txChangedRowsBefore(a.tx, a), r.event)
	}
	for _, k := range stmttest.NumericSubqueryKinds(s, a.tx != nil && !a.tx.readOnly && txChangedRowsBefore(a.tx, a)) {
		r.event(k)
	}
	if empty {
		r.event("aggregates: subquery with empty inner result")
	}
	if usedIndex {
		r.event("aggregates: subquery with index used by outer access")
	}
	if a.tx != nil && !a.tx.readOnly && txChangedRowsBefore(a.tx, a) {
		r.event("aggregates: subquery in a write transaction after its own writes")
	}
}

// txChangedRowsBefore reports whether an earlier statement in tx succeeded and changed at least one
// row (excluding DDL, no-op IF [NOT] EXISTS, and zero-row updates, deletes, and upserts).
func txChangedRowsBefore(tx *txRecord, a *attempt) bool {
	for _, prev := range tx.stmts {
		if prev == a {
			return false
		}
		if prev.state != succeeded || prev.nothing || prev.unchanged {
			continue
		}
		if changesRows(prev.src) {
			return true
		}
	}
	return false
}

// modelled reports whether s is a join of a profile whose joins have a model, a select of the profile of joins
// that [ordersStar] knows, a select with an OR or a LIKE of the profiles of OR and LIKE, a SELECT DISTINCT of the profile of
// DISTINCT, a count(distinct x) of its own or a SELECT DISTINCT beside those, a select over a body or a join
// of that of common table expressions, a join of a body of the profile of those, a select with a window function of its own or a SELECT DISTINCT beside
// those, any select of that of the orders by unique sets, a join or a select with a condition between values of that of the time, or a select of a table of
// those of keys of several columns, of uniqueness, of lookups by IN, of correlated subqueries, of parameters, and, without groups, of the order, or any select of that of the
// schema, which [run.model] judges.
func (r *run) modelled(s stmt.Statement) bool {
	sel, ok := s.(*stmt.Select)
	switch r.q.Profile() {
	case stmttest.Joins:
		return ok && (sel.Joins != nil || ordersStar(s))
	case stmttest.Joins3, stmttest.Conditional, stmttest.TextFns:
		return ok && sel.Joins != nil
	case stmttest.Or, stmttest.Like, stmttest.InSubquery:
		return ok && (sel.Distinct || sel.Joins != nil || stmttest.FormOf(sel) != "")
	case stmttest.Distinct:
		return ok && sel.Distinct
	case stmttest.CountDistinct:
		// A SELECT DISTINCT follows its refusals.
		return countsDistinct(s) || distincts(s)
	case stmttest.Windows:
		return hasWindow(s) || bodies(s)
	case stmttest.UniqueOrder, stmttest.LimitText:
		return ok
	case stmttest.Time:
		return ok && (joins(s) || testsValue(s))
	case stmttest.JSON:
		// The rules of the select list judge the others, and require an error where one is due.
		return ok && (joins(s) || sel.Body != nil || sel.Distinct || hasWindow(s) || len(sel.GroupBy) > 0 || testsValue(s) || stmttest.FormOf(sel) != "")
	case stmttest.Keys, stmttest.Unique, stmttest.CorrelatedSubqueries, stmttest.ForeignKeys, stmttest.InLookups, stmttest.Accesses, stmttest.Params, stmttest.AlterRename, stmttest.KeyUpdates:
		return ok && (sel.HasTable() || sel.Body != nil)
	case stmttest.CTE, stmttest.BodyAnswers:
		return ok && (sel.Body != nil || joins(s))
	case stmttest.Schema:
		return ok
	case stmttest.Forward:
		return ok && sel.HasTable()
	case stmttest.Union:
		// A SELECT DISTINCT with IN and an OR follow its refusals.
		return ok && (sel.Body != nil || sel.Distinct || stmttest.FormOf(sel) != "")
	case stmttest.BodyJoins:
		return joinsBodies(s)
	case stmttest.Ordered:
		return ok && sel.HasTable() && sel.GroupBy == nil
	}
	return false
}

// filterChange reports whether s is an update or a delete with an OR, a LIKE, or IN of a subquery, of the profiles of
// those or of that of the orders by unique sets, or one with a subquery of that of correlated ones or of the schema, or either of that of parameters, or either of that of the order, which
// [run.filterWrite] judges.
func (r *run) filterChange(s stmt.Statement) bool {
	switch r.q.Profile() {
	case stmttest.CorrelatedSubqueries, stmttest.Schema:
		return isChange(s) && s != nil && len(subqueriesIn(s)) > 0
	case stmttest.Params:
		return isChange(s) && s != nil && (stmttest.FormOf(s) != "" || len(subqueriesIn(s)) > 0)
	}
	if r.q.Profile() == stmttest.Ordered {
		return isChange(s) && s != nil && (len(subqueriesIn(s)) > 0 || stmttest.FormOf(s) != "")
	}
	return isChange(s) && (filtersOf(r.q.Profile()) != "" && stmttest.FormOf(s) != "" || (r.q.Profile() == stmttest.UniqueOrder || r.q.Profile() == stmttest.LimitText) && stmttest.HasSet(s))
}

// judged reports whether [run.judgedWrite] judges the write s: an update or a delete with an OR or a LIKE of the
// profile of either, an insert with expressions in VALUES or of the rows of a select, or an ALTER TABLE ADD COLUMN or DROP COLUMN or RENAME.
func (r *run) judged(s stmt.Statement) bool {
	if _, _, _, ok := renames(s); ok {
		return true
	}
	if _, ok := s.(*stmt.DropColumn); ok {
		return true
	}
	if _, ok := s.(*stmt.AddColumn); ok {
		// [run.runKeyed] judges the others.
		return !r.keyed(s)
	}
	return r.filterChange(s) || stmttest.HasValueExpressions(s) || insertsSelect(s)
}

// judgedWrite is [run.filterWrite] for the write s, one of [run.judged].
func (r *run) judgedWrite(o *oracle, a *attempt, s stmt.Statement, src string, args []any, readOnly bool, where string) string {
	if insert, ok := s.(*stmt.Insert); ok && insert.Select != nil {
		return r.insertSelect(o, a, insert, src, args, readOnly, where)
	} else if ok {
		return r.insertValues(o, a, insert, src, args, readOnly, where)
	}
	if add, ok := s.(*stmt.AddColumn); ok {
		return r.addColumn(o, a, add, src, readOnly, where)
	}
	if drop, ok := s.(*stmt.DropColumn); ok {
		return r.dropColumn(o, a, drop, src, readOnly, where)
	}
	if _, _, _, ok := renames(s); ok {
		return r.rename(o, a, s, src, readOnly, where)
	}
	return r.filterWrite(o, a, s, src, args, readOnly, where)
}

// errorPlace checks the offset of the error of the attempt a, of a sequence of [stmttest.InsertErrors], against
// that of SQLite on the database of o, the state that the attempt saw: two names in one text can give one
// message. It gives what is wrong, or "".
func (r *run) errorPlace(o *oracle, a *attempt) string {
	r.t.Helper()
	if r.q.Profile() != stmttest.InsertErrors || a.state != sqliteFailed || a.position == "" {
		return ""
	}
	if se := o.prepare(r.t, a.src); se != nil && a.answer.offset != se.Offset {
		return fmt.Sprintf("the engine gives %v at the offset %v, and SQLite %v at %v", a.answer, a.answer.offset, se.Message, se.Offset)
	}
	return ""
}

// insertValues is [run.filterWrite] for the insert s with expressions in VALUES, as [pair.checkInsertValues]
// judges one, but for the draws of random bytes, which the statements of an engine share.
func (r *run) insertValues(o *oracle, a *attempt, s *stmt.Insert, src string, args []any, readOnly bool, where string) string {
	r.t.Helper()
	known := a != nil && (a.state == succeeded || a.state == sqliteFailed || a.typeRefused || a.answer.err == evaluationError)
	if err := o.prepare(r.t, src); err != nil || readOnly {
		if want := o.run(r.t, src, args...); !known || a.answer.err != want.err {
			return fmt.Sprintf("the engine does not give the error of SQLite, %v", want)
		}
		return ""
	}
	count := func(string) {}
	if r.q.Profile() == stmttest.ValuesExprs {
		count = func(kind string) { r.event("values: " + kind) }
	}
	plan, err := valuesPlan(r.t, o, src, s, args, 0)
	if errors.Is(err, stmttest.ErrNotHeld) {
		count("not held by the model")
		if want := o.run(r.t, src, args...); want.err != "" && !known || known && a.answer.err != want.err {
			return fmt.Sprintf("the engine does not give the error of SQLite, %v", want)
		}
		return ""
	}
	if err != nil {
		return fmt.Sprintf("the model of the values: %v", err)
	}
	if known {
		r.mu.Lock()
		got, event := a.answer, a.event
		r.mu.Unlock()
		var changes *int64
		if got.err == "" && !a.partial {
			changes = new(a.changes)
		}
		if failure := plan.Judge(valuesAnswer(got, a.query && !a.partial, changes, event)); failure != "" {
			return failure
		}
	} else if !plan.Succeeds() {
		return fmt.Sprintf("the insert is in the log, and by the rules it fails: %+v", *plan)
	}
	plan.Kinds(count)
	count("insert " + where)
	if !plan.Succeeds() {
		return ""
	}
	if want := o.run(r.t, src, args...); want.err != "" {
		return fmt.Sprintf("the engine inserts, and SQLite gives %v", want)
	}
	return ""
}

// forced gives the access that the engine of the attempt a, which can be nil, is forced to, or nil.
func (r *run) forced(a *attempt) *stmttest.Access {
	if a == nil {
		return nil
	}
	switch way := r.way(a); {
	case way == "every row":
		return &stmttest.Access{Full: true}
	case strings.HasPrefix(way, "index "):
		return &stmttest.Access{Index: strings.TrimPrefix(way, "index ")}
	}
	return nil
}

// filterWrite runs the update or the delete s of the text src, which has an OR or a LIKE, with the arguments args on
// the database of o, the state that it saw, in a read-only transaction if readOnly, and checks what the
// engine gave for its attempt a, as [pair.checkFilterWrite] does: where names the attempt for the events. An
// attempt that is nil, or whose outcome is unknown, is one of the log, which succeeded. A write that
// failed changes nothing in SQLite either. It gives what is wrong, or "".
func (r *run) filterWrite(o *oracle, a *attempt, s stmt.Statement, src string, args []any, readOnly bool, where string) string {
	r.t.Helper()
	o.judged = src
	prefix := r.modelNames(s).prefix
	if r.q.Profile() == stmttest.InSubquery {
		// Its statements have an OR too.
		prefix = stmttest.FormOf(s)
	}
	known := a != nil && (a.state == succeeded || a.state == sqliteFailed || a.typeRefused || a.answer.err == evaluationError)
	// The refusal of a subquery of IN comes before the error of a write in a read-only transaction.
	correlated := r.q.Profile() == stmttest.CorrelatedSubqueries
	refused := known && a.answer.err == "not supported" && (stmttest.HasSet(s) || correlated)
	if known && a.answer.err == "not supported" && r.q.Profile() == stmttest.Params {
		return judgeRefusal(stmttest.Call{Src: src, Args: args, Mistyped: a.call.Mistyped}, a.answer.message)
	}
	if err := o.prepare(r.t, src); err != nil || readOnly && !refused {
		if want := o.run(r.t, src, args...); !known || a.answer.err != want.err {
			return fmt.Sprintf("the engine does not give the error of SQLite, %v", want)
		}
		return ""
	}
	if refused && correlated {
		if failure := judgeLateral(a.call, a.answer, func(kind string) { r.event(prefix + kind) }); failure != "" {
			return failure
		}
	}
	w, err := orWriteOf(r.t, o, src, args, s, r.forcedIndex(o, a, s))
	if err != nil && refused && correlated {
		return ""
	}
	params := r.q.Profile() == stmttest.Params
	if err != nil && !params {
		return fmt.Sprintf("the model of joins does not hold the write: %v", err)
	}
	var got answer
	var event map[string]string
	if known {
		r.mu.Lock()
		got, event = a.answer, a.event
		r.mu.Unlock()
	}
	if err != nil {
		return r.unmodelledWrite(o, a, src, args, got, event, known)
	}
	if strings.HasPrefix(got.err, "19/") {
		// The model of a write knows no constraint, whose error is SQLite's.
		if want := o.run(r.t, src, args...); want.err != got.err {
			return fmt.Sprintf("the engine gives %v, and SQLite %v", got, want)
		}
		return ""
	}
	if failure := judgeOrWrite(w, got, event); failure != "" {
		return failure
	}
	w.Kinds(func(kind string) { r.event(prefix + kind) })
	r.event(prefix + "write " + where)
	if got.err != "" {
		return ""
	}
	is.Equal(r.t, "", o.run(r.t, "savepoint s4ql_or").err)
	want := o.run(r.t, src, args...)
	if want.err != "" {
		is.Equal(r.t, "", o.run(r.t, "rollback to s4ql_or").err)
		r.event(prefix + "write that SQLite fails in its own order")
		want = o.run(r.t, w.Keyed, w.Args...)
	}
	is.Equal(r.t, "", o.run(r.t, "release s4ql_or").err)
	if a != nil && r.q.Profile() == stmttest.CorrelatedSubqueries && a.call.Follows != "" {
		r.event("correlated: follows a refusal: " + a.call.Follows)
	}
	changes, _ := o.changes(r.t)
	switch {
	case want.err != "":
		return fmt.Sprintf("the engine changes the rows, and SQLite gives %v", want)
	case !known:
	case a.query && !a.partial && returnedAs(got, want) != "":
		return returnedAs(got, want)
	case a.query && !a.partial && got.String() != want.String():
		return fmt.Sprintf("the engine gives %v, and SQLite %v", got, want)
	case a.unchanged && changes != 0:
		return fmt.Sprintf("the engine changes no row, and SQLite %v", changes)
	case a.changes != changes:
		return fmt.Sprintf("the engine counts %v changes, and SQLite %v", a.changes, changes)
	}
	return ""
}

// unmodelledWrite is [run.filterWrite] for a write of the profile of parameters that no model holds: the
// answer got, with the event of the statement, must be SQLite's, its rows in any order, and an evaluation error
// one that an operator of the text can give.
func (r *run) unmodelledWrite(o *oracle, a *attempt, src string, args []any, got answer, event map[string]string, known bool) string {
	r.t.Helper()
	if known && event == nil {
		return "the write logs no event"
	}
	if got.err == evaluationError {
		return (&pair{t: r.t, o: o}).unmodelled(a.call, got)
	}
	want := o.run(r.t, src, args...)
	if got.err != want.err {
		return fmt.Sprintf("the engine gives %v, and SQLite %v", got, want)
	}
	if !known || got.err != "" {
		return ""
	}
	changes, _ := o.changes(r.t)
	switch {
	case a.query && !a.partial && returnedAs(got, want) != "":
		return returnedAs(got, want)
	case a.query && !a.partial && got.String() != want.String():
		return fmt.Sprintf("the engine gives %v, and SQLite %v", got, want)
	case a.changes != changes:
		return fmt.Sprintf("the engine counts %v changes, and SQLite %v", a.changes, changes)
	}
	return ""
}

// returnsMore reports whether [run.returningWrite] judges the write s: not one with a -> or ->>, which its model
// does not hold, and which is compared with SQLite as a write without RETURNING is.
func (r *run) returnsMore(s stmt.Statement) bool {
	return returnsMore(s) && (r.q.Profile() != stmttest.JSON || stmttest.HoldsReturning(s))
}

// returningWrite runs the write s of the text src, whose RETURNING computes a value, with the arguments
// args on the database of o, the state that it saw, in a read-only transaction if readOnly, and checks what
// the engine gave for its attempt a, as [pair.checkReturning] does: where names the attempt for the events.
// An attempt that is nil, or whose outcome is unknown, is one of the log, which succeeded. A write that
// failed changes nothing in SQLite either. It gives what is wrong, or "".
func (r *run) returningWrite(o *oracle, a *attempt, s stmt.Statement, src string, args []any, readOnly bool, where string) string {
	r.t.Helper()
	o.judged = src
	if !stmttest.HoldsReturning(s) && r.q.Profile() == stmttest.Params {
		return r.filterWrite(o, a, s, src, args, readOnly, where)
	}
	if !stmttest.HoldsReturning(s) {
		return "the model of RETURNING does not hold the write"
	}
	var got answer
	var event map[string]string
	known := a != nil && (a.state == succeeded || a.state == sqliteFailed || a.typeRefused || a.answer.err == evaluationError)
	if known {
		r.mu.Lock()
		got, event = a.answer, a.event
		r.mu.Unlock()
	}
	if got.err == "not supported" {
		refusals := returningRefusals(r.t, o, src, s, args, readOnly)
		if r.q.Profile() == stmttest.ReturningExprs {
			refusals = []string{wholeRealRule(r.t, o, s)}
		}
		if !slices.Contains(refusals, got.message) {
			return fmt.Sprintf("the engine refuses it with %q, and the rules have %q", got.message, refusals)
		}
		if failure := judgeForm(a.call, got, func(kind string) { r.event("returning: " + kind) }); failure != "" {
			return failure
		}
		r.event("returning: write that the types refuse")
		return ""
	}
	before := ""
	if known && a.nothing {
		before = o.state(r.t)
	}
	w, err := returningWriteOf(r.t, o, src, args, s, readOnly)
	if err != nil {
		return fmt.Sprintf("the model of RETURNING does not hold the write: %v", err)
	}
	if known {
		if failure := judgeReturning(w, got, event, a.query && !a.partial); failure != "" {
			return failure
		}
		if rule := wholeRealRule(r.t, o, s); rule != "" && got.err == "" {
			return fmt.Sprintf("the engine runs it, and the rules refuse it with %q", rule)
		}
	} else if w.want.err != "" {
		return fmt.Sprintf("the engine changes the rows, and SQLite gives the error %q", w.want.err)
	}
	if w.plan != nil {
		w.plan.Kinds(w.want.err, w.want.rows, func(kind string) { r.event("returning: " + kind) })
	}
	r.event("returning: write " + where)
	switch {
	case !known || got.err != "":
	case a.nothing && o.state(r.t) != before:
		return "the engine does nothing, and SQLite changes its tables"
	case a.unchanged && w.changes != 0:
		return fmt.Sprintf("the engine changes no row, and SQLite %v", w.changes)
	case a.changes != w.changes && (isChange(s) || isUpsert(s) || severalRows(s)):
		return fmt.Sprintf("the engine counts %v changes, and SQLite %v", a.changes, w.changes)
	}
	return ""
}

// forcedIndex is [run.forced], or nil for an index that the table of the write s does not have in o,
// whose engine then reads by the rules.
func (r *run) forcedIndex(o *oracle, a *attempt, s stmt.Statement) *stmttest.Access {
	forced := r.forced(a)
	if forced == nil || forced.Index == "" {
		return forced
	}
	indexes := o.joinTable(r.t, stmttest.OrTable(s)).Indexes
	i := slices.IndexFunc(indexes, func(ix stmttest.TableIndex) bool { return strings.EqualFold(ix.Name, forced.Index) })
	if i < 0 {
		return nil
	}
	return &stmttest.Access{Index: indexes[i].Name}
}

// stray reports whether the statement s, of the attempt a or of the log, is one that [lateral] reports on the
// tables of o, and of a profile whose judges know no correlated subquery, so that [run.strayed] judges it: but for
// one that SQLite does not prepare and the engine refuses. One that the engine refuses as correlated always is, and so
// is every statement of a profile that [stmttest.Profile.TextForm] names, and every statement of the profile of
// nested names, which [run.nested] judges.
func (r *run) stray(o *oracle, a *attempt, s stmt.Statement) bool {
	if r.q.Profile() == stmttest.Nested {
		return true
	}
	if r.q.Profile().JudgedByText() {
		return r.q.Profile().TextForm(s) != ""
	}
	if r.q.Profile() == stmttest.CorrelatedSubqueries || r.modelled(s) || r.judged(s) || r.returnsMore(s) {
		return false
	}
	refused := a != nil && a.answer.err == "not supported"
	if refused && strings.Contains(a.answer.message, ": correlated subquery ") {
		return true
	}
	return lateral(r.t, o, s) && (!refused || o.prepare(r.t, a.src) == nil)
}

// strayed runs the statement s of the text src, as [run.stray] says, with the arguments args on the database of o,
// the state that it saw, in a read-only transaction if readOnly, and checks what the engine gave for its attempt a:
// by [judgeJoin] or [judgeOrWrite] where the model of joins holds it, and else by [pair.unmodelled] or
// [settleText]. A refusal must come before any row. An attempt that is nil, or whose outcome is unknown, is one
// of the log, which succeeded. It gives what is wrong, or "".
func (r *run) strayed(o *oracle, a *attempt, s stmt.Statement, src string, args []any, readOnly bool) string {
	r.t.Helper()
	o.judged = src
	if r.q.Profile() == stmttest.Nested {
		return r.nested(o, a, s, src, args)
	}
	sel, isSelect := s.(*stmt.Select)
	event := func(kind string) { r.event("correlated subqueries of the generators of other profiles, " + kind) }
	modelled := !r.q.Profile().JudgedByText()
	if !modelled {
		event = func(string) {}
		if a != nil {
			r.event(r.q.Profile().Name + ": " + r.q.Profile().TextForm(s) + ": " + crossedOutcome(a.answer))
		}
	}
	known := a != nil && (a.state == succeeded || a.state == sqliteFailed || a.typeRefused || a.answer.err == evaluationError)
	if known && a.answer.err == "not supported" {
		if len(a.answer.before) > 0 {
			return fmt.Sprintf("the engine refuses it after the rows %q", a.answer.before)
		}
		if failure := judgeText(r.t, o, a.call, s, a.answer); failure != "" {
			return failure
		}
		event("refused")
		return ""
	}
	if err := o.prepare(r.t, src); !known || err != nil || readOnly && !isSelect {
		want := o.run(r.t, src, args...)
		if !known && want.err != "" && err == nil {
			want = o.unlimited(r.t, raisedText(r.t, src), args...)
		}
		if known && a.answer.err != want.err || !known && want.err != "" {
			return fmt.Sprintf("the engine does not give the answer of SQLite, %v", want)
		}
		if want.err != "" {
			event("with SQLite's error")
		}
		return ""
	}
	r.mu.Lock()
	call, got, logged := a.call, a.answer, a.logged
	r.mu.Unlock()
	call.Query = a.query && !a.partial
	if !isSelect {
		// The model of a write knows no constraint, whose error is SQLite's.
		if w, err := orWriteOf(r.t, o, src, args, s, r.forcedIndex(o, a, s)); err == nil && modelled && !strings.HasPrefix(got.err, "19/") {
			if failure := judgeOrWrite(w, got, logged); failure != "" {
				return failure
			}
		}
		failure := settleText(r.t, &instance{changes: a.changes}, o, call, s, got)
		event("in a write compared with SQLite")
		return failure
	}
	if a.partial {
		return ""
	}
	event("in a select compared with SQLite")
	if modelled && call.Query && holdsLateral(r.t, o, call, sel) {
		o.unknown = ""
		return cmp.Or(judgeJoin(r.t, o, call, sel, got, logged, r.forced(a), nil), o.unknown)
	}
	changes, _ := o.changes(r.t)
	p := &pair{t: r.t, i: &instance{changes: changes}, o: o}
	return p.unmodelled(call, got)
}

// modelNames are what the run calls a statement that [run.model] judges, and what it counts the kinds of
// the model under.
type modelNames struct{ one, many, prefix string }

// modelNames of s, or, for nil, of a statement that the pass does not take.
func (r *run) modelNames(s stmt.Statement) modelNames {
	switch r.q.Profile() {
	case stmttest.Distinct:
		return modelNames{"DISTINCT", "DISTINCTs", "distinct: "}
	case stmttest.CountDistinct:
		if distincts(s) {
			return modelNames{"DISTINCT", "DISTINCTs", "distinct: "}
		}
		return modelNames{"count(distinct x)", "count(distinct x)s", "countdistinct: "}
	case stmttest.Windows:
		if bodies(s) {
			return modelNames{"select over a body", "selects over a body", "windows: "}
		}
		return modelNames{"window function", "window functions", "windows: "}
	case stmttest.UniqueOrder, stmttest.LimitText:
		prefix := r.q.Profile().RefusalKind()
		switch {
		case bodies(s):
			return modelNames{"select over a body", "selects over a body", prefix}
		case hasWindow(s):
			return modelNames{"window function", "window functions", prefix}
		case distincts(s):
			return modelNames{"DISTINCT", "DISTINCTs", prefix}
		}
		return modelNames{"select", "selects", prefix}
	case stmttest.Time:
		return modelNames{"join", "joins", "time: "}
	case stmttest.Or, stmttest.Like:
		return modelNames{"join", "joins", r.q.Profile().Name + ": "}
	case stmttest.Keys, stmttest.Unique, stmttest.ForeignKeys, stmttest.InLookups, stmttest.Accesses, stmttest.AlterRename, stmttest.KeyUpdates:
		switch {
		case distincts(s):
			return modelNames{"DISTINCT", "DISTINCTs", "distinct: "}
		case countsDistinct(s):
			return modelNames{"count(distinct x)", "count(distinct x)s", "countdistinct: "}
		}
		return modelNames{"select", "selects", r.q.Profile().RefusalKind()}
	case stmttest.BodyJoins:
		return modelNames{"join of a body", "joins of a body", "bodyjoins: "}
	case stmttest.BodyAnswers:
		return modelNames{"select over a body", "selects over a body", "answers: "}
	case stmttest.CTE:
		return modelNames{"select over a body", "selects over a body", "cte: "}
	case stmttest.Union:
		return modelNames{"compound select", "compound selects", "union: "}
	case stmttest.Forward:
		return modelNames{"select", "selects", "forward: "}
	case stmttest.InSubquery:
		return modelNames{"join", "joins", "in: "}
	case stmttest.CorrelatedSubqueries:
		return modelNames{"select", "selects", "correlated: "}
	case stmttest.Nested:
		return modelNames{"statement", "statements", "nested: "}
	case stmttest.Ordered:
		return modelNames{"select", "selects", "ordered: "}
	case stmttest.ReturningExprs:
		return modelNames{"join", "joins", "returning: "}
	case stmttest.ValuesExprs:
		return modelNames{"join", "joins", "values: "}
	case stmttest.InsertErrors:
		return modelNames{"join", "joins", "insert errors: "}
	case stmttest.AddColumns:
		return modelNames{"join", "joins", "addcolumn: "}
	case stmttest.Schema:
		return modelNames{"select", "selects", "schema: "}
	case stmttest.DropColumns:
		return modelNames{"join", "joins", "alterdrop: "}
	}
	return modelNames{"join", "joins", "joins: "}
}

// sums checks the attempt a, whose outcome is known, against the rules for a zero whose sign the order of the rows decides, as
// [oracle.openZeros] says, and for the order in which a sum, an avg, or a total adds the rows of a group, on the database of o, the
// state that it saw, as [oracle.sumsOf] and [oracle.sumsMove] say. It gives what is wrong, and whether there is nothing else to
// check.
func (r *run) sums(o *oracle, a *attempt) (failure string, done bool) {
	r.t.Helper()
	o.zeroed, o.engine = a.src, &a.answer
	if a.state != succeeded && a.state != sqliteFailed && !a.typeRefused && a.answer.err != evaluationError {
		return "", false
	}
	if zero := zeroFailure(a.src, a.answer); zero != "" {
		r.event("zeros: " + zero)
	}
	c := a.call
	if c.Src, c.Query = a.src, a.query; c.Args == nil && !slices.ContainsFunc(a.args, func(v *s4qlpb.Value) bool { return !v.HasKind() }) {
		// The attempt has no call where another generator than that of the profile gave its statement. A value of no kind stands for an
		// argument of a type that s4ql refuses.
		c.Args = oracleValues(a.args)
	}
	known := !slices.ContainsFunc(a.args, func(v *s4qlpb.Value) bool { return !v.HasKind() })
	if a.answer.err == openZero {
		orders := everyOrder
		if slices.Contains(r.w.bugs, "openZeroEager") {
			// The planted bug gives this error where every order has to run to tell.
			orders = 500
		}
		if z := o.openZeros(r.t, a.src, oracleValues(a.args), orders); !z.Due && !z.Unsure {
			return fmt.Sprintf("gives %q, and no order of the rows shows two signs", a.answer.message), true
		}
		return "", true
	}
	if a.answer.err == "" && !a.partial && known && o.openZeros(r.t, a.src, oracleValues(a.args), someOrders).Due {
		return fmt.Sprintf("gives %v, and the order of the rows decides the sign of a zero", a.answer), true
	}
	if open, ok := o.opened(r.t, a.src, c.Args); ok && (!a.partial || a.answer.err == "not supported") {
		if failure, done := open.judge(r.t, o, c, a.answer, r.event); done {
			return failure, true
		}
	}
	rules, ok := o.sumsOf(r.t, a.src, a.call.Args)
	if !ok {
		return "", false
	}
	if failure, done = rules.judge(a.src, a.call.Args, a.answer); done {
		r.event("adding: " + a.answer.err + " where the order of a sum of reals is open")
		return failure, true
	}
	rules.answered(a.answer)
	if s, _ := stmt.Check(a.src); a.query && !a.partial && a.state == succeeded {
		if _, ok := s.(*stmt.Select); ok {
			failure = o.sumsMove(r.t, a.src, oracleValues(a.args), a.answer)
		}
	}
	return failure, failure != ""
}

// model checks the attempt a of s, a join, a SELECT DISTINCT, a count(distinct x), a select over a body, or a
// window function, against SQLite on the database of o, the state that it saw, as [judgeJoin], [judgeDistinct],
// [judgeCountDistinct], [judgeBody], and [judgeWindow] say, by the path that its engine is forced to. A select of the
// profile of the time, whose functions and types the model of joins does not hold, is compared with
// SQLite's answer to its text, as [pair.unmodelled] says, and so is one of the profile of
// parameters, which must log an event, and one of the profile of correlated subqueries that [holdsLateral] says
// the model does not hold. It gives what is wrong, or "".
func (r *run) model(o *oracle, a *attempt, s *stmt.Select) string {
	r.t.Helper()
	o.judged = a.src
	correlated, params := r.q.Profile() == stmttest.CorrelatedSubqueries, r.q.Profile() == stmttest.Params
	if beyond := correlated && !holdsLateral(r.t, o, a.call, s); beyond || params || r.q.Profile() == stmttest.Time || r.q.Profile() == stmttest.JSON {
		if params {
			r.mu.Lock()
			event := a.event
			r.mu.Unlock()
			if event == nil {
				return "the statement logs no event"
			}
			if a.answer.err == "not supported" {
				if y := a.call.Typed; y != nil && y.Direct {
					return judgeDirect(a.call, a.answer, answer{})
				}
				if o.lacksLookup(r.t, a.answer.message) {
					return ""
				}
				return judgeRefusal(stmttest.Call{Src: a.src, Args: oracleValues(a.args), Mistyped: a.call.Mistyped}, a.answer.message)
			}
		}
		if beyond && a.answer.err == "not supported" {
			return judgeLateral(a.call, a.answer, func(kind string) { r.event("correlated: " + kind) })
		}
		if a.answer.err == "not supported" {
			if r.q.Profile() == stmttest.JSON && strings.Contains(a.answer.message, "join without a lookup on tags") && !strings.Contains(o.indexes(r.t), "tags_doc") {
				return ""
			}
			return fmt.Sprintf("%q: the engine refuses it: %v", a.src, a.answer.message)
		}
		changes, _ := o.changes(r.t)
		p := &pair{t: r.t, i: &instance{changes: changes}, o: o}
		if beyond {
			r.event("correlated: select beyond the model")
			if a.answer.err == "" && a.call.Follows != "" {
				r.event("correlated: follows a refusal: " + a.call.Follows)
			}
		}
		if r.q.Profile() == stmttest.JSON && joins(s) {
			if failure := p.joinFailure(a.call, s, a.answer); failure != "" {
				return failure
			}
		}
		return p.unmodelled(a.call, a.answer)
	}
	r.mu.Lock()
	call, event := a.call, a.event
	r.mu.Unlock()
	if event == nil {
		return "the statement logs no event"
	}
	if r.q.Profile() == stmttest.InLookups && a.answer.err != "not supported" {
		for _, kind := range stmttest.LookupKinds(s, oracleArgs(call.Args), event, a.answer.err != "") {
			r.event("inlookup: " + kind)
		}
	}
	if r.q.Profile() == stmttest.Accesses && a.answer.err != "not supported" {
		for _, kind := range stmttest.AccessKinds(s, event, a.answer.err != "") {
			r.event("access: " + kind)
		}
	}
	judge, prefix := judgeJoin, r.modelNames(s).prefix
	switch {
	case r.q.Profile() == stmttest.Schema:
		judge = judgeSchema
	case joinsBodies(s):
		judge = judgeBodyJoin
	case s.Body != nil, r.q.Profile() == stmttest.Forward && !lateral(r.t, o, s):
		judge = judgeBody
	case s.Distinct:
		judge = judgeDistinct
		if r.q.Profile() == stmttest.InSubquery || r.q.Profile() == stmttest.Union {
			prefix = "distinct: "
		}
	case r.q.Profile() == stmttest.Joins, r.q.Profile() == stmttest.Joins3:
		// The model of joins holds a count(distinct x) too, as in the differential test.
	case r.q.Profile() == stmttest.Windows, (r.q.Profile() == stmttest.UniqueOrder || r.q.Profile() == stmttest.LimitText) && hasWindow(s):
		judge = judgeWindow
	case r.q.Profile() == stmttest.CountDistinct, countsDistinct(s):
		judge = judgeCountDistinct
	case filtersOf(r.q.Profile()) != "" && stmttest.FormOf(s) == "":
		prefix = "joins: "
	}
	o.unknown = ""
	return cmp.Or(judge(r.t, o, call, s, a.answer, event, r.forced(a), func(kind string) { r.event(prefix + kind) }), o.unknown)
}

// severalRows reports whether s is an insert of several rows.
func severalRows(s stmt.Statement) bool {
	insert, ok := s.(*stmt.Insert)
	return ok && insert.More != nil
}

// rows checks the attempt a, if it is an insert of several rows, on the database of o, the state that
// it saw, in a read-only transaction if readOnly, as [pair.judgeWalk] judges a call of the
// differential test: what it does is what the inserts of its rows do, one after another, but for the
// draws of random bytes, which the statements of an engine share. It gives what is wrong, or "".
func (r *run) rows(o *oracle, a *attempt, readOnly bool) string {
	r.t.Helper()
	s := stmtOf(a.src)
	if !severalRows(s) || a.position == "" || r.q.Profile().HasForeignKeys() || r.q.Profile() == stmttest.DropColumns {
		// Rows that reference each other come in one statement, and one of them alone breaks its key.
		return ""
	}
	r.mu.Lock()
	event := a.event
	r.mu.Unlock()
	if r.q.Profile() == stmttest.Inserts && event == nil {
		return "an insert of several rows logs no event"
	}
	y := tally{}
	p := &pair{t: r.t, i: &instance{changes: a.changes}, o: o, readOnly: readOnly, inTx: a.tx != nil, y: y}
	args := oracleValues(a.args)
	c := stmttest.Call{Src: a.src, Args: args, Query: a.query && !a.partial}
	failure := p.judgeWalk(c, p.newInsertWalk(a.src, s.(*stmt.Insert), args), a.answer, event)
	for kind, n := range y {
		if kind, ok := strings.CutPrefix(kind, "reached: rows: "); ok {
			for range n {
				r.event("rows: " + kind)
			}
		}
	}
	return failure
}

// listedExec reports whether the attempt a is a select of the select list, as [listedStatement] says,
// that succeeded through [engine.Conn.Exec].
func (r *run) listedExec(a *attempt) bool {
	if a.state != succeeded || a.query || a.write {
		return false
	}
	s, _ := stmt.Check(a.src)
	return s != nil && listedStatement(s)
}

// computed are the values that the engine computed for the subqueries of the attempt a, as its hook
// recorded them, or nil.
func (r *run) computed(a *attempt) []*s4qlpb.Value {
	r.mu.Lock()
	defer r.mu.Unlock()
	return a.subqueries
}

// aggregateWrite replays the checked scalar values. The observation
// excludes EXISTS, while the statement numbers all its subqueries.
func (r *run) aggregateWrite(a *attempt, s stmt.Statement, src string, args []any) (string, []any) {
	if a == nil || !a.write {
		return src, args
	}
	computed := r.computed(a)
	if computed == nil {
		return src, args
	}
	subs := subqueriesIn(s)
	vals := make([]any, len(subs))
	for j := range subs {
		if hasExistsAt(s, j) {
			continue
		}
		vals[j] = goValue(computed[0])
		computed = computed[1:]
	}
	return stmttest.AggregateWrite(src, s, args, vals)
}

// flattened gives the text and the arguments that SQLite runs on the database of o in place of the
// text src, with the arguments args as SQLite binds them, of the statement of the attempt a, or of a
// note of the log of it, and "" or a violation. Where the engine computed the scalar subqueries of
// the statement, as [attempt.subqueries] holds them, each value must be the one that SQLite finds on
// the database of o, as [subqueryCall.check] says, and SQLite runs the text with each subquery
// replaced by a parameter bound to that value, as [subqueryCall.flatten] gives it. A statement whose
// subqueries the engine did not compute, and one of no attempt, runs as it is; one of them that
// succeeded must be a select of LIMIT 0, the only one that computes none and succeeds. A statement
// that the engine refused computed none, since a refusal comes before anything is computed, so values
// of one are a violation. What the values reach is counted as events after where, and not for an
// empty where, as for the log that a transaction began from, whose values [run.verify] counts.
func (r *run) flattened(o *oracle, a *attempt, src string, args []any, where string) (string, []any, string) {
	if a == nil {
		return src, args, ""
	}
	r.mu.Lock()
	computed := a.subqueries
	r.mu.Unlock()
	if computed == nil {
		if a.state != succeeded {
			return src, args, ""
		}
		// A statement that succeeded computed its subqueries, but a select of LIMIT 0.
		if s, err := stmt.Check(src); err == nil && s != nil && subqueried(s) && !computesNone(s, args) {
			return src, args, fmt.Sprintf("the statement %v, %q with the arguments %v, succeeded without computing its subqueries, and is no select of LIMIT 0", a.id, src, args)
		}
		return src, args, ""
	}
	if a.answer.err == "not supported" {
		return src, args, fmt.Sprintf("the engine computed %v subqueries of %q, which it refused, where a refusal comes before anything is computed", len(computed), src)
	}
	s, err := stmt.Check(src)
	if err != nil || s == nil || !subqueried(s) || len(args) != s.Parameters() {
		return src, args, fmt.Sprintf("the engine computed %v subqueries of %q, with %v arguments, whose subqueries SQLite does not run", len(computed), src, len(args))
	}
	sc := newSubqueryCall(r.t, o, src, s, args)
	count := func(string) {}
	if where != "" {
		count = func(kind string) { r.event("subqueries " + where + ": " + kind) }
		r.event("statements with subqueries " + where + " whose values are checked against SQLite's")
	}
	if failure := sc.check(r.t, fmt.Sprint("the statement ", a.id), computed, count); failure != "" {
		return src, args, failure
	}
	flat, bound := sc.flatten(computed)
	return flat, bound, ""
}

// way in which the engine of the attempt a read its rows: see [run.ways].
func (r *run) way(a *attempt) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ways[fmt.Sprint(a.node, "/", a.gen)]
}

// countWhere counts the attempt a, which [run.verify] or [run.verifyTxs] compared with SQLite, as an
// event of the run if it is a select with WHERE: by where it ran, of their own or in a transaction,
// and, for a query that succeeded, by whether it gave rows.
func (r *run) countWhere(a *attempt, where string) {
	s, _ := stmt.Check(a.src)
	if sel, ok := s.(*stmt.Select); !ok || sel.Where == nil {
		return
	}
	r.event("selects with WHERE " + where + " compared with SQLite")
	switch way := r.way(a); {
	case way == "every row":
		r.event("selects with WHERE " + where + " compared with SQLite, on an engine that reads every row")
	case strings.HasPrefix(way, "index "):
		r.event("selects with WHERE " + where + " compared with SQLite, on an engine that forces an index path")
	}
	if a.access == "index" {
		r.event("selects with WHERE " + where + " compared with SQLite, read by an index")
	}
	if a.state == succeeded && a.query && len(a.answer.rows) > 0 {
		r.event("selects with WHERE " + where + " that give rows, compared with SQLite")
	}
}

// tableOf the statement of src, which the pass supports, folded as SQLite compares names.
func tableOf(src string) string {
	s, err := stmt.Check(src)
	if err != nil {
		panic(err)
	}
	switch s := s.(type) {
	case *stmt.CreateTable:
		return s.Table.Fold()
	case *stmt.Insert:
		return s.Table.Fold()
	case *stmt.DropTable:
		return s.Table.Fold()
	case *stmt.Select:
		return s.Table.Fold()
	case *stmt.Update:
		return s.Table.Fold()
	case *stmt.Delete:
		return s.Table.Fold()
	case *stmt.CreateIndex:
		return s.Table.Fold()
	case *stmt.AddColumn:
		return s.Table.Fold()
	case *stmt.DropColumn:
		return s.Table.Fold()
	case *stmt.RenameColumn:
		return s.Table.Fold()
	case *stmt.RenameTable:
		return s.Table.Fold()
	}
	panic(fmt.Sprintf("a statement of type %T", s))
}

// tables of the database of the oracle, by their names folded as SQLite compares names.
func (o *oracle) tables(t testing.TB) map[string]bool {
	t.Helper()
	s, err := o.c.Prepare("select name from sqlite_schema where type = 'table' order by name")
	is.NotError(t, err)
	names := map[string]bool{}
	for {
		ok, err := s.Step()
		is.NotError(t, err)
		if !ok {
			break
		}
		names[stmt.Name{Value: s.ColumnText(0)}.Fold()] = true
	}
	is.NotError(t, s.Finalize())
	return names
}

// verifyOverlaps checks that the write transactions of one engine never overlap. A write
// transaction holds the place of the writer from the return of its begin to its commit or roll back,
// so no other write transaction of the engine may begin in that time, and no statement of its own
// that writes may both start and commit in it. An engine is one node's between two opens of its
// database.
func (r *run) verifyOverlaps(ctx context.Context) {
	for _, a := range r.txs {
		if a.readOnly || a.began == 0 {
			continue
		}
		end := a.ending
		if end == 0 {
			end = math.MaxUint64
		}
		// An instance that lost its lease ends the write transaction that holds the place, and frees
		// the place, before the caller ends it.
		for _, at := range r.endedForLease[fmt.Sprint(a.node, "/", a.gen)] {
			if a.began < at && at < end {
				end = at
				break
			}
		}
		for _, b := range r.txs {
			if b != a && !b.readOnly && b.began != 0 && b.node == a.node && b.gen == a.gen && a.began < b.began && b.began < end {
				r.violate(ctx, "the write transaction %v began on %v while the write transaction %v was open there", b.id, a.node, a.id)
			}
		}
		for _, s := range r.order {
			if s.tx == nil && s.write && !s.nothing && s.state == succeeded && s.node == a.node && s.gen == a.gen && a.began < s.start && s.stop < end {
				r.violate(ctx, "the statement %v committed on %v while the write transaction %v was open there", s.id, a.node, a.id)
			}
		}
	}
}

// indexesAtEnd of the log: the number of indexes that its tables have after its last commit.
func indexesAtEnd(log []logCommit) int {
	// The tables of the indexes, by the folds of the names of the indexes.
	indexes := map[string]string{}
	for _, c := range log {
		for _, ch := range c.changes {
			switch {
			case ch.HasCreateIndex():
				indexes[fold(ch.GetCreateIndex().GetIndex())] = fold(ch.GetCreateIndex().GetTable())
			case ch.HasRenameTable():
				for index, table := range indexes {
					if table == fold(ch.GetRenameTable().GetTable()) {
						indexes[index] = fold(ch.GetRenameTable().GetName())
					}
				}
			case ch.HasDropIndex():
				delete(indexes, fold(ch.GetDropIndex().GetIndex()))
			case ch.HasDropTable():
				maps.DeleteFunc(indexes, func(_, table string) bool { return table == fold(ch.GetDropTable().GetTable()) })
			}
		}
	}
	return len(indexes)
}

// readLog of the database in the store s, oldest first.
func readLog(s *simstore.Store) []logCommit {
	data, _, ok := s.Object("db/manifest.json")
	if !ok {
		return nil
	}
	m, err := format.ParseManifest(data)
	if err != nil {
		panic(err)
	}
	var log []logCommit
	for name := m.Head; name != format.EmptyLog; {
		key := name.String()
		data, _, ok := s.Object("db/commits/" + key[:2] + "/" + key)
		if !ok {
			panic("no commit object " + key)
		}
		c := logCommit{name: name, size: uint64(len(data))}
		r := format.NewCommitReader(strings.NewReader(string(data)), name)
		h, err := r.Header()
		if err != nil {
			panic(err)
		}
		for {
			ch, a, err := r.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				panic(err)
			}
			if ch != nil {
				c.changes = append(c.changes, ch)
			}
			if a != nil {
				c.notes = append(c.notes, a.GetStatement().GetSql())
			}
		}
		log = append(log, c)
		if name, err = format.NameFromBytes(h.GetParent()); err != nil {
			panic(err)
		}
	}
	slices.Reverse(log)
	return log
}

// valuesText of the values vs of the engine: the kind and the value of each, by position.
func valuesText(vs []*s4qlpb.Value) string {
	var texts []string
	for _, v := range vs {
		texts = append(texts, fmt.Sprintf("%v:%v", v.WhichKind(), stmtValue(v)))
	}
	return "[" + strings.Join(texts, " ") + "]"
}

// stmtValue of the value v of the engine, whatever its kind.
func stmtValue(v *s4qlpb.Value) any {
	switch v.WhichKind() {
	case s4qlpb.Value_Integer_case:
		return v.GetInteger()
	case s4qlpb.Value_Real_case:
		return v.GetReal()
	case s4qlpb.Value_Text_case:
		return fmt.Sprintf("%q", v.GetText())
	case s4qlpb.Value_Blob_case:
		return fmt.Sprintf("%x", v.GetBlob())
	}
	return nil
}

// oracleValues of vs, values of the engine that a column holds, as the oracle binds them.
func oracleValues(vs []*s4qlpb.Value) []any {
	var as []any
	for _, v := range vs {
		switch v.WhichKind() {
		case s4qlpb.Value_Integer_case:
			as = append(as, v.GetInteger())
		case s4qlpb.Value_Real_case:
			as = append(as, v.GetReal())
		case s4qlpb.Value_Text_case:
			as = append(as, v.GetText())
		case s4qlpb.Value_Blob_case:
			as = append(as, v.GetBlob())
		case s4qlpb.Value_Null_case:
			as = append(as, nil)
		default:
			panic(fmt.Sprintf("a value of kind %v for the oracle", v.WhichKind()))
		}
	}
	return as
}

// coreState of the database d, as [oracle.state] gives it.
func coreState(ctx context.Context, d *core.DB) (string, error) {
	rd, err := d.Reader(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = rd.Close(ctx) }()
	r, err := rd.Read(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = r.Close(ctx) }()
	tables, err := r.Tables(ctx)
	if err != nil {
		return "", err
	}
	return stateText(tables,
		func(table string) ([]*s4qlpb.CreateIndex, error) { return r.Indexes(ctx, table) },
		func(table string) iter.Seq2[[]*s4qlpb.Value, error] { return r.Scan(ctx, table) })
}

// stateText of the tables, whose indexes and rows the functions give by the name of a table, as
// [oracle.state] gives it.
func stateText(tables []*s4qlpb.CreateTable, indexesOf func(table string) ([]*s4qlpb.CreateIndex, error), rowsOf func(table string) iter.Seq2[[]*s4qlpb.Value, error]) (string, error) {
	var b strings.Builder
	for _, ct := range tables {
		var columns []string
		for _, c := range ct.GetColumns() {
			var dflt string
			if c.HasDefault() {
				bad := ""
				dflt = engine.DefaultText(c, func(v *s4qlpb.Value) string {
					text, ok := valueString(v)
					if !ok {
						bad = text
					}
					return text
				})
				if bad != "" {
					return "", fmt.Errorf("the column %v.%v has the default %v, with the value %v", ct.GetTable(), c.GetName(), dflt, bad)
				}
			}
			columns = append(columns, columnText(c.GetName(), declType(c.GetType()), c.GetNullable(), dflt))
		}
		columns = append(columns, keyText(keyNames(ct))...)
		var rows []string
		for row, err := range rowsOf(ct.GetTable()) {
			if err != nil {
				return "", err
			}
			texts := make([]string, len(row))
			for j, v := range row {
				text, ok := valueString(v)
				if !ok || v.HasBlob() && v.GetBlob() == nil {
					return "", fmt.Errorf("the table %v holds %v, or a blob that is nil", ct.GetTable(), text)
				}
				texts[j] = text
			}
			rows = append(rows, strings.Join(texts, ","))
		}
		fmt.Fprintf(&b, "%v (%v): %v\n", ct.GetTable(), strings.Join(columns, ", "), strings.Join(rows, " "))
	}
	indexes, err := indexesText(tables, indexesOf)
	if err != nil {
		return "", err
	}
	b.WriteString(indexes)
	for _, ct := range tables {
		b.WriteString(engine.ForeignKeysText(ct))
	}
	return b.String(), nil
}

// simulation of one seed of a workload.
type simulation struct {
	r     *run
	err   error
	lines []string
}

// simulate the workload w under the scheduler with seed.
func simulate(t *testing.T, seed uint64, w workload) simulation {
	t.Helper()
	var s simulation
	synctest.Test(t, func(t *testing.T) {
		world := sim.New(seed, sim.Options{Jitter: 50 * time.Millisecond, MaxSteps: 5_000_000})
		dir := t.TempDir()
		s.err = world.Run(func(ctx context.Context) {
			s.r = w.do(ctx, world, seed, dir, t)
		})
		s.lines = world.Lines()
		// The operating system would have closed the files of a crashed process. Nothing reads them
		// after the run: the checks of a crashed cache are at its crash.
		if s.r != nil {
			for _, d := range s.r.crashed {
				d.CloseCache()
			}
		}
	})
	return s
}

// violations of a simulation, with the scheduler's own failure.
func (s simulation) violations() []string {
	var v []string
	if s.err != nil {
		v = append(v, "scheduler: "+s.err.Error())
	}
	if s.r != nil {
		v = append(v, s.r.violations...)
		for _, key := range slices.Sorted(maps.Keys(s.r.engines)) {
			if err := s.r.engines[key].CheckTexts(); err != nil {
				v = append(v, fmt.Sprint("the engine of ", key, ": ", err))
			}
		}
	}
	return v
}

// panicked reports whether a task of the simulation panicked, which its violations show with the stack.
func (s simulation) panicked() bool {
	var p *sim.PanicError
	return errors.As(s.err, &p)
}

// simSeeds is n, or the number in the environment variable S4QL_ENGINE_SIM_SEEDS, which is 1 at
// least.
func simSeeds(t *testing.T, n int) uint64 {
	t.Helper()
	if v := os.Getenv("S4QL_ENGINE_SIM_SEEDS"); v != "" {
		var err error
		n, err = strconv.Atoi(v)
		is.NotError(t, err)
		is.True(t, n >= 1, "S4QL_ENGINE_SIM_SEEDS is a number of seeds, 1 at least")
	}
	return uint64(n)
}

// storeFaults are the faults of [simstore.AllFaults] by a name, each with what the store writes into
// the trace when it injects the fault.
var storeFaults = map[string]string{
	"fault: lost request":  "was lost on its way to the store",
	"fault: lost response": "was lost on its way back",
	"fault: no answer":     "no answer reaches the caller",
	"fault: conflict":      "a conflict with another write in flight",
	"fault: slow way":      "is slow on its way",
	"fault: broken read":   "whose content breaks off",
	"fault: cut-off":       "cut off for",
	"fault: outage":        "store: unreachable for",
	"fault: write applied after its caller gave up": "the caller gave up, and is applied",
	"fault: write stuck in the network":             "is stuck in the network",
	"fault: write applied after a crash":            "the sender crashed, and is applied",
}

// storeLine matches a line of the trace that a task of a request of the store wrote, also the task
// of a write that was stuck in the network.
var storeLine = regexp.MustCompile(`^\S+ store request \d+(, stuck)? store: `)

// tallyOf the simulation s: its statements, by how they ended, its writes that were committed,
// its queries that were not read to their end, its inserts and selects refused for the type of a
// value, its create indexes and drop indexes by outcome, its statements of IF NOT EXISTS or IF EXISTS
// by whether they did nothing, did their work, or failed with SQLite's error, its selects, updates,
// and deletes that read by an index, its statements on an engine that forces an index path, its
// queries whose index was
// dropped while their rows were open, its commits and those of a statement with a parameter, the
// rows of tables of several columns and the NULL values in the log, the faults that the store
// injected, by kind, and its other events.
func tallyOf(s simulation) map[string]int {
	r := s.r
	counts := maps.Clone(r.events)
	for _, line := range s.lines {
		if !storeLine.MatchString(line) {
			continue
		}
		for name, marker := range storeFaults {
			if strings.Contains(line, marker) {
				counts[name]++
			}
		}
	}
	tally(counts).forms(&r.forms)
	counts["statements"] = len(r.order)
	for _, a := range r.order {
		counts[a.state.String()]++
		if a.reason != "" {
			counts[fmt.Sprint(a.state, ": ", a.reason)]++
		}
		if a.partial {
			counts["query not read to its end"]++
		}
		if a.typeRefused {
			counts["refused for the type"]++
		}
		s, _ := stmt.Check(a.src)
		prefix := r.q.Profile().RefusalKind()
		if forms := stmttest.FormsOf(prefix); s != nil && forms != nil && (a.state == succeeded || a.answer.eval != nil) {
			at := -1
			if a.answer.eval != nil {
				at = a.answer.eval.Span.Start
			}
			forms(s, at, func(kind string) { counts[prefix+kind]++ })
		}
		var kind string
		switch s.(type) {
		case *stmt.CreateIndex:
			kind = "create index"
		case *stmt.DropIndex:
			kind = "drop index"
		case *stmt.Select:
			kind = "selects"
		case *stmt.Update:
			kind = "updates"
		case *stmt.Delete:
			kind = "deletes"
		}
		switch {
		case (kind == "create index" || kind == "drop index") && a.state == succeeded:
			counts[kind+": ok"]++
		case (kind == "create index" || kind == "drop index") && a.state == sqliteFailed:
			counts[kind+": "+errorKind(a.answer.err)]++
		case a.access == "index":
			counts[kind+" read by an index"]++
		}
		if forced, ok := strings.CutPrefix(r.way(a), "index "); ok && a.position != "" {
			counts["statements on an engine that forces an index path"]++
			if a.access == "index" && fold(a.index) == fold(forced) {
				counts["statements read by the index that their engine forces"]++
			}
		}
		if hasClause(s) {
			switch {
			case a.state == succeeded && a.nothing:
				counts["statements of IF NOT EXISTS or IF EXISTS that did nothing"]++
			case a.state == succeeded:
				counts["statements of IF NOT EXISTS or IF EXISTS that did their work"]++
			case a.state == sqliteFailed:
				counts["statements of IF NOT EXISTS or IF EXISTS with SQLite's error"]++
			}
		}
		if r.q.Profile() == stmttest.AddColumns && (a.state == succeeded || a.state == sqliteFailed) {
			addReached(a.call, a.answer.err, func(kind string) { counts["addcolumn: "+kind]++ })
		}
		if r.q.Profile() == stmttest.InsertErrors && (a.state == succeeded || a.state == sqliteFailed) {
			stmttest.InsertErrorKinds(a.call, a.answer.err, func(kind string) { counts["insert errors: "+kind]++ })
		}
		if r.q.Profile() == stmttest.AlterRename && (a.state == succeeded || a.state == sqliteFailed) {
			renameReached(a.call, a.answer.err, func(kind string) { counts["renames: "+kind]++ })
		}
		if isChange(s) {
			counts["updates and deletes"]++
			switch {
			case a.state == succeeded && a.unchanged:
				counts["updates and deletes that succeeded and changed no row"]++
			case a.state == succeeded:
				counts["updates and deletes that succeeded and changed rows"]++
			case a.state == sqliteFailed:
				counts["updates and deletes with SQLite's error"]++
			}
		}
		if isUpsert(s) {
			action := s.(*stmt.Insert).Conflict.Action.String()
			counts["upserts"]++
			switch {
			case a.state == succeeded && a.unchanged:
				counts["upserts with "+action+" that succeeded and changed no row"]++
			case a.state == succeeded:
				counts["upserts with "+action+" that succeeded and changed a row"]++
			case a.state == sqliteFailed:
				counts["upserts with SQLite's error"]++
			case a.state == skipped && a.answer.err == evaluationError:
				counts["upserts with an evaluation error"]++
			case a.state == skipped && a.typeRefused:
				counts["upserts refused by s4ql's rules"]++
			}
		}
		if sel, ok := s.(*stmt.Select); ok && (sel.OrderBy != nil || sel.Limited()) {
			what := map[bool]string{true: "selects with ORDER BY", false: "selects with LIMIT and without ORDER BY"}[sel.OrderBy != nil]
			switch {
			case a.state == succeeded && a.query && len(a.answer.rows) > 1:
				counts[what+" that gave rows"]++
			case a.state == sqliteFailed:
				counts[what+" with SQLite's error"]++
			}
			if sel.Limited() && a.state == succeeded {
				counts["selects with LIMIT that succeeded"]++
			}
			// A LIMIT whose ORDER BY does not hold the primary key, of the select or of a subquery, which
			// the engine refuses, and [run.verify] checks by [typeRule].
			if a.state == skipped && stmttest.OrderRefusal(a.answer.message) {
				counts["selects refused for a LIMIT whose ORDER BY can tie"]++
			}
		}
		if hasReturning(a.src) {
			counts["statements with RETURNING"]++
			switch {
			case a.state == succeeded && a.query && len(a.answer.rows) > 0 && a.tx == nil:
				counts["statements with RETURNING of their own that gave rows"]++
			case a.state == succeeded && a.query && len(a.answer.rows) > 0 && a.tx.end == "rolled back":
				counts["statements with RETURNING that gave rows in a transaction that was rolled back"]++
			case a.state == succeeded && a.query && len(a.answer.rows) > 0:
				counts["statements with RETURNING that gave rows in a transaction"]++
			case a.state == sqliteFailed:
				counts["statements with RETURNING with SQLite's error"]++
			case a.state == failed && a.query && a.tx == nil && a.position != "":
				// It failed after its write transaction began, with an error of the core or of its context,
				// which is mostly that of its commit.
				counts["statements with RETURNING of their own through Query that failed in their write transaction"]++
			case a.state == unknown && a.query:
				counts["statements with RETURNING of their own through Query whose outcome is unknown"]++
			}
		}
		if r.q.Profile() == stmttest.Params {
			outcome := outcomeKind(a.answer)
			switch {
			case a.state == skipped && a.call.Refusal != "":
				counts["params: refused: "+a.call.Refusal]++
			case a.state == skipped || a.state == succeeded || a.state == sqliteFailed:
				stmttest.ParamKinds(a.call, outcome, func(kind string) { counts["params: "+kind]++ })
			}
		}
		if s != nil && subqueried(s) {
			for _, what := range subqueryKinds(a, s, kind) {
				counts[what]++
			}
		}
		if s != nil && expressed(s) {
			for _, what := range arithmeticKinds(a, kind) {
				counts[what]++
			}
		}
		if a.answer.dflt != nil {
			counts["inserts with an evaluation error of a default: "+a.answer.dflt.Err.Kind.Error()]++
		}
		if set, where := randomSites(s); set || where {
			what := map[bool]string{true: "statements with randomblob in SET", false: "statements with randomblob in WHERE"}[set]
			switch {
			case a.state == succeeded && (isChange(s) && !a.unchanged || a.query && len(a.answer.rows) > 0):
				counts[what+" that found rows"]++
			case a.state == succeeded && (isChange(s) || a.query):
				// A select through Exec read no row, whatever it found.
				counts[what+" that found no row"]++
			case a.answer.eval != nil:
				counts[what+" that failed: "+a.answer.eval.Kind.Error()]++
			case a.typeRefused:
				counts[what+" refused for the type"]++
			}
		}
		if a.state == skipped && a.answer.err == "not supported" {
			stmttest.GroupRefusal(a.src, func(kind string) { counts[kind]++ })
		}
		if sel, ok := s.(*stmt.Select); ok && sel.HasAggregate() {
			switch {
			case a.state == succeeded:
				if !a.query {
					counts["count(*) selects that succeeded through Exec"]++
				}
			case a.answer.eval != nil:
				counts["count(*) selects that failed with an evaluation error"]++
			case a.state == sqliteFailed && strings.Contains(a.answer.err, "misuse of aggregate:"):
				counts["count(*) selects with SQLite misuse of aggregate in WHERE"]++
			case a.state == skipped && a.answer.err == "not supported":
				if strings.Contains(a.answer.message, ": alias in WHERE ") {
					counts["count(*) selects refused for alias in WHERE"]++
				}
			}
		} else if s == nil && a.state == skipped && a.answer.err == "not supported" {
			if strings.Contains(a.answer.message, ": second aggregate in WHERE") {
				counts["count(*) selects refused for second aggregate in WHERE"]++
			} else if stmttest.IsAggregateRefused(a.src) {
				counts["texts with aggregate that s4ql does not support"]++
			}
		} else if stmttest.HasAggregateIn(s) && a.state == sqliteFailed && strings.Contains(a.answer.err, "misuse of aggregate function") {
			counts["aggregate misuse in non-aggregate statements"]++
		}
		if hasValueFirst(s) {
			counts["statements with a value on the left"]++
			switch {
			case a.state == succeeded && (isChange(s) && !a.unchanged || a.query && len(a.answer.rows) > 0):
				counts["statements with a value on the left that found rows"]++
			case a.state == sqliteFailed:
				counts["statements with a value on the left with SQLite's error"]++
			}
			if a.access == "primary_key" || a.access == "index" {
				counts["statements with a value on the left read by a key or an index"]++
			}
		}
	}
	counts["indexes dropped while the rows of a query that read by them were open"] = r.droppedUnder()
	counts["committed writes"] = len(r.committed)
	for _, tx := range r.txs {
		counts[map[bool]string{false: "write transactions", true: "read-only transactions"}[tx.readOnly]]++
		if tx.end != "" {
			counts["transactions "+tx.end]++
		}
		counts["statements in a transaction"] += len(tx.stmts)
	}
	log := r.readLog()
	counts["commits"] = len(log)
	if r.w.turns {
		r.countTurns(log, counts)
	}
	counts["rows of several columns"] = r.wide
	counts["NULL values in the log"] = r.nulls
	counts["values of a default in the log"] = r.defaults
	counts["create tables with a default in the log"] = r.defaultTables
	counts["create tables with a default expression in the log"] = r.expressionTables
	counts["commits of an insert that computed a default expression"] = r.computedDefaults
	for _, c := range log {
		if slices.ContainsFunc(c.notes, func(note string) bool { _, given := r.noteOf(note); return len(given) > 0 }) {
			counts["commits with a parameter"]++
		}
		if len(c.notes) > 1 {
			counts["commits of more than one statement"]++
		}
	}
	for what, n := range severalKinds(r, log) {
		counts[what] += n
	}
	return counts
}

func uniqueSpelling(got, want string) bool {
	const prefix = "19/1555: UNIQUE constraint failed: "
	return strings.HasPrefix(got, prefix) && strings.HasPrefix(want, prefix) && got != want && strings.EqualFold(got, want)
}

func returningSpelling(got, want answer) bool {
	// In seed 9490 the declarations differ in the spelling of the
	// integer type as well as the case of the names.
	columns := func(s string) string { return strings.ReplaceAll(s+", ", " INT, ", " INTEGER, ") }
	if got.err != "" || want.err != "" || got.columns == want.columns || !strings.EqualFold(columns(got.columns), columns(want.columns)) {
		return false
	}
	got.columns = want.columns
	return got.String() == want.String()
}

// countTurns measures actual changes of writer in the log. Match each
// schema change to the peer's next use, ignoring refusals and aborted writes.
func (r *run) countTurns(log []logCommit, counts map[string]int) {
	last := ""
	for _, c := range log {
		if len(c.notes) == 0 {
			last = ""
			continue
		}
		a, _ := r.noteOf(c.notes[0])
		if a == nil {
			last = ""
			continue
		}
		if last != "" && last != a.node {
			counts["turns: commit following the other live instance"]++
		}
		last = a.node
	}
	var removed, created, indexed, dropped string
	used := map[string]bool{}
	for _, a := range r.order {
		if a.state != succeeded || a.nothing || a.tx != nil && a.tx.end != "committed" {
			continue
		}
		switch s := stmtOf(a.src).(type) {
		case *stmt.DropTable:
			if s.Table.Fold() == "relay" {
				removed, created, indexed, dropped = a.node, "", "", ""
			}
		case *stmt.CreateTable:
			if s.Table.Fold() == "relay" {
				if removed != "" {
					created = a.node
				}
				removed = ""
			}
		case *stmt.Insert:
			if s.Table.Fold() == "relay" {
				if created != "" && created != a.node {
					// Only the first peer insert can establish a return
					// to a table used before this incarnation.
					if used[a.node] {
						counts["turns: insert after the other instance recreated the table"]++
					}
					created = ""
				}
				used[a.node] = true
			}
		case *stmt.CreateIndex:
			if s.Index.Fold() == "relay_v" {
				indexed, dropped = a.node, ""
			}
		case *stmt.DropIndex:
			if s.Index.Fold() == "relay_v" {
				dropped, indexed = a.node, ""
			}
		case *stmt.Select:
			if s.Table.Fold() != "relay" || a.partial {
				continue
			}
			if indexed != "" && indexed != a.node && a.access == "index" && a.index == "relay_v" {
				counts["turns: read after the other instance created an index"]++
				indexed = ""
			}
			if dropped != "" && dropped != a.node && a.access != "index" {
				counts["turns: read after the other instance dropped an index"]++
				dropped = ""
			}
		}
	}
}

// severalKinds of the texts of several statements of the run r, whose log is log, for [tallyOf]: the
// texts, by how they ended, outside a transaction and in one; those refused before any statement
// ran; those whose call did not return, because their instance crashed, after a statement of them
// succeeded; and those outside a transaction with a commit of one statement and of two or more. The
// statements that did not run after one that failed are the state "not run".
func severalKinds(r *run, log []logCommit) map[string]int {
	counts := map[string]int{}
	inLog := map[uint64]int{}
	for k, c := range log {
		for _, note := range c.notes {
			if m := idPattern.FindStringSubmatch(note); m != nil {
				id, _ := strconv.ParseUint(m[1], 10, 64)
				inLog[id] = k + 1
			}
		}
	}
	for _, text := range r.texts {
		where := map[bool]string{false: " of their own", true: " in a transaction"}[text.tx != nil]
		counts["texts of several statements"+where]++
		ran := slices.ContainsFunc(text.attempts, func(a *attempt) bool { return a.state == succeeded })
		switch {
		case text.refused:
			counts["texts of several statements refused before any statement ran"]++
		case !text.returned && ran:
			counts["texts of several statements whose call did not return after a statement succeeded"]++
		case !text.returned:
		case text.err == nil:
			counts["texts of several statements that ran to their end"+where]++
		case ran:
			failed := text.attempts[min(max(text.failedAt, 0), len(text.attempts)-1)]
			counts["texts of several statements that failed after a statement succeeded"+where]++
			counts[fmt.Sprint("texts of several statements that failed after a statement succeeded, as ", failed.state)]++
		default:
			counts["texts of several statements that failed at their first statement"+where]++
		}
		commits := 0
		for _, a := range text.attempts {
			if inLog[a.id] > 0 {
				commits++
			}
		}
		switch {
		case text.tx != nil:
		case commits == 1:
			counts["texts of several statements with one commit"]++
		case commits > 1:
			counts["texts of several statements with a commit of each of two statements or more"]++
		}
	}
	return counts
}

// errorNames match the names in SQLite's errors, which [errorKind] leaves out.
var errorNames = []*regexp.Regexp{
	regexp.MustCompile(`(?s)^(index ).*( already exists)$`),
	regexp.MustCompile(`(?s)^(there is already a table named ).*()$`),
	regexp.MustCompile(`(?s)^(table ).*( has no column named ).*()$`),
	regexp.MustCompile(`(?s)^([^:]*: ).*()$`),
}

// errorKind of the text of SQLite's error err, as an attempt's answer gives it: its codes and its
// message without the names in it, so that errors of one kind count together.
func errorKind(err string) string {
	codes, message, _ := strings.Cut(err, ": ")
	for _, re := range errorNames {
		if m := re.FindStringSubmatch(message); m != nil {
			message = strings.Join(m[1:], "…")
			break
		}
	}
	return codes + ": " + message
}

// droppedUnder is the number of queries that read by an index, gave their rows, and were read to
// their end, while a drop index of the index committed on their node: one of its own that started
// and returned in that time, or one of a transaction whose commit was called and returned in it.
// Those rows are compared with SQLite on the state that the query saw, which holds the index.
func (r *run) droppedUnder() int {
	var drops []*attempt
	for _, a := range r.order {
		if s, _ := stmt.Check(a.src); a.state == succeeded && a.index != "" {
			if _, ok := s.(*stmt.DropIndex); ok && (a.tx == nil || a.tx.end == "committed") {
				drops = append(drops, a)
			}
		}
	}
	var n int
	for _, q := range r.order {
		if !q.query || q.state != succeeded || q.partial || q.access != "index" {
			continue
		}
		if slices.ContainsFunc(drops, func(d *attempt) bool {
			start, stop := d.start, d.stop
			if d.tx != nil {
				start, stop = d.tx.ending, d.tx.stop
			}
			return d.node == q.node && fold(d.index) == fold(q.index) && q.start < start && stop < q.stop
		}) {
			n++
		}
	}
	return n
}

// simCell is a number of seeds of a profile that [TestSimulation] runs in an environment.
type simCell struct {
	profile *stmttest.Profile
	seeds   int
}

// differs reports whether the answer of the statement a of the simulation differs from want,
// SQLite's answer on the database of o to the text src of the statement with the arguments args, as
// [run.flattened] gives them: for a query of a select with ORDER BY or LIMIT that both answer with
// rows, as [ordered.compare] says, and otherwise by their texts, as [answer.String] gives them.
func differs(t testing.TB, o *oracle, a *attempt, src string, args []any, want answer) bool {
	t.Helper()
	if s, _ := stmt.Check(src); a.query && a.answer.err == "" && want.err == "" {
		if sel, ok := s.(*stmt.Select); ok && (sel.OrderBy != nil || sel.Limited()) {
			return rowsDiffer(a.answer, want) != ""
		}
	}
	return a.answer.String() != want.String()
}

// simEnvironment is an environment of [TestSimulation]: see [simEnvironments].
type simEnvironment struct {
	name    string
	w       workload
	first   uint64
	cells   []simCell
	noLease float64
}

// simEnvironments are the environments of [TestSimulation], each with the number of the first seed
// of each profile that it runs, so that no two environments, and neither [TestDifferential] nor the
// planted bugs, run the same sequences; its cells, each a profile and the number of its seeds; and
// the largest share of its statements that may be refused for want of the lease, about twice what
// its seeds gave on 2026-11-21, 0.034, 0.106, and 0.032. Each profile runs in the default and, but for
// unionorder, bodychains, and orderedsums, in the hammer environment. Idle runs five profiles, and turns runs computed, addcolumn, and schema. The three cells of
// the mixed profile, the only one in which every area meets the others, hold 100 seeds, two thirds
// of the 150 of the one sequence of all areas before the profiles. A cell that is added to an
// environment adds to what the environment reaches, and takes nothing from another cell.
var simEnvironments = []simEnvironment{
	{"default", *defaultWorkload, 100_000, []simCell{{stmttest.Mixed, 34}, {stmttest.Tables, 6}, {stmttest.Where, 6}, {stmttest.Changes, 8}, {stmttest.Indexes, 10},
		{stmttest.Exists, 6}, {stmttest.Defaults, 6}, {stmttest.ValueFirst, 6}, {stmttest.Transactions, 6}, {stmttest.Arguments, 6}, {stmttest.Order, 6}, {stmttest.Returning, 6}, {stmttest.Subquery, 8},
		{stmttest.Arithmetic, 8}, {stmttest.Several, 30}, {stmttest.TextFunctions, 8}, {stmttest.Upserts, 8}, {stmttest.SelectList, 10}, {stmttest.Computed, 8}, {stmttest.Aggregates, 100}, {stmttest.Joins, 40}, {stmttest.Distinct, 40}, {stmttest.Time, 20}, {stmttest.Inserts, 20}, {stmttest.Or, 40}, {stmttest.Joins3, 40}, {stmttest.Conditional, 30}, {stmttest.TextFns, 30}, {stmttest.CountDistinct, 40}, {stmttest.CTE, 40}, {stmttest.ReturningExprs, 40}, {stmttest.Like, 40}, {stmttest.ValuesExprs, 40}, {stmttest.InSubquery, 40}, {stmttest.Keys, 40}, {stmttest.Windows, 40}, {stmttest.AddColumns, 40}, {stmttest.Unique, 90}, {stmttest.Union, 40}, {stmttest.CorrelatedSubqueries, 40}, {stmttest.ForeignKeys, 40}, {stmttest.Schema, 40}, {stmttest.JSON, 40}, {stmttest.Nested, 40}, {stmttest.DropColumns, 40}, {stmttest.InsertErrors, 40}, {stmttest.Snapshots, 40}, {stmttest.UniqueOrder, 40}, {stmttest.InLookups, 40}, {stmttest.Accesses, 40}, {stmttest.Params, 20}, {stmttest.InsertSelect, 40}, {stmttest.AlterRename, 40}, {stmttest.KeyUpdates, 40}, {stmttest.Forward, 60}, {stmttest.BodyJoins, 40}, {stmttest.BodyAnswers, 40}, {stmttest.Crossed, 40}, {stmttest.UnionOrder, 40}, {stmttest.InsertOrder, 40}, {stmttest.LimitText, 40}, {stmttest.BodyChain, 40}, {stmttest.OrderedSums, 40}, {stmttest.RowOrder, 40}, {stmttest.Ordered, 40}}, 0.07},
	{"idle", idleWorkload, 200_000, []simCell{{stmttest.Mixed, 33}, {stmttest.Changes, 8}, {stmttest.Indexes, 10}, {stmttest.Exists, 6}, {stmttest.Transactions, 12}}, 0.2},
	{"hammer", *hammerWorkload, 300_000, []simCell{{stmttest.Mixed, 33}, {stmttest.Tables, 8}, {stmttest.Where, 10}, {stmttest.Changes, 6}, {stmttest.Indexes, 10},
		{stmttest.Exists, 6}, {stmttest.Defaults, 6}, {stmttest.ValueFirst, 10}, {stmttest.Transactions, 6}, {stmttest.Arguments, 6}, {stmttest.Order, 6}, {stmttest.Returning, 16}, {stmttest.Subquery, 20},
		{stmttest.Arithmetic, 12}, {stmttest.Several, 12}, {stmttest.TextFunctions, 12}, {stmttest.Upserts, 12}, {stmttest.SelectList, 30}, {stmttest.Computed, 12}, {stmttest.Aggregates, 25}, {stmttest.Joins, 40}, {stmttest.Distinct, 40}, {stmttest.Time, 20}, {stmttest.Inserts, 20}, {stmttest.Or, 40}, {stmttest.Joins3, 40}, {stmttest.Conditional, 30}, {stmttest.TextFns, 30}, {stmttest.CountDistinct, 40}, {stmttest.CTE, 40}, {stmttest.ReturningExprs, 40}, {stmttest.Like, 40}, {stmttest.ValuesExprs, 60}, {stmttest.InSubquery, 40}, {stmttest.Keys, 40}, {stmttest.Windows, 40}, {stmttest.AddColumns, 40}, {stmttest.Unique, 40}, {stmttest.Union, 40}, {stmttest.CorrelatedSubqueries, 40}, {stmttest.ForeignKeys, 50}, {stmttest.Schema, 65}, {stmttest.JSON, 40}, {stmttest.Nested, 40}, {stmttest.DropColumns, 70}, {stmttest.InsertErrors, 40}, {stmttest.Snapshots, 40}, {stmttest.UniqueOrder, 70}, {stmttest.InLookups, 50}, {stmttest.Accesses, 40}, {stmttest.Params, 20}, {stmttest.InsertSelect, 40}, {stmttest.AlterRename, 40}, {stmttest.KeyUpdates, 40}, {stmttest.Forward, 40}, {stmttest.BodyJoins, 40}, {stmttest.BodyAnswers, 40}, {stmttest.Crossed, 40}, {stmttest.Ordered, 40}, {stmttest.LimitText, 40}, {stmttest.InsertOrder, 40}, {stmttest.RowOrder, 40}}, 0.06},
	{"turns", *turnsWorkload, 400_000, []simCell{{stmttest.Computed, 20}, {stmttest.AddColumns, 20}, {stmttest.Schema, 20}}, 0.25},
}

// everyCell gives the names of the cells of [simEnvironments], such as hammer/json, which are those of
// the runs of [TestSimulation].
func everyCell() []string {
	var names []string
	for _, c := range simEnvironments {
		for _, cell := range c.cells {
			names = append(names, c.name+"/"+cell.profile.Name)
		}
	}
	return names
}

// TestSimulation runs each environment of [simEnvironments] on seeds of the profiles of its
// cells, repeating the first seed of each to check that its traces agree.
// What must be reached is in testdata/reached/TestSimulation, as [stmttest.Reached] says, where a run
// is a cell, such as hammer/json: by the seeds of each cell, and by those of each environment
// together, every kind of outcome, of fault of the store, and of event of the files of kinds there,
// which [tallyOf] counts, at least a third as often as when the counts were written, so that the test
// fails when a kind stops happening; and the integrity checks of the caches exactly, since every seed
// runs each. S4QL_RECOUNT=1 writes the counts of the cells that ran again. The cells of a file of
// kinds together must reach each kind at least as often as the number before it, which is written by
// hand, so that a recount cannot lower a floor. And at most the share noLease of the statements of an
// environment may be refused for want of the lease, so that the test fails when most statements no
// longer reach a transaction. The seeds are the same in every run, so the counts are too.
//
// With S4QL_ENGINE_SIM_SEEDS, each cell takes that sample size in place of its own.
// The hammer cell of aggregates runs twice the sample in either case. For breadth,
// the test checks the least numbers alone, if each cell runs as many seeds as its own at least, and
// so those of the file among them. Under -short, the race detector, or the address sanitizer, a cell
// runs a tenth of its seeds, one at least, the first seed of three cells of each environment runs
// twice, and the test checks no count. With the flag -replay, it replays that one seed instead: see
// [replaySeed].
//
// With S4QL_TEST_SHARD or S4QL_PROFILES, each environment runs only its cells of the profiles of that
// shard, as [profileShare] gives them, or of those names, on the same seeds. The test then checks
// what is required of these cells, and what is required of a whole environment, or of all cells,
// only where they are all there. The same holds for a run with a filter that leaves out some cells
// or some of their seeds. See [testshard].
func TestSimulation(t *testing.T) {
	if *replay != "" {
		replaySeed(t)
		return
	}
	for _, p := range stmttest.Profiles {
		if !slices.ContainsFunc(simEnvironments, func(e simEnvironment) bool {
			return slices.ContainsFunc(e.cells, func(c simCell) bool { return c.profile == p })
		}) {
			t.Fatalf("no environment runs the profile %v", p.Name)
		}
	}
	costs, ok := profileCosts(t)
	if !ok {
		return
	}
	shard := testshard.Get(t)
	share := stmttest.Chosen(t, profileShare(shard, costs, t.Name()))
	merged, merging := stmttest.MergedRuns(t)
	holds := func(c simCell) bool { return slices.Contains(share, c.profile) }
	// runs are what the cells reached whose seeds all ran.
	runs := map[string]tally{}
	// fewer are the cells of runs that ran fewer seeds than their own.
	var fewer []string
	pins := pinnedExamples(t)
	for _, c := range simEnvironments {
		if merging {
			// What every shard reached, in place of a run of the seeds.
			counts := map[string]int{}
			for _, cell := range c.cells {
				name := c.name + "/" + cell.profile.Name
				runs[name] = merged[name]
				for kind, v := range merged[name] {
					counts[kind] += v
				}
			}
			checkLeases(t, c, counts)
			continue
		}
		if !slices.ContainsFunc(c.cells, holds) {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			var seqs []sequenceRun
			// twice are the seeds that run twice, for the same trace.
			twice := map[uint64]bool{}
			of := map[string]tally{}
			short := map[string]bool{}
			for i, cell := range c.cells {
				if !holds(cell) {
					continue
				}
				of[cell.profile.Name] = tally{}
				n := simSeeds(t, cell.seeds)
				if slow() {
					n = max(n/10, 1)
				}
				if n < uint64(cell.seeds) {
					short[cell.profile.Name] = true
				}
				// A tied scan with a pinned prefix and a grouped DELETE
				// after earlier writes can each be rare in one sample.
				if cell.profile == stmttest.Aggregates && c.name == "hammer" {
					n *= 2
				}
				for k := range n {
					seed := cell.profile.Seed(c.first + k)
					seqs = append(seqs, sequenceRun{run: cell.profile.Name, seed: seed})
					twice[seed] = k == 0 && (i < 3 || !slow())
				}
				if !slow() && !short[cell.profile.Name] {
					for _, s := range pins.Extra("TestSimulation", c.name+"/"+cell.profile.Name, cell.profile.Seed(c.first+n)) {
						seqs = append(seqs, sequenceRun{run: cell.profile.Name, seed: s})
					}
				}
			}
			seeds := len(seqs)
			runSequences(t, seqs, of, func(t *testing.T, seed uint64, y tally) string {
				s := simulate(t, seed, c.w)
				if v := s.violations(); len(v) > 0 {
					return fmt.Sprintf("seed %v: %v\nreplay it with: %v", seed, strings.Join(v, "\n"), replayCommand(seed, "-workload", c.name))
				}
				maps.Copy(y, tallyOf(s))
				if twice[seed] {
					again := simulate(t, seed, c.w)
					is.True(t, slices.Equal(s.lines, again.lines), fmt.Sprint("seed ", seed, " gives two traces; replay it with: ", replayCommand(seed, "-workload", c.name)))
				}
				return ""
			})
			checkForms(t, of)
			if t.Failed() {
				return
			}
			counts := map[string]int{}
			for name, y := range of {
				runs[c.name+"/"+name] = y
				if short[name] {
					fewer = append(fewer, c.name+"/"+name)
				}
				for kind, v := range y {
					counts[kind] += v
				}
			}
			t.Logf("%v seeds: %v", seeds, counts)
			if slow() || len(of) < len(c.cells) {
				return
			}
			checkLeases(t, c, counts)
		})
	}
	switch {
	case t.Failed():
		return
	case slow() || len(fewer) > 0:
		t.Logf("NOT CHECKED: what the seeds reach, in a run of a part of the seeds of the cells %v", fewer)
		noRecount(t)
	default:
		checkReached(t, everyCell(), runs, os.Getenv("S4QL_ENGINE_SIM_SEEDS") != "")
		if os.Getenv("S4QL_ENGINE_SIM_SEEDS") == "" {
			stmttest.SaveRuns(t, shard, share, runs)
		}
	}
}

// checkLeases checks that the seeds of the environment refuse no more of the statements for want of
// the lease than its share noLease, by the counts of what they reach.
func checkLeases(t *testing.T, c simEnvironment, counts map[string]int) {
	t.Helper()
	if share := float64(counts["failed: no lease"]) / float64(counts["statements"]); !(share <= c.noLease) {
		t.Errorf("the seeds of %v refuse %v of %v statements for want of the lease, %.2f of them, and at most %v were expected: most statements must reach a transaction", c.name, counts["failed: no lease"], counts["statements"], share, c.noLease)
	}
}

// The flags of the test binary that replay one seed of [TestSimulation]: see [replaySeed].
var (
	replay         = flag.String("replay", "", "replay this one seed in TestSimulation, and nothing else, and log its trace")
	replayWorkload = flag.String("workload", "default", "workload of the replay: default, hammer, idle, held, or turns")
	replayBug      = flag.String("bug", "", "planted bug of the replay")
	replayOnce     = flag.Bool("once", false, "leave the run of each select in both directions out of the replay")
)

// replaySeed runs the seed of the flag -replay, with the profile of the seed, of the workload of
// the flag -workload, with the bug of the flag -bug and without what -once leaves out, and logs its
// trace. [replayCommand] gives the command.
func replaySeed(t *testing.T) {
	t.Helper()
	seed, err := strconv.ParseUint(*replay, 10, 64)
	is.NotError(t, err)
	w := replayWork(t, *replayWorkload)
	if *replayBug != "" {
		w.bugs = []string{*replayBug}
	}
	w.once = *replayOnce
	s := simulate(t, seed, w)
	for _, line := range s.lines {
		t.Log(line)
	}
	for _, v := range s.violations() {
		t.Error(v)
	}
}

func replayWork(t *testing.T, name string) workload {
	t.Helper()
	w := *defaultWorkload
	switch name {
	case "default":
	case "hammer":
		w = *hammerWorkload
	case "idle":
		w = idleWorkload
	case "held":
		w = heldWorkload
	case "turns":
		w = *turnsWorkload
	default:
		t.Fatalf("no workload is named %v", name)
	}
	return w
}

// replayCommand is the command that replays the seed with [replaySeed], with the flags that choose
// the workload and the bug, such as "-workload", "hammer", and the race detector or the address
// sanitizer if the test binary has one, which change what a run does.
func replayCommand(seed uint64, flags ...string) string {
	var mode string
	if raceEnabled {
		mode = "-race "
	}
	if asanEnabled {
		mode = "-asan "
	}
	return "go test " + mode + "-run '^TestSimulation$' -v ./internal/engine/ -replay " + fmt.Sprint(seed) + " " + strings.Join(flags, " ")
}

// cleanRuns shares only the violations of the runs without a planted bug.
// Each workload has one fixed address and the seed determines the profile
// through [stmttest.ProfileOf]. A new test invocation starts with an empty cache.
type cleanRuns struct {
	simulate func(*testing.T, uint64, workload) simulation
	results  sync.Map // from cleanSeed to *cleanResult
}

type cleanSeed struct {
	w    *workload
	seed uint64
}

type cleanResult struct {
	once       sync.Once
	violations []string
}

func (c *cleanRuns) violations(t *testing.T, seed uint64, w *workload) []string {
	t.Helper()
	v, _ := c.results.LoadOrStore(cleanSeed{w, seed}, new(cleanResult))
	result := v.(*cleanResult)
	result.once.Do(func() {
		clean := *w
		clean.bugs = nil
		result.violations = c.simulate(t, seed, clean).violations()
	})
	return result.violations
}

// failures of the first n seeds of the profile p in the workload w without a bug, one for each seed that has any.
func (c *cleanRuns) failures(t *testing.T, w *workload, replay string, p *stmttest.Profile, n uint64) []string {
	t.Helper()
	var failures []string
	for k := range n {
		seed := p.Seed(k)
		if v := c.violations(t, seed, w); len(v) > 0 {
			failures = append(failures, cleanFailure(seed, v, replay, w.once))
		}
	}
	return failures
}

// cleanFailure says what the seed finds without a bug in the workload that the flag -workload calls replay, with or without what the
// flag -once leaves out.
func cleanFailure(seed uint64, violations []string, replay string, once bool) string {
	return fmt.Sprintf("seed %v fails without a planted bug: %v\nreplay it with: %v", seed, strings.Join(violations, "\n"), replayCommand(seed, "-workload", replay, fmt.Sprint("-once=", once)))
}

func TestCleanRuns(t *testing.T) {
	clean := cleanRuns{simulate: simulate}
	emptyRow, outsideTx := *hammerWorkload, *hammerWorkload
	emptyRow.bugs, outsideTx.bugs = []string{"countNoEmptyRow"}, []string{"countOutsideTx"}
	// Nine in ten seeds of the profile find countNoEmptyRow, and which ones do changes with its statements, so this takes
	// the first one that does.
	var k uint64
	for k < 20 && len(simulate(t, stmttest.Aggregates.Seed(k), emptyRow).violations()) == 0 {
		k++
	}
	for _, test := range []struct {
		seed uint64
		w    workload
	}{{stmttest.Aggregates.Seed(k), emptyRow}, {7027, outsideTx}, {19, outsideTx}} {
		t.Run(fmt.Sprint(test.seed, "/", test.w.bugs[0]), func(t *testing.T) {
			seed, w := test.seed, test.w
			fresh := simulate(t, seed, *hammerWorkload).violations()
			is.Equal(t, 0, len(fresh))
			is.True(t, len(simulate(t, seed, w).violations()) > 0)
			for range 2 {
				t.Run("clean", func(t *testing.T) {
					t.Parallel()
					is.EqualSlice(t, fresh, clean.violations(t, seed, &w))
				})
			}
		})
	}
}

func TestCleanRuns_distinctFailures(t *testing.T) {
	var calls atomic.Int32
	clean := cleanRuns{simulate: func(t *testing.T, seed uint64, w workload) simulation {
		t.Helper()
		calls.Add(1)
		return simulation{err: fmt.Errorf("seed %d with %d callers", seed, w.callers)}
	}}
	t.Cleanup(func() { is.Equal(t, int32(3), calls.Load()) })
	for _, key := range []cleanSeed{{hammerWorkload, 1}, {hammerWorkload, 2}, {defaultWorkload, 1}} {
		want := fmt.Sprintf("scheduler: seed %d with %d callers", key.seed, key.w.callers)
		for range 2 {
			t.Run(want, func(t *testing.T) {
				t.Parallel()
				is.EqualSlice(t, []string{want}, clean.violations(t, key.seed, key.w))
			})
		}
	}
}

// nightShares gives the indexes of cells out to shares, each of one cell, and says what each costs: the seconds of its
// indexes, and as much as the mean of them for the control of the cell, which every share runs. A share takes at most
// what each of the shards has on average without the controls, unless one index takes more. There are at least as many shares as
// shards, unless there are fewer indexes.
func nightShares[C comparable](cells []C, seconds []float64, shards int) (shares [][]int, costs []float64) {
	var order []C
	of := map[C][]int{}
	total := 0.0
	for i, c := range cells {
		if of[c] == nil {
			order = append(order, c)
		}
		of[c] = append(of[c], i)
		total += seconds[i]
	}
	for most := max(total/float64(shards), 1); ; most /= 2 {
		shares, costs = nil, nil
		for _, c := range order {
			sum := 0.0
			for _, i := range of[c] {
				sum += seconds[i]
			}
			mean := sum / float64(len(of[c]))
			for k, i := range of[c] {
				last := len(shares) - 1
				if k == 0 || costs[last]+max(seconds[i], 0.1) > most {
					shares, costs = append(shares, nil), append(costs, mean)
					last++
				}
				shares[last] = append(shares[last], i)
				costs[last] += seconds[i]
			}
		}
		if len(shares) >= min(shards, len(cells)) {
			return shares, costs
		}
	}
}

func TestNightShares(t *testing.T) {
	cells := strings.Split("a b a a c a a b a a a", " ")
	seconds := []float64{1, 5, 1, 1, 30, 1, 1, 5, 1, 1, 1}

	t.Run("should split a cell that costs more than a shard has, or for a shard without a share, and count its control for each share", func(t *testing.T) {
		shares, costs := nightShares(cells, seconds, 4)
		is.Equal(t, "[[0 2 3 5 6 8 9 10] [1] [7] [4]]", fmt.Sprint(shares))
		is.EqualSlice(t, []float64{9, 10, 10, 60}, costs)

		shares, costs = nightShares(cells, seconds, 5)
		is.Equal(t, "[[0 2 3] [5 6 8] [9 10] [1] [7] [4]]", fmt.Sprint(shares))
		is.EqualSlice(t, []float64{4, 4, 3, 10, 10, 60}, costs)

		shares, _ = nightShares(cells, seconds, 1)
		is.Equal(t, "[[0 2 3 5 6 8 9 10] [1 7] [4]]", fmt.Sprint(shares))
	})

	t.Run("should give every index to one share of its cell, and each shard a share where there are as many indexes", func(t *testing.T) {
		for shards := 1; shards <= 20; shards++ {
			shares, costs := nightShares(cells, seconds, shards)
			is.Equal(t, len(shares), len(costs))
			is.True(t, len(shares) >= min(shards, len(cells)), fmt.Sprintf("%v shares for %v shards", len(shares), shards))
			var all []int
			for _, share := range shares {
				for _, i := range share {
					is.Equal(t, cells[share[0]], cells[i])
				}
				all = append(all, share...)
			}
			slices.Sort(all)
			is.EqualSlice(t, []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, all)
		}
	})

	t.Run("should give no share for no index", func(t *testing.T) {
		shares, _ := nightShares([]string{}, nil, 3)
		is.Equal(t, 0, len(shares))
	})
}

func TestCleanRuns_failures(t *testing.T) {
	t.Run("should name each seed that fails once, with its violations or its panic, and go on after it", func(t *testing.T) {
		p := stmttest.BodyJoins
		var ran []uint64
		clean := cleanRuns{simulate: func(t *testing.T, seed uint64, w workload) simulation {
			t.Helper()
			ran = append(ran, seed)
			var s simulation
			synctest.Test(t, func(t *testing.T) {
				world := sim.New(seed, sim.Options{})
				s.err = world.Run(func(ctx context.Context) {
					world.Go(ctx, "worker", func(context.Context) {
						if seed == p.Seed(1) {
							panic("the engine has a fault")
						}
					})
				})
			})
			is.Equal(t, seed == p.Seed(1), s.panicked())
			if seed == p.Seed(2) {
				s.r = &run{violations: []string{"first", "second"}}
			}
			return s
		}}
		for range 2 {
			failures := clean.failures(t, defaultWorkload, "default", p, 4)
			is.Equal(t, 2, len(failures))
			is.True(t, strings.HasPrefix(failures[0], fmt.Sprintf("seed %v fails without a planted bug: scheduler: task worker panicked: the engine has a fault\n", p.Seed(1))), failures[0])
			is.True(t, strings.Contains(failures[0], "TestCleanRuns_failures"), failures[0])
			is.Equal(t, fmt.Sprintf("seed %v fails without a planted bug: first\nsecond\nreplay it with: %v", p.Seed(2), replayCommand(p.Seed(2), "-workload", "default", "-once=false")), failures[1])
		}
		is.EqualSlice(t, []uint64{p.Seed(0), p.Seed(1), p.Seed(2), p.Seed(3)}, ran)
	})
}

// shiftOf names what is wrong with the time in the violation v of a run of [stmttest.Time] or of
// [stmttest.ValuesExprs]: the kind of the statement that gave it, or "row" for a row of a commit, and
// how the engine's values differ from those of SQLite, such as "update: a moment later". It reads each date, time, number, and hex of a
// text on both sides, and gives "" where v does not hold two sides, or holds another difference.
func shiftOf(v string) string {
	kind := "row"
	if m := regexp.MustCompile(`"(select|insert|update|delete)\b`).FindStringSubmatch(v); m != nil {
		kind = m[1]
	} else if strings.Contains(v, "insert computing a default") {
		kind = "insert"
	}
	got, want := "", ""
	after := func(s, mark string) string {
		_, rest, ok := strings.Cut(s, mark)
		if !ok {
			return ""
		}
		return rest
	}
	if a, b, ok := strings.Cut(v, " in SQLite, and its caller read "); ok {
		want, got = after(after(a, "the rows of RETURNING "), "rows ["), after(b, "rows [")
	} else if a, b, ok := strings.Cut(v, ", and SQLite holds "); ok {
		got, want = after(a, "it upserts the row "), after(b, "rows [")
	} else if a, b, ok := strings.Cut(v, "], and by the rules ["); ok {
		got, want = after(a, "the insert gives the rows ["), b
	} else if a, b, ok := strings.Cut(v, ", and the rules, in their order, "); ok {
		got, want = after(a, "and the engine gives the rows "), b
	} else if a, b, ok := strings.Cut(v, " before its failure, and the rules "); ok {
		got, want = after(a, "and the engine gives the rows "), b
	} else if a, b, ok := strings.Cut(v, ", and in SQLite columns "); ok {
		got, want = after(a[strings.LastIndex(a, " gives columns ")+1:], "rows ["), after(b, "rows [")
	} else if a, b, ok := strings.Cut(v, "\nand SQLite\n"); ok {
		got, want = after(a, "rows ["), after(b, "rows [")
	}
	if got == "" || want == "" {
		return ""
	}
	tokens := func(s string) []string {
		s = regexp.MustCompile(`\b(3[0-9A]|2[0D]|54)([2-5][0-9A-F]){7,}\b`).ReplaceAllStringFunc(s, func(h string) string {
			if b, err := hex.DecodeString(h); err == nil {
				return string(b)
			}
			return h
		})
		return regexp.MustCompile(`-?[0-9]{3,4}-[0-9]{2}-[0-9]{2}( [0-9:]{8}(\.[0-9]{3})?)?|[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{3})?|real [^,"\] ]+|-?[0-9]+(\.[0-9]{3})?`).FindAllString(s, -1)
	}
	// at gives the milliseconds of a token, and its layout, but not for a year before 0 that has three
	// digits, whose layout is its own.
	at := func(s string) (float64, string) {
		if n, ok := strings.CutPrefix(s, "real "); ok {
			f, _ := strconv.ParseFloat(n, 64)
			return f, "real"
		}
		if regexp.MustCompile(`^-[0-9]{3}-`).MatchString(s) {
			return 0, "three digits"
		}
		sign, digits := 1, s
		if strings.HasPrefix(s, "-") && strings.Contains(s[1:], "-") {
			sign, digits = -1, s[1:]
		}
		for _, layout := range []string{"2006-01-02 15:04:05.000", time.DateTime, time.DateOnly, "15:04:05.000", time.TimeOnly} {
			if p, err := time.Parse(layout, digits); err == nil && len(layout) == len(digits) {
				p = time.Date(sign*p.Year(), p.Month(), p.Day(), p.Hour(), p.Minute(), p.Second(), p.Nanosecond(), time.UTC)
				return float64(p.UnixMilli()), strings.TrimSuffix(layout, ".000")
			}
		}
		f, _ := strconv.ParseFloat(s, 64)
		return f * 1000, "number"
	}
	g, w := tokens(got), tokens(want)
	if len(g) != len(w) {
		if strings.HasPrefix(got, `"-`) && regexp.MustCompile(`^"-[0-9]{3}-`).MatchString(got) {
			return kind + ": a year of three digits"
		}
		return kind + ": other rows"
	}
	const day = 86_400_000
	shifts := map[string]bool{}
	for i := range g {
		if g[i] == w[i] {
			continue
		}
		x, a := at(g[i])
		y, b := at(w[i])
		d := math.Round(x - y)
		if a == "real" {
			// A Julian day number, or, more than two hours apart, a number of seconds.
			if d = math.Round((x - y) * 86_400_000); math.Abs(d) > 7_200_000 {
				d = math.Round((x - y) * 1000)
			}
		}
		if a == time.TimeOnly && b == a {
			// A time of day wraps at midnight.
			d = math.Mod(d+1.5*day, day) - day/2
		}
		switch {
		case a == "three digits" && b == time.DateOnly:
			shifts["a year of three digits"] = true
		case a == time.DateTime && b == time.TimeOnly:
			shifts["a date with a time"] = true
		case a != b:
			shifts["another value"] = true
		case a == time.DateOnly && d == day:
			shifts["the next day"] = true
		case math.Abs(d) == 7_200_000:
			shifts["two hours"] = true
		case math.Abs(d) < 1000:
			shifts["less than a second"] = true
		case d > 0 && d < 60_000:
			shifts["a moment later"] = true
		case d < 0 && d > -60_000:
			shifts["a moment earlier"] = true
		default:
			shifts["another time"] = true
		}
	}
	// The date can be the next one, and the Julian day number less than a second away, beside any other
	// shift, which says more.
	for _, less := range []string{"the next day", "less than a second"} {
		if len(shifts) > 1 {
			delete(shifts, less)
		}
	}
	if len(shifts) == 0 {
		return ""
	}
	return kind + ": " + strings.Join(slices.Sorted(maps.Keys(shifts)), ", ")
}

func TestShiftOf(t *testing.T) {
	const returned = `commit 5, "update t set at = datetime() returning at", gives the rows of RETURNING columns "a", rows [%v] in SQLite, and its caller read columns "a", rows [%v]`
	for _, c := range []struct{ got, want, shift string }{
		{`"2026-12-04 00:00:00"`, `"2026-12-03 23:59:59"`, "update: a moment later"},
		{`"2026-12-03 23:59:59"`, `"2026-12-04 00:00:00"`, "update: a moment earlier"},
		{`"00:00:00"`, `"23:59:59"`, "update: a moment later"},
		{`"01:59:59"`, `"23:59:59"`, "update: two hours"},
		{`"2026-12-04 01:59:59,2026-12-04"`, `"2026-12-03 23:59:59,2026-12-03"`, "update: two hours"},
		{`"2026-12-04"`, `"2026-12-03"`, "update: the next day"},
		{`"2026-12-05 00:00:00"`, `"2026-12-03 23:59:59"`, "update: another time"},
		{`"2026-12-05 00:00:00"`, `"00:00:00"`, "update: a date with a time"},
		{`"-005-12-05"`, `"-0005-12-05"`, "update: a year of three digits"},
		{`"4,1796301359,real 1.5000000347222222"`, `"4,1796301359,real 1.5"`, "update: less than a second"},
		{`"real 1.5833333333333333"`, `"real 1.5"`, "update: two hours"},
		{`"1796301360"`, `"1796301359"`, "update: a moment later"},
		{`"323032362D31322D30342030303A30303A3030"`, `"323032362D31322D30332032333A35393A3539"`, "update: a moment later"},
		{`"1" "2"`, `"1"`, "update: other rows"},
		{`"1"`, `"1"`, ""},
	} {
		is.Equal(t, c.shift, shiftOf(fmt.Sprintf(returned, c.want, c.got)), c.got)
	}
	is.Equal(t, "insert: another time", shiftOf(`commit 4: insert computing a default: it upserts the row 9,"1900-03-04 00:00:59" of the table events, and SQLite holds columns "k INT, at TEXT", rows ["9,\"1900-03-06 01:59:59\""] for its key after the statements of the commit`))
	is.Equal(t, "insert: a moment later", shiftOf(`the write 7, "insert into v (k, at) values (1, datetime()) returning *", at commit 2: the insert gives the rows [1,"2026-12-04 00:00:00"], and by the rules [1,"2026-12-03 23:59:59"]`))
	const failing = `gives evaluation error ("s4ql: integer overflow in - (at offset 50)"), and the engine gives the rows [5,%v,real %v] before its failure, and the rules [5,"09:22:59",null,-42352,real -8.390949073946103]`
	is.Equal(t, "select: a date with a time", shiftOf(`the statement 82, "select k from events", `+fmt.Sprintf(failing, `"-0005-03-11 09:22:59",null,-42352`, "-8.390949073946103")))
	is.Equal(t, "select: another time", shiftOf(`the statement 82, "select k from events", `+fmt.Sprintf(failing, `"21:38:59",null,-112`, "-7.902060185093433")))
	is.Equal(t, "", shiftOf("the replay of the log holds"))
}

// simulationBug keeps the workload and the checks of a planted bug together so a
// single replay has exactly the same test for a detection as a full run.
type simulationBug struct {
	name, replay       string
	profile            *stmttest.Profile
	w                  *workload
	finds              []string
	grouped, uncharged bool
	matches, own       func(string) bool
}

func simulationBugs(t *testing.T) []simulationBug {
	t.Helper()
	// sortedFinds are the violations of a bug of the sort by an alias, and existsFinds those of a bug of
	// EXISTS that fails where the rules do not.
	sortedFinds := []string{"and the rules, in their order", "before its failure, and the rules", "by the rules of order the first failure is", "by the rules of order the select fails nowhere"}
	existsFinds := []string{"the engine reports no access of a query that failed on no subquery", "by the rules of order the statement fails nowhere", "the engine computed no scalar subquery",
		"by the rules of order the select fails nowhere", "by the rules of order subquery", "by the rules subquery", "by the rules of order the first failure is"}
	// The number of digits in the comment added by withID moves error offsets.
	// Match the rest of each diagnostic, including the expected failure.
	offset := regexp.MustCompile(`\(at offset [0-9]+\)`)
	// In one seed adding 1 then MaxInt64 overflows. Reversing the inputs,
	// wrapping or ignoring the intermediate overflow gives MaxInt64-1,
	// so the addition of 3 outside sum overflows instead.
	const sumPlusOverflow = `gives evaluation error ("s4ql: integer overflow in + (at offset N)"), and by the rules subquery 1 fails first, 1/1: integer overflow`
	const missingSecondGroup = "for subquery 1, and by the rules it fails, s4ql: subquery used as a value gave more than one row"
	// In one seed, suppressing the grouped sum's overflow lets the
	// scalar reach a second group. Drawing backward has the same effect.
	const secondInsteadOfOverflow = `s4ql: subquery used as a value gave more than one row (at offset N)"), and by the rules subquery 1 fails first, 1/1: integer overflow`
	// joinFinds are the differences of a join from SQLite that a bug of the loops causes, as
	// [stmttest.JoinModel] names them: of a join of each kind, in each order, the first one first.
	joinFinds := func(kinds []string, differences ...string) []string {
		var finds []string
		for _, difference := range differences {
			for _, order := range []string{"in sorted order", "in delivered order", "in the order of its loops", "with aggregates"} {
				for _, kind := range kinds {
					finds = append(finds, kind+" join "+order+" "+difference+": the engine gives")
				}
			}
		}
		return finds
	}
	// joinGives are the differences of joinFinds that a bug of the cursor over the rows of a join causes: those of a join whose loops
	// give its rows, without a sort or an aggregate.
	joinGives := func(differences ...string) []string {
		return slices.DeleteFunc(joinFinds([]string{"left", "inner"}, differences...), func(v string) bool {
			return strings.Contains(v, " in sorted order ") || strings.Contains(v, " with aggregates ")
		})
	}
	// crossed is of the scans of a join that a cursor closes in another order than the reverse of their starts, which no row shows.
	const crossed = " scans of a join ended before one that started after them"
	// directed is the difference between two runs of one select that read in the two directions.
	const directed = "the answer depends on the direction of the scans: "
	// storedZero is SQLite's answer to a write of -0.0 that the engine stores, and givenZero what the check says of a zero that the engine
	// gives though the order of the rows decides its sign.
	// The error of a write names the first row that it fails for, which is another one then.
	storedZero := []string{"s4ql: negative zero for the REAL column ", `: its event has the row "`}
	// Where few orders of the rows show that, the zero can still be another one than SQLite's, and the walk of the log, which tries more
	// of them, finds a write that stored one.
	givenZero := []string{", and the order of the rows decides the sign of a zero", `, and SQLite columns "`, ", and SQLite " + openZero}
	// otherText is the answer to a select whose text SQLite answers in another way.
	const otherText = `, and SQLite for the text columns "`
	// firstRow is what a wrong order of the rows of a body causes: a computed column of another row of a group, which overflows or does not.
	firstRow := []string{`"1/1: integer overflow"`, ", and SQLite fails on every path: 1/1: integer overflow"}
	// openRuns are of a select that runs, though its rows can come in more than one order.
	openRuns := []string{`(""), and the rule is "SELECT `, ", and by the model the rows under the LIMIT can tie", directed}
	// ties are the violations of a bug that takes an order for total that is not.
	ties := []string{` with "", and the rules with "`, ` with "", and the rules with [`, ` with "", and the form is "`, `has statement.order.unique "`,
		// The write of a subquery of IN.
		`, and the rules refuse it with "LIMIT under an ORDER BY that can tie"`, ", and the rules refuse it with s4ql: not supported: LIMIT under an ORDER BY that can tie",
		`the rule for the type of a value "s4ql: not supported: LIMIT under an ORDER BY that can tie`, openRuns[0], openRuns[1],
		// A write that is committed.
		"stores a value of another type than its column: s4ql: not supported: LIMIT under an ORDER BY that can tie"}
	// tied has the LIMIT of a subquery too, which the rules of the statement refuse before a model does.
	tied := slices.Concat(ties, []string{"the engine runs it, and the rules refuse it with s4ql: not supported: LIMIT ", `and the rule for the type of a value "s4ql: not supported: LIMIT `, `and the rules refuse it with "LIMIT `})
	// turned are the differences that a wrong direction of the inner table causes: the same rows in
	// another order, and so other ones before an error, or another first error. Only the LIMIT of a join in
	// delivered order gives other rows, since a sort reads every row first. joinOuterDirection changes no
	// join with aggregates, whose tables are both read forward.
	turned := []string{
		"join in delivered order with its rows in another order: the engine gives", "join in delivered order with other rows before its error: the engine gives",
		"join in delivered order with another error: the engine gives", "join in delivered order with other rows: the engine gives",
		"join in sorted order with its rows in another order: the engine gives", "join in sorted order with another error: the engine gives",
	}
	// shifts are the differences of [shiftOf] with a shift, of a statement of the kind first, and then of
	// every other kind.
	shifts := func(kind string, of ...string) []string {
		var finds []string
		for _, k := range []string{kind, "insert", "update", "delete", "select", "row"} {
			for _, shift := range of {
				finds = append(finds, "\n"+k+": "+shift)
			}
		}
		return finds
	}
	// timed are the finds of a bug of the time: own, its own shift first, and what follows where a
	// condition compares the wrong time, or a key of the table latest holds it: another value of a
	// subquery, other rows, and a row of latest that is missing or too many. A time that is negated or taken
	// from another in an expression shifts the other way, so some bugs have both.
	timed := func(own ...string) []string {
		return slices.Concat(own, shifts("select", "other rows"), []string{"for subquery 1, and the rules [", "for subquery 2, and the rules [",
			"rows in SQLite, and its caller was told ", "of the table latest, and SQLite holds columns ", "UNIQUE constraint failed: latest.at"})
	}
	// A time that moved at an edge of the range is outside it.
	const outside = "s4ql: time outside the range of the date and time functions"
	// moved is of groups in the order of an aggregate, which other rows change.
	const moved = "left join with aggregates with its rows in another order: the engine gives"
	left, both := []string{"left"}, []string{"left", "inner"}
	// distinctFinds are the differences of a DISTINCT from its model, as [stmttest.DistinctModel] names
	// them, over each source, in each order.
	distinctFinds := func(over, orders []string, differences ...string) []string {
		var finds []string
		for _, difference := range differences {
			for _, order := range orders {
				for _, source := range over {
					finds = append(finds, "DISTINCT over "+source+" in "+order+" order "+difference+": the engine gives")
				}
			}
		}
		return finds
	}
	// bodyFinds are the differences of a select over a body from its model, by how its bodies run.
	bodyFinds := func(over []string, differences ...string) []string {
		var finds []string
		for _, how := range over {
			for _, difference := range differences {
				finds = append(finds, "a select over "+how+" "+difference+": the engine gives")
			}
		}
		return finds
	}
	// bodyEvents are the differences of its event, by the attribute.
	bodyEvents := func(attributes ...string) []string {
		var finds []string
		for _, attribute := range attributes {
			finds = append(finds, "the event of the select over a body has statement."+attribute+" ")
		}
		return finds
	}
	// compoundFinds are the differences of a compound from its model, and compoundRows those that other rows of the arms
	// cause, also through a select around the compound, with the counts of the rows that a compound inside another gives and
	// compares.
	compoundFinds := func(differences ...string) []string {
		var finds []string
		for _, difference := range differences {
			finds = append(finds, "a compound select "+difference+": the engine gives")
		}
		return finds
	}
	// directedFinds are the violations that a wrong direction causes, in this order: directed, and the differences of the select from its
	// models.
	// oneOrder is of the runs of one select with ORDER BY random() that give its rows in one order.
	const oneOrder = "runs give one order in place of a random one"
	// shuffledRows is of a select with ORDER BY random() that gives other rows than SQLite.
	const shuffledRows = " in a random order, and SQLite "
	directedFinds := []string{directed, " with other rows: the engine gives", " with another error: the engine gives", " with other rows before its error: the engine gives", " with its rows in another order: the engine gives",
		" has statement.arms.rows ", " has statement.bodies.rows "}
	// addedInAnyOrder is an overflow of a sum that SQLite adds without one, in the two ways in which the judge of a text says it.
	const overflowsAlone, overflowsBeside = ` gives "1/1: integer overflow", which no operator of the text has`, " gives 1/1: integer overflow () and SQLite columns "
	// insertedSum is a later select of the table that a sum was written to.
	const insertedSum = `, and in SQLite columns "k INT, r REAL"`
	addedInAnyOrder := []string{overflowsAlone, overflowsBeside}
	// overflowLost is of a select judged by its text that gives rows where SQLite has the overflow of a sum.
	const overflowLost = "], and SQLite 1/1: integer overflow"
	const armRows = `the event of the compound select has statement.arms.rows "`
	// joinedFinds are the differences of a join of a body from its model, by how its bodies run, with and without aggregates,
	// and joinedEvents those of its event. One that the model does not hold is compared with SQLite's rows alone, joinedRows.
	const heldBody, streamedBody, mergedBodies = "join of a held body", "join of a streamed body", "join of merged bodies"
	joinedFinds := func(over []string, differences ...string) []string {
		var finds []string
		for _, difference := range differences {
			for _, how := range over {
				finds = append(finds, how+" "+difference+": the engine gives", how+" with aggregates "+difference+": the engine gives")
			}
		}
		return finds
	}
	const joinedRows, heldRows = `], and SQLite columns "`, `the event of the select over a body has statement.bodies.held_rows "`
	// Other rows of a body have other lookups, and other rows of a left join without a match.
	joinedOther := append(joinedFinds([]string{heldBody}, "with rows too many", "without some rows", "with other rows", "with another error", "with other rows before its error", "with its rows in another order"),
		joinedRows, `the event of the join has statement.join.table_lookups "`, `the event of the join has statement.join.unmatched "`)
	compoundRows := append(compoundFinds("with rows too many", "with other rows", "with other rows before its error", "without some rows", "with another error"),
		armRows, `the event of the compound select has statement.distinct.rows "`)
	const merged, streamed, mixed = "a merged body", "a streamed body", "bodies of both kinds"
	holding, running, anyBody := []string{merged, mixed}, []string{streamed, mixed}, []string{streamed, merged, mixed}
	carriedFinds := bodyFinds([]string{merged}, "with another error")
	anywhere, joinsAlone, table := []string{"a table", "a left join", "an inner join"}, []string{"a left join", "an inner join"}, []string{"a table"}
	anyOrder, inSort := []string{"sorted", "delivered"}, []string{"sorted"}
	const compared, spooled = `the event of the DISTINCT has statement.distinct.rows "`, `the event of the DISTINCT has statement.spool_rows "`
	// A scalar subquery without its DISTINCT finds a second row, in a select that the model checks and in a write.
	severalRows := []string{`with another error: the engine gives the error "s4ql: subquery used as a value gave more than one row`, `gives "s4ql: subquery used as a value gave more than one row`}
	// chosen are of a wrong value of a CASE or a function that gives one of its arguments: the rows of a
	// select, the rows that a write leaves, its count of changes, an error that the wrong value causes or
	// hides, and what a join gives and says of its rows. All of them find each such bug by the same way: a
	// wrong value in a WHERE is a row too few or too many, and so a write that is in no commit, an error
	// that the rules place elsewhere, or a group of another count.
	chosen := append(joinFinds(both, "without some rows", "with rows too many", "with other rows", "with other rows before its error", "with another error", "with its rows in another order"),
		"the event of the join has statement.join.", "the event of the join has statement.access",
		", and in SQLite ", ", and SQLite gives columns", "after the statements of the commit", "rows in SQLite, and its caller was told", "by the rules of order", "gives the rows of RETURNING",
		"justifies it for no row", "justifies for no value that the rule evaluates", "compute no default that fails", "by the rules the default of the column", ", and SQLite columns ",
		"before its failure, and the rules", "changes no row, is in no commit, and changes")
	// The groups of a REAL column have no model, and SQLite shows the other value: in seed 26 of ifnullTurned and of
	// caseFirstType, and in seed 154 of nullifSecond.
	chosen = append([]string{"and the rules, in their order", ", and SQLite columns "}, chosen...)
	// countFinds are the differences of a count(distinct x) from its model, as [stmttest.CountDistinctModel]
	// names them, over each source. Another count can change what HAVING takes, the order of the groups,
	// and where an expression over it fails.
	countFinds := func(over []string, own string, differences ...string) []string {
		var finds []string
		for _, difference := range append([]string{own}, differences...) {
			for _, source := range over {
				finds = append(finds, "count(distinct x) over "+source+" "+difference+": the engine gives")
			}
		}
		return finds
	}
	groupsAlone := []string{"groups of a table", "groups of a left join", "groups of an inner join"}
	everything := append(slices.Clone(anywhere), groupsAlone...)
	anyCount := []string{"with other rows", "without some rows", "with rows too many", "with its rows in another order", "with another error", "with other rows before its error"}
	const held = `the event of the count(distinct x) has statement.spool_rows "`
	// windowFinds are the differences of a window function from its model, as [stmttest.WindowModel] names
	// them, over each source, the first one first.
	windowFinds := func(over []string, differences ...string) []string {
		var finds []string
		for _, difference := range differences {
			for _, source := range over {
				finds = append(finds, "window function over "+source+" "+difference+": the engine gives")
			}
		}
		return finds
	}
	// Another number can change the order of the rows, by its alias, and so those that a LIMIT takes and
	// where one fails. A term that is not computed loses its error, and one of another place gives it to
	// another row.
	numbered := windowFinds(anywhere, "with other numbers", "with its rows in another order", "with other rows", "with another error", "with other rows before its error")
	// inside are the differences of a select over a body where a number or a count of either is wrong, which its
	// conditions, its ORDER BY, and the values that can fail read.
	wrongNumber := []string{"with rows too many", "without some rows", "with other rows", "with its rows in another order", "with another error", "with other rows before its error"}
	inside := append(bodyFinds(running, wrongNumber...), bodyEvents("windows.rows")...)
	// A window can also be around a merged body, which has none of its own.
	around := append(bodyFinds([]string{merged}, wrongNumber...), inside...)
	numbered = append(numbered, around...)
	// A subquery whose count is another one has the statement around it judged by its rules, or gives it
	// other rows, which can have fewer values.
	countedElsewhere := append(countFinds(everything, "with a lower count"), held, "for subquery 1, and the rules [")
	const unmatched = `the event of the join has statement.join.unmatched "`
	const spool = `the event of the join has statement.spool_rows "`
	// chainFinds are the differences of a join of three tables or more, in each order, which rows that are
	// missing or too many cause, the first one first. Other rows of the same number are those of an
	// aggregate, which counts them, or those that a LIMIT takes instead, which only an ordered join has.
	chainFinds := func(differences ...string) []string {
		var finds []string
		for _, difference := range append(differences, "with other rows before its error", "with another error", "with other rows") {
			for _, order := range []string{"in sorted order", "in delivered order", "in the order of its loops", "with aggregates"} {
				if difference != "with other rows" || order != "in the order of its loops" {
					finds = append(finds, "chain of joins "+order+" "+difference+": the engine gives")
				}
			}
		}
		return append(finds, unmatched, `the event of the join has statement.join.table_lookups "`)
	}
	var chainErrors []string
	for _, order := range []string{"in sorted order", "in delivered order", "in the order of its loops", "with aggregates"} {
		chainErrors = append(chainErrors, "chain of joins "+order+" with another error: the engine gives", "chain of joins "+order+" with other rows before its error: the engine gives")
	}
	const otherPairs = "chain of joins in the order of its loops with other rows: the engine gives"
	// orFinds are the joinFinds of both kinds, after those of a select of one table.
	orFinds := func(differences ...string) []string {
		var finds []string
		for _, find := range joinFinds([]string{""}, differences...) {
			finds = append(finds, "select of one table"+strings.TrimPrefix(find, " join"))
		}
		return append(finds, joinFinds(both, differences...)...)
	}
	// misnamed are the errors of names that differ. sortedOther is what another key of an ORDER BY causes in
	// the rules of a select of one table, and reordered in the model of joins too, with first its most
	// common difference: other rows, also those before an error, or another error, and another access, index, direction, or refusal.
	misnamed := []string{", and SQLite 1/1: ambiguous column name: ", ", and SQLite 1/1: no such column: "}
	// oneByModel is of a select that the engine refuses for the order of its rows, since a bug hides from it a key or the column that a
	// name is, which the model does not.
	const oneByModel = `"), and by the model its rows have one order`
	// tiedOther is of an ORDER BY that the engine reads in another way, so that its rows can tie.
	const tiedOther = `SELECT with an ORDER BY that can tie (at offset `
	sortedOther := []string{"and the rules, in their order, [", "the model chooses ", ": got access ", "column named twice in ORDER BY (at offset ", tiedOther}
	reordered := func(first string) []string {
		return slices.Concat([]string{first}, orFinds("with its rows in another order", "with other rows", "with other rows before its error", "with another error"), sortedOther, []string{
			`the engine refuses the join with "LIMIT `, "not supported: LIMIT under an ORDER BY that can tie", `the engine refuses the join with "column named twice in ORDER BY`,
			`the engine refuses the join with "", and the rules with "`,
			"the event of the join has statement.access ", "the event of the join has statement.index ", "the event of the join has statement.order ",
		})
	}
	// changed are the differences of a write with an OR that finds other rows, and writeFails and
	// writeSucceeds those of one that fails where no row does or another does, and of one that succeeds
	// where a row fails.
	changed := []string{"the engine changes no row, and SQLite ", "the engine counts ", `], and SQLite columns "`}
	const (
		writeFails    = "the write fails with "
		writeSucceeds = "], and the rows of its condition the error "
	)
	// keyReads are the differences of a select of a table with a key of several columns, after those of its
	// kinds, of one table, a DISTINCT, or a count(distinct x), and then those of the joins in keyJoins.
	keyJoins := func(differences ...string) []string {
		finds := joinFinds(both, differences...)
		for _, find := range joinFinds([]string{""}, differences...) {
			finds = append(finds, "chain of joins"+strings.TrimPrefix(find, " join"))
		}
		return finds
	}
	keyReads := func(differences ...string) []string {
		one := orFinds(differences...)[:4*len(differences)]
		return slices.Concat(one, distinctFinds(table, anyOrder, differences...), countFinds([]string{"a table", "groups of a table"}, differences[0], differences[1:]...), keyJoins(differences...))
	}
	// unmatchedToo are of a left join that loses a match, so that its row of NULLs passes a WHERE that asks for it.
	unmatchedToo := slices.DeleteFunc(keyJoins("with rows too many"), func(find string) bool { return strings.HasPrefix(find, "inner join") })
	// lookups and unmatched show other rows of the inner table of a join, which the next join, a WHERE, or a
	// LIMIT drops.
	const lookups = `the event of the join has statement.join.table_lookups "`
	// miswritten are the differences of a write that finds other rows, or of a later one that meets the rows
	// that it left, and what the log and its replay show of them.
	miswritten := []string{"changes no row, is in no commit, and changes ", " rows in SQLite, and its caller was told ", " for its key after the statements of the commit", " for it after the statements of the commit",
		" updated rows, and by its rows it is ", "gives the rows of RETURNING columns "}
	// misread are what every select can show of such rows.
	misread := append(keyReads("without some rows", "with rows too many", "with other rows", "with other rows before its error", "with another error", "with a higher count", "with a lower count"), compared, lookups, unmatched)
	const exists = "UNIQUE constraint failed: li"
	// touched are the misread and the miswritten, and the row of an update that meets the key of one that
	// only the engine or only SQLite has changed.
	touched := slices.Concat(misread, miswritten, []string{"UNIQUE constraint failed: "})
	// otherOrder are the differences of a read whose rows come in another order, which gives a LIMIT and an
	// error other rows, and placedOther those of the event that says the wrong order.
	otherOrder := append([]string{" with its rows in another order: the engine gives"}, keyReads("with its rows in another order", "with other rows", "with other rows before its error", "with another error")...)
	placedOther := []string{`the event of the join has statement.order "`, `the event of the DISTINCT has statement.order "`}
	// setFinds are the orFinds, those of a DISTINCT of one table, whose event counts the rows that passed, and
	// those of a join of three tables.
	setFinds := func(differences ...string) []string {
		finds := append(slices.Concat(orFinds(differences...), distinctFinds(table, anyOrder, differences...)), compared)
		for _, difference := range differences {
			for _, order := range []string{"in sorted order", "in delivered order", "in the order of its loops", "with aggregates"} {
				finds = append(finds, "chain of joins "+order+" "+difference+": the engine gives")
			}
		}
		return finds
	}
	// setDrift are the differences that follow a write with IN of a subquery that changes other rows, in
	// its own commit and in every statement after it. Of a write whose caller never learned what became of
	// it, the check sees the rows of the commit alone, and those that it lacks only in what comes later.
	setDrift := slices.Concat(setFinds("with rows too many", "without some rows", "with other rows", "with other rows before its error", "with another error"), changed,
		[]string{" for its key after the statements of the commit", " for it after the statements of the commit", unmatched, writeFails, writeSucceeds,
			`the event of the join has statement.in.values "`, `the event of the join has statement.in.null "`,
			`the event of the DISTINCT has statement.in.values "`, `the event of the DISTINCT has statement.in.null "`,
			`the event of the join has statement.join.table_lookups "`})

	// setAccess are the accesses of a statement with IN of a subquery whose left side is a value: whether the
	// condition holds decides whether the statement reads its table at all.
	setAccess := []string{`the event of the join has statement.access "`, `the event of the DISTINCT has statement.access "`, "the write reads its rows by the access "}

	// lateralFinds are the setFinds, and the drift that follows a write with a correlated subquery.
	lateralFinds := func(differences ...string) []string {
		return slices.Concat(setFinds(differences...), []string{"]: the engine gives\n", `the event of the join has statement.subqueries.runs "`}, setAccess, setDrift)
	}

	// schemaFinds are the lateralFinds, and those of the other forms that read sqlite_master: a CTE, a
	// subquery in FROM, a compound, and DISTINCT.
	schemaFinds := func(differences ...string) []string {
		finds := lateralFinds(differences...)
		for _, difference := range differences {
			finds = append(finds, "a compound select "+difference+": ", "a select over a merged body "+difference+": ")
		}
		// A UNION gives a row that one arm lacks and the other has, and the event alone tells.
		return append(finds, `the event of the DISTINCT has statement.distinct.rows "`, `the event of the compound select has statement.arms.rows "`)
	}

	// What an insert with expressions in VALUES gives against its rules, and stored is what shows that a
	// commit or the cache holds other rows than SQLite.
	const (
		returnedOther = "the insert gives the rows ["
		countedOther  = "the insert counts "
		errorOther    = "the insert gives the error "
		failsOther    = ", and by the rules an expression fails with one of "
		eventOther    = "the event of the insert has "
	)
	// differs is of a read whose rows are not those of SQLite, and olderRow are what a wrong value of a
	// row that is older than its column changes else: the rows that a condition finds, and a sum that is
	// too large for an integer in SQLite and not in the engine.
	const differs = `, and in SQLite columns "`
	olderRow := []string{" rows in SQLite, and its caller was told ", " in SQLite, and its caller read columns ", " after the statements of the commit", "no matching group order", ", and the rules, in their order, ", "the replay of the log holds", " changes no row, is in no commit, and changes ", " fails in SQLite: 19/3091: cannot store REAL value in INT column "}
	stored := []string{" for its key after the statements of the commit", "the replay of the log holds", ` gives columns "`, ", and the rules, in their order, ", " rows in SQLite, and its caller was told ", "the insert is in the log, and by the rules it fails"}
	// likeFinds are those of a LIKE that is true of other rows, also between values and in a subquery whose
	// value or whose row a condition needs, which then empties the statement or no longer does. An update
	// that changes other rows, as many as in SQLite, shows in its commit alone.
	const otherRow = "for its key after the statements of the commit"
	likeFinds := slices.Concat(orFinds("without some rows", "with rows too many", "with other rows", "with other rows before its error", "with another error", "with its rows in another order"), changed,
		[]string{unmatched, writeFails, writeSucceeds, `the event of the join has statement.access "none"`, `", and the model "none"`, `the write reads its rows by the access none`, `, and the model by none "`, otherRow})
	// accepted is a commit that holds what SQLite refuses for its unique values, and refused a write that SQLite
	// lets pass. collided are what every later statement can show of the rows that such a write left, or lost,
	// where most of them collide again. An insert of several rows can fail for another row with the same error.
	const (
		accepted = "fails in SQLite: 19/2067: UNIQUE constraint failed: "
		refused  = "gives 19/2067: UNIQUE constraint failed: "
	)
	collided := slices.Concat([]string{"the replay of the log holds", "UNIQUE constraint failed: ", "that an update found is gone", "for which an upsert did not insert its row is gone", " as the one that failed, and by its rows it is "}, miswritten, misread)
	// given are what a parameter with the argument of another one, or the value of a column, can show: the
	// refusal of its type, which the rules give no argument there or another one, or other rows, which later
	// statements and the replay show too. misnamedArgument is of a call that s4ql must refuse for the names of
	// its arguments, and twoKinds of a statement that it must refuse for its parameters.
	given := []string{"s4ql: not supported: argument ", ", and by the rules it is not", ", and the rule for the type of a value ", " of the table p, and SQLite holds columns ", ": the engine gives\n",
		"the replay of the log holds", " rows in SQLite, and its caller was told ", `: the engine gives columns "`, ": the engine gives the rows\n", ": its event has the row "}
	const (
		misnamedArgument = ", and the rule is s4ql: wrong arguments: "
		twoKinds         = `, whose parameters the rule refuses with "parameters of two kinds, `
	)
	const (
		childAccepted = "SQLite 19/787: FOREIGN KEY constraint failed"
		childRefused  = "gives 19/787: FOREIGN KEY constraint failed"
	)
	// renamed are what a wrong name of a table or of a column, or a row that lost its default to one, changes else.
	renamed := []string{"the replay of the log holds", " fails in SQLite: 19/787: FOREIGN KEY constraint failed", " for its key after the statements of the commit", " for it after the statements of the commit", "different result columns: ", ", and in SQLite ", "and the rules ", " and SQLite ",
		" in SQLite, and its caller read columns ", ", is not in the log", " whose net effect is nothing, is in commit "}
	const toldOther = " rows in SQLite, and its caller was told "
	const orphanCommitted = "fails in SQLite: 19/787: FOREIGN KEY constraint failed"
	orphaned := []string{childAccepted, "a commit with a row whose foreign key has no parent", orphanCommitted}
	// foundNone is of a delete that finds no row after an earlier one left other rows than SQLite.
	const foundNone = " changes no row, is in no commit, and changes "
	// droppedRead are the violations of a drop that left the rows or the columns of its table wrong: in the state
	// of the log, in what a query reads or which column it finds first missing, and in the rows of a later commit.
	droppedRead := []string{"the replay of the log holds", differs, "it upserts the row ", "broke a foreign key", childRefused, toldOther, ", and the rules, in their order, ", ", and in SQLite 1/1: no such column: ", " in SQLite, and its caller read columns ", " after the statements of the commit"}
	// leftBehind are what shows that a cascade left other children than SQLite's: the commit of the statement,
	// and every later statement that reads the rows, or fails for them in one of the two and not in the other.
	leftBehind := slices.Concat([]string{"it upserts the row ", "it deletes the key [", ", is not in the log", "the replay of the log holds", toldOther, foundNone,
		"gives the rows of RETURNING", "gives 19/", "in SQLite 19/", " fails in SQLite: 19/", "and in SQLite not supported", "NOT NULL constraint failed: "}, keyReads("with other rows", "without some rows", "with rows too many"))
	// The environment and the profile of each bug, and the violations that find it. The comment of a
	// bug says why its profile exercises what the bug breaks, and how many of the first 200 seeds of
	// the profile found the bug on 2026-11-21, with S4QL_ENGINE_SIM_SEEDS=200. Count them again when
	// the generator of the profile changes.
	const invented = ", which no operator of the text has for a row that SQLite reaches; "
	const lost = ", and a value of the text has the error "
	// writesOrder is the order of the rows of RETURNING.
	const writesOrder = "and SQLite, in the order of its writes,"
	const noDifference = ", which is no known difference of "
	// longBeforeSum is of a sum that overflows over the rows that WHERE takes, and of a text that is too long on a row
	// that an earlier condition leaves out.
	const longBeforeSum = ": the engine gives 18/18: string or blob too big () and SQLite 1/1: integer overflow" + noDifference
	// longRead is of a statement that reads a row whose text is too long, which none of SQLite's rows shows.
	const longRead = `: the engine gives "18/18: string or blob too big"` + invented
	// decidedByKept is of a group whose max takes another row for the numbers that an update has raised, and whose column fails for it.
	const decidedByKept = `: the engine gives "1/1: integer overflow"` + invented
	// operatorJSON is what the text of a select shows of a -> or ->> with another value or error, whichever it is: rows
	// that SQLite does not have, before an error or without one, an error of the engine or of the text alone, or one
	// that only DO UPDATE could hide. The first is the one that the bugs must show in two seeds.
	operatorJSON := []string{"by the rules of order", "] in order, and SQLite [", " before its error, and SQLite no row like that", invented, lost, ", and an expression without a column has the error ",
		"which is an error that SQLite's result of its operator shows for no pair of rows", "justifies it for no row that the rule may evaluate",
		"which is an answer without an error, where SQLite shows ", "and SQLite shows the quirk of an operator of DO UPDATE where the rule evaluates it",
		" before its failure, and the rules ", ", and by the rules "}
	// The rules and SQLite both show another value of a -> or ->>.
	readJSON := append([]string{"and the rules, in their order", "\nand SQLite\n", ", and SQLite columns ", ", and in SQLite ", "the replay of the log holds",
		"for its key after the statements of the commit", "for it after the statements of the commit", "gives the rows of RETURNING", "is in no commit, and changes", "rows in SQLite, and its caller was told", "fails in SQLite"}, operatorJSON...)
	bugs := []struct {
		name string
		w    *workload
		// replay is the name of the workload for the flag -workload.
		replay string
		// profile of the seeds that the bug runs on: the one that weighs what the bug breaks.
		profile *stmttest.Profile
		// finds holds a part of each violation that the bug causes, its own violation first. That one, or another that
		// [simulationBugs] counts as the bug's own, must come in two seeds at least.
		finds []string
	}{
		// Rows that the engine holds in memory go on after the instance has ended their transaction for the
		// lease. An idler holds such rows while its instance is cut off. The statements do not matter, so
		// the profile is the mixed one.
		{"heldRowsGoOn", &heldWorkload, "held", stmttest.Mixed, []string{"gave a row after its instance had ended the transaction for the lease"}},
		// An insert that replaces a row makes a commit of the log fail in SQLite, and an insert of a
		// write transaction that replaces a row succeeds, where SQLite fails. The profile of the
		// tables weighs the inserts, whose keys repeat: 180 of 200 seeds find the bug, 178 of them by
		// its own violation.
		{"skipUnique", defaultWorkload, "default", stmttest.Tables, []string{"fails in SQLite: 19/1555: UNIQUE constraint failed", "(write), which began at commit"}},
		// A statement that succeeds while its commit did not land counts as committed, and is not in
		// the log. The profile of the tables weighs the inserts, and so the commits: 48 of 200 seeds find
		// the bug, each by its own violation, where 39 do on the mixed profile.
		{"ackUnknown", defaultWorkload, "default", stmttest.Tables, []string{"is not in the log"}},
		// The check of an insert in a read transaction of its own lets two inserts of one key both
		// commit, and the second commit fails in SQLite. That needs two inserts of one key on one
		// instance at once, which the hammer environment gives, and the profile of the tables weighs
		// the inserts: 79 of 200 seeds find the bug, each by its own violation.
		{"checkOutside", hammerWorkload, "hammer", stmttest.Tables, []string{"fails in SQLite: 19/1555: UNIQUE constraint failed"}},
		// A write transaction left open keeps the instance from a write, and from a close that
		// releases the lease, so the next instance never runs the queries of its connections. Any
		// write that fails leaves one open, and about half of the statements of the mixed profile meet
		// no table: 196 of 200 seeds find the bug, each by its own violation; 983 of 1000 on 2026-11-30,
		// after the order under a LIMIT was made total, and 984 after a subquery fails at its second row
		// and the generators aim its rows.
		{"keepOpen", defaultWorkload, "default", stmttest.Mixed, []string{"no instance runs a write", "a query on each connection of its callers ten minutes after the end of the workload"}},
		// A read transaction left open fails every later query of its connection, and the check of
		// the connections after the workload.
		// In a transaction, the rows of the query stay open, which refuses every later statement of the
		// connection. The profile of the selects with WHERE weighs the queries, some of which a caller
		// closes unread: 149 of 200 seeds find the bug, 78 of them by its own violation.
		{"keepRead", defaultWorkload, "default", stmttest.Where, []string{"a read transaction left open after the end of the workload", "the reader has a read transaction open", "the rows of an earlier query of the connection are open"}},
		// The bugs of the cursors of the queries, which a loop over the rows of the same operators does not have.
		{"cursorKeepsRead", defaultWorkload, "default", stmttest.Where, []string{"a read transaction left open after the end of the workload", "the reader has a read transaction open", "the rows of an earlier query of the connection are open"}},
		{"cursorDropsLast", defaultWorkload, "default", stmttest.Order, []string{", and in SQLite columns ", shuffledRows}},
		{"cursorLimitMore", defaultWorkload, "default", stmttest.Order, []string{", and in SQLite columns "}},
		{"cursorSortStops", defaultWorkload, "default", stmttest.RowOrder, []string{", and SQLite ", shuffledRows}},
		// The bug reads one row ahead, so the error of the first row after a LIMIT comes too.
		{"cursorErrorEarly", defaultWorkload, "default", stmttest.Ordered, []string{" with other rows before its error: ", " with another error: "}},
		// A statement that runs with other arguments than its caller gave writes other rows than SQLite
		// does with its caller's, which the annotation does not show, since it holds no arguments. Every
		// value of the profile of the arguments is a parameter: 97 of 200 seeds find the bug, 95 of them
		// by its own violation, a row of the commit that SQLite does not hold after the statements of the
		// commit.
		{"argsNext", defaultWorkload, "default", stmttest.Arguments, []string{"for its key after the statements of the commit", "for it after the statements of the commit", ", and in SQLite", "the replay of the log holds", "fails in SQLite", "rows in SQLite, and its caller was told", "is in no commit, and changes"}},
		// A failed statement that is kept is in the commit object of its transaction, whose replay in
		// SQLite then fails. What it changed before it failed is kept too: an update that changes the key
		// of a row that the transaction inserted, and fails with UNIQUE after the delete of the old key,
		// leaves the insert and the delete, whose net effect is nothing, so the commit object holds
		// neither, and the insert that its caller was told of is not in the log. In the profile of the
		// transactions, one turn of a caller in two is a transaction: 198 of 200 seeds find the bug,
		// each by its own violation. What the failed statement changed also shows to the later
		// statements of its transaction, which then give other rows than SQLite's, as in seed 20456.
		{"keepFailed", defaultWorkload, "default", stmttest.Transactions, []string{"whose statements that succeeded and write are", "fails in SQLite", "is not in the log", "(write), which began at commit"}},
		// A read-only transaction that moves on to the newest state reads rows that were committed after
		// its beginning, and its later statements report the newer state. When its read of the newest
		// state fails, the transaction keeps the read that the bug ended, whose end then fails. The bug
		// needs commits between two statements of one transaction, which the callers of the hammer
		// environment give, on the profile of the transactions: 194 of 200 seeds find the bug, 173 of
		// them by its own violation.
		{"readNewest", hammerWorkload, "hammer", stmttest.Transactions, []string{"(read-only), which began at commit", "the statements of the read-only transaction", "the transaction has ended"}},
		// A roll back that commits leaves in the log a transaction that its caller rolled back. On the
		// profile of the transactions, 109 of 200 seeds find the bug, each by its own violation.
		{"rollbackKeeps", defaultWorkload, "default", stmttest.Transactions, []string{"and its caller rolled it back"}},
		// SQLite converts the real of the log as the bug did, so the replay of the log agrees with the
		// engine, and only the check of the type of each value of the log finds it. In a table of
		// several columns, the real that the bug converts can be the first value of another type than
		// its column, and the engine then refuses a later one, where the rule refuses the real. The bug
		// needs an insert of a whole real into an INT or INTEGER column that otherwise succeeds. The
		// hammer environment runs more statements than the default one, on one instance that no other
		// instance takes the lease from, and one insert in eight of the profile of the tables gives an
		// integer of such a column as a real, [stmttest.Profile.Mistyped]: 119 of 200 seeds find the
		// bug, 114 of them by its own violation.
		{"convertReal", hammerWorkload, "hammer", stmttest.Tables, []string{"stores a value of another type than its column", "and the rule for the type of a value"}},
		// A row that holds its values in other columns than its statement names: the replay of the log
		// into an empty cache, which writes the rows, differs from SQLite, which runs the statements; a
		// row whose key is another value makes a later insert of the log fail in SQLite, and a query
		// give other rows than in SQLite; and a value in a column of another type is refused where the
		// rule refuses nothing. The log holds no such value, since the check of the type sees the values
		// in the columns where the bug puts them. The profile of the tables weighs the inserts and
		// their lists of columns: 127 of 200 seeds find the bug, 35 of them by its own violation.
		{"listOrder", defaultWorkload, "default", stmttest.Tables, []string{"the replay of the log holds", "for its key after the statements of the commit", "fails in SQLite", ", and in SQLite", "and the rule for the type of a value", "rows in SQLite, and its caller was told", "is in no commit, and changes", "which began at commit"}},
		// A column left out of a list that holds the zero value of its type where SQLite has NULL: a
		// query of the row gives other rows than in SQLite, which runs the statements of the log, and
		// so does the replay of the log into an empty cache, which writes its rows. No check of a value
		// that is not NULL finds it: the zero value has the type of its column, and no column that
		// takes NULL is the key. An update or a delete whose WHERE meets the zero value changes another
		// number of rows than in SQLite, and then the statements after it can differ. The bug meets
		// only a column without a default, and no shape of the profile of the tables has one; the
		// hammer environment runs more statements than the default one: 64 of 200 seeds find the bug,
		// 60 of them by its own violation.
		{"zeroLeftOut", hammerWorkload, "hammer", stmttest.Tables, []string{", and in SQLite", "the replay of the log holds", "for its key after the statements of the commit", "rows in SQLite, and its caller was told", "is in no commit, and changes", "which began at commit", "fails in SQLite"}},
		// A scan by one or two bounds of the key that leaves out the row of a closed bound: a select with
		// WHERE, of its own or in a transaction, gives fewer rows than in SQLite. Nothing else sees it:
		// the select writes nothing, and fails nothing. An engine that reads every row, as some engines
		// of a node do (see [run.open]), does not have the bug. The bug needs a select whose bound of the
		// key is the key of a row, on an engine that reads by the key. The one engine of the hammer
		// environment reads as the rules choose, and the profile of the selects with WHERE weighs
		// such selects, and writes no update or delete that takes their rows: 134 of 200 seeds find the
		// bug, each by its own violation.
		{"openBound", hammerWorkload, "hammer", stmttest.Where, []string{", and in SQLite", "which began at commit"}},
		// A scan that pins a column of the key of an index, or of the primary key, to the value of a
		// condition on another column. Where the value is of another type than the column, or NULL in
		// the primary key, the storage core refuses the scan, which the engine had checked, as an
		// internal error. Otherwise a select gives other rows than in SQLite, and an update or a delete
		// changes other rows, after which the statements can differ. The profile of the indexes weighs
		// the WHERE that pin the columns of an index, and the hammer environment runs more of them
		// than the default one: 81 of 200 seeds find the bug, 66 of them by its own violation, where 43
		// and 38 do in the default environment.
		{"pinByPlace", hammerWorkload, "hammer", stmttest.Indexes, []string{"the storage core refused a call that the engine had checked", ", and in SQLite", "which began at commit", "rows in SQLite, and its caller was told", "is in no commit, and changes", "the replay of the log holds", "fails in SQLite"}},
		// An update or a delete that changes nothing and says so: of its own, it is in no commit, and
		// SQLite, which runs it on the state that it saw, changes rows; in a transaction, SQLite gives
		// another count; and the rows that it should have changed make later statements differ. The
		// profile of the updates and deletes weighs them, and aims most of them at a table that is
		// there: 192 of 200 seeds find the bug, 178 of them by its own violation.
		{"changeNothing", defaultWorkload, "default", stmttest.Changes, []string{"is in no commit, and changes", "rows in SQLite, and its caller was told", ", and in SQLite", "which began at commit", "the replay of the log holds", "fails in SQLite"}},
		// An update that changes the key and leaves the old row: the commit object holds the new row and
		// no delete of the old key, so the replay of the log into an empty cache, which writes its rows,
		// differs from SQLite, which runs the statements; and the row that stays makes later statements
		// differ, among them a write whose net effect on the rows that the bug left is nothing, which is
		// then in no commit object, and not in the log that its caller was told of. The profile of the
		// updates and deletes weighs the updates, some of which change the key of a row: 90 of 200
		// seeds find the bug, 38 of them by its own violation.
		{"keepOldKey", defaultWorkload, "default", stmttest.Changes, []string{"the replay of the log holds", "for its key after the statements of the commit", ", and in SQLite", "which began at commit", "rows in SQLite, and its caller was told", "fails in SQLite", "is in no commit, and changes", "is not in the log"}},
		// A create table with IF NOT EXISTS of a table that exists, which replaces the table with the
		// one of the statement, empty, where SQLite does nothing: the commit object holds the drop and
		// the create, so the replay of the log into an empty cache, which writes them, differs from
		// SQLite, which runs the statement and does nothing; and the rows that the table lost make later
		// statements differ. One create in two of the profile of the clauses of slice 10 says IF NOT
		// EXISTS, of tables that are there and that are not: 183 of 200 seeds find the bug, 106 of them
		// by its own violation. The table of the statement can have other types than SQLite's, so a
		// value that the engine stores is of another type than SQLite's column, as in seed 7557.
		{"replaceExisting", defaultWorkload, "default", stmttest.Exists, []string{"the replay of the log holds", ", and in SQLite", "which began at commit", "rows in SQLite, and its caller was told", "fails in SQLite", "is in no commit, and changes", "and the rule for the type of a value", "stores a value of another type than its column"}},
		// An insert that leaves out a column with a default and stores NULL there: a query of the row
		// gives other rows than in SQLite, which runs the statements of the log, and so does the replay
		// of the log into an empty cache, which writes its rows; where the column does not take NULL, the
		// engine gives NOT NULL where SQLite stores the default, so a later statement can differ. A
		// write in a transaction plants it too. Every shape of the profile of the defaults has a
		// default, and the list of an insert leaves a column with a default out one time in two: 137
		// of 200 seeds find the bug, each by its own violation.
		{"nullDefault", defaultWorkload, "default", stmttest.Defaults, []string{", and in SQLite", "the replay of the log holds", "for its key after the statements of the commit", "which began at commit", "rows in SQLite, and its caller was told", "fails in SQLite", "is in no commit, and changes", "and the rule for the type of a value"}},
		// A scan whose bound from a condition with its value on the left, of slice 12, is the operator as
		// the text writes it, so that `5 < k` reads the keys below 5: a select with WHERE gives fewer
		// rows than in SQLite, since the filter above the scan drops the rows that the scan read wrongly
		// and cannot give those that it did not read; an update or a delete changes fewer rows, after
		// which the statements can differ. An engine that reads every row does not have the bug, and
		// the one engine of the hammer environment reads as the rules choose. One comparison in two of
		// the profile of the values on the left has its value there: 130 of 200 seeds find the bug, 92
		// of them by its own violation.
		{"unturnedBound", hammerWorkload, "hammer", stmttest.ValueFirst, []string{", and in SQLite", "which began at commit", "rows in SQLite, and its caller was told", "is in no commit, and changes", "the replay of the log holds", "for its key after the statements of the commit", "fails in SQLite"}},
		// A key delivers an ORDER BY of mixed directions as if each were in the direction of its first
		// column, so a select gives its rows in another order than SQLite's where they tie in the first.
		// The profile of the ORDER BY draws ORDER BY of the leading columns of the key of an index with
		// the first or the second turned, over values that tie, [stmttest.Profile.Ties], and the hammer
		// environment runs more statements on one instance than the default one, which it needs to find
		// the bug in one seed in five: 49 of 200 seeds find the bug, each by its own violation, as many
		// without crashes, as under the address sanitizer, since the environment has none. In the
		// default one, whose seeds play out otherwise without crashes, CI's sanitizer found it in 1 of 100.
		// On 2026-11-30, after the order under a LIMIT was made total: 201 of 1000 seeds, each by its own
		// violation.
		{"turnMixed", hammerWorkload, "hammer", stmttest.Order, []string{", and in SQLite"}},
		// A LIMIT takes the first rows of an access that is sorted, and sorts those, so a select gives
		// other rows than SQLite's first: in the hammer environment, as for turnMixed, 82 of 200 seeds
		// find the bug, each by its own violation; 392 of 1000 on 2026-11-30, after the order under a
		// LIMIT was made total.
		{"limitFirst", hammerWorkload, "hammer", stmttest.Order, []string{", and in SQLite"}},
		// A sort by a descending last column of ORDER BY sorts it ascending: in the hammer environment,
		// as for turnMixed, 118 of 200 seeds find the bug, each by its own violation; 493 of 1000 on
		// 2026-11-30, after the order under a LIMIT was made total.
		{"ascendLast", hammerWorkload, "hammer", stmttest.Order, []string{", and in SQLite"}},
		// A statement with RETURNING of its own through Query whose commit failed gives its rows
		// without the error, so its caller takes it for committed, and it is not in the log. The bug
		// needs a commit that fails, which every fault of the store gives, of a statement with RETURNING
		// through Query, which the profile of RETURNING weighs; the hammer environment, which has no
		// crashes, plays the same seeds under the address sanitizer: 62 of 200 seeds find the bug, each
		// by its own violation, after the review of the checks of slice 14 aimed the profile.
		{"rowsOfFailed", hammerWorkload, "hammer", stmttest.Returning, []string{"is not in the log"}},
		// An update with RETURNING that gives the rows as they were: of its own, its rows differ from
		// those that SQLite gives for its commit in the log, and in a transaction from SQLite's on the
		// state that the transaction saw. In the hammer environment, as for rowsOfFailed: 149 of 200
		// seeds find the bug, 54 of them by its own violation.
		{"oldValues", hammerWorkload, "hammer", stmttest.Returning, []string{"gives the rows of RETURNING", ", and in SQLite"}},
		// A statement with RETURNING that changes several rows and leaves out the last, found as
		// oldValues is, in a transaction more often than of its own: 143 of 200 seeds find the bug, 125
		// of them by its own violation.
		{"dropLast", hammerWorkload, "hammer", stmttest.Returning, []string{", and in SQLite", "gives the rows of RETURNING"}},
		// The bugs of the scalar subqueries of slice 15, and firstOfSeveral of the error of a second row,
		// of 1000 seeds on 2026-11-30, after a subquery fails at its second row and the generators aim
		// its rows, which changed the profile; the counts in brackets are of the same day before, after
		// the order under a LIMIT was made total. A value that is not the one that SQLite's rows give is
		// found by [run.flattened], whose violation says that the statement "gives the subquery" a
		// value, and SQLite the rows that decide it: NULL for none, the value of one, and the error for
		// two or more. The hammer environment has no crashes, so the first 100 of the seeds are those of
		// the sanitizer's setting; on the profile before its last aims they found each bug 14 to 87 times.
		//
		// The value of the last row, also where a second row is due to fail the subquery or LIMIT 1
		// keeps the first: 970 seeds (969), all by their own violation.
		{"lastRow", hammerWorkload, "hammer", stmttest.Subquery, subqueryFinds("gives the subquery")},
		// The first row whose value is not NULL, which needs NULL first under an ORDER BY that decides
		// it, or a row of NULL beside one other: 527 seeds (555), all by their own violation.
		{"firstNotNull", hammerWorkload, "hammer", stmttest.Subquery, subqueryFinds("gives the subquery")},
		// An update or a delete that sees its own changes, found by the count of its changes in SQLite's
		// run of the log or of its transaction: 909 seeds (907), 674 (704) of them by their own violation.
		{"ownChanges", hammerWorkload, "hammer", stmttest.Subquery, subqueryFinds("rows in SQLite, and its caller was told")},
		// A value kept from the last run of a statement of the same plan, which the profile's texts run
		// again: 738 seeds (721), all by their own violation.
		{"keepValue", hammerWorkload, "hammer", stmttest.Subquery, subqueryFinds("gives the subquery")},
		// No row taken for a value that every row matches, found by the rows of a select: 972 seeds
		// (967), 940 (934) of them by their own violation. An update whose commit has no answer tells its caller no
		// count, so the row that it changed shows in the commit alone.
		{"noRowMatches", hammerWorkload, "hammer", stmttest.Subquery, append(subqueryFinds(", and in SQLite"), otherRow)},
		// A subquery of a write in a transaction that reads the newest committed state: 723 seeds (740),
		// 543 (545) of them by a value that is not SQLite's on the state of the transaction. The others
		// find that the committed state lacks a table that the transaction created, which the storage
		// refuses.
		{"outsideTx", hammerWorkload, "hammer", stmttest.Subquery, append(subqueryFinds("gives the subquery"), "the storage core refused a call that the engine had checked")},
		// The values of two subqueries swapped: 741 seeds (756), 727 (739) of them by their own violation.
		// The others find that a value of another type than its column, which the swap gave a condition
		// after the check of the types, reaches the storage, which refuses it, or the engine's own
		// comparison, which fails as an internal error, as in seed 10252.
		{"swapSubqueries", hammerWorkload, "hammer", stmttest.Subquery, append(subqueryFinds("gives the subquery"), "the storage core refused a call that the engine had checked", "internal error: a comparison of a value of kind")},
		// The first row of a subquery with LIMIT 0: 672 seeds (655), all by their own violation.
		{"limitZeroRow", hammerWorkload, "hammer", stmttest.Subquery, subqueryFinds("gives the subquery")},
		// The first row of the access of the conditions alone, and not of the ORDER BY, which changes a
		// value only with LIMIT 1 under an order that the access does not deliver: 898 seeds (943), all
		// by their own violation.
		{"orderIgnored", hammerWorkload, "hammer", stmttest.Subquery, subqueryFinds("gives the subquery")},
		// The value of the first row where a second row is due to fail the subquery, as SQLite gives it:
		// 792 seeds, all by their own violation.
		{"firstOfSeveral", hammerWorkload, "hammer", stmttest.Subquery, subqueryFinds("gives the subquery")},
		// The bugs of arithmetic, on the profile of arithmetic in the hammer environment, which runs more
		// statements on one instance than the default one, of 1000 seeds on 2026-11-30, after a subquery
		// fails at its second row and the generators aim its rows, each bug in a process of its own; the
		// counts in brackets are of the same day before, after the order under a LIMIT was made total.
		// A wrong value or a wrong row
		// of arithmetic shows as the rows of a select
		// that differ from SQLite's on the state that it saw, of its own or in a transaction, and then as
		// what follows from the rows that a write changed wrongly: the replay of the log, a commit of the
		// log that fails in SQLite, a count of changes, the rows of RETURNING, and an evaluation error
		// that no row of SQLite justifies, on the rows that differ; see [arithmeticFinds].
		//
		// The values of SET computed from the row as the assignments before left it: 335 seeds (326), 252
		// (241) of them by their own violation.
		{"setFromNew", hammerWorkload, "hammer", stmttest.Arithmetic, arithmeticFinds(", and in SQLite")},
		// A comparison with a side that is NULL true: 499 seeds (510), 426 (441) of them by their own
		// violation, counted after it was planted in a comparison of two columns too, on 2026-11-26. A condition
		// of a subquery whose arithmetic has a NULL, as `k + ? = 0` with NULL, finds a row for it, which
		// gives the subquery a value where SQLite has none.
		{"nullCompares", hammerWorkload, "hammer", stmttest.Arithmetic, append(arithmeticFinds(", and in SQLite"), "gives the subquery")},
		// An update that stops at its evaluation error and succeeds with the rows before it: 184 seeds
		// (185), 160 (157) of them by their own violation; its commit in the log fails in SQLite, which computes the
		// quirk on every row, in 86 of the 202 of 2026-11-25.
		{"evalStops", hammerWorkload, "hammer", stmttest.Arithmetic, arithmeticFinds(", and in SQLite")},
		// A row whose comparison fails with an evaluation error left out: 299 seeds (304), 286 (291) of
		// them by their own violation. A row left out of the rows of a scalar subquery gives the subquery the value
		// of another row, or NULL, as in seed 22797, whose comparison "x.y" + ? overflows for the
		// largest integer, and which finds nothing without the bug.
		{"errorSkipsRow", hammerWorkload, "hammer", stmttest.Arithmetic, append(arithmeticFinds(", and in SQLite"), "gives the subquery")},
		// A copy of a column alone into a column of another class: 245 seeds, 177 of them by the
		// rules of the types, which refuse the update that succeeded in a transaction, or whose commit the log holds;
		// the storage core refuses the value of another kind than its column; and a copy into
		// the key compares the new key of another kind with the old one, as in seed 11085, which fails as
		// an internal error.
		{"copyAcross", hammerWorkload, "hammer", stmttest.Arithmetic, []string{"the rules of the types of arithmetic refuse it",
			"the storage core refused a call that the engine had checked", "has arithmetic that the rules of its types refuse", "internal error: a comparison of a value of kind"}},
		// A copy of a column alone that keeps the value of the column that it sets: 188 of 1,000 seeds,
		// 183 of them by its own violation or the one that besides has for it.
		{"copySelf", hammerWorkload, "hammer", stmttest.Arithmetic, arithmeticFinds(", and in SQLite")},
		// The bugs of the loop of ExecAll and its commit path, on the profile of several statements, of
		// 1000 seeds on 2026-11-26, each bug in a process of its own, in the hammer environment, which
		// runs more statements on one instance than the default one, but for commitLater. As for every
		// bug, a seed that finds one must have a violation in its list, and need not have each of them
		// there: a list holds the violations that the bug causes itself, and leaves out those that
		// follow from one of them, as the commit of oneCommit that holds a statement after another of
		// its text also gives the violation of verifyTexts "is in commit N, and the statement M before
		// it in the text in commit N", and a call of a transaction after the begin of undoInTx failed
		// gives "no transaction is open".
		//
		// All statements of a text outside a transaction in one commit: 999 seeds, 976 of them by their
		// own violation. The bug logs an ok event for each statement before the commit at the end,
		// so a statement that started after one of them saw a state without it, of its own or in a
		// transaction, and the values of its subqueries were not SQLite's on that state; and the commit
		// at the end can fail, which loses statements whose events said they committed.
		// In seed 8174 a statement reads the table that one before it in the same text creates, with other types.
		{"oneCommit", hammerWorkload, "hammer", stmttest.Several, []string{"is a statement of its own", "was committed before it started", "is not in the log", "was committed before it began", "and SQLite gives", `, and the rule for the type of a value ""`}},
		// The statements after a failed one run: 1000 seeds, all by their own violation.
		{"goOn", hammerWorkload, "hammer", stmttest.Several, []string{"which failed"}},
		// A statement that fails while it runs commits what it changed before it failed, which needs an
		// update that changes rows before it fails on a later one: 234 seeds, 225 of them by their own
		// violation, and the others by an update that failed with an evaluation error, which its caller
		// was told as a statement refused.
		{"commitFailed", hammerWorkload, "hammer", stmttest.Several, []string{"and its caller was told SQLite's error", "and its caller was told skipped"}},
		// A write that another statement follows succeeds with its commit left for the next statement:
		// a crash between the two, which the default environment has, or a commit that then fails loses
		// it, and a statement that started after its event saw a state without it. 610 seeds, 602 of them
		// by their own violation; in 296 of them, a statement is lost whose call never returned because
		// its instance crashed after it, as the crash of [run.crash] aims at such a text.
		{"commitLater", defaultWorkload, "default", stmttest.Several, []string{"is not in the log", "was committed before it began", "was committed before it started"}},
		// The annotation of each statement holds the whole text, which is not the statement's own text,
		// and whose first ID is that of the first statement, which is then in two commits: 999 seeds,
		// each by its own violation.
		{"annotateText", hammerWorkload, "hammer", stmttest.Several, []string{"whose own text is", " and commit ", "is not in the log"}},
		// A failure after the first statement of a text in a write transaction rolls it back and begins a
		// new one: 988 seeds, 518 of them by their own violation. The others find that the place of the
		// writer was free while the caller's transaction was open, that its commit lost the writes
		// before the failure, or that its later statements saw a newer state. In seed 8814, a later
		// statement of the caller's transaction creates again a table whose creation the rollback
		// undid. When the new transaction cannot begin, the caller's transaction has none left to end,
		// as in seed 27822, which finds nothing without the bug.
		{"undoInTx", hammerWorkload, "hammer", stmttest.Several, []string{"whose statements that succeeded and write are", "while the write transaction", "is not in the log", "saw the states", "no transaction is open on the connection", "(write), which began at commit"}},
		// The result of the first statement that sets the count of changes: 983 seeds, all by their own
		// violation, 976 before the result of a call that failed was checked too.
		{"firstResult", hammerWorkload, "hammer", stmttest.Several, []string{"and the events of its statements"}},
		// The bugs of the upserts, on the profile of the upserts in the hammer environment, which runs
		// more statements on one instance than the default one, of 1000 seeds on 2026-12-03, each bug in
		// a process of its own; on 200 seeds, the default environment found each less often. A row that
		// a bug writes wrongly shows as in the bugs of arithmetic: a commit of the log whose rows differ
		// from SQLite's run of its statements, the replay of the log, the rows and the count of changes of
		// later statements, of their own and in a transaction, and an evaluation error that no row of
		// SQLite justifies, on the rows that differ.
		//
		// DO NOTHING that writes its row over the row of its key: 625 seeds, 618 of them by their own
		// violation, a commit that holds a row that SQLite's run of the upsert does not write.
		{"nothingWrites", hammerWorkload, "hammer", stmttest.Upserts, []string{"for its key after the statements of the commit", ", and in SQLite", "the replay of the log holds",
			"rows in SQLite, and its caller was told", "gives the rows of RETURNING", "is in no commit, and changes", "which SQLite's result of its operator justifies"}},
		// DO UPDATE that changes the row where its WHERE does not hold: 590 seeds, 544 of them by their own
		// violation, the count of changes of the upsert, of its own in the log or in a transaction.
		{"whereIgnored", hammerWorkload, "hammer", stmttest.Upserts, []string{"rows in SQLite, and its caller was told", ", and in SQLite", "for its key after the statements of the commit",
			"gives the rows of RETURNING", "the replay of the log holds", "is in no commit, and changes", "which SQLite's result of its operator justifies"}},
		// excluded.c read from the row of the table: 596 seeds, 503 of them by their own violation. Where
		// the value of the row avoids an overflow that the proposed one gives, SQLite shows the quirk where
		// the engine succeeded.
		{"excludedOld", hammerWorkload, "hammer", stmttest.Upserts, []string{"for its key after the statements of the commit", ", and in SQLite", "rows in SQLite, and its caller was told",
			"the replay of the log holds", "gives the rows of RETURNING", "is in no commit, and changes", "which SQLite's result of its operator justifies", "and SQLite shows the quirk",
			"fails in SQLite", "for it after the statements of the commit"}},
		// A row that meets no row of its key counted and not inserted: 992 seeds, 983 of them by their own
		// violation, an upsert of its own that succeeded with one change and is in no commit.
		{"countNoInsert", hammerWorkload, "hammer", stmttest.Upserts, []string{"is not in the log", ", and in SQLite", "rows in SQLite, and its caller was told", "the replay of the log holds",
			"fails in SQLite", "for its key after the statements of the commit", "for it after the statements of the commit", "is in no commit, and changes", "gives the rows of RETURNING",
			"and SQLite shows the quirk"}},
		// RETURNING of DO UPDATE that gives the proposed row: 178 seeds, 123 of them by the rows of a
		// statement in a transaction, and the others by those of a statement of its own, compared with
		// the log. The bug changes no row, so nothing else shows it, and it shows only where DO UPDATE
		// changes the row on a conflict through Query, read to its end, to other values than the
		// proposed ones.
		{"returnProposed", hammerWorkload, "hammer", stmttest.Upserts, []string{", and in SQLite", "gives the rows of RETURNING"}},
		// The parts without a column of DO UPDATE left to the row of a conflict: 244 seeds, all by their own
		// violation, an upsert that inserted its row where the rule fails it at a part, of its own in the
		// log or in a transaction, or that failed at another part than the rule's first.
		{"partsOnConflict", hammerWorkload, "hammer", stmttest.Upserts, []string{"by the rules of order the first failure is"}},
		// A target that is not the key taken as the key: 484 seeds, 420 of them by an upsert that SQLite
		// refuses on the state that it saw, and the others by its commit in the log, which fails in SQLite,
		// or by a refusal of the engine where SQLite's error of the target comes first, as in seed 464.
		{"anyTarget", hammerWorkload, "hammer", stmttest.Upserts, []string{", and in SQLite", "and SQLite gives", "fails in SQLite", "for its key after the statements of the commit", "rows in SQLite, and its caller was told",
			"the replay of the log holds", "gives the rows of RETURNING", "is in no commit, and changes"}},
		// The bugs of the select list, on its profile, which the hammer environment finds in more seeds than
		// the default one, each judged by the rules of the select list (run.listed). The counts are of the
		// first 1,000 seeds of the profile. A sort by an alias that gives its rows in another order than the
		// rules' is found by the rows, and, under a LIMIT, also by the rows that the LIMIT keeps, whose result
		// columns fail where the rules' rows do not, or the reverse.
		//
		// Rows sorted by an alias of an expression left in the order of the access: 162 seeds, 120 of them by
		// its own violation.
		{"unsortedAlias", hammerWorkload, "hammer", stmttest.SelectList, append(slices.Clone(sortedFinds), `, and SQLite columns "`)},
		// A descending key of such a sort taken ascending: 116 seeds, 89 of them by its own violation.
		{"descAscends", hammerWorkload, "hammer", stmttest.SelectList, append(slices.Clone(sortedFinds), `, and SQLite columns "`)},
		// The select list of every row computed before the LIMIT cuts the rows: 203 seeds, 99 of them by its
		// own violation, by a failure of a row that the LIMIT leaves out, before the rows that the rules give.
		{"listBeforeLimit", hammerWorkload, "hammer", stmttest.SelectList, []string{"before its failure, and the rules", "by the rules of order the select fails nowhere", "internal error: the column at", "internal error: a value of type"}},
		// A key error reported after the partial spool drains. Of 93 detections, 65 name this violation.
		{"keyFailsLate", hammerWorkload, "hammer", stmttest.SelectList, []string{"before a key of the sort fails", "by the rules of order a key of the sort fails first"}},
		// A comparison with NULL as a result column that gives 0: 271 seeds, 249 of them by its own violation,
		// by the rows, or by a sort by its alias that puts other rows before a failure.
		{"nullComparesZero", hammerWorkload, "hammer", stmttest.SelectList, []string{"and the rules, in their order", "before its failure, and the rules"}},
		// IS NOT NULL as a result column that gives what IS NULL gives: 359 seeds, 337 of them by its own
		// violation, by the rows, or by the rows before a failure.
		{"notNullIsNull", hammerWorkload, "hammer", stmttest.SelectList, []string{"and the rules, in their order", "before its failure, and the rules"}},
		// EXISTS that gives 1 where no row passes: 945 seeds, 903 of them by its own violation, by the access
		// of a select whose WHERE the model finds false, by the rows, and by every write with EXISTS in its
		// WHERE that changes rows that SQLite does not change, and what follows from those rows.
		{"existsAlways", hammerWorkload, "hammer", stmttest.SelectList, []string{"and the model chooses no row", `, and the model by none "`, "rows in SQLite, and its caller was told", "and the rules, in their order", ", and in SQLite",
			"for its key after the statements of the commit", "for it after the statements of the commit", "the replay of the log holds", "by the rules of order the select fails nowhere",
			"before its failure, and the rules", "fails in SQLite", "is in no commit, and changes", ", and the engine computes ", "the engine reports no access of a query that failed on no subquery",
			"by the rules of order the first failure is", "by the rules of order subquery", "is not in the log", "gives the subquery", "by the rules of order a key of the sort fails first",
			"the engine computed no scalar subquery",
			// In seed 5617 NOT EXISTS over an empty table is false, so the engine does not read the table of the select.
			`the event of the join has statement.access "none", and the model "full_scan"`}},
		// EXISTS that computes its select list on the row that it finds: 228 seeds, 125 of them by its own
		// violation, by a statement that fails where the rules fail nowhere or later, at a subquery that
		// EXISTS precedes.
		{"existsComputesList", hammerWorkload, "hammer", stmttest.SelectList, existsFinds},
		// EXISTS that reads past the first row that passes: 74 of the first 300 seeds by its own violation, as
		// existsComputesList.
		{"existsReadsOn", hammerWorkload, "hammer", stmttest.SelectList, append(slices.Clone(existsFinds), "by the rules of order a key of the sort fails first")},
		// A select of LIMIT 0 that computes its subqueries: 174 seeds, 164 of them by its own violation.
		{"limitZeroComputes", hammerWorkload, "hammer", stmttest.SelectList, []string{"a select of LIMIT 0 computes nothing", "which is of a select of LIMIT 0, which computes no subquery"}},
		// Subqueries computed in the reverse of the order of the text: 55 seeds, 40 of them by its own
		// violation, by the error of a later subquery where an earlier one fails too.
		{"subqueriesReversed", hammerWorkload, "hammer", stmttest.SelectList, []string{"by the rules of order subquery", "by the rules subquery", "the first that finds more than one row"}},
		// EXISTS in the WHERE of an update or a delete computed again after each row that it changes: 72
		// seeds, 58 of them by its own violation, by the count of changes, and by the rows that differ after
		// it.
		{"existsAgain", hammerWorkload, "hammer", stmttest.SelectList, []string{"rows in SQLite, and its caller was told", "and the rules, in their order", "the replay of the log holds",
			"for it after the statements of the commit", ", and in SQLite", "for its key after the statements of the commit", ", and the engine computes ", "fails in SQLite",
			"by the rules of order the statement fails nowhere", "by the rules of order the select fails nowhere", "is in no commit, and changes", "before its failure, and the rules", "gives the subquery",
			"the engine computed no scalar subquery", "and the model chooses no row"}},
		// A select without FROM that gives its row twice: 755 seeds, each by its own violation.
		{"noFromTwice", hammerWorkload, "hammer", stmttest.SelectList, []string{"and the rules, in their order"}},
		// An alias lost from the names of the columns: 983 seeds, each by its own violation.
		{"aliasLost", hammerWorkload, "hammer", stmttest.SelectList, []string{"and the columns are"}},
		// The bugs of the defaults that are expressions and of randomblob, on the profile computed in the
		// hammer environment, which finds each in more seeds than the default one, of 1000 seeds on
		// 2026-12-08. A default that a bug computes wrongly shows as a row of a commit of the log that
		// differs from SQLite's run of its insert, the replay of the log, the rows and the count of changes
		// of later statements, and an insert that is judged by the rules of a default, [run.defaulted].
		// The host gives randomblob the bytes of SQLite's fixed function and the clock stands, so a bug
		// that only computes a value of randomblob or strftime once too often or too seldom gives the
		// same values and is not among them; see docs/todo/generated-workload.md.
		//
		// A NULL that an insert gives to a column whose default is an expression replaced by the default:
		// 357 seeds, 234 of them by their own violation, a row of a commit that SQLite's run of the insert
		// does not hold.
		{"nullTakesDefault", hammerWorkload, "hammer", stmttest.Computed, []string{"for its key after the statements of the commit", ", and in SQLite", "rows in SQLite, and its caller was told",
			"fails in SQLite", "and the rules compute no default that fails", "the replay of the log holds", "gives the rows of RETURNING", "and by the rules the default of the column",
			"for it after the statements of the commit", "and the rule for the type of a value "}},
		// The key looked for before the defaults are computed, so that UNIQUE comes where an error of a
		// default or NOT NULL is due: 77 seeds, 67 of them by their own violation, and the others by UNIQUE
		// in a transaction where SQLite gives NOT NULL or the refusal of a type.
		{"uniqueFirst", hammerWorkload, "hammer", stmttest.Computed, []string{"and by the rules the default of the column", ", and in SQLite"}},
		// The evaluation error of a default as NULL: 208 seeds, all by their own violation.
		{"defaultErrorNull", hammerWorkload, "hammer", stmttest.Computed, []string{"and by the rules the default of the column"}},
		// The operands of each operation of two of a stored default read in the reverse order: 348 seeds,
		// 318 of them by their own violation.
		{"operandsReversed", hammerWorkload, "hammer", stmttest.Computed, []string{"for its key after the statements of the commit", ", and in SQLite", "the replay of the log holds",
			"and by the rules the default of the column", "rows in SQLite, and its caller was told", "fails in SQLite", "gives the rows of RETURNING", "is in no commit, and changes",
			"for it after the statements of the commit", "which SQLite's result of its operator justifies"}},
		// excluded.c of a column whose default the insert computed read as NULL by DO UPDATE: 194 seeds, 129
		// of them by their own violation, the rows of a statement in a transaction or of a select after it.
		{"excludedNoDefault", hammerWorkload, "hammer", stmttest.Computed, []string{", and in SQLite", "for its key after the statements of the commit", "rows in SQLite, and its caller was told",
			"is in no commit, and changes", "the replay of the log holds", "gives the rows of RETURNING", "fails in SQLite", "for it after the statements of the commit"}},
		// A value of SET with randomblob and no column computed once, before the rows: 180 seeds, all by
		// their own violation, the error of a length where SQLite's run reaches the call for no row.
		{"randomOnce", hammerWorkload, "hammer", stmttest.Computed, []string{"which SQLite's result of its operator justifies it for no row"}},
		// A comparison of a WHERE with randomblob and no column as a constant that serves the access: 270
		// seeds, all by their own violation, as randomOnce.
		{"randomServes", hammerWorkload, "hammer", stmttest.Computed, []string{"which SQLite's result of its operator justifies it for no row", openRuns[0]}},
		// The bugs of count(*), on the profile aggregates in the hammer environment, judged by the
		// rules of the select list (run.listed), of 1,000 seeds on 2026-12-16.
		//
		// Counting before the WHERE filter. In one seed min(x - 3) of a row that the filter leaves out
		// overflows before the sum of the rows that it keeps.
		{"countBeforeFilter", hammerWorkload, "hammer", stmttest.Aggregates, []string{"and the rules, in their order", "by the rules of order the first failure is", "by the rules of order the select fails nowhere",
			`gives evaluation error ("s4ql: integer overflow in - (at offset N)"), and aggregate finalization requires 1/1: integer overflow`}},
		// Leaving out the last row when at least one row matched.
		{"countDropLast", hammerWorkload, "hammer", stmttest.Aggregates, []string{"and the rules, in their order", "by the rules of order the first failure is", "by the rules of order the select fails nowhere", "and the rules ", "by the rules subquery ", "the engine computed no scalar subquery", `, and SQLite columns "`}},
		// Yielding no row over an empty input. In one seed this gives
		// a null scalar instead of dividing by a count of zero.
		{"countNoEmptyRow", hammerWorkload, "hammer", stmttest.Aggregates, []string{"and the rules, in their order", "and the rules ", "by the rules of order the first failure is", "by the rules subquery ", "the engine computes null for subquery 1, and by the rules it fails, s4ql: division by zero in /"}},
		// Reading committed state in a write transaction, missing the transaction's own writes.
		// In one seed the committed rows omit the value -9223372036854775807
		// that overflows the subtraction in EXISTS. In another they omit
		// the second row, so sum(MaxInt64) no longer overflows.
		// In one seed the committed table is empty. The transaction's
		// six rows make both sum(1e308) and avg(1e308) non-finite.
		// In one seed the transaction created parts. The separate reader
		// sorts one committed row instead of reading eleven by that index.
		// In one seed the same reader misses falling, created by
		// transaction 10, and scans by k alone instead of pinning h.
		// In 27411 it misses rising, created by transaction 4.
		// In 6963 it misses keyed, created by transaction 22.
		// In 7027 it misses the table of a GROUP BY without a function.
		// In 19 it misses the table read by the scalar subquery.
		// In 25587 it reads another least value than the transaction wrote, for groups in a random order.
		{"countOutsideTx", hammerWorkload, "hammer", stmttest.Aggregates, []string{"and the rules, in their order", shuffledRows, "no matching group order: [backward true: got access a scan of every row, sorted, want ", "aggregate query in a write transaction: gives ", "aggregate query in a write transaction: with the arguments ",
			// In 20019 the committed table lacks the column that a subquery names, which is then one of the statement.
			`the engine refuses the join with "", and the rules with "correlated subquery in the select list beside an aggregate or a GROUP BY"`, "the engine reports no access of a query that failed on no subquery", "and the model chooses ", ", and the engine computes ", "the engine computed no scalar subquery", "aggregate query in a write transaction: succeeds, and SQLite gives", "by the rules of order the select fails nowhere", "by the rules of order the first failure is", "by the rules of order subquery 1 fails first, s4ql: integer overflow in -", "aggregate finalization requires 1/1: integer overflow",
			"grouped query reported no access", "by the rules of order subquery 2 fails first, s4ql: division by zero in /",
			"got access a scan of every row, sorted, want {Covering:false Access:a scan of the index parts, delivered",
			"got access a scan of every row, sorted, want {Covering:false Access:a scan of the index rising, delivered",
			"got access a scan of every row, sorted, want {Covering:false Access:a scan of the index keyed, delivered",
			"got access a scan to an upper bound, sorted, want {Covering:false Access:a scan of the index falling with 1 pinned",
			`rows ["null"] (""), and aggregate finalization requires s4ql: real result that is not finite in sum (`,
			`rows ["null"] (""), and aggregate finalization requires s4ql: real result that is not finite in avg (`}},
		// Drawing a backward scan direction for an aggregate query.
		// The bugs of count(x), min(x), max(x), expressions over aggregates, and aggregate scalar
		// subqueries, on the profile aggregates in the hammer environment.
		//
		// count(x) counting NULL argument values as non-NULL.
		{"countArgCountsNull", hammerWorkload, "hammer", stmttest.Aggregates, []string{"and the rules, in their order", "and the rules ", "by the rules of order the first failure is", "by the rules of order the select fails nowhere", "by the rules subquery ", "and by the rules it fails", "the engine computed no scalar subquery"}},
		// min(x) treating NULL as smaller than every non-NULL value.
		// In one seed the NULL minimum hides overflow in max(x) - min(x).
		{"minTakesNull", hammerWorkload, "hammer", stmttest.Aggregates, []string{"and the rules, in their order", "the engine computes null for subquery 1, and by the rules it fails, s4ql: integer overflow in -", "and the rules ", "by the rules of order the first failure is", "by the rules of order the select fails nowhere", "by the rules subquery ", "the engine computed no scalar subquery"}},
		// max(x) comparing text and blobs by byte length first.
		// A select shows the longest text in place of the greatest, as in seed 3, more often than a subquery does.
		{"maxByLength", hammerWorkload, "hammer", stmttest.Aggregates, []string{"and the rules, in their order", "and the rules ", "by the rules of order the first failure is", "by the rules of order the select fails nowhere", "by the rules subquery ", "the engine computed no scalar subquery"}},
		// max(x) leaving out the last passing row.
		// In one seed dropping 327 makes max(x) - min(x) zero instead of
		// overflowing when the other value is -9223372036854775807. In seed
		// 29683 dropping MaxInt64 also leaves a difference that fits.
		{"maxDropLast", hammerWorkload, "hammer", stmttest.Aggregates, []string{"and the rules, in their order", "and the rules ", "by the rules of order the first failure is", "by the rules of order the select fails nowhere", "by the rules subquery ", "the engine computed no scalar subquery", "and by the rules it fails, s4ql: integer overflow in -"}},
		// min(x)/max(x) keeping a winning value without copying it out of a reused row buffer.
		{"aggNoCopyWinner", hammerWorkload, "hammer", stmttest.Aggregates, []string{"and the rules, in their order", "and the rules ", "by the rules of order the first failure is", "by the rules of order the select fails nowhere", "by the rules subquery ", "and by the rules it fails", "the engine computed no scalar subquery"}},
		// Expressions over aggregate results computed from the first row's aggregate values.
		{"aggExprFromFirst", hammerWorkload, "hammer", stmttest.Aggregates, []string{"and the rules, in their order", "and the rules ", "by the rules of order the first failure is", "by the rules of order the select fails nowhere", "by the rules subquery ", "and by the rules it fails", "and the error is at no operator of the statement", "the engine computed no scalar subquery", `, and SQLite columns "`}},
		// Aggregate scalar subqueries in a write transaction reading committed state on a fresh reader.
		{"aggSubqueryOutsideTx", hammerWorkload, "hammer", stmttest.Aggregates, []string{"the engine computes ", "the engine computed no scalar subquery", "by the rules subquery ", ": gives ", ": succeeds, and SQLite gives", "and the rules, in their order", "and the error is at no operator of the statement", "changes ", "the storage core refused a call that the engine had checked"}},
		// UPDATE or DELETE with an aggregate scalar subquery recomputing its subqueries after each changed row.
		// In one seed, setting a value to MinInt64 makes max(x) - min(x) overflow
		// only when the subquery runs again after the first change.
		// In another, writing MaxInt64 does the same for sum(x) + 2.
		// In one seed the scan revisits a changed primary key until the
		// multiplication in SET overflows on the seventh visit.
		{"aggSubqueryOwnChanges", hammerWorkload, "hammer", stmttest.Aggregates, []string{"rows in SQLite, and its caller was told", "for its key after the statements of the commit", "for it after the statements of the commit", "is in no commit, and changes", "gives the rows of RETURNING", ", and in SQLite", "the replay of the log holds", "fails in SQLite", "the engine computes ", "by the rules subquery ", `gives evaluation error ("s4ql: integer overflow in - (at offset `, `gives evaluation error ("s4ql: integer overflow in + (at offset `,
			`gives evaluation error ("s4ql: integer overflow in * (at offset N)"), and by the rules of order the statement fails nowhere`}},
		// Integer aggregate scalar subquery returning 0 in place of NULL. In seed 13939 the subquery is correlated,
		// so its values are not listed, and a delete takes rows that a comparison with NULL leaves. In 8723 a select takes them, in a random order.
		{"aggSubqueryNullZero", hammerWorkload, "hammer", stmttest.Aggregates, []string{"the engine computes 0 for subquery ", " changes, and SQLite 0", shuffledRows}},
		// A rounded sum can change either the row or a scalar subquery.
		{"sumPlain", hammerWorkload, "hammer", stmttest.Aggregates, []string{"and the rules, in their order", "and the rules [real "}},
		// Reversing the inputs can also hide or introduce a running overflow.
		// In one seed it masks an overflow in the outer expression.
		// In one seed a scalar sum differs by one bit in SELECT and DELETE.
		// In one seed reversing -1, 1, MaxInt64 overflows before
		// the next group's division by zero in HAVING.
		{"sumReverse", hammerWorkload, "hammer", stmttest.Aggregates, []string{"and the rules, in their order",
			sumPlusOverflow, secondInsteadOfOverflow,
			`1/1: integer overflow (""), and no matching group order: [backward true: by the rules of order the first failure is s4ql: division by zero in / (at offset N)`,
			"for subquery 1, and the rules [real ",
			"aggregate finalization requires 1/1: integer overflow", "and by the rules it fails, 1/1: integer overflow",
			`1/1: integer overflow (""), and by the rules of order the select fails nowhere`,
			`1/1: integer overflow (""), and the engine computed no scalar subquery, and none fails by the rules`,
			`1/1: integer overflow (""), and by the rules of order the first failure is s4ql: integer overflow in +`,
			`1/1: integer overflow (""), and by the rules of order the first failure is s4ql: integer overflow in -`}},
		// A wrapped or recovered integer total succeeds where finalization must fail.
		{"sumWrap", hammerWorkload, "hammer", stmttest.Aggregates, []string{"aggregate finalization requires 1/1: integer overflow", "and by the rules it fails, 1/1: integer overflow", sumPlusOverflow, secondInsteadOfOverflow, overflowLost}},
		{"sumFinalOverflow", hammerWorkload, "hammer", stmttest.Aggregates, []string{"aggregate finalization requires 1/1: integer overflow", "and by the rules it fails, 1/1: integer overflow", sumPlusOverflow, secondInsteadOfOverflow, overflowLost}},
		// A truncated average or a divisor including NULL changes a real result.
		// In one seed truncating the divisor to zero makes 1.0 / avg(x) fail.
		{"avgInteger", hammerWorkload, "hammer", stmttest.Aggregates, []string{"and the rules, in their order", "and the rules [real ", `gives evaluation error ("s4ql: division by zero in / (at offset `}},
		// In seed 18707 the average of -1e308 and six NULLs is small enough for its product with 10.0 to be finite.
		{"avgCountsNull", hammerWorkload, "hammer", stmttest.Aggregates, []string{"and the rules, in their order", "and the rules [real ",
			`(""), and by the rules of order the first failure is s4ql: real result that is not finite in * (at offset N)`}},
		// The zero also makes division by an empty sum fail. In seed 19475 the select has a correlated subquery,
		// so its rows are judged as those of a join are.
		{"sumEmptyZero", hammerWorkload, "hammer", stmttest.Aggregates, []string{"and the rules, in their order", "and the rules [null]", `gives evaluation error ("s4ql: division by zero in / (at offset `,
			`select of one table with aggregates with other rows: the engine gives the error ""`, `, and SQLite columns "`}},
		// The sign of zero reveals which tied value max kept.
		// Keep the longer searches for a trimmed blob, a pinned suffix,
		// and a scalar draw off the first race shard. It also runs the
		// other engine tests. The shards take turns by list index.
		// In 21203, splitting the NULL group changes its maximum from
		// 11 to 10. In 1939 the only group in detail has key 3, so
		// dropping either end gives the scalar NULL instead.
		// In 499, 3123, and 13171 each part of the split group has a sum, where the sum of the whole group overflows, and the
		// second row of the subquery fails in its place.
		{"groupNull", hammerWorkload, "hammer", stmttest.Aggregates, []string{"and the rules, in their order,", "for subquery 1, and the rules [", secondInsteadOfOverflow}},
		{"groupNullTail", hammerWorkload, "hammer", stmttest.Aggregates, []string{"and the rules, in their order,"}},
		// In 18483 folding leaves a single text group instead of two.
		// In 26803 that changes max(k) from 12 to 13.
		// In 9139 trimming raises max(k) from 10 to 11. In 5491
		// dropping the first group hides its overflowing sum.
		{"groupFoldText", hammerWorkload, "hammer", stmttest.Aggregates, []string{"and the rules, in their order,", missingSecondGroup, "for subquery 1, and the rules ["}},
		// In 9779 moving a singleton into the next group leaves one max(d).
		{"groupCarry", hammerWorkload, "hammer", stmttest.Aggregates, []string{"and the rules, in their order,", missingSecondGroup, "for subquery 1, and the rules ["}},
		// The bugs of the cursor over groups, which a loop over the same aggregate does not have.
		{"cursorGroupEarly", defaultWorkload, "default", stmttest.Aggregates, []string{"and the rules, in their order,"}},
		{"cursorGroupSkips", defaultWorkload, "default", stmttest.Aggregates, []string{"and the rules, in their order,"}},
		// In 26323 the group of the last run takes a place of the LIMIT, before a group that overflows.
		{"cursorKeepsGroup", defaultWorkload, "default", stmttest.Aggregates, []string{"and the rules, in their order,", "aggregate finalization requires 1/1: integer overflow after ["}},
		// In 18483 trimming makes one group of the two of a scalar subquery, which the rules refuse for its second row.
		{"groupTrimBlob", hammerWorkload, "hammer", stmttest.Aggregates, []string{"and the rules, in their order,", "for subquery 1, and the rules [", "and by the rules it fails, s4ql: subquery used as a value gave more than one row"}},
		{"groupDropFirst", hammerWorkload, "hammer", stmttest.Aggregates, []string{"and the rules, in their order,", "for subquery 1, and the rules [", "aggregate finalization requires 1/1: integer overflow after []", "and by the rules it fails, s4ql: subquery used as a value gave more than one row", overflowLost}},
		{"groupDropLast", hammerWorkload, "hammer", stmttest.Aggregates, []string{"and the rules, in their order,", "for subquery 1, and the rules [", "and by the rules it fails, s4ql: subquery used as a value gave more than one row"}},
		{"groupHavingLate", hammerWorkload, "hammer", stmttest.Aggregates, []string{"(1/1: integer overflow), and the rules, in their order,"}},
		// In one seed the NULL group wins the scalar's sort by
		// sum(k) when max(g) >= 1 lets it through, giving 8 for 6.
		{"groupHavingNull", hammerWorkload, "hammer", stmttest.Aggregates, []string{"and the rules, in their order,", "for subquery 1, and the rules ["}},
		{"groupHavingZero", hammerWorkload, "hammer", stmttest.Aggregates, []string{"s4ql: division by zero in /"}},
		{"groupLimitRejected", hammerWorkload, "hammer", stmttest.Aggregates, []string{"and the rules, in their order,"}},
		{"groupErrorFirst", hammerWorkload, "hammer", stmttest.Aggregates, []string{"before 1/1: integer overflow got", "before s4ql: division by zero in /"}},
		// In 7827 taking the first value (8) hides the second group's overflow.
		{"groupScalarFirst", hammerWorkload, "hammer", stmttest.Aggregates, []string{missingSecondGroup, "for subquery 1, and by the rules it fails, 1/1: integer overflow"}},
		// In 1875 the fresh reader sees no groups where the writer sees two.
		// In 7731 it sees no group that overflows, where the writer has one. In 12179, 12307, and 25075 it sees two groups, and
		// the second fails in place of the overflow.
		{"groupScalarOutside", hammerWorkload, "hammer", stmttest.Aggregates, []string{"for subquery 1, and the rules [", "for subquery 1, and by the rules it fails, 1/1: integer overflow", secondInsteadOfOverflow, missingSecondGroup, "the storage core refused a call that the engine had checked: no such table:", "the storage core refused a call that the engine had checked: no such index:",
			`more than one row (at offset N)"), and the engine computed no scalar subquery, and none fails by the rules`,
			// The groups that a write before it in the transaction made or removed.
			`gives 1/1: integer overflow (""), and by the rules subquery 1 fails first, s4ql: subquery used as a value gave more than one row`}},
		// In 467 the order is that of a scalar subquery, whose LIMIT then takes the last group.
		{"groupRankReverse", hammerWorkload, "hammer", stmttest.Aggregates, []string{"rows reversed aggregate direction", "scalar reversed aggregate direction"}},
		{"groupRankNull", hammerWorkload, "hammer", stmttest.Aggregates, []string{"rows high NULL score"}},
		// One seed gives 9 instead of 10 when counts tie.
		{"groupRankSecond", hammerWorkload, "hammer", stmttest.Aggregates, []string{"rows ascending second rank term", "scalar ascending second rank term"}},
		{"groupRankAlias", hammerWorkload, "hammer", stmttest.Aggregates, []string{"rows first result for aggregate alias"}},
		{"groupRankLimitFirst", hammerWorkload, "hammer", stmttest.Aggregates, []string{"rows limited before ranking"}},
		{"groupRankShort", hammerWorkload, "hammer", stmttest.Aggregates, []string{"rows short ranked limit"}},
		{"groupRankZero", hammerWorkload, "hammer", stmttest.Aggregates, []string{"s4ql: division by zero in /"}},
		{"groupRankExpr", hammerWorkload, "hammer", stmttest.Aggregates, []string{"rows first aggregate for expression"}},
		{"groupSignedZero", hammerWorkload, "hammer", stmttest.Aggregates, append([]string{"rows split signed zero"}, givenZero...)},
		{"groupLastKey", hammerWorkload, "hammer", stmttest.Aggregates, givenZero},
		{"groupUnstable", defaultWorkload, "default", stmttest.Crossed, firstRow},
		// One seed gives DELETE 1 instead of 13 without sum(k) < 17.
		{"groupHavingIgnored", hammerWorkload, "hammer", stmttest.Aggregates, []string{"rows ignored aggregate HAVING", "scalar ignored aggregate HAVING"}},
		// In one seed LIMIT 1 stops after (-3,1), hiding the error altogether.
		{"groupKeyLate", hammerWorkload, "hammer", stmttest.Aggregates, []string{"by the rules of order the first failure is s4ql: division by zero in /", "before s4ql: division by zero in /"}},
		{"groupRankLast", hammerWorkload, "hammer", stmttest.Aggregates, []string{"scalar last ranked group"}},
		// The read spool also retains the earlier of two fully tied candidates.
		// Ranked groups have a total order, so TestReadSpoolCandidates checks that case.
		// All rows of a RETURNING tie, so the bug reverses them too, as in seed 30643.
		// The rows of a group tie in the sort that groups them, and a sum in the order of the primary key adds them as they come, as in seed 595.
		{"spoolReverseTies", hammerWorkload, "hammer", stmttest.Aggregates, []string{", matches rows reversed", ": the engine gives the rows\n", "and the rules, in their order, ["}},
		// One seed also exposes a lost DESC in the spool of the scalar alone. In seed 10771 it also loses that
		// of an alias sort in a database.
		{"spoolFirstDirection", hammerWorkload, "hammer", stmttest.Aggregates, []string{"rows ascending spool suffix", "scalar ascending spool suffix", "and the rules, in their order, ["}},
		// In seeds 51 and 10771 it also keeps the wrong rows of an alias sort in a database.
		{"spoolEvictBest", hammerWorkload, "hammer", stmttest.Aggregates, []string{"rows evicted best candidate", ", matches best winner evicted", "and the rules, in their order, ["}},
		// A stale default changes a row in the log. A stale lease admits a
		// spare read, and a stale cache position stops the new holder.
		// A peer can also recreate a generated table with a new default.
		// In seed 27314 an integer expression survives a change to REAL. In seed 3730 the stale default has a value
		// where the new one fails, so the row gets as far as its NOT NULL.
		{"defaultKept", turnsWorkload, "turns", stmttest.Computed, []string{"of the table relay, and SQLite holds", "insert computing a default: it upserts the row", "s4ql: internal error: the default of the column ", "and the rules compute no default that fails", ", and by the rules the default of the column "}},
		{"leaseKept", turnsWorkload, "turns", stmttest.Computed, []string{"spare read after another instance committed: succeeded", "spare read after another instance committed: SQLite's error () 1/1: no such table: relay"}},
		{"positionKept", turnsWorkload, "turns", stmttest.Computed, []string{"so the file at its path is not the one that the instance writes to"}},
		// In seed 1106 a refusal names the table and the column as they were before a peer created them again in other
		// case. In seed 28914 a row takes the default of a generated table before that.
		{"tableKept", turnsWorkload, "turns", stmttest.Computed, []string{
			"table relay has no column named ", "NOT NULL constraint failed: ", "of the table relay, and SQLite holds",
			"the storage core refused a call that the engine had checked: invalid:",
			"and the rule for the type of a value", "different spelling in RETURNING: ", "different spelling in UNIQUE: ", "different spelling in DEFAULT: ",
			`, and the rules ["s4ql: not supported: an expression of type `, " for its key after the statements of the commit",
		}},
		// The old access projects the star of relay at its old width. Seed 18 asks for the fourth
		// column after the peer dropped it, and seed 210 omits it after the peer added it.
		{"accessKept", turnsWorkload, "turns", stmttest.Computed, []string{
			"missed the peer's default by equality",
			`invalid: the column at 3 of the table "relay" is out of range or out of order among its 3 columns`,
			"s4ql: internal error: the column at 3, which the scan did not ask for",
		}},
		{"indexesKept", turnsWorkload, "turns", stmttest.Computed, []string{"no such index: \"relay_v\"", "wrong access to relay", "s4ql: internal error: the storage core refused a call that the engine had checked: no such index: "}},
		{"columnsKept", turnsWorkload, "turns", stmttest.Computed, []string{"different result columns: "}},
		// A reader runs its statement against the tables that it knew before the change of a peer or of its own instance.
		{"versionKept", turnsWorkload, "turns", stmttest.Computed, []string{"no such index: ", "no such column: ", "different result columns: ", "wrong access to relay"}},
		{"spoolSeparate", hammerWorkload, "hammer", stmttest.Aggregates, []string{"two read spools exceeded"}},
		{"spoolKeepCharge", hammerWorkload, "hammer", stmttest.Aggregates, []string{"retained winner fits but was refused"}},
		{"spoolSeparateSorter", hammerWorkload, "hammer", stmttest.Aggregates, []string{"sorter and spool exceeded"}},
		{"spoolDoubleRelease", hammerWorkload, "hammer", stmttest.Aggregates, []string{"late wide winner exceeded"}},
		// In seed 10771 it also keeps the wrong rows of an alias sort in a database.
		{"spoolFirstTerm", hammerWorkload, "hammer", stmttest.Aggregates, []string{"rows ranked by the first term alone", "rows limited before ranking", "and the rules, in their order, ["}},
		// Their probes group nothing.
		{"sortUncharged", hammerWorkload, "hammer", stmttest.Aggregates, []string{"alias sort in Go exceeded"}},
		{"returningUncharged", hammerWorkload, "hammer", stmttest.Aggregates, []string{"returning in Go exceeded"}},
		// The bugs of the loops of a join. A row that is missing or too many changes the value of an
		// aggregate, which counts as another row, and comes before an error or hides it.
		{"joinUnmatchedLost", defaultWorkload, "default", stmttest.Joins, append(joinFinds(left, "without some rows", "with other rows", "with other rows before its error", "with another error"), moved)},
		{"joinNullsAlways", defaultWorkload, "default", stmttest.Joins, append(joinFinds(left, "with rows too many", "with other rows", "with other rows before its error", "with another error"), unmatched, moved)},
		// In seed 13460 the IN of the ON on the left table gives its scan the lookups of the list.
		{"joinOnFilters", defaultWorkload, "default", stmttest.Joins, append(joinFinds(left, "without some rows", "with other rows", "with other rows before its error", "with another error", "with its rows in another order"), unmatched, "the event of the join has statement.access", "the event of the join has statement.in.lookups")},
		{"joinWhereMatches", defaultWorkload, "default", stmttest.Joins, append(joinFinds(left, "with rows too many", "with other rows", "with other rows before its error", "with another error"), unmatched, moved)},
		{"joinFalseEmpties", hammerWorkload, "hammer", stmttest.Joins, append(joinFinds(left, "without some rows", "with another error"), `the event of the join has statement.access "none"`, "left join with aggregates with other rows: the engine gives")},
		{"joinInnerBackward", defaultWorkload, "default", stmttest.Joins, append(slices.Clip(turned), "join with aggregates with another error: the engine gives")},
		{"joinOuterDirection", defaultWorkload, "default", stmttest.Joins, turned},
		{"joinNullKeySkips", defaultWorkload, "default", stmttest.Joins, append(joinFinds(left, "without some rows", "with other rows", "with other rows before its error", "with another error"), unmatched, moved)},
		// A match of two NULLs takes the place of a row of NULLs, which `is null` or HAVING can keep alone.
		{"joinNullEquals", defaultWorkload, "default", stmttest.Joins, slices.Concat(joinFinds([]string{"inner", "left"}, "with rows too many", "with other rows", "with other rows before its error", "with another error"), joinFinds(left, "without some rows"), []string{unmatched})},
		{"joinSecondMatch", defaultWorkload, "default", stmttest.Joins, joinFinds(both, "without some rows", "with other rows", "with other rows before its error", "with another error")},
		{"joinMatchKept", defaultWorkload, "default", stmttest.Joins, append(joinFinds(left, "without some rows", "with other rows", "with other rows before its error", "with another error"), unmatched, moved)},
		{"joinKeyKept", defaultWorkload, "default", stmttest.Joins, append(joinFinds(both, "with other rows", "without some rows", "with rows too many", "with other rows before its error", "with another error"), unmatched, moved)},
		{"joinWhereFirst", hammerWorkload, "hammer", stmttest.Joins, joinFinds(left, "with another error")},
		{"joinLimitFirst", hammerWorkload, "hammer", stmttest.Joins, []string{"left join in sorted order with other rows: the engine gives", "inner join in sorted order with other rows: the engine gives",
			"left join in sorted order with another error: the engine gives", "inner join in sorted order with another error: the engine gives", unmatched}},
		// The bugs of the cursor over the rows of a join, which a loop over the same join does not have. No join with aggregates
		// has one.
		{"cursorJoinHolds", defaultWorkload, "default", stmttest.Joins, append(joinGives("without some rows", "with rows too many", "with other rows", "with other rows before its error", "with another error"), unmatched, crossed)},
		{"cursorOuterLost", defaultWorkload, "default", stmttest.Joins, append(joinGives("without some rows", "with other rows", "with other rows before its error", "with another error"), unmatched)},
		{"cursorInnerLate", defaultWorkload, "default", stmttest.Joins, []string{crossed}},
		{"cursorKeepsMatch", hammerWorkload, "hammer", stmttest.Joins, append(joinGives("without some rows", "with other rows", "with other rows before its error", "with another error"), unmatched)},
		{"joinUncharged", hammerWorkload, "hammer", stmttest.Joins, []string{"two spools of a grouped left join exceeded", "two spools of a grouped join exceeded"}},
		// The bugs of DISTINCT. One that changes the value of a subquery gives other rows, or another error.
		// Under these two the first row can be another one, and a scalar subquery takes the first, so
		// that the statement around it reads other rows.
		{"cursorDistinctForgets", defaultWorkload, "default", stmttest.Distinct, distinctFinds(anywhere, []string{"delivered", "sorted"}, "with rows too many", "with other rows", "with other rows before its error")},
		{"distinctLimitFirst", defaultWorkload, "default", stmttest.Distinct, append(distinctFinds(anywhere, anyOrder, "without some rows", "with other rows", "with rows too many", "with another row of a group", "with another error", "with other rows before its error"), compared, "gives the subquery")},
		{"distinctUnsorted", defaultWorkload, "default", stmttest.Distinct, append(distinctFinds(anywhere, inSort, "with rows too many", "with its rows in another order", "with other rows", "with other rows before its error"), spooled, compared, "gives the subquery")},
		{"distinctLastLeftOut", defaultWorkload, "default", stmttest.Distinct, append(distinctFinds(anywhere, anyOrder, "without some rows", "with other rows", "with other rows before its error"), compared)},
		// An error on another row than the first comes after another number of rows.
		{"distinctShowsLast", defaultWorkload, "default", stmttest.Crossed, firstRow},
		{"distinctKeyDropsJoin", hammerWorkload, "hammer", stmttest.Distinct, append(distinctFinds(joinsAlone, inSort, "with rows too many", "with other rows"), spooled)},
		{"distinctIndexUnique", defaultWorkload, "default", stmttest.Distinct, append(append(distinctFinds(table, anyOrder, "with rows too many", "with other rows", "with other rows before its error"), spooled), severalRows...)},
		{"distinctEvicts", defaultWorkload, "default", stmttest.Distinct, append(distinctFinds(anywhere, inSort, "without some rows"), spooled)},
		// The duplicates in the spool also take the places of rows under a LIMIT.
		{"distinctEveryRow", hammerWorkload, "hammer", stmttest.Distinct, append([]string{"repeated text of a DISTINCT fits but was refused", spooled}, distinctFinds(anywhere, inSort, "without some rows")...)},
		// The bugs of the rows that a spool has in Go, by whose keys a DISTINCT finds them. Two rows that it takes for different ones come
		// side by side, and the first of them alone is given, with a zero of either sign.
		// A UNION has the zero of its last arm, which its model and SQLite's answer show too, as in seeds 4611686018427391187 and
		// 4611686018427397811.
		{"spoolHeldBits", defaultWorkload, "default", stmttest.Forward, append(slices.Clone(givenZero), spooled, "a compound select with other rows: the engine gives", otherText)},
		{"spoolHeldHash", defaultWorkload, "default", stmttest.Distinct, append(distinctFinds(anywhere, inSort, "without some rows", "with other rows", "with other rows before its error"), spooled, "winners of a DISTINCT got [", "texts of a DISTINCT got [")},
		// A row that is lost comes again with its next duplicate, so the spool holds one more.
		{"spoolSpillLoses", defaultWorkload, "default", stmttest.Distinct, append(distinctFinds(anywhere, inSort, "without some rows", "with other rows", "with other rows before its error"), spooled)},
		{"distinctSubquery", defaultWorkload, "default", stmttest.Distinct, severalRows},
		{"distinctOutsideTaken", defaultWorkload, "default", stmttest.Distinct, []string{tiedOther, `the engine refuses the DISTINCT with "", and the rules with "ORDER BY `}},
		{"distinctNulls", defaultWorkload, "default", stmttest.Distinct, append(distinctFinds(anywhere, anyOrder, "with rows too many", "with other rows", "without some rows", "with other rows before its error"), spooled)},
		// The bugs of count(distinct x).
		{"countDistinctNull", defaultWorkload, "default", stmttest.CountDistinct, append(countFinds(everything, "with a higher count", anyCount...), countedElsewhere...)},
		{"countDistinctIgnored", defaultWorkload, "default", stmttest.CountDistinct, append(countFinds(everything, "with a higher count", anyCount...), countedElsewhere...)},
		{"countDistinctNeighbors", defaultWorkload, "default", stmttest.CountDistinct, append(countFinds(everything, "with a higher count", anyCount...), countedElsewhere...)},
		{"countDistinctShared", defaultWorkload, "default", stmttest.CountDistinct, append(countFinds(everything, "with a lower count", anyCount...), held)},
		{"countDistinctZeros", defaultWorkload, "default", stmttest.CountDistinct, append(countFinds(everything, "with a higher count", anyCount...), held)},
		{"countDistinctKeepSet", defaultWorkload, "default", stmttest.CountDistinct, append(countFinds(groupsAlone, "with a lower count", anyCount...), held)},
		{"countDistinctFirstGroup", defaultWorkload, "default", stmttest.CountDistinct, countFinds(groupsAlone, "with a higher count", append([]string{"with a lower count"}, anyCount...)...)},
		{"valueSetForgotten", defaultWorkload, "default", stmttest.CountDistinct, append(countFinds(everything, "with a higher count", anyCount...), countedElsewhere...)},
		{"valueSetUncharged", hammerWorkload, "hammer", stmttest.CountDistinct, []string{"two copies of the texts of a count(distinct x) exceeded"}},
		{"valueSetKept", hammerWorkload, "hammer", stmttest.CountDistinct, []string{"two copies of the texts of a count(distinct x) in groups fits but was refused"}},
		// The bugs of the window functions.
		// The rows before the error of a later one have the wrong count too.
		{"windowCountAfterLimit", defaultWorkload, "default", stmttest.Windows, append(windowFinds(anywhere, "with a lower count", "with other rows before its error"), around...)},
		// The event of a row_number has the number of the rows too.
		{"windowCountUnfiltered", defaultWorkload, "default", stmttest.Windows, append(append(windowFinds(table, "with a higher count", "with other rows before its error"), `the event of the window function has statement.windows.rows "`), around...)},
		{"windowCountRunning", defaultWorkload, "default", stmttest.Windows, append(windowFinds(anywhere, "with a lower count", "with other rows before its error"), around...)},
		{"windowCountGroupRows", defaultWorkload, "default", stmttest.Windows, append(windowFinds(groupsAlone, "with a higher count", "with other rows before its error"), around...)},
		// The bugs of the cursor over the rows of a window function, which a loop over the same rows does not have.
		{"cursorWindowRest", defaultWorkload, "default", stmttest.Windows, append(windowFinds(anywhere, "with a lower count", "with other rows before its error"), around...)},
		{"cursorKeepsCount", defaultWorkload, "default", stmttest.Windows, append(windowFinds(anywhere, "with a higher count", "with other rows before its error"), around...)},
		// The bug of the rows of a spool that leave Go.
		{"spoolSpillTwice", defaultWorkload, "default", stmttest.Windows, slices.Concat([]string{" with a row given twice: the engine gives"}, windowFinds(everything, "with a higher count", "with rows too many", "with other rows"), []string{`the event of the window function has statement.spool_rows "`}, bodyEvents("bodies.rows", "bodies.held_rows"), numbered)},
		{"windowPartitionLost", defaultWorkload, "default", stmttest.Windows, numbered},
		{"windowPartitionNull", defaultWorkload, "default", stmttest.Windows, numbered},
		{"windowRestartAlways", defaultWorkload, "default", stmttest.Windows, numbered},
		{"windowStatementOrder", defaultWorkload, "default", stmttest.Windows, numbered},
		// The rows before the error of a later one have the wrong numbers too, as in seed 4611686018427400387.
		{"windowOutputOrder", defaultWorkload, "default", stmttest.Windows, append(windowFinds(anywhere, "with other numbers", "with other rows before its error"), around...)},
		{"windowDescAscends", defaultWorkload, "default", stmttest.Windows, numbered},
		{"windowNullsLast", defaultWorkload, "default", stmttest.Windows, numbered},
		// It saves the sort of the window, and that alone where two windows differ only in the parameter that a
		// ? of each is, with one value, as in seed 4611686018427387939.
		{"windowSecondShared", defaultWorkload, "default", stmttest.Windows, append(slices.Clone(numbered), `the event of the window function has statement.spool_rows "`)},
		{"windowUncharged", hammerWorkload, "hammer", stmttest.Windows, []string{"texts of a window and of its statement exceeded", "texts of two windows exceeded", "texts of a window in a body and of the body exceeded"}},
		// The bugs of a window function in a body.
		// Its conditions come first, so fewer rows see the window, and other rows have the first numbers.
		{"bodyWindowMerged", hammerWorkload, "hammer", stmttest.Windows, slices.Concat(inside, bodyEvents("bodies.rows", "access", "index"))},
		{"bodyNumberOnce", defaultWorkload, "default", stmttest.Windows, slices.Concat(bodyFinds(running, "without some rows"), inside)},
		{"bodyTotalLimited", defaultWorkload, "default", stmttest.Windows, slices.Concat(bodyFinds(running, "with other rows"), inside)},
		// The bugs of the time of a statement, by what [shiftOf] says of the values.
		// A later reading of the last millisecond of the range is outside it.
		{"timePerExpression", defaultWorkload, "default", stmttest.Time, timed(append(shifts("insert", "a moment later", "less than a second", "a moment earlier", "another time"), outside)...)},
		{"timePerRow", defaultWorkload, "default", stmttest.Time, timed(append(shifts("update", "a moment later", "less than a second", "a moment earlier", "another time", "the next day"), outside, shuffledRows)...)},
		// Its values are the numbers that a condition compares, so only what a subquery gives tells it apart.
		// The later second can take the overflow from the subquery.
		// In seed 31798 an EXISTS of date('now') and unixepoch('now') lets the rows through, and none by the first time.
		{"timePerSubquery", defaultWorkload, "default", stmttest.Time, append([]string{"for subquery 1, and the rules [", ", and SQLite columns ", "and the model chooses no row"}, timed(outside, "for subquery 1, and by the rules it fails, s4ql: integer overflow in -")...)},
		// Two statements can be two hours apart. A row of latest whose key is the kept time meets the row that
		// has it, and DO NOTHING leaves it out. In seed 23830 the first one ran in the last millisecond of a
		// day, and the later one in the first of the next.
		{"timeKept", defaultWorkload, "default", stmttest.Time, timed(append(shifts("insert", "another time", "a moment earlier", "a moment later", "two hours", "less than a second"), "changes no row, is in no commit, and changes 1 rows in SQLite")...)},
		{"timeOfTx", defaultWorkload, "default", stmttest.Time, append(timed(shifts("select", "another time", "a moment earlier", "a moment later", "two hours")...), "and the model chooses a scan of the index events_at ", " of the table events, and SQLite holds columns ")},
		// `(unixepoch() - 1) / 3600` can give 1 for 0, which reads as a second more.
		{"timeLocal", defaultWorkload, "default", stmttest.Time, timed(shifts("insert", "two hours", "the next day", "another time", "a moment later")...)},
		{"timeRounded", defaultWorkload, "default", stmttest.Time, timed(shifts("insert", "a moment later", "less than a second", "the next day", "a moment earlier")...)},
		{"timeWholeSeconds", defaultWorkload, "default", stmttest.Time, timed(append(shifts("insert", "less than a second", "a moment earlier"), outside)...)},
		// `datetime('now') = current_time` can give 1 for 0, which reads as a second more.
		{"timeWithDate", defaultWorkload, "default", stmttest.Time, timed(shifts("insert", "a date with a time", "another value", "a moment later")...)},
		// The range of an index shows the text of its bound, and so does the IN of a list, as in seed 24438.
		{"timeYearUnsigned", hammerWorkload, "hammer", stmttest.Time, timed(append(shifts("insert", "a year of three digits", "another value"), `"-005-`, "], and the model chooses a scan of the index ", "}, and the model chooses a scan of the index ")...)},
		// A frozen default is a literal, which the schema of a cache and of a replayed log holds.
		{"timeDefaultFrozen", defaultWorkload, "default", stmttest.Time, timed(append([]string{"at TEXT DEFAULT \"", "the replay of the log holds"}, shifts("insert", "another time", "a moment earlier")...)...)},
		{"timePerDefault", defaultWorkload, "default", stmttest.Time, timed(append(shifts("insert", "a moment later", "less than a second", "a moment earlier"), outside)...)},
		// The bugs of an insert of several rows, each found by [run.rows], which compares the statement
		// with the inserts of its rows. A row that fails ends the statement with success.
		{"rowsKeptOnError", defaultWorkload, "default", stmttest.Inserts, []string{", and its row ", " updated rows, and by its rows it is ", "and SQLite shows the quirk"}},
		{"rowsLastLost", defaultWorkload, "default", stmttest.Inserts, []string{" changes, and its rows ", ", and its row "}},
		// Another row fails first, or the last of the rows of a key is another one, or the first.
		{"rowsReversed", defaultWorkload, "default", stmttest.Inserts, []string{" as the one that failed, and by its rows it is ", "], and its rows in the order of the text ", ", and its row ", " updated rows, and by its rows it is ", " changes, and its rows ", " for its key after the statements of the commit"}},
		// A plain insert of a key twice succeeds, and an upsert of one updates nothing. In seed 1175 the row that an
		// upsert proposes last is in the log where SQLite has one that it updated.
		{"rowsBlind", defaultWorkload, "default", stmttest.Inserts, []string{" updated rows, and by its rows it is ", ", and its row ", " changes, and its rows ", " for its key after the statements of the commit"}},
		{"rowsReturnedOnce", hammerWorkload, "hammer", stmttest.Inserts, []string{"], and its rows in the order of the text "}},
		// The event names no row, since the statement fails before its rows, also with the error of the row.
		// Where DO UPDATE fails on an earlier row by the rules, the later row's NOT NULL comes in its place.
		{"rowsNotNullFirst", defaultWorkload, "default", stmttest.Inserts, []string{`its event has the row "" as the one that failed, and by its rows it is `, ", and its row ", ", and by the rules an operator of DO UPDATE fails on the row "}},
		// The storage core refuses the value where the row is written, and another row can fail first, or a
		// default that the refusal of a later row's type comes before.
		{"rowsTypeOfFirst", defaultWorkload, "default", stmttest.Inserts, []string{"the storage core refused a call that the engine had checked: invalid: a value of kind ", "and the rules refuse it first with one of ", "and the rule for the type of a value", "and the rule of an insert that computes a default refuses it first with ", "and the rules compute no default that fails"}},
		{"rowsAllCounted", defaultWorkload, "default", stmttest.Inserts, []string{" changes, and its rows ", "is not in the log"}},
		// Of an insert whose outcome its caller never learns, only a later statement or the replay shows
		// the rows.
		{"rowsNothingStops", defaultWorkload, "default", stmttest.Inserts, []string{" changes, and its rows ", ", and its row ", ", and in SQLite", "the replay of the log holds"}},
		// The bugs of names and positions. Another name fails first, or one that fails in SQLite is taken.
		{"nameOnFirst", defaultWorkload, "default", stmttest.Joins, misnamed},
		{"namePendingLost", defaultWorkload, "default", stmttest.Joins, misnamed},
		{"nameAmbiguous", defaultWorkload, "default", stmttest.Joins, misnamed[:1]},
		{"nameGroupAlias", defaultWorkload, "default", stmttest.Aggregates, []string{"aggregate functions are not allowed in the GROUP BY clause"}},
		{"nameGroupRange", defaultWorkload, "default", stmttest.Aggregates, []string{" GROUP BY term out of range - should be between ", "aggregate functions are not allowed in the GROUP BY clause"}},
		{"nameOrderColumn", hammerWorkload, "hammer", stmttest.Aggregates, sortedOther},
		{"nameValuePosition", hammerWorkload, "hammer", stmttest.Aggregates, sortedOther},
		{"nameFromZero", hammerWorkload, "hammer", stmttest.Joins, reordered("left join in sorted order with another error: the engine gives")},
		{"nameTableColumns", hammerWorkload, "hammer", stmttest.Joins, append(reordered("join in sorted order with its rows in another order: the engine gives"), ", which the scan did not ask for")},
		{"nameStarOne", defaultWorkload, "default", stmttest.Joins, reordered("join in sorted order with another error: the engine gives")},
		{"nameStarLast", hammerWorkload, "hammer", stmttest.Joins,
			// ORDER BY h of "*, g as h" is then by the index of g.
			append(reordered("in sorted order with its rows in another order: the engine gives"), "the event of the join has statement.index ")},
		{"nameOneSpelling", defaultWorkload, "default", stmttest.Joins, []string{"s4ql: internal error: a result column outside the group", "s4ql: internal error: a column of type TYPE_UNSPECIFIED"}},
		// The bugs of an OR, on the profile that has one in most statements.
		// A bound of the first side can also turn the choice between two indexes. In seed 30168 it changes the max(k) of a
		// subquery, so that an update changes the row of another key, and only the row in the log tells the two apart.
		{"orServes", defaultWorkload, "default", stmttest.Or, slices.Concat([]string{`the event of the join has statement.access "`, `the event of the join has statement.index "`, `the event of the join has statement.reads "`, "the write reads its rows by the access ", `the event of the join has statement.order "`}, orFinds("without some rows", "with rows too many", "with other rows", "with other rows before its error", "with another error", "with its rows in another order"), changed, []string{unmatched, writeSucceeds, " for its key after the statements of the commit"})},
		{"orFlat", defaultWorkload, "default", stmttest.Or, slices.Concat(orFinds("without some rows", "with rows too many", "with other rows", "with other rows before its error", "with another error"), changed, []string{unmatched, writeFails, writeSucceeds, "the write reads its rows by the access none"})},
		{"orBothSides", defaultWorkload, "default", stmttest.Or, append(orFinds("with another error", "with other rows before its error"), writeFails)},
		{"orErrorLost", defaultWorkload, "default", stmttest.Or, append(orFinds("with another error", "with other rows before its error"), writeFails, writeSucceeds)},
		{"orNullEnds", defaultWorkload, "default", stmttest.Or, slices.Concat(orFinds("without some rows", "with rows too many", "with other rows", "with other rows before its error", "with another error"), changed, []string{unmatched, writeFails, writeSucceeds, `the event of the join has statement.access "none"`, "the write reads its rows by the access none"})},
		{"orFalseEnds", defaultWorkload, "default", stmttest.Or, slices.Concat(orFinds("without some rows", "with rows too many", "with other rows", "with other rows before its error", "with another error"), changed, []string{unmatched, writeSucceeds, `the event of the join has statement.access "none"`, "the write reads its rows by the access none"})},
		{"orLastFilters", defaultWorkload, "default", stmttest.Or, slices.Concat(orFinds("without some rows", "with rows too many", "with other rows", "with other rows before its error", "with another error"), changed, []string{"the replay of the log holds", unmatched, writeFails, writeSucceeds, `the event of the join has statement.access "none"`, "the write reads its rows by the access none"})},
		// A condition with a column of the inner table in its second side bounds the scan of the outer one. In seed 30232
		// the event says so where every row is right.
		// An outer row that only the inner side of the OR takes is lost, with the pairs that it has.
		{"orOuterLoop", defaultWorkload, "default", stmttest.Or, append([]string{"left join in sorted order without some rows: the engine gives", unmatched, `the event of the join has statement.access "index", and the model "full_scan"`, `the event of the join has statement.access "primary_key", and the model "full_scan"`}, joinFinds(both, "without some rows", "with rows too many", "with other rows", "with other rows before its error", "with another error")...)},
		{"orOnWhere", defaultWorkload, "default", stmttest.Or, append(joinFinds(left, "without some rows", "with other rows", "with other rows before its error", "with another error"), unmatched)},
		// An OR whose subqueries have a value before the scan opens gives ranges, as one of values does. In seed
		// 7928 they win over the index that has the order.
		{"orEager", defaultWorkload, "default", stmttest.Or, append(orFinds("with another error", "with other rows before its error"), writeFails, `the event of the join has statement.access "none"`, `the event of the join has statement.access ""`,
			`the event of the join has statement.access "index", and the model "full_scan"`, `the event of the join has statement.access "primary_key", and the model "full_scan"`, `, and the model by full_scan ""`,
			`the event of the join has statement.index "`)},
		// The bugs of a RETURNING that computes values, each found by [run.returningWrite]. A value over
		// another row can also fail where SQLite's does not, or not fail where it does.
		{"returningOld", defaultWorkload, "default", stmttest.ReturningExprs, []string{"the engine gives the rows\n", `the engine gives the error "`, "the engine changes the rows, and SQLite gives the error "}},
		{"returningGone", hammerWorkload, "hammer", stmttest.ReturningExprs, []string{"the engine gives the rows\n", `the engine gives the error "`, "the engine changes the rows, and SQLite gives the error "}},
		// The row that DO NOTHING passes over can fail before the one that fails in SQLite.
		{"returningNothing", defaultWorkload, "default", stmttest.ReturningExprs, []string{"the engine gives the rows\n", `the engine gives the error "`, "its event has the row "}},
		// The clock that RETURNING reads first gives a later time to what the statement stores, which a select of
		// its transaction reads too. At the end of the range, as in seed 17950, the later time is outside it.
		{"returningClock", defaultWorkload, "default", stmttest.ReturningExprs, []string{"the engine gives the rows\n", `the engine gives the error "` + outside, " for its key after the statements of the commit", "the replay of the log holds", `  * from notes", of the transaction `, `  * from tags", of the transaction `, "  * from notes order by "}},
		// In the hammer environment, as for turnMixed: in the default one without crashes, as under the address
		// sanitizer, 50 of 1,000 seeds find it by its own violation, and in this one 179.
		{"returningDrawsOnce", hammerWorkload, "hammer", stmttest.ReturningExprs, []string{"the engine gives the rows\n", `the engine gives the error "`, "the engine changes the rows, and SQLite gives the error "}},
		{"returningErrorKept", hammerWorkload, "hammer", stmttest.ReturningExprs, []string{`the engine gives the error "`, "the engine changes the rows, and SQLite gives the error "}},
		// The event names no row that fails, or the error of a later row comes.
		{"returningErrorLate", defaultWorkload, "default", stmttest.ReturningExprs, []string{"its event has the row ", `the engine gives the error "`}},
		{"returningDivisionNull", defaultWorkload, "default", stmttest.ReturningExprs, []string{`the engine gives the error "`, "the engine changes the rows, and SQLite gives the error "}},
		{"returningPartEarly", hammerWorkload, "hammer", stmttest.ReturningExprs, []string{`the engine gives the error "`, "the engine changes the rows, and SQLite gives the error ", "its event has the row "}},
		{"returningLikeEarly", defaultWorkload, "default", stmttest.ReturningExprs, []string{`the engine gives the error "1/1: ESCAPE expression must be a single character" `, "its event has the row "}},
		// s4ql refuses the value of a REAL column that a CASE or a function in RETURNING chose, and with the bug it runs.
		{"returningWholeReal", defaultWorkload, "default", stmttest.ReturningExprs, []string{`the engine runs it, and the rules refuse it with "s4ql: not supported: REAL column as a value of CASE or of a function in RETURNING`, "the engine gives the rows\n", "the engine runs it, and the rules refuse it with "}},
		{"returningConstantLate", hammerWorkload, "hammer", stmttest.ReturningExprs, []string{`the engine gives the error "`, "the engine changes the rows, and SQLite gives the error ", "its event has the row "}},
		{"returningExecBlind", defaultWorkload, "default", stmttest.ReturningExprs, []string{`the engine gives the error "`, "the engine changes the rows, and SQLite gives the error "}},
		{"returningAliasLost", defaultWorkload, "default", stmttest.ReturningExprs, []string{"the engine names the columns "}},
		{"returningStarLast", hammerWorkload, "hammer", stmttest.ReturningExprs, []string{"the engine names the columns "}},
		// The bugs of the loops after the first one.
		{"chainNullsSurvive", defaultWorkload, "default", stmttest.Joins3, chainFinds("with rows too many")},
		// The two that take the row of another table lose pairs, and find others in their place.
		{"chainEarlierRow", defaultWorkload, "default", stmttest.Joins3, append(chainFinds("without some rows", "with rows too many"), otherPairs)},
		// In seed 377 the probe for x.g instead reads the column at the same position of y,
		// which the statement does not use and the scan of y did not ask for.
		{"chainProbeShifted", defaultWorkload, "default", stmttest.Joins3, append(chainFinds("without some rows", "with rows too many"), otherPairs, ", which the scan did not ask for")},
		// A direction changes no row, but the one that a LIMIT takes, or an error comes after.
		{"chainMiddleBackward", defaultWorkload, "default", stmttest.Joins3, []string{
			"chain of joins in delivered order with its rows in another order: the engine gives",
			"chain of joins in sorted order with its rows in another order: the engine gives", "chain of joins in delivered order with other rows: the engine gives",
			"chain of joins in delivered order with other rows before its error: the engine gives",
			"chain of joins in delivered order with another error: the engine gives", "chain of joins in sorted order with another error: the engine gives", "chain of joins with aggregates with another error: the engine gives"}},
		// In the hammer environment, as for turnMixed: in the default one without crashes, as under the address
		// sanitizer, 15 of 1,000 seeds find it by its own violation, 1 of them in the first 100. In this one, 89 do,
		// 3 to 15 of each 100, so it has 200 seeds to be found in.
		{"chainOrderCrossed", hammerWorkload, "hammer", stmttest.Joins3, []string{
			"chain of joins in delivered order with its rows in another order: the engine gives", "chain of joins in delivered order with other rows: the engine gives",
			"chain of joins in delivered order with other rows before its error: the engine gives", "chain of joins in delivered order with another error: the engine gives"}},
		{"chainUnmatchedTwice", defaultWorkload, "default", stmttest.Joins3, chainFinds("with rows too many")},
		{"chainMatchShared", defaultWorkload, "default", stmttest.Joins3, chainFinds("without some rows")},
		// In the hammer environment, as for turnMixed: in the default one, 25 of 400 seeds found it by its own
		// violation, and 9 without crashes, as under the address sanitizer, 1 of them in the first 100.
		// In this one, 177 of 1000 seeds do.
		{"chainOnFilters", hammerWorkload, "hammer", stmttest.Joins3, chainFinds("without some rows")},
		// The row of NULLs that comes instead of a match counts as unmatched, before any row is compared.
		// In the hammer environment, as for turnMixed: in the default one without crashes 34 of 1,000 seeds find it by
		// its own violation, and in this one 142, with the one that besides has for it.
		{"chainOnMatches", hammerWorkload, "hammer", stmttest.Joins3, append([]string{unmatched}, chainFinds("with rows too many")...)},
		// The place and the order of a condition change no row. They change how many rows the next loop looks
		// up, and which error comes first.
		{"chainConditionLate", defaultWorkload, "default", stmttest.Joins3, append([]string{`the event of the join has statement.join.table_lookups "`, unmatched}, chainErrors...)},
		// With names that are wrong in two ONs, the engine names that of the later one.
		{"chainLaterOnFirst", defaultWorkload, "default", stmttest.Joins3, slices.Concat([]string{"with another error: the engine gives"}, chainErrors, misnamed, []string{`the event of the join has statement.join.table_lookups "`, `the engine refuses the join with "`})},
		// The bugs of IN of a subquery, on the profile that has one in most statements.
		{"inNullForgotten", defaultWorkload, "default", stmttest.InSubquery, slices.Concat(setFinds("with rows too many"), setDrift)},
		{"inNullFound", defaultWorkload, "default", stmttest.InSubquery, slices.Concat(setFinds("with rows too many"), setDrift)},
		// In the hammer environment, as for turnMixed, and so are inKept and inLimitDropped: in the default one
		// without crashes, as under the address sanitizer, 7, 10, and 7 of 300 seeds find them by their own
		// violation, of inLimitDropped none in the first 100, and in this one 42, 95, and 47.
		{"inEmptyNull", hammerWorkload, "hammer", stmttest.InSubquery, slices.Concat(setFinds("without some rows"), setAccess, setDrift)},
		// A row that the write finds or misses after its own changes is one too many or too few in RETURNING.
		{"inOwnChanges", hammerWorkload, "hammer", stmttest.InSubquery, slices.Concat(changed, setDrift, []string{"the replay of the log holds", "and SQLite, in the order of its writes,"})},
		{"inUncharged", defaultWorkload, "default", stmttest.InSubquery, []string{spool, spooled}},
		// Another count can take the one row of an aggregate from a HAVING, as in seed 4611686018427393856.
		{"inDuplicates", defaultWorkload, "default", stmttest.InSubquery, append(setFinds("with rows too many", "with other rows", "with other rows before its error"), "select of one table with aggregates without some rows: the engine gives")},
		{"inValueOrder", defaultWorkload, "default", stmttest.InSubquery, append([]string{"select of one table in delivered order with its rows in another order: the engine gives"}, setFinds("with its rows in another order", "with other rows", "with rows too many", "with other rows before its error", "with another error")...)},
		{"inFirstColumn", hammerWorkload, "hammer", stmttest.InSubquery, append([]string{"select of one table in the order of its loops with another error: the engine gives", `the engine refuses the join with "left join without a lookup on `, "the engine does not give the error of SQLite, 1/1: sub-select returns ", `the engine refuses the join with "join without a lookup on `}, append(setFinds("with another error"), `the engine refuses the join with "SELECT `, "the engine refuses it with s4ql: not supported: SELECT of more than one row without ORDER BY (at offset 0), and the rules do not")...)},
		// The values of an earlier run can choose as many rows as those of this one, but others. The count is then
		// right, and so is each row of the commit where it already held what the UPDATE sets. The row that it
		// leaves out is in no commit, so late in a run, with no read of it to come, only the replay shows it.
		{"inKept", hammerWorkload, "hammer", stmttest.InSubquery, slices.Concat(setFinds("without some rows"), setAccess, setDrift, []string{"the replay of the log holds"})},
		{"inLimitDropped", hammerWorkload, "hammer", stmttest.InSubquery, slices.Concat(setFinds("without some rows"), setAccess, setDrift)},
		{"inErrorLost", defaultWorkload, "default", stmttest.InSubquery, slices.Concat(setFinds("with another error"), setDrift)},
		{"inHavingEarly", defaultWorkload, "default", stmttest.InSubquery, append([]string{"select of one table with aggregates with another error: the engine gives"}, setFinds("with another error", "with other rows before its error")...)},
		// The bugs of correlated subqueries, on their profile.
		{"lateralOnce", defaultWorkload, "default", stmttest.CorrelatedSubqueries, lateralFinds("with other rows", "with rows too many", "without some rows")},
		{"lateralPrevious", defaultWorkload, "default", stmttest.CorrelatedSubqueries, lateralFinds("with other rows", "with rows too many", "without some rows")},
		// A subquery in the list that finds a row for a NULL gives another value there, as with seed 1.
		{"lateralNullMatches", defaultWorkload, "default", stmttest.CorrelatedSubqueries, append([]string{"select of one table in delivered order with other rows: the engine gives"}, lateralFinds("with rows too many", "with other rows", "without some rows")...)},
		{"lateralNullExists", defaultWorkload, "default", stmttest.CorrelatedSubqueries, lateralFinds("without some rows", "with other rows", "with rows too many")},
		{"lateralTurned", defaultWorkload, "default", stmttest.CorrelatedSubqueries, lateralFinds("with other rows", "with rows too many", "without some rows")},
		// A select of one table whose subquery names a column of both without a table gives other rows, as that of seed 4611686018427387943 with
		// (g = x.p or k = x.k). The event of a join that reads by another access shows it in fewer seeds.
		{"lateralOutward", defaultWorkload, "default", stmttest.CorrelatedSubqueries, append([]string{"select of one table in sorted order with other rows: the engine gives", `the event of the join has statement.access "`, `the engine refuses the join with "ON of a left join that names `, oneByModel}, lateralFinds("with other rows", "with rows too many", "without some rows")...)},
		{"lateralCommitted", hammerWorkload, "hammer", stmttest.CorrelatedSubqueries, lateralFinds("with other rows", "with rows too many", "without some rows")},
		{"lateralUncharged", hammerWorkload, "hammer", stmttest.CorrelatedSubqueries, []string{"spools of a run of a subquery and of the statement exceeded "}},
		{"lateralKeepsCharge", hammerWorkload, "hammer", stmttest.CorrelatedSubqueries, []string{"the sort of each run of a subquery fits but was refused: "}},
		{"lateralRowKept", defaultWorkload, "default", stmttest.CorrelatedSubqueries, lateralFinds("with other rows", "with rows too many", "without some rows")},
		{"lateralFirstTaken", hammerWorkload, "hammer", stmttest.CorrelatedSubqueries, append([]string{" with another error: the engine gives the error \"\" and the rows "}, lateralFinds("with another error")...)},
		{"lateralEager", defaultWorkload, "default", stmttest.CorrelatedSubqueries, append([]string{`the event of the join has statement.subqueries.runs "`}, lateralFinds("with another error", "with other rows before its error")...)},
		// The bugs of sqlite_master.
		{"schemaDroppedKept", defaultWorkload, "default", stmttest.Schema, schemaFinds("with rows too many", "with other rows", "without some rows")},
		{"schemaOwnerNext", defaultWorkload, "default", stmttest.Schema, schemaFinds("with other rows", "without some rows", "with rows too many", "with its rows in another order")},
		{"schemaOwnerFolded", defaultWorkload, "default", stmttest.Schema, schemaFinds("with other rows", "without some rows", "with rows too many", "with its rows in another order")},
		{"schemaAutomaticMissing", defaultWorkload, "default", stmttest.Schema, schemaFinds("without some rows", "with other rows", "with rows too many")},
		{"schemaAutomaticNumbered", defaultWorkload, "default", stmttest.Schema, schemaFinds("with other rows", "without some rows", "with rows too many", "with its rows in another order")},
		{"schemaKeyListed", defaultWorkload, "default", stmttest.Schema, schemaFinds("with rows too many", "with other rows", "without some rows")},
		// Most selects of the schema have the order of a key, as in seed 2.
		{"schemaOutside", defaultWorkload, "default", stmttest.Schema, append([]string{"select of one table in delivered order without some rows: the engine gives"}, schemaFinds("without some rows", "with other rows", "with rows too many")...)},
		{"schemaRolledBack", hammerWorkload, "hammer", stmttest.Schema, append([]string{"select of one table in delivered order with rows too many: the engine gives"}, schemaFinds("with rows too many", "with other rows", "without some rows")...)},
		{"schemaStale", turnsWorkload, "turns", stmttest.Schema, append([]string{"select of one table in delivered order with other rows: the engine gives"}, schemaFinds("with other rows", "without some rows", "with rows too many")...)},
		{"schemaBoundOpen", hammerWorkload, "hammer", stmttest.Schema, append([]string{"select of one table in delivered order without some rows: the engine gives"}, schemaFinds("without some rows", "with other rows", "with rows too many")...)},
		{"schemaOrderFirst", defaultWorkload, "default", stmttest.Schema, append([]string{"select of one table in sorted order with its rows in another order"}, schemaFinds("with other rows")...)},
		// The bugs of CASE and the functions that give one of their arguments. An operand that no choice takes
		// changes nothing but an error, which comes where none is due, or before another.
		{"choiceEager", defaultWorkload, "default", stmttest.Conditional, append([]string{"by the rules of order"}, append(joinFinds(both, "with another error", "with other rows before its error"),
			"justifies it for no row", "justifies for no value that the rule evaluates", "compute no default that fails", "by the rules the default of the column", "before its failure, and the rules", "no matching group order")...)},
		{"coalesceLast", defaultWorkload, "default", stmttest.Conditional, chosen},
		// In seed 730 ifnull(2, 2 * 2) < k reads from 4 in place of 2, and no row between them is one of the rest of the WHERE.
		{"ifnullTurned", defaultWorkload, "default", stmttest.Conditional, append(slices.Clone(chosen), "and the run reads the rows by a scan from a lower bound (4, and the model chooses a scan from a lower bound (2")},
		// In seed 25466 nullif(1 * 7, null) gives NULL in place of 7, and a comparison with NULL leaves no row to read.
		{"nullifSecond", defaultWorkload, "default", stmttest.Conditional, append(slices.Clone(chosen), "and the run reads the rows by no row, and the model chooses ")},
		{"caseLastTrue", defaultWorkload, "default", stmttest.Conditional, chosen},
		{"caseNullTrue", defaultWorkload, "default", stmttest.Conditional, chosen},
		{"caseElseZero", defaultWorkload, "default", stmttest.Conditional, chosen},
		{"caseNullsEqual", defaultWorkload, "default", stmttest.Conditional, chosen},
		{"caseFirstType", hammerWorkload, "hammer", stmttest.Conditional, chosen},
		// The bugs of a common table expression and of a subquery in FROM, by the difference from the model, as
		// [stmttest.BodyModel] names it.
		// With more rows a group can fail a count(*) = 1 in HAVING, and without a condition that pins a column,
		// an index can deliver the order of a body.
		{"bodyConditionDropped", defaultWorkload, "default", stmttest.CTE, slices.Concat(bodyFinds(holding, "with rows too many", "with other rows", "without some rows", "with another error", "with other rows before its error"), bodyEvents("access", "index", "bodies.rows"), []string{`the engine refuses the select with "join without a lookup on `})},
		// The two conditions fail on one row, or the later fails on a row that the earlier leaves out.
		{"bodyConditionLast", hammerWorkload, "hammer", stmttest.CTE, bodyFinds(holding, "with another error", "with other rows before its error")},
		// Without its LIMIT a body can be read by another access, one that does not deliver its order, and the event
		// of such a body names it.
		{"bodyConditionBeforeLimit", hammerWorkload, "hammer", stmttest.CTE, slices.Concat(bodyFinds(running, "with rows too many", "with other rows", "without some rows", "with another error"), bodyEvents("bodies.rows", "access", "index"))},
		// Without its LIMIT 0 a body reads its table.
		{"bodyLimitLate", defaultWorkload, "default", stmttest.CTE, slices.Concat(bodyFinds(running, "with rows too many", "with other rows", "without some rows", "with another error"), bodyEvents("bodies.rows", "access", "index"))},
		{"bodyConditionInGroup", hammerWorkload, "hammer", stmttest.CTE, slices.Concat(bodyFinds(running, "with rows too many", "with other rows", "without some rows", "with another error"), bodyEvents("bodies.rows", "access", "index"), []string{`the engine refuses the select with "`})},
		// The columns can have other types, a name that is on two columns leaves none for the third.
		// Whether a body is merged is decided by the right names, so the bug can put an IN of a merged body into a
		// comparison.
		// In seed 31004 the name gets the column of a comparison, and is an operand of arithmetic.
		{"bodyListByName", hammerWorkload, "hammer", stmttest.CTE, slices.Concat(bodyFinds(anyBody, "with other rows", "with rows too many", "without some rows", "with another error", "with its rows in another order"), bodyEvents("bodies.rows", "order", "access", "index", "bodies"), []string{oneByModel, "internal error: an expression of kind 0", "the engine gives columns ", "the engine gives 1/1: no such column: ", `the engine refuses the select with "`, " operands in a comparison", "internal error: comparison of the operator "})},
		// The table can lack the columns, or be missing, or have columns of other types.
		{"bodyShadowIgnored", defaultWorkload, "default", stmttest.CTE, slices.Concat(bodyFinds(anyBody, "with another error", "with other rows", "with rows too many", "without some rows", "with its rows in another order"), bodyEvents("bodies", "access"), []string{"the engine gives 1/1: no such column: ", " values for ", ", and SQLite 1/1: no such table: ", "the engine gives columns ", `the engine refuses the select with "`})},
		// Of rows that tie, another one is under the LIMIT, whose list can fail.
		// In bodychains the order of a body also decides the zero that a group shows. In cte, whose selects state an order around the
		// body, 7 of 1,000 seeds find it, all by the first error.
		{"bodyTurned", defaultWorkload, "default", stmttest.Crossed, firstRow},
		{"bodyUncharged", hammerWorkload, "hammer", stmttest.CTE, []string{"spools of a body and around it exceeded "}},
		// A body that starts and that nothing reads counts its first rows, as in seed 18396.
		{"bodyStarts", hammerWorkload, "hammer", stmttest.CTE, slices.Concat(bodyFinds(running, "with another error"), bodyEvents("access", "bodies"), []string{"the event of the join has statement.rows_read "})},
		// The pass refuses a LIMIT that can tie over the table of a merged body itself, with other words.
		// The bug of the cursor over the rows of a body, which a loop over the same body does not have.
		{"cursorBodyErrorLost", defaultWorkload, "default", stmttest.CTE, bodyFinds(running, "with another error", "with other rows")},
		{"bodyTiesTaken", defaultWorkload, "default", stmttest.CTE, []string{openRuns[1], openRuns[0], `the engine refuses the statement with "", and the form is "`, `the engine refuses the statement with "s4ql: not supported: LIMIT under an ORDER BY that can tie`}},
		// The bugs of the columns of a body that a select with a window function computes for every row or group, whose
		// error comes where none is due, or is lost, and of the aggregates of randomblob over a body.
		{"carriedLazy", defaultWorkload, "default", stmttest.BodyAnswers, append(bodyFinds([]string{merged}, "with another error", "with other rows before its error"), bodyEvents("windows.carried")...)},
		{"carriedLate", defaultWorkload, "default", stmttest.BodyAnswers, append(bodyFinds([]string{merged}, "with other rows before its error", "with another error"), bodyEvents("windows.carried")...)},
		{"carriedUnnamed", defaultWorkload, "default", stmttest.BodyAnswers, append(slices.Clip(carriedFinds), bodyEvents("windows.carried")...)},
		{"carriedTermsLost", hammerWorkload, "hammer", stmttest.BodyAnswers, append(bodyEvents("windows.carried"), carriedFinds...)},
		{"carriedOnce", defaultWorkload, "default", stmttest.BodyAnswers, bodyFinds([]string{merged}, "with other rows", "with other rows before its error", "with its rows in another order", "with another error")},
		{"carriedErrorLost", defaultWorkload, "default", stmttest.BodyAnswers, bodyFinds([]string{merged}, "with another error", "with other rows before its error")},
		{"carriedUnfiltered", defaultWorkload, "default", stmttest.BodyAnswers, carriedFinds},
		{"carriedGroupFirst", defaultWorkload, "default", stmttest.BodyAnswers, carriedFinds},
		{"carriedGroupWritten", hammerWorkload, "hammer", stmttest.BodyAnswers, carriedFinds},
		{"carriedGroupEvery", defaultWorkload, "default", stmttest.BodyAnswers, carriedFinds},
		{"carriedBeforeHaving", defaultWorkload, "default", stmttest.BodyAnswers, carriedFinds},
		{"bodyRandomTwice", defaultWorkload, "default", stmttest.BodyAnswers, []string{`the engine refuses the statement with "", and the form is "duplicate aggregate with randomblob`}},
		{"bodyRandomWritten", hammerWorkload, "hammer", stmttest.BodyAnswers, []string{": the engine gives not supported, and SQLite columns "}},
		{"bodyRandomOnce", defaultWorkload, "default", stmttest.BodyAnswers, []string{": the engine gives columns "}},
		{"unionKeeps", defaultWorkload, "default", stmttest.Union, compoundRows},
		{"unionWithinArms", defaultWorkload, "default", stmttest.Union, compoundRows},
		{"unionNulls", defaultWorkload, "default", stmttest.Union, compoundRows},
		{"unionAllDrops", defaultWorkload, "default", stmttest.Union, append(compoundFinds("without some rows"), compoundRows...)},
		{"unionLastNames", defaultWorkload, "default", stmttest.Union, append([]string{"the engine gives columns "}, append(compoundFinds("with another error"), `the engine refuses the compound select with "", and the rules with ["LIMIT on a compound SELECT whose rows can tie in the ORDER BY`)...)},
		// A min and a max of the rows give the zero of the first arm that has one: -0.0, and 0.0 where the arms are turned.
		{"unionTurned", defaultWorkload, "default", stmttest.Union, append([]string{armRows}, compoundFinds("with another error", "with other rows", "with other rows before its error")...)},
		{"unionErrorLost", defaultWorkload, "default", stmttest.Union, append(compoundFinds("with another error"), compoundRows...)},
		// The bug of the cursor over the arms, which a loop over the same arms does not have.
		{"cursorArmTwice", defaultWorkload, "default", stmttest.Union, append([]string{armRows}, compoundRows...)},
		{"unionLimitPerArm", defaultWorkload, "default", stmttest.Union, compoundRows},
		{"unionOrderFirst", defaultWorkload, "default", stmttest.Union, append([]string{"a compound select with its rows in another order: the engine gives", `the engine refuses the compound select with "LIMIT on a compound SELECT without ORDER BY`}, compoundRows...)},
		{"unionUncharged", hammerWorkload, "hammer", stmttest.Union, []string{"spools of an arm and around it exceeded "}},
		// The bugs of parameters and arguments, on their profile. A write with other values can also change no row
		// where SQLite changes one, or insert a key that is there. One that must fail for its arguments, and whose
		// outcome its caller did not learn, shows only in the log. In seed 4611686018427391630 an update finds one row of two, for a
		// value of its list, and in seed 4611686018427393838 an insert gives back a row with the value of another name.
		{"paramRepeated", defaultWorkload, "default", stmttest.Params, append(slices.Clone(given), "the engine changes no row, and SQLite ", "the engine counts ", "gives 19/1555: UNIQUE constraint failed: p.k, and in SQLite ")},
		{"paramAppearance", defaultWorkload, "default", stmttest.Params, append(slices.Clone(given), "s4ql: not supported: an integer compared with text ")},
		{"paramFolded", defaultWorkload, "default", stmttest.Params, append([]string{misnamedArgument + "the argument named ", misnamedArgument + "no argument named ", "the engine changes no row, and SQLite ", "s4ql: not supported: values of several types in ", `: the engine gives the error "s4ql: integer overflow in `, "], and its rows in the order of the text "}, given...)},
		{"paramPacked", defaultWorkload, "default", stmttest.Params, append(slices.Clone(given), "s4ql: not supported: an integer compared with text ", "s4ql: not supported: values of several types in ")},
		{"paramNamesUnread", defaultWorkload, "default", stmttest.Params, append(slices.Clone(given), misnamedArgument, "gives 19/1555: UNIQUE constraint failed: ")},
		// A write that must fail writes the NULL, and every later statement reads it.
		{"paramMissingNull", defaultWorkload, "default", stmttest.Params, []string{misnamedArgument + "no argument named ", " of the table p, and SQLite holds columns "}},
		{"paramUnknownTaken", defaultWorkload, "default", stmttest.Params, []string{misnamedArgument + "the argument named ", "it deletes the key [", "the replay of the log holds"}},
		{"paramTwiceLast", defaultWorkload, "default", stmttest.Params, []string{misnamedArgument + "two arguments named ", "it deletes the key [", "the replay of the log holds"}},
		{"paramMixed", defaultWorkload, "default", stmttest.Params, []string{twoKinds}},
		{"paramPrefixes", defaultWorkload, "default", stmttest.Params, []string{twoKinds, ", and the pass with s4ql: not supported: parameters of two kinds, "}},
		{"paramOuterCollides", defaultWorkload, "default", stmttest.Params, given},
		// The bugs of a body as a table of a join.
		{"joinedPerRow", defaultWorkload, "default", stmttest.BodyJoins, []string{"the event of the join has statement.rows_read "}},
		// The second time, a body whose order the engine draws can come in the other one.
		{"joinedTwice", defaultWorkload, "default", stmttest.BodyJoins, slices.Concat([]string{heldRows, "the event of the join has statement.rows_read "}, joinedFinds([]string{heldBody}, "with its rows in another order"))},
		{"joinedTwoStates", hammerWorkload, "hammer", stmttest.BodyJoins, slices.Concat(joinedFinds([]string{heldBody}, "without some rows"), joinedOther, []string{heldRows, "the event of the join has statement.rows_read "})},
		// The held body keeps every row that the LIMIT leaves out, as with seed 3, also where no row of the join shows it.
		{"joinedLimitLate", defaultWorkload, "default", stmttest.BodyJoins, slices.Concat([]string{heldRows}, joinedFinds([]string{heldBody, streamedBody}, "with rows too many", "without some rows", "with other rows", "with another error"), joinedOther)},
		{"joinedUnmatchedLost", defaultWorkload, "default", stmttest.BodyJoins, slices.Concat(joinedFinds([]string{heldBody}, "without some rows"), joinedOther)},
		{"joinedUnmatchedTwice", defaultWorkload, "default", stmttest.BodyJoins, joinedOther},
		{"joinedAcross", defaultWorkload, "default", stmttest.BodyJoins, slices.Concat(joinedFinds([]string{mergedBodies, streamedBody}, "without some rows", "with other rows"), joinedOther, []string{`the engine refuses the join of a body with "left join without a lookup on `, `the event of the join has statement.join.index "`, `the event of the join has statement.join.access "`, `the event of the join has statement.reads "`})},
		{"joinedWindowLate", defaultWorkload, "default", stmttest.BodyJoins, slices.Concat(joinedFinds([]string{heldBody}, "with other rows"), joinedOther)},
		{"joinedGroupsSplit", defaultWorkload, "default", stmttest.BodyJoins, slices.Concat(joinedFinds([]string{heldBody, streamedBody}, "with other rows", "with rows too many", "without some rows"), joinedOther, []string{heldRows})},
		{"joinedNullsMatch", hammerWorkload, "hammer", stmttest.BodyJoins, joinedOther},
		// A held body that nothing looks a row up in is not computed, and its error is lost.
		{"joinedLazy", defaultWorkload, "default", stmttest.BodyJoins, slices.Concat([]string{heldRows}, joinedFinds([]string{heldBody}, "with another error", "with other rows before its error"), []string{joinedRows})},
		{"joinedUncharged", hammerWorkload, "hammer", stmttest.BodyJoins, []string{"held bodies of a join exceeded "}},
		// The bugs of the expressions of VALUES, on the profile whose inserts have them. Each is found by
		// the insert itself first, and then by what a later statement or the replay of the log makes of its
		// rows. The first two shift a time, as [shiftOf] says: a value of the shift can also be a key or
		// what a condition compares, so that another number of rows follows.
		{"valuesTimePerRow", defaultWorkload, "default", stmttest.ValuesExprs, slices.Concat(shifts("insert", "a moment later", "less than a second", "the next day", "another time", "other rows"), stored, []string{outside, ", and by the rules ["})},
		{"valuesTimeApart", defaultWorkload, "default", stmttest.ValuesExprs, slices.Concat(shifts("insert", "a moment later", "less than a second", "the next day", "another time", "other rows"), stored, []string{outside})},
		// The bytes of the tests depend on their number alone, so an expression of another length shows it,
		// or one that computes more than the bytes. A length that fails is not computed either.
		{"valuesRandomOnce", defaultWorkload, "default", stmttest.ValuesExprs, append([]string{returnedOther, countedOther, errorOther, failsOther, eventOther}, stored...)},
		{"valuesAllFirst", defaultWorkload, "default", stmttest.ValuesExprs, []string{errorOther, failsOther}},
		// The storage core refuses the value where the row is written, unless another error comes first.
		{"valuesUnchecked", defaultWorkload, "default", stmttest.ValuesExprs, []string{"and the rules refuse it with", "the storage core refused a call that the engine had checked: invalid: a value of kind "}},
		{"valuesExcludedNull", defaultWorkload, "default", stmttest.ValuesExprs, append([]string{errorOther, returnedOther, countedOther, failsOther, eventOther}, stored...)},
		{"valuesArgumentsOfFirst", defaultWorkload, "default", stmttest.ValuesExprs, append([]string{returnedOther, "and by the rules it is not", "and the rules refuse it with", countedOther, errorOther, failsOther, eventOther}, stored...)},
		{"valuesErrorNull", defaultWorkload, "default", stmttest.ValuesExprs, append([]string{failsOther, `, and by its rows "s4ql: negative zero for the REAL column `}, stored...)},
		{"valuesKeptOnError", defaultWorkload, "default", stmttest.ValuesExprs, append([]string{failsOther, `, and by its rows "s4ql: negative zero for the REAL column `}, stored...)},
		{"valuesDefaultForNull", defaultWorkload, "default", stmttest.ValuesExprs, append([]string{returnedOther, countedOther, errorOther, failsOther, eventOther}, stored...)},
		// The rows that an instance applies are not those of the log. A later commit may delete or change the
		// row of a key that was computed again, which is then not there.
		{"valuesRecomputed", defaultWorkload, "default", stmttest.ValuesExprs, append([]string{"the replay of the log holds", "the log is broken: it deletes a row", "the log is broken: it changes some columns of a row"}, stored...)},
		// The bugs of a primary key of several columns. A value of one column of the key that pins another is
		// often of the wrong type for it.
		{"keyTableOrder", defaultWorkload, "default", stmttest.Keys, slices.Concat([]string{`the event of the join has statement.access "`, `the event of the join has statement.reads "`, `the event of the DISTINCT has statement.access "`, `the event of the count(distinct x) has statement.access "`, `the event of the join has statement.in.lookups "`,
			"the storage core refused a call that the engine had checked: invalid: a value of kind ", exists}, misread, miswritten)},
		{"keyFirstFinds", defaultWorkload, "default", stmttest.Keys, append(append([]string{"inner join in delivered order without some rows: the engine gives"}, keyReads("without some rows", "with other rows", "with other rows before its error", "with another error", "with a lower count")...), append(unmatchedToo, compared, lookups, unmatched)...)},
		{"keyRangePast", defaultWorkload, "default", stmttest.Keys, append(append([]string{"select of one table in delivered order with rows too many: the engine gives"}, keyReads("with rows too many", "with other rows", "with other rows before its error", "with another error", "with a higher count")...), compared)},
		{"keyConflictFirst", defaultWorkload, "default", stmttest.Keys, slices.Concat(miswritten, misread, []string{"the replay of the log holds"})},
		// The old row stays in the engine and in the log. A later update meets it where SQLite meets none.
		{"keyPartKept", hammerWorkload, "hammer", stmttest.Keys, slices.Concat([]string{"the replay of the log holds", exists}, misread, miswritten)},
		// A join that finds one of several rows is mostly read in an order that needs a sort, as with seed 1.
		{"keyLookupUnique", defaultWorkload, "default", stmttest.Keys, append([]string{"inner join in sorted order without some rows: the engine gives", "inner join in delivered order without some rows: the engine gives"}, append(keyJoins("without some rows", "with other rows", "with other rows before its error", "with another error"), append(unmatchedToo, lookups, unmatched)...)...)},
		// The NULL reaches the storage core, or the NULL of a later column is the first that fails the insert.
		{"keyNullTaken", hammerWorkload, "hammer", stmttest.Keys, []string{"the storage core refused a call that the engine had checked: invalid: NULL in the primary-key column ", "gives 19/1299: NOT NULL constraint failed: li"}},
		{"keyDistinctPart", defaultWorkload, "default", stmttest.Keys, distinctFinds(table, []string{"delivered", "sorted"}, "with rows too many", "with other rows", "with other rows before its error")},
		// The core notices a delete of a row that the replay has dropped, and stops the instance.
		{"replayFirstColumn", defaultWorkload, "default", stmttest.Keys, slices.Concat([]string{"the replay of the log holds", ": the log is broken: it deletes a row of the table "}, misread, miswritten)},
		// The bugs of the values that an access looks up for IN of a list. Those that change the order alone
		// change no write.
		{"pointsTwice", defaultWorkload, "default", stmttest.InLookups, append(append([]string{" with rows too many: the engine gives"}, keyReads("with rows too many", "with other rows", "with other rows before its error", "with another error", "with a higher count", "with a lower count")...), lookups, unmatched, compared, spooled)},
		{"pointsNull", hammerWorkload, "hammer", stmttest.InLookups, slices.Concat([]string{" with rows too many: the engine gives"}, touched)},
		{"pointsAsWritten", defaultWorkload, "default", stmttest.InLookups, append(slices.Clone(otherOrder), compared)},
		{"pointsLast", defaultWorkload, "default", stmttest.InLookups, slices.Concat([]string{" without some rows: the engine gives", `gives columns "", rows [], and in SQLite 19/1299: NOT NULL constraint failed: `}, touched)},
		// A DISTINCT in the order of such a column is then read as delivered, and ends at its LIMIT or at the first error, before
		// the rows that a sort reads, as in seeds 4611686018427393653 and 4611686018427409237.
		{"pointsPin", defaultWorkload, "default", stmttest.InLookups, slices.Concat(otherOrder, placedOther, []string{`the event of the join has statement.index "`, compared})},
		{"pointsForward", defaultWorkload, "default", stmttest.InLookups, otherOrder},
		// The division of a condition fails at another row in the other order, after other rows of a DISTINCT.
		{"pointsDescending", hammerWorkload, "hammer", stmttest.InLookups, append(slices.Clone(otherOrder), compared)},
		{"pointsWrongColumn", hammerWorkload, "hammer", stmttest.InLookups, slices.Concat([]string{" without some rows: the engine gives", `gives columns "", rows [], and in SQLite 19/1299: NOT NULL constraint failed: `}, touched)},
		{"pointsOneRow", defaultWorkload, "default", stmttest.InLookups, append([]string{" with its rows in another order: the engine gives", compared}, append(placedOther, otherOrder...)...)},
		{"pointsTrusted", hammerWorkload, "hammer", stmttest.InLookups, slices.Concat([]string{" with rows too many: the engine gives"}, touched)},
		// The bugs of the rules of access, and of the ends, the ranges, and the columns that an access reads of a key.
		{"endOther", defaultWorkload, "default", stmttest.Accesses, append([]string{"select of one table with aggregates with other rows: the engine gives"}, touched...)},
		{"endNull", defaultWorkload, "default", stmttest.Accesses, append([]string{"select of one table with aggregates with other rows: the engine gives"}, touched...)},
		{"rangesTwice", defaultWorkload, "default", stmttest.Accesses, append([]string{" with rows too many: the engine gives"}, touched...)},
		{"rangesLast", defaultWorkload, "default", stmttest.Accesses, append([]string{" without some rows: the engine gives"}, touched...)},
		// A row has no value in a column that the scan did not ask for, so the statement fails, and gives no wrong value.
		// One that only sorts by the column gives the right rows, since the storage sorts, and its event the wrong read.
		{"columnsLacking", defaultWorkload, "default", stmttest.Accesses, []string{"which the scan did not ask for", "kind not set", `has statement.reads "`, `has statement.index "`}},
		// Another access can fail at another row.
		{"ruleMisplaced", hammerWorkload, "hammer", stmttest.Accesses, append([]string{`has statement.index "`, `has statement.access "`, `has statement.reads "`, " with another error: the engine gives"}, placedOther...)},
		// The bugs of LIKE, on the profile that has one in most statements.
		{"likeCase", defaultWorkload, "default", stmttest.Like, likeFinds},
		// This one, likeByte, and likeNullFalse run in the hammer environment, as turnMixed does. In the
		// default one, without crashes, as under the address sanitizer, one of the first 100 seeds at most
		// found each by its own violation. In this one, two of three of the first 300 seeds find each of the last two.
		{"likeFoldsAll", hammerWorkload, "hammer", stmttest.Like, likeFinds},
		// The bug makes a constant escape character of two bytes an error before any row, where another
		// escape character gives the same error at a row: then only the access of the event differs.
		{"likeByte", hammerWorkload, "hammer", stmttest.Like, append(append([]string{"select of one table in delivered order without some rows: the engine gives"}, likeFinds...), `the event of the join has statement.access "", and the model "`)},
		{"likePercentOne", defaultWorkload, "default", stmttest.Like, likeFinds},
		{"likeEscapeIgnored", defaultWorkload, "default", stmttest.Like, likeFinds},
		{"likeEscapeAny", defaultWorkload, "default", stmttest.Like, append(orFinds("with another error", "with other rows before its error"), writeSucceeds)},
		// NOT LIKE is true of a NULL with it, so that a select has rows too many.
		{"likeNullFalse", hammerWorkload, "hammer", stmttest.Like, append([]string{"select of one table in delivered order with rows too many: the engine gives"}, likeFinds...)},
		{"likeSwapped", defaultWorkload, "default", stmttest.Like, likeFinds},
		{"likeNumber", hammerWorkload, "hammer", stmttest.Like, append([]string{"select of one table with aggregates without some rows: the engine gives"}, likeFinds...)},
		{"likePrefix", defaultWorkload, "default", stmttest.Like, likeFinds},
		// The bugs of the functions, of CAST, and of min and max of several arguments. Each gives a wrong value.
		{"lengthBytes", defaultWorkload, "default", stmttest.TextFns, append(slices.Clone(chosen), "] in order, and SQLite [")},
		{"substrZero", defaultWorkload, "default", stmttest.TextFns, chosen},
		{"substrStart", defaultWorkload, "default", stmttest.TextFns, chosen},
		{"upperUnicode", defaultWorkload, "default", stmttest.TextFns, chosen},
		{"trimSpaces", defaultWorkload, "default", stmttest.TextFns, chosen},
		{"replaceEmpty", hammerWorkload, "hammer", stmttest.TextFns, chosen},
		{"castRounds", defaultWorkload, "default", stmttest.TextFns, chosen},
		{"castHex", hammerWorkload, "hammer", stmttest.TextFns, chosen},
		// This one runs in the hammer environment, as turnMixed does. There 13 of the first 100 seeds find
		// it by its own violation, and in the default one 1 of them does.
		{"instrBytes", hammerWorkload, "hammer", stmttest.TextFns, chosen},
		// The bugs of lower, hex, and ||, on the profiles whose expressions hold them most often: what they compute is
		// stored, or returned, and a NULL in place of a text fails in what reads it.
		{"lowerUnicode", defaultWorkload, "default", stmttest.ReturningExprs, []string{"the engine gives the rows\n", otherRow, ` gives columns "`}},
		{"hexNull", hammerWorkload, "hammer", stmttest.ReturningExprs, []string{"the engine gives the rows\n", `the engine gives the error "19/1299: NOT NULL constraint failed: notes.`, `the engine gives the error "s4ql: integer overflow in `}},
		{"hexLower", defaultWorkload, "default", stmttest.ValuesExprs, []string{otherRow, returnedOther, ", and in SQLite columns "}},
		// A key that is turned meets no row that has it, or meets another, so that fewer or more rows are updated, as with seed 157. A
		// select reads the turned text, as with seed 22269 without crashes.
		{"concatTurned", defaultWorkload, "default", stmttest.ValuesExprs, []string{otherRow, returnedOther, eventOther, differs}},
		{"concatNull", defaultWorkload, "default", stmttest.ValuesExprs, append([]string{otherRow, errorOther, returnedOther, countedOther, failsOther, eventOther}, stored...)},
		{"nullArgument", defaultWorkload, "default", stmttest.TextFns, chosen},
		{"extremeNull", defaultWorkload, "default", stmttest.TextFns, chosen},
		{"roundEven", defaultWorkload, "default", stmttest.TextFns, chosen},
		// In seed 4611686018427393457 the document with the comma is read, so its value fails in the CAST around the operator.
		// In seed 4611686018427388401 it is a literal, and in seed 4611686018427391217 it is read in a WHERE that no
		// row passes.
		{"jsonComma", hammerWorkload, "hammer", stmttest.JSON, operatorJSON},
		// In the seed 1137 after the first, the document with a name twice is a constant.
		// DO UPDATE can read a document that it must refuse, and the upsert then succeeds.
		// In seed 4611686018427399569 the document stands in a WHERE that no row passes, in seed 4611686018427402865 rows
		// come where it fails, and in seed 4611686018427401617 its first name has a value of another type.
		{"jsonFirstName", hammerWorkload, "hammer", stmttest.JSON, operatorJSON},
		{"jsonMalformedNull", defaultWorkload, "default", stmttest.JSON, readJSON},
		// In seed 4611686018427392945 the last element is NULL, so the WHERE reaches a document that it must refuse.
		// In seed 4611686018427398673 the rows before an error have the value of another element.
		{"jsonLastOff", defaultWorkload, "default", stmttest.JSON, readJSON},
		// In seed 4611686018427410033 the CAST gets no value in place of one of another type, and its error is lost.
		// In the seed 113 after the first, a CAST of a value at $."a.b" in a join takes nothing, and not the value of another type.
		// In seed 4611686018427395729 a row before an error has the NULL too, and in seed 4611686018427391665 a
		// condition on the value lets a row through whose other operator fails.
		{"jsonSplitName", defaultWorkload, "default", stmttest.JSON, append(slices.Clip(readJSON), "the run reads the rows by no row, delivered forward, and the model chooses a scan of the index docs_n with 1 pinned ")},
		{"jsonMissingNull", defaultWorkload, "default", stmttest.JSON, readJSON},
		{"jsonSpace", defaultWorkload, "default", stmttest.JSON, readJSON},
		{"jsonCanonical", defaultWorkload, "default", stmttest.JSON, readJSON},
		// In the seed 337 after the first, a -> reads the text of a ->> with its escapes, which is no JSON.
		// In seed 4611686018427418673 the text of a NUL comes as its escape, without the error for it.
		{"jsonEscaped", defaultWorkload, "default", stmttest.JSON, readJSON},
		// In the seed 113 after the first, a coalesce of a left join takes the text null of a row before one that fails.
		// In seed 4611686018427406513 a condition on the null of a constant document, which no row passes, reads the rows, and one of
		// them fails.
		{"jsonNullText", defaultWorkload, "default", stmttest.JSON, append(slices.Clip(readJSON), ", and the model chooses no row, delivered forward")},
		// In the seed 369 after the first, the CAST of a boolean of a constant document lets rows through to a LIMIT.
		// In seed 4611686018427410001 a CAST to REAL in DO UPDATE takes a boolean, and the upsert succeeds.
		// In seed 4611686018427390769 it is an expression without a column, and in seed 4611686018427394705 one of a
		// WHERE that no row passes. In seed 4611686018427397521 the rows before an error have the number of a boolean.
		{"jsonTrueAny", hammerWorkload, "hammer", stmttest.JSON, operatorJSON},
		{"jsonWide", defaultWorkload, "default", stmttest.JSON, operatorJSON},
		// The bugs of ALTER TABLE ADD COLUMN. A wrong value of a row that is older than the column shows in
		// a read first, and then in the rows that a later write takes, changes, and gives back.
		{"addedNull", defaultWorkload, "default", stmttest.AddColumns, append([]string{differs, `: the engine gives 1/1: Cannot add a NOT NULL column with default value NULL (""), and the rules columns "", rows []`}, olderRow...)},
		{"addedRecomputed", defaultWorkload, "default", stmttest.AddColumns, append([]string{"the replay of the log holds", differs, ", and in SQLite 19/3091: cannot store REAL value in INT column "}, olderRow...)},
		// The log itself is wrong, also where each instance that replays it stops.
		{"addedAfterRows", defaultWorkload, "default", stmttest.AddColumns, []string{" columns in their order", "the log is broken: it upserts column "}},
		{"addedReversed", defaultWorkload, "default", stmttest.AddColumns, append([]string{"the replay of the log holds", differs, " is of another type than its column, ", "the log is broken: row "}, olderRow...)},
		{"emptiedTakes", defaultWorkload, "default", stmttest.AddColumns, []string{"and the rules not supported (", "the column is in the log, and the rules give not supported (", "whose rows have no value for it"}},
		// The columns of a read, or what it computes from the wrong one.
		{"addedEarly", defaultWorkload, "default", stmttest.AddColumns, append([]string{differs, "no matching group order: [backward ", "internal error: a comparison of a value of kind ", "internal error: the storage core refused a call that the engine had checked: invalid"}, olderRow...)},
		// A value goes to the column of another type, as in seed 4611686018427415428.
		{"addedUnseen", defaultWorkload, "default", stmttest.AddColumns, []string{" values were supplied, and in SQLite ", " has no column named ", " no such column: ", " values for the table ", ", and the rule for the type of a value "}},
		{"addedNullable", defaultWorkload, "default", stmttest.AddColumns, append([]string{"Cannot add a NOT NULL column with default value NULL (", "NOT NULL constraint failed: ", "and the rules not supported (", differs}, olderRow...)},
		{"addedDefaultLost", defaultWorkload, "default", stmttest.AddColumns, append([]string{"Cannot add a column with non-constant default (", "the table has rows, which the column has no value for", "which only a table without rows takes, on the table ", "and the rules not supported (", differs}, olderRow...)},
		// The commit of a writer that another instance has taken over from lands on the log of the other.
		{"staleSwap", turnsWorkload, "turns", stmttest.AddColumns, []string{"commit across takeover: swap refused true, commit <nil>", " is not in the log"}},
		// The bugs of ALTER TABLE RENAME. The first three and renamedTwice make a log or a replay that gives another
		// name, or stops where the name is taken or the renamed table is not there. What a table or a column of
		// another name does to later statements comes after the own violation of each.
		{"schemaPerTable", defaultWorkload, "default", stmttest.AlterRename, append([]string{"the log is broken: it renames the table ", " renames what the log does not have there: ", `" references the column "`}, renamed...)},
		{"renameForgotten", defaultWorkload, "default", stmttest.AlterRename, append([]string{", is not in the log"}, renamed...)},
		{"renamesReversed", defaultWorkload, "default", stmttest.AlterRename, append([]string{"the log is broken: it renames the column ", "the log is broken: it renames a column of the table ", " renames what the log does not have there: "}, renamed...)},
		{"renamedTwice", defaultWorkload, "default", stmttest.AlterRename, append([]string{"the replay of the log holds", "the log is broken: it renames the ", `the event of the join has statement.access "`}, renamed...)},
		// The instance stops, or refuses its cache, with an error that says what does not agree. Where two tables swap
		// names, the rows that the transaction wrote to the one are taken for those of the other, and the writer of the
		// commit object refuses them if the two have different numbers of columns, as with seed 4611686018427416536.
		// The entry under the old name is most often that of a table that the transaction created, as with seed 0.
		{"renamedEntryKept", defaultWorkload, "default", stmttest.AlterRename, append([]string{"that the transaction created is gone", "that the transaction changed is gone", ": commit: invalid: malformed: upsert row has ", "the log is broken: ", ": commit: sqlite: no such column: ", "sqlite: table temp.s4ql_keys_", "rows in SQLite, and its caller was told "}, renamed...)},
		{"renameLegacy", defaultWorkload, "default", stmttest.AlterRename, []string{"its record of foreign key "}},
		{"parentKept", defaultWorkload, "default", stmttest.AlterRename, []string{"its record of foreign key "}},
		// The engine takes a table, an index, a unique set, or a default for another after a rename of its own.
		{"renamedReadable", defaultWorkload, "default", stmttest.AlterRename, append([]string{"1/1: no such table: ", "does nothing, is in no commit, and changes SQLite's database from", "does nothing, and changes SQLite's database from", " fails in SQLite: 1/1: "}, renamed...)},
		{"renamedIndexLost", defaultWorkload, "default", stmttest.AlterRename, []string{`the event of the join has statement.access "`, `the event of the join has statement.index "`, `the engine refuses the join with "`, " with its rows in another order: "}},
		{"renamedUniqueLost", defaultWorkload, "default", stmttest.AlterRename, append([]string{"ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint", `the event of the join has statement.access "`, `the event of the join has statement.index "`, `the event of the join has statement.join.index "`, `the engine refuses the join with "`, "that are not unique together (at offset ", oneByModel}, renamed...)},
		{"renamedDefaultLost", defaultWorkload, "default", stmttest.AlterRename, append([]string{"gives 19/1299: NOT NULL constraint failed: "}, renamed...)},
		// The bugs of constraints of uniqueness and unique indexes. The first five let two rows have the same
		// values, or lose one of them.
		{"uniquePlain", defaultWorkload, "default", stmttest.Unique, append([]string{accepted, "ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint", oneByModel}, collided...)},
		{"uniqueBuildBlind", defaultWorkload, "default", stmttest.Unique, append([]string{accepted}, collided...)},
		{"uniqueInsertReplaces", defaultWorkload, "default", stmttest.Unique, append([]string{"it deletes the key ["}, collided...)},
		{"uniqueUpdateReplaces", defaultWorkload, "default", stmttest.Unique, append([]string{"it deletes the key ["}, collided...)},
		{"uniqueStatementBlind", defaultWorkload, "default", stmttest.Unique, append([]string{"the insert of several rows \""}, collided...)},
		// The next three refuse a write that SQLite lets pass.
		{"uniqueNullsEqual", defaultWorkload, "default", stmttest.Unique, append([]string{refused}, collided...)},
		{"uniqueFirstColumn", defaultWorkload, "default", stmttest.Unique, append([]string{refused}, collided...)},
		{"uniqueSelfCollides", defaultWorkload, "default", stmttest.Unique, append([]string{refused}, collided...)},
		// The next two give another error than SQLite, and change no row.
		{"uniqueAsKey", defaultWorkload, "default", stmttest.Unique, []string{"gives 19/1555: UNIQUE constraint failed: "}},
		{"uniqueOldestFirst", defaultWorkload, "default", stmttest.Unique, []string{", and in SQLite 19/2067: UNIQUE constraint failed: ", ", and in SQLite 19/1555: UNIQUE constraint failed: "}},
		{"uniqueKeyOrder", defaultWorkload, "default", stmttest.Unique, append([]string{refused}, collided...)},
		// The upsert that finds it by its own violation has DO UPDATE. Its wrong rows show in later statements too.
		{"uniqueTargetIsKey", defaultWorkload, "default", stmttest.Unique, append([]string{") do update set "}, collided...)},
		{"uniqueAnyIsKey", defaultWorkload, "default", stmttest.Unique, append([]string{refused}, collided...)},
		// A group of a GROUP BY that is taken for sorted breaks in two where rows with NULL come between.
		{"uniqueOrderTotal", hammerWorkload, "hammer", stmttest.Unique, append([]string{`the event of the join has statement.access "`, `the event of the join has statement.index "`, `the event of the join has statement.order "`,
			"select of one table in sorted order with its rows in another order", "select of one table in delivered order with its rows in another order"}, keyReads("with other rows", "without some rows", "with rows too many")...)},
		// The bugs of the rule of total orders by a unique set in place of the key. The first run a statement whose rows can
		// tie, or name its wrong set in the event.
		{"orderNullable", defaultWorkload, "default", stmttest.UniqueOrder, ties},
		// These two take columns that can tie for a unique set, so the order of a window function that only a pinned column
		// makes total needs no pin. The window function can read a body.
		{"orderFirstColumn", defaultWorkload, "default", stmttest.UniqueOrder, ties},
		{"orderPlainIndex", hammerWorkload, "hammer", stmttest.UniqueOrder, append([]string{openRuns[1]}, ties...)},
		{"orderDropped", defaultWorkload, "default", stmttest.UniqueOrder, append([]string{openRuns[1]}, ties...)},
		{"orderAnyTable", defaultWorkload, "default", stmttest.UniqueOrder, append([]string{openRuns[1]}, ties...)},
		{"orderFirstTable", hammerWorkload, "hammer", stmttest.UniqueOrder, append([]string{openRuns[1]}, ties...)},
		{"orderPartShown", hammerWorkload, "hammer", stmttest.UniqueOrder, slices.Concat([]string{openRuns[1], `, and the rules with "LIMIT over a CTE or a subquery in FROM whose rows can tie in the ORDER BY" at offset `,
			`, and the rules with "row_number over a CTE or a subquery in FROM whose rows can tie in the ORDER BY of its window" at offset `}, ties)},
		{"orderDistinctAny", hammerWorkload, "hammer", stmttest.UniqueOrder, append([]string{openRuns[1]}, ties...)},
		// The next one refuses a window whose rows cannot tie, and the last one forgets an index in the event.
		{"orderPartitionLeft", hammerWorkload, "hammer", stmttest.UniqueOrder, []string{"row_number under an ORDER BY that can tie", "row_number over a CTE or a subquery in FROM whose rows can tie in the ORDER BY of its window", `has statement.order.unique "`}},
		{"orderFirstNamed", hammerWorkload, "hammer", stmttest.UniqueOrder, []string{`has statement.order.unique "`}},
		// The bugs of the two rules of a LIMIT that the text decides: each runs a statement whose rows can tie.
		{"pinInOr", defaultWorkload, "default", stmttest.LimitText, append([]string{openRuns[1]}, tied...)},
		{"pinLeftOn", hammerWorkload, "hammer", stmttest.LimitText, append([]string{openRuns[1]}, tied...)},
		// An update by a subquery whose LIMIT has no ORDER BY is committed too (seed 4611687117939046307, in the default
		// environment without crashes).
		{"pinIsNull", hammerWorkload, "hammer", stmttest.LimitText, append([]string{openRuns[1], "stores a value of another type than its column: s4ql: not supported: LIMIT without ORDER BY"}, tied...)},
		{"pinIn", defaultWorkload, "default", stmttest.LimitText, append([]string{openRuns[1]}, tied...)},
		{"pinRange", defaultWorkload, "default", stmttest.LimitText, append([]string{openRuns[1]}, tied...)},
		{"pinPaired", hammerWorkload, "hammer", stmttest.LimitText, append([]string{openRuns[1]}, tied...)},
		// A window function can have an order that one pinned column makes total.
		{"pinPart", hammerWorkload, "hammer", stmttest.LimitText, tied},
		{"pinNullable", hammerWorkload, "hammer", stmttest.LimitText, append([]string{openRuns[1]}, tied...)},
		{"tiedExpression", defaultWorkload, "default", stmttest.LimitText, append([]string{openRuns[1]}, tied...)},
		// The next one refuses a statement whose rows show the same.
		{"tiedStandIn", hammerWorkload, "hammer", stmttest.LimitText, []string{`)", and the rules with ""`, `has statement.order.unique "`}},
		// The bugs of an insert of the rows of a select.
		// The select can give a row twice and never the next one, as with ORDER BY g desc and SET g = 1 in seed 4611686018427404879. The counts are
		// then those of the rules, and only the table lacks a change.
		{"selectedReadsOwn", defaultWorkload, "default", stmttest.InsertSelect, []string{`the event of the insert has statement.insert.`, `, the insert gives the error "`, ", the insert gives the rows [", ", the insert counts ", ": it upserts the row ", "the insert is in the log, and by the rules it fails or writes other rows", ", and the select fails with ", `, the event of the insert has "`, "statement spool size limit exceeded", " rows in SQLite, and its caller was told ", "the replay of the log holds"}},
		{"selectedPartial", defaultWorkload, "default", stmttest.InsertSelect, []string{", and the select fails with ", "the insert is in the log, and by the rules it fails or writes other rows", ": it upserts the row "}},
		// The values of the select that go to the columns of their names break a constraint more often than they come back.
		{"selectedByName", defaultWorkload, "default", stmttest.InsertSelect, []string{`, the insert gives the error "`, ", the insert gives the rows [", ", the insert counts ", `the event of the insert has statement.insert.`, ": it upserts the row ", "the insert is in the log, and by the rules it fails or writes other rows", `, the event of the insert has "`, " rows in SQLite, and its caller was told ", ", and by the rules an expression fails with one of ", ", and the select fails with "}},
		{"selectedReversed", defaultWorkload, "default", stmttest.InsertSelect, []string{`the event of the insert has statement.insert.`, ", the insert gives the rows [", `, the insert gives the error "`, ": it upserts the row ", "the insert is in the log, and by the rules it fails or writes other rows", ", the insert counts ", `, the event of the insert has "`, " rows in SQLite, and its caller was told "}},
		{"selectedDefaultNull", defaultWorkload, "default", stmttest.InsertSelect, []string{", the insert gives the rows [", ": it upserts the row ", "the insert is in the log, and by the rules it fails or writes other rows", `, the insert gives the error "`, ", the insert counts ", ", and by the rules an expression fails with one of ", ", and the select fails with ", "the event of the insert has statement.insert.", `, the event of the insert has "`, " rows in SQLite, and its caller was told "}},
		{"selectedUnchecked", defaultWorkload, "default", stmttest.InsertSelect, []string{"the storage core refused a call that the engine had checked: invalid: NULL in the ", `, the insert gives the error "`, `the event of the insert has statement.insert.`, ": it upserts the row ", "the insert is in the log, and by the rules it fails or writes other rows"}},
		{"selectedDeduplicated", defaultWorkload, "default", stmttest.InsertSelect, []string{`, the insert gives the error "`, ", the insert counts ", ", the insert gives the rows [", `the event of the insert has statement.insert.`, `, the event of the insert has "`, ": it upserts the row ", "the insert is in the log, and by the rules it fails or writes other rows", " rows in SQLite, and its caller was told ", ", and by the rules an expression fails with one of "}},
		{"selectedCounted", defaultWorkload, "default", stmttest.InsertSelect, []string{", the insert counts ", "\", is not in the log"}},
		// Without its ORDER BY the select of an insert with RETURNING is refused, as in seed 4611686018427388079.
		{"selectedUnordered", defaultWorkload, "default", stmttest.InsertSelect, []string{": the insert gives \"s4ql: not supported: SELECT of more than one row without ORDER BY", ": the insert gives \"s4ql: not supported: ON CONFLICT in an INSERT of a SELECT whose rows can meet and tie in the ORDER BY", `the event of the insert has statement.insert.`, ", the insert gives the rows [", `, the insert gives the error "`, ": it upserts the row ", "the insert is in the log, and by the rules it fails or writes other rows", ", the insert counts ", `, the event of the insert has "`, " rows in SQLite, and its caller was told "}},
		{"selectedUncharged", hammerWorkload, "hammer", stmttest.InsertSelect, []string{"rows of the select of an insert and its groups exceeded "}},
		// The bugs of the commit object and of its replay.
		{"deletesLast", defaultWorkload, "default", stmttest.Unique, []string{": the log is broken: it deletes a row of the table ", "no instance runs a write ten minutes after the end of the workload"}},
		// The rows that a statement changed before it failed are then in the commit object, though the cache has them no more.
		{"heldNotUndone", defaultWorkload, "default", stmttest.ForeignKeys, []string{": it deletes the key [", ": it upserts the row "}},
		// A missing key can leave a row for a later read, or spare a write a collision of primary keys.
		{"setDropped", defaultWorkload, "default", stmttest.Changes, []string{toldOther, differs, ", and in SQLite 19/1555: UNIQUE constraint failed: "}},
		{"setReversed", defaultWorkload, "default", stmttest.Returning, []string{writesOrder}},
		{"replayIndexKept", hammerWorkload, "hammer", stmttest.Indexes, []string{"the replay of the log holds", differs}},
		{"swapRefused", defaultWorkload, "default", stmttest.Unique, []string{": the log is broken: UNIQUE constraint failed: ", "after the end of the workload: UNIQUE constraint failed: "}},
		{"uniqueForgotten", defaultWorkload, "default", stmttest.Unique, append([]string{"the replay of the log holds", "ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint"}, collided...)},
		// The bugs of foreign keys. The first four, foreignFirstColumn, and keysForgotten let a row lack its
		// parent, and the storage core refuses to commit one.
		// A later statement of the transaction can fail for the row, or delete it, where SQLite does not have it.
		{"foreignInsertBlind", defaultWorkload, "default", stmttest.ForeignKeys, append(slices.Clone(orphaned), childRefused)},
		{"foreignChildBlind", defaultWorkload, "default", stmttest.ForeignKeys, append(slices.Clone(orphaned), toldOther, ", gives 19/787: FOREIGN KEY constraint failed, and in SQLite ")},
		{"foreignParentBlind", defaultWorkload, "default", stmttest.ForeignKeys, append(slices.Clone(orphaned), childRefused, " with other rows: the engine gives ")},
		{"foreignDeleteBlind", defaultWorkload, "default", stmttest.ForeignKeys, orphaned},
		// The rows that it accepts are there for a later statement too, as in seed 4611686018427409129.
		{"foreignFirstColumn", defaultWorkload, "default", stmttest.ForeignKeys, append(slices.Clone(orphaned), toldOther)},
		{"foreignNullRefused", defaultWorkload, "default", stmttest.ForeignKeys, []string{childRefused}},
		{"foreignPerRow", defaultWorkload, "default", stmttest.ForeignKeys, []string{childRefused}},
		// The next five leave a child as it was, or change it otherwise.
		{"foreignNullsNext", defaultWorkload, "default", stmttest.ForeignKeys, []string{"invalid: NULL in the ", childRefused, "the replay of the log holds", childAccepted, "it upserts the row "}},
		{"foreignOneLevel", defaultWorkload, "default", stmttest.ForeignKeys, []string{childRefused, childAccepted, toldOther}},
		// A delete of a table's own children returns the row that it left alone as it was.
		{"foreignFirstChild", defaultWorkload, "default", stmttest.ForeignKeys, []string{childRefused, childAccepted, toldOther, " in SQLite, and its caller read columns "}},
		{"foreignNullDeletes", defaultWorkload, "default", stmttest.ForeignKeys, []string{"it deletes the key [", "the replay of the log holds", toldOther, childRefused, childAccepted, ", is not in the log", foundNone, "select of one table in the order of its loops without some rows: the engine gives",
			"select of one table in delivered order without some rows: the engine gives", "left join in delivered order without some rows: the engine gives"}},
		{"foreignActionsLost", defaultWorkload, "default", stmttest.ForeignKeys, append([]string{"the replay of the log holds", ", and in SQLite columns ", " lacks its parent in ", "the row of a key that a delete found is gone", "the row of a key that an update found is gone", toldOther, childAccepted, childRefused, foundNone, "it upserts the row "},
			keyReads("with other rows", "without some rows", "with rows too many")...)},
		// The next two change no row that they should not.
		{"foreignActionsCounted", defaultWorkload, "default", stmttest.ForeignKeys, []string{toldOther}},
		{"foreignTakenFails", hammerWorkload, "hammer", stmttest.ForeignKeys, []string{"internal error: the row of a key that a delete found is gone"}},
		{"keysForgotten", defaultWorkload, "default", stmttest.ForeignKeys, []string{"the replay of the log holds", "it upserts the row ", orphanCommitted, childAccepted, toldOther}},
		// The bugs of ALTER TABLE DROP COLUMN.
		// A select of the column that came back shows its old values, as with seed 8, more often than the log does.
		{"dropKept", defaultWorkload, "default", stmttest.DropColumns, append([]string{differs}, droppedRead...)},
		{"dropForgotten", defaultWorkload, "default", stmttest.DropColumns, append([]string{"the log is broken: it adds the column ", " columns in their order", " is not in the log"}, droppedRead...)},
		// The next column is gone, so a later statement that drops it finds none (seed 4611686018427408921).
		{"dropNeighbour", defaultWorkload, "default", stmttest.DropColumns, append([]string{"the log is broken: ", "the engine gives 1/1: no such column: ", " is of another type than its column, ", " which does not take NULL"}, droppedRead...)},
		{"dropAfterRows", defaultWorkload, "default", stmttest.DropColumns, append([]string{"the log is broken: "}, droppedRead...)},
		{"dropActionsStale", defaultWorkload, "default", stmttest.DropColumns, append([]string{"the replay of the log holds", childAccepted, orphanCommitted, "it deletes the key ["}, droppedRead...)},
		{"dropDefaultLost", hammerWorkload, "hammer", stmttest.DropColumns, append([]string{"NOT NULL constraint failed: "}, droppedRead...)},
		// The index can also lie on another column than the one that a GROUP BY scans, as with seed 4611686018427394265.
		{"dropIndexStale", defaultWorkload, "default", stmttest.DropColumns, append([]string{"the replay of the log holds", " lists column ", "the log is broken: ", ", which an index holds", "no matching group order: got access a scan of "}, droppedRead...)},
		{"dropsReversed", defaultWorkload, "default", stmttest.DropColumns, append([]string{"the log is broken: ", " which the log does not have there or which its key holds", " which does not take NULL"}, droppedRead...)},
		// The wrong column is gone from a later insert, and from a later drop, and the right one is there when it is added again, as with
		// seed 4611686018427397337 without crashes.
		{"dropByPlace", defaultWorkload, "default", stmttest.DropColumns, append([]string{"a key, a constraint, or an index holds the column: ", " has no column named ", "the engine gives 1/1: no such column: ", "the engine gives 1/1: duplicate column name: "}, droppedRead...)},
		{"dropFirstHeld", defaultWorkload, "default", stmttest.DropColumns, []string{"a key, a constraint, or an index holds the column: ", "the engine gives not supported ("}},
		// The bugs of the order of the errors of an insert, each with the errors of SQLite before which it puts another.
		{"insertCastJoins", defaultWorkload, "default", stmttest.InsertErrors, []string{"the engine does not give the error of SQLite, 1/1: no such table: ", "the engine does not give the error of SQLite, 1/1: table ", "the engine does not give the error of SQLite, 1/1: no such column: "}},
		{"insertCastInside", defaultWorkload, "default", stmttest.InsertErrors, []string{"the engine does not give the error of SQLite, 1/1: all VALUES must have the same number of terms"}},
		{"insertWidthsFirst", defaultWorkload, "default", stmttest.InsertErrors, []string{"the engine does not give the error of SQLite, 1/1: no such table: ", "the engine does not give the error of SQLite, 1/1: table ", "the engine does not give the error of SQLite, 1/1: no such column: "}},
		{"insertWidthsLate", defaultWorkload, "default", stmttest.InsertErrors, []string{"the engine does not give the error of SQLite, 1/1: all VALUES must have the same number of terms", "the engine does not give the error of SQLite, 1/1: too many columns in result set", ", and in SQLite 1/1: all VALUES must have the same number of terms", ", and in SQLite 1/1: too many columns in result set"}},
		{"insertTableFirst", defaultWorkload, "default", stmttest.InsertErrors, []string{"the engine does not give the error of SQLite, 1/1: all VALUES must have the same number of terms", "the engine does not give the error of SQLite, 1/1: too many columns in result set", ", and in SQLite 1/1: all VALUES must have the same number of terms", ", and in SQLite 1/1: too many columns in result set"}},
		{"insertListLast", defaultWorkload, "default", stmttest.InsertErrors, []string{"the engine does not give the error of SQLite, 1/1: table ", ", and in SQLite 1/1: table "}},
		{"insertListLate", defaultWorkload, "default", stmttest.InsertErrors, []string{"the engine does not give the error of SQLite, 1/1: table "}},
		{"insertFirstRowFirst", defaultWorkload, "default", stmttest.InsertErrors, []string{"the engine does not give the error of SQLite, 1/1: no such column: ", "the engine does not give the error of SQLite, 1/1: all VALUES must have the same number of terms", ", and SQLite no such column: "}},
		{"insertCountFirst", defaultWorkload, "default", stmttest.InsertErrors, []string{"the engine does not give the error of SQLite, 1/1: no such column: ", "the engine does not give the error of SQLite, 1/1: all VALUES must have the same number of terms", "the engine does not give the error of SQLite, 1/1: too many columns in result set"}},
		{"insertReturningFirst", hammerWorkload, "hammer", stmttest.InsertErrors, []string{"the engine does not give the error of SQLite, 1/1: no such column: ", "the engine does not give the error of SQLite, 1/1: ON CONFLICT clause does not match any PRIMARY KEY or UNIQUE constraint", ", and in SQLite 1/1: no such column: ", ", and in SQLite 1/1: ON CONFLICT clause does not match ", ", and SQLite no such column: "}},
		{"insertTargetFirst", hammerWorkload, "hammer", stmttest.InsertErrors, []string{"the engine does not give the error of SQLite, 1/1: table ", " values for ", ", and in SQLite 1/1: table "}},
		// The bugs of a snapshot. The first seven are in what it says, which [run.checkSnapshots] compares with
		// SQLite's state after its commit.
		// A table without its last set can still count one before the key, which the head does not take.
		{"snapshotNoUnique", defaultWorkload, "default", stmttest.Snapshots, []string{" wrote holds\n", ".table.unique_before_primary_key is "}},
		{"snapshotNoForeignKey", defaultWorkload, "default", stmttest.Snapshots, []string{" wrote holds\n"}},
		{"snapshotSwapped", defaultWorkload, "default", stmttest.Snapshots, []string{" wrote holds\n", " is not after the one before it in the order of the key"}},
		{"snapshotAddedNull", defaultWorkload, "default", stmttest.Snapshots, []string{" wrote holds\n"}},
		// Where only the snapshot in the manifest has a table of several parts, an instance that opened from it lacks the
		// rows (seeds 4611686018427388158 and 4611686018427399102).
		{"snapshotPartCut", defaultWorkload, "default", stmttest.Snapshots, []string{" wrote holds\n", "the cache of a snapshot, after the rest of the log, holds\n"}},
		// The commit before the first is the empty log, of which there is no snapshot.
		{"snapshotStale", defaultWorkload, "default", stmttest.Snapshots, []string{" wrote says the commit ", " cannot write a snapshot: invalid: malformed: snapshot.header.commit is the empty log"}},
		{"commitsMiscounted", defaultWorkload, "default", stmttest.Snapshots, []string{" wrote says a log of ", " invalid: malformed: snapshot.header counts 0 commit objects of "}},
		// The next three are in the load, which every seed with a commit runs at its end.
		{"loadPosition", defaultWorkload, "default", stmttest.Snapshots, []string{"the cache of a snapshot, after the rest of the log, gives the snapshot ", "the cache of a snapshot does not serve: ", "it records no commit object, and holds the table "}},
		// The damaged rows can also meet the UNIQUE constraint of the table that they are loaded into.
		{"loadUnchecked", defaultWorkload, "default", stmttest.Snapshots, []string{" loads although its object ", ": the snapshot is broken: UNIQUE constraint failed: "}},
		// An open that ended during its load leaves a cache at the commit of the snapshot with the first parts alone, and what
		// the next instance writes from it lacks the others (seeds 4611686018427393150 and 4611686018427405630).
		{"loadCommitsEarly", defaultWorkload, "default", stmttest.Snapshots, []string{", and a snapshot is loaded into an empty one", " wrote holds\n"}},
		// The bugs of ON UPDATE CASCADE. The first four leave children as they were, whose key then breaks, unless
		// another row has the old value by then. The next is the same after a replay alone. Its cache also runs the
		// actions of a delete, which can take a row that the delete has yet to come to.
		{"updateSkipped", defaultWorkload, "default", stmttest.KeyUpdates, append([]string{childRefused}, leftBehind...)},
		{"updateColumns", defaultWorkload, "default", stmttest.KeyUpdates, append([]string{childRefused, "the storage core refused a call that the engine had checked: invalid: a value of kind "}, leftBehind...)},
		{"updateOneLevel", hammerWorkload, "hammer", stmttest.KeyUpdates, append([]string{childRefused}, leftBehind...)},
		{"updateFirstChild", defaultWorkload, "default", stmttest.KeyUpdates, append([]string{childRefused}, leftBehind...)},
		// Where the tables refer to each other, a cascade of the storage moves a key that the update has yet to change
		// (seed 4611686018427393047).
		{"updateLost", defaultWorkload, "default", stmttest.KeyUpdates, append([]string{"the replay of the log holds", "the log is broken: ", "the row of a key that a delete found is gone", "the row of a key that an update found is gone"}, leftBehind...)},
		// The next two write children that SQLite does not, or a second time.
		// The second time comes after the statement has given up the set of the keys that it changed, and the cascade
		// of a row of its own table looks for a key there (seed 4611686018427388823).
		{"updateTwice", hammerWorkload, "hammer", stmttest.KeyUpdates, append(slices.Clone(leftBehind), "a key looked for in a set that is gone")},
		{"updateCollides", hammerWorkload, "hammer", stmttest.KeyUpdates, append([]string{childRefused, " fails in SQLite: 19/"}, leftBehind...)},
		// A later statement of the transaction can also return the rows that this one keeps, or create a table where
		// they break a key.
		{"updateKept", defaultWorkload, "default", stmttest.KeyUpdates, append([]string{"a commit with a row whose foreign key has no parent", `, gives columns "`, "internal error: a statement of type *engine.createTable broke a foreign key"}, leftBehind...)},
		{"updateLoops", defaultWorkload, "default", stmttest.KeyUpdates, []string{"gives 1/1: triggers nested too deep"}},
		// An action of a delete can also take a row that the update has yet to come to.
		{"updateDeletes", defaultWorkload, "default", stmttest.KeyUpdates, append([]string{childRefused, "the row of a key that an update found is gone"}, leftBehind...)},
		{"updateCounted", defaultWorkload, "default", stmttest.KeyUpdates, []string{toldOther}},
		// One direction on every run gives one answer, and the models have another.
		{"forwardBackward", defaultWorkload, "default", stmttest.Crossed, firstRow},
		// 0.0 and -0.0 in the arms of a UNION, of which one row shows.
		{"zeroSignLost", defaultWorkload, "default", stmttest.Union, compoundFinds("with other rows", "with other rows before its error")},
		{"zeroSignLost of distinct", defaultWorkload, "default", stmttest.Distinct, distinctFinds(anywhere, anyOrder, "with another row of a group", "with other rows", "with other rows before its error")},
		{"zeroSignLost of aggregates", defaultWorkload, "default", stmttest.Aggregates, []string{"and the rules, in their order", ", and in SQLite columns ", "before its failure, and the rules ["}},
		// A correlated subquery in WHERE compares the sum with a number.
		{"sumPlain of forward", defaultWorkload, "default", stmttest.Forward, append(slices.Clone(directedFinds[1:]), " without some rows: the engine gives", " with rows too many: the engine gives")},
		// An integer sum that overflows in one order alone is what most seeds find.
		{"sumReverse of forward", defaultWorkload, "default", stmttest.Forward, []string{" with another error: the engine gives", " with other rows: the engine gives", " with other rows before its error: the engine gives",
			// An arm that no longer overflows gives another number of rows.
			"the event of the compound select has statement.arms.rows "}},
		// The bugs of the names of a subquery, and of a value, a condition, or a DISTINCT where it does not stand alone.
		{"nestedNameOutward", hammerWorkload, "hammer", stmttest.Nested, []string{"\nand SQLite\n1/1: ambiguous column name: "}},
		{"nestedNameArgument", defaultWorkload, "default", stmttest.Nested, []string{"\nand SQLite\n1/1: ambiguous column name: ", ": SQLite gives 1/1: ambiguous column name: ", "the engine refuses it: s4ql: not supported: column outside a subquery in its ",
			// The name that SQLite finds twice is another column here, and the refusal of the order comes next.
			"the engine refuses it: s4ql: not supported: SELECT of more than one row without ORDER BY"}},
		{"nestedNamesLost", defaultWorkload, "default", stmttest.Nested, []string{"the engine refuses it: s4ql: not supported: column outside a subquery in its "}},
		{"nestedColumnEnds", defaultWorkload, "default", stmttest.Nested, []string{"\nand SQLite\n1/1: no such column: nada"}},
		{"nestedScalarOrder", defaultWorkload, "default", stmttest.Nested, []string{"invalid: invalid read spool candidate"}},
		{"nestedBranchEarly", defaultWorkload, "default", stmttest.Nested, []string{": the engine gives evaluation error (s4ql: division by zero in /", "the engine counts 0 changes, and SQLite "}},
		// The subquery of the NOT EXISTS can be of a table that is dropped.
		{"nestedNotGoesOn", hammerWorkload, "hammer", stmttest.Nested, []string{": the engine gives\n1/1: no such column: nada", ": the engine gives\n1/1: no such table: "}},
		{"nestedSpellings", defaultWorkload, "default", stmttest.Nested, []string{"the engine refuses it: s4ql: not supported: LIMIT on SELECT DISTINCT under an ORDER BY that can tie", "the engine refuses it: s4ql: not supported: ORDER BY ", oneByModel}},
		{"nestedOrderDropped", defaultWorkload, "default", stmttest.Nested, []string{`the engine refuses the statement with "", and the form is "ORDER BY outside the list of SELECT DISTINCT"`}},
		{"nestedAscending", defaultWorkload, "default", stmttest.Nested, []string{": the engine gives\n", " in order, and SQLite "}},
		// The bugs of what fails, and of what SQLite cannot show, in statements that cross the forms.
		// Both show longBeforeSum by the long text of a row whose first condition is false.
		{"conditionsTurned", defaultWorkload, "default", stmttest.Crossed, []string{invented, lost, `: SQLite does not have the row "`, longBeforeSum}},
		{"conditionsAll", defaultWorkload, "default", stmttest.Crossed, []string{invented, longBeforeSum}},
		{"tooLongIsFalse", hammerWorkload, "hammer", stmttest.Crossed, []string{lost, ", and SQLite ", noDifference, invented}},
		{"failedRowGiven", defaultWorkload, "default", stmttest.Crossed, []string{" before its error, and SQLite no row like that", noDifference,
			// A result column of the row that fails its WHERE can fail too.
			invented,
			// The row can be the last that a LIMIT takes, so that no error comes.
			"] in order, and SQLite [", ", and SQLite columns ", lost}},
		// Where SQLite fails at the length limit, the rows without the last one are those of no known difference.
		{"longDropsLast", defaultWorkload, "default", stmttest.Crossed, []string{", and SQLite ", ") and SQLite 18/18: string or blob too big, which is no known difference of "}},
		{"divisionOverflows", defaultWorkload, "default", stmttest.Crossed, []string{invented}},
		{"failureEnds", defaultWorkload, "default", stmttest.Crossed, []string{", and SQLite ", lost, noDifference}},
		{"refusalShifted", defaultWorkload, "default", stmttest.Crossed, []string{": the engine refuses it with ", `"), and the rule is "SELECT `}},
		{"longGroupsGiven", defaultWorkload, "default", stmttest.UnionOrder, []string{", and SQLite's record of a finished group is too long: "}},
		// The bugs of the joins of bodies, beside a window function and of a UNION ALL.
		{"groupRepeatedOnce", hammerWorkload, "hammer", stmttest.Crossed, []string{", and SQLite's record of a row has the value of two names twice: "}},
		// The value that the window does not carry fails in SQLite for a row that passes, and the engine gives the rows, as in seed 1.
		{"carriedItemsLost", defaultWorkload, "default", stmttest.Crossed, []string{", and SQLite fails on every path: ", lost}},
		{"differenceUnsigned", defaultWorkload, "default", stmttest.Crossed, givenZero},
		{"callsTaken", hammerWorkload, "hammer", stmttest.Crossed, []string{", and SQLite fails on every path: ", invented}},
		{"callsRefused", defaultWorkload, "default", stmttest.Crossed, []string{": the engine refuses it with "}},
		{"unionsJoined", defaultWorkload, "default", stmttest.Crossed, firstRow},
		// The bugs of the orders of a UNION beside a UNION ALL, and of the record of the groups.
		{"unionAllLast", hammerWorkload, "hammer", stmttest.Crossed, firstRow},
		{"sumsOneOrder", defaultWorkload, "default", stmttest.UnionOrder, []string{", and SQLite "}},
		// The bugs of the order of a sum: values added in another order than that of the call, or without the correction, and sums
		// whose order is open that run.
		{"callOrderIgnored", defaultWorkload, "default", stmttest.OrderedSums, append([]string{", and SQLite ", insertedSum, ": it upserts the row "}, addedInAnyOrder...)},
		// The bugs of the rows that come in the order of a call, whose values nothing holds, and of those that leave Go.
		{"callOrderTurned", defaultWorkload, "default", stmttest.OrderedSums, append([]string{", and SQLite ", insertedSum, ": it upserts the row "}, addedInAnyOrder...)},
		{"numbersSpillLoses", defaultWorkload, "default", stmttest.OrderedSums, append([]string{", and SQLite ", insertedSum, ": it upserts the row "}, addedInAnyOrder...)},
		{"sumReverse of orderedsums", defaultWorkload, "default", stmttest.OrderedSums, append([]string{", and SQLite ", insertedSum, ": it upserts the row "}, addedInAnyOrder...)},
		{"sumPlain of orderedsums", defaultWorkload, "default", stmttest.OrderedSums, []string{", and SQLite ", insertedSum, ": it upserts the row "}},
		{"callOrderTied", defaultWorkload, "default", stmttest.OrderedSums, []string{", and the rules refuse it with one of ", overflowsAlone, joinedRows, shuffledRows, ": it upserts the row "}},
		{"callOrderMixed", defaultWorkload, "default", stmttest.OrderedSums, append([]string{", and the rules refuse it with one of "}, addedInAnyOrder...)},
		{"callOrderFreeInSubquery", defaultWorkload, "default", stmttest.OrderedSums, append([]string{", and the rules refuse it with one of "}, addedInAnyOrder...)},
		{"callOrderFreeInJoin", defaultWorkload, "default", stmttest.OrderedSums, append(append([]string{", and the rules refuse it with one of "}, addedInAnyOrder...), joinedRows, shuffledRows)},
		{"callOrderFreeInBody", defaultWorkload, "default", stmttest.OrderedSums, append([]string{", and the rules refuse it with one of "}, addedInAnyOrder...)},
		{"callOrderFreeBesideWindow", defaultWorkload, "default", stmttest.OrderedSums, append([]string{", and the rules refuse it with one of "}, addedInAnyOrder...)},
		{"callOrderFreeInHaving", defaultWorkload, "default", stmttest.OrderedSums, append([]string{", and the rules refuse it with one of "}, addedInAnyOrder...)},
		{"callOrderFreeInOrder", defaultWorkload, "default", stmttest.OrderedSums, append([]string{", and the rules refuse it with one of "}, addedInAnyOrder...)},
		{"longGroupsRefused", defaultWorkload, "default", stmttest.UnionOrder, []string{"the engine refuses it after the rows ", ": the engine refuses it with "}},
		// The bugs of the order in which an insert takes the rows of a select, and of the rows of a body.
		{"meetsTaken", defaultWorkload, "default", stmttest.InsertOrder, []string{", and the rules refuse it with ", ", and SQLite ", ": it upserts the row "}},
		{"meetsInKey", defaultWorkload, "default", stmttest.InsertOrder, []string{", and the rules refuse it with ", ", and SQLite ", ": it upserts the row "}},
		{"meetsUnmoved", defaultWorkload, "default", stmttest.InsertOrder, []string{", and the rules refuse it with ", ", and SQLite ", ": it upserts the row "}},
		{"meetsUnion", defaultWorkload, "default", stmttest.InsertOrder, []string{", and the rules refuse it with "}},
		{"meetsArms", hammerWorkload, "hammer", stmttest.InsertOrder, []string{", and the rules refuse it with "}},
		// An insert with RETURNING of the rows of a select that no order states.
		{"selectedReturningOpen", defaultWorkload, "default", stmttest.InsertOrder, []string{", and the rules refuse it with "}},
		{"windowBodyScanned", hammerWorkload, "hammer", stmttest.Crossed, firstRow},
		// The rows that stay are in the commit too, as in seed 4611686018427388338.
		// A later select of the transaction can count or add it too, or make a text of it that is too long after an
		// update that lengthens a text.
		// A max can also take another row of a group, whose abs fails, as in seed 4611686018427390450.
		{"keepTooBig", hammerWorkload, "hammer", stmttest.Crossed, []string{"the replay of the log holds", " for its key after the statements of the commit", `, and SQLite columns "`, longRead, decidedByKept}},
		{"selectedCascaded", defaultWorkload, "default", stmttest.BodyChain, []string{", and the rules refuse it with ", ": it upserts the row "}},
		// The bugs of the two zeros: a -0.0 that a write stores, and a zero that is given though the order of the rows decides its sign.
		{"negativeInserted", defaultWorkload, "default", stmttest.ReturningExprs, storedZero},
		{"negativeDefault", defaultWorkload, "default", stmttest.ValuesExprs, storedZero},
		{"negativeSelected", defaultWorkload, "default", stmttest.InsertOrder, storedZero},
		{"negativeUpdated", hammerWorkload, "hammer", stmttest.RowOrder, storedZero},
		{"negativeUpserted", defaultWorkload, "default", stmttest.ReturningExprs, storedZero},
		{"groupZeroFirst", defaultWorkload, "default", stmttest.UnionOrder, givenZero},
		{"extremumZeroFirst", defaultWorkload, "default", stmttest.BodyChain, givenZero},
		// The text that SQLite answers for its columns can read the rows in another order, so that it shows the other zero, as with seed 4611686018427393235.
		{"distinctZeroFirst", defaultWorkload, "default", stmttest.Forward, append(slices.Clone(givenZero), otherText)},
		{"unionZeroFirst", defaultWorkload, "default", stmttest.UnionOrder, givenZero},
		{"tiesZeroFirst", defaultWorkload, "default", stmttest.RowOrder, givenZero},
		{"limitZeroFirst", defaultWorkload, "default", stmttest.Crossed, givenZero},
		{"limitZeroHeld", hammerWorkload, "hammer", stmttest.Crossed, givenZero},
		{"numbersZeroFirst", defaultWorkload, "default", stmttest.Crossed, givenZero},
		{"groupTiesZeroFirst", defaultWorkload, "default", stmttest.RowOrder, givenZero},
		{"openZeroEager", defaultWorkload, "default", stmttest.UnionOrder, []string{", and no order of the rows shows two signs"}},
		{"storedSigned", defaultWorkload, "default", stmttest.LimitText, []string{`the engine refuses the join with "LIMIT `, "the engine refuses it with s4ql: not supported: LIMIT ", ` has statement.order.unique "`}},
		// The bugs of the rule that the rows of a statement come in one sequence: a select whose rows are left open that runs, by its form.
		{"openTable", defaultWorkload, "default", stmttest.Order, openRuns},
		{"openBody", defaultWorkload, "default", stmttest.CTE, openRuns},
		{"openJoin", defaultWorkload, "default", stmttest.Joins, openRuns},
		{"openGroup", defaultWorkload, "default", stmttest.Aggregates, openRuns},
		{"openDistinct", defaultWorkload, "default", stmttest.Distinct, openRuns},
		{"openCompound", defaultWorkload, "default", stmttest.Union, openRuns},
		// Each step of the rule taken too far.
		{"sequenceCompared", hammerWorkload, "hammer", stmttest.RowOrder, append(slices.Clone(openRuns), `refuses the join with "join without a lookup on marks`)},
		// The rows before the left join are not told apart, mostly under a LIMIT, as with seed 5 of the profile.
		{"sequenceLeftFree", defaultWorkload, "default", stmttest.Joins3, []string{openRuns[1], openRuns[0], openRuns[2]}},
		{"sequenceGroupPart", defaultWorkload, "default", stmttest.Aggregates, append(slices.Clone(openRuns), `, and the rules ["s4ql: not supported: LIMIT without ORDER BY on every GROUP BY column`)},
		{"sequenceTwice", defaultWorkload, "default", stmttest.RowOrder, openRuns},
		{"sequenceRedrawn", defaultWorkload, "default", stmttest.RowOrder, openRuns},
		{"sequenceSideNull", hammerWorkload, "hammer", stmttest.RowOrder, openRuns},
		{"numberAlone", defaultWorkload, "default", stmttest.RowOrder, openRuns},
		// Rows in another order than that of the ORDER BY, and a random order that is none, or that is no permutation.
		{"sequenceTurned", defaultWorkload, "default", stmttest.Order, []string{", and in SQLite columns "}},
		{"randomSettled", defaultWorkload, "default", stmttest.RowOrder, []string{oneOrder}},
		{"randomRepeats", defaultWorkload, "default", stmttest.RowOrder, []string{shuffledRows}},
		// The bugs of the order of rows, of the rows before an error, and of the columns of REAL and BLOB.
		{"returningFilterSwaps", defaultWorkload, "default", stmttest.Ordered, []string{writesOrder}},
		{"returningNestedSwaps", defaultWorkload, "default", stmttest.Ordered, []string{writesOrder}},
		{"returningInsertSwaps", defaultWorkload, "default", stmttest.Ordered, []string{writesOrder}},
		// Rows of RETURNING in another order than that in which the statement names them.
		{"returnedByKey", defaultWorkload, "default", stmttest.Inserts, []string{"], and its rows in the order of the text "}},
		{"returnedByNewKey", hammerWorkload, "hammer", stmttest.Ordered, []string{writesOrder}},
		// In seed 1067 the last index orders a delete by a column absent from the statement.
		{"returnedByIndex", hammerWorkload, "hammer", stmttest.Returning, []string{writesOrder, ", which the scan did not ask for"}},
		{"returnedBeside", hammerWorkload, "hammer", stmttest.Inserts, []string{"], and its rows in the order of the text "}},
		{"failureAhead", defaultWorkload, "default", stmttest.Ordered, []string{" with other rows before its error: "}},
		{"groupFailureEnds", defaultWorkload, "default", stmttest.Ordered, []string{"by the rules of order the first failure is "}},
		{"groupFailureAlone", defaultWorkload, "default", stmttest.Ordered, []string{" got [], and the rules, in their order, ["}},
		{"joinWholeReal", defaultWorkload, "default", stmttest.Ordered, []string{" with other rows: "}},
		{"subqueryBlobEmpty", defaultWorkload, "default", stmttest.Ordered, []string{" with other rows: "}},
	}
	// forms match the text of a violation that names what a bug of the profile conditional, textfns, or json can
	// affect: its form in the statement, or a table that the profile writes with one.
	const anyCase = `\bcase\b|\bi?if\(`
	const ofInserts = ` (into|from) [dw]\b|of the table [dw]\b`
	// written matches a row of a commit that has, on one of the two sides, what value matches, and a read or a
	// RETURNING of a table of the profiles valuesexprs and returningexprs, which show a wrong write or default without its form.
	written := func(value string) string {
		return `|: it upserts the row .*` + value + `.* for its key after |of the (table|column) (notes|v|w)\b|\bfrom (notes|v|w)\b|\binto (notes|v|w)\b.* returning `
	}
	forms := map[string]string{
		// A body with an ORDER BY, and no window, or the rows that an insert took from one.
		"choiceEager": anyCase + `|coalesce\(|ifnull\(|nullif\(`, "coalesceLast": `coalesce\(|ifnull\(`, "ifnullTurned": `ifnull\(`, "nullifSecond": `nullif\(`,
		// The ORDER BY of the statement comes after the FROM, and that of a window before it.
		"windowStatementOrder": `row_number\(\).* from .* order by `, "windowDescAscends": `row_number\(\) over \(([^()]|\([^()]*\))* desc\b`,
		"caseLastTrue": anyCase, "caseNullTrue": anyCase, "caseElseZero": anyCase, "caseNullsEqual": `\bcase\b`, "caseFirstType": anyCase + `|coalesce\(|ifnull\(`,
		"returningWholeReal": `returning .*(` + anyCase + `|coalesce\(|ifnull\(|nullif\(|max\(|min\()`,
		"lengthBytes":        `\blength\(`, "substrZero": `substr(ing)?\(`, "substrStart": `substr(ing)?\(`, "upperUnicode": `upper\(`, "trimSpaces": `trim\(`,
		"replaceEmpty": `replace\(`, "castRounds": ` as int(eger)?\)`, "castHex": ` as int(eger)?\)`, "instrBytes": `instr\(`,
		"nullArgument":  `\b(length|octet_length|upper|substr|substring|replace|l?trim|rtrim|instr|round|unicode|char)\(| as (int|integer|real|text|blob)\)`,
		"spoolHeldBits": ` distinct | union `, "extremeNull": `\b(min|max)\(`, "roundEven": `round\(`,
		// The insert, or the rows of its table after it.
		"sumsOneOrder": `\b(sum|avg|total)\(`, "callOrderFreeInBody": `\bfrom x\b|\) as x\b`,
		"selectedCascaded": ` into parents .*\bchildren\b|\* from (parents|children) order by k|of the table (parents|children)\b`,
		"meetsTaken":       ofInserts, "meetsUnmoved": ` do update set [ku] = |of the table [dw]\b`, "meetsUnion": ofInserts, "meetsArms": ofInserts, "meetsInKey": ` (into|from) w\b|of the table w\b`,
		"lowerUnicode": `lower\(` + written(`[^\x00-\x7f]`), "hexNull": `hex\(` + written(`(""|null)`), "hexLower": `hex\(` + written(`"[^"]*[a-f]`),
		"concatTurned": `\|\|` + written(""), "concatNull": `\|\|` + written("null"),
		"jsonComma": `->`, "jsonFirstName": `->`, "jsonMalformedNull": `->`, "jsonLastOff": `\[#-`, "jsonSplitName": `a\.b`, "jsonMissingNull": `->`,
		"jsonSpace": ` -> `, "jsonCanonical": ` -> `, "jsonEscaped": ` ->> `, "jsonNullText": ` ->> `, "jsonTrueAny": ` ->> `, "jsonWide": ` ->> `,
	}
	// A sum with an order adds integers up that overflow in another one, and one without adds integers beside reals as if in any.
	anOrder, bothKinds := regexp.MustCompile(`(?i)\b(sum|avg|total)\([^)]* order by `), regexp.MustCompile(`\(case when `)
	inAnOrder := map[string]*regexp.Regexp{overflowsAlone: anOrder, overflowsBeside: anOrder}
	ofBoth := map[string]*regexp.Regexp{overflowsAlone: bothKinds, overflowsBeside: bothKinds}
	// laterLong is of a statement that makes a text after an AND of its WHERE.
	laterLong := regexp.MustCompile(` where [^"]* and [^"]*\|\|`)
	// Another zero than SQLite's shows a sign, and so does the text of a write that fails for one.
	otherZero := map[string]*regexp.Regexp{givenZero[1]: regexp.MustCompile(`real -0\b`)}
	heldBits := map[string]*regexp.Regexp{givenZero[1]: otherZero[givenZero[1]], "a compound select with other rows: the engine gives": regexp.MustCompile(`\[real -0\]`), otherText: otherZero[givenZero[1]]}
	otherRowFails := map[string]*regexp.Regexp{storedZero[1]: regexp.MustCompile(`-0\.0`)}
	// Comments and escapes stand between the words of these texts.
	bySort := map[string]*regexp.Regexp{`, and SQLite columns "`: regexp.MustCompile(`(?i)order`)}
	// drawnByCount is of a statement with a call of randomblob whose argument has a count.
	drawnByCount := regexp.MustCompile(`(?is)\brandomblob\b.*\bcount\b`)
	// causes are the violations of a bug that others give too, by the text that is among its finds, with what the statement
	// must hold for the bug to cause it.
	causes := map[string]map[string]*regexp.Regexp{
		"groupZeroFirst": otherZero, "extremumZeroFirst": otherZero, "distinctZeroFirst": {givenZero[1]: otherZero[givenZero[1]], otherText: otherZero[givenZero[1]]}, "unionZeroFirst": otherZero, "tiesZeroFirst": otherZero,
		"limitZeroFirst": otherZero, "limitZeroHeld": otherZero, "numbersZeroFirst": otherZero, "groupTiesZeroFirst": otherZero,
		"negativeInserted": otherRowFails, "negativeDefault": otherRowFails, "negativeSelected": otherRowFails, "negativeUpdated": otherRowFails, "negativeUpserted": otherRowFails,
		"spoolHeldBits": heldBits, "unsortedAlias": bySort, "descAscends": bySort,
		"cursorErrorEarly": {" with another error: ": regexp.MustCompile(`(?s)(?i: limit ).* with another error: the engine gives the error "s4ql: .*, and SQLite the error "" and the rows `)},
		"sumEmptyZero":     {`, and SQLite columns "`: regexp.MustCompile(`\bsum\(`)},
		// The bytes that a call of randomblob gives depend on their number, which is a count here. Seed 19187 of the hammer
		// has no other violation of either.
		"countDropLast": {`, and SQLite columns "`: drawnByCount}, "aggExprFromFirst": {`, and SQLite columns "`: drawnByCount},
		"sumPlain":         {" without some rows: ": regexp.MustCompile(`\bsum\(`), " with rows too many: ": regexp.MustCompile(`\bsum\(`), shuffledRows: regexp.MustCompile(`(?i)\bsum\b`)},
		"callOrderIgnored": inAnOrder, "sumReverse": inAnOrder, "callOrderTurned": inAnOrder, "numbersSpillLoses": inAnOrder,
		"maxDropLast": {shuffledRows: regexp.MustCompile(`(?i)\bmax\b`)},
		// The selects of seeds 17523, 14643, and 13971.
		"countArgCountsNull": {shuffledRows: regexp.MustCompile(`(?i)\bcount\b`)},
		"groupDropLast":      {shuffledRows: regexp.MustCompile(`(?i)\bgroup\b`)},
		"groupFoldText":      {shuffledRows: regexp.MustCompile(`(?i)\bgroup\b`)},
		// The rows of the sort that the pin leaves out.
		"pointsPin":        {compared: regexp.MustCompile(`(?is)\bin \(.* order by `)},
		"spoolSpillTwice":  {" with other rows: ": regexp.MustCompile(`(?i)\blimit\b| over a (streamed|merged) body `)},
		"spoolReverseTies": {"and the rules, in their order, [": regexp.MustCompile(`(?i)\b(sum|avg|total)\([^()]* order by `)},
		"joinWholeReal":    {shuffledRows: regexp.MustCompile(` join `)},
		"spoolFirstTerm":   {"rows limited before ranking": regexp.MustCompile(` order by [^,]+, `)},
		// A key to the columns whose UNIQUE is lost.
		"renamedUniqueLost": {"that are not unique together (at offset ": regexp.MustCompile(` references p \(u\).* and the rule of foreign keys gives ""`)},
		// The long text stands after another condition.
		"conditionsTurned": {longBeforeSum: laterLong},
		"conditionsAll":    {longBeforeSum: laterLong},
		// A select in a write transaction, which can hold the rows of the failed write, that makes a text and that
		// SQLite answers without the length limit.
		"keepTooBig": {longRead: regexp.MustCompile(`"select .*\|\|.*, of the transaction \d+ \(write\).*; SQLite gives columns "`),
			decidedByKept: regexp.MustCompile(`"select .*\babs\(k - 9223372036854775807 - 2\).* group by .*, of the transaction \d+ \(write\).*; SQLite gives columns "`)},
		// The refusal at another offset, and not a select that runs.
		"refusalShifted": {`"), and the rule is "SELECT `: regexp.MustCompile(`the engine gives not supported \("`)},
		// The rows of a transaction that wrote the time.
		"returningClock": {"  * from notes order by ": regexp.MustCompile(`, of the transaction \d+ \(write\).*, gives columns .*, and in SQLite columns `)},
		"callOrderFreeInJoin": {overflowsAlone: bothKinds, overflowsBeside: bothKinds, joinedRows: regexp.MustCompile(`\b(sum|avg|total)\([^)]*\br\b`),
			// Rows that tie in a sum over a join, in seed 4611687117939038309 without crashes.
			shuffledRows: regexp.MustCompile(`\b(sum|avg|total)\([^)]*\br\b[^)]* order by .* join `)},
		"callOrderTied": {", and the rules refuse it with one of ": regexp.MustCompile(" under an ORDER BY in the call that can tie"), overflowsAlone: anOrder, joinedRows: regexp.MustCompile(`\b(sum|avg|total)\([^)]*\br\b[^)]* order by `),
			shuffledRows: regexp.MustCompile(`\b(sum|avg|total)\([^)]*\br\b[^)]* order by `),
			// An insert of such a sum whose caller does not learn its outcome, in seed 4611687117939044837.
			": it upserts the row ": regexp.MustCompile(` of the table sums, and SQLite holds `)},
		"callOrderMixed": ofBoth, "callOrderFreeInSubquery": ofBoth, "callOrderFreeInBody": ofBoth,
		"callOrderFreeBesideWindow": ofBoth, "callOrderFreeInHaving": ofBoth, "callOrderFreeInOrder": ofBoth,
		"foreignFirstChild": {" in SQLite, and its caller read columns ": regexp.MustCompile(`\bdelete `)},
		"pointsLast":        {": NOT NULL constraint failed: ": regexp.MustCompile(` in \(`)},
		"pointsWrongColumn": {": NOT NULL constraint failed: ": regexp.MustCompile(` in \(`)},
	}
	// must holds a substring that every accepted violation of a bug must contain, keeping its finds
	// scoped to what the bug can affect.
	must := map[string]string{
		"columnsKept":               "from relay where v >= 0",
		"timePerSubquery":           "(select ",
		"countOutsideTx":            " (write), which began at commit ",
		"aggSubqueryOutsideTx":      "aggregate subquery in a write transaction: ",
		"groupScalarOutside":        "aggregate subquery in a write transaction: ",
		"groupHavingZero":           "a select of LIMIT 0 computes nothing and gives no row",
		"groupHavingLate":           " having ",
		"groupHavingNull":           " having ",
		"groupLimitRejected":        " having ",
		"groupRankZero":             "a select of LIMIT 0 computes nothing and gives no row",
		"groupKeyLate":              " / (k - ",
		"groupRankLast":             " limit 1)",
		"sortUncharged":             "g || g as n from spool_probe order by n",
		"distinctLimitFirst":        " limit ",
		"distinctUnsorted":          " distinct ",
		"distinctIndexUnique":       " distinct ",
		"distinctSubquery":          " distinct ",
		"countDistinctNull":         "count(distinct ",
		"countDistinctIgnored":      "count(distinct ",
		"countDistinctNeighbors":    "count(distinct ",
		"countDistinctShared":       "count(distinct ",
		"countDistinctZeros":        "h * 0.0)",
		"countDistinctKeepSet":      " group by ",
		"countDistinctFirstGroup":   " group by ",
		"valueSetForgotten":         "count(distinct ",
		"windowCountAfterLimit":     " limit ",
		"windowCountRunning":        "count(*) over ()",
		"windowCountGroupRows":      " group by ",
		"windowPartitionLost":       "partition by ",
		"windowPartitionNull":       "partition by ",
		"windowRestartAlways":       "row_number()",
		"windowStatementOrder":      "row_number()",
		"windowOutputOrder":         "row_number()",
		"windowDescAscends":         "row_number()",
		"windowNullsLast":           "row_number()",
		"windowSecondShared":        "row_number()",
		"bodyWindowMerged":          " over (",
		"carriedLazy":               " over (",
		"groupRepeatedOnce":         " group by ",
		"carriedItemsLost":          " over (",
		"differenceUnsigned":        "(z * sg) - 0",
		"callsTaken":                " group by c",
		"callsRefused":              " group by c",
		"unionsJoined":              " union all ",
		"unionAllLast":              " union all ",
		"windowBodyScanned":         "row_number()",
		"bodyTurned":                " desc",
		"distinctShowsLast":         "(select distinct ",
		"groupZeroFirst":            " group by ",
		"distinctZeroFirst":         " distinct ",
		"unionZeroFirst":            " union ",
		"tiesZeroFirst":             " order by ",
		"limitZeroFirst":            " limit ",
		"limitZeroHeld":             " limit ",
		"numbersZeroFirst":          "row_number()",
		"groupTiesZeroFirst":        " group by ",
		"callOrderMixed":            "(case when ",
		"callOrderFreeInSubquery":   "(select ",
		"callOrderFreeInJoin":       "join parts as y",
		"callOrderFreeBesideWindow": "count(*) over ()",
		"callOrderFreeInHaving":     " having ",
		"callOrderFreeInOrder":      " group by g order by ",
		"longGroupsRefused":         " group by ",
		"longGroupsGiven":           " group by ",
		"carriedLate":               " over (",
		"carriedUnnamed":            " over (",
		"carriedTermsLost":          " over (",
		"carriedOnce":               " over (",
		"carriedErrorLost":          " over (",
		"carriedUnfiltered":         " over (",
		"carriedGroupFirst":         " group by ",
		"carriedGroupWritten":       " max(k), min(b)",
		"carriedGroupEvery":         " group by ",
		"carriedBeforeHaving":       " having ",
		"bodyRandomTwice":           "randomblob(b)",
		"bodyRandomWritten":         "randomblob(c + 1)",
		"bodyRandomOnce":            "randomblob(b)",
		"bodyNumberOnce":            "partition by ",
		"bodyTotalLimited":          " limit ",
		"returningOld":              "update ",
		"returningGone":             "delete ",
		"returningNothing":          " do nothing returning ",
		"returningUncharged":        "update spool_probe set g = g || 'y' returning g, g",
		"nameOnFirst":               " join ",
		"namePendingLost":           " is null",
		"nameAmbiguous":             " join ",
		"nameGroupAlias":            " group by ",
		"nameGroupRange":            " order by ",
		"nameOrderColumn":           " order by ",
		"nameFromZero":              " order by ",
		"nameTableColumns":          " order by ",
		"nameStarOne":               "*",
		"nameStarLast":              "*, ",
		"nameOneSpelling":           " group by ",
		"returningLikeEarly":        " escape ",
		"nameValuePosition":         " 2 as n, v, k, i from batches order by n",
		"bodyListByName":            "with /*",
		"unionKeeps":                " union select ",
		"unionWithinArms":           " union select ",
		"unionNulls":                " union select ",
		"unionAllDrops":             " union all select ",
		"unionLastNames":            " union ",
		"unionLimitPerArm":          " limit ",
		"unionOrderFirst":           " order by ",
		"bodyShadowIgnored":         "with /*",
		"likeCase":                  " like ",
		"likeFoldsAll":              " like ",
		"likeByte":                  " like ",
		"likePercentOne":            " like ",
		"likeEscapeIgnored":         " like ",
		"likeEscapeAny":             "ESCAPE expression must be a single character",
		"likeNullFalse":             " like ",
		"likeSwapped":               " like ",
		"likeNumber":                " like ",
		"likePrefix":                " like ",
		"nestedNameOutward":         " join ",
		"nestedNameArgument":        " join ",
		"nestedNamesLost":           " on r.k = q.g",
		"nestedColumnEnds":          "nope",
		"nestedScalarOrder":         " group by q.",
		"nestedBranchEarly":         " returning k, ",
		"nestedNotGoesOn":           " not exists (",
		"nestedSpellings":           " distinct ",
		"nestedOrderDropped":        "(select distinct ",
		"nestedAscending":           " desc",
		"returningNestedSwaps":      "(select ",
		"returningInsertSwaps":      "insert ",
		"joinWholeReal":             " join ",
		"subqueryBlobEmpty":         "(select ",
	}
	// witness matches the statement of the violations that count as a bug's own, where the text of
	// the violation says nothing of the statement that the bug breaks.
	update := regexp.MustCompile(`" ?update `)
	remove := regexp.MustCompile(`" ?delete `)
	// The violations of a bug that are its own beside the first of its list, with the statement that the bug needs, and each
	// with a seed that has it alone and passes without the bug.
	besides := map[string]*regexp.Regexp{
		// The row of the update is in the commit with the value that it had, as with seed 7245.
		"copySelf": regexp.MustCompile("update copying a column: it upserts the row .* for its key after the statements of the commit"),
		// The caller of an upsert that committed on its own read the proposed values, as with seed 1648.
		"returnProposed": regexp.MustCompile("(?i) conflict.*update.*returning.*, gives the rows of RETURNING"),
		// A condition of an inner join that only matches in a LEFT JOIN before it lets a row pass, as with seed 2585.
		"chainOnMatches": regexp.MustCompile(`(?i) left join .*[^t] join .*chain of joins in (sorted|delivered) order with rows too many: `),
	}
	witness := map[string]*regexp.Regexp{
		"uniqueSelfCollides": update, "uniqueKeyOrder": update,
		"uniqueAnyIsKey": regexp.MustCompile(` on conflict do nothing`), "uniqueBuildBlind": regexp.MustCompile(`unique index `),
		"foreignInsertBlind": regexp.MustCompile(`" ?insert `), "foreignChildBlind": update, "foreignParentBlind": update, "foreignDeleteBlind": remove,
		"foreignNullsNext": remove, "foreignOneLevel": remove, "foreignFirstChild": remove,
		"copyAcross": regexp.MustCompile(`the column .* of type \w+ for the column`), "maxByLength": regexp.MustCompile(`(?i)\bmax\b`),
		"likeNullFalse": regexp.MustCompile(` not like | is null`), "schemaOutside": regexp.MustCompile(` \(write\), which began at commit `),
		"orOuterLoop": regexp.MustCompile(` where .* or `), "pinInOr": regexp.MustCompile(` or `), "sequenceLeftFree": regexp.MustCompile(` left join `), "dropKept": regexp.MustCompile(`" ?select `), "joinedLimitLate": regexp.MustCompile(` limit `),
	}
	// aliasSort are the ends of the selects without GROUP BY whose rows a bug of the spool can change: by
	// the DESC of a term after the first, by a second term, or by the row that a LIMIT gives up.
	aliasSort := map[string]*regexp.Regexp{
		"spoolFirstDirection": regexp.MustCompile(` order by [^"]*, [^"]* desc\b[^"]*"`),
		"spoolFirstTerm":      regexp.MustCompile(` order by [^"]*, [^"]* limit \S+"`),
		"spoolEvictBest":      regexp.MustCompile(` order by [^"]* limit \S+"`),
	}
	number := regexp.MustCompile(`row_number\(\) over \(([^()]|\([^()]*\))*\)`)
	oneWindow := func(v string) bool {
		all := number.FindAllString(v, -1)
		// Each ? is a parameter of its own, so windows of one text with one are two.
		return !slices.ContainsFunc(all, func(w string) bool { return w != all[0] || len(all) > 1 && strings.Contains(w, "?") })
	}
	// byNumber reports whether the violation v is of a select in the order of a row_number, or of a position after
	// a *, which can be one.
	byNumber := func(v string) bool {
		_, v, _ = strings.Cut(v, `: "select `)
		quoted, err := strconv.QuotedPrefix(`"select ` + v)
		if err != nil {
			return false
		}
		src, err := strconv.Unquote(quoted)
		is.NotError(t, err)
		s, ok := stmtOf(src).(*stmt.Select)
		return ok && slices.ContainsFunc(s.OrderBy, func(c stmt.OrderColumn) bool {
			return c.Position != 0 || c.Result > 0 && s.Results[c.Result-1].Value.Expression.Window.Function == stmt.WindowRowNumber
		})
	}
	// shuffled are the bugs that change the rows of a select, but have other finds than those below. A seed of the first 1,000 shows
	// each of them by the rows of a select with ORDER BY random() alone.
	shuffled := []string{"addedEarly", "addedNull", "aggNoCopyWinner", "countArgCountsNull", "distinctShowsLast", "dropKept", "groupDropLast", "groupFailureEnds", "groupFoldText", "groupHavingNull", "groupLastKey", "groupNull", "groupSignedZero", "groupTrimBlob",
		"groupUnstable", "hexLower", "joinWholeReal", "maxDropLast", "openBound", "spoolReverseTies", "subqueryBlobEmpty", "sumPlain", "sumReverse", "unturnedBound"}
	// The rows of a random order are compared without a model that names the form of the select, so a bug that
	// changes the rows of one shows there too.
	for i, b := range bugs {
		if slices.Contains(shuffled, b.name) || slices.ContainsFunc(b.finds, func(f string) bool {
			return strings.Contains(f, " rows: the engine gives") || strings.Contains(f, " with rows too many: the engine gives")
		}) {
			bugs[i].finds = append(slices.Clip(b.finds), shuffledRows)
		}
		// The rows that a bug changes, or has in another order, tell which zeros meet, so it can show there too.
		bugs[i].finds = append(slices.Clip(bugs[i].finds), givenZero[0], givenZero[2], ", and no order of the rows shows two signs")
	}
	// controls are the workloads without a bug that also leave out what those of most bugs do.
	controls := map[*workload]*workload{}
	controlOf := func(w *workload, finds []string) *workload {
		if slices.Contains(finds, directed) || slices.Contains(finds, oneOrder) {
			return w
		}
		if controls[w] == nil {
			once := *w
			once.once = true
			controls[w] = &once
		}
		return controls[w]
	}

	var checks []simulationBug
	for _, b := range bugs {
		bug, _, _ := strings.Cut(b.name, " of ")
		scope := must[bug]
		form := regexp.MustCompile(forms[bug])
		tables := map[*stmttest.Profile]string{stmttest.Conditional: "goods|parts", stmttest.TextFns: "texts|words|marks", stmttest.JSON: "docs|tags"}[b.profile]
		if tables != "" {
			// A wrong default or a wrong write shows in a later read, or in the rows after a commit, whose
			// violation names the table and not the form. A wrong write that is not committed yet shows only
			// in a later read of its transaction.
			form = regexp.MustCompile(forms[bug] + `|of the (table|column) (filled|` + tables + `)\b|from filled\b|from (` + tables + `)\b.*, of the transaction \d+ \(write\)`)
		}
		if b.profile == stmttest.Keys {
			// The tables of the profile that have a key of several columns.
			form = regexp.MustCompile(`\b(lines|links)\b`)
		}
		if b.profile == stmttest.InLookups {
			// The tables of the profile, and for a bug of the order alone the IN itself.
			form = regexp.MustCompile(map[bool]string{true: `\b(lines|links|owners)\b`, false: ` in \(`}[bug == "pointsNull" || bug == "pointsLast" || bug == "pointsWrongColumn" || bug == "pointsTrusted"])
		}
		if b.profile == stmttest.Accesses {
			// The tables of the profile.
			form = regexp.MustCompile(`\b(lines|links|owners)\b`)
		}
		if b.profile == stmttest.AddColumns && bug != "staleSwap" {
			// A column that the profile adds, in a statement or in the columns of an answer, or a log that is wrong.
			form = regexp.MustCompile(`\b[nNrsb][123]\b|\bs (\\?"){1,2}3|the log is broken: | columns in their order`)
			if bug == "addedUnseen" {
				// The insert that has a value for the column, in the place of its name.
				form = regexp.MustCompile(form.String() + `| values were supplied, and in SQLite | values for the table `)
			}
		}
		if b.profile == stmttest.Schema {
			// A statement that reads sqlite_master, or the table whose rows a write chooses by it.
			form = regexp.MustCompile(`(?i)sqlite_master|\bnames\b`)
		}
		if b.profile == stmttest.UniqueOrder {
			form = regexp.MustCompile(`\b(people|rooms)\b`)
		}
		if b.profile == stmttest.LimitText {
			form = regexp.MustCompile(`\b(lines|stock)\b`)
		}
		if b.profile == stmttest.Unique {
			// The tables of the profile. An instance that a broken log stops names none.
			form = regexp.MustCompile(`\b(users|seats|others)\b|^no instance runs a write `)
		}
		if b.profile.OfForeignKeys() {
			// The tables of the profile. The violation of a commit names no statement.
			form = regexp.MustCompile(`\b(firms|units|staff|others|extras)\b|^the end of the transaction `)
		}
		if b.profile == stmttest.DropColumns {
			// The tables of the profile, or a log that is wrong.
			form = regexp.MustCompile(`(?i)\b(hub|parts|crates)\b|the log is broken: |^no instance runs a write |: change\.create_index\.columns\[`)
		}
		// The bugs of the order of groups show in the table of an insert too.
		grouped := b.profile != stmttest.BodyChain && (strings.HasPrefix(bug, "group") || b.profile == stmttest.Aggregates && strings.HasPrefix(bug, "spool"))
		// The probes of the spools that start in Go name no aggregate, and nor do the statements of two
		// bugs of ORDER BY. No group shows the order of its rows but by an error, which the profile crossed has.
		uncharged := strings.HasSuffix(bug, "Uncharged") || bug == "nameOrderColumn" || bug == "nameValuePosition" || bug == "spoolReverseTies"
		inScope := func(v string) bool {
			// Key-only SELECTs need not name an aggregate. Every accepted
			// symptom must identify the grouped statement that caused it.
			if bug == "groupHavingNull" && strings.Contains(v, "for subquery 1, and the rules [") {
				return strings.Contains(v, " group by ") && strings.Contains(v, " having max(g) >= 1 order by ")
			}
			// These bugs only raise a count over the same rows. A lower one needs a subquery whose
			// wrong count changed the rows that WHERE took.
			if (bug == "countDistinctNull" || bug == "countDistinctIgnored" || bug == "countDistinctNeighbors" || bug == "valueSetForgotten") &&
				strings.Contains(v, " with a lower count: ") {
				return strings.Contains(v, "(select count(distinct ")
			}
			if alias, ok := aliasSort[bug]; ok && !strings.HasPrefix(v, "budget probe ") {
				// The sort by an alias uses the same spool, and groups nothing. The rows of groups must be
				// those of the bug, which the last find does not say.
				if !strings.Contains(v, " group by ") {
					return alias.MatchString(v)
				}
				if !slices.ContainsFunc(b.finds[:len(b.finds)-1], func(f string) bool { return strings.Contains(v, f) }) {
					return false
				}
			}
			if bug == "spoolReverseTies" && strings.Contains(v, ": the engine gives the rows\n") {
				return strings.Contains(v, " returning ")
			}
			// The probes of an alias sort and of RETURNING group nothing.
			if (bug == "spoolReverseTies" || bug == "spoolEvictBest") && strings.HasPrefix(v, "budget probe ") {
				return true
			}
			if bug == "orBothSides" && strings.Contains(v, `the engine gives the error ""`) ||
				bug == "orErrorLost" && (strings.Contains(v, `SQLite the error ""`) || strings.Contains(v, `the rows of its condition the error ""`)) {
				// The first gives an error that no row has, and the second loses one, and not the other way round.
				return false
			}
			if bug == "windowSecondShared" && oneWindow(v) ||
				strings.HasPrefix(bug, "windowCount") && strings.Contains(v, " before its error: ") && !strings.Contains(v, "count(*) over ()") {
				return false
			}
			if strings.HasPrefix(bug, "window") && b.profile == stmttest.Windows && strings.Contains(v, "a select over ") {
				// The bugs of a count change what reads one, and those of a number what reads that.
				if form := map[bool]string{true: "count(*) over ()", false: "row_number()"}[strings.HasPrefix(bug, "windowCount")]; !strings.Contains(v, form) {
					return false
				}
			} else if b.profile == stmttest.Windows && strings.Contains(v, "window function over ") && !byNumber(v) {
				// Another number moves a row only where the rows come in the order of the number. A row that a spool gives twice
				// takes the place of another under a LIMIT.
				if strings.Contains(v, " with its rows in another order: ") || strings.Contains(v, " with other rows: ") && bug != "spoolSpillTwice" {
					return false
				}
				// Another error comes from terms that are not computed or in another order, which takes a second
				// window where the sort alone is wrong. These bugs only number the rows wrong.
				only := bug == "windowPartitionNull" || bug == "windowRestartAlways"
				one := (bug == "windowDescAscends" || bug == "windowNullsLast") && oneWindow(v)
				if strings.Contains(v, " with another error: ") && (only || one) {
					return false
				}
			}
			if strings.HasPrefix(bug, "like") && strings.Contains(v, otherRow) {
				// The violation of a commit names no statement.
				return true
			}
			if bug == "groupRankZero" && !strings.Contains(v, " order by count(*)") {
				return false
			}
			for find, cause := range causes[bug] {
				if strings.Contains(v, find) && !cause.MatchString(v) {
					return false
				}
			}
			return strings.Contains(v, scope) && form.MatchString(v) && (!grouped || strings.Contains(v, " group by ")) &&
				(bug != "groupLimitRejected" || strings.Contains(v, " limit "))
		}
		matches := func(v string) bool {
			if b.profile == stmttest.Aggregates {
				v = offset.ReplaceAllString(v, "(at offset N)")
			}
			return inScope(v) && slices.ContainsFunc(b.finds, func(f string) bool { return strings.Contains(v, f) })
		}

		// The violations that are the own ones of the bug: the first of its list, and those beside it.
		owns := slices.Clone(b.finds[:1])
		if slices.Contains([]*stmttest.Profile{stmttest.Or, stmttest.Like, stmttest.InSubquery, stmttest.CorrelatedSubqueries}, b.profile) && !strings.Contains(b.finds[0], " in another order: ") {
			// The fault of a condition loses, adds, or changes the same rows whether a sort makes their order or an
			// access delivers it. Only that another order comes depends on that. These seeds show the fault in delivered order
			// alone, and pass without the bug: 8056 of orNullEnds, 575 of likePrefix, 16031 of likeCase, 4611686018427395168 of
			// inKept, 4611686018427404167 of lateralNullExists, and 4611686018427418343 of lateralOutward.
			owns = append(owns, strings.Replace(b.finds[0], " in sorted order ", " in delivered order ", 1), strings.Replace(b.finds[0], " in delivered order ", " in sorted order ", 1))
		}
		own := func(v string) bool {
			if beside := besides[bug]; beside != nil && beside.MatchString(v) && inScope(v) {
				return true
			}
			return inScope(v) && slices.ContainsFunc(owns, func(f string) bool { return strings.Contains(v, f) }) && (witness[bug] == nil || witness[bug].MatchString(v))
		}
		checks = append(checks, simulationBug{b.name, b.replay, b.profile, controlOf(b.w, b.finds), b.finds, grouped, uncharged, matches, own})
	}
	return checks
}

// TestSimulation_plantedBugs runs each planted bug in its environment, on the seeds of its profile,
// until two seeds have found the bug by its own violation. Each detecting seed runs once per
// workload without any bug and must find nothing. With S4QL_ENGINE_SIM_SEEDS, it runs that many
// seeds of each bug's profile and logs how many find it. With S4QL_TEST_SHARD, it runs only the
// bugs of that shard. See [testshard]. With S4QL_BUG_PROFILES, names of profiles joined by commas, it runs only the bugs
// of these profiles.
//
// A seed that fails without the bug says nothing about it. The run of the bug leaves it out, unless
// there are many, and it is reported once and not for each bug. With S4QL_ENGINE_SIM_SEEDS, the
// control does that: a subtest for each profile and workload that bugs of the shard run on, which
// runs all of their seeds without a bug. The bugs of a profile and workload run in one shard, or in a
// few if there are many, so that they share the runs of the control, and a shard relies on no other. The test
// itself reports the seeds that its bugs left out and that no control reported: in a run without the
// control, for which every seed would take too long, or whose -run or -skip chooses subtests.
func TestSimulation_plantedBugs(t *testing.T) {
	limit := simSeeds(t, 100)
	night := os.Getenv("S4QL_ENGINE_SIM_SEEDS") != ""
	bugs := simulationBugs(t)
	clean := cleanRuns{simulate: simulate}
	all := make([]string, len(bugs))
	for i, b := range bugs {
		all[i] = b.name
	}
	costs, ok := testshard.CheckCosts(t, costsText, all, "race", "asan", "night")
	if !ok {
		return
	}
	profiles, err := stmttest.ProfilesNamed(os.Getenv("S4QL_BUG_PROFILES"))
	is.NotError(t, err)
	kept := bugs[:0]
	for _, b := range bugs {
		if slices.Contains(profiles, b.profile) {
			kept = append(kept, b)
		}
	}
	bugs = kept
	// cells are the workloads and profiles that the bugs run on, in the order of the bugs.
	type cell struct {
		w       *workload
		profile *stmttest.Profile
		replay  string
	}
	var cells []cell
	for _, b := range bugs {
		cells = append(cells, cell{b.w, b.profile, b.replay})
	}
	shard := testshard.Get(t)
	names := make([]string, len(bugs))
	for i, b := range bugs {
		names[i] = testshard.Name(t.Name(), b.name)
	}
	holds := make([]bool, len(bugs))
	if night {
		// Every shard that has a bug of a cell runs the control of the cell, which costs about as much as one bug, so the
		// bugs of a cell stay together where a shard has the time for them.
		_, shards := shard.Numbers()
		shares, seconds := nightShares(cells, costs.Of("night", names), shards)
		for i, held := range shard.HoldsByWeight(testshard.Weights(seconds)) {
			for _, bug := range shares[i] {
				holds[bug] = held
			}
		}
	} else {
		holds = shard.HoldsByCost(costs, testshard.Kind(), names)
		testshard.CheckNight(t, "../..", "simulation-engine", func(shards int) []float64 {
			_, seconds := nightShares(cells, costs.Of("night", names), shards)
			return seconds
		})
	}
	// leftOut are the seeds that bugs left out, as the control reports them, and reported those that a control has.
	var leftOut, reported sync.Map
	t.Cleanup(func() {
		leftOut.Range(func(failure, _ any) bool {
			if _, ok := reported.Load(failure); !ok {
				t.Error(failure)
			}
			return true
		})
	})
	controlled := map[cell]bool{}
	for i, c := range cells {
		if !night || !holds[i] || controlled[c] {
			continue
		}
		controlled[c] = true
		name := "control " + c.profile.Name + " " + c.replay
		if !c.w.once {
			name += " in both directions"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testshard.Seeds(t, limit, func(t *testing.T, k uint64) []string {
				return clean.violations(t, c.profile.Seed(k), c.w)
			})
			failures := clean.failures(t, c.w, c.replay, c.profile, limit)
			for _, failure := range failures {
				t.Error(failure)
				reported.Store(failure, nil)
			}
			t.Logf("%v of %v seeds of the profile %v fail without a bug", len(failures), limit, c.profile.Name)
		})
	}
	for i, b := range bugs {
		if !holds[i] {
			continue
		}
		// A bug that runs on another profile too has the name of that behind its own.
		bug, _, _ := strings.Cut(b.name, " of ")
		t.Run(b.name, func(t *testing.T) {
			// A simulation runs on one core.
			t.Parallel()
			w := *b.w
			w.bugs = []string{bug}
			control := cells[i].w
			grouped, uncharged, matches := b.grouped, b.uncharged, b.matches
			// own is the number of seeds that find the bug by its own violation.
			found, own, namedAgg, seeds := 0, 0, 0, uint64(0)
			odd, without := 0, 0
			// strange fails the test, and ends it after a few, so that one run shows more than the first, and a night's
			// run nearly all.
			most := 4
			if night {
				most = 20
			}
			strange := func(format string, args ...any) {
				t.Errorf(format, args...)
				if odd++; odd == most {
					t.FailNow()
				}
			}
			// A seed that finds something runs without the bug too, in the same process, so that what it finds is the bug's doing.
			type outcome struct {
				violations, clean []string
				panicked          bool
				err               error
			}
			run := func(t *testing.T, k uint64) outcome {
				t.Helper()
				s := simulate(t, b.profile.Seed(k), w)
				o := outcome{violations: s.violations(), panicked: s.panicked(), err: s.err}
				if len(o.violations) > 0 {
					o.clean = clean.violations(t, b.profile.Seed(k), control)
				}
				return o
			}
			// The seeds are judged in their order. Those of a night all run, and in CI most bugs need few of them.
			outcomeOf := testshard.Ahead(t, limit, run)
			if night {
				outcomes := testshard.Seeds(t, limit, run)
				outcomeOf = func(k uint64) outcome { return outcomes[k] }
			}
			for k := uint64(0); k < limit && (own < 2 || b.profile == stmttest.Aggregates && !uncharged && namedAgg < 2 || night); k++ {
				seed := b.profile.Seed(k)
				seeds++
				o := outcomeOf(k)
				if v := o.violations; len(v) > 0 {
					if b.profile == stmttest.Time || strings.HasPrefix(bug, "valuesTime") {
						for i := range v {
							v[i] += "\n" + shiftOf(v[i])
						}
					}
					if v := o.clean; len(v) > 0 {
						t.Logf("seed %v fails without the bug %v (see the control, or the end of the test), so it says nothing about the bug", seed, bug)
						if o.panicked {
							t.Logf("with the bug %v it panics: %v", bug, o.err)
						}
						leftOut.Store(cleanFailure(seed, v, b.replay, control.once), nil)
						if without++; without == most {
							t.Fatalf("%v seeds fail without the bug, too many to judge it", without)
						}
						continue
					}
					if o.panicked {
						// A panic is never what a bug is planted to cause, whatever else the seed finds.
						strange("seed %v panics with the bug %v on the workload %v: %v\nreplay it with: %v", seed, bug, b.replay, strings.Join(v, "\n"), replayCommand(seed, "-workload", b.replay, "-bug", bug, fmt.Sprint("-once=", w.once)))
						continue
					}
					if !slices.ContainsFunc(v, matches) {
						strange("seed %v finds the bug by another violation: %v\nreplay it with: %v", seed, v, replayCommand(seed, "-workload", b.replay, "-bug", bug, fmt.Sprint("-once=", w.once)))
						continue
					}
					if found == 0 {
						t.Logf("seed %v finds: %v", seed, v[0])
					}
					found++
					if slices.ContainsFunc(v, b.own) {
						own++
					}
					if slices.ContainsFunc(v, func(v string) bool {
						return matches(v) && (grouped && strings.Contains(v, " group by ") || !grouped && aggNameRe.MatchString(v))
					}) {
						namedAgg++
					}
				}
			}
			t.Logf("%v of %v seeds of the profile %v find the bug, %v of them by %q or another violation of its own", found, seeds, b.profile.Name, own, b.finds[0])
			is.True(t, own >= 2, fmt.Sprintf("the bug is found by %q or another violation of its own too rarely, with %v seeds left out that fail without it", b.finds[0], without))
			if b.profile == stmttest.Aggregates && !uncharged {
				what := "an aggregate"
				if grouped {
					what = "the grouping"
				}
				t.Logf("%v detections name %s", namedAgg, what)
				is.True(t, namedAgg >= 2, fmt.Sprintf("the bug is found by fewer than two detections naming %s (%v)", what, namedAgg))
			}
		})
	}
}

// The statement in a violation may be quoted, with escaped whitespace and quotes.
var aggNameRe = regexp.MustCompile(`(?i)(?:\b|"|\\[nrtf])(?:count|min|max|sum|avg)(?:\\?")?(?:\s|\\[nrtf]|/\*[^*]*\*/|--[^\n\\]*(?:\n|\\n))*\(`)

func TestAggregateName(t *testing.T) {
	for _, text := range []string{`select\nsum(i)`, `select \"aVg\"/* c */\t(i)`, "select MAX -- c\n(i)"} {
		is.True(t, aggNameRe.MatchString(text), text)
	}
	is.True(t, !aggNameRe.MatchString("select checksum(i)"))
}

func TestRun_listed(t *testing.T) {
	t.Run("should check an aggregate scalar even when RETURNING is closed unread", func(t *testing.T) {
		o := newOracle(t)
		defer o.close()
		is.Equal(t, "", o.run(t, "create table t (k int primary key) strict, without rowid").err)
		is.Equal(t, "", o.run(t, "insert into t values (1)").err)
		i := newMemoryInstance(t)
		defer i.close()
		r := &run{t: t, engines: map[string]*engine.Engine{"n/0": i.e}, events: map[string]int{}}
		a := &attempt{node: "n", src: "delete from t where k = (select sum(k) from t) returning k",
			query: true, write: true, partial: true, state: succeeded, subqueries: values([]any{int64(2)})}
		s, err := stmt.Check(a.src)
		is.NotError(t, err)
		why := r.listed(o, a, s, false)
		is.True(t, strings.Contains(why, "the engine computes 2 for subquery 1, and the rules [1]"), why)
		a.subqueries = values([]any{int64(1)})
		is.Equal(t, "", r.listed(o, a, s, false))
	})

	t.Run("should take the refusal of a term of ORDER BY that names a column of a * again, and of no other", func(t *testing.T) {
		o := newOracle(t)
		defer o.close()
		is.Equal(t, "", o.run(t, "create table t (k int primary key) strict, without rowid").err)
		i := newMemoryInstance(t)
		defer i.close()
		r := &run{t: t, engines: map[string]*engine.Engine{"n/0": i.e}, events: map[string]int{}}
		refused := answer{err: "not supported", message: "s4ql: not supported: column named twice in ORDER BY (at offset %v)"}
		for src, want := range map[string]bool{"select k as n, *, 2.0 + 0 as k from t order by n desc, k": true, "select k as n, *, 2.0 + 0 as m from t order by n desc, m": false} {
			s, err := stmt.Check(src)
			is.NotError(t, err)
			a := &attempt{node: "n", src: src, query: true, state: skipped, answer: refused}
			a.answer.message = fmt.Sprintf(refused.message, len(src)-1)
			is.Equal(t, want, r.listed(o, a, s, false) == "", src)
		}
	})
}

func TestDueRefusal(t *testing.T) {
	o := newOracle(t)
	defer o.close()
	is.Equal(t, "", o.run(t, "create table t (k int primary key, m int not null, s text) strict, without rowid").err)

	tests := []struct {
		name     string
		src      string
		args     []any
		ans      answer
		readOnly bool
		want     string
	}{
		{
			name: "should report a due type refusal on an update that failed with NOT NULL",
			src:  "update t set m = null, s = 1",
			ans:  answer{err: "19/1299: NOT NULL constraint failed: t.m"},
			want: "and the rule for the type of a value",
		},
		{
			name: "should allow NOT NULL before type check on a plain insert",
			src:  "insert into t (k, m, s) values (1, null, 1)",
			ans:  answer{err: "19/1299: NOT NULL constraint failed: t.m"},
		},
		{
			name: "should report a due type refusal on an unchanged update",
			src:  "update t set s = 1 where k = 99",
			want: "and the rule for the type of a value",
		},
		{
			name: "should report a due type refusal on a select",
			src:  "select k from t where s = 1",
			ans:  answer{columns: "k"},
			want: "and the rule for the type of a value",
		},
		{
			name:     "should allow readonly before type check on an insert in a read-only transaction",
			src:      "insert into t (k, m, s) values (1, 1, 1)",
			ans:      answer{err: "8/8: attempt to write a readonly database"},
			readOnly: true,
		},
		{
			name:     "should allow readonly before type check on update SET in a read-only transaction",
			src:      "update t set s = 1 where k = 1",
			ans:      answer{err: "8/8: attempt to write a readonly database"},
			readOnly: true,
		},
		{
			name:     "should allow readonly before arithmetic SET check in a read-only transaction",
			src:      "update t set s = k + 1 where k = 1",
			ans:      answer{err: "8/8: attempt to write a readonly database"},
			readOnly: true,
		},
		{
			name:     "should report a due WHERE type refusal on an update in a read-only transaction",
			src:      "update t set m = 1 where s = 1",
			ans:      answer{err: "8/8: attempt to write a readonly database"},
			readOnly: true,
			want:     "and the rule for the type of a value",
		},
		{
			name:     "should report a due WHERE arithmetic refusal on an update in a read-only transaction",
			src:      "update t set m = 1 where s = k + 1",
			ans:      answer{err: "8/8: attempt to write a readonly database"},
			readOnly: true,
			want:     "the rules of the types of arithmetic refuse it",
		},
		{
			name: "should report a due arithmetic refusal on an update that failed with NOT NULL",
			src:  "update t set m = null, s = k + 1",
			ans:  answer{err: "19/1299: NOT NULL constraint failed: t.m"},
			want: "the rules of the types of arithmetic refuse it",
		},
		{
			name: "should report a due wide-subquery refusal on an update with arithmetic",
			src:  "update t set m = k + 1 where k = (select * from t) and m = (select * from t)",
			ans:  answer{err: "1/1: sub-select returns 3 columns - expected 1"},
			want: "and the rule for the type of a value",
		},
		{
			name: "should allow an unprepared arithmetic statement for a missing table",
			src:  "update missing set m = k + 1",
			ans:  answer{err: "1/1: no such table: missing"},
		},
		{
			name: "should allow a statement with fewer arguments than parameters",
			src:  "select k from t where k = ? + 1",
		},
		{
			name: "should allow a valid arithmetic update",
			src:  "update t set m = k + ? where k = 1",
			args: []any{int64(1)},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			r := &run{t: t, events: map[string]int{}}
			a := &attempt{src: test.src, args: values(test.args), answer: test.ans}
			got := r.dueRefusal(o, a, test.readOnly)
			if test.want == "" {
				is.Equal(t, "", got)
				return
			}
			is.True(t, strings.Contains(got, test.want), got)
		})
	}
}

func TestRun_upsert(t *testing.T) {
	o := newOracle(t)
	defer o.close()
	is.Equal(t, "", o.run(t, "create table t (k int primary key, m int not null, s text) strict, without rowid").err)
	is.Equal(t, "", o.run(t, "insert into t (k, m, s) values (1, 1, 'a')").err)
	notSupported := func(message string) answer { return answer{err: "not supported", message: message} }

	tests := []struct {
		name     string
		src      string
		ans      answer
		readOnly bool
		want     string
	}{
		{
			name: "should take an upsert that succeeded where the rules refuse nothing",
			src:  "insert into t (k, m) values (1, 2) on conflict (k) do update set m = excluded.m + 1",
		},
		{
			name: "should report an upsert that succeeded where the rules refuse DO UPDATE",
			src:  "insert into t (k, m) values (1, 2) on conflict (k) do update set s = 1",
			want: "the rules refuse it first with one of",
		},
		{
			name: "should report an upsert that succeeded without a conflict where a part without a column fails before the insert",
			src:  "insert into t (k, m) values (5, 1) on conflict (k) do update set m = m + (9223372036854775807 + 1)",
			want: "by the rules of order the first failure is",
		},
		{
			name: "should report a refusal of an upsert that is none of the rules'",
			src:  "insert into t (k, m) values (1, 2) on conflict (k) do nothing",
			ans:  notSupported("s4ql: not supported: something else"),
			want: "and the rules",
		},
		{
			name: "should report a refusal of an upsert that SQLite does not prepare, whose error comes first",
			src:  "insert into missing (k) values (1) on conflict (k) do update set s = 1",
			ans:  notSupported("s4ql: not supported: an integer literal for the column missing.s of type TEXT"),
			want: "and SQLite gives",
		},
		{
			name:     "should report an upsert that succeeded in a read-only transaction",
			src:      "insert into t (k, m) values (1, 2) on conflict (k) do nothing",
			readOnly: true,
			want:     "succeeds in a read-only transaction",
		},
		{
			name:     "should take SQLite's error of a read-only transaction",
			src:      "insert into t (k, m) values (1, 2) on conflict (k) do update set s = 1",
			ans:      answer{err: "8/8: attempt to write a readonly database"},
			readOnly: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			r := &run{t: t, events: map[string]int{}}
			s, err := stmt.Check(test.src)
			is.NotError(t, err)
			got := r.upsert(o, &attempt{src: test.src, answer: test.ans}, s.(*stmt.Insert), test.readOnly)
			if test.want == "" {
				is.Equal(t, "", got)
				return
			}
			is.True(t, strings.Contains(got, test.want), got)
		})
	}
}

func TestRun_runWrite(t *testing.T) {
	t.Run("should change the rows of a unique update in the order of its own access, whatever statement was judged before", func(t *testing.T) {
		q, err := stmttest.NewSequence(stmttest.Unique.Seed(0))
		is.NotError(t, err)
		o := newOracle(t)
		defer o.close()
		for _, src := range []string{
			"create table t (k int primary key, a int unique, n int, c text) strict, without rowid",
			"create index t_n on t (n desc)",
			"create unique index t_y on t (n, c)",
			"insert into t values (31, 41, 8, null), (32, 42, 7, null)",
		} {
			is.Equal(t, "", o.run(t, src).err)
		}
		// With the names of this text, t_y would hold every column that the update names, and its order ends without an error.
		o.judged = "select c from t"
		r := &run{t: t, q: q, events: map[string]int{}}

		got := r.runWrite(t.Context(), o, "update t set a = a + 1 where n > 6", nil, false, false)
		is.Equal(t, "19/2067: UNIQUE constraint failed: t.a", got.err)
	})
}

func TestRun_countTurns(t *testing.T) {
	r := &run{}
	add := func(node, src string) *attempt {
		a := &attempt{node: node, src: src, state: succeeded}
		r.order = append(r.order, a)
		return a
	}
	create := "create table relay (k int primary key, v int) strict, without rowid"
	insert := "insert into relay (k) values (1)"
	add("a", create)
	add("a", insert)
	add("a", "drop table relay")
	add("a", create)
	add("b", insert)
	add("b", "insert into relay (k) values (2)")
	add("b", "create index relay_v on relay (v)")
	add("b", "drop table relay")
	add("a", create)
	read := add("a", "select * from relay where v >= 0 order by v, k")
	read.access, read.index = "index", "relay_v"
	add("b", insert).tx = &txRecord{end: "not committed"}
	counts := map[string]int{}
	r.countTurns([]logCommit{{}, {notes: []string{"unknown"}}}, counts)
	is.Equal(t, 0, len(counts))
	add("b", insert)
	r.countTurns(nil, counts)
	is.Equal(t, 1, counts["turns: insert after the other instance recreated the table"])
}

func TestSchemaSpelling(t *testing.T) {
	a := answer{columns: "Temp TEXT", rows: []string{"A"}}
	b := answer{columns: "TEMP TEXT", rows: []string{"A"}}
	is.True(t, returningSpelling(a, b))
	b.rows[0] = "a"
	is.True(t, !returningSpelling(a, b))
	b.rows[0] = "A"
	b.columns = "other TEXT"
	is.True(t, !returningSpelling(a, b))
	a.columns = "Temp INTEGER, k INT"
	b.columns = "TEMP INT, k INTEGER"
	is.True(t, returningSpelling(a, b))
	b.columns = "TEMP REAL, k INTEGER"
	is.True(t, !returningSpelling(a, b))
	const unique = "19/1555: UNIQUE constraint failed: "
	is.True(t, uniqueSpelling(unique+"a.B", unique+"A.b"))
	is.True(t, !uniqueSpelling(unique+"a.B", unique+"A.c"))
	is.True(t, !uniqueSpelling("other", "OTHER"))
}
