package core_test

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/core/coretest"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/host"
	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sim"
	"maragu.dev/s4ql/internal/sqlite"
	"maragu.dev/s4ql/internal/sqlite/faultvfs"
	"maragu.dev/s4ql/internal/store"
	"maragu.dev/s4ql/internal/store/simstore"
)

// prefix of the database of a workload.
const prefix = "tenant/db"

// tracer is a host that also records a trace.
type tracer interface {
	host.Host
	Trace(ctx context.Context, format string, args ...any)
}

// intn is a random number in [0, n) from h.
func intn(h host.Host, n int) int {
	return int(h.Uint64() % uint64(n))
}

// clockFaults that a workload does to the clocks of its instances, as a set of bits.
//
// The lease compares no clock of one machine with another's: a holder compares each of its clocks
// only with itself, and an instance that waits to take the lease waits on its own monotonic clock.
// So the faults move any one clock of an instance that starts with the workload in either direction,
// by small and large amounts, while the instance can reach the store. Two faults are left out, because the design does not
// survive them, and accepts that:
//
//   - Both clocks of one instance wrong in the same direction, so that both show less time since a
//     renewal than has passed: a wall clock set backward or standing still, and a monotonic clock
//     that stands still. A holder that can no longer renew then serves after its lease is over by
//     both of its checks, while another instance takes the lease. So an instance whose monotonic
//     clock stands still has its wall clock moved only forward. The design accepts stale reads when
//     both clocks of the holder fail.
//   - A monotonic clock that runs fast or jumps forward on an instance that waits to take the lease.
//     The wait is then shorter than the holder's lease, and the instance can take over from a holder
//     that is cut off but still serves. The margin covers a rate that is wrong by up to the margin
//     divided by the duration, which is far more than the drift of a real monotonic clock. The
//     harness can hold a monotonic clock still but cannot make one run fast, so this fault is out of
//     reach anyway. A monotonic clock that runs slow is the same fault as one that stands still.
type clockFaults int

const (
	// stopMonotonic holds an instance's monotonic clock still for a while.
	stopMonotonic clockFaults = 1 << iota
	// wallForward sets an instance's wall clock forward, by a small or a large amount, for good.
	wallForward
	// wallBackward sets an instance's wall clock backward, by a small or a large amount, for good.
	wallBackward
	// stopWall holds an instance's wall clock still for a while, and it goes on from where it stood.
	// A holder whose wall clock stands still writes the same wall-clock time at every renewal.
	stopWall
	// correctWall sets an instance's wall clock forward by more than a lease, and back by as much a few
	// seconds later, as a correction of a wrong one does.
	correctWall
)

// workload that callers run against instances of one database.
type workload struct {
	// inserts mixes inserts that ignore conflicts with upserts.
	inserts bool
	// indexed exercises updates of an indexed column on the replay into an empty cache.
	indexed bool
	// instances that run at the start, each with its own cache.
	instances int
	// callers is the number of tasks that use each instance at the same time.
	callers int
	// ops is the number of transactions that each caller runs.
	ops int
	// writes is the share of the transactions, in percent, that write. The others read.
	writes int
	// think is the longest simulated time that a caller waits before each transaction.
	think time.Duration
	// hold is the longest simulated time that a write transaction waits between two of its
	// statements.
	hold time.Duration
	// timeout of each call of a caller, as a request of an application has one.
	timeout time.Duration
	// options that each instance opens the database with.
	options core.Options
	// busyReads says that the options make reads fail with [core.ErrBusy]: see [busyReads].
	busyReads bool
	// durations of the lease, of which each instance draws one.
	durations []time.Duration
	// latency is the longest time that a request takes each way.
	latency time.Duration
	// faults of the store.
	faults simstore.Faults
	// damaged is the share of the downloads of a commit object, or of an object of a snapshot, in a
	// thousand, whose bytes are damaged on their way.
	damaged int
	// damagedSnapshots is that share of the downloads of an object of a snapshot, in place of damaged, if it
	// is not zero.
	damagedSnapshots int
	// faulty is the share of the instances, in percent, whose clocks move.
	faulty int
	// clocks that the workload moves, under the scheduler only.
	clocks clockFaults
	// unmoved draws the clock faults as clocks does, at the same times, and moves no clock. It is the
	// control for a bug that needs a clock to move.
	unmoved bool
	// crashes of a random instance, each followed by a restart on a copy of what it left on disk,
	// under the scheduler only.
	crashes int
	// closes of a random instance while its callers run, each followed by opening it again, as an
	// application that shuts down cleanly and starts again.
	closes int
	// emptied is the share, in percent, of the instances that start again, after a crash or a close, on an
	// empty cache, as on a new machine, in place of what they left on disk.
	emptied int
	// down is how long an instance stays closed before it is opened again.
	down time.Duration
	// buggify for the run.
	buggify bool
	// steady says that nothing in the workload can keep an instance from renewing its lease in
	// time, so that a read that is refused because the lease has run out by a clock is a violation.
	steady bool
	// idlers is the number of callers of each instance that hold a write transaction open and idle
	// while the instance is cut off from the store, for up to idle, and leave the last one open after
	// the end of the workload: see [run.idler].
	idlers int
	idle   time.Duration
	// busy makes the write transaction that an idler leaves open run a read about every second while
	// its instance is cut off, instead of sitting idle, so that a call of it often runs when the
	// instance finds that it has lost the lease.
	busy bool
	// diskIdlers is the number of callers of each instance, with diskFaults, whose write
	// transactions sit idle while the instance stops, for up to idle: see [run.diskIdler].
	diskIdlers int
	// syncs opens the cache of each node through a VFS of its own, of faultvfs, with syncs on, as an
	// instance has them by default, and checkpoints after a few pages of the write-ahead log, so that
	// a run has many checkpoints. With synchronous = full, SQLite syncs the write-ahead log at every
	// commit and at a checkpoint that copies frames, and the file of the cache only at a checkpoint
	// that copies the whole log.
	syncs bool
	// syncFaults is the number of times, with syncs, that a task of each node makes the next sync of
	// its cache fail, each at a random time while its callers run: half of the time of the file of
	// the cache, which only a checkpoint syncs, and else of the write-ahead log, which mostly a commit
	// syncs.
	syncFaults int
	// diskFaults is the number of times, with syncs, that the disk of each node fails one operation
	// of a random kind of its cache or of its spool files, each at a random time while its callers
	// run: see [run.disk].
	diskFaults int
	// diskKinds are the kinds of [diskFaultKinds] that [run.disk] arms, or all of them if it is nil.
	diskKinds []string
	// failReplayRollback makes SQLite fail to prepare the first rollback of a replay on each node.
	failReplayRollback bool
	// smallCaches gives half of the nodes whose cache is new, drawn from the seed, a page cache of
	// the fewest pages that SQLite takes, so that faults of the disk land in reads and writes of
	// statements, where SQLite's page cache of 2 MB serves the reads and holds back the writes. A
	// build of SQLite without the PRAGMA, as [pageCachePragma] says, draws the same nodes and keeps
	// their page cache.
	smallCaches bool
	// spoolLimits are the limits of the [core.Options.CatchUpSpoolLimit] of the instances, of which
	// each node draws one. If it is nil, no node draws, and each has that of options.
	spoolLimits []int64
	// damagedSpool is the share of the reads of the spool file of a catch-up, in a thousand, that give
	// a byte that was not written, and fullSpool that of its writes that find the disk full.
	damagedSpool, fullSpool int
	// download is how long the store takes to answer a download of a commit object, until the end of the
	// workload, in which the lease does not depend on it.
	download time.Duration
	// upload is how long the link of each instance takes for ten bytes of an object of a snapshot, until the end of the
	// workload, and logFrames the most frames that the write-ahead log of a cache may have, or 0 for no check.
	upload    time.Duration
	logFrames int64
	// muting is the share of the downloads of a commit object, in percent, that take 20 to 60 seconds, in
	// which the store gives the instance no answer to a swap of the manifest either.
	muting int
	// slowEvents is how long the logger of an instance takes for the event of the loss of the lease, and
	// for that of a checkpoint that failed.
	slowEvents time.Duration
	// stalls are the sites, as [host.Host.Yield] names them, at which a goroutine of an instance stalls,
	// and for how long.
	stalls map[string]time.Duration
	// stalled is the name of the one node whose instances stall, or empty for every node.
	stalled string
	// scanners is the number of callers of each instance whose write transactions scan slowly while the
	// instance is cut off from the store: see [run.scanner].
	scanners int
}

// steadyRelease reports whether nothing in the workload keeps a release of the lease from the manifest
// that the instance has just read from being applied, if the store answers it.
func (w workload) steadyRelease() bool {
	return w.faults.Late == 0 && w.faults.AfterCrash == 0 && w.faults.Conflict == 0
}

// liveness is how long after the end of the workload some instance must serve. The store is calm
// by then, no clock stands still, and nothing crashes. What the faults started before goes on to
// its end: a request that is slow on both ways and then waits to be applied late, a client that is
// cut off, an outage, and the timeout of a caller, which the first term bounds. After that, an
// instance waits for the longest lease and the margin, may find at the end of the wait that a
// write of the holder before it arrived late, and wait once more, and reads the manifest once for
// each wait.
func (w workload) liveness() time.Duration {
	f := w.faults
	late := f.LateBy
	if f.Long > 0 && (f.Late > 0 || f.AfterCrash > 0) {
		late = max(late, f.LongBy)
	}
	quiet := 2*f.SlowBy + late + max(f.CutOffFor, f.OutageFor) + w.timeout
	lease := slices.Max(w.durations)
	return quiet + 2*(lease+core.Margin(lease)+w.options.Watch) + 10*time.Second + 2*w.download
}

// attempt of a commit, as the caller that made it saw it.
type attempt struct {
	// id of the transaction, which its annotation carries into the commit object.
	id   uint64
	node string
	// parent is the position at which the transaction began.
	parent format.Name
	// effect is the net effect of the transaction by the model, as the lines of its commit object.
	effect []string
	// after is the state of the database after the transaction, by the model.
	after string
	// state is pending until Commit returns, and stays pending if the caller's instance crashed.
	state attemptState
	// returned is the count of the run when Commit returned.
	returned int64
}

type attemptState int

const (
	pending attemptState = iota
	acknowledged
	failed
	// unknownState is a commit whose outcome Commit reported as unknown.
	unknownState
)

// seen is one read: the count of the run when it started, and the commit whose state it saw.
type seen struct {
	started int64
	commit  int
}

// outcome of running a [workload].
type outcome struct {
	commits, emptyCommits, failedCommits, unknownCommits, rollbacks, reads, refusedReads, expiredReads, overtakenReads atomic.Int64
	refusedWrites, abandonedWrites, statements                                                                         atomic.Int64
	// endedTxs are the write transactions of idlers whose instance ended them because it lost its
	// lease, and keptEnded those of them that were left open after the end of the workload.
	endedTxs, keptEnded atomic.Int64
	// cutCommits are commits whose caller's instance crashed before Commit returned.
	cutCommits atomic.Int64
	// stops of an instance, restarts after a crash, and instances that were closed and opened again
	// while their callers ran.
	stops, restarts, reopens atomic.Int64
	// recoveries are the restarts after a crash whose cache had commits in its write-ahead log that
	// its file alone did not have, which the Open of the restarted instance recovered.
	// recoveredFrames counts the frames of their logs, and mostFrames is the most in one.
	recoveries, recoveredFrames, mostFrames atomic.Int64
	// acked is the highest commit that a caller knows to be acknowledged.
	acked atomic.Int64
	// count of the starts of reads and the returns of commits, which orders them.
	count atomic.Int64
	// serveAfter is how long after the end of the workload an instance served.
	serveAfter time.Duration

	mu sync.Mutex
	// violations of the invariants that the workload checks.
	violations []string
	attempts   []*attempt
	seen       []seen
	// events of the instances, counted by their name and outcome. Under the scheduler only.
	events map[string]int
	// crashed databases, whose files are closed after the run.
	crashed []*core.DB
	// vfses of the nodes, which are closed after the run, once every file is closed.
	vfses []*faultvfs.VFS
	// landings of the writes that the store held back, counted by what they were and what happened
	// between their send and their landing: see [run.verifyLandings].
	landings map[string]int
}

func newOutcome() *outcome {
	return &outcome{events: map[string]int{}, landings: map[string]int{}}
}

// violate records a violation, also in the trace of h.
func (o *outcome) violate(ctx context.Context, h tracer, format string, args ...any) {
	h.Trace(ctx, "VIOLATION: "+format, args...)
	o.mu.Lock()
	defer o.mu.Unlock()
	o.violations = append(o.violations, fmt.Sprintf(format, args...))
}

// checkClosed records a violation for each cache in dir that a connection still has open after the
// run, as far as [leftOpen] can tell.
func (o *outcome) checkClosed(t *testing.T, dir string) {
	t.Helper()
	open, err := leftOpen(dir)
	is.NotError(t, err)
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, name := range open {
		o.violations = append(o.violations, fmt.Sprint("a connection to the cache ", name, " is still open after the run"))
	}
}

// closeVFSes of the nodes, after the run, and record a violation for each that a file still uses.
func (o *outcome) closeVFSes() {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, vfs := range o.vfses {
		if err := vfs.Close(); err != nil {
			o.violations = append(o.violations, fmt.Sprint("close the VFS after the run: ", err))
		}
	}
	o.vfses = nil
}

// expected reports whether err from a call of a caller is one that the faults and the design
// explain: a refusal for lack of the lease, a stop, a commit of unknown outcome, and the end of the
// caller's own timeout.
func expected(err error) bool {
	for _, target := range []error{core.ErrNoLease, core.ErrStopped, core.ErrOutcomeUnknown, context.DeadlineExceeded, context.Canceled} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

// traceHandler writes the events of an instance into the trace of the run, and counts them.
type traceHandler struct {
	h     tracer
	o     *outcome
	attrs []slog.Attr
	// releases counts the events of the tries to release the lease, or is nil.
	releases *atomic.Int64
	// spoolLimit of the instance, which no catch-up may keep more bytes than.
	spoolLimit int64
	// logFrames is that of the workload.
	logFrames int64
	// n is the node of the instance, or nil, whose workload says how long an event takes.
	n    *node
	slow time.Duration
}

func (t traceHandler) Enabled(context.Context, slog.Level) bool { return true }

func (t traceHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	t.attrs = append(slices.Clone(t.attrs), attrs...)
	return t
}

func (t traceHandler) WithGroup(string) slog.Handler { return t }

func (t traceHandler) Handle(ctx context.Context, r slog.Record) error {
	var b strings.Builder
	b.WriteString(r.Message)
	kind := r.Message
	ints, texts := map[string]int64{}, map[string]string{}
	var full bool
	add := func(a slog.Attr) bool {
		if a.Key == "catch_up.disk_full" && a.Value.Bool() {
			full = true
		}
		if a.Value.Kind() == slog.KindInt64 {
			ints[a.Key] = a.Value.Int64()
		}
		if a.Value.Kind() == slog.KindString {
			texts[a.Key] = a.Value.String()
		}
		if a.Key == "" {
			return true
		}
		fmt.Fprint(&b, " ", a.Key, "=", a.Value)
		switch a.Key {
		case core.AttrTransition, core.AttrOutcome, core.AttrUnknownKind:
			kind += "/" + a.Value.String()
		}
		return true
	}
	for _, a := range t.attrs {
		add(a)
	}
	r.Attrs(add)
	if t.releases != nil && strings.HasPrefix(kind, "lease/released/") {
		t.releases.Add(1)
	}
	t.o.mu.Lock()
	t.o.events[kind]++
	if kind == core.EventCatchUp+"/caught_up" {
		if ints["catch_up.commits"] >= 5 {
			t.o.events["catch_up of 5 commits or more"]++
		}
		if ints["catch_up.downloads"] == ints["catch_up.commits"] {
			t.o.events["catch_up from its spool"]++
		} else if spooled := ints["catch_up.spooled_bytes"]; spooled > 0 && spooled < ints["commit.bytes"] && ints["catch_up.damaged"] == 0 && !full {
			t.o.events["catch_up from its spool in part"]++
		}
		if texts["catch_up.source"] == "snapshot" {
			t.o.events["catch_up from a snapshot"]++
			if ints["catch_up.commits"] > 0 {
				t.o.events["catch_up from a snapshot and commits after it"]++
			}
			if ints["snapshot.downloads"] > ints["snapshot.parts"]+1 {
				t.o.events["catch_up from a snapshot with an object downloaded again"]++
			}
		} else if texts["snapshot.name"] != "" {
			t.o.events["catch_up from the log after a snapshot that cannot be used"]++
		}
	}
	if kind == core.EventSnapshot+"/written" {
		if ints["snapshot.parts_reused"] > 0 {
			t.o.events["snapshot with parts of the one before"]++
		}
		if ints["snapshot.parts"] >= 3 {
			t.o.events["snapshot of 3 parts or more"]++
		}
	}
	t.o.mu.Unlock()
	if kind == core.EventCatchUp+"/caught_up" && t.n != nil {
		t.n.mu.Lock()
		t.n.sources = append(t.n.sources, texts["catch_up.source"])
		t.n.mu.Unlock()
	}
	t.h.Trace(ctx, "%v", b.String())
	if kind == core.EventSnapshot+"/failed" && t.n != nil && t.n.current().Err() == nil {
		// Every request that fails is sent again, and every object is as it was sent.
		t.o.violate(ctx, t.h, "a snapshot failed on an instance that goes on: %v", b.String())
	}
	if kind == core.EventSnapshot+"/given_up" {
		reason := texts[core.AttrReason]
		t.o.mu.Lock()
		t.o.events["snapshot given up: "+reason]++
		t.o.mu.Unlock()
		if reason == "log_grown" && t.logFrames == 0 {
			// The log of no run comes near the default limit.
			t.o.violate(ctx, t.h, "a snapshot was given up for the write-ahead log: %v", b.String())
		}
	}
	if frames := ints["checkpoint.log_frames"]; t.logFrames > 0 && frames > t.logFrames {
		t.o.violate(ctx, t.h, "the write-ahead log of a cache has %v frames, and the limit is %v", frames, t.logFrames)
	}
	if kind == core.EventUnusable && (texts[core.AttrReason] != "damaged" || t.n == nil || !t.n.twiceDamaged(texts["snapshot.object"])) {
		// The store keeps every object as it was sent, so nothing but its bytes on their way can be wrong.
		t.o.violate(ctx, t.h, "a snapshot cannot be used, which no fault explains: %v", b.String())
	}
	if kind == core.EventCatchUp+"/failed" && strings.Contains(texts["error"], core.ErrCacheMoved.Error()) {
		t.o.violate(ctx, t.h, "a catch-up found the cache at another position than its own, and no other instance uses the cache: %v", b.String())
	}
	if t.n != nil {
		switch kind {
		case core.EventLease + "/taken/taken":
			t.n.lost.Store(false)
		case core.EventLease + "/lost/lost":
			t.n.lost.Store(true)
			_ = t.n.host.Sleep(ctx, t.slow)
		case core.EventCheckpoint + "/failed":
			t.n.checkpointFailed.Store(true)
			_ = t.n.host.Sleep(ctx, t.slow)
		}
	}
	if spooled := ints["catch_up.spooled_bytes"]; t.spoolLimit > 0 && spooled > t.spoolLimit {
		t.o.violate(ctx, t.h, "a catch-up kept %v bytes in its spool, and the limit is %v", spooled, t.spoolLimit)
	}
	return nil
}

// damagingStore damages the bytes of some downloads of commit objects and of objects of snapshots on
// their way: it changes one byte. The store behind it never changes content, and a network can.
type damagingStore struct {
	store.Store
	h tracer
	// share of the downloads of commit objects, and snapshots of those of an object of a snapshot, in a thousand.
	share, snapshots int
	mu               sync.Mutex
	// damaged counts, for each key, the downloads in a row that were damaged, and twice is set when
	// two in a row were, of a commit object: only then may an instance stop for bytes that do not match
	// their name. objects are the names of the objects of snapshots of which the last two were, which alone
	// explain that a snapshot cannot be used, once.
	damaged map[string]int
	twice   *atomic.Bool
	objects map[string]bool
}

func (d *damagingStore) Get(ctx context.Context, key string) (io.ReadCloser, store.Version, error) {
	body, version, err := d.Store.Get(ctx, key)
	commit, snapshot := strings.Contains(key, "/commits/"), strings.Contains(key, "/snapshots/")
	object := key[strings.LastIndex(key, "/")+1:]
	whole := func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.damaged[key] = 0
		delete(d.objects, object)
	}
	if err != nil && snapshot {
		whole()
	}
	if err != nil || !commit && !snapshot {
		return body, version, err
	}
	share := d.share
	if snapshot {
		share = d.snapshots
	}
	if intn(d.h, 1000) >= share {
		whole()
		return body, version, err
	}
	d.mu.Lock()
	d.damaged[key]++
	twice := commit && d.damaged[key] >= 2
	if snapshot && d.damaged[key] >= 2 {
		d.objects[object] = true
	}
	d.mu.Unlock()
	if twice {
		d.twice.Store(true)
	}
	data, err := io.ReadAll(body)
	_ = body.Close()
	if err != nil {
		if snapshot {
			whole()
		}
		return nil, "", err
	}
	at := intn(d.h, len(data))
	data[at] ^= 0x40
	d.h.Trace(ctx, "byte %v of the download of %v is damaged", at, key[len(key)-8:])
	return io.NopCloser(bytes.NewReader(data)), version, nil
}

// watchedStore is the store of a node, which counts the requests of the node for the manifest, as the
// checks of [run] need them, and makes the downloads of commit objects slow.
type watchedStore struct {
	store.Store
	h host.Host
	// download is how long a download of a commit object takes to begin, and upload how long ten bytes of an object
	// of a snapshot take, until calm.
	download, upload time.Duration
	calm             *atomic.Bool
	// muting is that of the workload, until calm, and muteUntil is until when the store answers no swap of
	// the manifest, by the clock of h.
	muting    int
	muteUntil atomic.Int64
	// answered counts the requests for the manifest that the store has answered, with a refusal too.
	answered atomic.Int64

	mu sync.Mutex
	// swap is the last swap of the manifest that was sent, and unanswered how often in a row it was sent
	// without an answer, with no read of the manifest since.
	swap       store.Checksum
	unanswered int
	// refused is whether the last request for the manifest was a swap that the store refused.
	refused bool
}

// wait is how long a download of a commit object takes to begin.
func (s *watchedStore) wait() time.Duration {
	if s.calm.Load() {
		return 0
	}
	if s.muting > 0 && intn(s.h, 100) < s.muting {
		mute := time.Duration(20_000+intn(s.h, 40_000)) * time.Millisecond
		s.muteUntil.Store(int64(s.h.Monotonic() + mute))
		return mute
	}
	return s.download
}

func (s *watchedStore) Get(ctx context.Context, key string) (io.ReadCloser, store.Version, error) {
	if key != prefix+"/manifest.json" {
		if wait := s.wait(); wait > 0 {
			if err := s.h.Sleep(ctx, wait); err != nil {
				return nil, "", err
			}
		}
		return s.Store.Get(ctx, key)
	}
	s.mu.Lock()
	s.unanswered, s.refused = 0, false
	s.mu.Unlock()
	body, version, err := s.Store.Get(ctx, key)
	if err == nil {
		s.answered.Add(1)
	}
	return body, version, err
}

func (s *watchedStore) Create(ctx context.Context, key string, content io.ReadSeeker, sum *store.Checksum) (store.Version, error) {
	if s.upload == 0 || !strings.Contains(key, "/snapshots/") {
		return s.Store.Create(ctx, key, content, sum)
	}
	var data bytes.Buffer
	for {
		n, err := io.CopyN(&data, content, 10)
		if n > 0 && !s.calm.Load() {
			if err := s.h.Sleep(ctx, s.upload); err != nil {
				return "", err
			}
		}
		if err == io.EOF {
			return s.Store.Create(ctx, key, bytes.NewReader(data.Bytes()), sum)
		}
		if err != nil {
			return "", err
		}
	}
}

func (s *watchedStore) Swap(ctx context.Context, key string, from store.Version, content io.ReadSeeker, sum *store.Checksum) (store.Version, error) {
	if key != prefix+"/manifest.json" {
		return s.Store.Swap(ctx, key, from, content, sum)
	}
	s.mu.Lock()
	if *sum != s.swap {
		s.swap, s.unanswered = *sum, 0
	}
	s.unanswered++
	s.refused = false
	s.mu.Unlock()
	if wait := time.Duration(s.muteUntil.Load()) - s.h.Monotonic(); wait > 0 {
		if err := s.h.Sleep(ctx, wait); err != nil {
			return "", err
		}
		return "", simstore.ErrFault
	}
	version, err := s.Store.Swap(ctx, key, from, content, sum)
	refused := errors.Is(err, store.ErrChanged) || errors.Is(err, store.ErrNotFound)
	if err == nil || refused {
		s.answered.Add(1)
		s.mu.Lock()
		s.unanswered, s.refused = 0, refused
		s.mu.Unlock()
	}
	return version, err
}

// lastSwap is how often in a row the last swap of the manifest was sent without an answer and without a
// read of the manifest since, and whether the store refused it, with no request for the manifest since.
func (s *watchedStore) lastSwap() (unanswered int, refused bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.unanswered, s.refused
}

// stallingHost is the host of an instance, some of whose goroutines stall: see [workload.stalls].
type stallingHost struct {
	host.Host
	stalls map[string]time.Duration
}

func (h *stallingHost) Yield(ctx context.Context, site string) {
	h.Host.Yield(ctx, site)
	if d := h.stalls[site]; d > 0 {
		_ = h.Sleep(ctx, d)
	}
}

// cluster is where a workload runs: the host of the test itself, and a way to start the host of an
// instance.
type cluster struct {
	world tracer
	// instance starts the host of a new instance. Under the scheduler it is a [*sim.Instance].
	instance func(name string) tracer
	// dir for the caches.
	dir string
}

// node is one process: an instance, its cache, its database, and its callers.
type node struct {
	name   string
	host   tracer
	client store.Store
	// cut is the client of the store under client, which the idlers cut off.
	cut *simstore.Client
	// watched is the client that the core uses, over client.
	watched *watchedStore
	path    string
	// options that the node opens its database with.
	options core.Options
	// callers that have not returned.
	callers atomic.Int64
	// damagedTwice is set when two downloads in a row of one commit object were damaged for the node.
	damagedTwice atomic.Bool
	// sources are what each catch-up of the node that ended well started from, as its event says. Guarded by mu.
	sources []string
	// damaging is the client that damages the downloads of the node, or nil.
	damaging *damagingStore
	// failedRollback records which open of this node failed the rollback of a replay, if any.
	failedRollback atomic.Pointer[core.DB]
	// reopening is set while a task closes the node's database and opens it again, so that one
	// task does it at a time, and no database is opened that nothing closes.
	reopening atomic.Bool
	// vfs that the node opens its cache through, with the workload's syncs, or nil. spools are the
	// faults of its spool files, or nil. faultsAtOpen is the number
	// of failures that both had made when the database that is current was opened: see [node.faults].
	vfs          *faultvfs.VFS
	spools       *spoolFaults
	faultsAtOpen atomic.Int64
	// arming is set while a task has a fault armed on the disk of n, so that one task arms at a
	// time: [run.disk], or [run.diskIdler] when it stops the instance itself.
	arming atomic.Bool
	// releases counts the events of the tries to release the lease of the database that is current,
	// under the scheduler.
	releases atomic.Int64
	// lost is whether the instance has logged that it lost the lease, and not since that it took it, and
	// checkpointFailed whether it has logged a checkpoint that failed. Under the scheduler only.
	lost, checkpointFailed atomic.Bool

	mu sync.Mutex
	// expired is the database whose lease a clock found to have run out at a read that was refused, before
	// the count expiredBy of the run, and answered what [watchedStore.answered] was when that read began.
	expired   *core.DB
	expiredBy int64
	answered  int64
	// armed is the kind of the last fault that a task armed on the vfs or the spools, as
	// [diskFaultKinds] names it.
	armed string
	db    *core.DB
	// kept is the write transaction that an idler left open, on the database keptOn, or nil.
	kept   *core.Tx
	keptOn *core.DB
}

// hasSnapshotOf reports whether the store has a snapshot of the commit with the given name.
func (r *run) hasSnapshotOf(commit format.Name) bool {
	for _, write := range r.store.History() {
		if !strings.HasPrefix(write.Key, prefix+"/snapshots/") {
			continue
		}
		// A part is no head.
		s, err := format.ReadSnapshot(bytes.NewReader(write.Content), sha256.Sum256(write.Content))
		if err == nil && bytes.Equal(s.GetHeader().GetCommit(), commit[:]) {
			return true
		}
	}
	return false
}

// twiceDamaged reports whether two downloads in a row of the object of a snapshot with the name were damaged for
// the node.
func (n *node) twiceDamaged(object string) bool {
	if n.damaging == nil {
		return false
	}
	n.damaging.mu.Lock()
	defer n.damaging.mu.Unlock()
	twice := n.damaging.objects[object]
	delete(n.damaging.objects, object)
	return twice
}

func (n *node) current() *core.DB {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.db
}

// faults is the number of failures that the disk of n has made so far: of its vfs and of its spool
// files.
func (n *node) faults() int {
	var f int
	if n.vfs != nil {
		f += n.vfs.Failures()
	}
	if n.spools != nil {
		f += n.spools.failures()
	}
	return f
}

// diskFaultKinds that [run.disk] arms, by their names: a read, a write, a write that finds the disk
// full, or a sync of the file of the cache or its write-ahead log, a read or a write of a spool
// file, and a read or a write of the spool file of a catch-up. No name is part of another, so that
// each is a marker of its own in the trace. A workload that writes snapshots can add "snapshot read" and
// "snapshot write", of the spool file of a part, in [workload.diskKinds].
var diskFaultKinds = []string{"read", "write", "full-disk write", "sync", "spool read", "spool write", "walk read", "walk write"}

// arm a fault of the given kind on the disk of n, with the first matching operations, as many as
// the host of n draws, succeeding first. It replaces the fault that was armed before.
func (n *node) arm(kind string) {
	n.setArmed(kind)
	files := faultvfs.MainDB | faultvfs.WAL
	switch kind {
	case "read":
		n.vfs.Fail(faultvfs.Fault{Ops: faultvfs.Read, Files: files, After: intn(n.host, 20), Times: 1})
	case "write":
		n.vfs.Fail(faultvfs.Fault{Ops: faultvfs.Write, Files: files, After: intn(n.host, 5), Times: 1})
	case "full-disk write":
		// SQLITE_FULL.
		n.vfs.Fail(faultvfs.Fault{Ops: faultvfs.Write, Files: files, After: intn(n.host, 5), Times: 1, Code: 13})
	case "sync":
		if intn(n.host, 2) == 0 {
			files = faultvfs.MainDB
		} else {
			files = faultvfs.WAL
		}
		n.vfs.Fail(faultvfs.Fault{Ops: faultvfs.Sync, Files: files, Times: 1})
	case "spool read":
		n.spools.failReads("commit", 1)
	case "spool write":
		n.spools.failWriteOfTx(intn(n.host, 3))
	case "walk read":
		n.spools.failReadAfter("walk", intn(n.host, 5))
	case "walk write":
		n.spools.failWriteOf("walk", intn(n.host, 5))
	case "snapshot read":
		n.spools.failReadAfter("snapshot", intn(n.host, 5))
	case "snapshot write":
		n.spools.failWriteOf("snapshot", intn(n.host, 5))
	default:
		panic("no fault of the disk is named " + kind)
	}
}

// refusedByClock notes that a read of d was refused because the lease had run out by a clock, at the count
// at of the run, with answered as it was when the read began.
func (n *node) refusedByClock(d *core.DB, at, answered int64) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.expired, n.expiredBy, n.answered = d, at, answered
}

// revived reports whether a read of d that started after the count started of the run, and is served, was
// served with a lease that had run out before, and with no answer from the store since.
func (n *node) revived(d *core.DB, started int64) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.expired == d && n.expiredBy < started && n.watched.answered.Load() == n.answered
}

// disarm every fault of the disk of n that has not fired.
func (n *node) disarm() {
	if n.vfs != nil {
		n.vfs.Fail(faultvfs.Fault{})
	}
	if n.spools != nil {
		n.spools.disarm()
	}
}

func (n *node) setArmed(kind string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.armed = kind
}

func (n *node) armedKind() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.armed
}

// do f as a task of the node's instance, and wait until it has returned, because only a task of an
// instance may wait through its host.
func (n *node) do(ctx context.Context, name string, f func(ctx context.Context)) {
	_ = n.host.Go(ctx, name, f).Wait(ctx)
}

// run is one run of a workload: what the tasks of the run share.
type run struct {
	w     workload
	c     cluster
	o     *outcome
	store *simstore.Store
	model *model

	mu    sync.Mutex
	nodes []*node
	// nodeOf each instance ID that was opened: the name of its node, which is the name of its client
	// of the store.
	nodeOf map[string]string
	// holders that may hold the lease at the end: crashed instances, and those that could not
	// release it.
	holders map[string]bool
	// closedAt is when each instance that was closed was closed, by the clock of the store.
	closedAt map[string]time.Duration
	// calm is set at the end of the workload.
	calm atomic.Bool
	// snapshots are those that a manifest ever named, in their order, which [run.verifyHistory] collects.
	snapshots []namedSnapshot
}

// namedSnapshot is a snapshot that a manifest named, with what [decodedState] makes of its objects.
type namedSnapshot struct {
	name  format.Name
	head  *coretest.DecodedSnapshot
	state *mstate
}

// The tables that the callers of a workload use: three names, each in two spellings that SQLite
// takes for one, with characters that an identifier must be quoted for, and eight shapes, with
// columns of every type, keys of one and of two columns, columns of every type that take NULL
// beside columns that do not, and defaults of every type and of NULL, on key columns, on columns
// that take NULL, and on columns that do not, beside columns without one.
var (
	tableNames = [][2]string{{"t0", "T0"}, {`q"t'1`, `Q"T'1`}, {"tbl 2;--", "TBL 2;--"}}
	shapes     = []func(name string) *s4qlpb.CreateTable{
		func(name string) *s4qlpb.CreateTable { return tableOf(name, 1, "k", "v") },
		func(name string) *s4qlpb.CreateTable {
			return withDefault(nullableTable(tableOf(name, 2, "a", "b", `v "w"`), 2), 2, nil)
		},
		func(name string) *s4qlpb.CreateTable { return tableOf(name, 1, "select") },
		func(name string) *s4qlpb.CreateTable {
			// The primary key is the third column and then the second.
			ct := tableOf(name, 0, "v", "k2", "k1")
			ct.SetPrimaryKey([]uint32{2, 1})
			return withDefault(withDefault(ct, 0, math.MinInt64), 2, 7)
		},
		func(name string) *s4qlpb.CreateTable {
			return withDefault(nullableTable(typedTable(name, s4qlpb.Type_TYPE_REAL, s4qlpb.Type_TYPE_TEXT), 1), 1, `it's "q"`)
		},
		func(name string) *s4qlpb.CreateTable {
			return withDefault(withDefault(nullableTable(typedTable(name, s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_BLOB, s4qlpb.Type_TYPE_REAL), 1, 2), 1, []byte{0, 0xff}), 2, -0.5)
		},
		func(name string) *s4qlpb.CreateTable {
			return withDefault(nullableTable(typedTable(name, s4qlpb.Type_TYPE_BLOB, s4qlpb.Type_TYPE_INTEGER), 1), 0, []byte{})
		},
		func(name string) *s4qlpb.CreateTable {
			// A key of a blob and a real, after a text that does not take NULL and an integer that does.
			ct := typedTable(name, s4qlpb.Type_TYPE_TEXT, s4qlpb.Type_TYPE_INTEGER, s4qlpb.Type_TYPE_BLOB, s4qlpb.Type_TYPE_REAL)
			ct.SetPrimaryKey([]uint32{2, 3})
			return withDefault(withDefault(nullableTable(ct, 1), 0, nil), 3, 1e300)
		},
	}
	// simKeys are the keys of each type, of which a key of one column takes one of the first six,
	// and a column of a key of two one of the first three, so that callers meet at the same rows.
	// They hold the edges that matter most to a key: 0.0 and -0.0, which are one key, among the
	// first three reals, the empty text and blob, and text and blobs that differ in a later byte or
	// are a prefix of another.
	simKeys = map[s4qlpb.Type][]*s4qlpb.Value{
		s4qlpb.Type_TYPE_INT:     row(0, 1, -1, math.MinInt64, math.MaxInt64, 2),
		s4qlpb.Type_TYPE_INTEGER: row(0, math.MaxInt64, math.MinInt64, -1, 1, 2),
		s4qlpb.Type_TYPE_REAL:    row(0.0, math.Copysign(0, -1), -1.5, math.SmallestNonzeroFloat64, -math.MaxFloat64, 1e300),
		s4qlpb.Type_TYPE_TEXT:    row("", "é", "è", "a", "a\x01", "日本語"),
		s4qlpb.Type_TYPE_BLOB:    row([]byte{0}, []byte{}, []byte{0, 1}, []byte{0, 0}, []byte{0xff}, []byte("ab")),
	}
)

// indexNames are the names of the indexes that the callers of a workload use: three, each in two
// spellings that SQLite takes for one. The last is a name of [tableNames], which a table and an
// index then compete for.
var indexNames = [][2]string{{"i0", "I0"}, {`x"i'1`, `X"I'1`}, {"t0", "T0"}}

// randomIndex with the given name on the table: one to three of its columns, in any order, none
// twice, each in either direction.
func randomIndex(h host.Host, name string, ct *s4qlpb.CreateTable) *s4qlpb.CreateIndex {
	positions := make([]uint32, len(ct.GetColumns()))
	for i := range positions {
		positions[i] = uint32(i)
	}
	for i := len(positions) - 1; i > 0; i-- {
		j := intn(h, i+1)
		positions[i], positions[j] = positions[j], positions[i]
	}
	ci := s4qlpb.CreateIndex_builder{Index: new(name), Table: new(ct.GetTable())}
	for _, position := range positions[:1+intn(h, min(len(positions), 3))] {
		column := s4qlpb.IndexColumn_builder{Column: new(position)}
		if intn(h, 2) == 0 {
			column.Descending = new(true)
		}
		ci.Columns = append(ci.Columns, column.Build())
	}
	return ci.Build()
}

// randomColumn to add to a table: of one of three names, each in two spellings that SQLite takes for
// one, so that a table often has it, and of any type. It takes NULL or not, and has no default, NULL,
// one of the [edges] of its type, mostly, or one of the [trees] of its type.
func randomColumn(h host.Host) *s4qlpb.Column {
	names := []string{"n0", "N0", `add "1`, `ADD "1`, "n2", "N2"}
	c := column(names[intn(h, len(names))], types[intn(h, len(types))])
	if intn(h, 3) == 0 {
		c.ClearNullable()
	}
	switch pick := intn(h, 10); {
	case pick < 2:
	case pick < 3:
		c.SetDefault(literal(row(nil)[0]))
	case pick < 8:
		pool := edges[c.GetType()]
		c.SetDefault(literal(pool[intn(h, len(pool))]))
	default:
		pool := trees[c.GetType()]
		c.SetDefault(pool[intn(h, len(pool))])
	}
	return c
}

// randomRow for the table, with small keys, so that callers meet at the same rows, and values of
// the [edges] of their type in the other columns, or now and then NULL in a column that takes it.
func randomRow(h host.Host, ct *s4qlpb.CreateTable) []*s4qlpb.Value {
	values := make([]*s4qlpb.Value, len(ct.GetColumns()))
	for i, c := range ct.GetColumns() {
		switch {
		case slices.Contains(ct.GetPrimaryKey(), uint32(i)):
			values[i] = simKeys[c.GetType()][intn(h, 6/len(ct.GetPrimaryKey()))]
		case c.GetNullable() && intn(h, 4) == 0:
			values[i] = row(nil)[0]
		case c.GetType() == s4qlpb.Type_TYPE_INT:
			values[i] = row(intn(h, 100) - 50)[0]
		default:
			pool := edges[c.GetType()]
			values[i] = pool[intn(h, len(pool))]
		}
	}
	return values
}

// randomScan of the table by one of its indexes, mostly, if it has any, or by its primary key: the
// index that it gives, or nil. A fifth of the scans read the whole index. The others pin some of
// the leading columns of the key, maybe all, and bound the column after them by a lower bound, an
// upper bound, both, or neither, each open or closed. Most values are of the rows that the table holds, so
// that the scans give some rows and not all, and a NULL pins a column only where the column takes
// it. A bound is never NULL, and both bounds are mostly in order, so the core refuses none of the
// scans. Either direction is drawn.
func randomScan(h host.Host, t *mtable) (*s4qlpb.CreateIndex, core.IndexScan) {
	var ci *s4qlpb.CreateIndex
	if len(t.indexes) > 0 && intn(h, 8) > 0 {
		ci = t.indexes[intn(h, len(t.indexes))]
	}
	scan := core.IndexScan{Index: ci.GetIndex(), Backward: intn(h, 2) == 0}
	if intn(h, 5) == 0 {
		return ci, scan
	}
	key := t.keyOf(ci)
	rows := t.sorted()
	// value in the column at position: of a row of the table, mostly, or else of the edges of the
	// column's type, or NULL if the column takes it and null is true.
	value := func(position uint32, null bool) *s4qlpb.Value {
		c := t.create.GetColumns()[position]
		if len(rows) > 0 && intn(h, 4) > 0 {
			if v := rows[intn(h, len(rows))][position]; null || !isNull(v) {
				return v
			}
		}
		if null && c.GetNullable() && intn(h, 4) == 0 {
			return row(nil)[0]
		}
		pool := edges[c.GetType()]
		return pool[intn(h, len(pool))]
	}
	// The pinned values are mostly those of one row, so that the scan finds it.
	var from []*s4qlpb.Value
	if len(rows) > 0 {
		from = rows[intn(h, len(rows))]
	}
	// Half of the time, the column after the pinned ones is a column of the index, which may be
	// descending, and else any column of the key, or none.
	pinned := intn(h, len(key)+1)
	if columns := len(ci.GetColumns()); columns > 0 && intn(h, 2) == 0 {
		pinned = intn(h, columns)
	}
	for i := range pinned {
		if t.create.GetColumns()[key[i].position].GetNullable() && intn(h, 3) == 0 {
			scan.Equal = append(scan.Equal, row(nil)[0])
			continue
		}
		if from != nil && intn(h, 8) > 0 {
			scan.Equal = append(scan.Equal, from[key[i].position])
			continue
		}
		scan.Equal = append(scan.Equal, value(key[i].position, true))
	}
	if pinned == len(key) {
		return ci, scan
	}
	bound := func() core.Bound {
		if intn(h, 3) == 0 {
			return core.Bound{}
		}
		return core.Bound{Value: value(key[pinned].position, false), Open: intn(h, 2) == 0}
	}
	scan.Lower, scan.Upper = bound(), bound()
	if scan.Lower.Value != nil && scan.Upper.Value != nil && compareValues(scan.Lower.Value, scan.Upper.Value) > 0 && intn(h, 8) > 0 {
		scan.Lower.Value, scan.Upper.Value = scan.Upper.Value, scan.Lower.Value
	}
	return ci, scan
}

// scanMarks of a scan by the key, for the trace, where got is the number of rows that the scan gave
// and all the number of rows of the table: what it exercised, if it gave some rows and not all, and
// a pin to NULL that gave rows.
func scanMarks(key []mkeyColumn, scan core.IndexScan, got, all int) string {
	var marks []string
	if got > 0 && slices.ContainsFunc(scan.Equal, isNull) {
		marks = append(marks, "[pinned to NULL]")
	}
	if got == 0 || got == all {
		return strings.Join(marks, " ")
	}
	if len(scan.Equal) > 0 {
		marks = append(marks, "[pinned]")
	}
	if scan.Lower.Value != nil || scan.Upper.Value != nil {
		if key[len(scan.Equal)].descending {
			marks = append(marks, "[bounded descending]")
		}
		if scan.Backward && got > 1 {
			marks = append(marks, "[bounded backward]")
		}
	}
	return strings.Join(marks, " ")
}

// notNullable are the positions of the columns of the table outside its primary key that do not
// take NULL.
func notNullable(ct *s4qlpb.CreateTable) []int {
	var positions []int
	for i, c := range ct.GetColumns() {
		if !c.GetNullable() && !slices.Contains(ct.GetPrimaryKey(), uint32(i)) {
			positions = append(positions, i)
		}
	}
	return positions
}

// isNull reports whether v is NULL.
func isNull(v *s4qlpb.Value) bool {
	return v.WhichKind() == s4qlpb.Value_Null_case
}

// wentOn checks that err, of the given call of a caller of n, is a stop if it carries a failure of
// the disk of n, a local failure or the error of the operation that the last fault armed on the
// disk fails, since a local failure stops the instance before the call that met it returns. It
// reports whether err broke the rule.
func (r *run) wentOn(ctx context.Context, n *node, what string, err error) bool {
	if (errors.Is(err, core.ErrLocal) || ioFault(n.armedKind(), err)) && !errors.Is(err, core.ErrStopped) {
		r.o.violate(ctx, r.c.world, "the %v of %v failed for the disk, and the instance went on serving after a failed %v: %v", what, n.name, n.armedKind(), err)
		return true
	}
	return false
}

// scanFailed checks a scan of the table with the given name, in a write transaction of a caller of
// n, that gave its rows without an error, and began when the disk of n had made the given number of
// failures: no failure of the disk came while it ran. A scan does not yield to another task, so a
// failure that came while it ran failed one of its reads, or a write of SQLite's page cache to the
// write-ahead log, and must have ended the scan with an error.
func (r *run) scanFailed(ctx context.Context, n *node, name string, faults int) {
	if n.faults() > faults {
		r.o.violate(ctx, r.c.world, "a scan of %q gave its rows without an error after the disk of %v failed a %v", name, n.name, n.armedKind())
	}
}

// errAbandon is the error of a statement after which a caller gives its transaction up, because the
// instance refused it for a reason that the faults explain.
var errAbandon = errors.New("abandon")

// statement runs one random statement of a write transaction in the core and in the model, and
// compares what the two say. It returns an error that wraps [errAbandon] (and the core's error,
// when there was one) if the core refused it for a reason that the faults explain.
func (r *run) statement(ctx context.Context, n *node, tx *core.Tx, m *mtx) error {
	h := n.host
	r.o.statements.Add(1)
	abandon := func(err error) error {
		if err == nil {
			return errAbandon
		}
		return fmt.Errorf("%w: %w", errAbandon, err)
	}
	// refused reports what to do about the error of a statement.
	refused := func(what string, err error) error {
		if se, ok := errors.AsType[*sqlite.Error](err); ok && (se.Code == 778 || se.Code == 13) {
			r.c.world.Trace(ctx, "the %v of %v failed for a failed write of the cache", what, n.name)
		}
		if !r.wentOn(ctx, n, what, err) && !expected(err) {
			r.o.violate(ctx, r.c.world, "%v: %v", what, err)
		}
		return abandon(err)
	}

	// The tables that the transaction sees, in a fixed order.
	var existing []string
	for folded := range m.now.tables {
		existing = append(existing, folded)
	}
	slices.Sort(existing)
	slot := tableNames[intn(h, len(tableNames))]
	name := slot[intn(h, 2)]

	pick := intn(h, 100)
	switch {
	case len(existing) == 0 || pick < 12:
		ct := shapes[intn(h, len(shapes))](name)
		if r.w.indexed {
			ct = tableOf(name, 1, "k", "v", "w")
		}
		// A table or an index may have the name.
		taken := m.taken(name)
		created := m.create(ct)
		err := tx.CreateTable(ctx, ct)
		r.c.world.Trace(ctx, "create table %q: %v", name, err)
		switch {
		case created && err != nil:
			return refused("create table", err)
		case !created && errors.Is(err, taken):
		case !created:
			if err == nil || !expected(err) {
				r.o.violate(ctx, r.c.world, "create table %q, whose name is taken: %v, and the model: %v", name, err, taken)
			}
			return abandon(err)
		}

		if created && r.w.indexed {
			ix := indexOf("ix_"+name, name, 1)
			if err := m.createIndex(ix); err != nil {
				r.o.violate(ctx, r.c.world, "index of a new table: %v", err)
			}
			if err := tx.CreateIndex(ctx, ix); err != nil {
				return refused("create index", err)
			}
		}

	case pick < 18:
		dropped := m.drop(name)
		err := tx.DropTable(ctx, name)
		r.c.world.Trace(ctx, "drop table %q: %v", name, err)
		switch {
		case dropped && err != nil:
			return refused("drop table", err)
		case !dropped && errors.Is(err, core.ErrNoTable):
		case !dropped:
			if err == nil || !expected(err) {
				r.o.violate(ctx, r.c.world, "drop table %q, which does not exist: %v", name, err)
			}
			return abandon(err)
		}

	case pick < 24:
		index := indexNames[intn(h, len(indexNames))][intn(h, 2)]
		ci := randomIndex(h, index, m.now.tables[existing[intn(h, len(existing))]].create)
		want := m.createIndex(ci)
		err := tx.CreateIndex(ctx, ci)
		switch {
		case want == nil && err == nil:
			r.c.world.Trace(ctx, "created the index %v", describeIndex(ci))
		case want == nil:
			return refused("create index", err)
		case errors.Is(err, want):
			r.c.world.Trace(ctx, "no index %v: %v", describeIndex(ci), err)
		default:
			if err == nil || !expected(err) {
				r.o.violate(ctx, r.c.world, "create index %v, whose name is taken: %v, and the model: %v", describeIndex(ci), err, want)
			}
			return abandon(err)
		}

	case pick < 28:
		index := indexNames[intn(h, len(indexNames))][intn(h, 2)]
		dropped := m.dropIndex(index)
		err := tx.DropIndex(ctx, index)
		switch {
		case dropped && err == nil:
			r.c.world.Trace(ctx, "dropped the index %q", index)
		case dropped:
			return refused("drop index", err)
		case errors.Is(err, core.ErrNoIndex):
			r.c.world.Trace(ctx, "no drop of the index %q: %v", index, err)
		default:
			if err == nil || !expected(err) {
				r.o.violate(ctx, r.c.world, "drop index %q, which does not exist: %v", index, err)
			}
			return abandon(err)
		}

	case pick < 33:
		// One column, or two, after which the commit object must list both in their order.
		t := m.now.tables[existing[intn(h, len(existing))]]
		for range 1 + intn(h, 2) {
			if err := r.addColumn(ctx, n, tx, m, t, refused, abandon); err != nil {
				return err
			}
		}
		if pick < 31 {
			return nil
		}
		// And one column less, or two, among them an added one now and then.
		for range 1 + intn(h, 2) {
			if err := r.dropColumn(ctx, n, tx, m, t, refused, abandon); err != nil {
				return err
			}
		}

	default:
		t := m.now.tables[existing[intn(h, len(existing))]]
		// Either spelling of the name finds the table.
		name := t.create.GetTable()
		if intn(h, 2) == 0 {
			name = strings.ToUpper(name)
		}
		values := randomRow(h, t.create)
		if r.w.indexed && pick < 60 && len(t.rows) != 0 {
			// Change an existing index entry, so another instance replays an update.
			values[0] = t.sorted()[0][0]
		}
		key := t.key(values)
		// Collect the keys of a scan in reverse order. The model gives the order of
		// the primary key independently of the order of the adds and of any spill.
		if r.w.inserts && pick >= 85 {
			rows := t.sorted()
			err := tx.Keys(ctx, name, func(k *core.KeySet) error {
				for _, row := range slices.Backward(rows) {
					if err := k.Add(ctx, t.key(row)); err != nil {
						return err
					}
				}
				var got, want []string
				for key, err := range k.All(ctx) {
					if err != nil {
						return err
					}
					got = append(got, text(key))
				}
				for _, row := range rows {
					want = append(want, text(t.key(row)))
				}
				if !slices.Equal(got, want) {
					r.o.violate(ctx, r.c.world, "the set of keys of %q gives %v, and the model gives %v", name, got, want)
				}
				return nil
			})
			if err != nil {
				return refused("keys", err)
			}
		}
		switch {
		case r.w.inserts && pick < 47:
			// Give some inserts a key already present, also one untouched in this transaction.
			if len(t.rows) > 0 && pick < 38 {
				values = t.sorted()[0]
			}
			want := m.insert(name, values)
			inserted, err := tx.Insert(ctx, name, values, core.Conflict{Any: true})
			r.c.world.Trace(ctx, "insert %v into %q, inserted: %v %v", text(values), name, inserted, err)
			if err != nil {
				return refused("insert", err)
			}
			if inserted != want {
				r.o.violate(ctx, r.c.world, "insert of %v into %q gave %v, and the model %v", text(values), name, inserted, want)
			}

		case pick < 60:
			// Now and then a NULL in a column that does not take it, which the core refuses, and
			// after which the transaction goes on.
			if columns := notNullable(t.create); len(columns) > 0 && intn(h, 10) == 0 {
				values[columns[intn(h, len(columns))]] = row(nil)[0]
				err := tx.Upsert(ctx, name, values)
				// The trace does not start with "upsert", so that this is not counted as an upsert of a key.
				r.c.world.Trace(ctx, "NULL where a column takes none: %v, in an upsert of %v into %q", err, text(values), name)
				switch {
				case errors.Is(err, core.ErrInvalid):
				case expected(err):
					return abandon(err)
				default:
					r.o.violate(ctx, r.c.world, "an upsert of %v into %q, with NULL where a column takes none: %v", text(values), name, err)
					return abandon(err)
				}
				return nil
			}
			m.upsert(name, values)
			err := tx.Upsert(ctx, name, values)
			if slices.ContainsFunc(values, isNull) {
				r.c.world.Trace(ctx, "upsert %v into %q, with NULL: %v", text(values), name, err)
			} else {
				r.c.world.Trace(ctx, "upsert %v into %q: %v", text(values), name, err)
			}
			if err != nil {
				return refused("upsert", err)
			}

		case pick < 78:
			_, want := m.remove(name, key)
			found, err := tx.Delete(ctx, name, key)
			r.c.world.Trace(ctx, "delete %v from %q: %v %v", text(key), name, found, err)
			if err != nil {
				return refused("delete", err)
			}
			if found != want {
				r.o.violate(ctx, r.c.world, "a delete of the row %v of %q in a transaction found a row: %v, and the model: %v", text(key), name, found, want)
			}

		case pick < 85:
			got, err := tx.Get(ctx, name, key)
			if err != nil {
				return refused("get", err)
			}
			if want := t.rows[keyText(key)]; (got == nil) != (want == nil) || text(got) != text(want) {
				r.o.violate(ctx, r.c.world, "a transaction read the row %v of %q as %v, and its own writes make it %v", text(key), name, text(got), text(want))
			}

		case intn(h, 4) > 0:
			// A scan by one of the indexes of the table, or by its primary key, with pins and bounds
			// or without, in either direction.
			ci, scan := randomScan(h, t)
			var got []string
			faults := n.faults()
			for values, err := range tx.ScanIndex(ctx, name, scan) {
				if err != nil {
					return refused("scan by a key", err)
				}
				got = append(got, text(values))
			}
			r.scanFailed(ctx, n, name, faults)
			var want []string
			for _, values := range t.scanned(ci, scan) {
				want = append(want, text(values))
			}
			by := "its primary key"
			if ci != nil {
				by = fmt.Sprintf("its index %v", describeIndex(ci))
			}
			r.c.world.Trace(ctx, "scan of %q by %v, %v: %v of %v rows %v", name, by, describeScan(scan), len(got), len(t.rows), scanMarks(t.keyOf(ci), scan, len(got), len(t.rows)))
			if !slices.Equal(got, want) {
				r.o.violate(ctx, r.c.world, "a transaction scanned %q by %v, %v, as %v, and its own writes make it %v", name, by, describeScan(scan), got, want)
			}

		default:
			var got []string
			faults := n.faults()
			for values, err := range tx.Scan(ctx, name) {
				if err != nil {
					return refused("scan", err)
				}
				got = append(got, text(values))
			}
			r.scanFailed(ctx, n, name, faults)
			var want []string
			for _, values := range t.sorted() {
				want = append(want, text(values))
			}
			if !slices.Equal(got, want) {
				r.o.violate(ctx, r.c.world, "a transaction scanned %q as %v, and its own writes make it %v", name, got, want)
			}
		}
	}
	return nil
}

// addColumn adds a random column to the table t, in the core and in the model, for [run.statement],
// whose refused and abandon it takes. It deletes the rows of the table first half of the time that
// the table has rows and the column needs a table without, so that the transaction asks for a commit
// that the log could not hold.
func (r *run) addColumn(ctx context.Context, n *node, tx *core.Tx, m *mtx, t *mtable, refused func(what string, err error) error, abandon func(err error) error) error {
	h := n.host
	name := t.create.GetTable()
	c := randomColumn(h)
	if len(t.rows) > 0 && !filled(c) && !t.has(c.GetName()) && intn(h, 2) == 0 {
		for _, values := range t.sorted() {
			key := t.key(values)
			m.remove(name, key)
			if _, err := tx.Delete(ctx, name, key); err != nil {
				return refused("delete", err)
			}
		}
	}
	older := len(t.rows)
	ch := m.changed(name)
	changed := ch != nil && len(ch.touched) > 0
	want := m.addColumn(name, c)
	err := tx.AddColumn(ctx, addColumnOf(strings.ToUpper(name), c))
	switch {
	case want == nil && err == nil:
		var marks string
		if older > 0 && !isNull(t.sorted()[0][len(t.create.GetColumns())-1]) {
			marks += " [older rows]"
		}
		if changed {
			marks += " [changed rows]"
		}
		r.c.world.Trace(ctx, "added the column %v to %q%v", describeColumn(c), name, marks)
	case want == nil:
		return refused("add column", err)
	case errors.Is(err, want):
		r.c.world.Trace(ctx, "no column %v of %q: %v", describeColumn(c), name, err)
	default:
		if err == nil || !expected(err) {
			r.o.violate(ctx, r.c.world, "add the column %v to %q: %v, and the model: %v", describeColumn(c), name, err, want)
		}
		return abandon(err)
	}
	return nil
}

// dropColumn drops a random column of the table t of n, in the core and in the model, or is refused in both
// for one that something holds, for [run.statement], whose refused and abandon it takes.
func (r *run) dropColumn(ctx context.Context, n *node, tx *core.Tx, m *mtx, t *mtable, refused func(what string, err error) error, abandon func(err error) error) error {
	name := t.create.GetTable()
	position := intn(n.host, len(t.create.GetColumns()))
	column := describeColumn(t.create.GetColumns()[position])
	var marks string
	if len(t.rows) > 0 {
		marks += " [with rows]"
	}
	if ch := m.changed(name); ch != nil && len(ch.touched) > 0 {
		marks += " [rows changed]"
	}
	want := m.dropColumn(name, uint32(position))
	err := tx.DropColumn(ctx, strings.ToUpper(name), position)
	switch {
	case want == nil && err == nil:
		r.c.world.Trace(ctx, "dropped the column %v, at %v, of %q%v", column, position, name, marks)
	case want == nil:
		return refused("drop column", err)
	case errors.Is(err, want):
		r.c.world.Trace(ctx, "no drop of the column %v of %q: %v", column, name, err)
	default:
		if err == nil || !expected(err) {
			r.o.violate(ctx, r.c.world, "drop the column %v of %q: %v, and the model: %v", column, name, err, want)
		}
		return abandon(err)
	}
	return nil
}

// write runs one write transaction of a caller of n on d.
func (r *run) write(ctx context.Context, n *node, d *core.DB) {
	o, world := r.o, r.c.world
	tx, err := d.Begin(ctx)
	if _, ok := world.(*sim.Scheduler); ok && err == nil && d == n.current() && int64(n.faults()) > n.faultsAtOpen.Load() {
		// Under the scheduler, no other task runs between a failure of the disk and the stop for it.
		o.violate(ctx, world, "%v began a write transaction after its disk had failed a %v", n.name, n.armedKind())
	}
	if err != nil {
		o.refusedWrites.Add(1)
		world.Trace(ctx, "begin: %v", err)
		if !expected(err) {
			o.violate(ctx, world, "begin: %v", err)
		}
		if errors.Is(err, core.ErrNoLease) && intn(n.host, 2) == 0 {
			// As an application that waits for the database.
			_ = d.Wait(ctx)
		}
		return
	}
	rollback := func() {
		cause := d.Err()
		err := tx.Rollback(ctx)
		if err != nil && !expected(err) {
			o.violate(ctx, world, "rollback: %v", err)
		}
		r.endsWithStop(ctx, "a rollback", cause, err)
	}

	_, before, ok := r.model.at(tx.Position())
	if !ok {
		o.violate(ctx, world, "a write transaction began at the position %v, which the log does not hold", tx.Position())
		rollback()
		return
	}
	m := newTx(before)
	id := n.host.Uint64()
	world.Trace(ctx, "transaction %v begins at %v", id, short(tx.Position()))
	if err := tx.Annotate(ctx, fmt.Sprint("transaction ", id)); err != nil {
		if !expected(err) {
			o.violate(ctx, world, "annotate: %v", err)
		}
		o.abandonedWrites.Add(1)
		rollback()
		return
	}
	for range 1 + intn(n.host, 5) {
		if err := r.statement(ctx, n, tx, m); err != nil {
			o.abandonedWrites.Add(1)
			rollback()
			return
		}
		n.host.Yield(ctx, "caller: between statements")
		if r.w.hold > 0 && intn(n.host, 4) == 0 {
			_ = n.host.Sleep(ctx, time.Duration(intn(n.host, int(r.w.hold/time.Millisecond)))*time.Millisecond)
		}
	}
	if intn(n.host, 10) == 0 {
		rollback()
		o.rollbacks.Add(1)
		world.Trace(ctx, "rollback of transaction %v", id)
		return
	}

	a := &attempt{id: id, node: n.name, parent: tx.Position(), effect: m.effect(), after: m.now.text()}
	o.mu.Lock()
	o.attempts = append(o.attempts, a)
	o.mu.Unlock()
	cause := d.Err()
	err = tx.Commit(ctx)
	r.endsWithStop(ctx, "a commit", cause, err)
	returned := o.count.Add(1)
	state := failed
	switch {
	case err == nil:
		state = acknowledged
	case errors.Is(err, core.ErrOutcomeUnknown):
		state = unknownState
	}
	o.mu.Lock()
	a.state, a.returned = state, returned
	o.mu.Unlock()
	world.Trace(ctx, "commit of transaction %v with %v changes: %v", id, len(a.effect), err)

	switch state {
	case acknowledged:
		if len(a.effect) == 0 {
			o.emptyCommits.Add(1)
			return
		}
		o.commits.Add(1)
		commit, _, ok := r.model.of(id)
		if !ok {
			o.violate(ctx, world, "the commit of transaction %v was acknowledged, and the log does not have it", id)
			return
		}
		for {
			high := o.acked.Load()
			if int64(commit) <= high || o.acked.CompareAndSwap(high, int64(commit)) {
				break
			}
		}
	case unknownState:
		o.unknownCommits.Add(1)
		if unanswered, _ := n.watched.lastSwap(); unanswered >= 3 {
			o.violate(ctx, world, "the commit of transaction %v has an unknown outcome after %v swaps without an answer and without a read of the manifest", id, unanswered)
		}
	default:
		o.failedCommits.Add(1)
		if !r.wentOn(ctx, n, "commit", err) && !expected(err) {
			o.violate(ctx, world, "commit of transaction %v: %v", id, err)
		}
	}
}

// short form of the name of a commit object for the trace.
func short(name format.Name) string {
	return name.String()[:8]
}

// caller of a node: it owns one reader, as a connection of a pool does. It opens the reader at
// its first read of a database, and closes it when the node has opened its database again, which
// is after the close of the database that the reader is of, and when the caller ends.
type caller struct {
	d  *core.DB
	rd *core.Reader
}

// reader of the caller for d.
func (c *caller) reader(ctx context.Context, r *run, d *core.DB) (*core.Reader, error) {
	if c.d != d {
		c.close(ctx, r)
		c.d = d
	}
	if c.rd == nil {
		rd, err := d.Reader(ctx)
		if err != nil {
			return nil, err
		}
		c.rd = rd
	}
	return c.rd, nil
}

// close the reader of the caller, if it has one. No read transaction of it is open, so the close
// fails for nothing, whether the database of the reader is open, stopped, or closed.
func (c *caller) close(ctx context.Context, r *run) {
	if c.rd == nil {
		return
	}
	if err := c.rd.Close(ctx); err != nil {
		r.o.violate(ctx, r.c.world, "close of a reader: %v", err)
	}
	c.rd = nil
}

// read runs one read transaction of the caller c of n on d, and compares what it sees with the
// log. It reports whether the read was served.
func (r *run) read(ctx context.Context, n *node, c *caller, d *core.DB) bool {
	o, world := r.o, r.c.world
	before := o.acked.Load()
	started := o.count.Add(1)
	answered, checkpointFailed := n.watched.answered.Load(), n.checkpointFailed.Load()
	reader, err := c.reader(ctx, r, d)
	var rd *core.ReadTx
	if err == nil {
		rd, err = reader.Read(ctx)
	}
	if err != nil {
		o.refusedReads.Add(1)
		if errors.Is(err, core.ErrNoLease) && strings.Contains(err.Error(), "lease_expired") {
			o.expiredReads.Add(1)
			n.refusedByClock(d, o.count.Add(1), answered)
		}
		world.Trace(ctx, "read: %v", err)
		if !expected(err) && (!r.w.busyReads || !errors.Is(err, core.ErrBusy)) {
			o.violate(ctx, world, "read: %v", err)
		}
		if errors.Is(err, core.ErrNoLease) && intn(n.host, 2) == 0 {
			_ = d.Wait(ctx)
		}
		return false
	}
	position := rd.Position()
	if n.revived(d, started) {
		o.violate(ctx, world, "a read was served after the lease had run out by a clock, with no answer from the store since")
	}
	if checkpointFailed && d == n.current() {
		o.violate(ctx, world, "a read was served after a checkpoint had failed")
	}
	n.host.Yield(ctx, "caller: inside a read")
	state, err := dump(ctx, rd)
	cause := d.Err()
	closeErr := rd.Close(ctx)
	r.endsWithStop(ctx, "the close of a read", cause, closeErr)
	if err = errors.Join(err, closeErr); err != nil {
		// A read that is running when the instance stops is aborted.
		o.refusedReads.Add(1)
		world.Trace(ctx, "read at %v: %v", short(position), err)
		if !errors.Is(err, core.ErrStopped) {
			o.violate(ctx, world, "read at %v: %v", short(position), err)
		}
		return false
	}

	commit, want, ok := r.model.at(position)
	if !ok {
		o.violate(ctx, world, "a read saw the position %v, which the log does not hold", position)
		return false
	}
	o.reads.Add(1)
	if r.model.head() > commit {
		o.overtakenReads.Add(1)
	}
	world.Trace(ctx, "read as of commit %v", commit)
	if got := show(state); got != want.text() {
		o.violate(ctx, world, "a read saw at commit %v the state %q, and the log has %q", commit, got, want.text())
	}
	if int64(commit) < before {
		o.violate(ctx, world, "a read missed commit %v, which was acknowledged before it started: it saw commit %v", before, commit)
	}
	o.mu.Lock()
	o.seen = append(o.seen, seen{started: started, commit: commit})
	o.mu.Unlock()
	return true
}

// open the database of n, with a logger that writes its events into the trace.
func (r *run) open(ctx context.Context, n *node) (*core.DB, error) {
	options := n.options
	n.releases.Store(0)
	if _, ok := r.c.world.(*sim.Scheduler); ok {
		options.Logger = slog.New(traceHandler{h: r.c.world, o: r.o, releases: &n.releases, spoolLimit: options.CatchUpSpoolLimit, logFrames: r.w.logFrames, n: n, slow: r.w.slowEvents})
	}
	n.lost.Store(false)
	n.checkpointFailed.Store(false)
	var h host.Host = n.host
	if r.w.stalls != nil && (r.w.stalled == "" || r.w.stalled == n.name) {
		h = &stallingHost{Host: n.host, stalls: r.w.stalls}
	}
	n.faultsAtOpen.Store(int64(n.faults()))
	d, err := core.Open(ctx, h, n.watched, n.path, prefix, options)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.nodeOf[d.ID()] = n.name
	r.mu.Unlock()
	n.mu.Lock()
	n.db = d
	n.mu.Unlock()
	return d, nil
}

// close the database d of n, and note whether it may still hold the lease. A close that does not
// come to its end within five minutes is a violation: every transaction of a caller ends within
// the timeout of the caller, and the release of the lease gives up after the lease's duration.
func (r *run) close(ctx context.Context, n *node, d *core.DB) {
	ctx, cancel := n.host.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	// A read, a write, or a sync of the cache or of a spool file that failed while the database was
	// open is a local I/O failure, which stops the instance at once, and no task arms a fault while
	// it is stopped, so one open fails one operation at the most, and the stop is for it. The close
	// itself may fail an operation too, which is not counted.
	if failed := int64(n.faults()) - n.faultsAtOpen.Load(); failed > 1 || (failed == 1 && !localFault(n.armedKind(), d.Err())) {
		r.o.violate(ctx, r.c.world, "the cache of %v failed %v %vs, and the instance did not stop for it: %v", n.name, failed, n.armedKind(), d.Err())
	}
	err := d.Close(ctx)
	r.mu.Lock()
	r.closedAt[d.ID()] = r.c.world.Monotonic()
	if err != nil {
		r.holders[d.ID()] = true
	}
	r.mu.Unlock()
	if err != nil {
		r.c.world.Trace(ctx, "close of %v: %v", n.name, err)
	}
	for kind, what := range map[string]string{"walk": "a catch-up", "snapshot": "a snapshot"} {
		if left := n.spools.left(kind); left > 0 && ctx.Err() == nil {
			r.o.violate(ctx, r.c.world, "%v left %v spool files of %v open after its close", n.name, left, what)
		}
	}
	if ctx.Err() != nil {
		r.o.violate(ctx, r.c.world, "the close of %v did not end: %v", n.name, err)
	}
}

// endsWithStop checks the error err of a call that ended a transaction, call, on an instance that
// had stopped for cause before the call, if cause is not nil. After a stop for any cause but the
// close of the instance, every call returns an error that carries the cause, the calls that end a
// transaction too: [run.stopped] holds a new transaction and a new reader to it, and the
// transactions that were open at the stop are held to it here, where their callers end them.
func (r *run) endsWithStop(ctx context.Context, call string, cause, err error) {
	if cause == nil || errors.Is(cause, core.ErrClosed) || errors.Is(err, cause) {
		return
	}
	r.o.violate(ctx, r.c.world, "%v after a stop gave %v, which does not carry the cause of the stop: %v", call, err, cause)
}

// stopped checks why the database d of n stopped, closes it, and opens it again, as an application
// does.
func (r *run) stopped(ctx context.Context, n *node, d *core.DB) {
	cause := d.Err()
	r.o.stops.Add(1)
	r.c.world.Trace(ctx, "%v: %v", n.name, cause)
	// Under buggify, the cache fails to commit after a manifest swap, and says that it was made to.
	// It stops for bytes that do not match their name only after a second download.
	// An operation of the cache or of a spool file fails only where the workload makes it fail.
	var kind string
	if n.failedRollback.Load() == d && errors.Is(cause, core.ErrLocal) && errors.Is(cause, core.ErrRollbackOpen) {
		kind = "rollback"
	} else if int64(n.faults()) > n.faultsAtOpen.Load() && localFault(n.armedKind(), cause) {
		kind = n.armedKind()
	}
	if kind != "" {
		r.c.world.Trace(ctx, "%v stopped for the failed %v", n.name, kind)
		// It stops serving for good: a new write transaction and a new reader fail with an error that
		// carries the cause.
		if tx, err := d.Begin(ctx); err == nil {
			r.o.violate(ctx, r.c.world, "%v began a write transaction after it stopped for the failed %v", n.name, kind)
			_ = tx.Rollback(ctx)
		} else if !errors.Is(err, cause) {
			r.o.violate(ctx, r.c.world, "a write transaction of %v failed with %v after it stopped for %v", n.name, err, cause)
		}
		if rd, err := d.Reader(ctx); err == nil {
			r.o.violate(ctx, r.c.world, "%v gave a reader after it stopped for the failed %v", n.name, kind)
			_ = rd.Close(ctx)
		} else if !errors.Is(err, cause) {
			r.o.violate(ctx, r.c.world, "a reader of %v failed with %v after it stopped for %v", n.name, err, cause)
		}
		// It then tries once to release the lease, and holds the lease until a try succeeds: so once
		// its lease task has ended, it has tried, or it does not hold the lease. Only the events of an
		// instance under the scheduler are counted.
		if _, ok := r.c.world.(*sim.Scheduler); ok {
			wctx, cancel := n.host.WithTimeout(ctx, time.Minute)
			err := d.WaitLeaseTask(wctx)
			cancel()
			switch {
			case err != nil:
				r.c.world.Trace(ctx, "the lease task of %v did not end within a minute of its stop: %v", n.name, err)
			case n.releases.Load() > 0:
				r.c.world.Trace(ctx, "%v tried to release the lease after it stopped for the failed %v", n.name, kind)
			case d.Holder():
				r.o.violate(ctx, r.c.world, "%v stopped for the failed %v and holds the lease, and did not try to release it", n.name, kind)
			}
			if _, refused := n.watched.lastSwap(); err == nil && r.w.steadyRelease() && r.leaseOf(ctx) == d.ID() && (refused || n.releases.Load() == 0) {
				r.o.violate(ctx, r.c.world, "%v stopped for the failed %v and left the lease in its name, with a store that answers", n.name, kind)
			}
		}
	}
	// A local failure is never a commit object that does not fit the cache: the log is not broken
	// because the disk failed.
	if errors.Is(cause, core.ErrLogBroken) && int64(n.faults()) > n.faultsAtOpen.Load() {
		r.o.violate(ctx, r.c.world, "%v stopped for a broken log after its disk failed a %v: %v", n.name, n.armedKind(), cause)
	}
	explained := (errors.Is(cause, core.ErrLocal) && r.w.buggify && strings.Contains(cause.Error(), "injected")) ||
		(errors.Is(cause, format.ErrNameMismatch) && n.damagedTwice.Load()) ||
		kind != ""
	if !explained {
		r.o.violate(ctx, r.c.world, "the instance stopped: %v", cause)
	}
	r.close(ctx, n, d)
	if r.reopen(ctx, n) && kind != "" {
		r.c.world.Trace(ctx, "%v is open again after the failed %v", n.name, kind)
	}
}

// leaseOf is the ID of the instance that the manifest names as the holder of the lease now, or empty.
func (r *run) leaseOf(ctx context.Context) string {
	data, _, ok := r.store.Object(prefix + "/manifest.json")
	if !ok {
		return ""
	}
	man, err := format.ParseManifest(data)
	if err != nil {
		r.o.violate(ctx, r.c.world, "the manifest: %v", err)
	}
	if err != nil || man.Lease == nil {
		return ""
	}
	return man.Lease.Holder
}

// reopen the database of n after its close, as an application does, and again, after a second, as
// long as the open fails for a fault of the disk of n, ten times at the most. It reports whether
// the database is open.
func (r *run) reopen(ctx context.Context, n *node) bool {
	for range 10 {
		before := n.faults()
		_, err := r.open(ctx, n)
		if err == nil {
			return true
		}
		if n.faults() == before || !localFault(n.armedKind(), err) {
			r.o.violate(ctx, r.c.world, "open again: %v", err)
			return false
		}
		r.c.world.Trace(ctx, "the open of %v failed for the failed %v: %v", n.name, n.armedKind(), err)
		if n.host.Sleep(ctx, time.Second) != nil {
			return false
		}
	}
	r.o.violate(ctx, r.c.world, "open again: it failed ten times for faults of the disk")
	return false
}

// localFault reports whether err is a local failure for the operation of the disk that a fault of
// the given kind failed, as [ioFault] says.
func localFault(kind string, err error) bool {
	return errors.Is(err, core.ErrLocal) && ioFault(kind, err)
}

// ioFault reports whether err carries the failure that a fault of the given kind of
// [diskFaultKinds] makes: SQLite's I/O error of that operation, or SQLITE_FULL for a write that finds
// the disk full, or the end of a transaction of the cache that SQLite rolled back for one of them;
// and for a spool file the I/O error of the operating system.
func ioFault(kind string, err error) bool {
	code := map[string]sqlite.ResultCode{"read": 266, "write": 778, "full-disk write": 13, "sync": 1034}[kind]
	if code == 0 {
		return errors.Is(err, syscall.EIO)
	}
	se, ok := errors.AsType[*sqlite.Error](err)
	return (ok && se.Code == code) || errors.Is(err, core.ErrTxEnded)
}

// disk of n fails as the workload's diskFaults say: each time at a random time while the callers
// of n run, it arms one fault of a random kind of [diskFaultKinds], waits up to half a minute for it
// to fire, and disarms it. It arms a fault only while the database of n is open and not stopped, and
// no other task has one armed ([node.arming]), so that a fault that fires and stops the instance is
// the last one that was armed when the stop is checked. Every number comes from the host of n, so the seed decides which operation fails.
func (r *run) disk(ctx context.Context, n *node) {
	world := r.c.world
	defer n.disarm()
	for range r.w.diskFaults {
		if n.host.Sleep(ctx, time.Duration(intn(n.host, 60_000))*time.Millisecond) != nil {
			return
		}
		for n.callers.Load() > 0 &&
			(n.reopening.Load() || isStopped(n.current()) || !n.arming.CompareAndSwap(false, true)) {
			if n.host.Sleep(ctx, time.Second) != nil {
				return
			}
		}
		if n.callers.Load() == 0 {
			return
		}
		kinds := diskFaultKinds
		if r.w.diskKinds != nil {
			kinds = r.w.diskKinds
		}
		kind := kinds[intn(n.host, len(kinds))]
		before := n.faults()
		n.arm(kind)
		world.Trace(ctx, "the disk of %v is to fail a %v", n.name, kind)
		for range 30 {
			if n.faults() > before || n.callers.Load() == 0 {
				break
			}
			if n.host.Sleep(ctx, time.Second) != nil {
				n.arming.Store(false)
				return
			}
		}
		n.disarm()
		n.arming.Store(false)
		if n.faults() > before {
			world.Trace(ctx, "the disk of %v failed a %v", n.name, kind)
		} else {
			world.Trace(ctx, "the disk of %v did not fail the %v in time", n.name, kind)
		}
	}
}

// isStopped reports whether d has stopped, by its channel.
func isStopped(d *core.DB) bool {
	select {
	case <-d.Done():
		return true
	default:
		return false
	}
}

// start a node with its callers and the task that opens its database again when it stops, and
// return the tasks.
func (r *run) start(ctx context.Context, name, path string) (*node, []host.Task) {
	w, c := r.w, r.c
	h := c.instance(name)
	var sender simstore.Sender
	if inst, ok := h.(*sim.Instance); ok {
		sender = inst
	}
	n := &node{name: name, host: h, path: path, options: w.options}
	n.cut = r.store.Client(name, sender)
	n.client = n.cut
	if w.damaged > 0 || w.damagedSnapshots > 0 {
		n.damaging = &damagingStore{Store: n.client, h: c.world, share: w.damaged, snapshots: cmp.Or(w.damagedSnapshots, w.damaged), damaged: map[string]int{}, twice: &n.damagedTwice, objects: map[string]bool{}}
		n.client = n.damaging
	}
	n.watched = &watchedStore{Store: n.client, h: h, download: w.download, upload: w.upload, muting: w.muting, calm: &r.calm}
	n.options.Lease = w.durations[intn(c.world, len(w.durations))]
	if w.syncs {
		vfs, err := faultvfs.New()
		if err != nil {
			r.o.violate(ctx, c.world, "the VFS of %v: %v", name, err)
			return n, nil
		}
		r.o.mu.Lock()
		r.o.vfses = append(r.o.vfses, vfs)
		r.o.mu.Unlock()
		n.vfs = vfs
		n.options.VFS = vfs.Name()
		n.options.SyncOn()
		n.options.CheckpointAfter(4)
	}
	if w.failReplayRollback {
		n.options.WrapReplayRollbacks(func(ctx context.Context, d *core.DB, rollback func() error) {
			if n.failedRollback.CompareAndSwap(nil, d) {
				d.FailWriterRollback()
				c.world.Trace(ctx, "the rollback of a replay on %v failed: %v", name, rollback())
				return
			}
			_ = rollback()
		})
	}
	n.spools = failSpools(&n.options)
	// share of the operations of the spool file of a catch-up, in a thousand, to which what happens.
	share := func(thousandth int, what string) func(kind string) bool {
		if thousandth == 0 {
			return nil
		}
		return func(kind string) bool {
			if kind != "walk" || intn(c.world, 1000) >= thousandth {
				return false
			}
			c.world.Trace(ctx, "the spool file of a catch-up of %v %v", name, what)
			return true
		}
	}
	n.spools.damage = share(w.damagedSpool, "gives a byte that was not written")
	n.spools.full = share(w.fullSpool, "finds the disk full")
	if w.spoolLimits != nil {
		n.options.CatchUpSpoolLimit = w.spoolLimits[intn(c.world, len(w.spoolLimits))]
		c.world.Trace(ctx, "%v keeps at most %v bytes of a catch-up", name, n.options.CatchUpSpoolLimit)
	}
	if _, err := os.Stat(path); w.smallCaches && errors.Is(err, os.ErrNotExist) && intn(c.world, 2) == 0 {
		// A node whose cache is new gets a small page cache with a chance of one in two, so that
		// SQLite reads most pages from the file, and writes pages of a write transaction to the
		// write-ahead log inside its statements, where its page cache of 2 MB writes them only at the
		// commit. The draw is made in every build, so that it moves the draws after it alike.
		if pageCachePragma {
			kept, err := smallPageCache(path)
			if err != nil || !kept {
				r.o.violate(ctx, c.world, "the small page cache of %v: %v, %v", name, kept, err)
				return n, nil
			}
			c.world.Trace(ctx, "%v has a small page cache", name)
		} else {
			c.world.Trace(ctx, "%v would have a small page cache, which this build of SQLite cannot give", name)
		}
	}
	if _, err := r.open(ctx, n); err != nil {
		r.o.violate(ctx, c.world, "open: %v", err)
		return n, nil
	}
	r.mu.Lock()
	r.nodes = append(r.nodes, n)
	r.mu.Unlock()

	var tasks []host.Task
	n.callers.Store(int64(w.callers))
	for i := range w.callers {
		tasks = append(tasks, n.host.Go(ctx, fmt.Sprint("caller-", i), func(ctx context.Context) {
			defer n.callers.Add(-1)
			// A caller of an instance that crashes never comes to the close of its reader, which the
			// crashed instance keeps open as it keeps its other connections.
			c := &caller{}
			for range w.ops {
				if w.think > 0 {
					_ = n.host.Sleep(ctx, time.Duration(intn(n.host, int(w.think/time.Millisecond)))*time.Millisecond)
				}
				d := n.current()
				// Every call has a timeout, as a request of an application has.
				ctx, cancel := n.host.WithTimeout(ctx, w.timeout)
				if intn(n.host, 100) < w.writes {
					r.write(ctx, n, d)
				} else {
					r.read(ctx, n, c, d)
				}
				cancel()
			}
			c.close(ctx, r)
		}))
	}
	for i := range w.idlers {
		n.callers.Add(1)
		tasks = append(tasks, n.host.Go(ctx, fmt.Sprint("idler-", i), func(ctx context.Context) {
			defer n.callers.Add(-1)
			r.idler(ctx, n)
		}))
	}
	for i := range w.scanners {
		n.callers.Add(1)
		tasks = append(tasks, n.host.Go(ctx, fmt.Sprint("scanner-", i), func(ctx context.Context) {
			defer n.callers.Add(-1)
			r.scanner(ctx, n)
		}))
	}
	for i := range w.diskIdlers {
		n.callers.Add(1)
		tasks = append(tasks, n.host.Go(ctx, fmt.Sprint("disk idler-", i), func(ctx context.Context) {
			defer n.callers.Add(-1)
			r.diskIdler(ctx, n)
		}))
	}
	if n.vfs != nil && w.syncFaults > 0 {
		tasks = append(tasks, n.host.Go(ctx, "disk", func(ctx context.Context) {
			for range w.syncFaults {
				if n.host.Sleep(ctx, time.Duration(intn(n.host, 60_000))*time.Millisecond) != nil || n.callers.Load() == 0 {
					return
				}
				files, file := faultvfs.MainDB, "file"
				if intn(n.host, 2) == 0 {
					files, file = faultvfs.WAL, "write-ahead log"
				}
				c.world.Trace(ctx, "the next sync of the %v of the cache of %v fails", file, n.name)
				n.setArmed("sync")
				n.vfs.Fail(faultvfs.Fault{Ops: faultvfs.Sync, Files: files, Times: 1})
			}
		}))
	}
	if n.vfs != nil && w.diskFaults > 0 {
		tasks = append(tasks, n.host.Go(ctx, "disk", func(ctx context.Context) {
			r.disk(ctx, n)
		}))
	}
	tasks = append(tasks, n.host.Go(ctx, "supervisor", func(ctx context.Context) {
		for n.callers.Load() > 0 {
			if d := n.current(); isStopped(d) && n.reopening.CompareAndSwap(false, true) {
				r.stopped(ctx, n, d)
				n.reopening.Store(false)
			}
			_ = n.host.Sleep(ctx, 2*time.Second)
		}
	}))
	if w.closes > 0 {
		tasks = append(tasks, n.host.Go(ctx, "restarter", func(ctx context.Context) {
			for range w.closes {
				// Each node is closed with a chance of one in two, at a time of its own.
				if intn(n.host, 2) == 0 {
					continue
				}
				_ = n.host.Sleep(ctx, time.Duration(5_000+intn(n.host, 100_000))*time.Millisecond)
				if n.callers.Load() == 0 || !n.reopening.CompareAndSwap(false, true) {
					return
				}
				c.world.Trace(ctx, "%v is closed and opened again", n.name)
				r.close(ctx, n, n.current())
				r.o.reopens.Add(1)
				if w.down > 0 {
					_ = n.host.Sleep(ctx, w.down)
				}
				if w.emptied > 0 && intn(n.host, 100) < w.emptied {
					c.world.Trace(ctx, "%v starts again on an empty cache", n.name)
					if err := removeCache(n.path); err != nil {
						r.o.violate(ctx, c.world, "the cache of %v: %v", n.name, err)
					}
				}
				r.reopen(ctx, n)
				n.reopening.Store(false)
			}
		}))
	}
	return n, tasks
}

// run the workload w as the task of ctx, in the cluster c, and record what happened in o. It
// checks these invariants:
//
//   - A read sees a state that the log had: the state after one of its commit objects, by a replay
//     of the log in the model.
//   - A read that starts after a commit is acknowledged, by any instance, sees that commit.
//   - A read that starts after a commit returned with an unknown outcome sees that commit, if the
//     log ever holds it: so the instance served nothing while it did not know.
//   - A write transaction reads its own writes, and its commit object is the net effect that the
//     model gives for its statements.
//   - The log holds every acknowledged commit, each transaction at most once, and no commit that is
//     known to have failed.
//   - An instance stops only for a reason that the faults explain, and a call fails only with an
//     error that they explain.
//   - Some instance serves again soon after the end of the workload: see [workload.liveness].
//   - An instance where a write transaction of an idler is open and idle serves again soon once the
//     other instances are closed, while the transaction is still open: see [run.verifyIdle].
//   - The cache of every instance, also of one that crashed, holds what the log says up to the
//     position that it records.
//   - A new instance with an empty cache replays the whole log to the same tables and rows, and one that starts
//     from the newest snapshot has them too.
//   - A snapshot cannot be used only where a fault explains it.
//   - The history of the store agrees: see [run.verifyHistory].
//   - Every snapshot that a manifest named says what the log says: see [run.verifySnapshots].
//   - After every instance is closed, the lease is released, or held by one that crashed or could
//     not release it, or by one whose request for the lease arrived after it was closed: see
//     [run.verifyLease].
func (w workload) run(ctx context.Context, c cluster, o *outcome) {
	st := simstore.New(c.world, simstore.Options{Latency: w.latency, Faults: w.faults})
	r := &run{w: w, c: c, o: o, store: st, model: newModel(st, prefix), nodeOf: map[string]string{}, holders: map[string]bool{}, closedAt: map[string]time.Duration{}}

	var tasks []host.Task
	for i := range w.instances {
		name := string(rune('a' + i))
		n, nodeTasks := r.start(ctx, name, filepath.Join(c.dir, name+".db"))
		tasks = append(tasks, nodeTasks...)
		if inst, ok := n.host.(*sim.Instance); ok && w.clocks != 0 {
			tasks = append(tasks, c.world.Go(ctx, "clocks of "+name, func(ctx context.Context) {
				w.moveClocks(ctx, c.world, inst)
			}))
		}
	}
	if _, ok := c.world.(*sim.Scheduler); ok && w.crashes > 0 {
		tasks = append(tasks, c.world.Go(ctx, "crasher", func(ctx context.Context) {
			var restarted []host.Task
			for i := range w.crashes {
				_ = c.world.Sleep(ctx, time.Duration(10_000+intn(c.world, 110_000))*time.Millisecond)
				r.mu.Lock()
				var live []*node
				for _, n := range r.nodes {
					if !n.host.(*sim.Instance).Crashed() {
						live = append(live, n)
					}
				}
				r.mu.Unlock()
				if len(live) == 0 {
					break
				}
				victim := live[intn(c.world, len(live))]
				victim.host.(*sim.Instance).Crash()
				// The newest commit of the log at the crash, which a swap of the crashed instance that
				// lands later cannot move.
				headAtCrash := r.model.head()
				d := victim.current()
				o.mu.Lock()
				o.crashed = append(o.crashed, d)
				o.mu.Unlock()
				r.mu.Lock()
				r.holders[d.ID()] = true
				r.mu.Unlock()

				// The restarted instance finds a copy of the files as the crash left them: the cache and
				// its write-ahead log, with the transactions that are not checkpointed, and without the
				// shared-memory index, which SQLite rebuilds from the log. Nothing opens the copy before
				// the instance does, so its Open recovers the cache from the log.
				name := fmt.Sprint(victim.name, i+2)
				path := filepath.Join(c.dir, name+".db")
				if w.emptied > 0 && intn(c.world, 100) < w.emptied {
					c.world.Trace(ctx, "%v restarts on an empty cache in place of %v", name, victim.name)
					o.restarts.Add(1)
					_, nodeTasks := r.start(ctx, name, path)
					restarted = append(restarted, nodeTasks...)
					continue
				}
				crashedAt, crashedState, err := cacheDump(victim.path)
				if err != nil {
					o.violate(ctx, c.world, "the cache of %v: %v", victim.name, err)
					return
				}
				if err := copyCache(victim.path, path); err != nil {
					o.violate(ctx, c.world, "copy of the cache: %v", err)
					return
				}
				frames, err := walFrames(path)
				if err != nil {
					o.violate(ctx, c.world, "the write-ahead log of %v: %v", name, err)
					return
				}
				// Whether the file of the cache alone, without the log, lacks commits that the cache had.
				filed, err := fileOnly(path)
				behind := err != nil || filed != crashedAt
				c.world.Trace(ctx, "%v restarts on the cache of %v at %v", name, victim.name, short(crashedAt))
				o.restarts.Add(1)
				n, nodeTasks := r.start(ctx, name, path)
				restarted = append(restarted, nodeTasks...)
				if n.current() == nil {
					continue
				}

				// Open recovered the cache from the log, before any task of the new instance ran: it
				// holds what the cache held at the crash, which is what the log says up to its position.
				// A commit of the cache whose sync of the write-ahead log failed is the exception: SQLite
				// wrote its frames, and the commit failed, so the connections of the crashed instance,
				// and the read of the cache at the crash through them, do not see it, while the recovery
				// of the copy, which has no shared-memory index, finds the frames and the commit. Its
				// commit object is in the log, since the cache commits only what the log has, and the
				// failed sync stopped the instance, so the log held the commit at the crash. Such a commit is the
				// next one of the log, or, of an empty cache, that of a snapshot.
				at, state, err := cacheDump(path)
				commit, want, ok := r.model.at(at)
				crashedCommit, _, crashedOK := r.model.at(crashedAt)
				unsynced := victim.armedKind() == "sync" && int64(victim.faults()) > victim.faultsAtOpen.Load() && isStopped(d) &&
					ok && crashedOK && (commit == crashedCommit+1 || crashedAt == format.EmptyLog && r.hasSnapshotOf(at)) && commit <= headAtCrash
				if unsynced {
					c.world.Trace(ctx, "the restart of %v recovered the commit %v, whose sync of the write-ahead log failed", name, short(at))
				}
				switch {
				case err != nil:
					o.violate(ctx, c.world, "the cache of %v after the restart: %v", name, err)
				case !unsynced && (at != crashedAt || show(state) != show(crashedState)):
					o.violate(ctx, c.world, "the cache of %v is at %v after the restart, and was at %v at the crash", name, short(at), short(crashedAt))
				case !ok:
					o.violate(ctx, c.world, "the cache of %v is at the position %v after the restart, which the log does not hold", name, short(at))
				case show(state) != want.text():
					o.violate(ctx, c.world, "the cache of %v holds at commit %v after the restart the state %q, and the log has %q", name, commit, show(state), want.text())
				case behind:
					o.recoveries.Add(1)
					o.recoveredFrames.Add(frames)
					for {
						most := o.mostFrames.Load()
						if frames <= most || o.mostFrames.CompareAndSwap(most, frames) {
							break
						}
					}
				}
			}
			for _, task := range restarted {
				_ = task.Wait(ctx)
			}
		}))
	}
	for _, task := range tasks {
		if err := task.Wait(ctx); err != nil {
			o.violate(ctx, c.world, "wait: %v", err)
		}
	}
	st.Calm(ctx)
	r.calm.Store(true)

	var live, crashed []*node
	for _, n := range r.nodes {
		if inst, ok := n.host.(*sim.Instance); ok && inst.Crashed() {
			crashed = append(crashed, n)
		} else {
			live = append(live, n)
		}
	}

	// No monotonic clock stands still any more, nothing crashes, and the store makes no new fault
	// happen, so an instance must serve soon.
	served := false
	ended, bound := c.world.Monotonic(), w.liveness()
	for !served && c.world.Monotonic()-ended < bound {
		for _, n := range live {
			n.do(ctx, "end", func(ctx context.Context) {
				if d := n.current(); isStopped(d) {
					r.stopped(ctx, n, d)
				}
				c := &caller{}
				defer c.close(ctx, r)
				ctx, cancel := n.host.WithTimeout(ctx, w.timeout)
				defer cancel()
				if r.read(ctx, n, c, n.current()) {
					served = true
				}
			})
		}
		if !served {
			_ = c.world.Sleep(ctx, time.Second)
		}
	}
	o.serveAfter = c.world.Monotonic() - ended
	if !served && len(live) > 0 {
		o.violate(ctx, c.world, "no instance serves %v after the end of the workload", bound)
	}

	closed := r.verifyIdle(ctx, live)
	for _, n := range live {
		if closed[n] {
			continue
		}
		n.do(ctx, "closer", func(ctx context.Context) {
			r.close(ctx, n, n.current())
		})
	}
	// Every request has arrived or is lost, so the log does not change any more.
	if err := st.Wait(ctx); err != nil {
		o.violate(ctx, c.world, "wait for the store: %v", err)
	}
	r.verifyLandings(ctx)
	r.verify(ctx, live, crashed)
}

// idler is a caller of n that runs two write transactions, each of which makes one change and then
// sits idle, while n is cut off from the store, often for long enough that another instance takes
// the lease. The first runs one more statement after its idle time, and is rolled back. The second is
// cut off always, and stays open after the end of the workload: see [run.verifyIdle]. An instance
// that has lost its lease ends such a transaction, so that it can take the lease back. With
// workload.busy the second reads about every second meanwhile.
func (r *run) idler(ctx context.Context, n *node) {
	o, world := r.o, r.c.world
	for i := range 2 {
		keep := i == 1
		_ = n.host.Sleep(ctx, time.Duration(intn(n.host, int(r.w.think/time.Millisecond)))*time.Millisecond)
		d := n.current()
		// As an application that waits for the database.
		wctx, cancel := n.host.WithTimeout(ctx, 2*time.Minute)
		err := d.Wait(wctx)
		cancel()
		if err != nil {
			continue
		}
		bctx, cancel := n.host.WithTimeout(ctx, r.w.timeout)
		tx, err := d.Begin(bctx)
		cancel()
		if err != nil {
			if !expected(err) {
				o.violate(ctx, world, "begin: %v", err)
			}
			continue
		}
		rollback := func() {
			cause := d.Err()
			err := tx.Rollback(ctx)
			if err != nil && !expected(err) {
				o.violate(ctx, world, "rollback: %v", err)
			}
			r.endsWithStop(ctx, "a rollback", cause, err)
		}
		_, before, ok := r.model.at(tx.Position())
		if !ok {
			o.violate(ctx, world, "a write transaction began at the position %v, which the log does not hold", tx.Position())
			rollback()
			continue
		}
		m := newTx(before)
		if err := r.statement(ctx, n, tx, m); err != nil {
			rollback()
			continue
		}
		if keep || intn(n.host, 2) == 0 {
			cut := time.Duration(30_000+intn(n.host, 30_000)) * time.Millisecond
			if keep {
				cut = 2 * time.Minute
			}
			world.Trace(ctx, "%v is cut off for %v while a write transaction sits idle", n.name, cut)
			n.cut.CutOff(ctx, cut)
		}
		if keep {
			for end := n.host.Monotonic() + 3*time.Minute; r.w.busy && n.host.Monotonic() < end; {
				if _, err := tx.Tables(ctx); err != nil {
					if !expected(err) {
						o.violate(ctx, world, "a read of a write transaction that stays open: %v", err)
					}
					break
				}
				_ = n.host.Sleep(ctx, time.Duration(intn(n.host, 1000))*time.Millisecond)
			}
			if !r.w.busy {
				_ = n.host.Sleep(ctx, 3*time.Minute)
			}
			world.Trace(ctx, "the write transaction of %v at %v stays open", n.name, short(tx.Position()))
			n.mu.Lock()
			n.kept, n.keptOn = tx, d
			n.mu.Unlock()
			return
		}
		_ = n.host.Sleep(ctx, time.Duration(intn(n.host, int(r.w.idle/time.Millisecond)))*time.Millisecond)
		err = r.statement(ctx, n, tx, m)
		if errors.Is(err, core.ErrTxLeaseLost) {
			o.endedTxs.Add(1)
		}
		rollback()
	}
}

// scanner is a caller of n whose write transactions make a few changes and then scan a table slowly,
// while n is cut off from the store, often for long enough that another instance takes the lease, and look
// at the end whether the transaction may still go on. No row comes once the instance has logged that it
// lost the lease, and no check of a transaction that the instance has ended for that passes.
func (r *run) scanner(ctx context.Context, n *node) {
	o, world, h := r.o, r.c.world, n.host
	for range r.w.ops / 4 {
		_ = h.Sleep(ctx, time.Duration(intn(h, int(r.w.think/time.Millisecond)))*time.Millisecond)
		d := n.current()
		wctx, cancel := h.WithTimeout(ctx, 2*time.Minute)
		err := d.Wait(wctx)
		cancel()
		if err != nil {
			continue
		}
		bctx, cancel := h.WithTimeout(ctx, r.w.timeout)
		tx, err := d.Begin(bctx)
		cancel()
		if err != nil {
			if !expected(err) {
				o.violate(ctx, world, "begin: %v", err)
			}
			continue
		}
		if _, before, ok := r.model.at(tx.Position()); !ok {
			o.violate(ctx, world, "a write transaction began at the position %v, which the log does not hold", tx.Position())
		} else {
			r.slowScan(ctx, n, tx, newTx(before))
		}
		cause := d.Err()
		err = tx.Rollback(ctx)
		if err != nil && !expected(err) {
			o.violate(ctx, world, "rollback: %v", err)
		}
		r.endsWithStop(ctx, "a rollback", cause, err)
	}
}

// slowScan is what a transaction tx of [run.scanner] does.
func (r *run) slowScan(ctx context.Context, n *node, tx *core.Tx, m *mtx) {
	o, world, h := r.o, r.c.world, n.host
	for range 8 {
		if err := r.statement(ctx, n, tx, m); err != nil {
			return
		}
	}
	var longest *mtable
	for _, folded := range slices.Sorted(maps.Keys(m.now.tables)) {
		if t := m.now.tables[folded]; longest == nil || len(t.rows) > len(longest.rows) {
			longest = t
		}
	}
	if longest == nil {
		return
	}
	cut := time.Duration(30_000+intn(h, 30_000)) * time.Millisecond
	world.Trace(ctx, "%v is cut off for %v while a write transaction scans", n.name, cut)
	n.cut.CutOff(ctx, cut)
	var lost bool
	for _, err := range tx.Scan(ctx, longest.create.GetTable()) {
		if err != nil {
			if !expected(err) {
				o.violate(ctx, world, "a slow scan: %v", err)
			}
			if errors.Is(err, core.ErrTxLeaseLost) {
				world.Trace(ctx, "the slow scan of %v ends for the lease", n.name)
			}
			break
		}
		if lost {
			o.violate(ctx, world, "a scan of a write transaction of %v gave a row after the instance had lost the lease", n.name)
			break
		}
		_ = h.Sleep(ctx, time.Duration(10_000+intn(h, 30_000))*time.Millisecond)
		lost = n.lost.Load()
	}
	if err := tx.Serving(ctx); err == nil && tx.Lost() != nil {
		o.violate(ctx, world, "a check of a write transaction of %v passed, and the instance had ended the transaction for the lease", n.name)
	} else if err != nil && !expected(err) {
		o.violate(ctx, world, "the check of a write transaction: %v", err)
	}
}

// idleCalls are the calls that [run.diskIdler] makes on a write transaction after it sat idle, by
// the names under which the trace counts them. A suspended scan sits idle between two of its rows,
// and keys at their end sit idle inside the function of [core.Tx.Keys], before the drop of the set.
var idleCalls = []string{"rollback", "commit", "statement", "scan", "suspended scan", "release", "rollback to", "keys", "keys at their end"}

// diskIdler is a caller of n, with the faults of the disk, that runs half as many write transactions
// as another caller has calls, each of which makes a few changes, with a read transaction of its own
// open beside it, and then sits idle, so that the instance stops while the write transaction is open and its transaction of the
// cache is intact: a statement of the transaction itself that fails for the disk makes SQLite roll
// the transaction of the cache back. See [run.idleTx].
func (r *run) diskIdler(ctx context.Context, n *node) {
	o, world := r.o, r.c.world
	for range r.w.ops / 2 {
		_ = n.host.Sleep(ctx, time.Duration(intn(n.host, int(r.w.think/time.Millisecond)))*time.Millisecond)
		d := n.current()
		// As an application that waits for the database.
		wctx, cancel := n.host.WithTimeout(ctx, 2*time.Minute)
		err := d.Wait(wctx)
		cancel()
		if err != nil {
			continue
		}
		bctx, cancel := n.host.WithTimeout(ctx, r.w.timeout)
		rd, err := d.Reader(bctx)
		var rt *core.ReadTx
		if err == nil {
			if rt, err = rd.Read(bctx); err != nil {
				_ = rd.Close(ctx)
			}
		}
		var tx *core.Tx
		if err == nil {
			if tx, err = d.Begin(bctx); err != nil {
				_ = rt.Close(ctx)
				_ = rd.Close(ctx)
			}
		}
		cancel()
		if err != nil {
			if !expected(err) {
				o.violate(ctx, world, "begin beside a read: %v", err)
			}
			continue
		}
		r.idleTx(ctx, n, d, rt, tx)
		// The idler of an instance that crashes never comes here, as a caller never comes to the close
		// of its reader.
		if err := rd.Close(ctx); err != nil {
			o.violate(ctx, world, "close of a reader: %v", err)
		}
	}
}

// idleTx is one write transaction tx of [run.diskIdler] on the database d of n, beside the read
// transaction rt, which it closes. The transaction makes a few changes and then sits idle. Half of the time, n is cut off from the store meanwhile, often for long enough that
// another instance takes the lease and n ends the transaction. After the idle time, half of the
// time, the idler makes the next read of the cache fail and reads through rt, which stops n at once.
// Once n has stopped, it then makes one of [idleCalls] and rolls the transaction back, and otherwise
// only rolls it back, but for a suspended scan and keys at their end, which sit idle inside their
// call: once n has stopped before a call, the call returns an error that carries the cause of the
// stop, by [run.metStop], also when n had ended the transaction for the lease before. So a commit is
// made only after a stop, and every commit that the log holds is one that a caller attempted.
func (r *run) idleTx(ctx context.Context, n *node, d *core.DB, rt *core.ReadTx, tx *core.Tx) {
	o, world := r.o, r.c.world
	h := n.host
	// stopped is the cause of the stop of d, or nil if d has not stopped or was closed.
	stopped := func() error {
		if err := d.Err(); err != nil && !errors.Is(err, core.ErrClosed) {
			return err
		}
		return nil
	}
	closeRead := func() {
		cause := stopped()
		err := rt.Close(ctx)
		if err != nil && (errors.Is(err, core.ErrClosed) || !errors.Is(err, core.ErrStopped)) {
			o.violate(ctx, world, "close of an idle read: %v", err)
		}
		r.endsWithStop(ctx, "the close of an idle read", cause, err)
	}
	// rollback the transaction, which sat idle if idle, and then met the stop from the idler's own
	// read if own. Only the rollback of a transaction that sat idle is counted as one.
	rollback := func(idle, own bool) {
		cause, lost := stopped(), tx.Lost() != nil
		err := tx.Rollback(ctx)
		if err != nil && !expected(err) {
			o.violate(ctx, world, "rollback: %v", err)
		}
		if idle {
			r.metStop(ctx, n, "rollback", cause, lost, own, err)
		} else {
			r.endsWithStop(ctx, "a rollback", cause, err)
		}
	}

	_, before, ok := r.model.at(tx.Position())
	if !ok {
		o.violate(ctx, world, "a write transaction began at the position %v, which the log does not hold", tx.Position())
		rollback(false, false)
		closeRead()
		return
	}
	m := newTx(before)
	for range 1 + intn(h, 3) {
		if err := r.statement(ctx, n, tx, m); err != nil {
			rollback(false, false)
			closeRead()
			return
		}
	}

	// The tables that the transaction sees, in a fixed order, and those of them with two rows at
	// least, where a scan sits idle after its first row and has a row left after it.
	var existing, long []string
	for folded := range m.now.tables {
		existing = append(existing, folded)
	}
	slices.Sort(existing)
	for _, folded := range existing {
		if len(m.now.tables[folded].rows) >= 2 {
			long = append(long, folded)
		}
	}
	call := idleCalls[intn(h, len(idleCalls))]
	if call == "suspended scan" && len(long) == 0 {
		call = "scan"
	}
	if len(existing) == 0 && (call == "scan" || call == "keys" || call == "keys at their end") {
		call = "statement"
	}
	var name string
	switch call {
	case "suspended scan":
		name = m.now.tables[long[intn(h, len(long))]].create.GetTable()
	case "scan", "keys", "keys at their end":
		name = m.now.tables[existing[intn(h, len(existing))]].create.GetTable()
	case "release", "rollback to":
		if err := tx.Savepoint(ctx); err != nil {
			if !expected(err) {
				o.violate(ctx, world, "savepoint: %v", err)
			}
			rollback(false, false)
			closeRead()
			return
		}
	}

	// idle is the idle time, and the stop that the idler then makes itself, if it does. It reports
	// whether that stop came.
	var satIdle bool
	idle := func() bool {
		satIdle = true
		wait := time.Duration(intn(h, int(r.w.idle/time.Millisecond))) * time.Millisecond
		if intn(h, 2) == 0 {
			cut := time.Duration(30_000+intn(h, 30_000)) * time.Millisecond
			world.Trace(ctx, "%v is cut off for %v while a write transaction sits idle", n.name, cut)
			n.cut.CutOff(ctx, cut)
			// The instance finds that it lost the lease only after the cut-off.
			wait += cut
		}
		_ = h.Sleep(ctx, wait)
		if intn(h, 2) == 0 || d != n.current() || isStopped(d) || n.reopening.Load() || !n.arming.CompareAndSwap(false, true) {
			return false
		}
		// The next read of the cache fails, which is one of rt, since no other task runs until the
		// idler waits again.
		faults := n.faults()
		n.setArmed("read")
		n.vfs.Fail(faultvfs.Fault{Ops: faultvfs.Read, Files: faultvfs.MainDB | faultvfs.WAL, Times: 1})
		world.Trace(ctx, "%v reads through an idle read transaction, and the next read of its cache fails", n.name)
		_, err := dump(ctx, rt)
		n.disarm()
		n.arming.Store(false)
		if n.faults() == faults {
			return false
		}
		world.Trace(ctx, "the read of the idle read transaction of %v failed: %v", n.name, err)
		return isStopped(d)
	}
	// own is whether the stop came from the idler's own read, so that no other task ran between the
	// stop and the calls that follow, which then meet the transaction of the cache intact, unless the
	// instance had ended the transaction for the lease.
	var own, lost bool
	var cause, err error
	switch call {
	case "suspended scan":
		first := true
		for _, serr := range tx.Scan(ctx, name) {
			if serr != nil {
				err = serr
				break
			}
			if first {
				first = false
				own = idle()
				cause, lost = stopped(), tx.Lost() != nil
			}
		}
		if first && err == nil {
			o.violate(ctx, world, "a scan of %q gave no row, and the transaction has two at least", name)
		}
	case "keys at their end":
		err = tx.Keys(ctx, name, func(*core.KeySet) error {
			own = idle()
			cause, lost = stopped(), tx.Lost() != nil
			return nil
		})
	default:
		own = idle()
		cause, lost = stopped(), tx.Lost() != nil
		switch {
		case cause == nil:
			// Without a stop, the transaction is rolled back, as an idler's is.
			call = "rollback"
		case call == "commit":
			err = tx.Commit(ctx)
		case call == "statement":
			err = r.statement(ctx, n, tx, m)
		case call == "scan":
			for _, serr := range tx.Scan(ctx, name) {
				if serr != nil {
					err = serr
					break
				}
			}
		case call == "release":
			err = tx.Release(ctx)
		case call == "rollback to":
			err = tx.RollbackTo(ctx)
		case call == "keys":
			err = tx.Keys(ctx, name, func(*core.KeySet) error { return nil })
		}
	}
	// The read transaction sat idle through the stop too, unless the stop came from its read.
	if cause != nil && !own {
		_, rerr := dump(ctx, rt)
		r.endsWithStop(ctx, "a read of an idle read transaction", cause, rerr)
	}
	closeRead()
	if call != "rollback" {
		if err != nil && !expected(err) {
			o.violate(ctx, world, "the %v of an idle write transaction: %v", call, err)
		}
		r.metStop(ctx, n, call, cause, lost, own, err)
	}
	if call != "commit" {
		rollback(satIdle, own)
	}
}

// metStop checks the error err of the given call of an idle write transaction of n, which was open
// when the instance stopped for cause before the call, if cause is not nil, as [run.endsWithStop]
// does, and counts the call in the trace: by whether the stop came from the idler's own read, own,
// and whether the instance had ended the transaction for the lease, lost.
func (r *run) metStop(ctx context.Context, n *node, call string, cause error, lost, own bool, err error) {
	if cause == nil {
		return
	}
	var how string
	if own {
		how = " of its read"
	}
	if lost {
		how += " after its end for the lease"
	}
	r.c.world.Trace(ctx, "the idle write transaction of %v met the stop%v at its %v: %v", n.name, how, call, err)
	r.endsWithStop(ctx, "the "+call+" of an idle write transaction", cause, err)
}

// verifyIdle requires of the first of the live nodes whose idler left a write transaction open on
// the database that the node has now that it serves soon after the other live nodes are closed,
// while that transaction is still open: if the node lost its lease while the transaction sat idle,
// it must have ended the transaction, which holds the writer lock that taking the lease back needs.
// It then rolls back every transaction that an idler left open, and gives the nodes that it closed.
func (r *run) verifyIdle(ctx context.Context, live []*node) map[*node]bool {
	closed := map[*node]bool{}
	checked := false
	for _, n := range live {
		n.mu.Lock()
		tx, on := n.kept, n.keptOn
		n.kept, n.keptOn = nil, nil
		n.mu.Unlock()
		if tx == nil {
			continue
		}
		if on == n.current() && !checked {
			checked = true
			for _, other := range live {
				if other != n && !closed[other] {
					other.do(ctx, "closer", func(ctx context.Context) {
						r.close(ctx, other, other.current())
					})
					closed[other] = true
				}
			}
			bound := r.w.liveness()
			var err error
			n.do(ctx, "idle", func(ctx context.Context) {
				wctx, cancel := n.host.WithTimeout(ctx, bound)
				defer cancel()
				err = on.Wait(wctx)
			})
			if err != nil {
				r.o.violate(ctx, r.c.world, "%v, where a write transaction is open and idle, does not serve %v after the other instances were closed: %v", n.name, bound, err)
			}
		}
		lost := tx.Lost() != nil
		n.do(ctx, "rollback", func(ctx context.Context) {
			cause := on.Err()
			err := tx.Rollback(ctx)
			if err != nil && !expected(err) {
				r.o.violate(ctx, r.c.world, "the rollback of the write transaction that was left open: %v", err)
			}
			r.endsWithStop(ctx, "the rollback of the write transaction that was left open", cause, err)
		})
		if lost {
			r.o.endedTxs.Add(1)
			r.o.keptEnded.Add(1)
		}
	}
	return closed
}

// moveClocks of inst by a few faults that the seed picks from those of w, at times that the seed
// picks, or by none. An instance either has its monotonic clock stopped, and its wall clock moved only
// forward, or has its wall clock moved in any direction: see [clockFaults].
func (w workload) moveClocks(ctx context.Context, h tracer, inst *sim.Instance) {
	var monotonicKinds, wallKinds []clockFaults
	if w.clocks&stopMonotonic != 0 {
		monotonicKinds = append(monotonicKinds, stopMonotonic)
		if w.clocks&wallForward != 0 {
			monotonicKinds = append(monotonicKinds, wallForward)
		}
	}
	for _, kind := range []clockFaults{wallForward, wallBackward, stopWall, correctWall} {
		if w.clocks&kind != 0 {
			wallKinds = append(wallKinds, kind)
		}
	}
	if intn(h, 100) >= w.faulty {
		return
	}
	kinds := wallKinds
	if len(monotonicKinds) > 0 && (len(wallKinds) == 0 || intn(h, 2) == 0) {
		kinds = monotonicKinds
	}
	if len(kinds) == 0 {
		return
	}

	for range 1 + intn(h, 4) {
		if err := h.Sleep(ctx, time.Duration(intn(h, 60_000))*time.Millisecond); err != nil {
			return
		}
		// A small move is under two seconds, and a large one up to two hours.
		by := time.Duration(intn(h, 2000)) * time.Millisecond
		if intn(h, 2) == 0 {
			by = time.Duration(intn(h, 7200)) * time.Second
		}
		// A monotonic clock stands still for 20 to 80 seconds, and a wall clock for up to five minutes.
		span := time.Duration(20_000+intn(h, 60_000)) * time.Millisecond
		wallSpan := time.Duration(20_000+intn(h, 280_000)) * time.Millisecond
		drawn := kinds[intn(h, len(kinds))]
		kind := drawn
		if w.unmoved {
			kind = 0
		}
		switch kind {
		case stopMonotonic:
			inst.StopMonotonic()
			_ = h.Sleep(ctx, span)
			inst.StartMonotonic()
		case wallForward:
			inst.ShiftWall(by)
		case wallBackward:
			inst.ShiftWall(-by)
		case stopWall:
			inst.StopWall()
			_ = h.Sleep(ctx, wallSpan)
			inst.StartWall()
		case correctWall:
			forward := 2 * slices.Max(w.durations)
			inst.ShiftWall(forward)
			_ = h.Sleep(ctx, time.Duration(1_000+intn(h, 5_000))*time.Millisecond)
			inst.ShiftWall(-forward)
		default:
			// The control sleeps as the faults that stop a clock do, so that a seed draws the same
			// numbers at the same times.
			switch drawn {
			case stopMonotonic:
				_ = h.Sleep(ctx, span)
			case stopWall:
				_ = h.Sleep(ctx, wallSpan)
			case correctWall:
				_ = h.Sleep(ctx, time.Duration(1_000+intn(h, 5_000))*time.Millisecond)
			}
		}
	}
}

// copyCache at from to to, with its write-ahead log, as files that a crashed process left behind.
// The shared-memory index is not copied: the first connection to a cache that no other connection
// has open rebuilds it from the log, whether its file is there or not, and that recovery is what the
// copy is for.
func copyCache(from, to string, suffixes ...string) error {
	if len(suffixes) == 0 {
		suffixes = []string{"", "-wal"}
	}
	for _, suffix := range suffixes {
		src, err := os.Open(from + suffix)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		dst, err := os.Create(to + suffix)
		if err != nil {
			_ = src.Close()
			return err
		}
		_, err = io.Copy(dst, src)
		_ = src.Close()
		if err := errors.Join(err, dst.Close()); err != nil {
			return err
		}
	}
	return nil
}

// removeCache at path, with the files that SQLite keeps beside it.
func removeCache(path string) error {
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(path + suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// walFrames is the number of frames in the write-ahead log of the cache at path, from the size of
// the log and the page size in its header, and zero if it has none. Frames after the last commit
// of the log, and those of transactions that are checkpointed already, count too.
func walFrames(path string) (int64, error) {
	data, err := os.ReadFile(path + "-wal")
	if errors.Is(err, os.ErrNotExist) || (err == nil && len(data) < 32) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	// The header of the log is 32 bytes, with the page size at offset 8, and each frame is a header
	// of 24 bytes and a page (https://sqlite.org/fileformat2.html#walformat).
	page := int64(binary.BigEndian.Uint32(data[8:12]))
	return (int64(len(data)) - 32) / (24 + page), nil
}

// fileOnly is the position that the file of the cache at path records, read from a copy of the
// file without its write-ahead log, which is removed again. It fails for a file that does not hold
// the table of the position yet.
func fileOnly(path string) (_ format.Name, err error) {
	copied := path + "-file"
	defer func() {
		for _, suffix := range []string{"", "-wal", "-shm"} {
			if removeErr := os.Remove(copied + suffix); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				err = errors.Join(err, removeErr)
			}
		}
	}()
	if err := copyCache(path, copied, ""); err != nil {
		return format.Name{}, err
	}
	position, _, err := cacheDump(copied)
	return position, err
}

// verify the log against the attempts of the callers and the reads, the caches against the log, a
// replay of the whole log into an empty cache, the history of the store, and the lease.
func (r *run) verify(ctx context.Context, live, crashed []*node) {
	o, h, m := r.o, r.c.world, r.model
	if err := m.sync(); err != nil {
		o.violate(ctx, h, "the log: %v", err)
		return
	}

	o.mu.Lock()
	attempts := slices.Clone(o.attempts)
	reads := slices.Clone(o.seen)
	o.mu.Unlock()
	for _, a := range attempts {
		commit, object, found := m.of(a.id)
		switch {
		case a.state == pending:
			o.cutCommits.Add(1)
		case a.state == failed && found:
			o.violate(ctx, h, "the log has commit %v of transaction %v, whose commit failed", commit, a.id)
		case a.state == acknowledged && !found && len(a.effect) > 0:
			o.violate(ctx, h, "the commit of transaction %v was acknowledged, and the log does not have it", a.id)
		}
		if !found {
			continue
		}
		// Whatever the caller was told, a transaction that is in the log is there as it was made.
		var lines []string
		for _, line := range object.lines {
			if !strings.HasPrefix(line, "note ") {
				lines = append(lines, line)
			}
		}
		_, after, _ := m.at(object.name)
		switch {
		case len(a.effect) == 0:
			o.violate(ctx, h, "the log has commit %v of transaction %v, which changed nothing", commit, a.id)
		case object.parent != a.parent:
			o.violate(ctx, h, "the log has commit %v of transaction %v on top of %v, and the transaction began at %v", commit, a.id, object.parent, a.parent)
		case !slices.Equal(lines, a.effect):
			o.violate(ctx, h, "the log has commit %v of transaction %v with the changes %q, and the caller made changes with the net effect %q", commit, a.id, lines, a.effect)
		case after.text() != a.after:
			o.violate(ctx, h, "the log has after commit %v of transaction %v the state %q, and the caller made %q", commit, a.id, after.text(), a.after)
		}
		if a.state != unknownState {
			continue
		}
		// The instance served nothing while it did not know, and no other instance served a state
		// without the commit once the caller had its answer.
		for _, read := range reads {
			if read.started > a.returned && read.commit < commit {
				o.violate(ctx, h, "a read missed commit %v of transaction %v, whose commit had returned with an unknown outcome before it started: it saw commit %v", commit, a.id, read.commit)
				break
			}
		}
	}

	// The cache of every instance holds what the log says up to its position.
	for _, n := range slices.Concat(live, crashed) {
		position, state, err := cacheDump(n.path)
		if err != nil {
			o.violate(ctx, h, "the cache of %v: %v", n.name, err)
			continue
		}
		commit, want, ok := m.at(position)
		switch {
		case !ok:
			o.violate(ctx, h, "the cache of %v is at the position %v, which the log does not hold", n.name, position)
		case show(state) != want.text():
			o.violate(ctx, h, "the cache of %v holds at commit %v the state %q, and the log has %q", n.name, commit, show(state), want.text())
		}
	}

	r.verifyHistory(ctx)
	r.verifySnapshots(ctx)
	r.verifyLease(ctx)
	if len(r.snapshots) > 0 {
		r.verifyReplay(ctx, "opened", "the newest snapshot, and the commits after it, in an empty cache", false)
	}
	r.verifyReplay(ctx, "replay", "the replay of the whole log into an empty cache", true)

	// An instance loses its lease only to another one. With one node, a new instance starts only
	// when the one before it has crashed or was closed, and what that one sent before can no longer
	// be applied once the new one has taken the lease.
	o.mu.Lock()
	lost := o.events["lease/lost/lost"]
	o.mu.Unlock()
	if lost > 0 && r.w.instances == 1 {
		o.violate(ctx, h, "an instance lost the lease %v times, with no other instance", lost)
	}
	if lost > 0 && r.w.steady {
		o.violate(ctx, h, "an instance lost the lease %v times, with nothing in the way of a renewal", lost)
	}
	if expired := o.expiredReads.Load(); expired > 0 && r.w.steady {
		o.violate(ctx, h, "%v reads were refused because the lease had run out by a clock, with nothing in the way of a renewal", expired)
	}

}

// verifyLease checks that the lease is released when every instance is closed, unless its holder
// crashed or could not release it, or a request of the holder arrived after the holder was closed:
// a swap that takes a free lease can be applied late, because the manifest without a lease entry
// has the same version whenever the head is the same.
func (r *run) verifyLease(ctx context.Context) {
	o, h := r.o, r.c.world
	data, _, ok := r.store.Object(prefix + "/manifest.json")
	if !ok {
		return
	}
	man, err := format.ParseManifest(data)
	if err != nil {
		o.violate(ctx, h, "the manifest: %v", err)
		return
	}
	if man.Lease != nil && !r.holders[man.Lease.Holder] {
		history := r.store.History()
		last := history[len(history)-1]
		for _, write := range history {
			if write.Key == prefix+"/manifest.json" {
				last = write
			}
		}
		if closed, ok := r.closedAt[man.Lease.Holder]; !ok || last.Time <= closed {
			o.violate(ctx, h, "the lease is still held by %v after every instance was closed", man.Lease.Holder)
		}
	}
}

// verifyReplay opens a new instance with the given name and an empty cache, which must come to the state that
// the model has, from the snapshot that the manifest names and the commits after it, or with whole from the log
// alone. what says which in a violation.
func (r *run) verifyReplay(ctx context.Context, name, what string, whole bool) {
	o, c, m := r.o, r.c, r.model
	n := &node{name: name, host: c.instance(name), path: filepath.Join(c.dir, name+".db"), options: r.w.options.Unplanted()}
	if r.w.indexed {
		// In this workload the replay itself is under test.
		n.options = r.w.options
	}
	n.options.SnapshotCommits = 0
	var sender simstore.Sender
	if inst, ok := n.host.(*sim.Instance); ok {
		sender = inst
	}
	n.client = r.store.Client(n.name, sender)
	if whole {
		n.client = coretest.LogAlone(n.client, prefix)
	}
	n.watched = &watchedStore{Store: n.client, h: n.host, calm: &r.calm}
	n.options.Lease = r.w.durations[0]
	n.spools = failSpools(&n.options)
	n.do(ctx, name, func(ctx context.Context) {
		d, err := r.open(ctx, n)
		if err != nil {
			o.violate(ctx, c.world, "open for %v: %v", what, err)
			return
		}
		wctx, cancel := n.host.WithTimeout(ctx, r.w.liveness())
		err = d.Wait(wctx)
		cancel()
		if err != nil {
			o.violate(ctx, c.world, "%v: %v %v", what, err, d.Err())
		} else {
			reader := &caller{}
			rd, err := reader.reader(ctx, r, d)
			var tx *core.ReadTx
			if err == nil {
				tx, err = rd.Read(ctx)
			}
			if err != nil {
				o.violate(ctx, c.world, "read after %v: %v", what, err)
			} else {
				state, err := dump(ctx, tx)
				_ = tx.Close(ctx)
				commit, want, ok := m.at(tx.Position())
				if err != nil || !ok || commit != m.head() || show(state) != want.text() {
					o.violate(ctx, c.world, "%v gave at commit %v of %v the state %q, and the log has %q: %v", what, commit, m.head(), show(state), want.text(), err)
				}
			}
			reader.close(ctx, r)
		}
		r.close(ctx, n, d)
	})
	// The two must not go the same way, or they would say the same whatever a snapshot holds.
	source := "log"
	if !whole {
		source = "snapshot"
	}
	n.mu.Lock()
	if len(n.sources) > 0 && n.sources[0] != source || slices.Contains(n.sources[min(1, len(n.sources)):], "snapshot") {
		o.violate(ctx, c.world, "%v started from %v, and not from the %v", what, n.sources, source)
	}
	n.mu.Unlock()
	position, state, err := cacheDump(n.path)
	commit, want, ok := m.at(position)
	if err != nil || !ok || commit != m.head() || show(state) != want.text() {
		o.violate(ctx, c.world, "the cache of %v holds at commit %v of %v the state %q, and the log has %q: %v", what, commit, m.head(), show(state), want.text(), err)
	}
}

// verifyHistory checks the writes of the manifest that the store applied, in their order, against
// the rules of the manifest:
//
//   - Only its first write creates it.
//   - A write with a lease entry is sent by the instance that the entry names, and a write without
//     one by the instance that the entry before it named: a holder releases only its own lease.
//   - The head changes only to a commit object whose parent is the head before, in a write of the
//     holder: the log never forks and never loses a commit.
//   - Every write changes the version of the manifest, and no version that a write with a lease
//     entry gave ever comes back.
//   - A write that takes the lease from another holder's entry is applied no earlier than that
//     holder's duration and the margin after the write before it. The clock of the store is the true
//     time of the run, and an instance that waits to take the lease waits no shorter in true time
//     than by its own clock, because the workload never makes a monotonic clock run fast.
//   - The snapshot changes only in a renewal by the holder, which moves neither the head nor the lease, to one
//     whose head and parts are all in the store by then, that [decodedState] can read, and that is of a
//     commit of the log at or before the head, and after that of the snapshot before.
func (r *run) verifyHistory(ctx context.Context) {
	o, h := r.o, r.c.world
	objects := coretest.SnapshotObjects{}
	var snapshotOf int
	var before *format.Manifest
	var beforeAt time.Duration
	var beforeVersion store.Version
	versions := map[store.Version]bool{}
	for i, write := range r.store.History() {
		if strings.HasPrefix(write.Key, prefix+"/snapshots/") {
			objects[format.Name(sha256.Sum256(write.Content))] = write.Content
			continue
		}
		if write.Key != prefix+"/manifest.json" {
			continue
		}
		man, err := format.ParseManifest(write.Content)
		if err != nil {
			o.violate(ctx, h, "write %v of the store is a manifest that cannot be read: %v", i+1, err)
			return
		}
		if write.Create != (before == nil) {
			o.violate(ctx, h, "write %v of the store creates the manifest: %v, and it is the first: %v", i+1, write.Create, before == nil)
		}
		head := format.EmptyLog
		if before != nil {
			head = before.Head
		}
		switch {
		case man.Lease != nil && r.nodeOf[man.Lease.Holder] != write.Client:
			o.violate(ctx, h, "write %v of the store names the holder %v, and %v sent it", i+1, man.Lease.Holder, write.Client)
		case man.Lease == nil && (before == nil || before.Lease == nil || r.nodeOf[before.Lease.Holder] != write.Client):
			o.violate(ctx, h, "write %v of the store releases a lease that %v does not hold", i+1, write.Client)
		}
		if man.Head != head {
			now, _, _ := r.model.at(man.Head)
			was, _, ok := r.model.at(head)
			if !ok || now != was+1 || man.Lease == nil {
				o.violate(ctx, h, "write %v of the store moves the head from commit %v to commit %v", i+1, was, now)
			}
		}
		if write.Version == beforeVersion || versions[write.Version] {
			o.violate(ctx, h, "write %v of the store gives the manifest a version that it had before", i+1)
		}
		if man.Lease != nil {
			versions[write.Version] = true
		}
		var named format.Name
		if before != nil {
			named = before.Snapshot
		}
		if man.Snapshot != named {
			if man.Head != head || man.Lease == nil || before == nil || before.Lease == nil || before.Lease.Holder != man.Lease.Holder {
				o.violate(ctx, h, "write %v of the store names another snapshot and is no renewal", i+1)
			}
			s, state, err := decodedState(objects, man.Snapshot)
			if err != nil {
				o.violate(ctx, h, "write %v of the store names a snapshot that is not whole: %v", i+1, err)
				return
			}
			of, _, ok := r.model.at(s.Commit)
			at, _, _ := r.model.at(man.Head)
			switch {
			case !ok || of > at:
				o.violate(ctx, h, "write %v of the store names a snapshot of the commit %v, which is not in the log up to commit %v", i+1, s.Commit, at)
			case of <= snapshotOf:
				o.violate(ctx, h, "write %v of the store names a snapshot of commit %v over one of commit %v", i+1, of, snapshotOf)
			}
			snapshotOf = of
			r.snapshots = append(r.snapshots, namedSnapshot{name: man.Snapshot, head: s, state: state})
		}
		if before != nil && before.Lease != nil && man.Lease != nil && before.Lease.Holder != man.Lease.Holder {
			if stood, need := write.Time-beforeAt, before.Lease.Duration+core.Margin(before.Lease.Duration); stood < need {
				o.violate(ctx, h, "write %v of the store takes the lease of a holder whose manifest stood still for %v, and the holder's duration and the margin are %v", i+1, stood, need)
			}
		}
		before, beforeAt, beforeVersion = &man, write.Time, write.Version
	}
}

// verifySnapshots compares every snapshot that a manifest ever named with the log up to its commit: what the
// decoder reads in it with the state of the model, its counts with the commit objects, and its name with that
// of the snapshot of a cache into which that part of the log is replayed, which has the same bytes only if
// every object of the two has.
func (r *run) verifySnapshots(ctx context.Context) {
	if len(r.snapshots) == 0 {
		return
	}
	o, h := r.o, r.c.world
	left := map[format.Name]namedSnapshot{}
	for _, s := range r.snapshots {
		left[s.head.Commit] = s
	}
	cache, err := core.OpenScratch(h, filepath.Join(r.c.dir, "snapshots.db"), r.w.options.Unplanted())
	if err != nil {
		o.violate(ctx, h, "open a cache for the snapshots: %v", err)
		return
	}
	defer func() { _ = cache.Close() }()
	var logBytes uint64
	for i, commit := range r.model.commits() {
		if len(left) == 0 {
			return
		}
		data, _, _ := r.store.Object(commitKey(prefix, commit))
		logBytes += uint64(len(data))
		if err := cache.Replay(ctx, commit, bytes.NewReader(data)); err != nil {
			o.violate(ctx, h, "the replay of commit %v for the snapshots: %v", i+1, err)
			return
		}
		s, ok := left[commit]
		if !ok {
			continue
		}
		delete(left, commit)
		if _, want, _ := r.model.at(commit); s.state.text() != want.text() {
			o.violate(ctx, h, "the snapshot %v of commit %v does not hold what the log does, but %q, and the log %q", s.name, i+1, s.state.text(), want.text())
		}
		if s.head.Commits != uint64(i+1) || s.head.LogBytes != logBytes {
			o.violate(ctx, h, "the snapshot %v of commit %v says that the log has %v commits of %v bytes, and it has %v bytes", s.name, i+1, s.head.Commits, s.head.LogBytes, logBytes)
		}
		if name, _, err := cache.Snapshot(ctx); err != nil || name != s.name {
			o.violate(ctx, h, "a replay of the log up to commit %v gives the snapshot %v, and the manifest named %v: %v", i+1, name, s.name, err)
		}
	}
	for commit := range left {
		o.violate(ctx, h, "a manifest named a snapshot of the commit %v, which the log does not hold", commit)
	}
}

// verifyLandings of the writes that the store held back. A swap of the manifest that lands after
// the lease changed hands since it was sent may be applied only if it is a take of a free lease: the
// version of every manifest with a lease entry is new, so a swap from one is refused once another
// holder has written. It also counts into the outcome, for manifest swaps and for creates of commit
// objects, how many were applied and how many refused, and how many landed after the lease had
// changed hands since they were sent, after another node had taken it once and twice, and after
// another node had committed. A node is a client of the store: an instance that is closed and opened
// again is a new holder on the same node, and one that restarts after a crash is a new node. The
// store's history tells, so it needs every request to have arrived.
func (r *run) verifyLandings(ctx context.Context) {
	type change struct {
		at      time.Duration
		client  string
		request int
		// holder of the lease after the write, or empty for a release.
		holder string
		// commit is set when the write moved the head of the log, and free when the manifest before
		// it had no lease entry.
		commit, free bool
	}
	var changes []change
	head := format.EmptyLog
	free := true
	for _, write := range r.store.History() {
		if write.Key != prefix+"/manifest.json" {
			continue
		}
		man, err := format.ParseManifest(write.Content)
		if err != nil {
			// verifyHistory reports it.
			return
		}
		holder := ""
		if man.Lease != nil {
			holder = man.Lease.Holder
		}
		changes = append(changes, change{at: write.Time, client: write.Client, request: write.Request, holder: holder, commit: man.Head != head, free: free})
		head, free = man.Head, holder == ""
	}

	var violations []string
	defer func() {
		for _, v := range violations {
			r.o.violate(ctx, r.c.world, "%v", v)
		}
	}()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.o.mu.Lock()
	defer r.o.mu.Unlock()
	for _, l := range r.store.Landings() {
		kind := "manifest swaps"
		if l.Create {
			if !strings.Contains(l.Key, "/commits/") {
				// A create of the manifest, which takes the lease of a new database.
				continue
			}
			kind = "commit objects"
		}
		if l.Applied {
			r.o.landings[kind+" applied"]++
		} else {
			r.o.landings[kind+" refused"]++
		}
		// The holder when the write was sent, and the changes of holder and the commits of other
		// instances after it, up to the landing. A release is no change of holder.
		var holder string
		var handovers, takeovers, commits int
		for _, c := range changes {
			switch {
			case c.at <= l.Sent:
				if c.holder != "" {
					holder = c.holder
				}
				continue
			case c.at >= l.Landed:
				continue
			}
			if c.holder != "" && c.holder != holder {
				handovers++
				if r.nodeOf[c.holder] != l.Client {
					takeovers++
				}
				holder = c.holder
			}
			if c.commit && c.client != l.Client {
				commits++
			}
		}
		if handovers >= 1 {
			r.o.landings[kind+" after a change of holder"]++
		}
		if handovers >= 1 && l.Applied && !l.Create {
			r.o.landings[kind+" applied after a change of holder"]++
			i := slices.IndexFunc(changes, func(c change) bool { return c.request == l.Request })
			if i < 0 || !changes[i].free {
				violations = append(violations, fmt.Sprintf("request %v of %v, a swap of the manifest that was sent at %v, was applied at %v, after the lease changed hands, and not as a take of a free lease", l.Request, l.Client, l.Sent, l.Landed))
			}
		}
		if takeovers >= 1 {
			r.o.landings[kind+" after another node took the lease"]++
		}
		if takeovers >= 2 {
			r.o.landings[kind+" after other nodes took the lease twice"]++
		}
		if commits > 0 {
			r.o.landings[kind+" after a commit of another node"]++
		}
		if l.Landed-l.Sent > r.w.faults.LateBy+2*r.w.faults.SlowBy {
			r.o.landings[kind+" later than LateBy allows"]++
		}
	}
}

// simulation is one run of a workload under the scheduler.
type simulation struct {
	outcome *outcome
	// err is the scheduler's own failure, such as a deadlock or a broken rule.
	err error
	// lines of the trace.
	lines []string
	// draw is the next random number after the run, which differs if the run drew a different number
	// of them.
	draw  uint64
	steps int
}

// hash of the trace and the next random number.
func (s simulation) hash() string {
	sum := sha256.Sum256([]byte(strings.Join(s.lines, "\n") + fmt.Sprint("\n", s.draw)))
	return hex.EncodeToString(sum[:])
}

// violations of the simulation, including the scheduler's own failure.
func (s simulation) violations() []string {
	var violations []string
	if s.err != nil {
		violations = append(violations, "scheduler: "+s.err.Error())
	}
	return append(violations, s.outcome.violations...)
}

// panicked reports whether a task of the simulation panicked, which its violations show with the stack.
func (s simulation) panicked() bool {
	var p *sim.PanicError
	return errors.As(s.err, &p)
}

// count of the lines of the trace that contain substring.
func (s simulation) count(substring string) int {
	var n int
	for _, line := range s.lines {
		if strings.Contains(line, substring) {
			n++
		}
	}
	return n
}

// simulate the workload w under the scheduler with seed, in a bubble and a temporary directory of its
// own.
func simulate(t *testing.T, seed uint64, w workload) simulation {
	t.Helper()
	// What a transaction holds in memory depends on the seed, and changes nothing that the checks see.
	w.options = coretest.SpoolMemoryOf(w.options, seed)
	s := simulation{outcome: newOutcome()}
	synctest.Test(t, func(t *testing.T) {
		scheduler := sim.New(seed, sim.Options{Jitter: 50 * time.Millisecond, Buggify: sim.Buggify{On: w.buggify}, MaxSteps: 5_000_000})
		c := cluster{
			world:    scheduler,
			instance: func(name string) tracer { return scheduler.NewInstance(name) },
			dir:      t.TempDir(),
		}
		s.err = scheduler.Run(func(ctx context.Context) {
			w.run(ctx, c, s.outcome)
		})
		s.lines, s.draw, s.steps = scheduler.Lines(), scheduler.Uint64(), scheduler.Steps()
		// The operating system would have closed the files of a crashed process.
		for _, d := range s.outcome.crashed {
			d.CloseCache()
		}
		s.outcome.checkClosed(t, c.dir)
		s.outcome.closeVFSes()
	})
	return s
}

// free runs the workload w with the scheduler off, in a bubble of its own for the fake clock. Every
// instance shares the one host, and the workload moves no clocks and crashes nothing.
func free(t *testing.T, w workload) *outcome {
	t.Helper()
	o := newOutcome()
	synctest.Test(t, func(t *testing.T) {
		r := sim.NewFree(sim.Buggify{On: w.buggify})
		c := cluster{
			world:    r,
			instance: func(string) tracer { return r },
			dir:      t.TempDir(),
		}
		is.NotError(t, r.Run(func(ctx context.Context) {
			w.run(ctx, c, o)
		}))
		o.checkClosed(t, c.dir)
		o.closeVFSes()
	})
	return o
}

// seeds to run for the workload w, from 0. The number is n unless the environment variable
// S4QL_SIM_SEEDS sets another, of 1 or more.
func seeds(t *testing.T, n int) uint64 {
	t.Helper()
	if v := os.Getenv("S4QL_SIM_SEEDS"); v != "" {
		var err error
		n, err = strconv.Atoi(v)
		is.NotError(t, err)
		// A run of no seeds would pass, and check nothing.
		if n < 1 {
			t.Fatalf("S4QL_SIM_SEEDS is %v, and must be 1 or more", n)
		}
	}
	return uint64(n)
}

// firstDifference between two traces, for a failure message.
func firstDifference(a, b []string) string {
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			return fmt.Sprintf("line %v:\n  first:  %v\n  second: %v", i, a[i], b[i])
		}
	}
	return fmt.Sprintf("one trace has %v lines and the other %v", len(a), len(b))
}
