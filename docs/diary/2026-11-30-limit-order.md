# Diary: refuse a `limit` without a total order

Markus decided on 2026-11-30, as a trial, that a `limit` without an `order by` is refused, and that a `limit` is refused unless its `order by` leaves no two rows tied. A `limit` over an order that is not fixed returns arbitrary rows; with a total order it returns the same rows on every run, and the checks against SQLite can compare it exactly. This diary follows the builder that makes the engine refuse both forms and moves the generated checks onto them.

## Step 1: Read the requirements and decide where the rule lives

**Author:** limit-order (builder)

### Prompt Context

**Verbatim prompt:** You are a builder on s4ql (`maragu.dev/s4ql`, repo `maragudk/s4ql`): a Go SQL database with its own SQL engine, whose results are judged against SQLite as an oracle. [...] What Markus (the product owner) decided today: 1. **A `limit` without an `order by` is refused.** 2. **The order under a `limit` must be total**: a `limit` is refused unless its `order by` leaves no two rows tied. [...] Markus calls it a trial ("let's try it"), so keep the rule in one place in the code where it can be loosened. [...] **Both refusals are errors of s4ql's own** [...] **What counts as total** (my rule, adjust it where the code shows a better line, and say what you chose): among the terms of the `order by` that are plain column names are all columns of the table's primary key, or all columns of a unique index whose columns cannot be `null`. [...] **It holds for every `limit` that s4ql accepts today** [...] **Where the refusal happens** is yours to decide [...] **The generated checks must keep passing, changed as little as possible.** [...] **Do not delete or narrow the excuses for a `limit` in this task** [...] but list [...] each excuse that your change makes unreachable or narrower, with the count it now reaches at the nightly's size. (The full brief is in the lead's session; the parts above are the ones that decide the design.)

**Interpretation:** make the engine refuse a `limit` whose rows are not fixed by the text and the schema, with an error of s4ql's own; move the generators of the generated checks so that they keep a share of the refused forms, counted as refused, and make the rest total; leave the excuses for a `limit` in place and list which of them become unreachable.

**Inferred intent:** start the trial of "explicit order only where order decides the result", in a form that the next builder can use to make the checks of a `limit` exact, and that can be loosened in one place.

### What I did

I read `AGENTS.md`, `docs/spec.md`, the items of 2026-11-30 in `docs/todo/operators.md`, and the audit of that day (case 2). Then the code: the statement pass (`internal/sql/stmt`), the engine's build of a query (`build.node`, `build.ordered` in `/internal/engine/operator.go`), the subqueries (`/internal/engine/subquery.go`), the change path (`build.change`), and the rules that the engine's tests judge refusals by (`typeRule`, `subqueryRule`, `stmttest.ArithmeticRefusals`).

### Why

Where the refusal sits decides how much of the tests has to move, and whether the rule stays in one place.

### What worked

Three facts make the rule small:

- s4ql's tables have exactly one column of primary key (`stmt.CreateTable.Key`), and a table constraint such as `primary key (a, b)` is not supported. So a composite key cannot be tested.
- `create index` makes no unique index (`engine.CreateIndex`: "which is not unique"), and `create unique index` is not supported. So the primary key is the whole rule today.
- A term of an `order by` is always a plain column: the pass refuses an expression, a literal, and a position as `ordering term other than a column`. So "an expression beside the key" cannot be written either.

### What didn't work

Nothing failed in this step.

### What I learned

The engine resolves names in the build of its operators, where the table is known, and refuses a correlated subquery there "once SQLite would have given every error of its names" (`subqueries.uncorrelated`). Prepare (`conn.Prepare`, `engine.Check`) checks the text alone and reads no table, so every refusal that needs the schema comes when the statement runs.

### What was tricky

Choosing between the statement pass and the engine for the first refusal. The pass decides from the text alone, but the tests treat `stmt.Check` succeeding as "supported" in many places, and the pass's own generated tests write a `limit` without `order by`. Putting both refusals in the engine's build, in one function, keeps the rule in one place: no `order by` is the extreme case of an order that ties. It costs that `select * from nope limit 1` gives SQLite's `no such table` and not the refusal, which is what SQLite's errors before s4ql's refusals require anyway.

### What warrants review

The decision to refuse in the build and not at prepare: a prepared statement with a `limit` without `order by` is refused when it runs, as a correlated subquery is.

### Future work

None yet.
