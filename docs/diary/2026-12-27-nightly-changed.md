# Diary: the nightly's planted bugs run only when something they cover has changed

The nightly runs about 610 planted bugs of the engine at 1,000 fixed seeds, most of its runner-minutes, also on an unchanged tree, where the result cannot differ. This piece of work skips them on such nights.

## Step 1: Requirements

**Author:** builder

### Prompt Context

**Verbatim prompt:** Do not rename the Rex session. Read the brief at /private/tmp/claude-502/-Users-maragubot-Developer-s4ql/86da149d-b0e9-4e3d-992a-21a072c690a1/scratchpad/handoff-nightly-changed/brief.md and carry it out.

**Interpretation:** The brief records a decision by Markus of 2026-12-27: "the planted bugs run at full size only on nights when something they cover has changed since the last run of them that passed; otherwise those jobs are skipped. The rest of the nightly runs every night." It asks for a first job that decides, with the last run that passed read from GitHub, a visible skip, an input that forces the run, at most 14 days between full runs, a table of cases with planted faults, one dispatched run that is cancelled after its decision, and the rule in `/docs/todo/ci.md`.

**Inferred intent:** Spend compute where it can find something, without ever skipping a night that could have found something.

### What I did

I read the workflows, `/.github/scripts/changes.sh`, and the packages that the two tests import, and compared the tree of each night since 2026-11-13 with that of the night before.

### Why

The set of covered paths decides whether the rule is safe, and the history says what a narrower set would gain.

### What worked

The history gave a clear answer: 14 of 45 nights had an unchanged tree, and leaving out more packages than `changes.sh` does would have skipped no night more. So the rule reuses the list of what is not code, and a new package is covered by default.

### What didn't work

My first searches with an unquoted `--include=*.go` failed in zsh with `no matches found: --include=*.go`.

### What I learned

GitHub lists a matrix job that is skipped as one job with its bare name, `asan-engine skipped`, and a run cancelled before its shards started lists each shard as `cancelled`.

### What was tricky

The API does not give the inputs of a dispatched run, so a run on `main` with few seeds would have looked like a full one. Hence the job `planted-bugs-passed`, which runs only after a full pass.

### What warrants review

Whether the list of `changes.sh` leaves out anything that a planted bug reads. Two other tests do read `docs/`, which that script says no test does; this is recorded as open in `/docs/todo/ci.md`.

### Future work

Let CI run those two tests when a document changes.

## Step 2: The decision, its cases, and the workflow

**Author:** builder

### Prompt Context

**Verbatim prompt:** As in step 1.

**Interpretation:** Build the decision as a script with tests, and wire it into the nightly.

**Inferred intent:** A wrong skip hides a fault and nobody sees it, so each reason to run must be shown by a case.

### What I did

I wrote `/.github/scripts/planted-bugs_test.sh` first, with a `gh` that answers from files, and then `/.github/scripts/planted-bugs.sh`. `/.github/workflows/nightly.yml` has the new jobs `planted-bugs`, `planted-bugs-passed`, and `workloads-core`, and the input `force`. `make test-changes` and CI's job `changes` run the new tests.

### Why

`TestSimulation` of the core ran inside a shard of the planted bugs, and must run every night, so it got the job `workloads-core`.

### What worked

Each case passes under `sh`, `dash`, and `bash`.

### What didn't work

Of 16 faults planted in the script, one passed all 46 cases: a script that looked only at the engine's jobs. No case had a failure in the core alone. It has one now, and all 16 fail.

### What I learned

A search that goes on past a failed run to an older one that passed would skip the night after a failure on the same tree. So a failed run ends the search.

### What was tricky

`changes.sh` takes an empty list of paths for a decision that cannot be made, so an unchanged tree is told apart by its hash first.

### What warrants review

The conditions of `simulation-core`, `simulation-engine`, and `planted-bugs-passed`, and the `jq` program that sorts a run into passed, silent, or failed.

### Future work

None beyond step 1.

## Step 3: The review

**Author:** builder

### Prompt Context

**Verbatim prompt:** As in step 1.

**Interpretation:** Review the change with one Claude reviewer on Opus and one codex reviewer on `gpt-6.3-astra`, with attention to any way a real change could be skipped.

**Inferred intent:** Find the wrong skip before a night does.

### What I did

Both reviewed the first commit of the branch. Neither found a way in which a change of code is skipped, and both found the same two ways in which the failure of an earlier run is lost through a rerun. I fixed both, with a case for each. A rerun of all jobs now runs the planted bugs, since its first attempt may have failed. A run from before the one that passed now ends the search if it failed in a rerun that was started later.

I also fixed smaller findings of one reviewer each. A skip now needs the deciding job to succeed, the report also waits for `planted-bugs-passed`, `FULLSEEDS` is in the one step that reads it, the test stops when it gets no temporary directory, and the header of `changes.sh` names its second user.

### Why

GitHub keeps the creation time of a run when it is rerun, and lists only the jobs of the latest attempt.

### What worked

Three more planted faults, one for each condition on reruns, each fail a case.

### What didn't work

My first table had no rerun at all, so every case passed with both holes open. After the fix, one of the earlier planted faults passed all cases: a script that trusts the order in which the API lists the runs. The rule on reruns catches the case that had failed it. Another case, with an old run listed first, fails it now.

### What I learned

Sorting by the start of the last attempt would have been wrong too, as the Claude reviewer pointed out: a rerun of one fuzz test would move an old pass ahead of a newer failure.

### What was tricky

An older failure must count only if its rerun came after the pass. Otherwise a failure that was fixed would keep the planted bugs running for 14 days.

### What warrants review

The loop over the runs in `/.github/scripts/planted-bugs.sh`.

### Future work

None.
