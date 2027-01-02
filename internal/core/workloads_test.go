package core_test

import (
	"crypto/sha256"
	_ "embed"
	"flag"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"maragu.dev/is"

	"maragu.dev/s4ql/internal/core"
	"maragu.dev/s4ql/internal/format"
	"maragu.dev/s4ql/internal/store/simstore"
	"maragu.dev/s4ql/internal/testshard"
)

// options of the instances of a workload, with the bugs of the given names planted.
func options(bugs ...string) core.Options {
	o := core.Options{
		// A caller that waits for a lock of the cache with the scheduler off is a moment from getting
		// it, unless the machine is very slow.
		BusyTimeout: time.Minute,
		// A download that gets no answer holds a catch-up up for this long.
		ObjectTimeout: 10 * time.Second,
	}
	o.SyncOff()
	for _, bug := range bugs {
		o.Plant(bug)
	}
	return o
}

// singleWorkload has one instance, and enough callers, simulated time, and faults of the store for
// commits, renewals, reads, unknown outcomes, and lease timeouts to overlap.
var singleWorkload = workload{
	instances: 1,
	callers:   4,
	ops:       12,
	writes:    40,
	think:     15 * time.Second,
	timeout:   30 * time.Second,
	options:   options(),
	durations: []time.Duration{30 * time.Second},
	latency:   50 * time.Millisecond,
	faults:    simstore.AllFaults(),
}

// insertWorkload mixes inserts and upserts without changing the draws of the fault workloads.
var insertWorkload = func() workload {
	w := calm(singleWorkload)
	w.inserts = true
	return w
}()

// fullWorkload has everything: three instances that compete for the lease, with leases of
// different durations, clocks that move, a crash and a restart, instances that are closed and
// opened again while their callers run, buggify, every fault of the store, and downloads that are
// damaged.
var fullWorkload = workload{
	instances: 3,
	callers:   3,
	ops:       12,
	writes:    40,
	think:     15 * time.Second,
	hold:      10 * time.Second,
	timeout:   30 * time.Second,
	options:   options(),
	durations: []time.Duration{20 * time.Second, 30 * time.Second, 45 * time.Second},
	latency:   50 * time.Millisecond,
	faults:    simstore.AllFaults(),
	damaged:   20,
	clocks:    stopMonotonic | wallForward | wallBackward | stopWall,
	faulty:    50,
	crashes:   1,
	closes:    1,
	buggify:   true,
	// A commit object has some hundred bytes. The last limit holds every one.
	spoolLimits:  []int64{1, 500, 2000, 1 << 20},
	damagedSpool: 100,
	fullSpool:    100,
}

// hammerWorkload has callers that never wait between transactions, so that with the scheduler off
// they are in SQLite and in the core's own code at the same time.
var hammerWorkload = workload{
	instances: 1,
	callers:   8,
	ops:       30,
	writes:    40,
	timeout:   30 * time.Second,
	options:   options(),
	durations: []time.Duration{30 * time.Second},
	latency:   50 * time.Millisecond,
	faults:    simstore.AllFaults(),
}

// diskWorkload is [singleWorkload] with two instances that compete for the lease, a crash, a close,
// and caches with syncs on whose disk fails, half of them with a small page cache: see [run.disk]
// and [workload.smallCaches].
var diskWorkload = func() workload {
	w := singleWorkload
	w.instances, w.crashes, w.closes = 2, 1, 1
	w.syncs, w.diskFaults, w.smallCaches = true, 4, true
	w.spoolLimits = []int64{500, 1 << 20}
	return w
}()

// diskIdleWorkload is [diskWorkload] with a caller on each instance whose write transactions sit
// idle while the instance stops for a failure of the disk, half of the time one that the caller makes
// itself through a read transaction that it holds open beside: see [run.diskIdler].
var diskIdleWorkload = func() workload {
	w := diskWorkload
	w.diskIdlers, w.idle = 1, time.Minute
	return w
}()

// snapshotting is the workload w, whose instances write a snapshot every three commits, in parts of some
// hundred bytes.
func snapshotting(w workload) workload {
	w.options.SnapshotCommits = 3
	w.options.SnapshotPartSize(200)
	return w
}

// snapshotWorkload is [fullWorkload] with snapshots, a higher share of writes, and instances that often start
// again on an empty cache, with many downloads of the objects of a snapshot damaged, and snapshotDiskWorkload is
// [diskWorkload] with snapshots and such starts, whose disk fails the spool files of snapshots too.
var (
	snapshotWorkload = func() workload {
		w := snapshotting(fullWorkload)
		w.writes, w.ops = 60, 20
		w.closes, w.emptied, w.damagedSnapshots = 3, 60, 300
		return w
	}()
	snapshotDiskWorkload = func() workload {
		w := snapshotting(diskWorkload)
		w.writes = 60
		w.closes, w.emptied = 4, 80
		w.diskKinds = append(slices.Clone(diskFaultKinds), "snapshot read", "snapshot write")
		return w
	}()
)

// What each workload must reach, at least, in the seeds of the default run of [TestSimulation]:
// each kind of result, fault, and event, by the names of [tally.reached]. A minimum is a quarter of
// what the seeds reached on 2026-11-18, for each kind that they reached four times at least. A run
// depends only on the code and its seed, so a minimum fails only when the code or the workload
// changes, never by chance, and a quarter leaves room for a change that moves faults between seeds.
// A kind of fault or event that a change switches off falls to zero, and fails. The upserts and
// deletes of keys of the other types, and of -0.0, are a quarter of what the seeds reached on
// 2026-11-19, when the tables got those types; the other minimums stayed as they were, and the
// seeds still reach them. The upserts of rows with NULL, and the upserts of NULL into a column that
// does not take it, which the core refuses, are a quarter of what the seeds reached on 2026-11-20,
// when the tables got columns that take NULL. The scans by the primary key, and the scans by a key
// that pin, that pin to NULL, that bound a descending column, and that are bounded and backward,
// are a quarter of what the seeds reached on 2026-11-20, when the scans by a key got pins and
// bounds; the scans of a write transaction then took a part of its gets, which moved the draws
// after them.
// The catch-ups that found all or a part of their commit objects in their spool, those of
// five commit objects or more, and the faults of the spool are a quarter of what the seeds reached on
// 2026-12-25, when a catch-up got a spool.
var (
	// snapshotReaches, snapshotDiskReaches, and snapshotStallReaches hold what the cells with snapshots add to
	// those without, which hold the rest: the kinds of a snapshot, what must come between two of them, and the
	// catch-ups that start from one or cannot use it. The 20 seeds of the last reached 2 superseded snapshots on
	// 2026-12-30, which keep a minimum of 1.
	snapshotReaches = map[string]int64{
		"commits":                        188,
		"crashes":                        7,
		"damaged downloads":              25,
		"event catch_up from a snapshot": 17,
		"event catch_up from a snapshot and commits after it":              11,
		"event catch_up from a snapshot with an object downloaded again":   5,
		"event catch_up from the log after a snapshot that cannot be used": 3,
		"event snapshot_unusable":                                          4,
		"event commit/unknown":                                             1,
		"event lease/lost/lost":                                            3,
		"event lease/renewed/unknown":                                      54,
		"event snapshot of 3 parts or more":                                4,
		"event snapshot with parts of the one before":                      6,
		"event snapshot/failed":                                            1,
		"event snapshot/written":                                           60,
		"instances closed and opened":                                      41,
		"restarts after a crash":                                           7,
	}
	snapshotDiskReaches = map[string]int64{
		"commits":                        107,
		"crashes":                        5,
		"event catch_up from a snapshot": 14,
		"event catch_up from a snapshot and commits after it":            9,
		"event catch_up from a snapshot with an object downloaded again": 2,
		"event checkpoint/checkpointed":                                  90,
		"event checkpoint/held_back":                                     7,
		"event snapshot of 3 parts or more":                              5,
		"event snapshot with parts of the one before":                    5,
		"event snapshot/failed":                                          2,
		"event snapshot/written":                                         32,
		"failed reads of a snapshot's spool":                             1,
		"failed writes of a snapshot's spool":                            1,
		"stops for a failed snapshot read":                               1,
	}
	snapshotStallReaches = map[string]int64{
		"commits":                                     312,
		"event catch_up from a snapshot":              7,
		"event lease/lost/lost":                       30,
		"event lease/taken/taken":                     40,
		"event snapshot of 3 parts or more":           5,
		"event snapshot with parts of the one before": 5,
		"event snapshot/lease_lost":                   11,
		"event snapshot/superseded":                   1,
		"event snapshot/written":                      49,
	}
	snapshotSlowReaches = map[string]int64{
		"commits":                            300,
		"event checkpoint/held_back":         400,
		"event snapshot given up: log_grown": 26,
		"event snapshot/given_up":            26,
		"event snapshot/lease_lost":          9,
		"event snapshot/written":             4,
	}
	// singleReaches is what the 40 seeds of the default run of [singleWorkload] must reach. On
	// 2026-11-29 the random value in the header of each commit object, two draws for each commit,
	// moved the draws after it, and the 40 seeds reached 3 renewals of unknown outcome and 2
	// transactions refused at their start, which keep a minimum of 1, and no failed commit and no read
	// refused by a clock, which left the workload. Over 200 seeds the workload reached 70, 76, 10, and
	// 19 of them, where it reached 99, 108, 13, and 25 before the change.
	singleReaches = map[string]int64{
		"bounded scans backward":               1,
		"bounded scans on a descending column": 1,
		"callers that gave up":                 25,
		"calls with no answer":                 11,
		"columns added":                        24,
		"columns added after changed rows":     8,
		"columns added with older rows":        12,
		"columns dropped":                      7,
		"columns dropped after changed rows":   2,
		"columns dropped with rows":            4,
		"drops refused of a held column":       8,
		"columns refused for deleted rows":     4,
		"columns refused for rows":             2,
		"columns refused that the table has":   11,
		"commits":                              149,
		"commits of nothing":                   25,
		"conflicts":                            3,
		"cut-offs":                             3,
		"deletes of a blob key":                22,
		"deletes of a text key":                10,
		"deletes of the key -0.0":              3,
		"event catch_up from its spool":        10,
		"event catch_up/caught_up":             10,
		"event commit/committed":               149,
		"event commit/empty":                   25,
		"event lease/released/released":        20,
		"event lease/renewed/renewed":          8,
		"event lease/renewed/unknown":          1,
		"event lease/taken/taken":              20,
		"event refusal/refused":                6,
		"event stop/closed":                    20,
		"indexes created":                      26,
		"indexes dropped":                      4,
		"indexes refused":                      13,
		"lost requests":                        6,
		"lost responses":                       6,
		"pinned scans":                         9,
		"reads":                                286,
		"reads overtaken by a commit":          5,
		"refused reads":                        2,
		"refused upserts of NULL":              5,
		"rollbacks":                            20,
		"scans by an index":                    8,
		"scans by the primary key":             39,
		"slow ways":                            16,
		"timeouts that expired":                27,
		"transactions refused at start":        1,
		"upserts with NULL":                    52,
		"upserts with a blob key":              35,
		"upserts with a text key":              37,
		"upserts with the key -0.0":            7,
		"writes applied late":                  3,
		"writes stuck":                         21,
	}

	// fullReaches is what the 40 seeds of the default run of [fullWorkload] must reach. On 2026-11-29
	// the random value in the header of each commit object moved the draws, and the 30 seeds of then reached
	// 19 upserts with a blob key, whose minimum is a quarter of that since. Over 200 seeds the
	// workload reached 313 of them, where it reached 354 before the change. On 2026-12-25 the drops of
	// columns, and the task that renews the lease during a catch-up, each moved the draws. With both, 30
	// seeds reached 1 upsert with the key -0.0 and no catch-up with a part of its commit objects in its
	// spool, so the run got 40 seeds. Over 200 seeds it reaches 39 and 17, where it reached 51 and 22 before.
	fullReaches = map[string]int64{
		"broken reads":                                21,
		"buggify points that fired":                   19,
		"callers that gave up":                        95,
		"calls with no answer":                        31,
		"catch-ups whose spool found the disk full":   1,
		"columns added":                               15,
		"columns added after changed rows":            4,
		"columns added with older rows":               4,
		"columns dropped":                             7,
		"columns dropped after changed rows":          2,
		"columns dropped with rows":                   3,
		"drops refused of a held column":              3,
		"columns refused for deleted rows":            1,
		"columns refused that the table has":          5,
		"commits":                                     76,
		"commits of nothing":                          15,
		"conflicts":                                   2,
		"crashes":                                     7,
		"cut-offs":                                    8,
		"damaged downloads":                           1,
		"deletes of a blob key":                       16,
		"deletes of a text key":                       2,
		"writes of a catch-up's spool to a full disk": 1,
		"damaged reads of a catch-up's spool":         1,
		"event catch_up of 5 commits or more":         10,
		"event catch_up from its spool":               10,
		"event catch_up from its spool in part":       1,
		"event catch_up/caught_up":                    17,
		"event commit/committed":                      71,
		"event commit/committed_and_stopped":          4,
		"event commit/empty":                          15,
		"event commit/not_committed":                  3,
		"event lease/lost/lost":                       2,
		"event lease/released/released":               24,
		"event lease/renewed/renewed":                 123,
		"event lease/renewed/unknown":                 18,
		"event lease/taken/taken":                     29,
		"event refusal/refused":                       628,
		"event stop/closed":                           42,
		"event stop/local_failure":                    4,
		"event unknown_outcome/renewal/lease_lost":    1,
		"event unknown_outcome/renewal/renewed":       7,
		"failed commits":                              3,
		"indexes created":                             11,
		"indexes dropped":                             1,
		"indexes refused":                             6,
		"instances closed and opened":                 12,
		"lost requests":                               36,
		"lost responses":                              33,
		"moves of a clock":                            124,
		"outages":                                     3,
		"pinned scans":                                6,
		"reads":                                       177,
		"reads refused by a clock":                    7,
		"refused reads":                               394,
		"refused upserts of NULL":                     6,
		"restarts after a crash":                      7,
		"restarts that recovered from WAL":            5,
		"rollbacks":                                   12,
		"scans by an index":                           3,
		"scans by the primary key":                    27,
		"slow ways":                                   69,
		"stops":                                       4,
		"timeouts that expired":                       362,
		"transactions abandoned":                      1,
		"transactions refused at start":               244,
		"upserts with NULL":                           29,
		"upserts with a blob key":                     4,
		"upserts with a text key":                     26,
		"upserts with the key -0.0":                   2,
		"writes applied late":                         3,
		"writes stuck":                                13,
	}

	// hammerReaches is what the 30 seeds of the default run of [hammerWorkload] must reach: a quarter
	// of what they reached on 2026-11-19. Until then the default run had 10 seeds, which reached 20
	// reads refused by a clock on 2026-11-18, 8 after each caller got a reader of its own, and none
	// after [core.DB.Reader] got its yield. That is chance and no change of the code: over 200 seeds
	// the workload reached 88 of them before the readers and 80 after, about 4 in 10 seeds, which is
	// less than the minimum of 5 that the 10 seeds had. On 2026-11-20 the scans with pins and bounds
	// moved the draws, and the 30 seeds reached none, so that minimum left the workload; over 200
	// seeds it then reached 102 of them. On 2026-11-26 the read of an object that an upload finds at
	// its key, and the check of the position of a read, moved the draws again, and the 30 seeds
	// reached no renewal of unknown outcome that was then found renewed, of which the minimum is 1,
	// while over 200 seeds the workload reached 21 of them. On 2026-11-27, after another merge of
	// main, the 30 seeds reached 4 of them again.
	hammerReaches = map[string]int64{
		"bounded scans backward":                     8,
		"bounded scans on a descending column":       8,
		"broken reads":                               1,
		"callers that gave up":                       71,
		"calls with no answer":                       28,
		"columns added":                              77,
		"columns added after changed rows":           20,
		"columns added with older rows":              36,
		"columns refused for deleted rows":           13,
		"columns refused for rows":                   12,
		"columns refused that the table has":         58,
		"commits":                                    485,
		"commits of nothing":                         90,
		"commits of unknown outcome":                 2,
		"conflicts":                                  38,
		"cut-offs":                                   7,
		"deletes of a blob key":                      85,
		"deletes of a text key":                      26,
		"deletes of the key -0.0":                    9,
		"event catch_up/caught_up":                   8,
		"event commit/committed":                     485,
		"event commit/empty":                         90,
		"event commit/not_committed":                 3,
		"event commit/unknown":                       2,
		"event lease/released/released":              15,
		"event lease/renewed/renewed":                6,
		"event lease/renewed/unknown":                6,
		"event lease/taken/taken":                    15,
		"event refusal/refused":                      171,
		"event stop/closed":                          15,
		"event unknown_outcome/commit/not_committed": 1,
		"event unknown_outcome/renewal/renewed":      1,
		"failed commits":                             3,
		"indexes created":                            58,
		"indexes dropped":                            21,
		"indexes refused":                            55,
		"lost requests":                              24,
		"lost responses":                             20,
		"outages":                                    3,
		"pinned scans":                               48,
		"reads":                                      971,
		"reads overtaken by a commit":                169,
		"refused reads":                              91,
		"refused upserts of NULL":                    23,
		"rollbacks":                                  66,
		"scans by an index":                          32,
		"scans by the primary key":                   147,
		"scans pinned to NULL":                       2,
		"slow ways":                                  47,
		"timeouts that expired":                      117,
		"transactions refused at start":              96,
		"upserts with NULL":                          145,
		"upserts with a blob key":                    87,
		"upserts with a text key":                    143,
		"upserts with the key -0.0":                  22,
		"writes applied late":                        9,
		"writes stuck":                               50,
	}

	// idleReaches is what the 20 seeds of the default run of [idling] must reach: a quarter of what
	// they reached on 2026-11-19, with the write transactions that an instance ended because it lost its
	// lease, which only this workload reaches often. On 2026-11-29 the random value in the header of
	// each commit object moved the draws, and the 20 seeds reached no failed catch-up, which left the
	// workload. Over 200 seeds the workload reached 16 of them, where it reached 20 before the change.
	// On 2026-12-26, with the renewals during a catch-up and the drops of columns merged, the 20 seeds
	// reached no bounded scan backward, which has no minimum here since: over 200 seeds they reached 11,
	// and 17 before, and the seeds of [singleWorkload] and [hammerWorkload] still must reach them.
	idleReaches = map[string]int64{
		"bounded scans on a descending column":            1,
		"broken reads":                                    7,
		"callers that gave up":                            126,
		"calls with no answer":                            94,
		"columns added":                                   13,
		"columns added after changed rows":                3,
		"columns added with older rows":                   6,
		"columns refused for deleted rows":                1,
		"columns refused for rows":                        2,
		"columns refused that the table has":              4,
		"commits":                                         70,
		"commits of nothing":                              11,
		"commits of unknown outcome":                      1,
		"conflicts":                                       10,
		"cut-offs":                                        47,
		"event catch_up/caught_up":                        10,
		"event commit/committed":                          70,
		"event commit/empty":                              11,
		"event commit/not_committed":                      2,
		"event commit/unknown":                            1,
		"event lease/lost/lost":                           9,
		"event lease/released/released":                   12,
		"event lease/renewed/conflict":                    2,
		"event lease/renewed/renewed":                     88,
		"event lease/renewed/unknown":                     220,
		"event lease/taken/taken":                         22,
		"event refusal/refused":                           551,
		"event stop/closed":                               15,
		"event transaction_ended/rolled_back":             5,
		"event unknown_outcome/commit/not_committed":      1,
		"event unknown_outcome/renewal/lease_lost":        9,
		"event unknown_outcome/renewal/renewed":           9,
		"failed commits":                                  2,
		"idle transactions ended for the lease":           5,
		"idle transactions left open ended for the lease": 5,
		"indexes created":                                 13,
		"indexes dropped":                                 2,
		"indexes refused":                                 9,
		"lost requests":                                   17,
		"lost responses":                                  11,
		"outages":                                         1,
		"pinned scans":                                    8,
		"reads":                                           230,
		"reads overtaken by a commit":                     5,
		"reads refused by a clock":                        92,
		"refused reads":                                   310,
		"refused upserts of NULL":                         6,
		"rollbacks":                                       10,
		"scans by an index":                               6,
		"scans by the primary key":                        28,
		"slow ways":                                       37,
		"timeouts that expired":                           458,
		"transactions refused at start":                   272,
		"upserts with NULL":                               16,
		"writes applied late":                             4,
		"writes stuck":                                    133,
	}

	// diskReaches is what the 20 seeds of the default run of [diskWorkload] must reach: a quarter of
	// what they reached on 2026-12-01, when the workload came. Over 1000 seeds it then reached each
	// kind of fault of the disk between 537 and 667 times, and a stop and an open again for nearly
	// each; the rest of what fired was met by a close or an open.
	// On 2026-12-01 half of the new nodes got a small page cache, whose draw moved the draws after
	// it, and the 20 seeds then reached 21 such nodes, 2 statements that failed for a failed write of
	// the cache, and 1 delete of the key -0.0, which keep a minimum of 1; over 200 seeds they
	// reached 182 nodes and 30 statements, of about 270 failed writes and full-disk writes, where
	// they had reached none of those statements before. A build of SQLite without the PRAGMA of the
	// small page cache reaches no such statement, and does not check its minimum: see
	// [pageCachePragma]. The same day the workload began to wait for the lease task after each stop
	// for the disk, and the 20 seeds reached 70 tries to release the lease after such a stop.
	diskReaches = map[string]int64{
		"bounded scans on a descending column":                 1,
		"broken reads":                                         14,
		"callers that gave up":                                 38,
		"calls with no answer":                                 13,
		"columns added":                                        13,
		"columns added after changed rows":                     4,
		"columns added with older rows":                        6,
		"columns refused for deleted rows":                     1,
		"columns refused for rows":                             1,
		"columns refused that the table has":                   6,
		"commits":                                              76,
		"commits of nothing":                                   20,
		"conflicts":                                            2,
		"crashes":                                              5,
		"cut-offs":                                             3,
		"deletes of a blob key":                                15,
		"deletes of a text key":                                1,
		"deletes of the key -0.0":                              1,
		"errors of a transaction that SQLite ended":            2,
		"event catch_up from its spool":                        14,
		"event catch_up from its spool in part":                2,
		"event catch_up/caught_up":                             16,
		"event catch_up/failed":                                2,
		"event checkpoint/checkpointed":                        72,
		"event checkpoint/failed":                              3,
		"event commit/committed":                               65,
		"event commit/committed_and_stopped":                   10,
		"event commit/empty":                                   20,
		"event commit/not_committed":                           4,
		"event lease/released/failed":                          2,
		"event lease/released/released":                        30,
		"event lease/renewed/renewed":                          54,
		"event lease/renewed/unknown":                          5,
		"event lease/taken/taken":                              34,
		"event refusal/refused":                                316,
		"event stop/closed":                                    21,
		"event stop/local_failure":                             18,
		"event unknown_outcome/renewal/renewed":                2,
		"failed commits":                                       4,
		"failed full-disk writes":                              4,
		"failed reads":                                         3,
		"failed spool reads":                                   1,
		"failed spool writes":                                  2,
		"failed syncs":                                         4,
		"failed writes":                                        3,
		"failed writes in a statement":                         1,
		"faults of the disk that did not fire":                 23,
		"indexes created":                                      12,
		"indexes refused":                                      7,
		"instances closed and opened":                          7,
		"lost requests":                                        13,
		"lost responses":                                       17,
		"nodes with a small page cache":                        5,
		"opens after a failed full-disk write":                 3,
		"opens after a failed read":                            3,
		"opens after a failed spool read":                      1,
		"opens after a failed spool write":                     2,
		"opens after a failed sync":                            4,
		"opens after a failed write":                           3,
		"outages":                                              1,
		"pinned scans":                                         6,
		"reads":                                                185,
		"reads overtaken by a commit":                          2,
		"refused reads":                                        198,
		"refused upserts of NULL":                              5,
		"restarts after a crash":                               5,
		"restarts that recovered from WAL":                     1,
		"rollbacks":                                            11,
		"scans by an index":                                    10,
		"scans by the primary key":                             27,
		"slow ways":                                            30,
		"stops":                                                18,
		"stops for a failed full-disk write":                   3,
		"stops for a failed read":                              3,
		"stops for a failed spool read":                        1,
		"stops for a failed spool write":                       2,
		"stops for a failed sync":                              4,
		"stops for a failed write":                             3,
		"timeouts that expired":                                164,
		"tries to release the lease after a stop for the disk": 17,
		"transactions refused at start":                        129,
		"upserts with NULL":                                    11,
		"upserts with a blob key":                              14,
		"upserts with a text key":                              11,
		"upserts with the key -0.0":                            2,
		"writes applied late":                                  2,
		"writes stuck":                                         6,
	}

	// diskIdleReaches is what the 20 seeds of the default run of [diskIdleWorkload] must reach: a
	// quarter of what they reached on 2026-12-01, when the workload came, and 1 for the releases and
	// the suspended scans that met the stop of the idler's own read, which they reached 3 and 2 times.
	// Over 1000 seeds the idlers then stopped their instance through the read of an idle read
	// transaction 3,197 times, and the calls after a stop were met 271 (a suspended scan) to 477 (a
	// scan) times each, and 2,983 rollbacks, of which 2,033 after the idler's own read, with the
	// transaction of the cache intact, and 824 after the instance had ended the transaction for the
	// lease; and between 85 (a suspended scan) and 119 (a scan) of the calls but the rollback came
	// after both the end for the lease and a stop. The 20 seeds reach no commit and 2 suspended scans
	// after both, which have no minimum: the planted bugs commitLeaseOverStop and scanLeaseOverStop,
	// which only such calls find, must be found four times in 200 seeds. The transactions abandoned,
	// which the 20 seeds reached 4 times, have no minimum, because a build of SQLite without the small
	// page cache reaches none: see [pageCachePragma]. Such a build runs other traces of the same seeds,
	// so a kind that the 20 seeds reach a few times may be missing from them: on 2026-12-24, when the
	// workload began to add columns, they reached 5 scans after both with the small page cache and none
	// without it, where 400 seeds reached 68 and 66. So only a build with the PRAGMA checks that minimum.
	// On 2026-12-25 the task that renews the lease during a catch-up moved the draws, and the seeds reached
	// no failed write in a statement, which has no minimum here since: over 200 seeds they reached 10, and
	// 14 before the change, and the seeds of [diskWorkload] still must reach one.
	diskIdleReaches = map[string]int64{
		"broken reads":                                         13,
		"callers that gave up":                                 94,
		"calls with no answer":                                 58,
		"columns added":                                        11,
		"columns added after changed rows":                     1,
		"columns added with older rows":                        3,
		"columns refused for deleted rows":                     1,
		"columns refused for rows":                             1,
		"columns refused that the table has":                   3,
		"commits":                                              21,
		"commits of nothing":                                   6,
		"conflicts":                                            9,
		"crashes":                                              5,
		"cut-offs":                                             60,
		"deletes of a blob key":                                8,
		"deletes of a text key":                                4,
		"errors of a transaction that SQLite ended":            112,
		"event catch_up from its spool":                        7,
		"event catch_up from its spool in part":                2,
		"event catch_up/caught_up":                             14,
		"event catch_up/failed":                                1,
		"event checkpoint/checkpointed":                        24,
		"event checkpoint/failed":                              1,
		"event commit/committed":                               19,
		"event commit/committed_and_stopped":                   2,
		"event commit/empty":                                   6,
		"event commit/not_committed":                           5,
		"event lease/lost/lost":                                12,
		"event lease/released/failed":                          5,
		"event lease/released/released":                        35,
		"event lease/renewed/conflict":                         2,
		"event lease/renewed/renewed":                          78,
		"event lease/renewed/unknown":                          174,
		"event lease/taken/taken":                              54,
		"event refusal/refused":                                318,
		"event stop/closed":                                    22,
		"event stop/local_failure":                             29,
		"event transaction_ended/rolled_back":                  11,
		"event unknown_outcome/renewal/lease_lost":             12,
		"event unknown_outcome/renewal/renewed":                15,
		"failed commits":                                       3,
		"failed full-disk writes":                              2,
		"failed reads":                                         4,
		"failed spool reads":                                   1,
		"failed spool writes":                                  1,
		"failed syncs":                                         1,
		"failed writes":                                        2,
		"faults of the disk that did not fire":                 31,
		"idle commit after a stop":                             1,
		"idle commit after its own stop":                       1,
		"idle keys after a stop":                               2,
		"idle keys after its own stop":                         1,
		"idle keys at their end after a stop":                  3,
		"idle keys at their end after its own stop":            2,
		"idle release after its own stop":                      1,
		"idle rollback after a stop":                           19,
		"idle rollback after its own stop":                     12,
		"idle rollback after the lease and a stop":             4,
		"idle rollback to after a stop":                        2,
		"idle rollback to after its own stop":                  1,
		"idle scan after a stop":                               3,
		"idle scan after its own stop":                         2,
		"idle scan after the lease and a stop":                 1,
		"idle statement after a stop":                          2,
		"idle statement after its own stop":                    1,
		"idle suspended scan after a stop":                     1,
		"idle suspended scan after its own stop":               1,
		"indexes created":                                      4,
		"indexes dropped":                                      1,
		"indexes refused":                                      3,
		"instances closed and opened":                          6,
		"lost requests":                                        20,
		"lost responses":                                       14,
		"nodes with a small page cache":                        5,
		"opens after a failed full-disk write":                 2,
		"opens after a failed read":                            22,
		"opens after a failed spool read":                      1,
		"opens after a failed spool write":                     1,
		"opens after a failed sync":                            1,
		"opens after a failed write":                           2,
		"outages":                                              1,
		"pinned scans":                                         3,
		"reads":                                                151,
		"reads refused by a clock":                             28,
		"refused reads":                                        206,
		"refused upserts of NULL":                              3,
		"restarts after a crash":                               5,
		"restarts that recovered from WAL":                     3,
		"rollbacks":                                            3,
		"scans by an index":                                    5,
		"scans by the primary key":                             17,
		"slow ways":                                            41,
		"stops":                                                29,
		"stops by the read of an idle read transaction":        18,
		"stops for a failed full-disk write":                   4,
		"stops for a failed read":                              40,
		"stops for a failed spool read":                        2,
		"stops for a failed spool write":                       2,
		"stops for a failed sync":                              2,
		"stops for a failed write":                             4,
		"timeouts that expired":                                238,
		"transactions refused at start":                        183,
		"tries to release the lease after a stop for the disk": 26,
		"upserts with NULL":                                    7,
		"upserts with a blob key":                              9,
		"upserts with a text key":                              11,
		"writes applied late":                                  2,
		"writes stuck":                                         87,
	}

	// lateReaches is what the 10 seeds of the default run of [lateWrites] must reach.
	lateReaches = map[string]int64{
		"bounded scans on a descending column":     1,
		"broken reads":                             14,
		"callers that gave up":                     192,
		"calls with no answer":                     79,
		"columns added":                            11,
		"columns added after changed rows":         3,
		"columns added with older rows":            6,
		"columns refused for deleted rows":         1,
		"columns refused for rows":                 2,
		"columns refused that the table has":       6,
		"commits":                                  72,
		"commits of nothing":                       12,
		"commits of unknown outcome":               3,
		"conflicts":                                14,
		"crashes":                                  5,
		"cut-offs":                                 31,
		"event catch_up/caught_up":                 8,
		"event catch_up/failed":                    2,
		"event commit/committed":                   72,
		"event commit/empty":                       12,
		"event commit/not_committed":               13,
		"event commit/unknown":                     3,
		"event lease/lost/lost":                    7,
		"event lease/released/released":            6,
		"event lease/renewed/conflict":             4,
		"event lease/renewed/renewed":              63,
		"event lease/renewed/unknown":              72,
		"event lease/taken/taken":                  15,
		"event refusal/refused":                    673,
		"event stop/closed":                        16,
		"event unknown_outcome/commit/lease_lost":  1,
		"event unknown_outcome/renewal/lease_lost": 5,
		"event unknown_outcome/renewal/renewed":    8,
		"failed commits":                           13,
		"indexes created":                          12,
		"indexes dropped":                          3,
		"indexes refused":                          8,
		"instances closed and opened":              6,
		"lost requests":                            31,
		"lost responses":                           24,
		"outages":                                  2,
		"pinned scans":                             5,
		"reads":                                    178,
		"reads overtaken by a commit":              1,
		"reads refused by a clock":                 8,
		"refused reads":                            410,
		"refused upserts of NULL":                  3,
		"restarts after a crash":                   5,
		"restarts that recovered from WAL":         2,
		"rollbacks":                                12,
		"scans by an index":                        7,
		"scans by the primary key":                 25,
		"slow ways":                                132,
		"timeouts that expired":                    509,
		"transactions refused at start":            263,
		"upserts with NULL":                        26,
		"writes applied late":                      11,
		"writes stuck":                             73,
	}
)

// tally of what happened in the runs of a workload.
type tally struct {
	runs, steps                                                                                           int
	endedTxs, keptEnded                                                                                   int64
	commits, emptyCommits, failedCommits, unknownCommits, cutCommits, rollbacks, abandoned, refusedWrites int64
	reads, refusedReads, expiredReads, overtakenReads, statements, stops, restarts, reopens               int64
	recoveries, recoveredFrames, mostFrames                                                               int64
	events                                                                                                map[string]int
	// trace counts the lines of the traces that contain each marker.
	trace map[string]int
	// landings counts the writes that the store held back, as [run.verifyLandings] does, and
	// landingSeeds the seeds that had at least one of each.
	landings, landingSeeds map[string]int
	// serveAfter is how long after the end of the workload an instance served, at most, and the seed
	// where it took longest.
	serveAfter time.Duration
	slowest    uint64
}

// markers of the trace that are counted: the faults of the store, what the harness did, and the
// keys of the other types that matter most.
var markers = map[string]string{
	"rows inserted":             "inserted: true <nil>",
	"inserts skipped":           "inserted: false <nil>",
	"upserts with the key -0.0": "upsert r-0,",
	"deletes of the key -0.0":   "delete r-0 from",
	"upserts with a text key":   `upsert "`,
	"upserts with a blob key":   "upsert x'",
	"deletes of a text key":     `delete "`,
	"deletes of a blob key":     "delete x'",
	"upserts with NULL":         "with NULL: <nil>",
	"refused upserts of NULL":   "takes none: invalid",
	"indexes created":           "created the index ",
	"columns added":             "added the column ",
	// Those with a value other than NULL for the rows that the table held, those on a table of which
	// the transaction had changed rows, and those that need a table without rows, on one that has some
	// and on one that the transaction emptied.
	"columns added with older rows":      "[older rows]",
	"columns added after changed rows":   "[changed rows]",
	"columns refused for rows":           core.ErrTableHasRows.Error(),
	"columns refused for deleted rows":   core.ErrTableEmptied.Error(),
	"columns refused that the table has": core.ErrColumnExists.Error(),
	// Those of a table with rows, and those on a table of which the transaction had changed rows.
	"columns dropped":                    "dropped the column ",
	"columns dropped with rows":          "[with rows]",
	"columns dropped after changed rows": "[rows changed]",
	"drops refused of a held column":     core.ErrColumnHeld.Error(),
	"indexes dropped":                    "dropped the index ",
	"indexes refused":                    "no index ",
	"scans by an index":                  "by its index ",
	"scans by the primary key":           "by its primary key",
	// The scans by a key that gave some rows of the table and not all, by what they exercised, and
	// the pins to NULL that gave rows: see [scanMarks].
	"pinned scans":                         "[pinned]",
	"scans pinned to NULL":                 "[pinned to NULL]",
	"bounded scans on a descending column": "[bounded descending]",
	"bounded scans backward":               "[bounded backward]",
	"lost requests":                        "was lost on its way to the store",
	"lost responses":                       "was lost on its way back",
	"calls with no answer":                 "no answer comes",
	"conflicts":                            "a conflict with another write in flight",
	"slow ways":                            "is slow on its way",
	"broken reads":                         "whose content breaks off",
	"cut-offs":                             "cut off for",
	"outages":                              "unreachable for",
	"writes stuck":                         "is stuck in the network",
	"writes applied late":                  "and is applied",
	"callers that gave up":                 "the caller gives up",
	"damaged downloads":                    "is damaged",
	"buggify points that fired":            " fires",
	"moves of a clock":                     " clock",
	"crashes":                              " crashes",
	"timeouts that expired":                " expires",
	// The faults of the disk that fired, the stops for them, and the opens after those stops, by
	// their kinds in [diskFaultKinds]: see [run.disk] and [run.stopped].
	"failed reads":                                "failed a read",
	"failed writes":                               "failed a write",
	"failed full-disk writes":                     "failed a full-disk write",
	"failed syncs":                                "failed a sync",
	"failed walk reads":                           "failed a walk read",
	"failed walk writes":                          "failed a walk write",
	"stops for a failed walk read":                "stopped for the failed walk read",
	"stops for a failed walk write":               "stopped for the failed walk write",
	"damaged reads of a catch-up's spool":         "gives a byte that was not written",
	"writes of a catch-up's spool to a full disk": "finds the disk full",
	"catch-ups whose spool found the disk full":   "catch_up.disk_full=true",
	"failed reads of a snapshot's spool":          "failed a snapshot read",
	"failed writes of a snapshot's spool":         "failed a snapshot write",
	"stops for a failed snapshot read":            "stopped for the failed snapshot read",
	"stops for a failed snapshot write":           "stopped for the failed snapshot write",
	"failed spool reads":                          "failed a spool read",
	"failed spool writes":                         "failed a spool write",
	"stops for a failed read":                     "stopped for the failed read",
	"stops for a failed write":                    "stopped for the failed write",
	"stops for a failed full-disk write":          "stopped for the failed full-disk write",
	"stops for a failed sync":                     "stopped for the failed sync",
	"stops for a failed spool read":               "stopped for the failed spool read",
	"stops for a failed spool write":              "stopped for the failed spool write",
	"opens after a failed read":                   "open again after the failed read",
	"opens after a failed write":                  "open again after the failed write",
	"opens after a failed full-disk write":        "open again after the failed full-disk write",
	"opens after a failed sync":                   "open again after the failed sync",
	"opens after a failed spool read":             "open again after the failed spool read",
	"opens after a failed spool write":            "open again after the failed spool write",
	"opens that failed for the disk":              "failed for the failed ",
	"faults of the disk that did not fire":        "did not fail the ",
	"failed reads that SQLite did not report":     "which SQLite did not report",
	"errors of a transaction that SQLite ended":   "the transaction of the cache has ended",
	// The nodes with a small page cache, and the statements that failed for a failed write of the
	// cache, which mostly they reach: see [workload.smallCaches].
	"nodes with a small page cache": "has a small page cache",
	"failed writes in a statement":  "failed for a failed write of the cache",
	// The instances that tried to release the lease after a stop for a fault of the disk, and those
	// whose lease task had not ended a minute after it: see [run.stopped].
	"tries to release the lease after a stop for the disk": "tried to release the lease after it stopped",
	"lease tasks that did not end after a stop":            "did not end within a minute of its stop",
	"restarts that recovered a commit whose sync failed":   "whose sync of the write-ahead log failed",
	// The stops that an idle caller made itself through its read transaction: see [run.idleTx].
	"stops by the read of an idle read transaction": "the read of the idle read transaction of",
}

// The markers of the calls of [idleCalls] that met a stop: after a stop by any task, after one by
// the idler's own read, so that the transaction of the cache was intact, and after the instance had
// ended the transaction for the lease.
func init() {
	for _, call := range idleCalls {
		markers["idle "+call+" after a stop"] = " at its " + call + ":"
		markers["idle "+call+" after its own stop"] = "met the stop of its read at its " + call + ":"
		markers["idle "+call+" after the lease and a stop"] = "after its end for the lease at its " + call + ":"
	}
}

// marks counts the lines of the trace that contain each marker.
func (s simulation) marks() map[string]int {
	marks := map[string]int{}
	for name, marker := range markers {
		marks[name] = s.count(marker)
	}
	return marks
}

// add the simulation of the seed, whose markers are marks.
func (y *tally) add(seed uint64, s simulation, marks map[string]int) {
	if y.events == nil {
		y.events, y.trace, y.landings, y.landingSeeds = map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}
	}
	o := s.outcome
	y.runs++
	y.steps += s.steps
	y.commits += o.commits.Load()
	y.emptyCommits += o.emptyCommits.Load()
	y.failedCommits += o.failedCommits.Load()
	y.unknownCommits += o.unknownCommits.Load()
	y.cutCommits += o.cutCommits.Load()
	y.rollbacks += o.rollbacks.Load()
	y.abandoned += o.abandonedWrites.Load()
	y.refusedWrites += o.refusedWrites.Load()
	y.reads += o.reads.Load()
	y.refusedReads += o.refusedReads.Load()
	y.expiredReads += o.expiredReads.Load()
	y.overtakenReads += o.overtakenReads.Load()
	y.statements += o.statements.Load()
	y.stops += o.stops.Load()
	y.restarts += o.restarts.Load()
	y.reopens += o.reopens.Load()
	y.endedTxs += o.endedTxs.Load()
	y.keptEnded += o.keptEnded.Load()
	y.recoveries += o.recoveries.Load()
	y.recoveredFrames += o.recoveredFrames.Load()
	y.mostFrames = max(y.mostFrames, o.mostFrames.Load())
	for kind, n := range o.events {
		y.events[kind] += n
	}
	for name, n := range marks {
		y.trace[name] += n
	}
	for kind, n := range o.landings {
		y.landings[kind] += n
		if n > 0 {
			y.landingSeeds[kind]++
		}
	}
	if o.serveAfter > y.serveAfter || o.serveAfter == y.serveAfter && seed < y.slowest {
		y.serveAfter, y.slowest = o.serveAfter, seed
	}
}

// reached is how often each kind of result, fault, and event happened, by a name: the counts of
// the outcomes, the markers of the traces, and the events of the instances, with "event " before
// their kind.
func (y *tally) reached() map[string]int64 {
	counts := map[string]int64{
		"commits":                                         y.commits,
		"commits of nothing":                              y.emptyCommits,
		"failed commits":                                  y.failedCommits,
		"commits of unknown outcome":                      y.unknownCommits,
		"commits cut off by a crash":                      y.cutCommits,
		"rollbacks":                                       y.rollbacks,
		"transactions abandoned":                          y.abandoned,
		"transactions refused at start":                   y.refusedWrites,
		"reads":                                           y.reads,
		"refused reads":                                   y.refusedReads,
		"reads refused by a clock":                        y.expiredReads,
		"reads overtaken by a commit":                     y.overtakenReads,
		"stops":                                           y.stops,
		"restarts after a crash":                          y.restarts,
		"instances closed and opened":                     y.reopens,
		"restarts that recovered from WAL":                y.recoveries,
		"idle transactions ended for the lease":           y.endedTxs,
		"idle transactions left open ended for the lease": y.keptEnded,
	}
	for name, n := range y.trace {
		counts[name] = int64(n)
	}
	for kind, n := range y.events {
		counts["event "+kind] = int64(n)
	}
	return counts
}

// sorted counts of a map, as text.
func sorted(counts map[string]int) string {
	var parts []string
	for name, n := range counts {
		parts = append(parts, fmt.Sprint(name, " ", n))
	}
	slices.Sort(parts)
	return strings.Join(parts, ", ")
}

func (y *tally) log(t *testing.T, w workload) {
	t.Helper()
	t.Logf("in the first run of each of %v seeds: %v steps, %v statements in write transactions, %v commits, %v commits of nothing, %v failed commits, %v of unknown outcome, %v cut off by a crash, %v rollbacks, %v transactions abandoned, %v refused at their start",
		y.runs, y.steps, y.statements, y.commits, y.emptyCommits, y.failedCommits, y.unknownCommits, y.cutCommits, y.rollbacks, y.abandoned, y.refusedWrites)
	t.Logf("%v reads of which %v were overtaken by a commit, %v refused reads of which %v for a lease that had run out by a clock, %v stops of an instance, %v restarts after a crash, %v instances closed and opened again while their callers ran",
		y.reads, y.overtakenReads, y.refusedReads, y.expiredReads, y.stops, y.restarts, y.reopens)
	t.Logf("%v restarts whose Open recovered commits from a write-ahead log that the file of the cache alone lacked, with %v frames in those logs, and %v in the largest",
		y.recoveries, y.recoveredFrames, y.mostFrames)
	t.Logf("in the traces: %v", sorted(y.trace))
	t.Logf("events of the instances: %v", sorted(y.events))
	if len(y.landings) > 0 {
		t.Logf("writes that the store held back, by what became of them: %v", sorted(y.landings))
		t.Logf("seeds with at least one of each: %v", sorted(y.landingSeeds))
	}
	t.Logf("an instance served at most %v after the end of the workload, in seed %v, where %v is the bound", y.serveAfter, y.slowest, w.liveness())
}

// The flags of the test binary that replay one seed of [TestSimulation], see [replaySeed], and of
// [TestTx_Savepoint_random], which reads only -replay.
var (
	replay         = flag.String("replay", "", "replay this one seed in TestSimulation and TestTx_Savepoint_random, and nothing else, and log its trace or its steps")
	replayWorkload = flag.String("workload", "single", "workload of the replay: single, inserts, full, hammer, late, idle, disk, disk-idle, snapshot, snapshot-disk, snapshot-stall, or snapshot-slow")
	replayBug      = flag.String("bug", "", "planted bug whose workload the replay runs")
	replayControl  = flag.Bool("control", false, "replay the control of the bug")
	replayClean    = flag.Bool("clean", false, "replay the workload of the bug without the bug")
)

// TestSimulation runs each workload in a parallel subtest, every seed twice. The hash of all its
// traces that each subtest logs is the same with -parallel 1. With the flag -replay, it replays
// that one seed instead: see [replaySeed]. With S4QL_TEST_SHARD, it runs only the workloads of that shard: see
// [testshard].
func TestSimulation(t *testing.T) {
	t.Parallel()
	if *replay != "" {
		replaySeed(t)
		return
	}
	tests := []struct {
		name     string
		workload workload
		// replay is the name of the workload for the flag -workload.
		replay string
		// seeds of the default run.
		seeds int
		// reaches is what the seeds of the default run must reach at least.
		reaches map[string]int64
	}{
		{name: "should log exactly the changes of inserts and upserts", workload: insertWorkload, replay: "inserts", seeds: 10, reaches: map[string]int64{"rows inserted": 1, "inserts skipped": 1, "upserts with NULL": 1}},
		{name: "should give the same trace when a seed is run twice, and no violations, with one instance", workload: singleWorkload, replay: "single", seeds: 40, reaches: singleReaches},
		{name: "should give the same trace when a seed is run twice, and no violations, with instances that compete, clocks that move, crashes, and buggify", workload: fullWorkload, replay: "full", seeds: 40, reaches: fullReaches},
		{name: "should give the same trace when a seed is run twice, and no violations, with callers that never pause", workload: hammerWorkload, replay: "hammer", seeds: 30, reaches: hammerReaches},
		{name: "should give the same trace when a seed is run twice, and no violations, with writes that land long after they were sent", workload: lateWrites(func(w *workload) {}), replay: "late", seeds: 10, reaches: lateReaches},
		{name: "should give the same trace when a seed is run twice, and no violations, with write transactions that sit idle while their instance is cut off", workload: idling(func(w *workload) {}), replay: "idle", seeds: 20, reaches: idleReaches},
		{name: "should give the same trace when a seed is run twice, and no violations, with a disk that fails reads, writes, and syncs of the cache, and of the spool files, and fills up", workload: diskWorkload, replay: "disk", seeds: 40, reaches: diskReaches},
		{name: "should give the same trace when a seed is run twice, and no violations, with write transactions that sit idle while a disk that fails stops their instance", workload: diskIdleWorkload, replay: "disk-idle", seeds: 40, reaches: diskIdleReaches},
		{name: "should give the same trace when a seed is run twice, and no violations, with snapshots, instances that compete, clocks that move, crashes, and buggify", workload: snapshotWorkload, replay: "snapshot", seeds: 30, reaches: snapshotReaches},
		{name: "should give the same trace when a seed is run twice, and no violations, with snapshots and a disk that fails", workload: snapshotDiskWorkload, replay: "snapshot-disk", seeds: 20, reaches: snapshotDiskReaches},
		{name: "should give the same trace when a seed is run twice, and no violations, with snapshots that take longer than their instance has the lease", workload: stalledSnapshots(3*time.Minute, handingBack), replay: "snapshot-stall", seeds: 20, reaches: snapshotStallReaches},
		{name: "should give the same trace when a seed is run twice, and no violations, with snapshots over links that are too slow for them", workload: slowSnapshots(9 * time.Second), replay: "snapshot-slow", seeds: 20, reaches: snapshotSlowReaches},
	}
	var names, subtests []string
	for _, test := range tests {
		names, subtests = append(names, test.name), append(subtests, testshard.Name(t.Name(), test.name))
	}
	costs, ok := testshard.CheckCosts(t, costsText, names, "race", "asan", "browser")
	if !ok {
		return
	}
	holds := testshard.Get(t).HoldsByCost(costs, testshard.Kind(), subtests)
	for i, test := range tests {
		if !holds[i] {
			continue
		}
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			n := seeds(t, test.seeds)
			hashes := map[string]bool{}
			all := sha256.New()
			var y tally
			var differing int
			start := time.Now()
			for seed := range n {
				first, second := simulate(t, seed, test.workload), simulate(t, seed, test.workload)
				if first.hash() != second.hash() {
					differing++
					t.Errorf("seed %v gave two different traces, at %v\nreplay it with: %v", seed, firstDifference(first.lines, second.lines), replayCommand(seed, "-workload", test.replay))
				}
				if v := first.violations(); len(v) > 0 {
					t.Errorf("seed %v: %v\nreplay it with: %v", seed, strings.Join(v, "; "), replayCommand(seed, "-workload", test.replay))
				}
				hashes[first.hash()] = true
				all.Write([]byte(first.hash()))
				y.add(seed, first, first.marks())
			}
			elapsed := time.Since(start)
			t.Logf("%v seeds, each run twice: %v pairs differed; %v distinct traces", n, differing, len(hashes))
			y.log(t, test.workload)
			// The other subtests run at the same time, so this is no measure of speed.
			t.Logf("%v runs in %v, %.0f runs per second", 2*n, elapsed.Round(time.Millisecond), float64(2*n)/elapsed.Seconds())
			// The hash depends only on the code and the seeds, so it can be compared between machines.
			t.Logf("hash of all traces: %x", all.Sum(nil))
			is.Equal(t, 0, differing)
			is.Equal(t, int(n), len(hashes), "two seeds gave the same trace")
			for name, least := range test.reaches {
				if least < 1 {
					t.Errorf("the minimum of %q is %v, so it checks nothing: raise it or drop it, and say where the kind is still required", name, least)
				}
			}
			// The seeds are 0 to n-1, so more seeds than the default run reach at least as much.
			if n < uint64(test.seeds) {
				t.Logf("NOT CHECKED: what the workload reached, because %v seeds are fewer than the %v of the default run", n, test.seeds)
				return
			}
			reached := y.reached()
			var short bool
			for _, name := range slices.Sorted(maps.Keys(test.reaches)) {
				if name == "failed writes in a statement" && !pageCachePragma {
					t.Logf("NOT CHECKED: %q, because this build of SQLite has no small page cache, without which a statement does not write", name)
					continue
				}
				if name == "nodes with a small page cache" && !pageCachePragma {
					t.Logf("NOT CHECKED: %q, because this build of SQLite has no PRAGMA to give a node a small page cache", name)
					continue
				}
				if name == "idle scan after the lease and a stop" && !pageCachePragma {
					t.Logf("NOT CHECKED: %q, reached %v times, because this build of SQLite has no small page cache, without which the seeds run other traces, and the few of the default run may miss this rare kind", name, reached[name])
					continue
				}
				if least := test.reaches[name]; reached[name] < least {
					short = true
					t.Errorf("the workload reached %q %v times, and must reach it %v times at least", name, reached[name], least)
				}
			}
			if short {
				// The minimums by the rule above, from this run, for a change that is meant to move them.
				var minimums strings.Builder
				for _, name := range slices.Sorted(maps.Keys(reached)) {
					if reached[name] >= 4 {
						fmt.Fprintf(&minimums, "\t%q: %v,\n", name, reached[name]/4)
					}
				}
				t.Logf("the minimums from this run:\n%v", minimums.String())
			}
			if test.workload.faults.Long > 0 {
				// Writes of both kinds land long after they were sent, after another node took the lease,
				// in at least a quarter of the seeds, and after other nodes took it twice, and after
				// another node committed. A late create of a commit object is applied when its
				// transaction failed, and refused when an attempt after it was applied.
				for _, kind := range []string{"manifest swaps", "commit objects"} {
					for _, what := range []string{"after other nodes took the lease twice", "after a commit of another node", "later than LateBy allows"} {
						is.True(t, y.landingSeeds[kind+" "+what] > 0, "no seed had "+kind+" that landed "+what)
					}
					is.True(t, 4*y.landingSeeds[kind+" after another node took the lease"] >= int(n), "too few seeds had "+kind+" that landed after another node took the lease")
				}
				is.True(t, y.landings["commit objects applied"] > 0 && y.landings["commit objects refused"] > 0, "no late create of a commit object was applied, or none was refused")
			}
		})
	}
}

// replaySeed runs the one seed of the flag -replay, with the workload of the flag -workload, and
// logs its whole trace. The flag -bug names a planted bug by its name in [plantedBugs], to run its
// workload instead, with -control to run the control of that bug, or -clean to run the workload
// without the bug. [replayCommand] gives the command.
func replaySeed(t *testing.T) {
	t.Helper()
	seed, err := strconv.ParseUint(*replay, 10, 64)
	is.NotError(t, err)

	w := replayWork(t, *replayWorkload)
	if name := *replayBug; name != "" {
		i := slices.IndexFunc(plantedBugs, func(b plantedBug) bool { return b.bug == name })
		is.True(t, i >= 0, "no planted bug is named "+name)
		w = plantedBugs[i].workload
		if *replayControl {
			is.True(t, plantedBugs[i].control != nil, "the bug "+name+" has no control")
			w = *plantedBugs[i].control
		}
		if *replayClean {
			w.options = w.options.Unplanted()
		}
	}

	s := simulate(t, seed, w)
	t.Logf("seed %v: %v steps, hash %v, trace:\n%v", seed, s.steps, s.hash(), strings.Join(s.lines, "\n"))
	is.EqualSlice(t, nil, s.violations())
}

func replayWork(t *testing.T, name string) workload {
	t.Helper()
	w := singleWorkload
	switch name {
	case "single":
	case "inserts":
		w = insertWorkload
	case "full":
		w = fullWorkload
	case "hammer":
		w = hammerWorkload
	case "late":
		w = lateWrites(func(*workload) {})
	case "idle":
		w = idling(func(*workload) {})
	case "disk":
		w = diskWorkload
	case "disk-idle":
		w = diskIdleWorkload
	case "snapshot":
		w = snapshotWorkload
	case "snapshot-disk":
		w = snapshotDiskWorkload
	case "snapshot-stall":
		w = stalledSnapshots(3*time.Minute, handingBack)
	case "snapshot-slow":
		w = slowSnapshots(9 * time.Second)
	default:
		t.Fatalf("no workload is named %v", name)
	}
	return w
}

// replayCommand is the command that replays the seed with [replaySeed], with the flags that choose
// the workload, such as "-workload", "full", and the race detector or the address sanitizer if the
// test binary has one.
func replayCommand(seed uint64, flags ...string) string {
	var mode string
	if raceEnabled {
		mode = "-race "
	}
	if asanEnabled {
		mode = "-asan "
	}
	return "go test " + mode + "-run '^TestSimulation$' -v ./internal/core/ -replay " + fmt.Sprint(seed) + " " + strings.Join(flags, " ")
}

// plantedBug that the checks must find.
type plantedBug struct {
	// bug is the name of the field of the core's planted bugs.
	bug  string
	name string
	// workload that finds the bug, with the bug planted.
	workload workload
	// control is the same workload without the one ability that the bug needs, with which no seed
	// may find it.
	control *workload
	// symptoms of the bug: every seed that finds anything must find a violation with one of them.
	symptoms []string
	// smallCache says that only a small page cache reaches the bug, which a build of SQLite without
	// its PRAGMA does not have: see [pageCachePragma].
	smallCache bool
}

// plant the bug with the given name in a copy of w.
func plant(w workload, bug string) workload {
	w.options.Plant(bug)
	return w
}

// competing is a workload aimed at the rules of the lease: two instances that compete for it, with
// every fault of the store, and no clock faults, crashes, buggify, or damaged downloads, changed
// by change. Its callers run 30 transactions each, every instance gets the faults of a clock that
// change asks for, and a client is cut off more often and for longer than a lease lasts, because
// a lease is lost to another instance only while its holder cannot renew it.
func competing(change func(w *workload)) workload {
	w := fullWorkload
	w.instances, w.ops, w.faulty = 2, 30, 100
	w.clocks, w.crashes, w.closes, w.buggify, w.damaged, w.hold = 0, 0, 0, false, 0, 0
	w.spoolLimits, w.damagedSpool, w.fullSpool = nil, 0, 0
	w.think = 6 * time.Second
	w.faults.CutOff, w.faults.CutOffFor = 0.02, 2*time.Minute
	change(&w)
	return w
}

// unknownOutcomes is a workload aimed at the rules of a manifest swap whose outcome is unknown:
// one instance whose callers give up before a request to the store times out, and a store that
// loses many requests and answers, and delivers most of the writes that it lost later.
// idling is the workload of instances that compete for the lease, with an idler on each, whose
// write transactions sit idle while the instance is cut off from the store: see [run.idler].
func idling(change func(w *workload)) workload {
	w := competing(func(w *workload) {})
	w.idlers, w.idle = 1, time.Minute
	change(&w)
	return w
}

func unknownOutcomes(change func(w *workload)) workload {
	w := singleWorkload
	w.ops, w.think, w.timeout = 30, 5*time.Second, 4*time.Second
	w.faults.LostRequest, w.faults.LostResponse, w.faults.Hang = 0.1, 0.1, 0.5
	w.faults.Late, w.faults.LateBy = 0.8, 30*time.Second
	change(&w)
	return w
}

// lateWrites is a workload aimed at writes that land long after they were sent: three instances
// that compete for the lease, with crashes and restarts, instances that are closed and opened
// again, and clients that are cut off for longer than a lease lasts, and a store that holds back
// most of the writes that it loses or whose callers gave up, half of them for up to 15 minutes,
// changed by change. The callers run for about 15 minutes, so that a write of one holder lands
// after others took the lease and committed, both a swap of the manifest and a create of a commit
// object, and [run.verifyLandings] counts how often.
func lateWrites(change func(w *workload)) workload {
	w := competing(func(w *workload) {})
	w.instances, w.crashes, w.closes = 3, 2, 1
	w.ops, w.think, w.timeout = 40, 30*time.Second, 10*time.Second
	w.faults.Slow = 0.05
	w.faults.Late, w.faults.AfterCrash, w.faults.Long, w.faults.LongBy = 0.8, 0.8, 0.5, 15*time.Minute
	change(&w)
	return w
}

// stalledSnapshots is a workload aimed at a snapshot that takes long: two instances that compete for the
// lease, and write a snapshot every three commits that waits for the stall before it reads each table, so
// that callers commit meanwhile, and other instances take the lease and write snapshots of their own.
func stalledSnapshots(stall time.Duration, change func(w *workload)) workload {
	w := snapshotting(competing(func(w *workload) {}))
	w.writes = 60
	w.stalls = map[string]time.Duration{"core: a snapshot before a table": stall}
	change(&w)
	return w
}

// handingBack changes a workload of two instances so that the lease often goes from the first, which stalls, to
// the second, and back.
func handingBack(w *workload) {
	w.stalled = "a"
	w.ops, w.think = 60, 10*time.Second
	w.durations = []time.Duration{20 * time.Second}
	w.faults.CutOff, w.faults.CutOffFor = 0.04, time.Minute
}

// slowSnapshots is a workload aimed at a snapshot whose uploads move and take long: two instances that compete for the
// lease, and write a snapshot every three commits over links that take the given time for ten bytes of it, while
// callers commit. The log may have 40 frames, or as many as the database has pages if they are more, before a snapshot is
// given up. It grows on until the next commit sees it, so the check is at 200.
func slowSnapshots(upload time.Duration) workload {
	w := snapshotting(competing(func(w *workload) {}))
	w.writes, w.ops = 80, 60
	w.upload, w.logFrames = upload, 200
	w.options.SnapshotLog(40)
	w.options.CheckpointAfter(4)
	return w
}

// opening is a workload aimed at the open from a snapshot, changed by change: instances that compete for the
// lease, and are closed and opened again on an empty cache, with a snapshot every three commits, and the given
// share of the downloads of its objects damaged, in a thousand.
func opening(damaged int, change func(w *workload)) workload {
	w := snapshotting(walking(func(w *workload) {}))
	w.closes, w.emptied, w.damagedSnapshots = 6, 100, damaged
	change(&w)
	return w
}

// withoutSnapshots changes a workload so that its instances write none.
func withoutSnapshots(w *workload) {
	w.options.SnapshotCommits = 0
}

// calm is a workload on a store without faults.
func calm(w workload) workload {
	w.faults = simstore.Faults{}
	return w
}

// busyReads is the workload in which every third read of the position of the cache by a read connection finds the
// cache locked.
func busyReads(w workload) workload {
	w.busyReads = true
	w.options.BusyPositions(3)
	return w
}

// stalledReads is the workload in which each read waits for a second between the call that fixes its state and its first
// look at a row, so that the writers often commit in between.
func stalledReads(w workload) workload {
	w.stalls = map[string]time.Duration{"core: a read before the check of the lease": time.Second}
	return w
}

// Symptoms of planted bugs, as parts of the texts of violations.
const (
	// stale: a read missed a commit that was acknowledged before it started.
	stale = "which was acknowledged before it started"
	// early: an instance took the lease before the manifest had stood still for long enough.
	early = "takes the lease of a holder"
	// unsettled: a read missed a commit that had returned with an unknown outcome before it started.
	unsettled = "had returned with an unknown outcome before it started"
)

// plantedBugs that the checks must find. Each holds the workload that finds the bug. A bug that
// needs one ability of the harness or one fault also holds a control: the same workload without it,
// with which no seed may find the bug.
var plantedBugs = []plantedBug{
	{
		bug:      "setDropped",
		name:     "a set of keys that loses a key when it moves to a temporary table",
		workload: plant(insertWorkload, "setDropped"),
		symptoms: []string{"the set of keys of"},
	},
	{
		bug:      "setReversed",
		name:     "a set of keys in the reverse order in memory",
		workload: plant(insertWorkload, "setReversed"),
		symptoms: []string{"the set of keys of"},
	},
	{
		bug:  "replayIndexKept",
		name: "a replay that keeps an old index entry",
		workload: func() workload {
			w := calm(singleWorkload)
			w.indexed = true
			return plant(w, "replayIndexKept")
		}(),
		symptoms: []string{"the replay of the whole log into an empty cache gave at commit"},
	},
	{
		bug:      "insertForgotten",
		name:     "a successful insert missing from the commit",
		workload: plant(insertWorkload, "insertForgotten"),
		// Seed 11 reads two inserted rows that the log lacks at commit 2.
		// In seed 46 the delete of the unrecorded insert leaves a delete of an absent key.
		// In seed 750 adding n2 after the insert fails as if a row had been deleted.
		symptoms: []string{"add column: the transaction deleted rows of the table", "is no net effect: it deletes the row", "a read saw at commit", "with the changes", "was acknowledged, and the log does not have it"},
	},
	{
		bug:      "insertIgnored",
		name:     "a skipped insert recorded in the commit",
		workload: plant(insertWorkload, "insertIgnored"),
		// Seed 4 commits only the ignored row. The model expects no commit at all.
		symptoms: []string{"with the changes", "which changed nothing"},
	},
	{
		// The load leaves the position at the start of the log, so a commit object from before the snapshot meets
		// what the snapshot has: mostly the first one, which creates a table that is there already.
		bug:      "loadThenAll",
		name:     "a load of a snapshot after which the commits before it are applied again",
		workload: plant(opening(0, func(*workload) {}), "loadThenAll"),
		control:  new(plant(opening(0, withoutSnapshots), "loadThenAll")),
		symptoms: []string{": the log is broken: it "},
	},
	{
		// It takes a download of a part that fails after a row of it is loaded: one of damaged bytes that still
		// read as rows, or one that breaks off after a batch.
		bug:      "loadPartTwice",
		name:     "a part of a snapshot whose rows stay when its download fails, and are loaded twice",
		workload: plant(opening(200, func(*workload) {}), "loadPartTwice"),
		control:  new(plant(opening(200, withoutSnapshots), "loadPartTwice")),
		// Where the damage gave a row another key (seeds 55 and 61), the row stays beside those that are loaded
		// afterwards, and shows wherever the table is read, as in the next snapshot (seed 835).
		symptoms: []string{"a snapshot cannot be used, which no fault explains: ", "a read saw at commit", "a transaction scanned ", " holds at commit ", " does not hold what the log does, but "},
	},
	{
		// It takes a part whose downloads are damaged twice in a row.
		bug:      "fallbackFromCommit",
		name:     "a snapshot that cannot be used, after which only the commits after it are applied",
		workload: plant(opening(400, func(*workload) {}), "fallbackFromCommit"),
		control:  new(plant(opening(400, withoutSnapshots), "fallbackFromCommit")),
		// Where the snapshot is of the head, no commit is left to apply, and the cache stays empty (seed 66), so
		// that the commits of the instance are refused (seed 298).
		symptoms: []string{"a catch-up found the cache at another position than its own", ", where this instance has it at ", fmt.Sprint(", and the transaction began at ", format.EmptyLog)},
	},
	{
		// Every snapshot with a part is named too early, so the first one of a run is found.
		bug:      "namedEarly",
		name:     "a manifest that names a snapshot before its last part is stored",
		workload: plant(stalledSnapshots(0, func(*workload) {}), "namedEarly"),
		control:  new(plant(stalledSnapshots(0, func(w *workload) { w.options.SnapshotCommits = 0 }), "namedEarly")),
		symptoms: []string{"names a snapshot that is not whole"},
	},
	{
		// It takes an instance that loses the lease while it writes a snapshot, and has it back before it
		// names that, and another that wrote a newer one in between. So only one of the two is slow, the leases are
		// short, and each client is often cut off for as long as a lease and the wait after it.
		bug:      "namedOverOther",
		name:     "a snapshot that is named over the newer one of another instance",
		workload: plant(stalledSnapshots(3*time.Minute, handingBack), "namedOverOther"),
		control: new(plant(stalledSnapshots(3*time.Minute, func(w *workload) {
			handingBack(w)
			w.options.SnapshotCommits = 0
		}), "namedOverOther")),
		symptoms: []string{"names a snapshot of commit"},
	},
	{
		// The log grows for as long as a snapshot is on its way, so the links are slow, and never stall.
		bug:      "snapshotKept",
		name:     "a snapshot that is never given up, however long the write-ahead log grows meanwhile",
		workload: plant(slowSnapshots(9*time.Second), "snapshotKept"),
		control:  new(plant(slowSnapshots(0), "snapshotKept")),
		symptoms: []string{"the write-ahead log of a cache has"},
	},
	{
		// It takes a commit between two tables of a snapshot, that changes one that is still to be read.
		bug:      "snapshotUnpinned",
		name:     "a snapshot whose every table is read in a transaction of its own",
		workload: plant(stalledSnapshots(10*time.Second, func(*workload) {}), "snapshotUnpinned"),
		control:  new(plant(stalledSnapshots(10*time.Second, func(w *workload) { w.options.SnapshotCommits = 0 }), "snapshotUnpinned")),
		// The decoder finds rows of a later commit, and the write of a part refuses rows whose table has got or
		// lost a column since its schema was read.
		symptoms: []string{"does not hold what the log does", "a snapshot failed on an instance that goes on"},
	},
	{
		// A renewal is in flight together with a commit only if it is sent while callers commit,
		// which they do every few seconds, so that a renewal is seldom due after 20 seconds. So the
		// lease is renewed a second after the last renewal. A renewal whose outcome is unknown sends
		// its manifest again, from the version that it reads under the lock; under the bug, a commit's
		// swap can land while the earlier send is out, and the resend then swaps the manifest without
		// that commit over it, as seed 411 does.
		bug:  "renewOutsideLock",
		name: "a renewal that swaps the manifest outside the lock",
		workload: plant(func() workload {
			w := singleWorkload
			w.options.RenewAfter = time.Second
			return w
		}(), "renewOutsideLock"),
		symptoms: []string{"lost the lease", "and the transaction began at", "the head of the log went back", "was acknowledged, and the log does not have it"},
	},
	{
		// Without faults, a commit never fails, so the cache is ahead of the log only while a commit
		// is on its way, and only a read at that moment finds the bug.
		bug:      "cacheFirst",
		name:     "a commit that reaches the cache before the manifest",
		workload: plant(calm(singleWorkload), "cacheFirst"),
		symptoms: []string{"which the log does not hold"},
	},
	{
		// The commit that the read missed can be one of unknown outcome, as in seed 493: the instance reads
		// through a wall clock that stands, 40 seconds after another instance took the lease and committed.
		bug:  "wallOnly",
		name: "a read that checks the lease against the wall clock only",
		workload: plant(competing(func(w *workload) {
			w.clocks = wallBackward | stopWall
		}), "wallOnly"),
		control: new(plant(competing(func(w *workload) {
			w.clocks, w.unmoved = wallBackward|stopWall, true
		}), "wallOnly")),
		symptoms: []string{stale, unsettled},
	},
	{
		bug:  "monotonicOnly",
		name: "a read that checks the lease against the monotonic clock only",
		workload: plant(competing(func(w *workload) {
			w.clocks = stopMonotonic
		}), "monotonicOnly"),
		control: new(plant(competing(func(w *workload) {
			w.clocks, w.unmoved = stopMonotonic, true
		}), "monotonicOnly")),
		symptoms: []string{stale},
	},
	{
		// A lease that is not released is left only by a holder that crashed, or one that could not
		// release it, which a store without faults never causes.
		bug:  "takeoverAfterRelease",
		name: "an instance that takes over a lease only after a release",
		workload: plant(func() workload {
			w := calm(singleWorkload)
			w.crashes = 1
			return w
		}(), "takeoverAfterRelease"),
		control:  new(plant(calm(singleWorkload), "takeoverAfterRelease")),
		symptoms: []string{"no instance serves", "the replay of the whole log"},
	},
	{
		// A renewal without a new salt writes the bytes of the manifest that it replaces only if the
		// holder's wall clock shows the same time as at that write, so the bug needs a wall clock that
		// stands still. A commit in between writes other bytes, so few transactions write.
		bug:  "keepSalt",
		name: "a renewal that writes no new salt",
		workload: plant(competing(func(w *workload) {
			w.clocks, w.writes = stopWall, 10
		}), "keepSalt"),
		control: new(plant(competing(func(w *workload) {
			w.clocks, w.writes, w.unmoved = stopWall, 10, true
		}), "keepSalt")),
		symptoms: []string{stale, early, "a version that it had before"},
	},
	{
		// The wait of the bug succeeds against a live holder only if it ends before the holder's next
		// write, so the instance with the shorter lease watches a holder that renews every 60 seconds.
		// With leases of one duration, the bug waits as long as the design does, so its control shows
		// only that the workload finds nothing else.
		bug:  "ownDuration",
		name: "an instance that waits for its own lease duration, and not for the holder's",
		workload: plant(competing(func(w *workload) {
			w.durations = []time.Duration{10 * time.Second, 90 * time.Second}
		}), "ownDuration"),
		control: new(plant(competing(func(w *workload) {
			w.durations = []time.Duration{30 * time.Second, 30 * time.Second}
		}), "ownDuration")),
		symptoms: []string{stale, early},
	},
	{
		// The bug shows when the manifest changes during the wait. With one node, an instance that
		// waits for the lease waits for a holder that crashed, whose manifest changes only if a write
		// that it sent arrives late.
		bug:      "lateVersion",
		name:     "an instance that swaps against the version it read last, and not the one it watched",
		workload: plant(competing(func(w *workload) {}), "lateVersion"),
		control: new(plant(competing(func(w *workload) {
			w.instances, w.crashes, w.faults.Late, w.faults.AfterCrash = 1, 1, 0, 0
		}), "lateVersion")),
		symptoms: []string{stale, early},
	},
	{
		// Only an answer that comes late after the store applied the swap makes the lease of the bug
		// outlast the wait of another instance, which starts when it reads the swap. So the answers are
		// often slow, a request waits for its answer for longer than they are, and the leases are short
		// enough for the wait to end before a slow answer comes. An instance also learns late of a swap
		// whose answer was lost, which every cut-off can cause, so no fault can be taken away that
		// leaves the takeovers and takes the late answers, and the bug has no control. A workload
		// without takeovers, of one instance, could not find it, so it would be no control. Every
		// seed that finds the bug runs again without it, which shows that it finds nothing else.
		bug:  "leaseFromAnswer",
		name: "a holder that counts its lease from the answer to a swap",
		workload: plant(competing(func(w *workload) {
			w.faults.Slow, w.options.StoreTimeout = 0.1, time.Minute
			w.durations = []time.Duration{10 * time.Second}
		}), "leaseFromAnswer"),
		symptoms: []string{stale},
	},
	{
		bug:  "ignoreCacheError",
		name: "a commit that ignores a failure of the cache after the manifest swap",
		workload: plant(func() workload {
			w := singleWorkload
			w.buggify = true
			return w
		}(), "ignoreCacheError"),
		control:  new(plant(singleWorkload, "ignoreCacheError")),
		symptoms: []string{stale, "a read saw at commit", "the cache of", "began at the position", "on top of", "the instance stopped"},
	},
	{
		// A sync of the cache fails only where the workload makes it fail. With synchronous = full,
		// SQLite syncs the file of the cache only at a checkpoint that copies the whole log, and the
		// write-ahead log at every commit and at a checkpoint that copies frames; the bug leaves the
		// error of a commit alone, so only a fault that a checkpoint meets finds it. The VFS of faultvfs fails the sync and changes nothing else, so
		// the bug leaves no wrong page behind, and the one thing that it changes is that the instance
		// does not stop. The control has syncs and no faults.
		bug:  "ignoreCheckpointError",
		name: "a checkpoint whose error is ignored, as SQLite's automatic checkpoint ignores it",
		workload: plant(func() workload {
			w := singleWorkload
			w.syncs, w.syncFaults = true, 2
			return w
		}(), "ignoreCheckpointError"),
		control: new(plant(func() workload {
			w := singleWorkload
			w.syncs = true
			return w
		}(), "ignoreCheckpointError")),
		symptoms: []string{"syncs, and the instance did not stop for it"},
	},
	{
		// A swap has an unknown outcome only if the store or the network fails.
		bug:      "ackUnknown",
		name:     "a commit that is acknowledged before the outcome of its swap is known",
		workload: plant(unknownOutcomes(func(w *workload) {}), "ackUnknown"),
		control:  new(plant(calm(unknownOutcomes(func(w *workload) {})), "ackUnknown")),
		symptoms: []string{"was acknowledged, and the log does not have it", "which the log does not hold", "and the transaction began at", stale},
	},
	{
		// A read of an unchanged manifest is wrong about a swap only if the swap arrives after the
		// read, which a write does that is stuck in the network.
		bug:      "settleByRead",
		name:     "a commit counted as not committed after a read of an unchanged manifest, without the swap that rules it out",
		workload: plant(unknownOutcomes(func(w *workload) {}), "settleByRead"),
		control: new(plant(unknownOutcomes(func(w *workload) {
			w.faults.Late = 0
		}), "settleByRead")),
		symptoms: []string{unsettled, "lost the lease"},
	},
	{
		bug:      "serveUnknown",
		name:     "an instance that goes on serving after a commit returned with an unknown outcome",
		workload: plant(unknownOutcomes(func(w *workload) {}), "serveUnknown"),
		control:  new(plant(calm(unknownOutcomes(func(w *workload) {})), "serveUnknown")),
		symptoms: []string{unsettled},
	},
	{
		// The log is looked at only when another instance has taken the lease while a commit still
		// waits for its outcome, which takes longer than a lease lasts: so the callers wait for longer,
		// the answer to a swap is often lost, and a client is often cut off. A lease is lost only to
		// another instance, so a workload of one instance could not find the bug, and would be no
		// control; the bug has none. Every seed that finds it runs again without it.
		bug:  "lostMeansFailed",
		name: "a commit counted as not committed because the lease was lost, without a look at the log",
		workload: plant(competing(func(w *workload) {
			w.writes, w.timeout, w.faults.LostResponse, w.faults.CutOff = 70, 100*time.Second, 0.2, 0.05
		}), "lostMeansFailed"),
		symptoms: []string{"whose commit failed"},
	},
	{
		// Replay keeps a part of a commit object only if the commit object breaks off. A download
		// has five minutes, so that none ends because its time is up. The content of a download also
		// breaks off when its client is cut off or the store is out of reach while it is read, which
		// happens when replay renews the lease between two changes. So the control has neither, and
		// its catch-ups are those after the crash.
		bug:  "replayCommitsEarly",
		name: "a replay that commits before the reader has reported the end",
		workload: plant(competing(func(w *workload) {
			w.faults.BrokenRead, w.options.ObjectTimeout, w.crashes, w.options.CatchUpSpoolLimit = 0.3, 5*time.Minute, 1, 1
		}), "replayCommitsEarly"),
		control: new(plant(competing(func(w *workload) {
			w.faults.BrokenRead, w.faults.CutOff, w.faults.Outage, w.options.ObjectTimeout, w.crashes, w.options.CatchUpSpoolLimit = 0, 0, 0, 5*time.Minute, 1, 1
		}), "replayCommitsEarly")),
		// A part of the first commit object that is kept in a cache at the empty log makes the open
		// after a crash refuse the cache.
		symptoms: []string{"the cache of", "the instance stopped", "a read saw at commit", "the replay of the whole log", "it records no commit object"},
	},
	{
		bug:      "keyTwice",
		name:     "a commit object that lists a key twice",
		workload: plant(calm(singleWorkload), "keyTwice"),
		symptoms: []string{"is no net effect"},
	},
	{
		// The commit object then leaves a change out. A key that the transaction touches again is taken for one that it
		// touches first, so the commit object can delete a row that was never there, before which the log of the model
		// ends, as in seed 94, and a table that had no row counts as one whose rows it deleted, as in seed 130.
		bug:      "heldDropped",
		name:     "a transaction that forgets a key that it touched when the keys go from memory to a temporary table",
		workload: plant(calm(singleWorkload), "heldDropped"),
		symptoms: []string{"with the changes", "a read saw at commit", "the cache of", "was acknowledged, and the log does not have it", "the replay of the whole log", "which the log does not hold", "add column: the transaction deleted rows of the table"},
	},
	{
		bug:      "heldReversed",
		name:     "a commit object that holds the rows of a table that were in memory from the last key to the first",
		workload: plant(calm(singleWorkload), "heldReversed"),
		symptoms: []string{"with the changes", "is no net effect"},
	},
	{
		bug:      "heldStale",
		name:     "a transaction that holds the row that it wrote first for a key, and commits that one",
		workload: plant(calm(singleWorkload), "heldStale"),
		symptoms: []string{"with the changes", "a read saw at commit", "the cache of", "the replay of the whole log"},
	},
	{
		// The cache then holds the old value where the commit object holds the new one, or both the old one where the
		// commit object is read back from the cache, as in seed 1.
		bug:      "columnKept",
		name:     "an update that leaves out a column of an index whose value changes",
		workload: plant(calm(singleWorkload), "columnKept"),
		symptoms: []string{"a read saw at commit", "the cache of", "with the changes", "a transaction read the row ", "a transaction scanned ", "the replay of the whole log"},
	},
	{
		bug:      "blobCut",
		name:     "a commit object that cuts a blob at its first zero byte",
		workload: plant(calm(singleWorkload), "blobCut"),
		// Two keys that the cut makes one, such as x'0000' and x'00', are a key listed twice.
		symptoms: []string{"with the changes", "a read saw at commit", "the cache of", "the replay of the whole log", "is no net effect"},
	},
	{
		bug:      "nullZero",
		name:     "a commit object that writes a NULL as the zero value of its column's type",
		workload: plant(calm(singleWorkload), "nullZero"),
		symptoms: []string{"with the changes", "a read saw at commit", "the cache of"},
	},
	{
		// A transaction then takes keys of an earlier one as its own: it deletes rows that it did not change,
		// upserts them, or leaves out that a row existed, or it takes a table that had no row for one whose rows it
		// deleted, as in seed 531. The model of the test takes no commit that deletes a row that is not there, so its log
		// ends before one.
		bug:      "keysLeft",
		name:     "a connection that keeps the keys in the temporary tables that it uses again",
		workload: plant(calm(singleWorkload), "keysLeft"),
		symptoms: []string{"UNIQUE constraint failed: s4ql_keys_", "and the caller made changes with the net effect", "was acknowledged, and the log does not have it", "which the log does not hold", "a read saw at commit", "add column: the transaction deleted rows of the table"},
	},
	{
		// A reader that goes on holds a table that a write has changed, and the write connection one that it
		// looked up after a change that it rolled back. It then reads the table without a new index or with a dropped one, under the names
		// or the types that its columns had, or SQLite knows no column or no index of the statement for it, or the core
		// refuses a row of the types that the columns have.
		bug:      "schemaKept",
		name:     "a connection that keeps the tables that it looked up when another connection has changed the schema",
		workload: plant(calm(singleWorkload), "schemaKept"),
		symptoms: []string{"a read saw at commit", "sqlite: no such column: ", "sqlite: no such index: ", " has no column named ", "upsert: invalid: "},
	},
	{
		bug:      "positionTrusted",
		name:     "a read connection that gives the position that it read first for that of every later state",
		workload: plant(calm(singleWorkload), "positionTrusted"),
		symptoms: []string{stale, "a read saw at commit"},
	},
	{
		bug:      "numberEarly",
		name:     "a read connection that asks for the data version before its state is fixed",
		workload: plant(calm(stalledReads(singleWorkload)), "numberEarly"),
		symptoms: []string{"a read saw at commit"},
	},
	{
		bug:      "versionKept",
		name:     "a read connection that keeps the version of the schema that it read first",
		workload: plant(calm(singleWorkload), "versionKept"),
		symptoms: []string{"a read saw at commit", "sqlite: no such column: ", "sqlite: no such index: "},
	},
	{
		bug:      "errorKept",
		name:     "a read connection that keeps the position that it read last when the next read of it fails",
		workload: plant(calm(busyReads(singleWorkload)), "errorKept"),
		control:  new(plant(calm(singleWorkload), "errorKept")),
		symptoms: []string{"so the file at its path is not the one that the instance writes to"},
	},
	{
		// A scan then gives the row at a bound that it leaves out, leaves out the one at a bound that it takes, or
		// gives its rows in another order, and so does the read of a new table for its commit object.
		bug:      "scansAlike",
		name:     "a connection that takes a statement at rest for one that differs from it in a bound or in the order",
		workload: plant(calm(singleWorkload), "scansAlike"),
		symptoms: []string{"a transaction scanned ", "and the caller made changes with the net effect"},
	},
	{
		bug:      "forgetDelete",
		name:     "a commit object that forgets a delete",
		workload: plant(calm(singleWorkload), "forgetDelete"),
		symptoms: []string{"with the changes", "a read saw at commit", "the cache of", "was acknowledged, and the log does not have it"},
	},
	{
		bug:      "addedAfterRows",
		name:     "a commit object that lists the columns that were added to a table after the rows that were changed in it",
		workload: plant(calm(singleWorkload), "addedAfterRows"),
		symptoms: []string{"is no net effect"},
	},
	{
		bug:      "addedReversed",
		name:     "a commit object that lists the columns that were added to a table from the last to the first",
		workload: plant(calm(singleWorkload), "addedReversed"),
		// Rows whose values do not fit the columns in the other order are no net effect.
		symptoms: []string{"with the changes", "a read saw at commit", "the cache of", "is no net effect"},
	},
	{
		bug:      "addedNull",
		name:     "an added column that older rows hold NULL in, whatever its default",
		workload: plant(calm(singleWorkload), "addedNull"),
		symptoms: []string{"a read saw at commit", "the cache of", "a transaction scanned", "a transaction read the row", "with the changes"},
	},
	{
		// Only a replay finds an added column, after a crash or on another instance.
		bug:      "addedRecomputed",
		name:     "a replay that computes the default of an added column again for the older rows",
		workload: plant(competing(func(w *workload) { w.crashes = 1 }), "addedRecomputed"),
		symptoms: []string{"a read saw at commit", "the cache of", "the replay of the whole log", "a transaction scanned", "a transaction read the row", "with the changes"},
	},
	{
		bug:      "emptiedTakes",
		name:     "a table that the transaction emptied and that takes a column that its rows had no value for",
		workload: plant(calm(singleWorkload), "emptiedTakes"),
		symptoms: []string{"and the model: the transaction deleted rows"},
	},
	{
		bug:      "dropForgotten",
		name:     "a commit object that leaves out the drop of a column",
		workload: plant(calm(singleWorkload), "dropForgotten"),
		symptoms: []string{"with the changes", "a read saw at commit", "the cache of", "is no net effect", "was acknowledged, and the log does not have it"},
	},
	{
		bug:      "dropNeighbour",
		name:     "a commit object that names another column than the one that was dropped",
		workload: plant(calm(singleWorkload), "dropNeighbour"),
		symptoms: []string{"with the changes", "a read saw at commit", "the cache of", "is no net effect"},
	},
	{
		bug:      "dropsReversed",
		name:     "a commit object that lists the columns that were dropped from a table from the last to the first",
		workload: plant(calm(singleWorkload), "dropsReversed"),
		symptoms: []string{"with the changes", "a read saw at commit", "the cache of", "is no net effect"},
	},
	{
		// Only a replay applies the changes of a commit object, after a crash or on another instance. In seed 203 the
		// commit drops the table too, so the late drop of its column does not find it. In seed 244 it adds a
		// column of the same name, which is still there.
		bug:      "dropAfterRows",
		name:     "a replay that applies the rows of a commit object before it drops a column",
		workload: plant(competing(func(w *workload) { w.crashes = 1 }), "dropAfterRows"),
		symptoms: []string{"columns of rows of the table", ", which the index ", "a read saw at commit", "the cache of", "the replay of the whole log", "the log is broken: it drops a column of the table ", "the log is broken: it adds the column "},
	},
	{
		// Only bytes that are damaged on their way give a commit object that cannot be read.
		bug:  "skipUnreadable",
		name: "a catch-up that skips a commit object that it cannot read",
		workload: plant(competing(func(w *workload) {
			w.damaged, w.crashes, w.options.CatchUpSpoolLimit = 200, 1, 1
		}), "skipUnreadable"),
		control: new(plant(competing(func(w *workload) {
			w.damaged, w.crashes, w.options.CatchUpSpoolLimit = 0, 1, 1
		}), "skipUnreadable")),
		// A cache that lacks a commit object that the bug skipped also gives a write transaction
		// other rows than the model, as in seed 177, which finds nothing without the bug, and in seed
		// 301 since the random value of 2026-11-29 moved the draws: a catch-up skips the commit object
		// 2b00a386, whose download is damaged and which upserts r-1.5,"ÿ" into t0, and a transaction
		// then gets the row as the commit before it left it, r-1.5,"é". Without the bug the seed
		// finds nothing. In seed 380 the commit object that it skips, e2dd46f9, adds a column to t0, so the
		// cache refuses a row with a value for it.
		symptoms: []string{"the cache of", "a read saw at commit", "the instance stopped", "began at the position", "the replay of the whole log", "a transaction scanned", "a transaction read the row", "upsert: invalid: a row of "},
	},
	{
		// A take is sent from a manifest without a lease entry, whose version comes back whenever a
		// holder releases the lease at the same head, so the callers only read, and two instances
		// close and open again often. A take that is sent again with the same bytes gives the
		// manifest a version that it had before only when its first attempt lands after the next
		// release, which needs a write that is held back for longer than a holder keeps the lease.
		// Over 1000 seeds on 2026-11-13, the workload found the bug in 387, the same workload with
		// writes held back for up to LateBy only, a minute, in 33, and the control in none. The
		// default run found it four times within the first 10 seeds.
		bug:  "resendTake",
		name: "a take of the lease that is sent again with the same bytes",
		workload: plant(lateWrites(func(w *workload) {
			w.instances, w.writes, w.closes, w.faults.LostRequest, w.faults.Long = 2, 0, 30, 0.2, 1
		}), "resendTake"),
		control: new(plant(lateWrites(func(w *workload) {
			w.instances, w.writes, w.closes, w.faults.LostRequest, w.faults.Long = 2, 0, 30, 0.2, 1
			w.faults.Late, w.faults.AfterCrash = 0, 0
		}), "resendTake")),
		symptoms: []string{"a version that it had before"},
	},
	{
		// The renewal waits for the writer lock for longer than the lease has left only if a write
		// transaction stays open that long.
		bug:  "renewWaitsForWriter",
		name: "a renewal that waits for the writer lock",
		workload: plant(func() workload {
			w := calm(singleWorkload)
			w.hold, w.timeout, w.steady = 40*time.Second, 5*time.Minute, true
			return w
		}(), "renewWaitsForWriter"),
		control: new(plant(func() workload {
			w := calm(singleWorkload)
			w.timeout, w.steady = 5*time.Minute, true
			return w
		}(), "renewWaitsForWriter")),
		symptoms: []string{"the lease had run out by a clock"},
	},
	{
		bug:      "keepIdleTx",
		name:     "a lease task that leaves an idle write transaction open when the instance has lost its lease",
		workload: plant(idling(func(w *workload) {}), "keepIdleTx"),
		control: new(plant(idling(func(w *workload) {
			w.instances = 1
		}), "keepIdleTx")),
		symptoms: []string{"is open and idle, does not serve"},
	},
	{
		// Found by the review of 2026-12-25.
		bug:  "leaveInTwoLooks",
		name: "a call of a write transaction that looks for the end by the lease task and gives back its connection in two critical sections",
		workload: plant(idling(func(w *workload) {
			w.busy = true
		}), "leaveInTwoLooks"),
		control: new(plant(idling(func(w *workload) {
			w.instances, w.busy = 1, true
		}), "leaveInTwoLooks")),
		symptoms: []string{"is open and idle, does not serve"},
	},
	{
		bug:      "turnDescBound",
		name:     "a scan that swaps its bounds on a descending column",
		workload: plant(calm(singleWorkload), "turnDescBound"),
		symptoms: []string{"a transaction scanned"},
	},
	{
		// The core then refuses a scan that pins or bounds a primary-key column after those of the
		// index, as one that reaches beyond the key.
		bug:      "shortKey",
		name:     "a scan by an index whose key lacks the primary-key columns that the index does not hold",
		workload: plant(calm(singleWorkload), "shortKey"),
		symptoms: []string{"a transaction scanned", "scan by a key: "},
	},
	{
		// A read finds the cache moved between its two looks only if a commit to the cache comes
		// between the read of its position and the check of the lease after it, which the callers of
		// the hammer, who never pause, make common: the first 4 seeds found it, and 4 of the first 113
		// of the single workload.
		bug:      "fixedOnce",
		name:     "a read that compares its position with the second look alone",
		workload: plant(calm(hammerWorkload), "fixedOnce"),
		symptoms: []string{"is not the one that the instance writes to"},
	},
	{
		// Replay reads and writes the cache while it applies the changes of a commit object, which a
		// catch-up does after an open and while the instance serves. The instances compete, and are
		// often closed and opened again, so that a catch-up has many commit objects to apply. With
		// SQLite's page cache of 2 MB a read fails there almost only after a reopen, whose page cache
		// is cold, so half of the nodes have a small one. It spills pages to the write-ahead log inside
		// a replay, and its syncs fail there too, so the control fails only spool files, which no
		// change of a replay touches. Where the download of the commit object breaks off too, the bug
		// takes the failure for one of the download and reads the commit object again, so the instance
		// goes on.
		bug:        "localAsBroken",
		name:       "a local failure in replay that is reported as a broken log",
		workload:   plant(replaying("read", "write", "full-disk write"), "localAsBroken"),
		control:    new(plant(replaying("spool read", "spool write"), "localAsBroken")),
		symptoms:   []string{"stopped for a broken log after its disk failed", "and the instance did not stop for it"},
		smallCache: true,
	},
	{
		// A statement writes to the cache only when SQLite's page cache is full, which a small page
		// cache makes common; the commit, the checkpoint, and a catch-up write through cacheError
		// and stop the instance. The control has no small page cache. In seed 444 the statement adds a column
		// that the table's rows have no value for, and its error of the disk, without a stop, takes the place
		// of the refusal.
		bug:      "writeFailsTxOnly",
		name:     "a failed write of the cache in a statement that fails the transaction and does not stop the instance",
		workload: plant(disking("write"), "writeFailsTxOnly"),
		control: new(plant(func() workload {
			w := disking("write")
			w.smallCaches = false
			return w
		}(), "writeFailsTxOnly")),
		symptoms:   []string{"the instance went on serving after a failed write:", "local I/O failure: add column: sqlite: disk I/O error (code 778), and the model: "},
		smallCache: true,
	},
	{
		// The bug changes what the instance does with SQLITE_FULL where an error of the cache is
		// asked whether it stops the instance: in statements, in the commit before its manifest swap,
		// and in a catch-up. The commit after its swap and a checkpoint stop for any error. The
		// control fails writes with SQLite's I/O error and not with SQLITE_FULL.
		bug:      "fullNotLocal",
		name:     "a full disk that is not taken for a local failure",
		workload: plant(disking("full-disk write"), "fullNotLocal"),
		control:  new(plant(disking("write"), "fullNotLocal")),
		symptoms: []string{"the instance went on serving after a failed full-disk write", "began a write transaction after its disk had failed a full-disk write", "full-disk writes, and the instance did not stop for it", "sqlite: database or disk is full (code 13), and the model: "},
	},
	{
		// A scan of a write transaction reads the cache when its pages are not in SQLite's page cache,
		// which a small page cache makes common. A read transaction's scan keeps its error under the
		// bug. A scan of a write transaction with a small page cache also spills pages to the
		// write-ahead log, whose syncs fail there too: a control that failed syncs found the bug in 8
		// of 1,000 seeds. The control fails only spool files, which no scan touches.
		bug:        "scanEndsAtError",
		name:       "a failed read in a scan of a write transaction that ends the rows",
		workload:   plant(disking("read"), "scanEndsAtError"),
		control:    new(plant(disking("spool read", "spool write"), "scanEndsAtError")),
		symptoms:   []string{"gave its rows without an error after the disk of"},
		smallCache: true,
	},
	{
		// After a stop for a fault of the disk, the workload waits for the lease task and checks that
		// an instance that still holds the lease tried to release it; the release in Close does what
		// the try would, so the end of the run cannot tell. The control fails no operation, so no
		// instance stops for the disk.
		bug:      "noReleaseAfterStop",
		name:     "a stopped instance that does not try to release the lease",
		workload: plant(diskWorkload, "noReleaseAfterStop"),
		control: new(plant(func() workload {
			w := diskWorkload
			w.diskFaults = 0
			return w
		}(), "noReleaseAfterStop")),
		symptoms: []string{"and holds the lease, and did not try to release it"},
	},
	{
		// A write transaction meets a stop with its transaction of the cache intact only when it sits
		// idle while another connection stops the instance, and rolls back before the instance is
		// closed, or when a read fails: its own that SQLite does not report, or one of a read transaction
		// while the caller is between two statements. A write of its own that fails for the disk makes SQLite
		// roll the transaction of the cache back. The control has no idle callers and fails no read: with
		// failed reads it found the bug in 7 of 1,000 seeds, each time after one.
		bug:      "rollbackIgnoresStop",
		name:     "a rollback after a stop that returns nil while the transaction of the cache is intact",
		workload: plant(diskIdleWorkload, "rollbackIgnoresStop"),
		control:  new(plant(disking("write", "full-disk write", "sync", "spool read", "spool write"), "rollbackIgnoresStop")),
		symptoms: []string{"rollback of an idle write transaction after a stop gave <nil>", "a rollback after a stop gave <nil>"},
	},
	{
		// The commit must come after the instance ended the transaction for the lease and then
		// stopped, which only an idle transaction whose instance is cut off and then stops reaches.
		// The control has no idle callers.
		bug:      "commitLeaseOverStop",
		name:     "an error of the end for the lease, and not of the stop, from a commit after both",
		workload: plant(diskIdleWorkload, "commitLeaseOverStop"),
		control:  new(plant(diskWorkload, "commitLeaseOverStop")),
		symptoms: []string{"the commit of an idle write transaction after a stop gave"},
	},
	{
		// The scan must sit between two rows while the instance ends its transaction for the lease and
		// then stops, which only the suspended scan of an idle caller does. The control has no idle
		// callers.
		bug:      "scanLeaseOverStop",
		name:     "a scan after a stop that ends with the error of the end for the lease",
		workload: plant(diskIdleWorkload, "scanLeaseOverStop"),
		control:  new(plant(diskWorkload, "scanLeaseOverStop")),
		symptoms: []string{"the suspended scan of an idle write transaction after a stop gave"},
	},
	{
		// A transaction must end after the instance stopped for a failure and was then closed, as one
		// does that sat idle through the stop while the supervisor closed the instance. The control
		// has no idle callers.
		bug:      "closeHidesStop",
		name:     "an end of a transaction that hides a stop for a failure behind the close that followed it",
		workload: plant(diskIdleWorkload, "closeHidesStop"),
		control:  new(plant(diskWorkload, "closeHidesStop")),
		symptoms: []string{"after a stop gave <nil>"},
	},
	{
		// Once the store is calm, a holder that keeps trying to begin a replay inside the
		// previous transaction renews the lease forever. The control breaks off the same
		// downloads but lets SQLite roll back.
		bug:  "ignoreRollbackOpen",
		name: "a replay that ignores a rollback that left its transaction open",
		workload: plant(competing(func(w *workload) {
			w.faults.BrokenRead, w.failReplayRollback, w.options.CatchUpSpoolLimit = 0.3, true, 1
		}), "ignoreRollbackOpen"),
		control: new(plant(competing(func(w *workload) {
			w.faults.BrokenRead, w.options.CatchUpSpoolLimit = 0.3, 1
		}), "ignoreRollbackOpen")),
		symptoms: []string{"no instance serves"},
	},
	{
		bug:  "spoolCut",
		name: "a catch-up that keeps the part of a commit object that fits its spool, and applies it as the whole",
		workload: plant(walking(func(w *workload) {
			w.spoolLimits = []int64{500, 1000, 2000}
		}), "spoolCut"),
		control: new(plant(walking(func(w *workload) {}), "spoolCut")),
		// A delete of a transaction misses a row that the cache does not have (seed 470).
		symptoms: []string{"in a transaction found a row: ", "the cache of", "a read saw at commit", "the instance stopped", "a transaction read the row", "a transaction scanned"},
	},
	{
		bug:  "spoolSkipped",
		name: "a catch-up that counts a commit object that did not fit its spool as applied",
		workload: plant(walking(func(w *workload) {
			w.spoolLimits = []int64{500, 1000, 2000}
		}), "spoolSkipped"),
		control:  new(plant(walking(func(w *workload) {}), "spoolSkipped")),
		symptoms: []string{"the cache of", "a read saw at commit", "the instance stopped", "a transaction read the row", "a transaction scanned"},
	},
	{
		bug:  "spoolTrusted",
		name: "a catch-up that does not check the bytes of its spool against the name",
		workload: plant(walking(func(w *workload) {
			w.damagedSpool = 200
		}), "spoolTrusted"),
		control: new(plant(walking(func(w *workload) {}), "spoolTrusted")),
		// A delete of a transaction finds a row that the log does not have, so the harness's log refuses that commit and
		// holds none of the positions after it (seed 582).
		symptoms: []string{"in a transaction found a row: ", "which the log does not hold", "the cache of", "a read saw at commit", "the instance stopped", "a transaction read the row", "a transaction scanned"},
	},
	{
		bug:      "spoolReadEnds",
		name:     "a catch-up that takes a failed read of its spool for the end of a commit object",
		workload: plant(walkDisking("walk read"), "spoolReadEnds"),
		control:  new(plant(walkDisking("walk write"), "spoolReadEnds")),
		symptoms: []string{"the instance did not stop for it"},
	},
	{
		bug:      "spoolFailureHidden",
		name:     "a catch-up that goes on without its spool when the file fails",
		workload: plant(walkDisking("walk read", "walk write"), "spoolFailureHidden"),
		control:  new(plant(walkDisking("sync"), "spoolFailureHidden")),
		symptoms: []string{"the instance did not stop for it"},
	},
	{
		bug:  "boundIgnored",
		name: "a catch-up whose spool holds more than its limit",
		workload: plant(walking(func(w *workload) {
			w.spoolLimits = []int64{500, 1000, 2000}
		}), "boundIgnored"),
		control:  new(plant(walking(func(w *workload) {}), "boundIgnored")),
		symptoms: []string{"bytes in its spool, and the limit is"},
	},
	{
		bug:  "brokenKept",
		name: "a catch-up that keeps in its spool what a download gave before it broke off",
		workload: plant(walking(func(w *workload) {
			w.faults.BrokenRead = 0.3
		}), "brokenKept"),
		control: new(plant(walking(func(w *workload) {
			w.faults.BrokenRead, w.faults.CutOff, w.faults.Outage = 0, 0, 0
		}), "brokenKept")),
		// What the broken download gave stands before the commit object in the spool, so its changes are applied
		// in part, and the cache has too few rows or too many. Each symptom comes of that, and no seed named here
		// finds anything without the bug: the state of the cache at the end (seed 1), a read (seed 2), a
		// transaction's read of a row (seed 82), and its scan (seed 7) differ from the log's; a later commit object
		// changes a row or a table that the cache does not have, which stops the instance (seed 1); and a writer
		// on such a cache deletes a row that the log does not have, so the harness's log refuses that commit and
		// holds none of the positions after it (seed 2). A new index takes a name that the log has already (seed 33),
		// and a delete of a transaction misses a row (seed 396).
		symptoms: []string{"in a transaction found a row: ", "whose name is taken: <nil>, and the model: the index exists", "the cache of", "which the log does not hold", "a read saw at commit", "the instance stopped", "a transaction read the row", "a transaction scanned"},
	},
	{
		// A catch-up fails for a lost lease, a stop, or a close of its instance, one of which every
		// workload with several instances has, so there is no control.
		bug:      "spoolLeaked",
		name:     "a catch-up that leaves its spool open when it fails",
		workload: plant(walkDisking("walk read", "walk write"), "spoolLeaked"),
		symptoms: []string{"spool files of a catch-up open after its close"},
	},
	{
		bug:  "walkUnchecked",
		name: "a catch-up that applies the commit objects of its walk before it has checked them",
		workload: plant(walking(func(w *workload) {
			w.damaged = 200
		}), "walkUnchecked"),
		control: new(plant(walking(func(w *workload) {}), "walkUnchecked")),
		// A damaged header gives the walk a parent that is no commit object, which stops the instance (seed 2). Damage
		// after the header is applied, so the cache has other rows, tables, or columns than the log. Each other
		// symptom comes of that, and no seed named here finds anything without the bug: the state of the cache at
		// the end (seed 12), a read (seed 15), a transaction's read of a row (seed 18), and its scan (seed 18) differ
		// from the log's; an upsert has the columns of the log's table and not of the cache's (seed 65); and a
		// writer on such a cache deletes a row that the log does not have, so the harness's log refuses that commit
		// and holds none of the positions after it (seed 126).
		symptoms: []string{"upsert: invalid: a row of", "the cache of", "which the log does not hold", "a read saw at commit", "the instance stopped", "a transaction read the row", "a transaction scanned"},
	},
	{
		// An instance that takes the kept walk tries its catch-up again forever, and is seen when it
		// holds the lease at the end of the run.
		bug:  "walkKept",
		name: "a catch-up after a restart that takes the walk of an earlier one for the log",
		workload: plant(walking(func(w *workload) {
			w.instances, w.closes, w.ops = 2, 20, 60
		}), "walkKept"),
		control: new(plant(walking(func(w *workload) {
			w.instances, w.closes, w.ops = 2, 0, 60
		}), "walkKept")),
		symptoms: []string{"commit: not committed: the log is at", "the instance stopped", "a catch-up found the cache at another position than its own", "no instance serves", stale},
	},
	{
		// A download takes longer than the lease lasts, and nothing else is in the way of a renewal.
		bug:      "walkWithoutRenewal",
		name:     "a catch-up that does not renew the lease while it downloads",
		workload: plant(slowDownloads(35*time.Second), "walkWithoutRenewal"),
		control:  new(plant(slowDownloads(0), "walkWithoutRenewal")),
		symptoms: []string{"with nothing in the way of a renewal"},
	},
	{
		// The renewal that learns of the loss must be on its way when the catch-up ends, so an instance
		// renews all the time, on a slow network, and gets no answer to its renewals while a download takes
		// long. A read finds the bug only once the instance has taken the lease again, during its next
		// catch-up. The next catch-up can also move the cache under a read of an instance that counts as serving, which
		// finds it at another position and stops the instance (seed 495).
		bug:  "lostWhileCaughtUp",
		name: "a catch-up that loses the lease at its end and serves",
		workload: plant(walking(func(w *workload) {
			*w = calm(*w)
			w.faults.CutOff, w.faults.CutOffFor = 0.01, time.Minute
			w.instances, w.callers, w.ops, w.writes, w.think, w.timeout = 2, 6, 60, 20, 10*time.Second, time.Minute
			w.options.RenewAfter, w.latency, w.durations = 100*time.Millisecond, 500*time.Millisecond, []time.Duration{10 * time.Second}
			w.options.ObjectTimeout, w.muting = 2*time.Minute, 15
		}), "lostWhileCaughtUp"),
		symptoms: []string{stale, unsettled, ", where this instance has it at "},
	},
	{
		bug:      "commitNeverReads",
		name:     "a commit that never reads the manifest while its swaps get no answer",
		workload: plant(lostAnswers(0.6), "commitNeverReads"),
		control:  new(plant(lostAnswers(0), "commitNeverReads")),
		symptoms: []string{"without a read of the manifest"},
	},
	{
		// The instance must stop while the outcome of a request is unknown to it. The stop itself can cause
		// that, since it ends a renewal that is on its way, so no fault of the store is needed, and the bug has
		// no control.
		bug:      "releaseUnaware",
		name:     "a release after a stop that trusts the manifest that the instance knows",
		workload: plant(unsureStops(0.2), "releaseUnaware"),
		symptoms: []string{"left the lease in its name"},
	},
	{
		bug:      "expiryForgotten",
		name:     "a lease that has run out by a clock and holds again when the clock is set back",
		workload: plant(correctedClocks(false), "expiryForgotten"),
		control:  new(plant(correctedClocks(true), "expiryForgotten")),
		symptoms: []string{"with no answer from the store since", stale},
	},
	{
		bug:      "rowsUntilMarked",
		name:     "a scan of a write transaction that goes on while the loss of the lease is logged",
		workload: plant(scanning(time.Minute, nil), "rowsUntilMarked"),
		control:  new(plant(scanning(0, nil), "rowsUntilMarked")),
		symptoms: []string{"gave a row after the instance had lost the lease"},
	},
	{
		// The check of a statement stalls between its two looks for long enough that the instance loses the
		// lease and takes it back.
		bug:      "servingInTwoLooks",
		name:     "a check of a write transaction that looks at the transaction and at the instance apart",
		workload: plant(scanning(0, map[string]time.Duration{"core: the check of a statement between its two looks": 3 * time.Minute}), "servingInTwoLooks"),
		control:  new(plant(scanning(0, nil), "servingInTwoLooks")),
		symptoms: []string{"had ended the transaction for the lease"},
	},
	{
		bug:  "checkpointStopsLate",
		name: "an instance that serves while it logs a checkpoint that failed",
		workload: plant(func() workload {
			w := disking("sync")
			w.slowEvents = time.Minute
			return w
		}(), "checkpointStopsLate"),
		control:  new(plant(disking("sync"), "checkpointStopsLate")),
		symptoms: []string{"was served after a checkpoint had failed", "and the instance did not stop for it"},
	},
}

// slowDownloads is a workload of two instances on a store without faults that are closed and opened again,
// so that they take the lease from each other, with a download that takes the given time. Each stays closed
// for long enough that the other one takes the lease.
func slowDownloads(download time.Duration) workload {
	w := calm(competing(func(w *workload) {}))
	w.callers, w.ops, w.closes, w.writes, w.think = 2, 20, 12, 60, 60*time.Second
	w.durations = []time.Duration{30 * time.Second}
	w.timeout, w.options.ObjectTimeout = 5*time.Minute, time.Minute
	w.steady, w.download, w.down = true, download, 10*time.Second
	return w
}

// lostAnswers is a workload of one instance, whose store loses the given share of its answers, so that a
// request waits until it times out.
func lostAnswers(share float64) workload {
	w := calm(singleWorkload)
	w.faults.LostResponse, w.faults.Hang = share, 1
	w.timeout = time.Minute
	return w
}

// unsureStops is [disking] with a store whose only fault is that it loses the given share of its answers,
// to an instance that renews the lease all the time.
func unsureStops(share float64) workload {
	w := calm(disking("write", "sync"))
	w.faults.LostResponse = share
	w.crashes, w.options.RenewAfter = 0, 100*time.Millisecond
	return w
}

// correctedClocks is a workload of callers that often read, on instances whose wall clocks jump forward
// and back, or stay as they are if unmoved.
func correctedClocks(unmoved bool) workload {
	return competing(func(w *workload) {
		w.think, w.writes = time.Second, 10
		w.clocks, w.unmoved = correctWall, unmoved
	})
}

// scanning is a workload whose write transactions scan slowly while their instance is cut off, with the
// given time of the events and stalls: see [run.scanner].
func scanning(slowEvents time.Duration, stalls map[string]time.Duration) workload {
	return competing(func(w *workload) {
		w.scanners, w.slowEvents, w.stalls = 1, slowEvents, stalls
	})
}

// walking is a workload aimed at the walk of a catch-up and its spool, changed by change: instances
// that compete for the lease, and are closed and opened again, so that a catch-up often has several
// commit objects to apply, and whose spool holds all of them.
func walking(change func(w *workload)) workload {
	w := competing(func(w *workload) {})
	w.instances, w.closes, w.writes = 3, 3, 70
	change(&w)
	return w
}

// walkDisking is [walking] with a disk that fails only operations of the given kinds of
// [diskFaultKinds].
func walkDisking(kinds ...string) workload {
	return walking(func(w *workload) {
		w.syncs, w.diskFaults, w.diskKinds = true, 8, kinds
	})
}

// replaying is [walkDisking] with more catch-ups and faults, and a small page cache on half of the
// nodes.
func replaying(kinds ...string) workload {
	w := walkDisking(kinds...)
	w.closes, w.diskFaults, w.smallCaches = 8, 12, true
	return w
}

// disking is [diskWorkload] whose disk fails only operations of the given kinds of
// [diskFaultKinds].
func disking(kinds ...string) workload {
	w := diskWorkload
	w.diskKinds = kinds
	return w
}

// costsText is the file of what the tests of this package take: see [testshard.Costs].
//
//go:embed testdata/costs.tsv
var costsText string

// subtest is the name of the subtest of the bug.
func (b plantedBug) subtest() string {
	name := "should find " + b.name + " with some seed and again on every rerun of it"
	if b.control != nil {
		name += ", and never without what it needs"
	}
	return name + ", and nothing without the bug"
}

// TestSimulation_plantedBugs runs the workload of each bug until four seeds have found the bug,
// from at most 200 seeds, and its control for 10 seeds. It runs the same workload without the bug
// for 10 seeds, and for every seed that found the bug. With S4QL_SIM_SEEDS set, all three run that
// many seeds, and the workload with the bug runs all of them, to count how many find it. With
// S4QL_TEST_SHARD set, it runs the bugs of that shard only: see [testshard].
func TestSimulation_plantedBugs(t *testing.T) {
	t.Parallel()
	_, counting := os.LookupEnv("S4QL_SIM_SEEDS")
	var all, names []string
	var bugs []plantedBug
	for _, bug := range plantedBugs {
		all = append(all, bug.subtest())
		// Without a small page cache, a statement never writes the cache, a scan of a write
		// transaction almost never reads it, and replay almost never reads it outside a catch-up
		// after a reopen, so such a bug has no subtest in a build without the PRAGMA.
		if bug.smallCache && !pageCachePragma {
			continue
		}
		bugs, names = append(bugs, bug), append(names, testshard.Name(t.Name(), bug.subtest()))
	}
	costs, ok := testshard.CheckCosts(t, costsText, all, "race", "asan", "browser", "night")
	if !ok {
		return
	}
	holds := testshard.Get(t).HoldsByCost(costs, testshard.Kind(), names)
	// A browser has no files of the repository.
	if kind := testshard.Kind(); kind != "night" && kind != "browser" {
		testshard.CheckNight(t, "../..", "simulation-core", func(int) []float64 { return costs.Of("night", names) })
	}
	for i, bug := range bugs {
		if !holds[i] {
			continue
		}
		t.Run(bug.subtest(), func(t *testing.T) {
			t.Parallel()
			is.True(t, bug.workload.options.Planted(), "the workload has no planted bug")
			n, few := seeds(t, 200), seeds(t, 10)
			clean := bug.workload
			clean.options = clean.options.Unplanted()
			var y tally
			var mu sync.Mutex
			// outcome is what a seed finds with the bug, without the bug, and without what the bug needs. The traces of
			// all seeds are too long to keep.
			type outcome struct {
				violations, clean, control []string
				panicked                   bool
				hash                       string
			}
			run := func(t *testing.T, seed uint64) outcome {
				t.Helper()
				s := simulate(t, seed, bug.workload)
				marks := s.marks()
				mu.Lock()
				y.add(seed, s, marks)
				mu.Unlock()
				o := outcome{violations: s.violations(), panicked: s.panicked()}
				if len(o.violations) > 0 {
					o.hash = s.hash()
				}
				return o
			}
			// The seeds of a night all run, so they run in parallel, and are judged in their order. Those that find the bug
			// run without it in the same process, as in CI.
			var outcomes []outcome
			if counting {
				outcomes = testshard.Seeds(t, n, func(t *testing.T, seed uint64) outcome {
					o := run(t, seed)
					if seed < few || len(o.violations) > 0 {
						o.clean = simulate(t, seed, clean).violations()
					}
					if seed < few && bug.control != nil {
						o.control = simulate(t, seed, *bug.control).violations()
					}
					return o
				})
			}
			var found []uint64
			var ran uint64
			symptoms := map[string]int{}
			for seed := range n {
				if !counting && len(found) == 4 {
					break
				}
				ran++
				var first outcome
				if counting {
					first = outcomes[seed]
				} else {
					first = run(t, seed)
				}
				if len(first.violations) == 0 {
					continue
				}
				found = append(found, seed)
				var known bool
				for _, symptom := range bug.symptoms {
					if slices.ContainsFunc(first.violations, func(v string) bool { return strings.Contains(v, symptom) }) {
						symptoms[symptom]++
						known = true
					}
				}
				// A panic is never what a bug is planted to cause, whatever else the seed found.
				is.True(t, !first.panicked, fmt.Sprintf("seed %v panicked with the bug: %v\nreplay it with: %v", seed, first.violations, replayCommand(seed, "-bug", bug.bug)))
				is.True(t, known, fmt.Sprintf("seed %v found something else: %v\nreplay it with: %v", seed, first.violations, replayCommand(seed, "-bug", bug.bug)))
				if len(found) > 2 {
					continue
				}
				// The same seed finds the same violations at the same place in the same trace.
				var lines []string
				for range 2 {
					again := simulate(t, seed, bug.workload)
					rerun := fmt.Sprint("seed ", seed, " gave another trace when run again; replay it with: ", replayCommand(seed, "-bug", bug.bug))
					is.Equal(t, first.hash, again.hash(), rerun)
					is.EqualSlice(t, first.violations, again.violations(), rerun)
					lines = again.lines
				}
				if len(found) == 1 {
					at := max(0, slices.IndexFunc(lines, func(line string) bool { return strings.Contains(line, "VIOLATION") }))
					t.Logf("seed %v, rerun twice with the same trace of %v lines; its first violation: %v", seed, len(lines), lines[at])
				}
			}
			t.Logf("%v of %v seeds found the bug; the first are %v; by symptom: %v", len(found), ran, found[:min(len(found), 10)], sorted(symptoms))
			if counting {
				y.log(t, bug.workload)
			}
			if bug.control != nil {
				is.True(t, bug.control.options.Planted(), "the control has no planted bug")
				var controlFound int
				for seed := range few {
					var v []string
					if counting {
						v = outcomes[seed].control
					} else {
						v = simulate(t, seed, *bug.control).violations()
					}
					if len(v) > 0 {
						controlFound++
						t.Errorf("seed %v found the bug without what it needs: %v\nreplay it with: %v", seed, v, replayCommand(seed, "-bug", bug.bug, "-control"))
					}
				}
				t.Logf("%v of %v seeds found the bug without what it needs", controlFound, few)
			}
			// The workload of a bug reaches what the full workload seldom does, so it must also find
			// nothing in a core without bugs: not in the first seeds, and not in any seed that found the
			// bug, so that what such a seed found is the bug's doing, and not something else whose text
			// happens to hold a symptom of the bug.
			var cleanSeeds []uint64
			for seed := range few {
				cleanSeeds = append(cleanSeeds, seed)
			}
			for _, seed := range found {
				if seed >= few {
					cleanSeeds = append(cleanSeeds, seed)
				}
			}
			var cleanFound int
			for _, seed := range cleanSeeds {
				var v []string
				if counting {
					v = outcomes[seed].clean
				} else {
					v = simulate(t, seed, clean).violations()
				}
				if len(v) > 0 {
					cleanFound++
					t.Errorf("seed %v found something without the bug: %v\nreplay it with: %v", seed, v, replayCommand(seed, "-bug", bug.bug, "-clean"))
				}
			}
			t.Logf("%v of %v seeds found something without the bug: the first %v, and every other seed that found the bug", cleanFound, len(cleanSeeds), few)
			switch {
			case !counting:
				is.Equal(t, 4, len(found), fmt.Sprintf("%v seeds did not find the bug four times", ran))
			case ran >= 200:
				is.True(t, len(found) > 0, fmt.Sprintf("none of %v seeds found the bug", ran))
			default:
				t.Logf("NOT CHECKED: that the bug is found, because %v seeds are fewer than 200, in which a bug that is seldom found may not be", ran)
			}
		})
	}
}
