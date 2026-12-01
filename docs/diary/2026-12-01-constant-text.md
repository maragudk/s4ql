# Diary: constant text by s4ql's own rule

Remove the one exception in s4ql's rules of order: a text without a column is computed where SQLite's plan computes it. From now on it follows the rule of every other expression without a column, computed once before the access and before any row, `set` first, then `where`, then each subquery when it is computed.

## Step 1: the requirements and the map

**Author:** builder (constant-text)

### Prompt Context

**Verbatim prompt:** Remove the one exception in s4ql's rules of order. Today an expression without a column is computed once, before the access is chosen and before any row, and its error comes whatever the rows. Text is the exception (the roadmap's paragraph "Text without a column"): the engine computes a constant text where SQLite's plan happens to compute it, which differs by the shape of the expression and by whether its condition serves the access. [...] **A text without a column follows the rules of every other expression without a column.** It is computed once, before the access is chosen and before any row: those of `set` first, then those of `where`, then those of each subquery, each in the order of the text. [...] (the brief goes on with eight requirements: map first, the engine, hand tests, documents, keep the generated checks green without making them exact, the browser build, no telemetry, planted faults.)
**Interpretation:** Delete the machinery that mimics SQLite's code generation for constant text (`hoisted`, `build.hoist`, `mayServe`, `condition.lazy`/`failed`, the text exception of `update.evalConstants`), so that text constants go through the same path as arithmetic constants. Adapt the pair's text excuses minimally where the engine's new answers would otherwise fail them.
**Inferred intent:** One rule of order with no exception, so that s4ql's behaviour is predictable from its own documents, not from SQLite's planner.

### What I did
Read the roadmap's "Order of rows and expressions", the README's "When a text is too long", and the todo of text functions, then traced every place that decides when a computed text comes. Wrote the map as the step "Constant text by s4ql's own rule" in `/docs/todo/text-functions.md` before touching code.

### Why
The brief asks for the map first, so that a builder after me can find the places without reading the large test files.

### What worked
The places are few and well named: `hoisted` and its two helpers, `build.hoist`, `build.constants` with `mayServe`, and `update.evalConstants`. The simulation and the driver check run without a lowered length limit, so they cannot see a computed text that is too long.

### What didn't work
Nothing yet.

### What I learned
Subquery constants are already computed with the subquery in `build.value`; the "before any row also where the subquery is not computed" behaviour comes only from `build.hoist(..., true)`.

### What was tricky
Telling apart the checks that model the old places (`pair.textDifference`'s excuses) from those that merely tolerate them (`WriteWalk.LongText`, which stays true to the new rule).

### What warrants review
The map in `/docs/todo/text-functions.md`.

### Future work
The engine change and its hand tests.
