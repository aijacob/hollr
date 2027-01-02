// Hollr agent app: boot, API client, realtime, router and the app shell.
import { h, mount, icon, t, toast, menu, avatar, setLang, modal, lang, serverText } from "./ui.js";
import { renderAuth } from "./auth.js";

export const S = { boot: null, me: null, counts: {}, notif: { items: [], unread: 0 }, online: new Set() };
const listeners = new Map();
export const on = (type, fn) => { if (!listeners.has(type)) listeners.set(type, new Set()); listeners.get(type).add(fn); return () => listeners.get(type).delete(fn); };
export const emit = (type, data) => { listeners.get(type)?.forEach((fn) => { try { fn(data); } catch (e) { console.error(e); } }); listeners.get("*")?.forEach((fn) => fn(type, data)); };

export async function api(path, opts = {}) {
  const init = { method: opts.method || "GET", headers: { "X-Hollr": "1" }, credentials: "same-origin" };
  if (opts.form) init.body = opts.form;
  else if (opts.body !== undefined) { init.body = JSON.stringify(opts.body); init.headers["Content-Type"] = "application/json"; }
  const res = await fetch("/api" + path, init);
  const data = await res.json().catch(() => ({}));
  if (res.status === 401 && !opts.noRedirect && S.boot) { location.href = "/"; throw new Error(t("Please sign in")); }
  if (!res.ok) { const e = new Error(serverText(data) || t("Something went wrong")); e.status = res.status; e.data = data; throw e; }
  return data;
}

export const can = (p) => S.me && (S.me.permissions.includes("*") || S.me.permissions.includes(p));
export const userName = (id) => S.boot.users.find((u) => u.id === id)?.name || "";
export const teamName = (id) => S.boot.teams.find((x) => x.id === id)?.name || "";
export const inboxById = (id) => S.boot.inboxes.find((x) => x.id === id);

// ---- realtime ----
let ws, wsRetry = 0;
function connect() {
  const proto = location.protocol === "https:" ? "wss" : "ws";
  ws = new WebSocket(`${proto}://${location.host}/api/ws`);
  ws.onopen = () => { wsRetry = 0; document.body.classList.remove("offline"); };
  ws.onmessage = (e) => {
    const ev = JSON.parse(e.data);
    if (ev.type === "notification") { S.notif.items.unshift(ev.data); S.notif.unread++; drawBadges(); desktopNotify(ev.data); }
    if (ev.type === "agent.presence") { ev.data.online ? S.online.add(ev.data.id) : S.online.delete(ev.data.id); }
    if (ev.type === "agent.availability") { const u = S.boot.users.find((x) => x.id === ev.data.id); if (u) u.availability = ev.data.availability; }
    if (ev.type.startsWith("conversation.") || ev.type === "message.created") refreshCounts();
    emit(ev.type, ev.data);
  };
  ws.onclose = () => { document.body.classList.add("offline"); setTimeout(connect, Math.min(15000, 1000 * 2 ** wsRetry++)); };
}
export function wsSend(obj) { if (ws?.readyState === 1) ws.send(JSON.stringify(obj)); }

let countTimer;
function refreshCounts() {
  clearTimeout(countTimer);
  countTimer = setTimeout(async () => { try { S.counts = await api("/counts"); drawBadges(); emit("counts", S.counts); } catch {} }, 600);
}

function desktopNotify(n) {
  if (document.hasFocus() || !("Notification" in window) || Notification.permission !== "granted") return;
  const note = new Notification(n.title, { body: n.body, icon: "/assets/favicon.svg", tag: n.conversation_id });
  note.onclick = () => { window.focus(); if (n.conversation_id) go("/c/" + n.conversation_id); };
}

// ---- router ----
const routes = [];
export function route(pattern, load) { routes.push({ re: new RegExp("^" + pattern.replace(/:(\w+)/g, "(?<$1>[^/]+)") + "/?$"), load }); }
export function go(path, replace) {
  if (location.pathname + location.search === path) return render();
  history[replace ? "replaceState" : "pushState"]({}, "", path);
  render();
}
window.addEventListener("popstate", () => render());
document.addEventListener("click", (e) => {
  const a = e.target.closest("a[data-link]");
  if (!a || e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return;
  e.preventDefault(); go(a.getAttribute("href"));
});

let main, rail, currentCleanup;
export function setCleanup(fn) { currentCleanup = fn; }

// A mistake in the app must not look like a button that does nothing.
function report(err) {
  if (!err || err.name === "AbortError") return;
  console.error(err);
  toast(err.status ? err.message : t("Something went wrong in the app: {e}", { e: err.message || err }), "error");
}
window.addEventListener("error", (e) => report(e.error));
window.addEventListener("unhandledrejection", (e) => report(e.reason));

async function render() {
  if (!S.boot) return;
  currentCleanup?.(); currentCleanup = null;
  let path = location.pathname;
  if (path === "/" || path === "") path = "/inbox/mine";
  for (const r of routes) {
    const m = path.match(r.re);
    if (m) {
      const mod = await r.load();
      drawRail(path);
      mount(main);
      await mod.default(main, m.groups || {}, new URLSearchParams(location.search));
      return;
    }
  }
  mount(main, h("div.empty", h("h3", t("Page not found")), h("a", { href: "/inbox/mine", "data-link": true }, t("Go to your inbox"))));
}

route("/inbox/:view", () => import("./inbox.js"));
route("/inbox/:view/:arg", () => import("./inbox.js"));
route("/c/:id", () => import("./inbox.js"));
route("/contacts", () => import("./contacts.js"));
route("/contacts/:id", () => import("./contacts.js"));
route("/reports", () => import("./reports.js"));
route("/help-center", () => import("./helpcenter.js"));
route("/help-center/:id", () => import("./helpcenter.js"));
route("/settings", () => import("./settings.js"));
route("/settings/:section", () => import("./settings.js"));

// ---- shell ----
const nav = [
  { path: "/inbox/mine", match: /^\/(inbox|c)/, icon: "inbox", label: "Inbox" },
  { path: "/contacts", match: /^\/contacts/, icon: "users", label: "Contacts", perm: "contacts:read" },
  { path: "/reports", match: /^\/reports/, icon: "chart", label: "Reports", perm: "reports:read" },
  { path: "/help-center", match: /^\/help-center/, icon: "book", label: "Help center" },
  { path: "/settings", match: /^\/settings/, icon: "gear", label: "Settings" },
];

function drawRail(path) {
  const me = S.me;
  const avail = { online: t("Online"), away: t("Away"), offline: t("Offline") };
  mount(rail,
    h("a.rail-logo", { href: "/inbox/mine", "data-link": true, "aria-label": "Hollr" }, h("img", { src: "/assets/favicon.svg", alt: "", width: 34, height: 34 })),
    h("nav.rail-nav", { "aria-label": t("Main") }, nav.filter((n) => !n.perm || can(n.perm)).map((n) =>
      h("a.rail-btn" + (n.match.test(path) ? ".active" : ""), { href: n.path, "data-link": true, title: t(n.label), "aria-label": t(n.label),
        "aria-current": n.match.test(path) ? "page" : null }, icon(n.icon, 22),
        n.icon === "inbox" && S.counts.mine ? h("span.rail-count", S.counts.mine > 99 ? "99+" : S.counts.mine) : null))),
    h("div.rail-bottom",
      h("button.rail-btn", { title: t("Search") + " (Ctrl K)", "aria-label": t("Search"), onclick: () => import("./cmdk.js").then((m) => m.openCmdk()) }, icon("search", 21)),
      h("button.rail-btn", { title: t("Notifications"), "aria-label": t("Notifications"), onclick: (e) => openNotifications(e.currentTarget) }, icon("bell", 21),
        h("span.rail-dot", { id: "notif-dot", hidden: !S.notif.unread })),
      h("button.rail-me", { "aria-label": t("Your account"), onclick: (e) => menu(e.currentTarget, [
        { header: me.name + " · " + avail[me.availability || "offline"] },
        { label: t("Online"), icon: h("i.dot.online"), active: me.availability === "online", onClick: () => setAvail("online") },
        { label: t("Away"), icon: h("i.dot.away"), active: me.availability === "away", onClick: () => setAvail("away") },
        "-",
        { label: t("Profile and security"), icon: "user", onClick: () => go("/settings/profile") },
        { label: lang === "ar" ? "English" : "العربية", icon: "globe", onClick: () => switchLang() },
        { label: t("Keyboard shortcuts"), icon: "bolt", onClick: shortcutsHelp },
        "-",
        { label: t("Sign out"), icon: "logout", onClick: signOut },
      ]) }, avatar(me.name, me.avatar, 32), h("i.dot.pres-dot." + (me.availability || "offline")))));
}

export function drawBadges() {
  const dot = document.getElementById("notif-dot");
  if (dot) dot.hidden = !S.notif.unread;
  const c = rail?.querySelector(".rail-count");
  if (c) c.textContent = S.counts.mine > 99 ? "99+" : S.counts.mine || "";
  document.title = (S.counts.mine ? `(${S.counts.mine}) ` : "") + (S.boot?.general?.name || "Hollr");
}

async function setAvail(a) {
  try { await api("/me/availability", { method: "POST", body: { availability: a } }); S.me.availability = a; drawRail(location.pathname); toast(t("You're now {a}", { a: t(a === "online" ? "Online" : "Away").toLowerCase() })); }
  catch (e) { toast(e.message, "error"); }
}

async function switchLang() {
  const l = lang === "ar" ? "en" : "ar";
  try { await api("/me", { method: "PATCH", body: { locale: l } }); } catch {}
  location.reload();
}

async function signOut() { await api("/auth/logout", { method: "POST" }).catch(() => {}); location.href = "/"; }

async function openNotifications(anchor) {
  try { S.notif = await api("/notifications"); } catch {}
  const items = S.notif.items.slice(0, 20);
  menu(anchor, [
    { header: t("Notifications") },
    ...(items.length ? items.map((n) => ({ node: h("button.notif" + (n.read_at ? "" : ".unread"), { onclick: () => { if (n.conversation_id) go("/c/" + n.conversation_id); document.body.click(); } },
      h("b", n.title), n.body ? h("span", n.body) : null, h("small", new Date(n.created_at).toLocaleString(lang))) })) : [{ node: h("p.muted", { style: { padding: "8px 12px", margin: 0 } }, t("You're all caught up.")) }]),
  ], { width: 340 });
  if (S.notif.unread) { api("/notifications/read", { method: "POST" }).catch(() => {}); S.notif.unread = 0; drawBadges(); }
  if ("Notification" in window && Notification.permission === "default") Notification.requestPermission();
}

function shortcutsHelp() {
  const rows = [["Ctrl K", "Search everything"], ["J / K", "Next / previous conversation"], ["R", "Reply"], ["N", "Private note"],
    ["E", "Resolve"], ["A", "Assign to me"], ["S", "Snooze"], ["Ctrl Enter", "Send"], ["/", "Insert a macro (in the composer)"], ["Esc", "Close"]];
  modal(t("Keyboard shortcuts"), h("table.kbd-table", rows.map(([k, v]) => h("tr", h("td", k.split(" ").map((x) => h("kbd", x))), h("td", t(v))))));
}

document.addEventListener("keydown", (e) => {
  if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "k") { e.preventDefault(); import("./cmdk.js").then((m) => m.openCmdk()); }
});

export async function reloadBoot() {
  const boot = await api("/bootstrap", { noRedirect: true });
  for (const k of ["users", "teams", "roles", "inboxes", "statuses", "attributes", "hours", "tags"]) boot[k] ||= [];
  S.boot = boot;
  S.me = S.boot.me; S.counts = S.boot.counts;
  document.documentElement.style.setProperty("--accent", S.boot.general.accent || "#FFC83D");
}

export async function start() {
  const app = document.getElementById("app");
  try {
    await reloadBoot();
  } catch {
    S.boot = null;
    setLang((navigator.language || "en").startsWith("ar") ? "ar" : "en");
    return renderAuth(app);
  }
  setLang(S.me.locale);
  rail = h("aside.rail");
  main = h("main.main", { id: "main" });
  mount(app, h("div.shell", rail, main), h("div.offline-bar", { role: "status" }, t("Reconnecting…")));
  api("/notifications").then((n) => { S.notif = n; drawBadges(); }).catch(() => {});
  for (const u of S.boot.users) if (u.availability === "online") S.online.add(u.id);
  connect();
  drawBadges();
  render();
}

start();
