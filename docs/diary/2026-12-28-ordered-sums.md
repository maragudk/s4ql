# Diary: a sum of reals takes its order from the query

A `sum` of reals followed the order in which SQLite's plan reads the rows, and the checks took the last bits of any plan. Decided by the owner on 2026-12-28: a `sum`, `avg`, or `total` whose argument can be a real needs an `order by` in its call that makes the order of its rows total. This piece of work builds that on the branch `ordered-sums`.

## Step 1: Requirements, and what SQLite does

**Author:** builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-ordered-sums/brief.md and carry it out.
**Interpretation:** The brief asks for eight things: verify that SQLite 3.55.0 adds in the order of the call under every plan; build the inner `order by`; require it for reals, by the test of an ordered `limit`; give sums of integers exactly or fail where any order overflows; say what windows do; remove the excuse and the models that followed SQLite's order; generated checks with planted bugs; and proof, documents, and a review.
**Inferred intent:** An answer of s4ql should depend on what the query says, never on the way SQLite or s4ql happens to read the rows.

### What I did

Read the brief, the spec, the two research notes on order, and SQLite's source of `sumStep`, its `Finalize` functions, and `updateAccumulator`. Wrote a program in scratch that draws tables, indexes, and queries, and compares each sum of SQLite with an own writing of the step fed in the written order, under random indexes, hints, and pragmas. The result is `/docs/research/aggregate-order-by-2026-12-28.md`.

### Why

The brief makes the verification a condition: a form in which SQLite does not keep the order is to be refused, and a failure of the plain form would have stopped the work.

### What worked

Two runs compared about 17 million sums with no difference. Values that cancel (±1e100, ±1e60, 1.0, 3.0) made the order show in one to three sums of a hundred.

### What didn't work

The first pool of values showed another order in 0.5 % of the sums only, so a fault in a rare form could have hidden. The first build of the program failed on names of the binding, `sqlite.Integer` for `sqlite.TypeInteger`.

### What I learned

`sum(distinct x order by y)` is the one form that SQLite takes and whose order follows its plan. `order by` in the call of a window function is an error of SQLite. `order by 1` in a call is a constant.

### What was tricky

SQLite evaluates the terms before the argument, and puts a row with its terms in a record that has the length limit. Both show: in which error comes first, and in `string or blob too big`.

### What warrants review

The proof that `sum(x order by x)` is settled although `0.0` and `-0.0` tie, at the top of `/internal/engine/callorder.go`.

### Future work

None from this step.
