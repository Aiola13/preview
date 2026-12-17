// Données fictives communes aux captures et aux maquettes. Rien de réel.
const now = Date.now();
const ago = (min) => new Date(now - min * 60000).toISOString();
const base = "10-77-0-1.nip.io";
const web = (project, branch, state, extra = {}) => {
  const id = (project + "-" + branch).toLowerCase().replace(/[^a-z0-9]+/g, "-").slice(0, 63).replace(/-$/, "");
  return { id, project, branch, type: "web", path: "/home/dev/src/" + id, port: 4100,
    url: "http://" + id + "." + base, host: id + "." + base, state, desired: state === "running" ? "running" : "stopped",
    unit: "preview-" + id + ".service", memory_bytes: state === "running" ? 96 << 20 : 0, memory_max: 2 << 30,
    cpu_percent: state === "running" ? 3 : 0, cpu_limit: 2, last_activity: ago(12), ...extra };
};
const art = (project, branch, state, builds, extra = {}) => {
  const p = web(project, branch, state, extra);
  return { ...p, type: "artifact", url: "", host: "", port: 0, memory_bytes: 0, cpu_limit: 0, builds };
};
// Une vérification : les captures sont servies par le test lui-même.
const check = (n, min, items) => ({ id: "20261215-2210" + n.slice(1).padStart(2, "0") + ".000", at: ago(min), errors: items.length, warnings: 0, items,
  shots: [{ page: 0, path: "/", viewport: "ordinateur" }, { page: 1, path: "/", viewport: "mobile" }] });
const build = (min, status, commit, files, error) => ({ id: String(now - min * 60000), commit, status,
  started_at: ago(min), duration_ms: 14200, size: files.reduce((s, f) => s + f.size, 0), error: error || "",
  files: files.map((f) => ({ ...f, sha256: "9f2c" + "0".repeat(60), local: "" })) });

export const previews = [
  web("boutique", "main", "running", { last_activity: ago(2), cpu_percent: 4, last_check: check("c1", 10, []) }),
  web("boutique", "feature/paiement-stripe", "failed", { last_activity: ago(6),
    last_error: "le process s'est arrêté avec le code 1" }),
  web("boutique", "fix/panier-vide", "starting", { last_activity: ago(0) }),
  web("site-asso", "main", "running", { last_activity: ago(40), last_check: check("c2", 10, [
    { kind: "réseau", text: "404 GET /img/logo-ete.png", url: "http://site-asso-main.10-77-0-1.nip.io/img/logo-ete.png", path: "/", viewport: "mobile" },
    { kind: "exception", text: "Uncaught TypeError: menu is null", url: "", path: "/", viewport: "ordinateur" }]) }),
  web("site-asso", "refonte-accueil", "stopped", { last_activity: ago(60 * 26) }),
  art("outil-cli", "main", "built", [
    build(35, "ok", "a41c9e2", [{ name: "outil-cli-linux-arm64", size: 4.2 * (1 << 20) }, { name: "outil-cli-linux-amd64", size: 4.6 * (1 << 20) }]),
    build(60 * 5, "failed", "77b0d13", [], "le process s'est arrêté avec le code 101"),
  ]),
  art("outil-cli", "feature/export-csv", "building", [], { last_activity: ago(1) }),
];

export const longBranch = web("boutique",
  "feature/JIRA-4521-refonte-complete-du-tunnel-de-commande-avec-paiement-en-trois-fois-sans-frais",
  "running", { last_activity: ago(3) });

export function twenty() {
  const projects = ["boutique", "site-asso", "outil-cli", "api-meteo", "blog"];
  const states = ["running", "running", "stopped", "failed", "running", "built", "starting"];
  const out = [];
  for (let i = 0; i < 20; i++) {
    const pr = projects[i % 5];
    const st = states[i % states.length];
    const br = ["main", "feature/recherche-" + i, "fix/ticket-" + (300 + i), "essai-" + i][i % 4];
    out.push(st === "built" ? art(pr, br, st, [build(30 + i, "ok", "c0ffee" + i, [{ name: pr, size: 3 << 20 }])])
      : web(pr, br, st, { last_activity: ago(i * 37), last_error: st === "failed" ? "arrêtée : limite de mémoire dépassée" : "",
        last_check: st === "running" ? check("c" + (i + 3), 20, []) : undefined }));
  }
  out[3] = longBranch;
  return out;
}

export const logs = [
  "=== reload boutique-feature-paiement-stripe, 2026-12-15 22:31:04 ===",
  "[preview] run : pnpm dev --host 127.0.0.1 --port $PORT",
  "> boutique@0.4.0 dev /home/dev/src/boutique-feature-paiement-stripe",
  "> vite --host 127.0.0.1 --port 4102",
  "",
  "  VITE v7.3.1  ready in 412 ms",
  "  ➜  Local:   http://127.0.0.1:4102/",
  "file:///home/dev/src/boutique-feature-paiement-stripe/src/paiement.ts:14",
  "  const cle = process.env.STRIPE_PUBLIC_KEY.trim();",
  "                                          ^",
  "TypeError: Cannot read properties of undefined (reading 'trim')",
  "    at file:///home/dev/src/boutique-feature-paiement-stripe/src/paiement.ts:14:43",
  "    at ModuleJob.run (node:internal/modules/esm/module_job:271:25)",
  " ELIFECYCLE  Command failed with exit code 1.",
  "[preview] échec : le process s'est arrêté avec le code 1",
].join("\n") + "\n";

// Partages publics fictifs (adresses IP de documentation, aucun vrai lien).
const visit = (min, ip, event, path) => ({ at: ago(min), ip, event, path });
export const shareOpen = { id: previews[0].id, project: "boutique", branch: "main", path: previews[0].path, state: "open",
  url: "https://cadre-vallon-orge-pivot.trycloudflare.com", commit: "a41c9e2d7b10", created_at: ago(90),
  until: new Date(now + (22 * 60 + 30) * 60000).toISOString(), pages: 14, refused: 2,
  visits: [visit(4, "203.0.113.24", "page", "/panier"), visit(5, "203.0.113.24", "page", "/produits/bonnet-laine"),
    visit(6, "203.0.113.24", "login", "/__preview/login"), visit(48, "198.51.100.7", "page", "/")] };
export const sharePreparing = { id: previews[3].id, project: "site-asso", branch: "main", path: previews[3].path, state: "preparing",
  step: "compilation de la version figée, et ouverture du tunnel", created_at: ago(1), until: new Date(now + 4 * 3600000).toISOString(), pages: 0, refused: 0 };
export const shareChanged = { ...shareOpen, url: "https://ruisseau-maple-tonic-ferry.trycloudflare.com", url_changed: true, dirty: true };
export const shareFailed = { id: previews[0].id, project: "boutique", branch: "main", path: previews[0].path, state: "failed",
  error: "share.run lance un serveur de dev (vite --host) : donne la commande de production", created_at: ago(3),
  until: new Date(now + 24 * 3600000).toISOString(), pages: 0, refused: 0 };
