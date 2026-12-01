# Diary: the fixes of the independent review of exact write errors

Pull request #236 makes the differential pair judge which evaluation error an update or a delete without a subquery gives, by s4ql's rules of order. An independent review (`/Volumes/990/s4ql/exact-write-errors-review-2026-12-01.md`) found that the exemption of `string or blob too big` hid faults of order, that the roadmap said less than the engine and the walk do about a NULL constant of SET, and that a few hand-written cases were missing. This diary continues `docs/diary/2026-12-01-exact-write-errors.md` on the same branch.

## Step 1: judge too-long texts exactly, make the roadmap exact, add the missing cases

**Author:** builder exact-write-errors-fixes

### Prompt Context

**Verbatim prompt (the list of fixes of the lead's brief, abridged to its headings and the decisive sentences):** "1. **The exemption for "text or record too long" hides faults of order.** [...] **Do it the exact way:** give a concatenation and a call that holds a column a step of their own in the walk, which fails as too long when the byte length of its result is over the limit [...] **What may stay loose, each with a tally of its own and as narrow as its reason:** a text without a column that is too long [...] and a record that is too long as a whole. For each, the exemption must depend on the statement and the rows, as the walk sees them, and not on what the engine answered [...] 2. **A NULL constant in `set`: the roadmap says less than the engine does.** [...] the engine's behaviour stays and the roadmap is made exact. [...] 3. **One more sentence in the roadmap:** a part without a column inside an expression that has a column, such as `(2 / ?)` in `(2 / ?) / (k - i)`, is computed per row with its expression [...] 4. **Three hand-written cases for `TestPair_arithmetic`** [...] Do not change production code."

**Interpretation:** Make `stmttest.FirstFailure` model too-long texts with a column as steps, give it two reports that the pair may use to leave a write loose, judge the engine's "too big" against the walk, prove the judgement with planted faults, make the roadmap say what the engine does, and add the cases.

**Inferred intent:** No exemption of the exact judgement may depend on the engine's answer alone, so that a fault of order cannot hide behind a text that is too long.

### What I did

- `/internal/sql/stmt/stmttest/arithmetic.go`: `FirstFailure` takes the length limit and returns a `WriteWalk` (`First`, `LongText`, `LongRecord`). `walk.quirkCode` gives a concatenation and a call with a column a step whose code is 0 (kind 0, told apart from NOT NULL by the step) where `walk.tooLong` holds: the bytes of the result of `||` over the limit, `lower` one byte more, `hex` twice and one byte more, as `/internal/expr/README.md` says. `walk.longText` asks SQLite once whether any literal, parameter, or concatenation or call without a column is longer than the limit. `walk.record` adds a column to the query of the change: an upper bound of the new record (9 per value plus the value, 8 for a number, 9 for the header). The walk of the rows moved into `walk.rows`, which counts long records only for the rows changed before the first failure. `Failure` got a `Function` and prints through `expr.Error`.
- `/internal/engine/expression_test.go`: `pair.writeOrder` passes `p.o.limit`, and judges `tooBig`: due and given where `First` is `expr.ErrTooLong`; loose where `LongText` or `LongRecord`; a failure of the test otherwise. Three tallies replace "loose, a text or a record too long". A new subtest of `TestPair_arithmetic` runs a limited instance with the review's statement and one write of each case, and `writeOrderCases` got eight statements.
- `/docs/roadmap.md`: the two sentences. `/docs/todo/exact-errors.md`: step 2. `/internal/engine/README.md`: the judgement. The kinds file has floors for the three tallies.
- Formatted `/internal/sql/stmt/stmttest/stmttest_test.go` in a commit of its own.

### Why

The engine's "too big" carries no operator, so the only way to judge it is to know where the walk's first failure is, and to leave it loose only for reasons that the statement and the rows show.

### What worked

- Each planted fault failed its new case on the first try, with the messages recorded in the todo: writes read backward and conditions last to first on the limited instance, the constants of WHERE before those of SET, NOT NULL after each value of SET, and every WHERE first in a one-pass update.
- A probe test (deleted afterwards) confirmed each roadmap clause against the engine before the sentence was written: `update n set k = k, u = null where 10 / (k - 5) < 0` and `k = k + 0` give the division by zero, `k = 7` gives `NOT NULL constraint failed: n.u`, `delete from n where (9223372036854775807 + k) + 2 / ? > 0` with 0 gives the overflow at offset 21, and `delete from n where k > 100 and (2 / ?) / (k - i) > 0` gives nothing.
- At the default size the 38 loose writes became 10 judged, 15 loose texts without a column, and 12 loose records.
- `go test -count=1 -p 3 -v -run '^TestDifferential$' -timeout 40m ./internal/engine/ -sequences 400` passed in 844 s: 9,240 writes judged, 1,388 first failures due and given, 71 of them a too-long text with a column; 156 texts without a column and 56 records loose (212, against 283 in step 1); no walk refused. No sequence failed, so the exact judgement found no place where the engine breaks the roadmap. The planted bugs (`TestDifferential_plantedBugs`, `TestSimulation_plantedBugs`) pass at the default size and under `-short`, and `make lint` reports no issues.
- The code review (medium) found four nits and nothing blocking: the walk's length queries copy each operand's text again at each node and could reach SQLite's limits on a deep chain (counted as "a walk that SQLite refuses", 0 at 400 sequences, so left); a too-long text on a later row passes as "due and given" since the message names no row (now said in the tally's comment, and open in the todo); the step-1 text in the todo still read as current (marked); and the nightly's size had not been run yet when it looked.

The largest loose part is the open rule of text without a column (128 of the 156 in `textfunctions`), so the loose count fell less than hoped; narrowing it needs s4ql's own rule for when such a text is computed.

### What didn't work

- `update n set j = 9223372036854775807 + 1 where k > 10 / 0` is refused at the check: "s4ql: not supported: division by zero (at offset 56)". A literal zero divisor is a refusal, so the case uses `10 / (1 - 1)`.
- The first hex case was an update, and failed: "Expected "false", but got "true" ... a record too long". The row of `hex` of 499 bytes has a record of about 1,003 bytes, which the engine would refuse first; the case became a delete.
- `delete from m where s = ? || ?` was first counted "loose, an access that the model does not take", since the model gives no access there; `writeOrder` now counts a too-long text without a column first also when the walk has no access.
- Two compound shell commands (a heredoc into Python, a heredoc into a file) were refused by the worktree guard as "too complex to verify"; plain edits did the same.

### What I learned

- The engine drops the `*expr.Error` when it turns `expr.ErrTooLong` into SQLite's `string or blob too big` (`fromExpr`), so a test sees only the message.
- s4ql refuses text in arithmetic, so the fault "right operand before left, where the right is a too-long text" cannot be built: there is no operator with an arithmetic and a text operand, and two too-long texts give one message.

### What was tricky

- Telling a too-long step from a NOT NULL step, which both use kind 0 of the code: the step itself says which.
- A record bound must be an upper bound, so that it is never false where the real record is too long; it is therefore a little wider than its reason, which the todo records.

### What warrants review

- `walk.tooLong` against the lengths in `/internal/expr/README.md`, and `walk.record`'s bound against SQLite's record format.
- That `LongRecord` counts only the rows changed before `First` (`walk.rows`).
- The order of the cases of `tooBig` in `pair.writeOrder`.

### Future work

- Keeping the `*expr.Error` in the chain of the engine's `tooBig` would let the pair compare the operator and the offset of a text that is too long.
