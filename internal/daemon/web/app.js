"use strict";
// Interface preview, sans framework. Le jeton de session vit seulement dans
// cette variable : ni cookie ni localStorage, une page de preview ne peut pas
// le lire. Recharger la page demande de se reconnecter.
let token = null;
let current = null;      // identifiant affiché dans le détail
let logAbort = null;     // flux de logs en cours
let timer = null;

const $ = (id) => document.getElementById(id);

function el(tag, attrs, ...children) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (k === "class") e.className = v;
    else if (k.startsWith("on")) e.addEventListener(k.slice(2), v);
    else e.setAttribute(k, v);
  }
  for (const c of children) if (c != null) e.append(c);
  return e;
}

async function api(method, path, body) {
  const headers = {};
  if (token) headers.Authorization = "Bearer " + token;
  if (body) headers["Content-Type"] = "application/json";
  const r = await fetch(path, { method, headers, body: body ? JSON.stringify(body) : undefined, cache: "no-store" });
  if (r.status === 401 && path !== "/api/login") {
    logout("Session expirée : reconnecte-toi.");
    throw new Error("connexion requise");
  }
  const data = await r.json().catch(() => ({}));
  if (!r.ok) throw new Error(data.error || r.statusText);
  return data;
}

// ---- formats ----
function human(b) {
  if (!b || b <= 0) return "-";
  if (b >= 1 << 30) return (b / (1 << 30)).toFixed(1) + " Go";
  if (b >= 1 << 20) return Math.round(b / (1 << 20)) + " Mo";
  return Math.max(1, Math.round(b / 1024)) + " Ko";
}
function ago(s) {
  const t = new Date(s).getTime();
  if (!t || t < 0) return "-";
  const d = (Date.now() - t) / 1000;
  if (d < 60) return "à l'instant";
  if (d < 3600) return "il y a " + Math.floor(d / 60) + " min";
  if (d < 172800) return "il y a " + Math.floor(d / 3600) + " h";
  return "il y a " + Math.floor(d / 86400) + " j";
}
function when(s) {
  return new Date(s).toLocaleString("fr-FR", { dateStyle: "short", timeStyle: "short" });
}
const labels = { running: "en ligne", starting: "démarrage", setup: "installation", failed: "en échec",
  stopped: "arrêtée", building: "compilation", built: "compilée" };
function stateBadge(s) { return el("span", { class: "state " + s }, labels[s] || s); }

// ---- vues ----
function show(id) {
  for (const s of ["login", "list", "detail"]) $(s).hidden = s !== id;
  $("logout").hidden = !token;
}

function logout(msg) {
  if (token) api("POST", "/api/logout").catch(() => {});
  token = null;
  stopLogs();
  clearInterval(timer);
  $("login-error").textContent = msg || "";
  show("login");
  $("password").focus();
}

async function route() {
  if (!token) return logout();
  stopLogs();
  const m = location.hash.match(/^#\/p\/([a-z0-9-]+)$/);
  current = m ? m[1] : null;
  if (current) {
    show("detail");
    $("d-logs").textContent = "";
    $("d-msg").textContent = "";
    await refreshDetail();
    startLogs();
  } else {
    show("list");
    await refreshList();
  }
}

async function refreshList() {
  let ps;
  try { ps = await api("GET", "/api/previews"); } catch { return; }
  const box = $("projects");
  box.replaceChildren();
  $("list-empty").hidden = ps.length > 0;
  const groups = new Map();
  for (const p of ps) {
    if (!groups.has(p.project)) groups.set(p.project, []);
    groups.get(p.project).push(p);
  }
  for (const [project, items] of groups) {
    box.append(el("h2", { class: "project" }, project));
    const card = el("div", { class: "card" });
    for (const p of items) {
      const meta = [p.type, p.memory_bytes ? human(p.memory_bytes) : null, ago(p.last_activity)].filter(Boolean).join(" · ");
      const row = el("a", { class: "row", href: "#/p/" + p.id },
        el("span", { class: "branch" }, p.branch),
        stateBadge(p.state),
        el("span", { class: "meta" }, meta));
      if (p.type === "web" && p.url) row.append(el("span", { class: "url" }, p.url));
      if (p.type === "artifact" && p.builds && p.builds.length)
        row.append(el("span", { class: "url" }, "dernier build : " + p.builds[0].status + ", " + when(p.builds[0].started_at)));
      card.append(row);
    }
    box.append(card);
  }
}

async function refreshDetail() {
  if (!current) return;
  let p;
  try { p = await api("GET", "/api/previews/" + current); }
  catch (e) { $("d-error").textContent = e.message; return; }
  $("d-id").textContent = p.id;
  $("d-state").replaceWith(Object.assign(stateBadge(p.state), { id: "d-state" }));
  const info = $("d-info");
  info.replaceChildren();
  const add = (k, v) => { if (v) info.append(el("dt", null, k), el("dd", null, v)); };
  add("projet", p.project);
  add("branche", p.branch);
  add("type", p.type);
  if (p.memory_bytes) add("mémoire", human(p.memory_bytes) + " / " + human(p.memory_max));
  if (p.cpu_limit) add("cpu", Math.round(p.cpu_percent || 0) + " % / " + p.cpu_limit + " cœurs");
  add("activité", ago(p.last_activity));
  add("dossier", p.path);
  $("d-error").textContent = p.last_error || "";
  const open = $("d-open");
  open.hidden = !(p.type === "web" && p.url && p.state === "running");
  if (p.url) open.href = p.url;
  $("d-reload").textContent = p.type === "artifact" ? "Recompiler" : (p.state === "running" ? "Relancer" : "Démarrer");
  renderBuilds(p);
}

function renderBuilds(p) {
  const box = $("d-builds");
  box.hidden = p.type !== "artifact";
  const list = $("d-builds-list");
  list.replaceChildren();
  if (box.hidden) return;
  if (!p.builds || !p.builds.length) { list.append(el("p", { class: "muted" }, "Aucun build.")); return; }
  for (const b of p.builds) {
    const head = el("div", { class: "head" }, when(b.started_at) + " · commit " + b.commit + " · " +
      (b.duration_ms / 1000).toFixed(1) + " s · ", stateBadge(b.status === "ok" ? "built" : "failed"));
    const files = el("div", { class: "files" });
    for (const f of b.files || []) {
      files.append(el("div", { class: "file" },
        el("span", null, f.name + " (" + human(f.size) + ")"),
        el("button", { onclick: () => download(p.id, b.id, f.name) }, "Télécharger")));
    }
    if (b.error) files.append(el("p", { class: "error" }, b.error));
    list.append(el("div", { class: "build" }, head, files));
  }
}

async function download(id, build, file) {
  try {
    const r = await api("POST", "/api/previews/" + id + "/builds/" + encodeURIComponent(build) + "/" + encodeURIComponent(file));
    location.assign(r.url);
  } catch (e) { $("d-msg").textContent = e.message; }
}

async function action(kind) {
  const btn = kind === "stop" ? $("d-stop") : $("d-reload");
  if (kind === "stop" && !confirm("Arrêter " + current + " ?")) return;
  btn.disabled = true;
  try {
    await api("POST", "/api/previews/" + current + "/" + kind);
    $("d-msg").textContent = kind === "stop" ? "Arrêtée." : "Relance demandée : suis le journal.";
    if (kind === "reload") { stopLogs(); $("d-logs").textContent = ""; setTimeout(startLogs, 500); }
  } catch (e) { $("d-msg").textContent = e.message; }
  btn.disabled = false;
  refreshDetail();
}

// ---- journal en direct : fetch en flux, pour pouvoir envoyer le jeton ----
function stopLogs() { if (logAbort) { logAbort.abort(); logAbort = null; } }

async function startLogs() {
  stopLogs();
  if (!current) return;
  const ctrl = new AbortController();
  logAbort = ctrl;
  const pre = $("d-logs");
  const follow = $("d-follow").checked;
  try {
    const r = await fetch("/api/previews/" + current + "/logs" + (follow ? "?follow=1" : ""),
      { headers: { Authorization: "Bearer " + token }, signal: ctrl.signal, cache: "no-store" });
    if (!r.ok) { pre.textContent = "journal indisponible (" + r.status + ")"; return; }
    const reader = r.body.getReader();
    const dec = new TextDecoder();
    pre.textContent = "";
    for (;;) {
      const { value, done } = await reader.read();
      if (done) break;
      const stick = pre.scrollTop + pre.clientHeight >= pre.scrollHeight - 20;
      pre.append(dec.decode(value, { stream: true }));
      if (pre.textContent.length > 400000) pre.textContent = pre.textContent.slice(-300000);
      if (stick) pre.scrollTop = pre.scrollHeight;
    }
  } catch (e) {
    if (e.name !== "AbortError") pre.append("\n[journal interrompu : " + e.message + "]\n");
  }
}

// ---- démarrage ----
document.addEventListener("DOMContentLoaded", () => {
  $("login-form").addEventListener("submit", async (ev) => {
    ev.preventDefault();
    $("login-error").textContent = "";
    try {
      const r = await api("POST", "/api/login", { password: $("password").value });
      token = r.token;
      $("password").value = "";
      timer = setInterval(() => {
        if (document.hidden || !token) return;
        if (current) refreshDetail(); else refreshList();
      }, 3000);
      route();
    } catch (e) { $("login-error").textContent = e.message; }
  });
  $("logout").addEventListener("click", () => logout());
  $("d-reload").addEventListener("click", () => action("reload"));
  $("d-stop").addEventListener("click", () => action("stop"));
  $("d-follow").addEventListener("change", startLogs);
  window.addEventListener("hashchange", route);
  route();
});
