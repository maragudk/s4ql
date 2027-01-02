package engine

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/expr"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt"
)

func newRenamedNames() *renamedNames {
	return &renamedNames{tables: map[string]string{}, columns: map[string]bool{}}
}

// Plant the bug with the given name in o, which is a field of [bugs]. It panics for a name that is
// none.
func (o *Options) Plant(name string) {
	set, ok := plantable[name]
	if !ok {
		panic("engine: no planted bug is named " + name)
	}
	set(&o.bugs)
}

// TextsRead is the number of texts that the engine has read, and not found among those that it keeps.
func (e *Engine) TextsRead() uint64 {
	e.texts.mu.Lock()
	defer e.texts.mu.Unlock()
	return e.texts.read
}

// TextsKept is the number of texts that the engine keeps, and that of their bytes.
func (e *Engine) TextsKept() (int, int) {
	e.texts.mu.Lock()
	defer e.texts.mu.Unlock()
	return len(e.texts.byKey), e.texts.bytes
}

// TextsResolved is the number of resolutions that runs of the texts have left.
func (e *Engine) TextsResolved() uint64 {
	e.texts.mu.Lock()
	defer e.texts.mu.Unlock()
	return e.texts.resolved
}

// TextsSize is the number of bytes that what the engine keeps of its texts takes, each allocation once.
func (e *Engine) TextsSize() int {
	e.texts.mu.Lock()
	defer e.texts.mu.Unlock()
	seen := map[unsafe.Pointer]bool{}
	n := sizeOf(seen, reflect.ValueOf(slices.Collect(maps.Values(e.texts.byKey))))
	for _, p := range e.texts.byKey {
		n += sizeOf(seen, reflect.ValueOf(p.resolution.Load()))
	}
	return n
}

// ForgetTexts gives up what the engine keeps of its texts.
func (e *Engine) ForgetTexts() {
	e.texts.mu.Lock()
	defer e.texts.mu.Unlock()
	e.texts.byKey, e.texts.bytes = nil, 0
}

// sizeOf what v reaches, each allocation once.
func sizeOf(seen map[unsafe.Pointer]bool, v reflect.Value) int {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() || seen[v.UnsafePointer()] {
			return 0
		}
		seen[v.UnsafePointer()] = true
		return int(v.Type().Elem().Size()) + sizeOf(seen, v.Elem())
	case reflect.Interface:
		if v.IsNil() {
			return 0
		}
		e := v.Elem()
		if e.Kind() == reflect.Pointer {
			return sizeOf(seen, e)
		}
		return int(e.Type().Size()) + sizeOf(seen, e)
	case reflect.Slice:
		if v.IsNil() || v.Cap() == 0 || seen[v.UnsafePointer()] {
			return 0
		}
		seen[v.UnsafePointer()] = true
		n := v.Cap() * int(v.Type().Elem().Size())
		for i := range v.Len() {
			n += sizeOf(seen, v.Index(i))
		}
		return n
	case reflect.Struct:
		n := 0
		for i := range v.NumField() {
			// Every message shares what its state points to, the description of its type.
			if !strings.HasPrefix(v.Type().Field(i).Type.PkgPath(), "google.golang.org/protobuf/") {
				n += sizeOf(seen, v.Field(i))
			}
		}
		return n
	case reflect.Array:
		n := 0
		for i := range v.Len() {
			n += sizeOf(seen, v.Index(i))
		}
		return n
	case reflect.Map:
		n := v.Len() * int(v.Type().Key().Size()+v.Type().Elem().Size())
		for i := v.MapRange(); i.Next(); {
			n += sizeOf(seen, i.Key()) + sizeOf(seen, i.Value())
		}
		return n
	}
	return 0
}

// MaxTexts, MaxText, and MaxTextsBytes bound what an engine keeps.
const (
	MaxTexts      = maxTexts
	MaxText       = maxText
	MaxTextsBytes = maxTextsBytes
)

// CheckTexts gives an error for a statement or a plan that the engine keeps and that a run has changed: one
// that is not what its text gives when it is read again.
func (e *Engine) CheckTexts() error {
	e.texts.mu.Lock()
	defer e.texts.mu.Unlock()
	for key, p := range e.texts.byKey {
		var s stmt.Statement
		var part stmt.Part
		if key.split {
			parts, err := stmt.Split(key.src)
			if err != nil || len(parts) != 1 {
				return fmt.Errorf("the text %q is kept, and is %v statements, %w", key.src, len(parts), err)
			}
			s, part = parts[0].Statement, parts[0]
		} else {
			var err error
			if s, err = check(key.src); err != nil {
				return fmt.Errorf("the text %q is kept, and fails: %w", key.src, err)
			}
		}
		plan, text := planOf(s, key.src)
		if text != p.text || !reflect.DeepEqual(s, p.statement) || !reflect.DeepEqual(plan, p.plan) || !reflect.DeepEqual(part, p.part) {
			return fmt.Errorf("a run changed what is kept of the text %q", key.src)
		}
		if d := describe(s); !reflect.DeepEqual(d, p.described) {
			return fmt.Errorf("the text %q is described as %+v, and is %+v", key.src, p.described, d)
		}
		if err := e.checkResolution(p); err != nil {
			return fmt.Errorf("the text %q: %w", key.src, err)
		}
	}
	return nil
}

// TextsHaveResolution reports whether the engine keeps a resolution of the text for the runs of [Conn.Query].
func (e *Engine) TextsHaveResolution(src string) bool {
	e.texts.mu.Lock()
	defer e.texts.mu.Unlock()
	p := e.texts.byKey[plannedKey{src: src}]
	return p != nil && p.resolution.Load() != nil
}

// DirectPlanOf gives the [directPlan] that the engine keeps of the text for arguments of the types of args, or nil. A run uses
// it if it is the same before and after the run.
func (e *Engine) DirectPlanOf(src string, args []*s4qlpb.Value) any {
	e.texts.mu.Lock()
	defer e.texts.mu.Unlock()
	p := e.texts.byKey[plannedKey{src: src}]
	if p == nil || p.resolution.Load() == nil {
		return nil
	}
	for _, c := range p.resolution.Load().choices {
		if c.direct != nil && bytes.Equal(c.types, typesOf(args)) {
			return c.direct
		}
	}
	return nil
}

// checkResolution gives an error for a resolution of the text that is not what its tables give when its statement is built on
// them again.
func (e *Engine) checkResolution(of *planned) error {
	res := of.resolution.Load()
	if res == nil {
		return nil
	}
	if of.bytes > maxPlanBytes || of.resolved > of.bytes {
		return fmt.Errorf("a resolution of %v bytes of %v", of.resolved, of.bytes)
	}
	ctx, tables := context.Background(), resolvedTables{tables: res.tables}
	if !res.holds(ctx, tables) {
		return errors.New("two names of one table that stand for two")
	}
	if len(res.choices) > maxChoices {
		return fmt.Errorf("%v choices", len(res.choices))
	}
	for i := range max(1, len(res.choices)) {
		args := make([]*s4qlpb.Value, of.statement.Parameters())
		for n := range args {
			args[n] = null()
		}
		if len(res.choices) > 0 {
			for n, kind := range res.choices[i].types {
				args[n] = valueOf(kind)
			}
		}
		k := &keptRun{e: &Engine{}, planned: &planned{}, types: typesOf(args)}
		how := reading{e: e, bugs: e.bugs, kept: k, names: of.names(), usage: &core.SpoolUsage{}, sets: &[]closer{}, ordered: &[]string{}}
		var err error
		env := expr.Env{Now: func() time.Time { return time.Unix(1, 0) }, Random: func(p []byte) { clear(p) }}
		if q, ok := of.plan.(*Query); ok {
			how.returns = true
			_, err = buildQuery(ctx, tables, q, args, e.db.lengthLimit(), env, how)
		} else {
			_, err = buildSinkOf(ctx, tables, of.plan, args, bugs{}, e.db.lengthLimit(), env, how)
		}
		for _, set := range *how.sets {
			_ = set.close(ctx)
		}
		k.finish()
		if k.named == nil {
			return fmt.Errorf("a resolution that cannot be made again: %w", err)
		}
		// The size also has every message look its type up, which a comparison would see.
		bytesLeft(reflect.ValueOf(k.named), math.MaxInt, map[unsafe.Pointer]struct{}{})
		named := *k.named
		named.choices = res.choices
		if !reflect.DeepEqual(&named, res) {
			return fmt.Errorf("a run changed the names that are kept: %+v, and not %+v", res, &named)
		}
		if k.made == nil || len(res.choices) == 0 {
			continue
		}
		bytesLeft(reflect.ValueOf(k.made), math.MaxInt, map[unsafe.Pointer]struct{}{})
		if !sameChoice(*res.choices[i], *k.made) {
			return fmt.Errorf("a run changed the choice that is kept: %+v, and not %+v", res.choices[i], k.made)
		}
	}
	return nil
}

// sameChoice compares what both builds reached. An empty table or another
// argument can leave a body unopened, or end a binding at an earlier error.
func sameChoice(was, made choice) bool {
	for id, c := range was.parts {
		if other := made.parts[id]; other != nil && !sameChoice(*c, *other) {
			return false
		}
	}
	was.parts, made.parts = nil, nil
	for _, p := range was.programs {
		for _, q := range made.programs {
			if p.grouped == q.grouped && p.expression.Span == q.expression.Span && p.expression.Equal(q.expression) && reflect.DeepEqual(p.table, q.table) && !reflect.DeepEqual(p.program, q.program) {
				return false
			}
		}
	}
	was.programs, made.programs = nil, nil
	if !was.ordered || !made.ordered {
		was.ordered, was.needs, made.ordered, made.needs = false, nil, false, nil
	}
	if was.loops == nil || made.loops == nil {
		was.places, was.loops, made.places, made.loops = nil, nil, nil, nil
	}
	if was.direct == nil || made.direct == nil {
		was.direct, made.direct = nil, nil
	}
	if was.access == nil || made.access == nil {
		was.access, made.access = nil, nil
	}
	return reflect.DeepEqual(was, made)
}

// valueOf the type, as [typesOf] gives it.
func valueOf(kind byte) *s4qlpb.Value {
	for _, v := range []*s4qlpb.Value{
		s4qlpb.Value_builder{Integer: new(int64(1))}.Build(), s4qlpb.Value_builder{Real: new(1.5)}.Build(),
		s4qlpb.Value_builder{Text: new("a")}.Build(), s4qlpb.Value_builder{Blob: []byte("a")}.Build(),
	} {
		if byte(v.WhichKind()) == kind {
			return v
		}
	}
	return null()
}

// resolvedTables is a transaction that has the tables and no row.
type resolvedTables struct {
	writer
	tables []resolvedTable
}

func (t resolvedTables) table(_ context.Context, name string) (*s4qlpb.CreateTable, error) {
	for _, r := range t.tables {
		if fold(r.name) == fold(name) {
			return r.table, nil
		}
	}
	return nil, nil
}

func (t resolvedTables) indexes(_ context.Context, name string) ([]*s4qlpb.CreateIndex, error) {
	for _, r := range t.tables {
		if fold(r.name) == fold(name) || fold(r.table.GetTable()) == fold(name) {
			return r.indexes, nil
		}
	}
	return nil, nil
}

func (resolvedTables) rowsRead() int64 { return 0 }
func (resolvedTables) get(context.Context, string, []*s4qlpb.Value, []int) ([]*s4qlpb.Value, error) {
	return nil, nil
}
func (resolvedTables) scan(context.Context, string, core.IndexScan) cursor { return emptyScan{} }

type emptyScan struct{}

func (emptyScan) next() ([]*s4qlpb.Value, error) { return nil, nil }
func (emptyScan) close(bool)                     {}

func (resolvedTables) references(context.Context, string) ([]core.Reference, error) { return nil, nil }

// PlantAny plants the bugs with the names in o that [Options.Plant] knows, and leaves out the others.
func (o *Options) PlantAny(names []string) {
	for _, name := range names {
		if set, ok := plantable[name]; ok {
			set(&o.bugs)
		}
	}
}

// Plantable reports whether [Options.Plant] has a bug with the given name.
func Plantable(name string) bool { return plantable[name] != nil }

// Path that the tests force every statement of an engine to read its rows by, as [path] says. The
// zero value forces nothing.
type Path struct {
	// Full reads every row of the table in the order of the primary key.
	Full bool
	// Primary scans by the primary key, also where the rules read one row by a get.
	Primary bool
	// Index is the name of the index to scan by. A statement on a table that has no index of the name
	// reads as the rules say.
	Index string
	// Limited makes the access pin at most Pins leading columns of the key, and bound nothing unless
	// the conditions pin no more than that.
	Limited bool
	Pins    int
	// Forward and Backward turn the scan of a statement whose answer does not depend on it, as [build.turned] says,
	// but for an access that delivers the order of the ORDER BY. For one whose rows are sorted, that is the
	// direction of the rows that tie.
	Forward, Backward bool
	// Sort makes the storage sort the rows of every query with ORDER BY, also where the key of its
	// access delivers the order. Without it, the access that Full, Primary, or Index forces delivers
	// the order where its key does, and is sorted otherwise: [Access.Delivered] of [PathAccessOf] says
	// which. With none of the three, Sort gives the access that the rules choose for the statement
	// without its ORDER BY.
	Sort bool
}

func (p Path) path() path {
	var q path
	switch {
	case p.Full:
		q.kind = pathFull
	case p.Primary:
		q.kind = pathPrimary
	case p.Index != "":
		q.kind, q.index = pathIndex, p.Index
	}
	q.limited, q.pins, q.sort = p.Limited, p.Pins, p.Sort
	switch {
	case p.Forward:
		q.direction = directionForward
	case p.Backward:
		q.direction = directionBackward
	}
	return q
}

// Path makes every statement of an engine of the options o read its rows by p.
func (o *Options) Path(p Path) {
	o.path = p.path()
}

// SetPath makes every statement of the engine e from now on read its rows by p. A statement reads
// the setting when it starts, so a test sets it between the statements of a connection, and never
// while another goroutine runs a statement of the engine.
func (e *Engine) SetPath(p Path) {
	e.path = p.path()
}

// ReturningMemory is the size up to which the engine e holds the rows of a RETURNING in memory.
func (e *Engine) ReturningMemory() int64 {
	return e.returningMemory
}

// ReturningMemoryOf a draw is a size for [Engine.SetReturningMemory]: that of an engine in use, which
// holds every row of the generated tests in memory, or none, or the first few rows. It is
// independent of [SortBufferOf] the same draw. No answer and no event may depend on it.
func ReturningMemoryOf(draw uint64) int64 {
	return []int64{defaultReturningMemory, 0, 40}[draw/3%3]
}

// SetReturningMemory makes every statement of the engine e from now on hold the rows of its
// RETURNING in memory up to n bytes: 0 opens the database of the spool at the first row, and
// [math.MaxInt64] never. A test sets it between the statements, as for [Engine.SetPath].
func (e *Engine) SetReturningMemory(n int64) {
	e.returningMemory = n
}

// WatchReturning gives watch each spool that a statement of the engine e opens from now on for the rows
// of a RETURNING, or for the values that an insert computes before its first row.
func (e *Engine) WatchReturning(watch func(*core.ReadSpool)) {
	open := e.newReturning
	e.newReturning = func(u *core.SpoolUsage, limit int64) (*core.ReadSpool, error) {
		s, err := open(u, limit)
		if err == nil {
			watch(s)
		}
		return s, err
	}
}

// SortBufferOf a draw is a limit for [Engine.SetSortBuffer]: that of an engine in use, which holds
// every row of the generated tests in Go, or none, or the first few rows. No answer and no event may
// depend on it.
func SortBufferOf(draw uint64) int64 {
	return []int64{defaultSortBuffer, 0, 150}[draw%3]
}

// SetSortBuffer makes every sort by the alias of an expression of the engine e from now on hold at
// most n bytes of rows in Go before it moves them to a temporary database, and none if n is 0. A test
// sets it between the statements, as for [Engine.SetPath].
func (e *Engine) SetSortBuffer(n int64) {
	e.sortBuffer = n
}

// ObserveSubqueries gives f the context of each statement of the engine e from now on and the values
// of its scalar subqueries, in the order of the text, once the engine has computed them, and the
// statement uses the values that f gives in their place; nil observes nothing. The values leave out
// those of EXISTS, so their index is the number of the subquery less one only in a statement without
// EXISTS, which is the only kind whose values a test indexes by number. A test sets it between
// the statements, as for [Engine.SetPath], or once before the first.
func (e *Engine) ObserveSubqueries(f func(context.Context, []*s4qlpb.Value) []*s4qlpb.Value) {
	e.observe = f
}

// OnStatement calls f as each statement of the engine starts, before it can read the time of the
// statement: an Exec, a Query, each statement of a text of several, and each statement of a
// transaction; and also for the whole of a text of several and for a refused statement, which read
// no time.
func (o *Options) OnStatement(f func()) {
	o.started = &f
}

// Forms of the rows of the queries of some engines: how many queries a cursor gave, and how many a loop. An
// engine whose options have them reads one in four of its queries by a loop, as a
// draw of the seed and the number of the query says, unless [Forms.Force] chose the form.
type Forms struct {
	Seed uint64
	// Cursors is the number of the queries that a cursor gave, and Loops that of those that a loop gave.
	Cursors, Loops atomic.Int64
	forced         atomic.Pointer[bool]
	mu             sync.Mutex
	// streams is the number of the queries whose rows come from each operator of [Forms.streamsOf] as they are read, by a cursor and by
	// a loop.
	streams map[string][2]int
	// Crossed is the number of the scans of a join that ended while a scan which started after them had not, where the cursors of a
	// transaction are to be closed in the reverse order of their first calls of Next, as [core.Cursor] says.
	Crossed atomic.Int64
}

// orderedReader reads for the scans of one join, and counts in [Forms.Crossed] each that ends before a later one. open
// holds the numbers of those that have started and not ended, and started is the last number.
type orderedReader struct {
	reader
	f *Forms
	*scanOrder
}

type scanOrder struct {
	started int
	open    []int
}

func (r *orderedReader) scan(ctx context.Context, name string, s core.IndexScan) cursor {
	return &orderedCursor{cursor: r.reader.scan(ctx, name, s), r: r}
}

// lookups of the scans of a join are of one cursor, which the join closes at its end, in no order with the others: see [core.Cursor].
func (r *orderedReader) lookups(ctx context.Context, name string) lookups {
	if l, ok := r.reader.(interface {
		lookups(ctx context.Context, name string) lookups
	}); ok {
		return l.lookups(ctx, name)
	}
	return nil
}

type orderedCursor struct {
	cursor
	r *orderedReader
	// number of the scan once it has started, and 0 before and after.
	number int
}

func (c *orderedCursor) next() ([]*s4qlpb.Value, error) {
	if c.number == 0 {
		c.r.started++
		c.number = c.r.started
		c.r.open = append(c.r.open, c.number)
	}
	return c.cursor.next()
}

func (c *orderedCursor) lend(a ahead) {
	if l, ok := c.cursor.(lender); ok {
		l.lend(a)
	}
}

func (c *orderedCursor) close(panicked bool) {
	if c.number > 0 {
		if at := slices.Index(c.r.open, c.number); at < len(c.r.open)-1 {
			c.r.f.Crossed.Add(1)
		}
		c.r.open = slices.DeleteFunc(c.r.open, func(n int) bool { return n == c.number })
		c.number = 0
	}
	c.cursor.close(panicked)
}

// order gives the scans of the join one [orderedReader].
func (f *Forms) order(j *nestedLoop) {
	loops, order := j.loops(), &scanOrder{}
	for i, l := range loops {
		if i == 0 && l.outer.r != nil {
			l.outer.r = &orderedReader{reader: l.outer.r, f: f, scanOrder: order}
		}
		if l.inner.r != nil {
			l.inner.r = &orderedReader{reader: l.inner.r, f: f, scanOrder: order}
		}
	}
}

// Streams calls f with each operator below which rows come as they are read, and how many queries a cursor and a loop gave
// from it.
func (f *Forms) Streams(each func(operator string, cursors, loops int)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for operator, n := range f.streams {
		each(operator, n[0], n[1])
	}
}

// streamsOf gives the operators that the rows of src come from as they are read, of those that hold a scan, or several, of
// their own: a join, a body, the arms of a compound, and the window functions over a spool.
func (f *Forms) streamsOf(src source) (of []string) {
	c := cursorOf(context.Background(), src)
	for {
		if _, ok := c.(*groupCounts); ok {
			return append(of, "window")
		}
		p, ok := c.(*passCursor)
		if !ok {
			return of
		}
		switch s := p.p.(type) {
		case *nestedLoop:
			if !slices.Contains(of, "join") {
				of = append(of, "join")
				f.order(s)
			}
		case *windowTotals:
			of = append(of, "window")
		case *scan:
			if of = append(of, "body"); s.body.arms != nil {
				of = append(of, "union all")
			}
		}
		c = p.src
	}
}

// Force the form of the next queries: a loop or the cursor. Nil draws it again.
func (f *Forms) Force(loop *bool) {
	f.forced.Store(loop)
}

// Pulls reports whether a cursor gives the rows, and not a loop.
func (r *Rows) Pulls() bool {
	return r.cursor != nil
}

// loops chooses the form of a query.
func (f *Forms) loops(src source) bool {
	// The mix of splitmix64.
	draw := f.Seed + uint64(f.Cursors.Load()+f.Loops.Load())*0x9e3779b97f4a7c15
	draw = (draw ^ draw>>30) * 0xbf58476d1ce4e5b9
	draw = (draw ^ draw>>27) * 0x94d049bb133111eb
	loop := (draw^draw>>31)%4 == 0
	if forced := f.forced.Load(); forced != nil {
		loop = *forced
	}
	form := 0
	if loop {
		form = 1
		f.Loops.Add(1)
	} else {
		f.Cursors.Add(1)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, operator := range f.streamsOf(src) {
		if f.streams == nil {
			f.streams = map[string][2]int{}
		}
		n := f.streams[operator]
		n[form]++
		f.streams[operator] = n
	}
	return loop
}

// Forms makes the engines of the options o choose and count the forms of their queries by f.
func (o *Options) Forms(f *Forms) {
	o.loops = new(f.loops)
}

// ForcedPath is the path that every statement of the engine e reads its rows by, as [Engine.SetPath]
// and [Options.ScanAll] force it, or the zero Path.
func (e *Engine) ForcedPath() Path {
	q := e.path
	p := Path{Full: q.kind == pathFull, Primary: q.kind == pathPrimary, Limited: q.limited, Pins: q.pins, Sort: q.sort,
		Forward: q.direction == directionForward, Backward: q.direction == directionBackward}
	if q.kind == pathIndex {
		p.Index = q.index
	}
	return p
}

// Forced reports whether the engine e forces its statements to read by a path, as [Engine.SetPath]
// and [Options.ScanAll] force one, other than the one that the rules choose, or to sort. A path that
// forces only the direction of the scan reads as the rules choose.
func (e *Engine) Forced() bool {
	return e.path.kind != pathRules || e.path.sort
}

// Directed reports whether the engine e forces the direction of the scans of its statements, as
// [Engine.SetPath] forces it with a path that is Forward or Backward.
func (e *Engine) Directed() bool {
	return e.path.direction != directionUnforced
}

// ScanAll makes every query of an engine of the options o read every row of its table, and not the
// rows that the rules choose, as a [Path] that is Full does.
func (o *Options) ScanAll() {
	o.path.kind = pathFull
}

// SetScanAll makes every query of the engine e from now on read every row of its table if on, and
// the rows that the rules choose otherwise, as [Engine.SetPath] does with a [Path] that is Full or
// with none. It keeps the direction that the path of the engine forces.
func (e *Engine) SetScanAll(on bool) {
	e.path.kind = pathRules
	if on {
		e.path.kind = pathFull
	}
}

// ScansAll reports whether every query of the engine e reads every row of its table, as
// [Engine.SetScanAll] and [Options.ScanAll] make it.
func (e *Engine) ScansAll() bool {
	return e.path.kind == pathFull
}

// Access of a statement to the rows of its table, as [access] holds it, for the tests.
type Access struct {
	// None reads no row.
	None bool
	// Point is the primary key of the one row that a get reads, or nil.
	Point []*s4qlpb.Value
	// Full reads every row in the order of the primary key.
	Full bool
	// Index is the name of the index of a scan, or empty for the primary key.
	Index string
	// Equal holds the values that the scan pins the leading columns of its key to.
	Equal []*s4qlpb.Value
	// Points, if it is not nil, holds the values of the list of an IN that the scan looks up in the
	// column after those of Equal, and After the values that it pins the columns after that one to.
	Points, After []*s4qlpb.Value
	// Lower and Upper bound the column after the pinned ones, if they are not nil, and leave the
	// bound itself out if open.
	Lower, Upper         *s4qlpb.Value
	LowerOpen, UpperOpen bool
	// Backward reports whether the scan gives its rows in the reverse of the order of its key, and,
	// for an access that is Sorted, its rows that tie in the reverse of the order of the primary key.
	Backward bool
	// Delivered reports whether the key gives the requested order of
	// rows or groups. Sorted means the storage sorts by the columns By.
	Delivered, Sorted bool
	By                []core.KeyColumn
	// Ranges are those that the access reads for an OR, in the order of the key, or nil for no OR.
	Ranges []core.KeyRange
	// Covering is whether the access asks the index alone for its rows.
	Covering bool
	// End is whether the access gives the one min, if EndMin, or max of the query, of the column at the position EndAt, by the
	// first row that passes.
	End, EndMin bool
	EndAt       int
	// Scans are those that the access asks the storage for, in their order, and nil for no row and a get.
	Scans []core.IndexScan
}

// Pinned is the number of leading columns of its key that each lookup of the access holds to a value.
func (a Access) Pinned() int {
	switch {
	case a.Point != nil:
		return len(a.Point)
	case a.Points != nil:
		return len(a.Equal) + 1 + len(a.After)
	}
	return len(a.Equal)
}

// String of the access in words: "no row", "a get of one key", "a scan of every row", or a scan by
// the primary key or by an index, with the number of columns that it pins, if any, the number of values
// of an IN that it looks up, if it does, and its bounds,
// if any, such as "a scan of the index i with 2 pinned from a lower bound". A scan by the primary key
// that pins nothing is "a scan from a lower bound", "a scan to an upper bound", or "a scan between
// two bounds". A scan of a statement with ORDER BY has ", in order" after that if its key delivers
// the order, and ", sorted" if its rows are sorted. The direction is not in it.
func (a Access) String() string {
	switch {
	case a.None:
		return "no row"
	case a.Point != nil:
		return "a get of one key"
	}
	return a.scanString() + map[bool]string{true: ", in order"}[a.Delivered] + map[bool]string{true: ", sorted"}[a.Sorted]
}

// scanString is [Access.String] of a scan, without its order.
func (a Access) scanString() string {
	if a.Full {
		return "a scan of every row"
	}
	s := "a scan"
	if a.Index != "" {
		s += " of the index " + a.Index
	}
	if len(a.Equal) > 0 {
		s += fmt.Sprint(" with ", len(a.Equal), " pinned")
	}
	if a.Points != nil {
		s += fmt.Sprint(" of ", len(a.Points), " values")
	}
	if len(a.After) > 0 {
		s += fmt.Sprint(" and ", len(a.After), " pinned after them")
	}
	switch {
	case a.Lower != nil && a.Upper != nil:
		s += " between two bounds"
	case a.Lower != nil:
		s += " from a lower bound"
	case a.Upper != nil:
		s += " to an upper bound"
	}
	return s
}

func exported(a access) Access {
	var scans []core.IndexScan
	if !a.none && a.point == nil {
		n, scan := a.scanCount()
		for i := range n {
			scans = append(scans, scan(i))
		}
	}
	var ranges []core.KeyRange
	if a.ranges != nil {
		ranges = []core.KeyRange{}
	}
	for _, r := range a.ranges {
		ranges = append(ranges, core.KeyRange{Equal: r.equal, Lower: r.lower.core(), Upper: r.upper.core()})
	}
	end := cmp.Or(a.end, &keyEnd{})
	return Access{Scans: scans, Points: a.points, After: a.after, None: a.none, Point: a.point, Full: a.full(), Index: a.index, Equal: a.equal,
		Lower: a.lower.value, Upper: a.upper.value, LowerOpen: a.lower.open, UpperOpen: a.upper.open, Backward: a.backward,
		Delivered: a.order == delivered, Sorted: a.order == sorted, By: a.by, Ranges: ranges, Covering: a.covering,
		End: a.end != nil, EndMin: end.min, EndAt: end.position}
}

// ChooseAccess is [chooseAccess] for conditions on the columns at the positions, each with its
// operator and its value, which is nil for a test for NULL: the rules of the choice of an access, as
// a function of the table, its indexes, and the conditions alone.
func ChooseAccess(t *s4qlpb.CreateTable, indexes []*s4qlpb.CreateIndex, positions []int, ops []stmt.Operator, values []*s4qlpb.Value) (Access, error) {
	conditions := make([]condition, len(positions))
	for i := range positions {
		conditions[i] = condition{position: positions[i], op: ops[i], value: values[i]}
	}
	a, err := chooseAccess(t, indexes, conditions, orderBy{}, bugs{})
	return exported(a), err
}

// AccessOf the select, the update, or the delete of src, with args for its parameters, on the table
// ct with the indexes, in the order in which they were created: how the statement reads the rows of
// ct, as [chooseAccess] gives it to its scan, without a direction, but for an access that delivers
// the order of an ORDER BY, which has the direction that delivers it. It reports false if src holds
// no such statement with WHERE, and no select with ORDER BY, or if the statement fails before it has
// an access, as it does for a column that ct does not have, for a value of another type than its
// column, and for an argument of a LIMIT that is no integer from 0. Each argument must be a value
// that a column holds.
func AccessOf(src string, ct *s4qlpb.CreateTable, indexes []*s4qlpb.CreateIndex, args []*s4qlpb.Value) (Access, bool) {
	return PathAccessOf(src, ct, indexes, args, Path{})
}

// PathAccessOf is [AccessOf] for an engine whose statements read by the path p, with the direction
// that p fixes.
func PathAccessOf(src string, ct *s4qlpb.CreateTable, indexes []*s4qlpb.CreateIndex, args []*s4qlpb.Value, p Path) (Access, bool) {
	s, err := stmt.Check(src)
	if err != nil || s == nil || len(args) != s.Parameters() {
		return Access{}, false
	}
	return pathAccess(s, ct, indexes, args, p, namesInText(src))
}

// PathAccessOfSelect is [PathAccessOf] for the parsed select s, which may be a part of a statement,
// such as a subquery: args are the arguments of the whole statement, as the parameters of s number
// them.
func PathAccessOfSelect(s *stmt.Select, ct *s4qlpb.CreateTable, indexes []*s4qlpb.CreateIndex, args []*s4qlpb.Value, p Path) (Access, bool) {
	return pathAccess(s, ct, indexes, args, p, nil)
}

// pathAccess is [PathAccessOf] for the parsed statement s, in whose text the names are.
func pathAccess(s stmt.Statement, ct *s4qlpb.CreateTable, indexes []*s4qlpb.CreateIndex, args []*s4qlpb.Value, p Path, names *textNames) (Access, bool) {
	how := reading{path: p.path(), names: names}
	// The access does not depend on the time, which strftime alone reads, nor on random bytes.
	now := expr.Env{Now: func() time.Time { return time.Unix(0, 0) }, Random: func([]byte) {}}
	var built any
	var err error
	// The access of an update or a delete does not depend on its RETURNING, so a column of RETURNING
	// that ct does not have does not keep it from one.
	switch s := s.(type) {
	case *stmt.Select:
		if s.Where == nil && s.OrderBy == nil && !s.HasAggregate() {
			return Access{}, false
		}
		q := NewPlan(s).(*Query)
		// The rows are read alike whatever puts them in a random order, which needs the host of an engine.
		q.Random = false
		built, err = buildQuery(context.Background(), tableOf{ct, indexes}, q, args, math.MaxInt, now, how)
	case *stmt.Update:
		if s.Where == nil {
			return Access{}, false
		}
		without := *s
		without.Returning = stmt.Returning{}
		built, err = buildSink(context.Background(), readOnly{tableOf{ct, indexes}}, NewPlan(&without), args, bugs{}, math.MaxInt, now, how)
	case *stmt.Delete:
		if s.Where == nil {
			return Access{}, false
		}
		without := *s
		without.Returning = stmt.Returning{}
		built, err = buildSink(context.Background(), readOnly{tableOf{ct, indexes}}, NewPlan(&without), args, bugs{}, math.MaxInt, now, how)
	default:
		return Access{}, false
	}
	if err != nil {
		return Access{}, false
	}
	scan := scanOf(built)
	if scan == nil {
		return Access{}, false
	}
	return exported(scan.access), true
}

// Readings of all scans as the statement reports them, including the
// scans inside subqueries and bodies. Read them after closing the rows.
func (r *Rows) Readings() []string {
	return scanOf(r.src).readings(map[*heldBody]bool{})
}

// Access of the rows of a query: how its scan reads the rows of its table, with the direction that
// the engine drew for it, and false for rows of a statement that is no query or of a select without
// FROM, which reads no table.
func (r *Rows) Access() (Access, bool) {
	scan := scanOf(r.src)
	if scan == nil {
		return Access{}, false
	}
	return exported(scan.access), true
}

// tableOf is a [readTx] of the one table ct, under any name, with the indexes, which reads no rows.
type tableOf struct {
	ct  *s4qlpb.CreateTable
	cis []*s4qlpb.CreateIndex
}

func (t tableOf) table(context.Context, string) (*s4qlpb.CreateTable, error) { return t.ct, nil }

func (t tableOf) indexes(context.Context, string) ([]*s4qlpb.CreateIndex, error) {
	return t.cis, nil
}

func (t tableOf) index(context.Context, string) (*s4qlpb.CreateIndex, error) {
	return nil, nil
}

func (t tableOf) scan(context.Context, string, core.IndexScan) cursor {
	panic("engine: a scan of a table of AccessOf")
}

func (t tableOf) get(context.Context, string, []*s4qlpb.Value, []int) ([]*s4qlpb.Value, error) {
	panic("engine: a get of a table of AccessOf")
}

func (t tableOf) rowsRead() int64 { return 0 }

func (t tableOf) position() format.Name { return format.Name{} }

func (t tableOf) serving(context.Context) error { return nil }

func (t tableOf) end(context.Context) error { return nil }

// plantable bugs, by the names of the fields of [bugs].
var plantable = map[string]func(b *bugs){
	"heldRowsGoOn":          func(b *bugs) { b.heldRowsGoOn = true },
	"skipUnique":            func(b *bugs) { b.skipUnique = true },
	"cursorDropsLast":       func(b *bugs) { b.cursorDropsLast = true },
	"cursorLimitMore":       func(b *bugs) { b.cursorLimitMore = true },
	"cursorErrorEarly":      func(b *bugs) { b.cursorErrorEarly = true },
	"cursorSortStops":       func(b *bugs) { b.cursorSortStops = true },
	"cursorKeepsRead":       func(b *bugs) { b.cursorKeepsRead = true },
	"cursorKeepsSpool":      func(b *bugs) { b.cursorKeepsSpool = true },
	"cursorGroupEarly":      func(b *bugs) { b.cursorGroupEarly = true },
	"cursorGroupSkips":      func(b *bugs) { b.cursorGroupSkips = true },
	"cursorDistinctForgets": func(b *bugs) { b.cursorDistinctForgets = true },
	"cursorKeepsGroup":      func(b *bugs) { b.cursorKeepsGroup = &keptGroup{} },
	"cursorJoinHolds":       func(b *bugs) { b.cursorJoinHolds = true },
	"cursorOuterLost":       func(b *bugs) { b.cursorOuterLost = true },
	"cursorInnerLate":       func(b *bugs) { b.cursorInnerLate = true },
	"cursorKeepsMatch":      func(b *bugs) { b.cursorKeepsMatch = &keptMatch{} },
	"cursorBodyErrorLost":   func(b *bugs) { b.cursorBodyErrorLost = true },
	"cursorArmTwice":        func(b *bugs) { b.cursorArmTwice = true },
	"cursorWindowRest":      func(b *bugs) { b.cursorWindowRest = true },
	"cursorKeepsCount":      func(b *bugs) { b.cursorKeepsCount = &atomic.Int64{} },
	"ackUnknown":            func(b *bugs) { b.ackUnknown = true },
	"checkOutside":          func(b *bugs) { b.checkOutside = true },
	"keepOpen":              func(b *bugs) { b.keepOpen = true },
	"keepRead":              func(b *bugs) { b.keepRead = true },
	"argsNext":              func(b *bugs) { b.argsNext = true },
	"keepFailed":            func(b *bugs) { b.keepFailed = true },
	"conditionsTurned":      func(b *bugs) { b.conditionsTurned = true },
	"conditionsAll":         func(b *bugs) { b.conditionsAll = true },
	"tooLongIsFalse":        func(b *bugs) { b.tooLongIsFalse = true },
	"failedRowGiven":        func(b *bugs) { b.failedRowGiven = true },
	"longDropsLast":         func(b *bugs) { b.longDropsLast = true },
	"divisionOverflows":     func(b *bugs) { b.divisionOverflows = true },
	"failureEnds":           func(b *bugs) { b.failureEnds = true },
	"refusalShifted":        func(b *bugs) { b.refusalShifted = true },
	"keepTooBig":            func(b *bugs) { b.keepTooBig = true },
	"returningFilterSwaps":  func(b *bugs) { b.returningFilterSwaps = true },
	"returningNestedSwaps":  func(b *bugs) { b.returningNestedSwaps = true },
	"returningInsertSwaps":  func(b *bugs) { b.returningInsertSwaps = true },
	"returnedByKey":         func(b *bugs) { b.returnedByKey = true },
	"returnedByNewKey":      func(b *bugs) { b.returnedByNewKey = true },
	"returnedByIndex":       func(b *bugs) { b.returnedByIndex = true },
	"returnedBeside":        func(b *bugs) { b.returnedBeside = true },
	"failureAhead":          func(b *bugs) { b.failureAhead = true },
	"groupFailureEnds":      func(b *bugs) { b.groupFailureEnds = true },
	"groupFailureAlone":     func(b *bugs) { b.groupFailureAlone = true },
	"joinWholeReal":         func(b *bugs) { b.joinWholeReal = true },
	"subqueryBlobEmpty":     func(b *bugs) { b.subqueryBlobEmpty = true },
	"readNewest":            func(b *bugs) { b.readNewest = true },
	"rollbackKeeps":         func(b *bugs) { b.rollbackKeeps = true },
	"convertReal":           func(b *bugs) { b.convertReal = true },
	"listOrder":             func(b *bugs) { b.listOrder = true },
	"zeroLeftOut":           func(b *bugs) { b.zeroLeftOut = true },
	"nullDefault":           func(b *bugs) { b.nullDefault = true },
	"openBound":             func(b *bugs) { b.openBound = true },
	"changeNothing":         func(b *bugs) { b.changeNothing = true },
	"keepOldKey":            func(b *bugs) { b.keepOldKey = true },
	"pointsTwice":           func(b *bugs) { b.pointsTwice = true },
	"pointsNull":            func(b *bugs) { b.pointsNull = true },
	"pointsAsWritten":       func(b *bugs) { b.pointsAsWritten = true },
	"pointsLast":            func(b *bugs) { b.pointsLast = true },
	"pointsPin":             func(b *bugs) { b.pointsPin = true },
	"pointsForward":         func(b *bugs) { b.pointsForward = true },
	"pointsDescending":      func(b *bugs) { b.pointsDescending = true },
	"pointsWrongColumn":     func(b *bugs) { b.pointsWrongColumn = true },
	"pointsOneRow":          func(b *bugs) { b.pointsOneRow = true },
	"pointsTrusted":         func(b *bugs) { b.pointsTrusted = true },
	"endOther":              func(b *bugs) { b.endOther = true },
	"endNull":               func(b *bugs) { b.endNull = true },
	"rangesTwice":           func(b *bugs) { b.rangesTwice = true },
	"rangesLast":            func(b *bugs) { b.rangesLast = true },
	"columnsLacking":        func(b *bugs) { b.columnsLacking = true },
	"ruleMisplaced":         func(b *bugs) { b.ruleMisplaced = true },
	"keyTableOrder":         func(b *bugs) { b.keyTableOrder = true },
	"keyFirstFinds":         func(b *bugs) { b.keyFirstFinds = true },
	"keyRangePast":          func(b *bugs) { b.keyRangePast = true },
	"keyConflictFirst":      func(b *bugs) { b.keyConflictFirst = true },
	"keyPartKept":           func(b *bugs) { b.keyPartKept = true },
	"keyLookupUnique":       func(b *bugs) { b.keyLookupUnique = true },
	"keyNullTaken":          func(b *bugs) { b.keyNullTaken = true },
	"keyDistinctPart":       func(b *bugs) { b.keyDistinctPart = true },
	"pinByPlace":            func(b *bugs) { b.pinByPlace = true },
	"replaceExisting":       func(b *bugs) { b.replaceExisting = true },
	"unturnedBound":         func(b *bugs) { b.unturnedBound = true },
	"turnMixed":             func(b *bugs) { b.turnMixed = true },
	"limitFirst":            func(b *bugs) { b.limitFirst = true },
	"ascendLast":            func(b *bugs) { b.ascendLast = true },
	"skipGap":               func(b *bugs) { b.skipGap = true },
	"lastIndexWins":         func(b *bugs) { b.lastIndexWins = true },
	"rowsOfFailed":          func(b *bugs) { b.rowsOfFailed = true },
	"oldValues":             func(b *bugs) { b.oldValues = true },
	"deleteNone":            func(b *bugs) { b.deleteNone = true },
	"dropLast":              func(b *bugs) { b.dropLast = true },
	"starKeyFirst":          func(b *bugs) { b.starKeyFirst = true },
	"lastRow":               func(b *bugs) { b.lastRow = true },
	"firstNotNull":          func(b *bugs) { b.firstNotNull = true },
	"ownChanges":            func(b *bugs) { b.ownChanges = true },
	"keepValue":             func(b *bugs) { b.keepValue = true },
	"noRowMatches":          func(b *bugs) { b.noRowMatches = true },
	"outsideTx":             func(b *bugs) { b.outsideTx = true },
	"swapSubqueries":        func(b *bugs) { b.swapSubqueries = true },
	"limitZeroRow":          func(b *bugs) { b.limitZeroRow = true },
	"orderIgnored":          func(b *bugs) { b.orderIgnored = true },
	"firstOfSeveral":        func(b *bugs) { b.firstOfSeveral = true },
	"setFromNew":            func(b *bugs) { b.setFromNew = true },
	"nullCompares":          func(b *bugs) { b.nullCompares = true },
	"evalStops":             func(b *bugs) { b.evalStops = true },
	"errorSkipsRow":         func(b *bugs) { b.errorSkipsRow = true },
	"copyAcross":            func(b *bugs) { b.copyAcross = true },
	"constantsServeNothing": func(b *bugs) { b.constantsServeNothing = true },
	"copySelf":              func(b *bugs) { b.copySelf = true },
	"oneCommit":             func(b *bugs) { b.oneCommit = true },
	"goOn":                  func(b *bugs) { b.goOn = true },
	"commitFailed":          func(b *bugs) { b.commitFailed = true },
	"commitLater":           func(b *bugs) { b.commitLater = true },
	"annotateText":          func(b *bugs) { b.annotateText = true },
	"undoInTx":              func(b *bugs) { b.undoInTx = true },
	"firstResult":           func(b *bugs) { b.firstResult = true },
	"nothingWrites":         func(b *bugs) { b.nothingWrites = true },
	"whereIgnored":          func(b *bugs) { b.whereIgnored = true },
	"excludedOld":           func(b *bugs) { b.excludedOld = true },
	"countNoInsert":         func(b *bugs) { b.countNoInsert = true },
	"returnProposed":        func(b *bugs) { b.returnProposed = true },
	"partsOnConflict":       func(b *bugs) { b.partsOnConflict = true },
	"anyTarget":             func(b *bugs) { b.anyTarget = true },
	"unsortedAlias":         func(b *bugs) { b.unsortedAlias = true },
	"descAscends":           func(b *bugs) { b.descAscends = true },
	"listBeforeLimit":       func(b *bugs) { b.listBeforeLimit = true },
	"keyFailsLate":          func(b *bugs) { b.keyFailsLate = true },
	"nullComparesZero":      func(b *bugs) { b.nullComparesZero = true },
	"notNullIsNull":         func(b *bugs) { b.notNullIsNull = true },
	"existsAlways":          func(b *bugs) { b.existsAlways = true },
	"existsComputesList":    func(b *bugs) { b.existsComputesList = true },
	"existsReadsOn":         func(b *bugs) { b.existsReadsOn = true },
	"limitZeroComputes":     func(b *bugs) { b.limitZeroComputes = true },
	"subqueriesReversed":    func(b *bugs) { b.subqueriesReversed = true },
	"existsAgain":           func(b *bugs) { b.existsAgain = true },
	"noFromTwice":           func(b *bugs) { b.noFromTwice = true },
	"aliasLost":             func(b *bugs) { b.aliasLost = true },
	"nullTakesDefault":      func(b *bugs) { b.nullTakesDefault = true },
	"uniquePlain":           func(b *bugs) { b.uniquePlain = true },
	"uniqueBuildBlind":      func(b *bugs) { b.uniqueBuildBlind = true },
	"uniqueInsertReplaces":  func(b *bugs) { b.uniqueInsertReplaces = true },
	"uniqueUpdateReplaces":  func(b *bugs) { b.uniqueUpdateReplaces = true },
	"uniqueStatementBlind":  func(b *bugs) { b.uniqueStatementBlind = true },
	"uniqueNullsEqual":      func(b *bugs) { b.uniqueNullsEqual = true },
	"uniqueFirstColumn":     func(b *bugs) { b.uniqueFirstColumn = true },
	"uniqueSelfCollides":    func(b *bugs) { b.uniqueSelfCollides = true },
	"uniqueAsKey":           func(b *bugs) { b.uniqueAsKey = true },
	"uniqueOldestFirst":     func(b *bugs) { b.uniqueOldestFirst = true },
	"uniqueKeyOrder":        func(b *bugs) { b.uniqueKeyOrder = true },
	"uniqueTargetIsKey":     func(b *bugs) { b.uniqueTargetIsKey = true },
	"uniqueAnyIsKey":        func(b *bugs) { b.uniqueAnyIsKey = true },
	"uniqueOrderTotal":      func(b *bugs) { b.uniqueOrderTotal = true },
	"nestedNameOutward":     func(b *bugs) { b.nestedNameOutward = true },
	"nestedNameArgument":    func(b *bugs) { b.nestedNameArgument = true },
	"nestedNamesLost":       func(b *bugs) { b.nestedNamesLost = true },
	"nestedColumnEnds":      func(b *bugs) { b.nestedColumnEnds = true },
	"nestedScalarOrder":     func(b *bugs) { b.nestedScalarOrder = true },
	"nestedBranchEarly":     func(b *bugs) { b.nestedBranchEarly = true },
	"nestedNotGoesOn":       func(b *bugs) { b.nestedNotGoesOn = true },
	"nestedSpellings":       func(b *bugs) { b.nestedSpellings = true },
	"nestedOrderDropped":    func(b *bugs) { b.nestedOrderDropped = true },
	"nestedAscending":       func(b *bugs) { b.nestedAscending = true },
	"foreignInsertBlind":    func(b *bugs) { b.foreignInsertBlind = true },
	"foreignChildBlind":     func(b *bugs) { b.foreignChildBlind = true },
	"foreignParentBlind":    func(b *bugs) { b.foreignParentBlind = true },
	"foreignDeleteBlind":    func(b *bugs) { b.foreignDeleteBlind = true },
	"foreignNullRefused":    func(b *bugs) { b.foreignNullRefused = true },
	"foreignFirstColumn":    func(b *bugs) { b.foreignFirstColumn = true },
	"foreignPerRow":         func(b *bugs) { b.foreignPerRow = true },
	"foreignNullsNext":      func(b *bugs) { b.foreignNullsNext = true },
	"foreignOneLevel":       func(b *bugs) { b.foreignOneLevel = true },
	"foreignFirstChild":     func(b *bugs) { b.foreignFirstChild = true },
	"foreignNullDeletes":    func(b *bugs) { b.foreignNullDeletes = true },
	"foreignActionsLost":    func(b *bugs) { b.foreignActionsLost = true },
	"foreignActionsCounted": func(b *bugs) { b.foreignActionsCounted = true },
	"foreignTakenFails":     func(b *bugs) { b.foreignTakenFails = true },
	"insertCastJoins":       func(b *bugs) { b.insertCastJoins = true },
	"insertCastInside":      func(b *bugs) { b.insertCastInside = true },
	"insertWidthsFirst":     func(b *bugs) { b.insertWidthsFirst = true },
	"insertWidthsLate":      func(b *bugs) { b.insertWidthsLate = true },
	"insertTableFirst":      func(b *bugs) { b.insertTableFirst = true },
	"insertListLast":        func(b *bugs) { b.insertListLast = true },
	"insertListLate":        func(b *bugs) { b.insertListLate = true },
	"insertFirstRowFirst":   func(b *bugs) { b.insertFirstRowFirst = true },
	"insertCountFirst":      func(b *bugs) { b.insertCountFirst = true },
	"insertTargetFirst":     func(b *bugs) { b.insertTargetFirst = true },
	"insertReturningFirst":  func(b *bugs) { b.insertReturningFirst = true },
	"pinInOr":               func(b *bugs) { b.pinInOr = true },
	"pinLeftOn":             func(b *bugs) { b.pinLeftOn = true },
	"pinIsNull":             func(b *bugs) { b.pinIsNull = true },
	"pinIn":                 func(b *bugs) { b.pinIn = true },
	"pinRange":              func(b *bugs) { b.pinRange = true },
	"pinPaired":             func(b *bugs) { b.pinPaired = true },
	"pinPart":               func(b *bugs) { b.pinPart = true },
	"pinNullable":           func(b *bugs) { b.pinNullable = true },
	"tiedExpression":        func(b *bugs) { b.tiedExpression = true },
	"tiedStandIn":           func(b *bugs) { b.tiedStandIn = true },
	"orderNullable":         func(b *bugs) { b.orderNullable = true },
	"orderFirstColumn":      func(b *bugs) { b.orderFirstColumn = true },
	"orderPlainIndex":       func(b *bugs) { b.orderPlainIndex = true },
	"orderAnyTable":         func(b *bugs) { b.orderAnyTable = true },
	"orderFirstTable":       func(b *bugs) { b.orderFirstTable = true },
	"orderPartShown":        func(b *bugs) { b.orderPartShown = true },
	"orderDistinctAny":      func(b *bugs) { b.orderDistinctAny = true },
	"orderPartitionLeft":    func(b *bugs) { b.orderPartitionLeft = true },
	"orderFirstNamed":       func(b *bugs) { b.orderFirstNamed = true },
	"orderDropped":          func(b *bugs) { b.orderDropped = new(sync.Map) },
	"updateSkipped":         func(b *bugs) { b.updateSkipped = true },
	"updateColumns":         func(b *bugs) { b.updateColumns = true },
	"updateOneLevel":        func(b *bugs) { b.updateOneLevel = true },
	"updateFirstChild":      func(b *bugs) { b.updateFirstChild = true },
	"updateLost":            func(b *bugs) { b.updateLost = true },
	"updateTwice":           func(b *bugs) { b.updateTwice = true },
	"updateCollides":        func(b *bugs) { b.updateCollides = true },
	"updateKept":            func(b *bugs) { b.updateKept = true },
	"updateLoops":           func(b *bugs) { b.updateLoops = true },
	"updateDeletes":         func(b *bugs) { b.updateDeletes = true },
	"updateCounted":         func(b *bugs) { b.updateCounted = true },
	"selectedCascaded":      func(b *bugs) { b.selectedCascaded = true },
	"uniqueFirst":           func(b *bugs) { b.uniqueFirst = true },
	"accessKept":            func(b *bugs) { b.accessKept = true },
	"addedEarly":            func(b *bugs) { b.addedEarly = true },
	"addedUnseen":           func(b *bugs) { b.addedUnseen = true },
	"addedNullable":         func(b *bugs) { b.addedNullable = true },
	"addedDefaultLost":      func(b *bugs) { b.addedDefaultLost = true },
	"dropByPlace":           func(b *bugs) { b.dropByPlace = true },
	"dropFirstHeld":         func(b *bugs) { b.dropFirstHeld = true },
	"renamedReadable":       func(b *bugs) { b.renamedReadable, b.renamed = true, newRenamedNames() },
	"renamedIndexLost":      func(b *bugs) { b.renamedIndexLost, b.renamed = true, newRenamedNames() },
	"renamedUniqueLost":     func(b *bugs) { b.renamedUniqueLost, b.renamed = true, newRenamedNames() },
	"renamedDefaultLost":    func(b *bugs) { b.renamedDefaultLost, b.renamed = true, newRenamedNames() },
	"tableKept":             func(b *bugs) { b.tableKept = true },
	"indexesKept":           func(b *bugs) { b.indexesKept = true },
	"columnsKept":           func(b *bugs) { b.columnsKept = true },
	"defaultKept":           func(b *bugs) { b.defaultKept = true },
	"defaultErrorNull":      func(b *bugs) { b.defaultErrorNull = true },
	"operandsReversed":      func(b *bugs) { b.operandsReversed = true },
	"excludedNoDefault":     func(b *bugs) { b.excludedNoDefault = true },
	"randomOnce":            func(b *bugs) { b.randomOnce = true },
	"randomServes":          func(b *bugs) { b.randomServes = true },
	"countBeforeFilter":     func(b *bugs) { b.countBeforeFilter = true },
	"countDropLast":         func(b *bugs) { b.countDropLast = true },
	"countNoEmptyRow":       func(b *bugs) { b.countNoEmptyRow = true },
	"countOutsideTx":        func(b *bugs) { b.countOutsideTx = true },
	"countArgCountsNull":    func(b *bugs) { b.countArgCountsNull = true },
	"minTakesNull":          func(b *bugs) { b.minTakesNull = true },
	"maxByLength":           func(b *bugs) { b.maxByLength = true },
	"maxDropLast":           func(b *bugs) { b.maxDropLast = true },
	"aggNoCopyWinner":       func(b *bugs) { b.aggNoCopyWinner = true },
	"aggExprFromFirst":      func(b *bugs) { b.aggExprFromFirst = true },
	"aggSubqueryOutsideTx":  func(b *bugs) { b.aggSubqueryOutsideTx = true },
	"aggSubqueryOwnChanges": func(b *bugs) { b.aggSubqueryOwnChanges = true },
	"aggSubqueryNullZero":   func(b *bugs) { b.aggSubqueryNullZero = true },
	"sumPlain":              func(b *bugs) { b.sumPlain = true },
	"sumReverse":            func(b *bugs) { b.sumReverse = true },
	"sumWrap":               func(b *bugs) { b.sumWrap = true },
	"sumFinalOverflow":      func(b *bugs) { b.sumFinalOverflow = true },
	"avgInteger":            func(b *bugs) { b.avgInteger = true },
	"avgCountsNull":         func(b *bugs) { b.avgCountsNull = true },
	"sumEmptyZero":          func(b *bugs) { b.sumEmptyZero = true },
	"groupNull":             func(b *bugs) { b.groupNull = true },
	"groupNullTail":         func(b *bugs) { b.groupNullTail = true },
	"groupFoldText":         func(b *bugs) { b.groupFoldText = true },
	"groupTrimBlob":         func(b *bugs) { b.groupTrimBlob = true },
	"groupCarry":            func(b *bugs) { b.groupCarry = true },
	"groupDropFirst":        func(b *bugs) { b.groupDropFirst = true },
	"groupDropLast":         func(b *bugs) { b.groupDropLast = true },
	"groupHavingLate":       func(b *bugs) { b.groupHavingLate = true },
	"groupHavingNull":       func(b *bugs) { b.groupHavingNull = true },
	"groupHavingZero":       func(b *bugs) { b.groupHavingZero = true },
	"groupLimitRejected":    func(b *bugs) { b.groupLimitRejected = true },
	"groupErrorFirst":       func(b *bugs) { b.groupErrorFirst = true },
	"groupScalarFirst":      func(b *bugs) { b.groupScalarFirst = true },
	"groupScalarOutside":    func(b *bugs) { b.groupScalarOutside = true },
	"groupRankReverse":      func(b *bugs) { b.groupRankReverse = true },
	"groupRankNull":         func(b *bugs) { b.groupRankNull = true },
	"groupRankSecond":       func(b *bugs) { b.groupRankSecond = true },
	"groupRankAlias":        func(b *bugs) { b.groupRankAlias = true },
	"groupRankLimitFirst":   func(b *bugs) { b.groupRankLimitFirst = true },
	"groupRankShort":        func(b *bugs) { b.groupRankShort = true },
	"groupRankZero":         func(b *bugs) { b.groupRankZero = true },
	"groupRankExpr":         func(b *bugs) { b.groupRankExpr = true },
	"groupSignedZero":       func(b *bugs) { b.groupSignedZero = true },
	"groupLastKey":          func(b *bugs) { b.groupLastKey = true },
	"groupUnstable":         func(b *bugs) { b.groupUnstable = true },
	"groupHavingIgnored":    func(b *bugs) { b.groupHavingIgnored = true },
	"groupKeyLate":          func(b *bugs) { b.groupKeyLate = true },
	"groupRankLast":         func(b *bugs) { b.groupRankLast = true },
	"joinUnmatchedLost":     func(b *bugs) { b.joinUnmatchedLost = true },
	"joinNullsAlways":       func(b *bugs) { b.joinNullsAlways = true },
	"joinOnFilters":         func(b *bugs) { b.joinOnFilters = true },
	"joinWhereMatches":      func(b *bugs) { b.joinWhereMatches = true },
	"joinFalseEmpties":      func(b *bugs) { b.joinFalseEmpties = true },
	"joinInnerBackward":     func(b *bugs) { b.joinInnerBackward = true },
	"joinOuterDirection":    func(b *bugs) { b.joinOuterDirection = true },
	"joinNullKeySkips":      func(b *bugs) { b.joinNullKeySkips = true },
	"joinNullEquals":        func(b *bugs) { b.joinNullEquals = true },
	"joinSecondMatch":       func(b *bugs) { b.joinSecondMatch = true },
	"joinMatchKept":         func(b *bugs) { b.joinMatchKept = true },
	"aliasSorted":           func(b *bugs) { b.aliasSorted = true },
	"joinLookupKept":        func(b *bugs) { b.joinLookupKept = true },
	"readsPastLimit":        func(b *bugs) { b.readsPastLimit = true },
	"joinKeyKept":           func(b *bugs) { b.joinKeyKept = true },
	"joinWhereFirst":        func(b *bugs) { b.joinWhereFirst = true },
	"joinLimitFirst":        func(b *bugs) { b.joinLimitFirst = true },
	"joinUncharged":         func(b *bugs) { b.joinUncharged = true },
	"distinctLimitFirst":    func(b *bugs) { b.distinctLimitFirst = true },
	"distinctUnsorted":      func(b *bugs) { b.distinctUnsorted = true },
	"distinctLastLeftOut":   func(b *bugs) { b.distinctLastLeftOut = true },
	"distinctShowsLast":     func(b *bugs) { b.distinctShowsLast = true },
	"distinctKeyDropsJoin":  func(b *bugs) { b.distinctKeyDropsJoin = true },
	"distinctIndexUnique":   func(b *bugs) { b.distinctIndexUnique = true },
	"distinctEvicts":        func(b *bugs) { b.distinctEvicts = true },
	"distinctEveryRow":      func(b *bugs) { b.distinctEveryRow = true },
	"distinctSubquery":      func(b *bugs) { b.distinctSubquery = true },
	"distinctOutsideTaken":  func(b *bugs) { b.distinctOutsideTaken = true },
	"distinctNulls":         func(b *bugs) { b.distinctNulls = true },
	"windowCountAfterLimit": func(b *bugs) { b.windowCountAfterLimit = true },
	"windowCountUnfiltered": func(b *bugs) { b.windowCountUnfiltered = true },
	"windowCountRunning":    func(b *bugs) { b.windowCountRunning = true },
	"windowCountGroupRows":  func(b *bugs) { b.windowCountGroupRows = true },
	"windowPartitionLost":   func(b *bugs) { b.windowPartitionLost = true },
	"windowPartitionNull":   func(b *bugs) { b.windowPartitionNull = true },
	"windowRestartAlways":   func(b *bugs) { b.windowRestartAlways = true },
	"windowStatementOrder":  func(b *bugs) { b.windowStatementOrder = true },
	"windowOutputOrder":     func(b *bugs) { b.windowOutputOrder = true },
	"windowDescAscends":     func(b *bugs) { b.windowDescAscends = true },
	"windowBodyScanned":     func(b *bugs) { b.windowBodyScanned = true },
	"meetsTaken":            func(b *bugs) { b.meetsTaken = true },
	"meetsInKey":            func(b *bugs) { b.meetsInKey = true },
	"meetsUnmoved":          func(b *bugs) { b.meetsUnmoved = true },
	"meetsUnion":            func(b *bugs) { b.meetsUnion = true },
	"meetsArms":             func(b *bugs) { b.meetsArms = true },
	"windowNullsLast":       func(b *bugs) { b.windowNullsLast = true },
	"windowSecondShared":    func(b *bugs) { b.windowSecondShared = true },
	"windowUncharged":       func(b *bugs) { b.windowUncharged = true },

	"countDistinctNull":       func(b *bugs) { b.countDistinctNull = true },
	"countDistinctIgnored":    func(b *bugs) { b.countDistinctIgnored = true },
	"countDistinctNeighbors":  func(b *bugs) { b.countDistinctNeighbors = true },
	"countDistinctShared":     func(b *bugs) { b.countDistinctShared = true },
	"countDistinctZeros":      func(b *bugs) { b.countDistinctZeros = true },
	"countDistinctKeepSet":    func(b *bugs) { b.countDistinctKeepSet = true },
	"countDistinctFirstGroup": func(b *bugs) { b.countDistinctFirstGroup = true },
	"timePerExpression":       func(b *bugs) { b.timePerExpression = true },
	"timePerRow":              func(b *bugs) { b.timePerRow = true },
	"timePerSubquery":         func(b *bugs) { b.timePerSubquery = true },
	"timeKept":                func(b *bugs) { b.timeKept = true },
	"timeOfTx":                func(b *bugs) { b.timeOfTx = true },
	"timeLocal":               func(b *bugs) { b.timeLocal = true },
	"timeRounded":             func(b *bugs) { b.timeRounded = true },
	"timeWholeSeconds":        func(b *bugs) { b.timeWholeSeconds = true },
	"timeWithDate":            func(b *bugs) { b.timeWithDate = true },
	"timeYearUnsigned":        func(b *bugs) { b.timeYearUnsigned = true },
	"timeDefaultFrozen":       func(b *bugs) { b.timeDefaultFrozen = true },
	"timePerDefault":          func(b *bugs) { b.timePerDefault = true },
	"rowsDefaultOnce":         func(b *bugs) { b.rowsDefaultOnce = true },
	"rowsKeptOnError":         func(b *bugs) { b.rowsKeptOnError = true },
	"rowsLastLost":            func(b *bugs) { b.rowsLastLost = true },
	"rowsReversed":            func(b *bugs) { b.rowsReversed = true },
	"rowsBlind":               func(b *bugs) { b.rowsBlind = true },
	"rowsReturnedOnce":        func(b *bugs) { b.rowsReturnedOnce = true },
	"rowsNotNullFirst":        func(b *bugs) { b.rowsNotNullFirst = true },
	"rowsTypeOfFirst":         func(b *bugs) { b.rowsTypeOfFirst = true },
	"rowsAllCounted":          func(b *bugs) { b.rowsAllCounted = true },
	"rowsNothingStops":        func(b *bugs) { b.rowsNothingStops = true },
	"orServes":                func(b *bugs) { b.orServes = true },
	"orFlat":                  func(b *bugs) { b.orFlat = true },
	"orBothSides":             func(b *bugs) { b.orBothSides = true },
	"orErrorLost":             func(b *bugs) { b.orErrorLost = true },
	"orNullEnds":              func(b *bugs) { b.orNullEnds = true },
	"orFalseEnds":             func(b *bugs) { b.orFalseEnds = true },
	"orLastFilters":           func(b *bugs) { b.orLastFilters = true },
	"orOuterLoop":             func(b *bugs) { b.orOuterLoop = true },
	"orOnWhere":               func(b *bugs) { b.orOnWhere = true },
	"orEager":                 func(b *bugs) { b.orEager = true },
	"inNullForgotten":         func(b *bugs) { b.inNullForgotten = true },
	"inNullFound":             func(b *bugs) { b.inNullFound = true },
	"inEmptyNull":             func(b *bugs) { b.inEmptyNull = true },
	"inOwnChanges":            func(b *bugs) { b.inOwnChanges = true },
	"inUncharged":             func(b *bugs) { b.inUncharged = true },
	"inDuplicates":            func(b *bugs) { b.inDuplicates = true },
	"inValueOrder":            func(b *bugs) { b.inValueOrder = true },
	"inFirstColumn":           func(b *bugs) { b.inFirstColumn = true },
	"inKept":                  func(b *bugs) { b.inKept = true },
	"inLimitDropped":          func(b *bugs) { b.inLimitDropped = true },
	"inErrorLost":             func(b *bugs) { b.inErrorLost = true },
	"inHavingEarly":           func(b *bugs) { b.inHavingEarly = true },
	"lateralOnce":             func(b *bugs) { b.lateralOnce = true },
	"lateralPrevious":         func(b *bugs) { b.lateralPrevious = true },
	"lateralNullMatches":      func(b *bugs) { b.lateralNullMatches = true },
	"lateralNullExists":       func(b *bugs) { b.lateralNullExists = true },
	"lateralTurned":           func(b *bugs) { b.lateralTurned = true },
	"lateralOutward":          func(b *bugs) { b.lateralOutward = true },
	"lateralCommitted":        func(b *bugs) { b.lateralCommitted = true },
	"lateralUncharged":        func(b *bugs) { b.lateralUncharged = true },
	"lateralKeepsCharge":      func(b *bugs) { b.lateralKeepsCharge = true },
	"lateralRowKept":          func(b *bugs) { b.lateralRowKept = true },
	"lateralFirstTaken":       func(b *bugs) { b.lateralFirstTaken = true },
	"lateralEager":            func(b *bugs) { b.lateralEager = true },

	"choiceEager":    func(b *bugs) { b.choiceEager = true },
	"coalesceLast":   func(b *bugs) { b.coalesceLast = true },
	"ifnullTurned":   func(b *bugs) { b.ifnullTurned = true },
	"nullifSecond":   func(b *bugs) { b.nullifSecond = true },
	"caseLastTrue":   func(b *bugs) { b.caseLastTrue = true },
	"caseNullTrue":   func(b *bugs) { b.caseNullTrue = true },
	"caseElseZero":   func(b *bugs) { b.caseElseZero = true },
	"caseNullsEqual": func(b *bugs) { b.caseNullsEqual = true },
	"caseFirstType":  func(b *bugs) { b.caseFirstType = true },

	"bodyConditionDropped":      func(b *bugs) { b.bodyConditionDropped = true },
	"bodyConditionLast":         func(b *bugs) { b.bodyConditionLast = true },
	"bodyConditionBeforeLimit":  func(b *bugs) { b.bodyConditionBeforeLimit = true },
	"bodyLimitLate":             func(b *bugs) { b.bodyLimitLate = true },
	"bodyConditionInGroup":      func(b *bugs) { b.bodyConditionInGroup = true },
	"bodyListByName":            func(b *bugs) { b.bodyListByName = true },
	"bodyShadowIgnored":         func(b *bugs) { b.bodyShadowIgnored = true },
	"bodyTurned":                func(b *bugs) { b.bodyTurned = true },
	"bodyUncharged":             func(b *bugs) { b.bodyUncharged = true },
	"bodyStarts":                func(b *bugs) { b.bodyStarts = true },
	"bodyTiesTaken":             func(b *bugs) { b.bodyTiesTaken = true },
	"carriedItemsLost":          func(b *bugs) { b.carriedItemsLost = true },
	"differenceUnsigned":        func(b *bugs) { b.differenceUnsigned = true },
	"callsTaken":                func(b *bugs) { b.callsTaken = true },
	"callsRefused":              func(b *bugs) { b.callsRefused = true },
	"groupRepeatedOnce":         func(b *bugs) { b.groupRepeatedOnce = true },
	"unionAllLast":              func(b *bugs) { b.unionAllLast = true },
	"sumsOneOrder":              func(b *bugs) { b.sumsOneOrder = true },
	"callOrderIgnored":          func(b *bugs) { b.callOrderIgnored = true },
	"callOrderTurned":           func(b *bugs) { b.callOrderTurned = true },
	"callOrderTied":             func(b *bugs) { b.callOrderTied = true },
	"callOrderMixed":            func(b *bugs) { b.callOrderMixed = true },
	"callOrderFreeInSubquery":   func(b *bugs) { b.callOrderFreeInSubquery = true },
	"callOrderFreeInJoin":       func(b *bugs) { b.callOrderFreeInJoin = true },
	"callOrderFreeInBody":       func(b *bugs) { b.callOrderFreeInBody = true },
	"callOrderFreeBesideWindow": func(b *bugs) { b.callOrderFreeBesideWindow = true },
	"callOrderFreeInHaving":     func(b *bugs) { b.callOrderFreeInHaving = true },
	"callOrderFreeInOrder":      func(b *bugs) { b.callOrderFreeInOrder = true },
	"longGroupsRefused":         func(b *bugs) { b.longGroupsRefused = true },
	"longGroupsGiven":           func(b *bugs) { b.longGroupsGiven = true },
	"unionsJoined":              func(b *bugs) { b.unionsJoined = true },
	"unionKeeps":                func(b *bugs) { b.unionKeeps = true },
	"unionWithinArms":           func(b *bugs) { b.unionWithinArms = true },
	"unionNulls":                func(b *bugs) { b.unionNulls = true },
	"unionAllDrops":             func(b *bugs) { b.unionAllDrops = true },
	"unionLastNames":            func(b *bugs) { b.unionLastNames = true },
	"unionTurned":               func(b *bugs) { b.unionTurned = true },
	"unionErrorLost":            func(b *bugs) { b.unionErrorLost = true },
	"unionLimitPerArm":          func(b *bugs) { b.unionLimitPerArm = true },
	"unionOrderFirst":           func(b *bugs) { b.unionOrderFirst = true },
	"unionUncharged":            func(b *bugs) { b.unionUncharged = true },
	"paramRepeated":             func(b *bugs) { b.paramRepeated = true },
	"paramAppearance":           func(b *bugs) { b.paramAppearance = true },
	"paramFolded":               func(b *bugs) { b.paramFolded = true },
	"paramPacked":               func(b *bugs) { b.paramPacked = true },
	"paramNamesUnread":          func(b *bugs) { b.paramNamesUnread = true },
	"paramMissingNull":          func(b *bugs) { b.paramMissingNull = true },
	"paramUnknownTaken":         func(b *bugs) { b.paramUnknownTaken = true },
	"paramTwiceLast":            func(b *bugs) { b.paramTwiceLast = true },
	"paramMixed":                func(b *bugs) { b.paramMixed = true },
	"paramPrefixes":             func(b *bugs) { b.paramPrefixes = true },
	"paramOuterCollides":        func(b *bugs) { b.paramOuterCollides = true },
	"forwardBackward":           func(b *bugs) { b.forwardBackward = true },
	"zeroSignLost":              func(b *bugs) { b.zeroSignLost = true },
	"randomSettled":             func(b *bugs) { b.randomSettled = true },
	"randomRepeats":             func(b *bugs) { b.randomRepeats = true },
	"numberAlone":               func(b *bugs) { b.numberAlone = true },
	"openTable":                 func(b *bugs) { b.openTable = true },
	"openBody":                  func(b *bugs) { b.openBody = true },
	"openJoin":                  func(b *bugs) { b.openJoin = true },
	"openGroup":                 func(b *bugs) { b.openGroup = true },
	"openDistinct":              func(b *bugs) { b.openDistinct = true },
	"openCompound":              func(b *bugs) { b.openCompound = true },
	"sequenceCompared":          func(b *bugs) { b.sequenceCompared = true },
	"sequenceLeftFree":          func(b *bugs) { b.sequenceLeftFree = true },
	"sequenceGroupPart":         func(b *bugs) { b.sequenceGroupPart = true },
	"sequenceRedrawn":           func(b *bugs) { b.sequenceRedrawn = true },
	"sequenceSideNull":          func(b *bugs) { b.sequenceSideNull = true },
	"sequenceTwice":             func(b *bugs) { b.sequenceTwice = true },
	"sequenceTurned":            func(b *bugs) { b.sequenceTurned = true },
	"joinedPerRow":              func(b *bugs) { b.joinedPerRow = true },
	"joinedTwice":               func(b *bugs) { b.joinedTwice = true },
	"joinedTwoStates":           func(b *bugs) { b.joinedTwoStates = true },
	"joinedLimitLate":           func(b *bugs) { b.joinedLimitLate = true },
	"joinedUnmatchedLost":       func(b *bugs) { b.joinedUnmatchedLost = true },
	"joinedUnmatchedTwice":      func(b *bugs) { b.joinedUnmatchedTwice = true },
	"joinedAcross":              func(b *bugs) { b.joinedAcross = true },
	"joinedWindowLate":          func(b *bugs) { b.joinedWindowLate = true },
	"joinedGroupsSplit":         func(b *bugs) { b.joinedGroupsSplit = true },
	"joinedNullsMatch":          func(b *bugs) { b.joinedNullsMatch = true },
	"joinedLazy":                func(b *bugs) { b.joinedLazy = true },
	"joinedUncharged":           func(b *bugs) { b.joinedUncharged = true },
	"bodyWindowMerged":          func(b *bugs) { b.bodyWindowMerged = true },
	"bodyNumberOnce":            func(b *bugs) { b.bodyNumberOnce = true },
	"bodyTotalLimited":          func(b *bugs) { b.bodyTotalLimited = true },
	"bodyRandomTwice":           func(b *bugs) { b.bodyRandomTwice = true },
	"bodyRandomWritten":         func(b *bugs) { b.bodyRandomWritten = true },
	"bodyRandomOnce":            func(b *bugs) { b.bodyRandomOnce = true },
	"carriedLazy":               func(b *bugs) { b.carriedLazy = true },
	"carriedLate":               func(b *bugs) { b.carriedLate = true },
	"carriedUnnamed":            func(b *bugs) { b.carriedUnnamed = true },
	"carriedTermsLost":          func(b *bugs) { b.carriedTermsLost = true },
	"carriedOnce":               func(b *bugs) { b.carriedOnce = true },
	"carriedErrorLost":          func(b *bugs) { b.carriedErrorLost = true },
	"carriedUnfiltered":         func(b *bugs) { b.carriedUnfiltered = true },
	"carriedGroupFirst":         func(b *bugs) { b.carriedGroupFirst = true },
	"carriedGroupWritten":       func(b *bugs) { b.carriedGroupWritten = true },
	"carriedGroupEvery":         func(b *bugs) { b.carriedGroupEvery = true },
	"carriedBeforeHaving":       func(b *bugs) { b.carriedBeforeHaving = true },

	"returningOld":          func(b *bugs) { b.returningOld = true },
	"returningGone":         func(b *bugs) { b.returningGone = true },
	"returningNothing":      func(b *bugs) { b.returningNothing = true },
	"returningClock":        func(b *bugs) { b.returningClock = true },
	"returningDrawsOnce":    func(b *bugs) { b.returningDrawsOnce = true },
	"returningErrorKept":    func(b *bugs) { b.returningErrorKept = true },
	"returningErrorLate":    func(b *bugs) { b.returningErrorLate = true },
	"returningDivisionNull": func(b *bugs) { b.returningDivisionNull = true },
	"returningConstantLate": func(b *bugs) { b.returningConstantLate = true },
	"returningPartEarly":    func(b *bugs) { b.returningPartEarly = true },
	"returningLikeEarly":    func(b *bugs) { b.returningLikeEarly = true },
	"returningExecBlind":    func(b *bugs) { b.returningExecBlind = true },
	"returningAliasLost":    func(b *bugs) { b.returningAliasLost = true },
	"returningWholeReal":    func(b *bugs) { b.returningWholeReal = true },
	"returningStarLast":     func(b *bugs) { b.returningStarLast = true },

	"chainNullsSurvive":   func(b *bugs) { b.chainNullsSurvive = true },
	"chainEarlierRow":     func(b *bugs) { b.chainEarlierRow = true },
	"chainMiddleBackward": func(b *bugs) { b.chainMiddleBackward = true },
	"chainUnmatchedTwice": func(b *bugs) { b.chainUnmatchedTwice = true },
	"chainConditionLate":  func(b *bugs) { b.chainConditionLate = true },
	"chainProbeShifted":   func(b *bugs) { b.chainProbeShifted = true },
	"chainMatchShared":    func(b *bugs) { b.chainMatchShared = true },
	"chainOnFilters":      func(b *bugs) { b.chainOnFilters = true },
	"chainOnMatches":      func(b *bugs) { b.chainOnMatches = true },
	"chainOrderCrossed":   func(b *bugs) { b.chainOrderCrossed = true },
	"chainLaterOnFirst":   func(b *bugs) { b.chainLaterOnFirst = true },

	"selectedReadsOwn":      func(b *bugs) { b.selectedReadsOwn = true },
	"selectedPartial":       func(b *bugs) { b.selectedPartial = true },
	"selectedByName":        func(b *bugs) { b.selectedByName = true },
	"selectedReversed":      func(b *bugs) { b.selectedReversed = true },
	"selectedUncharged":     func(b *bugs) { b.selectedUncharged = true },
	"selectedReturningOpen": func(b *bugs) { b.selectedReturningOpen = true },
	"selectedDefaultNull":   func(b *bugs) { b.selectedDefaultNull = true },
	"selectedUnchecked":     func(b *bugs) { b.selectedUnchecked = true },
	"selectedDeduplicated":  func(b *bugs) { b.selectedDeduplicated = true },
	"selectedCounted":       func(b *bugs) { b.selectedCounted = true },
	"selectedUnordered":     func(b *bugs) { b.selectedUnordered = true },

	"valuesTimePerRow":       func(b *bugs) { b.valuesTimePerRow = true },
	"valuesTimeApart":        func(b *bugs) { b.valuesTimeApart = true },
	"valuesRandomOnce":       func(b *bugs) { b.valuesRandomOnce = true },
	"valuesAllFirst":         func(b *bugs) { b.valuesAllFirst = true },
	"valuesUnchecked":        func(b *bugs) { b.valuesUnchecked = true },
	"valuesExcludedNull":     func(b *bugs) { b.valuesExcludedNull = true },
	"valuesArgumentsOfFirst": func(b *bugs) { b.valuesArgumentsOfFirst = true },
	"valuesErrorNull":        func(b *bugs) { b.valuesErrorNull = true },
	"valuesKeptOnError":      func(b *bugs) { b.valuesKeptOnError = true },
	"valuesDefaultForNull":   func(b *bugs) { b.valuesDefaultForNull = true },

	"negativeInserted":   func(b *bugs) { b.negativeInserted = true },
	"negativeDefault":    func(b *bugs) { b.negativeDefault = true },
	"negativeSelected":   func(b *bugs) { b.negativeSelected = true },
	"negativeUpdated":    func(b *bugs) { b.negativeUpdated = true },
	"negativeUpserted":   func(b *bugs) { b.negativeUpserted = true },
	"groupZeroFirst":     func(b *bugs) { b.groupZeroFirst = true },
	"extremumZeroFirst":  func(b *bugs) { b.extremumZeroFirst = true },
	"distinctZeroFirst":  func(b *bugs) { b.distinctZeroFirst = true },
	"unionZeroFirst":     func(b *bugs) { b.unionZeroFirst = true },
	"tiesZeroFirst":      func(b *bugs) { b.tiesZeroFirst = true },
	"limitZeroFirst":     func(b *bugs) { b.limitZeroFirst = true },
	"limitZeroHeld":      func(b *bugs) { b.limitZeroHeld = true },
	"numbersZeroFirst":   func(b *bugs) { b.numbersZeroFirst = true },
	"groupTiesZeroFirst": func(b *bugs) { b.groupTiesZeroFirst = true },
	"openZeroEager":      func(b *bugs) { b.openZeroEager = true },
	"storedSigned":       func(b *bugs) { b.storedSigned = true },

	"nameOnFirst":       func(b *bugs) { b.nameOnFirst = true },
	"nameGroupAlias":    func(b *bugs) { b.nameGroupAlias = true },
	"nameOrderColumn":   func(b *bugs) { b.nameOrderColumn = true },
	"nameFromZero":      func(b *bugs) { b.nameFromZero = true },
	"nameValuePosition": func(b *bugs) { b.nameValuePosition = true },
	"nameTableColumns":  func(b *bugs) { b.nameTableColumns = true },
	"nameStarOne":       func(b *bugs) { b.nameStarOne = true },
	"nameOneSpelling":   func(b *bugs) { b.nameOneSpelling = true },
	"nameStarLast":      func(b *bugs) { b.nameStarLast = true },
	"namePendingLost":   func(b *bugs) { b.namePendingLost = true },
	"nameAmbiguous":     func(b *bugs) { b.nameAmbiguous = true },
	"nameGroupRange":    func(b *bugs) { b.nameGroupRange = true },

	"likeCase":          func(b *bugs) { b.likeCase = true },
	"likeFoldsAll":      func(b *bugs) { b.likeFoldsAll = true },
	"likeByte":          func(b *bugs) { b.likeByte = true },
	"likePercentOne":    func(b *bugs) { b.likePercentOne = true },
	"likeEscapeIgnored": func(b *bugs) { b.likeEscapeIgnored = true },
	"likeEscapeAny":     func(b *bugs) { b.likeEscapeAny = true },
	"likeNullFalse":     func(b *bugs) { b.likeNullFalse = true },
	"likeSwapped":       func(b *bugs) { b.likeSwapped = true },
	"likeNumber":        func(b *bugs) { b.likeNumber = true },
	"likePrefix":        func(b *bugs) { b.likePrefix = true },

	"lengthBytes":  func(b *bugs) { b.lengthBytes = true },
	"substrZero":   func(b *bugs) { b.substrZero = true },
	"substrStart":  func(b *bugs) { b.substrStart = true },
	"upperUnicode": func(b *bugs) { b.upperUnicode = true },
	"trimSpaces":   func(b *bugs) { b.trimSpaces = true },
	"replaceEmpty": func(b *bugs) { b.replaceEmpty = true },
	"castRounds":   func(b *bugs) { b.castRounds = true },
	"castHex":      func(b *bugs) { b.castHex = true },
	"lowerUnicode": func(b *bugs) { b.lowerUnicode = true },
	"hexLower":     func(b *bugs) { b.hexLower = true },
	"hexNull":      func(b *bugs) { b.hexNull = true },
	"concatTurned": func(b *bugs) { b.concatTurned = true },
	"concatNull":   func(b *bugs) { b.concatNull = true },
	"instrBytes":   func(b *bugs) { b.instrBytes = true },
	"nullArgument": func(b *bugs) { b.nullArgument = true },
	"extremeNull":  func(b *bugs) { b.extremeNull = true },
	"roundEven":    func(b *bugs) { b.roundEven = true },

	"schemaDroppedKept":       func(b *bugs) { b.schemaDroppedKept = true },
	"schemaOwnerNext":         func(b *bugs) { b.schemaOwnerNext = true },
	"schemaOwnerFolded":       func(b *bugs) { b.schemaOwnerFolded = true },
	"schemaAutomaticMissing":  func(b *bugs) { b.schemaAutomaticMissing = true },
	"schemaAutomaticNumbered": func(b *bugs) { b.schemaAutomaticNumbered = true },
	"schemaKeyListed":         func(b *bugs) { b.schemaKeyListed = true },
	"schemaOutside":           func(b *bugs) { b.schemaOutside = true },
	"schemaRolledBack":        func(b *bugs) { b.schemaRolledBack = true },
	"resolvedDrop":            func(b *bugs) { b.resolvedDrop = true },
	"resolvedPartIndex":       func(b *bugs) { b.resolvedPartIndex = true },
	"resolvedTypes":           func(b *bugs) { b.resolvedTypes = true },
	"resolvedCheck":           func(b *bugs) { b.resolvedCheck = true },
	"resolvedItems":           func(b *bugs) { b.resolvedItems = true },
	"resolvedIndexKept":       func(b *bugs) { b.resolvedIndexKept = true },
	"resolvedTableKept":       func(b *bugs) { b.resolvedTableKept = true },
	"resolvedLent":            func(b *bugs) { b.resolvedLent = true },
	"resolvedRolledBack":      func(b *bugs) { b.resolvedRolledBack = true },
	"resolvedRefusal":         func(b *bugs) { b.resolvedRefusal = true },
	"resolvedValues":          func(b *bugs) { b.resolvedValues = true },
	"resolvedLimit":           func(b *bugs) { b.resolvedLimit = true },
	"resolvedLengths":         func(b *bugs) { b.resolvedLengths = true },
	"schemaStale":             func(b *bugs) { b.schemaStale = true },
	"schemaBoundOpen":         func(b *bugs) { b.schemaBoundOpen = true },
	"schemaOrderFirst":        func(b *bugs) { b.schemaOrderFirst = true },

	"jsonComma":         func(b *bugs) { b.jsonComma = true },
	"jsonFirstName":     func(b *bugs) { b.jsonFirstName = true },
	"jsonMalformedNull": func(b *bugs) { b.jsonMalformedNull = true },
	"jsonLastOff":       func(b *bugs) { b.jsonLastOff = true },
	"jsonSplitName":     func(b *bugs) { b.jsonSplitName = true },
	"jsonMissingNull":   func(b *bugs) { b.jsonMissingNull = true },
	"jsonSpace":         func(b *bugs) { b.jsonSpace = true },
	"jsonCanonical":     func(b *bugs) { b.jsonCanonical = true },
	"jsonEscaped":       func(b *bugs) { b.jsonEscaped = true },
	"jsonNullText":      func(b *bugs) { b.jsonNullText = true },
	"jsonTrueAny":       func(b *bugs) { b.jsonTrueAny = true },
	"jsonWide":          func(b *bugs) { b.jsonWide = true },
}

// The names of the event and of its attributes, for the tests of the telemetry.
const (
	EventStatement   = eventStatement
	AttrKind         = attrKind
	AttrRenamedTo    = attrRenamedTo
	AttrTable        = attrTable
	AttrSQL          = attrSQL
	AttrRows         = attrRows
	AttrFailedRow    = attrInsertFailedRow
	AttrAccess       = attrAccess
	AttrInLookups    = attrInLookups
	AttrIndex        = attrIndex
	AttrOrderUnique  = attrOrderUnique
	AttrOrder        = attrOrder
	AttrRowsRead     = attrRowsRead
	AttrReads        = attrReads
	AttrPosition     = attrPosition
	AttrParent       = attrParent
	AttrOutcome      = attrOutcome
	AttrError        = attrError
	AttrCode         = attrCode
	AttrExtendedCode = attrExtendedCode
	AttrDuration     = attrDuration
	AttrNothing      = attrNothing
)

// FromCore is [fromCore].
var FromCore = fromCore

// BreakColumn plants a bug in the open write transaction. Reads of table omit the given column,
// or reuse its value between rows if reuse. Other tables keep their own columns.
func (c *Conn) BreakColumn(table string, column int, reuse bool) {
	c.tx.write = brokenColumn{writeTx: c.tx.write, name: table, column: column, reuse: reuse}
}

type brokenColumn struct {
	writeTx
	name   string
	column int
	reuse  bool
}

func (b brokenColumn) omit(ctx context.Context, columns []int) []int {
	if columns == nil {
		t, err := b.table(ctx, b.name)
		if err != nil {
			panic(err)
		}
		for i := range t.GetColumns() {
			columns = append(columns, i)
		}
	}
	return slices.DeleteFunc(slices.Clone(columns), func(i int) bool { return i == b.column })
}

func (b brokenColumn) get(ctx context.Context, name string, key []*s4qlpb.Value, columns []int) ([]*s4qlpb.Value, error) {
	if name == b.name && !b.reuse {
		columns = b.omit(ctx, columns)
	}
	return b.writeTx.get(ctx, name, key, columns)
}

func (b brokenColumn) scan(ctx context.Context, name string, scan core.IndexScan) cursor {
	if name != b.name {
		return b.writeTx.scan(ctx, name, scan)
	}
	if b.reuse {
		return &reusedColumn{cursor: b.writeTx.scan(ctx, name, scan), column: b.column}
	}
	scan.Columns = b.omit(ctx, scan.Columns)
	return b.writeTx.scan(ctx, name, scan)
}

type reusedColumn struct {
	cursor
	column int
	value  s4qlpb.Value
	blob   []byte
}

func (r *reusedColumn) next() ([]*s4qlpb.Value, error) {
	row, err := r.cursor.next()
	if row != nil && row[r.column] != nil {
		overwriteValue(&r.value, row[r.column], &r.blob)
		row[r.column] = &r.value
	}
	return row, err
}

// WithoutTexts runs f without looking up or keeping a text. The test
// must have exclusive use of the engine.
func (e *Engine) WithoutTexts(f func()) {
	old := e.keepsTexts
	e.keepsTexts = false
	defer func() { e.keepsTexts = old }()
	f()
}

// StatementSets counts the sets that wait for the statement to close.
func (r *Rows) StatementSets() int { return len(r.report.sets) }

// PoisonRows overwrites every borrowed row of the open write transaction before the next
// step and at close. An optional fault names the keeper that wrongly shares a buffer.
// The connection must have exclusive use of the engine.
func (c *Conn) PoisonRows(count *int, fault string) func() {
	before, keeps, tx := c.e.bugs, c.e.keepsTexts, c.tx.write
	if fault != "" {
		c.e.keepsTexts = false
	}
	c.e.bugs.aliasGroup = fault == "group"
	c.e.bugs.aliasSpool = fault == "spool"
	c.e.bugs.aliasBody = fault == "body"
	c.e.bugs.aliasPartition = fault == "window"
	c.e.bugs.aliasSorted = fault == "pairs"
	c.tx.write = poisonReader{writeTx: tx, count: count, force: fault == "cursor" || fault == "sort"}
	return func() { c.e.bugs, c.e.keepsTexts, c.tx.write = before, keeps, tx }
}

// PoisonReads does for every read transaction that begins later what [Conn.PoisonRows] does for the open write transaction, also for
// the rows of the lookups of a join. Call it before the first connection reads. It gives what it counts.
func (e *Engine) PoisonReads() *ReadCounts {
	p := &poisonDB{database: e.db}
	e.db = p
	return &p.counts
}

// ReadCounts are the numbers of the rows that were poisoned, of those that a scan read ahead and did not give, as
// [core.Cursor.Dropped] counts them once it is closed, and of the scans that lent their rows and read none ahead.
type ReadCounts struct {
	Poisoned, Dropped, OneByOne atomic.Int64
}

type poisonDB struct {
	database
	counts ReadCounts
}

func (d *poisonDB) reader(ctx context.Context) (readConn, error) {
	c, err := d.database.reader(ctx)
	return poisonConn{c, &d.counts}, err
}

type poisonConn struct {
	readConn
	counts *ReadCounts
}

func (c poisonConn) read(ctx context.Context) (readTx, error) {
	tx, err := c.readConn.read(ctx)
	if err != nil {
		return nil, err
	}
	return poisonReadTx{tx, c.counts}, nil
}

type poisonReadTx struct {
	readTx
	counts *ReadCounts
}

func (r poisonReadTx) scan(ctx context.Context, name string, s core.IndexScan) cursor {
	return r.poisoned(r.readTx.scan(ctx, name, s))
}

func (r poisonReadTx) lookups(ctx context.Context, name string) lookups {
	l := r.readTx.(coreReadTx).lookups(ctx, name)
	if l == nil {
		return nil
	}
	return r.poisoned(l)
}

func (r poisonReadTx) poisoned(c cursor) *poisonCursor {
	return &poisonCursor{cursor: c, add: func() { r.counts.Poisoned.Add(1) }, lent: func(a ahead) {
		if a.first == 0 {
			r.counts.OneByOne.Add(1)
		}
	}, ended: func() {
		if c, ok := c.(coreCursor); ok {
			r.counts.Dropped.Add(c.c.Dropped())
		}
	}}
}

type poisonReader struct {
	writeTx
	count *int
	force bool
}

func (r poisonReader) scan(ctx context.Context, name string, s core.IndexScan) cursor {
	c := &poisonCursor{cursor: r.writeTx.scan(ctx, name, s), add: func() { *r.count++ }}
	if r.force {
		c.lend(oneByOne)
	}
	return c
}

type poisonCursor struct {
	cursor
	add func()
	// lent is called when the cursor lends its rows, or is nil.
	lent func(a ahead)
	// ended is called at the first close, or is nil.
	ended func()
	reuse bool
	last  []*s4qlpb.Value
}

func (c *poisonCursor) lend(a ahead) {
	if r, ok := c.cursor.(lender); ok {
		r.lend(a)
		c.reuse = true
		if c.lent != nil {
			c.lent(a)
		}
	}
}

func (c *poisonCursor) again(s core.IndexScan) {
	c.poison()
	c.cursor.(lookups).again(s)
}

func (c *poisonCursor) next() ([]*s4qlpb.Value, error) {
	c.poison()
	row, err := c.cursor.next()
	if c.reuse {
		c.last = row
	}
	return row, err
}

func (c *poisonCursor) close(panicked bool) {
	c.poison()
	c.cursor.close(panicked)
	if c.ended != nil {
		c.ended()
		c.ended = nil
	}
}

func (c *poisonCursor) poison() {
	if c.last == nil {
		return
	}
	c.add()
	for _, v := range c.last {
		switch {
		case v == nil:
		case v.HasBlob():
			clear(v.GetBlob())
			v.SetBlob([]byte{0xde, 0xad})
		case v.HasText():
			v.SetText("poison")
		case v.HasReal():
			v.SetReal(-1.5)
		default:
			v.SetInteger(-1)
		}
	}
	c.last = nil
}

// ReuseReturnedColumn makes a RETURNING cursor overwrite the first column of its preceding row.
func (r *Rows) ReuseReturnedColumn() {
	r.cursor = &reusedColumn{cursor: r.cursor.(*returnedCursor)}
}
