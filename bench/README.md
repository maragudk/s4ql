# The benchmark suite

`bench` runs six workloads of small transactions through s4ql and through plain SQLite, compares every answer of the two, and measures how long each takes. Use it to see how fast the engine is against SQLite, and to measure before and after a change made for speed. It is a Go module of its own, and imports s4ql as an application does. Why it exists is in [docs/todo/performance.md](../docs/todo/performance.md).

A run draws everything random from one seed, so both engines, every repetition, and every commit do the same work. It fails, and reports no time, if an answer or a table of s4ql differs from SQLite's, or if either engine gives an error, as s4ql does for a statement that it refuses.

## The workloads

An operation is what is timed: one statement, or several, in a transaction or not. The names below are those in the results. How often each operation comes is its weight, in the file of its workload and in the result.

- **`cloakroom`** keeps the coats of a theatre, one row each, by the ticket of its owner: the colour of a roll and a number on it. `find` reads a coat, and one in twelve times finds none; `move` changes its hook and counts the move; `hang` inserts a coat; and `hand-back` deletes one, with a `returning`. Each is one statement that names the whole key. It stresses finding one row by its key, with as little work around it as possible.
- **`trails`** keeps hiking trails and their signposts. A trail passes many posts, a post stands on any number of trails, and a waymark is one passing. `post` reads a post by its key, `trails-at-post` the trails that pass a post, `stretch` 5 to 13 legs of a trail with the places of their posts, and `open-faults` the faults along a whole trail that are not mended. `report-fault` inserts a fault or, on conflict, updates it and opens it again; `mend-post` closes the open faults of a post, if it has any; `inspect` updates two columns of a post; and `repaint` updates 5 to 13 waymarks of a trail. It stresses joins that look up rows from either end of a many-to-many relation and a join filtered on a state, among small writes.
- **`ladders`** ranks the players of squash clubs, one on each rung of a ladder. `challenge` is a transaction: it reads a player, and the one that stands one to three rungs higher, if there is one; it inserts the match, and counts it for the winner; and if the challenger won, the two change places, in three updates, since a rung holds one player at a time. `player` reads a player by its key, and `around` up to six neighbouring rungs of a ladder, in order. After each pass, every ladder must have one player on each rung from the first to the last, and the players must have won as many matches as there are. It stresses short transactions whose reads decide what they write, and a unique index that every change of places writes.
- **`rabbits`** is the register of a breeder. `birth` is a long transaction: it finds the heaviest doe of one hutch and the heaviest buck of another, up to a weight, and reads the parents and grandparents of both, one rabbit at a time, as far as they are known. If nobody is in both families, it inserts the litter and one to eight kits, one `insert` each, and updates the births and the weight of the doe; if somebody is, or the doe or the buck is missing, which is rare in a large register, it only reads. `buy` inserts seven rabbits at once, `rehouse` moves a range of 14 to 53 rabbits of the load to one hutch, and `heaviest` reads the heaviest doe or buck of a hutch up to a weight. After each pass, every litter must have a kit, every doe must have as many births as there are litters of hers, and every kit must be of the generation after its parents. It stresses a transaction whose reads decide how long it is, an insert of several rows, an update of a range that moves the entries of an index, and an ordered `limit 1` that an index answers.
- **`ranges`** only reads, from one table of recordings with two indexes. Its key is a night and a number in it, and a night has 70 to 230 rows, but the last one what is left. By the key, `rest-of-night` reads up to 45 rows of a night after a number, in order; `loudest-of-night` and `loudest-of-nights` read the first 12 rows of one night or of four to nine, sorted by a column without an index; `faint` reads the rows of a night below a volume; and `dusk-and-dawn` reads the end of a night and the start of the next, up to 40 rows each, joined by `or`. By an index, `latest-of-microphone` reads the last eight rows under an equality, `last-night` the largest value under one, and `by-song` the two rows with one value of a text. It stresses reads by a part of the key, sorts without an index, and two shapes that an engine can answer from few rows, but need not: the `or`, and `max` under an equality.
- **`aggregates`** only reads, and adds up the rows of 9 to 17 days, 23 a day. `totals` gives `count`, `sum`, `min`, `max`, and `avg` of them all, where the `avg` of a real states its order; `by-pier` groups by one column, in order; `by-pier-and-weather` groups by two; and `fullest-days` gives the four days with the highest sum, with a `having`. It stresses aggregation, whole and by group, and a sort by an aggregate.

Answers are compared value by value, by type and bits, and in order. The tables at the end of a pass are compared in the order of their primary keys.

## Running it

Run it by hand, on an idle machine, with no builder, test run, or other work of s4ql going on. It never runs in CI, whose machines vary too much. From the root of the repository, either of:

```sh
make bench    # at the scale medium; BENCHFLAGS='-scale small' gives other flags
cd bench && go run ./cmd/bench run -scale small -workloads ranges,aggregates -dry-run
```

| Flag | What it does |
| --- | --- |
| `-scale` | The size of the tables and the number of operations: `tiny` for the tests, `small` (the default) to fit in SQLite's page cache of 2 MB, `medium` to exceed it. |
| `-workloads` | The workloads to run, separated by commas. The default is all. |
| `-weights` | Other weights, such as `cloakroom/hang=50,cloakroom/hand-back=0`. An operation of weight 0 never runs. |
| `-repetitions` | How many repetitions to measure. The default is 10. |
| `-operations` | The operations of each workload in a repetition, in place of the scale's number. |
| `-seed` | The seed of everything random. The default is 1. |
| `-dir` | Where the databases go during the run, on the disk to measure. The default is the system's directory for temporary files. |
| `-out` | Where the result goes. The default is `results`. |
| `-max-load` | The load average above which the run warns. The default is 1.5. |
| `-dry-run` | Print the result and write no file, also with uncommitted changes. |
| `-profile` | With `-dry-run`, write `cpu.pprof` and `allocs.pprof` of the run into this directory; the samples of the CPU have the labels `engine` and `operation`. The allocations slow the run, so take no times from it. On macOS, Go samples the CPU mostly where a call of C or of the system returns, so its shares are wrong there; use [`make bench-profile`](#profiles). |

- **A result names the commit that it measured,** so a run refuses to start with uncommitted changes in the working tree, and writes nothing if the tree changed while it ran. Files in `bench/results` do not count as changes. To try a change before committing it, use `-dry-run`.
- **A load average above `-max-load` at the start gives a warning,** and so does one above it by more than 2 at the end, since the run itself adds up to about that. The warning is on the terminal and at the top of the result. The run goes on, but do not compare its times. The build that `go run` does first can itself raise the load average: build with `go build ./...`, wait a minute or two, and then run.

`make benchmark` is something else: it runs the Go benchmarks beside the tests of s4ql.

## How a run works

Each workload runs alone, in these steps:

1. **Load.** Both engines create and fill the tables, and the tables are compared.
2. **Compare and count.** The whole stream of operations runs once on both engines, on a copy of the loaded databases. The counts of s4ql's work come from this pass, and no times. At its end, s4ql opens once more with an empty cache, and the tables that it gets from the store are compared too.
3. **Repetitions.** Each runs the same stream again on a fresh copy, with the counting off, and is timed. Its answers and its tables are compared as well, outside the timed part.

Within a pass, one engine runs a block of 200 operations, and then the other runs the same block. Which goes first changes from block to block and from repetition to repetition, so that whatever else the machine does falls on both. The times of the first tenth of the operations of each repetition are thrown away as warm-up.

## What s4ql is compared with

**SQLite** is that of `github.com/mattn/go-sqlite3`: the same version and the same C code as in s4ql, in the same process. The two builds differ in a few compile options; s4ql's are in [options.h](../internal/sqlite/options.h). Both engines run through `database/sql`, on one connection each, with every statement prepared once. SQLite has the settings of s4ql's cache: a write-ahead log, `synchronous = full`, foreign keys on, and the default page size and page cache. Its transactions start with `begin immediate`, because one of s4ql takes the place of the writer when it begins. The run checks SQLite's settings before it starts.

**The store of s4ql** is a fake S3 server in the same process, over local HTTP. The time of the requests that an operation waits for is taken out of s4ql's time and reported apart. A commit waits for two requests, and how long those take on a real bucket, the ratios do not say. The time of a request includes what the S3 client does for it, such as signing, so a change there shows in the store's time and not in the ratio.

**s4ql has the default options, but writes no [snapshots](../docs/todo/snapshots.md):** its `SnapshotCommits` is -1. With the default, an instance reads its whole cache in the background at its first 1,000 commits and then again, which would add to the time and the counts of the operations that happen to run then, and not to those of the same operations in another repetition. Results from before 2027-01-02, when no snapshot was written by default, compare with those after it. What commits cost beside a snapshot is [measured](../docs/todo/snapshots.md#what-was-measured) by `BenchmarkDB_Snapshot` of `internal/core`.

## Reading a result

A run prints its tables, and writes two files into `bench/results`: the tables as `.txt`, and everything as `.json`. Their name holds the date in UTC, the commit, and the scale, such as `2026-12-28-dc936248-medium.json`. A second result of the same name gets `-2`, and none is overwritten.

The line above the tables of a workload gives its rows, its operations in a repetition, and how many times as long as SQLite s4ql took for all operations together. Slow operations weigh the most in that number. The first table has the times, with all operations together in its last line, `total`:

| Column | What it holds |
| --- | --- |
| `x SQLite` | The mean time of s4ql, without the store, divided by SQLite's: the median over the repetitions. |
| `s4ql p50`, `p95`, `p99` | Percentiles of s4ql's time, without the store, over all repetitions together. |
| `SQLite p50`, `p95`, `p99` | The same for SQLite. |
| `store p50`, `p95` | The same for the requests to the store, for an operation that makes any. |
| `samples` | The timed operations of all repetitions, without the warm-up. |

A percentile with fewer than ten samples above it is left out, and shows as `-`. The ratio is of means and not of percentiles, so it cannot be computed from the other columns.

The second table has the counts of s4ql's work, on average for one operation, and behind the bar for one commit:

| Column | What it holds |
| --- | --- |
| `statements` | Statements that ran. |
| `rows read` | Rows read. An update reads each row that it changes twice, and so does a delete with a `returning`. That a `report-fault` reads the row that it updates is missing, because s4ql does not report it. |
| `by key`, `by index`, `full scans` | Statements that read their first table by its primary key, by another index, or whole. |
| `join lookups` | Lookups in the later tables of joins. |
| `spooled B` | Bytes of rows held back to sort or group them, or for a `returning`, in s4ql and in the temporary files of its cache. |
| `commits` | Commits that changed something. |
| `prepared` | Statements that the SQLite of s4ql prepared, for the cache and for its temporary databases. |
| `C calls` | Calls of Go into C, nearly all into the SQLite of s4ql. |
| `operations` | How often the operation ran in one repetition. This is a total. |
| `commit B` | The bytes of the commit object. |
| `requests`, `store B` | Requests to the store that the operation waited for, and the bytes that they wrote or read. Renewals of the lease in the background are left out. |

The counts are the same in every run of a commit with the same flags, but for `commit B` and `store B`. These vary by about a byte for each commit, because what a commit writes holds its time, and some times are longer than others.

The `.json` holds more: the machine, the versions of Go and SQLite, the seed, the load average at the start and at the end, the mean and the ratio of each repetition, the store's `p99`, and the counts as totals. For each workload, `work` is a digest of its schema, its operations, their arguments, and every answer. Its times are in nanoseconds.

## Profiles

`make bench-profile` runs the workloads under Go's profilers in a Linux container, with Docker, and says where the CPU time, the allocations, and the waits of each operation go, on s4ql and on SQLite. Go's CPU profiler works better on Linux than on macOS, and Linux is where s4ql runs in production. From the root of the repository:

```sh
make bench-profile                                                      # every workload at the scale medium
make bench-profile PROFILESCALE=small PROFILEWORKLOADS=ranges,cloakroom PROFILEFLAGS='-repetitions 3'
```

| Variable | What it sets |
| --- | --- |
| `PROFILESCALE` | The scale, as `-scale` of the suite. The default is `medium`. |
| `PROFILEWORKLOADS` | The workloads, separated by commas. The default is all. |
| `PROFILEFLAGS` | Flags of the command [`cmd/profile`](cmd/profile/main.go), such as `-repetitions`, `-operations`, `-rate`, and `-kinds cpu`. |
| `PROFILEOUT` | The directory for the results. The default is `s4ql-profile` in the directory for temporary files. |
| `PROFILECORES`, `PROFILEMEMORY` | In the environment: the cores of the container, `0-3` by default, and its memory, `4g`. |

It prints the load average of the machine, not that of the container, and warns above 1.5 as the suite does. The shares of CPU time and the allocations of a run under load can still be used, and its times cannot.

For each workload, three kinds of profile are taken, each in a process of its own so that none adds to another:

- **`cpu`** is Go's CPU profile of the repetitions, at 500 samples for each second of CPU time, with the labels `engine` and `operation`, and both in `run`. The frames of SQLite's C are in it, between those of Go: `cmd/profile` gives Go a function that walks the frame pointers of C ([native_linux.go](cmd/profile/native_linux.go)), and SQLite is built with them, with the optimisation of a usual build. A sample that was taken in a call of the system has the frame `[kernel]` below it. What the kernel does there it does not say; `perf` does, but it has neither the labels nor the frames of Go above those of C.
- **`wait`** is an execution trace of 2,000 operations. From it comes how much of the wall time of an operation some goroutine of it ran Go, was in C, could have run, or waited. The calls of C to the file system are counted and timed on the way.
- **`allocs`** counts every allocation in Go of up to 200 runs of each operation by itself.

The results are a `.pprof` for `cpu` and for `allocs`, a `.trace`, a `.json` with the facts of each run, and one summary for each workload, whose name has the date, the commit, and the scale. A summary kept for a note goes into `bench/results`; the other files stay out of the repository. To look further, such as at one operation, or at the share of some functions in every operation:

```sh
(cd bench && go run ./cmd/profile share -out <directory> 'names=^engine.buildQuery$' 'pages=^pread64$' 'text=^fmt.Sprint<^core\.')
go tool pprof -top -cum -tagfocus 'run=s4ql cloakroom/find' cloakroom-cpu.pprof
go tool trace cloakroom-wait.trace
```

In `share`, a second expression after a `<` names a caller that the function must have.

What to know when reading one:

- **The databases are on the disk of Docker's virtual machine,** on a volume with the file system ext4, and not in a directory of macOS, whose files are many times slower from a container. A write of 4 KiB with an `fsync` took 60 to 310 µs there and 18 µs on the disk of the Mac, both under load, so the wall time of a write is not that of the suite on macOS. Each summary has the time that it measured.
- **The store is a group of its own,** `store CPU`, and is in no share, as the suite leaves its requests out of its times.
- **What Go does in the background belongs to no operation.** The collector's marking, and a thread that looks for work after a goroutine has parked, carry no labels. The column `process` has the CPU time that the system counted for the whole process during the operation, and the table "Outside the operations" has the rest by what ran. What an operation pays itself, the assists and the sweeping, is in the group `collector`.
- **Neither the warm-up nor the copies of the databases are in an operation's figures,** but they are in the raw `.pprof`, without labels.
- **The execution trace adds to every call of C and to every hand-over,** so an operation takes longer in its table than under the suite, and the shares there are rough.
- **An allocation of less than 16 bytes without a pointer can go uncounted,** since Go puts several into one block. The objects are therefore a lower bound.
- **`go run ./cmd/profile run -out <directory>` in `bench` works on macOS too,** without the frames of C and the counts of the file calls.

## Comparing two results

In `bench`, `go run ./cmd/bench compare results/<before>.json results/<after>.json` compares the ratio to SQLite, so that a machine that was slower during one of the runs does not pass for a change of s4ql. `x SQLite before` and `after` are the medians over the repetitions, and `change` is the difference between them in percent. `p` is that of a Mann-Whitney U test on the ratios of the repetitions, written in [stats.go](stats.go): exact without ties and with up to 50 repetitions each, and a normal approximation otherwise. Where `p` is above 0.01, `change` is `~`: the test cannot tell the two runs apart. With fewer than five repetitions each, it never can, and the command says so.

`s4ql before` and `after` are its times, and `SQLite's change` is a check on the machine: SQLite did the same work in both runs, so a large change there means that the machine differed, and that the runs should be repeated. `store's change` is that of the time of the requests to the store, which the ratio leaves out. Below the table stands every count that changed. Counts do not depend on time, so such a change is real however small it is; byte counts that differ by no more than a byte for each commit are left out.

- **Confirm a difference that matters.** The repetitions of one run share whatever the machine did at that time, so a small `p` says that the two runs differ, and not that the commits do. Run the old commit again after the new one (before, after, before), and see that the two runs of the old commit agree. A comparison also tests some 40 lines at 0.01 each, so one shows a change by chance in every second or third.
- **Compare only results of one machine.** The command refuses results with another CPU, number of cores, architecture, scale, seed, or `work`, but it cannot tell two machines of the same model apart. It warns if Go, SQLite, or the system changed.

## What a result can't say

- How long a commit takes on a real bucket.
- How s4ql does with several clients at once: one client runs one operation at a time.
- How a given application does: the workloads stand for no application, and their weights are our own choice.

## Adding a workload or an operation

Add an operation in the file of its workload: its statements, its name and weight, and its task in `next`. List every statement in `statements`. Give each `select` of several rows an `order by` that leaves no two of them tied, without which s4ql refuses it. Draw everything random before the task is returned, because the task runs on each engine and in each pass. A new workload gets a file of its own and a place in `workloads` in [workload.go](workload.go). Then, in `bench`, run:

```sh
go test . -run TestRun -update
```

This writes the counts at the scale `tiny` into `testdata/counts.json`. Read the change of that file, which shows how s4ql runs the new statements, such as by a full scan where an index was meant. The same test runs in CI, where it compares the engines and the counts, and measures nothing. It also fails when a change of the engine changes a count, and the same command then writes the new ones.

`compare` refuses a result from before a change to a workload beside one from after it, because the work differs, so capture a new baseline.
