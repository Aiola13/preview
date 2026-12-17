// Connexion persistante, dans Chromium, contre l'interface servie par le vrai
// proxy (TestUIHarness) : une page de preview hostile ne peut rien faire ;
// la session survit à la fermeture du navigateur et au redémarrage du daemon.
//
//   node tests/ui/session.mjs
import { createRequire } from "node:module";
import { spawn, execFileSync } from "node:child_process";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createServer } from "node:net";

const require = createRequire(process.env.HOME + "/.local/share/preview/playwright/package.json");
const { chromium } = require("playwright-core");
const dir = mkdtempSync(join(tmpdir(), "preview-session-"));
const bin = join(dir, "daemon.test");
execFileSync("go", ["test", "-c", "-o", bin, "./internal/daemon"], { stdio: "inherit" });
const port = await new Promise((res) => { const s = createServer().listen(0, "127.0.0.1", () => { const p = s.address().port; s.close(() => res(p)); }); });
const db = join(dir, "state.db");
const UI = `http://dev.127-0-0-1.nip.io:${port}`, EVIL = `http://evil.127-0-0-1.nip.io:${port}`;

let checks = 0; const problems = [];
const ok = (cond, what) => { checks++; console.log((cond ? "  ok    " : "  ÉCHEC ") + what); if (!cond) problems.push(what); };

async function daemon() {
  const p = spawn(bin, ["-test.run", "^TestUIHarness$", "-test.v"], { env: { ...process.env, PREVIEW_UI_HARNESS: db, PREVIEW_UI_HARNESS_PORT: String(port), XDG_CONFIG_HOME: dir } });
  let pw = null;
  await new Promise((res, rej) => {
    const t = setTimeout(() => rej(new Error("le daemon de test ne démarre pas")), 20000);
    p.stdout.on("data", (b) => { const m = String(b).match(/HARNESS ready (\S+)/); if (m) { pw = m[1]; clearTimeout(t); res(); } });
    p.on("exit", (c) => rej(new Error("daemon de test arrêté : " + c)));
  });
  return { p, pw, stop: () => new Promise((res) => { p.removeAllListeners("exit"); p.on("exit", res); p.kill("SIGTERM"); }) };
}

const browser = await chromium.launch({ executablePath: "/usr/bin/chromium-headless-shell", chromiumSandbox: true, args: [`--host-resolver-rules=MAP *.127-0-0-1.nip.io 127.0.0.1`] });
let d = await daemon();
try {
  console.log("== connexion");
  let ctx = await browser.newContext();
  let page = await ctx.newPage();
  await page.goto(UI + "/");
  await page.fill("#pw", d.pw);
  await page.click("button[type=submit]");
  await page.waitForTimeout(800);
  const cookies = await ctx.cookies();
  const c = cookies.find((x) => x.name === "preview_session");
  ok(c && c.httpOnly && c.sameSite === "Strict" && c.domain === "dev.127-0-0-1.nip.io" && c.expires > Date.now() / 1000 + 29 * 86400, "cookie HttpOnly, SameSite=Strict, limité à l'interface, 30 jours");
  ok(await page.isVisible("main h1:has-text('Previews')"), "interface ouverte");
  ok(!(await page.evaluate(() => document.cookie.includes("preview_session"))), "cookie illisible par le script de l'interface");

  console.log("== une page de preview, dans le même navigateur");
  const evil = await ctx.newPage();
  await evil.goto(EVIL + "/");
  await evil.waitForFunction(() => document.title === "fini", null, { timeout: 20000 });
  const out = await evil.evaluate(() => window.__out);
  console.log("        " + JSON.stringify(out));
  ok(out.cookie_visible === false, "la preview ne voit pas le cookie");
  ok(out.fetch_action !== 200, "action par fetch : refusée (" + out.fetch_action + ")");
  ok(!String(out.fetch_lecture).startsWith("200"), "lecture de l'API : refusée (" + out.fetch_lecture + ")");
  ok(out.fetch_entete !== 200, "fetch avec l'en-tête de l'interface : refusé (" + out.fetch_entete + ")");
  ok(out.websocket !== "ouvert", "WebSocket vers l'interface : " + out.websocket);
  ok(out.image === "refusée", "API chargée comme image : " + out.image);
  ok(out.script_sans_cors !== "chargé", "API chargée comme script : " + out.script_sans_cors);
  const sent = await evil.evaluate(async () => (await fetch("/cookies")).json());
  ok(Array.isArray(sent) && sent.length > 0 && sent.every((x) => !x.includes("preview_session")), "le proxy n'a jamais transmis le cookie à la preview (" + sent.length + " requêtes)");
  // Côté serveur : tout ce qui est arrivé à l'interface depuis la preview a été refusé.
  const hits = await evil.evaluate(async () => (await fetch("/journal-interface")).json());
  // Requêtes de la preview : son Origin, ou sans Origin ni en-tête de l'interface (balises).
  const fromEvil = hits.filter((h) => h.Origin.startsWith("http://evil.") || (h.Path.startsWith("/api/") && !h.UI));
  for (const h of fromEvil) console.log(`        reçu : ${h.Method} ${h.Path} Origin=${h.Origin || "-"} Sec-Fetch-Site=${h.Site || "-"} → ${h.Status}`);
  ok(fromEvil.length > 0, "des requêtes de la preview ont bien atteint l'interface (" + fromEvil.length + ")");
  ok(fromEvil.every((h) => h.Status >= 400), "aucune n'a été acceptée par l'interface");
  await page.reload();
  await page.waitForTimeout(800);
  ok(await page.isVisible("main h1:has-text('Previews')"), "toujours connecté après l'attaque (ni déconnexion ni session fermée)");
  await page.goto(UI + "/#/sessions");
  await page.waitForTimeout(800);
  ok((await page.$$("li.sess")).length === 1, "la session est intacte");

  console.log("== fermeture du navigateur");
  const state = await ctx.storageState();
  await ctx.close();
  ctx = await browser.newContext({ storageState: state });
  page = await ctx.newPage();
  await page.goto(UI + "/");
  await page.waitForTimeout(800);
  ok(await page.isVisible("main h1:has-text('Previews')") && !(await page.isVisible("#pw")), "toujours connecté à la réouverture");

  console.log("== redémarrage du daemon");
  await d.stop();
  d = await daemon();
  await page.reload();
  await page.waitForTimeout(800);
  ok(await page.isVisible("main h1:has-text('Previews')") && !(await page.isVisible("#pw")), "toujours connecté après le redémarrage");

  console.log("== déconnexion");
  await page.click("[data-k=menu-top]");
  await page.click("[role=menuitem]:has-text('Se déconnecter')");
  await page.waitForTimeout(500);
  await page.reload();
  await page.waitForTimeout(800);
  ok(await page.isVisible("#pw"), "déconnecté, même après rechargement");
  ok(!(await ctx.cookies()).some((x) => x.name === "preview_session"), "cookie effacé");
  await ctx.close();
} finally {
  await browser.close();
  await d.stop();
  rmSync(dir, { recursive: true, force: true });
}
console.log(`\n${checks} vérifications, ${problems.length} problème(s)`);
process.exit(problems.length ? 1 : 0);
