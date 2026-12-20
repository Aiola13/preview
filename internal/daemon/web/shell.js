"use strict";
// Shell de l'interface : panneau repliable en bas de l'accueil et du détail,
// xterm.js relié par WebSocket à une session tmux de dev (sans sudo).
// Voir internal/daemon/shell.go.
//
// Un onglet = une session tmux : elle survit à la fermeture du navigateur et
// au redémarrage du daemon. Un seul terminal dans la page, attaché à l'onglet
// choisi : en changer, c'est se rattacher, et tmux redessine l'écran.
// L'ouverture du WebSocket demande un ticket à usage unique, obtenu par l'API.
(function () {
  // xterm.js crée ses propres balises <style> ; la CSP de la page ne les
  // accepte que si elles portent son nonce, tiré à chaque chargement.
  const meta = document.querySelector('meta[name="csp-nonce"]');
  const NONCE = meta && !meta.content.includes("{") ? meta.content : "";
  if (NONCE) {
    const create = Document.prototype.createElement;
    Document.prototype.createElement = function (tag, opts) {
      const e = create.call(this, tag, opts);
      if (typeof tag === "string" && tag.toLowerCase() === "style") e.nonce = NONCE;
      return e;
    };
  }

  const VENDOR = "/vendor/xterm-6.0.0/";
  const KEY_OPEN = "preview.shell", KEY_TAB = "preview.shell.tab", KEY_BIG = "preview.shell.big";
  const narrow = () => matchMedia("(max-width: 720px)").matches;
  const coarse = () => matchMedia("(pointer: coarse)").matches;
  let H = null; // outils de app.js
  const T = {
    visible: false, open: localStorage.getItem(KEY_OPEN) === "open", big: localStorage.getItem(KEY_BIG) === "1",
    available: null, error: null, tabs: [], max: 12, active: localStorage.getItem(KEY_TAB),
    term: null, fit: null, ws: null, ctrl: false, retry: 0, retryTimer: null, poll: null, loading: null, creating: false,
    status: "", root: null, nodes: {},
  };

  // ---- chargement de xterm.js, à la première ouverture ----
  function load() {
    if (window.Terminal && window.FitAddon) return Promise.resolve();
    if (T.loading) return T.loading;
    const add = (tag, attrs) => new Promise((ok, ko) => {
      const n = document.createElement(tag);
      Object.assign(n, attrs);
      n.onload = ok; n.onerror = () => ko(new Error("chargement de " + (attrs.src || attrs.href)));
      document.head.append(n);
    });
    T.loading = Promise.all([add("link", { rel: "stylesheet", href: VENDOR + "xterm.css" }),
      add("script", { src: VENDOR + "xterm.js" }).then(() => add("script", { src: VENDOR + "addon-fit.js" }))])
      .catch((e) => { T.loading = null; throw e; });
    return T.loading;
  }

  // Couleurs lisibles sur fond clair comme sur fond sombre.
  const palettes = {
    light: { background: "#ffffff", foreground: "#1c1d20", cursor: "#2448c9", cursorAccent: "#ffffff", selectionBackground: "#c9d3f6",
      black: "#1c1d20", red: "#b3261e", green: "#17703a", yellow: "#8a5300", blue: "#2448c9", magenta: "#8f2a8f", cyan: "#0b6e7a", white: "#5b5e66",
      brightBlack: "#6b6e76", brightRed: "#c4302a", brightGreen: "#1a7d42", brightYellow: "#8f5a00", brightBlue: "#3256d6", brightMagenta: "#9c339c", brightCyan: "#0e7682", brightWhite: "#1c1d20" },
    dark: { background: "#0f1012", foreground: "#ecedee", cursor: "#9db0ff", cursorAccent: "#0f1012", selectionBackground: "#2f3a63",
      black: "#3d4047", red: "#ff8f86", green: "#5cc98a", yellow: "#e7ad55", blue: "#9db0ff", magenta: "#e39ce3", cyan: "#6fd3dd", white: "#d5d7db",
      brightBlack: "#8a8d95", brightRed: "#ffaca5", brightGreen: "#7fe0a6", brightYellow: "#f4c77d", brightBlue: "#b4c2ff", brightMagenta: "#f0b8f0", brightCyan: "#93e4ec", brightWhite: "#ffffff" },
  };
  const dark = () => { const t = document.documentElement.dataset.theme; return t === "dark" || (t !== "light" && matchMedia("(prefers-color-scheme: dark)").matches); };
  const palette = () => palettes[dark() ? "dark" : "light"];

  // ---- état et rendu du panneau ----
  const activeTab = () => T.tabs.find((t) => t.id === T.active) || null;
  function setStatus(text) {
    T.status = text;
    if (T.nodes.status) { T.nodes.status.textContent = text; T.nodes.status.hidden = !text; }
  }
  function saveOpen() { localStorage.setItem(KEY_OPEN, T.open ? "open" : "closed"); }

  function build() {
    const { el, icon } = H;
    const root = T.root = document.getElementById("shell");
    const toggle = el("button", { type: "button", class: "btn btn-quiet sh-toggle", "aria-controls": "sh-body", "data-k": "sh-toggle",
      "aria-keyshortcuts": "Control+`", onclick: () => setOpen(!T.open) },
      icon("terminal", 18), el("span", { class: "label", text: "Shell" }), el("span", { class: "count sh-count" }), icon("chevup", 18));
    const tabs = el("div", { class: "sh-tabs", role: "tablist", "aria-label": "Onglets du shell" });
    const newWrap = el("div", { class: "sh-new" });
    const big = el("button", { type: "button", class: "btn btn-quiet btn-icon sh-big", "data-k": "sh-big", onclick: () => setBig(!T.big) });
    const close = el("button", { type: "button", class: "btn btn-quiet btn-icon sh-close", "aria-label": "Replier le shell", "data-k": "sh-close", onclick: () => setOpen(false) }, icon("chevdown", 20));
    const host = el("div", { class: "sh-term", role: "region", "aria-label": "Terminal" });
    const status = el("p", { class: "sh-status", role: "status", hidden: true });
    const empty = el("div", { class: "sh-empty", hidden: true });
    const keys = el("div", { class: "sh-keys", role: "toolbar", "aria-label": "Touches du terminal" });
    for (const [label, name, seq] of [["Ctrl", "Ctrl (pour la touche suivante)", null], ["Échap", "Échap", "\x1b"], ["Tab", "Tab", "\t"],
      ["←", "Flèche gauche", "D"], ["↑", "Flèche haut", "A"], ["↓", "Flèche bas", "B"], ["→", "Flèche droite", "C"],
      ["⇞", "Remonter dans l'historique", "\x1b[5;2~"], ["⇟", "Redescendre", "\x1b[6;2~"]]) {
      const b = el("button", { type: "button", class: "sh-key", "aria-label": name, text: label });
      if (seq === null) { b.setAttribute("aria-pressed", "false"); b.classList.add("sh-ctrl"); }
      // Garder le clavier du téléphone ouvert : le terminal garde le focus.
      b.addEventListener("pointerdown", (e) => e.preventDefault());
      b.addEventListener("click", () => {
        if (seq === null) { setCtrl(!T.ctrl); }
        else if (seq.length === 1 && "ABCD".includes(seq)) sendArrow(seq);
        else { send(T.ctrl && seq === "\t" ? "\t" : seq); setCtrl(false); }
        if (T.term) T.term.focus();
      });
      keys.append(b);
    }
    const body = el("div", { id: "sh-body", class: "sh-body" }, el("div", { class: "sh-screen" }, host, status, empty), keys);
    root.replaceChildren(el("div", { class: "sh-bar" }, toggle, tabs, newWrap, big, close), body);
    T.nodes = { toggle, tabs, newWrap, big, close, host, status, empty, keys, body, count: toggle.querySelector(".sh-count") };
    new ResizeObserver(() => fitSoon()).observe(host);
    const vv = window.visualViewport;
    if (vv) { vv.addEventListener("resize", viewport); vv.addEventListener("scroll", viewport); }
    matchMedia("(prefers-color-scheme: dark)").addEventListener("change", retheme);
    new MutationObserver(retheme).observe(document.documentElement, { attributes: true, attributeFilter: ["data-theme"] });
    document.addEventListener("visibilitychange", () => { if (!document.hidden && T.open && T.visible && !T.ws) connect(); });
  }

  function paint() {
    if (!T.root) return;
    const { el, icon } = H;
    const n = T.nodes;
    T.root.hidden = !T.visible;
    T.root.classList.toggle("is-open", T.open);
    T.root.classList.toggle("is-big", T.big);
    document.documentElement.classList.toggle("sh-on", T.visible);
    document.documentElement.classList.toggle("sh-opened", T.visible && T.open);
    document.documentElement.classList.toggle("sh-opened-big", T.visible && T.open && T.big);
    n.toggle.setAttribute("aria-expanded", String(T.open));
    n.toggle.setAttribute("aria-label", T.open ? "Replier le shell" : "Ouvrir le shell");
    n.count.textContent = T.tabs.length ? String(T.tabs.length) : "";
    n.count.hidden = !T.tabs.length;
    n.big.replaceChildren(icon(T.big ? "minimize" : "maximize", 18));
    n.big.setAttribute("aria-label", T.big ? "Réduire le shell" : "Agrandir le shell");
    n.big.hidden = !T.open;
    n.close.hidden = !T.open;
    n.body.hidden = !T.open;
    n.keys.hidden = !coarse();
    // Onglets.
    n.tabs.hidden = !T.open;
    const focusK = document.activeElement && document.activeElement.dataset ? document.activeElement.dataset.k : null;
    n.tabs.replaceChildren(...T.tabs.map((t) => {
      const sel = t.id === T.active;
      const b = el("button", { type: "button", role: "tab", class: "sh-tab-btn", id: "sh-tab-" + t.id, "aria-selected": String(sel), "aria-controls": "sh-body",
        tabindex: sel ? "0" : "-1", title: t.dir, "data-k": "sh-tab-" + t.id, onclick: () => select(t.id) }, el("span", { text: t.title }));
      b.addEventListener("keydown", (e) => {
        const i = T.tabs.findIndex((x) => x.id === t.id);
        const to = e.key === "ArrowRight" ? T.tabs[(i + 1) % T.tabs.length] : e.key === "ArrowLeft" ? T.tabs[(i - 1 + T.tabs.length) % T.tabs.length] : null;
        if (to) { e.preventDefault(); select(to.id); const x = document.getElementById("sh-tab-" + to.id); if (x) x.focus(); }
      });
      const x = el("button", { type: "button", class: "sh-tab-x", "aria-label": "Fermer l'onglet " + t.title, "data-k": "sh-x-" + t.id, onclick: () => askClose(t) }, icon("x", 14));
      return el("div", { class: "sh-tab" + (sel ? " is-sel" : "") }, b, x);
    }));
    // Nouvel onglet : dossier personnel, ou dossier d'une preview.
    const full = T.tabs.length >= T.max;
    const items = [{ icon: "plus", label: "Dossier personnel", run: () => create("") }];
    const ps = (H.previews() || []).slice().sort((a, b) => (a.project + a.branch).localeCompare(b.project + b.branch));
    if (ps.length) items.push("-", ...ps.map((p) => ({ icon: "file", label: p.project + " · " + p.branch, run: () => create(p.id) })));
    n.newWrap.replaceChildren(H.menu(full ? "Nouvel onglet (" + T.max + " au plus)" : "Nouvel onglet", items, "sh-new"));
    const nb = n.newWrap.querySelector("button");
    nb.replaceChildren(icon("plus", 18));
    nb.disabled = full || T.available === false;
    n.newWrap.hidden = !T.open;
    if (focusK && focusK.startsWith("sh-")) { const f = T.root.querySelector("[data-k='" + CSS.escape(focusK) + "']"); if (f && f !== document.activeElement) f.focus({ preventScroll: true }); }
    // Contenu.
    const tab = activeTab();
    n.host.hidden = !tab || T.available === false;
    n.host.setAttribute("aria-label", tab ? "Terminal : " + tab.title : "Terminal");
    if (T.available === false) {
      n.empty.replaceChildren(icon("alert", 22), el("p", { text: T.error || "Shell indisponible." }));
      n.empty.hidden = false;
    } else if (T.available && !T.tabs.length) {
      n.empty.replaceChildren(el("p", { text: "Aucun onglet ouvert." }),
        H.button("btn-primary", "plus", "Nouvel onglet", () => create(""), { "data-k": "sh-first" }));
      n.empty.hidden = false;
    } else n.empty.hidden = true;
    viewport();
  }

  // Sur téléphone, le panneau ouvert occupe la partie visible de l'écran,
  // clavier compris (visualViewport).
  function viewport() {
    const vv = window.visualViewport;
    if (!T.root) return;
    if (vv && narrow()) {
      T.root.style.setProperty("--sh-vh", vv.height + "px");
      T.root.style.setProperty("--sh-vtop", vv.offsetTop + "px");
    }
    fitSoon();
  }

  let fitPending = false;
  function fitSoon() {
    if (fitPending) return;
    fitPending = true;
    requestAnimationFrame(() => {
      fitPending = false;
      if (!T.term || !T.open || !T.visible || !T.nodes.host.offsetWidth || !T.nodes.host.offsetHeight) return;
      try { T.fit.fit(); } catch (e) { /* taille indisponible */ }
    });
  }
  function retheme() { if (T.term) T.term.options.theme = palette(); }

  // ---- terminal ----
  async function ensureTerm() {
    if (T.term) return true;
    try { await load(); } catch (e) { T.available = false; T.error = "xterm.js n'a pas pu être chargé : " + e.message; paint(); return false; }
    if (T.term) return true;
    const term = new window.Terminal({
      fontFamily: 'ui-monospace, "SF Mono", Menlo, Consolas, "Liberation Mono", monospace', fontSize: narrow() ? 13 : 14,
      cursorBlink: true, scrollback: 1000, theme: palette(), macOptionIsMeta: true, allowProposedApi: false, convertEol: false,
    });
    const fit = new window.FitAddon.FitAddon();
    term.loadAddon(fit);
    term.open(T.nodes.host);
    // Ctrl+` n'est pas envoyé au terminal : il remonte au document, qui replie
    // le panneau. Le reste va au terminal, Ctrl+K compris.
    term.attachCustomKeyEventHandler((e) => !(e.ctrlKey && (e.key === "`" || e.code === "Backquote")));
    term.onData((d) => {
      if (T.ctrl && d.length === 1) { d = ctrlOf(d); setCtrl(false); }
      send(d);
    });
    term.onBinary((d) => send(Uint8Array.from(d, (c) => c.charCodeAt(0) & 255)));
    term.onResize(({ cols, rows }) => { if (T.ws && T.ws.readyState === 1) T.ws.send(JSON.stringify({ cols, rows })); });
    T.term = term; T.fit = fit;
    fitSoon();
    return true;
  }
  function ctrlOf(d) {
    const c = d.toUpperCase().charCodeAt(0);
    if (c >= 64 && c <= 95) return String.fromCharCode(c - 64);
    if (d === " ") return "\x00";
    if (d === "?") return "\x7f";
    return d;
  }
  const enc = new TextEncoder();
  function send(d) {
    if (!T.ws || T.ws.readyState !== 1) return;
    T.ws.send(typeof d === "string" ? enc.encode(d) : d);
  }
  function sendArrow(k) {
    const app = T.term && T.term.modes && T.term.modes.applicationCursorKeysMode;
    send(T.ctrl ? "\x1b[1;5" + k : (app ? "\x1bO" : "\x1b[") + k);
    setCtrl(false);
  }
  function setCtrl(on) {
    T.ctrl = on;
    const b = T.nodes.keys && T.nodes.keys.querySelector(".sh-ctrl");
    if (b) b.setAttribute("aria-pressed", String(on));
  }

  function disconnect() {
    clearTimeout(T.retryTimer); T.retryTimer = null;
    const ws = T.ws; T.ws = null;
    if (ws) { ws.onclose = null; ws.onmessage = null; try { ws.close(1000); } catch (e) { /* déjà fermé */ } }
  }
  async function connect() {
    disconnect();
    const tab = activeTab();
    if (!tab || !T.open || !T.visible || document.hidden) return;
    if (!(await ensureTerm())) return;
    fitSoon();
    await new Promise((r) => requestAnimationFrame(r));
    const id = tab.id;
    setStatus(T.retry ? "Reconnexion…" : "Connexion…");
    let t;
    try { t = await H.api("POST", "/api/shell/" + encodeURIComponent(id) + "/ticket"); }
    catch (e) {
      if (e.code === 404) { gone(id); return; }
      if (e.code === 401) { setStatus(""); return; }
      retryLater(); return;
    }
    if (T.active !== id || !T.open || !T.visible || T.ws) return;
    T.term.reset();
    const q = new URLSearchParams({ ticket: t.ticket, cols: String(T.term.cols), rows: String(T.term.rows) });
    const ws = new WebSocket((location.protocol === "https:" ? "wss://" : "ws://") + location.host + "/api/shell/" + encodeURIComponent(id) + "/ws?" + q);
    ws.binaryType = "arraybuffer";
    T.ws = ws;
    ws.onopen = () => { T.retry = 0; setStatus(""); if (!coarse() || document.activeElement === document.body) T.term.focus(); };
    ws.onmessage = (ev) => { if (typeof ev.data !== "string") T.term.write(new Uint8Array(ev.data)); };
    ws.onclose = (ev) => {
      if (T.ws !== ws) return;
      T.ws = null;
      if (ev.code === 4404) gone(id);
      else if (ev.code === 4401) { setStatus("Session fermée : reconnecte-toi."); H.authLost(); }
      else retryLater();
    };
  }
  function retryLater() {
    if (!T.open || !T.visible) return;
    T.retry++;
    const s = Math.min(10, 2 ** Math.min(T.retry - 1, 3));
    setStatus("Connexion perdue. Nouvel essai dans " + s + " s…");
    clearTimeout(T.retryTimer);
    T.retryTimer = setTimeout(() => { T.retryTimer = null; sync().then(connect); }, s * 1000);
  }
  // L'onglet n'existe plus (exit, fermé ailleurs) : on passe au suivant.
  function gone(id) {
    const i = T.tabs.findIndex((t) => t.id === id);
    T.tabs = T.tabs.filter((t) => t.id !== id);
    if (T.active === id) {
      const next = T.tabs[Math.max(0, i - 1)] || T.tabs[0] || null;
      T.active = next ? next.id : null;
      if (T.active) localStorage.setItem(KEY_TAB, T.active); else localStorage.removeItem(KEY_TAB);
      if (T.term) T.term.reset();
      setStatus("");
      H.toast("Onglet fermé");
      paint();
      if (T.active) connect();
    } else paint();
  }

  // ---- actions ----
  async function sync() {
    try {
      const r = await H.api("GET", "/api/shell");
      T.available = r.available; T.error = r.error || null; T.max = r.max || T.max;
      const before = T.tabs.map((t) => t.id + t.title).join();
      T.tabs = r.tabs || [];
      if (!T.tabs.some((t) => t.id === T.active)) {
        T.active = T.tabs.length ? T.tabs[0].id : null;
        if (T.active) localStorage.setItem(KEY_TAB, T.active);
        if (T.open && T.visible) { paint(); connect(); return; }
      }
      if (before !== T.tabs.map((t) => t.id + t.title).join()) paint();
      else if (T.nodes.count) { T.nodes.count.textContent = T.tabs.length ? String(T.tabs.length) : ""; T.nodes.count.hidden = !T.tabs.length; }
    } catch (e) { /* le daemon ne répond pas : l'interface le dit déjà */ }
  }
  function schedulePoll() {
    clearTimeout(T.poll);
    if (!T.visible) return;
    T.poll = setTimeout(async () => { if (!document.hidden) await sync(); schedulePoll(); }, T.open ? 5000 : 30000);
  }
  async function create(preview) {
    if (T.creating) return;
    T.creating = true;
    try {
      const tab = await H.api("POST", "/api/shell", { preview: preview || "" });
      T.tabs = T.tabs.filter((t) => t.id !== tab.id).concat(tab).sort((a, b) => Number(a.id.slice(1)) - Number(b.id.slice(1)));
      T.available = true;
      await select(tab.id, true);
    } catch (e) { if (e.code !== 401) H.toast("Nouvel onglet impossible : " + e.message, true); }
    finally { T.creating = false; }
  }
  async function select(id, force) {
    if (id === T.active && !force && T.ws) return;
    T.active = id;
    localStorage.setItem(KEY_TAB, id);
    paint();
    await connect();
  }
  function askClose(t) {
    H.dialog("Fermer l'onglet « " + t.title + " » ?",
      H.el("p", { text: "Ce qui tourne dans cet onglet est arrêté : commande en cours, serveur lancé à la main. L'historique bash est gardé." }),
      [{ label: "Annuler" }, { label: "Fermer l'onglet", cls: "btn btn-danger", run: async () => {
        try { await H.api("POST", "/api/shell/" + encodeURIComponent(t.id) + "/close"); }
        catch (e) { if (e.code !== 404) { H.toast("Fermeture impossible : " + e.message, true); return; } }
        if (T.active === t.id) disconnect();
        gone(t.id);
      } }]);
  }
  async function setOpen(open) {
    T.open = open; saveOpen();
    if (!open) { disconnect(); setStatus(""); setCtrl(false); }
    paint();
    schedulePoll();
    if (open) {
      await sync();
      if (T.available && !T.tabs.length) await create("");
      else await connect();
      if (T.term && !coarse()) T.term.focus();
    } else T.nodes.toggle.focus({ preventScroll: true });
  }
  function setBig(big) { T.big = big; localStorage.setItem(KEY_BIG, big ? "1" : "0"); paint(); }

  document.addEventListener("keydown", (e) => {
    if (T.visible && e.ctrlKey && !e.altKey && (e.key === "`" || e.code === "Backquote")) { e.preventDefault(); setOpen(!T.open); }
  });

  window.PreviewShell = {
    // init reçoit les outils de app.js : api, el, icon, toast, menu, button, dialog, previews, authLost.
    init(helpers) { H = helpers; build(); paint(); return this; },
    // show : le panneau n'apparaît que sur l'accueil et le détail, connecté.
    show(visible) {
      if (visible === T.visible) return;
      T.visible = visible;
      if (!visible) disconnect();
      paint();
      schedulePoll();
      if (visible) sync().then(() => { if (T.open) { if (T.available && !T.tabs.length) create(""); else connect(); } });
    },
    // Ouvre un onglet dans le worktree d'une preview.
    async openIn(previewId) {
      if (!T.open) { T.open = true; saveOpen(); paint(); }
      await create(previewId);
    },
    // Déconnexion : rien ne reste dans la page.
    reset() {
      disconnect(); clearTimeout(T.poll);
      if (T.term) { T.term.dispose(); T.term = null; T.fit = null; }
      T.tabs = []; T.available = null; T.visible = false; setStatus("");
      paint();
    },
  };
})();
