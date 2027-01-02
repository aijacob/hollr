// Small DOM toolkit: hyperscript, icons, toasts, modals, menus, formatting.
import { AR, arabicMessage } from "./i18n.js";

export let lang = "en";
export function setLang(l) {
  lang = l === "ar" ? "ar" : "en";
  document.documentElement.lang = lang;
  document.documentElement.dir = lang === "ar" ? "rtl" : "ltr";
}
export const t = (s, vars) => {
  let out = lang === "ar" ? (AR[s] || s) : s;
  if (vars) for (const [k, v] of Object.entries(vars)) out = out.replaceAll("{" + k + "}", v);
  return out;
};

// serverText gives a message from the server in the interface language.
export const serverText = (data, key = "error") => (lang === "ar" ? arabicMessage(data, key) : data?.[key]) || "";

export function h(tag, attrs, ...kids) {
  const [name, ...classes] = tag.split(".");
  const el = document.createElement(name || "div");
  if (classes.length) el.className = classes.join(" ");
  if (attrs && (attrs.nodeType || typeof attrs !== "object" || Array.isArray(attrs))) { kids.unshift(attrs); attrs = null; }
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v == null || v === false) continue;
    if (k.startsWith("on") && typeof v === "function") el.addEventListener(k.slice(2).toLowerCase(), v);
    else if (k === "class") el.className = (el.className ? el.className + " " : "") + v;
    else if (k === "style" && typeof v === "object") Object.assign(el.style, v);
    else if (k === "value" || k === "checked" || k === "selected" || k === "disabled" || k === "indeterminate") el[k] = v;
    else if (k === "html") el.innerHTML = v;
    else if (k === "ref") v(el);
    else el.setAttribute(k, v === true ? "" : v);
  }
  append(el, kids);
  return el;
}
function append(el, kids) {
  for (const k of kids) {
    if (k == null || k === false || k === true) continue;
    if (Array.isArray(k)) append(el, k);
    else el.append(k.nodeType ? k : document.createTextNode(String(k)));
  }
}
export const mount = (el, ...kids) => { el.replaceChildren(); append(el, kids); return el; };

const P = {
  inbox: '<path d="M3 13h5l2 3h4l2-3h5M5.5 5h13l2.5 8v5a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-5l2.5-8Z"/>',
  user: '<circle cx="12" cy="8" r="4"/><path d="M4 20c1.5-4 4.5-6 8-6s6.5 2 8 6"/>',
  users: '<circle cx="9" cy="8" r="3.5"/><path d="M2.5 19c1-3.5 3.5-5 6.5-5s5.5 1.5 6.5 5"/><path d="M16 4.5a3.5 3.5 0 0 1 0 7M18 14c2 .6 3.3 2.2 4 5"/>',
  chart: '<path d="M4 20V10M10 20V4M16 20v-7M22 20H2"/>',
  book: '<path d="M4 4.5A1.5 1.5 0 0 1 5.5 3H20v16H5.5A1.5 1.5 0 0 0 4 20.5v-16Z"/><path d="M4 20.5A1.5 1.5 0 0 0 5.5 22H20"/>',
  gear: '<circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.6 1.6 0 0 0 .3 1.8l.1.1a2 2 0 1 1-2.8 2.8l-.1-.1a1.6 1.6 0 0 0-2.7 1.1v.3a2 2 0 1 1-4 0v-.1a1.6 1.6 0 0 0-2.7-1.2l-.1.1a2 2 0 1 1-2.8-2.8l.1-.1a1.6 1.6 0 0 0-1.1-2.7H3a2 2 0 1 1 0-4h.1a1.6 1.6 0 0 0 1.2-2.7l-.1-.1a2 2 0 1 1 2.8-2.8l.1.1a1.6 1.6 0 0 0 2.7-1.1V3a2 2 0 1 1 4 0v.1a1.6 1.6 0 0 0 2.7 1.2l.1-.1a2 2 0 1 1 2.8 2.8l-.1.1a1.6 1.6 0 0 0 1.1 2.7h.3a2 2 0 1 1 0 4h-.1a1.6 1.6 0 0 0-1.4 1.2Z"/>',
  search: '<circle cx="11" cy="11" r="7"/><path d="m21 21-5-5"/>',
  bell: '<path d="M6 8a6 6 0 1 1 12 0c0 7 3 8 3 8H3s3-1 3-8M10 20a2 2 0 0 0 4 0"/>',
  send: '<path d="M4 12 20 4l-5 16-3-7-8-1Z"/>',
  clip: '<path d="M20 11.5 12 19.5a5 5 0 0 1-7-7l8.5-8.5a3.3 3.3 0 0 1 4.7 4.7L9.6 17.3a1.7 1.7 0 0 1-2.4-2.4L15 7"/>',
  check: '<path d="m5 12 5 5 9-10"/>',
  x: '<path d="M6 6l12 12M18 6 6 18"/>',
  plus: '<path d="M12 5v14M5 12h14"/>',
  clock: '<circle cx="12" cy="12" r="9"/><path d="M12 7v5l3 2"/>',
  moon: '<path d="M20 14.5A8 8 0 1 1 9.5 4a6.5 6.5 0 0 0 10.5 10.5Z"/>',
  flag: '<path d="M5 21V4M5 4h11l-2 4 2 4H5"/>',
  tag: '<path d="M3 12V4a1 1 0 0 1 1-1h8l9 9-9 9-9-9Z"/><circle cx="8" cy="8" r="1.5"/>',
  sparkle: '<path d="M12 3l1.8 5.2L19 10l-5.2 1.8L12 17l-1.8-5.2L5 10l5.2-1.8L12 3ZM19 16l.8 2.2L22 19l-2.2.8L19 22l-.8-2.2L16 19l2.2-.8L19 16Z"/>',
  translate: '<path d="M4 5h9M8.5 3v2M6 5c.5 3 3 6 6 7M11 5c-.5 3-3 6-6.5 7.5"/><path d="m12 21 4.5-10 4.5 10M13.5 18h6"/>',
  note: '<path d="M5 3h10l4 4v14H5V3Z"/><path d="M15 3v4h4M8.5 12h7M8.5 16h5"/>',
  dots: '<circle cx="5" cy="12" r="1.3"/><circle cx="12" cy="12" r="1.3"/><circle cx="19" cy="12" r="1.3"/>',
  chevron: '<path d="m9 6 6 6-6 6"/>',
  down: '<path d="m6 9 6 6 6-6"/>',
  mail: '<rect x="3" y="5" width="18" height="14" rx="2"/><path d="m3.5 6.5 8.5 7 8.5-7"/>',
  chat: '<path d="M4 5.5A2.5 2.5 0 0 1 6.5 3h11A2.5 2.5 0 0 1 20 5.5v8a2.5 2.5 0 0 1-2.5 2.5H10l-4.2 3.6c-.5.4-1.3.1-1.3-.6V16A2.5 2.5 0 0 1 4 13.5v-8Z"/>',
  whatsapp: '<path d="M4 20l1.3-4.2A8 8 0 1 1 8.4 18.7L4 20Z"/><path d="M9 9.5c.3 2.2 2.3 4.2 4.5 4.5l1.2-1.2 2 1-.5 1.5c-3.8.3-8-3.9-7.7-7.7L10 7.1l1 2-1.2 1.2"/>',
  instagram: '<rect x="3.5" y="3.5" width="17" height="17" rx="5"/><circle cx="12" cy="12" r="4"/><circle cx="17.2" cy="6.8" r=".8"/>',
  messenger: '<path d="M12 3c5 0 9 3.7 9 8.4S17 19.8 12 19.8c-.9 0-1.8-.1-2.6-.4L5 21l.7-3.6A8.1 8.1 0 0 1 3 11.4C3 6.7 7 3 12 3Z"/><path d="m7.5 13.5 3-3 2.5 2 3.5-3"/>',
  telegram: '<path d="M21 4 3 11l6 2 2 6 3-4 5 4 2-15Z"/><path d="m9 13 8-6"/>',
  api: '<path d="M8 6 3 12l5 6M16 6l5 6-5 6M14 4l-4 16"/>',
  bolt: '<path d="M13 2 4 14h7l-1 8 9-12h-7l1-8Z"/>',
  lock: '<rect x="4" y="10" width="16" height="11" rx="2"/><path d="M8 10V7a4 4 0 1 1 8 0v3"/>',
  logout: '<path d="M15 4h3a2 2 0 0 1 2 2v12a2 2 0 0 1-2 2h-3M10 16l-4-4 4-4M6 12h10"/>',
  trash: '<path d="M4 7h16M9 7V4h6v3M6 7l1 13h10l1-13"/>',
  edit: '<path d="M4 20h4L19 9l-4-4L4 16v4Z"/>',
  copy: '<rect x="8" y="8" width="12" height="12" rx="2"/><path d="M16 8V5a1 1 0 0 0-1-1H5a1 1 0 0 0-1 1v10a1 1 0 0 0 1 1h3"/>',
  merge: '<path d="M6 3v6a6 6 0 0 0 6 6h6M18 15l-3-3M18 15l-3 3M6 21v-4"/>',
  external: '<path d="M14 4h6v6M20 4l-9 9M18 14v5a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1h5"/>',
  refresh: '<path d="M20 11a8 8 0 0 0-14.6-4.5L4 8M4 4v4h4M4 13a8 8 0 0 0 14.6 4.5L20 16M20 20v-4h-4"/>',
  sidebar: '<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M15 4v16"/>',
  globe: '<circle cx="12" cy="12" r="9"/><path d="M3 12h18M12 3c2.5 3 2.5 15 0 18M12 3c-2.5 3-2.5 15 0 18"/>',
  shield: '<path d="M12 3 4 6v6c0 5 3.5 8 8 9 4.5-1 8-4 8-9V6l-8-3Z"/>',
  key: '<circle cx="8" cy="15" r="4"/><path d="m11 12 9-9M17 6l3 3M15 8l2 2"/>',
};
export function icon(name, size = 18, extra = "") {
  const s = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  s.setAttribute("viewBox", "0 0 24 24"); s.setAttribute("width", size); s.setAttribute("height", size);
  s.setAttribute("fill", "none"); s.setAttribute("stroke", "currentColor"); s.setAttribute("stroke-width", "1.8");
  s.setAttribute("stroke-linecap", "round"); s.setAttribute("stroke-linejoin", "round"); s.setAttribute("aria-hidden", "true");
  if (extra) s.setAttribute("class", extra);
  s.innerHTML = P[name] || P.dots;
  return s;
}
export const channelName = (ch) => t({ livechat: "Website chat", email: "Email", whatsapp: "WhatsApp", instagram: "Instagram", messenger: "Messenger", telegram: "Telegram", api: "API" }[ch] || ch);
export const channelIcon = (ch, size = 16) => icon({ livechat: "chat", email: "mail", whatsapp: "whatsapp", instagram: "instagram", messenger: "messenger", telegram: "telegram", api: "api" }[ch] || "chat", size);

// A contact's identities are stored per channel, and per Page or account
// where the same id can mean different people ("messenger:<page id>").
export const identityChannel = (c) => c.split(":")[0].replace("livechat_user", "livechat").replace("email_unverified", "email");
export const identityName = (c) => channelName(identityChannel(c)) + (c === "livechat_user" ? " (" + t("signed in") + ")" : c.startsWith("email_unverified") ? " (" + t("not verified") + ")" : "");

// ---- toasts ----
let toastBox;
export function toast(msg, kind = "info") {
  if (!toastBox) { toastBox = h("div.toasts", { role: "status", "aria-live": "polite" }); document.body.append(toastBox); }
  const el = h("div.toast." + kind, msg);
  toastBox.append(el);
  setTimeout(() => { el.classList.add("out"); setTimeout(() => el.remove(), 250); }, kind === "error" ? 6000 : 3200);
}

// ---- modal ----
export function modal(title, body, { actions = [], wide = false, onClose } = {}) {
  const prev = document.activeElement;
  const close = () => { wrap.remove(); document.removeEventListener("keydown", esc); prev?.focus?.(); onClose?.(); };
  const esc = (e) => { if (e.key === "Escape") close(); };
  const box = h("div.modal" + (wide ? ".wide" : ""), { role: "dialog", "aria-modal": "true", "aria-label": title },
    h("div.modal-head", h("h2", title), h("button.iconbtn", { "aria-label": t("Close"), onclick: close }, icon("x"))),
    h("div.modal-body", body),
    actions.length ? h("div.modal-foot", actions.map((a) => h("button.btn" + (a.primary ? ".primary" : "") + (a.danger ? ".danger" : ""), {
      onclick: async (e) => { const b = e.currentTarget; b.disabled = true; try { const r = await a.onClick?.(close); if (r !== false && a.close !== false) close(); } catch (x) { toast(x.message, "error"); } finally { b.disabled = false; } },
    }, a.label))) : null);
  const wrap = h("div.overlay", { onmousedown: (e) => { if (e.target === wrap) close(); } }, box);
  document.body.append(wrap);
  document.addEventListener("keydown", esc);
  setTimeout(() => (box.querySelector("[autofocus], input, textarea, select") || box.querySelector("button"))?.focus(), 20);
  return { close, box };
}

export function confirmDialog(title, text, { danger = true, label = t("Delete") } = {}) {
  return new Promise((res) => {
    let done = false;
    modal(title, h("p", text), {
      onClose: () => { if (!done) res(false); },
      actions: [{ label: t("Cancel"), onClick: () => {} }, { label, danger, primary: !danger, onClick: () => { done = true; res(true); } }],
    });
  });
}

// ---- menus / popovers ----
let openMenu;
export function menu(anchor, items, { width } = {}) {
  closeMenu();
  const el = h("div.menu", { role: "menu", style: width ? { width: width + "px" } : null });
  for (const it of items) {
    if (it === "-") { el.append(h("div.menu-sep")); continue; }
    if (it.header) { el.append(h("div.menu-head", it.header)); continue; }
    if (it.node) { el.append(it.node); continue; }
    el.append(h("button.menu-item" + (it.active ? ".active" : "") + (it.danger ? ".danger" : ""), { role: "menuitem", onclick: () => { closeMenu(); it.onClick?.(); } },
      it.icon ? (typeof it.icon === "string" ? icon(it.icon, 16) : it.icon) : null, h("span", it.label), it.hint ? h("kbd", it.hint) : null, it.active ? icon("check", 14, "tick") : null));
  }
  document.body.append(el);
  const r = anchor.getBoundingClientRect();
  const rtl = document.documentElement.dir === "rtl";
  const w = el.offsetWidth, hgt = el.offsetHeight;
  let left = rtl ? r.right - w : r.left;
  left = Math.max(8, Math.min(left, innerWidth - w - 8));
  let top = r.bottom + 6;
  if (top + hgt > innerHeight - 8) top = Math.max(8, r.top - hgt - 6);
  Object.assign(el.style, { left: left + "px", top: top + "px" });
  openMenu = el;
  setTimeout(() => {
    document.addEventListener("mousedown", outside);
    document.addEventListener("keydown", menuKeys);
    (el.querySelector("input") || el.querySelector(".menu-item"))?.focus();
  });
  return el;
}
function outside(e) { if (openMenu && !openMenu.contains(e.target)) closeMenu(); }
function menuKeys(e) {
  if (!openMenu) return;
  if (e.key === "Escape") { closeMenu(); return; }
  if (e.key === "ArrowDown" || e.key === "ArrowUp") {
    const items = [...openMenu.querySelectorAll(".menu-item")];
    const i = items.indexOf(document.activeElement);
    items[(i + (e.key === "ArrowDown" ? 1 : -1) + items.length) % items.length]?.focus();
    e.preventDefault();
  }
}
export function closeMenu() {
  openMenu?.remove(); openMenu = null;
  document.removeEventListener("mousedown", outside); document.removeEventListener("keydown", menuKeys);
}

// A filterable picker built on menu().
export function picker(anchor, options, onPick, { placeholder = t("Search…"), current } = {}) {
  const list = h("div.picker-list");
  const input = h("input.picker-input", { placeholder, "aria-label": placeholder });
  const draw = () => {
    const q = input.value.toLowerCase();
    mount(list, options.filter((o) => !q || o.label.toLowerCase().includes(q)).slice(0, 60).map((o) =>
      h("button.menu-item" + (o.value === current ? ".active" : ""), { role: "menuitem", onclick: () => { closeMenu(); onPick(o.value, o); } },
        o.icon || null, h("span", o.label), o.hint ? h("small.muted", o.hint) : null, o.value === current ? icon("check", 14, "tick") : null)));
  };
  input.addEventListener("input", draw);
  input.addEventListener("keydown", (e) => { if (e.key === "Enter") list.querySelector(".menu-item")?.click(); });
  draw();
  menu(anchor, [{ node: input }, { node: list }], { width: 260 });
}

// ---- formatting ----
export function ago(ms) {
  if (!ms) return "";
  const s = Math.max(0, (Date.now() - ms) / 1000);
  const rtf = new Intl.RelativeTimeFormat(lang, { numeric: "auto", style: "narrow" });
  if (s < 45) return t("now");
  if (s < 3600) return rtf.format(-Math.round(s / 60), "minute");
  if (s < 86400) return rtf.format(-Math.round(s / 3600), "hour");
  if (s < 86400 * 7) return rtf.format(-Math.round(s / 86400), "day");
  return new Date(ms).toLocaleDateString(lang, { day: "numeric", month: "short" });
}
export const fmtTime = (ms) => new Date(ms).toLocaleTimeString(lang, { hour: "numeric", minute: "2-digit" });
export const fmtDate = (ms) => new Date(ms).toLocaleDateString(lang, { day: "numeric", month: "short", year: "numeric" });
export const fmtDateTime = (ms) => new Date(ms).toLocaleString(lang, { day: "numeric", month: "short", hour: "numeric", minute: "2-digit" });
export function duration(mins) {
  if (!mins) return "—";
  if (mins < 1) return Math.round(mins * 60) + t("s");
  if (mins < 60) return Math.round(mins) + t("m");
  if (mins < 60 * 48) return (mins / 60).toFixed(mins < 600 ? 1 : 0) + t("h");
  return Math.round(mins / 1440) + t("d");
}
export function until(ms) {
  const diff = ms - Date.now();
  const sign = diff < 0 ? "-" : "";
  const m = Math.abs(diff) / 60000;
  return sign + duration(m);
}
export function initials(name) {
  const p = (name || "?").trim().split(/\s+/);
  return ((p[0]?.[0] || "") + (p.length > 1 ? p[p.length - 1][0] : "")).toUpperCase() || "?";
}
const palette = ["#3B4A8F", "#0F8B8D", "#8B5A2B", "#7A3E9D", "#2F6B3B", "#A33B4B", "#4E6E8E", "#9A6B00"];
export function avatar(name, src, size = 28) {
  if (src && /^(https:\/\/|\/files\/|data:image\/(png|jpeg|gif|webp);)/i.test(src)) return h("img.avatar", { src, alt: "", width: size, height: size, style: { width: size + "px", height: size + "px" } });
  let hash = 0; for (const c of name || "?") hash = (hash * 31 + c.charCodeAt(0)) >>> 0;
  return h("span.avatar", { "aria-hidden": "true", style: { width: size + "px", height: size + "px", background: palette[hash % palette.length], fontSize: Math.round(size * 0.4) + "px" } }, initials(name));
}

export function linkify(text) {
  const frag = document.createDocumentFragment();
  const re = /(https?:\/\/[^\s<]+[^\s<.,;:!?)\]'"])|(@[\p{L}\p{N}_.-]+)/gu;
  let last = 0, m;
  while ((m = re.exec(text))) {
    frag.append(text.slice(last, m.index));
    if (m[1]) frag.append(h("a", { href: m[1], target: "_blank", rel: "noopener nofollow" }, m[1]));
    else frag.append(h("span.mention", m[2]));
    last = m.index + m[0].length;
  }
  frag.append(text.slice(last));
  return frag;
}

// Minimal Markdown preview (headings, bold, italics, code, links, lists).
export function miniMarkdown(src) {
  const esc = (s) => s.replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[c]));
  const inline = (s) => esc(s).replace(/`([^`]+)`/g, "<code>$1</code>").replace(/\*\*([^*]+)\*\*/g, "<b>$1</b>").replace(/\*([^*]+)\*/g, "<i>$1</i>")
    .replace(/\[([^\]]+)\]\((https?:\/\/[^)\s]+)\)/g, '<a href="$2" target="_blank" rel="noopener">$1</a>');
  let out = "", inList = false;
  for (const line of src.split("\n")) {
    const l = line.trimEnd();
    if (/^\s*[-*] /.test(l)) { if (!inList) { out += "<ul>"; inList = true; } out += "<li>" + inline(l.replace(/^\s*[-*] /, "")) + "</li>"; continue; }
    if (inList) { out += "</ul>"; inList = false; }
    const hm = l.match(/^(#{1,3}) (.*)/);
    if (hm) out += `<h${hm[1].length + 1}>${inline(hm[2])}</h${hm[1].length + 1}>`;
    else if (l.startsWith("> ")) out += "<blockquote>" + inline(l.slice(2)) + "</blockquote>";
    else if (l) out += "<p>" + inline(l) + "</p>";
  }
  if (inList) out += "</ul>";
  return out;
}

export function debounce(fn, ms = 250) { let tm; return (...a) => { clearTimeout(tm); tm = setTimeout(() => fn(...a), ms); }; }

export function field(label, input, hint) {
  const id = input.id || "f" + Math.random().toString(36).slice(2, 8);
  input.id = id;
  return h("div.field", h("label", { for: id }, label), input, hint ? h("p.hint", hint) : null);
}
export function toggle(label, checked, onChange, hint) {
  const id = "t" + Math.random().toString(36).slice(2, 8);
  const inp = h("input", { type: "checkbox", id, checked: !!checked, role: "switch", onchange: (e) => onChange(e.target.checked) });
  return h("div.toggle-row", h("label.switch", { for: id }, inp, h("span.track", h("span.knob"))), h("div", h("label", { for: id }, label), hint ? h("p.hint", hint) : null));
}
export function select(options, value, onChange, attrs = {}) {
  return h("select", { ...attrs, onchange: (e) => onChange(e.target.value) },
    options.map((o) => typeof o === "string" ? h("option", { value: o, selected: o === value }, o) : h("option", { value: o.value, selected: o.value === value }, o.label)));
}
export function copyBtn(text, label = t("Copy")) {
  return h("button.btn.sm", { onclick: async (e) => { await navigator.clipboard.writeText(typeof text === "function" ? text() : text); const b = e.currentTarget; const o = b.textContent; b.textContent = t("Copied"); setTimeout(() => (b.textContent = o), 1200); } }, label);
}
export function empty(title, body, action) {
  return h("div.empty", h("div.empty-mark", icon("chat", 28)), h("h3", title), body ? h("p", body) : null, action || null);
}
