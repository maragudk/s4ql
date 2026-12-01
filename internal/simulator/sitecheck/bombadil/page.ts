// The state of the pages of the site that the properties read. It is a module of its own, as a
// specification may export only properties and actions.
import { extract } from "@antithesishq/bombadil/browser";

// page is what a property needs of the page in a state. site is false off the site, as on Chrome's
// page of a load that failed, and sim is false off the simulator's page.
export const page = extract((state) => {
  const d = state.document, w = state.window, html = d.documentElement;
  const site = w.location.protocol === "http:" && ["127.0.0.1", "localhost"].includes(w.location.hostname);
  const view = { w: html.clientWidth, h: Math.max(html.clientHeight, w.innerHeight), scrollW: html.scrollWidth };
  const sel = w.getSelection();
  const active = d.activeElement;
  const field = !!(active && active.closest && active.closest("textarea, input, select"));
  const selection = sel && sel.rangeCount && !sel.isCollapsed && !field ? sel.toString().trim() : "";
  const fig = d.getElementById("figure");
  if (!site || !fig || !d.getElementById("play")) return { site, sim: false, view, selection };
  const $ = (id) => d.getElementById(id);
  const failure = $("failure");
  const buttons = [...d.querySelectorAll("[data-instance] [data-a], #requests [data-target]")];
  const r = fig.getBoundingClientRect(), frame = fig.parentElement, fr = frame.getBoundingClientRect();
  const m = new w.DOMMatrix(w.getComputedStyle(fig).transform);
  const svg = $("dancer");
  // The first and last column of the body of its pose, as the page gives them in data-cols, and as
  // px in the viewport: they stand on the line, and not the empty margin of its box, nor the dots of
  // a dizzy pose, which are in the air beside its head.
  const cols = svg && svg.dataset.cols ? svg.dataset.cols.split(" ").map(Number) : [0, 14];
  const px = r.width / 15;
  return {
    site,
    sim: true,
    view,
    selection,
    typing: active === $("sql-text"),
    engine: html.dataset.engine || "",
    t: Number(html.dataset.t || 0),
    playing: html.dataset.playing === "true",
    commits: Number(html.dataset.commits || 0),
    halted: !failure.hidden,
    halt: failure.hidden ? "" : (failure.querySelector("strong") || failure).textContent,
    play: !$("play").disabled,
    turbo: !$("turbo").disabled,
    reset: !$("reset").disabled,
    run: !$("sql-run").disabled,
    sqlLength: [...$("sql-text").value].length,
    busy: html.dataset.busy === "true",
    pending: $("sql").dataset.pending === "true",
    waiting: $("sql").dataset.waiting === "true",
    sqlStatus: $("sql-status").textContent,
    target: $("requests").dataset.target || "",
    requests: ["writes", "deletes", "reads", "failed"].map((k) => Number($("requests").dataset[k] || 0)),
    enabled: buttons.filter((b) => !b.disabled).length,
    // Whether the switch of the requests is on: off while an action waits or is on its way.
    switchOn: [...d.querySelectorAll("#requests [data-target]")].some((b) => !b.disabled),
    pressed: buttons.filter((b) => b.dataset.a && b.getAttribute("aria-pressed") === "true").length,
    figure: {
      // Whether a framed box of the page holds it. An extractor runs in the page, and sees nothing of
      // this module, so the selector is here.
      frame: frame.matches(".requests, .node, .box, .s3, .logs, .ask-box"),
      aloft: fig.hasAttribute("data-aloft"),
      away: fig.dataset.away || "",
      portals: d.querySelectorAll(".portal").length,
      left: r.left + px * cols[0],
      right: r.left + px * (cols[1] + 1),
      width: r.width,
      height: r.height,
      // Where its feet are without the lift of a poke, and the top line of its frame.
      feet: r.bottom - m.m42,
      line: fr.top,
      frameLeft: fr.left,
      frameRight: fr.right,
      lift: -m.m42,
      clip: fig.style.clipPath || "",
      drawn: !!(svg && svg.firstElementChild && svg.firstElementChild.getAttribute("d")),
      shown: w.getComputedStyle(fig).visibility !== "hidden" && w.getComputedStyle(fig).display !== "none",
    },
  };
});

// watch is what the page did between the states that Bombadil captures, counted in its own animation
// frames: how long, until now, the page has played with fake time standing still and no command on
// its way to the engine, and how long the figure has not been at rest. Each is in frames and in ms
// of the page's clock, and a property holds unless both are past its bound. A slow or loaded machine
// draws fewer frames in a second and gives the page less of each, so it makes the count of frames
// grow slower and never faster: the page has had each frame counted to start its work in, and each
// ms to let its animations end, which go by the clock. The first state of each load starts the
// count, by a loop of requestAnimationFrame that the extractor leaves in the page, and nothing before
// it is counted.
export const watch = extract((state) => {
  const w = state.window, d = state.document;
  if (!w.__s4qlWatch) {
    const out = { stallFrames: 0, stallMs: 0, restlessFrames: 0, restlessMs: 0, strayDrop: "" };
    let t = null, from = null;
    // count adds a frame to the count k while on is true, and starts it over otherwise.
    const count = (k, on, now) => {
      if (on) out[k + "Frames"]++, out[k + "Ms"] = now - from[k];
      else out[k + "Frames"] = 0, out[k + "Ms"] = 0, from[k] = now;
    };
    // A page that back or forward brings back from the browser's cache starts its counts over, as
    // the time it was away is none of its own.
    w.addEventListener("pageshow", (e) => {
      if (e.persisted) t = null, from = null;
    });
    const tick = (now) => {
      if (!from) {
        from = { stall: now, restless: now };
        for (const k of ["stallFrames", "stallMs", "restlessFrames", "restlessMs"]) out[k] = 0;
      }
      const html = d.documentElement, $ = (id) => d.getElementById(id);
      const fig = $("figure"), play = $("play"), reset = $("reset"), failure = $("failure");
      const sim = !!(fig && play && reset && failure);
      // Playing with fake time standing still and nothing on its way: each frame of the page starts a
      // step of playback when none is on its way, and each step moves fake time.
      const tNow = html.dataset.t;
      const stalled = sim && html.dataset.playing === "true" && html.dataset.busy !== "true" && !reset.disabled && failure.hidden && tNow === t;
      t = tNow;
      count("stall", stalled, now);
      // The figure at rest: on a frame, not carried, falling, or away, with no portal open and no lift
      // of a poke.
      let restless = false;
      if (sim) {
        const m = new w.DOMMatrix(w.getComputedStyle(fig).transform);
        restless = !fig.parentElement.matches(".requests, .node, .box, .s3, .logs, .ask-box") || fig.hasAttribute("data-aloft") ||
          !!fig.dataset.away || d.querySelectorAll(".portal").length > 0 || Math.abs(m.m42) >= 0.5;
      }
      count("restless", restless, now);
      w.requestAnimationFrame(tick);
    };
    w.__s4qlWatch = out;
    w.requestAnimationFrame(tick);
    // A drop of the figure, judged in the dispatch of the event that lets it go, so that no clock is
    // involved: the figure's listener on its own element lands it, between this page's listener of
    // the capture phase, which sees where its feet are while it is carried, and its listener of the
    // bubble phase, which sees where it went. It goes away through the portals, or it is in the frame
    // that it falls to, whose top line is level with its feet or below them, by page.js's 2 px, PX,
    // and reaches over them.
    // Only a press that started on the figure at rest and picked it up counts, and not under reduced
    // motion, where a drop with no line under its feet lands on a line in view at once. The press of
    // another pointer meanwhile, such as a second finger, does not end the one that is followed.
    let pressed = null, held = null;
    w.addEventListener("pointerdown", (e) => {
      const fig = d.getElementById("figure");
      if (fig && fig.contains(e.target) && !fig.hasAttribute("data-aloft") && !fig.dataset.away) pressed = e.pointerId;
    }, true);
    const up = (e) => {
      const fig = d.getElementById("figure");
      held = null;
      if (!fig || e.pointerId !== pressed) return;
      pressed = null;
      if (!fig.hasAttribute("data-aloft") || w.matchMedia("(prefers-reduced-motion: reduce)").matches) return;
      const r = fig.getBoundingClientRect();
      held = { x: r.left + r.width / 2, feet: r.bottom };
    };
    const landed = () => {
      const fig = d.getElementById("figure"), h = held;
      held = null;
      if (!fig || !h || fig.dataset.away || out.strayDrop) return;
      const frame = fig.parentElement, fr = frame.getBoundingClientRect();
      if (frame.matches(".requests, .node, .box, .s3, .logs, .ask-box") && fr.top >= h.feet - 2.01 && fr.left - 0.5 <= h.x && h.x <= fr.right + 0.5) return;
      out.strayDrop = `let go with its feet at ${Math.round(h.x)}, ${Math.round(h.feet)}, it went to ${frame.className || frame.tagName} from ${Math.round(fr.left)} to ${Math.round(fr.right)}, with its line at ${Math.round(fr.top)}`;
    };
    for (const type of ["pointerup", "pointercancel"]) {
      w.addEventListener(type, up, true);
      w.addEventListener(type, landed);
    }
  }
  const o = w.__s4qlWatch;
  return { ...o };
});
