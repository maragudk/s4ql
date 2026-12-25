# Diary: `row_number()` and `count(*) over ()`

Every window function is refused today. This task builds two, `row_number() over (...)` and `count(*) over ()`, in the select list, with SQLite's numbers, an order that never depends on SQLite's plan, and refusals that name a rewrite that runs.

## Step 1: The brief

**Author:** window-functions builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-window-functions/brief.md and carry it out.

The brief:

> # Brief: two window functions
>
> You are a builder for s4ql (`maragu.dev/s4ql`). You work in the git worktree `/Users/maragubot/Developer/s4ql/.claude/worktrees/window-functions`, on the branch `window-functions`, new from `main` at 7ef50937. Work only there. Commit; do not push and open no pull request: the lead does. No attribution lines. Interact with no project outside this repository (reading is fine).
>
> Read first: `AGENTS.md` (its Memory section binds you: SQLite's answer or an error; prefer one supported form and a refusal that names a rewrite that runs; no skipped or timing-dependent tests; `encoding/json/v2`; the nightly entry; formats break freely and no migration is built; the browser simulator never decides a design; compute is not free; scratch only in `~/scratch/s4ql/window-functions/`, delete only that), `docs/spec.md`, `docs/roadmap.md`, `docs/todo/aggregates.md`, `docs/research/refusals-2026-12-22.md`, `internal/engine/README.md`, and how the last feature was built and checked: `docs/todo/joins.md` and pull requests #372 and #374 (`git log`). Use fabrik's `go`, `git`, `sql`, `observability`, and `diary` skills. Write the first step of this work's diary from this brief before you start.
>
> Several other builders work at the same time, each in a worktree of its own: on `or` in conditions, on `select distinct`, and on others named below. All touch the statement pass, the engine, and `internal/sql/stmt/stmttest`. To keep the merges small: add a profile of your own (`windows`) **in slot 35 of the profiles, which is reserved for you: a profile's seeds derive from its slot, and the slots below it that are unused on `main` are reserved for branches that merge before yours, so leave them unused**, and move no other profile (no pinned digest of another profile, no row of another profile in the count files under `testdata/reached`: show it by script); keep changes to shared functions minimal and local; do not reformat or reorder what you do not change. The machine is shared with them: **at most two test processes at once, and `-p 2` on every `go test` over several packages.**
>
> ## What to build: two window functions
>
> Every window function is refused today. Markus decided on 2026-12-23 that two are built, and only these: `row_number() over (...)` and `count(*) over ()` (`docs/todo/next-forms.md`, item 6; `docs/research/next-forms-2026-12-23.md`, row 10: 9 of 24 sampled applications use window functions, `row_number` 7, and `count(*) over ()` for "rows of this page and the total"). Read `docs/todo/aggregates.md`, `docs/todo/limit-order.md`, `docs/todo/distinct.md` (how grouping and sorting use the spool and the statement's budget `Options.SpoolLimit`), and the roadmap's "Order of rows and expressions" first.
>
> 1. **`count(*) over ()`** in the select list of a `select` over one table or a join, beside other columns and expressions, with `where`, `order by`, and `limit`: every returned row carries the number of rows that the statement has before `limit` (after `where`, and after `group by`/`having` if the statement groups: measure SQLite). The rows must be counted before the first is returned: through the spool, charged to the budget. `count(*) over ()` with `distinct`, with aggregates: SQLite's answer or a refusal with the rewrite.
> 2. **`row_number() over (order by ...)`** and **`row_number() over (partition by ... order by ...)`**, in the select list: the number of the row in its partition, in the window's order. SQLite's rules, measured with the pinned 3.54.1: the window's `order by` against the statement's `order by` (independent; the statement's decides the output order; without one, SQLite's output order is the window's sort in practice but not promised: decide by s4ql's rule for a statement without `order by`, and refuse with the rewrite "add ORDER BY" if the row order would otherwise depend on SQLite's plan); ties in the window's order (SQLite numbers them in the order rows arrive: s4ql must require a total order for the window, as `limit` does, by the existing rule that the primary key makes an order total, and refuse with the columns to add otherwise); NULLs in the order; `partition by` an expression; `row_number() over ()` without order (refuse with the rewrite, same reason).
> 3. **Where a window function may stand:** the select list only, as SQLite has it (its error elsewhere: `misuse of window function`). Filtering on it needs a subquery in `from` or a CTE: if those are on `main` when you start or merge (`select * from (select ..., row_number() over (...) as rn from t) where rn = 1`, the "latest row per group" shape that most of the seven applications use), that shape must run and is the main test of the feature; a body with a window function is never merged into the outer statement.
> 4. **Stays refused, each with a rewrite that a test follows:** every other window function (`rank`, `dense_rank`, `lag`, `lead`, `first_value`, `sum(...) over`, `count(x) over (partition ...)`, ...), frames (`rows between`), named windows (`window w as`), `filter`. The rewrites the research gives: latest row per group by `max` with `group by` and a lookup; a running sum in the application.
> 5. **Planted bugs** include: the count taken after `limit`; the count taken before `where`; the number restarting never (partition ignored); restarting at every row; the window's order replaced by the statement's; numbers assigned in output order; the buffered rows not charged to the budget; a window function inside a merged CTE body filtered before numbering.
>
> ## How it is checked (all of it is part of the task)
>
> 1. **Hand-written tests** for each rule, each compared with SQLite 3.54.1 through the tests' oracle helpers.
> 2. **A search of your own against SQLite,** not committed: several thousand generated statements of the new form, in every draw of directions, comparing rows, order, error with code and offset, the rows before an error, and for writes the table's contents afterwards. Report counts by kind. Each difference is a fault to fix, a refusal to add, or a difference to record with its statement; none is excused silently.
> 3. **Generated checks:** the profile `windows` in `internal/sql/stmt/stmttest`, drawn by every generated check (`TestDifferential`, `TestConn_differential`, `TestSimulation`, the driver's `TestGenerated`), with kinds and floors in `testdata/reached`, and seeds for `FuzzSQL`. Follow how the profile `joins` and `stmttest.JoinModel` did it in #374, including its review's lessons: the oracle compares operator and offset of an error, a missing event fails, and a model hands what it cannot hold to the direct comparison with SQLite.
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
> fabrik's `code-review` skill (`fabrik:code-review`), whose panel spans Claude, OpenAI, and Gemini. **Gemini's quota is spent until 29 December: do not start the agy reviewer; run a second, independent OpenAI reviewer (codex) in its place, with another focus than the first (one on correctness against SQLite, one on the tests and the oracle), and say so in the report.** Run its Claude reviewer on Opus (a sub-agent with model opus), not Fable, and any other reviewer sub-agent too: Markus on 2026-12-23, to spare Fable usage. Fix what is right, each fix with a test that fails first. If you change engine code after the panel, run the panel again on that diff. Say in the report which state each family reviewed.
>
> ## Records
>
> `docs/roadmap.md`: the rule, and what is refused, where the roadmap records such things. `docs/todo/aggregates.md`: under a heading for this step, the decisions, the known differences from SQLite with a statement each, and what is open; delete what the step closes. `internal/engine/README.md`: the profile and the bugs' table. The diary. Not `README.md`, `docs/spec.md`, `AGENTS.md`, or `site/`; if you think the spec needs a change, say so in the report.
>
> ## Report
>
> `/private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-window-functions/report.md`, first line `STATUS: done` or `STATUS: question`: any fault found in existing engine code first; what runs now and what is refused, with the messages; the rule as written; known differences from SQLite; the search's counts; kinds and floors; planted bugs with counts; the oracle's checks; what moved in other profiles (nothing, shown how); every command with result and duration; the review by family; open points; commits. Under 900 words. Commit everything.

**Interpretation:** number rows and count them in the engine, with the statement's spool and budget; demand a total order for the window, as `limit` does; refuse every other window form with advice that runs; and check it by hand-written tests, a search against SQLite, a generated profile, planted bugs, and broken oracles.

**Inferred intent:** the two forms cover most of what sampled applications do with window functions: the total beside a page of rows, and the latest row of each group.

### What I did

I read the spec, the roadmap, the notes on operators, and the code of `count(distinct x)` and of DISTINCT, and then probed SQLite 3.54.1 through a small program outside the tree for what it does with every form near the two: names, aliases, errors and their offsets, frames, `NULLS LAST`, windows in conditions, in RETURNING, and in subqueries. The statement pass came first: `/internal/sql/stmt/window.go` parses the two forms to an `ExprWindow`, and refuses every other form with a message that says what to write.

### Why

The refusals are half of the feature. A form that the pass does not name would reach the engine as something else, or give a message that helps nobody.

### What worked

Writing the table of refusals as a test before the code, `/internal/sql/stmt/window_test.go`, and near misses of each form in `/internal/sql/stmt/generate_test.go`.

### What didn't work

My first messages for a window in RETURNING advised to select the column on its own there, which is refused too. The message now says to leave it out and to count or number the rows that come back.

### What I learned

SQLite numbers the rows of a `row_number()` without ORDER BY as its plan visits them. It gives `misuse of window function` for a window outside the select list, but `misuse of aliased window function n` for its alias there, and reads a NULLS FIRST in a window that it refuses nowhere else.

### What was tricky

The order of the errors: a refusal by the pass comes before SQLite's errors of names, which only the engine can give. The pass therefore refuses only what it can judge from the text.

### What warrants review

`windowForm`, `windowTerm`, `noWindow`, and `windowPlace` in `/internal/sql/stmt/window.go`, and the wording of the messages.

### Future work

`row_number()` over groups and aggregates over partitions, which are listed as open in `/docs/todo/aggregates.md`.

## Step 2: The engine, and a fault in the names of a join's ORDER BY

**Author:** window-functions builder

### Prompt Context

**Verbatim prompt:** as in step 1.

**Interpretation:** the brief's rule: rows after WHERE and before LIMIT, a total order for the window, and every held row charged.

**Inferred intent:** numbers and counts that no index and no plan can change.

### What I did

`/internal/engine/window.go` runs the windows. Each different window of a `row_number()` has a spool that sorts the rows by its terms, and a last spool holds them in the order of the statement, at most LIMIT of them. `count(*) over ()` is the number of rows that went in. For groups, `windowGroups` holds the groups that pass HAVING and counts them. The statement event has `statement.windows` and `statement.windows.rows`.

My search against SQLite found a fault that was there before: `select lower(a.v) as x from a join b on b.k = a.k order by x, a.v, v` gave the error `column named twice` with the offset of the wrong term, because `checkResolvedKeys` in `/internal/engine/join.go` numbered the terms without those that an alias of an expression names. It is fixed with a test in a commit of its own.

### Why

One spool for each window is the simplest thing that gives numbers in one order and rows in another, and the spools already sort, charge, and move to disk.

### What worked

A search of my own from the first day, thousands of statements against SQLite in both directions of the draw. It found the fault above and most of the mistakes below.

### What didn't work

- The engine had no limit on the terms of a window. SQLite gives `too many terms in ORDER BY clause` for more than 2,000 terms of PARTITION BY and ORDER BY together. It comes after the errors of names, and before s4ql's refusals.
- `select min(g) as x0, b as x1, b as x2, min(g), count(*) over () from p group by b order by x0, x1` ran where SQLite gives `string or blob too big`, at a length limit of 1,000 and a text of 480 bytes. SQLite copies an aggregate for each place that names it, also in ORDER BY. The check of the length now counts the sort keys of the groups. A late run of the search with a new seed found it, after 40,000 statements with other seeds had not.

### What I learned

SQLite makes records of a row in several sorters for one window, and which ones it makes depends on the plan. So the engine refuses a row whose longest possible record is over the limit, which is conservative, and says so.

### What was tricky

The direction of the draw. It must decide the order of rows that tie, never a number, and the event must name it exactly where it decides something.

### What warrants review

`build.windowRows`, `build.lengthOf`, and `resultList.numbersRows`, which decides whether an ORDER BY by the alias of a number is total.

### Future work

The last spool can be skipped where the statement has the order of its window.

## Step 3: The generated checks

**Author:** window-functions builder

### Prompt Context

**Verbatim prompt:** as in step 1.

**Interpretation:** a profile in slot 35 with a model, drawn by the four generated tests, `FuzzSQL`, planted bugs, and broken oracles.

**Inferred intent:** checks that report a wrong number, count, or event by themselves, without moving any other profile.

### What I did

`stmttest.Windows` has the slot 35, which is over the 32 that a seed divides by. Raising `Slots` would have moved every seed of every profile, so a slot from 32 on has its seeds from `1<<32` on. `stmttest.WindowModel` computes the numbers and counts in Go from the rows that SQLite gives for the WHERE. Thirteen planted bugs are found by the violations that the model names.

After merging `main`, which had brought another profile, I recounted the four files of `testdata/reached`. A recount draws the directions anew, so 7 rows of other profiles came out one to three higher or lower. A script put `main`'s rows back for every other profile, so that only rows of `windows` are new.

### Why

A model that shares nothing with SQLite's window functions or with the engine's is a second opinion beside the direct comparison, and it can judge the event.

### What worked

Copying the shape of the model of `count(distinct x)`, down to the names of its violations, which the planted bugs match.

### What didn't work

- In the simulation the model predicted another access than the engine for a grouped select with ORDER BY, since it asked for the access of the grouped statement.
- `windowUncharged` first showed as other violations than its own. Each spool now has a budget of its own while the event keeps the sum, so only a probe of the budget finds it.
- In the driver's test, an advice that followed a rolled-back `create table` failed with `no such table`, which is right and is now accepted.
- `FuzzSQL` judged a windowed select by the models of other forms. It now has `pair.checkWindow`.

### What I learned

The profile's tables need keys in the order of no column, so that a number in the order of the key, of a column, and of arrival are three different numbers. Otherwise several planted bugs give the right rows.

### What was tricky

The kinds: a floor is a third of what a full run reaches, and a kind that a run reaches fewer than three times checks nothing and must go.

### What warrants review

`WindowModel.order` against `resultList.numbersRows`: both decide what is total, each on its own.

### Future work

None beyond the open points of step 2.

## Step 4: The reviews and the final checks

**Author:** window-functions builder

### Prompt Context

**Verbatim prompt:** "Lead here, a note for your self-review, no reply needed: Gemini quota is back (aiusage shows 0% used), so run the code-review panel with all three families (Claude on Opus, OpenAI, Gemini) instead of a second OpenAI reviewer in place of Gemini. Carry on." Later: "Lead here, a correction, no reply needed: I was wrong about Gemini. Its quota is still spent (agy answers 429 until 31 December). Review as your brief says: a second, independent OpenAI reviewer in place of Gemini. Carry on."

**Interpretation:** review the branch with a panel, fix what holds, and review the fixes again.

**Inferred intent:** no wrong answer and no weak check reaches the lead.

### What I did

Eight rounds of review. The first read the whole branch with Claude on Opus and two OpenAI reviewers, the second the whole branch with all three families, and the third the fixes with all three. When the second message came, both rounds with `agy` had already finished with full reviews. The next two rounds had two OpenAI reviewers with different focus and Claude on Opus. In the sixth and seventh `codex` ended both of its reviewers with `This content was flagged for possible cybersecurity risk`, so the eighth had two reviewers of Claude on Opus with different focus.

The fixes are in the check of the length limit (`/internal/engine/window.go`), in the messages of `/internal/sql/stmt/window.go`, and in the oracle: `/internal/sql/stmt/stmttest/windowmodel.go` and `checkWindow` in `/internal/engine/window_test.go`. Beside the tests I ran an own search of generated statements against SQLite, which is not committed.

### Why

A sort of SQLite holds a record that s4ql does not build, so SQLite can fail with `string or blob too big` where s4ql would give rows. s4ql refuses such a row, and most findings were about how long that record can be.

### What worked

Following each finding with a statement that shows it. Two reviewers reasoned about the same check from opposite sides: one that it refused too little, one that it refused too much.

### What didn't work

- I removed the bound for a value that random bytes choose, since it refused `coalesce(hex(randomblob(k)), '')` on tiny rows. All three reviewers of the next round then showed that a long value could be given: `select k, s, case when hex(randomblob(1)) = '00' then '' else s end, row_number() over (order by k) from t order by k desc`, where SQLite gives `string or blob too big`. Measuring the row again as it is given missed groups and the rows that a `limit` drops. A value whose length random bytes can decide now counts as the longest that it can be, by a bound that adds the constants instead of multiplying them.
- That bound brought a panic, `index out of range [1] with length 1`, for `select g, count(*) over () from p group by g order by max(k) desc`: the sort terms that break ties come into the list after I had read it. My search and a reviewer found it, and no test did, since every grouped test had a total order.
- The fallback of the oracle excused a different sign of a zero before it compared the order of the rows, so a wrong order passed with it.
- The model compared the message of a refusal with an unquoted, unqualified name, and called correct refusals of `x.k` and `"a.b"` faults.
- Several rewrites led to a second refusal, or to another value: `select distinct count(*) over () from p limit 0`, `sum(max(k)) over ()`, and `select distinct count(*) over (), max(k) from p`.
- My search reported a wrong sign of a zero that was its own mistake. SQLite reads an index for the order of `group by` also with `not indexed`, so a scan in the order of the key has to be a subquery with `order by k limit -1`.

### What I learned

The sign of a zero that a term of `group by` computes is that of the first row that the access reads, in both engines, and is the same with and without the window function.

### What was tricky

An excuse in an oracle has to say exactly what it excuses. Each of the three that I wrote too wide hid another fault: the zeros, the errors of evaluation, and the symptom "another error" of planted bugs that only number rows.

### What warrants review

`windowLength` in `/internal/engine/window.go`. It is the one place where s4ql refuses something that SQLite may run, on purpose, for rows near the length limit.

### Future work

`JoinModel` and the fallback compare rows as a multiset where the `order by` can tie, so an order between unequal keys is checked there only by the model.

## Step 5: Keys of several columns, and the final checks

**Author:** window-functions builder

### Prompt Context

**Verbatim prompt:** none of its own. The brief of step 1 asks for a merge with `main` before the final runs, and `main` had brought primary keys of several columns.

**Interpretation:** a total order of a window now takes every column of each key, in the engine, the model, and the generated statements.

**Inferred intent:** the branch lands on the `main` of today, with checks that know both features.

### What I did

I merged `main`. The engine's rule looped over the primary key already, so `/internal/engine/window.go` did not change. The model in `/internal/sql/stmt/stmttest/windowmodel.go` took the key for one column in three places: the total order, the refusal's names, and the order of rows that tie. In half of its sequences the profile `windows` now gives both of its tables a key of two columns, so a window over their join needs four key columns. Hand-written tests run both functions over a table with such a key, over joins with it, and with a partition that holds the rest of the key.

### Why

A model that knows one key column would have called correct refusals faults, or passed a window that ties.

### What worked

The engine's rule was written for a key of any length from the start.

### What didn't work

- `main` keeps the seeds of the slots from 32 on at `1<<62`, and I had put them at `1<<32`. I took the scheme of `main`, so every seed of `windows` changed, and its digest, its counts, and its planted bugs were measured again.
- The merged simulation panicked on its first seed with `index out of range [0] with length 0` in `CountDistinctModel.evaluate`. `main` had added a case to `run.model` that sends every `count(distinct x)` to that model, before my case for `windows`. Git merged the two without a conflict, and a `count(distinct x)` beside a window function went to the wrong model.

### What I learned

A shard of the last profile is `n/n` with `n` profiles, so its number moves with each profile that `main` adds: it is `32/32` now.

### What was tricky

`extremumDecides` in the model says that the row of a `min` or `max` of the primary key decides the sign of a zero in a group. One column of a longer key does not decide the row, so it now requires a key of that one column.

### What warrants review

The order of the cases in `run.model` in `/internal/engine/simulation_test.go`.

### Future work

None beyond that of step 4.

## Step 6: The merge with names and positions, and the last reviews

**Author:** window-functions builder

### Prompt Context

**Verbatim prompt:** none of its own. `main` moved again while step 5 was under way, with `group by` and `order by` by alias or position (#391). During the step the lead wrote: "Lead here, a correction to my last note, no reply needed: the review panel is two reviewers, one Claude sub-agent on Opus and one OpenAI reviewer (codex). No Fable reviewer, no Gemini, no second OpenAI. Carry on."

**Interpretation:** decide what a window function is as a term of ORDER BY and GROUP BY by its position, by its alias after a `*`, and inside a larger term, and check it as the rest.

**Inferred intent:** the two features work together on `main`, and not only each on its own.

### What I did

I merged `main` a second time. `order by 2` takes a `row_number()` at that position, and an alias after a `*` finds it. A `count(*) over ()` in ORDER BY is refused with one message, whether by its text, its alias, or its position. After a `*` only the engine can tell, so `orderKeys` in `/internal/engine/results.go` refuses it there. GROUP BY by the position of a window function is refused by the pass, and by its alias it gives SQLite's `misuse of aliased window function`.

`listedOut` in `/internal/sql/stmt/stmttest/windowmodel.go` resolves names with `Named` and writes a `*` as its columns, so the model holds both. The profile `windows` writes one in four of the terms that the select list has as a position, and one select over rows in eight has a `*`.

### Why

Git merged most of the two features without a conflict, and neither side had tested the other.

A third merge brought `like` (#392), at the slot before `windows`. A `like` in `where`, in the terms of a window, in the key of a group, and beside a window function gives SQLite's answer or a refusal of this branch without a change to the engine.

### What worked

Forty statements that mix names, positions, and windows, run on both engines and printed side by side before any fix, showed every fault of the merge in one run.

### What didn't work

- `numbersRows` took the number of a result column for its place among the items, which differ once a `*` stands before it. `select *, row_number() over (order by n, k) as x from p order by x limit 3` was refused as an order that can tie. The case could not come up while an alias after a `*` was refused.
- The scope of an alias is now computed a second time in `newResultList`, and I had marked only the first as a window function. `where z is null and (nope is null and q is null)`, with `z` a window's alias, gave `no such column: q` in place of `misuse of aliased window function z`.
- I refused a larger term of ORDER BY that names the alias of a window function. The review found that SQLite takes a column of that name first there, so `select g, count(*) over () as n from p group by g order by max(n) desc, g limit 2` was refused for a false reason. The pass now refuses only a term with the call itself.
- That fix opened two gaps, which the review of the fix found. `order by max(z)`, with `z` a window's alias, reached a lookup of the engine that knew the aliases of aggregates alone. And `order by 0 - rn` lost its rewrite. The pass now refuses the alias in the places where a column could not stand either, and says what to do in both cases.
- Three rewrites lost rows or groups. For `select k, 0 - row_number() over (order by k) as score from t order by score limit 1`, selecting the number alone keeps the wrong row. A `filter` moved into a `where` drops the partitions that it leaves empty. A `distinct` over an expression has to come after the expression is computed.
- `TestCountStar` in `/conn_test.go` still expected `OVER clause (at offset 16)` for `select count(*) over () from users`, and only the run of the root package over the finished code showed it. It has another form over a window now, and a test that reads both functions through `database/sql`.
- The search over seed 31 reported one statement in 355,331, `... g as n ... group by 2, n order by x1`. SQLite gives the rows of s4ql for the tie `p.n desc`: the search had not counted the column `n` as a key of the groups.
- At 1,000 seeds two planted bugs failed with `finds the bug by another violation`. `windowOutputOrder` had wrong numbers before a division by zero, which the model calls `with other rows before its error`. For `windowSecondShared` I had taken two windows with one text, `order by g + ? desc`, for one, but each `?` is a parameter of its own. At 100 seeds neither had come up.
- `FuzzSQL` failed after 110 seconds with `the engine gives evaluation error ("s4ql: subquery used as a value gave more than one row (at offset 25)"), and the rule "s4ql: not supported: correlated subquery (at offset 50)"` for `select * from ts where k=(select * from t1 order by 1)`. `main` fails on it as well, since #391: `correlatedRule` and `subqueryFound` in `/internal/engine/subquery_test.go` took a position after a `*` for the name of a column. The engine was right.
- One of 3,000 seeds of `TestSimulation` reported `the engine gives columns ... rows ["4,0,1,1" "4,null,10,10"], and SQLite for the text 1/1: integer overflow` for `select count(*) over (), g, sum(h), sum(h) from laps group by g order by g limit 2`. SQLite read the rows of a group by an index, and the running total overflowed in that order only. The model computes the total in the order of the access and agreed with the engine, so `judgeWindow` now counts such a statement and accepts it.
- One of 1,000 seeds had shown that `CountDistinctModel.choose` kept a forced index where a condition with NULL leaves nothing to read. The model of joins already had that rule.

### What I learned

ORDER BY takes an alias before a column where the name is the whole term, and a column before an alias inside a larger term.

The profile `aggregates` had drawn `count(*) over ()` as an unsupported form all along, in about one of 2,000 statements. Its texts and digest did not move, but what its runs reach did, since those statements run now. Every count stayed above its floor, and at first I left the rows of `main` in the file. The independent verification recounted them: 29 of the 300 seeds of `aggregates` in `TestSimulation` draw the form, and 317 rows moved there and 19 in the other three files, all of `aggregates`. With only `count(*) over ()` refused again, the same seeds give each of the 886 rows of `main`.

### What was tricky

Two reviews before this merge, the ninth and the tenth of the branch, found 23 points between them, all in the oracle, the tests, and the messages. Most of them were places where the oracle would have accepted a wrong answer, such as an excuse for the sign of a zero that covered every column and not only the grouped ones.

Under the race detector, the shard 3/3 took 1,413 seconds on this branch and 1,034 on `main`, but at a load of 25 against 15, and the shard 1/3 took 1,005 seconds. The part of the planted bugs in 3/3 took 1,010 of the 1,200 seconds of its timeout at that load.
The shard 1/3 took 787 seconds on `main`. The difference is the load of the machine: without the detector, one after the other, the planted bugs of 1/3 took 231 seconds of processor time on `main` and 238 here, of which the five of window functions took 4.

### What warrants review

`listedOut` in the model, and the excuse for an overflow in `judgeWindow`, which holds for a grouped `sum` alone.

### Future work

None beyond that of step 4.

## Step 7: The merge with CTEs, and window functions in a body

**Author:** window-merge builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-window-merge/brief.md and carry it out.

The task of the brief, in its words: "land the two window functions on top of CTEs, with 'latest row per group'"; "A body with a window function must never be merged into the outer statement (the outer `where` would filter before the window sees the rows)"; "Each named rewrite must run and give SQLite's rows for the original statement, also now that CTEs exist"; a profile that draws windows in bodies; three planted bugs; a search of 2,000 statements against SQLite; and a review by one Claude sub-agent on Opus and by codex.

**Interpretation:** resolve the merge with #394, let a CTE or a subquery in FROM hold a window function, let a select number or count the rows of one, and write the refusals again now that a rewrite may use a subquery in FROM.

**Inferred intent:** an application asks for the latest row of each group, or for a page and its total, in one statement, and trusts the answer.

### What I did

`Body.merges` in `/internal/engine/body.go` refuses to merge a body with a window function, so it is streamed, and its spools fill when the first row is asked for. Around a streamed body, `build.windowRows` numbers the rows of the body as it numbers those of a table, and `level.orderWindow` refuses a `row_number()` whose order leaves two rows of the body tied. The refusals in `/internal/sql/stmt/window.go` now name one statement with a subquery in FROM wherever one gives the rows.

`newWindowBody` in `/internal/sql/stmt/stmttest/windows.go` draws ten of 36 statements of the profile `windows` as a select over a body, and `BodyModel` learned to number and count. The planted bugs `bodyWindowMerged`, `bodyNumberOnce`, and `bodyTotalLimited` are the three that the brief names.

### Why

A condition around the body comes after the window. Merged, `where n > 1 and rn = 1` would number only the rows that pass `n > 1`, and give a row that is not the latest of its group.

### What worked

Four faults put into a build of the generated checks by an overlay were all found: an engine that ignores the condition around the body, one that refuses the form, an SQLite that fails, and a model that numbers from 2. My own search of 3,000 statements on the final engine, over joins, left joins, keys of two columns, `like`, `case`, `group by` by alias, NULL partitions, and ties, found no difference: 2,602 gave the same rows in the same order, 275 the same rows in an order that nothing decides, and 123 were refused.

### What didn't work

- `window.bind` checked the type of an expression in a window, and not that of a plain column. Over a streamed body a column can hold values of several types, as `coalesce(n, 0.5) as x` does. `row_number() over (order by x, k)` then gave `ErrInternal` out of the sort, and no refusal. Both reviewers of the first round found it, and none of my checks had: the generator draws no such column.
- `select ... row_number() over (partition by x order by id) as rn from (select k as id, a + 1 as x from t) order by x, rn limit 5` was refused once the body was merged, with advice that named a column that is not there. `numbersRows` now takes an expression of PARTITION BY that ORDER BY has too.
- My first fix of the messages made the recognizer panic. `update t set v = case when count(*) over () = 1 then 1 end` reaches `noWindow` without a select around it, and I read `r.core.GroupBy` there. The second review found it. The case is pinned now for SET and for VALUES.
- The rewrite of `not exists (select max(k) from c where ...)` named `(select count(*) ...) = 0`, which is true where SQLite's answer is always false. The fault is older than this branch.
- A first draw of the generator put arguments of a discarded text among those of the statement: `wrong number of arguments` where the model had rows. Go evaluates every option of `pick` before it chooses one.
- I wrote in the todo that SQLite leaves an unnamed column of a body uncomputed. Measured, it computes it. The claim is gone, and a test pins the error.

- At 1,000 seeds, `windowCountAfterLimit`, `windowCountUnfiltered`, `windowCountRunning`, and `windowPartitionNull` failed with `finds the bug by another violation`, such as `a select over a merged body with other rows`. I had listed the differences over a streamed body only, and a window can also be around a merged one. At 100 seeds it had not come up.
- The first recount of `TestSimulation` wrote nothing: `no run reaches "windows: rows before the error of a streamed body", which is required, three times`. I had taken the kinds from the total over the environments, and no single run reached three. Three kinds went out of its list, and `TestDifferential` still requires `error of a streamed body that is not run`.

### What I learned

SQLite moves a condition on the terms of PARTITION BY into a body with a window function, and no other. So it can leave out rows that s4ql numbers, and an error in one of them comes only from s4ql.

For `select distinct g from p order by row_number() over (...)`, SQLite numbers the rows, drops the duplicates in the order of the window, and sorts what is left. Without PARTITION BY and with one window, `group by g order by min(rn)` around the numbered rows gives the same. The general form keeps of each set of duplicates the first row in the order of the first window: `row_number() over (partition by g order by ...) as first` beside the number, and `where first = 1` around it. The `order by` ends with the terms of that window.

### What was tricky

The messages, more than the engine. Each names a rewrite, each rewrite has to run and give SQLite's rows, and small clauses of the original decide whether it does: a LIMIT of 0, an OFFSET, DISTINCT, an aggregate that is the only one of its select, a column named `n`. Five rounds of review found faults in them, and each after the first found most of its faults in the texts of the round before. What ended it was to promise less. For `distinct` I looked for one rewrite that is exact for every form, and measured it over 10,032 statements before I wrote its message. My first form of it ended the `order by` with the primary key, which gives another row under a `limit` where the numbers tie: it has to end with the terms of the first window. For an `exists` with an `offset`, a `having`, or a compound, the message now says to decide in the application, and to write the keys of the rows in an `in`.

In the fifth round the two reviewers gave opposite answers of SQLite for `exists (select distinct count(*) over () from c limit 1 offset 1)`. One had run SQLite 3.55.0, and not the pinned 3.54.1, which leaves the `distinct` out.

### What warrants review

`Body.merges`, `level.orderWindow`, and `resultList.numbersRows`, which decide whether a number can depend on a plan. `TestEngine_windowAdvice` runs every rewrite. The records are in `/docs/todo/aggregates.md` under "Window functions in a body, 2026-12-24".

### Future work

- `limit` around `where rn = 1 order by g` still asks for the primary key, though no two rows tie.
- A condition around the body on the terms of every PARTITION BY could choose the access of the body.
- A correlated `not exists` names no rewrite that runs. The branch that builds correlated subqueries is on it.
- A window function in a subquery of `in`, of `exists`, or as a value waits for bodies in subqueries.

## Step 8: The merge with `union`, and windows beside the other new forms

**Author:** window-landing agent

**Verbatim prompt:** none of its own. The lead asked for the merge with `main`, a check of windows beside what `main` had gained, one review by codex, and the final runs.

**Interpretation:** resolve the merge, search for other rows than SQLite's where two features meet, and prove that no other profile moved.

**Inferred intent:** the two window functions land without a wrong answer beside a feature that they never met.

I merged `main` at 51e2c50d, which had gained `union`, more text functions, `cast`, unique constraints, and added columns since the branch was cut, and ran windows together with each of them against SQLite.

### What changed and why

- A row beside a window function is refused where a nested `replace`, a random `min` or `max` of several arguments, or the set of a `trim` could take it over the length limit. SQLite gives `string or blob too big` there, and s4ql gave rows.
- The message for a window function beside an aggregate now also says to write its value, such as 1 for `count(*) over ()`, where a `union` or a `select` around it needs the column. "Leave it out" gave an arm with a column too few.
- `statement.windows.rows` counts what the windows in the arms of a compound see. It was 0 there.

### What worked

About 600 statements by hand and 7,500 drawn ones gave no other row, type, or promised order than SQLite. With the form switched off, the counts of all four generated checks are those of `main`, row for row, so the 336 rows of `aggregates` that moved come from `count(*) over ()`, which that profile always drew.

### What didn't work

- The merge dropped the call of `plantWindowBody`, so three planted bugs planted nothing. `make lint` found it as unused code.
- My first bound for `replace` computed the bound of the third operand up to three times, so 40 nested calls did not finish. Codex found it by reading, and also the set of `trim`.
- Codex's content filter stopped the first review. A plainer prompt went through.

### What I learned

A `not null unique` column does not end the order of a window, as it does not end that of a `limit`. The refusal asks for the primary key, which changes no number.

### What warrants review

`windowGrowth` and `fixedLength` in `internal/engine/window.go`: a new function that makes a text longer, or that chooses between its arguments, needs a case there, and nothing but the length limit shows that it is missing.
