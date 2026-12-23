# The survivors of the third mutation sample

A third sample of mutation testing, over the aggregate and spool files of the engine and now also its joins, left 16 unexplained survivors, after the work on [the first](2026-12-22-mutation-survivors.md) and [the second](2026-12-23-mutation-survivors-2.md). This piece of work explains each one: a test that kills it, a branch that goes, or an entry of the list of equivalent mutants.

## Step 1: Decide every survivor

**Author:** builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-survivors-3/brief.md and carry it out.

**Interpretation:** For each of the 16 survivors, decide by reading and by running whether it is a gap in the tests, a guard, a dead branch, or equivalent, and prove the kills one mutant at a time. A fault of the engine comes first in the report. Also find out why a run started with `shards=4` ran two shards.

**Inferred intent:** Each sample should end with nothing unexplained, and a survivor is a chance to find a wrong answer.

### What I did

No code of `/internal` had changed between the commit of the sample, 290f7aff, and the branch, so every line in the report was still right.

Nine survivors are killed by new tests in `/internal/engine/edges_test.go` and `/internal/engine/edges_internal_test.go`. They are files of their own, because five branches that touch the engine are about to merge. A statement shows three of the nine:

- The error of a key of GROUP BY whose types do not fit was dropped in `groupInputs.bind`, and the engine then panicked on a nil expression at the first row.
- The columns of a HAVING condition with random bytes were left out of the length of the grouping record, so the engine gave rows where SQLite gives `string or blob too big`.
- The refusal of more than 999 sort keys of groups lost its message.

The other six are guards, each now with a test of its function: the early stop of `expandStars`, the failing read of the outer table's indexes in `nestedLoop.withoutLookup`, the length limit in `condition.in`, and the internal errors for a LIMIT over an aggregate without GROUP BY (two mutants) and for a star beside an aggregate.

Seven are listed in `/internal/sql/mutation/equivalent.txt`. Six are in the code of the planted bugs `groupDropFirst`, `countDropLast`, `uniqueFirst`, and `groupRankNull`. The seventh swaps the arguments of `comparable`, which is symmetric.

The input `shards` of the workflow is a ceiling. The job `plan` takes one shard for each 150 mutants, so 251 mutants run in 2 shards whether the input is 2 or 6. Its description and the README of the runner now say so with that example.

### Why

A survivor that nobody explains comes back in every later run and hides new ones.

### What worked

Overlays. A script wrote each mutated file, ran the new tests against it with `go test -overlay`, and printed the failing assertion, which took seconds a mutant. The runner itself first measures every stage of the package. For the planted bugs the same script ran `TestSimulation_plantedBugs/<bug>` with each mutant; all six runs still found the bug, in 7 to 9 s each.

### What didn't work

The first version of `TestCondition_in_limit` failed on the code as it is, with `Expected "true", but got "false" (type bool)`: its element of IN had a position and no value, and an element reads its value.

### What I learned

An upsert has no `check` of its own: it takes that of the insert that it embeds. So the condition `p.Conflict == nil` on the planted bug `uniqueFirst` is not idle. Without it the bug also makes `on conflict do nothing` fail with UNIQUE.

### What was tricky

The new test of the limit in `condition.in` kills a mutant that the second sample had listed as equivalent, the whole condition as `true`, because the test also states that a limit of 0 is none. Its entry went, or the next round would report it as stale. No engine runs with a limit under 1,000, so that test states what the function takes, and no statement reaches it.

### What warrants review

The reasons at the end of `equivalent.txt`. No listed key moved: of 771 keys, none is missing, and the source around each is the same as at c1d305a3, where the second sample's work ended.

Self-review ran `fabrik:code-review` over the three commits with Claude (Opus), OpenAI (gpt-6.3-astra), and Gemini (through `agy`). None found a serious fault, and all three found the seven reasons true of the code. Two agreed on each of these, now fixed: the largest number of sort keys that the engine takes was not compared with SQLite, the test of the left join did not check that no index of the left table is read, and the notes confused the third sample of the engine with the third of four. OpenAI alone noted that groupRankNull takes the largest real for a NULL, and not a value above every number, so its reason says that. Claude would rather delete the guard of the limit in `condition.in`. It stays, since `checkInRecordLength` takes a limit of 0 in the same way for a constant element, and the test now holds the two together.

### Future work

About 8,700 mutants of the six files have not run. The share of survivors was 10%, 10%, and now 6%, on samples that are too small to call that a trend.
