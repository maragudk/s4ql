# The second review by codex: the lease, the commit, and the cache

A second review of s4ql by codex on 2026-12-25, at 1964588a, checked claim by claim with runs, confirmed 22 findings and left four plausible. This file is about those of the storage core: 2, 4, 5, 6, and 9 to 16, and the four. The reasoning for what was built is in [the README of the core](../../internal/core/README.md).

## Step 1: the fixes of 2026-12-25

### What was found, and what was done

| Finding | What was wrong | Now |
|---|---|---|
| 2 | A commit object that takes longer to download than the lease lasts kept a holder and a spare from ever serving. | A task of its own renews the lease during the whole catch-up (`DB.keepRenewing`). |
| 4 | The rows of an `order by`, a `distinct`, a `union`, and every other query of a write transaction that is read to its end before its first row went on after the lease was lost, and ended without an error. | They end at their next row with the lease error (`Rows.aborted`). Those of a RETURNING, which did already, also end while the loss is logged. |
| 5 | A commit whose first swap was applied without an answer waited until its context ended while only writes of the manifest failed. | It reads the manifest after its second try without an answer. |
| 6 | A commit waited until its context ended where the manifest can never be read. | "Outcome unknown" at once. |
| 9 | A stop did not release a lease whose take, or whose last renewal, had no answer. | The one try to release reads the manifest first then. |
| 10 | An empty file in the place of the cache gave a raw SQLite error, and the instance went on. | It stops, as for every other file that is not the writer's. |
| 11 | A catch-up over a shared cache stopped for good over a stale head. | It reads the manifest again before it stops with `ErrCacheNotInLog`. |
| 12 | `DB.Wait` slept on after a wall clock that jumped and came back. | Every wait is woken by the first call that finds the lease expired, and by the renewal that this call causes. |
| 13 | A writer that waits for the lock got its own deadline when the wall clock jumped. | It gets the lease error when another call finds that, unless the renewal comes first. See the open point below. |
| 14 | `Tx.Serving` could pass for a transaction that had been ended. | One critical section. |
| 15 | The second opener of a new cache failed with `database is locked`. | It looks again whether the cache has been made. |
| 16 | Columns added to two tables in turn are logged by table. | Not fixed here: the branch `alter-rename` records the changes of the schema in one list. |

The four plausible ones are all true, each shown by a run:

- **A scan gave rows while the loss of the lease was logged.** It ends as soon as the instance is not the holder.
- **A lease that had run out by a clock held again when the clock was set back.** It holds again only after a renewal.
- **A waiting writer began, and could commit, after another writer's `begin immediate` had failed locally.** The instance stops before the lock is free.
- **A read was served while the event of a failed checkpoint was logged.** The instance stops before the event.

A fault of the new renewal task was found and fixed before it was merged: a renewal that learns at the very end of a catch-up that the lease is lost left the instance marked as serving, so that it served stale reads as soon as it took the lease again, before it had caught up. The planted bug `lostWhileCaughtUp` keeps it out.

### Decisions

- **A commit whose swaps get no answer, and whose manifest is unchanged, goes on until the caller's context ends.** The spec: "the instance asks S3 until it knows". Only a swap can rule out the first one, and none is answered, so there is nothing to say earlier. A caller that wants an answer sets a deadline.
- **A read outside a transaction that is running when the lease is lost goes on, as before.** Its state was fixed while the lease was held. The spec refuses new reads. Only the rows of a write transaction end, because `s4ql.Conn` says so and the transaction can never commit.
- **An expiry found by a clock is kept in the instance, not in each waiting call.** So all callers agree about the lease, whatever the clocks say between two looks.
- **The renewal task of a catch-up keeps the rule that one swap is on its way at a time:** it has everything that the manifest lock guards until the catch-up has waited for its end.
- **No new attribute or event.** The events of the lease, the commit, the catch-up, and the stop say what an operator needs. The order of the event of a failed checkpoint and the stop is as before: the checkpoint's comes first.
- **No profile, and nothing in `stmttest`.** No SQL form was added, so the generated statements have nothing new to draw. Slot 61 stays unused.

### Proposed for the spec

**Decided, to remove.** The fix of 6 gives "outcome unknown" where the manifest is what the instance cannot read, which the spec does not allow: "`Commit` returns an "outcome unknown" error only if the caller gives up first, or if the instance has to look for the transaction in a log that it cannot read." Markus on 2026-12-26, asked to widen the sentence: "Don't build for a corrupt manifest. Why would that happen? It's fine that it hangs if internal state is broken." So the spec stays, and the fix of 6 with its test and its planted bug goes: the commit waits as before.

### The checks

Each fix has a scenario test that fails with the fault planted. Eight faults are also planted in the core's simulation, and one, `heldRowsGoOn`, in the engine's; the counts are in the two READMEs. Three have only scenario tests:

- `staleHead` needs two instances on one cache, and `unreadableRetried` a writer of a newer version of the manifest, which no workload has.
- `beginStopsLate` needs a `begin immediate` that reads the disk while another writer waits. SQLite reads pages there only at the first begin of a connection or after another connection has written, and 200 seeds of a workload made for it reached none with a waiting writer.

The renewal task moves the draws of the seeds of the engine's simulation, as one download less did before it. `TestSimulation.tsv` was recounted: the sum of all counts went from 5,840,793 to 5,844,917, and five kinds that one environment had reached three times are left out by name in `TestSimulation.kinds`. In the core's simulation two minimums went down, with the counts beside them in `workloads_test.go`. No count of another generated check moved.

### Open

- **A writer that waits for the lock behind an open transaction, while no other call looks at the clock, still waits by the monotonic clock** (the rest of 13). It gets its own deadline and not the lease error. Judged not worth a timer that looks at the wall clock again and again: the writer in front must sit idle, the wall clock must jump past the lease, and nothing else may call the instance. No answer is wrong.
- **A write transaction can keep the writer lock for good** when its last call leaves at the moment at which the lease task ends the transaction (`Tx.leave` looks and gives back the connection in two critical sections). The branch `review-fixes-2` has the fix, so it is not made here a second time. A scan that ends as soon as the lease is lost leaves near that moment, so that branch should be merged with this one or before it.
- **A commit, or a statement, while the loss of the lease is still being logged gives the plain error of an instance without a lease,** which does not match `core.ErrTxLeaseLost`, and the event of the transaction then says `refused` and not `lease_lost`. Both errors match `core.ErrNoLease`, nothing is committed, and the window is as long as the logger takes. A rollback in that window is recorded as `lease_lost`.
- **A loss of the lease does not cut off a download of a catch-up.** The instance finds the loss while the download goes on, and watches the lease again only when it ends, as before. The holder serves meanwhile. Only if the holder leaves within that download is there a wait. Its bytes are of no use then, since the next catch-up walks the log again. Not changed: with the holder gone, a rare case costs the rest of one download.
- **A file that replaces the cache and has a table `s4ql_cache` with other columns gives SQLite's raw error,** and the instance does not stop. No version of s4ql has written such a table.
- **16 is open until `alter-rename` is merged.** Its result is the same today, because no change of the schema depends on the order across two tables.
