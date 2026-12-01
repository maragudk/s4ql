# Diary: make `stmttest.BoundValue` panic for a term without a value of its own

Pull request #210 merged `stmttest.termValue` into `stmttest.BoundValue`. Its review found one change in behaviour. The old `BoundValue` panicked (`args[-1]`) on a term with neither a literal nor a parameter. The new one returns nil, and its callers read nil as SQL NULL and grant excuses on it. This step makes it panic again for the terms that have no value of their own, a subquery or an expression, before the pull request is merged.

## Step 1: panic for subquery and expression terms, and skip them in `WhereCases`

**Author:** builder (land-b)

### Prompt Context

**Verbatim prompt:** "#210 unifies `stmttest.BoundValue` and `stmttest.termValue`. The review found one behaviour change: for a term that has neither a literal nor a parameter (a subquery term or an expression term), the old `BoundValue` panicked (`args[-1]`), and the new one returns nil. Its callers read nil as SQL NULL and grant excuses on it (`computesNone` in `internal/engine/subquery_test.go` and in the driver check, `pair.nullValue` in `internal/engine/expression_test.go`, `TermText`). Today every caller guards such terms first, so nothing reaches it, but a silent NULL in a function that grants excuses is the wrong failure."
**Interpretation:** make `BoundValue` panic, with a message naming the kind of term, for a term with `Subquery > 0` or a present `Expression`. A zero term stays nil, as the pull request has it. Add a `continue` in the loop over pairs of `WhereCases` for pairs where either term is a subquery or an expression, since the driver check reaches it with them. Prove the panic with test cases that fail without it.
**Inferred intent:** a test helper that grants excuses must fail loudly on a term it cannot judge, never quietly call it NULL.

### What I did

I branched `fix-210` from `origin/refactor/stmttest-bound-value` and merged `origin/main`, which went through without conflicts. In `/internal/sql/stmt/stmttest/rule.go`, `BoundValue` now starts with a switch that panics for `term.Subquery > 0` ("stmttest.BoundValue of the term of subquery N, which has no value of its own") and for `term.Expression.Present()` ("stmttest.BoundValue of the term of an expression, which has no value of its own"). In `WhereCases`, the loop that looks for contradicting conditions skips a pair when either term is a subquery or an expression. In `/internal/sql/stmt/stmttest/rule_test.go`, `TestBoundValue` has two new cases that recover the panic and compare its message.

For the proof, I removed the panic switch and ran `go test -count=1 -run '^TestBoundValue$' ./internal/sql/stmt/stmttest/`. Both new cases failed, for example "BoundValue returned <nil>, want a panic" and "Expected "stmttest.BoundValue of the term of subquery 1, which has no value of its own", but got "<nil>" (type <nil>)". Then I put the switch back.

### Why

`computesNone`, `pair.nullValue`, and `TermText` treat nil as NULL and grant excuses on it. If a subquery or expression term ever reached `BoundValue` through one of them, a returned nil would hide a mismatch behind an excuse. A panic makes that path visible the first time it is taken.

### What worked

After the merge, the stmttest package, the engine's generated and pair tests, the driver check, and both planted-bug tests (default size and `-short`) all passed. With `S4QL_RECOUNT=1`, the engine's `TestDifferential` and `TestConn_differential` and the driver check's `TestGenerated` left every `.tsv` and `.kinds` file unchanged. The reviewer's finding held: `WhereCases` is the one caller that still needs a guard.

### What didn't work

Nothing failed apart from the planned proof run without the panic, quoted above.

### What I learned

`KeyAccess` and `ChosenAccess` also call `BoundValue` on the values of the WHERE conditions, but none of the runs reached them with a subquery or expression term, so the guards upstream of them hold today.

### What was tricky

The `continue` in `WhereCases` has to come before both `BoundValue` calls. Pairs of IS NULL and IS NOT NULL still count as contradicting, because their terms are zero terms and never subqueries or expressions.

### What warrants review

The panic messages and the guard in `WhereCases`. To confirm that no count moved, run the generated checks with `S4QL_RECOUNT=1` (the engine's `TestDifferential` and `TestConn_differential`, and the driver check's `TestGenerated`). `git status` should then show no changed `.tsv` or `.kinds` file.

### Future work

None that follows from this change.
