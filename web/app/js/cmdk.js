// Ctrl+K command bar: search conversations, contacts and articles, or jump anywhere.
import { h, mount, icon, t, avatar, channelIcon, debounce } from "./ui.js";
import { api, go, can } from "./main.js";

const jumps = [
  ["Assigned to me", "/inbox/mine", "user"], ["Unassigned", "/inbox/unassigned", "inbox"], ["All conversations", "/inbox/all", "chat"],
  ["Contacts", "/contacts", "users", "contacts:read"], ["Reports", "/reports", "chart", "reports:read"], ["Help center", "/help-center", "book"],
  ["Inboxes and channels", "/settings/inboxes", "gear", "settings:inboxes"], ["Agents", "/settings/agents", "gear", "settings:users"],
  ["Automations", "/settings/automations", "bolt", "settings:automations"], ["AI settings", "/settings/ai", "sparkle", "settings:ai"],
  ["Macros", "/settings/macros", "bolt"], ["Profile and security", "/settings/profile", "user"],
];

export function openCmdk() {
  if (document.querySelector(".cmdk")) return;
  const input = h("input.cmdk-input", { placeholder: t("Search conversations, contacts, articles, or jump to…"), "aria-label": t("Search") });
  const list = h("div.cmdk-list", { role: "listbox" });
  const close = () => { wrap.remove(); document.removeEventListener("keydown", keys); };
  const wrap = h("div.overlay.top", { onmousedown: (e) => e.target === wrap && close() }, h("div.cmdk", { role: "dialog", "aria-label": t("Search") }, h("div.cmdk-bar", icon("search", 18), input), list));
  let items = [], idx = 0;
  const draw = () => {
    mount(list, items.length ? items.map((it, i) => it.header ? h("div.cmdk-head", it.header) :
      h("button.cmdk-item" + (i === idx ? ".on" : ""), { role: "option", onmouseenter: () => { idx = i; draw(); }, onclick: () => { close(); go(it.path); } }, it.icon, h("span", it.label), it.hint ? h("small", it.hint) : null))
      : h("p.muted.center", { style: { padding: "20px" } }, t("No results")));
    list.querySelector(".on")?.scrollIntoView({ block: "nearest" });
  };
  const local = (q) => jumps.filter(([l, , , p]) => (!p || can(p)) && t(l).toLowerCase().includes(q.toLowerCase())).map(([l, path, ic]) => ({ label: t(l), path, icon: icon(ic, 16) }));
  const search = debounce(async () => {
    const q = input.value.trim();
    const base = local(q);
    if (!q) { items = [{ header: t("Jump to") }, ...base]; idx = 1; draw(); return; }
    let r = { conversations: [], contacts: [], articles: [] };
    try { r = await api("/search?q=" + encodeURIComponent(q)); } catch {}
    items = [];
    if (r.conversations.length) items.push({ header: t("Conversations") }, ...r.conversations.map((c) => ({ label: (c.contact.name || c.contact.email || t("Visitor")) + "  #" + c.number, hint: c.last_preview, path: "/c/" + c.number, icon: channelIcon(c.channel) })));
    if (r.contacts.length) items.push({ header: t("Contacts") }, ...r.contacts.map((c) => ({ label: c.name || c.email || c.phone, hint: c.email, path: "/contacts/" + c.id, icon: avatar(c.name || c.email, c.avatar, 18) })));
    if (r.articles.length) items.push({ header: t("Articles") }, ...r.articles.map((a) => ({ label: a.title, hint: a.locale, path: "/help-center/" + a.id, icon: icon("book", 16) })));
    if (base.length) items.push({ header: t("Jump to") }, ...base);
    idx = items.findIndex((x) => !x.header); draw();
  }, 180);
  const keys = (e) => {
    if (e.key === "Escape") close();
    else if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      do { idx = (idx + (e.key === "ArrowDown" ? 1 : -1) + items.length) % items.length; } while (items[idx]?.header);
      draw();
    } else if (e.key === "Enter" && items[idx] && !items[idx].header) { close(); go(items[idx].path); }
  };
  input.addEventListener("input", search);
  document.addEventListener("keydown", keys);
  document.body.append(wrap);
  input.focus(); search();
}
