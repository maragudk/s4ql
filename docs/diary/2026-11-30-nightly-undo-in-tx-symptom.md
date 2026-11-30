# Diary: accept a symptom of the planted bug undoInTx that the nightly of 2026-11-30 found

The nightly run 46341182015 of 2026-11-30 failed in one job, `simulation-engine (2)`, and opened issue #201. Pull request #200 added two draws of randomness per commit, for the random value of 16 bytes in each commit header, which moved every seed of the simulation onto other runs. On one of them the planted bug `undoInTx` was found by a violation that its list of accepted symptoms did not hold.

## Step 1: Prove the cause and widen the list of `undoInTx`

**Author:** undo-in-tx-symptom (builder)

### Prompt Context

**Verbatim prompt:** widen one planted bug's list of accepted symptoms in the engine's simulation test, prove the change, and land it through a pull request
**Interpretation:** initiated by the lead after the nightly of 2026-11-30 failed (issue #201). Confirm by replay that seed 8814 fails only with the bug planted, add the symptom `"(write), which began at commit"` to the list of `undoInTx` in `TestSimulation_plantedBugs`, update the numbers and the reason in its comment from a run of 1000 seeds, and change nothing else.
**Inferred intent:** get the nightly green again without hiding a real fault: widen the list only after showing that the planted bug causes exactly this symptom.

### What I did

The nightly failed with:

```
simulation_test.go:3901: seed 8814 finds the bug by another violation: [the statement 73, "create ... table EXCLUSIVE (...) STRICT, WITHOUT ROWID;", of the transaction 6 (write), which began at commit 1, gives columns "", rows [], and in SQLite 1/1: table EXCLUSIVE already exists]
```

I replayed the seed on `origin/main` (`f74b7644`) both ways. `go test -count=1 -run '^TestSimulation$' -v ./internal/engine/ -replay 8814 -workload hammer -bug undoInTx` failed with exactly that violation; the same command without `-bug undoInTx` passed.

The replay's log shows the mechanism. In write transaction 6, caller 3 runs statement 71, a text of two statements: `CREATE TABLE excluSiVe ...` succeeds, then `DELETE FROM T1` fails with "no such table: T1". The planted bug then rolls back the caller's whole transaction (the log has `transaction.end=rollback transaction.statements=4 transaction.writes=1`) and begins a new one. Statement 73 of the same caller's transaction 6 then creates the table `EXCLUSIVE` (the same name, in other case) again. s4ql accepts it, because the rollback undid the first creation; the SQLite model, in which transaction 6 still holds that creation, says "table EXCLUSIVE already exists". This is the case "its later statements saw a newer state" that the comment on the bug already names, here in the wording of a statement of a write transaction whose result differs from SQLite's.

In `/internal/engine/simulation_test.go`, I added `"(write), which began at commit"` at the end of the list of `undoInTx`, and in its comment changed "987 seeds, 510 of them" to the measured "988 seeds, 518 of them" and added a sentence on seed 8814.

Then, with `GOTMPDIR` and `TMPDIR` on `/Volumes/990/s4ql/undo-in-tx-symptom/`:

- `S4QL_ENGINE_SIM_SEEDS=1000 go test -count=1 -run '^TestSimulation_plantedBugs$/^undoInTx$' -v -timeout 30m ./internal/engine/` passed in 128 seconds: "988 of 1000 seeds of the profile several find the bug, 518 of them by "whose statements that succeeded and write are"".
- `go test -count=1 -run '^TestSimulation_plantedBugs$' ./internal/engine/` passed in 17 seconds.
- `make lint` exited 0.

### Why

A planted bug's list holds the violations that the bug itself causes. This one causes the violation directly: the rollback of the caller's transaction makes a later statement of it run on a state where its earlier writes are gone, so its result differs from SQLite's. Without the bug, the seed passes, so nothing in s4ql is wrong.

### What worked

The replay with `-v` logs every statement and transaction event, so grepping the log of seed 8814 for caller 3's events after `write transaction 6 begins` showed the failed text, the rollback, and the second creation in a dozen lines. The numbers at 1000 seeds matched the investigator's exactly (988 and 518).

### What didn't work

Everything behaved as the brief described. One command was refused by the harness, not by the project: a compound command that ran `make lint` and then `git diff --stat` was refused with "this command names git in a form too complex to verify that it stays inside the worktree"; running them as separate commands worked.

### What I learned

The wording "of the transaction N (write), which began at commit M" is shared by every violation of `verifyTransactions` about a statement of a write transaction (a differing result, a differing count of changes, a failure that SQLite does not have). `skipUnique` already accepts it. It is narrower than the generic `", and in SQLite"`, which also matches statements outside a transaction.

### What was tricky

The table names differ in case (`excluSiVe` and `EXCLUSIVE`), so the second creation is not obvious from a search for one spelling; SQLite's names are case-insensitive, which is why the model answers "already exists".

### What warrants review

The self-review with the `code-review` skill at low effort reviewed nothing, because that level leaves test files out; I checked the diff by hand instead, and where the new wording is produced (below). That the new symptom is not wider than the bug warrants: it accepts any differing result of a statement in a write transaction, which is what a rollback of the caller's earlier writes can cause on any later statement. The 1000-seed run shows no seed that finds the bug fails without it (the test checks only that some accepted violation is present, and the investigator replayed the seeds without the bug).

### Future work

None from this step. The lead closes #201 after a nightly has passed again.
