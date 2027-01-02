package core

import (
	"context"
	"os"
	"time"

	"maragu.dev/s4ql/internal/s4qlpb"
	"maragu.dev/s4ql/internal/sqlite"
)

// MaxScanValues is maxScanValues.
const MaxScanValues = maxScanValues

// Plant the bug with the given name in o, which is a field of [bugs]. It panics for a name that is
// none.
func (o *Options) Plant(name string) {
	set, ok := plantable[name]
	if !ok {
		panic("core: no planted bug is named " + name)
	}
	set(&o.bugs)
}

// AddChildren is [KeySet.addChildren].
func (k *KeySet) AddChildren(ctx context.Context, positions []int, of []*s4qlpb.Value) error {
	return k.addChildren(ctx, positions, of)
}

// ChildPlan appends SQLite's plan of the read by which [Tx.Children] finds each child of the reference r to
// plan.
func (tx *Tx) ChildPlan(r Reference, plan *[]string) error {
	t, err := tx.table(context.Background(), "plan", r.Child)
	if err != nil {
		return err
	}
	q := tx.c.text().add("explain query plan ")
	t.childSQL(q, r.Columns, !t.led(r.Columns))
	return tx.c.queryText(q, func(s *sqlite.Stmt) error {
		*plan = append(*plan, s.ColumnText(3))
		return nil
	})
}

// plantable bugs, by the names of the fields of [bugs].
var plantable = map[string]func(b *bugs){
	"renewOutsideLock":      func(b *bugs) { b.renewOutsideLock = true },
	"cacheFirst":            func(b *bugs) { b.cacheFirst = true },
	"wallOnly":              func(b *bugs) { b.wallOnly = true },
	"monotonicOnly":         func(b *bugs) { b.monotonicOnly = true },
	"takeoverAfterRelease":  func(b *bugs) { b.takeoverAfterRelease = true },
	"keepSalt":              func(b *bugs) { b.keepSalt = true },
	"ownDuration":           func(b *bugs) { b.ownDuration = true },
	"lateVersion":           func(b *bugs) { b.lateVersion = true },
	"leaseFromAnswer":       func(b *bugs) { b.leaseFromAnswer = true },
	"ignoreCacheError":      func(b *bugs) { b.ignoreCacheError = true },
	"ignoreCheckpointError": func(b *bugs) { b.ignoreCheckpointError = true },
	"ackUnknown":            func(b *bugs) { b.ackUnknown = true },
	"settleByRead":          func(b *bugs) { b.settleByRead = true },
	"serveUnknown":          func(b *bugs) { b.serveUnknown = true },
	"lostMeansFailed":       func(b *bugs) { b.lostMeansFailed = true },
	"loadThenAll":           func(b *bugs) { b.loadThenAll = true },
	"loadPartTwice":         func(b *bugs) { b.loadPartTwice = true },
	"fallbackFromCommit":    func(b *bugs) { b.fallbackFromCommit = true },
	"namedEarly":            func(b *bugs) { b.namedEarly = true },
	"namedOverOther":        func(b *bugs) { b.namedOverOther = true },
	"snapshotKept":          func(b *bugs) { b.snapshotKept = true },
	"snapshotUnpinned":      func(b *bugs) { b.snapshotUnpinned = true },
	"ignoreRollbackOpen":    func(b *bugs) { b.ignoreRollbackOpen = true },
	"replayCommitsEarly":    func(b *bugs) { b.replayCommitsEarly = true },
	"insertForgotten":       func(b *bugs) { b.insertForgotten = true },
	"insertIgnored":         func(b *bugs) { b.insertIgnored = true },
	"keyTwice":              func(b *bugs) { b.keyTwice = true },
	"setDropped":            func(b *bugs) { b.setDropped = true },
	"setReversed":           func(b *bugs) { b.setReversed = true },
	"replayIndexKept":       func(b *bugs) { b.replayIndexKept = true },
	"heldDropped":           func(b *bugs) { b.heldDropped = true },
	"heldReversed":          func(b *bugs) { b.heldReversed = true },
	"heldStale":             func(b *bugs) { b.heldStale = true },
	"columnKept":            func(b *bugs) { b.columnKept = true },
	"keysLeft":              func(b *bugs) { b.keysLeft = true },
	"scansAlike":            func(b *bugs) { b.scansAlike = true },
	"heldShape":             func(b *bugs) { b.heldShape = true },
	"heldValues":            func(b *bugs) { b.heldValues = true },
	"schemaKept":            func(b *bugs) { b.schemaKept = true },
	"positionTrusted":       func(b *bugs) { b.positionTrusted = true },
	"numberEarly":           func(b *bugs) { b.numberEarly = true },
	"versionKept":           func(b *bugs) { b.versionKept = true },
	"errorKept":             func(b *bugs) { b.errorKept = true },
	"forgetDelete":          func(b *bugs) { b.forgetDelete = true },
	"blobCut":               func(b *bugs) { b.blobCut = true },
	"nullZero":              func(b *bugs) { b.nullZero = true },
	"addedAfterRows":        func(b *bugs) { b.addedAfterRows = true },
	"addedReversed":         func(b *bugs) { b.addedReversed = true },
	"schemaPerTable":        func(b *bugs) { b.schemaPerTable = true },
	"renameForgotten":       func(b *bugs) { b.renameForgotten = true },
	"renamesReversed":       func(b *bugs) { b.renamesReversed = true },
	"renameUndoneKept":      func(b *bugs) { b.renameUndoneKept = true },
	"renamedEntryKept":      func(b *bugs) { b.renamedEntryKept = true },
	"renameLegacy":          func(b *bugs) { b.renameLegacy = true },
	"parentKept":            func(b *bugs) { b.parentKept = true },
	"renamedTwice":          func(b *bugs) { b.renamedTwice = true },
	"addedNull":             func(b *bugs) { b.addedNull = true },
	"addedRecomputed":       func(b *bugs) { b.addedRecomputed = true },
	"emptiedTakes":          func(b *bugs) { b.emptiedTakes = true },
	"dropKept":              func(b *bugs) { b.dropKept = true },
	"dropForgotten":         func(b *bugs) { b.dropForgotten = true },
	"dropNeighbour":         func(b *bugs) { b.dropNeighbour = true },
	"dropAfterRows":         func(b *bugs) { b.dropAfterRows = true },
	"dropActionsStale":      func(b *bugs) { b.dropActionsStale = true },
	"dropDefaultLost":       func(b *bugs) { b.dropDefaultLost = true },
	"dropIndexStale":        func(b *bugs) { b.dropIndexStale = true },
	"dropNotRolledBack":     func(b *bugs) { b.dropNotRolledBack = true },
	"dropsReversed":         func(b *bugs) { b.dropsReversed = true },
	"skipUnreadable":        func(b *bugs) { b.skipUnreadable = true },
	"spoolCut":              func(b *bugs) { b.spoolCut = true },
	"spoolSkipped":          func(b *bugs) { b.spoolSkipped = true },
	"spoolTrusted":          func(b *bugs) { b.spoolTrusted = true },
	"spoolReadEnds":         func(b *bugs) { b.spoolReadEnds = true },
	"spoolFailureHidden":    func(b *bugs) { b.spoolFailureHidden = true },
	"boundIgnored":          func(b *bugs) { b.boundIgnored = true },
	"brokenKept":            func(b *bugs) { b.brokenKept = true },
	"spoolLeaked":           func(b *bugs) { b.spoolLeaked = true },
	"walkUnchecked":         func(b *bugs) { b.walkUnchecked = true },
	"walkKept":              func(b *bugs) { b.walkKept = true },
	"resendTake":            func(b *bugs) { b.resendTake = true },
	"renewWaitsForWriter":   func(b *bugs) { b.renewWaitsForWriter = true },
	"walkWithoutRenewal":    func(b *bugs) { b.walkWithoutRenewal = true },
	"lostWhileCaughtUp":     func(b *bugs) { b.lostWhileCaughtUp = true },
	"staleHead":             func(b *bugs) { b.staleHead = true },
	"commitNeverReads":      func(b *bugs) { b.commitNeverReads = true },
	"releaseUnaware":        func(b *bugs) { b.releaseUnaware = true },
	"expiryForgotten":       func(b *bugs) { b.expiryForgotten = true },
	"rowsUntilMarked":       func(b *bugs) { b.rowsUntilMarked = true },
	"servingInTwoLooks":     func(b *bugs) { b.servingInTwoLooks = true },
	"beginStopsLate":        func(b *bugs) { b.beginStopsLate = true },
	"checkpointStopsLate":   func(b *bugs) { b.checkpointStopsLate = true },
	"keepIdleTx":            func(b *bugs) { b.keepIdleTx = true },
	"leaveInTwoLooks":       func(b *bugs) { b.leaveInTwoLooks = true },
	"turnDescBound":         func(b *bugs) { b.turnDescBound = true },
	"shortKey":              func(b *bugs) { b.shortKey = true },
	"fixedOnce":             func(b *bugs) { b.fixedOnce = true },
	"unlockedCounter":       func(b *bugs) { b.unlockedCounter = true },
	"localAsBroken":         func(b *bugs) { b.localAsBroken = true },
	"writeFailsTxOnly":      func(b *bugs) { b.writeFailsTxOnly = true },
	"fullNotLocal":          func(b *bugs) { b.fullNotLocal = true },
	"scanEndsAtError":       func(b *bugs) { b.scanEndsAtError = true },
	"noReleaseAfterStop":    func(b *bugs) { b.noReleaseAfterStop = true },
	"rollbackIgnoresStop":   func(b *bugs) { b.rollbackIgnoresStop = true },
	"commitLeaseOverStop":   func(b *bugs) { b.commitLeaseOverStop = true },
	"scanLeaseOverStop":     func(b *bugs) { b.scanLeaseOverStop = true },
	"closeHidesStop":        func(b *bugs) { b.closeHidesStop = true },
	"deletesLast":           func(b *bugs) { b.deletesLast = true },
	"swapRefused":           func(b *bugs) { b.swapRefused = true },
	"uniqueForgotten":       func(b *bugs) { b.uniqueForgotten = true },
	"keysForgotten":         func(b *bugs) { b.keysForgotten = true },
	"keysInReplay":          func(b *bugs) { b.keysInReplay = true },
	"cacheActs":             func(b *bugs) { b.cacheActs = true },
}

// Planted reports whether o has a planted bug.
func (o Options) Planted() bool {
	return o.bugs != bugs{}
}

// Unplanted is o without planted bugs.
func (o Options) Unplanted() Options {
	o.bugs = bugs{}
	return o
}

// SyncOff stops SQLite from syncing the cache to disk.
func (o *Options) SyncOff() {
	o.syncs = syncsOff
}

// SyncOn lets SQLite sync the cache to disk with synchronous = full, as it does by default, also
// where [Options.SyncOffByDefault] follows: it undoes [Options.SyncOff].
func (o *Options) SyncOn() {
	o.syncs = syncsFull
}

// SyncOffByDefault stops SQLite from syncing the cache to disk, unless [Options.SyncOn] or
// [Options.SyncOff] has said how it syncs.
func (o *Options) SyncOffByDefault() {
	if o.syncs == syncsDefault {
		o.syncs = syncsOff
	}
}

// Synchronous is SQLite's setting synchronous of the write connection: 0 for off, 2 for full. It
// requires that no call uses the instance.
func (d *DB) Synchronous() (int64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var setting int64
	err := d.w.query("pragma synchronous", func(s *sqlite.Stmt) error {
		setting = s.ColumnInt64(0)
		return nil
	})
	return setting, err
}

// ProgressPeriod sets the number of instructions of SQLite's virtual machine between two looks of
// a step of the cache at its context, on every connection of the instance, as
// [sqlite.Conn.SetProgressPeriod] says.
func (o *Options) ProgressPeriod(n int) {
	o.progressPeriod = n
}

// LoseCacheTx rolls back the transaction of the cache under the transaction, without the core
// knowing, as SQLite does for an error that it rolls the whole transaction back for.
func (tx *Tx) LoseCacheTx() error {
	return tx.c.c.Exec("rollback")
}

// LoseCacheTx is [Tx.LoseCacheTx] of the read transaction.
func (r *ReadTx) LoseCacheTx() error {
	return r.c.c.Exec("rollback")
}

// CheckpointAfter sets the number of frames in the write-ahead log from which the writer
// checkpoints the cache after a commit.
func (o *Options) CheckpointAfter(frames int) {
	o.checkpointAfter = frames
}

// SnapshotPartSize makes the instance end a part of a snapshot with the batch that takes it to n bytes.
func (o *Options) SnapshotPartSize(n int) {
	o.snapshotPart = n
}

// SnapshotLog lets the write-ahead log have as many frames while a snapshot is written, or as many as the database has
// pages if that is more.
func (o *Options) SnapshotLog(frames int) {
	o.snapshotLog = frames
}

// SnapshotDue reports whether a snapshot is due: see [snapshotDue].
func SnapshotDue(least int, commits, logBytes, size int64) bool {
	return snapshotDue(least, commits, logBytes, size)
}

// WaitSnapshot waits until the snapshot that the instance writes has ended, if it writes one, or until ctx
// is done.
func (d *DB) WaitSnapshot(ctx context.Context) error {
	d.mu.Lock()
	task := d.snapshots.task
	d.mu.Unlock()
	if task == nil {
		return nil
	}
	return task.Wait(ctx)
}

// AutoCheckpoint is SQLite's setting wal_autocheckpoint of the write connection and of the
// connection of each reader that is not closed, the write connection first. It requires that no call
// uses the instance.
func (d *DB) AutoCheckpoint() ([]int64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var settings []int64
	for _, c := range append([]*conn{d.w}, d.readers...) {
		err := c.query("pragma wal_autocheckpoint", func(s *sqlite.Stmt) error {
			settings = append(settings, s.ColumnInt64(0))
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return settings, nil
}

// ErrCacheMoved is the error of a catch-up that finds the cache at another position than it read.
var ErrCacheMoved = errCacheMoved

// ErrTxEnded is the local failure of a transaction whose connection has left the transaction of
// the cache, as [errTxEnded] says.
var ErrTxEnded = errTxEnded

// ErrRollbackOpen is the error of a rollback that left the transaction open.
var ErrRollbackOpen = errRollbackOpen

// SpoolMemory is the number of bytes that a spool of a transaction holds before it has a file.
const SpoolMemory = spoolMemory

// Spool of a transaction, as [DB.NewSpool] makes it.
type Spool = spool

// NewSpool of the kind, "commit" or "annotations".
func (d *DB) NewSpool(kind string) (*Spool, error) { return d.newSpool(kind) }

// Rewind the spool to its start.
func (s *spool) Rewind() error { return s.rewind() }

// Size of what was written.
func (s *spool) Size() int64 { return s.size }

// HasFile reports whether the spool has gone to a file.
func (s *spool) HasFile() bool { return s.f != nil }

// Close the spool.
func (s *spool) Close() { s.close() }

// BusyPositions makes every n-th read of the position by a read connection fail as for a cache that is locked.
func (o *Options) BusyPositions(n int) {
	o.local.busyPositions = n
}

// SpoolFile is the file of a spool, which [Options.WrapSpools] wraps.
type SpoolFile = spoolFile

// WrapSpools makes the instance wrap each of its spool files, of the kind "commit", "annotations",
// "walk", or "snapshot", with wrap when it creates the file.
func (o *Options) WrapSpools(wrap func(kind string, f *os.File) SpoolFile) {
	o.local.spool = &wrap
}

// FailWriterRollback makes SQLite fail to prepare the rollback of the current write transaction.
// The caller must hold the writer, as during [Options.WrapReplayRollbacks].
func (d *DB) FailWriterRollback() {
	d.w.rollbackSQL = "rollback to"
}

// FailRollback makes SQLite fail to prepare the next rollback of the reader.
func (rd *Reader) FailRollback() {
	rd.c.rollbackSQL = "rollback to"
}

// FailRollback makes SQLite fail to prepare the rollback that ends the read transaction.
func (r *ReadTx) FailRollback() {
	r.c.rollbackSQL = "rollback to"
}

// FailReaderRollbacks makes SQLite fail to prepare the next rollback of every reader that is open, such as the one
// of a snapshot. No other goroutine may use a reader meanwhile.
func (d *DB) FailReaderRollbacks() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, c := range d.readers {
		c.rollbackSQL = "rollback to"
	}
}

// ForgetPages makes the write connection keep hardly a page of the cache in memory, so that it reads the files again
// where it otherwise would not. It requires that no call uses the instance.
func (d *DB) ForgetPages() error {
	return d.w.c.Exec("pragma main.cache_size = 1")
}

// WrapReplayRollbacks makes the instance roll back the transaction of the cache of each replay that
// fails through wrap, which is given the context of the catch-up, the instance, and the rollback,
// and calls the rollback once.
func (o *Options) WrapReplayRollbacks(wrap func(ctx context.Context, d *DB, rollback func() error)) {
	o.hooks.replayRollback = &wrap
}

// ID under which the instance holds the lease.
func (d *DB) ID() string {
	return d.id
}

// WaitLeaseTask waits until the lease task of the instance has ended, which it does after a stop,
// once it has tried to release the lease, or until ctx is done. Only a task of the instance's host
// may wait through it.
func (d *DB) WaitLeaseTask(ctx context.Context) error {
	return d.leaseTask.Wait(ctx)
}

// Holder reports whether the instance takes itself for the holder of the lease.
func (d *DB) Holder() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.holder
}

// Readers is the number of read connections that the instance keeps track of: those of the readers
// that are not closed.
func (d *DB) Readers() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.readers)
}

// SchemaReads is the number of statements with which the connection of the transaction has read
// tables and their indexes from the schema of the cache so far, in this transaction and in those
// before it: two for a table, and one more for its indexes and one for each of them.
func (tx *Tx) SchemaReads() int {
	return tx.c.schemaReads
}

// Prepared is the number of statements that the connection of the transaction has prepared so far, in this
// transaction and in those before it.
func (tx *Tx) Prepared() int {
	return tx.c.prepared
}

// KeyTables is the number of temporary tables of keys that the connection of the transaction has made.
func (tx *Tx) KeyTables() int {
	return tx.c.keyTables
}

// MaxFreeKeys is the most temporary tables of keys that a connection keeps.
const MaxFreeKeys = maxFreeKeys

// Prepared is [Tx.Prepared] of the connection of the read transaction.
func (r *ReadTx) Prepared() int {
	return r.c.prepared
}

// SchemaReads is [Tx.SchemaReads] of the connection of the read transaction.
func (r *ReadTx) SchemaReads() int {
	return r.c.schemaReads
}

// PauseUnlessChanged pauses as the lease task does, for the duration, with the count of changes of
// the state as it was before the last change if stale, and as it is now otherwise.
func (d *DB) PauseUnlessChanged(ctx context.Context, duration time.Duration, stale bool) error {
	d.mu.Lock()
	changes := d.changes
	d.mu.Unlock()
	if stale {
		changes--
	}
	return d.pause(ctx, duration, changes)
}

// Margin of the wait for a lease of the given duration.
func Margin(duration time.Duration) time.Duration {
	return margin(duration)
}

// WatchWait is how long an instance that has watched the manifest for elapsed waits for a holder's
// lease of the given duration, at most watch, or zero once it may take the lease.
func WatchWait(duration, elapsed, watch time.Duration) time.Duration {
	return watchWait(duration, elapsed, watch)
}

// Quote an identifier.
func Quote(name string) string {
	return quote(name)
}

// Bind args to the parameters of s.
func Bind(s *sqlite.Stmt, args ...any) error {
	return bind(s, args...)
}

// Classify an error from the cache: "local", "busy", or "other".
func Classify(err error) string {
	switch classify(err) {
	case kindLocal:
		return "local"
	case kindBusy:
		return "busy"
	}
	return "other"
}

// The names of the attributes and events, for the tests of the telemetry.
const (
	EventCommit     = eventCommit
	EventLease      = eventLease
	EventCatchUp    = eventCatchUp
	EventRefusal    = eventRefusal
	EventUnknown    = eventUnknown
	EventBusy       = eventBusy
	EventStop       = eventStop
	EventTxEnded    = eventTxEnded
	EventCheckpoint = eventCheckpoint
	EventSnapshot   = eventSnapshot
	EventUnusable   = eventSnapshotUnusable

	AttrOutcome         = attrOutcome
	AttrTransition      = attrTransition
	AttrPrefix          = attrPrefix
	AttrInstance        = attrInstance
	AttrOperation       = attrOperation
	AttrReason          = attrReason
	AttrCommit          = attrCommit
	AttrBytes           = attrBytes
	AttrUnknownKind     = attrUnknownKind
	AttrParent          = attrParent
	AttrTxWaited        = attrTxWaited
	AttrCheckpointLog   = attrCheckpointLog
	AttrCheckpointMoved = attrCheckpointMoved

	SpanCommit     = spanCommit
	SpanLease      = spanLease
	SpanCatchUp    = spanCatchUp
	SpanCheckpoint = spanCheckpoint
	SpanWatch      = spanWatch
	SpanSettle     = spanSettle
	SpanSnapshot   = spanSnapshot
)

// CacheVersion that this package makes.
const CacheVersion = cacheVersion

// SmallCache forces a spill with a few pages of data.
func (s *ReadSpool) SmallCache() error { return s.c.Exec("pragma cache_size=8") }

// Handles gives the spool connection and its write statements for lifetime checks.
func (s *ReadSpool) Handles() (c *sqlite.Conn, put, evict *sqlite.Stmt) {
	return s.c, s.put, s.evict
}

// Opened reports whether the spool has a database open.
func (s *ReadSpool) Opened() bool { return s.c != nil }

// Opened reports whether the set has a database open.
func (s *ValueSet) Opened() bool { return s.spool.Opened() }

// ExecCache runs a single SQLite statement inside the transaction.
// The caller must roll back any changes to main before committing.
func (tx *Tx) ExecCache(ctx context.Context, q string) error {
	if err := tx.check(ctx, "test"); err != nil {
		return err
	}
	defer tx.leave(ctx)
	return tx.c.c.Exec(q)
}

// TouchedMemory is the number of bytes that a transaction holds of the rows that it touched, before their keys go
// to temporary tables.
const TouchedMemory = touchedMemory

// MaxKeptSets is the most sets of columns that the updates of a table leave out.
const MaxKeptSets = maxKeptSets

// Touched is the number of rows that the transaction holds in memory of those that it touched, what it counts for
// them, and the bytes of the rows and of their keys.
func (tx *Tx) Touched() (rows, counted, bytes int) {
	for _, e := range tx.order {
		rows += len(e.held)
		bytes += len(e.rows)
		for key := range e.held {
			bytes += len(key)
		}
	}
	return rows, tx.held, bytes
}

// OrderedKey is [orderedKey].
func OrderedKey(key []*s4qlpb.Value) []byte {
	return orderedKey(keyOfZero(key))
}

// Resting is the number of statements at rest on the connection of the read transaction.
func (r *ReadTx) Resting() int { return len(r.c.stmts) }

// Opened reports whether the numbers of the group are in a database.
func (s *NumberSpool) Opened() bool { return s.spool.c != nil }
