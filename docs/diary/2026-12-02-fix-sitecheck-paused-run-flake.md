# Diary: fix the flaky check of Run while paused in the site check

The CI job `site` (`make site-check`) failed now and then on pull requests whose diff could not reach it, with the check of `/internal/simulator/sitecheck/check.html` that says "while paused, Run moves fake time from 8733 to 8733 ms, just past the answer at ... ms, and the page stays paused". The task is to find the cause from evidence, fix it where the fault is (the check or the page), and prove the fix, without a retry, a sleep, or a longer timeout.

## Step 1: The brief

**Author:** builder (fix/sitecheck-paused-run-flake)

### Prompt Context

**Verbatim prompt:** Fix a flaky check in the repository maragudk/s4ql (Go; an SQL engine on object storage, with a public site in `site/` that has a simulator page running the engine in the browser). [...] The CI job `site` (`.github/workflows/ci.yml`, about line 594; it runs the Makefile's `site-check`, see the Makefile from about line 338) fails now and then on pull requests whose diff cannot reach it. The failing check's message is `while paused, Run moves fake time from 8733 to 8733 ms, just past the answer at ... ms, and the page stays paused`. It comes from `internal/simulator/sitecheck/check.html`, about line 1482 [...] Note that the two times in the message are equal: fake time did not move at all between the check's reading of `t0` and its reading after Run. [...] 1. Find the cause, not a retry. [...] 2. Reproduce it locally if you can [...] 3. Decide where the fault is [...] 4. Prove the fix [...] 5. Run the whole `site-check` many times after the fix (at least 50, part of them under bounded load) and report the count and the result.
**Interpretation:** Read the failed CI runs of the job `site`, find what the check races with, fix the check if it assumes something the page does not promise, or the page if Run while paused can really do nothing, then prove it with a forced failure, a planted fault, and repeated runs.
**Inferred intent:** Stop the job `site` from failing at random on unrelated pull requests, without losing what the check guards.

### What I did
Read the brief, AGENTS.md's rules on timing in tests, and set up the branch `fix/sitecheck-paused-run-flake` from `origin/main`.

### Why
To start from the requirements before touching the check.

### What worked
Nothing to report yet.

### What didn't work
Nothing yet.

### What I learned
Nothing yet.

### What was tricky
Nothing yet.

### What warrants review
Nothing yet.

### Future work
None yet.

## Step 2: Find the cause, force it, and fix the check

**Author:** builder (fix/sitecheck-paused-run-flake)

### Prompt Context

**Verbatim prompt:** (as in step 1)
**Interpretation:** Go from the CI logs to the race, prove it, and fix it where the fault is.
**Inferred intent:** A check that fails only when the page is wrong.

### What I did
Listed the last 40 failed runs of the workflow CI with `gh run list --workflow CI --status failure --limit 40`, and the first attempts of the runs since 2026-11-29 that were run again (a rerun that passes hides the failure from that list). The check of Run while paused failed three times: run 46610829481 attempt 1 on `refactor/s3test-fake-server` (PR #220, "from 8733 to 8733 ms, just past the answer at 8733 ms"), run 46669738124 attempt 1 on `refactor/core-openconn-pragmas` ("from 5966 to 5966.4 ms, just past the answer at 5966.4 ms"), and run 46670346946 on `main` ("from 2815 to 2815.656728 ms, just past the answer at 2815.656728 ms"). Each time only the second of the two checks that `make site-check` runs failed, and only in this one line. The other failures of the job `site` in those 40 runs have other causes: the stick figure's portal checks on 2026-11-30 failed in all three runs of one branch and on `main` after it, deterministically, so a fault of that work; the sideways scroll at 320 px on 2026-11-27 on one branch; and the runs of 2026-11-19 and 2026-11-20 ended in a hang of about ten minutes without a failed check, before the check restarted Chromium.

The three messages say it: in every one the time after Run equals the answer's time, and differs from the time before as the check read it by less than a ms. The time before was printed floored, so 5966 and 2815 may well have been 5966.4 and 2815.656728 already, the times that playback had left: most likely fake time did not move at all in any of the three. The check read the time before from `data-t`, which `/site/simulator/page.js` writes in `draw()` as `Math.floor(t)`, and demanded `p.t > t0`. Run on the paused page sends the action `sql` and then a step that advances until the box's answer (`untilBox` in `/internal/simulator/live.go`). The simulator's scheduler gives half of the points where a task lets others run no delay at all (`jitter()` in `/internal/sim/sim.go`), so a select that the cache serves can end within a ms of Run, or at the very time of Run, and then the floored `data-t` does not move. The page is right: it moved fake time to just past the answer. The check was wrong.

I forced it by setting `Jitter: 0` in the live session of `/internal/simulator/live.go` (temporarily). With the old check, `make site` and one `go run -tags s4ql_browser ./internal/simulator/sitecheck -root site` failed with `FAIL while paused, Run moves fake time from 4416 to 4416.3 ms, just past the answer at 4416.3 ms, and the page stays paused` and nothing else. With the fix and the same forcing it passed: `ok   while paused, Run moves fake time from 8166.8 to 8166.8 ms, just past the answer at 8166.8 ms, and the page stays paused`, which is the zero-time shape of PR #220's failure. Then I removed the forcing.

The fix, in `/internal/simulator/sitecheck/check.html`: read the time before and after exactly from `window.s4qlPage.t`, and demand that the answer came at or after the time before Run, at or before the time after, and less than 1000 ms before it, with the page paused. When there is no answer the check now ends with an error after the failed line, because the statement on its way keeps Run disabled and the next statement of the box would wait for it until the timeout of three minutes, which prints no lines of the check.

To show that the check still catches a real fault I planted one in the page: the paused page's step until the answer advanced by 0 instead of `MAX_ADVANCE`. The check failed with `FAIL while paused, Run moves fake time from 8279.716066 to 8279.716066 ms, just past the answer at null ms, and the page stays paused`, followed by `FAIL the check could not go on: Error: the statement of Run has no answer (Still waiting for the answer. Play to let time move.)`. Then I removed the plant.

### Why
AGENTS.md: a test must not depend on timing, and passes or fails for the same reason on every machine. The fix waits for nothing new: it only stops reading a rounded time.

### What worked
The messages of the three failures held the whole cause once read side by side. Setting the jitter to zero made the failure certain without touching the page or the check.

### What didn't work
The first plant without the throw hung: `sitecheck: the check did not end within 3m0s`, with no lines of the check, because the next `p.sql` waited for Run to be enabled again. A second plant, the step advancing the whole `MAX_ADVANCE` instead of until the answer, hung the same way somewhere later in the check (also `the check did not end within 3m0s`), so it shows nothing about this line, and I left it.

The first try at running a compound command with git in it was refused by the worktree's guard: "this command names git in a form too complex to verify that it stays inside the worktree". Plain separate git commands work.

### What I learned
`data-t` is whole ms on purpose for a reader, so a check that compares times across a short step reads `s4qlPage.t`. `gh run list --status failure` misses failures that a rerun turned into a pass; the first attempt's jobs are under `repos/<repo>/actions/runs/<id>/attempts/1/jobs`, and `gh run view <id> --attempt 1 --log-failed` gives their logs.

### What was tricky
The brief's message ("from 8733 to 8733") looked like time not moving at all, which hinted at a page that did nothing. Only with the other two messages did it show as time moving by less than the rounding, and with the zero-jitter run that it can also be exactly zero.

### What warrants review
The new condition in `sqlBox` in `/internal/simulator/sitecheck/check.html`: that it still fails for a page that does not move time to the answer, moves it too far, or plays. The throw after the failed line.

### Future work
None.

## Step 3: Self-review and repeated runs

**Author:** builder (fix/sitecheck-paused-run-flake)

### Prompt Context

**Verbatim prompt:** (as in step 1)
**Interpretation:** Review the diff with two competing reviewers, address what they find, and run the whole `make site-check` at least 50 times, part of them under load.
**Inferred intent:** Hand in a fix that is checked, not only argued.

### What I did
Ran the code-review skill: two reviewers on the diff, read-only. Both confirmed the cause and found no order of events under which the new condition fails on a correct page: the page's `t` only comes from answers, `take` sets `t` before it reads the events, `pump` chains the step until the answer synchronously so `p.sql` cannot return between the action and that step, and `runSQL` clears `box.result` in the click. One reviewer measured it with a throwaway Go test over the overlay, outside the worktree: with the page's settings, 2,000 seeds and 5 selects of the box each, 67 of 10,000 selects moved fake time not at all and 10 by less than a ms, so the old condition failed in 73 of 10,000, about 0.7 % a select, which fits a job that runs the check twice and failed now and then.

Both flagged the new comment for naming the simulator's scheduler and its yields, which sit behind the page; I reworded it to say only what the check relies on: data-t is in whole ms, and the answer may come at the fake time of Run or less than a ms after it. Both suggested, as optional, keeping what the old condition showed by the way, that data-t follows Run; I added `p.t === Math.floor(to)`, which cannot flake because `draw()` runs after every answer before the page says it is idle.

Then ran `make site-check` in loops, each on its own copy of the site under `/Volumes/990/s4ql/fix-sitecheck-paused-run-flake/`, two loops of 25 in parallel and a third of 8 beside them, so that every run was under the load of the others (the machine's load average was between 5 and 10 on 10 cores). Of the 58 runs, 56 passed, with every one of their 112 lines of the paused Run ok; a passing run took 154 s on average, for two checks and the builds. After the loops, with the final check, I repeated the proofs: forced with `Jitter: 0` it passed with `ok   while paused, Run moves fake time from 8816.2 to 8816.2 ms (shown as 8816), just past the answer at 8816.2 ms, and the page stays paused`, and with the step until the answer advancing by 0 it failed with `FAIL while paused, Run moves fake time from 4975.367145 to 4975.367145 ms (shown as 4975), just past the answer at null ms, and the page stays paused` and the error after it. Both changes were removed again, and the site rebuilt from the clean tree.

### Why
The brief asks for a review before handing in, and for runs that show the flake gone.

### What worked
The reviewers' findings agreed, and none was about behaviour.

### What didn't work
Nothing failed in review. Two of the 58 runs ended in sitecheck's own timeout, `sitecheck: the check did not end within 3m0s`, with no line of the check, since a timeout prints only the goroutines, the page's requests, and Chromium's output: run A 12 in the first check after the page's third load, which is in `database`, where the check skips fake time until the cap of 2,000 commit objects; and run B 18 in the second check, after the first load and before the second, after its first check had passed with the paused Run ok. Neither shows whether the page hung or was only slow under three checks at once, and neither can come from this change, which only reads values in `sqlBox` and at worst ends the check with an error at once. No run in CI's logs that I read ended in this timeout.

### What I learned
A reviewer can measure a rate in seconds with `go test -overlay` and a throwaway test, where the site check takes minutes a run.

### What was tricky
The loops compile `check.html` at every run, so the edit after review reached them mid-way: the first runs of the two loops of 25 used the condition without `p.t === Math.floor(to)`.

### What warrants review
That the two timeouts are left alone: they may be slowness under load, or another, rarer hang of the check.

### Future work
If the timeout shows up in CI, it needs the check's lines on a timeout to say where it stood; today a timeout prints none of them.
