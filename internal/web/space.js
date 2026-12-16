// The deep-space background behind every page: stars that drift slowly toward you in real perspective (nearer ones
// bigger, brighter and faster), and a little parallax as the mouse moves, near layers more than far ones, so the flat
// page reads as having depth. Settings › This page picks Deep space, Stars only or Flat; the choice stays in this
// browser (localStorage), never in the bot's settings. It draws at most 30 frames a second, stops while the tab is
// hidden, and holds still for prefers-reduced-motion. Served from this origin; the CSP allows no inline script.
(() => {
  const KEY = "prb-bg";
  const root = document.documentElement;
  const read = () => { try { return localStorage.getItem(KEY) || "deep"; } catch (_) { return "deep"; } };
  const apply = (mode) => { root.dataset.bg = ["deep", "stars", "flat"].includes(mode) ? mode : "deep"; };
  apply(read());
  // Settings › This page tells it about a new choice right away.
  document.addEventListener("prb:bg", (e) => {
    try { localStorage.setItem(KEY, e.detail); } catch (_) { /* private window: this page only */ }
    apply(e.detail);
  });

  const canvas = document.getElementById("prb-stars");
  const ctx = canvas && canvas.getContext ? canvas.getContext("2d") : null;
  if (!ctx) return;
  const calm = window.matchMedia("(prefers-reduced-motion: reduce)");
  const layers = [...document.querySelectorAll(".space [data-depth]")];
  const shift = { far: [12, 8], mid: [28, 18], floor: [70, 0] };
  const rnd = (a, b) => a + Math.random() * (b - a);
  const stars = [];
  const respawn = (s) => { s.z = rnd(0.85, 1); s.x = rnd(-2, 2); s.y = rnd(-2, 2); };
  let mx = 0, my = 0, tx = 0, ty = 0, moved = 0, last = 0, raf = 0;

  window.addEventListener("pointermove", (e) => {
    tx = e.clientX / (window.innerWidth || 1) * 2 - 1;
    ty = e.clientY / (window.innerHeight || 1) * 2 - 1;
    moved = performance.now();
  }, { passive: true });

  const frame = (t) => {
    raf = requestAnimationFrame(frame);
    if (last && t - last < 33) return; // ~30 fps is plenty for a slow drift
    const dt = last ? Math.min(0.1, (t - last) / 1000) : 0;
    last = t;
    const mode = root.dataset.bg;
    const still = calm.matches || root.hasAttribute("data-still");
    const speed = still ? 0 : 1;
    const idle = !moved || t - moved > 4000;
    const gx = still ? 0 : idle ? Math.sin(t / 11000) * 0.35 : tx;
    const gy = still ? 0 : idle ? Math.sin(t / 14000) * 0.25 : ty;
    mx += (gx - mx) * 0.06;
    my += (gy - my) * 0.06;
    for (const el of layers) {
      const [sx, sy] = shift[el.dataset.depth] || [0, 0];
      el.style.transform = `translate3d(${(-mx * sx).toFixed(1)}px,${(-my * sy).toFixed(1)}px,0)`;
      if (el.dataset.depth === "floor") el.style.perspectiveOrigin = `calc(50% + ${(mx * sx).toFixed(1)}px) 0px`;
    }
    const w = canvas.clientWidth, h = canvas.clientHeight;
    if (!w || !h || mode === "flat") return;
    const dpr = Math.min(2, window.devicePixelRatio || 1), W = Math.round(w * dpr), H = Math.round(h * dpr);
    if (canvas.width !== W || canvas.height !== H) { canvas.width = W; canvas.height = H; }
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    ctx.clearRect(0, 0, w, h);
    const cx = w / 2, cy = h * 0.42, F = Math.max(w, h) * 0.3; // the vanishing point sits on the floor's horizon
    if (!stars.length) {
      for (let i = 0; i < 240; i++) {
        const z = rnd(0.25, 1);
        stars.push({ z, x: (rnd(0, w) - cx) * z / F, y: (rnd(0, h) - cy) * z / F, tw: rnd(0, 6.3), tint: Math.random() < 0.22 });
      }
    }
    const camX = mx * 0.03, camY = my * 0.02;
    for (const s of stars) {
      s.z -= 0.018 * speed * dt;
      if (s.z < 0.05) respawn(s);
      const k = F / s.z, px = cx + (s.x - camX) * k, py = cy + (s.y - camY) * k;
      if (px < -40 || px > w + 40 || py < -40 || py > h + 40) { if (speed) respawn(s); continue; }
      const near = 1 - s.z, r = 0.35 + near * near * 1.8;
      const a = Math.min(0.75, 0.12 + near * 0.9) * (0.75 + 0.25 * Math.sin(t / 900 + s.tw));
      const col = s.tint ? "rgba(94,230,255," : "rgba(226,240,255,";
      if (speed && near > 0.55) {
        const k2 = F / Math.min(1, s.z + 0.012);
        ctx.strokeStyle = col + (a * 0.3).toFixed(3) + ")";
        ctx.lineWidth = r * 0.9;
        ctx.beginPath(); ctx.moveTo(cx + (s.x - camX) * k2, cy + (s.y - camY) * k2); ctx.lineTo(px, py); ctx.stroke();
      }
      ctx.fillStyle = col + a.toFixed(3) + ")";
      ctx.beginPath(); ctx.arc(px, py, r, 0, 6.2832); ctx.fill();
    }
  };
  const start = () => { if (!raf) { last = 0; raf = requestAnimationFrame(frame); } };
  const stop = () => { cancelAnimationFrame(raf); raf = 0; };
  document.addEventListener("visibilitychange", () => (document.hidden ? stop() : start()));
  if (!document.hidden) start();
})();
