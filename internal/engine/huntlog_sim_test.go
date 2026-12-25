package engine_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/core/coretest"
	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/host"
	"maragu.dev/s4ql/internal/sim"
	"maragu.dev/s4ql/internal/sqlite/faultvfs"
	"maragu.dev/s4ql/internal/store"
	"maragu.dev/s4ql/internal/store/simstore"
)

type hsNode struct {
	name   string
	inst   *sim.Instance
	client *simstore.Client
	path   string
	vfs    *faultvfs.VFS
	d      *core.DB
	e      *engine.Engine
	c      *engine.Conn
	dead   bool // crashed
}

type hs struct {
	*hl
	world  *sim.Scheduler
	st     *simstore.Store
	dir    string
	clk    *clock
	nodes  int
	live   [2]*hsNode
	dbs    []*core.DB
	seed   uint64
	faulty bool
	fired  int
}

func (s *hs) newNode(path string) *hsNode {
	s.nodes++
	name := fmt.Sprint("n", s.nodes)
	n := &hsNode{name: name, inst: s.world.NewInstance(name), path: path}
	n.client = s.st.Client(name, n.inst)
	if path == "" {
		n.path = filepath.Join(s.dir, name+".db")
	}
	v, err := faultvfs.New()
	is.NotError(s.t, err)
	n.vfs = v
	return n
}

// in runs f as a task of the instance of n, and reports whether it returned.
func (s *hs) in(ctx context.Context, n *hsNode, what string, d time.Duration, f func(ctx context.Context) error) (err error, returned bool) {
	task := n.inst.Go(ctx, what, func(ctx context.Context) {
		ctx, cancel := n.inst.WithTimeout(ctx, d)
		defer cancel()
		err = f(ctx)
		returned = true
	})
	_ = task.Wait(ctx)
	return err, returned && !n.inst.Crashed()
}

func (s *hs) openNode(ctx context.Context, n *hsNode) error {
	opts := coretest.SyncOff(core.Options{BusyTimeout: time.Minute, ObjectTimeout: 10 * time.Second, Lease: 6 * time.Second, Watch: time.Second, StoreTimeout: 2 * time.Second, VFS: n.vfs.Name()})
	if s.p(0.5) {
		opts = core.Options{BusyTimeout: time.Minute, ObjectTimeout: 10 * time.Second, Lease: 6 * time.Second, Watch: time.Second, StoreTimeout: 2 * time.Second, VFS: n.vfs.Name()}
	}
	if bug := os.Getenv("HL_BUG"); bug != "" && !coretest.PlantHandover(&opts, bug) && !coretest.PlantColumn(&opts, bug) {
		panic("no bug " + bug)
	}
	d, err := core.Open(ctx, n.inst, n.client, n.path, "db", opts)
	if err != nil {
		return err
	}
	s.dbs = append(s.dbs, d)
	var options engine.Options
	options.Seed(s.r.Uint64())
	n.d = d
	n.e = engine.New(d, clocked{Host: n.inst, c: s.clk, r: &randomness{}}, options)
	n.c = n.e.Conn()
	return nil
}

func (s *hs) note(f string, a ...any) { s.log = append(s.log, "-- "+fmt.Sprintf(f, a...)) }

func (s *hs) closeNode(ctx context.Context, n *hsNode) {
	if n.d == nil {
		return
	}
	d, c := n.d, n.c
	n.d = nil
	err, ok := s.in(ctx, n, "close", 2*time.Minute, func(ctx context.Context) error {
		_ = c.Rollback(ctx)
		_ = c.Close(ctx)
		return d.Close(ctx)
	})
	if err != nil && ok {
		s.note("close of %v: %v", n.name, err)
	}
}

var hsOps = []faultvfs.Op{faultvfs.Read, faultvfs.Write, faultvfs.Sync, faultvfs.Truncate, faultvfs.Size, faultvfs.AnyOp, faultvfs.Write | faultvfs.Sync, faultvfs.Open}

func (s *hs) arm(n *hsNode) {
	f := faultvfs.Fault{Ops: hlPick(s.hl, hsOps), Files: hlPick(s.hl, []faultvfs.File{faultvfs.AnyFile, faultvfs.WAL, faultvfs.MainDB, faultvfs.Temp, faultvfs.WAL}), After: s.n(1 + s.n(60)), Times: s.n(3)}
	s.note("arm %+v on %v", f, n.name)
	n.vfs.Fail(f)
}

func infra(err error) bool {
	return errors.Is(err, core.ErrNoLease) || errors.Is(err, core.ErrStopped) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || errors.Is(err, core.ErrOutcomeUnknown) || errors.Is(err, core.ErrLocal) || errors.Is(err, core.ErrBusy)
}

type hsRes struct {
	got     answer
	infra   error
	partial bool // rows failed after the statement ran
}

func (s *hs) exec(ctx context.Context, n *hsNode, src string) (r hsRes) {
	if !hlQuery(src) {
		_, err := n.c.Exec(ctx, src)
		if err != nil && infra(err) {
			return hsRes{infra: err}
		}
		if err != nil {
			return hsRes{got: errAnswer(s.t, src, err)}
		}
		return hsRes{}
	}
	rows, err := n.c.Query(ctx, src)
	if err != nil {
		if infra(err) {
			return hsRes{infra: err}
		}
		return hsRes{got: errAnswer(s.t, src, err)}
	}
	var columns []string
	for _, c := range rows.Columns() {
		columns = append(columns, c.Name+" "+c.DeclType)
	}
	r.got.columns = strings.Join(columns, ", ")
	for row, err := range rows.All() {
		if err != nil {
			if infra(err) {
				return hsRes{infra: err, partial: true}
			}
			return hsRes{got: errAnswer(s.t, src, err)}
		}
		vs := make([]string, len(row))
		for j, v := range row {
			vs[j] = valueText(s.t, v)
		}
		r.got.rows = append(r.got.rows, strings.Join(vs, ","))
	}
	return r
}

type hsOutcome int

const (
	hsCommitted hsOutcome = iota
	hsNot
	hsUnknown
)

// unit runs a statement or a transaction on n, with the oracle beside, and gives the outcome and whether
// the node has to be recovered. The transaction of the oracle is open until settle.
func (s *hs) unit(ctx context.Context, n *hsNode) (out hsOutcome, broken bool) {
	is.Equal(s.t, "", s.o.run(s.t, "begin").err)
	var crash host.Task
	stop := false
	if s.faulty && s.p(0.25) {
		d := time.Duration(s.n(600)) * time.Millisecond
		if s.p(0.3) {
			d = time.Duration(s.n(5000)) * time.Millisecond
		}
		s.note("crash of %v within %v", n.name, d)
		crash = s.world.Go(ctx, fmt.Sprint("crasher", len(s.log)), func(ctx context.Context) {
			_ = s.world.Sleep(ctx, d)
			if !stop {
				n.inst.Crash()
			}
		})
	}
	defer func() {
		stop = true
		if crash != nil {
			_ = crash.Wait(ctx)
		}
	}()
	if s.faulty && s.p(0.3) {
		s.arm(n)
	}
	if s.faulty && s.p(0.15) {
		d := time.Duration(s.n(15000)) * time.Millisecond
		s.note("cut off %v for %v", n.name, d)
		n.client.CutOff(ctx, d)
	}
	timeout := time.Minute
	if s.faulty && s.p(0.3) {
		timeout = time.Duration(1+s.n(3000)) * time.Millisecond
		s.note("timeout %v", timeout)
	}
	tick := func() {
		s.at = s.at.Add(time.Duration(1+s.n(5000)) * time.Millisecond)
		s.clk.set(s.at)
		s.o.setClock(s.at)
	}
	statement := func(tx bool) (infraErr error, returned bool, r hsRes) {
		tick()
		src := s.statement()
		s.log = append(s.log, map[bool]string{true: "  ", false: ""}[tx]+src)
		_, returned = s.in(ctx, n, "statement", timeout, func(ctx context.Context) error {
			r = s.exec(ctx, n, src)
			return nil
		})
		if !returned || r.infra != nil {
			s.note("%v: returned %v: %v", n.name, returned, r.infra)
			// What it does, if it is committed.
			q := s.o.run(s.t, "savepoint z")
			is.Equal(s.t, "", q.err)
			a := s.o.run(s.t, src)
			if a.err != "" || tx {
				is.Equal(s.t, "", s.o.run(s.t, "rollback to z").err)
			}
			is.Equal(s.t, "", s.o.run(s.t, "release z").err)
			return r.infra, returned, r
		}
		s.judge(src, r.got, -1)
		return nil, true, r
	}
	verdict := func(err error, returned bool, partial bool) (hsOutcome, bool) {
		switch {
		case !returned:
			s.tally["crashed"]++
			return hsUnknown, true
		case errors.Is(err, core.ErrOutcomeUnknown):
			s.tally["unknown"]++
			return hsUnknown, true
		case partial:
			s.tally["partial"]++
			return hsUnknown, true
		case err != nil:
			s.tally["infra "+hsReason(err)]++
			return hsNot, true
		}
		return hsCommitted, false
	}
	if s.p(0.5) {
		err, returned, r := statement(false)
		return verdict(err, returned, r.partial)
	}
	s.log = append(s.log, "begin")
	err, returned := s.in(ctx, n, "begin", timeout, func(ctx context.Context) error { return n.c.Begin(ctx) })
	if err != nil || !returned {
		s.note("begin: returned %v: %v", returned, err)
		if returned && !infra(err) {
			s.fail("begin: %v", err)
		}
		return hsNot, true
	}
	s.inTx = true
	defer func() { s.inTx, s.queue = false, nil }()
	k := 1 + s.n(7)
	for i := 0; i < k || len(s.queue) > 0; i++ {
		if err, returned, _ := statement(true); err != nil || !returned {
			broken = true
			if !returned {
				s.tally["crashed in a transaction"]++
				return hsNot, true
			}
			s.tally["infra in a transaction "+hsReason(err)]++
			if s.p(0.5) {
				break
			}
			if s.p(0.5) {
				_ = s.world.Sleep(ctx, time.Duration(s.n(10000))*time.Millisecond)
			}
		}
	}
	if broken && s.p(0.4) {
		// Its commit must fail, or commit what the statements that succeeded did, so we do not know here: the
		// engine keeps a transaction after a statement that failed for the lease alone.
		err, returned := s.in(ctx, n, "rollback", timeout, func(ctx context.Context) error { return n.c.Rollback(ctx) })
		s.note("rollback: returned %v: %v", returned, err)
		return hsNot, true
	}
	if s.p(0.2) {
		s.log = append(s.log, "rollback")
		_, _ = s.in(ctx, n, "rollback", timeout, func(ctx context.Context) error { return n.c.Rollback(ctx) })
		return hsNot, n.inst.Crashed()
	}
	s.log = append(s.log, "commit")
	err, returned = s.in(ctx, n, "commit", timeout, func(ctx context.Context) error { return n.c.Commit(ctx) })
	s.note("commit: returned %v: %v", returned, err)
	if returned && err != nil && !infra(err) {
		s.fail("commit: %v", err)
	}
	if broken && returned && err == nil {
		s.tally["commit after an infra failure in the transaction"]++
	}
	out, b := verdict(err, returned, false)
	return out, b || broken
}

func hsReason(err error) string {
	switch {
	case errors.Is(err, core.ErrTxLeaseLost):
		return "tx lease lost"
	case errors.Is(err, core.ErrStopped):
		return "stopped"
	case errors.Is(err, core.ErrLocal):
		return "local"
	}
	return reasonOf(err)
}

// serve waits until n serves, reopening it if it stopped, and gives its state.
func (s *hs) serve(ctx context.Context, n *hsNode) string {
	for try := 0; ; try++ {
		if try > 60 {
			s.fail("%v does not serve", n.name)
		}
		if try > 3 || s.p(0.6) {
			n.vfs.Fail(faultvfs.Fault{})
		} else if s.faulty && s.p(0.4) {
			s.arm(n)
		}
		if n.d == nil {
			if err, _ := s.in(ctx, n, "open", time.Minute, func(ctx context.Context) error { return s.openNode(ctx, n) }); err != nil {
				s.note("open of %v: %v", n.name, err)
				s.tally["open fails"]++
				if errors.Is(err, core.ErrCacheVersion) || errors.Is(err, core.ErrLogBroken) {
					s.fail("open: %v", err)
				}
				n.d = nil
				continue
			}
		}
		d := n.d
		var state string
		err, _ := s.in(ctx, n, "wait", 2*time.Minute, func(ctx context.Context) error {
			if err := d.Wait(ctx); err != nil {
				return err
			}
			var err error
			state, err = coreState(ctx, d)
			return err
		})
		if err == nil {
			return state
		}
		s.note("%v does not serve: %v", n.name, err)
		s.tally["serve fails "+hsReason(err)]++
		if errors.Is(err, core.ErrLogBroken) || errors.Is(err, core.ErrCacheNotInLog) || errors.Is(err, core.ErrCacheVersion) {
			s.fail("%v: %v", n.name, err)
		}
		if errors.Is(err, core.ErrStopped) || errors.Is(err, core.ErrLocal) {
			s.closeNode(ctx, n)
			continue
		}
		// The other holds the lease.
		for _, o := range s.live {
			if o != nil && o != n {
				if s.p(0.5) {
					s.closeNode(ctx, o)
				} else {
					o.client.CutOff(ctx, 30*time.Second)
				}
			}
		}
	}
}

// settle the open transaction of the oracle by what the node n holds.
func (s *hs) settle(ctx context.Context, n *hsNode, out hsOutcome) {
	after := s.o.state(s.t)
	switch out {
	case hsCommitted:
		is.Equal(s.t, "", s.o.run(s.t, "commit").err)
		return
	case hsNot:
		is.Equal(s.t, "", s.o.run(s.t, "rollback").err)
		return
	}
	got := s.serve(ctx, n)
	if got == after {
		s.tally["unknown was committed"]++
		is.Equal(s.t, "", s.o.run(s.t, "commit").err)
		return
	}
	is.Equal(s.t, "", s.o.run(s.t, "rollback").err)
	s.tally["unknown was not committed"]++
	if before := s.o.state(s.t); got != before {
		s.fail("%v holds neither:\n got %v\nbefore %v\nafter %v", n.name, got, before, after)
	}
}

func (s *hs) check(ctx context.Context, n *hsNode, what string) {
	got, want := s.serve(ctx, n), s.o.state(s.t)
	if got != want {
		s.fail("%v, %v differs from SQLite:\n got %v\nwant %v", n.name, what, got, want)
	}
	s.tally["checks "+what]++
	for _, t := range s.tables() {
		src := "select * from " + t.name + s.where(t)
		var r hsRes
		if _, ok := s.in(ctx, n, "read", time.Minute, func(ctx context.Context) error { r = s.exec(ctx, n, src); return nil }); !ok || r.infra != nil || r.got.err == "not supported" {
			continue
		}
		if want := s.o.run(s.t, src); r.got.String() != want.String() {
			s.fail("%v: %v:\n got %v %q\nwant %v", what, src, r.got, r.got.message, want)
		}
		s.tally["reads"]++
	}
}

// replaced is a node in the place of one that crashed: on a copy of its cache or on an empty one.
func (s *hs) replaced(n *hsNode) *hsNode {
	path := filepath.Join(s.dir, fmt.Sprint("copy", s.nodes, ".db"))
	if s.p(0.8) {
		is.NotError(s.t, copyCache(n.path, path))
		s.note("a copy of the cache of %v", n.name)
	}
	return s.newNode(path)
}

func (s *hs) play(ctx context.Context, units int) {
	s.live = [2]*hsNode{s.newNode(""), s.newNode("")}
	at := 0
	s.check(ctx, s.live[0], "start")
	for u := range units {
		s.faulty = u > 1
		if s.faulty && s.p(0.06) {
			at = s.zombie(ctx, at)
			continue
		}
		n := s.live[at]
		out, broken := s.unit(ctx, n)
		other := 1 - at
		if n.inst.Crashed() {
			broken = true
			s.dead(n)
			s.live[at] = s.replaced(n)
			n = s.live[at]
		}
		if out != hsUnknown {
			s.settle(ctx, n, out)
			out = hsNot
		} else {
			who := n
			if s.p(0.4) {
				// The other instance tells, after the lease has run out.
				if s.p(0.5) {
					s.closeNode(ctx, n)
				} else {
					s.note("cut off %v", n.name)
					n.client.CutOff(ctx, 20*time.Second)
				}
				who = s.live[other]
				at = other
				s.note("%v tells", who.name)
			}
			s.settle(ctx, who, out)
		}
		if !broken && !s.p(0.25) {
			continue
		}
		if s.p(0.35) {
			// The other goes on, by a close or a loss of the lease.
			n := s.live[at]
			if s.p(0.5) {
				s.note("close %v", n.name)
				s.closeNode(ctx, n)
			} else {
				s.note("cut off %v for the other", n.name)
				n.client.CutOff(ctx, 20*time.Second)
			}
			at = 1 - at
			s.check(ctx, s.live[at], "handover")
			continue
		}
		s.check(ctx, s.live[at], "same")
	}
	s.faulty = false
	s.st.Calm(ctx)
	want := s.o.state(s.t)
	var raws []string
	cold := s.newNode("")
	for i, n := range []*hsNode{s.live[at], s.live[1-at], cold} {
		n.vfs.Fail(faultvfs.Fault{})
		for j, o := range []*hsNode{s.live[at], s.live[1-at], cold} {
			if j != i {
				s.closeNode(ctx, o)
			}
		}
		if got := s.serve(ctx, n); got != want {
			s.fail("at the end, %v (%v) differs:\n got %v\nwant %v", n.name, i, got, want)
		}
		s.check(ctx, n, "end")
		s.closeNode(ctx, n)
		raws = append(raws, s.raw(n.path))
		if raws[i] != raws[0] {
			s.fail("the caches differ:\n%v\n%v", raws[0], raws[i])
		}
	}
	s.tally["ends"]++
}

// zombie leaves a transaction and a read transaction open on the node at, which loses its lease, lets the
// other node write, and ends them then.
func (s *hs) zombie(ctx context.Context, at int) int {
	n, o := s.live[at], s.live[1-at]
	s.note("zombie %v", n.name)
	want := s.o.state(s.t)
	if got := s.serve(ctx, n); got != want {
		s.fail("zombie: %v holds %v, want %v", n.name, got, want)
	}
	n.vfs.Fail(faultvfs.Fault{})
	reader := n.e.Conn()
	var srcs, wants []string
	for _, t := range s.tables() {
		srcs = append(srcs, "select * from "+t.name)
		wants = append(wants, s.o.run(s.t, "select * from "+t.name).String())
	}
	writes := s.p(0.8)
	is.Equal(s.t, "", s.o.run(s.t, "savepoint zombie").err)
	s.inTx = true
	_, _ = s.in(ctx, n, "zombie", time.Minute, func(ctx context.Context) error {
		if len(srcs) > 0 && reader.BeginReadOnly(ctx) == nil {
			_ = s.exec1(ctx, reader, srcs[0])
		}
		if !writes || n.c.Begin(ctx) != nil {
			return nil
		}
		for range 1 + s.n(4) {
			src := s.statement()
			s.log = append(s.log, "    zombie: "+src)
			if r := s.exec(ctx, n, src); r.got.err == "" && r.infra == nil {
				s.o.run(s.t, src)
			}
		}
		return nil
	})
	s.inTx, s.queue = false, nil
	is.Equal(s.t, "", s.o.run(s.t, "rollback to zombie").err)
	is.Equal(s.t, "", s.o.run(s.t, "release zombie").err)
	cut := time.Duration(10+s.n(25)) * time.Second
	n.client.CutOff(ctx, cut)
	late := s.p(0.5)
	s.faulty = false
	if d := time.Duration(s.n(8000)) * time.Millisecond; late {
		_ = s.world.Sleep(ctx, d)
	}
	if got := s.serve(ctx, o); got != want {
		s.fail("zombie: the other %v holds %v, want %v", o.name, got, want)
	}
	for range 1 + s.n(3) {
		out, _ := s.unit(ctx, o)
		s.settle(ctx, o, out)
	}
	s.faulty = true
	if s.p(0.5) {
		_ = s.world.Sleep(ctx, cut)
	}
	now := s.o.state(s.t)
	finish := func() {
		_, _ = s.in(ctx, n, "finish", time.Minute, func(ctx context.Context) error {
			for i, src := range srcs {
				if r := s.exec1(ctx, reader, src); r.infra == nil && r.got.err != "not supported" && r.got.err == "" && r.got.String() != wants[i] {
					s.fail("zombie read: %v: %v, want %v", src, r.got, wants[i])
				} else if r.infra == nil {
					s.tally["zombie reads"]++
				} else {
					s.tally["zombie reads refused"]++
				}
			}
			_ = reader.Rollback(ctx)
			_ = reader.Close(ctx)
			if !writes {
				return nil
			}
			err := n.c.Commit(ctx)
			s.note("zombie commit: %v", err)
			if err == nil && s.o.state(s.t) != now {
				s.fail("zombie commit succeeded")
			}
			s.tally["zombie commits"]++
			_ = n.c.Rollback(ctx)
			return nil
		})
	}
	if s.p(0.5) {
		finish()
		finish = func() {}
	}
	// It takes the lease back while the transaction may be open.
	if s.p(0.5) {
		o.client.CutOff(ctx, 30*time.Second)
	} else {
		s.closeNode(ctx, o)
	}
	if got := s.serve(ctx, n); got != now {
		s.fail("zombie: %v is back and holds\n%v\nwant\n%v", n.name, got, now)
	}
	if n.d != nil {
		finish()
	}
	s.check(ctx, n, "zombie")
	return at
}

func (s *hs) exec1(ctx context.Context, c *engine.Conn, src string) hsRes {
	return s.exec(ctx, &hsNode{c: c}, src)
}

func (s *hs) dead(n *hsNode) { n.dead = true }

func TestHuntLogSim(t *testing.T) {
	tally, refused := map[string]int{}, map[string]int{}
	from, n, units := hlEnv("HL_SEED", 1), hlEnv("HL_N", 20), hlEnv("HL_STEPS", 30)
	failed := 0
	for seed := from; seed < from+n && failed < 4; seed++ {
		if !t.Run(fmt.Sprint(seed), func(t *testing.T) {
			dir := t.TempDir()
			o := newOracle(t)
			synctest.Test(t, func(t *testing.T) {
				world := sim.New(uint64(seed), sim.Options{Jitter: 50 * time.Millisecond, MaxSteps: 5_000_000, Buggify: sim.Buggify{On: seed%2 == 0, Fire: 0.1}})
				var s *hs
				err := world.Run(func(ctx context.Context) {
					faults := simstore.Faults{}
					if seed%3 == 0 {
						faults = simstore.AllFaults()
						faults.LongBy, faults.SlowBy = 0, 3*time.Second
					}
					s = &hs{hl: &hl{duo: &duo{t: t, o: o}, r: rand.New(rand.NewPCG(uint64(seed), 11)), tally: tally, refused: refused, at: standing, sim: true, odd: seed%5 == 0, tight: seed%7 < 3},
						world: world, dir: dir, clk: &clock{at: standing}, seed: uint64(seed),
						st: simstore.New(world, simstore.Options{Latency: 50 * time.Millisecond, Faults: faults})}
					defer func() {
						if p := recover(); p != nil {
							f, ok := p.(hlFailure)
							if !ok {
								panic(p)
							}
							t.Errorf("%v", f)
						}
						world.Trace(ctx, "end")
						for _, n := range s.live {
							if n != nil {
								n.inst.Crash()
							}
						}
					}()
					s.play(ctx, units)
				})
				if err != nil {
					t.Errorf("scheduler: %v\n%v", err, strings.Join(s.log, "\n"))
				}
				for _, d := range s.dbs {
					d.CloseCache()
				}
			})
		}) {
			failed++
		}
	}
	hlReport(t, tally, refused)
	_ = store.ErrNotFound
}
