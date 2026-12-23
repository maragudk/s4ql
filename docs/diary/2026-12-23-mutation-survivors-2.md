# The survivors of the second mutation sample

A second sample of mutation testing over the aggregate and spool files of the engine left 20 unexplained survivors, after the work of [the first](2026-12-22-mutation-survivors.md). This piece of work explains each one: a test that kills it, a branch that goes, or an entry of the list of equivalent mutants.

## Step 1: Decide every survivor

**Author:** builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-survivors-2/brief.md and carry it out.

**Interpretation:** For each of the 20 survivors, decide by reading and by running whether it is a gap in the tests, a guard, a dead branch, or equivalent, and prove the kills one mutant at a time. A fault of the engine comes first in the report.

**Inferred intent:** Each sample should end with nothing unexplained, and a survivor is a chance to find a wrong answer.

### What I did

I matched the 20 keys to today's code by function and expression, and wrote a script that applies one mutant as an overlay and runs chosen tests against it.

Eleven survivors are killed by tests in `/internal/engine/boundaries_test.go` and `/internal/engine/boundaries_internal_test.go`. A statement shows five of them: an aggregate inside an expression of WHERE, the first of two refused aliases in one WHERE, a sort key of groups whose types do not fit, a sort key of groups that is too long, and the advice where a LIMIT on a join is refused. The other six are internal: guards for plans and values that no statement gives, the columns of `groupInputs`, and `splitInteger`.

Two branches of `/internal/engine/operator.go` went: the nil blob in `cloneValue`, and the separate check of `scalarOf` in `condition.in`, which now shares its check with `testedOf`.

Seven went into `/internal/sql/mutation/equivalent.txt`: four in code of planted bugs, and three that only do needless work.

### Why

The mutants that a statement shows were the worst if they had been real. Without its error check, a sort key of the wrong type left the groups in the order of the first aggregate. Without the other, a text that is too long stopped the whole instance with `local I/O failure: spool file: invalid: a value of kind not set cannot be stored`.

### What worked

Running a list of candidate statements against SQLite and the engine, then diffing that output under each mutant, showed quickly which statement tells the two apart.

For `splitInteger`, I compared 5 million random sums with and without the mutant before writing the test, and found no difference.

### What didn't work

My first statement for the dropped error in `spooledGroups.put` did not kill the mutant. `select i, max(s) || ? as a from t group by i order by a` gave `18/18: string or blob too big` either way, because another group's record was over the limit too. One group, with `where k = 1`, tells them apart.

The first version of the overlay script picked the wrong mutant twice. It counted `if err != nil {` in the text, and the runner's number counts the conditions of other `if` statements as well.

### What I learned

The brief said that the sample ran at 21afdc5a. GitHub says 9e55623a, which already holds the left joins of #372, so no line had moved. `/internal/sql/mutation/round.txt` names 9e55623a.

After an integer overflow, `avg` keeps an exact sum in two parts, so splitting small integers too changes no result that a table of a sensible size can give. The test of `splitInteger` compares with SQLite's rule in its C code, not with a statement.

### What was tricky

The gaps that the brief suspected in `insert.checkTypes` are in the planted bug `convertReal`, not in the type check. The bug is still found with both mutants, in 2 seeds by its own violation.

`limit > 0` in `condition.in` is always true today, because `core.Options` takes no limit under 1,000. I left it, since `checkInRecordLength` reads a limit of 0 as none as well.

### What warrants review

The two deletions, and the reasons at the end of `equivalent.txt`. No listed key moved: I compared the source around all 764 keys at 21afdc5a with today's.

Self-review ran `fabrik:code-review` with Claude (Fable), OpenAI (gpt-6.3-astra), and Gemini (through `agy`). None found a fault in the deletions or in what the tests state. OpenAI and Gemini both found the reason for the bound of 2^63 wrong for exactly -2^63, and OpenAI and Claude the one for `defaultKept` too narrow. Gemini named three neighbouring cases, now tested: an aggregate on the left of a comparison, a LIMIT on one table with an alias, and a column well past the end of a row.

### Future work

`condition.computed` holds a twin of the check of `scalarOf` that went from `condition.in`. It was not in the sample, and its two orders of evaluation make it less simple to merge, so I left it.

About 7,700 mutants of the five files have not run. If the rate of both samples holds, about one in ten of them survives.
