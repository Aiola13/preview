// Teste la page étudiant servie par le daemon (http://etudiant.10-77-0-1.nip.io)
// dans Chromium, sur ordinateur et mobile, en clair et en sombre. L'API est
// simulée par le navigateur : aucune donnée réelle.
//
//   node tests/ui/etudiant.mjs <dossier des captures>
//
// Pour chaque état : capture, erreurs console (dont la CSP), contraste WCAG AA,
// cibles de 44 px sur mobile. Puis un parcours : en-tête X-Preview-UI sur
// chaque appel, journal, arrêt, suppression confirmée, copie en http.
import { createRequire } from "node:module";
const require = createRequire(process.env.HOME + "/.local/share/preview/playwright/package.json");
const { chromium } = require("playwright-core");
const out = process.argv[2] || "/tmp/ui-etudiant";
const URL0 = process.env.ST || "http://etudiant.10-77-0-1.nip.io";

const browser = await chromium.launch({ executablePath: "/usr/bin/chromium-headless-shell", chromiumSandbox: true,
  args: ["--host-resolver-rules=MAP *.10-77-0-1.nip.io 10.77.0.1"] });
const sizes = { ordinateur: { viewport: { width: 1440, height: 900 } },
  mobile: { viewport: { width: 390, height: 844 }, deviceScaleFactor: 2, isMobile: true, hasTouch: true } };
const problems = [];
let checks = 0;
const ok = (cond, what) => { checks++; if (!cond) problems.push("ÉCHEC " + what); };

const contrastCheck = () => {
  const parse = (c) => { let m = c.match(/[\d.]+/g).map(Number); if (c.startsWith("color(")) m = m.map((v, i) => (i < 3 ? v * 255 : v)); return m; };
  const lum = (c) => { const [r, g, b] = parse(c).slice(0, 3).map((v) => { v /= 255; return v <= 0.03928 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4; }); return 0.2126 * r + 0.7152 * g + 0.0722 * b; };
  const alpha = (c) => { const m = parse(c); return m.length > 3 ? m[3] : 1; };
  const bad = [], seen = new Set();
  const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
  while (walker.nextNode()) {
    const n = walker.currentNode, e = n.parentElement;
    if (!n.textContent.trim() || seen.has(e) || e.closest("svg,[aria-hidden=true],.copy-ta")) continue;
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
const tapCheck = () => Array.from(document.querySelectorAll("button, a[href], input, select, summary"))
  .filter((e) => !e.classList.contains("skip") && e.offsetParent && !e.closest("[hidden]"))
  .map((e) => [e, e.getBoundingClientRect()])
  // Un lien dans une ligne de texte (l'adresse de la preview) n'est pas une cible isolée.
  .filter(([e, r]) => r.width && (r.height < 43.5 || r.width < 43.5) && !e.closest(".st-meta"))
  .map(([e, r]) => `${Math.round(r.width)}×${Math.round(r.height)} ${e.tagName.toLowerCase()} « ${(e.textContent || "").trim().slice(0, 30)} »`);

const ago = (s) => new Date(Date.now() - s * 1000).toISOString();
const base = { name: "marie-tel", role: "invite", ip: "10.77.0.128", expires: new Date(Date.now() + 6 * 86400000).toISOString(),
  git: "http://etudiant.10-77-0-1.nip.io/git/", images: ["node:22", "python:3.13"],
  limits: { apps: 3, memory: "1G", cpu: 1, repo_mb: 100, idle_stop: "2h", repos: 10 }, note: "" };
const apps = () => [
  { label: "marie-tel-site", project: "site", branch: "main", commit: "3f2a9c1", state: "running", url: "http://marie-tel-site.10-77-0-1.nip.io", last_activity: ago(300), updated_at: ago(900) },
  { label: "marie-tel-site-feature-panier", project: "site", branch: "feature/panier", commit: "b71e0aa", state: "building", step: "setup et build dans le conteneur", url: "http://marie-tel-site-feature-panier.10-77-0-1.nip.io", last_activity: ago(20), updated_at: ago(20) },
  { label: "marie-tel-tp2", project: "tp2", branch: "main", commit: "a81d0e4", state: "failed", url: "http://marie-tel-tp2.10-77-0-1.nip.io",
    last_error: "preview.yml : image \"alpine:3\" non autorisée (images autorisées : node:22, python:3.13)", last_activity: ago(4000), updated_at: ago(4000) },
];
const repos = [{ project: "site", size: 2.4 * (1 << 20), branches: ["feature/panier", "main"] }, { project: "tp2", size: 310000, branches: ["main"] }];
const log = ["[preview] === build marie-tel-site, 2026-12-18 09:24:31 ===", "[preview] version figée : commit 3f2a9c1", "added 112 packages in 4s",
  "[preview] lancement : node server.js, sur 127.0.0.1:4123", "Serveur prêt sur le port 8080", "[preview] prête : répond sur /"];

async function open(size, scheme, me, hook) {
  const ctx = await browser.newContext({ ...sizes[size], colorScheme: scheme });
  const page = await ctx.newPage();
  const calls = [];
  page.on("console", (m) => { if (m.type() === "error" && !/Failed to load resource/.test(m.text())) problems.push(`${size}/${scheme} console : ${m.text()}`); });
  page.on("pageerror", (e) => problems.push(`${size}/${scheme} exception : ${e.message}`));
  await page.route("**/api/**", async (route) => {
    const req = route.request(), u = new URL(req.url()).pathname;
    calls.push({ m: req.method(), u, ui: req.headers()["x-preview-ui"] });
    if (hook) { const r = await hook(req.method(), u); if (r) return route.fulfill(r); }
    if (u === "/api/me") return route.fulfill(typeof me === "function" ? me() : { json: me });
    if (/\/log$/.test(u)) return route.fulfill({ json: { lines: log } });
    return route.fulfill({ json: { ok: true } });
  });
  await page.goto(URL0 + "/");
  await page.waitForTimeout(700);
  return { ctx, page, calls };
}

const scenes = [
  ["30-etudiant", { ...base, apps: apps(), repos }],
  ["31-etudiant-vide", { ...base, apps: [], repos: [] }],
  ["32-etudiant-limite", { ...base, apps: apps(), repos, note: "site/trois reçu, mais pas lancé : 3 previews au plus. Supprime-en une, puis pousse à nouveau." }],
  ["33-etudiant-refuse", () => ({ status: 403, json: { error: "accès désactivé" } })],
];
for (const size of ["ordinateur", "mobile"]) for (const scheme of ["light", "dark"]) for (const [name, me] of scenes) {
  const { ctx, page } = await open(size, scheme, me);
  await page.screenshot({ path: `${out}/${name}-${size}-${scheme}.png`, fullPage: true });
  for (const c of await page.evaluate(contrastCheck)) problems.push(`${name}-${size}-${scheme} contraste ${c}`);
  if (size === "mobile") for (const t of await page.evaluate(tapCheck)) problems.push(`${name}-${size} cible ${t}`);
  ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `${name}-${size}-${scheme} sans débordement horizontal`);
  await ctx.close();
}

// ---- parcours ----
for (const size of ["ordinateur", "mobile"]) {
  const tag = (x) => `${x} (${size})`;
  let list = apps();
  const { ctx, page, calls } = await open(size, "light", () => ({ json: { ...base, apps: list, repos } }), async (m, u) => {
    const x = u.match(/^\/api\/apps\/([^/]+)\/(stop|delete|reload|rebuild)$/);
    if (x) { await new Promise((r) => setTimeout(r, 200)); if (x[2] === "delete") list = list.filter((a) => a.label !== x[1]); if (x[2] === "stop") list = list.map((a) => a.label === x[1] ? { ...a, state: "stopped" } : a); return { json: { ok: true } }; }
    return null;
  });
  ok(await page.isVisible("h1:has-text('Tes previews')"), tag("titre"));
  ok(await page.isVisible("a.btn-primary[href='http://marie-tel-site.10-77-0-1.nip.io']"), tag("bouton Ouvrir"));
  ok((await page.textContent("main")).includes("non autorisée"), tag("erreur de build lisible"));
  ok(!(await page.textContent("main")).includes("client-demo"), tag("rien d'un autre accès"));
  // Journal
  await page.click("[data-k='marie-tel-site:Journal']");
  await page.waitForTimeout(500);
  ok(await page.isVisible(".st-app .log") && (await page.textContent(".st-app .log")).includes("prête : répond sur /"), tag("journal affiché"));
  // Arrêt
  await page.click("[data-k='marie-tel-site:Arrêter']");
  await page.waitForTimeout(900);
  ok(calls.some((c) => c.m === "POST" && c.u === "/api/apps/marie-tel-site/stop"), tag("arrêt envoyé"));
  ok(await page.isVisible("[data-k='marie-tel-site:Relancer']"), tag("relancer proposé après l'arrêt"));
  // Suppression : refusée puis confirmée.
  page.once("dialog", (dl) => dl.dismiss());
  await page.click("[data-k='marie-tel-tp2:Supprimer']");
  await page.waitForTimeout(300);
  ok(!calls.some((c) => c.u === "/api/apps/marie-tel-tp2/delete"), tag("suppression annulée"));
  page.once("dialog", (dl) => dl.accept());
  await page.click("[data-k='marie-tel-tp2:Supprimer']");
  await page.waitForTimeout(900);
  ok(calls.some((c) => c.u === "/api/apps/marie-tel-tp2/delete") && !(await page.isVisible("[data-k='marie-tel-tp2:Supprimer']")), tag("suppression confirmée"));
  // Copie des commandes git, en http (sans API du presse-papiers).
  // La page ne déborde jamais en largeur (sinon le mobile dézoome).
  ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), tag("pas de débordement horizontal"));
  await page.click("button:has-text('Copier les commandes')", { timeout: 3000 });
  await page.waitForTimeout(200);
  ok((await page.textContent("#toasts")).includes("Copié"), tag("copie des commandes"));
  ok((await page.textContent("main")).includes("git remote add preview http://etudiant.10-77-0-1.nip.io/git/monprojet.git"), tag("commande git"));
  ok(calls.every((c) => c.ui === "1"), tag("X-Preview-UI sur chaque appel"));
  await ctx.close();
}

// La vraie page, sans simulation : servie avec une CSP stricte ; depuis le VPS
// (aucun accès WireGuard), l'API répond 403.
{
  const ctx = await browser.newContext();
  const page = await ctx.newPage();
  const r = await page.goto(URL0 + "/");
  ok(r.status() === 200 && /default-src 'none'/.test(r.headers()["content-security-policy"] || ""), "page servie avec CSP");
  await page.waitForTimeout(800);
  ok((await page.textContent("main")).includes("depuis un appareil WireGuard"), "sans accès : page refusée, expliquée");
  await ctx.close();
}

await browser.close();
console.log(problems.join("\n"));
console.log(`${checks} vérifications, ${problems.length} problème(s)`);
process.exit(problems.length ? 1 : 0);
