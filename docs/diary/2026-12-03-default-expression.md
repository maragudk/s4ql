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

## Step 2: The statement pass takes a default in parentheses

**Author:** builder (fabrik:builder, branch `default-expression`)

### Prompt Context

**Verbatim prompt:** the brief of step 1, above; no new message.
**Interpretation:** `stmt.Check` has to give the expression of a `default (expression)`, refuse what s4ql does not have in a default by a name of its own, and say where SQLite's `default value of column [x] is not constant` is due.
**Inferred intent:** the engine gets a tree that it can store without looking at the text again, and every refusal of a default is decided before the database is read.

### What I did

In `/internal/sql/stmt/stmt.go`, `Default` now holds `Value`, `Expression`, `NotConstant`, `Parameters`, and `Span`, with `Present()`. `TypeOf` reads the type of an expression from its text, `MaxDefaultNodes` is 10,000, as the format's bound, and `CreateTable.ColumnsError` has a third case for a default that is not constant, in the order of the text with a column named twice. In `/internal/sql/stmt/recognize.go`, `defaultExpression` reads what the parentheses hold: a literal alone is the literal (`default (1)`, `default (null)`, `default ('x')`), a subquery, an EXISTS, a column, or a parameter makes the default `NotConstant`, and everything else is an expression that is checked for its type against the column. `defaultFunctions` is the one line where a function is allowed in a default. The tests are a block of about 80 cases in `/internal/sql/stmt/check_test.go`, each verified against SQLite by `verify`, and `TestTypeOf`, `TestDefault_Present`, `TestCreateTable_ColumnsError`, and `TestRecognize_defaultFunctions`.

### Why

SQLite gives "not constant" when it prepares the statement, after `table t already exists`, so it is an error of the database and not of the text. The pass can only mark the default, and the engine gives the error where it gives that of a column named twice.

### What worked

Measuring SQLite's order with the shell before writing a rule: one file of statements, one line each, showed that "not constant" comes in the order of the text with `duplicate column name`, and that `if not exists` on a table that exists gives nothing and still counts the parameters.

### What didn't work

Every `End` offset of my accepted cases was one too small, because I forgot the default's own closing parenthesis. `go test -run TestCheck ./internal/sql/stmt/` printed `%#v` differences of several thousand characters, so I found it with a scratch test that printed the first differing field. `TestGenerate_nearMisses` failed with "is supported" for four near misses that the pass now takes (`default (1)` and the like), so they became forms that are still refused: `default ((1))`, `default (+null)`, `default (?1)`, `default (1 = 1)`. `TestAllowList` failed until `DefaultConstraint.LParen` and `RParen` were allowed, and the vocabulary test of the README until each new name had a row.

### What I learned

SQLite gives "not constant" even where a syntax error follows later in the text, and s4ql gives the syntax error there. That is the gap that `duplicate column name` has already, and `stmttest.KnownGap` excuses both. Where s4ql refuses a form of an expression as not supported (a numbered parameter, `t.k`, a subquery as an operand, a second pair of parentheses), the refusal stays, also where SQLite would say "not constant".

### What was tricky

`default (select 1)` is a syntax error in SQLite, and `default ((select 1))` is the subquery. A literal alone in parentheses must stay the literal, or `default (null)` would be a tree with a NULL, which the format refuses.

### What warrants review

The names of the refusals in `/internal/sql/stmt/README.md`, and that `function that a DEFAULT does not take` can be reached today only by the test that takes `hex` out of `defaultFunctions`: every function of an expression is in the list.

### Future work

`strftime` and `randomblob` join by an entry in `defaultFunctions` and a case in `TypeOf`.

## Step 3: The engine stores the tree and computes it, and the driver gives its errors

**Author:** builder (fabrik:builder, branch `default-expression`)

### Prompt Context

**Verbatim prompt:** the brief of step 1, above; no new message.
**Interpretation:** a `create table` writes the tree, an insert that leaves the column out computes it for each row, also for the row that an upsert proposes, and the errors come in an order that is recorded.
**Inferred intent:** a second instance computes the same default from the tree alone, and nothing is computed before a refusal.

### What I did

`/internal/engine/default.go` is new: `storedOperators` and `storedFunctions` pair the operators and functions of the pass with those of the format, one line each, `storedDefault` writes the tree, `defaultExpression` reads it back, `insert.compute` computes each default with `bindExpression` and the evaluator, and `DefaultError` is the evaluation error, which names the column and no offset. In `/internal/engine/operator.go`, `buildValues` leaves a column whose default is an expression without a value, the insert gets `defaults` and `limit`, and `insert.check` has two orders: an insert that computes nothing keeps NOT NULL and then types, and one that computes a default has types, then the defaults, then NOT NULL. An upsert with DO UPDATE computes them in the callback of `build.doUpdate`, after the types of the row and before the parts of DO UPDATE. `/internal/engine/plan.go` carries `NotConstant`, and `columnsError` gives SQLite's error for it. `/errors.go` uses the message of the `DefaultError`.

The tests: `TestEngine_defaultExpressions` in `/internal/engine/defaults_test.go`, against SQLite, `TestStoredDefault` and `TestDefaultExpression` in `/internal/engine/default_internal_test.go`, three subtests of `TestDefaults` in `/conn_test.go`, and a line of `TestNewPlan`. The state of the tests writes a tree as text on both sides: `engine.TreeText` from the commit format, and `expressionTree` from the text that SQLite keeps as `dflt_value`, read by the pass. The pair of the differential tests got `pair.checkDefault`, pinned by `TestPair_defaults`, and `cacheStatementLength` measures the cache's form of a tree, pinned byte for byte by `TestPair_tooLongForCache`. `FuzzSQL` got two tables with such defaults in its set-up and 30 seeds.

### Why

SQLite computes the values of a row before it checks them, so its `string or blob too big` for a default comes before `NOT NULL constraint failed`, whatever the order of the columns. To give the same error, the engine has to compute before NOT NULL, and `docs/todo/refusals.md` wants every refusal before a value is computed, so the types of the given values move before both. An upsert with DO UPDATE has had that order since it was built.

### What worked

Calling `bindExpression` with explicit arguments in `insert.compute`: when `strftime-now` adds the clock to its parameters, the call stops compiling, and whoever merges has to hand the statement's clock to the insert.

Planting each fault of the brief after the commit, and reverting with `git checkout`: an explicit NULL replaced by the default, operands swapped when the tree is read, a function that the reader does not know taken as text, the type check at `create table` left out, an upsert's proposed row without its defaults, an upsert that computes after the parts of DO UPDATE, and an instance that computes from the expression that the creating instance parsed. Each failed at least one test.

### What didn't work

The first plant of "explicit NULL replaced" changed `buildValues` (`case value != nil && !value.HasNull():`), and only the literal defaults were replaced: the NULL stayed in the row for a column with a tree. The plant had to be in the loop of `buildSink` that collects the defaults.

`go test -count=1 -short -run TestDefaults .` did not come back within 120 s: my test began a transaction and then ran a write on `db`, which waits for the transaction's lease. The write on `db` now comes before `BeginTx`.

The first run of the seeds of `FuzzSQL` failed as expected before the pair had its rule:

    "insert into d2 (k) values (1)" with the arguments []: the engine gives
    evaluation error
    and SQLite
    19/1299: NOT NULL constraint failed: d2.z

and, for an upsert, "by the rules of order the first failure is s4ql: division by zero in / (at offset 70), before any row, before the insert", where the default fails first.

`TestEquivalent` failed with "no such mutant: internal/engine/operator.go insert.check condition: position == i.key => false": the condition is in `insert.checkNotNull` now, and the entry follows it.

### What I learned

The length limit of the core is at least 1,000, so a test under a limit needs a default of more than that: `hex(hex('a' * 300))` is 1,200 bytes from a statement of about 400.

An insert has one row (`second row` is refused by the pass), so "once per row" and "once per statement" are the same today, and no test can tell a default computed once per statement from one computed per row. `insert.compute` loops over the rows and evaluates inside the loop, which is what a non-deterministic function will need.

The text of a Protocol Buffers message from `fmt.Sprint` is not stable by design, so the unit test writes its literals itself.

### What was tricky

The rule of the pair. An insert that computes a default has another order than `stmttest.TypeRule` describes (a type refusal now comes before NOT NULL), so `pair.checkDefault` runs before the rules of an insert and of an upsert, and decides three things: the refusal of a type by `stmttest.ComputedTypeRule`, the first default that fails, found from SQLite's results by `stmttest.ConstantFailure` in the order of the table, and that the engine gives no error of a default where none is due. For a default that is too long it runs the statement in SQLite, which must give the same error.

### What warrants review

`insert.check` in `/internal/engine/operator.go` and the callback in `buildSink`: the two orders. `pair.checkDefault` in `/internal/engine/defaults_test.go`: that it decides nothing more than the rule says. The message of `DefaultError`.

### Future work

The fuzzed pairs of the crosscheck module, the documents, and the long runs are the next step.

## Step 4: The review, the driver's pair, the depth that a browser takes, and the merge of `strftime`

**Author:** builder (fabrik:builder, branch `default-expression`)

### Prompt Context

**Verbatim prompt:** the brief of step 1, above; no new message.
**Interpretation:** the fuzzed pairs of the crosscheck module judge an insert that computes a default by the recorded rule, the documents are written, the work is reviewed by two competing reviewers and their findings are addressed, and the long runs pass on the state that is pushed.
**Inferred intent:** nothing that the nightly or the browser runs can fail on what this work does by its rule, and the report says what the follow-up for `strftime` and `randomblob` has to touch.

### What I did

A writer sub-agent wrote `/docs/todo/default-expressions.md` and the lines in `/docs/todo.md`, `/docs/todo/storage-formats.md`, `/docs/roadmap.md`, `/README.md`, and the READMEs of `/internal/format`, `/internal/core`, `/internal/sql/stmt`, and `/internal/engine`. I checked them against the code and committed them.

The code-review skill sent two reviewers over `git diff origin/main...HEAD`. What both found, and what I did:

- The driver's pair in `/internal/sqlite/crosscheck/drivercheck/drivercheck_test.go` still judged every insert by `stmttest.TypeRule`. The rule moved into `/internal/sql/stmt/stmttest/rule.go` for both pairs (`DefaultExpression`, `DefaultFailure`, `DefaultMessage`, `IsDefaultMessage`), the driver's pair got `pair.checkDefault` and the excuse `excusedDefault`, `evaluated` takes the error of a default, a subtest of `TestPair` pins the judge, and the sequence "a default that is an expression" is a seed of `TestSequences` and `FuzzSequence`.
- `create table if not exists` on a table that exists, with a parameter in a default and an argument longer than the length limit, gave no error where SQLite gives `18/18: string or blob too big`. `buildSink` checks the lengths of the arguments in that branch now.
- The rule that a stored operator or function never changes its meaning stood only in the comment of the proto. `TestDefault_meanings` in `/internal/engine/default_internal_test.go` builds trees from the numbers of the enumerations and pins what each gives at its edges, and the two tables of `/internal/engine/default.go` say the rule.
- `core.parseDefault` panicked on the bare prefix of the cache's form, `abs(-9223372036854775808) || x'`.
- The two bounds of 10,000 nodes, of the pass and of the format, were tied by nothing: `TestDefault_bound`, and a default of 10,000 nodes through a replay and a restart in `TestEngine_defaultExpressions`.
- Comments that named callers, importing packages, or history, in `format`, `stmt`, and the proto.

What one reviewer found and I took for serious: the engine's `pair.checkDefault` applied `stmttest.ComputedTypeRule` before the refusals of DO UPDATE, a false alarm on `insert ... on conflict (k) do update set n = 'x'`; it failed the test where SQLite refuses the walk of a default; and it broke on a default that ends in a line comment, since SQLite keeps the comment in the text. All three are fixed and pinned in `TestPair_defaults`.

Left as they are, each found by one reviewer and minor: a dead check of `maxParentheses` in `recognizer.defaultExpression` and a dead guard `if i.computed` in `insert.compute`, the slice `defaults` that every insert allocates, and test constants used in one test.

`make test-browser BROWSERSHARD=4/6`, the last of the final runs, failed, and that became the largest change of the step: the commit format's depth bound of 1000 is more than the call stack of WebAssembly in a browser takes. `format.MaxExpressionDepth` is 100 now, the pass refuses a deeper default as `DEFAULT deeper than 100` by `stmt.MaxDefaultDepth`, and `TestDefault_bound` ties the two.

`origin/main` had moved by 74 commits, with `strftime` of the current time among them (#311). In the merge, the insert got the clock of its statement (`insert.now`), which `insert.compute` hands to `bindExpression`; `strftime` in a default is `function that a DEFAULT does not take` now; and the follow-up section of `/docs/todo/default-expressions.md` is rewritten for what is left.

The long runs, each alone, on the merged state `c44dfbc5` unless said otherwise:

- `go test -count=1 ./internal/sql/... ./internal/format/... ./internal/core/... ./internal/expr/...`: ok.
- `go test -count=1 ./internal/engine/`: ok in 208 s.
- `go test -count=1 -run '^TestDifferential$' ./internal/engine/ -sequences 400`: ok in 583 s. Before the review fixes and the merge it took 1096 s, beside other agents' runs.
- `S4QL_ENGINE_SIM_SEEDS=100 go test -count=1 -run '^TestSimulation$' ./internal/engine/`: ok in 254 s.
- `S4QL_ENGINE_SIM_SEEDS=1000 go test -count=1 -run '^TestSimulation_plantedBugs$/^(skipUnique|checkOutside|convertReal|listOrder|zeroLeftOut|nullDefault|replaceExisting)$' ./internal/engine/`, before the merge, at `2f5999d3`: ok in 901 s. The seven are the planted bugs on the path that this work changed, `buildValues`, `insert.check`, and the `create table` that finds its table. They found their bugs in 912, 433, 618, 668, 364, 676, and 901 of 1000 seeds, as often as their comments record for 200 seeds. The other planted bugs are on paths that no generated statement reaches differently, since the generator writes no default that is an expression, so I did not run all 46.
- Fuzzing for 90 s each: `FuzzCommitReader` 3,510,731 executions, `FuzzCommitWriter` 1,055,457, `FuzzSQL` 209,765, `FuzzSequence` 1,726; no failure. `FuzzParseManifest` did not run, since nothing of the manifest changed.
- The root package and the crosscheck module with `-short`: ok. The new tests with `-race -count=30`: ok.
- `make lint`, `make check-browser`: ok. `make test-browser BROWSERSHARD=4/6`, the core's tests without its simulations: ok in 66 s. `BROWSERSHARD=3/6`, the core's simulations, before the merge: ok in 68 s.

While these ran, `origin/main` moved again, by #320 (the simulation of the engine with upserts, and seven planted bugs of them), #321, and #322. The second merge had one conflict, again in `buildSink`: main's planted bugs of DO UPDATE and my callback for the row. On that state, `c0ffa778`, I ran the packages again and not the runs at the nightly's sizes: `go test -count=1 ./internal/sql/... ./internal/format/... ./internal/core/... ./internal/expr/...` ok, `go test -count=1 ./internal/engine/` ok in 226 s, with the new planted bugs of upserts at CI's size, the root package with `-short` ok, the crosscheck module as CI runs it (`go test -shuffle on ./...`) ok, `make lint` and `make check-browser` ok. The merge brought no change to what this work does: a generated upsert computes no default, so `u.compute()` in the callback does nothing for it.

### Why

The driver's pair runs in `FuzzSequence` every night, and an insert that computes a default has another order of errors than the one it knew, so the first input with such a table would have failed the nightly on what the engine does by its rule. The depth bound is a matter of soundness: a `create table` typed into the simulator, or a commit object written by another instance, could have ended the engine in a browser with no error to catch.

### What worked

Planting each fix's fault and seeing a test fail:

- The driver's pair without `pair.checkDefault`: `TestSequences` ("the rule gives \"\"" for `insert into d3 (k, n, c) values (4, null, 3)`) and the new subtest of `TestPair`.
- No length check of the arguments where the table exists: `TestEngine_defaultExpressions`, `Expected "18/18: string or blob too big", but got "columns "", rows []"`.
- The engine's pair judging the types of an upsert before its own refusals: `TestPair_defaults` and `FuzzSQL/seed#476`.
- The reader's recursion limit at 2100 again: `TestDefaultSQL` in `/internal/core` in the browser, `RangeError: Maximum call stack size exceeded`.

Measuring the browser's stack with a scratch test instead of guessing a bound: trees of 50 to 1000 negations through `core.parseDefault` in headless Chromium. 701 nodes of depth were read, 801 overflowed.

### What didn't work

The browser run, as it first failed:

    browser: RangeError: Maximum call stack size exceeded
        at http://127.0.0.1:63012/program.wasm:wasm-function[4843]:0x548538
    FAIL	maragu.dev/s4ql/internal/core	5.506s

from `make test-browser BROWSERSHARD=4/6`, in the subtest "should not read a default of the form of a tree that it does not write", on a tree of 1001 negations.

My first test of bytes that are too deep used 2,000 negations, and passed in the browser with the recursion limit planted back to 2100: Protocol Buffers refuses 4,000 nested messages by the limit itself, and its decoding does not overflow the stack. The overflow is in the walks of the decoded message that follow, `format.checkKnown` first. With 1,000 negations, which the planted limit lets through to that walk, the browser's run fails as it should.

With the depth bound at 100, three older tests of mine built deeper trees: the test of 10,000 nodes in `/internal/sql/stmt/check_test.go` used sums of 500 terms, the test of the 100 parentheses nested `1 + 2 * -(` 99 times, and `TestPair_defaults` used a sum of 200 ones for a walk that SQLite refuses. Each has a shape of small depth now. A fourth attempt, 99 nested calls of `hex`, failed in `verify`, since each `hex` doubles its text.

The merge had conflicts in eight files. Three were more than "keep both": `buildSink` (main's `now` in the builder, and my callback that computes the defaults of an upsert's row), the comment of `recognizer.call`, and main's test case "strftime in a default", which had the same text as mine and expected `DEFAULT of an expression`.

The harness refused several compound shell commands ("this command is too complex to verify that it stays inside the worktree"), mostly `sed` with quoted text next to other commands; I split them or used the edit tool.

### What I learned

A depth bound of a stored format is a bound on the call stack of every reader, and the smallest reader decides it. The engine in a browser runs as WebAssembly, where a stack overflow is a `RangeError` that ends the program, and no error value.

The driver's pair reads a statement of several as its parts, so `evaluated`, which the paths of several statements and of open rows use, was the one place to teach the error of a default.

SQLite binds the arguments of a `create table if not exists` that does nothing, so the length limit holds for them. It is the only `create table` that reaches its arguments.

### What was tricky

`pair.checkDefault` of the driver's pair has to decide a whole call of several runs or none of it. It decides only where every run fails by the rule, and where it does not decide, no run may give the error of a default. A prepared insert whose runs are refused by turns stays with the older rules, which is recorded as open.

In the merge, `strftime` moved between two refusals: it is a function of expressions now, so the pass gives `function that a DEFAULT does not take` for it, and `function other than lower, hex, or strftime` for `randomblob`.

### What warrants review

- `format.MaxExpressionDepth = 100` and `stmt.MaxDefaultDepth`: the number is mine, from the measurement above, with a margin of seven. An ordinary expression of a statement may still be 1000 deep; what the browser takes there I did not measure, since it is outside this work.
- `pair.checkDefault` in `/internal/sqlite/crosscheck/drivercheck/drivercheck_test.go`: that it excuses nothing but an insert that the rule decides.
- `insert.now` in `/internal/engine/operator.go` and its use in `/internal/engine/default.go`.
- The message of `engine.DefaultError`, which is the evaluator's message with the column in the place of the offset.

### Future work

The follow-up for `strftime` and `randomblob` in a default, as `/docs/todo/default-expressions.md` lists it: an enumeration value, a signature, a line in `storedFunctions`, an entry in `defaultFunctions`, a case in `stmt.TypeOf`, and the decision on a default that gives NULL. Defaults that are expressions in the generated workload and in the planted bugs of the simulations, and a mutation round, are not done.

## Step 5: The merge of `in` of a list and of `randomblob`

**Author:** builder (fabrik:builder, restack of `default-expression` and `default-functions`)

### Prompt Context

**Verbatim prompt:** "Task: bring two stacked pull requests up to date with `main`, resolving conflicts only" -- PR #323, branch `default-expression`, and PR #326, branch `default-functions`, stacked on it; "`main` has since gained PR #327 (`in` and `not in` of a list, commit 18d5b947) and other commits"; "Merge `origin/main` into it (a merge commit, not a rebase, since the branch is pushed and has a PR). Resolve conflicts so that both features keep working [...] Change nothing beyond what the merge needs."
**Interpretation:** a merge commit of `origin/main` (`6a54e7d0`) into `default-expression`, with the textual conflicts and the semantic ones that the build and the tests show, and nothing else; the depth bounds of a default stay as they are.
**Inferred intent:** both pull requests mergeable again, with green tests, so that they can land in order.

### What I did

`git merge origin/main` on `default-expression` (`f77d801a`), as the merge commit `2393e833`. Since the last merge, main had gained `randomblob` (#324), the simulation of the select list (#325), `in` and `not in` of a list (#327), and the fixes #328 to #330 and #315. Three files had conflicts:

- `/internal/engine/operator.go`, in `buildSink`: main replaced the builder's `now func() time.Time` by `env expr.Env` (the time and the host's random bytes), and this branch passes the callback `row` (types, then defaults) to `build.doUpdate`. Kept both: `env: env` and `row`.
- `/internal/engine/operator_internal_test.go`, in `TestBuild`: this branch's default as an `s4qlpb.Expression` with a literal, and main's `expr.Env{}` in the place of `nil` for `buildSink`.
- `/internal/sql/stmt/recognize.go`, in `recognizer.call` and its comment: main's `switch` of the places that refuse a blob or text, with this branch's check of `defaultFunctions` before it, so that a function that a DEFAULT does not take is refused by that name first, as before. The comment says both.

The merge compiled only after one more change, outside the conflicts: `insert.now`, which this branch added in the last merge, became `insert.env expr.Env`, and `/internal/engine/default.go` binds a default with it. `/internal/engine/default_internal_test.go` passes `expr.Env{}` where it passed `nil`.

`randomblob` is a function of expressions now, so in a DEFAULT it is `function that a DEFAULT does not take`, as `strftime` became in the last merge, and every other function is `function other than lower, hex, strftime, or randomblob`. Six test cases expected the old names: three in `/internal/sql/stmt/check_test.go` and two in `/internal/engine/defaults_test.go` from this branch, and one in `/conn_test.go`; main's cases "randomblob in DEFAULT" in `/internal/sql/stmt/check_test.go` and in `TestEngine_randomblob` of `/internal/engine/expression_test.go` expected `DEFAULT of an expression`, which this branch replaced. The README of `/internal/sql/stmt` and `/docs/todo/default-expressions.md` say the new names.

While the tests of the stacked branch ran, `origin/main` moved to `31db8781` (#308, parity fixes of `ORDER BY` and subqueries in `/internal/engine/results.go`, `/internal/engine/subquery.go`, and `/internal/engine/operator.go`). A second `git merge origin/main` had no conflict; this branch's state after it went through `go build ./...`, `go vet ./...`, and `go test ./internal/engine/ ./internal/sql/stmt/... .`, and the long runs ran on `default-functions` with it.

### Why

`randomblob` in a default is the next pull request's work (#326). Until then it is refused by the name this branch gives every function of expressions that `defaultFunctions` leaves out.

### What worked

`go build ./...` and `go vet ./...` named the two places of `now` at once (`undefined: time`, `undefined: now`), and the test run named every test case with an old name of a refusal.

### What didn't work

The first `go test ./...` after the textual resolution failed in `TestDefaults` of the root package, `TestEngine_defaultExpressions` and `TestEngine_randomblob` of `/internal/engine`, and `TestCheck` of `/internal/sql/stmt`, for example:

    check_test.go:2991: Expected "s4ql: not supported: DEFAULT of an expression (at offset 50)", but got "s4ql: not supported: function that a DEFAULT does not take (at offset 51)" (type string)

and "should list every name of the cases in the vocabulary", since `function other than lower, hex, or strftime` is no row of the vocabulary any more. The tests against a real bucket (`TestOpen_realBucket`, `TestClient_realBucket`, and others in `/internal/store`) fail in this worktree for want of `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`, as they do on `main` here; nothing of the merge reaches them.

### What I learned

A merge of main into this branch has each time moved a function from "not supported" to "a function of expressions", which renames its refusal in a default. The names in the tests are the place where that shows.

### What was tricky

`in` of a list in a DEFAULT, such as `default (1 in (1, 2))`, is refused by main's `IN as an operand`, since `recognizer.defaultExpression` reads its expression at the place `anywhere`, where IN is an operand. A comparison there is `comparison in a DEFAULT`. I left that name as main gives it, since the brief is to change nothing beyond what the merge needs; SQLite takes the default, and s4ql refuses it either way.

### What warrants review

- `insert.env` in `/internal/engine/operator.go` and its use in `insert.compute` (`/internal/engine/default.go`).
- The order in `recognizer.call`: the check of `defaultFunctions` before the refusals of the place.

### Future work

`default (x in (...))` could have a name of its own, `IN in a DEFAULT`, like the comparisons. It is refused either way.
