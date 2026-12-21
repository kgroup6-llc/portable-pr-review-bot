// The control panel's behaviour on top of pages that work without it. On the main page and History a PR opens in the
// side panel in place (the panel comes from the same address with &frag=panel), the keys move through the list
// (↑ ↓ or j k), switch level (1–4, main page) and close the panel (Esc). In the panel, the Post buttons say what they
// post as you tick. A page that would reload itself (every minute, or when something finishes) waits while you have
// ticked something, and offers the reload instead. The bar's Auto-approve switch asks before it turns on. ⌘↵ (Ctrl+↵
// off a Mac) presses the main action of the side panel or the review page. Settings › This page sets the background.
// Served from this origin; the CSP allows no inline script.
(() => {
  const $ = (sel, el = document) => el.querySelector(sel);
  const $$ = (sel, el = document) => [...el.querySelectorAll(sel)];

  // ── Holding a reload while you have ticked something ─────────────────────────────────────────────────────────────
  const held = () => $("[data-keep]") !== null;
  let stalePill = null;
  const stale = () => {
    if (stalePill) return;
    stalePill = document.createElement("button");
    stalePill.type = "button";
    stalePill.className = "btn primary stale";
    stalePill.textContent = "New activity: refresh when you're ready";
    stalePill.addEventListener("click", () => location.reload());
    document.body.appendChild(stalePill);
  };
  document.addEventListener("prb:stale", stale);

  const auto = $("[data-autorefresh]");
  if (auto) {
    const every = Number(auto.dataset.autorefresh) * 1000;
    setInterval(() => {
      if (document.hidden) return;
      if (held() || document.activeElement?.matches("input, textarea, select, button")) { stale(); return; }
      location.reload();
    }, every);
  }

  // ── The bar's switches: turning approvals on under your name asks first ─────────────────────────────────────────
  $$("form[data-confirm]").forEach((f) => f.addEventListener("submit", (e) => {
    if (!confirm(f.dataset.confirm)) e.preventDefault();
  }));

  // ── ⌘↵: the main action ──────────────────────────────────────────────────────────────────────────────────────────
  // The main action is the one glowing button: the side panel's "Your move" (Post N & approve, Approve, Start review,
  // Retry, Open on GitHub) or the review page's decision card. ⌘↵ clicks it, nothing more, so its form, the page's own
  // confirmations and the server's checks stay the only judges. Nothing happens while you type in a text box, while
  // the map is open over the page, on a held or repeated key, or when there is no main action (a review running has
  // only Stop, which no key presses).
  const mac = /^(mac|ip(ad|od|hone))/i.test(navigator.userAgentData?.platform || navigator.platform || "");
  const shortcut = mac ? "Meta+Enter" : "Control+Enter";
  const mainAction = () => {
    const b = $("#sp .move .btn.primary") || $(".card.decision .btn.primary");
    return b && !b.disabled && !b.hidden && b.offsetParent !== null ? b : null;
  };
  function markMain() {
    $$("[data-main-key]").forEach((b) => { b.removeAttribute("aria-keyshortcuts"); b.removeAttribute("data-main-key"); });
    const b = mainAction();
    if (!b) return;
    b.setAttribute("aria-keyshortcuts", shortcut);
    b.setAttribute("data-main-key", "");
    if (!b.title) b.title = (mac ? "⌘↵" : "Ctrl+↵") + " does this";
  }
  $$("kbd[data-mod]").forEach((k) => { k.textContent = mac ? "⌘" : "Ctrl"; });
  const typing = (t) => t?.isContentEditable || t?.matches?.("textarea, select") ||
    (t?.matches?.("input") && !["checkbox", "radio", "button", "submit", "reset", "range", "color", "file"].includes(t.type));
  document.addEventListener("keydown", (e) => {
    if (e.key !== "Enter" || e.shiftKey || e.altKey || e.isComposing) return;
    if (!(mac ? e.metaKey && !e.ctrlKey : e.ctrlKey && !e.metaKey)) return;
    if (typing(e.target) || document.querySelector("dialog[open]")) return;
    const b = mainAction();
    if (!b) return;
    e.preventDefault(); // a focused button would take the Enter too
    if (!e.repeat) b.click();
  });

  // ── The panel's Post buttons follow what you tick ────────────────────────────────────────────────────────────────
  const syncMove = (form) => {
    const boxes = $$('input[type=checkbox][name^="f_"]', form);
    if (!boxes.length) return;
    const n = boxes.filter((b) => b.checked).length;
    const note = $("[data-picked]", form);
    if (note) note.textContent = `${n} of ${boxes.length} ticked`;
    const pa = $('[data-act="pa"]', form), p = $('[data-act="p"]', form), a = $('[data-act="a"]', form);
    if (!pa || !p || !a) return;
    pa.hidden = p.hidden = n === 0;
    pa.textContent = `Post ${n} & approve`;
    p.textContent = `Post ${n}, don’t approve`;
    a.textContent = n === 0 ? "Approve" : "Approve without posting";
    pa.classList.toggle("primary", n > 0);
    a.classList.toggle("primary", n === 0);
    a.classList.toggle("ghost", n > 0);
    markMain();
  };
  document.addEventListener("change", (e) => {
    const form = e.target.closest("form[data-move]");
    if (!form) return;
    form.dataset.keep = "1"; // a reload would lose this
    syncMove(form);
  });
  $$("form[data-move]").forEach(syncMove);

  // ── The side panel, swapped in place ─────────────────────────────────────────────────────────────────────────────
  const panel = $("#sp");
  const grid = panel?.parentElement;
  const cp = $("[data-cp]");
  // Running reviews open with a full load, so running.js keeps their clock and steps live.
  const swaps = panel && !(cp && cp.dataset.level === "progress");
  const rows = () => $$(".lrow[data-id], tr[data-open]");
  const idOf = (row) => row.dataset.id || row.dataset.open;
  const linkOf = (row) => $("a.ttl", row);
  const current = () => rows().find((r) => r.classList.contains("on"));

  const urlFor = (id) => {
    const u = new URL(location.href);
    u.searchParams.set("open", id);
    u.searchParams.delete("frag");
    u.searchParams.delete("msg");
    u.searchParams.delete("confirm");
    if (cp) u.searchParams.set("level", cp.dataset.level);
    return u;
  };
  const mark = (id) => rows().forEach((r) => {
    const on = idOf(r) === String(id);
    r.classList.toggle("on", on);
    const a = linkOf(r);
    if (a) on ? a.setAttribute("aria-current", "true") : a.removeAttribute("aria-current");
  });
  // loading numbers each panel asked for, so only the last one asked lands (and closing cancels the rest); the row is
  // marked at once, so quick ↓ presses move on from the PR you last asked for, not the one still loading.
  let loading = 0;
  const open = async (id, focus) => {
    if (held() && !confirm("Leave what you ticked on this PR?")) return;
    const u = urlFor(id);
    const frag = new URL(u);
    frag.searchParams.set("frag", "panel");
    const ticket = ++loading;
    mark(id);
    try {
      const res = await fetch(frag, { cache: "no-store", headers: { Accept: "text/html" } });
      if (!res.ok) throw new Error(String(res.status));
      const html = await res.text();
      if (ticket !== loading) return; // a later click won
      panel.innerHTML = html;
      panel.hidden = false;
      grid?.classList.add("has-panel");
      mark(id);
      history.replaceState(null, "", u);
      $$("form[data-move]", panel).forEach(syncMove);
      markMain();
      panel.scrollTop = 0;
      if (focus) $(".sp-title", panel)?.setAttribute("tabindex", "-1"), $(".sp-title", panel)?.focus({ preventScroll: true });
      const row = rows().find((r) => idOf(r) === String(id));
      row?.scrollIntoView({ block: "nearest" });
    } catch (_) {
      location.href = u.href; // the page itself still works
    }
  };
  const close = () => {
    if (held() && !confirm("Leave what you ticked on this PR?")) return;
    loading++; // a panel still loading must not open again after this
    panel.hidden = true;
    panel.innerHTML = "";
    grid?.classList.remove("has-panel");
    mark("");
    const u = new URL(location.href);
    u.searchParams.set("open", "none");
    u.searchParams.delete("msg");
    history.replaceState(null, "", u);
  };
  const step = (d) => {
    const list = rows();
    if (!list.length) return;
    const i = list.indexOf(current());
    const next = list[Math.max(0, Math.min(list.length - 1, i < 0 ? 0 : i + d))];
    if (!next) return;
    if (swaps) open(idOf(next));
    else location.href = linkOf(next)?.href || urlFor(idOf(next)).href;
  };

  if (swaps) {
    document.addEventListener("click", (e) => {
      if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
      const nav = e.target.closest("#sp [data-step], #sp [data-close]");
      if (nav) {
        e.preventDefault();
        nav.hasAttribute("data-close") ? close() : step(Number(nav.dataset.step));
        return;
      }
      const row = e.target.closest(".lrow[data-id], tr[data-open]");
      if (!row) return;
      // Links to a PR's timeline or to GitHub, and the row's own buttons, keep doing what they say.
      const hit = e.target.closest("a, button, form, input, label, select, summary");
      if (hit && hit !== linkOf(row)) return;
      e.preventDefault();
      open(idOf(row), false);
    });
  }

  document.addEventListener("keydown", (e) => {
    if (e.metaKey || e.ctrlKey || e.altKey || e.defaultPrevented) return;
    if (document.querySelector("dialog[open]")) return; // the map over the page has the keys; Esc closes it
    const t = e.target;
    if (t.closest?.("input, textarea, select, [contenteditable=true], .drawer, details.vmenu[open]")) return;
    if (!rows().length && !cp) return;
    switch (e.key) {
      case "ArrowDown": case "j": e.preventDefault(); step(1); break;
      case "ArrowUp": case "k": e.preventDefault(); step(-1); break;
      case "Escape": if (panel && !panel.hidden) { e.preventDefault(); swaps ? close() : (location.href = $("#sp [data-close]")?.href || "/"); } break;
      case "1": case "2": case "3": case "4": {
        if (!cp) return;
        const level = ["needs", "stuck", "progress", "handled"][Number(e.key) - 1];
        if (held() && !confirm("Leave what you ticked on this PR?")) return;
        location.href = "/?level=" + level + (new URLSearchParams(location.search).get("view") === "map" ? "&view=map" : "");
        break;
      }
    }
  });

  markMain();

  // ── Settings › This page › Background: kept in this browser only ────────────────────────────────────────────────
  const choice = $("[data-bg-choice]");
  if (choice) {
    const mode = document.documentElement.dataset.bg || "deep";
    $$("input[data-bg]", choice).forEach((r) => {
      r.checked = r.dataset.bg === mode;
      r.addEventListener("change", () => {
        if (r.checked) document.dispatchEvent(new CustomEvent("prb:bg", { detail: r.dataset.bg }));
      });
    });
  }

  // "Show on the map" (the side panel, the review page): the repo's map with this PR on it, over the page. map.js loads
  // the first time it is needed; without script, or if it can't load, the link opens the map as a page of its own.
  document.addEventListener("click", (e) => {
    const a = e.target.closest?.("[data-map-open]");
    if (!a || e.defaultPrevented || e.button || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    e.preventDefault();
    const href = a.getAttribute("href");
    if (window.prbMap) { window.prbMap.open(href); return; }
    const s = document.createElement("script");
    s.src = "/map.js";
    s.onload = () => (window.prbMap ? window.prbMap.open(href) : (location.href = href));
    s.onerror = () => { location.href = href; };
    document.head.append(s);
  });
})();
