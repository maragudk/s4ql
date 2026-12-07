# Verdicts of the Fable reviewers on the open refactoring PRs (2026-12-01)

Held for Markus one unit at a time. He asked only for a judgement; ask before merging (another session's PRs).

- #223 vendoring tool: merge after fix: add `internal/sqlite/internal/vendortool/**` to both `paths` lists of `.github/workflows/sqlite-verify.yml` (workflow change: merge locally and push). Conflicts with #226 in `internal/simlint/simlint.go` (formatting; second one rebases). 31/31 checks. PRESENTED, awaiting answer.
- #226 chromium runner: merge once `bombadil` is re-run and passes (failure `figureStandsOnItsLine` on the front page, unreachable from the diff; for the site's owner). Tests capture output in `chromium.LogBuffer` (drops all but last 64 KiB): harmless today.
- #221 engine upsert dedup: merge. Nit: `docs/todo/upserts.md` line 50 says `whereNames`, should be `build.walkConditions`. 4 faults caught. Closes the todo item "second copy of the walk".
- #224 stmt orderingColumn: merge after fix (marginal; closing loses nothing): drop the `singleQuoted bool` (indexColumn rejects a string literal itself before calling the helper); put back the two comments on SQLite's behaviour.
- #225 core scan SQL dedup: merge. 28,332 scans byte-identical SQL. 3 faults caught.
- #209 core iterator error counts: merge. Catches faults main's tests miss.
- #207 format refusal tests: merge. Caveat: 10 pins are wording of protobuf-go / encoding/binary.
- #208 s3store TestGuard channels: merge. Race-free fault caught 400/400.
- #220 s3test.Server: merge once `site` job is re-run and passes (flaky: "while paused, Run moves fake time from 8733 to 8733 ms", sitecheck/check.html:1088; main's `site` also failed 2026-11-30 with other checks: may deserve an issue, belongs to the site's session).
- #218 remove sim.Free.Buggify subtest: merge (marginal gain).
- #222, #217, #219, #211, #210: reviewer b not reported yet.
- #229, #228: reviewer e running. #227, #230, #231: reviewer f running.

## Update, afternoon
Markus: "You decide on all of these". MERGED: #207 #208 #209 #218 #220 #221 #225 (main 1bbd1490). #224 closed. #223/#226 with a lander.
Reviewer b: #222 merge (conflicts with exact-write-errors in imports of expression_test.go: keep "errors", drop "context"); #217, #219, #211 merge; #210 merge after fix (BoundValue panics for a term with Subquery > 0 or Expression.Present(); WhereCases pair loop in rule.go continues for such terms).
Aside to queue: TestEngine_returning's roll-back subtest does not notice a roll back that commits (on main).
MERGED also: #223 (with workflow fix), #226 (main 72760860). Lander b on #222 #217 #219 #211 + #210 fix.
Reviewer f: #227 merge; #230 merge; #231 merge after fix: re-assert the count of "panic" lines after readersFree in rows_test.go; drop the onCloseStart hook half (conn.go, conn_test.go, export_test.go back to main); remove dead `case <-t.Context().Done()` branch.
Reviewer e: #228 merge; #229 merge after docs fix (READMEs name shared.go; shared doc comments true for both builds). Lander e on both. New PRs #232 #233 #234 with reviewer g (a0ba05c0ceedb4b7c). core-sim-io-faults builder a1620dc8791d38553 running. exact-write-errors at 375k, at review fixes.

## Evening
All first 20 done: 19 merged, #224 closed. Markus hands further Gemini PRs (after #234) to another session; I finish #232-#234 (reviewer g a0ba05c0ceedb4b7c).
#236 exact-write-errors: review in /Volumes/990/s4ql/exact-write-errors-review-2026-12-01.md; fix builder a4d91833feb5c00b8 (too-long text with a column becomes a step; roadmap wording for NULL constant in set; 3 hand cases). Then land.
#238 core-sim-io-faults: review found nothing blocking (/Volumes/990/s4ql/core-sim-io-faults-review-2026-12-01.md); finishing builder strengthens TestTx_readFails pin and lands.
Next after #238: planted bugs for the disk workload (ErrLogBroken in replay; lost tx with progress period 1), smaller page cache on some nodes, core TestSimulation in nightly.
To raise with Markus (one unit): spec "every later call returns an error that carries the cause" vs Tx.Rollback / ReadTx.Close returning nil after a stop.
Decided by lead (detail), not yet built: constant text computed like every expression without a column (once, before the access); builder after #236 lands.
Reviewer g: #232 do not merge (close); #233 merge after deleting two checkCreateIndex entries in equivalent.txt; #234 merge after pragma qualifier fix. Builder on all three. #236 with Sonnet lander; #238 lander fixing browser test.
LESSON to put in AGENTS.md memory (via memory skill): reviewer c left 60 orphaned busy loops ('while :; do :; done' x 3 per CPU, twice) running 2.5 h, load 80; killed by lead 13:35. Briefs that ask for a loaded machine must say: load with a bounded tool (e.g. a second test run), trap/kill on exit, and check 'pgrep' before reporting; lead checks uptime after each round.
