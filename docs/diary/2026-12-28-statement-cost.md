# Diary: the cost of a statement

The first baseline of the benchmark suite showed a cost for each statement: 35 to 40 µs for a read by key, where SQLite takes 2, and about 280 µs for a small write without the store. The task was to find where that time goes, to cut it without changing anything that a caller sees, and to prove each cut.

## Step 1: Find the time and cut it

**Author:** fabrik:builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-statement-cost/brief.md and carry it out.

**Interpretation:** The brief asks for a breakdown by stage for four operations, then for internal cuts, the largest first, each proven by the generated checks at the nightly's sizes and by `bench compare`. A cut that the comparison does not show is taken out again, and nothing that needs a design decision is built.

**Inferred intent:** s4ql should be at most ten times as slow as SQLite for work without the network, and correctness must not pay for it.

### What I did

I gave `/bench` a flag `-profile`, put a temporary clock around the stages of the code, and wrote down where each operation spends its time, in `/docs/research/statement-cost-2026-12-28.md`. Then I made five cuts, each a commit:

- The connection keeps its statements and what it read of the schema, and reads a row in one call into C (`/internal/core/cache.go`, `/internal/sqlite/sqlite.go`).
- A small transaction spools in memory (`/internal/core/spool.go`).
- The temporary tables of keys stay for the next statement (`/internal/core/tx.go`).
- The engine keeps the plans of the texts that ran last (`/internal/engine/texts.go`).
- A sort of groups holds its rows in Go up to 1 MiB (`/internal/engine/spool.go`).

The suite now counts the statements that SQLite prepares and the calls into C, and its test pins both.

### Why

The breakdown showed that a statement mostly did again what the one before it had done: a write of one row prepared 25 statements in the cache's SQLite, and created two files and two temporary tables.

### What worked

Counts told more than profiles. "6 statements prepared for a read of one row" names its own fix, and does not change with the load of the machine.

`Engine.CheckTexts` compares every kept plan with a fresh one at the end of each test, differential sequence, and simulation. It found a fault that I had not seen by reading: a `group by` of an alias keeps its recognizer, and each run changes it.

### What didn't work

- **Go's CPU profile on macOS** put nearly all samples where a thread comes back from the kernel or from C. The clock and `sample` gave usable numbers.
- **The first simulation of the core after the first cut failed.** A replay used the tables that its connection had kept, though another instance on the same cache had changed the schema. `/internal/core/replay.go` and `/internal/core/snapshot.go` now forget them after `begin immediate`.
- **A planted bug for the kept plans, `argsKept`, could never be found**, since the texts of the simulation carry IDs and never repeat. I took it out, and `CheckTexts` and hand tests cover what it was for.
- **A message of each table shared by all callers** was taken out: `TestTx_CreateTable_defaults` pins that a caller may change the one it is given. A temporary panic, `DEBUG: the message of a table was changed`, showed that the engine never does.
- **One allocation for all values of a row** did not show in the comparison, so it went.
- **`codex` stopped two of its reviews** with `This content was flagged for possible cybersecurity risk`, on a diff that has nothing to do with it. A shorter prompt with three plain questions on the core went through.

- **The kept plans had no real bound.** The lead saw the generated test hold 6.8 GB after 45 minutes, with 10 GB in swap; `vmmap` counted 112 GB written. I had bounded the bytes of the texts, and a plan takes a hundred times those of its text, or thousands: `insert into t1 (v1) values (?32766)` takes 280 KB. codex had reported the parameter, and I had put it aside as true on paper only. The plans are now bounded by their own bytes, which a test checks with a count of its own. The test also held each closed instance until its end, on `main` too, where it reached 3.0 GB after 4 minutes; it now lets go of them, and holds 1.1 GB.

- **Two generated sequences fail at the nightly's sizes, and fail the same on `main` at 9239c335:** `TestDifferential` with `-seed 24815`, `the engine refuses the join with "LIMIT without ORDER BY (at offset 1280)", and the rules with ""`, and the simulation with `-replay 9601388 -workload hammer`, the same with `LIMIT under an ORDER BY that can tie`. Both write the `limit` in capitals or after comments in a subquery. I left them, since they are not of this work.

### What I learned

A pointer into a slice keeps the whole slice. I had put the values of a row in one slice, and moved the sort of groups from SQLite to Go. Each looks harmless, and together a `group by` over a table of documents would have held every document in memory, while its limit counted some 25 bytes for each. Three of the reviews found it, two of Claude and one of codex. A second trap was in the same function: `append` had written the columns of SQLite's record into the spare capacity of a slice that was then kept.

### What was tricky

Measuring that memory. My first test compared the heap before and after the statement, and passed or failed by the order of the cases, since the instance of the case before was freed in between. It now uses one instance, and compares the heap during the statement with the heap after it.

`pragma main.schema_version` tells of a change by another connection, but a schema that was rolled back can leave its version to a later one. So every change of the schema by the connection itself forgets what it kept, whatever the version says.

### What warrants review

- `conn.refresh`, `forget`, and `settle` in `/internal/core/cache.go`: whether every way in which a schema changes passes one of the first two.
- `plannedTexts` in `/internal/engine/texts.go`: plans are now shared by connections. `TestEngine_texts` runs one text on eight at once, also under `-race`.
- `compareStored` in `/internal/engine/spool.go`: the order of values of different types, checked against SQLite pair by pair.

### Future work

`/docs/todo/statement-cost.md` has it. The largest is a design question: whether a query of one row may be read to its end at the first `Next`.

## Step 2: Bring the list of equivalent mutants in line

CI failed `TestEquivalent`, since the list named 16 mutants of code that step 1 changed or removed. Two entries of `readRow` now name its new statement, 14 of the temporary tables went with their code, and `Tx.touch condition: err != nil => false #2` became `#3`.

### What was tricky

The test only finds a key that names nothing. That `#2` still named a mutant, of another statement, and two entries of `e.created` in `Tx.touch` were no longer equivalent: `TestTx_keyTables` counts the temporary tables, and fails with either. I found these by comparing the source line of every listed key before and after the branch, and by reading each reason against the changed code.
