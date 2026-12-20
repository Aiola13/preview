"use strict";
// Interface preview, sans framework ni ressource externe.
//
// Sécurité : derrière le proxy WireGuard, la connexion tient par un cookie
// HttpOnly de 30 jours, lié à l'IP de l'appareil, que le script ne voit pas
// (S.token vaut alors COOKIE). Sur le listener local, un jeton gardé seulement
// en mémoire, envoyé dans l'en-tête Authorization. Rien d'autre n'est stocké
// dans le navigateur que le thème choisi et l'état du shell (panneau ouvert,
// onglet choisi : shell.js).
(function () {
  const COOKIE = "cookie";
  const S = {
    token: null,       // COOKIE, un jeton, ou null si non connecté
    booting: true,     // on cherche une session par cookie avant d'afficher la connexion
    page: null,        // "sessions" ou "access"
    sessions: null,
    access: null,      // réponse de GET /api/access
    students: null,    // réponse de GET /api/students
    list: null,        // dernière liste reçue ; null tant que rien n'est chargé
    loadError: null,   // erreur du dernier chargement (le daemon a répondu)
    offline: false,    // le daemon ne répond plus du tout
    current: null,     // identifiant affiché dans le détail
    key: "",           // empreinte du dernier rendu, pour ne pas reconstruire pour rien
    timer: null,
    log: null,         // journal suivi dans le détail
    loginMessage: null,
    openOff: false,
    shares: [],        // partages publics en cours
    sharePw: new Map(), // mots de passe créés dans cet onglet (le daemon ne les garde qu'en bcrypt)
  };

  // ---- outils ----
  const $ = (s, r) => (r || document).querySelector(s);
  const $$ = (s, r) => Array.from((r || document).querySelectorAll(s));
  function el(tag, attrs, ...kids) {
    const e = document.createElement(tag);
    for (const [k, v] of Object.entries(attrs || {})) {
      if (v == null || v === false) continue;
      if (k === "class") e.className = v;
      else if (k === "text") e.textContent = v;
      else if (k.startsWith("on")) e.addEventListener(k.slice(2), v);
      else e.setAttribute(k, v === true ? "" : v);
    }
    for (const c of kids.flat()) if (c != null && c !== false) e.append(c);
    return e;
  }
  const human = (b) => !b || b <= 0 ? "-" : b >= 1 << 30 ? (b / (1 << 30)).toFixed(1).replace(".", ",") + " Go"
    : b >= 1 << 20 ? (b / (1 << 20)).toFixed(1).replace(".", ",") + " Mo" : Math.max(1, Math.round(b / 1024)) + " Ko";
  function ago(s) {
    const t = new Date(s).getTime();
    if (!t || t < 0) return "";
    const d = (Date.now() - t) / 1000;
    if (d < 60) return "à l'instant";
    if (d < 3600) return "il y a " + Math.floor(d / 60) + " min";
    if (d < 172800) return "il y a " + Math.floor(d / 3600) + " h";
    return "il y a " + Math.floor(d / 86400) + " j";
  }
  const when = (s) => new Date(s).toLocaleString("fr-FR", { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
  const short = (u) => (u || "").replace(/^https?:\/\//, "");
  const plural = (n, w) => n + " " + w + (n > 1 ? "s" : "");
  // Temps restant avant une échéance : « 23 h 10 », « 12 min ».
  function left(s) {
    const m = Math.floor((new Date(s).getTime() - Date.now()) / 60000);
    if (m < 1) return "moins d'une minute";
    if (m < 60) return m + " min";
    if (m < 48 * 60) return Math.floor(m / 60) + " h " + String(m % 60).padStart(2, "0");
    return Math.floor(m / 1440) + " j " + Math.floor((m % 1440) / 60) + " h";
  }
  // Mot de passe lisible, comme celui du daemon : k7m4-x9qp-2hrt (sans 0, o, 1, l ni i).
  function genPassword() {
    const a = "23456789abcdefghjkmnpqrstuvwxyz", out = [];
    const r = new Uint32Array(12);
    crypto.getRandomValues(r);
    r.forEach((x, i) => { if (i && i % 4 === 0) out.push("-"); out.push(a[x % a.length]); });
    return out.join("");
  }

  const icons = {
    search: "M10.5 18a7.5 7.5 0 1 1 0-15 7.5 7.5 0 0 1 0 15Zm5.3-2.2L21 21",
    copy: "M9 9h10v12H9zM5 15H4V3h12v1",
    check: "M5 12.5l4.5 4.5L19 7.5",
    more: "M5 12h.01M12 12h.01M19 12h.01",
    back: "M15 5l-7 7 7 7",
    open: "M14 4h6v6M20 4l-9 9M18 14v5a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1h5",
    pause: "M8 5v14M16 5v14",
    play: "M7 5l12 7-12 7z",
    download: "M12 4v11M7 10l5 5 5-5M5 20h14",
    reload: "M20 12a8 8 0 1 1-2.3-5.7M20 4v5h-5",
    stop: "M7 7h10v10H7z",
    sun: "M12 17a5 5 0 1 0 0-10 5 5 0 0 0 0 10ZM12 1v2M12 21v2M4.2 4.2l1.4 1.4M18.4 18.4l1.4 1.4M1 12h2M21 12h2M4.2 19.8l1.4-1.4M18.4 5.6l1.4-1.4",
    moon: "M21 12.8A9 9 0 1 1 11.2 3a7 7 0 0 0 9.8 9.8Z",
    auto: "M12 3a9 9 0 1 0 0 18V3Z M12 3a9 9 0 0 1 0 18",
    qr: "M4 4h6v6H4zM14 4h6v6h-6zM4 14h6v6H4zM14 14h2v2h-2zM18 18h2v2h-2zM14 18h2M18 14h2",
    alert: "M12 8v5M12 16.5h.01M10.3 3.9 2.4 18a2 2 0 0 0 1.7 3h15.8a2 2 0 0 0 1.7-3L13.7 3.9a2 2 0 0 0-3.4 0Z",
    off: "M3 3l18 18M8.5 8.6A5 5 0 0 0 12 17M15.4 15.4A5 5 0 0 0 8.6 8.5M5 12a7 7 0 0 1 2-4.9M19 12a7 7 0 0 1-1 3.6",
    file: "M14 3H6a1 1 0 0 0-1 1v16a1 1 0 0 0 1 1h12a1 1 0 0 0 1-1V8zM14 3v5h5",
    x: "M6 6l12 12M18 6 6 18",
    logout: "M15 4h4a1 1 0 0 1 1 1v14a1 1 0 0 1-1 1h-4M10 16l-4-4 4-4M6 12h10",
    eye: "M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7S2 12 2 12Zm10 3a3 3 0 1 0 0-6 3 3 0 0 0 0 6Z",
    share: "M12 3v12M7.5 7.5 12 3l4.5 4.5M5 13v6a1 1 0 0 0 1 1h12a1 1 0 0 0 1-1v-6",
    devices: "M3 5h13v10H3zM1 19h17M19 9h4v11h-4zM20.5 17.5h1",
    key: "M14.5 9.5a4.5 4.5 0 1 1-1.3-3.2 4.5 4.5 0 0 1 1.3 3.2ZM13.2 12.7 21 20.5M17.5 17l2-2M15.5 15l1.5-1.5",
    plus: "M12 5v14M5 12h14",
    terminal: "M4 5h16v14H4zM8 10l3 2.5L8 15M13 15h4",
    chevup: "M6 15l6-6 6 6",
    chevdown: "M6 9l6 6 6-6",
    maximize: "M8 3H3v5M16 3h5v5M8 21H3v-5M16 21h5v-5",
    minimize: "M3 8h5V3M21 8h-5V3M3 16h5v5M21 16h-5v5",
    shield: "M12 3l8 3v6c0 4.5-3.4 8.2-8 9-4.6-.8-8-4.5-8-9V6z",
  };
  function icon(name, size) {
    const ns = "http://www.w3.org/2000/svg";
    const svg = document.createElementNS(ns, "svg");
    for (const [k, v] of Object.entries({ viewBox: "0 0 24 24", width: size || 20, height: size || 20, "aria-hidden": "true", class: "icon" })) svg.setAttribute(k, v);
    const p = document.createElementNS(ns, "path");
    for (const [k, v] of Object.entries({ d: icons[name], fill: "none", stroke: "currentColor", "stroke-width": "1.75", "stroke-linecap": "round", "stroke-linejoin": "round" })) p.setAttribute(k, v);
    svg.append(p);
    return svg;
  }

  // Copie : l'API du presse-papiers n'existe qu'en https ; en http, on passe
  // par une zone de texte invisible et execCommand.
  async function copy(text) {
    if (window.isSecureContext && navigator.clipboard) {
      try { await navigator.clipboard.writeText(text); return true; } catch (e) { /* autre voie */ }
    }
    const ta = el("textarea", { class: "copy-ta", readonly: true, "aria-hidden": "true" });
    ta.value = text;
    document.body.append(ta);
    ta.select();
    ta.setSelectionRange(0, text.length);
    let ok = false;
    try { ok = document.execCommand("copy"); } catch (e) { ok = false; }
    ta.remove();
    return ok;
  }

  const fold = (s) => s.normalize("NFD").replace(/[̀-ͯ]/g, "").toLowerCase();
  const matches = (hay, q) => { const h = fold(hay); return fold(q).split(/\s+/).filter(Boolean).every((w) => h.includes(w)); };
  function highlight(text, q) {
    const frag = document.createDocumentFragment();
    const words = fold(q || "").split(/\s+/).filter(Boolean);
    if (!words.length) { frag.append(text); return frag; }
    const ft = fold(text), marks = [];
    for (const w of words) { let i = ft.indexOf(w); while (i >= 0) { marks.push([i, i + w.length]); i = ft.indexOf(w, i + w.length); } }
    marks.sort((a, b) => a[0] - b[0]);
    let pos = 0;
    for (const [a, b] of marks) { if (a < pos) continue; frag.append(text.slice(pos, a), el("mark", { text: text.slice(a, b) })); pos = b; }
    frag.append(text.slice(pos));
    return frag;
  }

  function theme(mode) {
    document.documentElement.dataset.theme = mode;
    try { localStorage.setItem("preview-theme", mode); } catch (e) { /* navigation privée */ }
  }
  try { const t = localStorage.getItem("preview-theme"); if (t === "light" || t === "dark") document.documentElement.dataset.theme = t; } catch (e) { /* rien */ }

  // ---- états ----
  const states = {
    failed:   { text: "En échec",      group: "todo", tone: "bad" },
    running:  { text: "En ligne",      group: "live", tone: "ok" },
    built:    { text: "Compilée",      group: "live", tone: "ok" },
    starting: { text: "Démarrage…",    group: "live", tone: "busy" },
    setup:    { text: "Installation…", group: "live", tone: "busy" },
    building: { text: "Compilation…",  group: "live", tone: "busy" },
    stopped:  { text: "Arrêtée",       group: "off",  tone: "off" },
  };
  const st = (p) => states[p.state] || { text: p.state, group: "live", tone: "busy" };
  const checkErrors = (p) => p.state === "running" && p.last_check ? p.last_check.errors : 0;
  const group = (p) => checkErrors(p) > 0 ? "todo" : st(p).group;
  const stateText = (p) => checkErrors(p) > 0 ? "En ligne, " + plural(checkErrors(p), "erreur") : st(p).text;
  const tone = (p) => checkErrors(p) > 0 ? "warn" : st(p).tone;
  const okBuild = (p) => (p.builds || []).find((b) => b.status === "ok");
  const status = (p) => el("span", { class: "status tone-" + tone(p) }, el("i", { class: "dot", "aria-hidden": "true" }), stateText(p));

  // ---- appels au daemon ----
  class HttpError extends Error { constructor(msg, code) { super(msg); this.code = code; } }
  // X-Preview-UI : une balise ou un formulaire d'une preview ne peut pas le poser.
  const authHeaders = () => (S.token && S.token !== COOKIE ? { Authorization: "Bearer " + S.token, "X-Preview-UI": "1" } : { "X-Preview-UI": "1" });
  async function api(method, path, body) {
    const headers = authHeaders();
    if (body) headers["Content-Type"] = "application/json";
    let r;
    try {
      r = await fetch(path, { method, headers, body: body ? JSON.stringify(body) : undefined, cache: "no-store" });
    } catch (e) {
      throw new HttpError("le daemon ne répond pas", 0);
    }
    const data = await r.json().catch(() => null);
    if (r.status === 401 && path !== "/api/login") {
      logout("Session expirée : reconnecte-toi.");
      throw new HttpError("connexion requise", 401);
    }
    // Sans réponse JSON, c'est le proxy qui parle : le daemon est tombé.
    if (!r.ok && !data && r.status >= 502) throw new HttpError("le daemon ne répond pas", 0);
    if (!r.ok) throw new HttpError((data && data.error) || "erreur " + r.status, r.status);
    return data;
  }

  // Captures : une balise <img> ne peut pas envoyer le jeton. On les charge par
  // fetch, puis on les montre par une URL blob: locale, gardée en cache.
  const blobs = new Map();
  function shotImg(p, shot, alt) {
    const img = el("img", { alt, decoding: "async" });
    const key = p.id + "/" + p.last_check.id + "/" + shot.page;
    const set = (u) => { img.src = u; };
    const known = blobs.get(key);
    if (typeof known === "string") { set(known); return img; }
    const job = known || fetch(enc(p) + "/checks/" + encodeURIComponent(p.last_check.id) + "/" + shot.page,
      { headers: authHeaders(), cache: "no-store" })
      .then((r) => (r.ok ? r.blob() : Promise.reject(new Error(String(r.status)))))
      .then((b) => { const u = URL.createObjectURL(b); blobs.set(key, u); return u; });
    if (!known) { blobs.set(key, job); job.catch(() => blobs.delete(key)); }
    job.then(set, () => { img.replaceWith(el("span", { text: "Capture illisible" })); });
    return img;
  }
  const shotFor = (p, viewport) => p.last_check && p.last_check.shots.find((s) => s.viewport === viewport);

  // ---- retours immédiats ----
  function toast(text, bad) {
    const t = el("div", { class: "toast" }, icon(bad ? "alert" : "check", 18), el("span", { text }));
    $("#toasts").append(t);
    setTimeout(() => t.classList.add("out"), bad ? 5000 : 2600);
    setTimeout(() => t.remove(), bad ? 5400 : 3000);
  }
  // Un bouton qui travaille : désactivé, libellé « en cours », puis rendu.
  async function busy(btn, working, job) {
    const label = btn.querySelector(".label") || btn;
    const old = label.textContent;
    btn.disabled = true; btn.setAttribute("aria-busy", "true"); btn.classList.add("is-busy");
    label.textContent = working;
    try { return await job(); } catch (e) { if (e.code !== 401) toast(e.message, true); return null; }
    finally { btn.disabled = false; btn.removeAttribute("aria-busy"); btn.classList.remove("is-busy"); label.textContent = old; }
  }
  function button(cls, ic, label, onclick, extra) {
    return el("button", Object.assign({ type: "button", class: "btn " + cls, onclick }, extra || {}), ic ? icon(ic, 18) : null, el("span", { class: "label", text: label }));
  }
  function copyButton(text, label, cls) {
    const lab = el("span", { class: "label", text: label || "Copier" });
    const b = el("button", { type: "button", class: cls || "btn btn-quiet", onclick: async () => {
      const ok = await copy(typeof text === "function" ? text() : text);
      b.replaceChildren(icon(ok ? "check" : "alert", 18), lab);
      lab.textContent = ok ? "Copié" : "Copie impossible";
      toast(ok ? "Copié dans le presse-papiers" : "Copie impossible : sélectionne le texte à la main", !ok);
      setTimeout(() => { b.replaceChildren(icon("copy", 18), lab); lab.textContent = label || "Copier"; }, 2000);
    } }, icon("copy", 18), lab);
    return b;
  }

  // ---- menus et boîtes de dialogue ----
  let menuSeq = 0;
  function closeMenus() {
    $$(".menu").forEach((m) => { m.hidden = true; });
    $$("[aria-haspopup=menu]").forEach((b) => b.setAttribute("aria-expanded", "false"));
  }
  function menu(label, items, key) {
    const id = "menu-" + ++menuSeq;
    const btn = el("button", { type: "button", class: "btn btn-quiet btn-icon", "aria-haspopup": "menu", "aria-expanded": "false",
      "aria-controls": id, "aria-label": label, "data-k": key }, icon("more", 20));
    const list = el("div", { id, class: "menu", role: "menu", "aria-label": label, hidden: true });
    const close = (focus) => { list.hidden = true; btn.setAttribute("aria-expanded", "false"); if (focus) btn.focus(); };
    for (const it of items) {
      if (it === "-") { list.append(el("div", { class: "menu-sep", role: "separator" })); continue; }
      list.append(el("button", { type: "button", role: "menuitem", class: "menu-item" + (it.danger ? " danger" : ""),
        onclick: () => { close(true); it.run(btn); } }, icon(it.icon, 18), el("span", { text: it.label })));
    }
    btn.addEventListener("click", () => {
      const open = list.hidden;
      closeMenus();
      list.hidden = !open; btn.setAttribute("aria-expanded", String(open));
      if (open) list.querySelector("[role=menuitem]").focus();
    });
    list.addEventListener("keydown", (e) => {
      const its = $$("[role=menuitem]", list), i = its.indexOf(document.activeElement);
      if (e.key === "Escape") { e.preventDefault(); close(true); }
      else if (e.key === "ArrowDown") { e.preventDefault(); its[(i + 1) % its.length].focus(); }
      else if (e.key === "ArrowUp") { e.preventDefault(); its[(i - 1 + its.length) % its.length].focus(); }
      else if (e.key === "Home") { e.preventDefault(); its[0].focus(); }
      else if (e.key === "End") { e.preventDefault(); its[its.length - 1].focus(); }
      else if (e.key === "Tab") close(false);
    });
    return el("div", { class: "menu-wrap" }, btn, list);
  }
  document.addEventListener("click", (e) => {
    for (const m of $$(".menu:not([hidden])")) if (!m.parentElement.contains(e.target)) closeMenus();
  });

  function dialog(title, body, actions, cls) {
    const d = el("dialog", { class: "dialog " + (cls || ""), "aria-labelledby": "dlg-title" },
      el("h2", { id: "dlg-title", text: title }), body,
      el("div", { class: "dialog-actions" }, actions.map((a) => el("button", { type: "button", class: a.cls || "btn btn-quiet",
        onclick: () => { d.close(); if (a.run) a.run(); } }, a.label))));
    d.addEventListener("close", () => { d.remove(); render(); });
    document.body.append(d);
    d.showModal();
    return d;
  }
  // Seule action qui demande confirmation : elle supprime des données.
  function confirmDelete(p) {
    dialog("Supprimer la preview ?",
      el("p", {}, "Le port, l'adresse, les journaux, les builds et les captures de ", el("strong", { text: p.branch }),
        " seront supprimés. Le worktree et son code ne sont pas touchés."),
      [{ label: "Annuler" }, { label: "Supprimer", cls: "btn btn-danger", run: async () => {
        toast("Suppression…");
        try {
          await api("POST", enc(p) + "/delete");
          toast("Preview supprimée");
          S.list = (S.list || []).filter((x) => x.id !== p.id);
          go(null);
        } catch (e) { if (e.code !== 401) toast(e.message, true); }
      } }]);
  }
  function qrDialog(p) {
    dialog("Ouvrir sur le téléphone", el("div", { class: "qr-box" },
      el("div", { class: "qr" }, window.QR ? QR.svg(p.url) : null),
      el("p", { class: "muted", text: "Scanne avec l'appareil photo. Le téléphone doit être connecté à WireGuard." }),
      el("p", { class: "mono small", text: short(p.url) })), [{ label: "Fermer", cls: "btn btn-primary" }], "dialog-qr");
  }

  // ---- partage public ----
  const shareOf = (p) => S.shares.find((x) => x.id === p.id) || null;
  const shareStates = { preparing: { text: "Préparation…", tone: "busy" }, open: { text: "En ligne", tone: "ok" }, failed: { text: "En échec", tone: "bad" } };
  const shareStatus = (sh) => { const x = shareStates[sh.state] || { text: sh.state, tone: "busy" };
    return el("span", { class: "status tone-" + x.tone }, el("i", { class: "dot", "aria-hidden": "true" }), x.text); };
  const shareText = (sh, pw) => ["Lien : " + sh.url, pw ? "Mot de passe : " + pw : null,
    "Valable jusqu'au " + when(sh.until) + "."].filter(Boolean).join("\n");
  function upsertShare(sh) {
    S.shares = S.shares.filter((x) => x.id !== sh.id).concat([sh]);
  }
  // Projet pas encore partageable : on dit quoi ajouter, au lieu d'un formulaire voué au refus.
  function shareHowTo(p) {
    const body = el("div", { class: "share-how" },
      el("p", { text: p.share_hint || "Ce projet ne peut pas encore être partagé." }),
      p.share_example ? [
        el("p", { class: "small muted" }, "À ajouter à la fin de ", el("code", { text: p.path + "/preview.yml" }), " :"),
        el("pre", { class: "snippet", tabindex: "0", "aria-label": "Section share à ajouter" }, el("code", { text: p.share_example })),
        el("div", { class: "btn-row" }, copyButton(p.share_example, "Copier la section", "btn")),
        el("p", { class: "small muted", text: "Puis commite preview.yml : le partage compile le dernier commit, jamais le worktree en cours." }),
      ] : null);
    dialog("Partager " + p.branch, body, [{ label: "Fermer", cls: "btn btn-primary" }], "dialog-share");
  }
  function shareDialog(p) {
    if ($("dialog[open]")) return;
    closeMenus();
    if (p.share_ready && p.share_ready !== "ok") return shareHowTo(p);
    const durs = [["1h", "1 heure"], ["4h", "4 heures"], ["24h", "24 heures"], ["72h", "3 jours"], ["168h", "7 jours"]];
    const radios = el("div", { class: "seg" }, durs.map(([v, t]) => el("label", { class: "seg-item" },
      el("input", { type: "radio", name: "sh-for", value: v, checked: v === "24h" }), el("span", { text: t }))));
    const pw = el("input", { id: "sh-pw", type: "text", class: "mono", value: genPassword(), autocomplete: "off", spellcheck: "false",
      autocapitalize: "none", minlength: "8", maxlength: "128", "aria-describedby": "sh-pw-help" });
    const regen = el("button", { type: "button", class: "btn btn-quiet btn-icon", "aria-label": "Générer un autre mot de passe",
      onclick: () => { pw.value = genPassword(); pw.focus(); } }, icon("reload", 18));
    const err = el("p", { id: "sh-err", class: "form-error small", role: "alert", hidden: true });
    const submit = el("button", { type: "submit", class: "btn btn-primary" }, icon("share", 18), el("span", { class: "label", text: "Partager" }));
    let d;
    const form = el("form", { class: "share-form", novalidate: true, onsubmit: async (e) => {
      e.preventDefault();
      const password = pw.value.trim();
      if (password.length < 8) { err.hidden = false; err.textContent = "Le mot de passe doit faire au moins 8 caractères."; pw.focus(); return; }
      err.hidden = true;
      const dur = (radios.querySelector("input:checked") || {}).value || "24h";
      let failed = null;
      const sh = await busy(submit, "Ouverture…", async () => {
        try { return await api("POST", enc(p) + "/share", { for: dur, password }); }
        catch (x) { if (x.code === 401) throw x; failed = x.message; return null; }
      });
      if (!sh) { if (failed) { err.hidden = false; err.textContent = failed; } return; }
      if (!sh.existing) S.sharePw.set(p.id, password);
      upsertShare(sh);
      d.close();
      toast(sh.existing ? "Déjà partagée : voici le partage en cours" : "Partage en préparation : le lien s'affiche dès qu'il est prêt");
    } },
      el("h2", { id: "dlg-title", text: "Partager " + p.branch }),
      el("p", { class: "muted", text: "Ouvre la version figée du dernier commit (section share de preview.yml) sur une adresse publique Cloudflare, derrière un mot de passe. Le serveur de dev, l'interface et les autres previews restent privés." }),
      el("fieldset", { class: "field" }, el("legend", { text: "Durée" }), radios),
      el("div", { class: "field" }, el("label", { for: "sh-pw", text: "Mot de passe" }),
        el("div", { class: "pw-row" }, pw, regen),
        el("p", { id: "sh-pw-help", class: "small muted", text: "Généré pour toi, modifiable. Il ne s'affiche que dans cet onglet : note-le ou copie-le avec le lien." })),
      el("p", { class: "small muted", text: "Cloudflare voit le trafic du partage : uniquement des données de test." }),
      err,
      el("div", { class: "dialog-actions" }, el("button", { type: "button", class: "btn btn-quiet", onclick: () => d.close() }, "Annuler"), submit));
    d = el("dialog", { class: "dialog dialog-share", "aria-labelledby": "dlg-title" }, form);
    d.addEventListener("close", () => { d.remove(); render(true); const b = $("[data-k=share]"); if (b) b.focus(); });
    document.body.append(d);
    d.showModal();
    pw.focus(); pw.select();
  }
  function doUnshare(p, btn) {
    return run(btn, "Arrêt du partage…", async () => {
      await api("POST", enc(p) + "/unshare");
      S.shares = S.shares.filter((x) => x.id !== p.id);
      S.sharePw.delete(p.id);
      toast("Partage arrêté : le lien ne marche plus");
      render(true);
    });
  }
  // « Tout arrêter » : sans confirmation, un partage ne contient que des données de test.
  function doStopAll(btn) {
    return run(btn, "Arrêt…", async () => {
      const r = await api("POST", "/api/shares/stop-all");
      S.shares = []; S.sharePw.clear();
      toast(r.removed && r.removed.length > 1 ? plural(r.removed.length, "partage") + " arrêtés" : "Partage arrêté");
      render(true);
    });
  }
  function visitLine(v) {
    return el("li", {}, el("span", { class: "v-when", text: ago(v.at) }), el("span", { class: "mono", text: v.ip }),
      el("span", { class: "v-what", text: v.event === "login" ? "connexion" : v.path }));
  }
  function shareBanner() {
    const list = S.shares;
    if (!list.length) return null;
    const stop = button("btn-quiet btn-stop", "stop", "Tout arrêter", () => doStopAll(stop), { "data-k": "stop-all" });
    return el("section", { class: "share-banner", "aria-labelledby": "sb-h" },
      el("div", { class: "sb-head" }, icon("share", 20),
        el("h2", { id: "sb-h", text: list.length > 1 ? list.length + " partages publics actifs" : "1 partage public actif" }), stop),
      el("ul", { class: "sb-list" }, list.map((sh) => {
        const last = (sh.visits || [])[0];
        return el("li", { class: "sb-item" },
          el("a", { href: "#/p/" + sh.id, class: "sb-name", "data-k": "sb-" + sh.id }, el("span", { class: "project", text: sh.project || sh.id }), el("span", { text: sh.branch || "" })),
          shareStatus(sh),
          el("span", { class: "sb-meta", text: [
            sh.state === "failed" ? null : "encore " + left(sh.until),
            sh.state === "open" ? (last ? "dernière visite " + ago(last.at) + " (" + last.ip + ")" : "aucune visite") : null,
            sh.refused ? sh.refused + (sh.refused > 1 ? " essais refusés" : " essai refusé") : null].filter(Boolean).join(" · ") }),
          sh.url_changed ? el("span", { class: "sb-warn" }, icon("alert", 16), "Nouveau lien") : null);
      })));
  }
  function sharePanel(p, sh) {
    const pw = S.sharePw.get(p.id);
    const kids = [el("h2", { id: "h-share" }, "Partage public", shareStatus(sh))];
    if (sh.state === "preparing") {
      kids.push(el("p", { class: "p-note", text: (sh.step ? sh.step.charAt(0).toUpperCase() + sh.step.slice(1) + "… " : "") +
        "Le lien s'affiche ici dès que Cloudflare l'a publié, en général en moins de 2 minutes." }));
      if (pw) kids.push(el("div", { class: "pw-show" }, el("span", { class: "muted small", text: "Mot de passe" }), el("code", { text: pw }), copyButton(pw, "Copier")));
    } else if (sh.state === "failed") {
      kids.push(el("p", { class: "share-err", text: sh.error || "Le partage n'a pas pu s'ouvrir." }));
      const again = button("", "reload", "Réessayer", () => shareDialog(p), { "data-k": "share" });
      kids.push(el("div", { class: "panel-acts" }, again));
    } else {
      if (sh.url_changed) kids.push(el("p", { class: "share-warn" }, icon("alert", 18), "Nouveau lien après un redémarrage du VPS : l'ancien ne marche plus, renvoie celui-ci."));
      kids.push(el("div", { class: "url-row" }, el("a", { href: sh.url, target: "_blank", rel: "noopener noreferrer", class: "mono-url small", text: short(sh.url) }),
        el("div", { class: "btn-row" }, copyButton(sh.url, "Copier le lien"), pw ? copyButton(() => shareText(sh, pw), "Copier lien et mot de passe") : null)));
      kids.push(pw ? el("div", { class: "pw-show" }, el("span", { class: "muted small", text: "Mot de passe" }), el("code", { text: pw }), copyButton(pw, "Copier"))
        : el("p", { class: "small muted", text: "Mot de passe : affiché seulement dans l'onglet qui a créé le partage. Pour en changer, arrête puis partage à nouveau." }));
      if (window.QR) kids.push(el("div", { class: "qr-inline qr-share" }, QR.svg(sh.url), el("p", { text: "À scanner pour l'ouvrir sur un téléphone, même sans WireGuard." })));
    }
    kids.push(el("dl", { class: "kv share-kv" }, ...[
      sh.state === "failed" ? null : ["Expire", when(sh.until) + " · encore " + left(sh.until)],
      sh.commit ? ["Version", "commit " + sh.commit.slice(0, 10) + (sh.dirty ? " (modifications non commitées non partagées)" : "")] : null,
      sh.state === "open" ? ["Visites", plural(sh.pages || 0, "page vue").replace("page vues", "pages vues") + (sh.refused ? " · " + plural(sh.refused, "essai refusé").replace("essai refusés", "essais refusés") : "")] : null,
    ].filter(Boolean).flatMap(([k, v]) => [el("dt", { text: k }), el("dd", { text: v })])));
    if ((sh.visits || []).length) kids.push(el("details", { class: "visits" }, el("summary", { "data-k": "visits" }, "Dernières visites"),
      el("ul", {}, sh.visits.slice(0, 10).map(visitLine))));
    const stop = button("", "stop", "Arrêter le partage", () => doUnshare(p, stop), { "data-k": "unshare" });
    kids.push(el("div", { class: "panel-acts" }, stop));
    return el("section", { class: "panel share-panel", "aria-labelledby": "h-share" }, kids);
  }

  // ---- recherche Ctrl+K ----
  const order = ["todo", "live", "off"];
  function palette() {
    if ($("dialog.palette") || !S.token || !S.list) return;
    closeMenus();
    const input = el("input", { type: "search", class: "pal-input", placeholder: "Projet, branche ou état…", "aria-label": "Rechercher une preview",
      role: "combobox", "aria-expanded": "true", "aria-controls": "pal-list", "aria-autocomplete": "list", autocomplete: "off", spellcheck: "false" });
    const list = el("ul", { id: "pal-list", class: "pal-list", role: "listbox", "aria-label": "Résultats" });
    const d = el("dialog", { class: "dialog palette", "aria-label": "Rechercher une preview" }, input, list,
      el("p", { class: "pal-hint" }, el("kbd", { text: "↑" }), el("kbd", { text: "↓" }), " pour choisir, ",
        el("kbd", { text: "Entrée" }), " pour ouvrir, ", el("kbd", { text: "Échap" }), " pour fermer"));
    let sel = 0, results = [];
    const draw = () => {
      const q = input.value.trim();
      results = S.list.filter((p) => matches(p.project + " " + p.branch + " " + stateText(p), q))
        .sort((a, b) => order.indexOf(group(a)) - order.indexOf(group(b))).slice(0, 12);
      list.replaceChildren();
      if (!results.length) list.append(el("li", { class: "pal-empty", text: q ? "Aucune preview ne correspond à « " + q + " »." : "Aucune preview." }));
      results.forEach((p, i) => list.append(el("li", { id: "pal-" + i, role: "option", "aria-selected": String(i === sel), class: "pal-item", onclick: () => choose(i) },
        el("span", { class: "pal-main" }, el("span", { class: "pal-branch" }, highlight(p.branch, q)), el("span", { class: "pal-project" }, highlight(p.project, q))),
        status(p))));
      if (results.length) { input.setAttribute("aria-activedescendant", "pal-" + sel); $("#pal-" + sel, list).scrollIntoView({ block: "nearest" }); }
      else input.removeAttribute("aria-activedescendant");
    };
    const choose = (i) => { const p = results[i]; if (!p) return; d.close(); go(p.id); };
    input.addEventListener("input", () => { sel = 0; draw(); });
    input.addEventListener("keydown", (e) => {
      if (e.key === "ArrowDown") { e.preventDefault(); sel = Math.min(sel + 1, results.length - 1); draw(); }
      else if (e.key === "ArrowUp") { e.preventDefault(); sel = Math.max(sel - 1, 0); draw(); }
      else if (e.key === "Enter") { e.preventDefault(); choose(sel); }
    });
    d.addEventListener("click", (e) => { if (e.target === d) d.close(); });
    d.addEventListener("close", () => { d.remove(); render(); });
    document.body.append(d);
    draw();
    d.showModal();
    input.focus();
  }
  document.addEventListener("keydown", (e) => {
    // Dans le shell, Ctrl+K reste au terminal (effacer la fin de la ligne).
    if (e.target && e.target.closest && e.target.closest("#shell")) return;
    if ((e.ctrlKey || e.metaKey) && !e.altKey && e.key.toLowerCase() === "k") { e.preventDefault(); palette(); }
  });

  // ---- navigation ----
  const go = (id) => { location.hash = id ? "#/p/" + encodeURIComponent(id) : ""; };
  window.addEventListener("hashchange", () => {
    if (location.hash === "#journal" || location.hash === "#main") return;
    route();
    window.scrollTo(0, 0);
    const h = $("main h1");
    if (h) h.focus({ preventScroll: true });
  });
  function route() {
    const m = location.hash.match(/^#\/p\/([a-z0-9-]+)$/);
    const id = m ? m[1] : null;
    if (id !== S.current) { stopLogs(); S.current = id; }
    const page = location.hash === "#/sessions" ? "sessions" : location.hash === "#/acces" ? "access" : null;
    if (page !== S.page) {
      S.page = page; S.sessions = null; S.access = null;
      if (page === "sessions" && S.token) loadSessions();
      if (page === "access" && S.token) loadAccess();
    }
    render(true);
  }

  // ---- actions ----
  const enc = (p) => "/api/previews/" + encodeURIComponent(p.id);
  async function run(btn, working, job) {
    if (btn) return busy(btn, working, job);
    toast(working);
    try { return await job(); } catch (e) { if (e.code !== 401) toast(e.message, true); return null; }
  }
  function doReload(p, btn) {
    const word = p.type === "artifact" ? "Compilation" : p.state === "stopped" ? "Démarrage" : "Relance";
    return run(btn, word + "…", async () => {
      await api("POST", enc(p) + "/reload");
      toast(word + " demandée : suis le journal");
      setTimeout(refresh, 500);
    });
  }
  function doStop(p) {
    return run(null, "Arrêt…", async () => {
      await api("POST", enc(p) + "/stop");
      toast("Preview arrêtée. Son adresse reste réservée.");
      refresh();
    });
  }
  function doCheck(p, btn) {
    return run(btn, "Vérification…", async () => {
      const v = await api("POST", enc(p) + "/check");
      const n = v.last_check ? v.last_check.errors : 0;
      toast(n ? plural(n, "erreur") + " dans la page" : "Vérifiée : aucune erreur");
      refresh();
    });
  }
  function doDownload(p, b, f, btn) {
    return busy(btn, "Préparation…", async () => {
      const t = await api("POST", enc(p) + "/builds/" + encodeURIComponent(b.id) + "/" + encodeURIComponent(f.name));
      toast("Téléchargement de " + f.name);
      location.href = t.url; // lien à usage unique, valable 60 s
    });
  }

  // ---- en-tête ----
  function header() {
    const inner = el("div", { class: "top-in" },
      el("a", { class: "brand", href: "#", "data-k": "brand" }, el("span", { class: "brand-mark", "aria-hidden": "true" }), "preview"));
    if (S.token) {
      inner.append(
        el("button", { type: "button", class: "btn search-btn", "aria-label": "Rechercher une preview (Ctrl+K)", "aria-keyshortcuts": "Control+K", onclick: palette, "data-k": "search" },
          icon("search", 18), el("span", { class: "label", text: "Rechercher" }), el("kbd", { text: "Ctrl K" })),
        menu("Menu", [
          { icon: "sun", label: "Thème clair", run: () => { theme("light"); toast("Thème clair"); } },
          { icon: "moon", label: "Thème sombre", run: () => { theme("dark"); toast("Thème sombre"); } },
          { icon: "auto", label: "Thème du système", run: () => { theme("auto"); toast("Thème du système"); } },
          "-",
          { icon: "devices", label: "Sessions ouvertes", run: () => { location.hash = "#/sessions"; } },
          { icon: "key", label: "Accès WireGuard", run: () => { location.hash = "#/acces"; } },
          { icon: "logout", label: "Se déconnecter", run: () => logout("Déconnecté.") },
        ], "menu-top"));
    }
    $("#top").replaceChildren(inner);
  }

  // ---- accueil ----
  function primaryAction(p) {
    const k = "act-" + p.id;
    const toDetail = (label, strong) => el("a", { class: "btn" + (strong ? " btn-primary" : ""), href: "#/p/" + p.id, "data-k": k },
      el("span", { class: "label", text: label }));
    if (p.state === "failed") return toDetail("Voir l'erreur", true);
    if (checkErrors(p) > 0) return toDetail("Voir les erreurs", true);
    if (p.state === "running" && p.url) return el("a", { class: "btn", href: p.url, target: "_blank", rel: "noopener noreferrer", "data-k": k },
      icon("open", 18), el("span", { class: "label", text: "Ouvrir" }));
    if (p.state === "stopped") { const b = button("", "play", "Démarrer", () => doReload(p, b), { "data-k": k }); return b; }
    if (p.type === "artifact" && p.state === "built") {
      const b = okBuild(p);
      if (b && b.files && b.files.length === 1) { const btn = button("", "download", "Télécharger", () => doDownload(p, b, b.files[0], btn), { "data-k": k }); return btn; }
      return toDetail("Télécharger…");
    }
    return toDetail("Suivre");
  }
  function thumb(p) {
    if (p.type === "artifact") return el("div", { class: "thumb" }, icon("file", 22));
    const s = shotFor(p, "ordinateur");
    if (s && p.state === "running") return el("div", { class: "thumb" }, shotImg(p, s, ""));
    return el("div", { class: "thumb" }, el("span", { text: p.state === "running" ? "Pas encore vérifiée" : p.state === "failed" ? "Pas de capture" : "—" }));
  }
  function row(p) {
    return el("li", { class: "row" },
      thumb(p),
      el("div", { class: "row-body" },
        el("a", { class: "row-title", href: "#/p/" + p.id, title: p.branch, "data-k": "row-" + p.id },
          el("span", { class: "project", text: p.project }), el("span", { class: "branch", text: p.branch })),
        el("div", { class: "meta" }, status(p), el("span", { text: ago(p.last_activity) }),
          shareOf(p) ? el("span", { class: "badge" }, icon("share", 14), "Partagée") : null)),
      el("div", { class: "row-act" }, primaryAction(p)));
  }
  function groups(list) {
    const g = { todo: [], live: [], off: [] };
    list.forEach((p) => g[group(p)].push(p));
    Object.values(g).forEach((x) => x.sort((a, b) => new Date(b.last_activity) - new Date(a.last_activity)));
    return g;
  }
  function sections(list) {
    const g = groups(list);
    const sec = (key, title, items, collapsible) => {
      if (!items.length) return null;
      const ul = el("ul", { class: "rows" }, items.map(row));
      const h = [el("span", { text: title }), el("span", { class: "count", text: String(items.length) })];
      if (collapsible) {
        const d = el("details", {}, el("summary", { "data-k": "fold-" + key }, h), ul);
        d.open = S.openOff;
        d.addEventListener("toggle", () => { S.openOff = d.open; });
        return el("section", { class: "group group-" + key, "aria-label": title }, d);
      }
      return el("section", { class: "group group-" + key, "aria-label": title }, el("h2", {}, h), ul);
    };
    return [sec("todo", "À traiter", g.todo), sec("live", "En cours", g.live), sec("off", "Arrêtées", g.off, g.off.length > 3)];
  }
  function home() {
    const list = S.list;
    const h1 = el("h1", { text: "Previews", tabindex: "-1", "data-k": "title" });
    if (!list.length) return [el("div", { class: "page-head" }, h1),
      el("div", { class: "empty" }, el("h2", { text: "Aucune preview pour l'instant" }),
        el("p", { text: "Une preview apparaît ici dès qu'un agent ou toi la lancez dans un worktree. Elle garde la même adresse d'un redémarrage à l'autre." }),
        el("div", { class: "cmd" }, el("code", { text: "preview up" }), copyButton("preview up", "Copier")))];
    const todo = groups(list).todo.length;
    return [el("div", { class: "page-head" }, h1,
      el("p", { text: plural(list.length, "preview") + " · " + (todo ? todo + " à traiter" : "rien à traiter") })), ...sections(list)];
  }
  function loading() {
    const r = () => el("li", { class: "row" }, el("div", { class: "thumb skel" }),
      el("div", { class: "row-body" }, el("div", { class: "skel sk-1" }), el("div", { class: "skel sk-2" }), el("div", { class: "skel sk-3" })), el("div", {}));
    return [el("div", { class: "page-head" }, el("h1", { text: "Previews", tabindex: "-1" }), el("p", { role: "status", text: "Chargement des previews…" })),
      el("section", { class: "group" }, el("ul", { class: "rows", "aria-hidden": "true" }, r(), r(), r(), r()))];
  }
  function loadFailed() {
    const msg = S.loadError;
    const b = button("btn-primary", "reload", "Réessayer", () => busy(b, "Nouvel essai…", refresh), { "data-k": "retry" });
    return [el("div", { class: "page-head" }, el("h1", { text: "Previews", tabindex: "-1" })),
      el("div", { class: "notice notice-bad", role: "alert" }, icon("alert", 22),
        el("h2", { text: "Impossible de charger les previews" }),
        el("p", { text: "Le daemon a répondu « " + msg + " ». Les previews continuent de tourner ; seule la liste n'a pas pu être lue." }),
        el("div", { class: "acts" }, b, copyButton(msg + " (GET /api/previews)", "Copier l'erreur"))),
      ...(S.list && S.list.length ? [el("p", { class: "p-note", text: "Dernière liste connue :" }), ...sections(S.list)] : [])];
  }
  // ---- sessions ouvertes ----
  async function loadSessions() {
    try { S.sessions = await api("GET", "/api/sessions"); render(); }
    catch (e) { if (e.code !== 401) { S.sessions = { error: e.message }; render(); } }
  }
  function sessionsPage() {
    const head = [el("a", { class: "back", href: "#", "data-k": "back" }, icon("back", 18), "Previews"),
      el("div", { class: "page-head" }, el("h1", { text: "Sessions ouvertes", tabindex: "-1", "data-k": "title" }),
        el("p", { text: "Chaque session ne vaut que depuis l'adresse WireGuard de l'appareil qui l'a ouverte, 30 jours au plus." }))];
    const list = S.sessions;
    if (!list) return [...head, el("p", { class: "muted", role: "status", text: "Chargement…" })];
    if (list.error) return [...head, el("div", { class: "notice notice-bad", role: "alert" }, icon("alert", 22), el("p", { text: list.error }))];
    const others = list.filter((x) => !x.current);
    const note = S.token !== COOKIE ? el("p", { class: "p-note", text: "Cet onglet est connecté par jeton, sans session persistante : il n'apparaît pas ici." }) : null;
    const rows = list.map((x) => {
      const b = button(x.current ? "btn-quiet" : "", "logout", x.current ? "Se déconnecter" : "Déconnecter", () => x.current ? logout("Déconnecté.")
        : busy(b, "Déconnexion…", async () => { await api("POST", "/api/sessions/" + encodeURIComponent(x.id) + "/revoke"); toast("Session déconnectée"); loadSessions(); }),
      { "data-k": "rv-" + x.id, "aria-label": (x.current ? "Se déconnecter" : "Déconnecter " + x.agent + " (" + x.ip + ")") });
      return el("li", { class: "sess" + (x.current ? " sess-current" : "") },
        el("div", { class: "sess-body" },
          el("div", { class: "sess-title" }, el("strong", { text: x.agent }), x.current ? el("span", { class: "badge", text: "Cette session" }) : null),
          el("div", { class: "sess-meta" }, el("span", { text: x.ip }), el("span", { text: "active " + ago(x.last_seen) }),
            el("span", { text: "expire le " + when(x.expires_at) }))),
        b);
    });
    const all = others.length ? button("btn-stop", "logout", others.length > 1 ? "Déconnecter les " + others.length + " autres" : "Déconnecter l'autre session", () =>
      busy(all, "Déconnexion…", async () => { const r = await api("POST", "/api/sessions/revoke-others"); toast(plural(r.closed, "session") + " déconnectée" + (r.closed > 1 ? "s" : "")); loadSessions(); }),
    { "data-k": "rv-others" }) : null;
    return [...head, note,
      list.length ? el("ul", { class: "sessions" }, rows) : el("p", { class: "muted", text: "Aucune session persistante ouverte." }),
      all ? el("div", { class: "acts" }, all) : null].filter(Boolean);
  }

  // ---- accès WireGuard ----
  // Chaque changement passe par le service root preview-access, qui vérifie
  // lui-même le mot de passe : il est demandé à chaque fois, jamais gardé.
  // Le fichier d'un nouvel accès (clé privée comprise) ne vit que dans sa
  // boîte de dialogue : ni stockage, ni journal, et il ne s'affiche qu'une fois.
  async function loadAccess() {
    try { S.access = await api("GET", "/api/access"); render(); }
    catch (e) { if (e.code !== 401) { S.access = { available: false, error: e.message }; render(); } }
    try { S.students = await api("GET", "/api/students"); render(); }
    catch (e) { if (e.code !== 401) { S.students = null; } }
  }
  // Previews d'étudiants : envoyées par git push depuis un accès, lancées en conteneur.
  const stTone = { running: "ok", failed: "bad", stopped: "off", queued: "busy", building: "busy", starting: "busy" };
  const stWord = { running: "En ligne", failed: "En échec", stopped: "Arrêtée", queued: "En attente", building: "Construction", starting: "Démarrage" };
  async function studentAct(x, action) {
    if (action === "delete" && !confirm("Supprimer la preview " + x.label + " de " + x.owner + " ? Son dépôt reste.")) return;
    try { await api("POST", "/api/students/" + encodeURIComponent(x.label) + "/" + action); toast(action === "stop" ? x.label + " arrêtée" : x.label + " supprimée"); }
    catch (e) { if (e.code !== 401) toast(e.message, true); }
    loadAccess();
  }
  function studentsSection() {
    const st = S.students;
    if (!st) return null;
    const rows = (st.apps || []).map((x) => el("li", { class: "sess acc" },
      el("div", { class: "sess-body" },
        el("div", { class: "sess-title" }, el("strong", { text: x.project + " · " + x.branch }),
          el("span", { class: "badge badge-guest", text: x.owner }),
          el("span", { class: "status tone-" + (stTone[x.state] || "off") }, el("i", { class: "dot", "aria-hidden": "true" }), stWord[x.state] || x.state)),
        el("div", { class: "sess-meta" }, el("span", { text: "commit " + x.commit }),
          x.state === "running" ? el("a", { class: "tap-link", href: x.url, target: "_blank", rel: "noopener", text: short(x.url) }) : el("span", { text: short(x.url) }),
          el("span", { text: "activité " + ago(x.last_activity) })),
        x.last_error ? el("div", { class: "sess-meta", text: x.last_error }) : null),
      menu("Actions pour " + x.label, [
        x.state === "running" || stTone[x.state] === "busy" ? { icon: "stop", label: "Arrêter", run: () => studentAct(x, "stop") } : null,
        { icon: "x", label: "Supprimer", danger: true, run: () => studentAct(x, "delete") }].filter(Boolean), "st-menu-" + x.label)));
    return el("section", { class: "group st-group", "aria-labelledby": "st-title" },
      el("h2", { id: "st-title" }, "Previews des étudiants", el("span", { class: "count", text: String(rows.length) })),
      rows.length ? el("ul", { class: "sessions" }, rows) : el("p", { class: "muted small", text: "Aucune pour l'instant." }),
      el("p", { class: "p-note small" }, "Un invité envoie son projet par git push et ne voit que ses previews. Elles tournent en conteneur, sans accès au VPS ni au réseau WireGuard."),
      el("p", { class: "p-note small" }, "Page des invités : ",
        el("a", { class: "tap-link", href: st.portal, target: "_blank", rel: "noopener", text: short(st.portal) })));
  }
  const roleText = (r) => r === "admin" ? "Administrateur" : "Invité";
  const accessTone = { "actif": "ok", "désactivé": "off", "expiré": "bad" };
  function accessMeta(a) {
    return [a.ip,
      a.last_handshake ? "dernière connexion " + ago(a.last_handshake) : "jamais connecté",
      a.expires ? (a.status === "expiré" ? "expiré le " : "expire le ") + when(a.expires) : "sans expiration"];
  }
  // accessForm : boîte de dialogue d'un changement, avec le mot de passe en dernier.
  function accessForm(o) {
    if ($("dialog[open]")) return;
    closeMenus();
    const pw = el("input", { id: "ac-pw", type: "password", autocomplete: "current-password", required: true, "aria-describedby": "ac-pw-help ac-err" });
    const err = el("p", { id: "ac-err", class: "form-error small", role: "alert", hidden: true });
    const submit = el("button", { type: "submit", class: "btn " + (o.danger ? "btn-danger" : "btn-primary") }, el("span", { class: "label", text: o.submit }));
    let d;
    const fail = (m, focus) => { err.hidden = false; err.textContent = m; (focus || pw).focus(); };
    const form = el("form", { class: "access-form", novalidate: true, onsubmit: async (e) => {
      e.preventDefault();
      const body = o.collect ? o.collect() : {};
      if (typeof body === "string") return fail(body, o.focus && o.focus());
      if (!pw.value) return fail("Saisis ton mot de passe : chaque changement d'accès le demande.");
      err.hidden = true;
      body.password = pw.value;
      let failed = null;
      const r = await busy(submit, o.working, async () => {
        try { return await api("POST", o.path, body); }
        catch (x) { if (x.code === 401) throw x; failed = x.message; return null; }
      });
      pw.value = "";
      if (!r) { fail(failed ? failed.charAt(0).toUpperCase() + failed.slice(1) + "." : "Échec."); return; }
      if (S.access) { S.access.peers = r.peers || S.access.peers; S.access.firewall = r.firewall || S.access.firewall; }
      d.close();
      if (o.done) o.done(r);
    } },
      el("h2", { id: "dlg-title", text: o.title }),
      o.intro ? el("p", { class: "muted", text: o.intro }) : null,
      ...(o.fields || []),
      el("div", { class: "field" }, el("label", { for: "ac-pw", text: "Ton mot de passe" }), pw,
        el("p", { id: "ac-pw-help", class: "small muted", text: "Vérifié par le service d'accès du VPS, pas par l'interface." })),
      err,
      el("div", { class: "dialog-actions" }, el("button", { type: "button", class: "btn btn-quiet", onclick: () => d.close() }, "Annuler"), submit));
    d = el("dialog", { class: "dialog dialog-access", "aria-labelledby": "dlg-title" }, form);
    d.addEventListener("close", () => { d.remove(); render(true); });
    document.body.append(d);
    d.showModal();
    const first = o.focus ? o.focus() : pw;
    (first || pw).focus();
  }
  function createAccess() {
    const fw = S.access.firewall || {};
    const guestsOk = fw.state !== "inactif";
    const name = el("input", { id: "ac-name", type: "text", autocomplete: "off", spellcheck: "false", autocapitalize: "none",
      maxlength: "32", pattern: "[a-z0-9][a-z0-9-]*", "aria-describedby": "ac-name-help", placeholder: "tablette, marie-tel…" });
    const seg = (nm, items, val) => el("div", { class: "seg" }, items.map(([v, t, off]) => el("label", { class: "seg-item" },
      el("input", { type: "radio", name: nm, value: v, checked: v === val, disabled: !!off }), el("span", { text: t }))));
    const roles = seg("ac-role", [["admin", "Administrateur"], ["invite", "Invité", !guestsOk]], "admin");
    const exp = seg("ac-exp", [["1", "1 jour"], ["7", "7 jours"], ["30", "30 jours"], ["0", "Jamais"]], "0");
    const roleHelp = el("p", { class: "small muted", text: guestsOk ? "Un invité (un étudiant) ne voit que les previews qu'il lance : ni celles des autres, ni l'interface d'administration, ni SSH."
      : "Invité indisponible : active d'abord le pare-feu de wg0, sans lequel un invité joindrait SSH et tous les ports." });
    roles.addEventListener("change", () => {
      const guest = $("input[name=ac-role]:checked", roles).value === "invite";
      $("input[name=ac-exp][value='" + (guest ? "7" : "0") + "']", exp).checked = true;
    });
    accessForm({ title: "Nouvel accès", submit: "Créer l'accès", working: "Création…", path: "/api/access",
      intro: "Une paire de clés est créée sur le VPS. Le fichier de l'appareil s'affiche une seule fois ; sa clé privée n'est gardée nulle part.",
      fields: [
        el("div", { class: "field" }, el("label", { for: "ac-name", text: "Nom de l'appareil" }), name,
          el("p", { id: "ac-name-help", class: "small muted", text: "Minuscules, chiffres et tirets, 32 caractères au plus." })),
        el("fieldset", { class: "field" }, el("legend", { text: "Rôle" }), roles, roleHelp),
        el("fieldset", { class: "field" }, el("legend", { text: "Expiration" }), exp)],
      focus: () => name,
      collect: () => {
        const n = name.value.trim();
        if (!/^[a-z0-9][a-z0-9-]{0,31}$/.test(n)) return "Nom invalide : minuscules, chiffres et tirets, sans tiret au début.";
        const role = $("input[name=ac-role]:checked", roles).value;
        return { name: n, role, expires_days: Number($("input[name=ac-exp]:checked", exp).value) };
      },
      done: (r) => { toast("Accès " + r.peer.name + " créé"); confDialog(r.peer, r.conf); } });
  }
  // Le fichier client : QR code pour un téléphone, téléchargement pour un
  // ordinateur. Rien ne le garde après la fermeture.
  function confDialog(peer, conf) {
    let url = URL.createObjectURL(new Blob([conf], { type: "text/plain" }));
    const file = peer.name + ".conf";
    const d = el("dialog", { class: "dialog dialog-conf", "aria-labelledby": "dlg-title" },
      el("h2", { id: "dlg-title", text: "Accès « " + peer.name + " » prêt" }),
      el("p", { class: "conf-warn" }, icon("alert", 18), el("span", { text: "Il ne s'affichera plus : ce fichier contient la clé privée de l'appareil. Importe-le maintenant, sur cet appareil seulement." })),
      el("div", { class: "conf-body" },
        window.QR ? el("div", { class: "conf-qr" }, QR.svg(conf, "QR code du fichier WireGuard de " + peer.name)) : null,
        el("div", { class: "conf-how" },
          el("p", {}, el("strong", { text: "Téléphone" }), " : application WireGuard, ", el("em", { text: "+" }), ", puis ", el("em", { text: "Scanner un QR code" }), "."),
          el("p", {}, el("strong", { text: "Ordinateur" }), " : télécharge le fichier et importe-le dans WireGuard."),
          el("p", { class: "small muted", text: roleText(peer.role) + " · " + peer.ip + (peer.expires ? " · expire le " + when(peer.expires) : "") }),
          el("div", { class: "btn-row" },
            el("a", { class: "btn", href: url, download: file, "data-k": "conf-dl" }, icon("download", 18), el("span", { class: "label", text: "Télécharger " + file }))))),
      el("div", { class: "dialog-actions" }, el("button", { type: "button", class: "btn btn-primary", onclick: () => d.close() }, "C'est importé, fermer")));
    d.addEventListener("cancel", (e) => e.preventDefault()); // Échap ne ferme pas par accident
    d.addEventListener("close", () => { URL.revokeObjectURL(url); url = null; conf = null; d.remove(); render(true); });
    document.body.append(d);
    d.showModal();
  }
  function accessActions(a) {
    const items = [
      { icon: "file", label: "Renommer", run: () => {
        const name = el("input", { id: "ac-name", type: "text", value: a.name, autocomplete: "off", spellcheck: "false", autocapitalize: "none", maxlength: "32" });
        accessForm({ title: "Renommer " + a.name, submit: "Renommer", working: "Renommage…", path: "/api/access/" + a.id + "/rename",
          fields: [el("div", { class: "field" }, el("label", { for: "ac-name", text: "Nouveau nom" }), name)], focus: () => name,
          collect: () => /^[a-z0-9][a-z0-9-]{0,31}$/.test(name.value.trim()) ? { name: name.value.trim() } : "Nom invalide : minuscules, chiffres et tirets.",
          done: () => toast("Accès renommé") });
      } },
    ];
    if (!a.current) {
      if (a.status === "désactivé") items.push({ icon: "play", label: "Réactiver", run: () => accessForm({ title: "Réactiver " + a.name, submit: "Réactiver",
        working: "Réactivation…", path: "/api/access/" + a.id + "/enable", intro: "L'appareil pourra se reconnecter avec son fichier actuel.", done: () => toast(a.name + " réactivé") }) });
      else if (a.status === "actif") items.push({ icon: "stop", label: "Désactiver", run: () => accessForm({ title: "Désactiver " + a.name, submit: "Désactiver",
        working: "Désactivation…", path: "/api/access/" + a.id + "/disable", danger: true,
        intro: "L'appareil est coupé tout de suite, sessions de l'interface comprises. Son fichier reste valable : tu pourras le réactiver.", done: () => toast(a.name + " désactivé : coupé") }) });
      items.push("-", { icon: "x", label: "Révoquer", danger: true, run: () => accessForm({ title: "Révoquer " + a.name + " ?", submit: "Révoquer",
        working: "Révocation…", path: "/api/access/" + a.id + "/revoke", danger: true,
        intro: "L'appareil est coupé tout de suite et sa clé est effacée du VPS : son fichier ne marchera plus. Pour le reconnecter, il faudra un nouvel accès.",
        done: () => toast(a.name + " révoqué : coupé") }) });
    }
    return menu("Actions pour " + a.name, items, "ac-menu-" + a.id);
  }
  function firewallBox(fw) {
    if (!fw || fw.state === "actif") return el("p", { class: "fw-ok" }, icon("shield", 18),
      el("span", { text: "Pare-feu de wg0 actif : un invité ne joint que le port 80, et seulement ses previews. SSH et les autres ports lui sont fermés." }));
    const pending = fw.state === "en attente";
    const btn = button("btn-primary", "shield", pending ? "Confirmer le pare-feu" : "Activer à l'essai", () => accessForm(pending
      ? { title: "Confirmer le pare-feu", submit: "Confirmer", working: "Confirmation…", path: "/api/access/firewall/confirm",
        intro: "Tu vois cette page par WireGuard : ton accès marche avec le pare-feu. Une fois confirmé, il reste en place, redémarrages compris.",
        done: () => toast("Pare-feu confirmé") }
      : { title: "Activer le pare-feu de wg0", submit: "Activer à l'essai", working: "Activation…", path: "/api/access/firewall/arm",
        intro: "Il ne touche qu'au trafic qui arrive par WireGuard : SSH par l'adresse publique reste ouvert. Sans confirmation dans les 3 minutes, il est retiré tout seul.",
        done: () => toast("Pare-feu à l'essai : confirme-le") }), { "data-k": "fw" });
    return el("div", { class: "notice " + (pending ? "notice-warn" : "notice-bad"), role: pending ? "status" : null },
      icon(pending ? "shield" : "alert", 22),
      el("h2", { text: pending ? "Pare-feu à l'essai" : "Pare-feu de wg0 inactif" }),
      el("p", { text: pending ? "Retour arrière automatique " + (fw.rollback_at ? "à " + new Date(fw.rollback_at).toLocaleTimeString("fr-FR", { hour: "2-digit", minute: "2-digit" }) + " " : "")
        + "si tu ne confirmes pas. Si tu lis ceci, ton accès passe : confirme."
        : "Sans lui, un invité joindrait SSH et tous les ports du VPS : la création d'invités est bloquée. Les administrateurs ne sont pas concernés." }),
      el("div", { class: "acts" }, btn));
  }
  function accessPage() {
    const head = [el("a", { class: "back", href: "#", "data-k": "back" }, icon("back", 18), "Previews"),
      el("div", { class: "page-head" }, el("h1", { text: "Accès WireGuard", tabindex: "-1", "data-k": "title" }),
        el("p", { text: "Les appareils qui joignent le VPS. Chaque changement demande ton mot de passe." }))];
    const a = S.access;
    if (!a) return [...head, el("p", { class: "muted", role: "status", text: "Chargement…" })];
    if (!a.available) return [...head, el("div", { class: "notice notice-bad", role: "alert" }, icon("alert", 22),
      el("h2", { text: "Service d'accès injoignable" }),
      el("p", { text: (a.error || "").replace(/`/g, "") }),
      el("div", { class: "acts" }, copyButton("sudo deploy/install.sh access", "Copier la commande")))];
    const add = button("btn-primary", "plus", "Nouvel accès", createAccess, { "data-k": "ac-new" });
    const rows = (a.peers || []).map((x) => el("li", { class: "sess acc" + (x.current ? " sess-current" : "") },
      el("div", { class: "sess-body" },
        el("div", { class: "sess-title" }, el("strong", { text: x.name }),
          el("span", { class: "badge" + (x.role === "admin" ? "" : " badge-guest"), text: roleText(x.role) }),
          x.current ? el("span", { class: "badge", text: "Cet appareil" }) : null,
          el("span", { class: "status tone-" + (accessTone[x.status] || "off") }, el("i", { class: "dot", "aria-hidden": "true" }), x.status.charAt(0).toUpperCase() + x.status.slice(1))),
        el("div", { class: "sess-meta" }, accessMeta(x).map((t) => el("span", { text: t })))),
      accessActions(x)));
    return [...head, firewallBox(a.firewall), el("div", { class: "acts acc-acts" }, add),
      rows.length ? el("ul", { class: "sessions" }, rows) : el("p", { class: "muted", text: "Aucun accès." }),
      el("p", { class: "p-note small", text: "Administrateurs : .2 à .127, tout le VPS. Invités : .128 à .254, le port 80 seulement, et leurs propres previews. Le rôle se lit dans l'adresse WireGuard, que l'appareil ne peut pas choisir." }),
      studentsSection()];
  }

  function offline() {
    const b = button("btn-primary", "reload", "Réessayer maintenant", () => busy(b, "Connexion…", refresh), { "data-k": "retry" });
    return [el("div", { class: "offline", role: "alert" }, icon("off", 40),
      el("h1", { text: "Le daemon ne répond plus", tabindex: "-1" }),
      el("p", { text: "L'interface n'arrive plus à joindre preview. Les previews déjà lancées ne s'arrêtent pas pour autant." }),
      el("p", {}, "Nouvel essai automatique toutes les 5 s. Si ça dure, sur le VPS : ", el("code", { text: "systemctl --user status preview" })),
      el("div", { class: "acts" }, b, copyButton("systemctl --user status preview", "Copier la commande")))];
  }
  function login(message) {
    const pw = el("input", { id: "pw", type: "password", autocomplete: "current-password", "aria-describedby": "login-error" });
    const err = el("p", { id: "login-error", class: "small form-error", role: "alert", hidden: !message, text: message || "" });
    const btn = el("button", { type: "submit", class: "btn btn-primary" }, el("span", { class: "label", text: "Se connecter" }));
    const form = el("form", { class: "login", onsubmit: async (e) => {
      e.preventDefault();
      if (!pw.value) { err.hidden = false; err.textContent = "Saisis le mot de passe."; pw.focus(); return; }
      err.hidden = true;
      let failed = null;
      const r = await busy(btn, "Connexion…", async () => {
        try { return await api("POST", "/api/login", { password: pw.value }); }
        catch (x) { failed = x.code === 0 ? "Le daemon ne répond pas." : x.message; return null; }
      });
      if (!r) { err.hidden = false; err.textContent = failed || "Connexion impossible."; pw.select(); return; }
      S.token = r.token || COOKIE;
      if (r.notice) toast(r.notice);
      S.list = null; S.loadError = null; S.offline = false; S.loginMessage = null;
      route();
      const h = $("main h1"); if (h) h.focus();
      refresh();
      schedule();
    } }, el("h1", { text: "Connexion" }), el("p", { text: "Interface de preview sur ce VPS." }),
      el("div", { class: "field" }, el("label", { for: "pw", text: "Mot de passe" }), pw), err, btn,
      el("p", { class: "foot muted", text: "Tu restes connecté 30 jours sur cet appareil, tant qu'il garde la même adresse WireGuard. Les sessions ouvertes se gèrent depuis le menu." }));
    setTimeout(() => pw.focus(), 0);
    return [form];
  }

  // ---- journal ----
  function stopLogs() {
    if (S.log) { S.log.ctrl.abort(); clearTimeout(S.log.retry); }
    S.log = null;
  }
  const lineClass = (t) => /^\[preview\]|^===/.test(t) ? (/échec|erreur|error/i.test(t) ? "l l-bad" : "l l-meta")
    : /error|échec|exception|panic|fatal|ELIFECYCLE|ERR!|^\s+at /i.test(t) ? "l l-bad" : "l";
  const busyState = (p) => ["failed", "starting", "setup", "building"].includes(p.state);
  function logState(p) {
    if (S.log && S.log.id === p.id) return S.log;
    stopLogs();
    const L = S.log = { id: p.id, lines: [], paused: false, pending: 0, ctrl: new AbortController(), view: null, retry: null, tick: null };
    const add = (lines) => {
      L.lines.push(...lines);
      let cut = 0;
      if (L.lines.length > 5000) { cut = L.lines.length - 5000; L.lines.splice(0, cut); }
      if (L.view) L.view.append(lines, cut);
      // L'encadré d'erreur dépend du journal : on le met à jour, sans s'emballer.
      const cur = S.list && S.list.find((x) => x.id === L.id);
      if (cur && busyState(cur) && !L.tick) L.tick = setTimeout(() => { L.tick = null; render(); }, 300);
    };
    const follow = async () => {
      try {
        const r = await fetch(enc(p) + "/logs?follow=1", { headers: authHeaders(), signal: L.ctrl.signal, cache: "no-store" });
        if (!r.ok) throw new Error(String(r.status));
        const reader = r.body.getReader(), dec = new TextDecoder();
        let buf = "";
        for (;;) {
          const { done, value } = await reader.read();
          if (done) break;
          buf += dec.decode(value, { stream: true });
          const parts = buf.split("\n");
          buf = parts.pop();
          if (parts.length) add(parts);
        }
      } catch (e) { if (L.ctrl.signal.aborted) return; }
      // Flux coupé (daemon relancé, réseau) : on reprend depuis la fin du fichier.
      if (!L.ctrl.signal.aborted) L.retry = setTimeout(() => { L.lines = []; if (L.view) L.view.reset(); follow(); }, 3000);
    };
    follow();
    return L;
  }
  function logView(p) {
    const L = logState(p);
    if (L.view) return L.view.node;
    const box = el("div", { class: "log", role: "log", "aria-label": "Journal", tabindex: "0" });
    const count = el("span", { class: "log-count", "aria-live": "polite" });
    const search = el("input", { type: "search", class: "log-search", placeholder: "Rechercher dans le journal", "aria-label": "Rechercher dans le journal", "data-k": "log-search" });
    const pauseLab = el("span", { class: "label", text: "Pause" });
    const pause = el("button", { type: "button", class: "btn btn-quiet", "aria-pressed": "false", "data-k": "log-pause" }, icon("pause", 18), pauseLab);
    const resume = el("button", { type: "button", class: "log-new", hidden: true });
    let hits = [], hit = -1;
    const q = () => search.value.trim();
    const lineEl = (t) => el("div", { class: lineClass(t) }, highlight(t || " ", q()));
    const counter = () => { count.textContent = q() ? (hits.length ? plural(hits.length, "ligne") : "aucune ligne") : plural(L.lines.length, "ligne"); };
    const findHits = () => { hits = q() ? $$(".l", box).filter((x) => x.querySelector("mark")) : []; hit = -1; counter(); };
    const atBottom = () => box.scrollHeight - box.scrollTop - box.clientHeight < 40;
    const draw = () => {
      box.replaceChildren(...L.lines.map(lineEl));
      findHits();
      if (!L.paused && !q()) box.scrollTop = box.scrollHeight;
    };
    const jump = (dir) => {
      if (!hits.length) return;
      hit = (hit + dir + hits.length) % hits.length;
      hits.forEach((h) => h.classList.remove("l-current"));
      hits[hit].classList.add("l-current");
      hits[hit].scrollIntoView({ block: "center" });
      count.textContent = (hit + 1) + " sur " + hits.length;
    };
    const setPaused = (v) => {
      L.paused = v;
      pause.setAttribute("aria-pressed", String(v));
      pause.replaceChildren(icon(v ? "play" : "pause", 18), pauseLab);
      pauseLab.textContent = v ? "Reprendre" : "Pause";
      if (!v) { L.pending = 0; resume.hidden = true; draw(); }
    };
    search.addEventListener("input", draw);
    search.addEventListener("keydown", (e) => { if (e.key === "Enter") { e.preventDefault(); jump(e.shiftKey ? -1 : 1); } });
    pause.addEventListener("click", () => { setPaused(!L.paused); toast(L.paused ? "Journal en pause" : "Journal repris"); });
    resume.addEventListener("click", () => setPaused(false));
    const prev = el("button", { type: "button", class: "btn btn-quiet btn-icon", "aria-label": "Résultat précédent", onclick: () => jump(-1) }, icon("back", 18));
    const next = el("button", { type: "button", class: "btn btn-quiet btn-icon flip", "aria-label": "Résultat suivant", onclick: () => jump(1) }, icon("back", 18));
    const node = el("div", { class: "log-wrap" },
      el("div", { class: "log-tools" }, el("div", { class: "log-find" }, icon("search", 18), search, count, prev, next), pause),
      el("div", { class: "log-frame" }, box, resume));
    L.view = {
      node,
      reset: () => { box.replaceChildren(); hits = []; counter(); },
      append: (lines, cut) => {
        if (L.paused) {
          L.pending += lines.length;
          resume.hidden = false;
          resume.textContent = plural(L.pending, "nouvelle ligne") + " · Reprendre";
          return;
        }
        const stick = atBottom() && !q();
        for (let i = 0; i < cut && box.firstChild; i++) box.firstChild.remove();
        box.append(...lines.map(lineEl));
        if (q()) findHits(); else counter();
        if (stick) box.scrollTop = box.scrollHeight;
      },
    };
    draw();
    return node;
  }

  // L'erreur utile : la dernière ligne d'erreur du journal, et l'endroit du code qu'elle cite.
  function usefulError(p) {
    const lines = S.log && S.log.id === p.id ? S.log.lines : [];
    let idx = -1;
    for (let i = lines.length - 1; i >= 0 && i >= lines.length - 400; i--) {
      const t = lines[i];
      if (/^\[preview\]|^===|^\s+at |ELIFECYCLE|Command failed|exit(ed)? (with )?(status|code)/i.test(t)) continue;
      if (/\b\w*(Error|Exception)\b|error[:[]|\bERR!|panic:|fatal:|Traceback|\bfailed\b|cannot |impossible/i.test(t)) { idx = i; break; }
    }
    if (idx < 0) return { line: p.last_error || "", at: "" };
    const loc = /(?:file:\/\/)?(\/[^\s:()'"]+):(\d+)(?::(\d+))?/;
    const pick = (i) => { const m = lines[i].match(loc); return m && !/node_modules|node:internal/.test(m[1]) ? m[1] + ":" + m[2] + (m[3] ? ":" + m[3] : "") : ""; };
    let at = "";
    for (let i = idx; i < Math.min(lines.length, idx + 8) && !at; i++) at = pick(i);
    for (let i = idx - 1; i >= Math.max(0, idx - 4) && !at; i--) at = pick(i);
    if (at.startsWith(p.path + "/")) at = at.slice(p.path.length + 1);
    return { line: lines[idx].trim(), at };
  }
  function errorText(p, e) {
    const lines = S.log && S.log.id === p.id ? S.log.lines.slice(-30) : [];
    const head = [p.branch + " (" + p.project + ") : " + e.line];
    if (e.at) head.push("dans " + e.at);
    if (p.last_error && p.last_error !== e.line) head.push(p.last_error);
    return head.concat(lines.length ? ["", "Fin du journal :", ...lines] : []).join("\n");
  }

  // ---- détail ----
  function errorBox(p) {
    if (p.state === "failed") {
      const e = usefulError(p);
      return el("section", { class: "err", role: "alert", "aria-labelledby": "err-h" },
        el("div", { class: "err-head" }, icon("alert", 20), el("h2", { id: "err-h", class: "err-title", text: p.type === "artifact" ? "La compilation a échoué" : "La preview s'est arrêtée" })),
        el("p", { class: "err-line", text: e.line || "Aucune ligne d'erreur dans le journal." }),
        el("p", { class: "err-at", text: [e.at ? "dans " + e.at : null, p.last_error && p.last_error !== e.line ? p.last_error : null, ago(p.last_activity)].filter(Boolean).join(" · ") }),
        el("div", { class: "err-acts" }, copyButton(() => errorText(p, usefulError(p)), "Copier l'erreur", "btn"),
          el("a", { class: "btn btn-quiet", href: "#journal", onclick: (ev) => { ev.preventDefault(); $("#journal").scrollIntoView(); $(".log-search").focus({ preventScroll: true }); } },
            el("span", { class: "label", text: "Voir dans le journal" }))));
    }
    const c = p.last_check;
    if (checkErrors(p) > 0) {
      const txt = () => p.branch + " (" + p.project + ") : " + plural(c.errors, "erreur") + "\n" + c.items.map((i) => i.text + " (" + (i.url || i.path) + ", " + i.viewport + ")").join("\n");
      return el("section", { class: "err err-warn", "aria-labelledby": "err-h" },
        el("div", { class: "err-head" }, icon("alert", 20), el("h2", { id: "err-h", class: "err-title", text: "La page s'affiche, avec " + plural(c.errors, "erreur") })),
        el("ul", {}, c.items.map((it) => el("li", {}, el("span", { class: "mono small", text: it.text }), " ",
          el("span", { class: "muted small", text: "(" + (it.url || it.path) + ", " + it.viewport + ")" })))),
        el("div", { class: "err-acts" }, copyButton(txt, "Copier les erreurs", "btn")));
    }
    return null;
  }
  function detailPrimary(p) {
    if (p.state === "failed" || (p.type === "artifact" && p.state === "built")) {
      const b = button("btn-primary", "reload", p.type === "artifact" ? "Recompiler" : "Relancer", () => doReload(p, b), { "data-k": "primary" });
      return b;
    }
    if (p.state === "stopped") { const b = button("btn-primary", "play", "Démarrer", () => doReload(p, b), { "data-k": "primary" }); return b; }
    if (p.state === "running" && p.url) return el("a", { class: "btn btn-primary", href: p.url, target: "_blank", rel: "noopener noreferrer", "data-k": "primary" },
      icon("open", 18), el("span", { class: "label", text: "Ouvrir" }));
    return null; // en cours : rien à faire, le journal avance
  }
  function detail(p) {
    if (!p) return [el("a", { class: "back", href: "#", "data-k": "back" }, icon("back", 18), "Previews"),
      el("div", { class: "notice" }, icon("alert", 22), el("h1", { class: "err-title", tabindex: "-1", text: "Cette preview n'existe plus" }),
        el("p", { text: "Elle a été supprimée, ou son worktree a été nettoyé." }))];
    const running = ["running", "starting", "setup"].includes(p.state);
    const primaryIsReload = p.state === "failed" || p.state === "stopped" || (p.type === "artifact" && p.state === "built");
    const actions = [
      !primaryIsReload ? { icon: "reload", label: p.type === "artifact" ? "Recompiler" : "Relancer", run: () => doReload(p) } : null,
      running && p.type === "web" ? { icon: "stop", label: "Arrêter", run: () => doStop(p) } : null,
      p.type === "web" && p.state === "running" ? { icon: "eye", label: "Vérifier dans le navigateur", run: () => doCheck(p) } : null,
      p.url ? { icon: "copy", label: "Copier l'adresse", run: async () => { const ok = await copy(p.url); toast(ok ? "Adresse copiée" : "Copie impossible", !ok); } } : null,
      p.url ? { icon: "qr", label: "QR code pour le téléphone", run: () => qrDialog(p) } : null,
      { icon: "copy", label: "Copier le chemin du worktree", run: async () => { const ok = await copy(p.path); toast(ok ? "Chemin copié" : "Copie impossible", !ok); } },
      shellUI ? { icon: "terminal", label: "Ouvrir un shell ici", run: () => shellUI.openIn(p.id) } : null,
      "-",
      { icon: "x", label: "Supprimer la preview…", danger: true, run: () => confirmDelete(p) },
    ].filter(Boolean);
    const head = el("div", { class: "d-head" },
      el("div", {},
        el("h1", { tabindex: "-1", text: p.branch, "data-k": "title" }),
        el("div", { class: "d-sub" }, el("span", { text: p.project }), status(p), el("span", { text: ago(p.last_activity) }))),
      el("div", { class: "d-acts" }, detailPrimary(p),
        p.type === "web" && !shareOf(p) ? button("", "share", "Partager", () => shareDialog(p), { "data-k": "share" }) : null,
        menu("Autres actions", actions, "menu-detail")));

    const side = [];
    const sh = shareOf(p);
    if (p.url) {
      side.push(el("section", { class: "panel", "aria-labelledby": "h-url" }, el("h2", { id: "h-url", text: "Adresse" }),
        el("div", { class: "url-row" }, el("a", { href: p.url, target: "_blank", rel: "noopener noreferrer", class: "mono-url small", text: short(p.url) }),
          copyButton(p.url, "Copier l'adresse")),
        window.QR ? el("div", { class: "qr-inline" }, QR.svg(p.url), el("p", { text: "Pour l'ouvrir sur le téléphone, scanne ce code (WireGuard actif)." })) : null));
    }
    if (p.type === "web") {
      const c = p.last_check, d = shotFor(p, "ordinateur"), m = shotFor(p, "mobile");
      const chk = p.state === "running" ? button("", "eye", c ? "Vérifier à nouveau" : "Vérifier maintenant", () => doCheck(p, chk), { "data-k": "check" }) : null;
      side.push(el("section", { class: "panel", "aria-labelledby": "h-shots" },
        el("h2", { id: "h-shots" }, "Captures", el("span", { class: "muted", text: c ? ago(c.at) : "" })),
        c && (d || m) ? el("div", { class: "shots" },
          d ? el("figure", { class: "shot desk" }, el("div", { class: "frame" }, shotImg(p, d, "Capture ordinateur de " + d.path)), el("figcaption", { text: "Ordinateur" })) : el("span"),
          m ? el("figure", { class: "shot mobile" }, el("div", { class: "frame" }, shotImg(p, m, "Capture mobile de " + m.path)), el("figcaption", { text: "Mobile" })) : null)
          : el("p", { class: "p-note", text: p.state === "running" ? "Pas encore de capture." : "Pas de capture : la preview ne tourne pas." }),
        c && !checkErrors(p) && p.state === "running" ? el("p", { class: "p-note", text: c.warnings ? "Aucune erreur, " + plural(c.warnings, "avertissement") + "." : "Aucune erreur console ni réseau." }) : null,
        chk ? el("div", { class: "panel-acts" }, chk) : null));
    }
    side.push(el("section", { class: "panel", "aria-labelledby": "h-info" }, el("h2", { id: "h-info", text: "Détails" }),
      el("dl", { class: "kv" }, ...[["Type", p.type === "web" ? "Web" : "Compilé"],
        p.memory_bytes ? ["Mémoire", human(p.memory_bytes) + (p.memory_max ? " sur " + human(p.memory_max) : "")] : null,
        p.cpu_limit ? ["CPU", Math.round(p.cpu_percent || 0) + " % · " + String(p.cpu_limit).replace(".", ",") + " cœur" + (p.cpu_limit > 1 ? "s" : "") + " max"] : null,
        p.port ? ["Port", String(p.port)] : null,
        ["Worktree", p.path], ["Unité", p.unit]].filter(Boolean).flatMap(([k, v]) => [el("dt", { text: k }), el("dd", { text: v })]))));

    const mainCol = [];
    if (sh) mainCol.push(sharePanel(p, sh));
    if (p.type === "artifact") mainCol.push(buildsPanel(p));
    mainCol.push(el("section", { class: "panel", id: "journal", "aria-labelledby": "h-log" }, el("h2", { id: "h-log", text: "Journal" }), logView(p)));
    return [el("a", { class: "back", href: "#", "data-k": "back" }, icon("back", 18), "Previews"),
      head, errorBox(p), el("div", { class: "d-grid" }, el("div", {}, mainCol), el("div", {}, side))];
  }
  function buildsPanel(p) {
    const bs = p.builds || [];
    const list = el("ul", { class: "builds" }, bs.map((b) => el("li", { class: "build" },
      el("div", { class: "build-head" }, el("span", { class: "msg mono", text: (b.commit || "").slice(0, 10) || "sans commit" }),
        el("span", { class: "status tone-" + (b.status === "ok" ? "ok" : "bad") }, el("i", { class: "dot", "aria-hidden": "true" }), b.status === "ok" ? "Réussi" : "Échoué")),
      el("p", { class: "build-meta", text: when(b.started_at) + " · " + (b.duration_ms / 1000).toFixed(1).replace(".", ",") + " s" + (b.size ? " · " + human(b.size) : "") }),
      b.error ? el("p", { class: "build-err", text: b.error }) : null,
      b.status === "ok" ? (b.files || []).map((f) => {
        const btn = button("", "download", "Télécharger", () => doDownload(p, b, f, btn), { "aria-label": "Télécharger " + f.name, "data-k": "dl-" + b.id + "-" + f.name });
        return el("div", { class: "file" }, el("span", { class: "file-name" }, el("span", { class: "mono", text: f.name }),
          el("small", { text: human(f.size) + " · sha256 " + (f.sha256 || "").slice(0, 12) + "…" })), btn);
      }) : null)));
    return el("section", { class: "panel", "aria-labelledby": "h-builds" }, el("h2", { id: "h-builds" }, "Builds", el("span", { class: "muted", text: bs.length ? plural(bs.length, "gardé") : "" })),
      bs.length ? list : el("p", { class: "p-note", text: p.state === "building" ? "Première compilation en cours." : "Aucun build." }));
  }

  // ---- rendu ----
  // On ne reconstruit la page que si ce qu'elle montre a changé, et jamais
  // pendant qu'un menu ou une boîte de dialogue est ouvert : le focus reste en place.
  function render(force) {
    if (!force && ($(".menu:not([hidden])") || $("dialog[open]"))) return;
    const p = S.current && S.list ? S.list.find((x) => x.id === S.current) : null;
    const view = S.booting ? "boot" : !S.token ? "login" : S.page === "sessions" ? "sessions" : S.page === "access" ? "access" : S.offline ? "offline" : S.loadError && !S.current ? "failed" : !S.list ? "loading" : S.current ? "detail" : "home";
    const key = JSON.stringify([view, S.current, view === "login" ? S.loginMessage : view === "sessions" ? S.sessions : view === "access" ? [S.access, S.students] : S.list, S.loadError, S.shares, S.sharePw.size,
      p && p.state === "failed" ? usefulError(p) : null, Math.floor(Date.now() / 30000)]);
    if (!force && key === S.key) return;
    S.key = key;
    const active = document.activeElement && document.activeElement.dataset ? document.activeElement.dataset.k : null;
    header();
    const content = view === "boot" ? [el("p", { class: "muted", role: "status", text: "Connexion…" })]
      : view === "login" ? login(S.loginMessage) : view === "sessions" ? sessionsPage() : view === "access" ? accessPage() : view === "offline" ? offline() : view === "failed" ? loadFailed()
      : view === "loading" ? loading() : view === "detail" ? detail(p) : home();
    const logBox = S.log && S.log.view ? $(".log", S.log.view.node) : null;
    const top = logBox ? logBox.scrollTop : 0;
    const banner = view === "home" || view === "detail" ? shareBanner() : null;
    $("#main").replaceChildren(...[banner, ...content].filter(Boolean));
    if (shellUI) shellUI.show(view === "home" || view === "detail");
    if (logBox) logBox.scrollTop = top;
    if (active) { const n = $("[data-k='" + CSS.escape(active) + "']"); if (n && n !== document.activeElement) n.focus({ preventScroll: true }); }
    const todo = S.list ? S.list.filter((x) => group(x) === "todo").length : 0;
    document.title = view === "sessions" ? "Sessions · preview" : view === "access" ? "Accès · preview" : view === "detail" && p ? p.branch + " · preview" : todo ? "(" + todo + ") preview" : "preview";
  }

  async function refresh() {
    if (!S.token) return;
    if (S.page === "sessions") loadSessions();
    if (S.page === "access") loadAccess();
    try {
      const [list, shares] = await Promise.all([api("GET", "/api/previews"), api("GET", "/api/shares").catch((e) => { if (e.code === 401 || e.code === 0) throw e; return null; })]);
      S.list = list; S.loadError = null; S.offline = false;
      if (shares) {
        S.shares = shares;
        for (const id of S.sharePw.keys()) if (!shares.some((x) => x.id === id)) S.sharePw.delete(id);
      }
      // Libère les captures qui ne servent plus.
      const keep = new Set(list.filter((p) => p.last_check).map((p) => p.id + "/" + p.last_check.id));
      for (const [k, v] of blobs) {
        if (!keep.has(k.slice(0, k.lastIndexOf("/")))) { if (typeof v === "string") URL.revokeObjectURL(v); blobs.delete(k); }
      }
    } catch (e) {
      if (e.code === 401) return;
      if (e.code === 0) S.offline = true; else { S.offline = false; S.loadError = e.message; }
    }
    render();
  }
  function schedule() {
    clearTimeout(S.timer);
    S.timer = setTimeout(async () => { await refresh(); if (S.token) schedule(); }, S.offline ? 5000 : 3000);
  }
  function logout(message) {
    if (S.token) fetch("/api/logout", { method: "POST", headers: authHeaders() }).catch(() => {});
    S.token = null; S.sessions = null; S.access = null; S.list = null; S.loadError = null; S.offline = false; S.shares = []; S.sharePw.clear();
    stopLogs();
    if (shellUI) shellUI.reset();
    clearTimeout(S.timer);
    for (const v of blobs.values()) if (typeof v === "string") URL.revokeObjectURL(v);
    blobs.clear();
    S.loginMessage = message || null;
    $$("dialog[open]").forEach((d) => d.close());
    render(true);
  }

  // Shell (shell.js) : il reçoit les outils de la page.
  const shellUI = window.PreviewShell ? window.PreviewShell.init({ api, el, icon, toast, menu, button, dialog,
    previews: () => S.list || [], authLost: () => refresh() }) : null;

  // Au chargement : une session par cookie existe-t-elle déjà ?
  async function boot() {
    route();
    try {
      const r = await fetch("/api/session", { headers: authHeaders(), cache: "no-store" });
      if (r.ok) S.token = COOKIE;
      else if (r.status === 401) {
        const d = await r.json().catch(() => null);
        if (d && d.error && d.error !== "connexion requise") S.loginMessage = d.error[0].toUpperCase() + d.error.slice(1) + ".";
      }
    } catch (e) { /* le daemon ne répond pas : la connexion le dira */ }
    S.booting = false;
    route();
    if (S.token) { refresh(); schedule(); }
  }
  boot();
})();
