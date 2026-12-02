// The Bombadil specification of the public site in site/: the simulator page, site/simulator/, and
// the front page, site/index.html. Bombadil drives a real Chromium at random through the page, with
// the actions below, and checks every property in every state that it reaches: see
// https://antithesishq.github.io/bombadil/.
//
// The properties come from what the pages promise, in the comments of site/simulator/page.js and in
// its CSS, not from their markup: no errors, no page wider than the viewport, no halt but the
// documented ones, controls that are switched off exactly when they would do nothing, a Reset that
// gives the page of a fresh start, no selection outside the text fields, keys that are the box's while
// the visitor types in it, and a stick figure that always ends up standing on the top line of a frame,
// in view and in one piece, and that falls only straight down when it is let go.
import { always, next, now } from "@antithesishq/bombadil";
import { actions, extract, registerCustomAction, weighted } from "@antithesishq/bombadil/browser";
import { back, clicks, reload, scroll } from "@antithesishq/bombadil/browser/defaults/actions";
import { page, watch } from "./page.ts";

const lastAction = extract((state) => state.lastAction);
const custom = (name) => {
  const a = lastAction.current;
  return !!a && typeof a === "object" && "Custom" in a && a.Custom.name === name;
};
const pressed = (codes) => {
  const a = lastAction.current;
  return !!a && typeof a === "object" && "PressKey" in a && codes.includes(a.PressKey.code);
};

const typed = () => {
  const a = lastAction.current;
  return !!a && typeof a === "object" && "TypeText" in a;
};

// Properties.

// Bombadil's default properties, judged only on the site: a run that follows a link off the site
// ends on Chrome's page of a failed load (see site-bombadil in the Makefile), which is none of the
// site's business. Each is as in @antithesishq/bombadil/browser/defaults/properties.
const responseStatus = extract((state) => {
  const first = state.window.performance.getEntriesByType("navigation")[0];
  return first && "responseStatus" in first ? first.responseStatus : null;
});
const uncaught = extract((state) => state.errors.uncaughtExceptions.map((e) => e.text + (e.remote_object && e.remote_object.description ? " " + e.remote_object.description.split("\n")[0] : "")));
const consoleErrors = extract((state) =>
  state.console.filter((e) => e.level === "error").map((e) => e.args.map((a) => (typeof a === "string" ? a.split("\n")[0] : JSON.stringify(a))).join(" ")),
);
export const noHttpErrorCodes = always(() => !page.current.site || (responseStatus.current ?? 0) < 400);
export const noUncaughtExceptions = always(() => !page.current.site || uncaught.current.every((e) => !e.startsWith("Uncaught") || e.startsWith("Uncaught (in promise)")));
export const noUnhandledPromiseRejections = always(() => !page.current.site || uncaught.current.every((e) => !e.startsWith("Uncaught (in promise)")));
export const noConsoleErrors = always(() => !page.current.site || consoleErrors.current.length === 0);

// Nothing is wider than the viewport: a phone's browser would widen the page for good and scroll it
// sideways.
export const noHorizontalOverflow = always(() => !page.current.site || page.current.view.scrollW <= page.current.view.w);

// Nothing outside a text field of the simulator's page is selected: the page is an app, and selects
// nothing else. The front page is a document, whose text selects.
export const noSelectionOutsideFields = always(() => !page.current.sim || page.current.selection === "");

// Space plays and pauses wherever the visitor is not typing, on a focused button too.
export const spacePlaysAndPauses = always(
  now(() => {
    const p = page.current;
    if (!p.sim || p.typing || !p.play) return true;
    const playing = p.playing;
    return next(() => !pressed([32]) || !page.current.sim || page.current.halted || page.current.playing !== playing);
  }),
);

// The page halts only where page.js says it does: at the cap of commit objects, and at the stand-in
// for the memory of the engine. Every other halt is a failure of the page or of the engine.
export const onlyDocumentedHalts = always(() => !page.current.sim || !page.current.halted || ["S3 is full.", "The engine has used up its memory."].includes(page.current.halt));

// A page that has halted takes nothing but Reset: every other control of the session is off.
export const haltedTakesOnlyReset = always(() => {
  const p = page.current;
  return !p.sim || !p.halted || (!p.play && !p.turbo && !p.run && p.enabled === 0);
});

// Play is off until the engine is ready, and on once it is, but during a Reset, which switches Reset
// itself off, and after a halt.
export const playOnExactlyWhenReady = always(() => {
  const p = page.current;
  return !p.sim || p.play === (p.engine === "ready" && !p.halted && p.reset);
});

// Run is on exactly when it would send the statement: with a session, outside a Reset, with no halt,
// no statement on its way, and a statement that the box takes.
export const runOnExactlyWhenItSends = always(() => {
  const p = page.current;
  return !p.sim || p.engine === "loading" || p.run === (p.engine === "ready" && p.reset && !p.halted && !p.pending && p.sqlLength <= 1000);
});

// The properties hold however slow the machine is. None bounds the time until something happens on
// Bombadil's clock, which a loaded machine stretches: a bound counts the page's own animation frames
// and ms, past both of which a page that works has done what it promises (see watch in page.ts), and
// otherwise a property says what holds in each state. What the page waits for, a command to the engine
// or a Reset, has no bound: a slower machine takes longer for it, and its longest, an advance of fake
// time, took 6 s on an idle desktop, so no bound that a loaded runner cannot break would end inside
// a run.

// While the page plays, fake time moves: it does not stand still, with no command on its way to the
// engine, for 600 animation frames and 10 s in a row.
export const playingMovesTime = always(() => watch.current.stallFrames < 600 || watch.current.stallMs < 10000);

// On a paused page a statement of the box is on its way to its answer, with a command to the engine
// on its way, or says why it waits for Play, unless the page halts, which ends the session, or
// resets.
export const pausedStatementOnItsWay = always(() => {
  const p = page.current;
  return !p.sim || !p.pending || p.playing || p.waiting || p.halted || !p.reset || p.busy;
});

// Reset gives the page of a fresh start: fake time under a second, paused, no commit objects,
// no requests, the requests to a, no fault, and nothing run in the box. The box keeps its text, and
// says if it is too long. It holds once the Reset has ended, with Reset on again: a Reset that has not
// ended when resetAndWait gives up, on a machine too slow for its wait, is not judged.
export const resetStartsOver = always(() => {
  if (!custom("resetAndWait")) return true;
  const p = page.current;
  if (!p.sim || !p.reset) return true;
  return p.engine === "ready" && !p.halted && p.t < 1000 && !p.playing && p.commits === 0 && p.target === "a" && p.requests.every((n) => n === 0) &&
    p.pressed === 0 && (p.sqlStatus === "Nothing run yet." || p.sqlLength > 1000) && !p.pending && p.play;
});

// Space, a, and b are the box's while the visitor types in it: they neither play or pause nor send
// the requests elsewhere.
export const keysAreTheBoxsWhileTyping = always(
  now(() => {
    const p = page.current;
    // Until the engine is ready, the requests have no target, and they get one without a key; while
    // an action waits or is on its way, as a click on the switch, they get another without a key.
    if (!p.sim || !p.typing || p.halted || p.engine !== "ready" || !p.reset || !p.switchOn) return true;
    const { playing, target } = p;
    return next(() => !(pressed([32, 65, 66]) || typed()) || !page.current.sim || page.current.halted || (page.current.playing === playing && page.current.target === target));
  }),
);

// settled says whether the figure has come to rest: on a frame, not carried, falling, or away, with
// no portal open and no lift of a poke.
const settled = () => {
  const f = page.current.figure;
  return f.frame && !f.aloft && !f.away && f.portals === 0 && Math.abs(f.lift) < 0.5;
};

// The figure, whenever it is not carried, falling, or away, stands on the top line of the frame that
// holds it, inside that frame and the viewport from side to side, drawn, and whole.
export const figureStandsOnItsLine = always(() => {
  const p = page.current;
  if (!p.sim) return true;
  const f = p.figure;
  if (f.aloft || f.away) return true;
  return f.frame && f.drawn && f.shown && f.width > 0 && f.height > 0 && f.clip === "" &&
    Math.abs(f.feet - f.line) <= 1 && f.left >= f.frameLeft - 1 && f.right <= f.frameRight + 1 &&
    f.left >= -1 && f.right <= p.view.w + 1;
});

// The figure let go falls only straight down: it goes to a frame whose top line is under its feet,
// level with them or below, or through the portals, and never onto a line beside its feet. The page
// judges each drop as the event that lets it go is dispatched (see watch in page.ts), so the property
// depends on no clock; it sees only the frames, not the stretch of a line clear of buttons, so it
// does not say that the line is the nearest one under the feet.
export const figureFallsStraightDown = always(() => watch.current.strayDrop === "");

// Whatever the visitor does with it, the figure comes to rest again: it is not restless for 600
// animation frames and 10 s in a row.
export const figureComesToRest = always(() => watch.current.restlessFrames < 600 || watch.current.restlessMs < 10000);

// Actions.

// press clicks the control by its selector, as a click of the visitor would.
const press = registerCustomAction("press", async (document, _window, selector) => {
  const el = document.querySelector(selector);
  if (el) el.click();
});

// resetAndWait presses Reset once it is on, as while the engine loads it is not, and waits until the
// Reset has ended, with Reset on again, so that the state after it is the page of a fresh start.
// Reset switches itself off at once, until the new session is there or the page halts. Each of its
// two waits gives up after 60 s, so that a run goes on, and resetStartsOver then judges nothing.
const resetAndWait = registerCustomAction("resetAndWait", async (document, window) => {
  const b = document.getElementById("reset");
  const until = async (f) => {
    for (let i = 0; i < 2400 && !f(); i++) await new Promise((r) => window.setTimeout(r, 25));
  };
  await until(() => !b.disabled);
  if (b.disabled) return;
  b.click();
  await until(() => !b.disabled);
});

// skip advances fake time at once by the page's hook for checks, so that a run reaches the halts.
const skip = registerCustomAction("skip", async (_document, window, ms) => {
  if (window.s4qlPage) window.s4qlPage.skip(ms);
});

// skipLong advances fake time by ms, as skip does, and waits until the page has advanced it or has
// halted, or 20 s have passed, so that a run gets to the halts, which take hours of fake time, before
// another action, such as Reset, starts over.
const skipLong = registerCustomAction("skipLong", async (document, window, ms) => {
  const html = document.documentElement, page = window.s4qlPage;
  if (!page) return;
  const to = page.t + ms - 1;
  page.skip(ms);
  for (let i = 0; i < 800 && page.t < to && html.dataset.engine !== "failed"; i++) await new Promise((r) => window.setTimeout(r, 25));
});

// setSQL puts a statement in the box, as typing or pasting it would.
const setSQL = registerCustomAction("setSQL", async (document, window, text) => {
  const area = document.getElementById("sql-text");
  if (!area) return;
  area.value = text;
  area.dispatchEvent(new window.Event("input", { bubbles: true }));
});

// focus puts the focus on the element, as Tab or a tap would.
const focus = registerCustomAction("focus", async (document, _window, selector) => {
  const el = document.querySelector(selector);
  if (el) el.focus();
});


const STATEMENTS = [
  "select code from barcodes order by code desc limit 5",
  "insert into barcodes (code) values (1234567890123)",
  "delete from barcodes where code = 1234567890123",
  "select count(*) from barcodes",
  "create table t (x integer primary key) without rowid",
  "select 1/0",
  "nonsense",
  "",
  "select '" + "x".repeat(1000) + "'",
];

const CONTROLS = ["#play", "#turbo", "#sound", "#sql-run", "#requests [data-target=a]", "#requests [data-target=b]"];
for (const i of ["a", "b"]) for (const a of ["crash", "stop", "hang", "disconnect", "disk", "forward", "back", "pause", "reset"]) CONTROLS.push("[data-instance=" + i + "] [data-a=" + a + "]");


// figureMoves are a poke, a press that does not move, and drags of the figure to points all over the
// viewport, and to its bottom edge, below every line once the page is scrolled to its end.
const figureMoves = () => {
  const p = page.current;
  if (!p.sim || !settled()) return [];
  const f = p.figure, from = { x: (f.left + f.right) / 2, y: f.feet - f.height * 0.8 };
  if (from.y < 0 || from.y > p.view.h || from.x < 0 || from.x > p.view.w) return [];
  const out = [{ MouseDrag: { from, to: from, steps: 1, delayMillis: 0 } }];
  for (const fx of [0.02, 0.25, 0.5, 0.75, 0.98]) {
    for (const fy of [0.05, 0.3, 0.6, 0.9, 0.995]) {
      out.push({ MouseDrag: { from, to: { x: p.view.w * fx, y: p.view.h * fy }, steps: [3, 12], delayMillis: [0, 20] } });
    }
  }
  return out;
};

const onSim = () => page.current.sim;

export const exploring = weighted([
  [6, clicks],
  [4, scroll],
  [1, back],
  [1, reload],
  [8, actions(() => (onSim() ? CONTROLS.map((s) => press(s)) : []))],
  [1, actions(() => (onSim() ? [resetAndWait()] : []))],
  [1, actions(() => (onSim() && page.current.engine === "ready" ? [skip(60000), skip(600000), skip(1800000), skipLong(6 * 3600000)] : []))],
  [2, actions(() => (onSim() ? STATEMENTS.map((s) => setSQL(s)) : []))],
  [2, actions(() => (onSim() ? ["#sql-text", "#figure", "#play", "#reset"].map((s) => focus(s)) : []))],
  // The keys of the page, Enter, and Tab: Space 32, a 65, b 66, Enter 13, Tab 9.
  [3, actions(() => (onSim() ? [32, 65, 66, 13, 9].map((code) => ({ PressKey: { code } })) : []))],
  [3, actions(() => (onSim() && page.current.typing ? [{ TypeText: { text: { Regexp: "[ab ]{1,4}" } } }] : []))],
  [4, actions(figureMoves)],
  // Drags of the mouse across the page, which would select its text if anything could.
  [1, actions(() => {
    const v = page.current.view;
    return [[0.05, 0.2, 0.95, 0.8], [0.5, 0.1, 0.1, 0.9], [0.2, 0.5, 0.8, 0.5]].map(([a, b, c, d]) => ({ MouseDrag: { from: { x: v.w * a, y: v.h * b }, to: { x: v.w * c, y: v.h * d }, steps: [2, 10], delayMillis: [0, 10] } }));
  })],
  // Sizes of a phone, a phone on its side, a tablet, and a desktop, to change to in the middle of a run.
  [1, actions(() => [[390, 844], [844, 390], [768, 1024], [1280, 900]].map(([width, height]) => ({ SetViewport: { width, height } })))],
]);
