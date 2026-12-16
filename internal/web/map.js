// map.js — the main page's Map view: pan and zoom of the canvas with a level of detail, a numbered pin on every part of
// the map a PR of the level touches, and the link between a pin and its row. The server draws the map and the rows;
// the pins come from the rows (data-areas, data-num), so the list, the keys and the side panel stay the source of
// truth. A pin opens its PR the way a click on its row does. Nothing runs between events: no animation loop, nothing
// while the tab is hidden, and no motion when the system asks for less. Served from this origin; the CSP allows no
// inline script.
(() => {
  "use strict";
  const $ = (s, r = document) => r.querySelector(s), $$ = (s, r = document) => [...r.querySelectorAll(s)];
  const stage = $("#stage"), svg = $("#map-svg"), world = $("#world"), pins = $("#pins"), labels = $("#zone-labels");
  if (!stage || !world || !pins) return;
  const calm = window.matchMedia("(prefers-reduced-motion: reduce)");
  svg.removeAttribute("viewBox"); // from here the script sets the zoom
  stage.classList.add("js");
  const level = $("[data-cp]")?.dataset.level || "needs";
  const num = (el, a) => +el.getAttribute(a);
  const area = (id) => $(`[data-id="${CSS.escape(id)}"]`, world);
  const box = (el) => {
    const r = el.matches("rect") ? el : $("rect", el);
    return { x: num(r, "x"), y: num(r, "y"), w: num(r, "width"), h: num(r, "height") };
  };
  const union = (bs) => {
    if (!bs.length) return { x: 0, y: 0, w: 400, h: 200 };
    const x = Math.min(...bs.map((b) => b.x)), y = Math.min(...bs.map((b) => b.y));
    return { x, y, w: Math.max(...bs.map((b) => b.x + b.w)) - x, h: Math.max(...bs.map((b) => b.y + b.h)) - y };
  };
  const all = union($$(".zone, .node", world).map(box));
  const clamp = (x, a, b) => Math.max(a, Math.min(b, x));
  const rows = () => $$(".lrow[data-id]");
  const rowOf = (id) => rows().find((r) => r.dataset.id === id);
  // The view: a map point p shows at p * k + (x, y). sel is the open row's id, hov the one under the pointer.
  let v = { x: 0, y: 0, k: 1 }, sel = "", hov = "", raf = 0, moved = false; // moved: you panned or zoomed

  function apply() {
    world.setAttribute("transform", `translate(${v.x.toFixed(1)} ${v.y.toFixed(1)}) scale(${v.k.toFixed(4)})`);
    stage.dataset.lod = v.k < 0.58 ? 0 : v.k < 1 ? 1 : 2; // 0: boxes only, 1: names, 2: names and details
    const z = $("#zoom");
    if (z) z.textContent = Math.round(v.k * 100) + "%";
    place();
  }
  // place puts what keeps its size at every zoom: the zone names and the pins.
  function place() {
    for (const l of $$("span:not(.nlabel)", labels)) {
      const el = area(l.dataset.id);
      if (!el) continue;
      const z = box(el);
      l.hidden = z.w * v.k < l.textContent.length * 7 + 24;
      l.style.left = z.x * v.k + v.x + 10 + "px";
      l.style.top = z.y * v.k + v.y + 6 + "px";
    }
    for (const l of $$(".nlabel", labels)) {
      const el = area(l.dataset.id);
      if (!el) continue;
      const b = box(el);
      l.style.left = (b.x + b.w / 2) * v.k + v.x + "px";
      l.style.top = (b.y + b.h) * v.k + v.y + 3 + "px";
    }
    for (const p of $$(".pin", pins)) {
      const el = area(p.dataset.area);
      if (!el) continue;
      const b = box(el), node = el.matches(".node");
      // A node's pin sits on its top right corner, a zone's on its top edge; more pins of one area go side by side.
      p.style.left = (node ? b.x + b.w - 4 : b.x + b.w - 30) * v.k + v.x + p.dataset.i * 24 + "px";
      p.style.top = (node ? b.y + 2 : b.y) * v.k + v.y + "px";
    }
  }
  // target is the view that shows box b, at most at zoom maxK.
  function target(b, maxK, pad) {
    const r = stage.getBoundingClientRect();
    const k = clamp(Math.min((r.width - 2 * pad) / Math.max(b.w, 1), (r.height - 2 * pad) / Math.max(b.h, 1)), 0.2, maxK);
    return { k, x: r.width / 2 - (b.x + b.w / 2) * k, y: r.height / 2 - (b.y + b.h / 2) * k };
  }
  const fit = () => target(all, 1.2, 24);
  // start is the first view: the zones around this level's pins, so their names are readable on a large map, or the
  // whole map when nothing has a pin. Fit (the button, or 0) still shows everything.
  function start() {
    const around = [...new Set($$(".pin", pins).map((p) => p.dataset.area))].map((id) => {
      const el = area(id);
      if (!el) return null;
      const zone = el.matches(".node") && area(el.dataset.zone);
      return box(zone || el);
    }).filter(Boolean);
    return around.length ? target(union(around), 1, 40) : fit();
  }
  function fly(to) {
    cancelAnimationFrame(raf);
    if (calm.matches || document.hidden) { v = to; apply(); return; }
    const from = { ...v }, t0 = performance.now();
    const tick = (now) => {
      const t = Math.min(1, (now - t0) / 300), e = 1 - (1 - t) ** 3;
      v = { x: from.x + (to.x - from.x) * e, y: from.y + (to.y - from.y) * e, k: from.k + (to.k - from.k) * e };
      apply();
      if (t < 1) raf = requestAnimationFrame(tick);
    };
    raf = requestAnimationFrame(tick);
  }
  // zoomed is the view after zooming by f around the stage point (px, py), which stays where it is.
  function zoomed(px, py, f) {
    const k = clamp(v.k * f, 0.2, 3);
    return { k, x: px - (px - v.x) * k / v.k, y: py - (py - v.y) * k / v.k };
  }
  function zoomCentre(f) { const r = stage.getBoundingClientRect(); fly(zoomed(r.width / 2, r.height / 2, f)); }

  // renderPins makes one pin per row and area it touches.
  function renderPins() {
    const seen = {};
    pins.replaceChildren(...rows().flatMap((r) => (r.dataset.areas || "").split(",").filter((a) => a && area(a)).map((a) => {
      const p = document.createElement("button");
      p.type = "button";
      p.className = "pin lv-" + level + (r.dataset.status === "running" ? " live" : "");
      p.dataset.id = r.dataset.id;
      p.dataset.area = a;
      p.dataset.i = seen[a] = (seen[a] ?? -1) + 1;
      p.textContent = r.dataset.num;
      const title = $("a.ttl", r)?.textContent.trim() || "";
      p.title = `${r.dataset.num}. ${title}`;
      p.setAttribute("aria-label", `Open ${title}`);
      return p;
    })));
    for (const l of $$(".nlabel", labels)) l.remove();
    for (const id of new Set($$(".pin", pins).map((p) => p.dataset.area))) {
      const el = area(id);
      if (!el || !el.matches(".node")) continue;
      const l = document.createElement("span");
      l.className = "nlabel";
      l.dataset.id = id;
      l.textContent = $("text", el)?.textContent || id;
      labels.append(l);
    }
    paint();
  }
  // paint lights what the pins touch, and what the open or hovered PR touches.
  function paint() {
    sel = rows().find((r) => r.classList.contains("on"))?.dataset.id || "";
    const focus = hov || sel, touched = new Set(), hit = new Set(), lit = new Set();
    for (const p of $$(".pin", pins)) {
      touched.add(p.dataset.area);
      if (p.dataset.id === focus) hit.add(p.dataset.area);
      p.classList.toggle("on", p.dataset.id === sel);
      p.classList.toggle("hi", p.dataset.id === hov);
    }
    stage.classList.toggle("has-pins", pins.childElementCount > 0);
    for (const n of $$(".node", world)) {
      const id = n.dataset.id;
      n.classList.toggle("touched", touched.has(id));
      n.classList.toggle("hit", hit.has(id));
      if (touched.has(id)) lit.add(n.dataset.zone);
    }
    for (const z of $$(".zone", world)) {
      const id = z.dataset.id;
      z.classList.toggle("lit", lit.has(id) || touched.has(id));
      z.classList.toggle("hit", hit.has(id));
    }
    for (const e of $$(".edge", world)) e.classList.toggle("near", hit.has(e.dataset.a) || hit.has(e.dataset.b));
    for (const r of rows()) r.classList.toggle("pinhi", r.dataset.id === hov);
    place();
  }

  stage.addEventListener("wheel", (e) => {
    e.preventDefault();
    cancelAnimationFrame(raf);
    moved = true;
    const r = stage.getBoundingClientRect();
    // A pinch arrives as a wheel event with ctrlKey.
    if (e.ctrlKey || e.metaKey) v = zoomed(e.clientX - r.left, e.clientY - r.top, Math.exp(-e.deltaY * 0.01));
    else v = { ...v, x: v.x - e.deltaX, y: v.y - e.deltaY };
    apply();
  }, { passive: false });
  stage.addEventListener("pointerdown", (e) => {
    if (e.button || e.target.closest(".pin, .maphud")) return;
    const x0 = e.clientX, y0 = e.clientY, v0 = { ...v };
    stage.setPointerCapture(e.pointerId);
    moved = true;
    stage.classList.add("panning");
    cancelAnimationFrame(raf);
    const move = (ev) => { v = { ...v0, x: v0.x + ev.clientX - x0, y: v0.y + ev.clientY - y0 }; apply(); };
    const up = () => { stage.removeEventListener("pointermove", move); stage.classList.remove("panning"); };
    stage.addEventListener("pointermove", move);
    stage.addEventListener("pointerup", up, { once: true });
    stage.addEventListener("pointercancel", up, { once: true });
  });
  stage.addEventListener("dblclick", (e) => {
    if (e.target.closest(".pin, .maphud")) return;
    const r = stage.getBoundingClientRect();
    fly(zoomed(e.clientX - r.left, e.clientY - r.top, 1.6));
  });
  stage.addEventListener("click", (e) => {
    const zoom = e.target.closest(".maphud button")?.dataset.zoom;
    if (zoom) { moved = zoom !== "fit"; zoom === "fit" ? fly(fit()) : zoomCentre(zoom === "in" ? 1.3 : 1 / 1.3); return; }
    const pin = e.target.closest(".pin");
    if (!pin) return;
    // Open it the way its row opens: the side panel swaps in place (hud.js), or the page follows the row's link.
    const link = $("a.ttl", rowOf(pin.dataset.id) || document.createElement("div"));
    link?.click();
    rowOf(pin.dataset.id)?.scrollIntoView({ block: "nearest" });
  });
  document.addEventListener("pointerover", (e) => {
    const el = e.target.closest?.(".pin, .lrow[data-id]");
    const id = el && (el.matches(".pin") || el.dataset.areas) ? el.dataset.id : "";
    if (id !== hov) { hov = id; paint(); }
  });
  document.addEventListener("keydown", (e) => {
    if (e.metaKey || e.ctrlKey || e.altKey || e.target.closest?.("input, textarea, select, [contenteditable=true]")) return;
    if (e.key === "+" || e.key === "=") zoomCentre(1.3);
    else if (e.key === "-") zoomCentre(1 / 1.3);
    else if (e.key === "0") fly(fit());
  });
  // hud.js marks the open row when it swaps the panel: light that PR's pins too.
  const list = $(".lrows");
  const openNow = () => rows().find((r) => r.classList.contains("on"))?.dataset.id || "";
  if (list) new MutationObserver(() => { if (openNow() !== sel) paint(); })
    .observe(list, { subtree: true, attributes: true, attributeFilter: ["class"] });
  // The side panel opening or closing changes the canvas's width without a window resize: refit until you move it.
  new ResizeObserver(() => { if (!moved) v = start(); apply(); }).observe(stage);

  renderPins();
  v = start();
  apply();
})();
