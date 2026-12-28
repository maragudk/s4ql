2026-12-28. s4ql at 9239c335 (`main`) and the branch `statement-cost`, SQLite 3.55.0, Go 1.27.5, an Apple M6 with 12 cores, macOS. Times are from the suite in [`bench/`](../../bench/README.md). What was decided and what is open is in [statement-cost.md](../todo/statement-cost.md).

# Where the time of a statement goes

## Summary

- **Most of the time was work done again for each statement**, not the statement's own. A read by key prepared 6 statements in the cache's SQLite and crossed into C 150 times for one row. A write of one row prepared 25, and created two temporary files and two temporary tables.
- **After five cuts a read by key takes 17.5 µs in place of 38, and a small write 57 to 70 µs in place of 280 to 320, without the store.** Every operation of the suite is faster, by 23 to 83 % of its ratio to SQLite, and all but `trails-at-post`, `stretch`, `last-night`, and `dusk-and-dawn` take less than ten times as long as SQLite, at both scales.
- **What is left of a read by key** is mostly the handover between goroutines in `database/sql`'s path, about 2.5 µs, `buildQuery`, 3 µs, and the driver, 2 µs.

## How it was measured

- **Counts:** the suite now counts the statements that s4ql's SQLite prepares and the calls of Go into C. Both are exact.
- **Stages:** a clock put temporarily around each stage of the code. It adds 30 to 40 ns at each switch, so a scan, which switches for each column, shows too large a share of columns. The stages add up to the measured time with the clock.
- **Profiles:** `bench run -dry-run -profile <directory>` writes one of the CPU and one of the allocations. The CPU profile misleads on macOS: its samples land where a thread returns from the kernel or from C. The numbers here are from the stage clock and from `sample`, not from it.
- **Load:** the averages were 1.0 to 3.5 at the start of a run, and 1.17 and 1.39 for the final ones. Above 1.5 the suite warns. Most of that was left over from the run before, and the change of SQLite's own times between two runs, which the suite prints, stayed mostly within 5 %.

## The breakdown before

### A read by key, `cloakroom/find`: 37 µs

| Stage | µs | Share |
| --- | --- | --- |
| Reading the schema of the table again, from `sqlite_schema` and pragmas | 11.8 | 32 % |
| Parsing and checking the text | 5.0 | 13 % |
| The row in the cache: prepare 1.5, step 0.5, columns 0.9, Go 1.3 | 4.2 | 11 % |
| Beginning the read transaction | 3.2 | 9 % |
| Resolving names and choosing the access, `buildQuery` | 2.9 | 8 % |
| Handing the row over between two goroutines | 2.9 | 8 % |
| The loop over the rows | 1.9 | 5 % |
| The driver and `database/sql` | 1.8 | 5 % |
| Ending the transaction, and finalizing its statements | 1.9 | 5 % |
| Planning | 0.7 | 2 % |
| Telemetry: the span and its attributes, with a tracer that records nothing | 0.6 | 2 % |

### A write of one row, `cloakroom/move`: 453 µs with the clock, 115 of them in the store

| Stage | µs | Share of the 338 without the store |
| --- | --- | --- |
| Creating and removing the files of two spools, for the commit object and the annotations | 157 | 46 % |
| Creating and dropping temporary tables for the keys touched, and preparing again what that expires | 44 | 13 % |
| The commit of the cache | 28 | 8 % |
| Reading the schema again | 24 | 7 % |
| Encoding the commit, with its statements | 22 | 7 % |
| Parsing, building, and the driver | 13 | 4 % |
| The rest: beginning, the set of keys, the row, the position, finalizing | 50 | 15 % |

The lease costs a small write nothing that shows: it is renewed in the background.

### A grouped sum, `aggregates/totals`: about 315 µs for 300 rows

Reading the columns took over two thirds: about 4,000 calls into C, one for the type and one or two for the value, each with its value allocated in Go. The schema took 19 µs, parsing 9, `buildQuery` 7, and the handover 3. `fullest-days`, which sorts its groups, also opened a temporary database for each statement, about 65 µs.

### The largest value under a prefix, `ranges/last-night`: 135 µs for about 90 rows

Reads every row of the prefix. Columns and the loop over the rows took about 60 %, the schema about 20 %, and parsing, building, and the handover the rest. SQLite reads one entry of the index, so this stays far apart until a plan rule does so too.

## The cuts

The change of the ratio to SQLite at the small scale, each against the commit before it. "~" is a change that the comparison does not tell from noise.

| Cut | `find` | `move` | `trails-at-post` | `last-night` | `by-pier` | `fullest-days` |
| --- | --- | --- | --- | --- | --- | --- |
| Keep statements and tables of the cache, and read a row in one call | -38 % | ~ | -37 % | -48 % | -47 % | -43 % |
| Spool up to 64 KiB in memory | ~ | -50 % | -6 % | ~ | ~ | ~ |
| Keep the temporary tables of keys | ~ | -50 % | ~ | ~ | ~ | -4 % |
| Keep the plans of the last texts | -28 % | -6 % | -14 % | -10 % | -8 % | -6 % |
| Sort groups in Go | ~ | ~ | -45 % | ~ | -4 % | -33 % |

Two were measured and not kept. One allocation for all values of a row, with the numbers and texts in it, changed 1 to 4 % in some scans and nothing elsewhere. One slice for the values of a row, in place of one allocation for each, was worth 2 to 9 % of a scan, but a sort of two columns then held every other column of its rows, beyond what its limit counts.

The statements prepared and the calls into C for each operation, at the tiny scale of the tests:

| Operation | Prepared before | after | Calls before | after |
| --- | --- | --- | --- | --- |
| `cloakroom/find` | 6.0 | 0.2 | 150 | 29 |
| `cloakroom/move` | 25.0 | 0.4 | 351 | 111 |
| `trails/trails-at-post` | 21.0 | 0.1 | 537 | 52 |
| `ladders/challenge` | 52.9 | 1.5 | 903 | 258 |
| `ranges/last-night` | 8.0 | 0.0 | 2,485 | 191 |
| `aggregates/totals` | 7.0 | 0.3 | 8,339 | 592 |
| `aggregates/fullest-days` | 17.0 | 0.0 | 10,336 | 716 |

## The final tree against the baseline

The files are `bench/results/2026-12-28-abf0a08d-{small,medium}`. Times are means, without the store, and "x" is the ratio to SQLite. Every change has p < 0.01.

| Operation | Small: before | after | x before | x after | Medium: x before | x after |
| --- | --- | --- | --- | --- | --- | --- |
| `cloakroom/find` | 37.9 µs | 17.5 µs | 17.4 | 8.2 | 11.3 | 5.6 |
| `cloakroom/move` | 321 µs | 65 µs | 11.4 | 2.6 | 10.6 | 2.4 |
| `trails/trails-at-post` | 126 µs | 36 µs | 42.4 | 12.0 | 27.4 | 8.3 |
| `trails/stretch` | 168 µs | 59 µs | 32.1 | 11.1 | 15.6 | 5.7 |
| `ladders/challenge` | 523 µs | 136 µs | 13.4 | 3.3 | 10.3 | 2.9 |
| `rabbits/birth` | 740 µs | 296 µs | 11.3 | 4.4 | 10.1 | 4.3 |
| `ranges/last-night` | 134 µs | 64 µs | 66.7 | 31.8 | 73.9 | 45.1 |
| `ranges/dusk-and-dawn` | 3.9 ms | 1.7 ms | 300 | 132 | 9,862 | 4,185 |
| `aggregates/totals` | 322 µs | 145 µs | 21.9 | 9.8 | 18.5 | 8.1 |
| `aggregates/fullest-days` | 386 µs | 150 µs | 24.0 | 9.2 | 20.0 | 7.6 |

A run of nothing but reads by key takes 10.5 µs for each, 6.8 times SQLite's time. Between writes, as in the workload, the caches of the processor and of SQLite are colder.

## Telemetry

s4ql without a tracer uses the no-op provider of OpenTelemetry, so "none" and "no-op" are the same. A read by key takes 10.4 µs with it, and 10.5 µs with the tracer of the suite, which records nothing but times the requests to the store. The stage clock gives 0.6 µs for all of the span's work in s4ql, its attributes among them.
