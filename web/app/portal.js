// Customer portal: magic-link sign-in, conversation list, threads, replies.
const root = document.getElementById("p");
const rtl = (navigator.language || "").startsWith("ar");
document.documentElement.dir = rtl ? "rtl" : "ltr";
const T = rtl ? {
  title: "محادثاتك", signin: "سجّل الدخول لمتابعة طلباتك", email: "البريد الإلكتروني", send: "أرسل رابط الدخول",
  sent: "إذا كان بريدك مسجلاً لدينا، ستصلك رسالة برابط الدخول خلال دقيقة.", new: "طلب جديد", subject: "الموضوع", message: "رسالتك",
  submit: "إرسال", reply: "اكتب رداً…", replyBtn: "رد", back: "رجوع", out: "خروج", none: "لا توجد محادثات بعد.", expired: "انتهت صلاحية الرابط. اطلب رابطاً جديداً.",
  open: "مفتوحة", pending: "بانتظارك", resolved: "تم الحل", you: "أنت", error: "حدث خطأ ما", help: "المساعدة", support: "الدعم",
} : {
  title: "Your conversations", signin: "Sign in to follow up on your requests", email: "Email", send: "Email me a sign-in link",
  sent: "If we have that email on file, a sign-in link is on its way. It arrives within a minute.", new: "New request", subject: "Subject", message: "Message",
  submit: "Send", reply: "Write a reply…", replyBtn: "Reply", back: "Back", out: "Sign out", none: "No conversations yet.", expired: "That link expired. Request a new one.",
  open: "Open", pending: "Waiting on you", resolved: "Resolved", you: "You", error: "Something went wrong", help: "Help", support: "Support",
};
function h(tag, attrs, ...kids) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v == null || v === false) continue;
    if (k.startsWith("on")) el.addEventListener(k.slice(2), v); else if (k === "class") el.className = v; else el.setAttribute(k, v);
  }
  for (const k of kids.flat()) if (k != null && k !== false) el.append(k.nodeType ? k : String(k));
  return el;
}
async function api(path, opts = {}) {
  const res = await fetch("/api/portal" + path, { method: opts.method || "GET", headers: { "Content-Type": "application/json", "X-Hollr": "1" },
    body: opts.body ? JSON.stringify(opts.body) : undefined, credentials: "same-origin" });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) {
    let msg = data.error || T.error;
    if (rtl) try { msg = (await import("/assets/js/i18n.js")).arabicMessage(data) || T.error; } catch {}
    const e = new Error(msg); e.status = res.status; throw e; }
  return data;
}
let me = null;
const fmt = (ms) => new Date(ms).toLocaleString(rtl ? "ar" : undefined, { dateStyle: "medium", timeStyle: "short" });
function shell(...body) {
  return [h("header", { class: "top" }, h("div", { class: "bar" },
    h("a", { class: "brand", href: "/portal" }, h("i"), me?.workspace || T.support),
    me ? h("button", { class: "btn ghost", onclick: async () => { await api("/logout", { method: "POST" }); location.reload(); } }, T.out) : h("a", { class: "brand", href: "/help", style: "font-weight:400;font-size:15px" }, T.help))),
    h("main", { class: "wrap" }, ...body)];
}
function login() {
  const email = h("input", { type: "email", id: "e", required: true, autocomplete: "email" });
  const msg = h("div", { role: "status" });
  const expired = new URLSearchParams(location.search).has("expired");
  root.replaceChildren(...shell(h("form", { class: "box login", onsubmit: async (e) => {
    e.preventDefault(); msg.className = ""; msg.textContent = "";
    try { await api("/request-link", { method: "POST", body: { email: email.value } }); msg.className = "ok"; msg.textContent = T.sent; }
    catch (x) { msg.className = "err"; msg.textContent = x.message; }
  } }, h("h1", {}, T.title), h("p", { class: "muted" }, T.signin), expired ? h("p", { class: "err" }, T.expired) : null,
    h("label", { for: "e" }, T.email), email, h("p", {}, h("button", { class: "btn primary" }, T.send)), msg)));
}
const statusLabel = (s) => ({ open: T.open, pending: T.pending, snoozed: T.open, resolved: T.resolved, closed: T.resolved }[s] || s);
async function list() {
  const items = await api("/conversations");
  const err = h("div", { class: "err" });
  const subj = h("input", { id: "s" }), body = h("textarea", { id: "b", required: true });
  const form = h("form", { class: "box", style: "padding:18px;margin:16px 0;display:none", onsubmit: async (e) => {
    e.preventDefault();
    try { const r = await api("/conversations", { method: "POST", body: { subject: subj.value, content: body.value } }); location.hash = r.id; }
    catch (x) { err.textContent = x.message; }
  } }, h("label", { for: "s" }, T.subject), subj, h("label", { for: "b" }, T.message), body, h("p", {}, h("button", { class: "btn primary" }, T.submit)), err);
  root.replaceChildren(...shell(
    h("div", { class: "row" }, h("h1", {}, T.title), h("button", { class: "btn primary", onclick: () => { form.style.display = "block"; subj.focus(); } }, T.new)),
    form,
    h("div", { class: "box list", style: "margin-top:16px" }, items.length ? items.map((c) => h("a", { href: "#" + c.id },
      h("b", {}, c.subject || "#" + c.number), h("span", { class: "s" }, h("span", { class: "pill " + (["resolved", "closed"].includes(c.status) ? "resolved" : "open") }, statusLabel(c.status))),
      h("small", {}, "#" + c.number + "  " + fmt(c.last_message_at)))) : h("div", { class: "empty" }, T.none))));
}
async function thread(id) {
  const d = await api("/conversations/" + encodeURIComponent(id));
  const ta = h("textarea", { placeholder: T.reply, "aria-label": T.reply, required: true });
  const err = h("div", { class: "err" });
  root.replaceChildren(...shell(
    h("p", {}, h("a", { href: "#", onclick: (e) => { e.preventDefault(); location.hash = ""; } }, T.back)),
    h("div", { class: "row" }, h("h1", {}, d.conversation.subject || "#" + d.conversation.number), h("span", { class: "pill" }, statusLabel(d.conversation.status))),
    h("div", { class: "box", style: "margin-top:16px" },
      h("div", { class: "thread" }, d.messages.map((m) => h("div", { class: "m " + (m.kind === "incoming" ? "me" : "them") },
        h("small", {}, (m.kind === "incoming" ? T.you : (m.sender_name || me.workspace)) + "  " + fmt(m.created_at)),
        m.content ? h("div", { class: "b" }, m.content) : null,
        ...(m.attachments || []).map((a) => h("div", {}, h("a", { href: a.url, target: "_blank", rel: "noopener" }, "📎 " + a.filename)))))),
      h("form", { class: "reply", onsubmit: async (e) => {
        e.preventDefault();
        try { await api("/conversations/" + encodeURIComponent(id) + "/messages", { method: "POST", body: { content: ta.value } }); thread(id); }
        catch (x) { err.textContent = x.message; }
      } }, ta, h("p", { style: "margin:10px 0 0" }, h("button", { class: "btn primary" }, T.replyBtn)), err))));
}
async function route() {
  try {
    me = me || await api("/me");
    if (me.accent) document.documentElement.style.setProperty("--accent", me.accent);
    const id = location.hash.slice(1);
    if (id) await thread(id); else await list();
  } catch (e) { if (e.status === 401) login(); else root.replaceChildren(...shell(h("p", { class: "err" }, e.message))); }
}
window.addEventListener("hashchange", route);
route();
