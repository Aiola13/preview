// Teste l'interface web servie par le daemon (127.0.0.1:4000) dans Chromium,
// sur ordinateur et mobile, en clair et en sombre. L'API est simulée par le
// navigateur : aucun mot de passe ni aucune donnée réels.
//
//   node tests/ui/ui.mjs <dossier des captures>
//
// Pour chaque état : capture pleine page, erreurs console (dont les violations
// de CSP), contraste WCAG AA du texte, cibles tactiles de 44 px sur mobile.
// Puis des parcours : Ctrl+K, menu au clavier, copie en http, confirmation de
// suppression, recherche et pause du journal, focus gardé pendant les mises à jour.
import { createRequire } from "node:module";
import { previews, twenty, longBranch, logs, shareOpen, sharePreparing, shareChanged, shareFailed } from "./donnees.mjs";
const require = createRequire(process.env.HOME + "/.local/share/preview/playwright/package.json");
const { chromium } = require("playwright-core");
const out = process.argv[2] || "/tmp/ui";
// L'adresse publiée, en http : 127.0.0.1 compterait comme un contexte sécurisé
// et cacherait la copie sans API du presse-papiers.
const UI = process.env.UI || "http://dev.10-77-0-1.nip.io";

const browser = await chromium.launch({ executablePath: "/usr/bin/chromium-headless-shell", chromiumSandbox: true,
  args: ["--host-resolver-rules=MAP *.10-77-0-1.nip.io 10.77.0.1"] });
const sizes = { ordinateur: { viewport: { width: 1440, height: 900 } },
  mobile: { viewport: { width: 390, height: 844 }, deviceScaleFactor: 2, isMobile: true, hasTouch: true } };
const problems = [];
let checks = 0;
const ok = (cond, what) => { checks++; if (!cond) problems.push("ÉCHEC " + what); };

// Fausses captures de site, dessinées une fois.
async function fakeShot(w, h, broken) {
  const ctx = await browser.newContext({ viewport: { width: w, height: h } });
  const p = await ctx.newPage();
  await p.setContent(`<body style="margin:0;font:16px sans-serif;background:#fbf6ef">
    <div style="background:#23324a;color:#fff;padding:14px 24px">Boutique</div>
    <div style="display:flex;gap:24px;padding:32px 24px;flex-wrap:wrap"><div style="flex:1;min-width:200px">
    <h1 style="color:#23324a">Nouveautés d'hiver</h1><p>Livraison offerte dès 40 €.</p>
    <span style="background:#e8a33d;padding:10px 16px;border-radius:6px">Voir la sélection</span></div>
    <div style="flex:1;min-width:200px;height:220px;background:${broken ? "#ddd" : "#e8a33d"};border-radius:8px"></div></div></body>`);
  const b = await p.screenshot();
  await ctx.close();
  return b;
}
const shots = { ordinateur: await fakeShot(1280, 800), mobile: await fakeShot(390, 800) };

const contrastCheck = () => {
  const parse = (c) => { let m = c.match(/[\d.]+/g).map(Number); if (c.startsWith("color(")) m = m.map((v, i) => (i < 3 ? v * 255 : v)); return m; };
  const lum = (c) => { const [r, g, b] = parse(c).slice(0, 3).map((v) => { v /= 255; return v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4; }); return 0.2126 * r + 0.7152 * g + 0.0722 * b; };
  const alpha = (c) => { const m = parse(c); return m.length > 3 ? m[3] : 1; };
  const bad = [], seen = new Set();
  const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
  while (walker.nextNode()) {
    const n = walker.currentNode, e = n.parentElement;
    if (!n.textContent.trim() || seen.has(e) || e.closest("svg,[aria-hidden=true],.skel,.copy-ta")) continue;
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
// Cibles de moins de 44 px. Un lien de ligne compte pour toute la ligne qu'il couvre.
const tapCheck = () => Array.from(document.querySelectorAll("button, a[href], input, select, summary, [role=menuitem], [role=option]"))
  .filter((e) => !e.classList.contains("skip") && e.offsetParent && !e.closest("[hidden]"))
  .map((e) => [e, e.classList.contains("row-title") ? e.closest(".row").getBoundingClientRect() : e.getBoundingClientRect()])
  .filter(([, r]) => r.width && (r.height < 43.5 || r.width < 43.5))
  .map(([e, r]) => `${Math.round(r.width)}×${Math.round(r.height)} ${e.tagName.toLowerCase()} « ${(e.textContent || e.getAttribute("aria-label") || e.placeholder || "").trim().slice(0, 30)} »`);

async function open(size, scheme, opts) {
  const ctx = await browser.newContext({ ...sizes[size], colorScheme: scheme });
  const page = await ctx.newPage();
  const calls = [];
  page.on("console", (m) => { if (m.type() === "error" && !/Failed to load resource/.test(m.text())) problems.push(`${opts.name}/${size}/${scheme} console : ${m.text()}`); });
  page.on("pageerror", (e) => problems.push(`${opts.name}/${size}/${scheme} exception : ${e.message}`));
  await page.route("**/api/**", async (route) => {
    const req = route.request(), u = new URL(req.url()).pathname;
    calls.push(req.method() + " " + u);
    if (opts.down && u !== "/api/login") return route.fulfill({ status: 502, body: "Bad Gateway", contentType: "text/html" });
    // opts.cookie : session par cookie (le navigateur l'envoie seul) ; sinon jeton en mémoire.
    if (u === "/api/login") { if (opts.cookie) opts.cookie.on = true; return route.fulfill({ json: opts.cookie ? { session: true } : { token: "jeton-fictif" } }); }
    const viaCookie = opts.cookie && opts.cookie.on;
    if (!viaCookie && req.headers().authorization !== "Bearer jeton-fictif") return route.fulfill({ status: 401, json: { error: "connexion requise" } });
    if (viaCookie && req.headers().authorization) problems.push(`${opts.name} : en-tête Authorization envoyé en mode cookie`);
    if (u === "/api/session") return route.fulfill({ json: viaCookie ? { via: "cookie", id: "s1" } : { via: "token" } });
    if (u === "/api/logout") { if (opts.cookie) opts.cookie.on = false; return route.fulfill({ json: { ok: true } }); }
    if (u === "/api/sessions") return route.fulfill({ json: opts.sessions ? opts.sessions() : [] });
    let sm = u.match(/^\/api\/sessions\/([^/]+)\/revoke$|^\/api\/sessions\/(revoke-others)$/);
    if (sm) { await new Promise((r) => setTimeout(r, 300)); const r = opts.onRevoke ? opts.onRevoke(sm[1] || sm[2]) : 1; return route.fulfill({ json: sm[2] ? { closed: r } : { ok: true } }); }
    if (u === "/api/previews") {
      if (opts.delay) await new Promise((r) => setTimeout(r, 60000));
      if (opts.fail) return route.fulfill({ status: 500, json: { error: "database is locked" } });
      return route.fulfill({ json: opts.list });
    }
    if (u === "/api/access" && req.method() === "GET") return route.fulfill({ json: opts.access ? opts.access.get() : { available: false, error: "service d'accès injoignable : lance `sudo deploy/install.sh access` sur le VPS" } });
    if (u.startsWith("/api/access")) {
      await new Promise((r) => setTimeout(r, 300));
      const r = opts.access.post(u, req.postDataJSON());
      if (r.error) return route.fulfill({ status: r.status || 403, json: { error: r.error } });
      return route.fulfill({ json: r });
    }
    if (u === "/api/students") return route.fulfill({ json: { apps: opts.students || [], portal: "http://etudiant.10-77-0-1.nip.io" } });
    if (u === "/api/shares") return route.fulfill({ json: opts.shares ? opts.shares() : [] });
    if (u === "/api/shares/stop-all") { await new Promise((r) => setTimeout(r, 300)); if (opts.onShare) opts.onShare("stop-all"); return route.fulfill({ json: { ok: true, removed: ["a", "b"] } }); }
    let m = u.match(/^\/api\/previews\/([^/]+)\/(share|unshare)$/);
    if (m) {
      await new Promise((r) => setTimeout(r, 300));
      const body = req.postDataJSON ? req.postDataJSON() : null;
      const r = opts.onShare ? opts.onShare(m[2], m[1], body) : null;
      if (r && r.error) return route.fulfill({ status: 400, json: { error: r.error } });
      return route.fulfill({ json: r || { ok: true } });
    }
    m = u.match(/^\/api\/previews\/([^/]+)\/checks\/[^/]+\/(\d)$/);
    if (m) return route.fulfill({ body: m[2] === "0" ? shots.ordinateur : shots.mobile, contentType: "image/png" });
    m = u.match(/^\/api\/previews\/([^/]+)\/logs$/);
    if (m) return route.fulfill({ body: m[1].includes("stripe") ? logs : "=== up ===\n[preview] prêt : répond sur /\n12:00:01 [vite] hmr update /src/panier.ts\n", contentType: "text/plain" });
    m = u.match(/^\/api\/previews\/([^/]+)\/(reload|stop|delete|check)$/);
    if (m) { await new Promise((r) => setTimeout(r, 400)); return route.fulfill({ status: m[2] === "reload" ? 202 : 200, json: { ok: true, ...opts.list.find((p) => p.id === m[1]) } }); }
    m = u.match(/^\/api\/previews\/([^/]+)\/builds\//);
    if (m) return route.fulfill({ json: { url: "/dl/fictif" } });
    return route.fulfill({ status: 404, json: { error: "inconnu" } });
  });
  await page.route("**/dl/**", (r) => r.fulfill({ body: "binaire", headers: { "Content-Disposition": "attachment; filename=x" } }));
  await page.goto(UI + "/" + (opts.hash || ""));
  if (!opts.noLogin && !(opts.cookie && opts.cookie.on)) {
    await page.fill("#pw", "fictif");
    await page.click("button[type=submit]");
    await page.waitForTimeout(opts.delay ? 800 : 900);
  }
  return { ctx, page, calls };
}

async function scene(name, size, scheme, opts) {
  const { ctx, page } = await open(size, scheme, { ...opts, name });
  if (opts.act) await opts.act(page);
  await page.screenshot({ path: `${out}/${name}-${size}-${scheme}.png`, fullPage: !opts.act });
  for (const c of await page.evaluate(contrastCheck)) problems.push(`${name}-${size}-${scheme} contraste ${c}`);
  if (size === "mobile") for (const t of await page.evaluate(tapCheck)) problems.push(`${name}-${size} cible ${t}`);
  await ctx.close();
}

const list = previews;
const failed = list[1].id, artifact = list[5].id, live = list[0].id;
const scenes = [
  ["1-connexion", { noLogin: true, list }],
  ["2-accueil", { list }],
  ["3-detail-echec", { list, hash: "#/p/" + failed }],
  ["4-detail-build", { list, hash: "#/p/" + artifact }],
  ["5-vide", { list: [] }],
  ["6-chargement", { list, delay: true }],
  ["7-daemon-injoignable", { list, down: true }],
  ["8-vingt", { list: twenty() }],
  ["9-echec-chargement", { list, fail: true }],
  ["10-detail-en-ligne", { list, hash: "#/p/" + live }],
  ["11-detail-erreurs-page", { list, hash: "#/p/" + list[3].id }],
  ["12-branche-longue", { list: [longBranch, ...list], hash: "#/p/" + longBranch.id }],
  ["13-partage-bandeau", { list, shares: () => [shareChanged, sharePreparing] }],
  ["14-partage-ouvert", { list, hash: "#/p/" + live, shares: () => [shareOpen] }],
  ["15-partage-preparation", { list, hash: "#/p/" + list[3].id, shares: () => [sharePreparing] }],
  ["16-partage-echec", { list, hash: "#/p/" + live, shares: () => [shareFailed] }],
  ["17-partage-dialogue", { list, hash: "#/p/" + live, act: async (page) => { await page.click("[data-k=share]"); await page.waitForTimeout(200); } }],
  ["18-partage-a-configurer", { list: list.map((p, i) => i === 0 ? { ...p, share_ready: "missing", share_hint: "Ce projet n'a pas encore de version à partager. Un partage ne montre jamais le serveur de dev : il compile le dernier commit avec la section share de preview.yml. Ajoute-la, adapte-la si besoin, commite, puis reviens.",
    share_example: "share:\n  image: docker.io/library/node:22\n  setup: npm ci\n  build: npx vite build\n  run: npx vite preview --host 0.0.0.0 --port $PORT --strictPort\n" } : p), hash: "#/p/" + live,
    act: async (page) => { await page.click("[data-k=share]"); await page.waitForTimeout(200); } }],
];
const ago = (min) => new Date(Date.now() - min * 60000).toISOString();
const inDays = (d) => new Date(Date.now() + d * 86400000).toISOString();
const sessionsDemo = [
  { id: "s1", ip: "10.77.0.2", agent: "Firefox · Linux", created_at: ago(9000), last_seen: ago(0), expires_at: inDays(24), current: true },
  { id: "s2", ip: "10.77.0.3", agent: "Chrome · Android", created_at: ago(3000), last_seen: ago(45), expires_at: inDays(28) },
  { id: "s3", ip: "10.77.0.3", agent: "Safari · iPhone", created_at: ago(40000), last_seen: ago(4000), expires_at: inDays(2) },
];
const accessPeers = () => [
  { id: "a1", name: "pc", role: "admin", ip: "10.77.0.2", status: "actif", created: ago(90000), last_handshake: ago(1), key: "Ztyc5lDx", current: true },
  { id: "a2", name: "telephone", role: "admin", ip: "10.77.0.3", status: "actif", created: ago(90000), last_handshake: ago(180), key: "C8rEvEBw" },
  { id: "a3", name: "marie-tel", role: "invite", ip: "10.77.0.128", status: "actif", created: ago(600), expires: inDays(6), last_handshake: ago(12), key: "q2Hn8sLp" },
  { id: "a4", name: "client-demo", role: "invite", ip: "10.77.0.129", status: "désactivé", created: ago(9000), expires: inDays(20), key: "u7Tq1Rmz" },
  { id: "a5", name: "ancienne-tablette", role: "admin", ip: "10.77.0.4", status: "expiré", created: ago(90000), expires: ago(3000), last_handshake: ago(4000), key: "Kp0dW3xe" },
];
const lab = (p) => p.label || p.id;
const accessState = (fw, peers) => ({ get: () => ({ available: true, client_ip: "10.77.0.2", firewall: fw, peers: peers || accessPeers() }), post: () => ({ error: "non prévu" }) });
const fakeConf = "[Interface]\nPrivateKey = " + "A".repeat(43) + "=\nAddress = 10.77.0.130/32\n\n[Peer]\nPublicKey = " + "B".repeat(43) + "=\nPresharedKey = " + "C".repeat(43) + "=\nEndpoint = vps.example.org:51820\nAllowedIPs = 10.77.0.1/32\nPersistentKeepalive = 25\n";
scenes.push(
  ["20-acces", { list, noLogin: true, cookie: { on: true }, hash: "#/acces", access: accessState({ state: "actif" }), students: [
    { label: "marie-tel-site", owner: "marie-tel", project: "site", branch: "main", commit: "3f2a9c1", state: "running", url: "http://marie-tel-site.10-77-0-1.nip.io", last_activity: ago(300), updated_at: ago(900) },
    { label: "marie-tel-tp2-correction", owner: "marie-tel", project: "tp2", branch: "correction", commit: "a81d0e4", state: "failed", url: "http://marie-tel-tp2-correction.10-77-0-1.nip.io", last_error: "setup ou build : code de sortie 1 (détails dans le journal)", last_activity: ago(4000), updated_at: ago(4000) },
    { label: "client-demo-api", owner: "client-demo", project: "api", branch: "main", commit: "77bc012", state: "building", step: "setup et build dans le conteneur", url: "http://client-demo-api.10-77-0-1.nip.io", last_activity: ago(20), updated_at: ago(20) }] }],
  ["21-acces-pare-feu-inactif", { list, noLogin: true, cookie: { on: true }, hash: "#/acces", access: accessState({ state: "inactif" }, accessPeers().slice(0, 2)) }],
  ["22-acces-pare-feu-essai", { list, noLogin: true, cookie: { on: true }, hash: "#/acces", access: accessState({ state: "en attente", rollback_at: new Date(Date.now() + 150000).toISOString() }, accessPeers().slice(0, 2)) }],
  ["23-acces-nouveau", { list, noLogin: true, cookie: { on: true }, hash: "#/acces", access: accessState({ state: "actif" }),
    act: async (page) => { await page.click("[data-k=ac-new]"); await page.fill("#ac-name", "marie-tel"); await page.click("label.seg-item:has-text('Invité')"); await page.waitForTimeout(150); } }],
  ["24-acces-fichier", { list, noLogin: true, cookie: { on: true }, hash: "#/acces", access: { ...accessState({ state: "actif" }), post: () => ({ peer: { id: "a9", name: "marie-tel", role: "invite", ip: "10.77.0.130", status: "actif", expires: inDays(7) }, conf: fakeConf }) },
    act: async (page) => { await page.click("[data-k=ac-new]"); await page.fill("#ac-name", "marie-tel"); await page.fill("#ac-pw", "x"); await page.click("dialog.dialog-access button[type=submit]"); await page.waitForTimeout(700); } }],
  ["25-acces-indisponible", { list, noLogin: true, cookie: { on: true }, hash: "#/acces" }],
);
scenes.push(["19-sessions", { list, noLogin: true, cookie: { on: true }, hash: "#/sessions", sessions: () => sessionsDemo }]);
for (const size of ["ordinateur", "mobile"]) for (const scheme of ["light", "dark"]) for (const [n, o] of scenes) await scene(n, size, scheme, { ...o, cookie: o.cookie ? { ...o.cookie } : undefined });

// ---- connexion persistante ----
for (const size of ["ordinateur", "mobile"]) {
  const tag = (x) => `${x} (${size})`;
  const cookie = { on: false };
  let sess = sessionsDemo.map((x) => ({ ...x }));
  const { ctx, page } = await open(size, "light", { list, name: "cookie", cookie, sessions: () => sess,
    onRevoke: (id) => { const n = id === "revoke-others" ? sess.filter((x) => !x.current).length : 1; sess = sess.filter((x) => id === "revoke-others" ? x.current : x.id !== id); return n; } });
  ok(cookie.on && await page.isVisible("main h1:has-text('Previews')"), tag("connexion par cookie"));
  await page.reload();
  await page.waitForTimeout(700);
  ok(await page.isVisible("main h1:has-text('Previews')") && !(await page.isVisible("#pw")), tag("toujours connecté après rechargement"));
  await page.click("[data-k=menu-top]");
  await page.click("[role=menuitem]:has-text('Sessions ouvertes')");
  await page.waitForTimeout(400);
  ok((await page.$$("li.sess")).length === 3 && await page.isVisible("li.sess-current .badge:has-text('Cette session')"), tag("page des sessions"));
  await page.click("[data-k=rv-s2]");
  await page.waitForTimeout(700);
  ok((await page.$$("li.sess")).length === 2, tag("déconnexion d'une session à distance"));
  await page.click("[data-k=rv-others]");
  await page.waitForTimeout(700);
  ok((await page.$$("li.sess")).length === 1 && !(await page.isVisible("[data-k=rv-others]")), tag("déconnecter les autres"));
  await page.click("[data-k=rv-s1]");
  await page.waitForTimeout(400);
  ok(!cookie.on && await page.isVisible("#pw"), tag("se déconnecter depuis la page des sessions"));
  await page.reload();
  await page.waitForTimeout(600);
  ok(await page.isVisible("#pw"), tag("déconnecté après rechargement"));
  await ctx.close();
}

// ---- accès WireGuard ----
for (const size of ["ordinateur", "mobile"]) {
  const tag = (x) => `${x} (${size})`;
  let peers = accessPeers(), posts = [];
  const fw = { state: "actif" };
  const access = {
    get: () => ({ available: true, client_ip: "10.77.0.2", firewall: fw, peers }),
    post: (u, body) => {
      posts.push([u, body]);
      if (body.password !== "le-bon") return { status: 403, error: "mot de passe incorrect" };
      if (u === "/api/access") {
        const peer = { id: "a9", name: body.name, role: body.role, ip: "10.77.0.130", status: "actif", expires: inDays(body.expires_days), created: ago(0), key: "Zz" };
        peers = [...peers, peer];
        return { peer, conf: fakeConf, peers, firewall: fw };
      }
      const m = u.match(/^\/api\/access\/([^/]+)\/(revoke|disable|rename|enable)$/);
      if (m && m[2] === "revoke") { peers = peers.filter((p) => p.id !== m[1]); return { peers, firewall: fw }; }
      return { error: "non prévu", status: 400 };
    },
  };
  const { ctx, page, calls } = await open(size, "light", { list, name: "acces", noLogin: true, cookie: { on: true }, access });
  await page.click("[data-k=menu-top]");
  await page.click("[role=menuitem]:has-text('Accès WireGuard')");
  await page.waitForTimeout(400);
  ok((await page.$$("li.acc")).length === 5 && await page.isVisible("li.acc .badge:has-text('Cet appareil')"), tag("page des accès"));
  // L'appareil courant ne propose ni désactivation ni révocation.
  await page.click("[data-k=ac-menu-a1]");
  const mine = await page.textContent("[data-k=ac-menu-a1] + .menu");
  ok(!mine.includes("Révoquer") && !mine.includes("Désactiver"), tag("pas de révocation de cet appareil : " + mine));
  await page.keyboard.press("Escape");

  // Création : nom invalide refusé, puis mauvais mot de passe, le dialogue reste ouvert.
  await page.click("[data-k=ac-new]");
  await page.fill("#ac-name", "Marie tel");
  await page.fill("#ac-pw", "le-bon");
  await page.click("dialog.dialog-access button[type=submit]");
  ok((await page.textContent("#ac-err")).includes("Nom invalide") && posts.length === 0, tag("nom invalide refusé avant tout appel"));
  await page.fill("#ac-name", "marie-pc");
  await page.click("label.seg-item:has-text('Invité')");
  ok(await page.isChecked("input[name=ac-exp][value='7']"), tag("invité : 7 jours par défaut"));
  await page.fill("#ac-pw", "faux");
  await page.click("dialog.dialog-access button[type=submit]");
  await page.waitForTimeout(600);
  ok(await page.isVisible("dialog.dialog-access") && (await page.textContent("#ac-err")).includes("Mot de passe incorrect"), tag("mauvais mot de passe affiché dans le dialogue"));
  ok(await page.isVisible("main h1:has-text('Accès')") && !(await page.isVisible("#pw")), tag("toujours connecté après un mauvais mot de passe"));
  await page.fill("#ac-pw", "le-bon");
  await page.click("dialog.dialog-access button[type=submit]");
  await page.waitForTimeout(700);
  const [cu, cb] = posts[posts.length - 1];
  ok(cu === "/api/access" && cb.name === "marie-pc" && cb.role === "invite" && cb.expires_days === 7 && !("previews" in cb),
    tag("création envoyée : " + JSON.stringify({ ...cb, password: "…" })));
  ok(!calls.some((c) => c.includes("le-bon")), tag("mot de passe jamais dans une URL"));
  ok(await page.isVisible("dialog.dialog-conf .conf-qr svg") && await page.isVisible("dialog.dialog-conf a[download='marie-pc.conf']"), tag("fichier : QR code et téléchargement"));
  const label = await page.getAttribute("dialog.dialog-conf .conf-qr svg", "aria-label");
  ok(!label.includes("PrivateKey") && !(await page.textContent("dialog.dialog-conf")).includes("PrivateKey"), tag("la clé n'apparaît pas en texte"));
  const [dl] = await Promise.all([page.waitForEvent("download"), page.click("dialog.dialog-conf a[download]")]);
  const file = await (async () => { const st = await dl.createReadStream(); const parts = []; for await (const c of st) parts.push(c); return Buffer.concat(parts).toString(); })();
  ok(dl.suggestedFilename() === "marie-pc.conf" && file === fakeConf, tag("le fichier téléchargé est le .conf"));
  if (size === "mobile") await page.screenshot({ path: `${out}/p-acces-fichier-${size}.png` });
  await page.keyboard.press("Escape");
  ok(await page.isVisible("dialog.dialog-conf"), tag("Échap ne ferme pas le fichier par accident"));
  await page.click("dialog.dialog-conf button:has-text('fermer')");
  await page.waitForTimeout(200);
  ok(!(await page.isVisible("dialog")) && !(await page.content()).includes("A".repeat(43)), tag("fichier oublié après fermeture"));
  ok((await page.$$("li.acc")).length === 6, tag("nouvel accès listé"));

  // Révoquer un invité.
  await page.click("[data-k=ac-menu-a3]");
  await page.click("[data-k=ac-menu-a3] + .menu [role=menuitem]:has-text('Révoquer')");
  ok((await page.textContent("dialog.dialog-access")).includes("coupé tout de suite"), tag("révocation expliquée"));
  await page.fill("#ac-pw", "le-bon");
  await page.click("dialog.dialog-access button[type=submit]");
  await page.waitForTimeout(700);
  ok((await page.$$("li.acc")).length === 5 && !(await page.textContent("main")).includes("marie-tel"), tag("invité révoqué retiré de la liste"));
  await ctx.close();
}

// ---- parcours ----
for (const size of ["ordinateur", "mobile"]) {
  const tag = (s) => `${s} (${size})`;

  // Accueil trié : à traiter d'abord, état écrit, une action par ligne.
  let { ctx, page } = await open(size, "light", { list, name: "parcours" });
  const heads = await page.$$eval(".group h2, .group summary", (h) => h.map((x) => x.textContent));
  ok(heads[0].startsWith("À traiter") && heads[1].startsWith("En cours"), tag("ordre des groupes : " + heads.join(" / ")));
  ok((await page.$$eval(".group-todo .branch", (b) => b.map((x) => x.textContent))).includes("feature/paiement-stripe"), tag("la preview en échec est à traiter"));
  ok(await page.$$eval(".row", (rs) => rs.every((r) => r.querySelectorAll(".row-act > *").length === 1)), tag("une seule action par ligne"));
  ok(await page.$$eval(".status", (s) => s.every((x) => x.textContent.trim().length > 2)), tag("chaque état est écrit"));
  await page.waitForTimeout(400);
  ok(await page.$eval(".group-live .thumb img", (i) => i.complete && i.naturalWidth > 0 && i.src.startsWith("blob:")), tag("miniature chargée avec le jeton"));

  // Le focus reste en place pendant les mises à jour automatiques.
  await page.focus(".group-live .row-title");
  const k = await page.evaluate(() => document.activeElement.dataset.k);
  await page.evaluate(() => { window.__marker = document.querySelector(".group-live .row-title"); });
  await page.waitForTimeout(3600);
  ok(await page.evaluate((k) => document.activeElement.dataset.k === k, k), tag("focus gardé après une mise à jour"));

  // Ctrl+K : recherche, flèches, Entrée.
  await page.keyboard.press("Control+k");
  ok(await page.isVisible("dialog.palette"), tag("Ctrl+K ouvre la recherche"));
  await page.keyboard.type("strip");
  ok((await page.$$("dialog.palette [role=option]")).length === 1, tag("la recherche filtre"));
  if (size === "ordinateur") await page.screenshot({ path: `${out}/p-recherche-${size}.png` });
  await page.keyboard.press("Enter");
  await page.waitForTimeout(500);
  ok(page.url().endsWith("#/p/" + failed), tag("Entrée ouvre la preview"));
  ok(await page.evaluate(() => document.activeElement.tagName === "H1"), tag("le focus va sur le titre du détail"));

  // Erreur utile en haut, et copie en http.
  await page.waitForTimeout(500);
  const line = await page.textContent(".err-line"), at = await page.textContent(".err-at");
  ok(line.includes("TypeError: Cannot read properties of undefined"), tag("ligne d'erreur utile : " + line));
  ok(at.includes("src/paiement.ts:14:43"), tag("endroit du code : " + at));
  ok(!(await page.evaluate(() => window.isSecureContext)), tag("page en http (contexte non sécurisé)"));
  await page.click("text=Copier l'erreur");
  await page.waitForTimeout(150);
  ok((await page.textContent(".err-acts button")).includes("Copié"), tag("copie en http"));
  ok(await page.isVisible(".toast"), tag("toast après la copie"));

  // Journal : recherche et pause.
  await page.fill(".log-search", "trim");
  await page.waitForTimeout(100);
  ok((await page.textContent(".log-count")).includes("2 lignes"), tag("recherche dans le journal : " + await page.textContent(".log-count")));
  await page.press(".log-search", "Enter");
  ok((await page.textContent(".log-count")).includes("1 sur 2"), tag("Entrée passe au résultat suivant"));
  await page.click(".log-tools [aria-pressed]");
  ok((await page.getAttribute(".log-tools [aria-pressed]", "aria-pressed")) === "true", tag("pause du journal"));
  if (size === "mobile") await page.screenshot({ path: `${out}/p-journal-${size}.png` });

  // Menu au clavier ; Arrêter sans confirmation ; Supprimer avec.
  await ctx.close();
  ({ ctx, page } = await open(size, "light", { list, name: "parcours", hash: "#/p/" + live }));
  const calls = [];
  page.on("request", (r) => { if (r.method() === "POST") calls.push(new URL(r.url()).pathname); });
  await page.focus("[aria-label='Autres actions']");
  await page.keyboard.press("Enter");
  ok(await page.evaluate(() => document.activeElement.getAttribute("role") === "menuitem"), tag("Entrée ouvre le menu et y met le focus"));
  await page.keyboard.press("Escape");
  ok(await page.evaluate(() => document.activeElement.getAttribute("aria-label") === "Autres actions"), tag("Échap ferme le menu et rend le focus"));
  await page.click("[aria-label='Autres actions']");
  if (size === "ordinateur") await page.screenshot({ path: `${out}/p-menu-${size}.png` });
  await page.click("[role=menuitem]:has-text('Arrêter')");
  await page.waitForTimeout(600);
  ok(!(await page.isVisible("dialog")) && calls.some((c) => c.endsWith("/stop")), tag("Arrêter sans confirmation"));
  await page.click("[aria-label='Autres actions']");
  await page.click("[role=menuitem]:has-text('QR code')");
  ok(await page.isVisible("dialog.dialog-qr svg"), tag("QR code affiché"));
  if (size === "mobile") await page.screenshot({ path: `${out}/p-qr-${size}.png` });
  await page.keyboard.press("Escape");
  await page.click("[aria-label='Autres actions']");
  await page.click("[role=menuitem]:has-text('Supprimer')");
  ok(await page.isVisible("dialog >> text=Supprimer la preview ?") && !calls.some((c) => c.endsWith("/delete")), tag("Supprimer demande confirmation"));
  if (size === "mobile") await page.screenshot({ path: `${out}/p-supprimer-${size}.png` });
  await page.click("dialog button.btn-danger");
  await page.waitForTimeout(700);
  ok(calls.some((c) => c.endsWith("/delete")) && !page.url().includes("#/p/"), tag("suppression confirmée, retour à l'accueil"));

  // Retour immédiat : le bouton travaille pendant l'appel.
  await page.goto(UI + "/#/p/" + live);
  await ctx.close();
  ({ ctx, page } = await open(size, "light", { list, name: "parcours", hash: "#/p/" + live }));
  await page.click("[data-k=check]");
  ok((await page.textContent("[data-k=check]")).includes("Vérification…") && await page.isDisabled("[data-k=check]"), tag("bouton occupé pendant l'action"));
  await page.waitForTimeout(700);
  ok(await page.isVisible(".toast"), tag("toast après l'action"));
  await ctx.close();
}

// ---- partage ----
for (const size of ["ordinateur", "mobile"]) {
  const tag = (s) => `${s} (${size})`;
  let posted = 0;
  const missing = list.map((p, i) => i === 0 ? { ...p, share_ready: "missing", share_hint: "Ajoute la section share.", share_example: "share:\n  image: docker.io/library/node:22\n  run: npx vite preview --host 0.0.0.0 --port $PORT\n" } : p);
  const { ctx, page } = await open(size, "light", { list: missing, name: "partage-manquant", hash: "#/p/" + live, onShare: () => { posted++; return null; } });
  await page.click("[data-k=share]");
  ok(await page.isVisible("dialog .snippet") && (await page.textContent("dialog .snippet")).includes("vite preview"), tag("section share à copier"));
  ok(!(await page.isVisible("#sh-pw")), tag("pas de formulaire quand le projet n'est pas partageable"));
  await page.click("dialog button:has-text('Copier la section')");
  await page.waitForTimeout(150);
  ok(await page.isVisible("dialog button:has-text('Copié')") && posted === 0, tag("copie de la section, aucun appel de partage"));
  await ctx.close();
}
for (const size of ["ordinateur", "mobile"]) {
  const tag = (s) => `${s} (${size})`;
  let shares = [], posted = null, stopAll = 0, fail = null;
  const onShare = (what, id, body) => {
    if (what === "share") {
      if (fail) return { error: fail };
      posted = body;
      const sh = { ...sharePreparing, id, project: "boutique", branch: "main" };
      shares = [sh];
      return { ...sh, password: body.password };
    }
    if (what === "unshare") { shares = []; return { ok: true, removed: [id] }; }
    if (what === "stop-all") { stopAll++; shares = []; }
    return null;
  };
  const { ctx, page } = await open(size, "light", { list, name: "partage", hash: "#/p/" + live, shares: () => shares, onShare });

  // Refus côté daemon (pas de section share) : l'erreur reste dans le dialogue.
  fail = "pas de section share dans preview.yml : un partage ne montre jamais le serveur de dev";
  await page.click("[data-k=share]");
  ok(await page.isVisible("dialog.dialog-share"), tag("Partager ouvre le dialogue"));
  const pw = await page.inputValue("#sh-pw");
  ok(/^[2-9a-hjkmnp-z]{4}-[2-9a-hjkmnp-z]{4}-[2-9a-hjkmnp-z]{4}$/.test(pw), tag("mot de passe généré : " + pw));
  ok(await page.isChecked("input[name=sh-for][value='24h']"), tag("24 h par défaut"));
  await page.click("dialog.dialog-share button[type=submit]");
  await page.waitForTimeout(500);
  ok(await page.isVisible("#sh-err") && (await page.textContent("#sh-err")).includes("section share"), tag("refus affiché dans le dialogue"));
  ok(await page.isVisible("dialog.dialog-share"), tag("le dialogue reste ouvert après un refus"));

  // Mot de passe trop court : refusé avant tout appel.
  await page.fill("#sh-pw", "court");
  posted = null; fail = null;
  await page.click("dialog.dialog-share button[type=submit]");
  ok((await page.textContent("#sh-err")).includes("8 caractères") && posted === null, tag("mot de passe trop court refusé"));

  // Partage : durée choisie, mot de passe modifié, puis préparation affichée.
  await page.fill("#sh-pw", "mon-mot-de-passe");
  await page.click("label.seg-item:has-text('4 heures')");
  await page.click("dialog.dialog-share button[type=submit]");
  await page.waitForTimeout(600);
  ok(posted && posted.for === "4h" && posted.password === "mon-mot-de-passe", tag("durée et mot de passe envoyés : " + JSON.stringify(posted)));
  ok(!(await page.isVisible("dialog.dialog-share")), tag("dialogue fermé après le partage"));
  ok((await page.textContent(".share-panel")).includes("Préparation"), tag("panneau en préparation"));
  ok((await page.textContent(".share-panel .pw-show code")) === "mon-mot-de-passe", tag("mot de passe affiché pendant la préparation"));
  ok(await page.isVisible(".share-banner"), tag("bandeau des partages"));

  // Le lien arrive : copie, QR, temps restant, visites.
  shares = [{ ...shareOpen }];
  await page.waitForTimeout(3600);
  ok((await page.textContent(".share-panel .url-row a")).includes("trycloudflare.com"), tag("lien affiché"));
  ok(await page.isVisible(".share-panel .qr-inline svg"), tag("QR code du lien"));
  ok((await page.textContent(".share-kv")).includes("encore 22 h"), tag("temps restant : " + await page.textContent(".share-kv")));
  await page.click(".share-panel button:has-text('Copier lien et mot de passe')");
  await page.waitForTimeout(150);
  ok(await page.isVisible(".share-panel button:has-text('Copié')"), tag("copie du lien et du mot de passe"));
  const banner = await page.textContent(".share-banner");
  ok(banner.includes("1 partage public actif") && banner.includes("dernière visite") && banner.includes("203.0.113.24"), tag("bandeau : " + banner));
  if (size === "mobile") await page.screenshot({ path: `${out}/p-partage-${size}.png`, fullPage: true });

  // Tout arrêter : sans confirmation, le bandeau disparaît.
  await page.click("[data-k=stop-all]");
  await page.waitForTimeout(600);
  ok(stopAll === 1 && !(await page.isVisible("dialog")), tag("Tout arrêter sans confirmation"));
  ok(!(await page.isVisible(".share-banner")) && !(await page.isVisible(".share-panel")), tag("bandeau et panneau retirés"));
  ok(await page.isVisible("[data-k=share]"), tag("bouton Partager de retour"));
  await ctx.close();
}

await browser.close();
console.log(`${checks} vérifications, ${problems.length} problème(s)`);
if (problems.length) { console.log(problems.join("\n")); process.exitCode = 1; }
