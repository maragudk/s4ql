# Diary: the rows of `returning` come in the order that the statement names

The engine drew a direction for the rows of each `returning`. Decided by the owner on 2026-12-28: they come in the order in which the statement names them. This piece of work builds that on the branch `returning-order`, after [the same for `select`](2026-12-29-row-order.md).

## Step 1: Requirements, and the order in the engine

**Author:** builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-returning-order/brief.md and carry it out.
**Interpretation:** The brief asks for six things: `returning` in one order always, with the draw, its models, and its planted bugs gone, and compared in sequence with SQLite; an `insert ... select` with `returning` refused where its `select` states no total order, and one without `returning` only where the order shows; `update` and `delete` by the primary key as it was before; planted bugs with narrow symptoms; a search of 200,000 writes against SQLite with and without indexes; and the documents.
**Inferred intent:** What a caller sees follows from the text of the statement, never from an index or a plan, and no caller needs to know that SQLite promises nothing here.

### What I did

Took the draw out of `/internal/engine/engine.go`, `tx.go`, `returning.go`, and `telemetry.go`, and the backward scan out of `/internal/core/readspool.go`. `build.sequenced` in `/internal/engine/sequence.go` asks the `select` of an `insert` with `returning` for the order that a `select` alone needs, and `build.decides` in `insertselect.go` passes for `on conflict` only where the text decides.

### Why

The engine already changed rows in the order of the rule: `values` as written, and `update` and `delete` by a set of keys that it collects first. So the rows of `returning` needed no new order, only the draw taken away.

### What worked

Asking SQLite first, by hand, for each kind of statement with each set of indexes. It gave the order of the rule every time, so the checks could compare in sequence without an exception.

### What didn't work

The first table for the hand test had `primary key (b, a desc)`, which s4ql refuses. No key of s4ql has a descending column.

### What I learned

A `union` under an `on conflict` had an order that came from SQLite's merge of its arms, and a `union all` one from the order of its arms. Both are what the planner does, and nothing in the text says it. They needed an `order by` too once the rule was "require the order where it shows".

### What was tricky

Which orders show without `returning`. Without an `on conflict`, two rows that meet fail the statement in every order, so nothing stored depends on it. Only the choice among several broken constraints does, and it stays open, as before.

### What warrants review

`build.decides` and `build.meeting` in `/internal/engine/insertselect.go`, and the table of cases in `/docs/todo/row-order.md`.

### Future work

None from this step.

## Step 2: The checks, the planted bugs, and the search

**Author:** builder

### Prompt Context

**Verbatim prompt:** As in step 1.
**Interpretation:** Every generated check compares the rows of `returning` in sequence, and each new rule has a bug that only it finds.
**Inferred intent:** A wrong order must fail a check the day it is written.

### What I did

`answer.String` of the engine's tests, which every comparison goes through, now gives the rows of a write as they came. It sorted them before, and a separate check then looked at their order. Only `order by random()` is still sorted. The driver's check does the same. The models of `/internal/sql/stmt/stmttest` ask `OpenRefusal` for an `insert` with `returning`, and the generators write an `order by` for most of them. Planted seven bugs in place of four. Searched 200,000 writes, and then 60,000 that were mostly inserts of a `select`, half of them without `returning`.

### Why

A comparison that sorts first has to be remembered in every new check. One that does not is safe by default.

### What worked

The search: no row out of place in s4ql or in SQLite, over four sets of indexes.

### What didn't work

`go test -count=1 ./internal/sql/...` failed in `TestEquivalent` with `Expected "", but got "internal/engine/telemetry.go report.attrs condition: r.access != "" => true #5"`. The list of equivalent mutants counts equal conditions in a function, and one had gone with the attribute `statement.direction`. A second entry pointed at another condition than its reason says, and no test sees that.

`TestDifferential` reached `reached: insertselect: do nothing: UNIQUE constraint failed` twice where a required kind needs three. The generator gives `do nothing` a target three times in four now, and reaches it four times.

### What I learned

`TestDifferences` pins what SQLite shows for each known difference as text, and four of its texts had been sorted too.

### What was tricky

A statement that is refused, followed by one that shows the way around it: `insert into copies (k, h) select 3, 1 union all select k, h from posts where k > 4 on conflict do nothing` was such a way, and is now refused itself.

### What warrants review

`returnedAs` in `/internal/engine/differential_test.go`, and the profiles that the planted bugs name in `/internal/engine/simulation_test.go`.

### Future work

None from this step.
