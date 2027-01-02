package main

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/core/coretest"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/host"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/store"
	"maragu.dev/s4ql/internal/store/s3store"
	"maragu.dev/s4ql/internal/store/s3test"
)

// The size of the log of [TestRealLog], which is small unless a run asks for more: the commits, the bytes of an insert
// into the table with the most bytes, the least commits between two snapshots, the size of a part of a snapshot, 0 for
// that of the format, and the seed of the workload.
var (
	logCommits   = flag.Int("commits", 200, "commits of the log of TestRealLog")
	logChunk     = flag.Int("chunk", 4<<10, "bytes of an insert into the largest table of the log of TestRealLog")
	logSnapshots = flag.Int("snapshotcommits", 15, "least commits between two snapshots of the log of TestRealLog")
	logPart      = flag.Int("part", 16<<10, "size of a part of a snapshot of TestRealLog, 0 for that of the format")
	logSeed      = flag.Uint64("logseed", 1, "seed of the workload of TestRealLog")
)

// size of a log.
type size struct {
	Commits, Chunk, Snapshots, Part int
	Seed                            uint64
	// Bug is a planted bug of a snapshot that every instance with snapshots has, or empty.
	Bug string
}

// options of an instance that writes snapshots, whose lease lasts longer than any test, so that no instance takes it
// from another that is slow, and is released by a close.
func (z size) options() core.Options {
	return coretest.SnapshotPart(coretest.SyncOff(core.Options{BusyTimeout: time.Minute, Lease: 24 * time.Hour, Watch: time.Second, SnapshotCommits: z.Snapshots}), z.Part)
}

// planted is options with the bug, if there is one, in an instance of the database in s.
func (z size) planted(t testing.TB, s getter) core.Options {
	t.Helper()
	o := z.options()
	if z.Bug != "" {
		is.True(t, coretest.PlantSnapshot(&o, z.Bug, func(name format.Name) format.Name { return parentIn(t, s, name) }), z.Bug)
	}
	return o
}

// parentIn is the commit before the one with the given name in the log of the database in s.
func parentIn(t testing.TB, s getter, name format.Name) format.Name {
	body, _, err := s.Get(t.Context(), core.CommitKey("db", name))
	is.NotError(t, err)
	parent, err := parentOf(name, body)
	is.NotError(t, errors.Join(err, body.Close()))
	return parent
}

// recorder is a [store.Store] that says what goes through it.
type recorder struct {
	store.Store

	mu sync.Mutex
	// commits counts the commit objects that were created.
	commits int
	// named are the snapshots that a manifest was sent with, in their order, each once. Every object of them was in
	// the store before, whether that write succeeded or not.
	named []named
	// tell is told of each of them, if it is not nil.
	tell func(n named)
	// gate is called once, in the middle of the next upload of an object of a snapshot of least bytes or more.
	gate  func(ctx context.Context, key string)
	least int64
}

// named is a snapshot, and the head of the log in the manifest that came to name it.
type named struct {
	Snapshot, Head format.Name
	// Swapped is whether that write of the manifest is known to have succeeded.
	Swapped bool
}

func (r *recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.commits
}

func (r *recorder) snapshots() []named {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.named)
}

// arm the gate, which is open again after one call.
func (r *recorder) arm(least int64, gate func(ctx context.Context, key string)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gate, r.least = gate, least
}

func (r *recorder) Create(ctx context.Context, key string, content io.ReadSeeker, checksum *store.Checksum) (store.Version, error) {
	if strings.HasPrefix(key, "db/snapshots/") {
		size, err := content.Seek(0, io.SeekEnd)
		if err != nil {
			return "", err
		}
		if _, err := content.Seek(0, io.SeekStart); err != nil {
			return "", err
		}
		r.mu.Lock()
		if r.gate != nil && size >= r.least {
			content = &halfway{ReadSeeker: content, half: size / 2, at: func() {
				// An upload that fails before this leaves the gate to the next one.
				r.mu.Lock()
				gate := r.gate
				r.gate = nil
				r.mu.Unlock()
				if gate != nil {
					gate(ctx, key)
				}
			}}
		}
		r.mu.Unlock()
	}
	version, err := r.Store.Create(ctx, key, content, checksum)
	if err == nil && strings.HasPrefix(key, "db/commits/") {
		r.mu.Lock()
		r.commits++
		r.mu.Unlock()
	}
	return version, err
}

func (r *recorder) Swap(ctx context.Context, key string, from store.Version, content io.ReadSeeker, checksum *store.Checksum) (store.Version, error) {
	data, err := io.ReadAll(content)
	if err != nil {
		return "", err
	}
	man, err := format.ParseManifest(data)
	if err != nil {
		return "", err
	}
	n := named{Snapshot: man.Snapshot, Head: man.Head}
	r.mu.Lock()
	isNew := n.Snapshot != (format.Name{}) && !slices.ContainsFunc(r.named, func(o named) bool { return o.Snapshot == n.Snapshot })
	if isNew {
		r.named = append(r.named, n)
	}
	r.mu.Unlock()
	if isNew && r.tell != nil {
		r.tell(n)
	}
	version, err := r.Store.Swap(ctx, key, from, bytes.NewReader(data), checksum)
	if err == nil && isNew {
		r.mu.Lock()
		r.named[slices.IndexFunc(r.named, func(o named) bool { return o.Snapshot == n.Snapshot })].Swapped = true
		r.mu.Unlock()
	}
	return version, err
}

// halfway is content that calls at, once, when half of it is read.
type halfway struct {
	io.ReadSeeker
	read, half int64
	at         func()
}

func (h *halfway) Read(p []byte) (int, error) {
	if h.at != nil && h.read >= h.half {
		at := h.at
		h.at = nil
		at()
	}
	if h.at != nil && h.read < h.half {
		p = p[:min(int64(len(p)), h.half-h.read)]
	}
	n, err := h.ReadSeeker.Read(p)
	h.read += int64(n)
	return n, err
}

func (h *halfway) Seek(offset int64, whence int) (int64, error) {
	n, err := h.ReadSeeker.Seek(offset, whence)
	h.read = n
	return n, err
}

// fork is a database that goes on from another, which stays as it is: what is written under the prefix "db" goes under
// another one, and what was not written there is read from "db".
type fork struct {
	store.Store
	to string

	mu  sync.Mutex
	own map[string]bool
}

// newFork of the database in s, whose manifest no instance holds, and which nothing changes from now on.
func newFork(t testing.TB, s store.Store, to string) *fork {
	t.Helper()
	f := &fork{Store: s, to: to, own: map[string]bool{}}
	body, _, err := s.Get(t.Context(), core.ManifestKey("db"))
	is.NotError(t, err)
	data, err := io.ReadAll(body)
	is.NotError(t, errors.Join(err, body.Close()))
	_, err = f.Create(t.Context(), core.ManifestKey("db"), bytes.NewReader(data), nil)
	is.NotError(t, err)
	return f
}

// key of an object of the fork, for a write or a read of it.
func (f *fork) key(key string, writes bool) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if writes {
		f.own[key] = true
	}
	if f.own[key] {
		return f.to + strings.TrimPrefix(key, "db")
	}
	return key
}

func (f *fork) Get(ctx context.Context, key string) (io.ReadCloser, store.Version, error) {
	return f.Store.Get(ctx, f.key(key, false))
}

func (f *fork) Create(ctx context.Context, key string, content io.ReadSeeker, checksum *store.Checksum) (store.Version, error) {
	return f.Store.Create(ctx, f.key(key, true), content, checksum)
}

func (f *fork) Swap(ctx context.Context, key string, from store.Version, content io.ReadSeeker, checksum *store.Checksum) (store.Version, error) {
	return f.Store.Swap(ctx, f.key(key, true), from, content, checksum)
}

// under is s with every key under the prefix.
type under struct {
	store.Store
	prefix string
}

func (u under) Get(ctx context.Context, key string) (io.ReadCloser, store.Version, error) {
	return u.Store.Get(ctx, u.prefix+key)
}

func (u under) Create(ctx context.Context, key string, content io.ReadSeeker, checksum *store.Checksum) (store.Version, error) {
	return u.Store.Create(ctx, u.prefix+key, content, checksum)
}

func (u under) Swap(ctx context.Context, key string, from store.Version, content io.ReadSeeker, checksum *store.Checksum) (store.Version, error) {
	return u.Store.Swap(ctx, u.prefix+key, from, content, checksum)
}

// requests counts the requests of a client of S3, from its events.
type requests struct {
	mu     sync.Mutex
	counts map[string]int
	bytes  map[string]int64
}

func (r *requests) Enabled(context.Context, slog.Level) bool { return true }
func (r *requests) WithAttrs([]slog.Attr) slog.Handler       { return r }
func (r *requests) WithGroup(string) slog.Handler            { return r }

func (r *requests) Handle(_ context.Context, rec slog.Record) error {
	var operation, outcome string
	var n int64
	rec.Attrs(func(a slog.Attr) bool {
		switch a.Key {
		case "operation":
			operation = a.Value.String()
		case "outcome":
			outcome = a.Value.String()
		case "store.bytes":
			n = a.Value.Int64()
		}
		return true
	})
	r.mu.Lock()
	defer r.mu.Unlock()
	r.counts[operation+" "+outcome]++
	r.bytes[operation] += n
	return nil
}

func (r *requests) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return fmt.Sprintf("requests %v, bytes %v", r.counts, r.bytes)
}

// census reads the objects of a log for the check, and counts what they hold.
type census struct {
	getter

	mu sync.Mutex
	// commits by their names, and order the names of the log from the newest to the oldest, as the check reads it.
	commits map[format.Name]*counted
	order   []format.Name
	// heads are the heads of the snapshots, by their names.
	heads map[format.Name]*s4qlpb.Snapshot
}

// counted is a commit object: its size, and how many changes of each kind and values of each form it holds.
type counted struct {
	size  int
	kinds map[string]int
}

func (c *census) Get(ctx context.Context, key string) (io.ReadCloser, store.Version, error) {
	body, version, err := c.getter.Get(ctx, key)
	if err != nil || !strings.Contains(key, "/commits/") && !strings.Contains(key, "/snapshots/") {
		return body, version, err
	}
	data, err := io.ReadAll(body)
	if err = errors.Join(err, body.Close()); err != nil {
		return nil, "", err
	}
	name, err := format.ParseName(filepath.Base(key))
	if err != nil {
		return nil, "", err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if strings.Contains(key, "/commits/") {
		if c.commits[name] == nil {
			c.order = append(c.order, name)
		}
		c.commits[name] = count(data, name)
	} else if head, err := format.ReadSnapshot(bytes.NewReader(data), name); err == nil {
		// Every other object is a part.
		c.heads[name] = head
	}
	return io.NopCloser(bytes.NewReader(data)), version, nil
}

// count what the commit object with the given name holds. The check says what is wrong with one that cannot be read.
func count(data []byte, name format.Name) *counted {
	c := &counted{size: len(data), kinds: map[string]int{}}
	r := format.NewCommitReader(bytes.NewReader(data), name)
	if _, err := r.Header(); err != nil {
		return c
	}
	for {
		change, _, err := r.Next()
		if err != nil {
			return c
		}
		if change == nil {
			continue
		}
		c.kinds[change.WhichKind().String()]++
		if ct := change.GetCreateTable(); ct != nil {
			for _, column := range ct.GetColumns() {
				c.kinds["column "+column.GetType().String()]++
			}
			c.kinds["unique set"] += len(ct.GetUnique())
			for _, fk := range ct.GetForeignKeys() {
				c.kinds["foreign key, "+fk.GetOnDelete().String()]++
			}
		}
		if change.GetCreateIndex().GetUnique() {
			c.kinds["unique index"]++
		}
		for _, row := range change.GetUpsertRows().GetRows() {
			for _, v := range row.GetValues() {
				switch {
				case v.HasNull():
					c.kinds["NULL"]++
				case v.HasText() && v.GetText() == "", v.HasBlob() && len(v.GetBlob()) == 0:
					c.kinds["empty value"]++
				case len(v.GetBlob()) > *logChunk/3:
					c.kinds["large value"]++
				}
			}
		}
	}
}

// report says what the log holds, and fails the test if it lacks what it is for.
func (c *census) report(t testing.TB, snapshots []named) {
	t.Helper()
	slices.Reverse(c.order)
	at := map[format.Name]int{}
	total := 0
	for i, name := range c.order {
		at[name] = i
		total += c.commits[name].size
	}
	// of is the place in the log of the commit of each snapshot.
	var of []int
	// behind is how many snapshots were named after later commits, and several the number of those with a table in
	// several parts.
	var behind, several, most, parts int
	var largest uint64
	for _, n := range snapshots {
		commit := at[format.Name(c.heads[n.Snapshot].GetHeader().GetCommit())]
		of = append(of, commit)
		if n.Swapped && at[n.Head] > commit {
			behind++
		}
		var bytes uint64
		more := false
		for _, table := range c.heads[n.Snapshot].GetTables() {
			parts += len(table.GetParts())
			most, more = max(most, len(table.GetParts())), more || len(table.GetParts()) > 1
			for _, part := range table.GetParts() {
				bytes += part.GetBytes()
			}
		}
		if more {
			several++
		}
		largest = max(largest, bytes)
	}
	slices.Sort(of)
	is.True(t, len(of) > 2, fmt.Sprint("the log names ", len(of), " snapshots"))
	newest := c.heads[snapshots[len(snapshots)-1].Snapshot]
	t.Logf("the log: %v commits of %v bytes; %v snapshots, %v of them named after later commits, with %v parts, the largest of %v bytes, and %v with a table in several parts, at most %v; the newest has %v tables",
		len(c.order), total, len(snapshots), behind, parts, largest, several, most, len(newest.GetTables()))
	is.True(t, behind > 0, "no snapshot was written while commits went on")
	is.True(t, several > 0, "no snapshot has a table in several parts")

	totals, intervals := map[string]int{}, map[string]int{}
	for i := range of[1:] {
		kinds := map[string]bool{}
		for _, name := range c.order[of[i]+1 : of[i+1]+1] {
			for kind, n := range c.commits[name].kinds {
				totals[kind] += n
				kinds[kind] = true
			}
		}
		for kind := range kinds {
			intervals[kind]++
		}
	}
	for _, kind := range slices.Sorted(maps.Keys(totals)) {
		t.Logf("between two snapshots: %v, %v times, between %v of %v", kind, totals[kind], intervals[kind], len(of)-1)
	}
	for _, kind := range []string{
		"create_table", "drop_table", "upsert_rows", "delete_rows", "create_index", "drop_index", "add_column", "drop_column", "rename_column", "rename_table",
		"column TYPE_INT", "column TYPE_INTEGER", "column TYPE_REAL", "column TYPE_TEXT", "column TYPE_BLOB",
		"unique set", "unique index", "foreign key, DELETE_ACTION_CASCADE", "NULL", "empty value", "large value",
	} {
		is.True(t, totals[kind] > 0, "no "+kind+" between two snapshots")
	}
}

// checkAll checks every snapshot of the database in s against the log, and gives what the log holds.
func checkAll(t testing.TB, h host.Host, s getter, z size, snapshots []named) (*census, error) {
	t.Helper()
	c := &census{getter: s, commits: map[format.Name]*counted{}, heads: map[format.Name]*s4qlpb.Snapshot{}}
	var names []format.Name
	for _, n := range snapshots {
		names = append(names, n.Snapshot)
	}
	var out strings.Builder
	err := check(t.Context(), &out, h, c, "db", t.TempDir(), core.Options{}, names...)
	if err == nil {
		is.Equal(t, len(names), strings.Count(out.String(), "the snapshot holds what the log gives"))
		if z.Part == 0 {
			is.Equal(t, 0, strings.Count(out.String(), "another way"), out.String())
		}
	}
	return c, err
}

// catchUps are the events of the instances that caught up.
type catchUps struct {
	mu      sync.Mutex
	sources []string
}

func (c *catchUps) Enabled(context.Context, slog.Level) bool { return true }
func (c *catchUps) WithAttrs([]slog.Attr) slog.Handler       { return c }
func (c *catchUps) WithGroup(string) slog.Handler            { return c }

// Handle keeps the source of an event catch_up, and the name of the event of a snapshot that is of no use.
func (c *catchUps) Handle(_ context.Context, rec slog.Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if rec.Message == "snapshot_unusable" {
		c.sources = append(c.sources, rec.Message)
	}
	rec.Attrs(func(a slog.Attr) bool {
		if rec.Message == "catch_up" && a.Key == "catch_up.source" {
			c.sources = append(c.sources, a.Value.String())
		}
		return true
	})
	return nil
}

func (c *catchUps) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return fmt.Sprint(c.sources)
}

// forked opens one instance on an empty cache that starts from the newest snapshot and one that applies the whole log,
// each on a fork of its own of the database in s, and compares what they hold. Both then run the same statements, until
// there are commits more of them and the first has written a snapshot. Each statement must give the same answer. They are
// compared again, and the snapshots of the first are checked against its log. An error wraps [errDiffers].
func forked(t testing.TB, h host.Host, s store.Store, z size, commits int) error {
	t.Helper()
	newest, log := &recorder{Store: newFork(t, s, "fork1")}, &recorder{Store: newFork(t, s, "fork2")}
	var events [2]catchUps
	on := make([]*instance, 2)
	for n, view := range []store.Store{newest, coretest.LogAlone(log, "db")} {
		o := z.planted(t, newest)
		if n == 1 {
			o = z.options()
			o.SnapshotCommits = -1
		}
		o.Logger = slog.New(&events[n])
		on[n] = open(t, h, view, t.TempDir(), z.Seed, o)
		if err := on[n].d.Wait(t.Context()); err != nil {
			return fmt.Errorf("%w: an instance with an empty cache does not open, after %v: %w", errDiffers, &events[n], err)
		}
	}
	if got := fmt.Sprint(&events[0], &events[1]); got != "[snapshot] [log]" {
		return fmt.Errorf("%w: the instances opened from %v, and not from the snapshot and the log", errDiffers, got)
	}
	compare := func(when string, sameLog bool) error {
		t.Helper()
		want, err := on[1].state(t.Context())
		if err != nil {
			return err
		}
		got, err := on[0].state(t.Context())
		if err != nil {
			return fmt.Errorf("%w: %v, the instance from the snapshot has stopped: %w", errDiffers, when, err)
		}
		loaded, replayed := readerOf(t, on[0]), readerOf(t, on[1])
		where, err := readDifference(t.Context(), replayed, loaded)
		if where == "" && got.sameTables(want) && got.head.GetHeader().GetCommits() == want.head.GetHeader().GetCommits() && (!sameLog || got.position == want.position) {
			return errors.Join(err, loaded.Close(t.Context()), replayed.Close(t.Context()))
		}
		if where == "" && err == nil {
			where, err = difference(t.Context(), replayed, loaded, want.head, got.head)
		}
		if err := errors.Join(err, loaded.Close(t.Context()), replayed.Close(t.Context())); err != nil {
			return err
		}
		return fmt.Errorf("%w: %v, the instance from the snapshot is at %v, and the one by the log at %v: %v", errDiffers, when, got.position, want.position, where)
	}
	if err := compare("after the open", true); err != nil {
		return err
	}
	w := newWorkload(z.Seed+1000, z.Chunk, on...)
	// The manifest of the fork names a snapshot already.
	w.until(t, func() bool { return newest.count() >= commits && len(newest.snapshots()) > 1 })
	if w.differs != nil {
		return w.differs
	}
	if err := compare("after the same statements", false); err != nil {
		return err
	}
	t.Logf("the two instances gave the same answers to %v statements and hold the same after %v commits more", w.answers, newest.count())
	for _, i := range on {
		i.close(t)
	}
	if _, err := checkAll(t, h, newest, z, newest.snapshots()); err != nil {
		return fmt.Errorf("a snapshot of the instance that opened from one: %w", err)
	}
	return nil
}

// readerOf the instance.
func readerOf(t testing.TB, i *instance) *core.Reader {
	t.Helper()
	rd, err := i.d.Reader(t.Context())
	is.NotError(t, err)
	return rd
}

// realLog writes a log to the database in the bucket of the options, under the prefix, with every handover of the lease
// that a real store sees, and checks it. An error is of a snapshot that differs from the log, or of an instance from one
// that differs from one by the log. While differs is true, a failure of the test may come from such a difference, and the
// objects are evidence of it.
//
//  1. One instance writes two commits in five, while another waits for the lease and refuses every statement. One of
//     its snapshots is held in the middle of an upload until more commits are there. It closes.
//  2. The one that waited takes over, and is closed in the middle of the upload of a snapshot.
//  3. A process of its own takes over on an empty cache, and is killed in the middle of the upload of a snapshot.
//  4. An instance opens on the cache of that process, waits until the lease has run out, and writes the rest.
func realLog(t testing.TB, o s3store.Options, prefix string, z size, differs *bool) error {
	t.Helper()
	sent := &requests{counts: map[string]int{}, bytes: map[string]int64{}}
	o.Logger = slog.New(sent)
	started := time.Now()
	changed := map[string]int64{}
	phase := func(what string) {
		t.Helper()
		t.Logf("%v after %v: %v", what, time.Since(started).Round(time.Second), sent)
	}
	h := host.New()
	client, err := s3store.New(t.Context(), o)
	is.NotError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	s := under{Store: client, prefix: prefix}

	first, second := &recorder{Store: s}, &recorder{Store: s}
	a := open(t, h, first, t.TempDir(), z.Seed, z.options())
	a.evidence = func() { *differs = true }
	a.wait(t)
	b := open(t, h, second, t.TempDir(), z.Seed+1, z.options())
	b.evidence = a.evidence
	w := newWorkload(z.Seed, z.Chunk, a)
	// An upload of this size or more has rows of the largest table, which each snapshot after an insert into it sends.
	part := int64(z.Chunk / 4)
	held, release := make(chan struct{}), make(chan struct{})
	heldAt, released, before := 0, false, 0
	w.after = func() {
		n := first.count()
		switch {
		case heldAt == 0 && n >= z.Commits/5 && !a.inTx:
			heldAt = -1
			first.arm(part, func(ctx context.Context, _ string) {
				close(held)
				select {
				case <-release:
				case <-ctx.Done():
				}
			})
		case heldAt == -1:
			select {
			case <-held:
				heldAt = n
				// The one that waits for the lease refuses while the holder writes.
				for _, src := range []string{`select count(*) from own_users`, `delete from own_users`} {
					_, err := b.c.Exec(t.Context(), src)
					is.Error(t, core.ErrNoLease, err)
				}
			default:
			}
		case heldAt > 0 && !released && n >= heldAt+3:
			released, before = true, len(first.snapshots())
			close(release)
		}
	}
	w.until(t, func() bool { return released && len(first.snapshots()) > before && first.count() >= z.Commits*2/5 })
	a.close(t)
	maps.Copy(changed, w.changed)
	phase("the first instance is closed")

	b.wait(t)
	w = newWorkload(z.Seed+2, z.Chunk, b)
	w.until(t, func() bool { return second.count() >= z.Commits/5 })
	// A whole snapshot first, so that the next one is that of the call.
	_, _, err = b.d.Snapshot(t.Context())
	b.judge(t, "the snapshot", err)
	is.NotError(t, err)
	half := make(chan struct{})
	second.arm(part, func(ctx context.Context, _ string) {
		close(half)
		<-ctx.Done()
	})
	w.bodies(t, int64(z.Seed+3)<<32)
	failed := make(chan error, 1)
	go func() {
		_, _, err := b.d.Snapshot(t.Context())
		failed <- err
	}()
	select {
	case <-half:
	case err := <-failed:
		t.Fatalf("the snapshot that is to be cut off has ended: %v", err)
	}
	b.close(t)
	is.Error(t, core.ErrStopped, <-failed)
	phase("the second instance is closed in the middle of an upload")

	dir := t.TempDir()
	// The process cannot say so when one of its instances stops.
	*differs = true
	third := killed(t, writer{Options: o, Prefix: prefix, Dir: dir, Size: z})
	*differs = false
	phase("the third instance is killed in the middle of an upload")

	last := &recorder{Store: s}
	d := open(t, h, last, dir, z.Seed+4, z.options())
	d.evidence = a.evidence
	d.wait(t)
	w = newWorkload(z.Seed+5, z.Chunk, d)
	w.until(t, func() bool { return last.count() >= z.Commits*3/10 && len(last.snapshots()) > 1 })
	d.close(t)
	phase("the log is written")

	// A takeover writes the name that is there again.
	var snapshots []named
	for _, n := range slices.Concat(first.snapshots(), second.snapshots(), third, last.snapshots()) {
		if !slices.ContainsFunc(snapshots, func(o named) bool { return o.Snapshot == n.Snapshot }) {
			snapshots = append(snapshots, n)
		}
	}
	// Whatever fails in the check, such as the load of a snapshot, may come from a difference.
	*differs = true
	c, err := checkAll(t, h, s, z, snapshots)
	if err != nil {
		return err
	}
	*differs = false
	phase("every snapshot is checked")
	c.report(t, snapshots)
	t.Logf("rows that the first instance changed in tables of the workload's own: %v", changed)
	is.True(t, changed["update"] > 0 && changed["delete"] > 0 && changed["insert"] > 0)
	// What stops the test from here on, such as an instance that stops, is evidence too.
	*differs = true
	if err := forked(t, h, s, z, max(3*z.Snapshots, z.Commits/20)); err != nil {
		return err
	}
	*differs = false
	phase("two instances are compared")
	return nil
}

// writer is what the process that is killed gets: a database, a directory for its cache, and a size.
type writer struct {
	Options s3store.Options
	Prefix  string
	Dir     string
	Size    size
}

// writerVariable is the environment variable with the [writer] of a process that [TestMain] makes one.
const writerVariable = "S4QL_SNAPSHOTCHECK_WRITER"

// killed runs a writer in a process of its own until it kills itself in the middle of the upload of a snapshot, and
// gives the snapshots that it named.
func killed(t testing.TB, w writer) []named {
	t.Helper()
	w.Options.Logger = nil
	env, err := json.Marshal(w)
	is.NotError(t, err)
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), writerVariable+"="+string(env))
	var errs bytes.Buffer
	cmd.Stderr = &errs
	out, err := cmd.Output()
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	last := lines[len(lines)-1]
	if _, ok := errors.AsType[*exec.ExitError](err); !ok || !strings.HasPrefix(last, "killed ") {
		t.Fatalf("the writer was not killed: %v\n%s\n%s", err, out, errs.Bytes())
	}
	t.Log("the writer: " + last)
	var snapshots []named
	for _, line := range lines[:len(lines)-1] {
		var n named
		is.NotError(t, json.Unmarshal([]byte(line), &n))
		snapshots = append(snapshots, n)
	}
	return snapshots
}

// TestMain makes the test binary a writer when [writerVariable] has one.
func TestMain(m *testing.M) {
	env := os.Getenv(writerVariable)
	if env == "" {
		os.Exit(m.Run())
	}
	var w writer
	if err := json.Unmarshal([]byte(env), &w); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	w.write(process{})
	os.Exit(0)
}

// write the workload from an empty cache until the process is killed in the middle of the upload of a snapshot, by
// itself: it has read half of an object and sends no more. It prints each snapshot that it names, and then the object.
func (w writer) write(t testing.TB) {
	sent := &requests{counts: map[string]int{}, bytes: map[string]int64{}}
	w.Options.Logger = slog.New(sent)
	client, err := s3store.New(t.Context(), w.Options)
	is.NotError(t, err)
	s := under{Store: client, prefix: w.Prefix}
	r := &recorder{Store: s, tell: func(n named) {
		line, err := json.Marshal(n)
		is.NotError(t, err)
		fmt.Println(string(line))
	}}
	o := w.Size.options()
	// The next instance waits for this lease. No other instance is there meanwhile.
	o.Lease = 10 * time.Second
	i := open(t, host.New(), r, w.Dir, w.Size.Seed+3, o)
	i.patient = true
	i.wait(t)
	armed := false
	l := newWorkload(w.Size.Seed+4, w.Size.Chunk, i)
	l.after = func() {
		if n := r.count(); !armed && n >= w.Size.Commits/10 {
			armed = true
			r.arm(int64(w.Size.Chunk/4), func(_ context.Context, key string) {
				fmt.Println("killed in the upload of", key, "after", r.count(), "commits;", sent)
				p, err := os.FindProcess(os.Getpid())
				if err == nil {
					err = p.Kill()
				}
				is.NotError(t, err)
				select {}
			})
		}
	}
	l.until(t, func() bool { return false })
}

// process is the [testing.TB] of a process that runs no test: a failure ends it.
type process struct{ testing.TB }

func (process) Helper()                  {}
func (process) Cleanup(func())           {}
func (process) Context() context.Context { return context.Background() }
func (process) Error(args ...any)        { process{}.Fatal(args...) }
func (process) Log(args ...any)          { fmt.Fprintln(os.Stderr, args...) }
func (process) Logf(f string, a ...any)  { fmt.Fprintf(os.Stderr, f+"\n", a...) }
func (process) FailNow()                 { os.Exit(1) }
func (process) Fatalf(format string, args ...any) {
	process{}.Fatal(fmt.Sprintf(format, args...))
}
func (process) Errorf(format string, args ...any) { process{}.Fatalf(format, args...) }
func (process) Fatal(args ...any) {
	fmt.Fprintln(os.Stderr, args...)
	os.Exit(1)
}

func TestRealLog(t *testing.T) {
	z := size{Commits: *logCommits, Chunk: *logChunk, Snapshots: *logSnapshots, Part: *logPart, Seed: *logSeed}

	t.Run("should find nothing that differs in a fake server", func(t *testing.T) {
		s3test.Isolate(t)
		is.NotError(t, realLog(t, fakeOptions(s3test.NewServer(t)), "p1/", z, new(bool)))
	})

	t.Run("should find nothing that differs in a real bucket", func(t *testing.T) {
		c := s3test.Load(t)
		client, err := c.Client(t.Context())
		is.NotError(t, err)
		s3test.Isolate(t)
		differs := false
		prefix := s3test.NewKeptPrefix(t, client, c.Bucket, "snapshotcheck", func() bool { return differs })
		is.NotError(t, realLog(t, s3store.Options{
			Bucket: c.Bucket, Endpoint: c.Endpoint, Region: c.Region, AccessKeyID: c.AccessKeyID, SecretAccessKey: c.SecretAccessKey, PathStyle: c.PathStyle,
		}, prefix, z, &differs))
	})
}

// TestRealLog_plantedBugs shows that the check of [TestRealLog] finds each bug in the content of a snapshot, in the log
// of one instance.
func TestRealLog_plantedBugs(t *testing.T) {
	// found is the error of the check for a log that instances with the bug wrote, or, for a bug of a load, of its
	// comparison of an instance that has the bug.
	found := func(t *testing.T, bug string) error {
		t.Helper()
		s3test.Isolate(t)
		client, err := s3store.New(t.Context(), fakeOptions(s3test.NewServer(t)))
		is.NotError(t, err)
		t.Cleanup(func() { _ = client.Close() })
		h, z := host.New(), size{Commits: 120, Chunk: 4 << 10, Snapshots: 15, Part: 16 << 10, Seed: 1}
		if strings.HasPrefix(bug, "snapshot") || bug == "commitsMiscounted" {
			z.Bug = bug
		}
		r := &recorder{Store: client}
		// The second instance, on an empty cache, starts from the snapshot of the first and two commits more.
		for n := 1; n <= 2; n++ {
			i := open(t, h, r, t.TempDir(), z.Seed, z.planted(t, client))
			if err := i.d.Wait(t.Context()); err != nil {
				return fmt.Errorf("%w: the second instance does not open: %w", errDiffers, err)
			}
			w := newWorkload(z.Seed+uint64(n), z.Chunk, i)
			w.until(t, func() bool { return r.count() >= n*z.Commits/2 })
			if _, _, err := i.d.Snapshot(t.Context()); err != nil {
				return fmt.Errorf("the write of a snapshot: %w", err)
			}
			w.bodies(t, int64(n+10)<<32)
			i.close(t)
		}
		if _, err := checkAll(t, h, client, z, r.snapshots()); err != nil {
			return fmt.Errorf("the check of the snapshots: %w", err)
		}
		z.Bug = bug
		return forked(t, h, client, z, 2*z.Snapshots)
	}

	for _, bug := range []string{"", "snapshotPartOrder", "loadReversed"} {
		t.Run("should accept the rows that are right without a bug and with "+bug, func(t *testing.T) {
			is.NotError(t, found(t, bug))
		})
	}

	// The format refuses a snapshot with the type integer for the int of this log, so that no instance can write it. And
	// an instance that loaded a table without a column cannot replay the next commit. TestCheck has both in snapshots that
	// are written and checked.
	for _, test := range []struct{ bug, want string }{
		{"snapshotNoUnique", "is defined as"},
		{"snapshotIntInteger", "the write of a snapshot: invalid: malformed"},
		{"snapshotNoTable", "it lacks the table"},
		{"snapshotNoIndex", "has the indexes"},
		{"snapshotNoDefault", "is defined as"},
		{"snapshotNoForeignKey", "is defined as"},
		{"snapshotNoColumn", "it upserts column 4 of the table"},
		{"snapshotTableOrder", "in the order of their creation"},
		{"snapshotIndexOrder", "has the indexes"},
		{"snapshotSwapped", " the value "},
		{"snapshotAddedNull", "the value null"},
		{"snapshotPartCut", `the table "own_bodies"`},
		{"snapshotStale", "a row with the key"},
		{"commitsMiscounted", "its header is"},
		{"loadPosition", "an instance with an empty cache does not open, after [snapshot]"},
	} {
		t.Run("should find the planted bug "+test.bug, func(t *testing.T) {
			err := found(t, test.bug)
			is.True(t, err != nil, "the check has found nothing")
			is.Equal(t, !strings.Contains(test.want, "malformed"), errors.Is(err, errDiffers), err.Error())
			is.True(t, strings.Contains(err.Error(), test.want), err.Error())
		})
	}
}

// fakeOptions are those of a client of the server.
func fakeOptions(s *s3test.Server) s3store.Options {
	return s3store.Options{Bucket: "bucket", Endpoint: s.URL, Region: "auto", AccessKeyID: "id", SecretAccessKey: "secret", PathStyle: true}
}
