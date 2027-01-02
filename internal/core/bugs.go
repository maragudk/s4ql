package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"google.golang.org/protobuf/proto"

	"maragu.dev/s4ql/internal/core/internal/testonly"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/s4qlpb"
)

// bugs that tests plant in this package, to show that their checks find them. Each field
// switches on one wrong decision, at the one place where the right one is made, and the comment at
// that place says "the planted bug".
//
// The zero value plants nothing. Only tests set the unexported field of [Options],
// through a test file or the internal test key. The wrong branches are compiled
// into the package, each behind a test of one boolean.
type bugs struct {
	// leaseKept trusts a reader's last known lease after either clock expires.
	leaseKept bool
	// positionKept retains the last writer position when catching up again.
	positionKept bool
	// replayFirstColumn makes the replay take rows with the same first column of their primary key for one
	// row, so that the last of them replaces the others.
	replayFirstColumn bool
	// spoolReverseTies returns equal keys in reverse insertion order. This fault and the three like it, of
	// the order and the eviction, are in both halves of a spool: its rows in Go, and its database.
	spoolReverseTies bool
	// spoolFirstDirection loses descending directions after the first key.
	spoolFirstDirection bool
	// spoolEvictBest compares candidates with the best retained key.
	spoolEvictBest bool
	// spoolSeparate gives each read spool the full limit.
	spoolSeparate bool
	// spoolKeepCharge retains the charge for an evicted row.
	spoolKeepCharge bool
	// spoolSeparateSorter gives cache sorts a budget of their own.
	spoolSeparateSorter bool
	// spoolDoubleRelease frees the charge of an evicted row twice.
	spoolDoubleRelease bool
	// spoolFirstTerm compares a candidate with the last retained row by the first
	// term alone, so that a tie there keeps the retained row.
	spoolFirstTerm bool
	// sortUncharged charges nothing for the rows of [DB.NewBufferedReadSpool] while they are in Go.
	sortUncharged bool
	// returningUncharged charges nothing for those of [DB.NewReturningSpool] while they are in Go.
	returningUncharged bool
	// valueSetUncharged charges nothing for the values of a [ValueSet].
	valueSetUncharged bool
	// valueSetKept keeps the charge of the values that [ValueSet.Reset] drops.
	valueSetKept bool
	// valueSetForgotten drops the values of a [ValueSet] that are in Go when it moves to its database.
	valueSetForgotten bool
	// spoolHeldBits has a read spool with its rows in Go tell two numbers apart that are equal: 1 and 1.0, or the two zeros.
	spoolHeldBits bool
	// spoolHeldHash has it take two keys for equal by a short hash of them.
	spoolHeldHash bool
	// spoolSpillLoses loses the first row of a read spool when its rows move from Go to the database.
	spoolSpillLoses bool
	// spoolSpillTwice moves that row twice.
	spoolSpillTwice bool
	// numbersSpillLoses loses the last number of a [NumberSpool] in Go when its numbers move to the database.
	numbersSpillLoses bool
	// snapshot are the bugs of writing and loading a snapshot.
	snapshot snapshotBugs
	// loadThenAll applies the whole log after a snapshot is loaded, whose load leaves the position at the start
	// of the log.
	loadThenAll bool
	// loadPartTwice does not roll back what is loaded of a part when its download fails.
	loadPartTwice bool
	// fallbackFromCommit applies the commits after a snapshot that cannot be used, and not those before it.
	fallbackFromCommit bool
	// namedEarly names a snapshot in the manifest before its last part is stored.
	namedEarly bool
	// namedOverOther names a snapshot also when the manifest names another one than when it was begun.
	namedOverOther bool
	// snapshotKept gives no snapshot up, however much the write-ahead log grows while it is written, and however often
	// an upload of it fails.
	snapshotKept bool
	// snapshotUnpinned reads each table of a snapshot in a read transaction of its own.
	snapshotUnpinned bool
	// commitsMiscounted makes replay move the position of the cache and not count the commit object.
	commitsMiscounted bool
	// renewOutsideLock makes the renewal read the manifest's version under the manifest lock and
	// swap after releasing it, so that a renewal and a commit can be in flight from one version.
	renewOutsideLock bool
	// cacheFirst makes a commit reach the cache before the manifest swap.
	cacheFirst bool
	// wallOnly makes the lease check before a read look at the wall clock only.
	wallOnly bool
	// monotonicOnly makes the lease check before a read look at the monotonic clock only.
	monotonicOnly bool
	// takeoverAfterRelease makes an instance take the lease only when the manifest has no lease
	// entry, as if every holder released its lease.
	takeoverAfterRelease bool
	// keepSalt makes a renewal write the salt of the manifest that it replaces.
	keepSalt bool
	// ownDuration makes an instance that watches the lease wait for its own lease duration, and not
	// for the holder's.
	ownDuration bool
	// lateVersion makes an instance that watches the lease go on with its wait when the manifest
	// changes, and swap against the version that it read last.
	lateVersion bool
	// leaseFromAnswer makes a holder count its lease from the answer to a swap, and not from when it
	// first sent the swap.
	leaseFromAnswer bool
	// ignoreCacheError makes a commit whose manifest swap succeeded ignore a failure of the cache.
	ignoreCacheError bool
	// ignoreCheckpointError makes the writer ignore the error of a checkpoint of the cache, as
	// SQLite's automatic checkpoint does.
	ignoreCheckpointError bool
	// ackUnknown makes a commit whose manifest swap has an unknown outcome count as committed.
	ackUnknown bool
	// settleByRead makes an instance conclude from a read of an unchanged manifest that a commit
	// with an unknown outcome is not committed, without the swap that rules the stuck request out.
	settleByRead bool
	// serveUnknown makes an instance go on serving after a commit returned with an unknown outcome.
	serveUnknown bool
	// lostMeansFailed makes a commit whose swap had an unknown outcome count as not committed when
	// another instance has taken the lease, without a look at the log.
	lostMeansFailed bool
	// ignoreRollbackOpen makes replay ignore a rollback that left its transaction open.
	ignoreRollbackOpen bool
	// replayCommitsEarly makes replay keep what it applied of a commit object that breaks off.
	replayCommitsEarly bool
	// insertForgotten omits the key of a successful insert. insertIgnored records
	// the key even when the insert did nothing.
	insertForgotten, insertIgnored bool

	// keyTwice makes a commit object list each changed row of a table that the transaction did not
	// create twice.
	keyTwice bool
	// setDropped leaves a key out of a set when the set moves to a temporary table.
	setDropped bool
	// setReversed orders the keys of a set in memory from the last to the first.
	setReversed bool
	// replayIndexKept leaves the indexed values of a row unchanged on replay.
	replayIndexKept bool
	// heldDropped makes a transaction forget the last key of those that it touched in a table and held in memory
	// when they go to temporary tables.
	heldDropped bool
	// heldReversed makes a commit object hold the rows that were in memory from the last key to the first.
	heldReversed bool
	// heldStale makes a transaction hold the row that it wrote first for a key, and not the last.
	heldStale bool
	// heldNotUndone makes a rollback to a savepoint keep the rows that the transaction held after it.
	heldNotUndone bool
	// columnKept makes an update take the first column that an index or a foreign key holds as one whose value stays.
	columnKept bool
	// schemaKept makes a connection keep the tables that it looked up when another connection has changed
	// the schema since its last transaction, but for a table that is gone or has another number of columns.
	schemaKept bool
	// positionTrusted makes a read connection give the position that it read first for that of every later state,
	// whatever SQLite's data version is, and a read trust it without comparing it with that of the write connection.
	positionTrusted bool
	// numberEarly makes a read connection ask for SQLite's data version before its transaction begins, and so before
	// its state is fixed.
	numberEarly bool
	// versionKept makes a read connection keep the version of the schema that it read first when it reads the position
	// again, and with it the tables that it looked up, but for those that [conn.keepStale] leaves out.
	versionKept bool
	// errorKept makes a read connection keep the position that it read last, as that of the newer state, when the read
	// of the position in that state fails.
	errorKept bool
	// scansAlike makes a connection take a statement at rest for one that differs from it only in whether a bound
	// of the scan is open, or in the direction of a column of its order.
	scansAlike bool
	// heldShape makes a cursor that starts over keep its statement also for a scan whose bounds are open where those of its text
	// are not, or the other way round, or whose direction is the other.
	heldShape bool
	// heldValues makes a cursor that starts over bind the values of its first scan.
	heldValues bool
	// keysLeft makes a connection keep the keys in a temporary table that it keeps for a later statement.
	keysLeft bool
	// forgetDelete makes a commit object leave out the rows that the transaction deleted.
	forgetDelete bool
	// deletesLast makes a commit object hold the rows that the transaction deleted from a table after
	// those that it upserted.
	deletesLast bool
	// swapRefused makes replay refuse an upserted row that has the unique values of another row, also
	// where a later row of the commit object changes that one.
	swapRefused bool
	// uniqueForgotten makes a commit object hold a unique index as one that is not unique, and a table
	// without its constraints of uniqueness.
	uniqueForgotten bool
	// keysForgotten makes a commit object hold a table without its foreign keys.
	keysForgotten bool
	// keysInReplay leaves SQLite's enforcement of foreign keys on while replay applies a commit object.
	keysInReplay bool
	// cacheActs makes the cache declare each foreign key with its action, so that SQLite changes rows of
	// the children by itself.
	cacheActs bool
	// blobCut makes a commit object cut each blob of a row that it upserts at the blob's first zero
	// byte, while the cache keeps the whole blob.
	blobCut bool
	// nullZero makes a commit object write each NULL of a row that it upserts as the zero value of
	// its column's type, while the cache keeps the NULL.
	nullZero bool
	// addedAfterRows makes a commit object list the columns that the transaction added last, to tables that
	// were there when it began, after all rows.
	addedAfterRows bool
	// addedReversed makes a commit object list the columns that the transaction added to a table from
	// the last to the first.
	addedReversed bool
	// schemaPerTable makes a commit object hold the changes of the schema of each table together, and not in
	// the order in which the transaction made them.
	schemaPerTable bool
	// renameForgotten makes a commit object leave out the renamed columns.
	renameForgotten bool
	// renamesReversed makes a commit object hold the renamed columns of a table from the last to the first.
	renamesReversed bool
	// renameUndoneKept makes a roll back to a savepoint keep the renames after it in the commit object.
	renameUndoneKept bool
	// renamedEntryKept leaves what the transaction did to a table under the name that it had before a rename.
	renamedEntryKept bool
	// renameLegacy renames a table as SQLite's legacy_alter_table does, which leaves the foreign keys of
	// other tables as they are while they are not enforced, as in replay.
	renameLegacy bool
	// parentKept leaves the old name of a renamed table in the cache's record of the foreign keys that
	// reference it.
	parentKept bool
	// renamedTwice makes replay rename each column again at the end of the commit object, by the names that it
	// had and got.
	renamedTwice bool
	// addedNull makes the rows that a table holds when a column with a default is added to it hold NULL
	// there, if the column takes it.
	addedNull bool
	// addedRecomputed makes replay give those rows another value than the default that the commit
	// object holds, as one does that computes the default again.
	addedRecomputed bool
	// emptiedTakes makes [Tx.AddColumn] take a column that only a table without rows takes on a table
	// whose rows the transaction deleted.
	emptiedTakes bool
	// dropKept makes a column that is added to a table under the name of the column that was dropped from
	// it last hold the values of that column again, if it has the type.
	dropKept bool
	// dropForgotten makes a commit object leave out the drops of columns.
	dropForgotten bool
	// dropNeighbour makes a commit object name the next column that can be dropped, where there is one.
	dropNeighbour bool
	// dropAfterRows makes replay drop columns after all other changes of the commit object, so that it
	// applies the rows to the table as it was before.
	dropAfterRows bool
	// dropActionsStale makes a drop of a column with a foreign key leave the actions of the other foreign
	// keys at the numbers that the keys had before.
	dropActionsStale bool
	// dropDefaultLost makes the column that comes after a dropped one lose its default.
	dropDefaultLost bool
	// dropIndexStale makes a commit object list an index that the transaction created with the positions
	// that its columns had before the transaction dropped columns.
	dropIndexStale bool
	// dropNotRolledBack makes a rollback to a savepoint leave the drops of columns, and the other changes of
	// tables since the savepoint, in the commit object.
	dropNotRolledBack bool
	// dropsReversed makes a commit object list the columns that the transaction dropped from a table from
	// the last to the first.
	dropsReversed bool
	// staleSwap makes a commit whose swap is refused, since another instance has replaced the manifest,
	// replace the one that is there.
	staleSwap bool
	// skipUnreadable makes a catch-up skip a commit object whose bytes do not match its name.
	skipUnreadable bool
	// spoolCut makes a catch-up keep, of a commit object that does not fit into its [walkSpool], the
	// part that does, and apply that part as if it were the whole.
	spoolCut bool
	// spoolSkipped makes a catch-up count a commit object that its [walkSpool] does not hold as
	// applied.
	spoolSkipped bool
	// spoolTrusted makes a catch-up apply the bytes of its [walkSpool] without a check against the
	// name, since the walk has checked them.
	spoolTrusted bool
	// spoolReadEnds makes a failed read of a [walkSpool] the end of the commit object, of which a
	// catch-up then keeps what it has applied.
	spoolReadEnds bool
	// spoolFailureHidden makes a catch-up go on without its [walkSpool] when the file fails, and not
	// stop the instance.
	spoolFailureHidden bool
	// boundIgnored makes a [walkSpool] hold more bytes than its limit.
	boundIgnored bool
	// brokenKept makes a [walkSpool] keep what a download that broke off gave, before the bytes of the
	// next try.
	brokenKept bool
	// spoolLeaked makes a catch-up that fails leave its [walkSpool] open.
	spoolLeaked bool
	// walkUnchecked makes the walk of a catch-up take the parent of a commit object from its header
	// without a check of its bytes against its name, and the bytes for checked.
	walkUnchecked bool
	// walkKept makes a catch-up keep the names that its walk found in a file next to the cache, and
	// the first one after a restart take them for the log.
	walkKept bool
	// unchecked makes replay take the end of a commit object that does not match its name for that
	// of one that does. A catch-up sets it for the bytes of its [walkSpool], under the bugs that trust
	// them: see [bugs.trustingSpool].
	unchecked bool
	// resendTake makes an instance send a take of the lease that got no answer again with the same
	// bytes, while the manifest has the version that the take was sent from.
	resendTake bool
	// renewWaitsForWriter makes the renewal wait for the writer lock, so that the lease is not
	// renewed while a write transaction is open.
	renewWaitsForWriter bool
	// walkWithoutRenewal makes a catch-up renew the lease no more once it walks the log.
	walkWithoutRenewal bool
	// lostWhileCaughtUp makes a catch-up that loses the lease at its very end count as done.
	lostWhileCaughtUp bool
	// staleHead makes a catch-up that does not find the position of the cache in the log stop the
	// instance without another read of the manifest.
	staleHead bool
	// commitNeverReads makes a commit whose swap gets no answer read the manifest only after a refusal.
	commitNeverReads bool
	// releaseUnaware makes the one try to release the lease after a stop trust the manifest that the
	// instance knows, also after a request with an unknown outcome.
	releaseUnaware bool
	// expiryForgotten makes a lease that has run out by a clock valid again when the clock is set back,
	// before a renewal.
	expiryForgotten bool
	// rowsUntilMarked makes the rows of a write transaction go on after the instance has lost the lease
	// until the lease task has ended the transaction.
	rowsUntilMarked bool
	// servingInTwoLooks makes [Tx.Serving] look at the transaction in one critical section and at the
	// instance in another.
	servingInTwoLooks bool
	// beginStopsLate makes a [DB.Begin] that meets a local failure free the writer lock before it stops
	// the instance.
	beginStopsLate bool
	// checkpointStopsLate makes a checkpoint that fails log its event before it stops the instance.
	checkpointStopsLate bool
	// keepIdleTx makes the lease task leave a write transaction that is open and idle alone when the
	// instance has lost its lease, and wait for its end before it takes the lease again.
	keepIdleTx bool
	// leaveInTwoLooks makes a call of a write transaction look whether the transaction was ended
	// while it ran in one critical section, and give back the connection in another, so that after
	// an end by the lease task between the two nobody gives back the writer lock.
	leaveInTwoLooks bool
	// turnDescBound makes a scan swap its lower and its upper bound on a column that the key of its
	// index holds in descending order.
	turnDescBound bool
	// shortKey makes a scan by an index read by a key of the columns of the index alone, without the
	// primary-key columns that the index does not hold.
	shortKey bool
	// fixedOnce makes a read check the position of the state that it fixed against what the write
	// connection has made of the position at the second look alone, and never fix its state again.
	fixedOnce bool
	// unlockedCounter makes every read add to a counter without synchronisation, which is a data
	// race.
	unlockedCounter bool
	// localAsBroken makes replay take a local failure of the cache, while it applies a change of a
	// commit object, for a commit object that does not fit the cache, which stops the instance with
	// [ErrLogBroken].
	localAsBroken bool
	// writeFailsTxOnly makes a statement of a write transaction that meets a failed write of the
	// cache, SQLITE_IOERR_WRITE, fail the transaction and not stop the instance.
	writeFailsTxOnly bool
	// fullNotLocal makes [bugs.classify] take SQLITE_FULL for an error that is no local I/O failure,
	// where the instance asks whether an error of the cache stops it.
	fullNotLocal bool
	// scanEndsAtError makes a scan of a write transaction whose step fails, as after a failed read of
	// the cache, end as if it had given every row.
	scanEndsAtError bool
	// noReleaseAfterStop makes the lease task of an instance that has stopped end without its one
	// try to release the lease.
	noReleaseAfterStop bool
	// rollbackIgnoresStop makes [Tx.Rollback] of a transaction whose transaction of the cache is
	// intact return the error of its roll back, nil, after a stop, and not the error of the stop.
	rollbackIgnoresStop bool
	// commitLeaseOverStop makes [Tx.Commit] of a transaction that the lease task ended return the
	// error of that end after a stop, and not the error of the stop.
	commitLeaseOverStop bool
	// scanLeaseOverStop makes a scan of a write transaction that the lease task ended look at that
	// end before the stop at each row, so that it ends with the error of the end after a stop.
	scanLeaseOverStop bool
	// closeHidesStop makes [Tx.Rollback] and [ReadTx.Close] return nil once [DB.Close] has begun,
	// also after a stop for another cause before it.
	closeHidesStop bool
	// recompute, if it is not nil, changes the rows of each change that replay applies, which it gets
	// with the annotations of the commit object, as a replay does that computes the values of a statement
	// again in place of taking those of the log.
	recompute *func(annotations []string, rows *s4qlpb.UpsertRows)
}

// trustingSpool is b for a replay of the bytes of a [walkSpool].
func (b bugs) trustingSpool() bugs {
	b.unchecked = b.spoolCut || b.spoolTrusted || b.spoolReadEnds || b.brokenKept || b.walkUnchecked
	return b
}

// PlantRecompute sets what changes the rows that replay applies, for tests with the package key.
func PlantRecompute(o *Options, recompute func(annotations []string, rows *s4qlpb.UpsertRows), _ testonly.Key) {
	o.bugs.recompute = &recompute
}

// recomputed gives what [format.CommitReader.Next] of r gives, with the rows of each change as
// recompute changes them. It reads the commit object to its end at the first call, since the
// annotations come after the changes.
func recomputed(r *format.CommitReader, recompute func(annotations []string, rows *s4qlpb.UpsertRows)) func() (*s4qlpb.Change, *s4qlpb.Annotation, error) {
	var changes []*s4qlpb.Change
	var annotations []*s4qlpb.Annotation
	read := false
	return func() (*s4qlpb.Change, *s4qlpb.Annotation, error) {
		if !read {
			var texts []string
			for {
				change, annotation, err := r.Next()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					return nil, nil, err
				}
				if annotation != nil {
					annotations, texts = append(annotations, annotation), append(texts, annotation.GetStatement().GetSql())
					continue
				}
				changes = append(changes, change)
			}
			read = true
			for _, change := range changes {
				if change.HasUpsertRows() {
					recompute(texts, change.GetUpsertRows())
				}
			}
		}
		if len(changes) > 0 {
			change := changes[0]
			changes = changes[1:]
			return change, nil, nil
		}
		if len(annotations) > 0 {
			annotation := annotations[0]
			annotations = annotations[1:]
			return nil, annotation, nil
		}
		return nil, nil, io.EOF
	}
}

// PlantHandover sets a lease, cache position, commit object, or replay fault for tests with the package key.
func PlantHandover(o *Options, name string, _ testonly.Key) bool {
	switch name {
	case "leaseKept":
		o.bugs.leaseKept = true
	case "positionKept":
		o.bugs.positionKept = true
	case "versionKept":
		o.bugs.versionKept = true
	case "replayFirstColumn":
		o.bugs.replayFirstColumn = true
	case "staleSwap":
		o.bugs.staleSwap = true
	case "deletesLast":
		o.bugs.deletesLast = true
	case "setDropped":
		o.bugs.setDropped = true
	case "setReversed":
		o.bugs.setReversed = true
	case "replayIndexKept":
		o.bugs.replayIndexKept = true
	case "heldNotUndone":
		o.bugs.heldNotUndone = true
	case "swapRefused":
		o.bugs.swapRefused = true
	case "uniqueForgotten":
		o.bugs.uniqueForgotten = true
	case "keysForgotten":
		o.bugs.keysForgotten = true
	case "keysInReplay":
		o.bugs.keysInReplay = true
	case "cacheActs":
		o.bugs.cacheActs = true
	default:
		return false
	}
	return true
}

// forgetSchema is the change of a table without what the planted bugs uniqueForgotten and keysForgotten
// leave out of the commit object.
func (b bugs) forgetSchema(change *s4qlpb.Change) *s4qlpb.Change {
	if !change.HasCreateTable() || !b.uniqueForgotten && !b.keysForgotten {
		return change
	}
	change = proto.CloneOf(change)
	if b.uniqueForgotten {
		change.GetCreateTable().SetUnique(nil)
		change.GetCreateTable().ClearUniqueBeforePrimaryKey()
	}
	if b.keysForgotten {
		change.GetCreateTable().SetForeignKeys(nil)
	}
	return change
}

// reversedByTable is changes with those of each table that are of the kind of is in the reverse order, in
// the places that they have.
func reversedByTable(changes []schemaChange, is func(*s4qlpb.Change) bool) []schemaChange {
	reversed := slices.Clone(changes)
	var tables []int
	for _, c := range changes {
		if is(c.change) && !slices.Contains(tables, c.table) {
			tables = append(tables, c.table)
		}
	}
	for _, table := range tables {
		var at []int
		for i, c := range changes {
			if c.table == table && is(c.change) {
				at = append(at, i)
			}
		}
		for i, position := range at {
			reversed[position] = changes[at[len(at)-1-i]]
		}
	}
	return reversed
}

// hasDrop reports whether changes hold a drop of a column.
func hasDrop(changes []schemaChange) bool {
	return slices.ContainsFunc(changes, func(c schemaChange) bool { return c.change.HasDropColumn() })
}

// dropsLast gives what next gives with the drops of columns after all other changes, for the planted bug
// dropAfterRows.
func dropsLast(next func() (*s4qlpb.Change, *s4qlpb.Annotation, error)) func() (*s4qlpb.Change, *s4qlpb.Annotation, error) {
	var drops []*s4qlpb.Change
	return func() (*s4qlpb.Change, *s4qlpb.Annotation, error) {
		for {
			change, annotation, err := next()
			switch {
			case change.HasDropColumn():
				drops = append(drops, change)
				continue
			case errors.Is(err, io.EOF) && len(drops) > 0:
				change, drops = drops[0], drops[1:]
				return change, nil, nil
			}
			return change, annotation, err
		}
	}
}

// neighbour of the column at position that can be dropped: the next one after it, from the first again
// after the last, or the column itself where there is none, for the planted bug dropNeighbour.
func (t *table) neighbour(position int) int {
	for i := 1; i < len(t.columns); i++ {
		if other := (position + i) % len(t.columns); t.holder(other) == "" {
			return other
		}
	}
	return position
}

// staleIndex gives the columns of an index the positions that they had before the drops of columns of its
// table, at the place table in [Tx.order], in changes, or the last position of the table, which has n columns, for the planted bug
// dropIndexStale.
func staleIndex(ci *s4qlpb.CreateIndex, changes []schemaChange, table, n int) {
	for _, c := range ci.GetColumns() {
		for _, change := range slices.Backward(changes) {
			if dc := change.change.GetDropColumn(); dc != nil && change.table == table && c.GetColumn() >= dc.GetColumn() {
				c.SetColumn(min(c.GetColumn()+1, uint32(n-1)))
			}
		}
	}
}

// restingAlike is the text of a statement at rest that differs from sql only as the planted bug
// scansAlike says: the first in the order of the texts, so that a run can be repeated. It is sql if there
// is none.
func (c *conn) restingAlike(sql string) string {
	alike := strings.NewReplacer(">=", ">", "<=", "<", " desc", "")
	for _, other := range slices.Sorted(maps.Keys(c.stmts)) {
		if alike.Replace(other) == alike.Replace(sql) {
			return other
		}
	}
	return sql
}

// keepStaleTables is [conn.keepStale] of the tables that the connection holds, for the planted bug versionKept.
func (c *conn) keepStaleTables() error {
	stale := maps.Clone(c.tables)
	clear(c.tables)
	return c.keepStale(stale)
}

// keepOpening after an error what o has of the last read, as if of the state whose number the failed run gave, for the
// planted bug errorKept.
func (c *conn) keepOpening(o *opening) {
	number := o.number[0].Integer
	if err := c.prepareOpening(); err == nil {
		c.opening.known, c.opening.last, c.opening.position, c.opening.version = true, number, o.position, o.version
	}
}

// runOpeningEarly is [conn.runOpening] with the planted bug numberEarly.
func (c *conn) runOpeningEarly() (int, error) {
	o := c.opening
	if _, err := c.c.RunAll(o.runs[1:2]); err != nil {
		return 0, err
	}
	if _, err := c.c.RunAll(o.runs[:1]); err != nil {
		return 0, err
	}
	if o.known && o.number[0].Integer == o.last {
		return 2, nil
	}
	ran, err := c.c.RunAll(o.runs[2:])
	return 2 + ran, err
}

// keepStale tables that were looked up before the schema changed, for the planted bug schemaKept. A table
// with another number of columns than the cache has would be read beyond the columns of a row.
func (c *conn) keepStale(stale map[string]*table) error {
	for name, t := range stale {
		fresh, err := c.lookUp(name)
		if err != nil {
			return err
		}
		if t != nil && fresh != nil && len(t.columns) == len(fresh.columns) {
			c.tables[name] = t
		}
	}
	return nil
}

// keptColumn is a column that was dropped, whose values are in a temporary table, for the planted bug
// dropKept.
type keptColumn struct{ name, temp string }

// keepColumn at position of the table t, which is about to be dropped, for the planted bug dropKept.
func (c *conn) keepColumn(t *table, position int) error {
	if c.kept == nil {
		c.kept = map[string]keptColumn{}
	}
	temp := quote("s4ql_kept_" + fold(t.name))
	c.forget()
	if err := c.c.Exec("drop table if exists temp." + temp); err != nil {
		return err
	}
	name := quote(t.columns[position].name)
	keys := make([]string, len(t.key))
	for i, p := range t.key {
		keys[i] = fmt.Sprint(quote(t.columns[p].name), " as k", i)
	}
	c.kept[fold(t.name)] = keptColumn{name: fold(t.columns[position].name), temp: temp}
	return c.c.Exec(fmt.Sprint("create table temp.", temp, " as select ", strings.Join(keys, ", "), ", ", name, " as v, typeof(", name, ") as t from main.", quote(t.name), " where ", name, " is not null"))
}

// restoreKept gives the rows of the table t the values that the column col had when it was dropped, for the
// planted bug dropKept.
func (c *conn) restoreKept(t *table, col column) error {
	kept, ok := c.kept[fold(t.name)]
	if !ok || kept.name != fold(col.name) {
		return nil
	}
	// A rollback takes the temporary table back.
	if n, err := c.count("select 1 from sqlite_temp_schema where name = 's4ql_kept_' || ?", fold(t.name)); err != nil || n == 0 {
		return err
	}
	storage := map[s4qlpb.Type]string{s4qlpb.Type_TYPE_REAL: "real", s4qlpb.Type_TYPE_TEXT: "text", s4qlpb.Type_TYPE_BLOB: "blob"}[col.typ]
	if storage == "" {
		storage = "integer"
	}
	keys := make([]string, len(t.key))
	for i, p := range t.key {
		keys[i] = fmt.Sprint("t.", quote(t.columns[p].name), " = kept.k", i)
	}
	return c.exec(fmt.Sprint("update main.", quote(t.name), " as t set ", quote(col.name), " = kept.v from temp.", kept.temp, " as kept where ", strings.Join(keys, " and "), " and kept.t = ?"), storage)
}

// loseDefault of the column of the table t that came after the one that was dropped at position, or of the
// one before it, if it has one, for the planted bug dropDefaultLost.
func (c *conn) loseDefault(t *table, position int) {
	for _, p := range []int{position, position - 1} {
		if p >= 0 && p < len(t.columns) && t.columns[p].dflt != nil {
			if c.lost == nil {
				c.lost = map[string]string{}
			}
			c.lost[fold(t.name)] = fold(t.columns[p].name)
			return
		}
	}
}

// addedLast splits the changes schema, for [bugs.addedAfterRows], before the columns at their end that the
// transaction added to tables that were there when it began and of which it changed rows.
func (tx *Tx) addedLast(schema []schemaChange) (before, added []schemaChange) {
	at := len(schema)
	for at > 0 {
		c := schema[at-1]
		if e := tx.order[c.table]; !c.change.HasAddColumn() || e.created || !e.isTouched() {
			break
		}
		at--
	}
	return schema[:at], schema[at:]
}

// keepChanged keeps, of the entries changed that [Tx.order] had before a rollback to a savepoint, those of
// tables that the transaction first changed after the savepoint, without what it did to them, for the planted
// bug dropNotRolledBack.
func (tx *Tx) keepChanged(changed []*txTable) {
	for _, was := range changed[len(tx.order):] {
		e := &txTable{place: was.place, folded: was.folded}
		tx.order = append(tx.order, e)
		if !was.created && !was.dropped {
			tx.tables[e.folded] = e
		}
	}
}

// keepHeld gives [Tx.order] after a rollback to a savepoint the rows in memory that its entries changed held
// before it, for the planted bug heldNotUndone.
func (tx *Tx) keepHeld(changed []*txTable) {
	for i, was := range changed {
		if i == len(tx.order) {
			if was.created || was.dropped || len(was.held) == 0 {
				return
			}
			e := &txTable{place: was.place, folded: was.folded}
			tx.order = append(tx.order, e)
			tx.tables[e.folded] = e
		}
		if len(was.held) > 0 {
			tx.order[i].held, tx.order[i].rows = was.held, was.rows
		}
	}
}

// PlantColumn sets a fault of [Tx.AddColumn], [Tx.DropColumn], [Tx.RenameColumn], or [Tx.RenameTable], of its
// commit, or of its replay, for tests with the package key.
func PlantColumn(o *Options, name string, _ testonly.Key) bool {
	switch name {
	case "addedAfterRows":
		o.bugs.addedAfterRows = true
	case "addedReversed":
		o.bugs.addedReversed = true
	case "addedNull":
		o.bugs.addedNull = true
	case "addedRecomputed":
		o.bugs.addedRecomputed = true
	case "emptiedTakes":
		o.bugs.emptiedTakes = true
	case "dropKept":
		o.bugs.dropKept = true
	case "dropForgotten":
		o.bugs.dropForgotten = true
	case "dropNeighbour":
		o.bugs.dropNeighbour = true
	case "dropAfterRows":
		o.bugs.dropAfterRows = true
	case "dropActionsStale":
		o.bugs.dropActionsStale = true
	case "dropDefaultLost":
		o.bugs.dropDefaultLost = true
	case "dropIndexStale":
		o.bugs.dropIndexStale = true
	case "dropNotRolledBack":
		o.bugs.dropNotRolledBack = true
	case "dropsReversed":
		o.bugs.dropsReversed = true
	case "schemaPerTable":
		o.bugs.schemaPerTable = true
	case "renameForgotten":
		o.bugs.renameForgotten = true
	case "renamesReversed":
		o.bugs.renamesReversed = true
	case "renamedEntryKept":
		o.bugs.renamedEntryKept = true
	case "renameLegacy":
		o.bugs.renameLegacy = true
	case "parentKept":
		o.bugs.parentKept = true
	case "renamedTwice":
		o.bugs.renamedTwice = true
	default:
		return false
	}
	return true
}

// PlantReadSpool sets a read spool fault for tests with the package key.
// It returns false for names that belong to other simulations.
func PlantReadSpool(o *Options, name string, _ testonly.Key) bool {
	switch name {
	case "spoolReverseTies":
		o.bugs.spoolReverseTies = true
	case "spoolFirstDirection":
		o.bugs.spoolFirstDirection = true
	case "spoolEvictBest":
		o.bugs.spoolEvictBest = true
	case "spoolSeparate":
		o.bugs.spoolSeparate = true
	case "spoolKeepCharge":
		o.bugs.spoolKeepCharge = true
	case "spoolSeparateSorter":
		o.bugs.spoolSeparateSorter = true
	case "spoolDoubleRelease":
		o.bugs.spoolDoubleRelease = true
	case "spoolFirstTerm":
		o.bugs.spoolFirstTerm = true
	case "sortUncharged":
		o.bugs.sortUncharged = true
	case "returningUncharged":
		o.bugs.returningUncharged = true
	case "valueSetUncharged":
		o.bugs.valueSetUncharged = true
	case "valueSetKept":
		o.bugs.valueSetKept = true
	case "valueSetForgotten":
		o.bugs.valueSetForgotten = true
	case "spoolHeldBits":
		o.bugs.spoolHeldBits = true
	case "spoolHeldHash":
		o.bugs.spoolHeldHash = true
	case "spoolSpillLoses":
		o.bugs.spoolSpillLoses = true
	case "spoolSpillTwice":
		o.bugs.spoolSpillTwice = true
	case "numbersSpillLoses":
		o.bugs.numbersSpillLoses = true
	default:
		return false
	}
	return true
}

// dropByFirstColumn deletes the rows of the table of ur that have the first column of the primary key of one
// of its rows: the planted bug replayFirstColumn.
func dropByFirstColumn(c *conn, ur *s4qlpb.UpsertRows) error {
	t, err := existingTable(c, ur.GetTable(), "upserts rows of")
	if err != nil {
		return err
	}
	at := slices.Index(ur.GetColumns(), uint32(t.key[0]))
	for _, row := range ur.GetRows() {
		if err := c.exec(fmt.Sprint("delete from main.", quote(t.name), " where ", quote(t.columns[t.key[0]].name), " = ?"), values(row.GetValues()[at:at+1])...); err != nil {
			return err
		}
	}
	return nil
}

// renameAgain is the planted bug renamedTwice: the rename of the column that rc renames, which it has not
// yet, by its name and the new one, which does nothing where the table has no column of the one or has one
// of the other.
func renameAgain(c *conn, rc *s4qlpb.RenameColumn) func() error {
	name := ""
	if t, err := c.lookUp(rc.GetTable()); err == nil && t != nil && int(rc.GetColumn()) < len(t.columns) {
		name = t.columns[rc.GetColumn()].name
	}
	return func() error {
		t, err := c.lookUp(rc.GetTable())
		if err != nil || t == nil || t.position(name) < 0 || t.position(rc.GetName()) >= 0 {
			return err
		}
		_, err = c.renameColumn(t, t.position(name), rc.GetName())
		return err
	}
}

// walkFile holds the names of the last walk of a catch-up, oldest first, under the planted bug walkKept.
func (d *DB) walkFile() string {
	return d.path + "-walk"
}

// keepWalk writes the names of the walk to a file next to the cache, unless it is one that was kept:
// the planted bug walkKept.
func (d *DB) keepWalk(missing []walked, stale bool) {
	if !d.bugs.walkKept || stale {
		return
	}
	// The ID of the instance comes first, by which it knows its own walk.
	names := []byte(d.id + "\n")
	for _, w := range slices.Backward(missing) {
		names = append(names, w.name[:]...)
	}
	_ = os.WriteFile(d.walkFile(), names, 0o600)
}

// keptWalk is what a catch-up from the position from takes for its walk, newest first, if an earlier
// process has kept its own, which only the first catch-up of an instance does: the planted bug
// walkKept.
func (d *DB) keptWalk(from format.Name) ([]walked, bool) {
	d.mu.Lock()
	first := d.cache.moves == 0
	d.mu.Unlock()
	if !d.bugs.walkKept || !first {
		return nil, false
	}
	kept, err := os.ReadFile(d.walkFile())
	if err != nil {
		return nil, false
	}
	id, names, _ := bytes.Cut(kept, []byte("\n"))
	if string(id) == d.id {
		return nil, false
	}
	var missing []walked
	for name := range slices.Chunk(names, len(format.Name{})) {
		if format.Name(name) == from {
			missing = nil
			continue
		}
		missing = append(missing, walked{name: format.Name(name)})
	}
	slices.Reverse(missing)
	return missing, true
}

// putNamedEarly is [snapshotWork.put] under the planted bug namedEarly: it keeps the last part back until the
// manifest names the snapshot.
func (w *snapshotWork) putNamedEarly(ctx context.Context, u upload) error {
	data, err := io.ReadAll(u.content)
	if err != nil {
		return err
	}
	u.content = bytes.NewReader(data)
	held := w.held
	if _, err := format.ReadSnapshot(bytes.NewReader(data), u.name); err != nil {
		// A part. The one before it is not the last.
		w.held = &u
	} else {
		if err := w.d.upload(ctx, u, &w.attempts); err != nil {
			return err
		}
		if err := w.publish(ctx, u.name); err != nil {
			return err
		}
	}
	if held == nil {
		return nil
	}
	return w.d.upload(ctx, *held, &w.attempts)
}

// unpin is the planted bug snapshotUnpinned: the read transaction goes on with the state that the cache has now.
func (r *ReadTx) unpin() error {
	// The instance may have been closed since the last call.
	if err := r.d.use(r.c); err != nil {
		return err
	}
	defer r.d.unuse(r.c)
	if err := r.c.rollback(); err != nil {
		return err
	}
	if err := r.c.exec("begin"); err != nil {
		return err
	}
	return r.c.refresh()
}
