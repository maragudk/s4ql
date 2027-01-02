# CI

## The log of a real bucket in the nightly, 2027-01-02

- **Built: the job `snapshot-log` of the workflow `Nightly`.** It runs `TestRealLog` of `internal/snapshotcheck` on the real bucket with about 3,000 commits: see [snapshots.md](snapshots.md#step-4-on-a-log-in-the-real-bucket-2027-01-02). `gh workflow run nightly.yml -f snapshotlog=true` runs it alone, and `--ref <branch>` on a branch. `-f logflags='-commits 6000 -logseed 2'` gives it another size or seed.
- **At night it runs only when something that it covers has changed,** by the rule of the planted bugs and by the same script, `planted-bugs.sh snapshot-log`. Its list is shorter: the core, the format, the store, the host, the SQLite binding, `internal/snapshotcheck`, `proto/`, `go.mod`, `.env.test` with the bucket, and the workflow with its scripts, without the tests and test data of the other packages. A change of the generator of statements alone does not start it. It also runs when its last run that passed is 14 days old, as the planted bugs do. The job `snapshot-log-passed` marks a run of the full size.
- **The size is in `long-runs.sh`,** as `snapshot-log`.
- **`s3test.DeletePrefix` sends 16 deletions at once,** since a log has thousands of objects, and a test has 5 minutes to delete them.

## Planted bugs at or under 120 finds, in both builds, 2027-01-02

The round [below](#planted-bugs-that-few-seeds-found-2027-01-02) left bugs under its goal: more than 100 of 1,000 seeds that find a planted bug by its own violation, with crashes and without. This round ran 128 bugs at 1,000 seeds without crashes: the 31 that had not been, and each that fewer than 186 seeds found with crashes. The counts with crashes are those of the last run on `main`. 95 bugs were at or under 120 in one of the two. All but `heldNotUndone` are over it now.

### Why few seeds found them

- **Most need one statement on one instance, and ran where few statements are left.** The default environment splits 80 statements between two instances, and refuses or cuts short about half. The hammer environment runs 120 on one instance, and has no crashes, so both builds give the same. 73 more bugs run there now. This changes what no seed draws, so it takes nothing from another bug.
- **Callers that start at once lost the setup of the grouped queries.** In `aggregates` the rows come in batches now, between the queries too, so that the table of `groupTrimBlob` and the groups of the sorter are there when a query reads them. This is the only change of what a profile draws that moved its counts at large.
- **The list named one order of two.** A fault of a condition in `or`, `like`, `insubquery`, and `correlated` loses the same rows whether a sort makes the order or an access delivers it. Both count as the bug's own violation now.
- **Three bugs show in a second statement** (`copySelf`, `returnProposed`, `chainOnMatches`), which a regular expression names.

Each new symptom comes from a replayed seed, named in `simulation_test.go`, that finds nothing without the bug.

### Finds before and after

Finds by the own violation in 1,000 seeds, and in parentheses the fewest in any 100 in a row, where it was measured.

| Bug | Profile | Before | Before, no crash | After | After, no crash | What changed |
| --- | --- | --- | --- | --- | --- | --- |
| `nameValuePosition` | `aggregates` | 139 | 50 (2) | 208 (12) | 208 (12) | hammer |
| `nameTableColumns` | `joins` | 82 | 52 (1) | 159 (6) | 159 (6) | hammer |
| `inDuplicates` | `insubquery` | 77 | 55 (3) | 211 (12) | 159 (6) | own: a second order |
| `bodyConditionInGroup` | `cte` | 89 | 56 (2) | 222 (13) | 222 (13) | hammer |
| `groupTrimBlob` | `aggregates` | 58 | 58 | 225 (9) | 225 (9) | the batches |
| `pinPart` | `limittext` | 100 | 58 (0) | 216 (14) | 216 (14) | hammer |
| `nestedNameOutward` | `nested` | 116 | 59 (0) | 314 (23) | 314 (23) | hammer |
| `nameOrderColumn` | `aggregates` | 160 | 60 (0) | 219 (10) | 219 (10) | hammer |
| `inEmptyNull` | `insubquery` | 61 | 61 | 207 (12) | 207 (12) | own: a second order |
| `bodyConditionLast` | `cte` | 73 | 62 (1) | 141 (7) | 141 (7) | hammer |
| `groupRepeatedOnce` | `crossed` | 109 | 62 (1) | 180 (13) | 180 (13) | hammer |
| `inLimitDropped` | `insubquery` | 63 | 63 | 221 (15) | 221 (15) | own: a second order |
| `likePrefix` | `like` | 82 | 65 (3) | 201 (13) | 147 (7) | own: a second order |
| `pointsDescending` | `inlookup` | 97 | 67 (3) | 251 (15) | 251 (15) | hammer |
| `hexNull` | `returningexprs` | 99 | 69 (2) | 167 (8) | 167 (8) | hammer |
| `likeEscapeIgnored` | `like` | 114 | 69 (1) | 282 (19) | 193 (13) | own: a second order |
| `keepTooBig` | `crossed` | 102 | 70 (2) | 184 (12) | 184 (12) | hammer |
| `lateralNullExists` | `correlated` | 115 | 71 (4) | 275 (17) | 190 (12) | own: a second order |
| `likeNumber` | `like` | 118 | 71 (3) | 197 (12) | 197 (12) | hammer |
| `heldNotUndone` | `foreignkeys` | 102 | 72 (3) | 102 | 72 (3) | none |
| `tooLongIsFalse` | `crossed` | 99 | 72 (2) | 225 (12) | 225 (12) | hammer |
| `cursorKeepsMatch` | `joins` | 142 | 73 (3) | 333 (27) | 333 (27) | hammer |
| `sequenceSideNull` | `roworder` | 119 | 73 (0) | 243 (15) | 243 (15) | hammer |
| `inKept` | `insubquery` | 74 | 74 | 421 (36) | 421 (36) | own: a second order |
| `orderFirstNamed` | `uniqueorder` | 92 | 75 (2) | 181 (8) | 181 (8) | hammer |
| `foreignTakenFails` | `foreignkeys` | 113 | 76 (1) | 197 (11) | 197 (11) | hammer |
| `inNullForgotten` | `insubquery` | 107 | 76 (2) | 258 (17) | 203 (10) | own: a second order |
| `bodyStarts` | `cte` | 125 | 78 (3) | 265 (16) | 265 (16) | hammer |
| `orderPlainIndex` | `uniqueorder` | 121 | 79 (1) | 195 (10) | 195 (10) | hammer |
| `insertTargetFirst` | `inserterrors` | 103 | 80 (4) | 169 (9) | 169 (9) | hammer |
| `dropDefaultLost` | `alterdrop` | 105 | 81 (3) | 193 (7) | 193 (7) | hammer |
| `pinIsNull` | `limittext` | 105 | 81 (3) | 222 (10) | 222 (10) | hammer |
| `ruleMisplaced` | `access` | 111 | 81 (2) | 247 (18) | 247 (18) | hammer |
| `orderPartitionLeft` | `uniqueorder` | 140 | 83 (2) | 268 (19) | 268 (19) | hammer |
| `bodyListByName` | `cte` | 113 | 84 (3) | 236 (12) | 236 (12) | hammer |
| `likeFoldsAll` | `like` | 85 | 85 | 189 (14) | 189 (14) | own: a second order |
| `limitZeroHeld` | `crossed` | 119 | 85 (4) | 212 (15) | 212 (15) | hammer |
| `tiedStandIn` | `limittext` | 145 | 85 (4) | 337 (27) | 337 (27) | hammer |
| `joinFalseEmpties` | `joins` | 162 | 86 (3) | 292 (18) | 292 (18) | hammer |
| `nameStarLast` | `joins` | 116 | 86 (2) | 236 (13) | 236 (13) | hammer |
| `bodyWindowMerged` | `windows` | 105 | 88 (2) | 218 (15) | 218 (15) | hammer |
| `inNullFound` | `insubquery` | 91 | 88 (5) | 449 (36) | 352 (28) | own: a second order |
| `jsonComma` | `json` | 119 | 89 (1) | 161 (8) | 161 (8) | hammer |
| `orderDistinctAny` | `uniqueorder` | 136 | 89 (1) | 274 (16) | 274 (16) | hammer |
| `pinLeftOn` | `limittext` | 136 | 89 (4) | 287 (15) | 287 (15) | hammer |
| `sequenceCompared` | `roworder` | 110 | 89 (4) | 222 (13) | 222 (13) | hammer |
| `insertReturningFirst` | `inserterrors` | 113 | 90 (2) | 183 (9) | 183 (9) | hammer |
| `pointsWrongColumn` | `inlookup` | 166 | 90 (3) | 470 (41) | 470 (41) | hammer |
| `carriedTermsLost` | `bodyanswers` | 119 | 92 (1) | 203 (8) | 203 (8) | hammer |
| `meetsArms` | `insertorder` | 125 | 93 (4) | 257 (19) | 257 (19) | hammer |
| `orderFirstTable` | `uniqueorder` | 127 | 94 (5) | 276 (19) | 276 (19) | hammer |
| `pinPaired` | `limittext` | 147 | 94 (3) | 305 (22) | 305 (22) | hammer |
| `bodyConditionBeforeLimit` | `cte` | 147 | 95 (4) | 292 (22) | 292 (22) | hammer |
| `updateTwice` | `fkupdate` | 124 | 95 (3) | 191 (12) | 191 (12) | hammer |
| `carriedGroupWritten` | `bodyanswers` | 146 | 96 (3) | 270 (18) | 270 (18) | hammer |
| `distinctKeyDropsJoin` | `distinct` | 151 | 96 (4) | 293 (17) | 293 (17) | hammer |
| `pinNullable` | `limittext` | 151 | 96 (3) | 297 (17) | 297 (17) | hammer |
| `jsonTrueAny` | `json` | 118 | 97 (2) | 186 (10) | 186 (10) | hammer |
| `chainOnMatches` | `joins3` | 98 | 98 | 142 (5) | 142 (5) | own: a second statement |
| `returnProposed` | `upserts` | 98 | 98 | 114 (7) | 114 (7) | own: a second statement |
| `likeCase` | `like` | 165 | 99 (5) | not run | 323 (24) | own: a second order |
| `negativeUpdated` | `roworder` | 163 | 99 (3) | 305 (22) | 305 (22) | hammer |
| `castHex` | `textfns` | 126 | 100 (5) | 168 (6) | 168 (6) | hammer |
| `returnedByIndex` | `returning` | 152 | 100 (3) | 206 (10) | 206 (10) | hammer |
| `jsonFirstName` | `json` | 128 | 101 (4) | 203 (10) | 203 (10) | hammer |
| `windowBodyScanned` | `crossed` | 120 | 101 (4) | 259 (18) | 259 (18) | hammer |
| `copySelf` | `arithmetic` | 103 | 103 | 183 (8) | 183 (8) | own: a second statement |
| `returnedBeside` | `inserts` | 115 | 104 (3) | 162 (7) | 162 (7) | hammer |
| `likePercentOne` | `like` | 164 | 105 (4) | not run | 305 (18) | own: a second order |
| `schemaBoundOpen` | `schema` | 125 | 105 (4) | 225 (14) | 225 (14) | hammer |
| `dropIndexStale` | `alterdrop` | 135 | 106 (6) | 135 | 106 (6) | none |
| `joinedNullsMatch` | `bodyjoins` | 148 | 107 (0) | 272 (19) | 272 (19) | hammer |
| `uniqueOrderTotal` | `unique` | 152 | 107 (4) | 314 (22) | 314 (22) | hammer |
| `updateCollides` | `fkupdate` | 139 | 107 (4) | 200 (13) | 200 (13) | hammer |
| `orderPartShown` | `uniqueorder` | 137 | 108 (4) | 252 (15) | 252 (15) | hammer |
| `unionAllLast` | `crossed` | 138 | 109 (3) | 266 (20) | 266 (20) | hammer |
| `nestedNotGoesOn` | `nested` | 181 | 110 (6) | 420 (32) | 420 (32) | hammer |
| `schemaRolledBack` | `schema` | 110 | 112 (4) | 198 (10) | 198 (10) | hammer |
| `inFirstColumn` | `insubquery` | 132 | 111 (6) | 270 (18) | 270 (18) | hammer |
| `keyNullTaken` | `keys` | 173 | 112 (4) | 324 (17) | 324 (17) | hammer |
| `callsTaken` | `crossed` | 162 | 114 (5) | 348 (25) | 348 (25) | hammer |
| `nameFromZero` | `joins` | 175 | 114 (3) | 380 (29) | 380 (29) | hammer |
| `keyPartKept` | `keys` | 163 | 115 (5) | 274 (15) | 274 (15) | hammer |
| `orNullEnds` | `or` | 182 | 115 (2) | not run | 359 (27) | own: a second order |
| `spoolSeparateSorter` | `aggregates` | 115 | 115 | 184 (10) | 184 (10) | the batches |
| `negativeDefault` | `valuesexprs` | 117 | 116 (1) | 117 | 116 (1) | none |
| `pointsTrusted` | `inlookup` | 172 | 116 (5) | 536 (42) | 536 (42) | hammer |
| `lateralOutward` | `correlated` | 169 | 118 (7) | not run | 232 (14) | own: a second order |
| `pointsNull` | `inlookup` | 169 | 118 (7) | 530 (40) | 530 (40) | hammer |
| `groupErrorFirst` | `aggregates` | 119 | 119 | 155 (6) | 155 (6) | the batches |
| `updateOneLevel` | `fkupdate` | 126 | 119 (7) | 166 (10) | 166 (10) | hammer |
| `bodyRandomWritten` | `bodyanswers` | 152 | 120 (4) | 286 (18) | 286 (18) | hammer |
| `joinedTwoStates` | `bodyjoins` | 158 | 120 (6) | 310 (25) | 310 (25) | hammer |
| `replaceEmpty` | `textfns` | 163 | 120 (4) | 275 (16) | 275 (16) | hammer |
| `returnedByNewKey` | `ordered` | 138 | 120 (5) | 272 (21) | 272 (21) | hammer |

Every planted bug of `aggregates`, the one profile whose draws changed at large, ran again at 1,000 seeds. One fell, `zeroSignLost`, from 253 to 195. Eight of its bugs run in the default environment, and ran at 250 seeds without crashes, where the rarest, `nameGroupRange`, was found by 38.

`dropIndexStale` (135, and 106 without crashes) and `negativeDefault` (117 and 116) stay in the default environment: in hammer the first fell to 90, and the second gave 120.

The bugs of `internal/engine` and `internal/core` with tests of their own were measured too, at 1,000 seeds, in tests that have no crashes. The least of each is over 100: `resolvedIndexKept` 156, `numberEarly` 246, `heldShape` 984, `positionTrusted` 998, `versionKept` 757, `errorKept` 559, `aliasSorted` 584, `resolvedLent` 632, `joinLookupKept` 712, and `heldValues` 1,000. Only `TestEngine_keptState_plantedBugs` finds `resolvedIndexKept` in 69.

### Three seeds that failed without a bug

Both faults were in the checks, and both on `main` already. The engine does what [the roadmap](../roadmap.md) says.

- **9498 and 31354 of `conditional`, in hammer:** groups sorted by an aggregate whose argument fails. `GroupPlan.spool` knows no such error. The generator avoids the form, but the order that `orders` adds to an open select brought it back. It no longer does.
- **4611687117939034983 of `access`, in hammer:** a join with groups by a text. SQLite gave a group before the error of a later row, where the engine reads every pair first. The query for SQLite sorts the groups now.

### What is left

- **`heldNotUndone` is at 102, and 72 without crashes.** The first generation of every seed of a profile has the same size of memory for the rows that a transaction touched: `coretest.SpoolMemoryOf` takes the seed modulo four, and the seeds of a profile are a multiple of four apart. So in hammer a profile keeps these rows in memory in every seed or in none. Drawing from `seed/stmttest.Slots + generation` would give each profile all sizes. It changes every profile, and needs `premerge` with `profiles=all`.
- **`existsComputesList` is at 120 in both builds,** and no change was made for it.
- **398 bugs were not run without crashes.** With crashes, 186 seeds or more find each. Of the 128, all but two (`nameValuePosition` and `nameOrderColumn`) kept more than half of their count, so a bug next to 186 can be at 100.
- **The fewest in any 100 with crashes was not measured on `main`** for the bugs of the default environment.
- **No list is known to be complete.** Violations that no list had came up in five bugs of `aggregates` at 1,000 seeds: `countOutsideTx`, `aggSubqueryNullZero`, `groupNull`, `groupScalarOutside`, and `groupRankReverse`. The seeds stand in the lists.
- **The premerge has about 19 more clean runs,** one for each profile that hammer now has a bug of.

## Planted bugs that few seeds found, 2027-01-02

51 planted bugs were found by fewer than one in ten of 1,000 seeds by their own violation. Each now has a draw that shows its fault more often, or names the symptom that the fault mostly gives. The goal is more than 100 of 1,000 seeds, with and without crashes.

### Measured in full

Every bug of these profiles was run at 1,000 seeds in both builds, and the clean runs find nothing. In `schema`, `arithmetic`, `bodyjoins`, `correlated`, and `alterrename` no draw changed, so only the bug in the table was run. "Fewest" is the least in any 100 seeds in a row, with crashes and without.

| Bug | Profile | Before | After | No crash | Fewest | Why few seeds found it | What changed |
| --- | --- | --- | --- | --- | --- | --- | --- |
| `returnedByIndex` | `returning` | 73 | 152 | 100 | 8, 3 | Few deletes show several whole rows | More `returning *`, ranges by key, and deletes of every row |
| `subqueryBlobEmpty` | `ordered` | 98 | 262 | 190 | 17, 9 | Few blobs of one byte beside a subquery | A form with both |
| `orderDistinctAny` | `uniqueorder` | 98 | 136 | 89 | 7, 1 | Few DISTINCTs over a join | More of them, and more windows |
| `spoolHeldBits` | `forward` | 87 | 381 | 309 | 28, 23 | The two zeros rarely meet in a union | A union of both under a LIMIT |
| `dropIndexStale` | `alterdrop` | 83 | 135 | 106 | 5, 6 | The dropped column seldom stands before one of an index | Two drops around a new index, and a column added again |
| `dropKept` | `alterdrop` | 87 | 183 | 128 | 10, 7 | The model named the log, where a select shows it more often | The same draw. Own: a select with the old values |
| `dropsReversed` | `alterdrop` | 92 | 265 | 194 | 17, 13 | Few statements drop two columns | The same draw |
| `uniqueKeyOrder` | `unique` | 90 | 162 | 122 | 9, 6 | Few updates move several unique values | More updates of a chain |
| `schemaOutside` | `schema` | 97 | 346 | 308 | 24, 22 | The model named a rarer order | Own: the delivered order |
| `copyAcross` | `arithmetic` | 78 | 177 | 177 | 10, 10 | The model named the storage core | Own: the refusal by the rules of the types |
| `joinedLimitLate` | `bodyjoins` | 83 | 279 | 189 | 21, 10 | The rows of the join often hide it | Own: the count of held rows |
| `lateralNullMatches` | `correlated` | 81 | 244 | 177 | 13, 5 | The model named rows too many | Own: another value in the list |
| `renamedEntryKept` | `alterrename` | 74 | 410 | 342 | 31, 23 | The model named changed tables alone | Own: a table that the transaction created |
| `keyFirstFinds` | `keys` | 71 | 229 | 136 | 14, 6 | Few rows share the first column and are looked up by all | A join of a table with itself by its key |
| `uniqueFirst` | `computed` | 67 | 162 | 162 | 10, 10 | Few inserts give NULL or a default beside a key that exists | Inserts that meet a row with computed defaults |
| `excludedNoDefault` | `computed` | 50 | 129 | 129 | 4, 4 | The same | The same |
| `valuesDefaultForNull` | `valuesexprs` | 67 | 433 | 424 | 34, 28 | An expression rarely gives NULL for a column with a default | Inserts of such expressions |
| `sequenceRedrawn` | `roworder` | 72 | 766 | 634 | 65, 52 | A `randomblob` seldom decides among rows that tie | Rows that tie, with one in the list |
| `selectedByName` | `insertselect` | 99 | 239 | 179 | 18, 11 | The model named rows, where a constraint breaks first | Own: the error of the insert |
| `selectedPartial` | `insertselect` | 98 | 526 | 436 | 44, 29 | The select seldom fails at a later row | Selects that divide by zero at one |

`arithmetic` and `computed` run in environments without crashes, so both builds give the same. `uniqueorder` and `alterdrop` ran on the tree with #486, the others just before it was merged.

**Some bugs fell,** since a new draw takes calls from the others: `orderFirstNamed` from 101 to 92, `orderFirstTable` from 195 to 127, `orderAnyTable` from 314 to 246, and `dropDefaultLost` from 143 to 105. What the code before gave without crashes was not measured.

**Still at or under 100 in one of the builds:** `sequenceSideNull` 119 and 73 without crashes, `orderFirstNamed` 92 and 75 without crashes, `orderPlainIndex` 121 and 79 without crashes, `dropDefaultLost` 105 and 81 without crashes, `orderPartitionLeft` 140 and 83 without crashes, `sequenceCompared` 110 and 89 without crashes, `orderDistinctAny` 136 and 89 without crashes, `orderFirstTable` 127 and 94 without crashes, `negativeUpdated` 163 and 99 without crashes, `returnedByIndex` 152 and 100 without crashes. [The next round](#planted-bugs-at-or-under-120-finds-in-both-builds-2027-01-02) raised each of them.

### Measured with crashes alone

The draws of these 14 profiles have changed too. The workflow `premerge` ran every bug of them at 1,000 seeds with crashes on 615fe4bc5, and every clean run found nothing. **Without crashes they were not run.** A bug marked * runs in an environment that has no crashes, so its number holds for both builds.

| Bug | Profile | Before | After | What the generator draws more of |
| --- | --- | --- | --- | --- |
| `existsReadsOn` * | `selectlist` | 56 | 220 | Selects that divide by zero at one row, in `tieSequence` |
| `keyFailsLate` * | `selectlist` | 78 | 185 | Selects that divide by zero at one row, in `tieSequence` |
| `listBeforeLimit` * | `selectlist` | 80 | 174 | Selects that divide by zero at one row, in `tieSequence` |
| `pointsOneRow` | `inlookup` | 58 | 394 | Lookups of several keys in a sorted order |
| `sequenceLeftFree` | `joins3` | 60 | 224 | Three forms of a join of three tables |
| `chainLaterOnFirst` | `joins3` | 89 | 228 | Three forms of a join of three tables |
| `chainMiddleBackward` | `joins3` | 83 | 270 | Three forms of a join of three tables |
| `chainOrderCrossed` * | `joins3` | 89 | 311 | Three forms of a join of three tables |
| `likeByte` * | `like` | 63 | 633 | Patterns of one character of two bytes, and own: the rows too many of a NOT LIKE |
| `likeNullFalse` * | `like` | 87 | 668 | Patterns of one character of two bytes, and own: the rows too many of a NOT LIKE |
| `meetsUnmoved` | `insertorder` | 63 | 240 | Inserts whose rows come in another order than their keys |
| `paramOuterCollides` | `params` | 63 | 278 | A parameter after the subquery that has one |
| `returningWholeReal` | `returningexprs` | 85 | 351 | Negative zeros in an upsert, and own: a statement that runs and is to be refused |
| `negativeUpserted` | `returningexprs` | 71 | 354 | Negative zeros in an upsert, and own: a statement that runs and is to be refused |
| `bodyLimitLate` | `cte` | 91 | 443 | A condition over a limited body, and a body of one row that fails |
| `cursorBodyErrorLost` | `cte` | 74 | 608 | A condition over a limited body, and a body of one row that fails |
| `orErrorLost` | `or` | 78 | 549 | A side of an OR that fails, or that only the inner side takes |
| `orOuterLoop` | `or` | 94 | 441 | A side of an OR that fails, or that only the inner side takes |
| `pinInOr` | `limittext` | 80 | 522 | More left joins with a pin in WHERE, and own: the tie under the LIMIT |
| `pinLeftOn` | `limittext` | 99 | 136 | More left joins with a pin in WHERE, and own: the tie under the LIMIT |
| `joinOuterDirection` | `joins` | 87 | 293 | Joins read in two directions |
| `cursorInnerLate` | `joins` | 90 | 321 | Joins read in two directions |
| `jsonWide` | `json` | 88 | 648 | Casts of numbers past 64 bits |
| `spoolSeparateSorter` * | `aggregates` | 65 | 115 | A `min` over NULLs, a shorter text that is the greatest, and more draws for the sorter |
| `groupKeyLate` * | `aggregates` | 95 | 150 | A `min` over NULLs, a shorter text that is the greatest, and more draws for the sorter |
| `minTakesNull` * | `aggregates` | 84 | 274 | A `min` over NULLs, a shorter text that is the greatest, and more draws for the sorter |
| `maxByLength` * | `aggregates` | 66 | 124 | A `min` over NULLs, a shorter text that is the greatest, and more draws for the sorter |
| `distinctShowsLast` | `crossed` | 84 | 153 | Joins of two bodies with calls in the list |
| `callsTaken` | `crossed` | 80 | 162 | Joins of two bodies with calls in the list |
| `bodyTurned` | `crossed` | 93 | 197 | Joins of two bodies with calls in the list |
| `carriedItemsLost` | `crossed` | 65 | 296 | Joins of two bodies with calls in the list |

**Other bugs of these profiles that are now at or under 100,** since the new draws take calls from them: `groupTrimBlob` from 121 to 58, `bodyConditionLast` from 107 to 73, `likePrefix` from 115 to 82, `nameTableColumns` from 161 to 82, `likeFoldsAll` from 126 to 85, `bodyConditionInGroup` from 112 to 89, `pointsDescending` from 108 to 97, `chainOnMatches` from 125 to 98, `hexNull` from 105 to 99, `tooLongIsFalse` from 118 to 99, `pinPart` from 109 to 100. [The next round](#planted-bugs-at-or-under-120-finds-in-both-builds-2027-01-02) raised each of them.

`premerge` also found twelve seeds that showed a planted fault by a violation that its list did not have. The seeds stand in the lists of `simulation_test.go`:

- **The rows of an aggregate under `order by random()`** (17523, 19539, and 24595 of `countArgCountsNull`, 14643 of `groupDropLast`, 13971 of `groupFoldText`).
- **A group too few in a scalar subquery,** so that its second row, which the rules refuse, is missing (18483 of `groupTrimBlob`).
- **A change of another row, which counts as many changes** (30168 of `orServes`): the `max(k)` of its subquery is 2 and not 4.
- **Another argument:** an update that finds one row of two (4611686018427391630 of `paramRepeated`), and a row that an insert gives back (4611686018427393838 of `paramFolded`).
- **A DISTINCT that ends early,** as its order passes for delivered (4611686018427393653 and 4611686018427409237 of `pointsPin`).
- **A read where the null of a constant document lets no row pass** (4611686018427406513 of `jsonNullText`).

### What the round found besides

- **In `uniqueorder` the windows, the DISTINCTs, and the joins compete for the same calls,** and a weight that lifts one sinks another.
- **Fixed in the checks:** `run.runWrite` judged an update by the columns of an earlier statement, so that the rules chose another index than the engine. Seed 4611686018427391557 of `unique` showed it without a planted bug.
- **No fault in the engine was found.**
- **Pinned examples keep the kinds that the new draws moved** below three or below their floor. No floor is lower.

## Forms that the generated checks reach too rarely, 2027-01-01

The branch of the join cursors reported that only 224 generated queries have a `union all`, and that 25 of 1,000 seeds find `cursorArmTwice` by its own violation. We counted every form at CI's size, and drew the rare ones more often where a planted bug showed that they were too rare.

- **`union all` itself is not rare:** about 15,000 statements with one run. What is rare is one whose rows a cursor takes straight from the arms, 40 statements in all. s4ql refuses a select of several rows without a total order, and an ORDER BY sorts the rows of the compound first. Only where all rows show the same is no order needed.
- **Ten planted bugs are found more often,** by weights inside seven profiles. No sample is larger. Each number is of 1,000 seeds.

| Bug | Before | After | What the generator draws more of |
| --- | --- | --- | --- |
| `cursorArmTwice` | 55, 25 own | 371, 212 own | One in five of the selects over a compound shows the same in every row, constants or a column that its WHERE pins. It needs no ORDER BY, so its rows come straight from the arms of a `union all`. With an order, a sort reads them first. |
| `subqueriesReversed` | 47, 37 own | 186, 175 own | Four in five of the statements of `ties` with two subqueries that fail put the WHERE that divides by zero where the check judges its error. |
| `sequenceSideNull` | 66, 42 own | 212, 144 own | An OR in `roworder` has a side `is null` more often. |
| `schemaBoundOpen` | 91, 22 own | 208, 125 own | Half of the reads of `sqlite_master` in the order of the names have a name as their bound alone. |
| `lateralOutward` | 128, 34 own | 569, 169 own | One subquery in four called `q` names its own columns without the table. The own violation is now the select with other rows, which shows it most often. The event, which was it before, shows in 24. |
| `orderFirstNamed` | 31, 31 own | 101, 101 own | More windows and bodies over joins in an order with a unique set of each table. |
| `differenceUnsigned` | 21, 21 own | 240, 240 own | A DISTINCT of a zero over a body with a difference. |
| `limitZeroHeld` | 41, 41 own | 155, 155 own | The first of the zeros that tie, under a LIMIT, over a body. |
| `limitZeroFirst` | 94, 94 own | 282, 282 own | The same. |
| `keepTooBig` | 41, 40 own | 110, 107 own | An update that fails with a text too long only after it has changed two rows. |

- **No bug of the seven profiles is under one seed in twenty by its own violation.** We ran all 95. The lowest is `existsReadsOn` with 56. Where a rate in [the results](../../internal/engine/README.md#results) fell much, such as `schemaOutside` from 281 to 97, the own violation had another text when we measured it before: with that of today, the code before this change gives 106.
- **`wider`, the larger limits of seeds for single bugs, had one bug left,** and went with [the round of 2027-01-02](#planted-bugs-that-few-seeds-found-2027-01-02). `orderFirstNamed`, `subqueriesReversed`, `differenceUnsigned`, and `schemaBoundOpen` run on the ordinary 100 seeds.
- **What it costs:** the three tests of the seven profiles took 308 s of CPU before and 315 after on the Mac Mini, the least of two to five runs of each, and `crossed` alone 36.6 and 39.2. Their planted bugs took 184 and 191. The files of costs are not measured again: that takes runs of CI.
- **Pinned examples keep 27 rare kinds** that the new draws moved below three or below their floor: 23 seeds for 21 kinds in the engine, and 8 seeds for 6 in the driver check. No floor is lower. `or: side with NOT IN` is in `shared.kinds`, since `roworder` reaches it too.
- **Fixed in the checks: the model of merged bodies read a name of a joined body in the body of the first item,** and gave the columns of a CTE with a list of names the types of the first columns of its table. Seed 4611686018436988626 of hammer, whose ORDER BY holds integers alone, was refused by the rules and not by the engine, for the first of the two.
- **No fault in the engine was found.**

### What is still rare

Forms that fewer than 500 statements run, and the planted bugs that fewer than one seed in ten finds by its own violation. We left them: each profile whose draws change costs its recount and a run of all of its bugs, and the operators of these forms run in thousands of other statements.

- **A `union all` in an insert** (9 without an ORDER BY, 83 with one and a LIMIT, 221 with one), with an arm of a window function (116), or of four arms (425). So for a `union`: in an insert 6, 25, and 383, with an arm of a window function 340, of four arms 292. A `union` beside a `union all` is rare everywhere but in an arm.
- **Other places of a `union all`:** read straight from the arms (324, and 40 before), and with an ORDER BY and a LIMIT in a CTE (315) or a subquery in FROM (455).
- **Over a compound:** `count(*) over ()` (178).
- **Joins** of five items (175), with three bodies (478), and with a compound on the right of a left join (254).
- **Bodies:** an aggregate under an aggregate (44), DISTINCT (94), GROUP BY (172), or a plain select (431), a window under a window (30), DISTINCT (211), or GROUP BY (352), DISTINCT under DISTINCT (368) or a window (461), and GROUP BY under a window (450).
- **Window functions** in an insert (68 and 74), in an arm (456), and in a CTE or a subquery in FROM with a LIMIT (12 and 25).
- **Inserts of a select** with DISTINCT (38 to 148), GROUP BY (89 to 382), or an aggregate (176).
- **A statement whose rows come from `heldLookup`** (22). Most of its work is inside a join, where it reads a held body for each outer row.
- **No planted bug is aimed at** a window under a window, an arm with a window function, or a `union` beside a `union all` in an insert. Bugs of the operators run on them.
- **Planted bugs that few seeds find:** see [the section on them](#planted-bugs-that-few-seeds-found-2027-01-02), which raised the 51 that were listed here.

### What the statements of CI reach

`TestDifferential` and `TestConn_differential` at CI's size, pinned seeds included. A statement counts once in each sequence. "Generated" is how many texts have the form, and "ran" how many the engine ran: the others fail before they read, or are refused. "By cursor" and "by loop" are those whose rows a cursor or a loop read: the instance without cursors runs two statements in three. "Before" is `main` at c3549db34. The simulation is not counted.

| `union all` | Ran, before | Generated | Ran | By cursor | By loop | Profiles that ran most |
| --- | --- | --- | --- | --- | --- | --- |
| **read straight from the arms** | 40 | – | 324 | 324 | 221 | `union` 324 |
| every `union all` | 14,883 | 20,365 | 15,016 | 14,078 | 9,345 | `unionorder` 5391, `union` 4769, `bodychains` 1924 |
| the statement, with ORDER BY | 2,571 | 3,294 | 2,577 | 2,541 | 1,694 | `union` 1224, `unionorder` 645, `bodychains` 150 |
| the statement, with ORDER BY and LIMIT | 904 | 1,084 | 913 | 908 | 634 | `union` 743, `forward` 104, `roworder` 30 |
| a CTE, with ORDER BY and LIMIT | 310 | 368 | 315 | 312 | 232 | `union` 249, `bodychains` 66 |
| a CTE, without an ORDER BY | 3,545 | 4,426 | 3,577 | 3,412 | 2,205 | `unionorder` 1854, `union` 969, `bodychains` 320 |
| a subquery in FROM, with ORDER BY and LIMIT | 450 | 559 | 455 | 440 | 305 | `union` 233, `bodychains` 222 |
| a subquery in FROM, without an ORDER BY | 7,714 | 10,014 | 7,799 | 7,267 | 4,825 | `unionorder` 3488, `union` 1580, `bodychains` 1230 |
| an insert, with ORDER BY | 221 | 594 | 221 | 74 | 32 | `insertorder` 112, `insertselect` 89, `bodychains` 20 |
| an insert, with ORDER BY and LIMIT | 83 | 143 | 83 | 41 | 23 | `insertselect` 83 |
| an insert, without an ORDER BY | 9 | 116 | 9 | 0 | 0 | `insertselect` 9 |
| of 2 arms | 11,808 | 16,348 | 11,929 | 11,086 | 7,360 | `unionorder` 3979, `union` 3433, `bodychains` 1757 |
| of 3 arms | 3,273 | 4,176 | 3,284 | 3,177 | 2,089 | `unionorder` 1838, `union` 1057, `bodychains` 203 |
| of 4 arms | 422 | 564 | 425 | 422 | 294 | `union` 425 |
| with an arm of a join | 2,271 | 2,879 | 2,301 | 2,221 | 1,473 | `union` 1087, `unionorder` 1021, `forward` 74 |
| with an arm over a body | 3,227 | 4,309 | 3,248 | 2,736 | 1,852 | `union` 1479, `bodychains` 1340, `unionorder` 151 |
| with an arm without a table | 4,829 | 6,328 | 4,838 | 4,185 | 2,731 | `unionorder` 2643, `bodychains` 1315, `union` 627 |
| with an arm with DISTINCT | 1,045 | 1,318 | 1,055 | 1,048 | 734 | `union` 886, `forward` 169 |
| with an arm with GROUP BY | 2,707 | 3,348 | 2,715 | 2,672 | 1,783 | `unionorder` 1266, `union` 1125, `bodychains` 247 |
| with an arm with an aggregate alone | 567 | 833 | 566 | 541 | 373 | `union` 546, `bodychains` 20 |
| with an arm with a window function | 116 | 120 | 116 | 114 | 79 | `bodychains` 116 |
| with an arm that is a compound | 3,714 | 4,670 | 3,727 | 3,607 | 2,296 | `unionorder` 3370, `union` 160, `bodychains` 86 |

| `union`, and what reads a compound | Ran, before | Generated | Ran | By cursor | By loop | Profiles that ran most |
| --- | --- | --- | --- | --- | --- | --- |
| every `union` | 10,187 | 14,035 | 10,216 | 9,729 | 6,563 | `union` 3184, `unionorder` 2280, `forward` 2072 |
| `union` beside `union all` | 1,587 | 1,974 | 1,591 | 1,545 | 1,025 | `unionorder` 1139, `union` 230, `bodychains` 111 |
| either, under a plain select | 5,005 | 7,128 | 5,357 | 4,827 | 3,285 | `union` 3165, `unionorder` 828, `bodychains` 695 |
| either, under DISTINCT | 1,150 | 1,343 | 1,107 | 1,088 | 736 | `unionorder` 466, `union` 357, `forward` 204 |
| either, under GROUP BY | 3,146 | 3,521 | 2,963 | 2,889 | 1,960 | `unionorder` 927, `union` 815, `forward` 581 |
| either, under an aggregate | 3,580 | 4,023 | 3,494 | 3,432 | 2,261 | `unionorder` 1574, `bodychains` 615, `union` 541 |
| either, under a window function | 702 | 903 | 703 | 693 | 473 | `forward` 408, `unionorder` 102, `roworder` 94 |
| either, under a join | 3,560 | 4,546 | 3,641 | 3,537 | 2,335 | `unionorder` 2021, `bodyjoins` 640, `bodychains` 566 |
| either, as the right side of a left join | 234 | 320 | 254 | 251 | 163 | `bodyjoins` 194, `crossed` 60 |

| Joins | Ran, before | Generated | Ran | By cursor | By loop | Profiles that ran most |
| --- | --- | --- | --- | --- | --- | --- |
| inner | 20,317 | 29,416 | 20,357 | 19,759 | 13,956 | `bodyjoins` 3530, `unionorder` 2021, `joins` 1769 |
| left | 17,385 | 25,248 | 17,663 | 17,304 | 12,340 | `bodyjoins` 2320, `joins` 2097, `bodychains` 1075 |
| left and inner | 3,879 | 5,818 | 3,896 | 3,865 | 2,691 | `joins3` 1279, `bodyjoins` 1152, `union` 596 |
| of 2 items | 34,188 | 49,183 | 34,493 | 33,573 | 23,836 | `bodyjoins` 4883, `joins` 3866, `unionorder` 2021 |
| of 3 items | 5,910 | 8,613 | 5,920 | 5,865 | 4,113 | `joins3` 1630, `bodyjoins` 1413, `union` 894 |
| of 4 items | 1,015 | 1,677 | 1,015 | 1,012 | 709 | `bodyjoins` 634, `joins3` 381 |
| of 5 items | 175 | 362 | 175 | 174 | 123 | `joins3` 175 |
| with 1 bodies | 9,022 | 11,921 | 9,093 | 8,910 | 6,067 | `bodyjoins` 4356, `unionorder` 2021, `bodychains` 1902 |
| with 2 bodies | 2,608 | 3,668 | 2,743 | 2,705 | 1,861 | `bodyjoins` 2139, `crossed` 572, `cte` 29 |
| with 3 bodies | 478 | 606 | 478 | 476 | 342 | `bodyjoins` 473, `cte` 5 |
| under DISTINCT | 2,203 | 2,967 | 2,203 | 2,116 | 1,496 | `distinct` 770, `nested` 247, `bodyjoins` 225 |
| under GROUP BY | 6,233 | 8,734 | 6,225 | 6,105 | 4,303 | `bodychains` 1239, `joins` 956, `bodyjoins` 736 |
| under aggregate | 3,094 | 3,875 | 3,092 | 3,054 | 2,205 | `forward` 485, `bodyjoins` 422, `orderedsums` 366 |
| under window | 1,502 | 2,574 | 1,745 | 1,699 | 1,125 | `crossed` 819, `windows` 549, `bodyjoins` 194 |

| Bodies, by what they hold and what reads them | Ran, before | Generated | Ran | By cursor | By loop | Profiles that ran most |
| --- | --- | --- | --- | --- | --- | --- |
| DISTINCT under DISTINCT | 369 | 446 | 368 | 354 | 257 | `forward` 145, `cte` 108, `bodychains` 46 |
| DISTINCT under GROUP BY | 1,153 | 1,396 | 1,153 | 1,121 | 762 | `forward` 511, `cte` 248, `bodychains` 197 |
| DISTINCT under aggregate | 1,154 | 1,303 | 1,153 | 1,133 | 781 | `forward` 458, `bodychains` 308, `insertorder` 115 |
| DISTINCT under join | 745 | 964 | 745 | 739 | 529 | `bodyjoins` 725, `bodychains` 19, `cte` 1 |
| DISTINCT under plain | 1,971 | 2,474 | 1,995 | 1,908 | 1,308 | `forward` 650, `cte` 537, `bodychains` 361 |
| DISTINCT under window | 466 | 508 | 461 | 443 | 313 | `forward` 356, `bodychains` 90, `uniqueorder` 9 |
| GROUP BY under DISTINCT | 595 | 722 | 596 | 562 | 364 | `cte` 250, `bodychains` 182, `union` 60 |
| GROUP BY under GROUP BY | 1,553 | 1,934 | 1,554 | 1,465 | 960 | `bodychains` 684, `cte` 474, `forward` 206 |
| GROUP BY under aggregate | 3,431 | 4,043 | 3,432 | 3,357 | 2,327 | `bodychains` 2014, `insertorder` 706, `forward` 433 |
| GROUP BY under join | 2,193 | 3,024 | 2,193 | 2,164 | 1,515 | `bodyjoins` 2129, `bodychains` 47, `roworder` 13 |
| GROUP BY under plain | 3,030 | 4,078 | 3,037 | 2,784 | 1,903 | `bodychains` 1123, `cte` 1123, `roworder` 269 |
| GROUP BY under window | 450 | 596 | 450 | 429 | 309 | `bodychains` 262, `windows` 170, `bodyjoins` 15 |
| aggregate under DISTINCT | 94 | 102 | 94 | 94 | 66 | `cte` 67, `union` 14, `bodyjoins` 13 |
| aggregate under GROUP BY | 171 | 189 | 172 | 171 | 111 | `cte` 116, `union` 30, `bodyjoins` 26 |
| aggregate under aggregate | 44 | 53 | 44 | 42 | 25 | `cte` 26, `bodyjoins` 9, `union` 9 |
| aggregate under join | 720 | 883 | 720 | 711 | 512 | `bodyjoins` 715, `cte` 5 |
| aggregate under plain | 429 | 497 | 431 | 428 | 284 | `cte` 301, `union` 70, `bodyjoins` 60 |
| plain under DISTINCT | 1,491 | 2,011 | 1,600 | 1,541 | 1,069 | `cte` 612, `bodychains` 211, `union` 209 |
| plain under GROUP BY | 6,840 | 8,653 | 6,862 | 6,513 | 4,366 | `bodychains` 2260, `cte` 1237, `unionorder` 996 |
| plain under aggregate | 3,054 | 3,929 | 3,052 | 2,962 | 1,921 | `unionorder` 786, `bodyanswers` 750, `bodychains` 455 |
| plain under join | 5,662 | 7,807 | 5,803 | 5,719 | 3,933 | `bodyjoins` 3453, `bodychains` 1304, `crossed` 649 |
| plain under plain | 13,237 | 17,101 | 13,374 | 12,313 | 8,341 | `bodychains` 3615, `cte` 2383, `bodyanswers` 1888 |
| plain under window | 6,913 | 8,614 | 6,951 | 6,846 | 4,783 | `bodyanswers` 5891, `bodychains` 473, `crossed` 220 |
| window under DISTINCT | 201 | 259 | 211 | 209 | 146 | `windows` 48, `crossed` 44, `forward` 39 |
| window under GROUP BY | 339 | 428 | 352 | 347 | 247 | `insertorder` 104, `windows` 55, `forward` 49 |
| window under aggregate | 1,001 | 1,218 | 1,012 | 990 | 645 | `forward` 351, `unionorder` 210, `insertorder` 160 |
| window under join | 969 | 1,208 | 969 | 960 | 680 | `bodyjoins` 936, `roworder` 33 |
| window under plain | 2,505 | 3,678 | 2,527 | 2,340 | 1,570 | `bodychains` 824, `windows` 734, `roworder` 475 |
| window under window | 33 | 37 | 30 | 30 | 20 | `windows` 17, `uniqueorder` 9, `bodyjoins` 4 |

| Window functions | Ran, before | Generated | Ran | By cursor | By loop | Profiles that ran most |
| --- | --- | --- | --- | --- | --- | --- |
| `count(*) over ()` | 9,926 | 12,697 | 10,116 | 9,850 | 6,761 | `bodyanswers` 5008, `windows` 1331, `bodychains` 1140 |
| `count(*) over ()` as CTE | 579 | 713 | 582 | 575 | 382 | `windows` 157, `bodyanswers` 91, `bodyjoins` 82 |
| `count(*) over ()` as arm | 456 | 476 | 456 | 445 | 308 | `bodychains` 456 |
| `count(*) over ()` as insert | 68 | 142 | 68 | 29 | 14 | `insertselect` 68 |
| `count(*) over ()` as statement | 7,078 | 9,077 | 7,234 | 7,146 | 4,944 | `bodyanswers` 4831, `windows` 1009, `crossed` 753 |
| `count(*) over ()` as subquery in FROM | 1,810 | 2,361 | 1,841 | 1,719 | 1,157 | `bodychains` 744, `unionorder` 210, `forward` 170 |
| `count(*) over ()` over a body | 6,166 | 7,539 | 6,214 | 6,090 | 4,247 | `bodyanswers` 4831, `bodychains` 802, `crossed` 220 |
| `count(*) over ()` over a compound | 178 | 213 | 178 | 174 | 111 | `unionorder` 102, `bodychains` 74, `bodyjoins` 2 |
| `count(*) over ()` over a join | 720 | 1,256 | 862 | 836 | 540 | `crossed` 619, `windows` 213, `uniqueorder` 17 |
| `count(*) over ()` over a table | 2,968 | 3,832 | 2,968 | 2,847 | 1,936 | `windows` 1010, `orderedsums` 578, `bodychains` 365 |
| `count(*) over ()` over groups | 3,892 | 5,216 | 3,977 | 3,857 | 2,634 | `bodyanswers` 1866, `bodychains` 926, `orderedsums` 462 |
| `row_number()` as CTE | 1,386 | 1,909 | 1,386 | 1,365 | 945 | `bodyjoins` 665, `windows` 336, `roworder` 226 |
| `row_number()` as insert | 74 | 216 | 74 | 39 | 17 | `insertselect` 68, `insertorder` 6 |
| `row_number()` as statement | 5,220 | 7,018 | 5,268 | 5,219 | 3,656 | `windows` 1873, `bodyanswers` 1686, `crossed` 443 |
| `row_number()` as subquery in FROM | 1,554 | 2,158 | 1,573 | 1,490 | 1,001 | `forward` 405, `windows` 327, `roworder` 282 |
| `row_number()` order by | 3,955 | 5,528 | 4,016 | 3,879 | 2,637 | `windows` 885, `forward` 752, `bodyjoins` 540 |
| `row_number()` over a body | 2,393 | 3,120 | 2,375 | 2,351 | 1,675 | `bodyanswers` 1686, `windows` 330, `forward` 243 |
| `row_number()` over a compound | 524 | 690 | 525 | 519 | 362 | `forward` 408, `roworder` 94, `crossed` 12 |
| `row_number()` over a join | 922 | 1,510 | 1,042 | 1,018 | 678 | `windows` 391, `crossed` 304, `bodyjoins` 194 |
| `row_number()` over a table | 4,391 | 5,978 | 4,355 | 4,221 | 2,903 | `windows` 1815, `bodyjoins` 828, `roworder` 476 |
| `row_number()` partition by order by | 4,558 | 6,121 | 4,564 | 4,511 | 3,181 | `windows` 1843, `bodyanswers` 1297, `bodyjoins` 542 |

| Cursors | Ran, before | Generated | Ran | By cursor | By loop | Profiles that ran most |
| --- | --- | --- | --- | --- | --- | --- |
| passes `aggregate` | 43,643 | – | 43,612 | 43,136 | 30,273 | `aggregates` 11003, `distinct` 3512, `forward` 2979 |
| ends at `groupCounts` | 2,705 | – | 2,788 | 2,750 | 1,906 | `bodyanswers` 1725, `orderedsums` 428, `crossed` 373 |
| ends at `heldLookup` | 22 | – | 22 | 22 | 16 | `bodyjoins` 22 |
| ends at `inputCursor` | 15,014 | – | 14,875 | 14,703 | 10,150 | `aggregates` 3081, `forward` 1641, `unionorder` 1112 |
| ends at `returnedCursor` | 21,029 | – | 21,050 | 19,733 | 9,307 | `returningexprs` 3398, `time` 1393, `insertselect` 1368 |
| ends at `scanCursor` | 85,093 | – | 85,199 | 84,384 | 60,703 | `aggregates` 11255, `access` 4865, `json` 4570 |
| ends at `spoolCursor` | 58,933 | – | 58,946 | 58,015 | 40,018 | `union` 5540, `aggregates` 5118, `bodyjoins` 4651 |
| ends at `aggregate` (held whole) | 29,748 | – | 29,640 | 29,288 | 20,212 | `aggregates` 6384, `bodychains` 3326, `access` 3058 |
| ends at `oneRow` (held whole) | 1,955 | – | 1,959 | 1,944 | 1,366 | `json` 560, `textfns` 532, `time` 278 |
| passes `distinctRows` | 2,647 | – | 2,647 | 2,588 | 1,786 | `distinct` 1200, `access` 447, `schema` 188 |
| passes `filter` | 43,058 | – | 43,713 | 43,334 | 31,037 | `access` 3358, `json` 2899, `schema` 2813 |
| passes `limit` | 35,523 | – | 35,633 | 35,321 | 25,117 | `aggregates` 3933, `limittext` 2494, `cte` 2378 |
| passes `nestedLoop` | 7,189 | – | 7,148 | 6,984 | 5,004 | `joins` 1020, `bodyjoins` 995, `schema` 498 |
| passes `openTies` | 2,665 | – | 2,711 | 2,678 | 1,820 | `roworder` 871, `unionorder` 507, `union` 435 |
| passes `project` | 33,032 | – | 33,074 | 32,822 | 23,864 | `access` 3260, `aggregates` 2066, `or` 1388 |
| passes `resultRows` | 123,977 | – | 124,766 | 123,419 | 86,738 | `aggregates` 18969, `bodyanswers` 7936, `forward` 6704 |
| scan of a body | 769 | – | 1,094 | 1,088 | 730 | `cte` 523, `union` 468, `limittext` 45 |
| scan of union all | 40 | – | 324 | 324 | 221 | `union` 324 |
| passes `shortened` | 877 | – | 877 | 869 | 615 | `bodyanswers` 726, `roworder` 75, `cte` 51 |
| passes `windowTotals` | 8,247 | – | 8,346 | 8,267 | 5,791 | `bodyanswers` 3968, `windows` 2256, `crossed` 697 |

## Shards by what each test takes, 2026-12-29

- **Built: the shards of CI, of `Premerge`, and of the nightly's planted bugs are made from measured seconds.** Each of the three packages has a file `testdata/costs.tsv` with the seconds of every planted bug, profile, and long test, in one column for each kind of run: under the race detector, under the sanitizer, plain, in the browser, and at night. The heaviest goes to the shard with the least so far. `internal/testshard/shardtest` has the list of CI's jobs in shards, and replaces the groups that were written by hand in the Makefile.
- **What keeps the headroom:** three tests fail. `TestJobs` fails when the longest `go test` of a job would take more than half of its limit on a slow runner, 1.45 times the mean, which is the most that was seen, and 1.25 in the browser. `TestSimulation_plantedBugs` of the core and of the engine fail when a shard of the nightly would. And each generated test fails while a profile or a bug has no row: `S4QL_COSTS=1 go test -run '^<test>$'` adds an estimate.
- **To refresh the costs,** run `make test-costs RUNS='<run> <run>'` with runs of CI, `Premerge`, or the nightly, and then `TestJobs`. A go test that takes more than half of its limit prints a warning with that advice in its job. Take three runs, as one alone may have had slow runners, and take them from after the last change of a profile and of how its bugs run: `forwardOneLevel` went from 33 s to 575 with #453, and an average over older runs hid it.
- **Open: the costs of the engine and of the driver check are too low.** The means of four runs of pull requests from 2026-12-31 (52909187373, 52906642165, 52891417728, 52875119987) are above what the files hold, by half for many rows of the engine under the race detector, and also for the driver check, which no branch of the four changed. With them, `TestJobs` asks for 12 shards of `test-engine` instead of 7, 6 of `sql-engine` instead of 5, 7 of `crosscheck-drivercheck` instead of 5, 8 of `asan-drivercheck` instead of 6, and 21 of `asan-engine` instead of 14: 17 jobs more, where the account runs 60 at once. So `snapshot-open` took from run 52909187373 only the costs of the core that were estimates or missing, and `asan-core` has three shards and `browser-test` eight for them. No job of the four runs ran into its limit.
- **The planted bugs of a shard run in parallel in CI.** A bug that needs more than 8 seeds runs the later ones in parallel too, 8 at a time (`testshard.Ahead`), and all of them at night (`testshard.Seeds`). The seeds are judged in their order, so what a bug finds is what it found before. This gave the most: the bugs ran on one of the runner's four cores.
- **The generated tests and the workloads of the core run in shards in every job.** They ran whole in one shard under the race detector and the sanitizer.
- **What CI runs once over all shards:** each shard of `sql-engine` and `crosscheck-drivercheck` saves what its profiles reached, and the job `reached` checks the sums against the files, `shared.kinds` among them, without running a sequence.
- **Measured, before and after.** Before is the most of six runs of pull requests from 2026-12-28 and 29. After is the most of the last three runs of the branch, [52470804197](https://github.com/maragudk/s4ql/actions/runs/52470804197), [52476482851](https://github.com/maragudk/s4ql/actions/runs/52476482851), and [52484328066](https://github.com/maragudk/s4ql/actions/runs/52484328066). The limit is 1,200 s, but 900 for `asan-core` and 480 for `browser-test`.

| Job | Longest `go test`, before | after | Longest job, before | after |
| --- | --- | --- | --- | --- |
| `test-engine` | 1,200 s, timed out | 533 s | 30.4 min | 16.4 min |
| `asan-engine` | 1,141 s | 655 s, and 570 in the last run | 26.7 min | 20.8 min |
| `crosscheck-drivercheck` | 1,167 s | 510 s | 20.2 min | 9.7 min |
| `asan-drivercheck` | 998 s | 482 s | 17.4 min | 9.2 min |
| `test-core` | 863 s | 354 s | 14.7 min | 9.7 min |
| `sql-engine` | 778 s | 425 s | 13.8 min | 10.1 min |
| `crosscheck` | 599 s | in `simulation`, 14 s | 12.9 min | 2.8 min |
| `test` | 573 s | 226 s | 13.2 min | 4.7 min |
| `asan-core` | 429 s | 407 s | 9.2 min | 10.4 min |
| `browser-test` | 436 s | 239 s | 8.3 min | 6.9 min |
| `sql` | 348 s | 352 s | 6.1 min | 12.5 min |
| `asan` | 325 s | 381 s | 7.6 min | 8.7 min |

- **The 655 s are over half of the limit.** That run still had costs from before a bug ran its later seeds in parallel. The last run had a shard more, and no `go test` of it took more than half of its limit. The costs come from these three runs since, and those of the core, whose bugs run as before, from five.
- **Each planted bug and each profile ran in exactly one shard of its job** in each of these runs, by the names in the logs: 669 bugs of the engine and 69 of the core, 189 profiles of the three tests of the engine, and 63 of the driver check. The browser leaves out three bugs that need a small page cache, as before.
- **Runner-minutes of a run: 509 to 651 before, 498 to 501 after.** Wall time was 25 to 44 minutes, and is 20 where no other run takes the 60 runners.
- **CI has 62 jobs, of which 60 run at once:** `changes` runs before the others and `reached` after them. To make room, `proto` is a part of `lint`, and `crosscheck` of `simulation`, both jobs of about a minute; `asan-fuzz` has three shards in place of four, and the front end of SQL runs under the race detector in `sql` and no longer in `test`. The next shard needs room again.
- **What CI no longer runs:** `TestGenerated` without the race detector, 8,219 sequences. The same sequences run under the race detector and under the sanitizer. The eleven outcomes that a tenth of `TestDifferential` had to reach over all profiles are required of the full run alone.
- **`Premerge`: its shards have 2,700 core-seconds of bugs and controls each,** and the seeds of one bug run on every core. In [run 52470827965](https://github.com/maragudk/s4ql/actions/runs/52470827965), with the bugs of the core, of `bodychains`, and of `correlated`, the longest job took 19.3 minutes, where the longest of `all` had taken 53. `all` itself has not run since.
- **The nightly: 40 shards for the engine and 5 for the core, up from 36 and 4.** The longest should take about 43 of its 150 minutes, and 63 on a slow runner. Shard 26 ran out of its 150 minutes in [run 52434638401](https://github.com/maragudk/s4ql/actions/runs/52434638401), as shard 24 did the night before: the number of bugs was the weight of a share, and all eleven of `bodychains` were in one, at 30 to 39 minutes each. A profile is split now where it costs more than a shard has. The estimate has not been checked by a night yet.
- **To watch: a shard of `browser-test` has almost no room.** The longest bug of the core, `lostWhileCaughtUp`, takes 191 s there on the one core, and up to 239 of the 240 that are half of the limit. A shard more does not help, as it is one bug. `asan-engine` has 8 s left on a slow runner, so the next feature needs a shard there.
- **Open: `forwardOneLevel` takes 1,050 s of the sanitizer's cores in each run,** 5% of what all planted bugs take. Since #453 it needs 70 seeds until two find it by its own failure, although 64 of the 70 find something. Another failure that counts as its own would make it cheap again.
- **Open: the saved inputs of two fuzz tests run in each shard** of `test-engine` and `asan-engine`, four inputs in all, because only seeds given with `f.Add` are shared out.

## A file of counts for each profile, and a recount of one, 2026-12-29

- **Built: each profile has files of its own** in `testdata/reached/<Test>/`: its counts for each test and environment, and the floors of the kinds that it alone reaches. What several profiles reach together is added up when a test checks it, and no file holds a sum. The layout and the rules are in the [generator's README](../../internal/sql/stmt/stmttest/README.md#what-a-run-reaches).
- **Why:** a change of one profile rewrote files that every branch shared. Of the 12,336 changed lines of #446, 9,518 were counts and floors.
- **No number changed in the move.** A script compared each row, least number, and floor of the old files with the new ones: 66,350 rows and 18,088 floors are the same, and the 9,117 rows of sums of `TestSimulation` equal the sums of the new files, kind by kind. The new files have 5,637 more rows, of the counts of 1 and 2 that no file held, so that the sums are exact.
- **Of the 17,670 floors of the four tests with profiles, 13,695 are in files of one profile** or of the environment `turns`, with their dated reasons.
- **Built: `make recount PROFILES=limittext`** runs that profile alone in the four tests, and writes its files alone. It took 13 s. `windows` took about as long, `aggregates` 104 s, and `json` about 2 minutes, against 17 minutes for all profiles on the loaded Mac Mini, one test after the other.
- **Lines that a change rewrites, before and after:** #449, which changed `limittext` alone, 3,558 and 2,306. #446, which added `limittext` and changed the draws of ten other profiles, 9,518 and 7,547, of which 2,571 are in files of `limittext`. What goes away is the rows of sums and the shared files. The rows of ten changed profiles remain, each in files that no other profile's change touches.
- **`TestConn_differential` takes `S4QL_TEST_SHARD`,** as `TestDifferential` does. A shard checks the files of its own profiles, exact counts among them. What several profiles reach together is checked where all of them ran, as in the job `sql-engine`.
- **`TestReachedFiles` checks the files without running a sequence,** also under `-short`: each profile has its files, none is left of one that is gone, and the files together reach every floor. So two branches that each lower a part of one total fail there after a merge that git took for no conflict.
- **A kind needs three over its profiles together now,** where it needed three in one of them.

### Smaller samples and pinned examples, 2026-12-31

We restored twelve samples to their former sizes. The checks run each pinned seed outside the sample once. Twelve more seeds in 25 rows of [the engine's examples](../../internal/engine/testdata/examples.tsv) keep every current floor intact.

| Check | Sample before extra pins |
| --- | --- |
| `TestDifferential` | 80 of `limittext`, 120 of `forward` |
| `TestConn_differential` | 80 of `uniqueorder`, 160 of `forward` |
| `TestGenerated` | 150 of `forward` |
| `TestSimulation`, default | 40 of `bodyanswers` |
| `TestSimulation`, hammer | 40 each of `limittext`, `forward`, `keys`, `windows`, and `addcolumn`, and 25 doubled to 50 of `aggregates` |

The new pins bring three counts exactly to their floors. In `forward`, `TestDifferential` reaches “UNION ALL and UNION as a body” 30 times and `TestConn_differential` reaches “LIMIT that cuts a compound” 86 times. In `aggregates`, “ranked expression scalar in SELECT” reaches 7, with 2 in default and 5 in hammer.

Six `limittext` counts now reach exactly three each. In `TestDifferential` they cover two refusals and the statements that follow them, one for `=` in place of `IN` in a body and one for a pin outside an `OR` in a window. In hammer they cover two refusals of correlated subqueries.

Some of the original 49 kinds had already gone. #458 removed `groups: partial ORDER BY pin backward`. After #467, the order of a body's rows no longer chose the sign of a zero in the pinned `forward` answers. For a `limittext` join with `=` in place of `IS NULL`, #467 also removed the `TestDifferential` floors for the refusal and the statement that follows it. `TestDifferential` and hammer each still run a pinned example of the statement after that refusal.

We estimate a saving of 851.2 core-seconds per CI run. Prorating the race, address sanitizer, and plain costs in `testdata/costs.tsv` by the seeds run, including extra pins and repeated first seeds, gives 858.1 seconds saved. The extra checks in `TestPinnedExamples` cost about 6.9. We kept every shard. The margin was small, and `make test-costs` on [run 52926120352](https://github.com/maragudk/s4ql/actions/runs/52926120352) still gave much higher costs than the files predict.

The nightly saves an estimated 345.5 core-seconds from 400 fewer sequences each of `forward` and `limittext`, at their old plain rates of 103.7 seconds for 160 sequences and 26.1 for 121. It sets its own simulation sample sizes. The planted bugs draw their seeds independently.

**Open.** We have yet to check the larger samples of `unique`, `forward`, and `aggregates` in default, `valuesexprs`, `foreignkeys`, `schema`, `alterdrop`, and `uniqueorder` in hammer, and `union` and `cte` in `TestConn_differential`.

## The long runs once, on the tree that lands, and no second CI run for a tested tree, 2026-12-29

- **Built: the workflow `Premerge`,** `gh workflow run premerge.yml -f pr=<n>`. It merges the pull request with `main`, and fails if that does not merge. Then it runs `TestDifferential` at 400 sequences, `TestDifferential_defaults` at 4,000 seeds, `TestSimulation` at 100 seeds for the engine and 1,000 for the core, the planted bugs that the change touches at 1,000, the driver's `TestGenerated`, and a recount of the files of counts. The result is the commit status `premerge` on the head. With `-f ref=<branch>` it needs no pull request.
- **One definition of the sizes:** `.github/scripts/long-runs.sh` has the sizes, commands, and timeouts, and `nightly.yml` and `premerge.yml` both call it. `long-runs_test.sh` fails if a workflow has a size of its own. The nightly runs the same commands as before, with `-v` added to `workloads-core`. A failed run names each failing sequence and seed with its replay command in the summary, at night too.
- **Which planted bugs run:** the rule is in `.github/scripts/profiles.sh`. On the last ten merges with code it chose none, 83, 183, 165, 362, 244, 377, 432, 187, and 208 of the 659 bugs of the engine. The summary names the changed files that choose none. `-f profiles=all` runs all, and names such as `windows,core` run those in place of the rule.
- **Measured: 207 runner-minutes and 24 minutes of wall time for one profile** (`windows`, 16 bugs in 6 shards) in [run 52396463723](https://github.com/maragudk/s4ql/actions/runs/52396463723). The bugs took 29 of the 207. `TestSimulation` of the core took 23.6 of the 24 minutes. It runs in two parts since, 10.6 and 11.0 minutes in the next run, and the longest job of the others was 12.7.
- **Measured: 1,973 runner-minutes and 62 minutes for `all`** in [run 52400641516](https://github.com/maragudk/s4ql/actions/runs/52400641516), 1,567 of them for the bugs of the engine in 100 shards and 252 for those of the core in 12. Five shards failed, on the four subtests that are known to fail on `main` (see below), and on nothing else.
- **`all` did not keep its longest job under 20 minutes,** and has shards by cost since (see above). 23 of its 100 shards of the engine and 6 of the 12 of the core took longer, the longest 53 minutes. One bug runs its 1,000 seeds on one core, for 8 minutes on average and over 20 for the slowest, so no number of shards ends sooner than that, and past the 60 jobs that the account runs at once more shards cost more and gain nothing. A few heavy profiles, such as `json`, may pass 20 minutes by themselves for the same reason: that is an estimate from the nightly's logs.
- **What the same runs cost a builder:** 38 to 51 minutes for `TestDifferential`, 11 to 15 for `TestSimulation`, and 25 for the recounts of the engine on the loaded Mac Mini, before any planted bug, and all of it again after a merge of `main`.
- **Built: a push to `main` skips CI for a tree that a pull request has tested,** by `.github/scripts/tested.sh`. The push must be one merge onto the commit before it, of a head that has that commit in its history and the same tree, and CI and every other check and status on the head must have passed. Any doubt runs everything, as does starting the run again. A full CI run on `main` cost 548 runner-minutes and 26 minutes (run 52352825344), about what the pull request had just cost (510, run 52381692941). A skipped one costs the job `changes`, under a minute. That is an estimate until the first such push. By the rule on the real history, 11 of the last 14 merges would have been skipped, 2 had no code, and 1 was not up to date with `main`.
- **`main` still runs in full about once a week,** because only its runs save the Go build caches that pull requests restore, and the rule wants one younger than 7 days. Pull requests build a little more against an older cache.
- **On a skipped run each matrix counts as one job,** so the number of CI's jobs is read from a pull request's run or a full run, and not from the last run on `main`.
- **Fixed: `TestDifferential_defaults.tsv` was out of date.** The first run found it. Sixteen of its lines differed from what the test reaches, on the runner and on the Mac Mini alike, most of them a half or a third of it. The other files were exact on both.
- **Open: the files of counts of `internal/expr` are not recounted.** What `strftime` does there depends on SQLite's allocator, so the counts differ between machines.
- **Open: CI could recount too.** Its job `sql-engine` runs the same tests at the same size, so a recount there would find an old file on each pull request and spare `Premerge` about 20 runner-minutes.
- **Open: two runs of `Premerge` on one head, one with `pr` and one with `ref`, do not cancel each other.** The later one has the status. Only if one sets its result in the same second as the other starts can the wrong one stay.

## The planted bugs of a night share the clean runs of the control, 2026-12-28

- **Built: a shard has all bugs of a profile and workload, and runs their seeds once without a bug.** Each bug used to run every seed that found it again without the bug, and the control ran the same seeds in another shard. A clean run proves for one seed that the bug caused what the seed shows, and each find still has that proof, in the same process.
- **No shard relies on another.** A shard that sees a seed fail without a bug fails for it, so the line "NOT CHECKED" is gone. A seed is reported once in each shard that has bugs of its profile and workload: one shard, or four for `aggregates` with `hammer`, the only one with more than 20 bugs.
- **Measured on one machine and commit at 1,000 seeds: 30% and 37% less CPU time** for the bugs of two shards, 133.5 to 92.8 minutes and 133.2 to 84.0, with the same finds for each of their 46 bugs.
- **At night: 1,669 runner-minutes of `simulation-engine` in 28 shards** in [run 52332135648](https://github.com/maragudk/s4ql/actions/runs/52332135648), against 2,715 in run 52243482983. That includes #448, which made a statement cheaper: `simulation-core`, which this did not touch, went from 220 to 153. In all the run took 2,235, against 3,354.
- **36 shards, for the longest.** Half of the 28 took under 51 minutes, but shard 24 passed its timeout of 150 with one bug left. What it had needs 128 minutes of CPU on the Mac Mini, against 84 and 93 for two others, and its runner was slow too. One of 36 has at most 22 bugs and controls, where that one had 26, so the same mix on the same runner would take about 128, and most should take under 45.
- **Other forms considered,** by an estimate from run 52243482983, where the clean runs of the bugs took 790 of 2,550 runner-minutes and the controls 210. One job that runs all controls first and hands their result to the shards saves the same 790, but every shard then needs an artifact of another job. Clean runs for the first two finds of each bug alone would cost about 3, but the counts of finds would then hold seeds that fail anyway.
- **Open: `simulation-core` runs all seeds of each bug's workload without the bug, too.** 69 bugs have 45 different workloads without their bug, and one of these is shared by 16, so at most a third of those runs repeat one.

## One bad seed or one panic no longer takes a night of the planted bugs down, 2026-12-28

- **Fixed: twelve shards of the nightly's `simulation-engine` failed for three causes** in [run 52209539740](https://github.com/maragudk/s4ql/actions/runs/52209539740), none of them a wrong answer of s4ql. One seed that failed without any bug was reported by the 11 bugs that drew it, and two panics each ended a shard and hid the bugs after it.
- **A panic is a failure of its seed now,** with its stack and the command that replays it, and the shard goes on.
- **A seed that fails without a bug is reported once,** by a control: 88 subtests of `TestSimulation_plantedBugs`, one for each profile and workload that bugs run on.
- **The control cost 224 runner-minutes, 9% on top of the planted bugs of the engine,** in [run 52243482983](https://github.com/maragudk/s4ql/actions/runs/52243482983), which passed.

## The benchmark suite in the job `crosscheck`, 2026-12-28

- **`crosscheck` also builds, tests, and lints `bench/`,** whose tests run each workload of the benchmark suite once at the smallest size against mattn's SQLite, and pin the counts that do not depend on time. No time is measured in CI. The tests take about 5 s on the Mac Mini, and 23 s for two rounds under the race detector, which CI does not use for them.
- **`bench/results/` and `bench/README.md` are no code** to `.github/scripts/changes.sh`, so a commit of a result alone runs neither CI's jobs nor the nightly's planted bugs.

## The nightly's planted bugs run only when something they cover has changed, 2026-12-27

- **The rule, decided by Markus on 2026-12-27.** The planted bugs of the core and of the engine run at full size, 1,000 seeds each, only on nights when something they cover has changed since the last run of them that passed. Otherwise the jobs `simulation-core` and `simulation-engine` are skipped. The rest of the nightly runs every night. The seeds are fixed, so on an unchanged tree a run repeats the last result, and the two jobs took about 2,700 of the 3,100 runner-minutes of [run 52102526612](https://github.com/maragudk/s4ql/actions/runs/52102526612).
- **What they cover is everything but documents and the site.** The rule is that of `.github/scripts/changes.sh`, by which CI decides what is code, so a new package is covered without being listed. From 2026-11-13 to 2026-12-27, 14 of 45 nights found the tree of the night before. A narrower list, which also left out the packages that the two tests do not import, such as `internal/simulator` and `internal/sqlite/crosscheck`, would have skipped no night more.
- **The last run that passed is read from GitHub.** The job `planted-bugs-passed` runs only after every shard of both jobs passed on the full number of seeds, and `.github/scripts/planted-bugs.sh` looks for it in the runs on `main`. A night that skipped the planted bugs says nothing about them, and the search goes on to the run before it. A run in which one of them failed or was cancelled ends the search, and they run again, even where an earlier run of the same tree passed. A failed rerun of an older run ends it too, if it was started after the run that passed.
- **In doubt they run:** when GitHub's answer cannot be read, when the commit of the last run is not an ancestor, when that run was started 14 or more days ago, when the run was started by hand with another number of seeds, when all jobs of a run are rerun, and when the job that decides fails. `gh workflow run nightly.yml -f force=true` runs them on an unchanged tree. The summary of each run says what was decided and why.
- **`TestSimulation` of the core has a job of its own now,** `workloads-core`, and runs every night. It ran in the fourth shard of `simulation-core`.
- **Open: tests of the documents do not run when only documents change.** `TestDifferences` of `internal/engine` reads files of `docs/`, and a test of `internal/sql/stmt/refusaltest` reads `docs/dialect.md`, while `changes.sh` says that no test reads `docs/`. So a change to such a file alone passes CI without them, and the next change of code fails. No planted bug reads a document, so the nightly's rule is not affected.

## The times after the merges of the week, 2026-12-27

- **No job is within three minutes of its limit.** On `main`, in [run 52057338169](https://github.com/maragudk/s4ql/actions/runs/52057338169), the longest `go test` of each job against 1,200 s took 838 s in `test-core`, 828 s in `test-engine`, 794 s in `asan-drivercheck`, 745 s in `crosscheck-drivercheck`, 631 s in `asan-engine`, and 589 s in `sql-engine`.
- **To watch: the first shard of `asan-drivercheck` and of `crosscheck-drivercheck`,** where 100 more sequences of `forward` fall. At the times of that run they add about 80 s to 501 and 608 s.
- **Fixed: four shards of the nightly's `simulation-engine` ran into their timeout of 150 minutes** in [run 52082447493](https://github.com/maragudk/s4ql/actions/runs/52082447493), and the others took 85 to 146. A bug that failed its test used to end after four seeds, and most of the bugs that did so now run all of their 1,000. There are 28 shards, for 611 planted bugs. The 20 took 2,661 runner-minutes of the run's 3,296, and in [run 52102526612](https://github.com/maragudk/s4ql/actions/runs/52102526612) the 28 took 2,512 of 3,116, the longest 122.
- **Open: whether each planted bug is worth 1,000 seeds on each night that they run.** Most are found by more than one seed in ten, and would tell as much on 200. Only the rare ones need the count, and only after a change of their profile's draws.

## A third shard for the driver check under the address sanitizer, 2026-12-26

- **Fixed: `asan-drivercheck (1)` came within a minute of its `go test` timeout.** It took 1,150 of 1,200 s on pull request #434, and 764 to 946 s on `main` before. The job has three shards now, so a pull request has 61 checks, and one job of the 61 waits for a runner.
- **Fixed: `simulation-engine (4)` of the nightly passed its timeout of 150 minutes** in [run 51883612615](https://github.com/maragudk/s4ql/actions/runs/51883612615), and the fifteen shards took 27.6 hours together for 574 planted bugs. There are 607 now, over twenty shards, at about 88 minutes each on average.

## Shards for the driver check under the race detector, 2026-12-26

- **Fixed: `crosscheck` neared its `go test` timeout.** The driver check took 1,073 of 1,200 s there on pull request #431, and the six profiles merged after it are 16% of the time of `TestGenerated`, which would bring it to about 1,275 s. The job `crosscheck-drivercheck` now runs `TestGenerated` under the race detector in two shards by profile, as `asan-drivercheck` does under the sanitizer, in about 640 s each by the same arithmetic. A shard checks the least numbers of its own profiles alone, so `crosscheck` runs the test whole without the race detector, which checks the totals and the exact counts. On the Mac Mini that takes a third of the time.
- **Two more shards and groups for `asan-engine`, and one for `sql-engine`.** The same six branches bring 64 planted bugs, 536 in all. One run of all of them on the Mac Mini, scaled by the times of #431, puts the longest `go test` of `test-engine` at about 840 s in its eight shards, and that of `asan-engine` at about 870 s in thirteen and 780 s in fifteen. In `sql-engine`, `TestSimulation` and `TestConn_differential` took 770 s in one shard, and grow by about a sixth, so each has a shard of its own.
- **Fixed: `browser-test (1)` reached its `go test` timeout of 8 minutes on #432.** It ran the same planted bugs of the core in 411 s on #431. Their times in that run, by index, sum to 390 s in the longest of four shards and to 281 s in the longest of five, so they have five shards now, and the job eight.
- **What to watch.** A pull request has 60 checks now, and the account runs at most 60 jobs at once. The next shards need room from elsewhere.

## More shards for the engine's planted bugs, 2026-12-26

- **Fixed: `test-engine` and `asan-engine` reached the `go test` timeout of 1,200 s.** On pull request #413, `test-engine (1)` and `asan-engine (5)` timed out, and no assertion failed. On `main` at c0d1ad09, the longest `go test` of the two jobs took 1,199.9 and 1,148 s. The planted bugs, 429 of them now, are what grew. Over the last three full runs on `main`, no other job had a `go test` within three minutes of its limit: `crosscheck` came nearest, with 944 s of 1,200.
- **The shape then** (the shards are made from costs since 2026-12-29). `test-engine` has eight shards and seven groups, up from four and three, and `asan-engine` thirteen and twelve, up from six and five. No timeout changed. One run of every planted bug on the Mac Mini, without a sanitizer, gave the share of each shard: the largest of eight holds 15% of the time, and the largest of thirteen 11%. The numbers were chosen for that, since the bugs are given out by index and a few take a minute each: twelve shards would leave one with 13%. If the slowest runner of 2026-12-25 ran every shard, the longest `go test` would take about 650 s in `test-engine` and 760 s in `asan-engine`, of 1,200. The groups were chosen by the times of the tests under the race detector, so for `asan-engine` they are an approximation.
- **The jobs at once.** A pull request had 53 checks after this, up from 42: the 52 jobs of CI and `govulncheck`. The account runs at most 60 jobs at once, so the CI of two pull requests no longer fits at the same time, and one waits for the other.

## The nightly's planted bugs of the engine in parallel, 2026-12-25

- **Fixed: eight of the fifteen shards of `simulation-engine` timed out after 150 minutes** in [run 51709191274](https://github.com/maragudk/s4ql/actions/runs/51709191274), and 21 of the 370 planted bugs did not finish. The subtests ran one after another, and a simulation runs on one core of the runner's four. With `S4QL_ENGINE_SIM_SEEDS` set, the bugs of a shard now run in parallel. The number of shards is unchanged. [Run 51729886273](https://github.com/maragudk/s4ql/actions/runs/51729886273) ran 42 bugs at 1,000 seeds that way on four runners: those 21, the 16 of window functions, which no nightly had run, and five whose symptoms had been widened. Each runner took 25 to 27 minutes for 10 or 11 bugs, and every bug was found by its own symptoms alone. In proportion a shard of 26 bugs, of the 386 there are now, takes about 65 minutes; that is an estimate until the next nightly.
- **On the Mac Mini the same change gains nearly nothing.** 60 seeds of seven bugs took 142 s one after another and 125 s in parallel, with the same detections.

## The engine's tests out of the job `sql`, 2026-12-24

- **Fixed: the job `sql` timed out after 30 minutes on pull request #395.** No test failed: `internal/engine` no longer fit. On `main` it took 1,051 s on the evening of 2026-12-23, and 1,112 and 1,462 s on the last two runs, and 1,717 s on a pull request whose merge took 1,112. A runner can be 1.7 times slower than another, and #395 had such a runner. `TestDifferential`, `TestSimulation`, `TestDifferential_plantedBugs`, and `TestConn_differential` are nearly all of the time, each a loop over all profiles on one of the runner's four cores.
- **The shape then** (the shards are made from costs since 2026-12-29). The generated tests run their sequences and seeds as parallel subtests (`runSequences`), as `TestGenerated` of the driver check does since 2026-12-19, with the same counts, so the files of counts are unchanged. The engine runs in a job of its own, `sql-engine`, in three shards by test: `SQLENGINEGROUPS` in the Makefile holds the generated tests, in two groups for the second and the third shard, and the first runs every other test, so a new test needs no change. With two shards, the first took 470 s and the second 238 s on fast runners. Shards by profile would have lost the checks of the totals over all profiles and of the exact counts, which run nowhere else. When a shard passes 13 minutes, move one of its tests into a group of its own and add a shard.
- **Fixed: the driver check neared its timeout under the address sanitizer.** It took 638 s on `main` and 961 s on #395, of 1,200, on every core. It now runs in the job `asan-drivercheck`, in two shards by profile. A shard checks the least numbers of its own profiles, and the job `crosscheck`, which runs the same sequences under the race detector, checks the totals and the exact counts.
- **Fixed: `asan-engine` neared its timeout.** Its longest `go test` took 1,109 s of 1,200 on #395, and 781 s on `main`, all of it planted bugs, which doubled in number in two days. There are now six shards and five groups, up from four and three.
- **Fixed: `test-engine` neared its timeout.** Its longest `go test`, a third of the planted bugs, took 893 s of 1,200 on #395 and 929 s on #396. It now has four shards and three groups, up from three and two.
- **The checks.** A pull request had 42 checks after this, up from 34.

## Room for more profiles in the nightly, 2026-12-23

- **Fixed: the nightly's `generated-engine` had no room for more profiles.** In the nightlies of 2026-12-21, 22, and 23, `TestDifferential` took 25.8, 23.6, and 23.4 minutes against 40, `TestSimulation` 7.0, 6.9, and 7.0 against 40, and `TestDifferential_defaults` 1.8, 1.8, and 1.9 against 20, all before the profile `joins`. One run of each test at its default size on the busy Mac Mini gave the share of each profile. Scaled to the last nightly, `aggregates` takes 7.5 minutes of the differential test, `joins` 2.2, `mixed` and `several` 1.4 each, and every other profile 1.2 or less, about 26 minutes in all. The six profiles to come (`distinct`, `time`, `or`, `joins3`, `inserts`, and `conditional`) would bring it to about 39 minutes, if each of their sequences costs as much as one of `joins`, and one of `joins3` twice that. That is an estimate, since they were not measured.
- **The shape now.** `TestDifferential` and `TestSimulation` take `S4QL_TEST_SHARD`, and the job runs four shards by profile. The defaults have no profile and run in shard 2, which has the least other work. The estimates in minutes, for the differential test and the simulation:

  | Shard | Profiles today | Today | With the six |
  | --- | --- | --- | --- |
  | 1 | `mixed`, `indexes`, `transactions`, `subquery`, `upserts`, `joins` | 7.2 and 2.2 | 12 and 3 |
  | 2 | `tables`, `exists`, `arguments`, `arithmetic`, `selectlist` | 3.2 and 1.4 | 6 and 2 |
  | 3 | `where`, `defaults`, `order`, `several`, `computed` | 4.0 and 1.8 | 8 and 3 |
  | 4 | `changes`, `valuefirst`, `returning`, `textfunctions`, `aggregates` | 11.3 and 1.9 | 14 and 2 |

  The timeouts are 40 minutes for the differential test, about three times the longest shard with the six, and 20 for the simulation. The job's 90 minutes hold both and the 20 of the defaults. The shards cost only their set-up and build more than the one job did.
- **A new profile needs no change here.** It falls into a shard by its place in `stmttest.Profiles`, and `TestProfileShare` fails if a profile is in no shard or in two. A shard checks the least numbers of its own profiles. The totals over all profiles, the exact counts, and the share of statements refused for want of the lease in `default`, `idle`, and `hammer` are checked by CI's job `sql-engine` alone, on sequences and seeds that are among the nightly's.
- **What to watch on the first nights.** Each shard logs the time of each profile (`sequences in`, `seeds in`). Compare `aggregates`, `joins`, and `joins3` with the estimates. When a differential shard passes 25 minutes, add a shard to the matrix and look which shard then has the least work for the defaults. More shards do not split a profile, so if `aggregates` alone nears the limit, its sequences have to be split.
- **`test-engine` and `asan-engine` are unchanged.** Over four runs from 2026-12-22 to 23, the last with `joins`, the longest `go test` of `test-engine` took 454 s and that of `asan-engine` 510 s, against 1,200 s. Both were planted bugs, which are most of the time, and the other tests took at most 213 and 209 s. The engine has 170 planted bugs now, five of the branches add 54, and `conditional` perhaps 10. In proportion the longest would take about 630 and 700 s. `asan-engine` would then pass the 10 minutes at which the entry of 2026-12-22 below adds a shard and a group: do that when it is measured.
- **Fixed: the nightly's `simulation-engine` neared its limit with the same branches.** The 155 bugs of the last nightly took 655 minutes over ten shards, 4.2 each, the longest shard 86 minutes against a timeout of 150. With about 234 bugs that is about 990 minutes, and the longest of ten shards would take about 130. There are now fifteen, whose longest should take about 86 again, for the same runner-minutes but the set-up. The tests of `internal/testshard` show that each bug is in exactly one shard, for up to 16 shards and 299 bugs. When the longest shard passes 110 minutes, add shards, and past 16 raise the bound of those tests.
- **Fixed: CI's job `sql` neared its limit.** `internal/engine` took 1,028 to 1,158 s there over the same four runs, against 1,800 s, where the job took half as long two weeks before. `make test-sql` now leaves out `TestSimulation_plantedBugs`. That test does not shorten itself under the race detector, so `test-engine` runs every planted bug on the same seeds for each change, `asan-engine` runs them too, and the nightly runs them without either. By the nightly's times per seed, it was about 370 s of the job, and it grows with every feature. The engine should now take about 800 s, and perhaps 950 with the six profiles. `TestDifferential` and `TestSimulation` still run every profile in this job, in one process, so the totals and the exact counts need no merge of shards. Sharding them by profile would have needed one, and a longer timeout would have kept the duplicate run. The job, its limits, and the count of 34 checks per pull request are unchanged. When the engine passes 1,300 s here, look at what grew.

## Earlier entries

- **Fixed on 2026-12-22: `asan-engine (1)` ran into its go test timeout of 15 minutes.** It did so in 4 of 31 jobs from 2026-12-20 to 2026-12-22, each time in its second `go test`, the shard's half of the planted bugs and the fuzz seeds (`ASANSHARDED`), while the last fuzz seeds ran. That `go test` took 485 to 895 s where it passed, 630 s at the median, and the first one, of the other tests, 214 to 412 s. Shard 2 took 412 to 761 s and 95 to 183 s. A runner can be nearly twice as slow as another on the same tests. One verbose run under the sanitizer in a Linux container on the Mac Mini gave the times of the tests: `TestSimulation_plantedBugs` 1,172 s of 1,733 s, the three fuzz tests of `ASANSHARDED` 153 s, and the 233 others 408 s. By index modulo two the planted bugs split into 689 and 484 s, which is why the first shard was the slow one; `spoolEvictBest` alone took 117 s. There are now four shards, and the other tests run in groups as in `test-engine-race`: the k-th group of `ASANENGINEGROUPS` in shard k+1, and every test in no group, 201 of them of 58 s, in the first. Locally the shards hold 487, 414, 417, and 414 s, of which the planted bugs and fuzz seeds are 429, 267, 336, and 293 s. The slowest runner seen took about 1.3 times the local time for those and 1.5 times for the others, so the longest `go test` should take about 560 s at the most and the longest job about 12 minutes. The timeout of `go test` is 20 minutes, 2.1 times that, and the job's 50 minutes hold two of them. The planted bugs grow with each feature: when a `go test` of `asan-engine` passes 10 minutes, add a shard and a group, and do not raise the timeout. The two shards cost 28 runner-minutes at the median of 25 successful runs, and the four should cost about 30, since only the set-up, the build, and the list of the tests are repeated. `asan-core` was well inside its limit, 252 s against 15 minutes, and is unchanged, but for an empty `go test` that its last shard no longer runs. The slowest `go test` of `test-engine` took 398 s against 20 minutes, and that of `browser-test` 248 s against 8.
- **Fixed on 2026-12-22. All six mutation shards timed out before running a mutant.** [Run 51017475590](https://github.com/maragudk/s4ql/actions/runs/51017475590) spent 101 runner-minutes on a sample of 6,269 mutants and replaced the report in #179 with an empty table. The engine suite takes 11 to 19 minutes in CI, past the ten-minute baseline limit. Each baseline stage now gets 30 minutes. Each shard measures identical stages once and runs the engine's planted bugs last for mutants of its dependencies. The 45-minute ceiling per mutant stage leaves room for three workers to share the runner. Without it, a 15-minute baseline at the default factor of 20 would let one hung stage occupy a worker for the entire 300-minute step. Planning rejects a ceiling below a measured baseline because a timeout counts as a kill. A failed merge leaves the issue alone and reports diagnostics from the merge and shard logs without a rate. Use [`plan=true`](../../internal/sql/mutation/README.md#the-round-in-ci) to estimate a selection before running it.
- **Fixed on 2026-12-21. Two engine simulation shards failed in the nightly (#360).** Three seeds exposed new symptoms of `countNoEmptyRow` and `countOutsideTx`. All 64 bugs of the `aggregates` profile passed at 1,000 seeds each after the test recognized those symptoms. The longest shard took 126.5 minutes against a 150-minute timeout, so the nightly's `simulation-engine` job now uses ten shards, up from six. Each shard checks a detecting seed once per workload without the bug. On the Mac Mini, sharing those results cut shard 8 of 10 from 3,124 to 2,568 seconds with identical detection counts. All three CI race shards passed locally in 281 to 363 seconds. The CI matrix stays unchanged. See the [investigation and measurements](../research/nightly-2026-12-21.md#fix-and-measurements).
- **Fixed on 2026-12-20: the first shard of `test-engine` grew toward its timeout of 20 minutes.** It took 9, 12.5, 13, and 14.3 minutes on the last runs, the last on #355, while the other two took about 5: it ran its third of the planted bugs (303 s on #355, against 189 and 182 s in the others) and every other test of the engine (480 s). CI does not run the tests verbosely, so the split of the 480 s comes from one run of those tests under the race detector on the Mac Mini, which took 248 s by the tests' own times, 1.94 times faster than CI. The heaviest were `FuzzSQL_core` 33 s, `FuzzTypes_core` 27, `TestSimulation` 21, `TestDifferential` 19, `TestDifferential_plantedBugs` 12, `TestEngine_selectList` and `TestEngine_paths` 11 each, and 179 others under 8 s each. `make test-engine-race` now runs the other tests whole in groups too: the k-th group of `RACEGROUPS` in shard k+1, and every test in no group in the first, which keeps the new tests. The two groups hold 8 and 12 tests of 103 and 102 s locally, and the first 166 tests of 43 s, so at CI's speed each shard should run about 380 to 390 s of tests, about 7.5 minutes per job with the build. The matrix stays at three shards, so the count of CI checks is unchanged. The Makefile fails a name in `RACEGROUPS` that the package does not have, a name given twice, and a matrix whose size is not the number of groups plus one. When a shard nears 15 minutes again, move tests between the groups by their times, or add a group and a shard. The nightly's jobs and `asan-engine` were well inside their limits that day: `asan-engine` took 13 and 10.5 minutes against 40, the nightly's longest `simulation-engine` shard 96 minutes against a go test timeout of 150, and `generated-engine` 17 minutes for `TestDifferential` against 40, so they are unchanged.
- **Fixed on 2026-12-19: the job `crosscheck` neared its test timeout of 20 minutes.** Its step "Test" took 617 to 957 s over five runs. Under the race detector, locally, `TestGenerated` of `drivercheck` took 509 of the module's 525 s, running its 1,919 sequences one after another at 108% of a core; the next test, `TestColumns`, took 8 s. Splitting it into shards would have lost its checks over all profiles (the totals of `TestGenerated.kinds`, the calls compared with SQLite, and the kinds that any one profile must reach), or needed a job that merges the tallies of the shards. Each sequence runs on a pair of its own from a seed of its own, so the sequences now run as parallel subtests (`TestGenerated/sequences/<profile>-<k>`), each with a tally of its own that is added to its profile's when it ends, and the checks run after all of them. The test took 60 s at `-cpu 4` and 38 s on 12 cores, and gave the same tallies for all 20 profiles and the same 64,545 calls compared as the serial run. CPU time fell too, from 547 s to about 290 s for the module, probably because each pair's instance and files are now released when its subtest ends instead of when the whole test does. The job and the count of CI checks are unchanged.
- **Fixed on 2026-12-18: `browser-test (2)` timed out after 7 minutes on pull request #348.** On the rerun its 25 planted bugs took 408 seconds. Three shards now split the core's planted bugs by index, with an estimated 197 seconds for the longest group. The other packages share one runner, keeping six jobs in all. Each test binary has 8 minutes including Chromium startup.
- **Fixed on 2026-12-18: `test-engine` timed out after 20 minutes on pull request #347.** The race detector now runs the planted bugs in three shards by index, using the matrix size as the divisor. Shard one runs the remaining engine tests separately so that every fuzz seed runs. The [measurements](../diary/2026-12-18-sum-avg-workload.md#step-7-split-the-engine-race-tests) put the longest job at about 514 seconds.
- **Seen once: CI's job `browser` hung in four packages at once.** On 2026-11-19, on pull request #63, the tests of `internal/sqlite`, `internal/sqlite/faultvfs`, `internal/core`, and `internal/sim` ran until the timeout of 30 minutes ("the program did not exit within a minute after its -test.timeout"), while the three packages after them passed. A rerun passed. The pull request did not change those packages. It was not looked into. If it comes again, the hang should give a stack, and the timeout of the job should be far shorter than 30 minutes.
- **The check of the simulator's page hangs at times, and the hang is not fixed.** CI's job `site` hung in 7 of 132 runs from 2026-11-18 to 2026-11-20, first on pull request #70: `make site-check` printed "sitecheck: the check did not end within 10m0s" and nothing else, where a check that ends takes 34 s at the median and 63 s at the most, and a rerun passed. Since pull request "Make CI faster and more reliable", the check stops after 3 minutes, and then prints the stacks of its goroutines, the requests of the page so far, and the output of Chromium. It does not print the page's console or its state: Chromium writes the console to its output only with `--enable-logging=stderr`, and the state needs `check.html` to report it, both in `internal/simulator`, which another piece of work owns. The cause is not known.
- **Fixed on 2026-11-26: the race of the counter in the store's conformance test failed on a transient error of the real bucket.** Twice in 40 failed runs of CI, `should lose no increment of a counter that racing clients swap` of `TestClient_conformance` failed against Tigris: on 2026-11-24 a swap had its connection reset ("the counter is \"29 racer-7-3\""), and on 2026-11-26, on pull request #160, Tigris answered five gets with `408 RequestCanceled` ("the counter is \"21 racer-0-3\""). Neither the SDK nor the client nor a context made the 408: the client retries nothing, its transport has no timeout, and an ended context would show as `context canceled`. A racer stopped at its first such error, and the test still wanted all 32 increments, without counting those that had succeeded. Now a racer tries a get or a swap again and gives up after 5 failures in a row, with the error, and the test checks that the counter is at least the swaps that succeeded and at most those plus the swaps whose outcome is unknown. A swap that ignores If-Match in the fake (a lost increment), one that is applied and answered as changed (a counter too large), and a get that always fails each still fail the test; a get that fails one time in ten passes.
- **The planted-bug tests stop a bug's subtest at its first seed with an unknown symptom, which can hide a later seed of the same bug in the nightly.** `TestSimulation_plantedBugs` of `internal/core` (`is.True(t, known, …)`) and of `internal/engine` (`t.Fatalf("seed %v finds the bug by another violation …")`) end the subtest of a bug at the first seed whose violations hold none of its symptoms. CI stops at the first few seeds that find the bug anyway, so this matters only for the nightly's 1000 seeds, where a second unknown symptom of the same bug shows only the night after the first is accepted. `TestDifferential` had the same effect, which hid sequence 25196 behind 16832 from 2026-11-21 to 2026-11-25 (issue #117); it now reports up to ten failing sequences. The planted-bug tests could report each such seed with `t.Errorf` and go on, in a few lines each; it was left for now, since the engine's tests were being changed on another branch at the time.
- **`TestDifferential` does not check which rows a subquery reads before its second match, so an evaluation error of a subquery that a fault drops is not seen.** Since 2026-11-30 ([subquery-rows.md](subquery-rows.md)) a subquery draws no direction: it reads forward by its access up to its second row. A path that a test forces still applies to it, but the other instance of the pair reads a write with an expression by the rules, as the instance does, so the two read its subquery alike, and the excuse of `pair.bothWays` for a subquery's evaluation error by one direction (`subqueryErrorOfOne`) is gone: a difference between the instances fails the pair. (Under `-scanall` the instance reads every row, of a subquery too, and the other by the rules, so a write with an expression may fail by one and not the other; that mode already fails so for writes with arithmetic without a subquery, see [subquery-rows.md](subquery-rows.md).) A select is read by forced paths in the other instance, and its subquery with them, which the select branches of `pair.bothWays` judge. `pair.due` still gives no due error for a row of a subquery, so a fault that drops such an error in both instances is not seen: a plant that dropped the evaluation error of a subquery's row where the statement's drawn direction was backward changed one pinned count of `TestDifferential` at its default size, and no judgement. The fix is a check of the due errors of a subquery by the rows of its access in order, up to its second match, which the model of the access can now give, since the order is the access's and not a draw.
- **The nightly's log does not show the seed of the directions of the pair's other instance, so a failure that depends on it cannot be replayed exactly.** Locally, a failing `TestDifferential` prints "an instance of the engine drew the directions of its scans from the seed …" for each instance, but the log of run 45742532324 has no such line, for a reason not found. Printing the seed would not be enough anyway: `-directions` sets the seed of every instance, also of the instance whose directions follow the sequence. A flag for the other instance's seed alone would make it replayable.
- **The nightly runs the generated checks of the engine at night sizes, but not those of several statements in a transaction (`TestConn_differential`) or of the driver (`TestGenerated` of `internal/sqlite/crosscheck/drivercheck`).** Both have fixed sizes, the same in CI and at night, so a fault that only longer runs reach shows in neither. On 2026-11-26 the failures of the walk of several statements showed only in `TestDifferential -sequences 400`. A flag or an environment variable for their number of sequences, set by `.github/workflows/nightly.yml`, would make the night reach further.
- **Open: whether the planted bugs of the engine are worth their share of `asan-engine`.** `TestSimulation_plantedBugs` is two thirds of the job's test time, and what it checks, that the simulation finds each bug, the job `test-engine` checks too. For the sanitizer it matters only for the C code it runs. Coverage of the C code, measured with gcov under the sanitizer on 2026-12-22, says that it reaches 219 lines and 159 branches of `sqlite3.c` that the engine's other tests do not, and still 58 lines and 74 branches that the tests of `internal/core`, `internal/sqlite`, `faultvfs`, and `clockvfs` do not reach either, such as `selectRefEnter` and `sqlite3BtreeIsEmpty`. It reaches no line of s4ql's own C, the binding and the VFS wrappers, that the others miss. The other packages of the job `asan` were not measured. So it stays. Leaving it out would let two shards do, for about 10 runner-minutes per run instead of about 30; a few statements in a test of the binding could reach those lines first.
