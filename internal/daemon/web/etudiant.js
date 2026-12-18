"use strict";
// Page étudiant : ses previews, leur journal, et comment envoyer un projet.
// L'accès est reconnu à l'adresse WireGuard de l'appareil : ni mot de passe,
// ni cookie, rien n'est stocké dans le navigateur.
(function () {
  const S = { me: null, error: null, log: null, logLines: null, key: "", busy: new Set() };

  const $ = (s, r) => (r || document).querySelector(s);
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
  const icons = {
    copy: "M9 9h10v12H9zM5 15H4V3h12v1",
    check: "M5 12.5l4.5 4.5L19 7.5",
    open: "M14 4h6v6M20 4l-9 9M18 14v5a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1h5",
    reload: "M20 12a8 8 0 1 1-2.3-5.7M20 4v5h-5",
    stop: "M7 7h10v10H7z",
    play: "M7 5l12 7-12 7z",
    file: "M14 3H6a1 1 0 0 0-1 1v16a1 1 0 0 0 1 1h12a1 1 0 0 0 1-1V8zM14 3v5h5",
    x: "M6 6l12 12M18 6 6 18",
    alert: "M12 8v5M12 16.5h.01M10.3 3.9 2.4 18a2 2 0 0 0 1.7 3h15.8a2 2 0 0 0 1.7-3L13.7 3.9a2 2 0 0 0-3.4 0Z",
    build: "M14.7 6.3a4 4 0 0 0 5 5L21 13l-8 8-3-3 8-8-1.3-1.3a4 4 0 0 0-5-5zM3 21l5-5",
  };
  function icon(name, size) {
    const ns = "http://www.w3.org/2000/svg";
    const svg = document.createElementNS(ns, "svg");
    for (const [k, v] of Object.entries({ viewBox: "0 0 24 24", width: size || 18, height: size || 18, "aria-hidden": "true", class: "icon" })) svg.setAttribute(k, v);
    const p = document.createElementNS(ns, "path");
    for (const [k, v] of Object.entries({ d: icons[name], fill: "none", stroke: "currentColor", "stroke-width": "1.75", "stroke-linecap": "round", "stroke-linejoin": "round" })) p.setAttribute(k, v);
    svg.append(p);
    return svg;
  }
  const when = (s) => new Date(s).toLocaleString("fr-FR", { day: "numeric", month: "long", hour: "2-digit", minute: "2-digit" });
  function ago(s) {
    const d = (Date.now() - new Date(s).getTime()) / 1000;
    if (!(d >= 0)) return "";
    if (d < 60) return "à l'instant";
    if (d < 3600) return "il y a " + Math.floor(d / 60) + " min";
    if (d < 172800) return "il y a " + Math.floor(d / 3600) + " h";
    return "il y a " + Math.floor(d / 86400) + " j";
  }
  const mo = (b) => (b / (1 << 20)).toFixed(1).replace(".", ",") + " Mo";

  function toast(msg, bad) {
    const t = el("div", { class: "toast" + (bad ? " toast-bad" : "") }, icon(bad ? "alert" : "check"), el("span", { text: msg }));
    $("#toasts").append(t);
    setTimeout(() => { t.classList.add("out"); setTimeout(() => t.remove(), 400); }, 3200);
  }
  async function copy(text) {
    if (window.isSecureContext && navigator.clipboard) {
      try { await navigator.clipboard.writeText(text); return true; } catch (e) { /* autre voie */ }
    }
    const ta = el("textarea", { class: "copy-ta", readonly: true, "aria-hidden": "true" });
    ta.value = text;
    document.body.append(ta);
    ta.select();
    let ok = false;
    try { ok = document.execCommand("copy"); } catch (e) { ok = false; }
    ta.remove();
    return ok;
  }
  function copyButton(text, label) {
    const lab = el("span", { class: "label", text: label });
    const b = el("button", { type: "button", class: "btn btn-quiet", onclick: async () => {
      const ok = await copy(text);
      toast(ok ? "Copié" : "Copie impossible : sélectionne le texte à la main", !ok);
    } }, icon("copy"), lab);
    return b;
  }

  async function api(method, path) {
    const r = await fetch(path, { method, headers: { "X-Preview-UI": "1" }, credentials: "omit", cache: "no-store" });
    let body = null;
    try { body = await r.json(); } catch (e) { body = null; }
    if (!r.ok) { const e = new Error((body && body.error) || "erreur " + r.status); e.code = r.status; throw e; }
    return body;
  }

  // ---- état ----
  const tones = { running: "ok", failed: "bad", stopped: "off", queued: "busy", building: "busy", starting: "busy" };
  const words = { running: "En ligne", failed: "En échec", stopped: "Arrêtée", queued: "En attente", building: "Construction", starting: "Démarrage" };
  const busyState = (s) => s === "queued" || s === "building" || s === "starting";

  async function load() {
    try { S.me = await api("GET", "/api/me"); S.error = null; }
    catch (e) { S.error = e; }
    if (S.log) {
      try { S.logLines = (await api("GET", "/api/apps/" + encodeURIComponent(S.log) + "/log")).lines || []; }
      catch (e) { S.logLines = null; S.log = null; }
    }
    render();
  }

  async function act(a, action, confirmText) {
    if (confirmText && !window.confirm(confirmText)) return;
    S.busy.add(a.label);
    render(true);
    try {
      await api("POST", "/api/apps/" + encodeURIComponent(a.label) + "/" + action);
      toast({ reload: "Relance demandée", rebuild: "Reconstruction demandée", stop: "Preview arrêtée", delete: "Preview supprimée" }[action]);
      if (action === "delete" && S.log === a.label) S.log = null;
    } catch (e) { toast(e.message, true); }
    S.busy.delete(a.label);
    load();
  }
  async function dropRepo(r) {
    if (!window.confirm("Supprimer le dépôt " + r.project + " et ses previews ? Le code reste sur ton ordinateur.")) return;
    try { await api("POST", "/api/repos/" + encodeURIComponent(r.project) + "/delete"); toast("Dépôt " + r.project + " supprimé"); }
    catch (e) { toast(e.message, true); }
    load();
  }

  // ---- rendu ----
  function appRow(a) {
    const busy = S.busy.has(a.label);
    const btn = (ic, label, fn, cls) => el("button", { type: "button", class: "btn " + (cls || ""), disabled: busy, onclick: fn, "data-k": a.label + ":" + label },
      icon(ic), el("span", { class: "label", text: label }));
    const acts = [];
    if (a.state === "running") acts.push(el("a", { class: "btn btn-primary", href: a.url, target: "_blank", rel: "noopener" }, icon("open"), el("span", { class: "label", text: "Ouvrir" })));
    if (a.state === "stopped" || a.state === "failed") acts.push(btn("play", "Relancer", () => act(a, "reload")));
    acts.push(btn("build", "Reconstruire", () => act(a, "rebuild")));
    if (a.state === "running" || busyState(a.state)) acts.push(btn("stop", "Arrêter", () => act(a, "stop")));
    acts.push(btn(S.log === a.label ? "x" : "file", S.log === a.label ? "Fermer le journal" : "Journal", () => { S.log = S.log === a.label ? null : a.label; S.logLines = null; load(); }, "btn-quiet"));
    acts.push(btn("x", "Supprimer", () => act(a, "delete", "Supprimer la preview " + a.project + " · " + a.branch + " ? Le dépôt reste : un nouveau push la recrée."), "btn-quiet"));
    const kids = [
      el("div", { class: "st-head" },
        el("div", { class: "st-name" }, el("span", { class: "project", text: a.project }), el("strong", { class: "branch", text: a.branch })),
        el("span", { class: "status tone-" + (tones[a.state] || "off") }, el("i", { class: "dot", "aria-hidden": "true" }), words[a.state] || a.state)),
      el("div", { class: "st-meta small muted" },
        el("span", { text: "commit " + a.commit }),
        a.step ? el("span", { text: a.step + "…" }) : null,
        a.state === "running" ? el("a", { href: a.url, target: "_blank", rel: "noopener", class: "mono", text: a.url.replace(/^https?:\/\//, "") }) : null,
        el("span", { text: "mise à jour " + ago(a.updated_at) })),
      a.last_error ? el("p", { class: "st-err" + (a.state === "failed" ? " bad" : ""), text: a.last_error }) : null,
      el("div", { class: "btn-row st-acts" }, acts),
    ];
    if (S.log === a.label) {
      const lines = S.logLines || [];
      const box = el("div", { class: "log", tabindex: "0", role: "log", "aria-label": "Journal de " + a.project + " · " + a.branch },
        lines.length ? lines.map((l) => el("div", { class: "l" + (l.startsWith("[preview]") ? " l-meta" : /error|erreur|échec/i.test(l) ? " l-bad" : ""), text: l }))
          : el("div", { class: "l l-meta", text: S.logLines ? "Journal vide pour l'instant." : "Chargement…" }));
      kids.push(box);
      requestAnimationFrame(() => { box.scrollTop = box.scrollHeight; });
    }
    return el("li", { class: "st-app" }, kids);
  }

  function howTo(me, first) {
    const img = me.images[0] || "node:22";
    const py = me.images.find((i) => i.startsWith("python"));
    const yml = "image: " + img + "\nsetup: npm install\nrun: node server.js   # écoute sur 0.0.0.0, port $PORT\nhealth: /\n";
    const ymlPy = py ? "image: " + py + "\nsetup: pip install -r requirements.txt\nrun: python -m flask --app app run --host 0.0.0.0 --port $PORT\n" : null;
    const remote = me.git + "monprojet.git";
    const git = "git remote add preview " + remote + "\ngit push preview main";
    return el("section", { class: "panel st-how", "aria-labelledby": "how-t" },
      el("h2", { id: "how-t", text: first ? "Envoie ton premier projet" : "Envoyer un projet" }),
      el("ol", { class: "st-steps" },
        el("li", {}, el("p", {}, "Ajoute un fichier ", el("code", { text: "preview.yml" }), " à la racine de ton projet, et commite-le :"),
          el("pre", { class: "snippet", text: yml }),
          ymlPy ? el("details", {}, el("summary", { text: "Exemple Python" }), el("pre", { class: "snippet", text: ymlPy })) : null,
          el("p", { class: "small muted" }, "Images possibles : ", me.images.join(", "), ". Ton application doit écouter sur ",
            el("code", { text: "0.0.0.0" }), " et le port ", el("code", { text: "$PORT" }), ". Facultatif : ", el("code", { text: "build" }), " et ", el("code", { text: "env" }), ".")),
        el("li", {}, el("p", {}, "Envoie-le (remplace ", el("code", { text: "monprojet" }), " par le nom de ton choix, en minuscules) :"),
          el("pre", { class: "snippet", text: git }), copyButton(git, "Copier les commandes")),
        el("li", {}, el("p", { text: "Ta preview apparaît ici : construction, puis lien. Chaque branche poussée donne sa propre preview, reconstruite à chaque push." }))),
      el("p", { class: "small muted st-limits", text: me.limits.apps + " previews au plus, " + me.limits.memory + " de mémoire et " + String(me.limits.cpu).replace(".", ",") + " cœur chacune. Dépôts de "
        + me.limits.repo_mb + " Mo au plus. Une preview sans visite pendant " + me.limits.idle_stop + " s'arrête : relance-la d'ici." }));
  }

  function render(force) {
    const main = $("#main");
    const me = S.me;
    const key = JSON.stringify([me, S.error && S.error.message, S.log, S.logLines, [...S.busy]]);
    if (!force && key === S.key) return;
    S.key = key;
    if (!me) {
      main.replaceChildren(S.error
        ? el("div", { class: "notice notice-bad", role: "alert" }, icon("alert", 22), el("h2", { text: "Page indisponible" }), el("p", { text: S.error.message }))
        : el("p", { class: "muted", role: "status", text: "Chargement…" }));
      return;
    }
    $("#who").textContent = me.name;
    const apps = me.apps || [];
    const kids = [
      el("div", { class: "page-head" }, el("h1", { text: "Tes previews" }),
        el("p", { text: "Bonjour " + me.name + (me.expires ? ". Ton accès est valable jusqu'au " + when(me.expires) + "." : ".") })),
      S.error ? el("p", { class: "st-err bad", role: "alert", text: "Mise à jour impossible : " + S.error.message }) : null,
      me.note ? el("p", { class: "st-note", role: "status" }, icon("alert"), el("span", { text: me.note })) : null,
      apps.length ? el("ul", { class: "st-apps" }, apps.map(appRow)) : null,
      howTo(me, !apps.length && !(me.repos || []).length),
    ];
    if ((me.repos || []).length) {
      kids.push(el("section", { class: "panel", "aria-labelledby": "repos-t" }, el("h2", { id: "repos-t", text: "Tes dépôts" }),
        el("ul", { class: "st-repos" }, me.repos.map((r) => el("li", {},
          el("div", {}, el("strong", { class: "mono", text: r.project }),
            el("div", { class: "small muted", text: mo(r.size) + " · " + (r.branches.length ? r.branches.join(", ") : "aucune branche") })),
          el("button", { type: "button", class: "btn btn-quiet", onclick: () => dropRepo(r) }, icon("x"), el("span", { class: "label", text: "Supprimer" })))))));
    }
    const focused = document.activeElement && document.activeElement.closest("[data-k]");
    const fk = focused && focused.getAttribute("data-k");
    main.replaceChildren(...kids.filter(Boolean));
    if (fk) { const b = [...main.querySelectorAll("[data-k]")].find((x) => x.getAttribute("data-k") === fk); if (b) b.focus({ preventScroll: true }); }
  }

  function tick() {
    if (!document.hidden) load();
    const fast = S.me && (S.me.apps || []).some((a) => busyState(a.state));
    setTimeout(tick, fast || S.log ? 2000 : 5000);
  }
  document.addEventListener("visibilitychange", () => { if (!document.hidden) load(); });
  tick();
})();
