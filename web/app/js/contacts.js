// Contacts: searchable list, profile, duplicates and merging.
import { h, mount, icon, t, toast, avatar, ago, fmtDate, channelIcon, identityChannel, identityName, modal, confirmDialog, debounce, field, empty } from "./ui.js";
import { S, api, go, can } from "./main.js";

export default async function contacts(root, params) {
  if (params.id) return profile(root, params.id);
  let q = "", offset = 0;
  const body = h("div.table-wrap");
  const search = h("input.search-input", { type: "search", placeholder: t("Search by name, email or phone"), "aria-label": t("Search contacts"),
    oninput: debounce((e) => { q = e.target.value; offset = 0; load(); }, 300) });
  mount(root, h("div.page",
    h("header.page-head", h("h1", t("Contacts")), h("label.search-box.wide", icon("search", 16), search),
      can("contacts:write") ? h("button.btn.primary", { onclick: create }, icon("plus", 15), t("New contact")) : null),
    body));
  async function load() {
    const r = await api(`/contacts?limit=50&offset=${offset}&q=${encodeURIComponent(q)}`);
    if (!r.items.length) { mount(body, empty(q ? t("No contacts match") : t("No contacts yet"), q ? null : t("Contacts are created automatically when someone writes in on any channel."))); return; }
    mount(body, h("table.table",
      h("thead", h("tr", h("th", t("Name")), h("th", t("Email")), h("th", t("Phone")), h("th", t("Language")), h("th", t("Last updated")))),
      h("tbody", r.items.map((c) => h("tr.clickable", { tabindex: 0, onclick: () => go("/contacts/" + c.id), onkeydown: (e) => e.key === "Enter" && go("/contacts/" + c.id) },
        h("td", h("span.cell-person", avatar(c.name || c.email || "?", c.avatar, 26), h("b", c.name || "—"), c.blocked ? h("span.chip.danger", t("Blocked")) : null)),
        h("td", c.email || "—"), h("td", { dir: "ltr" }, c.phone || "—"), h("td", c.language || "—"), h("td.muted", ago(c.updated_at)))))),
      h("div.pager", h("span.muted", t("{a}–{b} of {n}", { a: offset + 1, b: offset + r.items.length, n: r.total })),
        offset > 0 ? h("button.btn.sm", { onclick: () => { offset -= 50; load(); } }, t("Previous")) : null,
        offset + 50 < r.total ? h("button.btn.sm", { onclick: () => { offset += 50; load(); } }, t("Next")) : null));
  }
  function create() {
    const name = h("input"), email = h("input", { type: "email" }), phone = h("input", { type: "tel", dir: "ltr" });
    modal(t("New contact"), [field(t("Name"), name), field(t("Email"), email), field(t("Phone"), phone, t("Include the country code, e.g. +971…"))], {
      actions: [{ label: t("Cancel") }, { label: t("Create contact"), primary: true, onClick: async () => {
        const c = await api("/contacts", { method: "POST", body: { name: name.value, email: email.value, phone: phone.value } }); go("/contacts/" + c.id);
      } }] });
  }
  load();
}

const statusName = (s) => (S.boot.statuses.find((x) => x.data?.slug === s)?.name) || t({ open: "Open", pending: "Pending", snoozed: "Snoozed", resolved: "Resolved", closed: "Closed" }[s] || s);

async function profile(root, id) {
  let c, convs, dups;
  try { [c, convs, dups] = await Promise.all([api("/contacts/" + id), api(`/contacts/${id}/conversations`), api(`/contacts/${id}/duplicates`)]); }
  catch (e) { mount(root, h("div.page", h("p", e.message))); return; }
  const editable = can("contacts:write");
  const draw = () => {
    const save = async (patch) => { try { c = await api("/contacts/" + id, { method: "PATCH", body: patch }); toast(t("Saved")); draw(); } catch (e) { toast(e.message, "error"); } };
    const fieldIn = (label, key, type = "text") => field(label, h("input", { type, value: c[key] || "", disabled: !editable, dir: key === "phone" ? "ltr" : "auto", onchange: (e) => save({ [key]: e.target.value }) }));
    const attrDefs = (S.boot.attributes || []).filter((a) => a.enabled && a.data.applies_to !== "conversation");
    mount(root, h("div.page.narrow",
      h("p.crumbs", h("a", { href: "/contacts", "data-link": true }, t("Contacts"))),
      h("header.profile-head", avatar(c.name || c.email || "?", c.avatar, 56),
        h("div", h("h1", c.name || c.email || c.phone || t("Visitor")), h("p.muted", t("Customer since {d}", { d: fmtDate(c.created_at) }) + (c.open_conversations ? " · " + t("{n} open", { n: c.open_conversations }) : ""))),
        h("div.grow"),
        editable ? h("button.btn", { onclick: () => save({ blocked: !c.blocked }) }, c.blocked ? t("Unblock") : t("Block")) : null,
        can("contacts:delete") ? h("button.btn.danger", { onclick: async () => {
          if (await confirmDialog(t("Delete this contact?"), t("Their conversations are deleted too. This can't be undone."))) { await api("/contacts/" + id, { method: "DELETE" }); toast(t("Contact deleted")); go("/contacts"); }
        } }, t("Delete")) : null),
      dups.length && can("contacts:merge") ? h("div.callout", icon("merge", 18), h("div", h("b", t("Possible duplicates")), h("p", t("These contacts share an email, phone or name. Merging moves their conversations here."))),
        h("div.dup-list", dups.map((d) => h("div.dup", avatar(d.name || d.email || "?", d.avatar, 24), h("span", d.name || "—", h("small", d.email || d.phone)),
          h("button.btn.sm", { onclick: async () => {
            if (!(await confirmDialog(t("Merge {name} into this contact?", { name: d.name || d.email }), t("Their conversations, channels and missing details move here. The duplicate is removed."), { danger: false, label: t("Merge") }))) return;
            c = await api(`/contacts/${id}/merge`, { method: "POST", body: { source_id: d.id } });
            dups = dups.filter((x) => x.id !== d.id); convs = await api(`/contacts/${id}/conversations`); toast(t("Contacts merged")); draw();
          } }, t("Merge")))))) : null,
      h("div.grid-2",
        h("section.card", h("h2", t("Details")),
          fieldIn(t("Name"), "name"), fieldIn(t("Email"), "email", "email"), fieldIn(t("Phone"), "phone", "tel"), fieldIn(t("Language"), "language"),
          attrDefs.map((a) => field(a.name, h("input", { value: c.attributes?.[a.data.key] ?? "", disabled: !editable, onchange: (e) => save({ attributes: { [a.data.key]: e.target.value || null } }) }))),
          field(t("Notes"), h("textarea", { rows: 4, disabled: !editable, value: c.notes || "", onchange: (e) => save({ notes: e.target.value }) })),
          c.identities?.length ? h("div.field", h("label", t("Channels")), h("div.tag-list", c.identities.map((i) => h("span.chip.plain", { title: i.external_id }, channelIcon(identityChannel(i.channel), 12), identityName(i.channel), " ", h("small", { dir: "ltr" }, i.external_id.slice(0, 24)))))) : null),
        h("section.card", h("h2", t("Conversations")),
          convs.length ? h("div.hist-list", convs.map((x) => h("a.hist", { href: "/c/" + x.number, "data-link": true }, channelIcon(x.channel, 14),
            h("span", h("b.num", "#" + x.number), " ", h("bdi", { dir: "auto" }, x.subject || x.last_preview)), h("span.status-pill." + x.status, statusName(x.status)), h("small", ago(x.last_message_at))))) :
            h("p.muted", t("No conversations yet."))))));
  };
  draw();
}
