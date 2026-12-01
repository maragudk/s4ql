# Diary: test the public site with Bombadil, and fix what it finds

Markus: "Use the bombadil skill and fix anything you find." Bombadil (https://github.com/antithesishq/bombadil) drives a real Chromium at random through a page and checks properties in every state it reaches. This diary is of the builder that wrote a specification for the site in `/site/`, mainly the simulator page, ran it at the sizes of a desktop, a tablet, and a phone, and fixed what it found.

## Step 1: The specification, the runs, and the findings

**Author:** builder (site Bombadil)

### Prompt Context

**Verbatim prompt:** (the brief from the lead, abridged to its requirements)

> Test the s4ql public site with Bombadil and fix what it finds. [...] Scope: the site in `site/`, served locally with `make site-serve`: mainly the simulator page [...] and the front page `site/index.html`. [...] Write properties that should always hold, for example: no uncaught errors or console errors; no horizontal overflow at any viewport; the page never ends up halted or stuck except by its documented halts (e.g. "S3 is full"); controls' disabled states agree with the page's state (no enabled control that does nothing, e.g. Run while busy); after Reset the page is back to its initial state; nothing outside text fields is text-selected; the stick figure always ends on a frame line, inside the viewport horizontally, never stuck mid-air or invisible after its animations finish; keyboard shortcuts never fire while typing in the SQL box. Read page.js to find more invariants the code promises in its comments. [...] For each violation: reproduce from the trace, decide whether it is a real bug in the page or a too-narrow property, fix real bugs in the page (with the smallest correct change, in page.js's comment style), and where it fits add a regression check to the site check (`internal/simulator/sitecheck/check.html`). [...] Keep the Bombadil specification in the repo next to the site check [...] with a Makefile target to run it, but do not add it to CI [...] If a finding needs a product decision (a behaviour change Markus would notice), don't change it; report it instead.

**Interpretation:** a specification of properties drawn from the comments of `/site/simulator/page.js`, custom actions that reach the parts of the page that Bombadil's default clicks do not (keys, the box for SQL, drags and pokes of the figure, viewport changes, long skips of fake time), runs until no property is violated, and small fixes with regression checks.

**Inferred intent:** find the bugs a visitor could hit that the scripted site check does not, without growing CI.

### What I did

Read `/site/simulator/page.js` whole, the markup of `/site/simulator/index.html`, and the helpers of `/internal/simulator/sitecheck/check.html`. Unpacked the npm package `@antithesishq/bombadil@0.8.0` in the scratch directory to read its type declarations (there are no JS sources in it): actions are `Click`, `PressKey {code}`, `TypeText`, `MouseDrag {from, to, steps, delayMillis}`, `SetViewport`, `ScrollUp/Down`, `Back`, `Forward`, `Reload`, and custom actions.

Wrote `/internal/simulator/sitecheck/bombadil/page.ts`, one extractor of everything the properties read, and `/internal/simulator/sitecheck/bombadil/spec.ts` with the properties and one weighted action generator, and added `make site-bombadil` to `/Makefile`. Served the site with `make site-serve SITEADDR=127.0.0.1:8391` and ran Bombadil against it with `--exit-on-violation`, fixing either the property or the page after each violation.

Properties kept: Bombadil's four defaults (no uncaught exceptions, no unhandled rejections, no console errors, no HTTP errors); `noHorizontalOverflow`; `noSelectionOutsideFields` (simulator page only, as the front page is a document); `spacePlaysAndPauses`; `onlyDocumentedHalts` ("S3 is full." and the memory stand-in); `haltedTakesOnlyReset`; `playOnExactlyWhenReady`; `runOnExactlyWhenItSends`; `playingMovesTime`; `pausedStatementAnswers`; `resetStartsOver`; `keysAreTheBoxsWhileTyping`; `figureStandsOnItsLine`; `figureComesToRest`.

### Why

Bombadil's default actions alone spent most of a minute clicking Sound and the links of the header, and never dragged the figure or typed in the box, so the page's own controls, keys, statements, figure moves, viewport changes, and skips of fake time are custom actions with weights.

### What worked

- The first runs found two real bugs within minutes, and the properties' too-narrow versions showed up just as fast and were easy to tell apart.
- Canary properties (`always(() => !reached)`) in a scratch spec that re-exports `spec.ts`, run without `--exit-on-violation`, told which states a run reached, because the trace does not keep the extractors' values. A 3 minute run reached playing, a pending and a waiting statement, typing in the box, the figure carried, lifted by a poke, through both portals, 100 commit objects, the phone size, and, once `skipLong` existed, "S3 is full.". The memory halt (24 h of fake time) was not reached.
- Final runs with the fixes, 8 minutes each at 1280x900, 390x844, 844x390, and 768x1024 in parallel, and 3 minutes each from the front page at 1280x900 and 390x844: no violations. Before the last fix, 10 minutes at each of the four sizes were clean too.

### What didn't work

- The first run with a specification halted the page at once with "The engine did not load.simulator engine: ReferenceError: window is not defined at http://127.0.0.1:8391/simulator/engine/sqlite3.js:1:1 at .../engine/worker.js:75:5". Bombadil instruments scripts for coverage by default (`--instrument-javascript files,inline`), and its instrumentation of `sqlite3.js` refers to `window`, which the engine's Worker lacks. `--instrument-javascript inline` avoids it; the page has no inline scripts, so the runs have no coverage guidance.
- `export const page = extract(...)` failed with "Error: export \"page\" is of unknown type (object): ExtractorCell"; a specification may export only properties and actions, hence the module `page.ts`.
- Extractors and custom-action handlers run in the page: a module constant used inside one is not defined there.
- `MouseDrag` from a point with a negative coordinate ended the run with "Error: failed to convert generated action from `exploring`: value must not be negative".
- `bombadil trace FILE --json` gave no extractor values for the states, so the coverage questions went to the canaries above.
- My first commit message had backticks inside a double-quoted `git commit -m` run through the shell, which ran `make site-bombadil` as a command substitution for nine minutes. Commit messages now go through `git commit -F`.
- Too-narrow properties that Bombadil reported, each fixed in the property: the page's fake time after Reset is the engine's first event, not 0 (the site check also allows under 1000 ms); the box keeps its text over a Reset, so its status may say that the text is too long; Reset switches Play off while it runs without the engine leaving `ready`; the requests have no target until the engine is ready; the figure's box is wider than its pose, so it is the pose's pixels that must lie inside the frame.

### What I learned

- Findings, with their verdicts:
  1. **Run stayed on during a Reset (real, fixed).** `reset()` called `drawControls()` but not `drawBox()`, so Run kept its state while the new session started, and a click did nothing (`runSQL` returns while `resetting`). Fix: `drawBox()` after `drawControls()` in `reset`. Regression check: right after the click on Reset, every control of the session is off.
  2. **A resize during the figure's fall left it off its frame (real, fixed).** Found at a change from 768 to 390 px wide during a fall: `dancerRestage` returned early while the figure fell, so the landing used the frame's width from before, and the figure ended past its frame, 12 px past the right edge of the viewport in the run that found it, and 300 px left of its frame in the site check without the fix. Fix: a fall whose frame changed width ends on its line at once, standing, re-measured. Regression check: from 1280 to 390 px while the figure falls onto each frame.
- Not changed, theoretical or a product decision: Turbo is off on a halted page though it would work (a decision about the halted page); the switch button of the instance that already gets the requests is on but does nothing, as a pressed toggle of a group; a statement on its way when the page halts says "Waiting for the answer" under the failure box; a resize during a press that has not yet moved, or while the figure is carried, is measured only at the drop; the old log stays visible for the moment a Reset takes.

### What was tricky

- The ResizeObserver of the frame that a drop lands on sends a first notice right after `observe`. My first fix of finding 2 ended every fall in that notice, so a drop onto another frame no longer fell. The self-review caught it (step 2).
- `edit` replacement strings in the REPL turn `$$` into `$`: an edit of the Makefile recipe broke every `$$` of make. It is now written by slicing.

### What warrants review

- `dancerRestage` in `/site/simulator/page.js`: the fall goes on when the frame's `clientWidth` equals `walker.width`, the width that `dancerStage` measured at the drop.
- The checks in `landing` and the Reset step of `/internal/simulator/sitecheck/check.html`.
- Run `make site-check`, and `make site-bombadil BOMBADILOUT=/Volumes/990/s4ql/<branch>` for the Bombadil runs (2 minutes per page and size by default).

### Future work

- Whether `make site-bombadil` runs in CI or on a schedule is for Markus.
- The memory halt is not reached in a run of a few minutes.

## Step 2: Self-review

**Author:** builder (site Bombadil)

### Prompt Context

**Verbatim prompt:** (from the builder's instructions) "Use the code-review skill for the first phase -- invoke it rather than reviewing inline; it dispatches competing reviewers over your diff."

**Interpretation:** two competing reviewers over the diff against `origin/main`, and fixes for what they agree on or what is serious.

**Inferred intent:** catch what the author misses before the pull request.

### What I did

Two reviewers read the diff. Both found, independently:

- **Serious, the fix of finding 2 cut every fall onto another frame short:** the first notice of the ResizeObserver after `dancerStage` observes the new frame. One reviewer measured it in headless Chrome: a drop of 200 px landed in one frame, standing, where `origin/main` fell for about 320 ms. Fixed as above, by the width. New check: every drop above a line falls in `eek` and lands in a `crouch`, from the poses that a MutationObserver records, which a slow machine cannot break. With the guard taken out, the site check fails with "FAIL at 1280 px, the stick figure let go above a line falls to it and lands in a crouch (requests: eek stand | node a: eek stand | ...)". The resize check now also asserts that the figure falls after the drop.
- **`keysAreTheBoxsWhileTyping` could fail on a click of the switch that is still on its way** when a key follows: the property now holds only while the switch is on.
- **`pausedStatementAnswers` failed on a halt with a statement on its way:** a halt now satisfies it.
- **Unused fields in `page.ts` and a comment promising an empty log after Reset:** removed.
- **`make site-bombadil`** could test another tree's server on a taken port and loop for ever if `serve` died: it now refuses a taken port, checks `kill -0` in the wait, keeps Bombadil's exit code, and quotes the directory. Its comment says to put the traces on a disk with room.
- **Comments naming callers or the page's internals**, and constants used once (`HALTS`, `KEYS`, `VIEWPORTS` inlined; `STATEMENTS`, `CONTROLS`, and `figureMoves` kept, as long lists with names).

### Why

The page's figure is a toy whose whole point is the animation; a fix that removed its fall would have been a regression worse than the bug.

### What worked

The check that records poses tells the two kinds of landing apart without any timing.

### What didn't work

Nothing beyond the regression that the reviewers found.

### What I learned

The wall-clock bounds of `eventually(...).within(...)` are inherent to Bombadil's properties; they are why the specification is not in CI, where the site check's rule against timing holds.

### What was tricky

Telling the ResizeObserver's first notice from a real resize: the frame's width is the one thing that changes in the second and not in the first.

### What warrants review

The same as step 1.

### Future work

None beyond step 1.

## Step 3: The specification in CI and the nightly

**Author:** builder (Bombadil in CI)

### Prompt Context

**Verbatim prompt:** (the brief from the lead, abridged to its requirements)

> Put the site's Bombadil run into CI and the nightly for s4ql. [...] Markus agreed to: (1) a CI job on pull requests, like the short fuzz jobs (30 s FUZZTIME), and (2) a long run in `.github/workflows/nightly.yml`, ten times longer, that fails and opens/updates the nightly's issue like the long fuzz runs do. Requirements: 1. First make every property robust to a slow, loaded runner: no property may fail because the machine is slow. Rewrite time-bounded properties to ones a slower machine cannot break [...] or drop them if they can't be made so [...] 2. CI job `bombadil` in `.github/workflows/ci.yml`: gated by the `changes` job [...] Installs Bombadil pinned to a version [...] prefer a checksum-verified download [...] 3. Nightly: a job running the same at ten times the budget, wired into the nightly's existing failure/issue mechanism [...] 4. Keep `make site-bombadil` working locally with a budget variable (like FUZZTIME), used by both CI and nightly. 5. Update comments in the workflow files in their existing style. No README changes.

**Interpretation:** take the specification of steps 1 and 2 into CI and the nightly, after taking every bound on Bombadil's clock out of it.

**Inferred intent:** a regression on the site is caught on the pull request that makes it, and never a false failure that teaches people to ignore the job.

### What I did

- **Properties.** Three properties and one action had bounds on wall time. `playingMovesTime` (`eventually(...).within(10, "seconds")`) and `figureComesToRest` (the same) now read a new extractor `watch` in `/internal/simulator/sitecheck/bombadil/page.ts`, which leaves a loop of `requestAnimationFrame` in the page on its first state and counts, in the page's own frames and ms, how long the page has played with fake time standing still and no command on its way (`data-busy`), and how long the figure has not been at rest. Each property fails only past 600 frames and 10 s both. A slower machine draws fewer frames, and each frame of the page starts a step of playback when none is on its way and lets the figure's animations, which go by `performance.now()`, end; so slowness only makes the frame count grow slower. `pausedStatementAnswers` (`within(15, "seconds")`) became `pausedStatementOnItsWay`, a check of each state: a paused page's pending statement either says why it waits or has a command on its way to the engine. `resetAndWait` gave up after 10 s and then `resetStartsOver` failed; it now waits for Reset to come back on, up to 60 s a wait, and `resetStartsOver` judges only a Reset that has ended.
- **Hermetic runs.** The default properties of Bombadil are now copies in `spec.ts` that judge only pages of the site, and `noHorizontalOverflow` too; `make site-bombadil` runs Chrome through a script with `--host-resolver-rules="MAP * ~NOTFOUND, EXCLUDE 127.0.0.1, EXCLUDE localhost"`, so a link off the site lands on `chrome-error://chromewebdata/` and the analytics script of usefathom.com never loads.
- **Makefile.** `BOMBADILTIME` is the budget a run; new `BOMBADILFLAGS` (CI passes `--no-sandbox`). A failed run prints the end of its log and the last 60 steps of `bombadil trace`, and hard-links its log and trace into `BOMBADILOUT/failed`, which is cleared at the start. A run that ends with `Error: timed out waiting for response for ...` runs again, up to three times in all.
- **CI and nightly.** `/.github/scripts/install-bombadil.sh` downloads the x86-64 Linux binary of v0.8.0 and checks it against the SHA-256 that GitHub gives as the asset's digest (`d9d1d283...`, which I also computed from a download). The CI job `bombadil` runs when `needs.changes.outputs.site != 'false'`, as `site` does, restores `site-wasm`'s cache and saves none, runs 30 s a run, and uploads `failed/` on failure. The nightly job runs `BOMBADILTIME` from a new input `bombadiltime` (default 5m), and `report` needs it.

### Why

The site check in `/internal/simulator/sitecheck` already follows the rule that a test must not depend on timing; Bombadil's `within` is wall time on Bombadil's clock, which is the side a loaded runner breaks.

### What worked

- The extractor runs in the page's main world: a probe showed `typeof state.window.s4qlPage === "object"`, and a counter of `requestAnimationFrame` left by the extractor kept counting across states (368 frames by 9.8 s).
- In an idle 60 s run the longest restless stretch of the figure was 50 frames and 850 ms, and the longest stall of playback 1 frame, far under the bounds.
- Local runs of the CI size (`make -o site site-bombadil BOMBADILTIME=30s`, 8 runs of 30 s, 241 s in all): runs 1 to 4 idle, 5 to 7 and 16 with `yes` on all 10 cores, 8 to 15 and 17 with `yes` on all cores and make under `taskpolicy -b`. Under that throttle a run of the simulator page reached about 150 states against about 2,000 idle, and no property was violated in any run. The nightly size (`BOMBADILTIME=5m`, all eight runs, 41 minutes) passed beside the CI loop.
- On the pull request the job `bombadil` passed in 4 min 20 s, the eight runs taking 30 s each.
- A nightly dispatched on the branch (`gh workflow run nightly.yml --ref <branch> -f fuzztime=10s -f seeds=10 -f bombadiltime=5m`, run 46474186796) ran its job `bombadil` for 40 min 19 s and passed. Its jobs `simulation-engine` failed only because 10 seeds find some planted bugs "too rarely", as the small input made them; its `report` job runs only on main.

### What didn't work

- The first nightly-sized run failed after 28 s: `noHttpErrorCodes was violated: ... responseStatus = 503`, on `https://github.com/maragudk/s4ql/blob/main/docs/spec.md`. A click on the figure at (195, 826) landed on a link under it, Bombadil followed it off the site, and GitHub answered 503. The runs depended on the network; hence the resolver rules and the properties that judge only the site.
- The first resolver rule, `MAP * ~NOTFOUND`, also failed the server's own address: "Error: no actions available" with the only state at `chrome-error://chromewebdata/`. `EXCLUDE 127.0.0.1, EXCLUDE localhost` fixed it.
- On macOS no Chrome is on PATH, so `$(for c in ...; do command -v $c && break; done)` exited 1 and broke the `&&` chain before anything ran; it now ends in `; true`.
- Run 8 of the throttled runs failed with "Error: timed out waiting for response for Target.createTarget" at the last of its eight runs: Bombadil gives each command to Chrome 5 s (`lib/cdp/src/conn.rs` of Bombadil, not configurable), and a starved Chrome did not start within it. Hence a retry. With one retry, throttled run 13 still failed: Chrome missed the deadline on `DOM.enable` at the front page at 1280x900, which the retry passed, and then twice in a row at the front page at 768x1024 (`Browser.setDownloadBehavior`, then `CSS.enable` after "websocket worker died: WebSocket protocol error: Connection reset without closing handshake"). So a run now gets three tries. Two more throttled runs then failed with errors the first pattern did not match: "Error: failed enabling request interception ... Caused by: timed out waiting for response for Fetch.enable" (run 14) and "Error: timed out while waiting for chrome/chromium to log 'DevTools listening on ...' message" (run 15), so the retry now matches `timed out (waiting for response for|while waiting for chrome)` anywhere in the log of a run that exits 1. A violation exits 2 and is never run again. None of these failures was a violation of a property; a Chrome that misses a deadline three times in a row still fails the job. This throttle is far harsher than a runner: Chrome at background QoS behind ten spinning processes of normal priority.
- In the REPL, `running()` filtered by the text of a snippet aborted the script that asked, whose own snippet held the same text.

### What I learned

- Bombadil 0.8.0 does not report an `eventually` that is still open when the run ends (`stop_default` in `lib/bombadil-ltl/src/stop.rs` is only used in its tests), so an `eventually` without `within` can never fail a run: it is no way out of a time bound.
- Bombadil captures a state after the page's next animation frame (`lib/bombadil-browser/src/browser/quiescence.rs`), and evaluates extractors in the page's main world, so an extractor can leave instrumentation behind.
- A command to the engine can take long on an idle machine: a canary saw `data-busy` for 5.8 s (an advance of fake time from `skipLong`), so no bound on a command or on a Reset that a loaded runner cannot break would end inside a run of 30 s or 5 min.

### What was tricky

- Telling which liveness can be kept. Fake time standing still while playing and a figure that never comes to rest are measured by the page's own frames; an engine command that never comes back and a Reset that never ends are not, since a slower machine makes them take longer, without limit.

### What warrants review

- `watch` in `/internal/simulator/sitecheck/bombadil/page.ts`: the condition of a stall (`playing`, not `busy`, Reset on, no failure, `data-t` unchanged since the last frame), and the start of the counts over on `pageshow` with `persisted`.
- The recipe of `site-bombadil` in `/Makefile`: the Chrome script, the retry, and `failed/`.
- The jobs `bombadil` in `/.github/workflows/ci.yml` and `/.github/workflows/nightly.yml`.

### Future work

- Dropped without replacement: a bound on an engine command that never comes back (`busy` for ever while playing or with a paused statement), and on a Reset that never ends. The self-review raised both; neither has a bound that slowness cannot break.
- Raise `VERSION` and `SHA256` in `/.github/scripts/install-bombadil.sh` together when Bombadil is upgraded.
