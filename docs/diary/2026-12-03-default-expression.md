# Diary: `default (expression)` on a column

A column of `create table` can declare `default (expression)`, with the expressions that s4ql has today: literals, `||`, arithmetic, `lower`, and `hex`. The expression is stored in the commit object's schema as a small tree of the format, not as SQL text. goqite's table needs it (`id text primary key default ('m_' || lower(hex(randomblob(16))))`); `strftime` and `randomblob` join in a follow-up.

## Step 1: The tree in the commit format, and the cache's way of keeping it

**Author:** builder of the branch `default-expression`

### Prompt Context

**Verbatim prompt:** the brief of the lead, whole, between the two rules:

---

You build one piece of the Go project s4ql (`maragu.dev/s4ql`): a SQL database whose truth is a log of immutable commit objects in S3 (Protocol Buffers, `proto/s4ql/v1/commit.proto`), with a local SQLite cache, its own SQL engine judged against SQLite 3.54.1 as the oracle (SQLite's answer or an error, never a different answer), and a `database/sql` driver as its only public API. You are in a git worktree of your own. First: `git fetch origin`, then `git checkout -B default-expression origin/main`. Read `AGENTS.md` (its Memory section binds you), `docs/spec.md` (short; you never change it; if your work finds it silent or in the way, stop and put the question with a proposed sentence in your report), the research note `docs/research/default-expressions.md` whole (it is the basis of the format decision below), `docs/roadmap.md` slice 11 (`default` with a literal) and the sections "Schema" and "Order of rows and expressions", `docs/todo/expressions.md`, and `docs/todo/storage-formats.md`. Invoke the skills `fabrik:go` and `fabrik:diary` before touching code.

## Why

The milestone is to run the web framework glue with the queue goqite on s4ql. goqite's table declares `id text primary key default ('m_' || lower(hex(randomblob(16))))` and timestamps with `default (strftime('%Y-%m-%dT%H:%M:%fZ'))`. Today `default (expression)` is refused ("DEFAULT of an expression"), also for `default ('x')`. Two other pieces come separately: `strftime` of the current time is being built now on the branch `strftime-now`, and `randomblob` will follow. You build the default itself, with the expressions s4ql has on `main` today; the two functions join through a small follow-up once all three are merged, so design for that.

Decisions of the product owner, Markus, for the diary's prompt context: on 2026-12-02, about the order of features after the select list ("Then 2 and 3", where 3 was `default (expression)`): "Leave out count(*) for now, otherwise agreed". On 2026-12-03, asked whether he agrees to store a default expression as a small tree in the commit format and not as SQL text: "sure".

## The format decision (made; implement it)

A default expression is stored in the commit object's schema as **a small structured tree, designed as part of the format**, not as SQL text:
- node kinds: a literal (the format's existing `Value`), an operator applied to operands, and a function call with arguments. No column reference, no parameter, no subquery: a default has none.
- operators and functions are identified by an enumeration of the format, one value per operator and per function, never by a name in a string. The rule that goes with it: **a stored operator or function never changes its meaning; a change of meaning is a new value of the enumeration.** Write that rule into the comments of the proto file and into `docs/todo/storage-formats.md`; the lead will propose it for the spec.
- a reader refuses a kind of node, an operator, or a function it does not know, by the same mechanism that refuses an unknown `Change` or `Value` today (the spec: an older version refuses what it does not know and asks for a newer version). Unknown must never be skipped: it can change data.
- the user's original text is not stored in the schema. It stays where it is today, in the annotation of the `create table` statement, and nothing ever parses it for meaning.
- the formats are drafts until version 1 and nothing outside the tests uses s4ql: change the format freely, write no migration, and let an old cache or log be refused by the error that exists for that. Decide whether the literal default keeps its field (`Value default = 4`) beside a new field for the tree, or whether one field carries both; choose what makes the format's rules simplest to state and to check (for example "at most one of the two is set"), and record why.
- limits: the format layer bounds the depth and the size of a stored tree, as it bounds other things, so that a malformed commit object cannot exhaust a reader.
Follow the comment style of `commit.proto`: every field says what it holds, what is never written, and what a reader refuses. The Go code that encodes and decodes it is in `internal/format` (and what uses it in `internal/core`); the format has fuzz tests and round-trip tests: extend them.

## Your task: `default (expression)` on a column

    create table q (
      id text primary key default ('m_' || lower(hex(x'00ff'))),
      n int not null default (1 + 2),
      s text default ('a' || 'b')
    ) strict, without rowid

1. **`default (expression)` in `create table`**, for every expression that s4ql supports today without a column, a parameter, or a subquery: literals, `||`, arithmetic, `lower`, `hex`, nested as the engine allows. `default ('x')`, a literal in parentheses, works too.
2. **SQLite's errors match** where SQLite refuses a default: a column name ("default value of column [x] is not constant"), a parameter, a subquery; find each with the oracle, with code and message.
3. **The value is computed for each row that an `insert` leaves the column out of**, once per row, when the row is built: also for the proposed row of an upsert, and for every place where a literal default applies today (find them: `grep -rn -i "default" internal/engine/*.go | grep -v _test | head -40`). An explicit `null` given for the column is not replaced, as in SQLite.
4. **Types:** s4ql's expressions have exact types. A default whose type is not the column's (text for an `int` column, an integer for a `real` column unless SQLite's strict table stores it and s4ql's own rule for literal defaults already allows it: follow slice 11's rule for literals) is refused at `create table` as not supported, before anything is written. An expression that s4ql refuses anywhere (arithmetic on text) is refused at `create table` too. A default that can only be judged when computed (overflow, a text over the length limit, null for a `not null` column) gives at the `insert` what the same expression written in the `insert` itself would give: s4ql's evaluation error, or SQLite's `NOT NULL constraint failed` or "string or blob too big", in the order that inserts follow today.
5. **The schema travels:** the commit object carries the tree; a second instance that replays the log, and an instance that restarts on its cache, compute the same defaults for later inserts. Replay itself never computes a default: rows in commit objects hold every value. Find how the cache keeps a table's schema and its literal default today, and do the same for the tree; if the cache's own SQLite table declares literal defaults in its DDL, decide whether an expression default needs to be declared there at all (the engine supplies every value), and record the decision. Only if SQL text of a default is really needed somewhere, write a printer from the tree and test that printing and parsing give the same tree back.
6. **`create table if not exists`** on an existing table, `drop table`, and what else touches a table's declaration keep working; the errors of a `create table` keep SQLite's order (slice 11 and slice 10 record it).
7. **Telemetry:** none new.

## Decided already (record them; do not reopen)

- Refused as not supported, each with its own message: a default that calls a function s4ql does not have (so `strftime`, `randomblob`, and every other function stay refused in a default until their own steps; make adding one a matter of one enumeration value, one line where the pass allows it in a default, and its tests, and say in your report exactly what the follow-up has to touch); `default` with `current_timestamp` and the like; a comparison, `is`, `exists`, `and`, `or`, `not` in a default; a default on a generated column or anything else s4ql does not have. Where the text is a syntax error in SQLite, SQLite's error is due.
- Design for the two functions that will join: both are not deterministic. `strftime` of the current time reads the statement's one clock value (the spec: "A statement reads the host's clock once"), so a default computed for many rows of one statement sees one instant; `randomblob` gives new bytes for every call, so every row gets its own. The place where a default is computed must have the statement's clock and the host's randomness at hand in the same way other expressions will. Do not build the functions.
- Refusals come before any value is computed (`docs/todo/refusals.md`).
- Details (names, messages, field numbers, limits, single forms you meet) are yours; record each in a line.

## Not in this task

`strftime`, `randomblob`; `alter table`; defaults in the generated workload (the generators of `internal/sql/stmt/stmttest`: no new generated shapes; if an entry of a refused list there names a `default (expression)` that the pass now accepts, change that entry to a form still refused under the same label, in a commit of its own); planted bugs in the simulations; the driver's generated test; mutation testing. `internal/simulator` and `site/` belong to another session: change them only if your change breaks their compile or tests (the format change may), and then minimally; `make check-browser` must pass. Three other builders are working now, on the branches `strftime-now` (`internal/expr`, the function code of `internal/sql/stmt`, the engine's expression code, the fuzzed pairs), `simulation-upserts` (the engine's simulation tests), and `driver-select-list` (the driver check under `internal/sqlite/crosscheck`); a fix and refactor session also lands changes on `main`. Keep your changes to those areas minimal, and merge `origin/main` when it moves.

## Tests

- The format: round trips of every node kind; a reader refusing an unknown node kind, operator, and function, a tree too deep or too large, both default fields set where at most one may be, a literal node holding a value that a column's default may not hold; the format's fuzz tests extended (see how `internal/format` fuzzes commit objects).
- The statement pass, the engine against the oracle, and the driver through `database/sql`, in the style of slice 11's tests: each kind of expression as a default, for each column type; an insert that leaves the column out, gives it, gives `null`; several rows; an upsert; a default on the primary key; `returning` the defaulted column; the errors of 2 and 4 with their order; `create table if not exists`.
- Through two instances and a restart: a table created on one instance, inserted into on a second after replay, and after a restart on the cache, with the defaults computed the same.
- The fuzzed pairs (`FuzzSQL`, `FuzzSQL_core` in `internal/engine`; `FuzzSequence` and `TestSequences` in the separate module under `internal/sqlite/crosscheck`) and the core's own fuzz and simulation tests will meet the new form: run them, add seeds, and extend their judgement only as exactly as the rules allow. Earlier steps each found failures there only when they ran them.
- Tests never skip except under `-short`, and never depend on timing.
- For each rule, plant the fault (for example: the default computed once per statement instead of once per row, which a later `randomblob` would expose and which today a test can pin through a counter or an evaluation error at a later row only if you find a sound way, else say so; an explicit `null` replaced by the default; the tree's operands swapped on decode; an unknown function skipped by the reader; the type check at `create table` left out; the default not applied to an upsert's proposed row; the second instance using the first's text instead of the tree), see a test fail, take the fault out, and name the pairs in your report.

## How to work

- The test files of `internal/engine` and `internal/core` are large: find functions with `grep -n` and read those, not whole files.
- Commit as you go, small commits with plain messages (code identifiers in backticks with their package; messages through a single-quoted here-doc). No attribution lines in commits or the pull request. Generated code for the proto file is made as the Makefile says; commit it with the proto change.
- Diary: your own file `docs/diary/2026-12-03-default-expression.md`, written as you go, so a fresh builder could take over.
- Docs: a new file `docs/todo/default-expressions.md` for this step's decisions and open items, linked from `docs/todo.md`; `docs/todo/storage-formats.md` for the format's part and the rule on meanings; in `docs/roadmap.md`: "At a glance", "Schema", and a short entry under "What was built"; one line in the "Status" section of `README.md` where defaults are named; the READMEs of the packages you change. Nothing in `AGENTS.md` or `docs/spec.md`.
- Scratch files go in `/Volumes/990/s4ql/default-expression/`; delete only that directory. Never write the word "eval" in a shell command. Do not read or copy the repository's `.env`; run nothing against a real bucket.
- Compute is not free. Run the tests of the packages you change as you go, and these once at the end, one at a time:
  - `go test -count=1 ./internal/sql/... ./internal/format/... ./internal/core/...` (the first includes `TestEquivalent`, whose `equivalent.txt` names functions: if you change one it names, the list follows)
  - `go test -count=1 -run '^TestDifferential$' ./internal/engine/ -sequences 400`
  - `S4QL_ENGINE_SIM_SEEDS=100 go test -count=1 -run '^TestSimulation$' ./internal/engine/`, and the core's simulation at the size CI runs (see `.github/workflows/ci.yml`), because the schema's path through the core changes
  - `S4QL_ENGINE_SIM_SEEDS=1000 go test -count=1 -timeout 150m -run '^TestSimulation_plantedBugs$' ./internal/engine/` only if you change code that generated statements run through today in a way that could hide a planted bug (the insert path's handling of defaults probably counts: then run it); say why you did or did not
  - the fuzz tests of the format and `FuzzSQL` and the driver check's `FuzzSequence` for 90 s each (see the Makefile and `ci.yml`; the crosscheck module runs from its own directory)
  - the root package and the crosscheck module with `-short`; new tests also with `-race -count=30`
  - `make lint`, `make check-browser`, and `make test-browser` for the packages whose tests you changed
- For self-review, use the `fabrik:code-review` skill over `git diff origin/main...HEAD`; if you spawn reviewers for it, at most two.
- Before you report, check with `pgrep -fl "go test"` that nothing of yours still runs.
- When done: merge `origin/main` into your branch if it moved, push with `git push -u origin default-expression`, and open a pull request with `gh pr create --reviewer markuswustenberg` (bullet points, no "Summary" header, no test plan). Do not merge it.

## Report

Once, at the end, short, for the lead who relays it to the product owner. First: the new part of `commit.proto`, quoted in full with its comments, because the product owner reads format changes himself. Then: what is accepted now with examples; SQLite's errors matched; each refused form and its message; the rules recorded, a line each (types at `create table`, what an insert gives, the cache); exactly what the follow-up for `strftime` and `randomblob` in a default has to touch; anything where SQLite surprised you or where you refused something to stay sound; changes to the fuzzed pairs' judgement with their cause; the fault-and-test pairs; the long runs with numbers; what is open; the commits and the pull request's number. If you had to stop on a question, put the question first.

---

**Interpretation:** build `default (expression)` end to end: the tree in `commit.proto` with its checks in `internal/format`, the cache's way of keeping it in `internal/core`, the statement pass, the engine's computation of a default for each row of an insert, and the tests of each, against SQLite as the oracle. This step is the format and the core.

**Inferred intent:** glue and goqite must run on s4ql, and their tables declare defaults that are expressions. The format is the part that cannot be taken back easily once version 1 comes, so it gets a design of its own, which Markus reads himself: a stored default must mean the same thing for every later version of s4ql, which SQL text of one version's dialect could not promise.

### What I did

In `/proto/s4ql/v1/commit.proto`, a column's default is now `Expression default = 5`, and the old `Value default = 4` is reserved. `Expression` is a `oneof` of a literal (`Value`), an `Operation` (an `Operator` and its operands), and a `Call` (a `Function` and its arguments). The enumerations are `Operator` (negate, add, subtract, multiply, divide, concatenate) and `Function` (lower, hex). The comments hold the rule that a stored operator or function never changes its meaning, and that a change of meaning is a new value with a new number. `make generate` wrote `/internal/s4qlpb/commit.pb.go`.

In `/internal/format/check.go`, `checkDefault` takes a literal alone as before (NULL, or a value of the column's type, never -0.0), and any other tree through `checkExpression`, which types it: each operator and function has the types of its operands as part of its fixed meaning (`functions` is the table of signatures), a NULL is no operand, the tree is at most 1000 nodes deep (SQLite's limit for an expression, so no statement that SQLite takes is refused for depth) and has at most 10,000 nodes (`MaxExpressionNodes`), and the type of the tree must be the column's. `checkKnown`, which was there, refuses an unknown kind of node, operator, and function with `ErrNewerVersion`; `checkExpression` refuses with `ErrNewerVersion` too if it meets an operator or function of the schema that it has no rule for, so a new enumeration value without a rule can never be taken for another. `MarshalExpression` and `UnmarshalDefault` are new and exported, for the cache. The reader's recursion limit of Protocol Buffers went from 100 to 2100, which a tree of 1000 nodes needs (two messages per node).

In `/internal/core/default.go`, the cache declares a default that is a tree in the DDL of its SQLite table as `default (abs(-9223372036854775808) || x'<the tree's bytes of the commit format, in lowercase hex>')`, and `parseDefault` reads it back from `pragma_table_info` only if the bytes are exactly what `defaultSQL` writes for the tree that they decode to. A literal default is declared as before. `cacheVersion` went from 4 to 5.

Tests: `/internal/format/reader_test.go` (refusals of each kind, with the path of the refusal), `/internal/format/writer_test.go` (round trips of every node kind, every operator and function, the order of operands, trees at each limit), `/internal/format/check_test.go` (`TestUnmarshalDefault`), `/internal/format/check_internal_test.go` (`TestCheckExpression`: every function of the schema has a signature, every operator a rule), both fuzz tests of the format (the writer's fuzz input now builds valid trees, the reader's checks that a default it accepts reads back from its own bytes), the sample `/internal/format/testdata/commit-v0-all.bin` (a table whose defaults hold every node kind, operator, and function), `/internal/core/default_internal_test.go`, `/internal/core/default_test.go` (tables of trees through commit, close and open, and replay into an empty cache; the refusals; the length limit; the exact DDL; SQLite failing where it would compute the default), `/internal/core/core_test.go` (foreign forms of a tree in the cache), `/internal/core/tx_test.go` (`TestTx_Savepoint_random` gives one column in eight a tree), and `/internal/core/cache_test.go` (`randomTable`).

### Why

One field for both kinds of default, and not `Value default = 4` beside a new field: there is then no rule across two fields ("at most one is set") to state and to check, and no rule that the root of a tree is never a literal. `HasDefault` keeps meaning "has a default". Every reader of the old field broke at compile time, so each was visited. The number is new and 4 is reserved, so a commit object of an older draft is refused as an unknown field and can never be read as something else.

The format types the tree because the meaning of an operator includes what it takes: with the types checked by every reader, a tree that the engine could not compute is refused when it is read, not at the first insert that needs it, and a later reader never has to guess what `add` of a text meant.

The cache keeps the tree in the statement of its table, and not in a table of its own beside it, because the default is then there exactly as long as the table is: a drop and a create of the same name can never leave an old default behind. It keeps the format's own bytes, so nothing parses SQL for meaning, and no SQL printer is needed.

### What worked

Reusing the mechanisms that were there: `checkKnown` already refuses unknown fields and enum values anywhere in a change, so the tree got the refusal of unknown node kinds, operators, and functions for free, and the tests only had to show it. The core's strict comparison of `sqlite_schema.sql` with the statement it would write carries over to the new form unchanged.

### What didn't work

The first form in the cache was a call of a function that SQLite does not have, `default (s4ql_default(x'...'))`, on the thought that SQLite never looks a default's function up before it computes the default. The core's own test showed otherwise:

    default_test.go:168: Expected nil error, but got "sqlite: unknown function: s4ql_default() (code 1)" (type *sqlite.Error)

SQLite compiles the default of every column that does not take NULL into each `insert or replace`, which is how the cache writes rows, because `or replace` replaces a NULL in such a column by the default. So the statement must be preparable. Registering a function is not possible in every build: the browser's binding runs the official WebAssembly build of SQLite. The form is now `abs(-9223372036854775808) || x'...'`: SQLite's documentation says that `abs` "throws an integer overflow error" for that integer, the statement prepares, and it fails with `integer overflow` only where SQLite would compute the default, which the cache never asks for. Measured with the pinned shell and pinned in `TestOpen_cache_defaults`.

My first expected bytes in the core's test were wrong: I wrote the integer of a `Value` as field 2, and it is field 1 in zigzag (`sint64`). The cases that must be valid Protocol Buffers are now built from messages, not written by hand.

The harness refuses shell commands that it cannot prove stay in the worktree: here-documents, multi-line `sed`, and shell functions. Files are written with the editing tools, and commands are kept to one plain line.

### What I learned

`insert or replace` with a literal default has the same property today: a NULL for a `not null` column would be replaced by the literal, silently. The core checks every value before it writes (`table.checkValue`), so it never happens; with a tree it would now fail loudly.

`pragma_table_info` reports a default in parentheses without the outer pair, so `(abs(...) || x'..')` comes back as `abs(...) || x'..'`, and no literal default can start that way: text starts with a quote.

### What was tricky

The typing of a tree in the format has to agree exactly with the engine's and the pass's (integer and real for arithmetic, real if any operand is; text for `||`; text or blob into `hex`). Three places hold the rule; the engine step checks them against each other.

`TestTx_Savepoint_random` draws defaults from a stream of its own, so adding a case there changed no other draw of a seed.

### What warrants review

The new part of `/proto/s4ql/v1/commit.proto`, read as a format: is every sentence checkable, and checked? `checkExpression` in `/internal/format/check.go` against those comments. The cache's form in `/internal/core/default.go` and its reason in the comment of `storedDefault`. Run `go test ./internal/format/ ./internal/core/`.

### Future work

A function with a variable number of arguments, such as `strftime` with and without a time value, needs the `signature` type in `/internal/format/check.go` to hold more than one list of arguments.
