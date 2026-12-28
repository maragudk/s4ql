# Diary: a limit that the text decides

A `limit` ran only where its `order by` held a primary key or a unique set without `null`. Agreed with Markus on 2026-12-25: it also runs where tied rows give the same result row. This piece of work builds the two rules of it, on the branch `limit-text`.

## Step 1: Requirements and plan

**Author:** builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-limit-text/brief.md and carry it out.

**Interpretation:** The brief asks for two rules. Rule 1: a column that the `where` pins by `=` counts as if the `order by` had it, so the pins and the order can hold a key or a unique set together. Rule 2: a `limit` runs where every result column depends only on the columns of the order and on pinned ones. For each I had to settle what pins, per type and per condition, and where the rules apply among joins, bodies, `distinct`, `group by`, compounds, and windows, and to refuse the rest. The checks are hand-written tests, a profile `limittext` in slot 67 in every generated check, at least eight planted bugs, the overlay check of the oracle, and a search of 100,000 statements against SQLite.

**Inferred intent:** Real applications and the established OLTP workloads write `where a = ? order by b limit 1`, and s4ql refused it although the answer is certain. The rule has to widen without one statement whose answer can change from run to run.

### What I did

I read the refusals of today in `/internal/engine/total.go`, `/internal/engine/distinct.go`, `/internal/engine/body.go`, and `/internal/engine/window.go`, the models in `/internal/sql/stmt/stmttest` that judge the same from the text, and the two research notes. I decided to put both rules in one file, `/internal/engine/pins.go`, and to have the models state them again in `/internal/sql/stmt/stmttest/limitmodel.go`.

### Why

Every order that must be total already asks one function, `rowKeys.apart`, so rule 1 is one more way for a column to count there. Rule 2 is new, since it looks at the select list, which no refusal of an order did before.

### What worked

The access needed nothing. The choice of an access already leaves pinned columns out of the order, so the statements that now run also stop early.

### What didn't work

Nothing yet at this step.

### What I learned

`is null` cannot pin: several rows hold `null` in a unique column. `=` can pin a column that takes `null`, since a row with `null` never passes.

### What was tricky

A `real`. `0.0` and `-0.0` are equal, tie, and differ in their bits, and SQLite 3.55.0 keeps both. A pinned `real` is good for rule 1, where only the tie matters, and not for rule 2, where what shows matters.

### What warrants review

The comment at the head of `/internal/engine/pins.go`, which is the rule as built.

### Future work

None at this step.

## Step 2: The rules, their models, and the profile

**Author:** builder

### Prompt Context

**Verbatim prompt:** As in step 1.

**Interpretation:** Build the rules test first, then the profile that draws them in every generated check, with a generator that states the rules without looking at the engine or the models.

**Inferred intent:** Three writings of the rules, by the engine, by the models, and by the generator, so that a mistake in one shows as a difference.

### What I did

`/internal/engine/pins.go` has `pinsOf`, `decided`, and `reads`; `total.go`, `distinct.go`, `body.go`, `window.go`, and `operator.go` ask them. `TestEngine_limitDecidedByText` in `/internal/engine/pins_test.go` has each rule and each exclusion against SQLite, and the rows read. `/internal/sql/stmt/stmttest/limittexts.go` is the profile: it starts from a statement that is decided, changes it at one place now and then, and expects the refusal, followed by the statement it came from. Ten planted bugs are in `limitBugs` in `/internal/engine/bugs.go`.

### Why

A statement that differs from a decided one in a single place is where a wrong rule shows.

### What worked

The generator found mistakes in the models rather than in the engine, which the hand-written tests had covered.

### What didn't work

- The profile `uniqueorder` failed at 400 sequences: its generator expected refusals that the new rules take. `/internal/sql/stmt/stmttest/uniqueorders.go` now knows the pins, which moved its digest.
- `stmttest.WithLeaves` flattens an `or` into its sides. A rule that ran on its result took a side of an `or` for a pin. The models read the statement as it was written.
- The models of joins and windows held no `real`, so they answered "a column of the type REAL outside of LIKE" and "its model does not hold it", first in the engine's checks and then again in the driver's, where `Reals` was set for the profile `forward` alone.
- `tiedReal` was found by 1 seed in 100, until the generator listed and ordered by a `real` more often. After that each of the ten was found by 17 to 81 of 100.
- `go test -short ./internal/engine` stopped after ten minutes with Go's own timeout beside another run. It needs `-timeout`.

### What I learned

A `limit` inside `exists` can never show which row it took, so it needs no order.

### What was tricky

A unique set that takes `null` under a body. The set counts by its pins, but the event of the statement has to name the indexes that it needs, and the body passes on only the sets that it shows. A body that shows no whole set is refused.

### What warrants review

`build.decided` and `build.fixed` in `/internal/engine/pins.go`, and the two places that clear the pins: an insert with `on conflict`, and a body around another.

### Future work

`/docs/todo/key-lookups.md` lists what stays refused. The largest is a join whose tables decide each other: `on u.id = p.user_id order by p.id`.
