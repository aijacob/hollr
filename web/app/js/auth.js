// First-run setup, sign in, and the two-factor step.
import { h, mount, t, field, serverText } from "./ui.js";

async function post(path, body) {
  const res = await fetch("/api" + path, { method: "POST", headers: { "Content-Type": "application/json", "X-Hollr": "1" }, body: JSON.stringify(body), credentials: "same-origin" });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(serverText(data) || t("Something went wrong"));
  return data;
}

function frame(app, info, ...form) {
  mount(app, h("div.auth",
    h("section.auth-side",
      h("div.auth-mark", h("img", { src: "/assets/favicon.svg", alt: "", width: 44, height: 44 }), h("span", "hollr")),
      h("p.auth-line", t("Every customer, every channel, one calm inbox.")),
      h("ul.auth-channels", ["Live chat", "Email", "WhatsApp", "Instagram", "Messenger", "Telegram"].map((c) => h("li", t(c)))),
      h("p.auth-foot", info.workspace && info.workspace !== "Hollr" ? info.workspace : "", info.version ? h("span", " v" + info.version) : null)),
    h("section.auth-main", ...form)));
}

export async function renderAuth(app) {
  const info = await fetch("/api/setup").then((r) => r.json()).catch(() => ({}));
  const params = new URLSearchParams(location.search);
  if (info.needs_setup) return setup(app, info);
  if (params.get("totp")) return totp(app, info);
  return login(app, info);
}

function errorBox() { return h("p.form-error", { role: "alert" }); }

function setup(app, info) {
  // The address in Hollr's log carries the setup code after the #, where it
  // never reaches a server log. Take it out of the address bar at once.
  const fromLink = new URLSearchParams(location.hash.slice(1)).get("setup") || "";
  if (fromLink) history.replaceState(null, "", location.pathname + location.search);
  const token = h("input", { autocomplete: "off", spellcheck: "false", dir: "ltr", required: true, value: fromLink });
  const ws = h("input", { autocomplete: "organization", placeholder: "Old Port Support", required: true });
  const name = h("input", { autocomplete: "name", required: true });
  const email = h("input", { type: "email", autocomplete: "email", required: true });
  const pass = h("input", { type: "password", autocomplete: "new-password", minlength: 10, required: true });
  const err = errorBox();
  frame(app, info, h("form.auth-form", { onsubmit: async (e) => {
    e.preventDefault(); err.textContent = "";
    const btn = e.target.querySelector("button"); btn.disabled = true;
    try { await post("/setup", { token: token.value.trim(), workspace: ws.value, name: name.value, email: email.value, password: pass.value }); location.href = "/settings/inboxes?welcome=1"; }
    catch (x) { err.textContent = x.message; btn.disabled = false; }
  } },
    h("h1", t("Set up your workspace")),
    h("p.muted", t("You'll be the admin. You can invite your team right after.")),
    fromLink ? null : field(t("Setup code"), token, t("Hollr prints it in its log when it starts, or you set it yourself as HOLLR_SETUP_TOKEN.")),
    field(t("Workspace name"), ws), field(t("Your name"), name), field(t("Work email"), email),
    field(t("Password"), pass, t("At least 10 characters.")),
    h("button.btn.primary.block", t("Create workspace")), err));
  (fromLink ? ws : token).focus();
}

async function login(app, info) {
  const providers = await fetch("/api/auth/providers").then((r) => r.json()).catch(() => ({ providers: [] }));
  const email = h("input", { type: "email", autocomplete: "username", required: true });
  const pass = h("input", { type: "password", autocomplete: "current-password", required: true });
  const err = errorBox();
  if (providers.sso_error) err.textContent = t(providers.sso_error);
  if (new URLSearchParams(location.search).has("sso_error")) history.replaceState(null, "", "/");
  const sso = (providers.providers || []).map((p) => h("a.btn.block.sso", { href: p.url }, t("Continue with {name}", { name: p.name })));
  frame(app, info, h("form.auth-form", { onsubmit: async (e) => {
    e.preventDefault(); err.textContent = "";
    const btn = e.target.querySelector("button.primary"); btn.disabled = true;
    try {
      const r = await post("/auth/login", { email: email.value, password: pass.value });
      if (r.needs_totp) return totp(app, info);
      location.href = location.pathname === "/" ? "/inbox/mine" : location.pathname;
    } catch (x) { err.textContent = x.message; btn.disabled = false; }
  } },
    h("h1", t("Sign in to {name}", { name: info.workspace || "Hollr" })),
    sso.length ? h("div.sso-list", sso) : null,
    sso.length && !providers.password_disabled ? h("div.or", h("span", t("or"))) : null,
    providers.password_disabled ? null : [field(t("Email"), email), field(t("Password"), pass), h("button.btn.primary.block", t("Sign in"))],
    err));
  if (!providers.password_disabled) email.focus();
}

function totp(app, info) {
  const code = h("input.code-input", { inputmode: "numeric", autocomplete: "one-time-code", maxlength: 7, pattern: "[0-9 ]*", required: true });
  const err = errorBox();
  frame(app, info, h("form.auth-form", { onsubmit: async (e) => {
    e.preventDefault(); err.textContent = "";
    try { await post("/auth/totp", { code: code.value }); location.href = "/inbox/mine"; }
    catch (x) { err.textContent = x.message; }
  } },
    h("h1", t("Two-step verification")),
    h("p.muted", t("Enter the 6-digit code from your authenticator app.")),
    field(t("Code"), code), h("button.btn.primary.block", t("Verify")), err,
    h("p", h("a", { href: "/" }, t("Use a different account")))));
  code.focus();
}
