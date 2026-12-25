# Diary: a unique column makes an order total

A `limit` and a `row_number()` need an order that ties no two rows, and today only the primary key gives one. This task lets the columns of a unique constraint or a unique index count too, where none of them takes `null`.

## Step 1: The brief

**Author:** unique-order builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-unique-order/brief.md and carry it out.

The brief:

> # Brief: a unique column makes an order total
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/unique-order`, on the branch `unique-order`, new from `main` at 70ce72e9. Work only there. Commit; do not push and open no pull request: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine).
>
> Read first: `AGENTS.md` (its Memory section binds you: SQLite's answer or an error; prefer one supported form and a refusal that names a rewrite that runs; no skipped or timing-dependent tests; `encoding/json/v2`; the nightly entry; formats break freely and no migration is built; the browser simulator never decides a design; compute is not free; scratch only in `~/scratch/s4ql/unique-order/`, delete only that), `docs/spec.md`, `docs/roadmap.md`, `docs/todo/schema.md`, `docs/research/refusals-2026-12-22.md`, `internal/engine/README.md`, and how the last feature was built and checked: `docs/todo/joins.md` and pull requests #372 and #374 (`git log`). Use fabrik's `go`, `git`, `sql`, `observability`, and `diary` skills. Write the first step of this work's diary from this brief before you start.
>
> Several other builders work at the same time, each in a worktree of its own: on `or` in conditions, on `select distinct`, and on others named below. All touch the statement pass, the engine, and `internal/sql/stmt/stmttest`. To keep the merges small: add a profile of your own (`unique`) **in slot 43 of the profiles, which is reserved for you: a profile's seeds derive from its slot, and the slots below it that are unused on `main` are reserved for branches that merge before yours, so leave them unused**, and move no other profile (no pinned digest of another profile, no row of another profile in the count files under `testdata/reached`: show it by script); keep changes to shared functions minimal and local; do not reformat or reorder what you do not change. The machine is shared with them: **at most two test processes at once, and `-p 2` on every `go test` over several packages.**
>
> ## What to build: a unique column makes an order total
>
> s4ql refuses `limit` (and `row_number()`, and other forms that need a decided order) unless `order by` holds every column of the primary key, so that no two rows tie. Since #398 a table can have `unique` columns and unique indexes. `order by email limit 10` over a `unique not null` column is as total as an order by the key, and applications write it; today it is refused with "add the primary key". #402's verification confirmed: "a unique column is not enough, as for `limit`".
>
> Read first: the roadmap's rules on total orders and `limit`, `docs/todo/schema.md` (unique: NULLs are distinct, so a nullable unique column can hold several NULLs and is **not** total by itself), `docs/todo/aggregates.md` (windows), and every place that asks "does this order hold the key" (find the one function or the several; if several, that is the first thing to unify).
>
> - **The rule:** an order is total when its terms hold all columns of the primary key, **or all columns of one unique constraint or unique index whose columns are all `not null`**, each as a plain column (in a join: for every table, as today's rule says for keys). Write it into the roadmap in one sentence, with the NULL case stated.
> - **Everywhere the question is asked:** `limit` in statements, bodies, arms of `union`; `row_number() over (order by ...)` and its `partition by` forms; `distinct`/`group by` forms that ask for it; updates and deletes with `limit` if they exist; refusals whose message says "add the primary key" now say what is true (name the key, and mention a unique not-null set where the table has one).
> - **Access:** where the order is delivered by the unique index, the engine may read by it as it reads by any index; no new access path is required by this task; say what the statement's event reports.
> - **Refused still, with the true message:** a nullable unique column (rewrite: add the key after it, which runs); a unique expression index if those exist.
> - **Dropping the index:** a statement is judged against the schema of its transaction; `drop index` of the unique index makes the same statement refused afterwards: test it, also in one transaction.
> - **Checks:** the profiles that draw `limit` and windows also draw unique not-null columns as the only tiebreak; planted bugs: a nullable unique column accepted; only the first column of a unique pair required; a unique index of another table accepted in a join; a dropped index still accepted; a non-unique index accepted. Rows must equal SQLite's in the promised order for every accepted statement: a search of your own, 3,000 statements, with data that would tie if the rule were wrong (several NULLs, equal prefixes).
>
> ## How it is checked (all of it is part of the task)
>
> 1. **Hand-written tests** for each rule, each compared with SQLite 3.54.1 through the tests' oracle helpers.
> 2. **A search of your own against SQLite,** not committed: several thousand generated statements of the new form, in every draw of directions, comparing rows, order, error with code and offset, the rows before an error, and for writes the table's contents afterwards. Report counts by kind. Each difference is a fault to fix, a refusal to add, or a difference to record with its statement; none is excused silently.
> 3. **Generated checks:** the profile `unique` in `internal/sql/stmt/stmttest`, drawn by every generated check (`TestDifferential`, `TestConn_differential`, `TestSimulation`, the driver's `TestGenerated`), with kinds and floors in `testdata/reached`, and seeds for `FuzzSQL`. Follow how the profile `joins` and `stmttest.JoinModel` did it in #374, including its review's lessons: the oracle compares operator and offset of an error, a missing event fails, and a model hands what it cannot hold to the direct comparison with SQLite.
> 4. **Permanent planted bugs** behind the `bugs` struct: at least eight, taken from published bugs in other engines for this feature and from the rules above, each with narrow accepted symptoms and a count at 1,000 seeds in the README's table. A bug found by fewer than about one seed in twenty means the profile is too weak: strengthen it.
> 5. **The oracle checked by overlay** (nothing left in the tree): an engine that ignores the new form, SQLite failing on every such statement, and one fault of your choice in the model. Each must be reported.
> 6. **Refusals:** every form that stays refused has a message that names a rewrite that runs, and a test that follows the advice and compares the rewrite's result with SQLite's for the refused statement.
> 7. **Telemetry:** decide with the observability skill what the statement's span should say about the new form, keep it to what an operator needs, and test it.
>
> ## Runs, on the final code
>
> `go build ./...`, `go vet ./...`, `make lint`, `make check-browser`; `go test -p 2 -count=1 -short -timeout 40m . ./internal/engine/ ./internal/core/ ./internal/expr/ ./internal/sql/...`; `go test -p 2 -timeout 20m ./...` in `internal/sqlite/crosscheck`; `go test -count=1 -run '^TestDifferential$' -timeout 120m ./internal/engine/ -sequences 400` and `S4QL_ENGINE_SIM_SEEDS=100 go test -count=1 -run '^TestSimulation$' -timeout 120m ./internal/engine/`, each **only for the shard that holds your profile**, with `S4QL_TEST_SHARD=i/n` (see `docs/todo/ci.md` and `internal/engine/README.md`; with n equal to the number of profiles a shard is one profile), since CI and the nightly run the others; your planted bugs at 1,000 seeds (`S4QL_ENGINE_SIM_SEEDS=1000 go test -count=1 -timeout 180m -v -run '^TestSimulation_plantedBugs$/^(your bugs)$' ./internal/engine/`) and those existing bugs whose code you changed; `FuzzSQL` for ten minutes; new tests under `-race -count=50`; `make test-engine-race RACESHARD=i/3` timed against `main`. Not the sanitizer, no mutation testing.
>
> ## If the right behaviour is not decided
>
> By this brief, the roadmap, or SQLite: write the question in the report (first line `STATUS: question`), with the statement, SQLite's answer, and your proposal, and wait in your tab. Do not guess on anything that changes what a caller sees beyond this brief, or that changes a storage format. Details (names, messages, which rare single forms are refused) are yours: decide by SQLite's behaviour and the agreed rules, and record them. If you find a fault in existing engine code, reduce it to one statement with SQLite's answer and s4ql's, fix it with a test that fails first if the roadmap decides the behaviour, and put it first in the report.
>
> ## Review
>
> fabrik's `code-review` skill (`fabrik:code-review`), whose panel spans Claude, OpenAI, and Gemini. **Gemini is cancelled: do not start the agy reviewer. The panel is two reviewers: one Claude sub-agent on Opus and one OpenAI reviewer (codex). Say in the report which ran on which commit.** Run its Claude reviewer on Opus (a sub-agent with model opus), not Fable, and any other reviewer sub-agent too: Markus on 2026-12-23, to spare Fable usage. Fix what is right, each fix with a test that fails first. If you change engine code after the panel, run the panel again on that diff. Say in the report which state each family reviewed.
>
> ## Records
>
> `docs/roadmap.md`: the rule, and what is refused, where the roadmap records such things. `docs/todo/schema.md`: under a heading for this step, the decisions, the known differences from SQLite with a statement each, and what is open; delete what the step closes. `internal/engine/README.md`: the profile and the bugs' table. The diary. Not `README.md`, `docs/spec.md`, `AGENTS.md`, or `site/`; if you think the spec needs a change, say so in the report.
>
> ## Report
>
> `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-unique-order/report.md`, first line `STATUS: done` or `STATUS: question`: any fault found in existing engine code first; what runs now and what is refused, with the messages; the rule as written; known differences from SQLite; the search's counts; kinds and floors; planted bugs with counts; the oracle's checks; what moved in other profiles (nothing, shown how); every command with result and duration; the review by family; open points; commits. Under 900 words. Commit everything.

**Interpretation:** Loosen the one rule on total orders in every place that asks it, keep every other refusal, and prove with a profile, planted bugs, and a search that no accepted order can tie.

**Inferred intent:** Applications page by a unique email or slug, and should not have to add a key that decides nothing.

### What I did

I put the rule in one place, `/internal/engine/total.go`. `build.keysOf` gives the keys of each table of a scan, `rowKeys`: the primary key, and the columns of each unique index of which none takes NULL. `rowKeys.apart` asks for one whole set of each table. The LIMIT of a select, a subquery, a body, and an arm (`totalOrder`, `level.tie`), a DISTINCT (`distinct.total`), and a window (`build.orderWindows`) ask it. A body hands on the sets of which its list shows every column, in `level.describe`. The refusals name such a set beside the key, and say why a unique column that takes NULL is not enough. The event has the names of the unique indexes that the statement cannot run without, in `statement.order.unique`.

On the side of the checks, the models of `/internal/sql/stmt/stmttest` take the unique indexes of the oracle's database and ask `TellsApart`. The new profile `uniqueorder` is in slot 43, with the generator in `uniqueorders.go`. Ten planted bugs are in `orderBugs` of `/internal/engine/bugs.go`.

### Why

An application pages by an email or a slug. The key that s4ql asked for after it changed no row, and made the sort longer.

### What worked

Asking one question, "does this set of columns tell the rows apart", in every place, with the positions of the rows of the scan. A join, a body, and a window differ only in which columns they hold.

A search that shares nothing with the profile was cheap to write once the profile ran: `TestSearch`, uncommitted, drew 400 schemas with random unique sets, NULLs in half of the nullable values, and 5 values per column, and compared 11,000 statements of 4,658 forms and orders with SQLite in both directions of `reverse_unordered_selects`, by three paths and several draws of the direction each. With `orderNullable`, `orderAnyTable`, `orderPlainIndex`, or `orderDistinctAny` planted, it found rows that differ, so it does see a tie.

### What didn't work

- The event had no `statement.order.unique` for a body that a level streams and that shows a unique set and not the key, since `describe` made that set the primary key of the rows and the key has no index. The first run of the profile found it. `level.apart` now answers for both.
- The generator expected a refusal of `row_number() over (partition by n order by b)` with `n` unique. The engine ran it, rightly: the rows of one partition are the only ones that are ordered. The terms of PARTITION BY count, and the roadmap says so.
- `judgeJoin` had `the engine refuses the join with "LIMIT under an ORDER BY that can tie; …", and the rules with ""` for a scalar subquery, whose LIMIT the model does not judge. The rule of the text, `stmttest.OrderRule`, now comes first.
- `TestConn_differential` failed at the seed 4611686018491388235 with `the engine refuses the statement with "", and the advice is ""`. The error was `no such table: rooms`, after a roll back of the transaction that had created it.
- `FuzzSQL` found the names in the event in the order in which the build asks for them, `sqlite_autoindex_u3_4,sqlite_autoindex_u3_2`. They are sorted now, so that one set of indexes has one text.
- `orderPartShown` was found by none of 100 seeds. It read the bugs of the inner level, which has none, and the generator seldom ordered by the one column shown of a pair. Both are fixed.
- `TestEngine_windowBody` still expected the refusal of `row_number() over (order by code)` with `code int not null unique`. It now has a column that takes NULL.

### What I learned

SQLite's shell on this machine is 3.54.0, and the pinned build is 3.54.1, so every comparison went through the repository's binding. An index that is needed for the order need not be the one that the statement reads by, which is why the event has an attribute of its own.

### What was tricky

The DISTINCT. It asks each column that the order leaves out for the key of its own table, so a unique set of one table says nothing of a column of another.

The indexes of the oracle can differ from those that the generator remembers: a roll back brings an index back. So a statement that needs a dropped index carries an advice that tolerates that it runs, and the models read the indexes from the database.

### What warrants review

`rowKeys.apart` and `tableKeys.shownBy` in `/internal/engine/total.go`, and `level.describe` in `/internal/engine/body.go`: whether a set that a body shows tells its rows apart. `BodyModel` in `/internal/sql/stmt/stmttest/bodymodel.go` answers the same question on its own. `TestEngine_uniqueOrder` in `/internal/engine/unique_test.go` has the statements of each kind, and the event against a `drop index` of every index.

### Future work

A `where` that pins a column of a set, or excludes its `null`, could make more orders total from the text alone. An order with columns after a set that decides it sorts, though an index gives the order. Both are in `/docs/todo/schema.md`.

## Step 2: What the review found

**Author:** unique-order builder

### Prompt Context

**Verbatim prompt:** none; this is the self-review that the brief of step 1 asks for: "Use the `fabrik:code-review` skill".

**Interpretation:** Two reviewers, Claude on Opus and codex, read the commit b6b51525. Fix what is right, with a test that fails first, and run the panel again on the result.

**Inferred intent:** What an event or a refusal says must be true, as the rows are.

### What I did

Neither reviewer found an order that is accepted and can tie. Both found, each on its own, that two of the texts were untrue:

- **The event named an index that the statement does not need.** `select k from p order by e, f limit 2` with two unique sets named the first, and ran on without it. `rowKeys.apart` now names an index only where the order has no other set of its table, `numbersRows` is asked before the keys, and a `distinct` body counts as told apart by all its columns.
- **The refusal of a join offered alternatives that tie.** `include u.k, v.k, or u.email, which is unique and NOT NULL, or v.code, …` read as if `v.code` alone would do. It now says what each set stands in for: `include u.k, v.k; u.email, which is unique and NOT NULL, does in place of u.k; v.code, which is unique and NOT NULL, does in place of v.k`.

Both also found why the checks had let the second one through: the models compared the start of the refusal of a join and of a body alone. `JoinModel` and `BodyModel` now build the whole text. `CompoundModel` compares `statement.order.unique`, which it had left out, and so does `BodyModel` for a `distinct` with a `limit` over a table.

Smaller ones: the refusal of a body beside a table (`/internal/sql/stmt/rewrite.go`) still asked for primary keys alone, and the generator counted a refusal after a `drop index` of a set that had never made the order total. It now draws the statement before the drop too, and only for a set without `null`.

I left two as they are. A comma in the name of an index makes the event's list ambiguous, which no real name does. A body that shows one column under two names passes on the first alone, as it does for the primary key; that is in `/docs/todo/schema.md`.

### Why

An agent reads the refusal and writes what it says. If one of three offers ties, it gets a second refusal, or stops trusting the text.

### What worked

A second search, `TestAdvice`, also uncommitted. It takes a refusal at its word: for each subset of the alternatives in the message it writes the order that the message describes, and runs it. For each statement that runs, it drops each unique index in turn, and compares whether the statement is refused with whether its event named the index. 4,859 orders from advice ran, 1,221 of them with an alternative, and 11,159 drops agreed with the event.

### What didn't work

- `PlanDistinct` inside `planBody` panicked for `cte-121` of `TestGenerated` in `JoinModel.conditions`, on the conditions of a select whose subqueries the plan of a body holds elsewhere. `distinctNeeds` asks for the order alone.
- The full text in `BodyModel` first took a set that takes `null` as the key: `and the rules with "… order by  too; e, which is unique and NOT NULL, does in place of "`.
- A recount of the four count files ended with exit code 144 in the middle, with two of the four written. I ran the other two again.

### What I learned

A check that compares the start of a message says nothing of its end. The planted bugs had not shown it, because each of them changes whether a statement runs.

### What was tricky

What "needs an index" means where there is a choice. With two unique sets in an order, each can go alone, and not both. The event names neither, since it answers what one `drop index` breaks.

### What warrants review

The wording of the refusals, in `tableKeys.beside` of `/internal/engine/total.go`, and `bodyKeys.lacks` in `/internal/sql/stmt/stmttest/bodymodel.go`, which writes the same on its own.

### Future work

None beyond step 1.

## Step 3: The second review

**Author:** unique-order builder

### Prompt Context

**Verbatim prompt:** none; the brief of step 1 asks to run the panel again if engine code changes after a review.

**Interpretation:** Claude on Opus and codex read the commit 1ba2a824. Fix what is right, and look for the same fault elsewhere.

**Inferred intent:** The same as in step 2.

### What I did

Again neither found an accepted order that can tie, nor a statement that ran before and is refused now. They found faults in what the event and the refusals say:

- **The event of a `distinct` over a `distinct` body named an index that nothing needs** (both). `select distinct u, v, u + 1 as z from (select distinct u, v from t) order by u, v limit 3` runs without the index too. `build.totalDistinct` now asks `level.apart` first.
- **Over a body, a refusal called a column unique and `NOT NULL` that is neither there** (both): a left join fills it with `null`. It now says `; c does in place of vk`.
- **An offer could ask for a column that the order has** (codex), and a column named twice in an `order by` is refused. It now names the rest: `; b, which with s is unique and NOT NULL, does in place of k`.
- **A refusal asked for the alias `x` though nothing that it names needs it** (Claude), since my change had named the columns that the order holds.
- **The models did not see these** (both). `BodyModel` now decides a `distinct` over a body, refusal and event, and takes the alias clause only beside a name with `x.`. `JoinModel` builds the whole refusal of one table. The generator draws a `distinct` over a body, and a `distinct` body.

Not changed: `distinct` over a body that is a join counts each column as one of every table, so an order that decides the listed columns can be refused. That is so for the primary key on `main` too, and is in `/docs/todo/schema.md`. A comma in the name of an index stays ambiguous in the event.

### Why

Three of the five are texts that an agent would follow or a person would believe.

### What worked

Overlays that change one line of the engine each, against the models. With one that dropped the advice of a single table, `TestDifferential` passed: codex had been right that nothing compared it. After the change to `JoinModel` it fails in 5 sequences.

`TestAdvice` with the new forms, 700 schemas: 6,820 orders from advice ran, 1,582 of them with an alternative, none of which named a column twice, and 15,847 drops agreed with the event.

### What didn't work

- The first version of the `distinct` in `BodyModel` read `s.Results`, which is nil for a list of plain columns: `the engine refuses the select with "LIMIT on SELECT DISTINCT under an ORDER BY that can tie; add k, l to the ORDER BY (at offset 140)", and the rules with "" at offset 0`.
- The whole refusal in `JoinModel` became part of a counted kind: `uniqueorder reaches "reached: uniqueorder: refused by the rules: LIMIT under an ORDER BY that can tie" 0 times, and at least 17 were expected`.

### What I learned

The first review had asked whether an advice runs, and my search checked that. `order by x, a, a, b` was not caught, because the search left out a repeated column itself, as the generator does. A check that repairs its input hides the fault.

### What was tricky

`unique` is a property of a table, and a body shows rows of a join. What holds there is weaker, and still enough: with one set of each table in the order, no two rows tie, though no column of the order is unique.

### What warrants review

`distinctApart` in `/internal/sql/stmt/stmttest/bodymodel.go` against `build.totalDistinct` in `/internal/engine/distinct.go`.

### Future work

None beyond step 1.

## Step 4: The third review

**Author:** unique-order builder

### Prompt Context

**Verbatim prompt:** none; as step 3, since engine code had changed again.

**Interpretation:** Claude on Opus and codex read the commit df36656e.

**Inferred intent:** The same as in step 2.

### What I did

No accepted order that can tie, for the third time. The Claude reviewer had run a hunt of its own with 16,500 seeds over nested bodies, joins, windows, and `distinct`: about 7,300 accepted statements gave SQLite's rows, and each event agreed with a drop of each index. Fixed:

- **The event of an outer order over two `distinct`** (codex): `select code from (select distinct code, u, u + 1 as n from (select distinct code, u from v)) order by code, u limit 2` named an index. `level.describe` now keeps the columns of the inner `distinct`.
- **A statement that is refused for one order named the index of another** (Claude). Such an event has no `statement.order.unique` now.
- **"several rows can have NULL there" is untrue of a body whose `where` leaves none** (codex). A body now says `; n does not count, since NULL is allowed there`.
- **`distinctApart` of the model passed over a `*` beside other items and over an expression of ordered columns** (codex), so it could have called a tie an order. The engine was right in both.
- **No profile drew a join in a subquery with a `limit`** (Claude). `uniqueorder` draws one now, in a select, where `JoinModel` judges it.
- **`TestPair_checkWindow` failed,** since my change had taken the names of its kinds from the profile, which that test does not set. None of the reviewers found it; I ran into it when I followed up a finding of codex on another test.

Not changed: the advice for a `distinct` over a body that is a join names a key where a unique set of that table is in the order already. It runs, and is longer than needed.

### Why

As in step 3.

### What worked

Asking the reviewers for a statement with each finding: every one could be run at once.

### What didn't work

- The short suite timed out: `panic: test timed out after 40m0s, running tests: TestSimulation_plantedBugs (22m46s)`, with a load of 100 on twelve cores from other sessions. So it had not told me of `TestPair_checkWindow`.
- A join in the subquery of an update: `update rooms set w = null where p in (select p.k from people as p join people as r …) []: the engine does not support it: s4ql: not supported: LIMIT on a join without ORDER BY on both primary keys`. Nothing judges the refusal of a join in a write, so the profile draws it in a select alone.

### What I learned

A timeout hides the failures of the tests before it, since a parent that waits for parallel subtests prints nothing. I should have run the suite without the planted bugs at once.

### What was tricky

Which columns of nested `distinct` tell the rows apart: the inner ones are fewer, and they do so for as long as every body shows them.

### What warrants review

`level.describe` in `/internal/engine/body.go`, and the merge with `main`, where `subqueries.total` has a new branch for correlated subqueries. This branch has `build.totalSubqueries` in place of that function.

### Future work

The advice for a `distinct` over a body that is a join.

## Step 5: The merge of `main`

**Author:** unique-order builder

### Prompt Context

**Verbatim prompt:** "Lead here, to every builder: the machine load is near 100 on twelve cores, because ten builders run at once, and whole-suite runs now take hours (one verification took six and a half hours). From now on: locally run only the tests your change touches (single tests, your own profile shard, your planted bugs at default size), one process at a time. For everything whole (the -short suites, the full-size differential and simulation, race shards, asan, nightly sizes) use CI instead of this machine: you may now push your branch and open a DRAFT pull request (gh pr create --draft; title starting with "Draft:"), read its 42 checks with gh pr checks, and fix what fails; name the pull request in your report. Do not merge it. Stop any long local run you have going that CI would cover."

**Interpretation:** Stop the long runs, push, and let CI check the branch.

**Inferred intent:** Less load on the machine that ten builders share.

### What I did

Stopped the runs of the planted bugs, the fuzz test, and the overlays, and merged `main`, since a pull request with conflicts gets no checks. `main` had correlated subqueries, whose LIMIT `subqueries.total` checks in the subquery that is built for any row. `build.totalSubqueries` does so now, so a correlated subquery takes a unique set as well. New cases of `TestEngine_uniqueOrder` hold its rows, its refusal, its event, and a dropped index. The profile `uniqueorder` is the last of 41.

### Why

A LIMIT of a correlated subquery that went unchecked could have given another row than SQLite.

### What worked

The merge had already carried the new branch of `subqueries.total` into the function that replaced it, so only its call had to change.

### What didn't work

`TestEngine_windowBody` still expected the old text for a body: `Expected "… order its window by k too; code is unique too, but several rows can have NULL there (at offset 13)", but got "… code does not count, since NULL is allowed there (at offset 13)"`.

I first resolved the conflicts of `/internal/engine/testdata/reached/TestSimulation.tsv` with a script that added the counts of both sides, and took that back: the file says that no number in it is edited by hand. It now has the rows of `main` and those of the two cells of `uniqueorder`, each as a recount wrote it. The totals of the environments `default` and `hammer` are those of `main`, so their pinned numbers of integrity checks are too low until a recount.

### What I learned

In a sharded run, the rows of a whole environment are not checked, so the shard of a profile passes with stale totals.

### What was tricky

Nothing beyond the counts.

### What warrants review

`build.totalSubqueries` in `/internal/engine/total.go`, and its call for an update and a delete in `/internal/engine/operator.go`.

### Future work

`S4QL_RECOUNT=1 go test -count=1 -run '^TestSimulation$' -timeout 120m ./internal/engine/` on the merged code.

## Step 6: The fourth review and CI

**Author:** unique-order builder

### Prompt Context

**Verbatim prompt:** none; the brief asks for the panel again when engine code changed after it.

**Interpretation:** Claude on Opus and codex read the merged commit 3ccdfda5.

**Inferred intent:** The merge could have broken what the reviews before it had found right.

### What I did

Neither found an accepted order that can tie. The Claude reviewer ran 15,500 statements of its own, 7,773 of them accepted, and dropped each index for each accepted one: no difference from SQLite and no wrong event. Fixed: five passages in the documents that still named the primary key alone, and a comment whose lines had lost their breaks. The README now says that a statement that fails can have `statement.order.unique` too (codex).

Not changed: a comma in the name of an index is ambiguous in the event; `orderNeeds` of the model gives no index for a subquery that orders by the alias of a constant, which would report a right event and hide none; the model of `distinct` leaves the event of a statement with a scalar subquery out; and the advice for a join lists the whole key, also the columns that the order has, as before.

### Why

The passages would have given the next reader the old rule.

### What worked

A search of the reviewer's own, on a copy of the repository, that shares nothing with the models of the branch.

### What didn't work

Nothing failed in this step.

### What I learned

The old rule stood in more places than a search for `LIMIT` finds. "primary key" finds them.

### What was tricky

Nothing.

### What warrants review

The open item in `/docs/todo/subqueries.md`: no profile draws a correlated subquery that needs a unique set.

### Future work

That item.

## Step 7: Foreign keys, the cold open, and the nightly sizes in CI

**Author:** unique-order builder

### Prompt Context

**Verbatim prompt:** "Lead here, to every builder: #414 (cold open: one GET per commit) and #406 (foreign keys) are on origin/main. #414 moved the engine simulation schedule: when you merge origin/main, recount with S4QL_RECOUNT=1 go test -run "^TestSimulation$" ./internal/engine/ (CI checks internal/engine testdata TestSimulation.tsv and cannot write it), and show by script that only what your change explains moved." And later: "do NOT merge main or recount now unless you are about to report. Merge origin/main and recount exactly once, as your last step before the final report, one process, nothing else running beside it."

**Interpretation:** Merge once more, recount once, and compare each row with those of `main`.

**Inferred intent:** Counts that a run wrote, at the price of one run for each builder.

### What I did

Merged foreign keys, which took slot 41, so `uniqueorder` is the last of 42 profiles, and then the cold open. A first recount was running when the second message came, and I stopped it, since the planted bugs were still open. The workflow `Nightly` ran on the branch at 2146443e for the sizes that the brief asks for. Its fuzz tests, 400 sequences, 100 seeds, and the bugs of the core passed.

### Why

The machine was at a load of 100 to 195.

### What worked

A nightly run on the branch found what 60 seeds of each bug had not.

### What didn't work

Three planted bugs of this branch failed at 1,000 seeds with `finds the bug by another violation`: `orderNullable`, `orderFirstColumn`, and `orderPartShown`. In each, a bug made the engine name fewer columns in a refusal over a body, such as `order by a too` for `order by a, b too`. The list of symptoms has that text now. These three have not run at 1,000 seeds since.

Nine other bugs failed there. Seven of them: `groupRankTies`, `spoolFirstDirection`, `groupRankDraw`, `spoolFirstTerm`, `groupRankSecond`, `groupInputForward`, and `existsAlways`. Each seed gives a violation on 70ce72e9 too, so they are not of this branch. `aggSubqueryNullZero` (seed 13939) and `sumEmptyZero` (seed 19475) do on ee366010, the `main` with correlated subqueries, and not on 70ce72e9.

The recount failed once: `no run reaches "uniqueorder: refused by the rules: LIMIT on SELECT DISTINCT without ORDER BY", which is required, three times: the runs reach it hammer 2, hammer/uniqueorder 2 times`. The schedule of the cold open had moved it from three to two, so the kind is left out with a note, and the second run (636 s) wrote the file. By script, no row of another profile moved against `main`, and each total of `default` and `hammer` is that of `main` plus the row of `uniqueorder`, but for 17 that differ by one or two, where `uniqueorder` reaches a kind fewer than three times and so has no row. JSON (#408) landed on `main` during the recount, and conflicts. So CI has not run on this commit.

### What I learned

A list of symptoms that holds for 60 seeds says little about 1,000.

### What was tricky

Telling the failures of `main` from those of the branch. Replaying one seed on an archive of each commit takes seconds.

### What warrants review

The symptoms `ties` in `/internal/engine/simulation_test.go`, and the counts of `TestSimulation.tsv`.

### Future work

A nightly run of the three bugs, which the next one on `main` gives.

## Step 8: The fifth review

**Author:** unique-order builder

### Prompt Context

**Verbatim prompt:** "Lead here. Yes, but not yet: schema-read (#413) is being merged with main now and lands next; merging twice would cost two recounts. Wait. I will tell you when #413 is on main; then merge origin/main once, recount once with nothing else running, push, and let CI run on the head. Meanwhile, without any heavy run: have Opus and codex (gpt-6.3-astra) read what no reviewer has read since 3ccdfda5, and write the proposed README sentence into your report only (the lead has the README updated)."

**Interpretation:** Both reviewers read the resolutions of the three merges, by `git show --remerge-diff`, and the three commits beside them.

**Inferred intent:** The merges were the part that nobody had read.

### What I did

Neither found a fault in the engine, nor anything that the merges lost or doubled. Fixed:

- **The symptoms of the planted bugs missed a window** (both). The Claude reviewer found a seed that shows it, 4611686018427393739 with `orderPartShown`: `order its window by a too`, where the rules name `b, a, o`. `tiesBySet` has the texts of a window over a body and over a join too.
- **The symptom of step 7 took any refusal** (both), also one at another offset. `namesOther` asks for the same kind and offset and other columns, and only the five bugs that take a set for unique have these texts.
- **Counts in the engine's README** (both) left out the seeds and sequences of `uniqueorder`, two of them also those of `correlated`.
- **Three passages of documents and a comment** said more than is true: `BodyModel` compares the kind alone where a body hides the key, and a `row_number()` is an expression that can make an order total.

### Why

A list that is too wide hides the next fault, and one that is too narrow fails a night.

### What worked

Giving the reviewers the resolutions alone, with the whole diff beside them.

### What didn't work

The first `namesOther` asked for the same kind always, and `orderPartShown` failed with `finds the bug by another violation`: where a body hides the key, the engine with the bug can refuse the merged body as a table.

### What I learned

The three bugs had to be thought through by the place where each is planted, not by the seeds that failed.

### What was tricky

Nothing else.

### What warrants review

`tiesBySet` and `namesOther` in `/internal/engine/simulation_test.go`.

### Future work

The five bugs of `tiesBySet` at 1,000 seeds, which have not run since the change.
