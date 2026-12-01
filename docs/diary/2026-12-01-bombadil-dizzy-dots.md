# Diary: the figure's line property and its landing after a resize

CI's job `bombadil` failed once (run 46705926413, attempt 1) on `figureStandsOnItsLine` in
`/internal/simulator/sitecheck/bombadil/spec.ts`: left 27.28 against frameLeft 30.72, with a portal
open, at 768x1024 after a resize from 1280x900. An investigator had found two causes, and this step
fixes both: the property measured the dots of the dizzy poses as part of the figure, and the landing
spot of a trip through the portals went stale when the page changed width while the figure was away.

## Step 1: measure the body, and re-clamp the landing spot on a resize

**Author:** builder (sub-agent)

### Prompt Context

**Verbatim prompt:**

> You are fixing two small things in the s4ql repository's simulator page (site/simulator) and its Bombadil spec (internal/simulator/sitecheck/bombadil). [...]
>
> ## Task 1: the property measures the body, not the dots
> - In page.js's `dancerPose` (~1268, next to where `data-pose` is set), publish the pose's body columns on the element, e.g. `dataset.cols = l + " " + r` from `dancerPath(name)`.
> - In page.ts, compute the figure's left and right from those columns (left = box left + px * l, right = box left + px * (r + 1), matching how the clamps count columns) instead of from getBBox(). Keep the rest of the property as it is. Choose the exact names and form yourself.
> - Acceptance: (a) the repro at 768x1024 no longer produces a violating sample through the whole arrival animation; (b) the property still catches a real fault: plant one (e.g. offset the clamp in `dancerPlace` or `span()` by a few grid pixels so the body really overhangs the frame), show the property fails on it, then remove the plant. Say in your report how you showed (b).
>
> ## Task 2: the landing spot follows a resize while the figure is away
> - When the frame changes width while the figure is away, `w.to`, picked in `dancerBack` (~1709) at the old width, goes stale: `dancerRestage` returns early while `dancer.away` is set (~1468). The returning portal and the fall are then placed at the old position, in the repro at x = -113, off the left of the viewport, and the figure snaps to the clamped spot on arrival.
> - Fix it so that a resize while the figure is away re-clamps the landing spot to the frame's current line (the investigator suggested, in `dancerRestage` while away in the "open" or "in" phase, `dancerStage(w.frame, stretch(w.frame), false)` followed by a clamp to `span()`; verify that against the code, and pick what is right, including what happens if the portal is already open when the resize comes).
> - Acceptance: with repro-resize.js, the returning portal is drawn within the viewport and within the frame's line, and the figure lands where the portal is, without a jump. If an existing property in spec.ts can reasonably cover "the portal is on-screen", consider adding it; don't add one that is flaky or depends on timing.

(The brief's background, its list of checks, and its instructions on the report are left out above; the
two tasks are verbatim.)

**Interpretation:** publish the body's columns from the page and measure them in the spec, and make a
resize while the figure is away move its landing spot onto the line, each shown with the
investigator's deterministic repro, plus a planted fault that the property still catches.

**Inferred intent:** remove a false alarm from CI's Bombadil job without weakening the property, and
fix the real (if cosmetic) bug that the investigation turned up on the way.

### What I did

Task 1 (commit ae633f15): `dancerPose` in `/site/simulator/page.js` sets `data-cols` on `#dancer` to
the first and last column of the pose's body, `l` and `r` of `figurePath`, which leave out the dots.
`/internal/simulator/sitecheck/bombadil/page.ts` takes `left = box left + px * l` and
`right = box left + px * (r + 1)` from it, in place of the path's `getBBox()`, falling back to the
whole grid, `[0, 14]`, as the old code fell back to `{x: 0, width: 15}`.

Task 2 (commit 3c9c8044): `dancerRestage` no longer returns while the figure is away; it calls a new
`awayRestage`, which does nothing before `dancerBack` has chosen the line (`w.frame` is null in the
phases hang, out, and gone) or when the frame is not shown any more (left to `dancerArrive`, as
before), and otherwise measures the line with `dancerStage(w.frame, s, false)` and clamps `w.to` into
`landing()`, a new helper that is the span `dancerBack` already used for its pick. `dancerBack` also
moves the ResizeObserver onto the chosen frame when a portal opens, so that a change of that frame's
width without a window resize, such as a scroll bar coming or going, is heard too; `dancerArrive`
moves it there anyway when it lands.

Both acceptance checks ran in a script of my own in the session's scratchpad (not committed),
adapted from the investigator's repro-logs.js and repro-resize.js: it pins `Math.random` inside
`dancerBack` to the line of `.logs`, drops the figure below every line, and samples every animation
frame both the old measurement (bbox) and the new one (`data-cols`), the returning portal's drawn
pixels, and where the figure falls and lands. It ran through `playwright-cli run-code` against the
worktree's site, served on 127.0.0.1:8398.

### Why

The page keeps the dots out of `l` and `r` on purpose (the comment in `figurePath`: "The dots are in
the air, and need not be over the line"), and every clamp, in `span()` and `dancerPlace()`, uses only
the body. The property has to measure what the page promises, or it fails whenever Bombadil samples a
dizzy pose at a line's end. The dots are above the frame, so they can never widen the page.

For Task 2, re-clamping is the smallest change that keeps the chosen spot when it is still on the
line, and the portal's `place` and the fall in `away()` both read `w.to` on each frame, so an open
portal and a figure already falling follow the new spot at their next frame.

### What worked

- Baseline at 768x1024, landing at the left end of `.logs`: 32 samples fail by the old measurement
  (every dizzy sample, e.g. dizzy at left 28.28 against frameLeft 30.72) and none by the new one,
  through crouch, dizzy, dizzy2, and the stand after; the least margin to the frame's left is 1.56 px.
- Acceptance (b), twice. A plant in `span()` (`- 3` on the lower end) fails all 96 samples after the
  arrival in the script (crouch at left 26.28 against frameLeft 30.72). A plant in `dancerPlace`
  (`walker.x = hi + 6`) failed `make site-bombadil BOMBADILSIZES=768x1024 BOMBADILTIME=30s` in its
  first state, with the real page.ts and spec.ts: `figureStandsOnItsLine was violated`, right
  748.28 against frameRight 737.28. Both plants were removed; neither was committed.
- Task 2 before the fix, resizing from 1280x900 to 768x1024 in phase open and in phase in: the
  returning portal was drawn at x = -109 to -67, the figure fell at -103, and it landed at 26. After:
  the portal at 19 to 61, the figure falling at 25, landing at 26 (the 1 px is rounding), in both
  phases; no portal sample left the viewport.

### What didn't work

`git checkout site/simulator/page.js`, run to remove the first plant, also threw away the uncommitted
Task 1 edit in the same file. I redid it and committed Task 1 before planting again. Planting in
uncommitted files is a trap; commit first.

A first attempt to make both Task 1 edits with one Python heredoc in Bash was refused by the
worktree's guard: "this command is too complex to verify that it stays inside the worktree". The
Edit tool did it.

### What I learned

- The figure in its frame is placed with a transform in grid pixels relative to the frame, so a
  resize moves it with the frame at once; the portals are fixed to the viewport and placed only in
  `portalsOn`, on the page's next animation frame.
- The returning portal is 42 px of drawn pixels, centred on the 30 px box of the figure, so at a
  line's end it reaches about 12 px past the frame's edge, above the line. That was so before this
  change too (the run without a resize shows the same 19 px), and the frames' margins keep it in the
  viewport.

### What was tricky

Choosing not to add a property "every portal is in the viewport". Its place is computed in
`portalsOn` on the page's next animation frame, so a state that Bombadil captures between a resize
and that frame would see the transform of the width before, and the property would fail or pass by
timing. The outgoing portal, clamped to the viewport by design, has the same window. So no property
was added.

### Self-review

The code-review skill (medium) found no important bugs and three nits. Two were fixed in commit
572f9df7. First, `awayRestage` kept `w.dy`, the portal's height above the line, which `dancerBack`
works out from the line's place, `ABOVE`, and the bottom of the sticky bar at the old layout, so after
a turn the portal could open over the bar; a new `portalDy`, shared with `dancerBack`, now gives it
for the layout after. Second, the observer's first notice after `observe` remeasured the line at the
start of every trip, and could clamp `w.to` to a stretch a little different from the one it was drawn
from; `awayRestage` now acts only when the frame's width differs from `walker.width`, as the fall
branch of `dancerRestage` does. The third nit, an inverted `data-cols` from a pose with no body
pixels, was left: every pose draws a head, a neck, and a trunk, and a fallback in page.ts would hide
such a bug in the page rather than report it. The repro gave the same numbers after the fixes.

Checks: `go test -race -tags s4ql_browser -shuffle on ./internal/simulator/...` passed, `make
site-check` passed (before and after the review fixes), and `make site-bombadil BOMBADILTIME=30s`
passed on every size and both pages three times (the second while I edited page.js under it, the
third on the final code).

### What warrants review

- `awayRestage`, `landing()`, and `portalDy()` in `/site/simulator/page.js`, and the moved
  ResizeObserver in `dancerBack`.
- The fallback `[0, 14]` in `/internal/simulator/sitecheck/bombadil/page.ts`: before the first pose
  there is no `data-cols`; the property also needs `drawn`, so it does not judge that state anyway.

### Future work

None from this step.
