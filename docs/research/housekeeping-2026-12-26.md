# Housekeeping audit, 2026-12-26

A read-only audit of the repository, its GitHub project, and the machine's scratch space, at `main` a5ddefa8. In the week before, 21 features and three integration branches (#431, #432, #433) landed. Nothing was changed, closed, deleted, or pushed. The worktree `train4` was not entered; what is said about it is read from its branch in git and from pull request #434.

Read as of the afternoon of 2026-12-26. Pull request #434 was moving while this was written.

**Not established:**

- Why the jobs of #434 fail. Only their names were read.
- Whether the ten planted bugs in [the nightly](#the-nightly) that `train4` does not change still fail. Nothing was replayed.
- Whether the failing input of `FuzzTypes_core` is a fault in s4ql.
- Which text the report about lines 82 and 147 of the roadmap was made from. The likely pair is in [the roadmap](#the-roadmap).

## 1. Git

### Worktrees and local branches

| Branch | Ahead of `main` | Last commit | In `train4` | Proposed |
|---|---|---|---|---|
| `train4` | 83 | 2026-12-26 11:46 | | Live. Leave. |
| `answers` | 18 | 2026-12-26 09:49 | all of it | Remove worktree and branch once #434 is merged. |
| `oracle` | 29 | 2026-12-26 05:31 | all of it | The same. |
| `oracle-2` | 52 | 2026-12-26 02:10 | all of it | The same. |
| `triage-nightly` | 1 | 2026-12-26 02:17 | all of it | The same. |
| `refusals` | 24 | 2026-12-26 01:13 | no | Keep until its catalogue and `docs/dialect.md` are taken, then remove. |
| `hunt` | 34 (20 without merges) | 2026-12-25 10:53 | no | **Rescue, then remove.** See below. |

All worktrees but `train4`, which was not checked, are clean. There are no stashes.

**`hunt` was never pushed and has no pull request.** Its difference from `main` is `docs/research/cross-feature-hunt-2026-12-24.md` (291 lines, not on `main`) and `internal/engine/hunt_test.go` (122 lines). It exists only on this machine. Proposed: land the note and decide on the tests before the worktree goes.

### Remote branches

Merged into `origin/main`, each with a merged pull request. Proposed: delete all eight now.

| Branch | Pull request | Date |
|---|---|---|
| `claude/eager-euler-2i8kdg` | #175 | 2026-11-26 |
| `fix/star-subquery-error-order` | #331 | 2026-12-07 |
| `in-list` | #327 | 2026-12-04 |
| `index-core` | #97 | 2026-11-20 |
| `order-limit-stmt` | #119 | 2026-11-21 |
| `refactor/driver-conn-null-uint-prepare-returning-fixes` | #315 | 2026-12-07 |
| `refactor/engine-selectlist-and-subquery-bugs` | #308 | 2026-12-07 |
| `update-delete-engine` | #91 | 2026-11-20 |

Not merged, beside those of the table above:

- `real-bucket-create`: one commit of 2026-11-26, "Add a failing test of a write that the store applied and answered with 412 in one attempt", without a pull request. Proposed: decide whether the case it tests is covered or wanted, then land it or delete it.
- `refactor/shapetest-seen-key-and-shards`: one commit of 2026-12-02, open as #288. It belongs to the gardening session. Leave.

## 2. GitHub

### Open pull requests

| Pull request | State | Proposed |
|---|---|---|
| #434 `train4` | Live. Lands `answers`, #415, #420, and #430. At the last look, 11 jobs of its run 51937304650 had failed: `sql-engine` 1 and 2, `test-engine` 4 and 8, `asan-engine` 2, 4, 5, 7, 11, 12, and 13. | The builder's. |
| #430 `triage-nightly` | Superseded by #434 | Close when #434 is merged, not before. |
| #420 `oracle-2` (draft) | Superseded by #434 | The same. |
| #415 `oracle` (draft) | Superseded by #434 | The same. |
| #417 `refusals` (draft) | Its purpose, advice in every refusal, was decided against on 2026-12-26 | Close once the catalogue and `docs/dialect.md` are taken. |
| #288 | Gardening | Listed only. |

No open pull request is superseded by something that is already on `main`.

### Open issues

- **#385, "The nightly run failed"**: not resolved. The nightly failed on 2026-12-24, 25, and 26. Close it after a green nightly.
- **#179, the mutation report**: not resolved. It holds the results of run 51752221361, whose survivors are open. Keep.

Neither looks resolved by a commit on `main`.

### The nightly

Last five runs by any trigger:

| Run | Branch | Trigger | Result |
|---|---|---|---|
| 51883612615 | `main` | schedule, 2026-12-26 | failure, 2h49m |
| 51873154675 | `oracle-2` | by hand | cancelled |
| 51867537532 | `sqlite-355` | by hand | cancelled |
| 51865128475 | `sqlite-355` | by hand | cancelled |
| 51864767398 | `oracle-2` | by hand | cancelled |

Last five scheduled: failure on 2026-12-26 (51883612615), 25 (51709191274), and 24 (51491269048); success on 2026-12-23 (51227830584) and 22 (50953851619).

The run of 2026-12-26, at fdc6a7ef, failed in 13 of 15 shards of `simulation-engine`, and in `generated-engine` (1), `simulation-core` (3), and `asan-fuzz` (4):

- **32 planted bugs of the engine failed**, most because the bug was found by a symptom that its list does not hold.
  - 22 have entries that change on `train4`: `foreignParentBlind`, `indexesKept`, `foreignActionsLost`, `countOutsideTx`, `jsonFirstName`, `rowsKeptOnError`, `foreignChildBlind`, `jsonTrueAny`, `nullTakesDefault`, `addedEarly`, `keyConflictFirst`, `timeOfTx`, `jsonSplitName`, `nullifSecond`, `existsReadsOn`, `bodyListByName`, `timePerSubquery`, `defaultKept`, `orLastFilters`, `tableKept`, `unionReadAhead`, `addedRecomputed`.
  - **10 have entries that change neither on `main` nor on `train4`**: `countDistinctShared`, `countDistinctNull`, `countDistinctNeighbors`, `countDistinctZeros`, `countDistinctKeepSet`, `countDistinctFirstGroup`, `limitZeroRow`, `jsonComma`, `valueSetForgotten`, `keepValue`. A list that several bugs share may fix them, as #430 says of `jsonComma`; that was not checked.
- **`simulation-engine` (4) reached its limit** of 150 minutes for `go test`. `main` now has 574 planted bugs against 336 before 2026-12-25, and `train4` has 607.
- Sequence `subquery-3202412` and the core's planted bug of a full disk (`fullNotLocal`) are faults of the checks, fixed on `oracle-2` according to #430.
- **`FuzzTypes_core` failed on `testdata/fuzz/FuzzTypes_core/d8b1a4f1d38bdfb1`**, an insert into `t_int` with a very long name. No pull request or note was found that mentions it.

Proposed: run the nightly on `train4` before #434 is merged, since none has run there. Look at the ten bugs and the fuzz input first. Give `simulation-engine` more shards or time.

### Mutation testing

| Run | Date | Result |
|---|---|---|
| 51752221361 | 2026-12-25 | **failure**, 5h02m |
| 51435223220 | 2026-12-23 | success, 58m |
| 51276043259 | 2026-12-23 | success, 3h01m |
| 51234307668 | 2026-12-23 | success, 21m |
| 51152944786 | 2026-12-22 | success, 2h35m |

Run 51752221361 (70ce72e9, a sample of 0.2 with seed 5, since 8c53a53f, 12 shards) had **14,714 mutants, of which 299 ran**: 165 killed, 24 timed out, 45 not compiled, 61 equivalent, and 4 survivors without an explanation. 14,415 are pending. All 12 shards failed. The first mutant of a shard ran only after about 2h45m to 3h26m of planning and baseline runs, and shard 11 ran none, because the tests of `internal/engine` passed the limit of 30 minutes on the unchanged code. The score of 97.93% therefore says little. 26 entries of the list of equivalents are stale.

The four survivors:

| Place | Mutant |
|---|---|
| `conn.go:144`, `connector.Connect` | the size of the semaphore, 1 to 2 |
| `errors.go:178`, `publicError` | `cause: err` removed |
| `internal/core/column.go:109`, `Tx.AddColumn` | `err != nil` to `false` |
| `internal/core/column.go:285`, `applyAddColumn` | `col.typ == TYPE_BLOB` to `false` |

Proposed: kill the four; make the baseline cheap (run only the tests of the mutated package, or build the plan once and share it between shards) before another round; aim the next round at chosen files.

## 3. Documents against code

Every file in `docs/todo/` is indexed once in `docs/todo.md`. Forms below marked "checked" were run through `stmt.Check` at a5ddefa8.

### The README's "Status"

| It says | The code |
|---|---|
| A common table expression or subquery only alone in `from`; beside another table "not built" | Built, #412 in #433 |
| "Not built: `on update` of a foreign key" | `on update cascade` built, #422 in #432 |
| Names `drop column` but no renames | Built, #421 in #432 |
| "Arguments for a plain `?`" | Numbered and named parameters built, #410 in #432 |
| No `insert ... select`; `with` before a write not built | `insert ... select` built, #407 in #432, also with `with` before it (checked). `with` before an update, a delete, or `insert ... values` stays refused. |
| No lookups by `in` of a list | Built, #419 in #432 |
| "A `limit` needs an `order by` that holds the primary key" | Unique columns without NULL do too, #411 in #432 |
| "Next, all in progress": seven pieces | All landed but snapshots, of which the format and a write and load for tests exist. "A rewrite in every refusal" is decided against. |
| "the refusal of another type names the `cast` to write" | Advice; goes with that decision |

Proposed: rewrite the section once, after #434 is merged.

### The roadmap

**Lines 82 and 147.** On today's `main` these lines do not disagree: 82 is about window functions in a body, and 147 about `or` in `having`. At e488ec6c the same line numbers held two rules about `update`, which are **now lines 102 and 168**, and those do pull apart. Line 102 says that an update outside the one-pass case "evaluates the `where` of every row that it reads first", and that either way it gives the error of the first row that fails. Line 168 says that a constant `null` for a `not null` column fails at the first row found, before the `where` of any later row, "also where it otherwise evaluates the `where` of every row first". Line 168 is the exception, and line 102 does not mention it. That this is the reported pair is an inference. Proposed: name the exception in line 102.

Contradictions and stale lines:

| Line | Fault | Proposed |
|---|---|---|
| At a glance, Reading | "Decided next: a common table expression in a join", which the same row and line 339 give as built | Remove |
| At a glance, Expressions, and about 239 | Generated checks of text "next". The driver's generated test reaches the text profile, and the later functions have planted bugs (about line 270). | Say what is left, if anything |
| about 235 | Arithmetic in `set` and comparisons of a `where` "and nowhere else yet" | Built in the select list, `values`, `returning`, defaults, `on`, and `group by`. Remove. |
| 338 | Refuses `with` before a write; line 422 allows it before `insert ... select` (checked) | Correct 338 |
| 341 | A `union` as a subquery "alone in `from`"; it also runs as a table of a join (checked) | Correct |
| 390 | Lookups by `in` of a list "undecided"; line 351 has them built | Remove |
| Milestones | `$1` parameters listed as a conflict; `$1` runs (checked) | Correct |
| Order of names | "measured on SQLite 3.54.1"; the pin is 3.55.0 | Confirm on 3.55.0 or say it is historical |

Of the forms listed as refused, those found to run are `with` before `insert ... select` and `$1`. Still refused, as documented (checked): `$2` before `$1`, a subquery in `returning`, a compound in `in`, a subquery in `from` of a subquery, `quote`, `total`, `not`, `offset`, `date(a)`, a join in a scalar subquery, and `values` as a statement.

### `docs/todo/`: marked open or planned, but built

| Place | Entry | Built by |
|---|---|---|
| `randomness.md:74` | `randomblob` in `values` | #387 (checked) |
| `expressions.md:73` | An expression in `returning` | #389 (checked) |
| `select-list.md:243`, `:295`, and the Open of step 3 | A scalar subquery as a result column | #404 |
| `select-list.md:88`–`93` | Entries that say themselves that they were built | |
| `schema.md`, about 45 and 103 | Lookups by the elements of an `in` | #419 |
| `refusals.md:48` | "The generators write no upsert yet" | the upsert workload, 2026-12-02 |
| `cte.md`, Open | `with` before an insert | in part, #407 |
| `review-codex-core.md:62` | "16 is open until `alter-rename` is merged" | merged in #432; the item can now be acted on |
| `review-codex-core.md` | "The branch `review-fixes-2` has the fix" | merged, #428 in #431 |
| `key-lookups.md` | Waits for `unique-order` and `aggregate-forward` | both merged (#411, #418); **the agreed limit rule is ready to build** |
| `sqlite-pin.md`, Open | Wrong answers beside a window function; duplicates with `randomblob` | in #434; remove after it |
| `text-functions.md:98` | The driver's generated test of text | reached in `TestGenerated`; the planted bugs of `\|\|`, `lower`, and `hex` need a look |
| `todo.md:78` | `next-forms.md` as "agreed and not built" | all six forms are built |

Proposed: delete these entries.

### Contradictions between files

- `upserts.md:57` first says that a comparison of two values is refused in the `where` of `do update`, and then that it is supported since 2026-12-22. Keep the second.
- `schema.md:337` holds open a check of each replayed commit for orphans, and `storage-core.md:6` speaks of a manifest damaged on its way. Both go against "Do not build for state that no writer produces" in `AGENTS.md`. Close the first; review the second.
- `agent-skill.md`, `refusals.md`, `next-forms.md`, and six lines of `todo.md` build on advice in refusals, which `docs/spec.md` now rules out. `agent-skill.md` needs a new basis, such as `docs/dialect.md`.
- `subquery-rows.md:46` still says that its branch "must not be merged before" checks that have long passed.
- `slice-07.md` describes `core.Bound` as the key of one column. Composite keys came with #390. Likely stale; not checked in the code.

### Files with nothing open

`slice-02.md`, `slice-04.md`, `slice-06.md`, `slice-13.md`, `slice-14.md`, `slice-15.md`, `next-forms.md`, and all but one incidental entry of `slice-05.md`. Proposed: by the rule that a todo is deleted when built, move what is worth keeping to the roadmap or the code and delete the files. `next-forms.md` keeps one living paragraph, "Stay refused", which belongs in the roadmap.

Two kinds of entry repeat and could be one line each in `ci.md`: mutation testing "open", in about a dozen files, and "long fuzz runs for a fresh builder", in slices 3 and 7 to 12, which the nightly's fuzzing now does. "Open: nothing from this round" (`arithmetic.md:186`, `:197`) can go.

One link is broken: `internal/engine/README.md:657`, `#run-the-tests`.

`AGENTS.md`, not a document of the audit, still has "runs on Neon, codex, or Opus" in the heading on builders, whose text says only Claude builders since 2026-12-24.

### The planted bugs in `internal/engine/README.md`

`TestSimulation_plantedBugs` has 574 bugs on `main`. The README's own sum, 522 and 52, agrees, and every one has a row that describes it. No row lacks its bug.

- **12 without a count:** `jsonCanonical`, `jsonComma`, `jsonEscaped`, `jsonFirstName`, `jsonLastOff`, `jsonMalformedNull`, `jsonMissingNull`, `jsonNullText`, `jsonSpace`, `jsonSplitName`, `jsonTrueAny`, `jsonWide`.
- **50 with a count that is not at 1,000 seeds:**
  - Of 200 (30): `skipUnique`, `ackUnknown`, `checkOutside`, `keepOpen`, `keepRead`, `argsNext`, `keepFailed`, `readNewest`, `rollbackKeeps`, `convertReal`, `listOrder`, `zeroLeftOut`, `openBound`, `pinByPlace`, `changeNothing`, `keepOldKey`, `replaceExisting`, `nullDefault`, `unturnedBound`, `turnMixed`, `limitFirst`, `ascendLast`, `paramRepeated`, `paramFolded`, `paramPacked`, `paramNamesUnread`, `paramUnknownTaken`, `paramTwiceLast`, `selectedByName`, `selectedDefaultNull`.
  - Of 100 (15): `schemaRolledBack`, `schemaStale`, `forwardOneLevel`, `groupColumnFirst`, `unionArmDrawn`, `unionFirstArm`, `pointsNull`, `pointsAsWritten`, `pointsLast`, `pointsPin`, `pointsForward`, `pointsDescending`, `pointsWrongColumn`, `pointsOneRow`, `pointsTrusted`.
  - Of 300: `pointsTwice`.
  - Of the default run only: `forwardGroup` (6 of 8), `forwardNumber` (2 of 4), `forwardFirstArm` (2 of 2), `groupZerosTaken` (2 of 7).
- **6 planted only in `TestDifferential_plantedBugs`, without a row:** `constantsServeNothing`, `deleteNone`, `lastIndexWins`, `rowsDefaultOnce`, `skipGap`, `starKeyFirst`. Prose describes the first and the fourth.
- On `train4`, nine more have no count: `conditionsAll`, `conditionsTurned`, `divisionOverflows`, `failedRowGiven`, `failureEnds`, `keepTooBig`, `longDropsLast`, `refusalShifted`, `tooLongIsFalse`.

Proposed: count the 12 and the 9 in one run in CI. Recount the 50 only where a count is low, because a high share of 200 already says enough. The README is 3,399 lines and 795 KB, and its section "Results" holds many run logs of 2026-11 that could go.

### Places that still promise advice

For the builder that removes it. The lists come from a search and hold some false hits, such as SQLite's own rewrites (roadmap 60 and 158; engine README 457, 483, 484, 643, 739, 792). `docs/spec.md`, `AGENTS.md`, and `site/` have none.

- **`README.md`:** 38, 57.
- **`docs/todo.md`:** 55, 65, 67, 69, 71, 73.
- **`docs/roadmap.md`:** 74, 189, 211, 232, 252, 262, 263, 268, 277, 279, 312, 313, 320, 325, 334, 338, 340, 353, 394, 399, 400, 402, 404–414, 423, 427, 439, 447, 449, 451, 452, 460, 462, 463, 568, 804, 971, 1051, 1055.
- **`internal/engine/README.md`:** 501, 508, 679, 871, 885, 916, 924, 957, 958, 1050, 1093, 1109, 1121, 1122, 1129, 1134, 1148, 1161, 1173, 1193, 1197, 1234, 1247, 1304, 1316, 1324, 1338, 1347, 1360, 1373, 1396, 1400, 1403, 1430, 1440, 1454, 1471, 1474, 1486, 1541, 1556, 1603, 1611, 1622–1625, 1760, 1789, 1791, 1795, 1811, 1813, 1829, 1831, 1839, 2585, 2637, 2639, 2730, 3329.
- **`internal/sql/stmt/README.md`:** 5, 273, 274, 276, 380–382, 423, 437, 460, 462, 530–532, 559, 599, 604, 615, 666, 678, 698, 1027, 1044, 1066, 1106, 1128, 1135, 1314, 1368, 1402, 1407, 1408, 1476, 1545, 1622, 1624, 1704, 1714, 1720, 1737, 1782, 1785, 1800, 1873, 1893, 1991, 1993, 1998, 2001, 2032, 2060, 2073, 2076, 2106, 2107, 2373, 2382, 2560, 2597, 2599, 2605, 2611, 2638, 2641, 2856, 2870.
- **`internal/sql/stmt/stmttest/README.md`:** 76 lines.
- **`docs/todo/`:**
  - `agent-skill` 5, 9, 14; `aggregates` 196, 198, 235, 237, 238, 260, 261, 317; `cte` 20, 59, 67, 107; `date-functions` 37; `default-expressions` 124, 244; `distinct` 3, 22, 24, 80, 82, 109, 110; `driver` 72; `expressions` 46, 51, 72, 79, 98, 135–138
  - `generated-workload` 32; `in-list` 88, 106, 113, 115, 126; `insert-select` 15, 18, 23, 25; `joins` 34, 43, 44, 52, 78, 84, 86, 107, 108, 119, 121, 135, 138, 153, 154, 156–160; `json` 3, 26, 65, 78, 81, 85; `key-lookups` 46; `names` 19, 22, 24, 26, 44, 52–54; `next-forms` 16
  - `or` 3, 7, 15, 22, 29, 30, 34; `params` 40, 44, 88; `refusals` 55, 57, 59; `review-codex-engine` 12, 17, 21, 39–41; `review-fixes` 37, 39, 41, 43, 44, 49, 52, 56; `review-fixes-2` 5, 12–14
  - `schema` 25, 87, 90, 93, 109, 121, 131, 133, 178, 180, 210, 223, 228, 232, 242, 243, 255, 267, 294, 295, 310, 313; `select-list` 222; `sqlite-pin` 30, 45, 93; `subqueries` 40, 42, 66, 74, 76, 89, 103, 106; `text-functions` 215, 230, 234, 266, 276, 290, 308, 314, 343, 347, 349, 351; `union` 3, 20, 22, 23, 28, 53; `writing` 25, 27, 29, 30, 72, 74, 117
- **Code:** about 203 strings in the non-test files of `internal/sql/stmt` and `internal/engine`.
- **Tests and generators, by hits:** `window_test.go` 155, `expression_test.go` 76, `json_test.go` 66, `stmttest/profile.go` 57, `hunt_test.go` 56, `joinedbody_test.go` 46, `join_test.go` 34, `join.go` 28, `foreignkey_test.go` 27, `unique_test.go` 26, `differential_test.go` 24, and fewer in others. `train4` adds `stmttest/advice.txt`, 214 lines.

## 4. The tests' debt

### Requirements dropped or lowered in `testdata/reached`

Since 2026-12-25, dated comments in the `.kinds` files record **43 kinds dropped and one floor lowered**:

| File | Dropped | By profile and date |
|---|---|---|
| `TestConn_differential` | 4 | `forward` 3 (12-25); `union` 1 (12-26) |
| `TestDifferential` | 4 | `forward` 2 (12-25), 2 (12-26) |
| `TestSimulation` | 29 | 12-25: a second download in a catch-up 10 (foreign keys 1, values 1, keys 1, `addcolumn` 3, windows 3, schema 1); a renewal in a catch-up 5 (keys 3, unique 1, windows 1); `drop column` in `addcolumn` 2; JSON's merge 7 (`forward` 6, `union` 1); `uniqueorder` 1. 12-26: `addcolumn` 1, `alterdrop` 1, `inlookup` 1, `forward` 1 |
| `TestGenerated` | 6 | `forward` 4 (12-25), 1 (12-26); key updates 1 (12-26), whose excuse SQLite 3.55.0 closed, so rightly gone |

The lowered floor is that of a merged body under `group by` and `limit` in `TestGenerated`, from 6 to 1 on 2026-12-25.

**19 of the 43 are of the profile `forward`.** Proposed: give it more sequences and seeds, and restore the 19. Then restore the 15 of catch-ups, with a scenario that forces the second download and the renewal instead of waiting for a draw.

Older dated entries, for the record:

- `TestConn_differential`: removed 2026-11-30 (1) and 12-01 (1); lowered 11-30.
- `TestDifferential`: removed 2026-11-30 (3 of arithmetic, 1 of text, 19 of subqueries and ties) and 12-01 (1); left out 11-25 and 11-26; lowered 11-24, 11-25, 11-30, 12-03 (22 to 9), 12-04 (98 to 58), and 12-17.
- `TestSimulation`: removed 2026-11-30 (8); lowered 11-24, 11-25 (90 to 86), 11-26 (to 82), 11-29 (41 to 39), 11-30 (among others 64 to 20 and 82 to 27), 12-03 (37 to 6), and 12-17.
- `TestGenerated`: left out 2026-11-24; removed 11-30 (1); lowered 11-30 (5 to 3), 12-03 (66 to 36), and 12-17 (2).

### Symptoms, excuses, and differences added on 2026-12-25 and 26

| File | Added |
|---|---|
| `internal/engine/simulation_test.go` | 238 planted bugs with about 650 symptoms; about 15 symptoms on older bugs, two of them on `listBeforeLimit` |
| `internal/engine/foreignkey_test.go` | 6 excuses |
| `internal/engine/differential_test.go` | 2 |
| `addcolumn_test.go`, `body_test.go`, `distinct_test.go`, `dropcolumn_test.go`, `nested_test.go` in `internal/engine` | 1 each |
| `drivercheck/drivercheck_test.go` | 4 |
| `drivercheck/foreignkeys_test.go` | 2 |

That is at least 19 excuses. The count is by pattern, so one built from a variable or a helper can be missing, and lists of symptoms that several bugs share are not counted. In `testdata/reached`, the kinds of excuse grew by 9 in `TestConn_differential` (75 to 119 excused rows), 10 in `TestDifferential` (128 to 172), and 5 in `TestGenerated` (307 to 442).

No register of differences is on `main` yet. `stmttest.Differences` comes with #434.

The weakest excuses, because they accept a refusal without a rule that predicts it:

- "a refusal of a join, which no rule of the tests predicts"
- "a refusal of a select over a body outside its profile"
- "an error of s4ql's own of a statement with a condition between values"
- "a statement of the profile of nested names that s4ql refuses with advice"

Proposed: replace them with predictions of the stricter oracle after #434. The last changes with the removal of advice in any case.

### Skips and TODO comments

- **`t.Skip` outside `testing.Short()`: none.** `skiplint` enforces it in CI. The one real skip, `internal/store/s3test/s3test.go:105`, is under `-short`.
- **TODO, FIXME, and XXX in s4ql's own code: none**, so there are no ten to list. The hits are 42 lines in the vendored SQLite sources, `context.TODO` in `internal/simlint` and its fixtures, and a text in a corpus. The debt is in the "Open" entries of `docs/todo/` instead: `generated-workload.md` 26, `joins.md` 18, `text-functions.md` 13, `distinct.md` 11, `aggregates.md`, `ci.md`, and `schema.md` 9 each, `subqueries.md` 7.

## 5. CI

The last three full runs of `ci.yml` on `main`, all green: 51925711828 (#433, 23m42s), 51904694945 (#432), and 51884186621 (#431). Runs that changed only documents are left out. Seconds per job, in that order; a dash means that the shard did not exist or was not found.

| Job | #433 | #432 | #431 | | Job | #433 | #432 | #431 |
|---|---|---|---|---|---|---|---|---|
| `test-engine` 1 | 1398 | 1315 | 987 | | `asan-core` 1 | 531 | 694 | 471 |
| `test-engine` 2 | 644 | 494 | 660 | | `asan-core` 2 | 375 | 287 | 182 |
| `test-engine` 3 | 809 | 833 | 591 | | `asan-core` 3 | 338 | 258 | 330 |
| `test-engine` 4 | 846 | 1361 | 660 | | `asan-fuzz` 1 | 654 | 650 | 601 |
| `test-engine` 5 | 635 | 877 | 484 | | `asan-fuzz` 2 | 583 | 492 | 605 |
| `test-engine` 6 | 1190 | 1254 | 977 | | `asan-fuzz` 3 | 568 | 558 | 624 |
| `test-engine` 7 | 782 | 678 | 698 | | `asan-fuzz` 4 | 619 | 522 | 394 |
| `test-engine` 8 | 905 | 708 | 692 | | `sql-engine` 1 | 619 | 610 | 458 |
| `asan-engine` 1 | 1241 | 827 | 637 | | `sql-engine` 2 | 638 | 482 | 367 |
| `asan-engine` 2 | 699 | 623 | 585 | | `sql-engine` 3 | 460 | 438 | 829 |
| `asan-engine` 3 | 478 | 720 | 735 | | `sql-engine` 4 | 384 | 406 | – |
| `asan-engine` 4 | 1045 | 617 | 764 | | `sql` | 354 | 261 | 366 |
| `asan-engine` 5 | 980 | 746 | 612 | | `test-core` | 894 | 692 | 594 |
| `asan-engine` 6 | 713 | 634 | 323 | | `test` | 517 | 534 | 720 |
| `asan-engine` 7 | 471 | 576 | 562 | | `asan` | 664 | 679 | 508 |
| `asan-engine` 8 | 637 | 420 | 593 | | `browser-test` 1 | 362 | 229 | 439 |
| `asan-engine` 9 | 566 | 415 | 626 | | `browser-test` 2 | 168 | 193 | 198 |
| `asan-engine` 10 | 1225 | 767 | 683 | | `browser-test` 3 | 179 | 201 | 440 |
| `asan-engine` 11 | 683 | 487 | 422 | | `browser-test` 4 | 176 | 250 | 225 |
| `asan-engine` 12 | 1093 | 969 | 469 | | `browser-test` 5 | 370 | 272 | 235 |
| `asan-engine` 13 | 504 | 804 | 837 | | `browser-test` 6 | 301 | 313 | 133 |
| `asan-engine` 14 | 799 | 552 | – | | `browser-test` 7 | 309 | 296 | – |
| `asan-engine` 15 | 941 | 871 | – | | `browser-test` 8 | 174 | 124 | – |
| `asan-drivercheck` 1 | 971 | 594 | 724 | | `browser` | 290 | 215 | 248 |
| `asan-drivercheck` 2 | 1069 | 1053 | 819 | | `bombadil` | 264 | 264 | 262 |
| `crosscheck` | 668 | 412 | 1058 | | `fuzz` | 247 | 237 | 197 |
| `crosscheck-drivercheck` 1 | 617 | 594 | – | | `site` | 219 | 232 | 199 |
| `crosscheck-drivercheck` 2 | 752 | 720 | – | | `simulation` | 165 | 176 | 123 |
| `lint` | 112 | 106 | 87 | | `proto` | 34 | 28 | 31 |
| `changes` | 10 | 13 | 12 | | | | | |

Longest `go test` of one package, against its limit of 1,200 seconds:

| Run | Longest |
|---|---|
| #433 | `asan-drivercheck` 2: 947; `test-engine` 1: 832; `test-core` 821; `asan-engine` 12: 794; `asan-drivercheck` 1: 764 |
| #432 | `asan-drivercheck` 2: 934; `test-engine` 4: 836; `test-engine` 1: 751; `test-engine` 6: 741; `test-engine` 5: 735 |
| #431 | `crosscheck` 992, split since; `sql-engine` 3: 787; `asan-drivercheck` 2: 781 |

**No job is within three minutes of a limit**, neither of `go test` nor of the job (50 minutes for `test-engine` and `asan-drivercheck`, 30 for the rest). The nearest is `asan-drivercheck` 2, with 253 seconds left. It grew from 781 to 934 to 947 seconds in three runs and has passed the 900 seconds at which `docs/todo/ci.md` asks for another shard. One job varies by up to 1.7 times between runs, so the margin is thinner than it looks.

A pull request has 60 checks and the account runs 60 jobs at once, so a new shard has to come from another job. Proposed: split `asan-drivercheck` in three, and merge two short `browser-test` shards. The one limit that was reached is the nightly's, in [section 2](#the-nightly).

## 6. Scratch and disk

The disk has 262 of 926 GiB free.

- **Go's build cache, `~/Library/Caches/go-build`: 486 GB.** Its fuzz part is 83 MB. Proposed: `go clean -cache` when no builder is running. Every Go project on the machine shares it, and the next build of each starts cold.
- `.claude/worktrees/`: 484 MB, 67 to 74 MB each.
- `~/scratch/s4ql/`: 11 GB in 94 directories.

| Size | Directories in `~/scratch/s4ql/` |
|---|---|
| Over 400 MB | `fk-study` 1.8G, `schema-read` 1.3G, `correlated` 787M, `hunt` 454M, `windows-land` 415M |
| 200–400 MB | `fk-land` 319M, `sqlite-355` 308M, `refusals` 294M, `mutation-survivors` 263M, `windows-verify` 257M, `codex-engine` 254M, `cte-from` 252M, `train2` 250M, `triage-bugs` 247M, `gaps` 225M, `triage-nightly` 221M, `sqlite355` 206M, `addcolumn-verify` 203M |
| 100–200 MB | `train4` 183M, `unique-merge` 163M, `names-last` 155M, `train2b` 153M, `textfns-lean` 143M, `returning-exprs` 143M, `values-merge` 135M, `keys-merge` 133M, `join-checks-verify` 124M, `alter-drop` 118M, `review-codex-2` 117M, `names-merge-2` 116M, `joins3` 116M |
| 40–100 MB | `review-fixes` 97M, `union-merge` 95M, `correlated-land` 95M, `alter-study` 74M, `train` 72M, `snapshot-study` 67M, `current-time-merge` 67M, `on-update-cascade` 66M, `snapshots` 65M, `insubquery-ci` 64M, `case-merge` 63M, `oracle-2` 61M, `review-fixes-2` 58M, `like-merge` 54M, `names-merge` 50M, `joins3-merge` 50M, `or-merge-2` 48M |
| 5–20 MB | `left-join` 20M, `json-study` 20M, `add-column` 17M, `cte-last` 13M, `json` 10M, `review-codex` 9.6M, `countdistinct-merge` 8.2M, `negzero` 8.1M, `join-checks-review` 6.8M, `addcolumn-lean` 6.6M, `names-lean` 6.1M, `textfns-merge` 6.0M, `join-checks` 6.0M, `insert-rows-merge` 5.6M, `cte-merge-2` 5.5M, `joins3-finish` 5.3M |
| 1–5 MB | `cte-merge` 4.5M, `distinct-merge` 4.4M, `addcolumn-383` 4.1M, `join-checks-fix` 4.0M, `returning-merge` 3.2M, `inserts-oracle` 3.2M, `joins3-merge-2` 2.7M, `hunt-fixes2` 2.6M, `in-lookups` 2.4M, `hunt-log` 2.2M, `returning-merge-2` 1.0M |
| Under 1 MB | `or-merge` 984K, `addcolumn-ioreview` 808K, `review-coldopen` 768K, `addcolumn-browser` 728K, `review-expressions` 532K, `review-aggregates` 340K, `values-merge-2` 244K, `review-bodies` 220K, `review-models` 128K, `review-subqueries` 120K, `real-sums` 104K, `review-fk` 80K, `case-merge-2` 76K, `review-formats` 68K, `review-writes` 48K, `review-joins` 32K, `review-spools`, `review-driver`, and `review-core` 8K each |

Proposed: keep `train4`, `refusals`, `oracle-2`, `triage-nightly`, and `hunt` until their branches are gone, and delete the rest, about 10 GB. The studies (`fk-study`, `alter-study`, `json-study`, `snapshot-study`) should first be checked for findings that are not in `docs/research/`.
