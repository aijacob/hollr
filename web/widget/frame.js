// Hollr chat widget (runs inside the iframe served from the Hollr origin).
const qs = new URLSearchParams(location.search);
const hash = new URLSearchParams(location.hash.slice(1));
const inbox = qs.get("inbox");
const hostOrigin = qs.get("origin") || "*";
let locale = (qs.get("locale") || "en").slice(0, 2);
let token = hash.get("token") || "";
let user = null;
try { user = hash.get("user") ? JSON.parse(hash.get("user")) : null; } catch {}

const T = {
  en: { online: "We typically reply in a few minutes", offline: "We'll get back to you soon", start: "Send us a message", start_sub: "Ask anything",
    continue: "Continue the conversation", search: "Search for help", type: "Write a message…", send: "Send", name: "Your name", email: "Email",
    email_hint: "So we can follow up if you leave", go: "Start chat", rate: "How did we do?", thanks: "Thanks for your rating!",
    close: "Close", back: "Back", attach: "Attach a file", powered: "Powered by Hollr", ai: "AI assistant", failed: "Not delivered. Tap to retry.",
    offline_notice: "The team is away right now. Leave a message and we'll reply by email.", today: "Today", error: "Something went wrong", big: "Files can be at most 25 MB",
    thread: "Conversation", remove: "Remove", typing: "Typing" },
  ar: { online: "عادةً نرد خلال دقائق", offline: "سنعود إليك قريباً", start: "أرسل لنا رسالة", start_sub: "اسأل عن أي شيء",
    continue: "تابع المحادثة", search: "ابحث عن مساعدة", type: "اكتب رسالة…", send: "إرسال", name: "اسمك", email: "البريد الإلكتروني",
    email_hint: "لنتمكن من الرد عليك إذا غادرت", go: "ابدأ المحادثة", rate: "كيف كانت تجربتك؟", thanks: "شكراً على تقييمك!",
    close: "إغلاق", back: "رجوع", attach: "إرفاق ملف", powered: "مدعوم من Hollr", ai: "مساعد ذكي", failed: "لم تُرسل. اضغط لإعادة المحاولة.",
    offline_notice: "الفريق غير متاح الآن. اترك رسالة وسنرد عليك عبر البريد.", today: "اليوم", error: "حدث خطأ ما", big: "الحد الأقصى لحجم الملف 25 ميجابايت",
    thread: "المحادثة", remove: "إزالة", typing: "يكتب الآن" },
};
const t = (k) => (T[locale] || T.en)[k] || T.en[k];

// Messages from the server are English; the Arabic ones live in the app's
// dictionary, fetched only when there is an error to show.
async function serverError(data) {
  if (locale === "ar") {
    try { return (await import("/assets/js/i18n.js")).arabicMessage(data) || t("error"); } catch {}
  }
  return data.error || t("error");
}

const state = { cfg: null, contact: null, convId: "", messages: [], view: "home", typing: false, pending: [], articles: [], sending: false, rated: {} };
const root = document.getElementById("w");
let ws = null, typingTimer = null, lastTypingSent = 0;

function h(tag, attrs, ...kids) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v == null || v === false) continue;
    if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
    else if (k === "class") el.className = v;
    else el.setAttribute(k, v === true ? "" : v);
  }
  for (const k of kids.flat()) if (k != null && k !== false) el.append(k.nodeType ? k : document.createTextNode(String(k)));
  return el;
}
const svg = (path, size = 18) => { const s = document.createElementNS("http://www.w3.org/2000/svg", "svg"); s.setAttribute("width", size); s.setAttribute("height", size); s.setAttribute("viewBox", "0 0 24 24"); s.setAttribute("aria-hidden", "true"); s.innerHTML = path; return s; };
const icons = {
  close: '<path d="M6 6l12 12M18 6 6 18" stroke="currentColor" stroke-width="2.2" stroke-linecap="round"/>',
  back: '<path d="M15 5l-7 7 7 7" stroke="currentColor" stroke-width="2.2" fill="none" stroke-linecap="round" stroke-linejoin="round"/>',
  send: '<path d="M4 12 20 4l-5 16-3-7-8-1Z" fill="currentColor"/>',
  clip: '<path d="M20 11.5 12 19.5a5 5 0 0 1-7-7l8.5-8.5a3.3 3.3 0 0 1 4.7 4.7L9.6 17.3a1.7 1.7 0 0 1-2.4-2.4L15 7" stroke="currentColor" stroke-width="1.8" fill="none" stroke-linecap="round"/>',
  search: '<circle cx="11" cy="11" r="6.5" stroke="currentColor" stroke-width="2" fill="none"/><path d="m20 20-4-4" stroke="currentColor" stroke-width="2" stroke-linecap="round"/>',
  arrow: '<path d="M5 12h14M13 6l6 6-6 6" stroke="currentColor" stroke-width="2.2" fill="none" stroke-linecap="round" stroke-linejoin="round"/>',
};

async function api(path, opts = {}) {
  const res = await fetch(`/api/widget/${encodeURIComponent(inbox)}${path}`, {
    method: opts.method || "GET",
    headers: { "Content-Type": "application/json", "X-Visitor-Token": token, "X-Hollr": "1" },
    body: opts.body ? JSON.stringify(opts.body) : undefined,
  });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(await serverError(data));
  return data;
}

function post(msg) { try { parent.postMessage({ hollr: msg.type, ...msg.data }, hostOrigin); } catch {} }

function setDir() {
  const conv = state.convLang;
  const rtl = locale === "ar" || (conv && conv.startsWith("ar"));
  document.documentElement.dir = rtl ? "rtl" : "ltr";
  document.documentElement.lang = locale;
}

async function boot() {
  try {
    const sess = await api("/session", { method: "POST", body: { token, language: locale, ...(user ? { user_id: user.id, user_hash: user.hash, name: user.name, email: user.email } : {}) } });
    token = sess.token; post({ type: "token", data: { token } });
    state.cfg = sess.inbox; state.contact = sess.contact; state.convId = sess.conversation_id;
    document.documentElement.style.setProperty("--brand", state.cfg.color || "#1B1F3B");
    if (state.convId) await loadMessages();
    connect();
  } catch (e) {
    root.replaceChildren(h("div", { class: "notice", style: "padding:40px" }, e.message));
    return;
  }
  setDir();
  render();
}

async function loadMessages() {
  const d = await api("/messages");
  if (d.conversation) { state.convId = d.conversation.id; state.convLang = d.conversation.language; state.aiActive = d.conversation.ai_active; }
  state.messages = d.messages || [];
}

function connect() {
  const proto = location.protocol === "https:" ? "wss" : "ws";
  ws = new WebSocket(`${proto}://${location.host}/api/widget/${encodeURIComponent(inbox)}/ws?token=${encodeURIComponent(token)}`);
  ws.onopen = () => { if (state.convId) ws.send(JSON.stringify({ type: "watch", conversation_id: state.convId })); };
  ws.onmessage = (e) => {
    const ev = JSON.parse(e.data);
    if (ev.type === "message.created" && ev.data.message && ev.data.conversation?.id === state.convId) {
      const m = ev.data.message;
      if (m.kind !== "incoming" && m.kind !== "outgoing") return;
      if (state.messages.some((x) => x.id === m.id)) return;
      if (m.kind === "incoming") {
        const tmp = state.messages.findIndex((x) => String(x.id).startsWith("tmp") && x.content === m.content);
        if (tmp >= 0) { state.messages[tmp] = m; renderThread(); return; }
      }
      state.messages.push({ ...m, csat_token: m.meta?.csat_token, sender_name: m.sender_type === "system" ? "" : m.sender_name });
      state.typing = false;
      if (m.kind === "outgoing") post({ type: "unread", data: { count: 1 } });
      if (state.view === "chat") renderThread(true); else render();
    }
    if (ev.type === "conversation.updated" && ev.data.conversation?.id === state.convId) {
      state.convLang = ev.data.conversation.language; state.aiActive = ev.data.conversation.ai_active; setDir();
    }
    if (ev.type === "typing" && ev.data.conversation_id === state.convId) {
      state.typing = ev.data.typing; clearTimeout(typingTimer);
      if (state.typing) typingTimer = setTimeout(() => { state.typing = false; renderThread(); }, 8000);
      if (state.view === "chat") renderThread(true);
    }
  };
  ws.onclose = () => setTimeout(connect, 3000);
}

function header(showBack) {
  const c = state.cfg;
  const greet = locale === "ar" && c.greeting_ar ? c.greeting_ar : c.greeting;
  return h("div", { class: "head" },
    showBack ? h("button", { class: "icon", "aria-label": t("back"), onclick: () => { state.view = "home"; render(); } }, svg(icons.back)) : null,
    h("div", { class: "who" },
      h("h1", {}, c.workspace || c.name),
      h("p", {}, h("span", { class: "live" + (c.online ? "" : " away"), "aria-hidden": "true" }), c.online ? t("online") : t("offline"))),
    h("button", { class: "icon", "aria-label": t("close"), onclick: () => post({ type: "close", data: {} }) }, svg(icons.close)));
}

function render() {
  if (!state.cfg) return;
  if (state.view === "chat") return renderChat();
  if (state.view === "form") return renderForm();
  const c = state.cfg;
  const greet = (locale === "ar" && c.greeting_ar) ? c.greeting_ar : (c.greeting || "Hi there 👋");
  const hasConv = !!state.convId && state.messages.length > 0;
  const last = state.messages[state.messages.length - 1];
  const search = h("input", { type: "search", placeholder: t("search"), "aria-label": t("search"), oninput: (e) => searchArticles(e.target.value) });
  const arts = h("div", { class: "arts" });
  root.replaceChildren(
    header(false),
    h("div", { class: "home" },
      h("p", { class: "greet" }, greet),
      h("button", { class: "start", onclick: startChat },
        h("span", {}, hasConv ? t("continue") : t("start"), h("small", {}, hasConv && last ? truncate(last.content, 60) : t("start_sub"))),
        h("span", { class: "go" }, svg(icons.arrow))),
      c.show_articles ? h("div", { class: "card", style: "margin-top:12px" }, h("label", { class: "search" }, svg(icons.search), search), arts) : null),
    h("div", { class: "foot" }, t("powered")));
  if (c.show_articles) { state.artBox = arts; searchArticles(""); }
}

let artSeq = 0;
async function searchArticles(q) {
  const seq = ++artSeq;
  try {
    const list = await api(`/articles?locale=${locale}&q=${encodeURIComponent(q)}`);
    if (seq !== artSeq || !state.artBox) return;
    state.artBox.replaceChildren(...list.map((a) => h("a", { href: a.url, target: "_blank", rel: "noopener" }, h("b", {}, a.title), a.snippet ? h("small", {}, a.snippet) : null)));
  } catch {}
}

function startChat() {
  const needEmail = state.cfg.ask_email && !state.contact.email && !state.convId;
  state.view = needEmail ? "form" : "chat";
  render();
}

function renderForm() {
  const err = h("div", { class: "err", role: "alert" });
  const name = h("input", { id: "n", autocomplete: "name", value: state.contact.name || "" });
  const email = h("input", { id: "e", type: "email", autocomplete: "email", required: true });
  const form = h("form", { class: "form", onsubmit: async (e) => {
      e.preventDefault(); err.textContent = "";
      try {
        const s = await api("/session", { method: "POST", body: { token, name: name.value, email: email.value, language: locale } });
        await adoptSession(s); state.view = "chat"; render();
      } catch (x) { err.textContent = x.message; }
    } },
    !state.cfg.online ? h("p", { class: "notice", style: "text-align:start;padding:0" }, state.cfg.offline_message || t("offline_notice")) : null,
    h("label", { for: "n" }, t("name")), name,
    h("label", { for: "e" }, t("email")), email,
    h("p", { style: "font-size:12px;color:var(--muted);margin:4px 0 0" }, t("email_hint")),
    h("button", { class: "primary" }, t("go")), err);
  root.replaceChildren(header(true), form, h("div", { class: "foot" }, t("powered")));
  setTimeout(() => (state.contact.name ? email : name).focus(), 30);
}

let threadEl, composeEl;
function renderChat() {
  threadEl = h("div", { class: "thread", role: "log", "aria-label": t("thread") });
  const ta = h("textarea", { rows: "1", placeholder: t("type"), "aria-label": t("type"),
    oninput: (e) => { autosize(e.target); sendBtn.disabled = !e.target.value.trim() && !state.pending.length; sendTyping(e.target.value); },
    onkeydown: (e) => { if (e.key === "Enter" && !e.shiftKey && !e.isComposing) { e.preventDefault(); send(ta); } } });
  const file = h("input", { type: "file", hidden: true, onchange: (e) => upload(e.target.files[0]) });
  const sendBtn = h("button", { class: "send", "aria-label": t("send"), disabled: true, onclick: () => send(ta) }, svg(icons.send));
  state.sendBtn = sendBtn;
  composeEl = h("div", {}, h("div", { class: "pending" }), h("div", { class: "compose" },
    h("button", { class: "clip", "aria-label": t("attach"), onclick: () => file.click() }, svg(icons.clip, 20)), file, ta, sendBtn));
  root.replaceChildren(header(true), threadEl, composeEl, h("div", { class: "foot" }, t("powered")));
  renderThread(true);
  renderPending();
  ta.focus();
}

function renderThread(scroll) {
  if (!threadEl) return;
  const c = state.cfg;
  const greet = (locale === "ar" && c.greeting_ar) ? c.greeting_ar : c.greeting;
  const items = [];
  if (greet) items.push(h("div", { class: "msg out" }, h("div", { class: "n" }, c.workspace), h("div", { class: "b" }, greet)));
  let lastSender = "";
  for (const m of state.messages) {
    if (m.csat_token) { items.push(csatCard(m)); lastSender = ""; continue; }
    const mine = m.kind === "incoming";
    const who = mine ? "me" : (m.sender_name || c.workspace) + m.sender_type;
    const label = !mine && who !== lastSender ? (m.sender_type === "bot" ? `${m.sender_name || c.workspace} · ${t("ai")}` : (m.sender_name || c.workspace)) : null;
    lastSender = who;
    const bubble = h("div", { class: "msg " + (mine ? "in" : "out") },
      label ? h("div", { class: "n" }, label) : null,
      m.content ? h("div", { class: "b" }, linkify(m.content)) : null,
      ...(m.attachments || []).map(attachment),
      m._failed ? h("button", { class: "t", style: "border:0;background:none;color:#B42318;cursor:pointer", onclick: () => retry(m) }, t("failed")) : null);
    items.push(bubble);
  }
  if (state.typing) items.push(h("div", { class: "typing", "aria-label": t("typing") }, h("i"), h("i"), h("i")));
  threadEl.replaceChildren(...items);
  if (scroll) threadEl.scrollTop = threadEl.scrollHeight;
}

function csatCard(m) {
  const done = state.rated[m.csat_token];
  if (done) return h("div", { class: "csat" }, "★".repeat(done), h("div", {}, t("thanks")));
  const stars = [1, 2, 3, 4, 5].map((n) => h("button", { "aria-label": `${n}/5`, onclick: async () => {
    try { await api("/csat", { method: "POST", body: { token: m.csat_token, rating: n } }); state.rated[m.csat_token] = n; renderThread(); } catch {}
  } }, "★"));
  return h("div", { class: "csat" }, h("b", {}, t("rate")), h("div", { class: "st" }, stars));
}

function attachment(a) {
  if (a.mime?.startsWith("image/")) return h("a", { class: "att", href: a.url, target: "_blank", rel: "noopener" }, h("img", { src: a.url, alt: a.filename }));
  return h("a", { class: "att file", href: a.url + "&download=1", target: "_blank", rel: "noopener" }, "📎 " + a.filename);
}

function linkify(text) {
  const frag = document.createDocumentFragment();
  const re = /(https?:\/\/[^\s<]+[^\s<.,;:!?)\]'"])/g;
  let last = 0, m;
  while ((m = re.exec(text))) {
    frag.append(text.slice(last, m.index));
    frag.append(h("a", { href: m[1], target: "_blank", rel: "noopener nofollow" }, m[1]));
    last = m.index + m[1].length;
  }
  frag.append(text.slice(last));
  return frag;
}

function autosize(el) { el.style.height = "auto"; el.style.height = Math.min(el.scrollHeight, 120) + "px"; }
function truncate(s, n) { s = (s || "").replace(/\s+/g, " "); return s.length > n ? s.slice(0, n - 1) + "…" : s; }

function sendTyping(text) {
  if (!ws || ws.readyState !== 1 || !state.convId) return;
  const now = Date.now();
  if (now - lastTypingSent < 1500 && text) return;
  lastTypingSent = now;
  ws.send(JSON.stringify({ type: "typing", conversation_id: state.convId, typing: !!text, text }));
}

async function upload(file) {
  if (!file) return;
  if (file.size > 25 * 1024 * 1024) { alert(t("big")); return; }
  const fd = new FormData(); fd.append("file", file);
  try {
    const res = await fetch(`/api/widget/${encodeURIComponent(inbox)}/uploads`, { method: "POST", headers: { "X-Visitor-Token": token, "X-Hollr": "1" }, body: fd });
    const at = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(await serverError(at));
    state.pending.push(at); renderPending(); state.sendBtn.disabled = false;
  } catch (e) { alert(e.message); }
}

function renderPending() {
  const box = composeEl?.querySelector(".pending");
  if (!box) return;
  box.replaceChildren(...state.pending.map((a, i) => h("span", { class: "chip" }, a.filename,
    h("button", { "aria-label": t("remove"), onclick: () => { state.pending.splice(i, 1); renderPending(); } }, "×"))));
}

async function send(ta) {
  const content = ta.value.trim();
  if ((!content && !state.pending.length) || state.sending) return;
  state.sending = true;
  const atts = state.pending.map((a) => a.id);
  const temp = { id: "tmp" + Date.now(), kind: "incoming", content, attachments: state.pending.slice(), _atts: atts };
  state.messages.push(temp); state.pending = []; ta.value = ""; autosize(ta); renderPending(); renderThread(true);
  sendTyping("");
  try {
    const r = await api("/messages", { method: "POST", body: { content, attachments: atts } });
    const idx = state.messages.indexOf(temp);
    if (r.message && idx >= 0) {
      if (state.messages.some((x) => x.id === r.message.id)) state.messages.splice(idx, 1);
      else state.messages[idx] = r.message;
    }
    if (r.conversation_id && r.conversation_id !== state.convId) {
      state.convId = r.conversation_id;
      ws?.readyState === 1 && ws.send(JSON.stringify({ type: "watch", conversation_id: state.convId }));
    }
  } catch { temp._failed = true; }
  state.sending = false;
  renderThread(true);
}

async function retry(m) {
  state.messages.splice(state.messages.indexOf(m), 1);
  const ta = composeEl.querySelector("textarea"); ta.value = m.content; send(ta);
}

// The server may hand back a different token (for example when a signed-in
// user replaces an anonymous visitor); switch to it and reload that history.
async function adoptSession(s) {
  state.contact = s.contact;
  if (s.token === token) return;
  token = s.token; post({ type: "token", data: { token } });
  state.convId = s.conversation_id; state.messages = [];
  if (state.convId) await loadMessages();
  if (ws) { ws.onclose = null; ws.close(); }
  connect();
  render();
}

window.addEventListener("message", async (e) => {
  if (e.source !== window.parent || !e.data || !e.data.hollr) return;
  if (e.data.hollr === "opened" && state.view === "chat") composeEl?.querySelector("textarea")?.focus();
  if (e.data.hollr === "identify" && e.data.user) {
    user = e.data.user;
    try { await adoptSession(await api("/session", { method: "POST", body: { token, user_id: user.id, user_hash: user.hash, name: user.name, email: user.email } })); } catch {}
  }
});

boot();
