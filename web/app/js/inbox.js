// The inbox: views, conversation list, thread, composer and details panel.
import { h, mount, icon, t, toast, menu, picker, closeMenu, avatar, ago, fmtTime, fmtDate, fmtDateTime, until, linkify, channelIcon, modal,
  confirmDialog, debounce, lang, empty, field, select, identityChannel, identityName } from "./ui.js";
import { S, api, on, go, can, wsSend, setCleanup, inboxById, teamName, userName } from "./main.js";

const st = {
  view: "mine", arg: "", status: "open", sort: "newest", q: "", priority: "", items: [], total: 0, sel: new Set(),
  convId: "", conv: null, contact: null, history: [], messages: [], mode: "reply", pending: [], mentions: [],
  typing: {}, viewing: {}, visitorTyping: null, showDetails: innerWidth > 1280 && localStorage.getItem("hollr.details") !== "0", loading: false,
};
let els = {};

const STATUS_TABS = [["open", "Open"], ["pending", "Pending"], ["snoozed", "Snoozed"], ["resolved", "Resolved"], ["", "All"]];
const PRI = { low: "Low", normal: "Normal", high: "High", urgent: "Urgent" };

export default async function inbox(root, params) {
  if (params.id) {
    st.convId = params.id;
  } else {
    st.view = params.view || "mine"; st.arg = params.arg ? decodeURIComponent(params.arg) : ""; st.convId = "";
  }
  els = {
    views: h("aside.views", { "aria-label": t("Views") }),
    list: h("section.list", { "aria-label": t("Conversations") }),
    thread: h("section.thread"),
    details: h("aside.details" + (st.showDetails ? "" : ".hidden"), { "aria-label": t("Details") }),
  };
  mount(root, h("div.inbox" + (st.convId ? ".has-conv" : ""), els.views, els.list, els.thread, els.details));
  drawViews();
  await loadList();
  if (st.convId) await openConv(st.convId, true);
  else drawEmptyThread();

  const offs = [
    on("message.created", onMessage), on("message.updated", onMessageUpdated), on("conversation.updated", onConvUpdated),
    on("conversation.created", onConvCreated), on("conversation.deleted", (d) => { removeRow(d.id); if (d.id === st.conv?.id) go("/inbox/" + st.view); }),
    on("typing", onTyping), on("viewing", onViewing), on("visitor.typing", onVisitorTyping), on("counts", drawViews),
    on("contact.updated", (c) => { if (st.contact?.id === c.id) { st.contact = { ...st.contact, ...c }; drawDetails(); } }),
  ];
  document.addEventListener("keydown", shortcuts);
  setCleanup(() => { offs.forEach((f) => f()); document.removeEventListener("keydown", shortcuts); });
}

// ---------- views ----------
function viewLink(path, label, count, active, ic) {
  return h("a.view" + (active ? ".active" : ""), { href: path, "data-link": true, "aria-current": active ? "page" : null },
    ic || null, h("span", label), count ? h("span.count", count) : null);
}
function drawViews() {
  const c = S.counts || {};
  const myTeams = S.boot.teams.filter((tm) => can("conversations:read_all") || S.me.team_ids.includes(tm.id));
  const tags = (S.boot.tags || []).filter((x) => x.count > 0).sort((a, b) => b.count - a.count).slice(0, 8);
  const v = st.view, a = st.arg;
  mount(els.views,
    h("div.views-head", h("h1", t("Inbox")),
      can("conversations:reply") ? h("button.iconbtn", { title: t("New conversation"), "aria-label": t("New conversation"), onclick: newConversation }, icon("plus")) : null),
    h("nav.view-group",
      viewLink("/inbox/mine", t("Assigned to me"), c.mine, v === "mine", icon("user", 16)),
      viewLink("/inbox/unassigned", t("Unassigned"), c.unassigned, v === "unassigned", icon("inbox", 16)),
      viewLink("/inbox/all", t("All conversations"), c.all, v === "all", icon("chat", 16)),
      c.breached ? viewLink("/inbox/breached", t("SLA missed"), c.breached, v === "breached", icon("clock", 16)) : null),
    myTeams.length ? h("div.view-group", h("h2", t("Teams")), myTeams.map((tm) => viewLink("/inbox/team/" + tm.id, (tm.emoji ? tm.emoji + " " : "") + tm.name, 0, v === "team" && a === tm.id))) : null,
    S.boot.inboxes.length > 1 ? h("div.view-group", h("h2", t("Channels")), S.boot.inboxes.map((ib) => viewLink("/inbox/channel/" + ib.id, ib.name, 0, v === "channel" && a === ib.id, channelIcon(ib.channel, 16)))) : null,
    tags.length ? h("div.view-group", h("h2", t("Tags")), tags.map((tg) => viewLink("/inbox/tag/" + encodeURIComponent(tg.name), "#" + tg.name, 0, v === "tag" && a === tg.name))) : null);
}

function viewTitle() {
  return { mine: t("Assigned to me"), unassigned: t("Unassigned"), all: t("All conversations"), breached: t("SLA missed"),
    team: teamName(st.arg), channel: inboxById(st.arg)?.name || "", tag: "#" + st.arg }[st.view] || t("Inbox");
}

// ---------- list ----------
function listQuery(offset = 0) {
  const q = new URLSearchParams({ status: st.status, sort: st.sort, limit: 50, offset });
  if (["mine", "unassigned", "all", "breached"].includes(st.view)) q.set("view", st.view);
  if (st.view === "team") { q.set("view", "team"); q.set("team", st.arg); }
  if (st.view === "channel") q.set("inbox", st.arg);
  if (st.view === "tag") q.set("tag", st.arg);
  if (st.view === "breached") q.set("status", "active");
  if (st.q) q.set("q", st.q);
  if (st.priority) q.set("priority", st.priority);
  return q;
}

async function loadList(more) {
  st.loading = true;
  try {
    const r = await api("/conversations?" + listQuery(more ? st.items.length : 0));
    st.items = more ? st.items.concat(r.items) : r.items; st.total = r.total;
  } catch (e) { toast(e.message, "error"); }
  st.loading = false;
  drawList();
}

function drawList() {
  const search = h("input.search-input", { type: "search", value: st.q, placeholder: t("Search name, email, message or #number"), "aria-label": t("Search conversations"),
    oninput: debounce((e) => { st.q = e.target.value.trim(); loadList(); }, 300) });
  const allSel = st.items.length && st.items.every((c) => st.sel.has(c.id));
  mount(els.list,
    h("div.list-head",
      h("div.list-title", h("h2", viewTitle()), h("span.muted", st.total ? String(st.total) : "")),
      h("label.search-box", icon("search", 16), search),
      h("div.list-filters",
        h("div.tabs", { role: "tablist" }, STATUS_TABS.map(([v, l]) => h("button.tab" + (st.status === v ? ".active" : ""), { role: "tab", "aria-selected": st.status === v,
          onclick: () => { st.status = v; st.sel.clear(); loadList(); } }, t(l)))),
        h("button.iconbtn", { title: t("Sort and filter"), "aria-label": t("Sort and filter"), onclick: (e) => menu(e.currentTarget, [
          { header: t("Sort") },
          ...[["newest", "Newest activity"], ["oldest", "Oldest activity"], ["waiting", "Longest waiting"], ["priority", "Priority"], ["sla", "SLA due soonest"]]
            .map(([v, l]) => ({ label: t(l), active: st.sort === v, onClick: () => { st.sort = v; loadList(); } })),
          "-", { header: t("Priority") },
          ...[["", "Any priority"], ["urgent", "Urgent"], ["high", "High"], ["normal", "Normal"], ["low", "Low"]]
            .map(([v, l]) => ({ label: t(l), active: st.priority === v, onClick: () => { st.priority = v; loadList(); } })),
        ]) }, icon("down")))),
    st.sel.size ? bulkBar() : null,
    h("div.rows" + (st.sel.size ? ".selecting" : ""), { role: "list" },
      st.items.length ? st.items.map(row) : (st.loading ? h("div.loading", t("Loading…")) :
        empty(st.q ? t("No conversations match that search") : t("Nothing here right now"), st.q ? t("Try a name, an email address or a conversation number.") : t("New conversations will show up here the moment they arrive."))),
      st.items.length < st.total ? h("button.load-more", { onclick: () => loadList(true) }, t("Load more")) : null),
    h("label.select-all", { hidden: !st.items.length },
      h("input", { type: "checkbox", checked: !!allSel, onchange: (e) => { st.items.forEach((c) => e.target.checked ? st.sel.add(c.id) : st.sel.delete(c.id)); drawList(); } }),
      t("Select all")));
}

// The wait meter: how long the customer has been waiting on us, at a glance.
function waitMeter(c) {
  if (!c.waiting_since || !["open"].includes(c.status)) return null;
  const mins = (Date.now() - c.waiting_since) / 60000;
  const pct = Math.min(100, Math.max(6, Math.log10(1 + mins) / Math.log10(1 + 240) * 100));
  const level = mins < 10 ? "w1" : mins < 60 ? "w2" : mins < 240 ? "w3" : "w4";
  return h("span.wait." + level, { title: t("Waiting {d}", { d: until(Date.now() + mins * 60000).replace("-", "") }), style: { width: pct + "%" } });
}

function slaChip(c) {
  if (!c.sla_policy_id || ["resolved", "closed"].includes(c.status)) return null;
  if (c.sla_breached) return h("span.chip.danger", icon("clock", 12), t("SLA missed"));
  const due = c.first_response_at ? c.sla_resolve_due : c.sla_first_due || c.sla_resolve_due;
  if (!due) return null;
  const left = due - Date.now();
  return h("span.chip" + (left < 15 * 60000 ? ".warn" : ""), { title: t("SLA due {t}", { t: fmtDateTime(due) }) }, icon("clock", 12), until(due));
}

function row(c) {
  const active = c.id === st.conv?.id || String(c.number) === st.convId;
  const name = c.contact.name || c.contact.email || c.contact.phone || t("Visitor");
  return h("div.row" + (active ? ".active" : "") + (c.unread ? ".unread" : ""), { role: "listitem", "data-id": c.id },
    h("input.row-check", { type: "checkbox", "aria-label": t("Select"), checked: st.sel.has(c.id), onclick: (e) => e.stopPropagation(),
      onchange: (e) => { e.target.checked ? st.sel.add(c.id) : st.sel.delete(c.id); drawList(); } }),
    h("a.row-link", { href: "/c/" + c.number, "data-link": true },
      h("div.row-top", avatar(name, c.contact.avatar, 30),
        h("div.row-main",
          h("div.row-line", h("b.row-name", { dir: "auto" }, name), h("time.row-time", { datetime: new Date(c.last_message_at).toISOString() }, ago(c.last_message_at))),
          h("div.row-line", h("span.row-preview", { dir: "auto" }, c.last_preview || c.subject || "—"), c.unread ? h("span.unread-count", c.unread) : null))),
      h("div.row-meta",
        h("span.chip.plain", { title: c.inbox_name }, channelIcon(c.channel, 12), "#" + c.number),
        c.priority === "urgent" || c.priority === "high" ? h("span.chip.pri-" + c.priority, icon("flag", 12), t(PRI[c.priority])) : null,
        c.ai_active ? h("span.chip.ai", icon("sparkle", 12), t("AI")) : null,
        slaChip(c),
        c.tags.slice(0, 2).map((tg) => h("span.chip.tag", tg)),
        c.assignee_id && st.view !== "mine" ? h("span.row-assignee", { title: c.assignee_name }, avatar(c.assignee_name, null, 18)) : null)),
    waitMeter(c));
}

function upsertRow(c, moveTop) {
  const i = st.items.findIndex((x) => x.id === c.id);
  if (i >= 0) { st.items[i] = { ...st.items[i], ...c, unread: c.unread ?? st.items[i].unread }; if (moveTop && i > 0 && st.sort === "newest") st.items.unshift(st.items.splice(i, 1)[0]); }
  else if (matchesView(c)) { st.items.unshift(c); st.total++; }
  else return;
  if (i >= 0 && !matchesView(st.items[moveTop && st.sort === "newest" ? 0 : i])) { removeRow(c.id); return; }
  drawList();
}
function removeRow(id) { const i = st.items.findIndex((x) => x.id === id); if (i >= 0) { st.items.splice(i, 1); st.total--; drawList(); } }

function matchesView(c) {
  if (st.status === "open" && c.status !== "open") return false;
  if (st.status && st.status !== "open" && c.status !== st.status) return false;
  if (st.view === "mine" && c.assignee_id !== S.me.id) return false;
  if (st.view === "unassigned" && c.assignee_id) return false;
  if (st.view === "team" && c.team_id !== st.arg) return false;
  if (st.view === "channel" && c.inbox_id !== st.arg) return false;
  if (st.view === "tag" && !c.tags.includes(st.arg)) return false;
  if (st.view === "breached" && !c.sla_breached) return false;
  if (st.priority && c.priority !== st.priority) return false;
  return !st.q;
}

function bulkBar() {
  const ids = [...st.sel];
  const run = async (update, label) => {
    try { const r = await api("/conversations/bulk", { method: "POST", body: { ids, update } }); toast(t("{n} updated", { n: r.updated }) + (r.failed ? ", " + t("{n} skipped", { n: r.failed }) : "")); st.sel.clear(); loadList(); }
    catch (e) { toast(e.message, "error"); }
  };
  return h("div.bulk", h("b", t("{n} selected", { n: ids.length })),
    h("button.btn.sm", { onclick: () => run({ status: "resolved" }) }, t("Resolve")),
    can("conversations:assign") ? h("button.btn.sm", { onclick: (e) => picker(e.currentTarget, agentOptions(true), (v) => run({ assignee_id: v })) }, t("Assign")) : null,
    h("button.btn.sm", { onclick: (e) => picker(e.currentTarget, tagOptions(), (v) => run({ add_tags: [v] }), { placeholder: t("Tag or new tag…") }) }, t("Tag")),
    h("button.btn.sm", { onclick: (e) => menu(e.currentTarget, Object.entries(PRI).map(([k, v]) => ({ label: t(v), onClick: () => run({ priority: k }) }))) }, t("Priority")),
    h("button.btn.sm.ghost", { onclick: () => { st.sel.clear(); drawList(); } }, t("Clear")));
}

// ---------- realtime ----------
function onMessage({ conversation: c, message: m }) {
  if (!c) return;
  const isCurrent = st.conv && c.id === st.conv.id;
  upsertRow({ ...c, unread: isCurrent ? 0 : (st.items.find((x) => x.id === c.id)?.unread || 0) + (m.kind === "incoming" ? 1 : 0) }, m.kind !== "activity");
  if (isCurrent) {
    if (!st.messages.some((x) => x.id === m.id)) {
      const tmp = st.messages.findIndex((x) => x._tmp && x.content === m.content && x.kind === m.kind);
      if (tmp >= 0) st.messages[tmp] = m; else st.messages.push(m);
      if (m.kind === "incoming") { st.visitorTyping = null; api(`/conversations/${c.id}/read`, { method: "POST" }).catch(() => {}); }
      drawMessages(true);
    }
    st.conv = { ...st.conv, ...c };
    drawHeader();
  }
}
function onMessageUpdated({ message: m }) {
  if (!st.conv || m.conversation_id !== st.conv.id) return;
  const i = st.messages.findIndex((x) => x.id === m.id);
  if (i >= 0) { st.messages[i] = m; drawMessages(); }
}
function onConvUpdated({ conversation: c }) {
  upsertRow(c, false);
  if (st.conv && c.id === st.conv.id) { st.conv = { ...st.conv, ...c }; drawHeader(); drawDetails(); }
}
function onConvCreated({ conversation: c }) { upsertRow({ ...c, unread: 1 }, true); }
function onTyping(d) {
  if (!st.conv || d.conversation_id !== st.conv.id || d.user_id === S.me.id) return;
  if (d.typing) st.typing[d.user_id || d.who] = { name: d.who, at: Date.now() }; else delete st.typing[d.user_id || d.who];
  drawPresence();
}
function onViewing(d) {
  if (!st.conv || d.conversation_id !== st.conv.id || d.user_id === S.me.id) return;
  st.viewing[d.user_id] = { name: d.name, at: Date.now() }; drawPresence();
}
function onVisitorTyping(d) {
  if (!st.conv || d.conversation_id !== st.conv.id) return;
  st.visitorTyping = d.typing ? (d.preview || "…") : null;
  drawVisitorTyping();
}

// ---------- thread ----------
function drawEmptyThread() {
  mount(els.thread, h("div.thread-empty", h("div.empty-mark", icon("inbox", 30)), h("h3", t("Pick a conversation")),
    h("p.muted", t("Use J and K to move through the list, Enter to open.")), h("p.muted", h("kbd", "Ctrl"), " ", h("kbd", "K"), " " + t("searches everything."))));
  mount(els.details);
}

async function openConv(id, fromRoute) {
  try {
    const [d, msgs] = await Promise.all([api("/conversations/" + encodeURIComponent(id)), api("/conversations/" + encodeURIComponent(id) + "/messages")]);
    st.conv = d.conversation; st.contact = d.contact; st.history = d.history || []; st.messages = msgs;
    st.typing = {}; st.viewing = {}; st.visitorTyping = null; st.pending = []; st.mentions = [];
    st.mode = "reply"; st.proposals = [];
    st.cc = lastCC();
  } catch (e) {
    mount(els.thread, h("div.thread-empty", h("h3", t("Conversation not found")), h("p.muted", t("It may have been deleted, or you don't have access."))));
    return;
  }
  document.querySelector(".inbox")?.classList.add("has-conv");
  const i = st.items.findIndex((x) => x.id === st.conv.id);
  if (i >= 0) st.items[i].unread = 0;
  drawList();
  mount(els.thread,
    h("header.thread-head"), h("div.presence"),
    h("div.messages", { role: "log", "aria-label": t("Messages") }),
    h("div.visitor-typing", { hidden: true }),
    h("div.composer-wrap"));
  drawHeader(); drawMessages(true); drawComposer(); drawDetails(); drawPresence();
  api(`/conversations/${st.conv.id}/read`, { method: "POST" }).catch(() => {});
  wsSend({ type: "viewing", conversation_id: st.conv.id });
  clearInterval(st.viewTimer);
  st.viewTimer = setInterval(() => { if (st.conv) wsSend({ type: "viewing", conversation_id: st.conv.id }); drawPresence(); }, 20000);
}

// People the customer last copied stay on the reply, as in any mail app.
// The agent sees them and can take them off.
function lastCC() {
  if (st.conv.channel !== "email") return "";
  const last = [...st.messages].reverse().find((m) => m.kind === "incoming");
  return last?.meta?.sender === "verified" ? (last.meta.cc || []).join(", ") : "";
}

function statusLabel(s) {
  const custom = (S.boot.statuses || []).find((x) => x.data?.slug === s);
  return custom ? custom.name : t({ open: "Open", pending: "Pending", snoozed: "Snoozed", resolved: "Resolved", closed: "Closed" }[s] || s);
}

function agentOptions(withNone) {
  const opts = S.boot.users.filter((u) => !u.is_bot && u.status === "active").map((u) => ({ value: u.id, label: u.name + (u.id === S.me.id ? " (" + t("you") + ")" : ""),
    icon: h("span.with-dot", avatar(u.name, u.avatar, 20), h("i.dot." + (S.online.has(u.id) && u.availability === "online" ? "online" : u.availability === "away" ? "away" : "offline"))) }));
  opts.sort((a, b) => (a.value === S.me.id ? -1 : b.value === S.me.id ? 1 : 0));
  return withNone ? [{ value: "", label: t("Unassigned") }, ...opts] : opts;
}
function teamOptions() { return [{ value: "", label: t("No team") }, ...S.boot.teams.map((x) => ({ value: x.id, label: (x.emoji ? x.emoji + " " : "") + x.name }))]; }
function tagOptions() { return (S.boot.tags || []).map((x) => ({ value: x.name, label: "#" + x.name })); }

async function update(body, quiet) {
  try {
    const c = await api("/conversations/" + st.conv.id, { method: "PATCH", body });
    st.conv = { ...st.conv, ...c }; drawHeader(); drawDetails(); upsertRow(c, false);
    if (body.add_tags) body.add_tags.forEach((tg) => { if (!S.boot.tags.some((x) => x.name === tg)) S.boot.tags.push({ name: tg, count: 1 }); });
    if (!quiet && body.status) toast(t("Marked as {s}", { s: statusLabel(c.status).toLowerCase() }));
    return c;
  } catch (e) { toast(e.message, "error"); }
}

function snoozeMenu(anchor) {
  const at = (h0, addDays = 0) => { const d = new Date(); d.setDate(d.getDate() + addDays); d.setHours(h0, 0, 0, 0); return d.getTime(); };
  const nextWeekday = (wd) => { const d = new Date(); const diff = (wd + 7 - d.getDay()) % 7 || 7; d.setDate(d.getDate() + diff); d.setHours(9, 0, 0, 0); return d.getTime(); };
  const opts = [["In 1 hour", Date.now() + 3600e3], ["In 3 hours", Date.now() + 3 * 3600e3], ["Tomorrow morning", at(9, 1)], ["Monday morning", nextWeekday(1)], ["In a week", at(9, 7)]];
  menu(anchor, [{ header: t("Snooze until") }, ...opts.map(([l, ms]) => ({ label: t(l), hint: fmtDateTime(ms), onClick: () => update({ status: "snoozed", snoozed_until: ms }) })),
    "-", { label: t("Pick a date and time…"), onClick: () => {
      const inp = h("input", { type: "datetime-local", min: new Date(Date.now() + 60e3).toISOString().slice(0, 16) });
      modal(t("Snooze until"), field(t("Wake up on"), inp), { actions: [{ label: t("Cancel") }, { label: t("Snooze"), primary: true, onClick: async () => {
        const ms = new Date(inp.value).getTime(); if (!ms) throw new Error(t("Pick a date and time")); await update({ status: "snoozed", snoozed_until: ms });
      } }] });
    } }]);
}

function drawHeader() {
  const c = st.conv; if (!c) return;
  const head = els.thread.querySelector(".thread-head"); if (!head) return;
  const name = c.contact.name || c.contact.email || c.contact.phone || t("Visitor");
  const resolved = ["resolved", "closed"].includes(c.status);
  const customStatuses = (S.boot.statuses || []).map((x) => ({ slug: x.data.slug, name: x.name }));
  mount(head,
    h("button.iconbtn.back", { "aria-label": t("Back to list"), onclick: () => { document.querySelector(".inbox")?.classList.remove("has-conv"); go("/inbox/" + st.view + (st.arg ? "/" + st.arg : "")); } }, icon("chevron")),
    h("div.th-title",
      h("h2", h("bdi", { dir: "auto" }, name), h("span.num", "#" + c.number)),
      h("p.th-sub", channelIcon(c.channel, 14), h("span", c.inbox_name), c.subject && c.channel === "email" ? h("span.subj", c.subject) : null)),
    h("div.th-actions",
      c.ai_active ? h("button.btn.sm.ai-on", { title: t("The AI assistant is answering this conversation"), onclick: () => update({ ai_active: false }) }, icon("sparkle", 14), t("AI is replying"), h("u", t("Take over"))) : null,
      h("button.btn.sm.assignee", { "aria-label": t("Assignee"), onclick: (e) => picker(e.currentTarget, can("conversations:assign") ? agentOptions(true) : [{ value: S.me.id, label: t("Assign to me") }, { value: "", label: t("Unassigned") }],
        (v) => update({ assignee_id: v }), { current: c.assignee_id }) },
        c.assignee_id ? avatar(c.assignee_name, null, 20) : icon("user", 16), h("span", c.assignee_name || t("Unassigned"))),
      h("div.split",
        h("button.btn.sm.primary", { onclick: () => update({ status: resolved ? "open" : "resolved" }) }, icon(resolved ? "refresh" : "check", 15), resolved ? t("Reopen") : t("Resolve")),
        h("button.btn.sm.primary.caret", { "aria-label": t("More statuses"), onclick: (e) => menu(e.currentTarget, [
          { label: t("Open"), active: c.status === "open", onClick: () => update({ status: "open" }) },
          { label: t("Pending"), hint: t("waiting on customer"), active: c.status === "pending", onClick: () => update({ status: "pending" }) },
          { label: t("Snooze…"), icon: "moon", onClick: () => setTimeout(() => snoozeMenu(e.target.closest(".split")), 0) },
          { label: t("Resolved"), active: c.status === "resolved", onClick: () => update({ status: "resolved" }) },
          ...(customStatuses.length ? ["-", ...customStatuses.map((s) => ({ label: s.name, active: c.status === s.slug, onClick: () => update({ status: s.slug }) }))] : []),
        ]) }, icon("down", 14))),
      h("button.iconbtn", { "aria-label": t("More actions"), onclick: (e) => menu(e.currentTarget, [
        { label: t("Copy link"), icon: "copy", onClick: () => { navigator.clipboard.writeText(location.origin + "/c/" + c.number); toast(t("Link copied")); } },
        S.boot.ai.assistant && !c.ai_active ? { label: t("Hand to AI assistant"), icon: "sparkle", onClick: () => update({ ai_active: true }) } : null,
        { label: t("Mark as unread"), icon: "bell", onClick: () => { const i = st.items.findIndex((x) => x.id === c.id); if (i >= 0) st.items[i].unread = 1; go("/inbox/" + st.view); } },
        can("conversations:delete") ? "-" : null,
        can("conversations:delete") ? { label: t("Delete conversation"), icon: "trash", danger: true, onClick: async () => {
          if (await confirmDialog(t("Delete conversation #{n}?", { n: c.number }), t("The thread and its attachments are removed for everyone. This can't be undone."))) {
            await api("/conversations/" + c.id, { method: "DELETE" }); toast(t("Conversation deleted")); go("/inbox/" + st.view);
          } } } : null,
      ].filter(Boolean)) }, icon("dots")),
      h("button.iconbtn" + (st.showDetails ? ".on" : ""), { "aria-label": t("Toggle details"), title: t("Details"), onclick: () => {
        st.showDetails = !st.showDetails; localStorage.setItem("hollr.details", st.showDetails ? "1" : "0"); els.details.classList.toggle("hidden", !st.showDetails); drawHeader();
      } }, icon("sidebar"))));
}

function drawPresence() {
  const box = els.thread.querySelector(".presence"); if (!box) return;
  const now = Date.now();
  for (const [k, v] of Object.entries(st.typing)) if (now - v.at > 8000) delete st.typing[k];
  for (const [k, v] of Object.entries(st.viewing)) if (now - v.at > 45000) delete st.viewing[k];
  const typers = Object.values(st.typing).map((x) => x.name).filter((n) => n !== S.boot.ai.assistant_name);
  const viewers = Object.entries(st.viewing).filter(([k]) => !st.typing[k]).map(([, v]) => v.name);
  const parts = [];
  if (typers.length) parts.push(h("span.typing-now", t("{who} is replying", { who: typers.join(", ") })));
  if (viewers.length) parts.push(h("span", t("{who} is also looking at this", { who: viewers.join(", ") })));
  box.hidden = !parts.length;
  mount(box, parts.length ? [icon("users", 14), parts] : null);
}

function drawVisitorTyping() {
  const box = els.thread.querySelector(".visitor-typing"); if (!box) return;
  box.hidden = !st.visitorTyping;
  mount(box, st.visitorTyping ? [h("span.dots", h("i"), h("i"), h("i")), h("span", t("{name} is typing", { name: st.conv.contact.name || t("Customer") })),
    st.visitorTyping !== "…" ? h("q", st.visitorTyping) : null] : null);
}

const statusIcon = { pending: ["clock", "Sending"], sent: ["check", "Sent"], delivered: ["check", "Delivered"], read: ["check", "Read"], failed: ["x", "Not delivered"],
  unknown: ["clock", "Not confirmed"], stored: ["check", "Stored for your app to fetch"] };

async function resend(m) {
  if (m.status === "unknown" && !(await confirmDialog(t("Send this message again?"), t("The channel never confirmed it, so the customer may already have it."), { danger: false, label: t("Send again") }))) return;
  try { onMessageUpdated({ message: await api(`/messages/${m.id}/retry`, { method: "POST" }) }); }
  catch (e) { toast(e.message, "error"); }
}

// Email only: whether the mail server confirmed who wrote this.
function senderNote(m, note) {
  if (m.meta?.sender === "failed") return note(".bad", t("This may be forged. {a}'s mail server says it didn't send it.", { a: m.meta.from || "" }));
  if (m.meta?.sender === "unknown") return note("", t("The sender isn't verified, so this isn't linked to an existing customer."));
  return null;
}

function msgNode(m, prev) {
  if (m.kind === "activity") return h("div.activity", h("span", linkify(m.content)), h("time", fmtTime(m.created_at)));
  const mine = m.kind !== "incoming";
  const grouped = prev && prev.kind === m.kind && prev.sender_id === m.sender_id && m.created_at - prev.created_at < 5 * 60000;
  const name = m.sender_type === "system" ? t("Automated") : (m.sender_name || (mine ? "" : st.conv.contact.name) || t("Visitor"));
  const isNote = m.kind === "note";
  const isHTML = m.content_type === "html";
  const body = isHTML ? h("div.body.html", { html: "" }) : h("div.body", m.content ? linkify(m.content) : null);
  if (isHTML) sandboxHTML(body, m.content);
  const translated = m.translation && m.translation_lang;
  const rtlText = /[؀-ۿ]/.test(m.content || "");
  const s = statusIcon[m.status];
  const dir = lang === "ar" ? "rtl" : "ltr"; // notes are in the app's language, whatever the message is in
  const note = (cls, text, as = dir) => h("small.msg-note" + cls, { dir: as }, text);
  return h("div.msg." + (isNote ? "note" : mine ? "out" : "in") + (grouped ? ".grouped" : "") + (m.sender_type === "bot" ? ".bot" : ""), { "data-id": m.id },
    !grouped ? h("div.msg-head", mine && !isNote ? null : avatar(name, m.sender_avatar, 24), h("b", name),
      m.sender_type === "bot" ? h("span.chip.ai", icon("sparkle", 11), t("AI")) : null,
      isNote ? h("span.chip.note", icon("note", 11), t("Private note")) : null,
      h("time", { title: fmtDateTime(m.created_at) }, fmtTime(m.created_at))) : null,
    h("div.bubble", { dir: rtlText ? "rtl" : "auto" },
      body,
      (m.attachments || []).map(attachmentNode),
      m.meta?.html && !isHTML ? h("button.linkbtn", { onclick: () => viewOriginal(m) }, icon("mail", 13), t("View original email")) : null,
      m.meta?.wa_template ? h("small.muted", t("WhatsApp template")) : null,
      m.meta?.media === "pending" ? note("", t("Fetching the attachment…")) : null,
      m.meta?.media === "failed" ? note(".bad", t("An attachment couldn't be fetched from the channel.")) : null,
      m.meta?.origin ? note(".quiet", t("Sent from Meta's own inbox")) : null,
      m.meta?.cc?.length ? note(".quiet", "Cc: " + m.meta.cc.join(", "), "ltr") : null,
      m.meta?.reply_to ? note(".quiet", t("Replies go to {a}, as the sender asked", { a: m.meta.reply_to })) : null,
      mine ? null : senderNote(m, note),
      m.meta?.via ? h("small.muted", { dir: "auto" }, t("Sent through {a}; the reply address isn't verified", { a: m.meta.via })) : null),
    translated ? h("details.translation", { open: m.kind === "incoming" },
      h("summary", icon("translate", 13), m.kind === "incoming" ? t("Translated to {l}", { l: langName(m.translation_lang) }) : t("You wrote")),
      h("div", { dir: "auto" }, m.translation)) : null,
    mine && !isNote && s ? h("div.msg-status." + m.status, { title: t(m.meta?.error || s[1]) }, icon(s[0], 12), m.status === "delivered" || m.status === "read" ? icon("check", 12, "second") : null,
      ["failed", "unknown"].includes(m.status) ? [h("span", t(m.meta?.error || s[1])), m._tmp || !can("conversations:reply") ? null : h("button.linkbtn", { onclick: () => resend(m) }, t("Send again"))] : null) : null);
}

function langName(code) { try { return new Intl.DisplayNames([lang], { type: "language" }).of(code); } catch { return code; } }

function sandboxHTML(el, html) {
  const f = h("iframe.email-frame", { sandbox: "allow-popups allow-popups-to-escape-sandbox", referrerpolicy: "no-referrer", title: t("Email content") });
  f.srcdoc = `<!doctype html><meta charset="utf-8"><base target="_blank"><style>body{margin:0;font:14px/1.5 system-ui,sans-serif;color:#1B1F3B;word-wrap:break-word}img{max-width:100%;height:auto}</style>${html}`;
  // The frame has an opaque origin (no allow-same-origin, on purpose), so
  // its content can't be measured; estimate a height and let the agent
  // drag it taller.
  const doc = new DOMParser().parseFromString(html || "", "text/html");
  const text = (doc.body?.textContent || "").trim();
  const blocks = doc.querySelectorAll("p,div,br,li,tr,h1,h2,h3,h4,blockquote").length;
  const imgs = doc.querySelectorAll("img").length;
  f.style.height = Math.max(120, Math.min(720, Math.ceil(text.length / 75) * 21 + blocks * 8 + imgs * 120 + 32)) + "px";
  el.append(f);
}
function viewOriginal(m) {
  const box = h("div"); sandboxHTML(box, m.meta.html);
  modal(t("Original email"), box, { wide: true });
}
function attachmentNode(a) {
  if (a.mime?.startsWith("image/")) return h("a.att-img", { href: a.url, target: "_blank", rel: "noopener" }, h("img", { src: a.url, alt: a.filename, loading: "lazy" }));
  if (a.mime?.startsWith("audio/")) return h("audio", { src: a.url, controls: true, preload: "none" });
  if (a.mime?.startsWith("video/")) return h("video", { src: a.url, controls: true, preload: "metadata" });
  return h("a.att-file", { href: a.url + "&download=1", target: "_blank", rel: "noopener" }, icon("clip", 14), h("span", a.filename), h("small", (a.size / 1024 > 1024 ? (a.size / 1048576).toFixed(1) + " MB" : Math.ceil(a.size / 1024) + " KB")));
}

function drawMessages(scroll) {
  const box = els.thread.querySelector(".messages"); if (!box) return;
  const near = box.scrollHeight - box.scrollTop - box.clientHeight < 160;
  const out = [];
  let lastDay = "", prev = null;
  for (const m of st.messages) {
    const day = fmtDate(m.created_at);
    if (day !== lastDay) { out.push(h("div.day", h("span", day === fmtDate(Date.now()) ? t("Today") : day))); lastDay = day; prev = null; }
    out.push(msgNode(m, prev)); prev = m;
  }
  mount(box, out);
  if (scroll || near) box.scrollTop = box.scrollHeight;
}

// ---------- composer ----------
function drawComposer() {
  const wrap = els.thread.querySelector(".composer-wrap"); if (!wrap) return;
  if (!can("conversations:reply")) { mount(wrap, h("p.muted.center", t("You can read this conversation but not reply."))); return; }
  const c = st.conv;
  const agentLang = S.me.locale || "en";
  const custLang = c.language;
  const canTranslate = S.boot.ai.translate && custLang && custLang.slice(0, 2) !== agentLang.slice(0, 2);
  st.translate = st.translate ?? true;
  const ta = h("textarea.compose-input", { rows: 3, placeholder: st.mode === "note" ? t("Write a private note. Type @ to mention a teammate.") : t("Reply to {name}. Type / for macros.", { name: c.contact.name || t("the customer") }),
    "aria-label": t("Message"), value: st.draft?.[c.id] || "",
    oninput: (e) => { st.draft = { ...(st.draft || {}), [c.id]: e.target.value }; autosize(e.target); typingPing(e.target.value); triggerPopups(e.target); },
    onkeydown: (e) => {
      if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) { e.preventDefault(); send(); }
      if (e.key === "Escape") e.target.blur();
    },
    onpaste: (e) => { const f = [...(e.clipboardData?.files || [])][0]; if (f) { e.preventDefault(); upload(f); } } });
  st.ta = ta;
  const file = h("input", { type: "file", hidden: true, multiple: true, onchange: (e) => [...e.target.files].forEach(upload) });
  const sendBtn = h("button.btn.primary.send-btn", { onclick: () => send() }, icon("send", 15), st.mode === "note" ? t("Add note") : t("Send"));
  mount(wrap, h("div.composer" + (st.mode === "note" ? ".is-note" : ""), {
    ondragover: (e) => { e.preventDefault(); e.currentTarget.classList.add("drop"); },
    ondragleave: (e) => e.currentTarget.classList.remove("drop"),
    ondrop: (e) => { e.preventDefault(); e.currentTarget.classList.remove("drop"); [...e.dataTransfer.files].forEach(upload); } },
    h("div.compose-tabs",
      h("button.ctab" + (st.mode === "reply" ? ".active" : ""), { onclick: () => { st.mode = "reply"; drawComposer(); st.ta.focus(); } }, t("Reply")),
      h("button.ctab" + (st.mode === "note" ? ".active" : ""), { onclick: () => { st.mode = "note"; drawComposer(); st.ta.focus(); } }, icon("note", 14), t("Private note")),
      canTranslate && st.mode === "reply" ? h("label.translate-toggle", { title: t("Your reply is translated before it's sent; you still see what you wrote.") },
        h("input", { type: "checkbox", checked: st.translate, onchange: (e) => (st.translate = e.target.checked) }), icon("translate", 14), t("Send in {l}", { l: langName(custLang) })) : null),
    c.channel === "email" && st.mode === "reply" ? h("label.cc-row", "Cc", h("input", { value: st.cc || "", dir: "ltr", placeholder: t("Add people by email, separated by commas"), oninput: (e) => (st.cc = e.target.value) })) : null,
    h("div.pending-files", st.pending.map((a, i) => h("span.chip.file", icon("clip", 12), a.filename, h("button", { "aria-label": t("Remove"), onclick: () => { st.pending.splice(i, 1); drawComposer(); } }, "×")))),
    st.proposals?.length ? h("div.proposals", st.proposals.map(proposalNode)) : null,
    ta, file,
    h("div.compose-bar",
      h("button.iconbtn", { title: t("Attach files"), "aria-label": t("Attach files"), onclick: () => file.click() }, icon("clip")),
      h("button.iconbtn", { title: t("Macros") + " (/)", "aria-label": t("Macros"), onclick: (e) => macroPicker(e.currentTarget) }, icon("bolt")),
      S.boot.ai.copilot ? h("button.iconbtn.ai-btn", { title: t("AI copilot"), "aria-label": t("AI copilot"), onclick: (e) => aiMenu(e.currentTarget) }, icon("sparkle")) : null,
      c.channel === "whatsapp" && st.mode === "reply" ? h("button.btn.sm.ghost", { onclick: templatePicker }, t("Template")) : null,
      h("span.grow"),
      h("span.hint-kbd", h("kbd", "Ctrl"), h("kbd", "↵")),
      st.mode === "reply" ? h("button.btn.ghost.sm", { title: t("Send and mark resolved"), onclick: () => send(true) }, t("Send and resolve")) : null,
      sendBtn)));
  autosize(ta);
}

// What the copilot would like to do. Nothing runs until an agent says so.
function proposalNode(a) {
  const drop = () => { st.proposals = st.proposals.filter((x) => x !== a); drawComposer(); };
  return h("div.proposal", icon("sparkle", 15), h("b", a.label), h("code", { dir: "ltr" }, Object.entries(a.arguments || {}).map(([k, v]) => `${k}: ${typeof v === "string" ? v : JSON.stringify(v)}`).join("\n")),
    h("button.btn.sm.primary", { onclick: async (e) => {
      const b = e.currentTarget; b.disabled = true;
      try { const r = await api(`/conversations/${st.conv.id}/ai/actions`, { method: "POST", body: a }); drop(); modal(t("Done: {a}", { a: a.label }), h("div.summary", { dir: "auto" }, r.result)); }
      catch (x) { toast(x.message, "error"); b.disabled = false; }
    } }, t("Run it")), h("button.btn.sm", { onclick: drop }, t("Dismiss")));
}

function autosize(el) { el.style.height = "auto"; el.style.height = Math.min(Math.max(el.scrollHeight, 76), 320) + "px"; }

let lastPing = 0;
function typingPing(text) {
  if (st.mode !== "reply") return;
  const now = Date.now();
  if (now - lastPing < 2500 && text) return;
  lastPing = now; wsSend({ type: "typing", conversation_id: st.conv.id, typing: !!text });
}

function triggerPopups(ta) {
  const v = ta.value, pos = ta.selectionStart;
  const before = v.slice(0, pos);
  if (/^\/[\p{L}\p{N}_-]*$/u.test(before) && st.mode === "reply") return macroPicker(ta, before.slice(1));
  const at = before.match(/(^|\s)@([\p{L}\p{N}_.-]*)$/u);
  if (at && st.mode === "note") {
    picker(ta, agentOptions(false), (id, o) => {
      const name = S.boot.users.find((u) => u.id === id)?.name || o.label;
      ta.value = before.slice(0, before.length - at[2].length - 1) + "@" + name.replace(/\s+/g, "") + " " + v.slice(pos);
      st.mentions.push(id); ta.focus();
    }, { placeholder: t("Mention a teammate") });
    const inp = document.querySelector(".picker-input"); if (inp && at[2]) { inp.value = at[2]; inp.dispatchEvent(new Event("input")); }
  }
}

async function macroPicker(anchor, filter = "") {
  let list = [];
  try { list = await api("/macros"); } catch {}
  if (!list.length) { toast(t("No macros yet. Create them in Settings → Macros.")); return; }
  picker(anchor, list.map((m) => ({ value: m.id, label: m.name, hint: (m.data.content || "").slice(0, 40) })), async (id) => {
    try {
      const r = await api(`/conversations/${st.conv.id}/macros/${id}`, { method: "POST" });
      if (r.conversation) { st.conv = { ...st.conv, ...r.conversation }; drawHeader(); drawDetails(); }
      const ta = st.ta;
      ta.value = ta.value.replace(/^\/[\p{L}\p{N}_-]*/u, "");
      if (r.content) ta.value = (ta.value ? ta.value + "\n" : "") + r.content;
      autosize(ta); ta.focus();
    } catch (e) { toast(e.message, "error"); }
  }, { placeholder: t("Search macros") });
  const inp = document.querySelector(".picker-input"); if (inp && filter) { inp.value = filter; inp.dispatchEvent(new Event("input")); }
}

function aiMenu(anchor) {
  const ta = st.ta;
  const busy = (on) => anchor.classList.toggle("busy", on);
  const rewrite = async (mode) => {
    if (!ta.value.trim()) { toast(t("Write something first")); return; }
    busy(true);
    try { const r = await api("/ai/rewrite", { method: "POST", body: { text: ta.value, mode } }); ta.value = r.content; autosize(ta); }
    catch (e) { toast(e.message, "error"); } busy(false);
  };
  menu(anchor, [
    { header: t("AI copilot") },
    { label: t("Draft a reply"), icon: "sparkle", onClick: async () => {
      busy(true); ta.placeholder = t("Drafting…");
      try { const r = await api(`/conversations/${st.conv.id}/ai/draft`, { method: "POST", body: { instruction: ta.value.trim().startsWith("!") ? ta.value.slice(1) : "" } }); if (r.content) st.draft = { ...(st.draft || {}), [st.conv.id]: r.content }; st.proposals = r.actions || []; }
      catch (e) { toast(e.message, "error"); } busy(false); drawComposer(); st.ta.focus();
    } },
    { label: t("Summarise for a colleague"), icon: "note", onClick: async () => {
      busy(true);
      try { const r = await api(`/conversations/${st.conv.id}/ai/summary`, { method: "POST" }); modal(t("Summary"), h("div.summary", { dir: "auto" }, r.content), { actions: [
        { label: t("Add as private note"), primary: true, onClick: async () => { await api(`/conversations/${st.conv.id}/messages`, { method: "POST", body: { content: r.content, private: true } }); } }] }); }
      catch (e) { toast(e.message, "error"); } busy(false);
    } },
    "-", { header: t("Rewrite what I wrote") },
    { label: t("Friendlier"), onClick: () => rewrite("friendly") },
    { label: t("More formal"), onClick: () => rewrite("formal") },
    { label: t("Shorter"), onClick: () => rewrite("shorter") },
    { label: t("Fix spelling and grammar"), onClick: () => rewrite("fix") },
    st.conv.language ? { label: t("Translate to {l}", { l: langName(st.conv.language) }), icon: "translate", onClick: () => rewrite("translate:" + st.conv.language) } : null,
    { label: t("Translate to Arabic"), icon: "translate", onClick: () => rewrite("translate:ar") },
  ].filter(Boolean), { width: 260 });
}

async function templatePicker() {
  let list = [];
  try { list = await api(`/inboxes/${st.conv.inbox_id}/whatsapp-templates`); } catch (e) { toast(e.message, "error"); return; }
  if (!list.length) { toast(t("No approved templates found for this WhatsApp number")); return; }
  const sel = h("select", list.map((tp, i) => h("option", { value: i }, `${tp.name} (${tp.language})`)));
  const preview = h("pre.tpl-preview");
  const paramsBox = h("div");
  let values, headerFile;
  const draw = () => {
    const part = (type) => (list[sel.value].components || []).find((c) => c.type === type);
    const body = part("BODY")?.text || "", head = part("HEADER");
    const slots = (text) => new Set(text.match(/\{\{\d+\}\}/g) || []).size;
    values = { params: Array(slots(body)).fill(""), header: Array(head?.format === "TEXT" ? slots(head.text || "") : 0).fill(""), buttons: {} };
    headerFile = null;
    const fill = (text, vals) => vals.reduce((s, v, i) => s.replaceAll(`{{${i + 1}}}`, v || `{{${i + 1}}}`), text);
    const upd = () => { preview.textContent = [head?.format === "TEXT" ? fill(head.text || "", values.header) : "", fill(body, values.params), part("FOOTER")?.text].filter(Boolean).join("\n\n"); };
    const input = (list, i, label) => field(label, h("input", { oninput: (e) => { list[i] = e.target.value; upd(); } }));
    const fileNote = h("span.muted.small");
    mount(paramsBox,
      values.header.map((_, i) => input(values.header, i, t("Value for the header"))),
      ["IMAGE", "VIDEO", "DOCUMENT"].includes(head?.format) ? field(t("Header file"), h("input", { type: "file", accept: { IMAGE: "image/jpeg,image/png", VIDEO: "video/mp4", DOCUMENT: "application/pdf" }[head.format], onchange: async (e) => {
        if (!e.target.files[0]) return;
        const fd = new FormData(); fd.append("file", e.target.files[0]);
        try { headerFile = (await api("/uploads", { method: "POST", form: fd })).id; fileNote.textContent = t("Uploaded"); } catch (x) { toast(x.message, "error"); }
      } })) : null, fileNote,
      values.params.map((_, i) => input(values.params, i, t("Value for {{n}}", { n: i + 1 }))),
      (part("BUTTONS")?.buttons || []).map((b, i) => b.type === "URL" && /\{\{1\}\}/.test(b.url || "") ? field(t("End of the link on “{b}”", { b: b.text }), h("input", { dir: "ltr", oninput: (e) => (values.buttons[i] = e.target.value) }), b.url) : null));
    upd();
  };
  sel.onchange = draw; draw();
  modal(t("Send a WhatsApp template"), [h("p.muted", t("Outside WhatsApp's 24-hour window you can only send an approved template.")), field(t("Template"), sel), paramsBox, preview], {
    actions: [{ label: t("Cancel") }, { label: t("Send template"), primary: true, onClick: async () => {
      const tp = list[sel.value];
      const needsFile = ["IMAGE", "VIDEO", "DOCUMENT"].includes((tp.components || []).find((c) => c.type === "HEADER")?.format);
      if (needsFile && !headerFile) throw new Error(t("Add the header file first"));
      if ([...values.params, ...values.header].some((v) => !v.trim())) throw new Error(t("Fill in every value"));
      await api(`/conversations/${st.conv.id}/whatsapp-template`, { method: "POST", body: { name: tp.name, language: tp.language,
        ...values, header_file: headerFile || "", preview: preview.textContent } });
    } }] });
}

async function upload(file) {
  if (file.size > 25 * 1024 * 1024) { toast(t("Files can be at most 25 MB"), "error"); return; }
  const fd = new FormData(); fd.append("file", file);
  try { const at = await api("/uploads", { method: "POST", form: fd }); st.pending.push(at); drawComposer(); st.ta.focus(); }
  catch (e) { toast(e.message, "error"); }
}

async function send(resolve) {
  const ta = st.ta; const content = ta.value.trim();
  if (!content && !st.pending.length) return;
  const c = st.conv;
  const body = { content, private: st.mode === "note", attachments: st.pending.map((a) => a.id), mentions: st.mentions,
    translate: st.mode === "reply" && st.translate && S.boot.ai.translate,
    cc: c.channel === "email" && st.mode === "reply" ? (st.cc || "").split(/[\s,;]+/).filter(Boolean) : undefined };
  const tmp = { id: "tmp" + Date.now(), _tmp: true, kind: body.private ? "note" : "outgoing", sender_type: "agent", sender_id: S.me.id, sender_name: S.me.name,
    content, attachments: st.pending.slice(), status: "pending", created_at: Date.now(), meta: {} };
  if (!body.translate) st.messages.push(tmp);
  ta.value = ""; st.pending = []; st.mentions = []; st.draft = { ...(st.draft || {}), [c.id]: "" };
  drawMessages(true); drawComposer(); typingPing("");
  try {
    const m = await api(`/conversations/${c.id}/messages`, { method: "POST", body });
    const i = st.messages.indexOf(tmp);
    if (i >= 0) { if (st.messages.some((x) => x.id === m.id)) st.messages.splice(i, 1); else st.messages[i] = m; }
    else if (!st.messages.some((x) => x.id === m.id)) st.messages.push(m);
    drawMessages(true);
    if (resolve) await update({ status: "resolved" });
  } catch (e) {
    st.messages = st.messages.filter((x) => x !== tmp); drawMessages();
    st.ta.value = content; autosize(st.ta); toast(e.message, "error");
  }
}

// ---------- details ----------
function drawDetails() {
  const c = st.conv, ct = st.contact; if (!c || !ct) return;
  const attrDefs = (S.boot.attributes || []).filter((a) => a.enabled);
  const convAttrs = attrDefs.filter((a) => a.data.applies_to === "conversation");
  const contactAttrs = attrDefs.filter((a) => a.data.applies_to !== "conversation");
  const editable = can("contacts:write");
  const saveContact = async (patch) => {
    try { const r = await api("/contacts/" + ct.id, { method: "PATCH", body: patch }); st.contact = r; drawDetails(); toast(t("Saved")); }
    catch (e) { toast(e.message, "error"); }
  };
  const inline = (label, value, key, type = "text") => h("div.kv", h("span.k", label),
    editable ? h("input.inline-edit", { type, value: value || "", placeholder: "—", "aria-label": label,
      onchange: (e) => saveContact({ [key]: e.target.value }) }) : h("span.v", value || "—"));
  const ident = (ct.identities || []).map((i) => h("span.chip.plain", { title: i.external_id }, channelIcon(identityChannel(i.channel), 12), identityName(i.channel)));
  mount(els.details,
    h("button.iconbtn.d-close", { "aria-label": t("Close"), onclick: () => { st.showDetails = false; localStorage.setItem("hollr.details", "0"); els.details.classList.add("hidden"); drawHeader(); } }, icon("x")),
    h("section.d-card.d-contact",
      h("div.d-person", avatar(ct.name || ct.email || "?", ct.avatar, 44),
        h("div", h("b", ct.name || ct.email || ct.phone || t("Visitor")), can("contacts:read") ? h("a", { href: "/contacts/" + ct.id, "data-link": true }, t("Open profile")) : null)),
      inline(t("Name"), ct.name, "name"),
      inline(t("Email"), ct.email, "email", "email"),
      inline(t("Phone"), ct.phone, "phone", "tel"),
      h("div.kv", h("span.k", t("Language")), h("span.v", c.language ? langName(c.language) : "—")),
      ident.length ? h("div.kv", h("span.k", t("Reached via")), h("span.v.wrap", ident)) : null,
      contactAttrs.map((a) => attrRow(a, ct.attributes?.[a.data.key], (v) => saveContact({ attributes: { [a.data.key]: v } }), editable))),
    h("section.d-card",
      h("h3", t("Conversation")),
      h("div.kv", h("span.k", t("Status")), h("span.v", h("span.status-pill." + c.status, statusLabel(c.status)), c.status === "snoozed" && c.snoozed_until ? h("small.muted", " " + fmtDateTime(c.snoozed_until)) : null)),
      h("div.kv", h("span.k", t("Priority")), h("span.v", select(Object.entries(PRI).map(([v, l]) => ({ value: v, label: t(l) })), c.priority, (v) => update({ priority: v }), { "aria-label": t("Priority"), class: "inline-select" }))),
      h("div.kv", h("span.k", t("Team")), h("span.v", h("button.linkbtn", { disabled: !can("conversations:assign"), onclick: (e) => picker(e.currentTarget, teamOptions(), (v) => update({ team_id: v }), { current: c.team_id }) }, c.team_name || t("No team")))),
      h("div.kv", h("span.k", t("Channel")), h("span.v", channelIcon(c.channel, 14), " ", c.inbox_name)),
      h("div.kv", h("span.k", t("Started")), h("span.v", fmtDateTime(c.created_at))),
      c.first_response_at ? h("div.kv", h("span.k", t("First reply")), h("span.v", durationBetween(c.created_at, c.first_response_at))) : null,
      c.sla_policy_id ? h("div.kv", h("span.k", t("SLA")), h("span.v", c.sla_breached ? h("b.danger-text", t("Missed")) : [
        !c.first_response_at && c.sla_first_due ? h("div", t("First reply due {t}", { t: fmtDateTime(c.sla_first_due) })) : null,
        c.sla_resolve_due ? h("div", t("Resolve by {t}", { t: fmtDateTime(c.sla_resolve_due) })) : null])) : null,
      convAttrs.map((a) => attrRow(a, c.attributes?.[a.data.key], (v) => update({ attributes: { [a.data.key]: v } }), can("conversations:update")))),
    h("section.d-card",
      h("h3", t("Tags")),
      h("div.tag-list", c.tags.map((tg) => h("span.chip.tag.removable", tg, h("button", { "aria-label": t("Remove tag {t}", { t: tg }), onclick: () => update({ remove_tags: [tg] }) }, "×"))),
        h("button.chip.add", { onclick: (e) => {
          const opts = tagOptions().filter((o) => !c.tags.includes(o.value));
          const box = picker(e.currentTarget, opts, (v) => update({ add_tags: [v] }), { placeholder: t("Tag or new tag…") });
          const inp = document.querySelector(".picker-input");
          inp?.addEventListener("keydown", (ev) => { if (ev.key === "Enter" && inp.value.trim() && !document.querySelector(".picker-list .menu-item")) { closeMenu(); update({ add_tags: [inp.value.trim()] }); } });
        } }, icon("plus", 12), t("Add")))),
    st.history.length ? h("section.d-card", h("h3", t("Previous conversations")), st.history.slice(0, 6).map((x) =>
      h("a.hist", { href: "/c/" + x.number, "data-link": true }, channelIcon(x.channel, 13), h("span", x.subject || x.last_preview || "#" + x.number), h("small", ago(x.last_message_at))))) : null);
}

function durationBetween(a, b) {
  const m = (b - a) / 60000;
  return m < 1 ? Math.round(m * 60) + t("s") : m < 60 ? Math.round(m) + t("m") : m < 2880 ? (m / 60).toFixed(1) + t("h") : Math.round(m / 1440) + t("d");
}

function attrRow(a, value, save, editable) {
  const d = a.data;
  let input;
  if (!editable) input = h("span.v", value == null || value === "" ? "—" : String(value));
  else if (d.type === "select") input = select([{ value: "", label: "—" }, ...(d.options || []).map((o) => ({ value: o, label: o }))], value || "", (v) => save(v || null), { class: "inline-select", "aria-label": a.name });
  else if (d.type === "boolean") input = h("input", { type: "checkbox", checked: !!value, onchange: (e) => save(e.target.checked), "aria-label": a.name });
  else input = h("input.inline-edit", { type: d.type === "number" ? "number" : d.type === "date" ? "date" : d.type === "link" ? "url" : "text",
    value: value ?? "", placeholder: "—", "aria-label": a.name, onchange: (e) => save(e.target.value === "" ? null : d.type === "number" ? Number(e.target.value) : e.target.value) });
  return h("div.kv", h("span.k", a.name), d.type === "link" && value && !editable && /^https?:\/\//i.test(String(value)) ? h("a", { href: value, target: "_blank", rel: "noopener noreferrer" }, value) : input);
}

// ---------- new outbound conversation ----------
async function newConversation() {
  const inboxes = S.boot.inboxes.filter((i) => i.enabled && i.channel !== "livechat" && i.channel !== "api");
  if (!inboxes.length) { toast(t("Add an email, WhatsApp or Telegram inbox to start conversations.")); return; }
  const inboxSel = select(inboxes.map((i) => ({ value: i.id, label: i.name })), inboxes[0].id, () => {});
  const contactIn = h("input", { placeholder: t("Search contacts by name, email or phone") });
  const results = h("div.contact-results");
  let chosen = null;
  const subj = h("input"); const body = h("textarea", { rows: 5 });
  contactIn.addEventListener("input", debounce(async () => {
    const r = await api("/contacts?limit=6&q=" + encodeURIComponent(contactIn.value)).catch(() => ({ items: [] }));
    mount(results, r.items.map((c) => h("button.contact-pick" + (chosen?.id === c.id ? ".on" : ""), { type: "button", onclick: () => { chosen = c; contactIn.value = c.name || c.email || c.phone; mount(results); } },
      avatar(c.name || c.email, c.avatar, 22), h("span", c.name || "—"), h("small", c.email || c.phone))));
  }, 250));
  modal(t("New conversation"), [field(t("Send from"), inboxSel), field(t("To"), contactIn), results, field(t("Subject"), subj, t("Used for email.")), field(t("Message"), body)], {
    actions: [{ label: t("Cancel") }, { label: t("Send"), primary: true, onClick: async () => {
      if (!chosen) throw new Error(t("Pick a contact"));
      const c = await api("/conversations", { method: "POST", body: { inbox_id: inboxSel.value, contact_id: chosen.id, subject: subj.value, content: body.value } });
      go("/c/" + c.number);
    } }] });
}

// ---------- keyboard ----------
function shortcuts(e) {
  if (e.target.closest("input, textarea, select, [contenteditable]") || e.ctrlKey || e.metaKey || e.altKey || document.querySelector(".overlay, .menu")) return;
  const idx = st.items.findIndex((x) => x.id === st.conv?.id);
  const k = e.key.toLowerCase();
  if (k === "j" || k === "k") {
    const next = st.items[Math.max(0, Math.min(st.items.length - 1, idx + (k === "j" ? 1 : -1)))];
    if (next) go("/c/" + next.number);
  } else if (!st.conv) return;
  else if (k === "r") { e.preventDefault(); st.mode = "reply"; drawComposer(); st.ta.focus(); }
  else if (k === "n") { e.preventDefault(); st.mode = "note"; drawComposer(); st.ta.focus(); }
  else if (k === "e") update({ status: "resolved" });
  else if (k === "a") update({ assignee_id: S.me.id });
  else if (k === "s") snoozeMenu(els.thread.querySelector(".split") || els.thread);
}
