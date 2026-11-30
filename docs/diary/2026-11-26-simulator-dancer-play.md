# Diary: the simulator's stick figure reacts to a poke, and can be carried to another frame

The stick figure of the simulator page (`site/simulator/`) dances to the sounds and strolls along the top line of the frame around Log and Commit objects: see `/docs/diary/2026-11-24-simulator-dancer.md` and `/docs/diary/2026-11-24-simulator-walker.md`. Markus: "When I click/touch the stick figure, it does something cute or funny. Add different reactions. Maybe we can even drag the figure around on the panels?" This diary is of the builder that makes it react and lets the visitor carry it.

## Step 1: The brief

**Author:** builder (simulator dancer play)

### Prompt Context

**Verbatim prompt:** (the brief from the lead, abridged to its requirements)

> 1. Click or tap on the figure triggers a reaction. At least five distinct reactions, chosen at random, never the same one twice in a row. Each is a short pose sequence in the figure's own pixel style, made from new poses in the existing pose system [...] (several clicks within a short time escalate to a different reaction is a nice touch, optional). Keep the dry humour; no text bubbles or words (design before words).
> 2. A reaction interrupts whatever the figure does (stroll, stand, dance) and afterwards it goes back to its normal life; dancing to sound resumes as it does now.
> 3. Drag: pointer down on the figure and move picks it up (use Pointer Events so mouse, touch, and pen all work; distinguish a tap from a drag by a small movement threshold). While held, it shows a dangling/flailing pose and follows the pointer. On release it lands on the top line of whichever panel frame is nearest beneath/around the drop point (it may fall down to it). [...] find which frames exist on the page and allow all whose top line is a sensible standing place (at least the current one). It then strolls and dances on that panel's line, kept inside its ends as `dancerPlace` does now. A drop far from any panel returns it to the nearest one. Position need not persist across reloads.
> 4. Touch: dragging the figure must not scroll the page (touch-action on the figure), but the rest of the page scrolls as before. The figure needs a hit area large enough to tap on a phone (it is small), without changing how it looks.
> 5. Cursor hints the affordance (e.g. `grab`/`grabbing`). Keyboard users: the figure may be focusable and Enter/Space triggers a reaction; give it an accessible label. No visible text.
> 6. Reduced motion (`dancer.still`): reactions become a single still pose change or nothing jarring; drag still works but without falling animation.
> 7. No new dependencies, no build step changes [...] No new sound required [...]
> 8. Do not change other parts of the site. No README or site roadmap changes.
>
> Verify with playwright on desktop and a touch viewport: several pokes give different reactions (screenshots mid-reaction), a drag to each panel lands and strolls within the line, the page still scrolls on touch elsewhere, the figure still dances to sound after a reaction and after a drag, no console errors. Run the existing tests of the page. Self-review with the code-review skill.

**Interpretation:** new poses and short sequences of them, "pokes", played from the page's animation frame in front of the dance and the stroll; a press-and-move on an element around the SVG that carries it with a transform, and a drop that moves the element into the frame it lands on, where the stroll goes on with that frame's line.

**Inferred intent:** the figure turns from decoration into a small toy that rewards curiosity, without words, without costing anything while nobody touches it, and without weakening the checks of sound that use `#dancer`.

### What I did

Read `AGENTS.md`, the section "The dancer" of `/site/simulator/page.js`, the CSS and markup of `.logs` and `#dancer` in `/site/simulator/index.html`, the diary of the walker, and the uses of `#dancer` in `/internal/simulator/sitecheck/check.html` (`data-moves` in the steps `kept` and `soundWakes`). Served the site with `make site-serve SITEADDR=127.0.0.1:8137` and measured the frames of the page at 1440 and 390 px.

### Why

What the reading and the measuring gave:

- `dance(now)` runs from `frame` only once the engine is ready, so a poke before then has no frames to play in.
- `data-moves` counts dance poses for the check of sound; a poke's poses must not count.
- The framed boxes are `.requests`, the two `.node`s, the `.box`es of disk and clocks, `.s3`, `.logs`, and `.ask-box`. The room above them differs by width: 44 px above the nodes on a wide screen, 23 px above the disk and clocks, 48 px above S3 on a wide screen and 32 px on a phone, and the heading "SQL" stands above the left end of `.ask-box`. The figure is 36 px high. `.requests` has the sticky bar right above it.

### What worked

Nothing built yet.

### What didn't work

- `cd <scratchpad> && playwright-cli ... eval "..."` was refused by the worktree's guard ("this command runs a string through eval"); `playwright-cli -s=dz run-code "async page => ..."` run from the worktree works.

### What I learned

Nothing yet.

### What was tricky

Nothing yet.

### What warrants review

Nothing yet.

### Future work

None yet.

## Step 2: Pokes, the drag, and the frames that hold the figure

**Author:** builder (simulator dancer play)

### Prompt Context

**Verbatim prompt:** as in step 1.

**Interpretation:** as in step 1.

**Inferred intent:** as in step 1.

### What I did

In `/site/simulator/page.js`, section "The dancer":

- 16 new poses in `POSES`, drawn and checked as ASCII from `figurePath` before they went in: `crouch`, `eek`, `trip`, `sit`, `dust`/`dust2`, `ball`, `upside`, `flourish`, `bow`, `cower` (and `shiver`, the same a pixel to the right, made in code), `cross`, `sulk`, `dangle`/`dangle2`.
- `POKES`: five by chance, never the one before: `startle` (crouch, a jump up to 7 pixels of the grid in `eek`, and down), `flop` (trips over backwards, lies flat, sits up with a hand to its head, gets up and dusts itself off), `flip` (a back flip, upside down at 8 pixels up, landing in `tada`), `bow` (a flourish and a deep bow), and `cower` (arms over its head, shivering, then a look round). `sulk` comes of 4 pokes within 3 s: arms crossed, then it sits with its back turned, hugging its knees, for 2.4 s. A poke has a lift per pose, shown as a `translate` up, so that it can jump without the grid growing. A poke with a front faces the way the figure faces; `sulk` faces away. A poke's poses do not count in `data-moves`.
- `#figure`, a `span` around the SVG, now carries the position and the transform, the pointer and key handlers, `role="button"`, and `aria-label="Poke the stick figure"`. The SVG keeps `id="dancer"` and its data attributes, which the site check reads.
- The drag: `pointerdown` captures the pointer; a move of 6 px picks the figure up, and it hangs by its head under the pointer, kicking (`dangle`/`dangle2` every 130 ms), placed by a transform from its frame, so that it never leaves the DOM while the pointer is captured. On release `dancerLand` picks the frame: the one its feet are in, or whose line is under its feet, the highest, and otherwise the nearest. The figure moves into that frame at once, keeps its place on the screen through a transform, and falls at 0.004 px/ms², sliding to the x where it lands, and crouches for 150 ms.
- `stretch` decides which frames can hold it, at the layout of the moment: the longest stretch of a frame's top line with nothing of `CROWD` (the frames, `.requests`, `.box`, the buttons of the edges to S3, the heading of SQL, the failure box) in the 36 px above it and 8 px beside it, if it is at least three figures long. The lines of the edges do not count, and the figure walks in front of them. `span` now takes the ends of that stretch, so that the stroll and `dancerPlace` keep it inside them. The frame of `.logs` always has its whole line. After a resize, a frame that has no room any more lands the figure on the nearest one, without a fall.
- `STAGES` is `.node, .s3, .logs, .ask-box`; `.requests` is left out because the sticky bar stands right above it. With the measuring, at 1440 px it can stand on both instances, S3, Log, and SQL (to the right of "SQL to a"); at 390 px on instance b, S3, Log, and SQL, while instance a, whose line has 31 px under the requests, does not hold it. The disk and the clocks never do: their edges to the instance are 24 px.
- Under reduced motion a poke is the one pose `still` of it for 1.2 s, the held figure does not kick, and a drop lands at once.
- `dance(now)` plays the hold, the fall, and a poke before anything else, also when the page has halted; `dancerHear` with sound off leaves them alone; `dancerRest` ends a poke.

In `/site/simulator/index.html`: the CSS of `.dancer` (the span now) with `cursor: grab`, `grabbing` while pressed or aloft, `touch-action: none`, no selection, a `::before` that widens what is hit to 44 by 44 px around and above the figure, not into the frame below, and `z-index: 10` while it is carried or falls; `.node, .s3, .ask-box` are positioned, so that they can hold it.

### Why

- Carrying the figure by a transform from the frame it stands on, and moving it to another frame only after the release, keeps the pointer captured all the way: moving an element in the DOM releases its pointer capture.
- Measuring the room above a frame, instead of listing frames by hand, gives the right frames at every width: a list by hand had to be wrong at either 1440 or 390 px.

### What worked

- Checking poses as ASCII art from a copy of `figurePath` in the REPL before putting them in the page, which caught a tangled first `sit`, `bow`, and `sulk`.
- Verification with playwright (scripts run with `playwright-cli -s=dz run-code`), against `make site-serve SITEADDR=127.0.0.1:8137`:
  - Six pokes in a row at 1440 px gave bow, cower, bow, cower, bow, flip, and seven more gave startle, bow, flop, startle, flip, bow, cower: never one twice in a row. Four quick clicks gave `sulk`. Screenshots mid-poke, enlarged: `eek` in the air, `flourish`, `bow`, `flat`, `upside` in the air, `tada`, `cower`, `sulk`.
  - Drags at 1440 px to S3, both instances, SQL at both ends (it landed right of "SQL to a"), the disk (it fell to S3), the heading of the page (it fell to instance a), and back to Log: each landed with its feet on the line (0 px) and inside the frame. 45 s on SQL: 518 frames of walking, never closer than 10 px to "to a".
  - At 390 by 844, touch, via CDP `Input.dispatchTouchEvent`: a tap 5 px beside and 6 px above the figure pokes it; a touch drag kept `scrollY` at 1565 the whole way and the figure dangled; a swipe elsewhere scrolled from 1565 to 1984. Drags to S3, instance b, and SQL landed there; to instance a and the clocks it fell to instance b.
  - With sound on and playing: 6 dance poses in 3 s, 3 more after a poke, none while held, 7 more after the drop on S3, where it danced `nod` and `point`.
  - Reduced motion: three pokes showed `-sit`, `eek`, `-sit`, each followed by `stand`; a drag showed `dangle` and then `stand`, at once on S3, where it stayed.
  - Resize from 1440 to 390 px with the figure on instance a: it went to instance b, which has room.
  - Keyboard: Tab reaches it, with the page's focus ring; Space and Enter poke it, and Space does not scroll. Its accessible name is button "Poke the stick figure".
  - No errors in the console in any of these.
  - The lines that meet instance a and S3 are the same, pixel for pixel, before and after the frames became positioned.
- `make site-check`: `sitecheck: ok`. `go test -tags s4ql_browser ./internal/simulator/...`: ok.

### What didn't work

- My first touch drags in playwright landed in odd places: `scrollIntoView` scrolls smoothly on this page, so the boxes I measured right after it were mid-scroll. `scrollIntoView({block: "center", behavior: "instant"})` fixed the test.
- `page.screenshot({clip})` with a box above the viewport: "Clipped area is either empty or outside the resulting image". With `fullPage: true` and coordinates of the page it works.

### What I learned

- Moving an element in the DOM drops its pointer capture, and with it the rest of the press.
- `e.detail === 0` tells the click that a screen reader sends to a button from a click of a press, which has a detail of 1 or more.

### What was tricky

- The fall: the figure moves into its new frame at the release, so its transform has to start at the offset of the drop from the new frame's old place, and run to the place where it lands, by whole pixels of the grid.
- How much room is enough: 36 px above the line, at the layout of the moment, with the edges of the diagram not counting.

### What warrants review

- `stretch`, `dancerLand`, and `falling` in `/site/simulator/page.js`, and the choice of `STAGES` and `CROWD`.
- The poses: whether they read as what they are meant to be at real size.
- That a poke and a drag work also when the page has halted, by choice: they are the visitor's.

### Self-review

The code-review skill (medium, over `main...HEAD`) reported seven possible problems. Fixed:

- A screen reader activates a button with a click and no keys or pointer: a click with `detail` 0 now pokes.
- A press held while a resize moved the figure to another frame would lose its pointer capture and stick, so that the figure took nothing more: `dancerRestage` waits while a press is on, and `lostpointercapture` ends the press.
- `.box` was in `STAGES` but can never hold the figure: removed, and kept in `CROWD`.
- Focus was lost when a resize moved a focused figure: it is focused again, without a scroll.
- The carried figure slid off the pointer when the page scrolled under a still mouse: a scroll places it again.

Left, as not worth the code: if reduced motion is switched on in the middle of a visit, the figure stands where it is and does not go back to its old place; and a stretch is measured again only on a resize, so words that grow into the room above a line later (the failure box, a longer "to a") are not avoided until the next resize.

### Future work

None.


## Step 3: Every frame holds the figure, a drop falls down, and the page no longer grows wider

**Author:** builder (simulator dancer landing)

### Prompt Context

**Verbatim prompt:** (the brief from the lead, abridged to its requirements, with two messages that came during the work)

> Markus reports two bugs:
> 1. "The stick figure can't land on all platforms, fix that." Every framed box's top line must be a platform the figure can be dropped on and stroll along, at every viewport width, including Requests, Disk, Clocks, and instance a on mobile. Where the room above a line is too short for the figure, find a way that looks right [...] Strolling stays within each line's ends and clear of the line's own label/text if any, as now. The sticky bar above Requests: the figure may be partly behind or in front; pick what looks sane and keep it attached to its frame when the page scrolls.
> 2. "Sometimes, when dropped in the middle of a box, it moves up instead of falling down." Gravity: on release the figure always falls down, to the first platform below its feet at the drop's x (a box's top line counts only if the feet are above it). It moves up only if there is no platform anywhere below the drop point; then pick the nearest platform. If the drop x is beside every platform below, take the nearest platform below and land at the closest point on it. Find the actual cause of the upward move (reproduce it first [...]) and make sure it's covered.
>
> Update from Markus: "Feel free to also change the layout to add more space if needed."
>
> One more, from Markus: "there's sideways scrolling on an iPad 11", we should fix that as well."

**Interpretation:** make every framed box of the page (`.requests`, both `.node`s, the four `.box`es, `.s3`, `.logs`, `.ask-box`) a frame that holds the figure; replace the rule of `dancerLand` with gravity; find and fix what makes an iPad scroll sideways; check all three in `make site-check`.

**Inferred intent:** the toy should behave the way a visitor expects of a falling thing on every box, at every width, and must not break the page around it.

### What I did

- Measured the frames at 1440 and 390 px with `make site-serve SITEADDR=127.0.0.1:8139` and `playwright-cli -s=lf run-code`: 20 px between the sticky bar and `.requests`, 24 px of `--stub` above the disks and clocks, 31 px above instance a when the instances stack.
- Layout, in `/site/simulator/index.html`: `.panel` padding-top 20 to 40 px, `--stub` 24 to 40 px, and in the stacked layout (below 1140 px) `.inst` padding-top and the arrow `.in` 32 to 40 px. Every frame now has at least 36 px above its line, the figure's height, at every width from 320 to 1440 px. Screenshots before and after at both widths: the diagram is the same, a little taller.
- `.dancer` has `z-index: 2`: in front of what is above a line that is close to it, and behind the sticky bar (`z-index: 3`), so that on `.requests` it scrolls under the bar with its frame. Carried, it keeps `z-index: 10`. `.requests` is positioned, to hold it.
- `/site/simulator/page.js`: `STAGES` is every framed box. `CROWD` became `BLOCK`, only what stands free above a line, the buttons and the "S3" of the edges to S3 and the heading of SQL; frames no longer take room. `stretch` gives the longest stretch clear of `BLOCK` if it is at least a figure wide, and the whole line only otherwise (no layout of 320 to 1440 px has a stretch under 60 px), and `null` only for a frame that is not shown.
- `dancerLand` ranks the frames: a line level with the feet or below them with the feet's x on its stretch first, the nearest straight down; then a line below and beside, the nearest; then, only when no line is below, the nearest of all. A drop on a line, or up onto one, lands at once in a crouch; the fall starts where the figure is.
- `dancerCarry` keeps the carried figure and its hit area (`HIT`, 8 px) inside the viewport.
- `/internal/simulator/sitecheck/check.html`: a step `landing`, run paused, after the step at 11 minutes. At 1280 and 390 px it drops the figure, by Pointer Events made in the check, above each of the ten boxes and in the middle of each; it carries it to the right edge; and it checks that the page does not scroll sideways at 320, 390, 820, 834, 1180, and 1194 px. The package comment of `/internal/simulator/sitecheck/main.go` says so.

### Why

The cause of the upward move had two parts, both in the old `dancerLand`:

- Its first choice was "the frame its feet are in or above". Let go inside a box, the feet were in that box, so the box's own top line won, above the feet: the figure flew up to the top of the box it was dropped in. Let go between boxes, no frame was "under", and the nearest line overall could be above.
- The fall started at `Math.min(y, -4 * PX)`: a figure let go below its line, or on it, jumped to 8 px above the line and fell from there.

With the old page, the new check failed for exactly these: "node a: to node a | node b: to node b | s3: to s3 | logs: to logs" at 1280 px.

The iPad: carried near the right edge, the figure's box and its `::before` passed the right edge of the viewport, and the page grew wider. A mobile browser then widens its layout viewport for good. In Chromium with `isMobile` and touch at 834 by 1194, a touch drag to the right edge left `innerWidth` at 855 and `scrollWidth` at 855 after the drop; the page then scrolls sideways. Without the drag, nothing on the simulator page or the front page passes the edge at the four iPad sizes, in Chromium or WebKit, also after 24 s of play.

### What worked

- Pointer Events made by a script (`new PointerEvent("pointerdown", { pointerId: 1, ... })`) drive the real `dancerGrab`, `dancerDrag`, and `dancerDrop`: `setPointerCapture` takes the mouse's pointer id 1 without a real press. That made a grid test possible: drops every 61 to 113 px down the whole page and across it, at 1440, 834, 390, and 320 px, 279 to 513 drops each, checking that the feet end on the line of the frame that holds them, that the figure never goes up while any line is below, and that no frame's line lies between the drop and the landing. All clean.
- Real mouse drags at 1440 px, with the wheel scrolling while it is held, landed on Requests, the clocks of b, the disk of a, and SQL; on the disk it walked 20 s within its line, and on SQL 25 s, never closer than 92 px to "to a". Real touch drags at 390 by 844 (CDP `Input.dispatchTouchEvent` in a context with `isMobile`) landed on S3, the clocks, disk, and instance b, the clocks, disk, and instance a, and Requests, each with the feet on the line and no scroll during the drag. Reduced motion lands at once, standing. A resize from 1440 to 390 px with the figure on the clocks of b keeps it there, inside the line. No errors in the console.
- `make site-check`: `sitecheck: ok`, four times. `go test -count=1 -tags s4ql_browser ./internal/simulator/...`: ok.

### What didn't work

- My first real drags missed: `page.locator('#figure').boundingBox()` of a figure off screen gave a point that no press reaches, so the press scrolled the page, the next drag was from the wrong place, and the figure "landed" on the frame it never left. Scrolling the figure into view first, and the target with the wheel while it is held, fixed the test.
- The first run of the new check failed: "FAIL at 390 px, the stick figure let go above the top line of each framed box lands on that line (logs: on ask-box)". `.logs` is 817 px tall at 390 px, so centred in the check's frame of 900 px its top line was 41 px down, the drop point 40 px above it was at the top of the viewport, and `dancerCarry` kept the figure's feet at 44 px, below the line. The check now scrolls each top line 300 px down before a drop above it.
- In CI the job `site` failed: "FAIL the page does not scroll sideways at the widths of phones and tablets (320: 310)". Chromium on the Linux runner has scroll bars that take 15 px, so the frame of 320 px had 305 px for the page, and below 320 px the links of the header pass the edge (`playwright-cli resize 305 800`: the `nav` ends at 310). On macOS the scroll bars take no width, as on phones and tablets. The check now widens the frame by the scroll bar's width, so that the page has the width of the device.
- Escaping: an `edit` of `check.html` from the REPL with template literals inside a template literal failed to parse ("Expected ")" but found "$"").

### What I learned

- A mobile browser does not shrink its layout viewport back once something has passed its right edge, even for a moment: a transform of an element that is carried is enough to make the page scroll sideways from then on.
- `setPointerCapture` accepts the mouse's pointer id from a synthetic event in Chromium, which lets a check drive a drag in a frame without CDP.

### What was tricky

- Telling an artifact of the test from a fault: three of the failures on the way were of the test, a figure off screen or a drop point above the viewport.
- What should still keep the figure away: frames above a line no longer do, because the figure stands in front of them; buttons must, or a tap on Hang would poke the figure.

### What warrants review

- `dancerLand` and `stretch` in `/site/simulator/page.js`, and the new step `landing` in `/internal/simulator/sitecheck/check.html`.
- The layout: `.panel`, `--stub`, and `.inst`/`.in` in `/site/simulator/index.html`, at 1440 and 390 px.
- That the cause of Markus's sideways scrolling on the iPad was the carried figure: it is the one cause found in emulation, without a device.

### Self-review

The code-review skill (medium, over the uncommitted diff) reported five possible problems. Fixed:

- The fallback to the whole line, for a stretch under two figures, could put the figure, now at `z-index: 2`, in front of a Hang or Disconnect button at some width. The fallback now comes only for a stretch narrower than one figure, and a sweep of 320 to 1440 px in steps of 20 px found no frame with a stretch under 60 px.
- `landing` ran while the page played, so the texts of the boxes, and with them the lines below, could move between a drop and its landing on a slow runner. It now pauses first and waits until the page is idle.
- The carried figure's feet were kept above `clientHeight`, which on iOS Safari with its toolbar hidden is less than the visible area. The bottom is now the larger of `clientHeight` and `innerHeight`.

Left, as not worth the code: the figure's hit area reaches 4 px above the room of 40 px, into the padding at the bottom of a node, where nothing is to click; and a frame that holds the figure and stops being shown would land it from a rect of zeros, near the top left, but no frame of `STAGES` is ever hidden on this page (it was so before too).

### Future work

None.

## Step 4: A drop below every line falls off the page, and the figure comes back through a portal

**Author:** builder (simulator dancer portal)

### Prompt Context

**Verbatim prompt:** (the brief from the lead, abridged to its requirements)

> Markus: "If you drop the figure at the bottom of the page, it would be fun if it fell off-screen and came back through a portal or something."
>
> - When released below the lowest platform (no line below its feet), instead of moving up: it falls on down, accelerating, out of the bottom of the viewport (or past the page's bottom; it must not grow the page or cause scrolling, horizontal or vertical). Brief pause.
> - Then a portal opens: a small pixel-art portal in the figure's own style and colours (e.g. a flat ellipse of pixels that grows, maybe a swirl via a few frames), above a platform that is in view (the topmost visible platform, or a random visible one; your call). The figure drops out of it, flailing, lands on that platform with the existing crouch, and the portal closes. Then it goes back to strolling and dancing. Optional touches in the same spirit: a matching portal briefly opens where it fell out at the bottom edge; a dizzy pose after landing. No text.
> - If no platform is in the viewport when it comes back, choose one that is and scroll nothing; if none is visible at all, use the nearest platform and skip the portal animation.
> - Reduced motion: no fall or portal animation; it just appears on the platform.
> - Pokes and drags during the fall/portal: ignore pokes; a drag can grab it from the portal if that's easy, otherwise ignore until landed. Space stays play/pause; sound unaffected.
> - Keep existing behaviour otherwise, including the never-move-up rule when a line is below.
>
> Verify: `make site-check` and `go test -tags s4ql_browser ./internal/simulator/...` pass; extend the site check's `landing` step for the drop-below-bottom case [...]

**Interpretation:** in `dancerLand`, a drop whose best line is above the feet (rank 0) starts a trip through two portals in place of the move up; everything else stays as it was.

**Inferred intent:** turn the one place where the toy broke its own gravity into a joke, without costing the page anything: no scroll, no wider or taller page, no text.

### What I did

In `/site/simulator/page.js`:

- New poses `flail`/`flail2` (arms windmilling, legs pedalling) and `dizzy`/`dizzy2` (swaying, with two dots going round its head). Poses can now have `dots`, single pixels apart; they do not count in the pose's `l` and `r`, so that they do not push the figure along its line. Checked as ASCII from `figurePath` in node before they went in.
- Portals: a ring of pixels 21 by 7 at its largest, with a dashed inner ring that turns a step every 90 ms (`SWIRL`). It opens through four sizes, 60 ms each (`GROW`), and closes through them backwards. Each is an SVG `.portal` made on demand in `body`, fixed to the viewport, white with the figure's black border; `portalsOn` places it every frame from a function, so a portal above a line moves with the page when it scrolls.
- `dancerAway`, run from `dancerLand` when a drop has no line below: the figure hangs in the air for 250 ms (`HANG`) in `eek` while a portal opens at the bottom edge under it, falls at the old `GRAVITY`, flailing, and is cut off at the portal's line with `clip-path` until it is gone; the portal closes. After 600 ms (`AWAY`), `dancerBack` picks by chance a line in view, below the sticky bar with room for the figure, and a place on it by chance; a portal opens 24 px (`ABOVE`) above the figure's head there, the figure drops out of it, flailing and cut off above the portal's line, and `dancerArrive` lands it in a crouch and four dizzy poses, and closes the portal. With no line in view it is on the nearest line at once, without the second portal. Under reduced motion it is on a line in view at once, standing.
- During the trip the figure is `position: fixed` (`.dancer[data-away]`), moved into `body`, with `pointer-events: none`; `dancerPoke`, `dancerGrab`, `dancerRestage`, `dancerHear`, and `dancerPlace` leave it alone while `dancer.away` is set. `data-away` names the phase: `hang`, `out`, `gone`, `open`, `in`. `data-aloft` stays on until it lands, as for a fall.

In `/site/simulator/index.html`: the CSS of `.dancer[data-away]` and `.portal`, the border of `.portal path` beside `.dancer path`, also in forced colours.

In `/internal/simulator/sitecheck/check.html`, step `landing`, at 1280 and 390 px: `portal(false)` scrolls the top line of the lowest box to 300 px and drops the figure at the bottom of the viewport; `portal(true)` drops it at the bottom of the page. A `MutationObserver` on the figure records each phase with the number of portals there are at it, and at every change of its style checks the scroll and the size of the page. With a line in view the phases must be all five, and the figure must end with its feet on one of the lines in view; with none, `hang, out, gone` and the nearest line.

### Why

- Fixed to the viewport, the figure and the portals can be past its bottom edge without making the page taller; the step before found that anything past the right edge widens a phone's page for good.
- In `body` because a frame with containment holds a fixed element in place of the viewport: `.box.clocks` has `container-type: inline-size`.
- Cutting the figure off at the portal's line, in place of drawing the portal in front of it, makes it go into a flat ring and come out of one with one rule for both.

### What worked

- `make site-check`: `sitecheck: ok`. At 1280 px both drops went through both portals onto SQL (at 300 and 221 px of 900); at 390 px the drop below SQL's line went through both onto SQL, and the drop at the bottom of the page found no line in view (SQL's line is at -27 px, under the bar) and landed on SQL at once. `go test -count=1 -tags s4ql_browser ./internal/simulator/...`: ok.
- playwright-cli against `make site-serve SITEADDR=127.0.0.1:8151`, scripts with `run-code`:
  - 1440 by 900, real mouse: carried from Log, scrolled to the bottom with the wheel while held, let go at 870 px. Screenshots of the hang, of the figure half into the bottom portal, of the open portal above SQL, of the figure halfway out, and of `dizzy2` on the line; 12 s later it walked on SQL. `scrollY` 1673, `scrollHeight` 2573, and `scrollWidth` 1440 before and after. No console errors.
  - 390 by 844, `isMobile` and touch through CDP `Input.dispatchTouchEvent`: a touch drag from Log into the middle of Log fell to SQL; a second, from SQL to 820 px, went through `hang, out, gone, open, in`, checked in every animation frame, with `scrollY`, `scrollHeight`, and `scrollWidth` unchanged (after the fix below), and it landed on SQL at 300 px and strolled. No console errors.
  - Reduced motion at 1440: no phase, no portal; on SQL at once, standing.
  - With `Math.random` fixed to choose the clocks of a, in a viewport of 1440 by 2700: the figure stayed fixed in `body` under the portal while it came out, and landed on the clocks' line.
  - Space during the trip played the page, and the figure went on with its trip. A poke during the trip was not tried in the browser: the figure has `pointer-events: none` then, and `dancerPoke` returns while `dancer.away` is set.

### What didn't work

- The first version of the check pushed a phase each time the number of portals changed, which gave "out:1 out:1 out:1 ..." and failed; it now compares the phase alone.
- At 390 px the first check failed on the bottom of the page: "hang:2 out:1 ... gone:1, on ask-box at -27 of 900 px below a bar at 137". No line is in view there, and the page did what the brief asks. The check now expects that path where no line is in view, and has a second drop with a line in view.
- On the touch run at 390 px in a mobile context, `scrollWidth` was 481 to 575 px for a frame or more after the landing, once with `scrollY` moved from 2705 to 2632; no element's box was past the edge. 481 is exactly the figure's place in its frame plus the transform it had while fixed. `dancerArrive` removed `data-away` before `dancerRest` set the transform of the frame; in one task, but mobile Chromium measured the page's overflow with the old transform. Clearing the transform and the clip before removing `data-away`, and fixing the figure before anything else in `dancerAway`, fixed it: three runs with no change of size or scroll. The site check, whose frame is not mobile, never showed it.
- `new Function` is refused in the REPL ("Code generation from strings disallowed for this context"); the ASCII of the poses came from a node script in the scratchpad.

### What I learned

- Mobile Chromium can take a page's scrollable overflow from a state of an element that only lasted inside one task, here an absolute element with the transform of a fixed one. Change the transform before the positioning when you switch an element between fixed and absolute.
- `container-type` gives layout containment, so it holds fixed descendants, as a transform does.

### What was tricky

- Two coordinate systems: the trip is in the viewport's pixels, the stroll in the frame's. The portal above a line and the figure in it are placed from the frame's rectangle every frame, so a scroll during the trip keeps them together.
- What counts as in view: the sticky bar hides the top of the viewport, so a line counts only with room for the figure below the bar.

### What warrants review

- `dancerAway`, `away`, `dancerBack`, `dancerArrive`, and the portal functions in `/site/simulator/page.js`, and the order of the style changes in `dancerAway` and `dancerArrive`.
- The poses `flail`, `flail2`, `dizzy`, `dizzy2` and the portal at real size.
- On a phone, a drop at the very bottom of the page often finds no line in view (SQL's line is above the viewport at 390 px), so the figure comes back out of sight, as the brief asks. If that feels like a lost toy, a portal could open above SQL's line anyway once a visitor scrolls up, or the rule could be changed.

### Self-review

The code-review skill (medium, over the uncommitted diff) reported six possible problems. Fixed:

- The figure fixed inside `.box.clocks` would be placed from the box, not the viewport, because of its containment: it is now in `body` for the whole trip.
- A frame that stops being shown during the trip, as at a turn of a phone, would hold the figure out of sight: `dancerArrive` calls `dancerRestage` then, which lands it on another.
- The dots of `dizzy` widened the pose, so `dancerPlace` moved the figure along its line: dots no longer count in `l` and `r`.
- The check counted hidden frames and a bar above the viewport differently from the page: it now skips frames of no width and takes the bar at 0 at least.
- The message of the drop in the middle of each box now says "up or through the portals".

Left: with a horizontal scroll bar the bottom portal would sit under it, because `viewBottom` takes the larger of `clientHeight` and `innerHeight`, as `dancerCarry` does for iOS; the page never scrolls sideways.

### Future work

None.

## Step 5: The portal no longer closes at once on a busy main thread

The site check's `landing` step failed once in CI on PR #204 with "hang with 2, out with 0, gone with 0, open with 1, in with 1": the figure fell with no portal under it. `dancerAway` opens the portal at `performance.now()`, but `dance` ran on the timestamp of the animation frame, which is the start of the frame. When the main thread lags behind the display, as on a slow runner, the next frame's timestamp is before a press handled since the last frame, so `portalsOn` got a negative age, a size below zero, and removed the portal at once. 40 ms of busy work in the check before the drop reproduced the message every time. `frame` now gives `dance` `performance.now()`, the clock that the pointer and the keys stamp with, and the check keeps those 40 ms before each drop through the portals, so a regression fails every run instead of now and then. Verified with 22 runs of the site check's two passes, 12 of them with `yes` on all ten cores, and `go test -tags s4ql_browser ./internal/simulator/...`.
