// Reports: volume, response times, SLA, CSAT, AI impact, agents and busy hours.
import { h, mount, t, duration, select, channelIcon, channelName, lang, avatar } from "./ui.js";
import { S, api } from "./main.js";

const NS = "http://www.w3.org/2000/svg";
const s = (tag, attrs, ...kids) => { const el = document.createElementNS(NS, tag); for (const [k, v] of Object.entries(attrs || {})) el.setAttribute(k, v); kids.forEach((k) => el.append(k.nodeType ? k : document.createTextNode(k))); return el; };

export default async function reports(root) {
  const f = { days: "30", inbox: "", team: "" };
  const body = h("div.report-body");
  const ctrl = h("div.report-controls",
    select([{ value: "7", label: t("Last 7 days") }, { value: "30", label: t("Last 30 days") }, { value: "90", label: t("Last 90 days") }], f.days, (v) => { f.days = v; load(); }, { "aria-label": t("Period") }),
    select([{ value: "", label: t("All channels") }, ...S.boot.inboxes.map((i) => ({ value: i.id, label: i.name }))], "", (v) => { f.inbox = v; load(); }, { "aria-label": t("Channel") }),
    S.boot.teams.length ? select([{ value: "", label: t("All teams") }, ...S.boot.teams.map((x) => ({ value: x.id, label: x.name }))], "", (v) => { f.team = v; load(); }, { "aria-label": t("Team") }) : null);
  mount(root, h("div.page", h("header.page-head", h("h1", t("Reports")), ctrl), body));

  async function load() {
    mount(body, h("p.muted", t("Loading…")));
    const to = Date.now(), from = to - Number(f.days) * 86400e3;
    const r = await api(`/reports?from=${from}&to=${to}&inbox=${f.inbox}&team=${f.team}`);
    const pct = (a, b) => (b ? Math.round((a / b) * 100) + "%" : "—");
    mount(body,
      h("section.kpis",
        kpi(t("New conversations"), r.created, t("{n} resolved", { n: r.resolved }) + (r.reopened ? ", " + t("{n} reopened", { n: r.reopened }) : "")),
        kpi(t("Median first reply"), duration(r.median_first_response_mins), t("90% within {d}", { d: duration(r.p90_first_response_mins) })),
        kpi(t("Median time to resolve"), duration(r.median_resolution_hours * 60), null),
        kpi(t("Customer satisfaction"), r.csat_count ? r.csat_avg.toFixed(1) + " / 5" : "—", r.csat_sent ? t("{n} of {m} surveys answered", { n: r.csat_count, m: r.csat_sent }) : t("No surveys sent yet")),
        kpi(t("SLA met"), r.sla_tracked ? pct(r.sla_tracked - r.sla_breached, r.sla_tracked) : "—", r.sla_tracked ? t("{n} missed", { n: r.sla_breached }) : t("No SLA policies applied")),
        kpi(t("Resolved by AI alone"), r.ai_resolved, t("{n} AI replies", { n: r.ai_replies }))),
      h("section.card.chart-card", h("div.card-head", h("h2", t("Volume")), h("div.legend", h("span.lg.created", t("New")), h("span.lg.resolved", t("Resolved")))), volumeChart(r.daily)),
      h("div.grid-2",
        h("section.card", h("h2", t("By channel")), barsList(Object.entries(r.by_channel).sort((a, b) => b[1] - a[1]).map(([k, v]) => [h("span.lbl", channelIcon(k, 14), " ", channelName(k)), v]))),
        h("section.card", h("h2", t("Ratings")), r.csat_count ? barsList([5, 4, 3, 2, 1].map((n) => ["★".repeat(n), r.csat_distribution[n - 1]]), "signal") : h("p.muted", t("Ratings appear once customers answer the survey sent after a conversation is resolved.")))),
      h("section.card", h("h2", t("Busiest hours")), h("p.muted.small", t("Customer messages by day and hour, in your workspace timezone.")), heatmap(r.heatmap)),
      h("section.card", h("h2", t("Agents")), agentTable(r.agents)),
      h("div.grid-2",
        h("section.card", h("h2", t("Top tags")), r.top_tags.length ? barsList(r.top_tags.map((x) => ["#" + x.tag, x.count])) : h("p.muted", t("No tagged conversations in this period."))),
        h("section.card", h("h2", t("Latest comments")), r.recent_csat.filter((x) => x.comment).length ? r.recent_csat.filter((x) => x.comment).map((x) =>
          h("blockquote.csat-quote", h("div", h("b", "★".repeat(x.rating)), h("a", { href: "/c/" + x.number, "data-link": true }, " #" + x.number)), h("p", { dir: "auto" }, x.comment), h("small.muted", x.contact + (x.agent ? " → " + x.agent : "")))) :
          h("p.muted", t("Comments from rating surveys show up here.")))));
  }
  load();
}

function kpi(label, value, sub) { return h("div.kpi", h("span.kpi-label", label), h("b.kpi-value", String(value)), sub ? h("span.kpi-sub", sub) : null); }

function volumeChart(days) {
  const W = 900, H = 220, pad = 28;
  const peak = Math.max(1, ...days.map((d) => Math.max(d.created, d.resolved)));
  const step = Math.max(1, Math.ceil(peak / 4));
  const max = step * 4;
  const bw = (W - pad * 2) / Math.max(1, days.length);
  const svg = s("svg", { viewBox: `0 0 ${W} ${H + 24}`, class: "chart", role: "img", "aria-label": t("New and resolved conversations per day") });
  for (let i = 0; i <= 4; i++) { const y = H - (H - pad) * (i / 4); svg.append(s("line", { x1: pad, x2: W - pad, y1: y, y2: y, class: "grid" })); if (i) svg.append(s("text", { x: 2, y: y + 4, class: "axis" }, String(step * i))); }
  days.forEach((d, i) => {
    const x = pad + i * bw, w = Math.max(2, bw / 2 - 2);
    const hc = ((H - pad) * d.created) / max, hr = ((H - pad) * d.resolved) / max;
    const g = s("g", {}, s("title", {}, `${d.day}: ${d.created} ${t("new")}, ${d.resolved} ${t("resolved")}`));
    g.append(s("rect", { x: x + 1, y: H - hc, width: w, height: hc, rx: 2, class: "bar created" }));
    g.append(s("rect", { x: x + w + 2, y: H - hr, width: w, height: hr, rx: 2, class: "bar resolved" }));
    svg.append(g);
    if (days.length <= 31 ? i % Math.ceil(days.length / 10) === 0 : i % 14 === 0) svg.append(s("text", { x: x + 1, y: H + 16, class: "axis" }, new Date(d.day).toLocaleDateString(lang, { day: "numeric", month: "short" })));
  });
  return svg;
}

function barsList(rows, kind = "ink") {
  const max = Math.max(1, ...rows.map((r) => r[1]));
  return h("div.bars", rows.map(([label, v]) => h("div.bar-row", h("span.bar-label", label), h("span.bar-track", h("span.bar-fill." + kind, { style: { width: (v / max) * 100 + "%" } })), h("b.bar-val", String(v)))));
}

function heatmap(grid) {
  const max = Math.max(1, ...grid.flat());
  const days = [...Array(7)].map((_, i) => new Date(2024, 0, 7 + i).toLocaleDateString(lang, { weekday: "short" }));
  return h("div.heat", { role: "img", "aria-label": t("Messages by weekday and hour") },
    h("div.heat-row", h("span"), [...Array(24)].map((_, hr) => h("span.heat-h", hr % 3 === 0 ? String(hr) : ""))),
    grid.map((row, d) => h("div.heat-row", h("span.heat-d", days[d]), row.map((v, hr) => h("span.heat-c", { title: `${days[d]} ${hr}:00 · ${v}`, style: { opacity: v ? 0.15 + 0.85 * (v / max) : 0.06 } })))));
}

function agentTable(agents) {
  if (!agents.length) return h("p.muted", t("No agents yet."));
  return h("table.table",
    h("thead", h("tr", h("th", t("Agent")), h("th.num", t("Assigned")), h("th.num", t("Resolved")), h("th.num", t("Replies")), h("th.num", t("Median first reply")), h("th.num", t("Rating")), h("th.num", t("Open now")))),
    h("tbody", agents.map((a) => h("tr", h("td", h("span.cell-person", avatar(a.name, null, 22), a.name)), h("td.num", a.assigned), h("td.num", a.resolved), h("td.num", a.replies),
      h("td.num", duration(a.median_first_response_mins)), h("td.num", a.csat_count ? a.csat_avg.toFixed(1) + " (" + a.csat_count + ")" : "—"), h("td.num", a.open_now)))));
}
