// Help center authoring: collections, articles, Markdown editor, translations.
import { h, mount, icon, t, toast, modal, confirmDialog, field, select, toggle, miniMarkdown, debounce, empty, ago } from "./ui.js";
import { S, api, go, can } from "./main.js";

const LOCALES = [["en", "English"], ["ar", "العربية"], ["fr", "Français"], ["hi", "हिन्दी"], ["ur", "اردو"], ["ru", "Русский"]];
let locale = localStorage.getItem("hollr.hc.locale") || "en";

export default async function helpcenter(root, params) {
  if (params.id) return editor(root, params.id === "new" ? null : params.id);
  const write = can("helpcenter:write");
  let cols = [], arts = [], colFilter = "";
  const side = h("aside.hc-side"), list = h("div.hc-list");
  mount(root, h("div.page.wide",
    h("header.page-head", h("h1", t("Help center")),
      select(LOCALES.map(([v, l]) => ({ value: v, label: l })), locale, (v) => { locale = v; localStorage.setItem("hollr.hc.locale", v); load(); }, { "aria-label": t("Language") }),
      h("a.btn", { href: "/help/" + locale, target: "_blank", rel: "noopener" }, icon("external", 15), t("View public site")),
      write ? h("button.btn.primary", { onclick: () => go("/help-center/new") }, icon("plus", 15), t("New article")) : null),
    h("div.hc", side, list)));
  async function load() {
    [cols, arts] = await Promise.all([api("/hc/collections?locale=" + locale), api("/hc/articles?locale=" + locale)]);
    draw();
  }
  function draw() {
    mount(side, h("h2", t("Collections")),
      h("button.view" + (!colFilter ? ".active" : ""), { onclick: () => { colFilter = ""; draw(); } }, h("span", t("All articles")), h("span.count", arts.length)),
      cols.map((c) => h("div.hc-col",
        h("button.view" + (colFilter === c.id ? ".active" : ""), { onclick: () => { colFilter = c.id; draw(); } }, h("span", (c.icon ? c.icon + " " : "") + c.name), h("span.count", arts.filter((a) => a.collection_id === c.id).length)),
        write ? h("button.iconbtn.sm", { "aria-label": t("Edit collection"), onclick: () => editCollection(c) }, icon("edit", 14)) : null)),
      write ? h("button.btn.sm.ghost", { onclick: () => editCollection(null) }, icon("plus", 14), t("Add collection")) : null);
    const shown = arts.filter((a) => !colFilter || a.collection_id === colFilter);
    mount(list, shown.length ? h("table.table",
      h("thead", h("tr", h("th", t("Title")), h("th", t("Status")), h("th.num", t("Views")), h("th.num", t("Helpful")), h("th", t("Updated")))),
      h("tbody", shown.map((a) => h("tr.clickable", { tabindex: 0, onclick: () => go("/help-center/" + a.id), onkeydown: (e) => e.key === "Enter" && go("/help-center/" + a.id) },
        h("td", h("b", a.title), a.summary ? h("div.muted.small", a.summary) : null), h("td", h("span.status-pill." + (a.status === "published" ? "resolved" : "pending"), t(a.status === "published" ? "Published" : "Draft"))),
        h("td.num", a.views), h("td.num", a.helpful + a.not_helpful ? Math.round((a.helpful / (a.helpful + a.not_helpful)) * 100) + "%" : "—"), h("td.muted", ago(a.updated_at))))))
      : empty(t("No articles in this language yet"), t("Articles power the public help center, the chat widget search and the AI assistant's answers."),
        write ? h("button.btn.primary", { onclick: () => go("/help-center/new") }, t("Write the first article")) : null));
  }
  function editCollection(c) {
    const name = h("input", { value: c?.name || "" }), desc = h("input", { value: c?.description || "" }), ic = h("input", { value: c?.icon || "", maxlength: 4, placeholder: "📦" });
    modal(c ? t("Edit collection") : t("New collection"), [field(t("Name"), name), field(t("Description"), desc), field(t("Emoji"), ic)], { actions: [
      c ? { label: t("Delete"), danger: true, onClick: async () => { if (await confirmDialog(t("Delete this collection?"), t("Its articles stay, without a collection."))) { await api("/hc/collections/" + c.id, { method: "DELETE" }); load(); } } } : null,
      { label: t("Cancel") },
      { label: t("Save"), primary: true, onClick: async () => { await api("/hc/collections" + (c ? "/" + c.id : ""), { method: c ? "PUT" : "POST", body: { ...(c || {}), name: name.value, description: desc.value, icon: ic.value, locale: c?.locale || locale } }); load(); } },
    ].filter(Boolean) });
  }
  load();
}

async function editor(root, id) {
  const write = can("helpcenter:write");
  let a = id ? await api("/hc/articles/" + id) : { title: "", summary: "", body: "", status: "draft", locale, ai_source: true, collection_id: "" };
  const cols = await api("/hc/collections?locale=" + a.locale);
  const title = h("input.title-input", { value: a.title, placeholder: t("Article title"), "aria-label": t("Title"), disabled: !write });
  const summary = h("input", { value: a.summary, placeholder: t("One line shown in lists and search"), disabled: !write });
  const slug = h("input", { value: a.slug || "", placeholder: t("generated from the title"), dir: "ltr", disabled: !write });
  const body = h("textarea.md-input", { value: a.body, placeholder: t("Write in Markdown. # for headings, **bold**, - lists, [links](https://…)"), "aria-label": t("Body"), disabled: !write, dir: "auto" });
  const preview = h("div.prose.md-preview", { dir: "auto" });
  const colSel = select([{ value: "", label: t("No collection") }, ...cols.map((c) => ({ value: c.id, label: c.name }))], a.collection_id || "", (v) => (a.collection_id = v));
  const draw = () => { preview.innerHTML = miniMarkdown(body.value); };
  body.addEventListener("input", debounce(draw, 120));
  draw();
  const save = async (status) => {
    const out = await api("/hc/articles" + (a.id ? "/" + a.id : ""), { method: a.id ? "PUT" : "POST",
      body: { ...a, title: title.value, summary: summary.value, slug: slug.value, body: body.value, status: status || a.status } });
    a = out; slug.value = a.slug; toast(status === "published" ? t("Published") : t("Saved"));
    if (!id) go("/help-center/" + a.id, true); else drawHead();
  };
  const head = h("header.page-head");
  const drawHead = () => mount(head,
    h("a.btn.ghost", { href: "/help-center", "data-link": true }, icon("chevron", 15, "flip"), t("Help center")),
    h("span.status-pill." + (a.status === "published" ? "resolved" : "pending"), t(a.status === "published" ? "Published" : "Draft")),
    a.id && a.status === "published" ? h("a.btn", { href: `/help/${a.locale}/articles/${a.slug}`, target: "_blank", rel: "noopener" }, icon("external", 15), t("View")) : null,
    h("span.grow"),
    write && a.id ? h("button.btn", { onclick: translate }, icon("translate", 15), t("Add a translation")) : null,
    write && a.id ? h("button.btn.danger.ghost", { onclick: async () => { if (await confirmDialog(t("Delete this article?"), t("It disappears from the help center and AI answers."))) { await api("/hc/articles/" + a.id, { method: "DELETE" }); go("/help-center"); } } }, t("Delete")) : null,
    write ? h("button.btn", { onclick: () => save(a.status === "published" ? "draft" : null) }, a.status === "published" ? t("Unpublish") : t("Save draft")) : null,
    write ? h("button.btn.primary", { onclick: () => save("published") }, a.status === "published" ? t("Update") : t("Publish")) : null);
  async function translate() {
    const existing = (a.translations || []).map((x) => x.locale);
    const opts = LOCALES.filter(([v]) => v !== a.locale && !existing.includes(v));
    if (!opts.length) { toast(t("This article exists in every language.")); return; }
    const sel = select(opts.map(([v, l]) => ({ value: v, label: l })), opts[0][0], () => {});
    let auto = S.boot.ai.enabled;
    modal(t("Add a translation"), [field(t("Language"), sel), S.boot.ai.enabled ? toggle(t("Draft it with AI"), auto, (v) => (auto = v), t("You'll review it before publishing.")) : null], {
      actions: [{ label: t("Cancel") }, { label: t("Create"), primary: true, onClick: async () => {
        let ttl = a.title, bd = a.body, sm = a.summary;
        if (auto) {
          const tr = (text) => text ? api("/ai/rewrite", { method: "POST", body: { text, mode: "translate:" + sel.value } }).then((r) => r.content) : "";
          [ttl, bd, sm] = await Promise.all([tr(a.title), tr(a.body), tr(a.summary)]);
        }
        const out = await api("/hc/articles", { method: "POST", body: { title: ttl, body: bd, summary: sm, locale: sel.value, group_id: a.group_id, status: "draft", ai_source: a.ai_source } });
        go("/help-center/" + out.id);
      } }] });
  }
  drawHead();
  mount(root, h("div.page.wide", head,
    h("div.editor",
      h("div.editor-main", title, h("div.md-split", body, preview)),
      h("aside.editor-side",
        field(t("Collection"), colSel), field(t("Summary"), summary), field(t("URL slug"), slug),
        h("div.field", h("label", t("Language")), h("p", LOCALES.find(([v]) => v === a.locale)?.[1] || a.locale)),
        toggle(t("Use for AI answers"), a.ai_source, (v) => (a.ai_source = v), t("The assistant and copilot can quote this article.")),
        a.translations?.length ? h("div.field", h("label", t("Translations")), a.translations.map((x) => h("div", h("a", { href: "/help-center/" + x.id, "data-link": true }, LOCALES.find(([v]) => v === x.locale)?.[1] || x.locale)))) : null,
        a.id ? h("div.field", h("label", t("Readers")), h("p.muted", t("{v} views", { v: a.views }) + ", " + t("{y} found it helpful, {n} didn't", { y: a.helpful, n: a.not_helpful }))) : null))));
  if (!id) title.focus();
}
