// Keeps the "Needs you" cards honest while the page sits open in front of you. Every few seconds it asks /waiting.json
// which PRs still wait for you; the server re-checks their state on GitHub first, so one merged or closed since you
// loaded the page drops out of the list. If a card on the page is no longer in that list, the page reloads and the card
// is gone — so you never open one for a PR that's already merged. Served from this origin; the CSP allows no inline
// script, and /waiting.json is a same-origin fetch. These are GitHub reads, not Claude runs.
(() => {
  const cards = () => [...document.querySelectorAll("[data-waiting][data-id]")];
  if (!cards().length) return; // only Needs you lists waiting PRs

  let busy = false;
  const poll = async () => {
    if (document.hidden || busy) return;
    const here = cards();
    if (!here.length) return;
    busy = true;
    try {
      const res = await fetch("/waiting.json", { cache: "no-store" });
      if (!res.ok) return;
      const waiting = new Set(((await res.json()).waiting || []).map(String));
      if (here.some((c) => !waiting.has(c.dataset.id))) {
        // a PR is merged/closed (or was decided elsewhere): re-render without it, unless you have ticked something
        // in the side panel, which a reload would lose; then hud.js offers the reload instead
        if (document.querySelector("[data-keep]")) document.dispatchEvent(new Event("prb:stale"));
        else location.reload();
      }
    } catch (_) {
      // the daemon is busy or restarting: try again next round
    } finally {
      busy = false;
    }
  };

  setInterval(poll, 15000);
  document.addEventListener("visibilitychange", () => !document.hidden && poll());
  setTimeout(poll, 3000); // reconcile a tab that was left open before this load
})();
