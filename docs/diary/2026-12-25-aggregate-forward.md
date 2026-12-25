# Diary: An aggregate reads its body forward

An aggregate over a body that is streamed, such as a `union` or a `distinct` in `from`, took its rows in a drawn direction, so one statement on unchanged data gave different answers on different runs. This work decides the order wherever a result depends on it, and adds the check that would have seen the fault.

## Step 1: The brief, and a first look

**Author:** aggregate-forward builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-aggregate-forward/brief.md and carry it out.

**Interpretation:** Make every aggregate read forward at every level. Find every place where the engine draws a direction, and decide the order where a result depends on it. Add a check that runs each generated statement again under other draws and wants one answer. Give the profiles that aggregate reals whose sums depend on the order, and narrow the excuse for a result that is not finite.

**Inferred intent:** Markus decided on 2026-12-18 that an aggregate reads forward, so that no error comes on one run and not on the next. Streamed bodies broke that, and the records had accepted it.

### What I did

I read the brief, the study of real sums, and the code that draws. `Engine.reading` in `/internal/engine/engine.go` draws one bit, and every level of a query asks it for its own. A level that streams, such as a body with a `distinct`, asked for one too, and nothing around it had a say. I wrote `TestEngine_forward` with the three statements of the study and 40 seeds each, and saw it fail.

The fix is in `Engine.queryReading`. It draws as before, and then takes back what decides more than an order: `Query.settles` names the levels, and `reading.settle` turns what they read forward. I listed every place that draws, with what takes its rows, in `/docs/todo/aggregates.md`.

### Why

Taking draws back, in place of not making them, leaves the sequence of the draws as it was. A seed gives the statements after such a query the same directions as before, so no other test moved.

### What worked

Asking of each place "what takes these rows, and can their order change more than an order?" found more than sums and zeros: a `limit` leaves out rows before their values are computed, so a draw decided whether a division failed, and a `row_number()` over a `union all` numbered equal rows by the draw.

### What didn't work

Turning the arms of a compound forward under a `row_number()` is not enough: its rows without an `order by` would then always come in one order, against the spec. So the draw of the first arm goes to the level around it (`Engine.queryReading`), and a test asks for both orders.

### What I learned

SQLite's own planner reads forward and backward by the same rules on each run, so a result there is stable, and an index is what changes it.

### What was tricky

A window function, a `distinct`, and an aggregate each read forward for a reason of their own, in code of their own. The rule had to go above them all, at the level, and not into each.

### What warrants review

`Query.settles` and `Query.repeats` in `/internal/engine/engine.go`. A form of query that is added later has to be weighed there.

### Future work

None from this step.

## Step 2: The profile, and a run in each direction

**Author:** aggregate-forward builder

### Prompt Context

**Verbatim prompt:** Step 1's, whose brief asks for a check of determinism in every profile and for reals whose sums depend on the order in each profile that aggregates.

**Interpretation:** Run each generated select again under other draws, compare every bit, and make sure that the profiles write statements that would show the fault.

**Inferred intent:** The generated checks had run such statements for weeks. The records excused what they saw.

### What I did

`pair.determined` in `/internal/engine/differential_test.go` runs each select twice more, with every direction forward and with every one backward. `run.determined` does the same at the end of a simulation. Three runs decide what many draws would only make likely, so the check costs two runs and no luck. The profile `forward` in `/internal/sql/stmt/stmttest/forward.go`, in slot 51, writes the forms over reals that drift.

### Why

The brief asks for drifting reals in the profiles `cte`, `union`, `windows`, `correlated`, `joins`, and `joins3`, and also that no other profile moves. The two cannot both hold, so the forms of all six went into one new profile.

### What worked

With the rule switched off by an overlay, the check found the fault in five profiles that already existed, `correlated`, `like`, `or`, `textfns`, and `union`, beside `forward`.

### What didn't work

`sumPlain`, the planted bug that drops the correction of a sum, was found by none of 100 seeds in `windows`, `aggregates`, `joins`, and `joins3`, whose reals hardly drift. I dropped those rows. `sumPlain of forward` finds it through the same forms.

The driver's check failed on `float64:-0` against `real -0`, since its rows and those of the models wrote reals in two ways. `joinTexts` writes them as the models do now.

### What I learned

`statement.bodies.direction` is a check of its own: a planted bug that turned a body under an aggregate was reported first because the event named a direction where the model had none.

### What was tricky

A sum that overflows in one order alone has two right answers, one for each path. The model has s4ql's order, and SQLite is asked again on every other path to the tables.

### What warrants review

The words of the excuses in `/internal/engine/body_test.go`: `otherZero`, `ordersOtherwise`, and `pathAnswers`.

### Future work

None.

## Step 3: The sign of a zero, and the last arm of a union

**Author:** aggregate-forward builder

### Prompt Context

**Verbatim prompt:** Decided by Markus ("yes"): s4ql matches SQLite on which of equal rows survives. In union the LAST arm holding the row wins (SQLite: fixed rule, 6,000 compounds, section 1 of the negative-zero study); s4ql keeps the first today: change it, with a test that fails first, and the planted bug unionFirstArm. [...] The oracle check then compares bits, and excuses a differing zero only where SQLite forced onto s4ql reading order gives exactly s4ql answer, or where no order can be forced and the model matches and the deciding arm holds both signs; each excuse counted; the blanket rule that takes -0.0 for 0.0 in every column (the audit names it: unsigned, in the differential check) goes.

**Interpretation:** Replace the row of an earlier arm by an equal one of a later arm, and compare zeros with their sign everywhere.

**Inferred intent:** An answer of s4ql is SQLite's, to the bit, or an error.

### What I did

A row of a `union` with a zero of a real carries the number of its arm in the spool (`distinctRows.put` in `/internal/engine/distinct.go`), and a later arm replaces it through `ReadSpool.Replace` in `/internal/core/readspool.go`. `lastArms` in `/internal/sql/stmt/stmttest/compoundmodel.go` is the same rule in the model. `unsigned` is gone from the tests.

### Why

Without the number, a second row of the same arm could not be told from one of a later arm. Two rows that are equal can differ in a zero alone, so only such rows pay for it.

### What worked

`pathAnswers` has SQLite run a statement by every index and in both directions. A zero passes only if one of these runs gives s4ql's answer to the bit. I had expected to need the second excuse of the lead's message, for a compound whose order cannot be forced, and nothing needed it.

### What didn't work

A search of my own reported a `distinct` over a `distinct` as a fault: s4ql gave 0.0 and SQLite -0.0 on every path. SQLite with `order by 1, 2, 3, 4 limit 100000` in the body gave s4ql's answer. `pathAnswers` had the sort of a body, but looked for the bodies under the arms of the innermost compound and missed those around it.

`update … set body = ?N … where … = ?` in `ReadSpool.Replace` bound the wrong values, since SQLite numbers a bare `?` after the largest number before it. Every parameter has a number now.

### What I learned

`BodyModel` grouped the two zeros apart, and so did a row split at its commas with `-0` read as an integer. The rule that took one sign for the other had hidden both.

### What was tricky

The operators group from the left, so in `a union all b union c` the rows of `c` replace those of both, and those of `b` do not replace those of `a`.

### What warrants review

`distinctRows.put`, and the claim that two values which are equal differ in nothing but the sign of a zero. `TestEngine_compoundSurvivor` has the statements that s4ql refuses to keep it true.

### Future work

None.
