Date: 2026-12-25. s4ql at `ee366010` (`main`), and the branch `foreign-keys` at `e28ac77f`. SQLite 3.54.1 (`555e07ef33f6`, as pinned) against 3.55.0 (2026-12-07, `c63252be05c6`). Asked by the lead, because 3.55.0 no longer has a fault of 3.54.1's foreign keys that s4ql's checks have to excuse: **what would moving the pin mean, and when?**

# Moving the pinned SQLite from 3.54.1 to 3.55.0

**Marks:** **[M]** measured here. **[D]** documented, with link. **[C]** read in source, or in the message of a check-in. **[I]** inferred. The measurements ran a small C program, built once with each amalgamation and the repository's `options.h`, which prints each value with its type, the bits of each real, the extended result code, the message, and the state of the transaction. Nothing of the repository's own test suites ran.

Check-ins were read in the project's mirror, https://github.com/sqlite/sqlite, since https://sqlite.org/src answered a script with a check for robots. A name such as `8cddae53` is the Fossil check-in, as the message in the mirror gives it.

## Summary

- **The foreign key fix is intended.** Check-in `8cddae53` of 2026-11-04 says "Fix some cases in self-referencing FK processing", and brings tests of these cases. The release notes do not name it. Of 8,337 generated updates, 45 differ: 3.54.1 is wrong in all 45, and 3.55.0 is right in all [M].
- **The move is more than a new file.** Two changes that the release notes do not name break rules that s4ql's code states today:
  1. **`string or blob too big` now rolls back the whole transaction, savepoints included,** where the failing write has no statement journal, as an insert or an update of one row has none [M]. The core tells its caller that the transaction goes on (`refusedRow` in `internal/core/tx.go`). On 3.55.0 the cache has then lost the transaction.
  2. **A `real` column keeps `-0.0`** [M]. s4ql stores 0.0, and the commit format refuses `-0.0` in a row. By "SQLite's answer or an error", that has to change.
- **Smaller changes of answers** touch `round`, `abs`, `substr` of an empty blob, and `cast` of the text `inf` to a real.
- **mattn is ready:** v1.14.54 and v1.14.55 bundle exactly 3.55.0 [M].
- **Stored files stay readable** in both directions [M].
- **Recommendation: move now,** which Markus has since decided too (`9bae0b1e`, "The pinned SQLite is kept at the newest release"). Do it in a branch of its own, and do not hold foreign keys for it. The excuse for the fault is narrow and has a test that fails when the pin moves. Merge whichever is ready first, and let the second remove the excuse.
- **The strongest argument against:** 3.55.0 has about 970 check-ins over 3.54.1, was three weeks old at the time of writing, and its branch already holds fixes for a 3.55.1. None of those seen touches s4ql (section 4).

## 1. What changed

### The foreign key fix

[`8cddae53c7f8`](https://github.com/sqlite/sqlite/commit/3fe3f1b759), by `dan`, 2026-11-04 [C]:

> Fix some cases in self-referencing FK processing. Report [bugs:/info/2026-11-03T02:15:48Z | 2026-11-03T02:15:48Z].

It adds one line to `sqlite3FkRequired`, `if( p->pFrom==pTab ) eRet = 2;`, and this comment:

> the UPDATE modifies one or more parent keys of an FK for which pTab is also the child table. The old version of the row must be removed from the table before the FK checks run, as otherwise the scan for rows that refer to the new parent key may find it.

Its tests in `test/fkey8.test` have both directions, one that must fail (`UPDATE t1 SET a=a-1` on rows that reference each other) and one that must pass (`SET a=a` on a row that is its own parent), with and without a rowid. So the behaviour is specified by a test and is not incidental.

Eleven check-ins changed `fkey.c` between the two releases. The others concern triggers, actions, collations other than BINARY, deferred beside immediate keys, and keys whose types differ. s4ql has none of these in its cache: it has no triggers, it runs the actions itself, and it refuses a key to a column of another type. [C]

### The release notes, item by item

From https://sqlite.org/releaselog/3_55_0.html [D]. "No" means that s4ql neither uses it nor compares with it [I].

| Item | Touches s4ql? |
| --- | --- |
| `SQLITE_LIMIT_CTES`, 50,000 by default | No. Texts of up to 1,002 CTEs gave the same on both [M] |
| CLI: `.if`, `.safe`, `.check`, `capable()`, and others | No. The tests build the shell and use it for plain statements |
| JSON: integers above 64 bits as reals; JSON5 names such as `Infinity` | The `json` branch, outside a strict subset only. See section 2 |
| `integrity_check` finds surplus entries of a partial index | No partial indexes |
| `quick_check` finds a wrong order of the key in `without rowid` tables | For the better, wherever a check runs it on a cache |
| `rename column` and `using` | No. Read again when `rename column` is built |
| `sqlite3_serialize` gives NULL on an I/O error | Not called [C] |
| `SQLITE_MAX_MMAP_SIZE` is 64 GiB by default | No: `options.h` sets 0. mattn's build differs there already |
| `SQLITE_DBCONFIG_VDBE_TRACE`; `FP_DIGITS` does nothing | Not used [C] |
| `sqlite3_rsync`, FTS5, R-Tree, `dbdump.c`, `vtshim.c`, shadow tables | No |
| Planner: tree-tracker joins, partial index as covering index | Not the scans of the core, which name their index with `indexed by`. The order of the oracle's rows can move where a check does not force it |
| Faster `like`, `integrity_check`, and CTEs | Same answers for 560 cases of `like` [M] |
| DDL is blocked while a statement writes the same table, or inside a prepare | Not expected: the core makes one change at a time [I] |
| `printf` with `#` counts the prefix | No `printf` in s4ql |
| `SQLITE_LIMIT_EXPR_DEPTH` counts nested subqueries | s4ql refuses deep nesting first. Up to 400 nested subqueries gave the same [M] |

### What the release notes do not name, or only as "obscure bugs"

| Check-in | Change [C] | For s4ql |
| --- | --- | --- |
| `33a7fdc0`, `855cbb99`, 11-25 and 11-26 | `SQLITE_TOOBIG` undoes the statement if it has a journal, and otherwise "the complete transaction" | **Breaks the core.** Below |
| `7344f4d1`, 11-21 | "Do not convert -0.0 to +0.0 when storing in a REAL column of a table" | **A new answer.** Below |
| `439cec35`, 11-02 | `abs(-0.0)` and `round` of a negative value that rounds to zero give 0.0 | A new answer |
| `dbc2df5e`, 11-07 | `substr(x'', ...)` is `x''`, and no longer NULL | A new answer |
| `8b1fa749`, 10-25 | The text `inf`, in any case and with a sign, is an infinity as a number | s4ql follows 3.54.1, which gives 0.0 for the `cast` [I]: an answer that would be wrong |
| `f87579f0`, 11-25 | A write that a strict table refuses for a type halfway undoes its earlier rows | For the better: SQLite now does what the spec asks. Writes of several rows now have a statement journal, which costs a little [I] |
| `ebcb9bb9`, 11-13 | `add column` of a plain column to a strict table no longer reads the whole table | 1,000,000 rows: 0.34 s before, 0.15 ms now [M] |
| `756cce3f`, 12-01 | The WAL gets the page before the header of its frame | The tests that fail the nth write, or cut the WAL, see another order |
| 2026-10-24 | The Unix VFS always sets the output flags of `xOpen` | None. The sorter still asks for the flags and both journals still pass null, which the README tells the updater to check |

The grammar changed in its actions only, and the tokenizer and the keywords did not change. The binding calls no function that changed its signature. `SQLITE_DEFAULT_WORKER_THREADS` is still 0. [C]

### `string or blob too big` ends the transaction

After `begin`, an insert, and `savepoint s`, a second insert of one row that is too large gave [M]:

| | 3.54.1 | 3.55.0 |
| --- | --- | --- |
| The error | code 18 | code 18 |
| Rows then visible | those of the transaction | those from before `begin` |
| `rollback to s` | runs | `no such savepoint: s` |
| `commit` | runs | `cannot commit - no transaction is active` |

- The same holds for `insert or replace`, for an upsert, and for an `update` and a `delete` of one row by its key. A failing `select`, and most writes of several rows, leave the transaction alone. [M]
- **In the core,** `Tx.Upsert` and its like return `ErrTooBig` "after which the transaction goes on". `TestTx_tooBig` tests this and should fail on 3.55.0 [I]. Values above the limit are refused before SQLite sees them, so what remains is a row whose values fit one by one and not together.
- **Two ways to mend it.** The core can compute the length of the record itself and refuse before SQLite does, exactly where SQLite would. Or the write can take a form that has a statement journal: `insert into t select ...` in place of `values` kept the transaction, also with `or replace` and `on conflict` [M]. For an `update`, `where k = 1` and `where k in (1)` lost it, and `where k between 1 and 1` kept it, which is a trick and not a rule [M]. So I prefer the first way, at least for updates. The second way follows SQLite's own count. The price of its journal was not measured.
- **A second place:** `S4QL_TEMP_LIMIT` in `internal/sqlite/tempfile.h` extends `SQLITE_TOOBIG`, because that code, unlike `SQLITE_FULL`, never rolled back a transaction. That is no longer so. A read is safe [C]. A write that spills without a statement journal would end its transaction. `Tx.fail` looks for that with `Autocommit`, so it is reported and not silent. The comment and the README have to change.

### `-0.0` in a `real` column

- 3.55.0 keeps the sign in the table and in an index, for a literal, a computed value, a default, an added column's default, and a primary key, and gives it back in `select`, `returning`, `min`, and `max` [M]. `-0.0` still equals `0.0`, conflicts with it as a key, sorts with it as a tie, and is written `0.0` as text [M].
- `update t set r = -0.0` where `r` is 0.0 changes the sign, in the index too. A replay therefore has to carry it. [M]
- **What it touches in s4ql** [C]: `checkStoredValue` in `internal/format/check.go`, which refuses `-0.0`; the bind in `internal/core/cache.go`; `stored` in `internal/engine/returning.go`; the models of the tests; and comments in `commit.proto`.
- It makes [wdoed-negative-zero-2026-12-25.md](wdoed-negative-zero-2026-12-25.md) wrong for the new version in one point. That study says that "no column of s4ql ever holds a negative zero". Its table of what gives `-0.0` changes for `abs` and `round` too. More reals can now show a sign that follows the path, so its proposal to compare zeros bit for bit has more cases to cover.
- Markus leaned towards matching SQLite on `-0.0`. Keeping 0.0 would be another answer, which the spec does not allow.

## 2. Measured differences

### Foreign keys

- Both cases from the brief: 3.54.1 takes the first and leaves an orphan, and refuses the second. 3.55.0 refuses the first and takes the second. [M]
- **The wider probe:** 40,000 generated cases, of which 8,337 were distinct and began without an orphan. Five shapes of a table that references itself (by a unique column from a plain column and from the primary key, by the primary key, by two integer columns, and by two text columns), with and without a rowid, with immediate and deferred keys and with `on delete cascade`. The judge is the same update with the enforcement off, followed by `pragma foreign_key_check`.

| | 3.54.1 | 3.55.0 |
| --- | --- | --- |
| Refuses a statement that leaves no orphan | 37 | 0 |
| Accepts one that leaves an orphan | 8 | 0 |

The judge first counted one more miss for both versions. There the update fails for `UNIQUE` before the key matters, in both, so it is no fault.

### Everything else

Number of cases, and how many differ. [M]

| Probe | Cases | Differ | What differs |
| --- | --- | --- | --- |
| `round` | about 157,000 | many | The sign of zero, and `round(0.49999999999999994)`: 1.0 before, 0.0 now. Of about 144,000 random and half-way values, no other number differs |
| `abs`, unary `-` | 3,050 | 2 | `abs(-0.0)` |
| `cast` of reals, texts, and blobs | about 15,500 | 10 | The text `inf`, and an infinity in place of 0 for it |
| `substr` | 4,080 | 255 | The empty blob, in every call; and a start of -9223372036854775808 without a length, which now gives the whole text |
| Other text functions, `char`, `\|\|` | 777 | 0 | |
| `like` | 616 | 0 | |
| Sums, averages, `min`, `max`, counts | 600 | 0 | |
| `count(*) over ()`, `row_number()`, a moving `sum` | 1,200 | 0 | |
| Storing and reading `-0.0` | 69 | 43 | As above, and `abs` |
| `strftime` | 300 | 3 | `%G` and `%g` for years of 0 and below, which no clock gives s4ql |
| `date`, `time`, `julianday`, and others | 10 | 0 | |
| `->` and `->>` on 49 documents and 26 paths | 2,548 | 52 | One document, `{Infinity:1}`: malformed before, read now |
| JSON numbers and strings, random | 8,009 | 3 | Hexadecimal integers of 2^63 and above, which are JSON5 |
| Integers beside reals, near 2^53 and 2^63 | 80 | 4 | The real -9223372036854775808.0 now goes into an `int` column. s4ql refuses a real there |
| Errors of constraints, syntax, names, schema, and transactions | 146 | 2 | The error is the same. The transaction is gone, as above |
| Depth and number of terms, CTEs, and arms | 54 | 0 | |
| `add column` | 12 | 4 | `default (cast(null as int)) not null` gives `Cannot add a NOT NULL column with default value NULL`, before `NOT NULL constraint failed`; a real default for text; -2^63 as a real; a comment at the end |

So no message or code of the common errors changed but that of `add column`. For JSON, the strict subset is not affected: every difference is in JSON5, which it refuses.

## 3. What the move takes

**The version stands in these places** [C]:

1. `internal/sqlite/c/`, `source.json`, and `source.h`: `make sqlite-update VERSION=3.55.0`.
2. `internal/sqlite/browser/`: `make sqlite-browser-update VERSION=3.55.0`. The archive is out, and has the two files at the same paths [M].
3. `internal/sql/corpus` and the copy of `parse.y` for the parser's tests: `go run ./internal/sql/corpus/update -version 3.55.0`. The corpus holds SQLite's own tests, so it grows and its counts move.
4. `internal/sqlite/crosscheck/go.mod`: mattn from v1.14.53 to v1.14.55, which also serves the driver check. The version matters, because the test asks for C code equal to the pinned file. **That test needs a change:** mattn now puts four more lines, for `_WIN32_WINNT`, between its `#ifndef` and `sqlite3.c`, where `crosscheck_test.go` cuts only the first line [M].
5. `internal/sqlite/README.md` and `browser/README.md`, which name the version. The comments "SQLite 3.54.1 gives" in `internal/expr`, `commit.proto`, and the format's README stay true only where the answer did not change.

CI keys no cache by SQLite's version, and `source.h` makes Go rebuild the binding. The workflow `sqlite-verify` runs on the change by itself.

**The code to change** is that for section 1: the core on `SQLITE_TOOBIG`; `-0.0` in the format, the core, and `returning`; and `round`, `abs`, `substr`, and `cast` in `internal/expr`. The `cast` of `inf` becomes `ErrNotFinite`, as other infinite results are.

**A rule of the format to decide on.** Its README says that a stored function never changes its meaning, and that a later SQLite brings a new value of the enumeration. `FUNCTION_ROUND`, `FUNCTION_ABS`, `FUNCTION_SUBSTR`, `FUNCTION_SUBSTRING`, and `FUNCTION_CAST_REAL` change in a stored default. Formats still break freely, and a replay never computes a default, so I would redefine them and say so in the README. A default in a log of before would then give the new answer for new rows, in these edge cases only.

**What goes:**

- With foreign keys: `stmttest.CountedRight`, `runKeyed`'s second count, `TestEngine_foreignKeyMiscounted`, and the write of a whole row where a table references itself.
- The entry in `docs/todo/text-functions.md` on rows that SQLite keeps after `string or blob too big` changes: 3.55.0 undoes them, and with them often the transaction. The oracle of a check that goes on after this error has to begin again, or its excuse becomes a new one.
- The notes on `quick_check` at `add column` (`column.go`, and the READMEs of the core and the binding).

**Stored data.** The file format is the same. Of a database written by either version, with real keys, real indexes, and a WAL, `integrity_check`, `quick_check`, and the counts were the same when read by either [M]. A cache of before holds no `-0.0`, so it stays right. A log of before stays right too. A cache or log written after the move can hold `-0.0`, which an older s4ql refuses in a commit object as malformed. The layout of the cache does not change, so its version need not.

**What must run, in CI and not on a developer's machine:** the whole of CI, `asan` included, since the binding changes; then the nightly's workflow on the branch, with every profile, the planted bugs, and the fuzz tests. Expect pinned counts to move where zeros and `too big` are drawn. The tests that fail a chosen write need a look, for the new order in the WAL.

## 4. Risks and recommendation

- **The risk of moving:** a new fault in 3.55.0. After the release, its branch has one fix of weight, `33febc36`: a race between threads, in every version since 3.25.0, that can lose a lock on a database that more than one process uses. The cache has one process, and 3.54.1 has the same fault, so it decides nothing. A 3.55.1 is likely [I], and the move to it should be small.
- **The risk of waiting:** the oracle is known to be wrong for foreign keys, every new feature adds checks against answers that will change (JSON now, then more functions), and the work on `-0.0` would be done twice.
- **Order:**
  1. Foreign keys go on as they are. Their excuse is exact, and the fault is SQLite's.
  2. The move is a branch of its own, begun now. First the core's handling of `SQLITE_TOOBIG`, which is right under both versions and can be merged alone, before the pin. Then the pin with the new answers.
  3. The work on `-0.0` from the other study starts after the pin, not before.
- **For Markus:** a `real` column will keep `-0.0`, and `round`, `abs`, `substr` of an empty blob, and `cast('inf' as real)` change. The commit format takes a value that it refused.

### Proposed checklist for `docs/todo/`

1. **Learn of it.** At the start of a session, beside the nightly, compare `internal/sqlite/c/source.json` with https://sqlite.org/changes.html. A version with a last number above 0 holds fixes and is the easy case.
2. **Check that mattn bundles it:** the list of versions at https://proxy.golang.org/github.com/mattn/go-sqlite3/@v/list, and `SQLITE_SOURCE_ID` in its `sqlite3-binding.h`.
3. **Read the release notes and the check-ins,** in the mirror, between the two tags. The two changes that mattered most this time are not in the notes. Read those to `func.c`, `vdbe.c`, `vdbeaux.c`, `vdbemem.c`, `util.c`, `fkey.c`, `insert.c`, `update.c`, `alter.c`, `date.c`, `json.c`, `wal.c`, `os_unix.c`, `parse.y`, and `tokenize.c`.
4. **Compare the two versions before moving:** one program, built with each amalgamation and `options.h`, over the same statements. Print the bits of reals, the extended code, the message, and whether the transaction still stands after an error. It takes minutes, and found every difference above.
5. **Sort each difference:** follow it, refuse the case, or show that s4ql never reaches it.
6. **Move every place of section 3 in one pull request,** with the steps of the binding's README on `xOpen` and on worker threads.
7. **Run CI and the nightly's sizes on the branch,** remove each excuse that the release closes, and look for "SQLite x.y.z" in comments that are no longer true.
8. **Tell Markus** which answers change for a caller, and whether a format changed.

## Not covered

- Which of the repository's tests fail on 3.55.0: none ran.
- The WebAssembly build was not run, only its archive read.
- The planner was not compared as such. The probes compared answers.
- The bug reports that the check-ins link to are on sqlite.org's forum and were not read.
- I read the subjects of the check-ins after filtering out those on the shell, FTS, the session module, and other parts that s4ql does not use, and the differences of the files named above only in part. Another small change of behaviour can be among the rest.
