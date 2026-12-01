# Diary: a refusal before any value is computed

One rule, with no odd one out: a statement that s4ql refuses as not supported is refused before any value is computed. The `update` refused the type of a value of `set` in `update.check`, when the statement ran, after the constants, the subqueries, and the access, and after `NOT NULL` once it found a row, where `do update` refuses it before anything. This piece of work makes the update refuse as `do update` does, looks for every other refusal that comes after a computed value, and brings the generated checks in line.

## Step 1: the requirements, and the list of refusals that came after a computed value

**Author:** builder (refuse-before-compute)

### Prompt Context

**Verbatim prompt (the goal of the brief; the brief's eight requirements, checks, and way of working follow it):** "One rule, with no odd one out: **a statement that s4ql refuses as not supported is refused before any value is computed.** Today that holds for the types in a `where` (`update t set n = ? || ? where u = 1` gives "not supported"), for a `limit` without `order by` (`totalOrder` runs before `build.compute`), and for `do update` (`build.doUpdate` calls `checkTypes` before `evalConstants`). The `update` is the exception: it refuses the type of a value of `set` in `update.check`, when the statement runs, after the constants and the access. [...] And a second split: `update.check` puts NOT NULL before the type refusal, and `do update` puts the type refusal first."

**Interpretation:** move the update's type refusal of `set` to the build, through `update.checkTypes`, before `evalConstants`, the subqueries, the access, and `NOT NULL`; list every other refusal of the engine that comes after a value is computed or a row is read, fix those of the same kind, record the rest; hand tests, the roadmap, the README and the todo, the generated checks brought to the rule exactly, planted faults to show it bites, the browser build, and the long runs.

**Inferred intent:** one order that a reader of the roadmap can predict, and checks that require it instead of accepting today's order loosely.

### What I did

Read `update.check`, `update.checkTypes`, `build.change`, `build.newUpdate`, `update.bind`, `update.evalConstants`, and `build.doUpdate` and `build.parts` in `/internal/engine/upsert.go`. Confirmed that the type of every form that the statement pass accepts in `set` is known without computing it: `expr.Program.typeOf` in `/internal/expr/expr.go` types a literal by its value, a column by its column, an argument by its value once bound, and negation, arithmetic, `||`, `lower`, and `hex` by the types of their operands, so `expressionClass` reads the bound expression's type and never a value. A literal or a parameter alone is evaluated by `eval` in `newUpdate`, which only reads it.

Searched `internal/engine` for every `stmt.ErrNotSupported` and `*stmt.NotSupportedError`, and wrote a throwaway probe test (not committed) that ran each refusal behind a failing constant, `? / ?` with 0 or a `? || ?` that is too long, on an empty table and on one with rows. Wrote the result into `/docs/todo/refusals.md` and indexed it in `/docs/todo.md`.

### Why

Requirement 2 asks for the list before any code changes, so the fix can cover every refusal of the same kind at once.

### What worked

The probe settled each case in one run. Every refusal of the `where`, of the subqueries, of `limit`, and of `do update` already comes before anything is computed. Two do not: the type of a value of `set` of an `update`, and the type of a value of the row that an upsert with `do update` inserts, which `insert.check` refuses after `build.parts` has computed the parts of `do update`. `insert into t (k, s, m) values (1, 2, 1) on conflict (k) do update set n = ? / ?` with 0 gave `evaluation error`.

### What didn't work

Nothing failed in this step.

### What I learned

In a read-only transaction the engine is split today: the types of `where` are refused before SQLite's `attempt to write a readonly database` (`delete from t where n = lower(s)` gives "not supported", pinned in `TestEngine_text`), while the types of `set`, of an update and of `do update`, are never looked at there (`update t set n = lower(s)` gives the read-only error). `build.change` binds no expression of `set` in a read-only transaction, so that a literal that is too long inside one does not give `string or blob too big` where SQLite refuses the write first.

### What was tricky

The upsert's inserted row: `insert.check` puts `NOT NULL` before the type, as SQLite's `OP_TypeCheck` comes after its `NOT NULL` checks. `NOT NULL` is SQLite's error, not a refusal, so the rule does not move it; only the type of the inserted row has to come before `build.parts`.

### What warrants review

That the list in `/docs/todo/refusals.md` is complete: the search was over `internal/engine` only, since the statement pass refuses before the engine sees anything.

### Future work

The fix of both, in the next step.
