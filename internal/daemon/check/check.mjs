// preview check : ouvre une preview dans Chromium, en taille ordinateur et
// mobile, prend une capture pleine page et relève les erreurs console et
// réseau. Lancé par le daemon dans une unité systemd limitée.
//   node check.mjs <entrée.json>     écrit report.json dans le dossier de sortie
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { createRequire } from "node:module";

const input = JSON.parse(readFileSync(process.argv[2], "utf8"));
const require = createRequire(join(input.modules, "package.json"));
const { chromium } = require("playwright-core");

const viewports = [
  { name: "ordinateur", viewport: { width: 1440, height: 900 }, deviceScaleFactor: 1 },
  {
    name: "mobile", viewport: { width: 390, height: 844 }, deviceScaleFactor: 2, isMobile: true, hasTouch: true,
    userAgent: "Mozilla/5.0 (Linux; Android 15; Pixel 9) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/156.0.0.0 Mobile Safari/537.36",
  },
];

const ignored = (text) => input.ignore.some((s) => text.includes(s));
const args = [];
if (input.resolverRule) args.push("--host-resolver-rules=" + input.resolverRule);

const browser = await chromium.launch({
  executablePath: input.browser, headless: true, chromiumSandbox: true, args, timeout: 30000,
});
const report = { url: input.url, pages: [] };
try {
  for (const path of input.paths) {
    for (const vp of viewports) {
      const { name, ...options } = vp;
      const ctx = await browser.newContext({ ...options, ignoreHTTPSErrors: false });
      const page = await ctx.newPage();
      const r = {
        path, viewport: name, width: vp.viewport.width, height: vp.viewport.height,
        status: 0, title: "", screenshot: "", errors: [], warnings: [],
      };
      const add = (list, kind, text, url) => {
        if (!ignored(text) && !(url && ignored(url))) list.push({ kind, text: text.slice(0, 2000), url: url || "" });
      };
      page.on("console", (m) => {
        const loc = m.location();
        const at = loc && loc.url ? `${loc.url}:${loc.lineNumber}` : "";
        // Les ressources en échec sont déjà relevées côté réseau, avec leur code.
        if (m.type() === "error" && !m.text().startsWith("Failed to load resource")) add(r.errors, "console", m.text(), at);
        if (m.type() === "warning") add(r.warnings, "console", m.text(), at);
      });
      page.on("pageerror", (e) => add(r.errors, "exception", String(e && e.stack ? e.stack : e), ""));
      const httpFailed = new Set();
      page.on("requestfailed", (q) => {
        const f = q.failure();
        // Chromium annule un script ou un style qui a répondu 404 : déjà relevé côté http.
        if (f && f.errorText === "net::ERR_ABORTED" && httpFailed.has(q.url())) return;
        // Une requête annulée par la navigation elle-même n'est pas une erreur du site.
        if (f && f.errorText === "net::ERR_ABORTED" && q.resourceType() === "document" && q.frame() !== page.mainFrame()) return;
        add(r.errors, "réseau", `${q.method()} ${f ? f.errorText : "échec"}`, q.url());
      });
      page.on("response", (s) => {
        if (s.status() >= 400) httpFailed.add(s.url());
        if (s.status() >= 400) add(r.errors, "http", `${s.request().method()} ${s.status()} ${s.statusText()}`, s.url());
      });
      try {
        const resp = await page.goto(new URL(path, input.url).href, { waitUntil: "load", timeout: 30000 });
        r.status = resp ? resp.status() : 0;
        // Laisse le temps aux requêtes lancées après le chargement (le WebSocket de Vite ne compte pas).
        await page.waitForLoadState("networkidle", { timeout: 5000 }).catch(() => {});
        await page.waitForTimeout(500);
        r.title = await page.title();
        const file = `${name}${input.paths.length > 1 ? "-" + (input.paths.indexOf(path) + 1) : ""}.png`;
        await page.screenshot({ path: join(input.out, file), fullPage: true, timeout: 20000 });
        r.screenshot = join(input.out, file);
      } catch (e) {
        r.errors.push({ kind: "navigation", text: String(e.message || e).split("\n")[0], url: path });
      }
      report.pages.push(r);
      await ctx.close();
    }
  }
} finally {
  await browser.close();
}
writeFileSync(join(input.out, "report.json"), JSON.stringify(report, null, 2));
