package engine_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"iter"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/core/coretest"
	"maragu.dev/s4ql/internal/engine"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sql/stmt/stmttest"
)

// snapshots are those that the caches of one log were written to, with parts of one size, so that every
// cache at one commit must give the same objects.
type snapshots struct {
	objects  coretest.SnapshotObjects
	partSize int
	// taken are the snapshots in the order of their writes.
	taken []takenSnapshot
	// checked is how many of taken a pass over the log has compared with SQLite and counted.
	checked int
	// named is set once the manifest names a snapshot.
	named bool
}

// takenSnapshot is a snapshot and the cache that it was written from.
type takenSnapshot struct {
	name format.Name
	// at is the commit at which the cache stood.
	at format.Name
	by string
}

// newSnapshots whose parts have a size that draw gives, small enough that a table of a few rows has several.
func newSnapshots(draw uint64) *snapshots {
	return &snapshots{objects: coretest.SnapshotObjects{}, partSize: []int{1, 200, 500, 2000, format.SnapshotPartSize}[draw%5]}
}

// write a snapshot of the cache of d, which by names, and keep it. It gives [errNoCommit] for a cache of an
// empty log, which has none.
func (s *snapshots) write(ctx context.Context, d *core.DB, by string) (_ format.Name, err error) {
	rd, err := d.Reader(ctx)
	if err != nil {
		return format.Name{}, err
	}
	defer func() { err = errors.Join(err, rd.Close(ctx)) }()
	r, err := rd.Read(ctx)
	if err != nil {
		return format.Name{}, err
	}
	defer func() { err = errors.Join(err, r.Close(ctx)) }()
	if r.Position() == format.EmptyLog {
		return format.Name{}, errNoCommit
	}
	name, err := s.objects.Write(ctx, r, s.partSize)
	if err == nil {
		s.taken = append(s.taken, takenSnapshot{name, r.Position(), by})
	}
	return name, err
}

var errNoCommit = errors.New("the log is empty")

// load the snapshot of the name into the cache at path, which is not there. Three loads in four follow one of
// a copy in which a byte of an object is another, which draw chooses. That one must fail, name the object, and
// leave the cache as empty as it was. It gives what is wrong, or "".
func (s *snapshots) load(ctx context.Context, path string, options core.Options, name format.Name, draw uint64) string {
	if draw%4 > 0 {
		head := &s4qlpb.Snapshot{}
		if err := proto.Unmarshal(s.objects[name], head); err != nil {
			return fmt.Sprintf("the head %v: %v", name, err)
		}
		names := []format.Name{name}
		for _, t := range head.GetTables() {
			for _, p := range t.GetParts() {
				names = append(names, format.Name(p.GetName()))
			}
		}
		broken := names[draw/4%uint64(len(names))]
		copied := coretest.SnapshotObjects{}
		for _, n := range names {
			copied[n] = s.objects[n]
		}
		copied[broken] = slices.Clone(copied[broken])
		copied[broken][draw/64%uint64(len(copied[broken]))] ^= 1 << (draw >> 61)
		if err := coretest.LoadSnapshot(ctx, path, options, name, copied.Get); err == nil {
			return fmt.Sprintf("the snapshot %v loads although its object %v is damaged", name, broken)
		} else if !strings.Contains(err.Error(), broken.String()) {
			return fmt.Sprintf("the load of the snapshot %v, whose object %v is damaged, fails without its name: %v", name, broken, err)
		}
	}
	if err := coretest.LoadSnapshot(ctx, path, options, name, s.objects.Get); err != nil {
		return fmt.Sprintf("the snapshot %v does not load: %v", name, err)
	}
	return ""
}

// check the snapshot against want, the state of SQLite after the first commits of the log, whose objects have
// logBytes bytes together and the last of which is commit. The objects are read by the decoder of
// [coretest.SnapshotObjects.Decode], which knows nothing of the writer. It counts what the snapshot holds, and
// gives what is wrong, or "".
func (s *snapshots) check(taken takenSnapshot, commit format.Name, commits int, logBytes uint64, want string, count func(kind string)) string {
	d, err := s.objects.Decode(taken.name)
	if err != nil {
		return fmt.Sprintf("the snapshot that %v wrote: %v", taken.by, err)
	}
	if d.Commit != commit {
		return fmt.Sprintf("the snapshot that %v wrote says the commit %v, and it is of %v", taken.by, d.Commit, commit)
	}
	if d.Commits != uint64(commits) || d.LogBytes != logBytes {
		return fmt.Sprintf("the snapshot that %v wrote says a log of %v commits of %v bytes, and it is one of %v of %v", taken.by, d.Commits, d.LogBytes, commits, logBytes)
	}
	got, err := decodedText(d)
	if err != nil {
		return fmt.Sprintf("the snapshot that %v wrote: %v", taken.by, err)
	}
	if got != want {
		return fmt.Sprintf("the snapshot that %v wrote holds\n%v\nand SQLite\n%v", taken.by, got, want)
	}
	for _, kind := range snapshotKinds(d) {
		count("snapshots: " + kind)
	}
	return ""
}

// decodedText is the state that the snapshot holds, as [oracle.state] gives it. A snapshot says the unique sets of
// a table and not the indexes that SQLite has for them, whose names give their place among the constraints of
// the table, from 1, in which the primary key has one. It lists the tables in the order in which they were
// created, and the state by name.
func decodedText(d *coretest.DecodedSnapshot) (string, error) {
	tables := map[string]coretest.DecodedTable{}
	var cts []*s4qlpb.CreateTable
	for _, t := range d.Tables {
		tables[t.Create.GetTable()] = t
		cts = append(cts, t.Create)
	}
	slices.SortFunc(cts, func(a, b *s4qlpb.CreateTable) int { return strings.Compare(a.GetTable(), b.GetTable()) })
	return stateText(cts,
		func(table string) ([]*s4qlpb.CreateIndex, error) {
			ct := tables[table].Create
			var all []*s4qlpb.CreateIndex
			for i, set := range ct.GetUnique() {
				place := i + 1
				if i >= int(ct.GetUniqueBeforePrimaryKey()) {
					place++
				}
				var columns []*s4qlpb.IndexColumn
				for _, c := range set.GetColumns() {
					columns = append(columns, s4qlpb.IndexColumn_builder{Column: new(c)}.Build())
				}
				all = append(all, s4qlpb.CreateIndex_builder{Index: new(fmt.Sprint("sqlite_autoindex_", table, "_", place)), Table: new(table), Columns: columns, Unique: new(true)}.Build())
			}
			return append(all, tables[table].Indexes...), nil
		},
		func(table string) iter.Seq2[[]*s4qlpb.Value, error] {
			return func(yield func([]*s4qlpb.Value, error) bool) {
				for _, row := range tables[table].Rows {
					if !yield(row, nil) {
						return
					}
				}
			}
		})
}

// snapshotKinds are the forms of a schema and of rows that the snapshot holds, each once.
func snapshotKinds(d *coretest.DecodedSnapshot) []string {
	kinds := map[string]bool{}
	for _, t := range d.Tables {
		ct := t.Create
		kinds["a table"] = true
		kinds["a table without rows"] = kinds["a table without rows"] || len(t.Rows) == 0
		kinds["a table in several parts"] = kinds["a table in several parts"] || t.Parts > 1
		key := ct.GetPrimaryKey()
		kinds["a key of several columns"] = kinds["a key of several columns"] || len(key) > 1
		kinds["a key in another order than its columns"] = kinds["a key in another order than its columns"] || !slices.IsSorted(key)
		if n := len(ct.GetUnique()); n > 0 {
			before := int(ct.GetUniqueBeforePrimaryKey())
			kinds["UNIQUE before the key"] = kinds["UNIQUE before the key"] || before > 0
			kinds["UNIQUE after the key"] = kinds["UNIQUE after the key"] || before < n
		}
		for _, fk := range ct.GetForeignKeys() {
			kinds["a foreign key with "+strings.ToLower(strings.TrimPrefix(fk.GetOnDelete().String(), "DELETE_ACTION_"))] = true
			kinds[map[bool]string{true: "a foreign key after the columns", false: "a foreign key on its column"}[fk.GetTableConstraint()]] = true
			if fk.GetParent() == ct.GetTable() {
				kinds["a foreign key to its own table"] = true
			}
		}
		for i, c := range ct.GetColumns() {
			added := len(c.GetName()) == 2 && c.GetName()[0] == 'z'
			switch {
			case c.HasDefault() && c.GetDefault().HasLiteral():
				kinds["a default that is a constant"] = true
			case c.HasDefault():
				kinds["a default that is computed"] = true
			}
			if added && len(t.Rows) > 0 {
				kinds["an added column of a table with rows"] = true
			}
			for _, row := range t.Rows {
				if row[i].HasNull() {
					kinds["a row with NULL"] = true
				}
			}
		}
		for _, ci := range t.Indexes {
			kinds[map[bool]string{true: "a unique index", false: "an index that is not unique"}[ci.GetUnique()]] = true
			if slices.ContainsFunc(ci.GetColumns(), func(c *s4qlpb.IndexColumn) bool { return c.GetDescending() }) {
				kinds["an index with DESC"] = true
			}
		}
		if !slices.IsSortedFunc(t.Indexes, func(a, b *s4qlpb.CreateIndex) int { return cmp.Compare(a.GetIndex(), b.GetIndex()) }) {
			kinds["indexes in another order than their names"] = true
		}
	}
	var names []string
	for kind, ok := range kinds {
		if ok {
			names = append(names, kind)
		}
	}
	slices.Sort(names)
	return names
}

// logOf the store of the instance, as [readLog] reads it, and the bytes of its commit objects.
func (i *instance) logOf() (log []logCommit, bytes uint64) {
	log = readLog(i.store)
	return log, logBytes(log)
}

// logBytes of the commit objects of log together.
func logBytes(log []logCommit) (bytes uint64) {
	for _, c := range log {
		bytes += c.size
	}
	return bytes
}

// startSnapshots opens the instance again so that its snapshots have parts of a size that draw gives.
func (p *pair) startSnapshots(draw uint64, options engine.Options) *snapshots {
	p.t.Helper()
	s := newSnapshots(draw)
	p.i.partSize = s.partSize
	p.i.restart(false, options)
	return s
}

// restartOnEmpty opens the instance on an empty cache, which starts from the snapshot that the manifest names, if
// there is one. It gives what is wrong, or "".
func (p *pair) restartOnEmpty(s *snapshots, options engine.Options) string {
	p.t.Helper()
	p.i.restart(true, options)
	switch start := p.i.start; {
	case start.unusable != "":
		return "an instance with an empty cache cannot use the snapshot that the manifest names: " + start.unusable
	case s.named != (start.source == "snapshot"):
		return fmt.Sprintf("an instance with an empty cache starts from the %v, and that the manifest names a snapshot is %v", start.source, s.named)
	case s.named && start.commits > 0:
		p.count("snapshots: open from the snapshot that the manifest names and the commits after it")
	case s.named:
		p.count("snapshots: open from the snapshot that the manifest names, of the last commit")
	}
	return ""
}

// writeSnapshot of the cache of the instance, and compare it with SQLite's state. It gives the name of its head,
// or no name for an empty log, and what is wrong, or "".
func (p *pair) writeSnapshot(s *snapshots, by string) (format.Name, string) {
	p.t.Helper()
	name, err := s.write(p.t.Context(), p.i.d, by)
	if errors.Is(err, errNoCommit) {
		return format.Name{}, ""
	}
	if err != nil {
		return format.Name{}, fmt.Sprintf("the snapshot of %v: %v", by, err)
	}
	log, size := p.i.logOf()
	return name, s.check(s.taken[len(s.taken)-1], log[len(log)-1].name, len(log), size, p.o.state(p.t), p.count)
}

// takeSnapshot is [pair.writeSnapshot], after which the instance writes the same snapshot to the store, with parts
// of the same size if [pair.startSnapshots] has opened it, and the manifest names it.
func (p *pair) takeSnapshot(s *snapshots, by string) (format.Name, string) {
	p.t.Helper()
	name, failure := p.writeSnapshot(s, by)
	if failure != "" || name == (format.Name{}) {
		return name, failure
	}
	named, _, err := p.i.d.Snapshot(p.t.Context())
	if err != nil {
		return format.Name{}, fmt.Sprintf("%v cannot name a snapshot: %v", by, err)
	}
	if p.i.partSize == s.partSize && named != name {
		return format.Name{}, fmt.Sprintf("%v names the snapshot %v of a state of which it wrote %v", by, named, name)
	}
	s.named = true
	return name, ""
}

// restartFromSnapshot closes the instance, and opens it on a new cache that the snapshot of the name was loaded
// into. It gives what is wrong, or "".
func (p *pair) restartFromSnapshot(s *snapshots, name format.Name, options engine.Options, draw uint64) string {
	p.t.Helper()
	p.i.close()
	p.i.newCache()
	if failure := s.load(context.WithoutCancel(p.t.Context()), p.i.path, p.i.coreOptions(), name, draw); failure != "" {
		return failure
	}
	p.i.open(false, options)
	return ""
}

// replaysAlike opens the instance on an empty cache that starts from the snapshot that the manifest names, if it
// names one, and on one that replays the whole log, and compares the snapshots of both with one of the cache that
// the instance had, if the log holds a commit. It gives what is wrong, or "".
func (p *pair) replaysAlike(s *snapshots, options engine.Options) string {
	p.t.Helper()
	name, failure := p.writeSnapshot(s, "the instance at the end")
	if failure != "" || name == (format.Name{}) {
		return failure
	}
	alike := func(by string) string {
		other, failure := p.writeSnapshot(s, by)
		if failure == "" && other != name {
			failure = fmt.Sprintf("%v gives the snapshot %v, and the instance at the end %v", by, other, name)
		}
		return failure
	}
	if s.named {
		failure = p.restartOnEmpty(s, options)
		if failure == "" {
			failure = alike("an open from a snapshot")
		}
		if failure != "" {
			return failure
		}
	}
	p.i.logAlone = true
	defer func() { p.i.logAlone = false }()
	p.i.restart(true, options)
	if source := p.i.start.source; source != "log" {
		return fmt.Sprintf("the replay of the whole log starts from the %v", source)
	}
	return alike("a replay of the log")
}

// snapshooter writes a snapshot of the cache of n now and then, while the callers of n run statements.
func (r *run) snapshooter(ctx context.Context, n *node, rnd hostRand) {
	for n.callers.Load() > 0 {
		_ = n.inst.Sleep(ctx, time.Duration(1_000+rnd.IntN(15_000))*time.Millisecond)
		if n.reopening.Load() {
			continue
		}
		r.snapshot(ctx, n, n.name)
	}
}

// snapshot of the cache of n, which by names. It fails without a violation only while n closes, and while n does
// not hold the lease, which a read takes.
func (r *run) snapshot(ctx context.Context, n *node, by string) {
	d, _ := n.current()
	name, err := r.snaps.write(ctx, d, by)
	switch {
	case err == nil:
		r.world.Trace(ctx, "%v writes the snapshot %v", by, name)
	case errors.Is(err, errNoCommit) || errors.Is(err, core.ErrNoLease) || n.reopening.Load():
	default:
		if now, _ := n.current(); now == d {
			r.violate(ctx, "%v cannot write a snapshot: %v", by, err)
		}
	}
}

// loadSnapshot loads one of the last snapshots of the run into the cache at path, which is not there, for a new
// node, if the run has one. It reports whether it did.
func (r *run) loadSnapshot(ctx context.Context, path string) bool {
	if r.snaps == nil || len(r.snaps.taken) == 0 {
		return false
	}
	taken := r.snaps.taken
	name := taken[len(taken)-1-int(r.world.Uint64()%uint64(min(4, len(taken))))].name
	r.world.Trace(ctx, "the snapshot %v is loaded into %v", name, filepath.Base(path))
	opts := coretest.SyncOff(core.Options{BusyTimeout: time.Minute})
	for _, bug := range r.w.bugs {
		coretest.PlantSnapshot(&opts, bug, r.commitBefore)
	}
	if failure := r.snaps.load(ctx, path, opts, name, r.world.Uint64()); failure != "" {
		r.violate(ctx, "%v", failure)
		return false
	}
	return true
}

// commitBefore gives the commit of the log before the given one, which a bug of a position records for it.
func (r *run) commitBefore(name format.Name) format.Name {
	log := readLog(r.store)
	if at := slices.IndexFunc(log, func(c logCommit) bool { return c.name == name }); at > 0 {
		return log[at-1].name
	}
	return format.EmptyLog
}

// checkSnapshots of the first commits of log, commits of them, against want, SQLite's state after them. It
// neither checks nor counts again what [snapshots.checked] covers.
func (r *run) checkSnapshots(ctx context.Context, log []logCommit, commits int, want func() string) {
	if r.snaps == nil || commits == 0 {
		return
	}
	at := log[commits-1].name
	var first *takenSnapshot
	two := false
	for i, taken := range r.snaps.taken {
		if taken.at != at {
			continue
		}
		if first == nil {
			first = &taken
			if i < r.snaps.checked {
				continue
			}
			if failure := r.snaps.check(taken, at, commits, logBytes(log[:commits]), want(), r.event); failure != "" {
				r.violate(ctx, "commit %v: %v", commits, failure)
			}
			continue
		}
		if taken.name != first.name {
			r.violate(ctx, "commit %v: %v and %v wrote other snapshots of it, %v and %v", commits, first.by, taken.by, first.name, taken.name)
		}
		if taken.by != first.by && !two {
			two = true
			if i < r.snaps.checked {
				continue
			}
			r.event("snapshots: a commit whose snapshot two caches gave")
		}
	}
}

// verifySnapshots opens a new cache that a snapshot of the run was loaded into, which catches up with the log,
// and compares it with want, SQLite's state after the log, and with replayed, the snapshot that a replay of the
// whole log gave.
//
// It then opens an instance on an empty cache, which starts from the snapshot that the manifest names, if it names
// one, and compares it in the same way.
func (r *run) verifySnapshots(ctx context.Context, log []logCommit, want string, replayed format.Name) {
	for _, taken := range r.snaps.taken {
		if !slices.ContainsFunc(log, func(c logCommit) bool { return c.name == taken.at }) {
			r.violate(ctx, "%v wrote a snapshot of the commit %v, which the log does not have", taken.by, taken.at)
			return
		}
	}
	if path := filepath.Join(r.dir, "loaded.db"); r.loadSnapshot(ctx, path) {
		r.checkCache(ctx, path, "integrity checks after a load of a snapshot")
		r.verifyLoaded(ctx, "loaded", path, want, replayed)
	}
	if r.namesSnapshot(ctx) {
		path := filepath.Join(r.dir, "opened.db")
		r.verifyLoaded(ctx, "opened", path, want, replayed)
		r.checkCache(ctx, path, "integrity checks after an open from a snapshot")
	}
}

// namesSnapshot reports whether the manifest names a snapshot now.
func (r *run) namesSnapshot(ctx context.Context) bool {
	data, _, ok := r.store.Object("db/manifest.json")
	if !ok {
		return false
	}
	man, err := format.ParseManifest(data)
	if err != nil {
		r.violate(ctx, "the manifest: %v", err)
	}
	return man.Snapshot != (format.Name{})
}

// checkSource requires that the first catch-up of n started from want, "log" or "snapshot", if n caught up at all, so
// that a comparison of two caches is not one of two that were made in the same way.
func (r *run) checkSource(ctx context.Context, n *node, want string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.sources) > 0 && n.sources[0] != want || want == "snapshot" && len(n.sources) == 0 {
		r.violate(ctx, "the node %v started from %v, and not from the %v", n.name, n.sources, want)
	}
}

// verifyLoaded opens a node with the given name on the cache at path, and compares it as [run.verifySnapshots]
// says.
func (r *run) verifyLoaded(ctx context.Context, name, path, want string, replayed format.Name) {
	n := &node{name: name, inst: r.world.NewInstance(name), path: path, lease: time.Minute}
	n.client = r.store.Client(name, n.inst)
	n.do(ctx, name, func(ctx context.Context) {
		if err := r.open(ctx, n); err != nil {
			r.violate(ctx, "open the cache of a snapshot: %v", err)
			return
		}
		defer r.close(ctx, n)
		ctx, cancel := n.inst.WithTimeout(ctx, 10*time.Minute)
		defer cancel()
		d, _ := n.current()
		if err := d.Wait(ctx); err != nil {
			r.violate(ctx, "the cache of a snapshot does not serve: %v", err)
			return
		}
		if name == "opened" {
			r.checkSource(ctx, n, "snapshot")
		}
		got, err := coreState(ctx, d)
		if err != nil {
			r.violate(ctx, "the state of the cache of a snapshot: %v", err)
		} else if got != want {
			r.violate(ctx, "the cache of a snapshot, after the rest of the log, holds\n%v\nand SQLite\n%v", got, want)
		}
		name, err := r.snaps.write(ctx, d, "the cache of a snapshot")
		if err != nil {
			r.violate(ctx, "the snapshot of the cache of a snapshot: %v", err)
		} else if name != replayed {
			r.violate(ctx, "the cache of a snapshot, after the rest of the log, gives the snapshot %v, and the replay %v", name, replayed)
		}
	})
}

func TestSnapshots_load(t *testing.T) {
	t.Run("should start an engine from a snapshot, go on from it, and give the snapshot of a replay", func(t *testing.T) {
		i := newInstance(t, engine.Options{})
		defer i.close()
		p := newPair(t, i, nil)
		p.of(stmttest.Snapshots)
		defer p.other.close()
		s := newSnapshots(1)
		run := func(srcs ...string) {
			t.Helper()
			for _, src := range srcs {
				is.Equal(t, "", p.step(stmttest.Call{Src: src, Supported: true}))
			}
		}
		run("create table p (a text, k int unique, b blob, primary key (b, a)) strict, without rowid",
			"create table c (k int primary key, p int references p (k) on delete cascade, d text default ('x' || 'y')) strict, without rowid",
			"create index z on c (d desc)", "create index a on c (p)",
			"insert into p values ('a', 1, x'00'), ('b', 2, x''), ('c', null, x'01')",
			"insert into c (k, p) values (1, 1), (2, 1), (3, 2)",
			"alter table c add column n real not null default 0.5")
		name, failure := p.takeSnapshot(s, "the writer")
		is.Equal(t, "", failure)
		run("insert into c (k) values (4)", "delete from p where k = 1", "alter table p add column n int default 7")

		is.Equal(t, "", p.restartFromSnapshot(s, name, engine.Options{}, 1))
		is.Equal(t, p.o.state(t), i.state())
		run("insert into c (k, p) values (5, 2)", "delete from p where k = 2")
		is.Equal(t, "", p.replaysAlike(s, engine.Options{}))
	})
}
