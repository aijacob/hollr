/* Hollr chat widget loader. Paste on your site:
   <script>window.HollrSettings = { inbox: "INBOX_ID" };</script>
   <script src="https://support.example.com/widget.js" async></script>
   Optional: locale ("ar"), user: { id, name, email, hash } for verified identity. */
(function () {
  if (window.__hollrLoaded) return;
  window.__hollrLoaded = true;
  var BASE = "__HOLLR_BASE__";
  var cfg = window.HollrSettings || {};
  var script = document.currentScript;
  if (!cfg.inbox && script) cfg.inbox = script.getAttribute("data-inbox");
  if (!cfg.inbox) { console.warn("Hollr: set window.HollrSettings.inbox"); return; }
  var key = "hollr_token_" + cfg.inbox;
  var store = {
    get: function () { try { return localStorage.getItem(key) || ""; } catch (e) { return ""; } },
    set: function (v) { try { localStorage.setItem(key, v); } catch (e) {} }
  };
  var locale = cfg.locale || (document.documentElement.lang || navigator.language || "en").slice(0, 2);
  var open = false, unread = 0, frame, btn, badge, color = "#1B1F3B", pos = "right";

  function css(el, s) { for (var k in s) el.style[k] = s[k]; }

  function build(conf) {
    color = conf.color || color; pos = conf.position === "left" ? "left" : "right";
    btn = document.createElement("button");
    btn.type = "button";
    btn.setAttribute("aria-label", locale === "ar" ? "افتح المحادثة" : "Open chat");
    css(btn, { position: "fixed", bottom: "20px", width: "58px", height: "58px", borderRadius: "50%", border: "0", cursor: "pointer",
      background: color, color: "#fff", boxShadow: "0 6px 24px rgba(27,31,59,.28)", zIndex: "2147483646", display: "grid", placeItems: "center",
      transition: "transform .18s ease" });
    btn.style[pos] = "20px";
    btn.innerHTML = '<svg width="26" height="26" viewBox="0 0 24 24" fill="none" aria-hidden="true"><path d="M4 5.5A2.5 2.5 0 0 1 6.5 3h11A2.5 2.5 0 0 1 20 5.5v8a2.5 2.5 0 0 1-2.5 2.5H10l-4.2 3.6c-.5.4-1.3.1-1.3-.6V16A2.5 2.5 0 0 1 4 13.5v-8Z" fill="currentColor"/></svg>';
    badge = document.createElement("span");
    css(badge, { position: "absolute", top: "-2px", right: "-2px", minWidth: "20px", height: "20px", borderRadius: "10px", background: "#FFC83D",
      color: "#1B1F3B", font: "700 12px/20px system-ui,sans-serif", textAlign: "center", padding: "0 6px", display: "none" });
    btn.appendChild(badge);
    btn.onmouseenter = function () { btn.style.transform = "scale(1.06)"; };
    btn.onmouseleave = function () { btn.style.transform = ""; };
    btn.onclick = function () { toggle(); };

    frame = document.createElement("iframe");
    frame.title = conf.workspace ? conf.workspace + " chat" : "Chat";
    frame.allow = "clipboard-write";
    var params = "inbox=" + encodeURIComponent(cfg.inbox) + "&locale=" + encodeURIComponent(locale) + "&origin=" + encodeURIComponent(location.origin);
    var hash = "token=" + encodeURIComponent(store.get());
    if (cfg.user) hash += "&user=" + encodeURIComponent(JSON.stringify(cfg.user));
    frame.src = BASE + "/widget/frame?" + params + "#" + hash;
    css(frame, { position: "fixed", bottom: "90px", width: "380px", height: "min(640px, calc(100vh - 110px))", border: "0", borderRadius: "16px",
      boxShadow: "0 16px 48px rgba(27,31,59,.22)", zIndex: "2147483647", display: "none", background: "#fff", colorScheme: "light" });
    frame.style[pos] = "20px";
    document.body.appendChild(frame);
    document.body.appendChild(btn);
    layout();
    window.addEventListener("resize", layout);
  }

  function layout() {
    if (!frame) return;
    var small = window.innerWidth < 480;
    if (small) css(frame, { width: "100vw", height: "100%", bottom: "0", borderRadius: "0", left: "0", right: "0" });
    else { css(frame, { width: "380px", height: "min(640px, calc(100vh - 110px))", bottom: "90px", borderRadius: "16px", left: "", right: "" }); frame.style[pos] = "20px"; }
    btn.style.display = small && open ? "none" : "grid";
  }

  function toggle(force) {
    open = typeof force === "boolean" ? force : !open;
    frame.style.display = open ? "block" : "none";
    if (open) { unread = 0; setBadge(); frame.contentWindow.postMessage({ hollr: "opened" }, BASE); }
    btn.innerHTML = open
      ? '<svg width="22" height="22" viewBox="0 0 24 24" aria-hidden="true"><path d="M6 6l12 12M18 6 6 18" stroke="currentColor" stroke-width="2.4" stroke-linecap="round"/></svg>'
      : '<svg width="26" height="26" viewBox="0 0 24 24" fill="none" aria-hidden="true"><path d="M4 5.5A2.5 2.5 0 0 1 6.5 3h11A2.5 2.5 0 0 1 20 5.5v8a2.5 2.5 0 0 1-2.5 2.5H10l-4.2 3.6c-.5.4-1.3.1-1.3-.6V16A2.5 2.5 0 0 1 4 13.5v-8Z" fill="currentColor"/></svg>';
    btn.appendChild(badge);
    btn.setAttribute("aria-expanded", open ? "true" : "false");
    layout();
  }

  function setBadge() { badge.textContent = unread > 9 ? "9+" : String(unread); badge.style.display = unread ? "block" : "none"; }

  window.addEventListener("message", function (e) {
    if (e.origin !== BASE || !e.data || !e.data.hollr) return;
    var d = e.data;
    if (d.hollr === "token") store.set(d.token);
    if (d.hollr === "close") toggle(false);
    if (d.hollr === "unread" && !open) { unread += d.count || 1; setBadge(); }
  });

  window.Hollr = function (cmd, data) {
    if (cmd === "open") toggle(true);
    if (cmd === "close") toggle(false);
    if (cmd === "identify" && frame) frame.contentWindow.postMessage({ hollr: "identify", user: data }, BASE);
  };

  fetch(BASE + "/api/widget/" + encodeURIComponent(cfg.inbox) + "/config")
    .then(function (r) { return r.ok ? r.json() : Promise.reject(r.status); })
    .then(function (conf) {
      if (document.body) build(conf); else document.addEventListener("DOMContentLoaded", function () { build(conf); });
    })
    .catch(function () { /* inbox disabled or unreachable: show nothing */ });
})();
