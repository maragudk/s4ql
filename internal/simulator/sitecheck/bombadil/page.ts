// The state of the pages of the site that the properties read. It is a module of its own, as a
// specification may export only properties and actions.
import { extract } from "@antithesishq/bombadil/browser";

// page is what a property needs of the page in a state. sim is false on the front page.
export const page = extract((state) => {
  const d = state.document, w = state.window, html = d.documentElement;
  const view = { w: html.clientWidth, h: Math.max(html.clientHeight, w.innerHeight), scrollW: html.scrollWidth };
  const sel = w.getSelection();
  const active = d.activeElement;
  const field = !!(active && active.closest && active.closest("textarea, input, select"));
  const selection = sel && sel.rangeCount && !sel.isCollapsed && !field ? sel.toString().trim() : "";
  const fig = d.getElementById("figure");
  if (!fig || !d.getElementById("play")) return { sim: false, view, selection };
  const $ = (id) => d.getElementById(id);
  const failure = $("failure");
  const buttons = [...d.querySelectorAll("[data-instance] [data-a], #requests [data-target]")];
  const r = fig.getBoundingClientRect(), frame = fig.parentElement, fr = frame.getBoundingClientRect();
  const m = new w.DOMMatrix(w.getComputedStyle(fig).transform);
  const svg = $("dancer");
  // The columns of the grid with a pixel of its pose, as px in the viewport: they stand on the line,
  // and not the empty margin of its box.
  const path = svg && svg.firstElementChild, bbox = path && path.getAttribute("d") ? path.getBBox() : { x: 0, width: 15 };
  const px = r.width / 15;
  return {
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
      left: r.left + px * bbox.x,
      right: r.left + px * (bbox.x + bbox.width),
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
