package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/core/coretest"
	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/host"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
	"maragu.dev/s4ql/internal/store"
)

// instance of the database under the prefix "db" of a store, with one connection of an engine on its own cache.
type instance struct {
	d    *core.DB
	c    *engine.Conn
	path string
	// inTx is whether a transaction is open on the connection.
	inTx bool
	// patient is whether a statement that fails for want of the lease waits for it, for an instance whose lease is
	// so short that a slow machine can run out of it. Such a statement did nothing, and is not run again.
	patient bool
	// evidence is called before the instance fails the test, if it is not nil: what it met may come from a snapshot that
	// differs from the log.
	evidence func()
}

// fatal fails the test for what the instance met.
func (i *instance) fatal(t testing.TB, format string, args ...any) {
	t.Helper()
	if i.evidence != nil {
		i.evidence()
	}
	t.Fatalf(format, args...)
}

// open an instance on the cache in the directory dir, without waiting until it serves. Its engine draws its random
// numbers from seed, and its clock stands still, so that two instances give one answer to one statement.
func open(t testing.TB, h host.Host, s store.Store, dir string, seed uint64, o core.Options) *instance {
	t.Helper()
	i := &instance{path: filepath.Join(dir, "cache.db")}
	d, err := core.Open(t.Context(), h, s, i.path, "db", o)
	is.NotError(t, err)
	i.d = d
	// For a test that fails, before its database is deleted: a close of a closed instance does nothing.
	t.Cleanup(func() { _ = d.Close(context.Background()) })
	i.c = engine.New(d, &fixed{Host: h, r: rand.New(rand.NewPCG(seed, 0))}, engine.Options{}).Conn()
	return i
}

// wait until the instance serves.
func (i *instance) wait(t testing.TB) {
	t.Helper()
	i.judge(t, "the open", i.d.Wait(t.Context()))
}

func (i *instance) close(t testing.TB) {
	t.Helper()
	is.NotError(t, errors.Join(i.c.Close(t.Context()), i.d.Close(t.Context())))
}

// fixed is a host whose wall clock stands still and whose random numbers are those of r.
type fixed struct {
	host.Host
	mu sync.Mutex
	r  *rand.Rand
}

func (f *fixed) Wall() time.Time {
	return time.Date(2027, 1, 2, 3, 4, 5, 678_000_000, time.UTC)
}

func (f *fixed) Uint64() uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.r.Uint64()
}

func (f *fixed) Random(p []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range p {
		p[i] = byte(f.r.Uint32())
	}
}

// answer of the instance to a statement: its rows and its result, or its error. It fails the test for an error that is
// no answer, such as one of the cache.
func (i *instance) answer(t testing.TB, src string, args ...*s4qlpb.Value) string {
	t.Helper()
	var b strings.Builder
	rows, err := i.c.Query(t.Context(), src, args...)
	if err == nil {
		for _, c := range rows.Columns() {
			fmt.Fprintf(&b, "%v %v|", c.Name, c.DeclType)
		}
		for row, rowErr := range rows.All() {
			if err = rowErr; err != nil {
				break
			}
			b.WriteString("\n")
			for _, v := range row {
				// An integer and a real can have one text.
				fmt.Fprintf(&b, "%v %v|", v.WhichKind(), text(v))
			}
		}
	}
	if rows != nil {
		fmt.Fprintf(&b, "\n%+v", rows.Result())
	}
	i.judge(t, src, err)
	return fmt.Sprintf("%v\n%T: %v", b.String(), err, err)
}

// judge fails the test for an error of src that is no answer of the engine, and waits for the lease if that is missing
// and the instance is patient.
func (i *instance) judge(t testing.TB, src string, err error) {
	t.Helper()
	if i.patient && errors.Is(err, core.ErrNoLease) {
		if i.inTx {
			_ = i.c.Rollback(t.Context())
			i.inTx = false
		}
		i.wait(t)
		return
	}
	for _, fault := range []error{engine.ErrInternal, core.ErrStopped, core.ErrLocal, core.ErrNoLease, core.ErrTooLarge, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, fault) {
			i.fatal(t, "%.300q: %v", src, err)
		}
	}
}

// transaction begins, commits, or rolls back a transaction of the instance.
func (i *instance) transaction(t testing.TB, what string) string {
	t.Helper()
	var err error
	switch {
	case what == "begin":
		err = i.c.Begin(t.Context())
		i.inTx = err == nil
	case !i.inTx:
		// A patient instance has rolled it back.
		return "none"
	case what == "commit":
		err = i.c.Commit(t.Context())
		i.inTx = false
	default:
		err = i.c.Rollback(t.Context())
		i.inTx = false
	}
	i.judge(t, what, err)
	return fmt.Sprint(err)
}

// state is what an instance holds: its position, and the head of its snapshot, which has the schema and the checksums
// of the rows.
type state struct {
	position format.Name
	head     *s4qlpb.Snapshot
}

func (i *instance) state(ctx context.Context) (_ state, err error) {
	rd, err := i.d.Reader(ctx)
	if err != nil {
		return state{}, err
	}
	defer func() { err = errors.Join(err, rd.Close(ctx)) }()
	r, err := rd.Read(ctx)
	if err != nil {
		return state{}, err
	}
	defer func() { err = errors.Join(err, r.Close(ctx)) }()
	// The head is handed over last.
	var head []byte
	if _, err := coretest.WriteSnapshot(ctx, r, 1<<20, func(_ format.Name, _ int64, body io.Reader) (err error) {
		head, err = io.ReadAll(body)
		return err
	}); err != nil {
		return state{}, err
	}
	s := state{position: r.Position(), head: &s4qlpb.Snapshot{}}
	return s, proto.Unmarshal(head, s.head)
}

// sameTables reports whether the two states have the same tables, in the same order, with the same rows and indexes.
func (s state) sameTables(other state) bool {
	return proto.Equal(s4qlpb.Snapshot_builder{Tables: s.head.GetTables()}.Build(), s4qlpb.Snapshot_builder{Tables: other.head.GetTables()}.Build())
}

// workload writes statements of every kind that change a database, each a commit of its own or a part of one, from a
// seed alone. It has two parts that take turns:
//
//   - The sequences of the generator [stmttest.Sequence], of the profiles that write. They
//     hold every form of a schema and of a write that s4ql supports, on tables of a few rows. After each sequence, its
//     tables are dropped or get a name of their own, so that the next one finds the names free and the
//     database keeps tables of every form.
//   - Tables of its own, of which bodies gets most of the bytes, and a table that lives from its creation to its drop
//     through each ALTER TABLE: see [workload.own].
type workload struct {
	seed uint64
	r    *rand.Rand
	// bytes is about how many bytes an insert into bodies has.
	bytes int
	// on are the instances, which all get every statement, and must give the same answers.
	on []*instance
	// after runs after each call, outside a transaction or not.
	after func()
	// answers counts the statements that had an answer, and changed the rows that the workload's own ones changed, by
	// their first word.
	answers int
	changed map[string]int64
	// differs is the first answer that is not the same on every instance, as an error that wraps [errDiffers].
	differs error
	// steps is how many calls of [workload.own] there were.
	steps int
}

func newWorkload(seed uint64, bytes int, on ...*instance) *workload {
	return &workload{seed: seed, r: rand.New(rand.NewPCG(seed, 1)), bytes: bytes, on: on, after: func() {}, changed: map[string]int64{}}
}

// both gives the answer of every instance to f, which must be one.
func (w *workload) both(t testing.TB, what string, f func(i *instance) string) string {
	t.Helper()
	w.answers++
	first := f(w.on[0])
	for _, i := range w.on[1:] {
		if other := f(i); other != first && w.differs == nil {
			w.differs = fmt.Errorf("%w: %.2000q gives\n%.2000v\non the instance from the snapshot, and on the one by the log\n%.2000v", errDiffers, what, first, other)
		}
	}
	return first
}

// run a statement on every instance, and give its answer.
func (w *workload) run(t testing.TB, src string, args ...*s4qlpb.Value) string {
	t.Helper()
	a := w.both(t, src, func(i *instance) string { return i.answer(t, src, args...) })
	w.after()
	return a
}

// must run a statement that no instance refuses.
func (w *workload) must(t testing.TB, src string, args ...*s4qlpb.Value) {
	t.Helper()
	a := w.run(t, src, args...)
	var n int64
	if _, result, ok := strings.Cut(a, "{Changes:"); ok {
		_, _ = fmt.Sscan(result, &n)
	}
	w.changed[strings.Fields(src)[0]] += n
	if !strings.HasSuffix(a, "\n<nil>: <nil>") && !w.on[0].patient {
		w.on[0].fatal(t, "%.300q: %.1000v", src, a)
	}
}

func (w *workload) transaction(t testing.TB, what string) {
	t.Helper()
	w.both(t, what, func(i *instance) string { return i.transaction(t, what) })
	w.after()
}

// until runs the workload until done, which it asks outside a transaction, or until two answers differ.
func (w *workload) until(t testing.TB, done func() bool) {
	t.Helper()
	w.create(t)
	// The profiles whose statements mostly write.
	writing := []*stmttest.Profile{
		stmttest.Snapshots, stmttest.ForeignKeys, stmttest.AddColumns, stmttest.AlterRename, stmttest.DropColumns, stmttest.Unique, stmttest.Indexes,
		stmttest.Computed, stmttest.Changes, stmttest.KeyUpdates, stmttest.Upserts, stmttest.Several, stmttest.Inserts, stmttest.Returning,
		stmttest.ReturningExprs, stmttest.ValuesExprs, stmttest.InsertSelect, stmttest.Exists, stmttest.Defaults, stmttest.Keys, stmttest.Tables,
		stmttest.InsertOrder, stmttest.Transactions, stmttest.Mixed, stmttest.JSON, stmttest.Schema,
	}
	// A run that never comes to its end, as when no snapshot can be written, fails.
	for k := range uint64(300) {
		q, err := stmttest.NewSequence(writing[(w.seed+k)%uint64(len(writing))].Seed(w.seed<<20 + k))
		is.NotError(t, err)
		for n := range 30 {
			if w.differs != nil || done() {
				return
			}
			if n%4 == 3 {
				w.own(t)
				continue
			}
			calls := 1
			if w.r.IntN(5) == 0 {
				calls = 2 + w.r.IntN(4)
				w.transaction(t, "begin")
			}
			for range calls {
				c := q.Next()
				if c.Statements > 0 && !c.Query {
					w.both(t, c.Src, func(i *instance) string { return i.several(t, c.Src, valuesOf(c.Args)) })
					w.after()
					continue
				}
				w.run(t, c.Src, valuesOf(c.Args)...)
			}
			if calls > 1 {
				w.transaction(t, map[bool]string{true: "commit", false: "rollback"}[w.r.IntN(4) > 0])
			}
		}
		w.leave(t, k)
	}
	w.on[0].fatal(t, "the workload did not come to what it waits for, such as a snapshot")
}

// several runs a text of several statements.
func (i *instance) several(t testing.TB, src string, args []*s4qlpb.Value) string {
	t.Helper()
	res, err := i.c.ExecAll(t.Context(), src, args...)
	i.judge(t, src, err)
	return fmt.Sprintf("%+v\n%T: %v", res, err, err)
}

// names of the tables of the database that are not the workload's own.
func (w *workload) names(t testing.TB) (kept, left []string) {
	t.Helper()
	a := w.run(t, `select name from sqlite_master where type = 'table' order by name`)
	for line := range strings.Lines(a) {
		_, name, ok := strings.Cut(strings.TrimSpace(line), ` "`)
		if name = strings.TrimSuffix(name, `"|`); !ok || strings.HasPrefix(name, "own_") {
			continue
		}
		if strings.HasPrefix(name, "kept_") {
			kept = append(kept, name)
		} else {
			left = append(left, name)
		}
	}
	return kept, left
}

// leave the tables of a sequence to the database under other names, and drop some of them and of those that are there.
func (w *workload) leave(t testing.TB, k uint64) {
	t.Helper()
	kept, left := w.names(t)
	quoted := func(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }
	for n, name := range left {
		// A table that another one references may have to stay.
		if w.r.IntN(3) == 0 {
			w.run(t, `drop table `+quoted(name))
			continue
		}
		w.run(t, `alter table `+quoted(name)+` rename to kept_`+fmt.Sprintf("%v_%v_%v", w.seed, k, n))
	}
	for _, name := range kept {
		switch w.r.IntN(12) {
		case 0, 1:
			w.run(t, `drop table `+name)
		case 2:
			w.run(t, `delete from `+name)
		case 3:
			w.run(t, `alter table `+name+` add column later_`+fmt.Sprint(w.seed, "_", k)+` text default 'later'`)
		}
	}
}

// create the workload's own tables, unless they are there.
func (w *workload) create(t testing.TB) {
	t.Helper()
	for _, src := range []string{
		`create table if not exists own_users (id integer primary key, email text not null, balance real, level int default 1, note text, unique (email)) strict, without rowid`,
		`create index if not exists own_users_level on own_users (level, email desc)`,
		`create table if not exists own_bodies (id integer, user integer not null references own_users (id) on delete cascade on update cascade, title text, body blob not null, score real, tag int, primary key (id)) strict, without rowid`,
		`create index if not exists own_bodies_user on own_bodies (user, id)`,
		`create unique index if not exists own_bodies_title on own_bodies (title)`,
		`create table if not exists own_tags (tag text, body integer references own_bodies (id) on delete cascade, weight real default 0.5, primary key (body, tag)) strict, without rowid`,
	} {
		w.must(t, src)
	}
}

// own is one statement on the workload's own tables. Bodies come in the order of their keys, and most changes are of the
// last ones, so that the first parts of a snapshot of a large table stay as they are, and one change in eight is of any.
func (w *workload) own(t testing.TB) {
	t.Helper()
	step := w.steps
	w.steps++
	// The keys of two workloads differ.
	first := int64(w.seed) << 32
	id := first + int64(step)*100
	around := id - int64(w.r.IntN(600))
	if w.r.IntN(8) == 0 {
		around = first + int64(w.r.IntN(step*100+1))
	}
	cycle := fmt.Sprint("own_cycle_", w.seed, "_", step/24)
	switch step % 24 {
	case 0:
		w.must(t, `create table `+cycle+` (a text, b int not null, c real, d blob, e integer references own_users (id) on delete set null, primary key (b, a), unique (c, d)) strict, without rowid`)
	case 2:
		w.must(t, `insert into `+cycle+` (a, b, c, d) values ('', -9223372036854775808, 1.7976931348623157e308, x''), ('a', 9223372036854775807, 5e-324, null), ('å€😀', 0, null, x'00')`)
	case 4:
		w.must(t, `create index `+cycle+`_i on `+cycle+` (e, b desc)`)
	case 6:
		w.must(t, `alter table `+cycle+` add column f text default 'a default'`)
	case 8:
		w.must(t, `alter table `+cycle+` rename column f to g`)
	case 10:
		w.must(t, `update `+cycle+` set g = null, d = null where b = 0`)
	case 12:
		w.must(t, `alter table `+cycle+` drop column g`)
	case 14:
		w.must(t, `drop index `+cycle+`_i`)
	case 16:
		w.must(t, `alter table `+cycle+` rename to `+cycle+`_renamed`)
	case 22:
		w.must(t, `drop table `+cycle+`_renamed`)
	case 1, 9, 17:
		w.must(t, `insert into own_users (id, email, balance, level, note) values (?, ?, ?, ?, ?)`,
			integer(id), textOf(fmt.Sprint("user-", id, "@example.com")), realOrNull(w.r), integer(int64(w.r.IntN(5))), textOf(strings.Repeat("n", w.r.IntN(40))))
	case 11:
		w.must(t, `update own_bodies set score = ?, body = ? where id > ? and id < ?`, realOrNull(w.r), w.blob(w.r.IntN(200)), integer(around-50), integer(around+50))
	case 13:
		w.must(t, `delete from own_bodies where id > ? and id < ?`, integer(around-20), integer(around+20))
	case 15:
		// The key moves, and the bodies of the user with it.
		w.must(t, `update own_users set id = id + 1, level = null where id = (select user from own_bodies where id >= ? order by id limit 1)`, integer(around))
	case 19:
		w.must(t, `delete from own_users where id = (select user from own_bodies where id >= ? order by id limit 1)`, integer(around))
	case 21:
		w.must(t, `insert into own_tags (tag, body) select 'tag', id from own_bodies where id > ? on conflict do nothing`, integer(id-1000))
	case 20:
		// A value of more than a part of 16 KiB when an insert has 4 KiB, and of more than a batch of rows when it has 512.
		w.must(t, `update own_bodies set body = ? where id = (select id from own_bodies where id <= ? order by id desc limit 1)`, w.blob(5*w.bytes), integer(around))
	default:
		w.bodies(t, id)
	}
}

// bodies inserts rows of several sizes, with about w.bytes of them, from the key id on.
func (w *workload) bodies(t testing.TB, id int64) {
	t.Helper()
	w.must(t, `insert into own_users (id, email) values (?, ?)`, integer(id), textOf(fmt.Sprint("writer-", id, "@example.com")))
	var places []string
	var args []*s4qlpb.Value
	for n, left := int64(0), w.bytes; n < 90 && (left > 0 || n < 5); n++ {
		size := min(left, 1+w.r.IntN(w.bytes))
		switch n {
		case 0:
			size = 0
		case 1:
			// The value of this row fills half of the statement.
			size = w.bytes / 2
		}
		left -= size
		title := s4qlpb.Value_builder{Null: &s4qlpb.Null{}}.Build()
		if n%3 > 0 {
			title = textOf(fmt.Sprint("title ", id+n))
		}
		places = append(places, "(?, ?, ?, ?, ?, ?)")
		args = append(args, integer(id+n), integer(id), title, w.blob(max(size, 0)), realOrNull(w.r), integer(int64(w.r.IntN(10))))
	}
	w.must(t, `insert into own_bodies (id, user, title, body, score, tag) values `+strings.Join(places, ", "), args...)
}

func integer(n int64) *s4qlpb.Value {
	return s4qlpb.Value_builder{Integer: new(n)}.Build()
}

func textOf(s string) *s4qlpb.Value {
	return s4qlpb.Value_builder{Text: new(s)}.Build()
}

func realOrNull(r *rand.Rand) *s4qlpb.Value {
	if r.IntN(4) == 0 {
		return s4qlpb.Value_builder{Null: &s4qlpb.Null{}}.Build()
	}
	return s4qlpb.Value_builder{Real: new(float64(r.IntN(1000)) / 8)}.Build()
}

// blob of n random bytes.
func (w *workload) blob(n int) *s4qlpb.Value {
	b := make([]byte, n)
	for i := 0; i < n; i += 8 {
		u := w.r.Uint64()
		for j := i; j < min(i+8, n); j++ {
			b[j] = byte(u >> (8 * (j - i)))
		}
	}
	return s4qlpb.Value_builder{Blob: b}.Build()
}

// valuesOf the arguments of a call of a sequence for the engine. One that the engine has no value for is a value of no
// kind, which it refuses.
func valuesOf(args []any) []*s4qlpb.Value {
	var vs []*s4qlpb.Value
	for _, a := range args {
		if n, ok := stmttest.Integers([]any{a}); ok {
			vs = append(vs, integer(n[0]))
			continue
		}
		var b s4qlpb.Value_builder
		switch a := a.(type) {
		case string:
			b.Text = new(a)
		case float64:
			b.Real = new(a)
		case []byte:
			b.Blob = a
		case nil:
			b.Null = &s4qlpb.Null{}
		}
		vs = append(vs, b.Build())
	}
	return vs
}
