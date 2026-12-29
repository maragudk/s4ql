package bench

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"slices"
	"strings"
	"time"

	"maragu.dev/s4ql/internal/sqlite"
	"maragu.dev/s4ql/internal/store/s3test"
)

// Options of a run.
type Options struct {
	// Scale of the tables and of the number of operations. It is required.
	Scale Scale
	// Seed of everything random.
	Seed uint64
	// Workloads to run, by their names, or all if it is empty.
	Workloads []string
	// Weights that replace those of the operations of a workload, by "<workload>/<operation>".
	Weights map[string]int
	// Operations of a repetition of each workload, in place of the number of the scale, if positive.
	Operations int
	// Repetitions that are measured. With none, the run compares the engines and counts, and measures
	// nothing.
	Repetitions int
	// Dir for the databases of the run, on the disk that is measured. The run makes a directory in it
	// and deletes it. The default is the system's directory for temporary files.
	Dir string
	// Label the goroutine that runs an operation whose time is measured, for a CPU profile of the run, with
	// the engine and the operation: "engine" is "s4ql" or "SQLite", and "operation" is
	// "<workload>/<operation>". The pass that counts has no labels, since what it records is no work of
	// an operation, and neither has the warm-up. The labels add a little to the times.
	Label bool
	// Observe each operation whose time is measured, named as by Label: it is called before the operation,
	// and what it gives after it, both outside its time. The default is none.
	Observe func(engine, operation string) (done func())
	// Clock that the times come from, monotonic. The default is the real one.
	Clock func() time.Duration
	// Progress of the run, a line for each step, which never names a time. The default is none.
	Progress io.Writer
}

// Run the workloads, and give what they measured. It fails at the first difference between s4ql and
// SQLite, and at the first error of either, and then gives no result.
func Run(ctx context.Context, o Options) ([]WorkloadResult, error) {
	if o.Clock == nil {
		start := time.Now()
		o.Clock = func() time.Duration { return time.Since(start) }
	}
	if o.Progress == nil {
		o.Progress = io.Discard
	}
	if !slices.Contains(Scales, o.Scale) {
		return nil, fmt.Errorf("no scale %q: the scales are %v", o.Scale, Scales)
	}
	plans, err := o.plans()
	if err != nil {
		return nil, err
	}
	var results []WorkloadResult
	for _, p := range plans {
		result, err := o.runWorkload(ctx, p)
		if err != nil {
			return nil, fmt.Errorf("%v: %w", p.workload.name, err)
		}
		results = append(results, result)
	}
	return results, nil
}

// plan of a workload: its operations with the weights of the run, and its size.
type plan struct {
	workload   *workload
	operations []operation
	size       size
}

func (o Options) plans() ([]plan, error) {
	for _, name := range o.Workloads {
		if !slices.Contains(Workloads(), name) {
			return nil, fmt.Errorf("no workload %q: the workloads are %v", name, strings.Join(Workloads(), ", "))
		}
	}
	used := map[string]bool{}
	var plans []plan
	for _, w := range workloads {
		p := plan{workload: w, operations: slices.Clone(w.operations), size: w.sizes[o.Scale]}
		if o.Operations > 0 {
			p.size.operations = o.Operations
		}
		total := 0
		for i := range p.operations {
			key := w.name + "/" + p.operations[i].name
			if weight, ok := o.Weights[key]; ok {
				if weight < 0 || weight > 1_000_000 {
					return nil, fmt.Errorf("the weight of %v is not from 0 to 1,000,000", key)
				}
				used[key], p.operations[i].weight = true, weight
			}
			total += p.operations[i].weight
		}
		if total == 0 {
			return nil, fmt.Errorf("no operation of %v has a weight", w.name)
		}
		if len(o.Workloads) == 0 || slices.Contains(o.Workloads, w.name) {
			plans = append(plans, p)
		}
	}
	for key := range o.Weights {
		if !used[key] {
			return nil, fmt.Errorf("a weight for %q, which is no <workload>/<operation>", key)
		}
	}
	return plans, nil
}

// random source of the workload of the name, so that a workload does the same whichever others run.
func (o Options) random(name string) *rand.Rand {
	h := fnv.New64a()
	_, _ = h.Write([]byte(name))
	return rand.New(rand.NewPCG(o.Seed, h.Sum64()))
}

func (o Options) runWorkload(ctx context.Context, p plan) (result WorkloadResult, err error) {
	dir, err := os.MkdirTemp(o.Dir, "s4ql-bench-")
	if err != nil {
		return result, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	store := s3test.StartServer()
	defer store.Close()

	r := o.random(p.workload.name)
	g := p.workload.generate(r, p.size.rows)
	base := databases{dir: filepath.Join(dir, "base"), store: store}
	if err := os.Mkdir(base.dir, 0o700); err != nil {
		return result, err
	}
	_, _ = fmt.Fprintf(o.Progress, "%v: load\n", p.workload.name)
	// What the run did, for a comparison with another: the schema, and all that SQLite was asked and gave.
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%q\n", p.workload.schema)
	rows, err := o.load(ctx, p, g, base, h)
	if err != nil {
		return result, fmt.Errorf("load: %w", err)
	}
	loaded := store.Snapshot()

	all, err := stream(r, g, p.operations, p.size.operations)
	if err != nil {
		return result, err
	}
	for _, d := range all {
		_, _ = fmt.Fprintln(h, p.operations[d.operation].name)
	}
	x := &passes{
		o: o, plan: p, generator: g, stream: all, digest: h,
		base: base, copies: dir, restore: func() { store.Restore(loaded) },
	}
	_, _ = fmt.Fprintf(o.Progress, "%v: compare and count %v operations\n", p.workload.name, p.size.operations)
	counted, err := x.run(ctx, true, 0)
	if err != nil {
		return result, err
	}
	var measured []pass
	for i := range o.Repetitions {
		_, _ = fmt.Fprintf(o.Progress, "%v: repetition %v of %v\n", p.workload.name, i+1, o.Repetitions)
		one, err := x.run(ctx, false, i)
		if err != nil {
			return result, fmt.Errorf("repetition %v: %w", i+1, err)
		}
		measured = append(measured, one)
	}
	result = summarize(p, rows, x.stream, counted, measured)
	result.Work = fmt.Sprintf("%x", h.Sum(nil)[:8])
	return result, nil
}

// load the workload into both engines at base, and compare the tables. It gives the number of rows of
// all tables, and digests the answers into h.
func (o Options) load(ctx context.Context, p plan, g generator, base databases, h io.Writer) (rows int, err error) {
	err = base.with(ctx, &tracing{now: o.Clock}, func(s4, lite *sql.DB) error {
		for _, create := range p.workload.schema {
			for name, db := range map[string]*sql.DB{nameS4QL: s4, nameSQLite: lite} {
				if _, err := db.ExecContext(ctx, create); err != nil {
					return fmt.Errorf("%v: %q: %w", name, create, err)
				}
			}
		}
		return withSessions(ctx, p.workload, s4, lite, func(a, b *session) error {
			for t := range g.load() {
				if err := errors.Join(ctx.Err(), t(ctx, a), t(ctx, b)); err != nil {
					return err
				}
				x, y := a.take(), b.take()
				if err := compare(a.name, b.name, x, y); err != nil {
					return err
				}
				digest(h, y)
			}
			var err error
			rows, err = compareTables(ctx, p.workload.tables, a, b)
			return err
		})
	})
	return rows, err
}

// with opens both databases, runs f, and closes them.
func (d databases) with(ctx context.Context, t *tracing, f func(s4, lite *sql.DB) error) error {
	s4, lite, err := d.open(ctx, t)
	if err != nil {
		return err
	}
	return errors.Join(f(s4, lite), s4.Close(), lite.Close())
}

// withSessions runs f with a session on each database, with the statements of the workload prepared.
func withSessions(ctx context.Context, w *workload, s4, lite *sql.DB, f func(a, b *session) error) error {
	a, err := newSession(ctx, nameS4QL, s4, w.statements)
	if err != nil {
		return err
	}
	b, err := newSession(ctx, nameSQLite, lite, w.statements)
	if err != nil {
		return errors.Join(err, a.close())
	}
	return errors.Join(f(a, b), a.close(), b.close())
}

// compareTables whole, in the order of their primary keys, and give the number of their rows.
func compareTables(ctx context.Context, tables []string, a, b *session) (int, error) {
	total := 0
	for _, table := range tables {
		// SQLite gives the key of a table of either.
		var key string
		if err := b.db.QueryRowContext(ctx, "select group_concat(name, ', ' order by pk) from pragma_table_info(?) where pk > 0", table).Scan(&key); err != nil {
			return 0, fmt.Errorf("the primary key of the table %v: %w", table, err)
		}
		var contents [2][][]any
		for i, s := range []*session{a, b} {
			rows, err := s.db.QueryContext(ctx, "select * from "+table+" order by "+key)
			if err != nil {
				return 0, fmt.Errorf("%v: read the table %v: %w", s.name, table, err)
			}
			if _, contents[i], err = readRows(rows); err != nil {
				return 0, fmt.Errorf("%v: read the table %v: %w", s.name, table, err)
			}
		}
		if err := compareRows(a.name, b.name, contents[0], contents[1]); err != nil {
			return 0, fmt.Errorf("the table %v: %w", table, err)
		}
		total += len(contents[0])
	}
	return total, nil
}

// dropCache deletes the cache of s4ql, so that the next open fills an empty one from the store.
func (d databases) dropCache() error { return os.RemoveAll(filepath.Join(d.dir, "s4ql")) }

// compareStore opens the databases and compares their tables. After [databases.dropCache], those of
// s4ql are what its commits left in the store.
func (d databases) compareStore(ctx context.Context, w *workload) error {
	err := d.with(ctx, &tracing{now: func() time.Duration { return 0 }}, func(s4, lite *sql.DB) error {
		return withSessions(ctx, w, s4, lite, func(a, b *session) error {
			_, err := compareTables(ctx, w.tables, a, b)
			return err
		})
	})
	if err != nil {
		return fmt.Errorf("from an empty cache: %w", err)
	}
	return nil
}

// passes over the stream of a workload, each on a fresh copy of the loaded databases.
type passes struct {
	o         Options
	plan      plan
	generator generator
	stream    []drawn
	base      databases
	copies    string
	restore   func()
	// digest of the work, into which the pass that counts writes its answers.
	digest io.Writer
}

// pass is what each operation of the stream cost in one pass.
type pass struct {
	// s4ql is the time of the whole call and store the part of it that s4ql waited for the store.
	s4ql, store, sqlite []time.Duration
	// counts of the pass that counts, and nil in the others.
	counts []Counts
}

// counted says that the pass counts, and does not measure.
func (p pass) counted() bool { return p.counts != nil }

// run the stream once on both engines, comparing every answer, and at the end the tables and what
// the generator checks. With count, it counts, and otherwise it measures. number is that of the
// repetition, from 0.
func (x *passes) run(ctx context.Context, count bool, number int) (pass, error) {
	x.restore()
	dir := filepath.Join(x.copies, "pass")
	d, err := x.base.copyTo(dir)
	if err != nil {
		return pass{}, err
	}
	n := len(x.stream)
	p := pass{s4ql: make([]time.Duration, n), store: make([]time.Duration, n), sqlite: make([]time.Duration, n)}
	if count {
		p.counts = make([]Counts, n)
	}
	err = d.with(ctx, &tracing{now: x.o.Clock, count: count}, func(s4, lite *sql.DB) error {
		return withSessions(ctx, x.plan.workload, s4, lite, func(a, b *session) error {
			// The heap that the last pass left is not this one's.
			runtime.GC()
			// One engine runs this many operations, and then the other the same ones. The blocks take turns,
			// so that what else the machine does falls on both, and are long enough that each engine works
			// from warm caches.
			const blockSize = 200
			for start := 0; start < n; start += blockSize {
				end := min(start+blockSize, n)
				turns := []func() error{
					func() error { return x.runS4QL(ctx, a, p, start, end) },
					func() error { return x.runSQLite(ctx, b, p, start, end) },
				}
				if (start/blockSize+number)%2 == 1 {
					slices.Reverse(turns)
				}
				for _, turn := range turns {
					if err := turn(); err != nil {
						return err
					}
				}
				x4, xLite := a.take(), b.take()
				if err := compare(a.name, b.name, x4, xLite); err != nil {
					return fmt.Errorf("operations %v to %v: %w", start+1, end, err)
				}
				if count {
					digest(x.digest, xLite)
				}
			}
			for _, s := range []*session{a, b} {
				if err := x.generator.check(ctx, s); err != nil {
					return err
				}
			}
			if err := compare(a.name, b.name, a.take(), b.take()); err != nil {
				return err
			}
			_, err := compareTables(ctx, x.plan.workload.tables, a, b)
			return err
		})
	})
	if err == nil && count {
		if err = d.dropCache(); err == nil {
			err = d.compareStore(ctx, x.plan.workload)
		}
	}
	return p, errors.Join(err, os.RemoveAll(dir))
}

// runS4QL runs the operations from start to end on s4ql, and notes their cost in p.
func (x *passes) runS4QL(ctx context.Context, s *session, p pass, start, end int) error {
	for i := start; i < end; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		var cost spent
		// Neither driver has to watch a context that cannot end.
		opCtx := withSpent(context.WithoutCancel(ctx), &cost)
		done := func() {}
		if !p.counted() {
			opCtx, done = x.observed(opCtx, s, i)
		}
		prepared, calls := sqlite.Prepared(), runtime.NumCgoCall()
		before := x.o.Clock()
		err := x.stream[i].task(opCtx, s)
		p.s4ql[i] = x.o.Clock() - before
		done()
		if err != nil {
			return x.failed(i, err)
		}
		cost.mu.Lock()
		p.store[i] = cost.store
		if p.counts != nil {
			p.counts[i] = cost.counts
			p.counts[i].Prepared, p.counts[i].CCalls = sqlite.Prepared()-prepared, runtime.NumCgoCall()-calls
		}
		cost.mu.Unlock()
	}
	return nil
}

// runSQLite runs the operations from start to end on SQLite, and notes their time in p.
func (x *passes) runSQLite(ctx context.Context, s *session, p pass, start, end int) error {
	opCtx := context.WithoutCancel(ctx)
	for i := start; i < end; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		opCtx, done := opCtx, func() {}
		if !p.counted() {
			opCtx, done = x.observed(opCtx, s, i)
		}
		before := x.o.Clock()
		err := x.stream[i].task(opCtx, s)
		p.sqlite[i] = x.o.Clock() - before
		done()
		if err != nil {
			return x.failed(i, err)
		}
	}
	return nil
}

// observed gives ctx with the labels of operation i on the session, and sets them on the goroutine, with
// [Options.Label], and otherwise ctx. It calls [Options.Observe]. What it gives beside ctx is to be called
// after the operation, and takes the labels off the goroutine again, so that no operation has the
// samples of what comes between two.
func (x *passes) observed(ctx context.Context, s *session, i int) (context.Context, func()) {
	if !x.o.Label && x.o.Observe == nil || i < warmUp(len(x.stream)) {
		return ctx, func() {}
	}
	name, observed := x.plan.workload.name+"/"+x.plan.operations[x.stream[i].operation].name, func() {}
	if x.o.Observe != nil {
		observed = x.o.Observe(s.name, name)
	}
	if !x.o.Label {
		return ctx, observed
	}
	labelled := pprof.WithLabels(ctx, pprof.Labels("engine", s.name, "operation", name))
	pprof.SetGoroutineLabels(labelled)
	return labelled, func() {
		pprof.SetGoroutineLabels(ctx)
		observed()
	}
}

func (x *passes) failed(i int, err error) error {
	return fmt.Errorf("operation %v, %v: %w", i+1, x.plan.operations[x.stream[i].operation].name, err)
}
