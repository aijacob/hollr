// Settings: workspace, channels, team, workflow, AI, integrations, security.
import { h, mount, icon, t, toast, modal, confirmDialog, field, toggle, select, copyBtn, channelIcon, avatar, ago, fmtDate, fmtDateTime, empty, serverText } from "./ui.js";
import { S, api, go, can, reloadBoot } from "./main.js";

const SECTIONS = [
  { group: "Account", items: [["profile", "Profile and security", "user"]] },
  { group: "Workspace", items: [["general", "General", "gear", "settings:general"], ["inboxes", "Inboxes and channels", "inbox", "settings:inboxes"],
    ["agents", "Agents", "users", "settings:users"], ["teams", "Teams", "users", "settings:teams"], ["roles", "Roles", "shield", "settings:roles"]] },
  { group: "Workflow", items: [["automations", "Automations", "bolt", "settings:automations"], ["assignment", "Auto-assignment", "user", "settings:automations"],
    ["sla", "SLA policies", "clock", "settings:sla"], ["hours", "Business hours", "clock", "settings:sla"], ["macros", "Macros", "bolt"],
    ["tags", "Tags", "tag", "settings:tags"], ["statuses", "Custom statuses", "check", "settings:tags"], ["attributes", "Custom attributes", "note", "settings:tags"]] },
  { group: "AI", items: [["ai", "AI and translation", "sparkle", "settings:ai"], ["ai-actions", "AI actions", "bolt", "settings:ai"], ["mcp", "MCP servers", "api", "settings:ai"]] },
  { group: "Integrations", items: [["webhooks", "Webhooks", "api", "settings:integrations"], ["api-keys", "API keys", "key", "settings:integrations"],
    ["sso", "Single sign-on", "lock", "settings:integrations"], ["email", "Email delivery", "mail", "*"], ["portal", "Customer portal", "globe", "settings:general"]] },
  { group: "Security", items: [["audit", "Activity log", "shield", "audit:read"]] },
];

export default async function settings(root, params, qs) {
  const allowed = SECTIONS.flatMap((g) => g.items).filter(([, , , p]) => !p || can(p));
  let section = params.section || "";
  if (!section) { go("/settings/" + (allowed.find(([k]) => k === "inboxes") ? "inboxes" : "profile"), true); return; }
  const content = h("div.settings-content");
  mount(root, h("div.settings",
    h("nav.settings-nav", { "aria-label": t("Settings") }, h("h1", t("Settings")),
      SECTIONS.map((g) => { const items = g.items.filter(([, , , p]) => !p || can(p)); return items.length ? h("div.view-group", h("h2", t(g.group)),
        items.map(([k, l, ic]) => h("a.view" + (k === section ? ".active" : ""), { href: "/settings/" + k, "data-link": true, "aria-current": k === section ? "page" : null }, icon(ic, 16), h("span", t(l))))) : null; })),
    content));
  const fn = PAGES[section];
  if (!fn) { mount(content, h("p", t("Page not found"))); return; }
  try { await fn(content, qs); } catch (e) { mount(content, h("div.callout.danger", e.message)); }
}

function page(el, title, desc, ...body) { mount(el, h("header.set-head", h("div", h("h2", title), desc ? h("p.muted", desc) : null)), ...body); }
const saveBar = (onSave, label = t("Save changes")) => h("div.save-bar", h("button.btn.primary", { onclick: async (e) => { e.target.disabled = true; try { await onSave(); toast(t("Saved")); } catch (x) { toast(x.message, "error"); } e.target.disabled = false; } }, label));
const lines = (txt) => txt.split(/[\n,]/).map((s) => s.trim()).filter(Boolean);
const kvParse = (txt) => Object.fromEntries(txt.split("\n").map((l) => l.split(":")).filter((p) => p.length >= 2 && p[0].trim()).map(([k, ...v]) => [k.trim(), v.join(":").trim()]));
const kvFormat = (obj) => Object.entries(obj || {}).map(([k, v]) => `${k}: ${v}`).join("\n");
const rand = (n = 24) => [...crypto.getRandomValues(new Uint8Array(n))].map((b) => b.toString(16).padStart(2, "0")).join("");
const TZS = (() => { try { return Intl.supportedValuesOf("timeZone"); } catch { return ["Asia/Dubai", "UTC", "Europe/London", "Asia/Kolkata"]; } })();
const LANGS = [["en", "English"], ["ar", "العربية"]];
const PRIOS = ["low", "normal", "high", "urgent"];

const MASK = "••••••••"; // what the server shows for a stored secret

const PAGES = {};

// proof asks for the password, and a code when two-step verification is on,
// before a change that could lock someone out or open a second way in.
function proof() {
  const pw = h("input", { type: "password", autocomplete: "current-password" });
  const code = S.me.totp_enabled ? h("input.code-input", { inputmode: "numeric", autocomplete: "one-time-code", maxlength: 7 }) : null;
  return {
    fields: [field(t("Your password"), pw, t("Leave empty if you only sign in with SSO.")), code ? field(t("Code from your authenticator app"), code) : null],
    values: () => ({ password: pw.value, code: code?.value || "" }),
  };
}

// ---------- profile ----------
PAGES.profile = async (el) => {
  const me = S.me;
  const name = h("input", { value: me.name });
  const loc = select(LANGS.map(([v, l]) => ({ value: v, label: l })), me.locale, () => {});
  const av = h("input", { value: me.avatar || "", placeholder: "https://…", type: "url" });
  const cur = h("input", { type: "password", autocomplete: "current-password" }), nw = h("input", { type: "password", autocomplete: "new-password", minlength: 10 });
  const twofa = h("div");
  const keys = h("div");
  const drawTwoFA = () => mount(twofa, me.totp_enabled
    ? [h("p", h("span.chip.ok", icon("shield", 12), t("On")), " ", t("You'll be asked for a code from your authenticator app when you sign in.")),
       h("button.btn", { onclick: () => {
         const p = proof();
         modal(t("Turn off two-step verification"), p.fields, { actions: [{ label: t("Cancel") }, { label: t("Turn off"), danger: true, onClick: async () => {
           await api("/me/2fa/disable", { method: "POST", body: p.values() }); me.totp_enabled = false; drawTwoFA(); } }] });
       } }, t("Turn off"))]
    : [h("p.muted", t("Protect your account with a code from an app like Google Authenticator, 1Password or Authy.")),
       h("button.btn.primary", { onclick: () => {
         const p = proof();
         modal(t("Set up two-step verification"), p.fields, { actions: [{ label: t("Cancel") }, { label: t("Continue"), primary: true, onClick: async () => showQR(await api("/me/2fa/setup", { method: "POST", body: p.values() })) }] });
       } }, t("Set up"))]);
  const showQR = (r) => {
         const code = h("input.code-input", { inputmode: "numeric", autocomplete: "one-time-code", maxlength: 7 });
         modal(t("Set up two-step verification"), [h("ol.steps", h("li", t("Scan this code with your authenticator app.")), h("li", t("Enter the 6-digit code it shows."))),
           h("img.qr", { src: r.qr, alt: t("QR code"), width: 200, height: 200 }), h("p.muted.small", t("Can't scan? Enter this key:"), " ", h("code", r.secret)), field(t("Code"), code)],
           { actions: [{ label: t("Cancel") }, { label: t("Turn on"), primary: true, onClick: async () => { await api("/me/2fa/enable", { method: "POST", body: { code: code.value } }); me.totp_enabled = true; drawTwoFA(); toast(t("Two-step verification is on")); } }] });
  };
  const drawKeys = async () => {
    const list = await api("/me/api-keys");
    mount(keys, list.length ? h("table.table", h("tbody", list.map((k) => h("tr", h("td", h("b", k.name)), h("td", h("code", k.prefix + "…")), keyLimits(k), h("td.muted", k.last_used_at ? t("Used {t}", { t: ago(k.last_used_at) }) : t("Never used")),
      h("td.right", h("button.btn.sm.danger.ghost", { onclick: async () => { if (await confirmDialog(t("Revoke this key?"), t("Anything using it stops working immediately."), { label: t("Revoke") })) { await api("/me/api-keys/" + k.id, { method: "DELETE" }); drawKeys(); } } }, t("Revoke"))))))) : h("p.muted", t("No keys yet.")),
      h("button.btn", { onclick: () => {
        const n = h("input", { placeholder: t("e.g. Zapier, internal dashboard") });
        const p = proof(), perms = new Set();
        let days = "90";
        const list = h("div.check-list", { hidden: true }, S.boot.permissions.filter((x) => can(x.Key)).map((x) => h("label.check", h("input", { type: "checkbox", onchange: (e) => e.target.checked ? perms.add(x.Key) : perms.delete(x.Key) }), t(x.Label))));
        modal(t("New API key"), [field(t("Name"), n),
          field(t("Expires"), select([{ value: "30", label: t("In 30 days") }, { value: "90", label: t("In 90 days") }, { value: "365", label: t("In a year") }, { value: "0", label: t("Never") }], days, (v) => (days = v))),
          field(t("Access"), select([{ value: "all", label: t("Everything you can do") }, { value: "some", label: t("Only what you pick") }], "all", (v) => { list.hidden = v === "all"; if (v === "all") { perms.clear(); list.querySelectorAll("input").forEach((x) => (x.checked = false)); } })), list, p.fields], { actions: [{ label: t("Cancel") }, { label: t("Create key"), primary: true, onClick: async () => {
          if (!list.hidden && !perms.size) throw new Error(t("Pick at least one permission"));
          const k = await api("/me/api-keys", { method: "POST", body: { name: n.value, expires_days: +days, permissions: [...perms], ...p.values() } });
          modal(t("Copy your key now"), [h("p", t("It won't be shown again. It never does more than you can.")), h("div.secret", h("code", k.key), copyBtn(k.key)),
            h("p.muted.small", t("Use it as: Authorization: Bearer <key>"))]); drawKeys();
        } }] });
      } }, icon("plus", 14), t("New API key")));
  };
  page(el, t("Profile and security"), null,
    h("section.card", h("h3", t("Profile")), field(t("Name"), name), field(t("Language"), loc, t("Changes the app language and right-to-left layout.")), field(t("Avatar image URL"), av),
      saveBar(async () => { await api("/me", { method: "PATCH", body: { name: name.value, locale: loc.value, avatar: av.value } }); if (loc.value !== me.locale) location.reload(); me.name = name.value; })),
    h("section.card", h("h3", t("Password")), field(t("Current password"), cur), field(t("New password"), nw, t("At least 10 characters. Changing it signs you out everywhere.")),
      saveBar(async () => { const r = await api("/me", { method: "PATCH", body: { password: nw.value, current_password: cur.value } }); if (r.signed_out) location.href = "/"; }, t("Change password"))),
    h("section.card", h("h3", t("Two-step verification")), twofa),
    h("section.card", h("h3", t("Personal API keys")), h("p.muted", t("For scripts and integrations. Full API reference is in the README.")), keys));
  drawTwoFA(); drawKeys();
};

const keyLimits = (k) => h("td.muted", [k.permissions?.length ? t("Limited access") : t("Full access"), " · ",
  !k.expires_at ? t("never expires") : k.expires_at < Date.now() ? h("span.danger-text", t("expired")) : t("until {d}", { d: fmtDate(k.expires_at) })]);

// ---------- general ----------
PAGES.general = async (el) => {
  const g = await api("/settings/general");
  const f = {
    name: h("input", { value: g.name }), logo: h("input", { value: g.logo || "", type: "url", placeholder: "https://…/logo.svg" }),
    accent: h("input", { type: "color", value: g.accent || "#FFC83D" }), base: h("input", { value: g.base_url || "", type: "url", placeholder: "https://support.yourcompany.com", dir: "ltr", disabled: !can("*") }),
    lang: select(LANGS.map(([v, l]) => ({ value: v, label: l })), g.default_language || "en", () => {}),
    tz: select(TZS, g.timezone || "Asia/Dubai", () => {}),
    auto: h("input", { type: "number", min: 0, value: g.auto_resolve_days || 0 }), csat: h("input", { type: "number", min: 0, value: g.csat_delay_minutes || 0 }),
  };
  page(el, t("General"), t("How your workspace looks and behaves."),
    h("section.card", field(t("Workspace name"), f.name), field(t("Logo URL"), f.logo), field(t("Brand colour"), f.accent, t("Used for the chat widget launcher and emails.")),
      field(t("Public URL"), f.base, t("The address customers and channel webhooks reach Hollr on. Needed for Telegram, Meta webhooks and email links.") + (can("*") ? "" : " " + t("Only an administrator can change it."))),
      field(t("Default language"), f.lang), field(t("Timezone"), f.tz, t("Used for business hours, reports and snooze times.")),
      field(t("Auto-resolve pending conversations after (days)"), f.auto, t("0 turns it off. Only affects conversations waiting on the customer.")),
      field(t("Send the rating survey after (minutes)"), f.csat, t("Wait time after resolving before the survey goes out.")),
      saveBar(async () => { await api("/settings/general", { method: "PUT", body: { ...g, name: f.name.value, logo: f.logo.value, accent: f.accent.value, base_url: f.base.value,
        default_language: f.lang.value, timezone: f.tz.value, auto_resolve_days: +f.auto.value, csat_delay_minutes: +f.csat.value } }); await reloadBoot(); })));
};

// ---------- inboxes ----------
const CH = {
  livechat: { label: "Website chat", desc: "A chat bubble on your website." },
  email: { label: "Email", desc: "A shared support address, over IMAP and SMTP." },
  whatsapp: { label: "WhatsApp", desc: "WhatsApp Business through Meta's Cloud API." },
  instagram: { label: "Instagram", desc: "Instagram Direct messages for a business account." },
  messenger: { label: "Messenger", desc: "Facebook Page messages." },
  telegram: { label: "Telegram", desc: "A Telegram bot from @BotFather." },
  api: { label: "API", desc: "Your own chat surface or app, over HTTP." },
};

PAGES.inboxes = async (el, qs) => {
  const list = await api("/inboxes");
  const welcome = qs.get("welcome") ? h("div.callout", icon("sparkle", 18), h("div", h("b", t("Welcome to Hollr")),
    h("p", t("A website chat inbox is ready. Add your other channels here, then invite your team in Agents.")))) : null;
  page(el, t("Inboxes and channels"), t("Each inbox is one place customers reach you."),
    welcome,
    h("div.inbox-grid", list.map((i) => h("button.inbox-card", { onclick: () => editInbox(el, i) },
      h("span.ch-ic", channelIcon(i.channel, 20)), h("b", i.name), h("small", t(CH[i.channel]?.label || i.channel)),
      h("span.chip" + (i.enabled ? ".ok" : ""), i.enabled ? t("On") : t("Off")), i.ai_enabled ? h("span.chip.ai", icon("sparkle", 11), t("AI")) : null, troubled(i) ? h("span.chip.danger", t("Needs attention")) : null)),
      h("button.inbox-card.add", { onclick: () => pickChannel(el) }, icon("plus", 22), h("b", t("Add a channel")))));
};

// An inbox needs attention when its latest attempt at something failed.
function troubled(i) {
  const s = i.health;
  return i.enabled && s && (s.last_problem_at > s.last_webhook_at || s.last_send_err_at > s.last_send_ok_at || s.last_poll_err_at > s.last_poll_ok_at);
}
const PROBLEMS = {
  bad_signature: "Messages arrived with a signature that doesn't match the app secret, so they were refused.",
  bad_verify_token: "Meta tried to verify the callback URL with a different verify token.",
  other_account: "Messages arrived for an account that no inbox here is set up for.",
};
function healthBox(i) {
  const s = i.health;
  if (!s) return null;
  const rows = [], row = (ok, text, detail, at) => rows.push(h("li" + (ok ? ".ok" : ".fail"), icon(ok ? "check" : "x", 14), h("span", text, at ? h("small.muted", " " + ago(at)) : null, detail ? h("small.detail", { dir: "auto" }, detail) : null)));
  if (s.last_problem_at > s.last_webhook_at) row(false, t(PROBLEMS[s.last_problem] || "A webhook was refused."), s.problem_detail, s.last_problem_at);
  else if (s.last_webhook_at) row(true, t("Last message from the channel"), "", s.last_webhook_at);
  if (s.last_poll_err_at > s.last_poll_ok_at) row(false, t("Checking for new messages failed"), s.last_poll_error, s.last_poll_err_at);
  else if (s.last_poll_ok_at) row(true, t("Last check for new messages"), "", s.last_poll_ok_at);
  if (s.last_send_err_at > s.last_send_ok_at) row(false, t("The last message couldn't be sent"), s.last_send_error, s.last_send_err_at);
  else if (s.last_send_ok_at) row(true, t("Last message sent"), "", s.last_send_ok_at);
  return rows.length ? h("ul.checks", rows) : null;
}

const CHECKS = {
  inbox_on: ["", "This inbox is turned off"],
  token: ["The access token works", "Meta doesn't accept the access token"],
  account: ["", "The token belongs to a different account than the ID above"],
  app_secret: ["The app secret is right", "The app secret doesn't belong to the app that made this token"],
  permissions: ["The token may send and receive messages", "The token is missing a permission. Make a new one that includes it", "Couldn't read the token's permissions"],
  token_expires: ["", "The access token expires. Use a permanent one from a system user"],
  business_account: ["", "Add the WhatsApp Business Account ID, so Hollr can subscribe to messages for you"],
  subscribed: ["Meta sends this account's messages to your app", "Meta isn't sending this account's messages to your app. Save the inbox to subscribe it", "Couldn't check whether the account is subscribed"],
  webhook_received: ["Messages reach Hollr", "Nothing has arrived yet. Send a message to this account from another phone, then check again"],
  webhook_bad_signature: ["", PROBLEMS.bad_signature], webhook_bad_verify_token: ["", PROBLEMS.bad_verify_token], webhook_other_account: ["", PROBLEMS.other_account],
  last_send: ["", "The last message couldn't be sent"],
  public_url: ["", "Meta only calls https addresses. Set the public URL in Settings, General"],
};
function checkButton(inbox) {
  const out = h("div");
  return h("div.field", h("button.btn", { onclick: async (e) => {
    const b = e.currentTarget; b.disabled = true; mount(out, h("p.muted", t("Checking…")));
    try {
      const list = await api(`/inboxes/${inbox.id}/check`, { method: "POST" });
      mount(out, h("ul.checks", list.map((c) => {
        const [ok, bad, unknown] = CHECKS[c.key] || [c.key, c.key];
        const text = c.status === "ok" ? ok : c.status === "unknown" ? unknown || bad : bad;
        return h("li." + c.status, icon(c.status === "ok" ? "check" : c.status === "fail" ? "x" : "clock", 14), h("span", t(text), c.detail ? h("small.detail", { dir: "auto" }, c.detail) : null));
      })), h("details.adv", h("summary", t("Still nothing? Check these in Meta")), steps(
        t("The app is in Live mode. In Development mode only people with a role in the app reach you."),
        t("Instagram only: in the Instagram app, Settings → Messages and story replies → Message controls → Allow access to messages is on."),
        t("Under Webhooks, the object is Page for Messenger, Instagram for Instagram and WhatsApp Business Account for WhatsApp."),
        t("The fields listed above are subscribed."))));
    } catch (x) { mount(out, h("p.danger-text", x.message)); }
    b.disabled = false;
  } }, icon("refresh", 14), t("Check setup")), out);
}

function pickChannel(el) {
  const m = modal(t("Add a channel"), h("div.channel-pick", Object.entries(CH).map(([k, v]) => h("button.channel-opt", { onclick: () => { m.close(); editInbox(el, { channel: k, name: t(v.label), enabled: true, csat_enabled: true, config: {} }); } },
    channelIcon(k, 22), h("b", t(v.label)), h("small", t(v.desc))))), { wide: true });
}

function steps(...items) { return h("ol.steps", items.map((x) => h("li", x))); }

function editInbox(el, inbox) {
  const isNew = !inbox.id;
  const c = { ...(inbox.config || {}) };
  const inp = (k, attrs = {}) => h("input", { value: c[k] ?? "", ...attrs, oninput: (e) => (c[k] = attrs.type === "number" ? +e.target.value : e.target.value) });
  const secret = (k) => inp(k, { type: "password", autocomplete: "off", placeholder: c[k] ? "" : t("Paste here") });
  const name = h("input", { value: inbox.name || "" });
  let enabled = inbox.enabled !== false, ai = !!inbox.ai_enabled, csat = inbox.csat_enabled !== false;
  const team = select([{ value: "", label: t("No team") }, ...S.boot.teams.map((x) => ({ value: x.id, label: x.name }))], inbox.team_id || "", () => {});
  const ilang = select([{ value: "", label: t("Detect automatically") }, ...LANGS.map(([v, l]) => ({ value: v, label: l }))], inbox.language || "", () => {});
  const webhook = inbox.webhook_url;
  const ch = inbox.channel;
  if (isNew && ch === "api") c.secret = rand(24);
  let specific = [];
  if (ch === "livechat") {
    const origins = h("textarea", { rows: 2, value: (c.allowed_origins || []).join("\n"), placeholder: "https://www.example.com", dir: "ltr" });
    origins.oninput = () => (c.allowed_origins = lines(origins.value));
    const snippet = `<script>window.HollrSettings = { inbox: "${inbox.id || "SAVE_FIRST"}" };</script>\n<script src="${S.boot.public_url}/widget.js" async></script>`;
    const verify = `// On your server, for a signed-in user:\nuser_hash = HMAC_SHA256(identity_secret, user.id) // hex\n\n<script>window.HollrSettings = {\n  inbox: "${inbox.id || "…"}",\n  user: { id: "42", name: "Sara", email: "sara@example.com", hash: "<user_hash>" }\n};</script>`;
    specific = [
      field(t("Greeting"), inp("greeting")), field(t("Greeting in Arabic"), inp("greeting_ar", { dir: "rtl" })),
      field(t("Away message"), inp("offline_message"), t("Shown when nobody is online.")),
      h("div.row-2", field(t("Colour"), inp("color", { type: "color", value: c.color || "#1B1F3B" })), field(t("Position"), select([{ value: "right", label: t("Bottom right") }, { value: "left", label: t("Bottom left") }], c.position || "right", (v) => (c.position = v)))),
      toggle(t("Ask for an email before chatting"), c.ask_email, (v) => (c.ask_email = v)),
      toggle(t("Show help articles in the widget"), c.show_articles, (v) => (c.show_articles = v)),
      field(t("Allowed websites"), origins, t("One per line. Leave empty to allow any site. Browsers enforce this.")),
      h("div.field", h("label", t("Install")), h("pre.code", snippet), copyBtn(snippet, t("Copy snippet"))),
      h("details.adv", h("summary", t("Verified identity (recommended for logged-in users)")),
        h("p.muted", t("Links chats to the right customer record securely. Without it, a visitor can't be matched to an existing contact by email.")),
        field(t("Identity secret"), secret("identity_secret")), h("button.btn.sm", { onclick: () => { c.identity_secret = rand(24); modal(t("Identity secret"), [h("p", t("Copy it into your website's server config, then save this inbox.")), h("div.secret", h("code", c.identity_secret), copyBtn(c.identity_secret))]); } }, t("Generate secret")),
        h("pre.code", verify)),
    ];
  } else if (ch === "email") {
    const oauth = h("div", { hidden: c.auth_type !== "oauth2" },
      field(t("Token address"), inp("oauth_token_url", { dir: "ltr", placeholder: "https://login.microsoftonline.com/TENANT/oauth2/v2.0/token" })),
      h("div.row-2", field(t("Client ID"), inp("oauth_client_id", { dir: "ltr" })), field(t("Client secret"), secret("oauth_client_secret"))),
      field(t("Refresh token"), secret("oauth_refresh_token"), t("Leave empty for app-only access (Microsoft 365 client credentials).")),
      field(t("Scope"), inp("oauth_scope", { dir: "ltr", placeholder: "https://outlook.office365.com/.default" })));
    const oauthBox = h("div", field(t("Sign-in method"), select([{ value: "", label: t("Password") }, { value: "oauth2", label: "OAuth 2.0 (XOAUTH2)" }], c.auth_type || "", (v) => { c.auth_type = v; oauth.hidden = v !== "oauth2"; }),
      t("Applies to both IMAP and SMTP. Microsoft 365 needs OAuth.")), oauth);
    specific = [
      h("div.row-2", field(t("Support address"), inp("address", { type: "email", dir: "ltr" })), field(t("From name"), inp("from_name"))),
      h("h4", t("Incoming (IMAP)")),
      h("div.row-2", field(t("IMAP host"), inp("imap_host", { dir: "ltr", placeholder: "imap.zoho.com" })), field(t("Port"), inp("imap_port", { type: "number", placeholder: "993" }))),
      h("div.row-2", field(t("Username"), inp("imap_user", { dir: "ltr" })), field(t("Password or app password"), secret("imap_password"))),
      field(t("Folder"), inp("imap_folder", { placeholder: "INBOX", dir: "ltr" }), t("Checked every minute. The first check imports the last 3 days of unread mail.")),
      inbox.health?.unknown_mail_via && c.sender_check !== "off" && !c.auth_server ? h("div.callout", icon("shield", 18), h("div", h("b", t("Senders can't be verified yet")),
        h("p", t("Your mail server calls itself {s}. If that is your own server, enter it below so Hollr can tell real senders from forged ones.", { s: inbox.health.unknown_mail_via })))) : null,
      h("details.adv", h("summary", t("Sender verification")),
        h("p.muted", t("Anyone can write any From address. Hollr links an email to an existing customer only when your mail server confirmed the sender (SPF, DKIM or DMARC). Everyone else gets a separate contact.")),
        field(t("Your mail server's name"), inp("auth_server", { dir: "ltr", placeholder: "mx.yourcompany.com" }), t("As it appears in the Authentication-Results header. Leave empty for Gmail, Microsoft 365 and other large providers.")),
        toggle(t("Verify senders"), c.sender_check !== "off", (v) => (c.sender_check = v ? "" : "off"), t("Turn this off only if your mail server already rejects forged mail."))),
      h("h4", t("Outgoing (SMTP)")),
      h("div.row-2", field(t("SMTP host"), inp("smtp_host", { dir: "ltr", placeholder: "smtp.zoho.com" })), field(t("Port"), inp("smtp_port", { type: "number", placeholder: "587" }))),
      h("div.row-2", field(t("Username"), inp("smtp_user", { dir: "ltr" })), field(t("Password or app password"), secret("smtp_password"))),
      field(t("Security"), select([{ value: "starttls", label: "STARTTLS (587)" }, { value: "tls", label: "TLS (465)" }, { value: "none", label: t("None") }], c.smtp_security || "starttls", (v) => (c.smtp_security = v))),
      oauthBox,
      field(t("Signature"), h("textarea", { rows: 3, value: c.signature || "", oninput: (e) => (c.signature = e.target.value) })),
    ];
  } else if (ch === "whatsapp") {
    specific = [
      steps([metaLink("https://developers.facebook.com/apps", t("In Meta for Developers, create an app with the WhatsApp product and add your number."))],
        t("Under WhatsApp → Configuration, paste the callback URL and verify token below and subscribe to messages."),
        t("Copy the phone number ID and the WhatsApp Business Account ID from WhatsApp → API setup."),
        [metaLink("https://business.facebook.com/settings/system-users", t("Create a system user and give it a token that never expires, with whatsapp_business_messaging and whatsapp_business_management."))]),
      webhookBox(["messages"]),
      h("div.row-2", field(t("Phone number ID"), inp("phone_number_id", { dir: "ltr" })), field(t("WhatsApp Business Account ID"), inp("business_account_id", { dir: "ltr" }), t("Needed to send templates and to receive messages."))),
      field(t("Access token"), secret("access_token")), field(t("App secret"), secret("app_secret"), t("App settings → Basic. Proves that messages really come from Meta.")),
      toggle(t("Show customers when their message was read"), c.send_read_receipts, (v) => (c.send_read_receipts = v), t("Sends WhatsApp's blue ticks when an agent opens the conversation.")),
    ];
  } else if (ch === "messenger") {
    specific = [
      steps([metaLink("https://developers.facebook.com/apps", t("In Meta for Developers, add Messenger to your app."))],
        t("Under Messenger → Settings, paste the callback URL and verify token below and subscribe to the fields listed."),
        t("Find the Page ID on your Facebook Page under About → Page transparency."),
        longToken(), t("Save. Hollr subscribes the Page to your app for you.")),
      webhookBox(META_FIELDS),
      field(t("Page ID"), inp("page_id", { dir: "ltr", inputmode: "numeric" })),
      field(t("Page access token"), secret("page_access_token")), field(t("App secret"), secret("app_secret"), t("App settings → Basic. Proves that messages really come from Meta.")),
    ];
  } else if (ch === "instagram") {
    const box = h("div");
    const draw = () => {
      const ig = c.login_type === "instagram";
      mount(box, ig ? steps([metaLink("https://developers.facebook.com/apps", t("In Meta for Developers, add Instagram to your app and open API setup with Instagram login."))],
          t("Generate a token for your account there, and copy the account ID shown next to it."),
          t("Paste the callback URL and verify token below on the same screen and subscribe to the fields listed."), t("Copy the Instagram app secret from that screen. It isn't the one under App settings → Basic."))
        : steps(t("Your Instagram account must be a professional account linked to a Facebook Page."),
          [metaLink("https://developers.facebook.com/apps", t("In Meta for Developers, add Messenger and Webhooks to your app."))],
          t("Under Webhooks, pick the Instagram object, paste the callback URL and verify token below and subscribe to the fields listed."),
          longToken(), t("Find the Instagram account ID in Meta Business settings → Accounts → Instagram accounts.")),
        webhookBox(ig ? ["messages", "messaging_postbacks", "messaging_seen", "message_echoes"] : ["messages", "messaging_postbacks", "messaging_seen"]),
        field(t("Instagram account ID"), inp("instagram_id", { dir: "ltr", inputmode: "numeric" })),
        field(ig ? t("Instagram access token") : t("Page access token"), secret("page_access_token"), ig ? t("Starts with IGA. Hollr renews it before it runs out.") : t("The token of the linked Facebook Page.")),
        ig ? field(t("Instagram app secret"), secret("instagram_app_secret")) : field(t("App secret"), secret("app_secret"), t("App settings → Basic. Proves that messages really come from Meta.")),
        ig ? null : field(t("Instagram app secret (only if messages are refused)"), secret("instagram_app_secret"), t("If you set up the webhook on the Instagram product screen, Meta signs with that screen's secret instead.")));
    };
    draw();
    specific = [field(t("How your app connects"), select([{ value: "facebook", label: t("Facebook Login, through the linked Page") }, { value: "instagram", label: t("Instagram Login, without a Page") }], c.login_type || "facebook", (v) => { c.login_type = v; draw(); })), box];
  } else if (ch === "telegram") {
    specific = [
      steps(t("Message @BotFather on Telegram and send /newbot."), t("Paste the token it gives you below.")),
      field(t("Bot token"), secret("bot_token")),
      field(t("How to receive messages"), select([{ value: "webhook", label: t("Webhook (needs a public https URL)") }, { value: "polling", label: t("Polling (works anywhere)") }], c.mode || "webhook", (v) => (c.mode = v))),
    ];
  } else if (ch === "api") {
    specific = [
      field(t("Callback URL"), inp("callback_url", { dir: "ltr", placeholder: "https://your-app.com/hollr" }), t("Agent replies are POSTed here, signed with X-Hollr-Signature. Without one, replies are only stored for your app to fetch.")),
      field(t("Secret"), h("div.secret", h("code", c.secret === MASK ? t("Stored. Make a new one if you lost it.") : c.secret || ""), c.secret && c.secret !== MASK ? copyBtn(c.secret) : null,
        h("button.btn.sm", { onclick: (e) => { c.secret = rand(24); const box = e.currentTarget.parentElement; mount(box, h("code", c.secret), copyBtn(c.secret)); } }, t("New secret"))), t("Copy it now. It isn't shown again after you save.")),
      webhook ? h("div.field", h("label", t("Send customer messages to")), h("pre.code", `POST ${webhook}\nX-Hollr-Secret: <your secret>\n\n{"contact": {"id": "user-42", "name": "Sara"}, "content": "Hello"}`)) : null,
    ];
  }
  const meta = ["whatsapp", "messenger", "instagram"].includes(ch);
  const m = modal(isNew ? t("Add {c}", { c: t(CH[ch].label) }) : inbox.name, [
    isNew ? null : healthBox(inbox),
    field(t("Inbox name"), name),
    ...specific,
    meta && !isNew ? checkButton(inbox) : null,
    h("h4", t("Handling")),
    field(t("Team"), team, t("New conversations go to this team.")), field(t("Language"), ilang),
    toggle(t("Enabled"), enabled, (v) => (enabled = v), t("You can save an inbox that is turned off before everything is filled in.")),
    toggle(t("AI assistant answers first"), ai, (v) => (ai = v), S.boot.ai.enabled ? t("Hands off to your team when it can't help.") : t("Set up AI in Settings → AI first.")),
    toggle(t("Send a rating survey after resolving"), csat, (v) => (csat = v)),
  ], { wide: true, actions: [
    !isNew ? { label: t("Delete inbox"), danger: true, onClick: async () => {
      if (await confirmDialog(t("Delete {n}?", { n: inbox.name }), t("All its conversations are deleted too."))) { await api("/inboxes/" + inbox.id, { method: "DELETE" }); await reloadBoot(); PAGES.inboxes(el, new URLSearchParams()); }
      else return false;
    } } : null,
    { label: t("Cancel") },
    { label: isNew ? t("Create inbox") : t("Save"), primary: true, onClick: async () => {
      const body = { ...inbox, name: name.value, config: c, enabled, ai_enabled: ai, csat_enabled: csat, team_id: team.value, language: ilang.value };
      const r = await api("/inboxes" + (isNew ? "" : "/" + inbox.id), { method: isNew ? "POST" : "PUT", body });
      if (r.warning) toast(serverText(r, "warning"), "error"); else toast(t("Saved"));
      await reloadBoot(); await PAGES.inboxes(el, new URLSearchParams());
      if (isNew && (meta || ch === "livechat" || ch === "api")) editInbox(el, r.inbox);
    } },
  ].filter(Boolean) });
}

const META_FIELDS = ["messages", "messaging_postbacks", "message_deliveries", "message_reads", "message_echoes"];
const metaLink = (href, text) => h("a", { href, target: "_blank", rel: "noopener" }, text);
const longToken = () => [metaLink("https://business.facebook.com/settings/system-users", t("Create a system user, give it your Page and make a token that never expires, with pages_messaging, pages_manage_metadata and, for Instagram, instagram_manage_messages.")),
  " ", t("A token from the Graph API Explorer stops working after about an hour.")];

// One address and token serve every WhatsApp, Messenger and Instagram inbox,
// because Meta only takes one per app.
function webhookBox(fields) {
  const w = S.boot.meta_webhook;
  if (!w) return null;
  return h("div.field", h("label", t("Callback URL")), h("div.secret", h("code", w.url), copyBtn(w.url)),
    h("label", t("Verify token")), h("div.secret", h("code", w.verify_token), copyBtn(w.verify_token)),
    h("p.hint", t("Fields to subscribe to:"), " ", fields.map((f) => [h("code", f), " "])),
    h("p.hint", t("All your WhatsApp, Messenger and Instagram inboxes share this address.")),
    w.url.startsWith("https://") ? null : h("p.danger-text.small", t("Meta only calls https addresses. Set the public URL in Settings, General")));
}

// ---------- agents ----------
PAGES.agents = async (el) => {
  const [users, roles] = await Promise.all([api("/users"), api("/roles")]);
  const roleName = (id) => roles.find((r) => r.id === id)?.name || id;
  page(el, t("Agents"), t("People who answer conversations."),
    h("div.toolbar", h("button.btn.primary", { onclick: () => editAgent(null) }, icon("plus", 15), t("Add agent"))),
    h("table.table", h("thead", h("tr", h("th", t("Name")), h("th", t("Role")), h("th", t("Teams")), h("th", t("2FA")), h("th", t("Last active")), h("th"))),
      h("tbody", users.map((u) => h("tr", h("td", h("span.cell-person", avatar(u.name, u.avatar, 26), h("span", h("b", u.name), h("div.muted.small", u.email)))),
        h("td", roleName(u.role_id)), h("td", u.team_ids.map((id) => S.boot.teams.find((x) => x.id === id)?.name).filter(Boolean).join(", ") || "—"),
        h("td", u.totp_enabled ? h("span.chip.ok", t("On")) : h("span.muted", t("Off"))),
        h("td.muted", u.status === "disabled" ? t("Disabled") : u.last_seen_at ? ago(u.last_seen_at) : "—"),
        h("td.right", h("button.btn.sm", { onclick: () => editAgent(u) }, t("Edit"))))))));
  function editAgent(u) {
    const f = { name: h("input", { value: u?.name || "" }), email: h("input", { type: "email", value: u?.email || "" }), pw: h("input", { type: "password", autocomplete: "new-password" }),
      role: select(roles.map((r) => ({ value: r.id, label: r.name })), u?.role_id || "agent", () => {}), max: h("input", { type: "number", min: 0, value: u?.max_open || 0 }) };
    let status = u?.status || "active";
    const teams = new Set(u?.team_ids || []);
    m = modal(u ? t("Edit {n}", { n: u.name }) : t("Add agent"), [
      field(t("Name"), f.name), field(t("Email"), f.email),
      field(u ? t("Set a new password") : t("Password"), f.pw, u ? t("Leave empty to keep the current one.") : t("Share it with them securely, or leave empty if they sign in with SSO.")),
      field(t("Role"), f.role), field(t("Max open conversations"), f.max, t("Auto-assignment stops at this number. 0 means no limit.")),
      h("div.field", h("label", t("Teams")), h("div.check-list", S.boot.teams.length ? S.boot.teams.map((tm) => h("label.check", h("input", { type: "checkbox", checked: teams.has(tm.id), onchange: (e) => e.target.checked ? teams.add(tm.id) : teams.delete(tm.id) }), tm.name)) : h("p.muted", t("No teams yet.")))),
      u ? toggle(t("Active"), status === "active", (v) => (status = v ? "active" : "disabled"), t("Disabled agents can't sign in.")) : null,
      u?.totp_enabled ? h("button.btn.sm", { onclick: async () => { await api(`/users/${u.id}/disable-2fa`, { method: "POST" }); toast(t("Two-step verification reset")); } }, t("Reset two-step verification")) : null,
    ], { actions: [
      u && u.id !== S.me.id ? { label: t("Delete"), danger: true, onClick: async () => { if (await confirmDialog(t("Delete {n}?", { n: u.name }), t("Their conversations become unassigned."))) { await api("/users/" + u.id, { method: "DELETE" }); PAGES.agents(el); } else return false; } } : null,
      { label: t("Cancel") },
      { label: u ? t("Save") : t("Add agent"), primary: true, onClick: async () => {
        const body = { name: f.name.value, email: f.email.value, password: f.pw.value, role_id: f.role.value, max_open: +f.max.value, team_ids: [...teams], status };
        await api("/users" + (u ? "/" + u.id : ""), { method: u ? "PATCH" : "POST", body }); await reloadBoot(); PAGES.agents(el);
      } },
    ].filter(Boolean) });
  }
  let m;
};

// ---------- teams ----------
PAGES.teams = async (el) => {
  const teams = await api("/teams");
  const users = S.boot.users.filter((u) => !u.is_bot);
  page(el, t("Teams"), t("Group agents so conversations reach the right people."),
    h("div.toolbar", h("button.btn.primary", { onclick: () => edit(null) }, icon("plus", 15), t("New team"))),
    teams.length ? h("table.table", h("tbody", teams.map((tm) => h("tr", h("td", h("b", (tm.emoji ? tm.emoji + " " : "") + tm.name)), h("td.muted", t("{n} members", { n: tm.member_ids.length })),
      h("td", tm.auto_assign ? h("span.chip.ok", t("Auto-assign on")) : h("span.muted", t("Auto-assign off"))), h("td.right", h("button.btn.sm", { onclick: () => edit(tm) }, t("Edit"))))))) : empty(t("No teams yet"), t("Create teams like Sales, Support or Arabic desk.")));
  function edit(tm) {
    const name = h("input", { value: tm?.name || "" }), emoji = h("input", { value: tm?.emoji || "", maxlength: 4 });
    let auto = tm ? tm.auto_assign : true;
    const members = new Set(tm?.member_ids || []);
    modal(tm ? tm.name : t("New team"), [field(t("Name"), name), field(t("Emoji"), emoji), toggle(t("Auto-assign new conversations"), auto, (v) => (auto = v)),
      h("div.field", h("label", t("Members")), h("div.check-list", users.map((u) => h("label.check", h("input", { type: "checkbox", checked: members.has(u.id), onchange: (e) => e.target.checked ? members.add(u.id) : members.delete(u.id) }), avatar(u.name, u.avatar, 20), u.name))))],
      { actions: [tm ? { label: t("Delete"), danger: true, onClick: async () => { await api("/teams/" + tm.id, { method: "DELETE" }); await reloadBoot(); PAGES.teams(el); } } : null, { label: t("Cancel") },
        { label: t("Save"), primary: true, onClick: async () => { await api("/teams" + (tm ? "/" + tm.id : ""), { method: tm ? "PUT" : "POST", body: { name: name.value, emoji: emoji.value, auto_assign: auto, member_ids: [...members] } }); await reloadBoot(); PAGES.teams(el); } }].filter(Boolean) });
  }
};

// ---------- roles ----------
PAGES.roles = async (el) => {
  const roles = await api("/roles");
  page(el, t("Roles"), t("What each kind of agent is allowed to do."),
    h("div.toolbar", h("button.btn.primary", { onclick: () => edit(null) }, icon("plus", 15), t("New role"))),
    h("table.table", h("tbody", roles.map((r) => h("tr", h("td", h("b", r.name), h("div.muted.small", r.description)), h("td.muted", t("{n} agents", { n: r.users })),
      h("td", r.builtin ? h("span.chip.plain", t("Built in")) : null), h("td.right", r.id !== "admin" ? h("button.btn.sm", { onclick: () => edit(r) }, t("Edit")) : null))))));
  function edit(r) {
    const name = h("input", { value: r?.name || "" }), desc = h("input", { value: r?.description || "" });
    const perms = new Set(r?.permissions || []);
    const groups = {};
    for (const p of S.boot.permissions) (groups[p.Group] ||= []).push(p);
    modal(r ? r.name : t("New role"), [field(t("Name"), name), field(t("Description"), desc),
      Object.entries(groups).map(([g, ps]) => h("fieldset.perm-group", h("legend", t(g)), ps.map((p) => h("label.check", h("input", { type: "checkbox", checked: perms.has(p.Key), onchange: (e) => e.target.checked ? perms.add(p.Key) : perms.delete(p.Key) }), t(p.Label)))))],
      { wide: true, actions: [r && !r.builtin ? { label: t("Delete"), danger: true, onClick: async () => { await api("/roles/" + r.id, { method: "DELETE" }); PAGES.roles(el); } } : null, { label: t("Cancel") },
        { label: t("Save"), primary: true, onClick: async () => { await api("/roles" + (r ? "/" + r.id : ""), { method: r ? "PUT" : "POST", body: { name: name.value, description: desc.value, permissions: [...perms] } }); await reloadBoot(); PAGES.roles(el); } }].filter(Boolean) });
  }
};

// ---------- generic config list ----------
async function configPage(el, kind, title, desc, cols, form, emptyText) {
  const items = await api("/config/" + kind);
  const edit = (item) => {
    const data = JSON.parse(JSON.stringify(item?.data || {}));
    const name = h("input", { value: item?.name || "" });
    let enabled = item ? item.enabled : true;
    const body = form(data, item);
    modal(item ? item.name : t("New"), [field(t("Name"), name), body, toggle(t("Enabled"), enabled, (v) => (enabled = v))], { wide: true, actions: [
      item ? { label: t("Delete"), danger: true, onClick: async () => { if (await confirmDialog(t("Delete {n}?", { n: item.name }), "")) { await api(`/config/${kind}/${item.id}`, { method: "DELETE" }); await reloadBoot(); configPage(el, kind, title, desc, cols, form, emptyText); } else return false; } } : null,
      { label: t("Cancel") },
      { label: t("Save"), primary: true, onClick: async () => {
        body.collect?.(data);
        await api(`/config/${kind}` + (item ? "/" + item.id : ""), { method: item ? "PUT" : "POST", body: { name: name.value, data, enabled, position: item?.position || items.length } });
        await reloadBoot(); configPage(el, kind, title, desc, cols, form, emptyText);
      } },
    ].filter(Boolean) });
  };
  page(el, title, desc,
    h("div.toolbar", h("button.btn.primary", { onclick: () => edit(null) }, icon("plus", 15), t("Add"))),
    items.length ? h("table.table", h("tbody", items.map((it) => h("tr.clickable", { tabindex: 0, onclick: () => edit(it), onkeydown: (e) => e.key === "Enter" && edit(it) },
      h("td", h("b", it.name), it.enabled ? null : h("span.chip", t("Off"))), cols(it.data).map((c) => h("td.muted", c)), h("td.right", icon("chevron", 16)))))) : empty(t("Nothing here yet"), emptyText));
}

const ACTION_LABELS = { assign_agent: "Assign to agent", assign_team: "Move to team", set_priority: "Set priority", set_status: "Set status", add_tag: "Add tag", remove_tag: "Remove tag",
  add_note: "Add private note", send_reply: "Send reply to customer", set_attribute: "Set attribute (key=value)", snooze_hours: "Snooze (hours)", notify_agent: "Notify agent", ai_handoff: "Hand to AI assistant", ai_takeover: "Take back from AI" };
const FIELD_LABELS = { status: "Status", priority: "Priority", inbox_id: "Inbox", channel: "Channel", team_id: "Team", assignee_id: "Assignee", tags: "Tags", subject: "Subject",
  message: "Message text", language: "Language", "contact.email": "Contact email", "contact.name": "Contact name", "contact.phone": "Contact phone", business_hours: "Business hours" };
const OPS = { eq: "is", neq: "is not", contains: "contains", not_contains: "doesn't contain", contains_any: "contains any of", starts_with: "starts with", ends_with: "ends with", in: "is one of", not_in: "is none of", is_set: "is set", is_not_set: "is empty", gt: "greater than", lt: "less than", matches: "matches regex" };

function valueInputFor(type, value, onChange) {
  const agents = [{ value: "auto", label: t("Auto-assign") }, ...S.boot.users.filter((u) => !u.is_bot).map((u) => ({ value: u.id, label: u.name }))];
  const statuses = ["open", "pending", "resolved", ...(S.boot.statuses || []).map((s) => s.data.slug)];
  const map = {
    assign_agent: agents, assignee_id: agents.slice(1), notify_agent: [{ value: "assignee", label: t("The assignee") }, ...agents.slice(1)],
    assign_team: S.boot.teams.map((x) => ({ value: x.id, label: x.name })), team_id: S.boot.teams.map((x) => ({ value: x.id, label: x.name })),
    set_priority: PRIOS, priority: PRIOS, set_status: statuses, status: statuses,
    inbox_id: S.boot.inboxes.map((i) => ({ value: i.id, label: i.name })), channel: S.boot.channels, business_hours: ["open", "closed"],
  };
  if (["ai_handoff", "ai_takeover"].includes(type)) return h("span");
  if (map[type]) { const opts = map[type].map((o) => typeof o === "string" ? { value: o, label: t(o) } : o); if (!value) onChange(opts[0]?.value || ""); return select(opts, value || opts[0]?.value, onChange); }
  if (type === "send_reply" || type === "add_note") return h("textarea", { rows: 2, value: value || "", placeholder: t("Use {{contact.first_name}}, {{conversation.number}}…"), oninput: (e) => onChange(e.target.value) });
  return h("input", { value: value || "", oninput: (e) => onChange(e.target.value) });
}

function actionsEditor(list, allowed) {
  const box = h("div.rule-rows");
  const draw = () => mount(box, list.map((a, i) => h("div.rule-row",
    select(allowed.map((k) => ({ value: k, label: t(ACTION_LABELS[k] || k) })), a.type, (v) => { a.type = v; a.value = ""; draw(); }),
    valueInputFor(a.type, a.value, (v) => (a.value = v)),
    h("button.iconbtn", { "aria-label": t("Remove"), onclick: () => { list.splice(i, 1); draw(); } }, icon("x", 16)))),
    h("button.btn.sm.ghost", { onclick: () => { list.push({ type: allowed[0], value: "" }); draw(); } }, icon("plus", 14), t("Add action")));
  draw();
  return box;
}

PAGES.automations = (el) => configPage(el, "automation", t("Automations"), t("Rules that run when something happens: route, tag, prioritise, reply."),
  (d) => [t({ "conversation.created": "When a conversation starts", "message.incoming": "When a customer writes", "conversation.updated": "When a conversation changes" }[d.event] || d.event), t("{n} actions", { n: (d.actions || []).length })],
  (d) => {
    d.event ||= "conversation.created"; d.match ||= "all"; d.conditions ||= []; d.actions ||= [];
    const conds = h("div.rule-rows");
    const fields = Object.keys(FIELD_LABELS).concat((S.boot.attributes || []).map((a) => (a.data.applies_to === "conversation" ? "attributes." : "contact.attributes.") + a.data.key));
    const drawConds = () => mount(conds, d.conditions.map((c, i) => h("div.rule-row",
      select(fields.map((f) => ({ value: f, label: t(FIELD_LABELS[f] || f) })), c.field, (v) => { c.field = v; c.value = ""; drawConds(); }),
      select(Object.entries(OPS).map(([k, v]) => ({ value: k, label: t(v) })), c.op, (v) => { c.op = v; drawConds(); }),
      ["is_set", "is_not_set"].includes(c.op) ? h("span") : ["eq", "neq"].includes(c.op) ? valueInputFor(c.field, c.value, (v) => (c.value = v)) : h("input", { value: c.value || "", oninput: (e) => (c.value = e.target.value) }),
      h("button.iconbtn", { "aria-label": t("Remove"), onclick: () => { d.conditions.splice(i, 1); drawConds(); } }, icon("x", 16)))),
      h("button.btn.sm.ghost", { onclick: () => { d.conditions.push({ field: "message", op: "contains", value: "" }); drawConds(); } }, icon("plus", 14), t("Add condition")));
    drawConds();
    return h("div",
      field(t("When"), select([{ value: "conversation.created", label: t("A conversation starts") }, { value: "message.incoming", label: t("A customer sends a message") }, { value: "conversation.updated", label: t("A conversation changes") }], d.event, (v) => (d.event = v))),
      h("div.field", h("label", t("If")), select([{ value: "all", label: t("all conditions match") }, { value: "any", label: t("any condition matches") }], d.match, (v) => (d.match = v)), conds, h("p.hint", t("No conditions means it always runs."))),
      h("div.field", h("label", t("Then")), actionsEditor(d.actions, Object.keys(ACTION_LABELS))),
      toggle(t("Stop other rules after this one"), d.stop_processing, (v) => (d.stop_processing = v)));
  }, t("For example: when a message contains “refund”, tag it billing and move it to the Billing team."));

PAGES.assignment = async (el) => {
  const s = await api("/settings/assignment");
  page(el, t("Auto-assignment"), t("Hand new conversations to available agents automatically."),
    h("section.card",
      toggle(t("Assign new conversations automatically"), s.enabled, (v) => (s.enabled = v)),
      field(t("Strategy"), select([{ value: "least_busy", label: t("Fewest open conversations") }, { value: "round_robin", label: t("Round robin") }], s.strategy, (v) => (s.strategy = v))),
      toggle(t("Only agents who are online"), s.only_online, (v) => (s.only_online = v), t("Agents set themselves online or away from the avatar menu.")),
      toggle(t("Hand over waiting conversations when an agent goes away"), s.reassign_on_away, (v) => (s.reassign_on_away = v), t("Only conversations where the customer is waiting for an answer move, and only when someone else is available.")),
      toggle(t("Also assign conversations without a team"), s.assign_without_team, (v) => (s.assign_without_team = v)),
      h("p.hint", t("Each team can turn auto-assignment off, and each agent can have a cap on open conversations.")),
      saveBar(() => api("/settings/assignment", { method: "PUT", body: s }))));
};

PAGES.sla = (el) => configPage(el, "sla", t("SLA policies"), t("Response and resolution targets. The first matching policy applies."),
  (d) => [t("First reply {m} min", { m: d.first_response_mins || "—" }), t("Resolve {m} min", { m: d.resolution_mins || "—" })],
  (d) => {
    d.inbox_ids ||= []; d.priorities ||= []; d.channels ||= [];
    const multi = (arr, opts) => h("div.check-list.inline", opts.map((o) => h("label.check", h("input", { type: "checkbox", checked: arr.includes(o.value), onchange: (e) => { const i = arr.indexOf(o.value); e.target.checked ? i < 0 && arr.push(o.value) : i >= 0 && arr.splice(i, 1); } }), o.label)));
    const num = (k) => h("input", { type: "number", min: 0, value: d[k] || "", oninput: (e) => (d[k] = +e.target.value) });
    return h("div",
      h("div.row-2", field(t("First reply within (minutes)"), num("first_response_mins")), field(t("Resolve within (minutes)"), num("resolution_mins"))),
      field(t("Warn the assignee before (minutes)"), num("warn_before_mins")),
      field(t("Count time during"), select([{ value: "", label: t("All hours") }, ...(S.boot.hours || []).map((x) => ({ value: x.id, label: x.name }))], d.business_hours_id || "", (v) => (d.business_hours_id = v))),
      h("div.field", h("label", t("Applies to priorities")), multi(d.priorities, PRIOS.map((p) => ({ value: p, label: t(p) }))), h("p.hint", t("Leave empty for all."))),
      h("div.field", h("label", t("Applies to inboxes")), multi(d.inbox_ids, S.boot.inboxes.map((i) => ({ value: i.id, label: i.name })))),
      h("div.field", h("label", t("Applies to channels")), multi(d.channels, S.boot.channels.map((c) => ({ value: c, label: c })))));
  }, t("For example: urgent conversations get a first reply within 15 minutes."));

PAGES.hours = (el) => configPage(el, "business_hours", t("Business hours"), t("When your team is working. Used by SLAs, the widget's online status and automations."),
  (d) => [d.always_open ? t("Always open") : d.timezone || ""],
  (d) => {
    d.timezone ||= S.boot.general.timezone || "Asia/Dubai";
    d.days ||= { mon: [{ start: "09:00", end: "18:00" }], tue: [{ start: "09:00", end: "18:00" }], wed: [{ start: "09:00", end: "18:00" }], thu: [{ start: "09:00", end: "18:00" }], fri: [{ start: "09:00", end: "18:00" }] };
    d.holidays ||= [];
    const names = { mon: "Monday", tue: "Tuesday", wed: "Wednesday", thu: "Thursday", fri: "Friday", sat: "Saturday", sun: "Sunday" };
    const hol = h("textarea", { rows: 2, value: d.holidays.join("\n"), placeholder: "2026-12-02", dir: "ltr", oninput: (e) => (d.holidays = lines(e.target.value)) });
    return h("div", field(t("Timezone"), select(TZS, d.timezone, (v) => (d.timezone = v))),
      toggle(t("Always open"), d.always_open, (v) => (d.always_open = v)),
      h("div.hours", Object.entries(names).map(([k, label]) => {
        const sp = d.days[k]?.[0];
        const on = !!sp;
        const start = h("input", { type: "time", value: sp?.start || "09:00", oninput: (e) => (d.days[k] = [{ start: e.target.value, end: end.value }]) });
        const end = h("input", { type: "time", value: sp?.end || "18:00", oninput: (e) => (d.days[k] = [{ start: start.value, end: e.target.value }]) });
        return h("div.hours-row", h("label.check", h("input", { type: "checkbox", checked: on, onchange: (e) => { if (e.target.checked) d.days[k] = [{ start: start.value, end: end.value }]; else delete d.days[k]; } }), t(label)), start, h("span", "–"), end);
      })),
      field(t("Holidays"), hol, t("One date per line (YYYY-MM-DD).")));
  }, t("Add your working week, e.g. Monday to Friday, 9:00 to 18:00 Dubai time."));

PAGES.macros = (el) => configPage(el, "macro", t("Macros"), t("Saved replies that can also tag, assign or change status in one click. Type / in the composer."),
  (d) => [(d.content || "").slice(0, 60), t({ all: "Everyone", team: "One team", user: "Only me" }[d.visibility || "all"])],
  (d) => {
    d.actions ||= []; d.visibility ||= can("macros:write") ? "all" : "user";
    if (d.visibility === "user") d.user_id = S.me.id;
    return h("div",
      field(t("Reply text"), h("textarea", { rows: 5, value: d.content || "", dir: "auto", oninput: (e) => (d.content = e.target.value) }), t("Placeholders: {{contact.first_name}}, {{contact.name}}, {{agent.name}}, {{conversation.number}}")),
      h("div.field", h("label", t("Also do")), actionsEditor(d.actions, ["set_status", "set_priority", "add_tag", "remove_tag", "assign_agent", "assign_team", "snooze_hours", "set_attribute"])),
      can("macros:write") ? field(t("Who can use it"), select([{ value: "all", label: t("Everyone") }, { value: "team", label: t("One team") }, { value: "user", label: t("Only me") }], d.visibility, (v) => { d.visibility = v; d.user_id = v === "user" ? S.me.id : ""; })) : null,
      can("macros:write") ? field(t("Team"), select([{ value: "", label: "—" }, ...S.boot.teams.map((x) => ({ value: x.id, label: x.name }))], d.team_id || "", (v) => (d.team_id = v))) : null);
  }, t("For example: a “Shipping times” reply that also tags the conversation shipping."));

PAGES.statuses = (el) => configPage(el, "status", t("Custom statuses"), t("Extra statuses for your workflow, such as “Waiting on vendor”."),
  (d) => [d.slug, t({ open: "Counts as open", pending: "Counts as pending", resolved: "Counts as resolved" }[d.category])],
  (d) => { d.category ||= "pending"; return h("div",
    field(t("Key"), h("input", { value: d.slug || "", dir: "ltr", placeholder: "waiting-on-vendor", oninput: (e) => (d.slug = e.target.value.toLowerCase().replace(/[^a-z0-9-]/g, "-")) })),
    field(t("Behaves like"), select([{ value: "open", label: t("Open") }, { value: "pending", label: t("Pending") }, { value: "resolved", label: t("Resolved") }], d.category, (v) => (d.category = v)))); },
  t("Statuses decide which list a conversation appears in and when ratings are sent."));

PAGES.attributes = (el) => configPage(el, "attribute", t("Custom attributes"), t("Extra fields on contacts or conversations, like plan, order number or school."),
  (d) => [d.key, d.type, t(d.applies_to === "conversation" ? "Conversation" : "Contact")],
  (d) => { d.type ||= "text"; d.applies_to ||= "contact"; return h("div",
    field(t("Key"), h("input", { value: d.key || "", dir: "ltr", placeholder: "plan", oninput: (e) => (d.key = e.target.value.replace(/[\s.]/g, "_")) }), t("Used in automations and the API.")),
    h("div.row-2", field(t("Type"), select(["text", "number", "date", "boolean", "select", "link"].map((x) => ({ value: x, label: t(x) })), d.type, (v) => (d.type = v))),
      field(t("On"), select([{ value: "contact", label: t("Contacts") }, { value: "conversation", label: t("Conversations") }], d.applies_to, (v) => (d.applies_to = v)))),
    field(t("Options (for select)"), h("input", { value: (d.options || []).join(", "), oninput: (e) => (d.options = lines(e.target.value)) }))); },
  t("Attributes show in the conversation sidebar and can be set by automations."));

PAGES.tags = async (el) => {
  const tags = await api("/tags");
  page(el, t("Tags"), t("Labels for grouping and reporting on conversations."),
    h("div.toolbar", h("button.btn.primary", { onclick: () => edit(null) }, icon("plus", 15), t("New tag"))),
    tags.length ? h("table.table", h("tbody", tags.map((x) => h("tr", h("td", h("span.chip.tag", { style: { borderColor: x.color } }, x.name)), h("td.muted", t("{n} conversations", { n: x.count })),
      h("td.right", h("button.btn.sm", { onclick: () => edit(x) }, t("Edit")), " ", h("button.btn.sm.danger.ghost", { onclick: async () => { if (await confirmDialog(t("Delete tag {t}?", { t: x.name }), t("It's removed from every conversation."))) { await api("/tags/" + encodeURIComponent(x.name), { method: "DELETE" }); await reloadBoot(); PAGES.tags(el); } } }, t("Delete"))))))) : empty(t("No tags yet"), t("Tags are created as you add them to conversations.")));
  function edit(x) {
    const name = h("input", { value: x?.name || "" }), color = h("input", { type: "color", value: x?.color || "#64748b" });
    modal(x ? t("Edit tag") : t("New tag"), [field(t("Name"), name), field(t("Colour"), color)], { actions: [{ label: t("Cancel") }, { label: t("Save"), primary: true, onClick: async () => {
      await api("/tags", { method: "POST", body: { name: name.value, color: color.value, rename: x?.name } }); await reloadBoot(); PAGES.tags(el); } }] });
  }
};

// ---------- AI ----------
PAGES.ai = async (el) => {
  const s = await api("/settings/ai");
  const presets = {
    openai: { label: "OpenAI", base: "https://api.openai.com/v1", model: "gpt-4.1-mini" },
    anthropic: { label: "Anthropic (Claude)", base: "https://api.anthropic.com/v1", model: "claude-sonnet-5-5" },
    ollama: { label: t("Local model (Ollama)"), base: "http://localhost:11434/v1", model: "llama3.1" },
    custom: { label: t("Other OpenAI-compatible API"), base: "", model: "" },
  };
  let preset = s.provider === "anthropic" ? "anthropic" : s.base_url?.includes("11434") ? "ollama" : s.base_url && !s.base_url.includes("openai.com") ? "custom" : "openai";
  const base = h("input", { value: s.base_url || "", dir: "ltr", oninput: (e) => (s.base_url = e.target.value) });
  const key = h("input", { type: "password", value: s.api_key || "", autocomplete: "off", oninput: (e) => (s.api_key = e.target.value) });
  const model = h("input", { value: s.model || "", dir: "ltr", oninput: (e) => (s.model = e.target.value) });
  const fast = h("input", { value: s.fast_model || "", dir: "ltr", placeholder: t("Same as main model"), oninput: (e) => (s.fast_model = e.target.value) });
  const result = h("span.test-result");
  page(el, t("AI and translation"), t("Bring any model. Keys are encrypted at rest. Nothing is sent to an AI provider until you turn this on."),
    h("section.card", h("h3", t("Model provider")),
      toggle(t("Turn on AI features"), s.enabled, (v) => (s.enabled = v)),
      field(t("Provider"), select(Object.entries(presets).map(([k, v]) => ({ value: k, label: v.label })), preset, (v) => {
        preset = v; const p = presets[v]; s.provider = v === "anthropic" ? "anthropic" : "openai";
        if (p.base) { base.value = s.base_url = p.base; } if (p.model && !model.value) { model.value = s.model = p.model; }
      })),
      field(t("API base URL"), base, t("Ollama, LM Studio, vLLM, Groq, OpenRouter and Azure work through the OpenAI-compatible option.")),
      field(t("API key"), key, t("Not needed for a local Ollama model.")),
      h("div.row-2", field(t("Model"), model), field(t("Fast model for translation and summaries"), fast)),
      h("details.adv", h("summary", t("Model options")),
        field(t("Longest answer (tokens)"), h("input", { type: "number", min: 256, max: 64000, value: s.max_tokens || 4096, oninput: (e) => (s.max_tokens = +e.target.value) }), t("Reasoning models also use this budget for thinking. If answers come back cut off or empty, raise it.")),
        h("div.row-2", field(t("Reasoning model"), select([{ value: "", label: t("Decide by the model's name") }, { value: "on", label: t("Yes") }, { value: "off", label: t("No") }], s.reasoning || "", (v) => (s.reasoning = v))),
          field(t("Reasoning effort"), select([{ value: "", label: t("Provider's default") }, ...["minimal", "low", "medium", "high"].map((x) => ({ value: x, label: t(x) }))], s.reasoning_effort || "", (v) => (s.reasoning_effort = v))))),
      h("div.save-bar", h("button.btn", { onclick: async () => { result.textContent = t("Testing…"); try { await api("/settings/ai", { method: "PUT", body: s }); const r = await api("/ai/test", { method: "POST" }); result.textContent = t("Connected. The model replied: {r}", { r: r.reply }); result.className = "test-result ok"; } catch (e) { result.textContent = e.message; result.className = "test-result err"; } } }, t("Save and test")), result)),
    h("section.card", h("h3", t("AI assistant")), h("p.muted", t("Answers customers first on inboxes where you turn it on, using your help center, actions and MCP tools. Hands off to a person when unsure.")),
      toggle(t("Assistant enabled"), s.assistant_enabled, (v) => (s.assistant_enabled = v)),
      field(t("Name customers see"), h("input", { value: s.assistant_name || "", oninput: (e) => (s.assistant_name = e.target.value) })),
      field(t("Instructions"), h("textarea", { rows: 5, value: s.instructions || "", oninput: (e) => (s.instructions = e.target.value), placeholder: t("e.g. We're Old Port, a Dubai studio for apps, games and marketing. Keep replies friendly and direct. Never quote prices; offer a free consultation call instead.") })),
      field(t("Handoff message"), h("input", { value: s.handoff_message || "", oninput: (e) => (s.handoff_message = e.target.value) })),
      field(t("Most AI replies per conversation"), h("input", { type: "number", min: 1, value: s.max_turns || 8, oninput: (e) => (s.max_turns = +e.target.value) }))),
    h("section.card", h("h3", t("Live translation")), h("p.muted", t("Customers write in their language, agents read and reply in theirs. Arabic ↔ English and 100+ languages.")),
      toggle(t("Translate customer messages automatically"), s.auto_translate, (v) => (s.auto_translate = v)),
      field(t("Translate into"), select(LANGS.map(([v, l]) => ({ value: v, label: l })), s.agent_language || "en", (v) => (s.agent_language = v)))),
    h("section.card", h("h3", t("Copilot for agents")), toggle(t("Drafts, summaries and rewrites in the composer"), s.copilot_enabled, (v) => (s.copilot_enabled = v))),
    saveBar(async () => { await api("/settings/ai", { method: "PUT", body: s }); await reloadBoot(); }));
};

PAGES["ai-actions"] = (el) => configPage(el, "ai_action", t("AI actions"), t("Let the AI do things, not just answer: look up an order, check class availability, book a demo. Each action is an HTTPS endpoint you control."),
  (d) => [(d.method || "POST") + " " + (d.url || "").replace(/^https?:\/\//, "").slice(0, 40), d.agent_only ? t("Copilot only") : t("Assistant and copilot")],
  (d, item) => {
    d.method ||= "POST";
    if (!item) d.agent_only = true;
    const params = h("textarea.code", { rows: 7, dir: "ltr", value: d.parameters ? JSON.stringify(d.parameters, null, 2) : '{\n  "type": "object",\n  "properties": {\n    "order_id": { "type": "string", "description": "The order number" }\n  },\n  "required": ["order_id"]\n}' });
    const headers = h("textarea.code", { rows: 2, dir: "ltr", value: kvFormat(d.headers), placeholder: "Authorization: Bearer …" });
    const body = h("div",
      field(t("What it does"), h("textarea", { rows: 2, value: d.description || "", oninput: (e) => (d.description = e.target.value), placeholder: t("Look up an order's status and delivery date by order number.") }), t("The AI reads this to decide when to use the action.")),
      h("div.row-2", field(t("Method"), select(["GET", "POST", "PUT", "PATCH"], d.method, (v) => (d.method = v))), field(t("URL"), h("input", { value: d.url || "", dir: "ltr", placeholder: "https://api.example.com/orders/{{order_id}}", oninput: (e) => (d.url = e.target.value) }))),
      field(t("Headers"), headers, t("One per line. Stored encrypted.")),
      field(t("Parameters (JSON Schema)"), params),
      toggle(t("Copilot only"), d.agent_only, (v) => (d.agent_only = v), t("Agents can use it from the composer, but the customer-facing assistant can't.")),
      toggle(t("Only looks things up"), d.read_only, (v) => (d.read_only = v), t("The copilot may then use it while drafting. Anything that changes something waits until an agent approves it. GET requests always count as look-ups.")),
      toggle(t("Leave out the customer's details"), d.omit_contact, (v) => (d.omit_contact = v), t("Otherwise the request also carries the customer's name, email and phone.")));
    body.collect = (dd) => { dd.headers = kvParse(headers.value); try { dd.parameters = JSON.parse(params.value || "{}"); } catch { throw new Error(t("Parameters must be valid JSON")); } };
    return body;
  }, t("Each call is logged as an activity line in the conversation, so you can audit what the AI did."));

PAGES.mcp = (el) => configPage(el, "mcp_server", t("MCP servers"), t("Connect Model Context Protocol servers (Streamable HTTP). Agents use their tools through the copilot."),
  (d) => [(d.url || "").replace(/^https?:\/\//, "").slice(0, 50), d.allow?.length ? t("{n} tools allowed", { n: d.allow.length }) : t("All tools"), d.customers ? t("Assistant and copilot") : t("Copilot only")],
  (d) => {
    const headers = h("textarea.code", { rows: 2, dir: "ltr", value: kvFormat(d.headers), placeholder: "Authorization: Bearer …" });
    const body = h("div",
      field(t("Server URL"), h("input", { value: d.url || "", dir: "ltr", placeholder: "https://mcp.example.com/mcp", oninput: (e) => (d.url = e.target.value) })),
      field(t("Headers"), headers, t("Stored encrypted.")),
      field(t("Only allow these tools"), h("input", { value: (d.allow || []).join(", "), dir: "ltr", oninput: (e) => (d.allow = lines(e.target.value)) }), t("Comma separated. Empty allows every tool the server offers.")),
      toggle(t("The assistant may use these tools with customers"), d.customers, (v) => (d.customers = v), t("Name each tool above first. Whatever they can read or change, a customer can ask the assistant for.")));
    body.collect = (dd) => { dd.headers = kvParse(headers.value); };
    return body;
  }, t("For example, a CRM, booking system or internal database exposed over MCP."));

// ---------- integrations ----------
PAGES.webhooks = (el) => configPage(el, "webhook", t("Webhooks"), t("Send events to your systems as they happen. Each request is signed with X-Hollr-Signature (HMAC-SHA256)."),
  (d) => [(d.url || "").replace(/^https?:\/\//, "").slice(0, 50), (d.events || []).length ? d.events.join(", ") : t("All events")],
  (d) => {
    d.events ||= []; d.secret ||= rand(20);
    const secretBox = h("div.secret");
    const drawSecret = () => mount(secretBox, h("code", d.secret === MASK ? t("Stored. Make a new one if you lost it.") : d.secret), d.secret === MASK ? null : copyBtn(d.secret),
      h("button.btn.sm", { onclick: () => { d.secret = rand(20); drawSecret(); } }, t("New secret")));
    drawSecret();
    return h("div", field(t("URL"), h("input", { value: d.url || "", dir: "ltr", placeholder: "https://…", oninput: (e) => (d.url = e.target.value) })),
      h("div.field", h("label", t("Events")), h("div.check-list", S.boot.webhook_events.map((ev) => h("label.check", h("input", { type: "checkbox", checked: d.events.includes(ev), onchange: (e) => { const i = d.events.indexOf(ev); e.target.checked ? i < 0 && d.events.push(ev) : i >= 0 && d.events.splice(i, 1); } }), h("code", ev)))), h("p.hint", t("None selected means every event."))),
      toggle(t("Include private notes"), d.include_notes, (v) => (d.include_notes = v), t("Notes your team writes for each other stay out unless you turn this on.")),
      h("div.field", h("label", t("Signing secret")), secretBox, h("p.hint", t("Copy it now. It isn't shown again after you save."))));
  }, t("Failed deliveries are retried with backoff for about 30 minutes."));

PAGES["api-keys"] = async (el) => {
  const keys = await api("/api-keys");
  page(el, t("API keys"), t("Every key in the workspace. Agents create their own in Profile and security."),
    keys.length ? h("table.table", h("thead", h("tr", h("th", t("Name")), h("th", t("Owner")), h("th", t("Key")), h("th", t("Access")), h("th", t("Last used")), h("th"))),
      h("tbody", keys.map((k) => h("tr", h("td", h("b", k.name)), h("td", k.user_name), h("td", h("code", k.prefix + "…")), keyLimits(k), h("td.muted", k.last_used_at ? ago(k.last_used_at) : t("Never")),
        h("td.right", h("button.btn.sm.danger.ghost", { onclick: async () => { if (await confirmDialog(t("Revoke this key?"), t("Anything using it stops working immediately."), { label: t("Revoke") })) { await api("/api-keys/" + k.id, { method: "DELETE" }); PAGES["api-keys"](el); } } }, t("Revoke"))))))) : empty(t("No API keys"), t("Keys are created per agent and act with that agent's permissions.")));
};

PAGES.sso = async (el) => {
  const s = await api("/settings/sso");
  const box = h("div");
  const draw = () => mount(box, s.providers.map((p, i) => h("section.card",
    h("div.card-head", h("h3", p.name || t("Provider")), h("button.btn.sm.danger.ghost", { onclick: () => { s.providers.splice(i, 1); draw(); } }, t("Remove"))),
    h("div.row-2", field(t("Button label"), h("input", { value: p.name || "", oninput: (e) => (p.name = e.target.value) })), field(t("Issuer URL"), h("input", { value: p.issuer || "", dir: "ltr", oninput: (e) => (p.issuer = e.target.value) }))),
    h("div.row-2", field(t("Client ID"), h("input", { value: p.client_id || "", dir: "ltr", oninput: (e) => (p.client_id = e.target.value) })), field(t("Client secret"), h("input", { type: "password", value: p.client_secret || "", oninput: (e) => (p.client_secret = e.target.value) }))),
    field(t("Allowed email domains"), h("input", { value: (p.allowed_domains || []).join(", "), placeholder: "oldport.ae", dir: "ltr", oninput: (e) => (p.allowed_domains = lines(e.target.value)) })),
    toggle(t("Create agents on first sign-in"), p.auto_create, (v) => (p.auto_create = v)),
    toggle(t("Trust email addresses this provider hasn't verified"), p.trust_email, (v) => (p.trust_email = v)),
    h("p.hint", t("Leave this off unless the provider is your own single-tenant directory, such as your company's Microsoft Entra ID tenant. Otherwise anyone who can set an email address there could sign in as that agent.")),
    p.auto_create ? field(t("Role for new agents"), select(S.boot.roles.map((r) => ({ value: r.id, label: r.name })), p.default_role || "agent", (v) => (p.default_role = v))) : null,
    toggle(t("Enabled"), p.enabled, (v) => (p.enabled = v)),
    p.id ? h("p.hint", t("Redirect URI:"), " ", h("code", s.callback_base + p.id + "/callback")) : h("p.hint", t("Save to get the redirect URI.")))));
  draw();
  page(el, t("Single sign-on"), t("Google Workspace, Microsoft Entra ID, Okta, Keycloak or any OpenID Connect provider."),
    h("div.toolbar",
      h("button.btn", { onclick: () => { s.providers.push({ name: "Google", issuer: "https://accounts.google.com", enabled: true, allowed_domains: [], default_role: "agent" }); draw(); } }, icon("plus", 14), "Google"),
      h("button.btn", { onclick: () => { s.providers.push({ name: "Microsoft", issuer: "https://login.microsoftonline.com/YOUR_TENANT_ID/v2.0", enabled: true, allowed_domains: [], default_role: "agent" }); draw(); } }, icon("plus", 14), "Microsoft"),
      h("button.btn", { onclick: () => { s.providers.push({ name: "SSO", issuer: "", enabled: true, allowed_domains: [], default_role: "agent" }); draw(); } }, icon("plus", 14), t("Other OIDC"))),
    box,
    h("section.card", toggle(t("Turn off password sign-in"), s.disable_password, (v) => (s.disable_password = v), t("Everyone must use SSO. Keep at least one provider working first."))),
    saveBar(async () => { const r = await api("/settings/sso", { method: "PUT", body: { providers: s.providers, disable_password: s.disable_password } }); Object.assign(s, r); draw(); }));
};

PAGES.email = async (el) => {
  const s = await api("/settings/smtp");
  const inp = (k, a = {}) => h("input", { value: s[k] ?? "", ...a, oninput: (e) => (s[k] = a.type === "number" ? +e.target.value : e.target.value) });
  page(el, t("Email delivery"), t("The account Hollr uses for portal sign-in links and notifications. If empty, the first email inbox is used."),
    h("section.card", h("div.row-2", field(t("From address"), inp("from", { type: "email", dir: "ltr" })), field(t("From name"), inp("from_name"))),
      h("div.row-2", field(t("SMTP host"), inp("host", { dir: "ltr" })), field(t("Port"), inp("port", { type: "number" }))),
      h("div.row-2", field(t("Username"), inp("user", { dir: "ltr" })), field(t("Password"), inp("password", { type: "password" }))),
      field(t("Security"), select([{ value: "starttls", label: "STARTTLS" }, { value: "tls", label: "TLS" }, { value: "none", label: t("None") }], s.security || "starttls", (v) => (s.security = v))),
      saveBar(() => api("/settings/smtp", { method: "PUT", body: s }))));
};

PAGES.portal = async (el) => {
  const s = await api("/settings/portal");
  page(el, t("Customer portal"), t("Customers sign in with a one-time email link to see every conversation they've had with you, on any channel."),
    h("section.card", toggle(t("Portal enabled"), s.enabled, (v) => (s.enabled = v)),
      field(t("New requests from the portal go to"), select([{ value: "", label: t("First email inbox") }, ...S.boot.inboxes.map((i) => ({ value: i.id, label: i.name }))], s.inbox_id || "", (v) => (s.inbox_id = v))),
      h("p", h("a", { href: "/portal", target: "_blank", rel: "noopener" }, S.boot.public_url + "/portal")),
      saveBar(() => api("/settings/portal", { method: "PUT", body: s }))));
};

// ---------- audit ----------
PAGES.audit = async (el) => {
  let before = 0, filter = "";
  const rows = [];
  const body = h("tbody");
  const more = h("button.btn", { onclick: () => load(false) }, t("Load older"));
  const filterIn = select([{ value: "", label: t("Everything") }, { value: "auth.", label: t("Sign-ins") }, { value: "user.", label: t("Agents") }, { value: "inbox.", label: t("Inboxes") },
    { value: "settings.", label: t("Settings") }, { value: "conversation.", label: t("Conversations") }, { value: "contact.", label: t("Contacts") }, { value: "api_key.", label: t("API keys") }], "", (v) => { filter = v; load(true); });
  async function load(reset) {
    if (reset) { before = 0; rows.length = 0; }
    const list = await api(`/audit?limit=100&action=${encodeURIComponent(filter)}${before ? "&before=" + before : ""}`);
    rows.push(...list);
    if (list.length) before = list[list.length - 1].created_at;
    more.hidden = list.length < 100;
    mount(body, rows.map((e) => h("tr", h("td.muted.nowrap", fmtDateTime(e.created_at)), h("td", h("b", e.actor_name || e.actor_type)), h("td", h("code", e.action)),
      h("td.muted", Object.entries(e.meta || {}).map(([k, v]) => `${k}: ${typeof v === "object" ? JSON.stringify(v) : v}`).join(", ")), h("td.muted", { dir: "ltr" }, e.ip))));
  }
  page(el, t("Activity log"), t("Who changed what, and when. Sign-ins, settings, data changes and API keys."),
    h("div.toolbar", filterIn), h("table.table.small", h("thead", h("tr", h("th", t("When")), h("th", t("Who")), h("th", t("Action")), h("th", t("Details")), h("th", "IP"))), body), more);
  load(true);
};
