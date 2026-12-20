// Teste le panneau du shell dans Chromium : la vraie page servie par le daemon
// (sa CSP stricte, son nonce, xterm.js embarqué), avec l'API et le WebSocket
// simulés par le navigateur. Ordinateur et mobile, clair et sombre.
//
//   node tests/ui/shell.mjs <dossier des captures>
//
// Puis, contre le vrai daemon, sans simulation : une page de preview ne peut
// ni demander de ticket, ni ouvrir le WebSocket du shell, ni lire l'API.
import { createRequire } from "node:module";
import { previews } from "./donnees.mjs";
const require = createRequire(process.env.HOME + "/.local/share/preview/playwright/package.json");
const { chromium } = require("playwright-core");
const out = process.argv[2] || "/tmp/ui-shell";
const UI = process.env.UI || "http://dev.10-77-0-1.nip.io";

const browser = await chromium.launch({ executablePath: "/usr/bin/chromium-headless-shell", chromiumSandbox: true,
  args: ["--host-resolver-rules=MAP *.10-77-0-1.nip.io 10.77.0.1"] });
const sizes = { ordinateur: { viewport: { width: 1440, height: 900 } },
  mobile: { viewport: { width: 390, height: 844 }, deviceScaleFactor: 2, isMobile: true, hasTouch: true } };
const problems = [];
let checks = 0;
const ok = (cond, what) => { checks++; if (!cond) problems.push("ÉCHEC " + what); };
const wait = (ms) => new Promise((r) => setTimeout(r, ms));

const contrastCheck = () => {
  const parse = (c) => { let m = c.match(/[\d.]+/g).map(Number); if (c.startsWith("color(")) m = m.map((v, i) => (i < 3 ? v * 255 : v)); return m; };
  const lum = (c) => { const [r, g, b] = parse(c).slice(0, 3).map((v) => { v /= 255; return v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4; }); return 0.2126 * r + 0.7152 * g + 0.0722 * b; };
  const alpha = (c) => { const m = parse(c); return m.length > 3 ? m[3] : 1; };
  const bad = [], seen = new Set();
  const root = document.getElementById("shell");
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  while (walker.nextNode()) {
    const n = walker.currentNode, e = n.parentElement;
    // Le contenu du terminal a ses propres couleurs (palette vérifiée à part).
    if (!n.textContent.trim() || seen.has(e) || e.closest("svg,[aria-hidden=true],.xterm")) continue;
    seen.add(e);
    const r = e.getBoundingClientRect(); if (!r.width || !r.height) continue;
    const cs = getComputedStyle(e); if (cs.visibility === "hidden" || Number(cs.opacity) < 0.5) continue;
    let bg = null, x = e;
    while (x) { const b = getComputedStyle(x).backgroundColor; if (b && alpha(b) > 0.9) { bg = b; break; } x = x.parentElement; }
    bg = bg || getComputedStyle(document.documentElement).backgroundColor;
    const a = lum(cs.color), b = lum(bg), ratio = (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05);
    const large = parseFloat(cs.fontSize) >= 24 || (parseFloat(cs.fontSize) >= 18.66 && Number(cs.fontWeight) >= 700);
    if (ratio < (large ? 3 : 4.5)) bad.push(`${ratio.toFixed(2)} « ${n.textContent.trim().slice(0, 40)} »`);
  }
  return bad;
};
const tapCheck = () => Array.from(document.querySelectorAll("#shell button, #shell [role=tab], #shell .menu-item"))
  .filter((e) => e.offsetParent && !e.closest("[hidden]"))
  .map((e) => [e, e.getBoundingClientRect()])
  .filter(([, r]) => r.width && (r.height < 43.5 || r.width < 43.5))
  .map(([e, r]) => `${Math.round(r.width)}×${Math.round(r.height)} ${e.tagName.toLowerCase()} « ${(e.textContent || e.getAttribute("aria-label") || "").trim().slice(0, 30)} »`);

// Palette du terminal : chaque couleur ANSI lisible sur son fond (3:1, texte de terminal).
{
  const ctx = await browser.newContext();
  const p = await ctx.newPage();
  await p.goto(UI + "/");
  const src = await (await p.request.get(UI + "/shell.js")).text();
  for (const theme of ["light", "dark"]) {
    const block = src.match(new RegExp(theme + ": \\{ background: \"(#[0-9a-f]{6})\"([^}]*)\\}"));
    const bg = block[1];
    const lum = (h) => { const [r, g, b] = [1, 3, 5].map((i) => parseInt(h.slice(i, i + 2), 16) / 255).map((v) => v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4); return 0.2126 * r + 0.7152 * g + 0.0722 * b; };
    for (const [, name, hex] of block[2].matchAll(/(\w+): "(#[0-9a-f]{6})"/g)) {
      if (/^(cursorAccent|selectionBackground)$/.test(name)) continue;
      if (theme === "dark" && name === "black") continue; // noir sur noir : voulu par les programmes
      const a = lum(hex), b = lum(bg), ratio = (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05);
      ok(ratio >= (name === "foreground" ? 7 : 3), `palette ${theme} : ${name} ${hex} sur ${bg} = ${ratio.toFixed(2)}`);
    }
  }
  await ctx.close();
}

// ---- page simulée ----
async function open(size, scheme, o) {
  const ctx = await browser.newContext({ ...sizes[size], colorScheme: scheme });
  const page = await ctx.newPage();
  const calls = [], sent = [], sockets = [];
  const st = { tabs: o.tabs ? o.tabs.map((t) => ({ ...t })) : [], available: o.available !== false };
  page.on("console", (m) => { if (m.type() === "error" && !/Failed to load resource/.test(m.text())) problems.push(`${o.name}/${size}/${scheme} console : ${m.text()}`); });
  page.on("pageerror", (e) => problems.push(`${o.name}/${size}/${scheme} exception : ${e.message}`));
  await page.addInitScript((open) => { localStorage.setItem("preview.shell", open ? "open" : "closed"); localStorage.removeItem("preview.shell.tab"); }, !!o.open);
  await page.route("**/api/**", async (route) => {
    const req = route.request(), u = new URL(req.url()).pathname;
    calls.push({ m: req.method(), u, ui: req.headers()["x-preview-ui"] });
    if (u === "/api/session") return route.fulfill({ json: { via: "cookie", id: "s1" } });
    if (u === "/api/previews") return route.fulfill({ json: previews });
    if (u === "/api/shares") return route.fulfill({ json: [] });
    if (u === "/api/shell" && req.method() === "GET") return route.fulfill({ json: st.available
      ? { available: true, tabs: st.tabs, max: 12 } : { available: false, error: "tmux n'est pas installé : lance `sudo deploy/install.sh shell` sur le VPS", tabs: [] } });
    if (u === "/api/shell" && req.method() === "POST") {
      const body = req.postDataJSON() || {};
      const n = Math.max(0, ...st.tabs.map((t) => Number(t.id.slice(1)))) + 1;
      const p = previews.find((x) => x.id === body.preview);
      const tab = { id: "s" + n, title: p ? p.id : "shell " + n, dir: p ? p.path : "/home/dev", created: new Date().toISOString(), clients: 0 };
      st.tabs.push(tab);
      return route.fulfill({ json: tab });
    }
    let m = u.match(/^\/api\/shell\/(s\d+)\/(ticket|close)$/);
    if (m && m[2] === "ticket") return st.tabs.some((t) => t.id === m[1]) ? route.fulfill({ json: { ticket: "t-" + m[1] + "-" + calls.length } }) : route.fulfill({ status: 404, json: { error: "onglet introuvable" } });
    if (m && m[2] === "close") { st.tabs = st.tabs.filter((t) => t.id !== m[1]); return route.fulfill({ json: { ok: true } }); }
    return route.fulfill({ status: 404, json: { error: "inconnu" } });
  });
  // Faux serveur : une invite, l'écho de ce qui est tapé.
  await page.routeWebSocket(/\/api\/shell\/s\d+\/ws/, (ws) => {
    const url = new URL(ws.url());
    const tab = url.pathname.split("/")[3];
    const sock = { tab, url, ws, in: [] };
    sockets.push(sock);
    ws.send(Buffer.from(`\x1b[1;32mdev@vps\x1b[0m:\x1b[1;34m~/${tab}\x1b[0m$ `));
    if (o.fill) ws.send(Buffer.from(o.fill));
    ws.onMessage((msg) => {
      if (typeof msg === "string") { sock.in.push({ resize: JSON.parse(msg) }); return; }
      const s = msg.toString("latin1");
      sock.in.push(s); sent.push(s);
      ws.send(Buffer.from(s === "\r" ? "\r\n$ " : s));
    });
  });
  await page.goto(UI + "/");
  await wait(o.open ? 1400 : 700);
  return { ctx, page, calls, sent, sockets, st };
}

const ls = "\x1b[1;34mboutique\x1b[0m  \x1b[1;34mcommerce-api\x1b[0m  \x1b[1;34msite-asso\x1b[0m  notes.md\r\n" +
  "$ git status\r\nSur la branche \x1b[32mmain\x1b[0m\r\nModifications qui ne seront pas validées :\r\n  \x1b[31mmodifié :         src/panier.ts\x1b[0m\r\n" +
  "$ npm run build\r\n\x1b[33mattention\x1b[0m : 2 dépendances obsolètes\r\n\x1b[32m✓\x1b[0m construit en 4,2 s\r\n";
const twoTabs = [{ id: "s1", title: "shell 1", dir: "/home/dev", created: new Date().toISOString(), clients: 0 },
  { id: "s2", title: "boutique-main", dir: previews[0].path, created: new Date().toISOString(), clients: 0 }];
const scenes = [
  ["40-shell-replie", { tabs: twoTabs }],
  ["41-shell-ouvert", { open: true, tabs: twoTabs, fill: ls }],
  ["42-shell-indisponible", { open: true, available: false }],
  ["43-shell-menu", { open: true, tabs: twoTabs, act: async (page) => { await page.click("[data-k=sh-new]"); await wait(200); } }],
];
for (const size of ["ordinateur", "mobile"]) for (const scheme of ["light", "dark"]) for (const [name, o] of scenes) {
  const { ctx, page } = await open(size, scheme, { ...o, name });
  if (o.act) await o.act(page);
  await page.screenshot({ path: `${out}/${name}-${size}-${scheme}.png` });
  for (const c of await page.evaluate(contrastCheck)) problems.push(`${name}-${size}-${scheme} contraste ${c}`);
  if (size === "mobile") for (const t of await page.evaluate(tapCheck)) problems.push(`${name}-${size} cible ${t}`);
  ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `${name}-${size}-${scheme} sans débordement horizontal`);
  if (o.open && o.available !== false) ok(await page.isVisible(".sh-term .xterm-screen"), `${name}-${size}-${scheme} terminal affiché`);
  await ctx.close();
}

// ---- parcours ----
for (const size of ["ordinateur", "mobile"]) {
  const tag = (x) => `${x} (${size})`;
  // Première ouverture : aucun onglet, un onglet est créé et attaché.
  const { ctx, page, calls, sent, sockets, st } = await open(size, "light", { name: "parcours", tabs: [] });
  ok(await page.isVisible("#shell .sh-toggle"), tag("barre du shell sur l'accueil"));
  ok(!(await page.isVisible(".sh-term")), tag("replié au départ"));
  await page.click("#shell .sh-toggle");
  await wait(1200);
  ok(st.tabs.length === 1 && calls.some((c) => c.m === "POST" && c.u === "/api/shell"), tag("premier onglet créé à l'ouverture"));
  ok(sockets.length === 1 && sockets[0].url.searchParams.get("ticket") && /^\d+$/.test(sockets[0].url.searchParams.get("cols")), tag("WebSocket ouvert avec un ticket et la taille"));
  ok(calls.filter((c) => c.u.startsWith("/api/shell")).every((c) => c.ui === "1"), tag("X-Preview-UI sur chaque appel du shell"));
  // Saisie.
  await page.click(".sh-term");
  await page.keyboard.type("ls");
  await page.keyboard.press("Enter");
  await wait(300);
  ok(sent.join("") === "ls\r", tag("saisie envoyée au terminal : " + JSON.stringify(sent.join(""))));
  ok((await page.textContent(".sh-term .xterm-rows")).includes("ls"), tag("écho affiché"));
  // Ctrl+K va au terminal, pas à la recherche de l'interface.
  sent.length = 0;
  await page.keyboard.press("Control+k");
  await wait(200);
  ok(sent.includes("\x0b") && !(await page.isVisible("dialog[open]")), tag("Ctrl+K reste au terminal"));
  if (size === "mobile") {
    // Touches du mobile : Ctrl puis c, Échap, Tab, flèches, historique.
    ok(await page.isVisible(".sh-keys"), tag("rangée de touches"));
    sent.length = 0;
    await page.click(".sh-ctrl");
    ok((await page.getAttribute(".sh-ctrl", "aria-pressed")) === "true", tag("Ctrl verrouillé"));
    await page.keyboard.type("c");
    await wait(150);
    ok(sent.includes("\x03") && (await page.getAttribute(".sh-ctrl", "aria-pressed")) === "false", tag("Ctrl+C envoyé, Ctrl relâché"));
    for (const [label, seq] of [["Échap", "\x1b"], ["Tab", "\t"], ["Flèche haut", "\x1b[A"], ["Flèche gauche", "\x1b[D"], ["Remonter dans l'historique", "\x1b[5;2~"]]) {
      sent.length = 0;
      await page.click(`.sh-key[aria-label="${label}"]`);
      await wait(120);
      ok(sent.join("") === seq || (label.startsWith("Flèche") && sent.join("") === seq.replace("[", "O")), tag(label + " → " + JSON.stringify(sent.join(""))));
    }
    sent.length = 0;
    await page.click(".sh-ctrl");
    await page.click('.sh-key[aria-label="Flèche gauche"]');
    await wait(120);
    ok(sent.join("") === "\x1b[1;5D", tag("Ctrl+← (mot précédent)"));
    const box = await page.locator("#shell").boundingBox();
    ok(box && box.y <= 1 && box.height >= 800, tag("plein écran sur le téléphone"));
  } else {
    ok(!(await page.isVisible(".sh-keys")), tag("pas de rangée de touches à la souris"));
    // Ctrl+` replie, puis rouvre (rattachement : nouveau ticket).
    await page.keyboard.press("Control+Backquote");
    await wait(300);
    ok(!(await page.isVisible(".sh-term")), tag("Ctrl+` replie le shell"));
    await page.keyboard.press("Control+Backquote");
    await wait(900);
    ok(await page.isVisible(".sh-term") && sockets.length === 2, tag("Ctrl+` rouvre et se rattache"));
  }
  // Un onglet dans le dossier d'une preview, depuis le menu +.
  await page.click("[data-k=sh-new]");
  await page.click(`.menu-item:has-text("${previews[1].project} · ${previews[1].branch}")`);
  await wait(900);
  const t2 = st.tabs[st.tabs.length - 1];
  ok(t2 && t2.title === previews[1].id && (await page.getAttribute("#sh-tab-" + t2.id, "aria-selected")) === "true", tag("onglet ouvert dans le dossier de la preview"));
  ok(sockets[sockets.length - 1].tab === t2.id, tag("attaché au nouvel onglet"));
  // Fermeture : confirmée, puis l'onglet disparaît.
  await page.click(`[data-k="sh-x-${t2.id}"]`);
  await wait(200);
  ok(await page.isVisible("dialog[open]"), tag("fermeture demandée"));
  await page.click("dialog[open] .btn-danger");
  await wait(900);
  ok(calls.some((c) => c.u === `/api/shell/${t2.id}/close`) && !(await page.isVisible("#sh-tab-" + t2.id)), tag("onglet fermé"));
  // L'onglet se ferme côté serveur (exit) : 4404, le panneau passe au suivant.
  const n = sockets.length;
  const s1 = st.tabs[0];
  st.tabs.push({ id: "s7", title: "shell 7", dir: "/home/dev", created: new Date().toISOString(), clients: 0 });
  await page.evaluate(() => {}); // laisse la liste se resynchroniser
  sockets[n - 1].ws.close({ code: 4404, reason: "onglet fermé" });
  await wait(900);
  ok((await page.textContent("#toasts")).includes("Onglet fermé"), tag("exit : onglet fermé annoncé"));
  ok(s1 && (await page.getAttribute("#sh-tab-" + s1.id, "aria-selected")) === "true" && sockets.length === n + 1, tag("rattaché à l'onglet restant"));
  // Coupure (redémarrage du daemon) : nouvel essai avec un nouveau ticket.
  const before = calls.filter((c) => /ticket$/.test(c.u)).length;
  sockets[sockets.length - 1].ws.close({ code: 1006 });
  await wait(1800);
  ok(calls.filter((c) => /ticket$/.test(c.u)).length > before && sockets.length === n + 2, tag("reconnexion après une coupure"));
  // Page Accès : pas de shell.
  await page.evaluate(() => { location.hash = "#/acces"; });
  await wait(400);
  ok(!(await page.isVisible("#shell")), tag("pas de shell hors de l'accueil et du détail"));
  await ctx.close();
}

// ---- contre le vrai daemon, sans simulation ----
{
  const ctx = await browser.newContext();
  const page = await ctx.newPage();
  const r = await page.goto(UI + "/");
  const csp = r.headers()["content-security-policy"] || "";
  ok(/script-src 'self';/.test(csp) && /style-src 'self' 'nonce-[0-9a-f]{32}'/.test(csp) && !/script-src[^;]*unsafe/.test(csp), "CSP de la page : scripts 'self', styles par nonce");
  const r2 = await page.request.get(UI + "/");
  ok((r2.headers()["content-security-policy"] || "").match(/nonce-([0-9a-f]+)/)[1] !== csp.match(/nonce-([0-9a-f]+)/)[1], "nonce tiré à chaque chargement");
  ok((await page.request.get(UI + "/vendor/xterm-6.0.0/xterm.js")).headers()["cache-control"].includes("immutable"), "xterm.js gardé en cache");
  ok((await page.request.get(UI + "/api/shell")).status() === 401, "API du shell : connexion requise");
  // Une page servie sous le nom d'une preview (même site que l'interface).
  await page.route("http://site-test.10-77-0-1.nip.io/", (route) => route.fulfill({ body: "<!doctype html><title>preview</title>", contentType: "text/html" }));
  await page.goto("http://site-test.10-77-0-1.nip.io/");
  const res = await page.evaluate(async (ui) => {
    const out = {};
    try { const r = await fetch(ui + "/api/shell/s1/ticket", { method: "POST", credentials: "include", headers: { "X-Preview-UI": "1" } }); out.ticket = r.status; }
    catch (e) { out.ticket = "bloqué"; }
    try { const r = await fetch(ui + "/api/shell", { credentials: "include" }); out.list = r.status; } catch (e) { out.list = "bloqué"; }
    out.ws = await new Promise((done) => {
      const ws = new WebSocket(ui.replace("http", "ws") + "/api/shell/s1/ws?ticket=x");
      ws.onopen = () => done("ouvert");
      ws.onclose = (e) => done("fermé " + e.code);
      setTimeout(() => done("délai"), 4000);
    });
    return out;
  }, UI);
  ok(res.ticket === "bloqué", "une preview ne demande pas de ticket : " + res.ticket);
  ok(res.list === 401 || res.list === "bloqué", "une preview ne lit pas l'API du shell : " + res.list);
  ok(res.ws.startsWith("fermé"), "une preview n'ouvre pas le WebSocket du shell : " + res.ws);
  await ctx.close();
}

await browser.close();
console.log(problems.join("\n"));
console.log(`${checks} vérifications, ${problems.length} problème(s)`);
process.exit(problems.length ? 1 : 0);
