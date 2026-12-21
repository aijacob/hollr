package server

import (
	"bytes"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/aijacob/hollr/internal/core"
)

// ---- app shell ----

func (s *Server) appShell(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		writeJSON(w, 404, map[string]string{"error": "Not found"})
		return
	}
	b, err := fs.ReadFile(s.static, "app/index.html")
	if err != nil {
		http.Error(w, "app missing", 500)
		return
	}
	b = bytes.ReplaceAll(b, []byte("{{VERSION}}"), []byte(core.Version))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(b)
}

// ---- files ----

func (s *Server) serveFile(w http.ResponseWriter, r *http.Request) {
	at, f, err := s.app.OpenAttachment(r.Context(), r.PathValue("id"), r.URL.Query().Get("t"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	ct := at.Mime
	inline := core.InlineSafe(ct)
	if !inline {
		ct = "application/octet-stream" // never render uploaded HTML/SVG in our origin
	}
	w.Header().Set("Content-Type", ct)
	disp := "attachment"
	if inline && r.URL.Query().Get("download") == "" {
		disp = "inline"
	}
	w.Header().Set("Content-Disposition", contentDisposition(disp, at.Filename))
	w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src 'self'; media-src 'self'; style-src 'unsafe-inline'; sandbox")
	w.Header().Set("Cache-Control", "private, max-age=86400")
	http.ServeContent(w, r, at.Filename, time.Time{}, f)
}

// contentDisposition encodes the filename per RFC 6266 so non-ASCII names
// (Arabic, Hindi, emoji) download intact, with a plain ASCII fallback.
func contentDisposition(disp, name string) string {
	ascii := strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e || r == '"' || r == '\\' {
			return '_'
		}
		return r
	}, name)
	if ascii == name {
		return disp + `; filename="` + name + `"`
	}
	return disp + `; filename="` + ascii + `"; filename*=UTF-8''` + url.PathEscape(name)
}

func (s *Server) webhook(w http.ResponseWriter, r *http.Request) {
	s.app.HandleWebhook(w, r, r.PathValue("channel"), r.PathValue("inbox"))
}

// ---- widget ----

func (s *Server) widgetLoader(w http.ResponseWriter, r *http.Request) {
	b, err := fs.ReadFile(s.static, "widget/loader.js")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	b = bytes.ReplaceAll(b, []byte("__HOLLR_BASE__"), []byte(s.app.PublicURL()))
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	_, _ = w.Write(b)
}

func (s *Server) widgetFrame(w http.ResponseWriter, r *http.Request) {
	inbox, err := s.app.GetInbox(r.Context(), r.URL.Query().Get("inbox"))
	if err != nil || inbox.Channel != "livechat" || !inbox.Enabled {
		http.NotFound(w, r)
		return
	}
	var cfg core.LiveChatConfig
	_ = inbox.Decode(&cfg)
	var origins []string
	for _, o := range cfg.AllowedOrigins {
		if core.ValidOrigin(o) {
			origins = append(origins, strings.TrimRight(strings.TrimSpace(o), "/"))
		}
	}
	if len(origins) > 0 {
		// Browsers enforce this: only listed sites can embed the chat.
		anc := strings.Join(origins, " ")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data: https:; style-src 'self' 'unsafe-inline'; "+
			"connect-src 'self' ws: wss:; frame-ancestors "+anc+"; base-uri 'none'; form-action 'self'")
	}
	b, err := fs.ReadFile(s.static, "widget/frame.html")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	b = bytes.ReplaceAll(b, []byte("{{VERSION}}"), []byte(core.Version))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(b)
}

func (s *Server) widgetCORS(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) widgetInbox(w http.ResponseWriter, r *http.Request) *core.Inbox {
	inbox, err := s.app.GetInbox(r.Context(), r.PathValue("inbox"))
	if err != nil || inbox.Channel != "livechat" || !inbox.Enabled {
		writeJSON(w, 404, map[string]string{"error": "Chat is unavailable"})
		return nil
	}
	return inbox
}

func (s *Server) widgetConfig(w http.ResponseWriter, r *http.Request) {
	inbox := s.widgetInbox(w, r)
	if inbox == nil {
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", "*") // public, non-sensitive; read by the loader on customer sites
	writeJSON(w, 200, s.app.WidgetConfigFor(r.Context(), inbox))
}

func (s *Server) widgetSession(w http.ResponseWriter, r *http.Request) {
	inbox := s.widgetInbox(w, r)
	if inbox == nil {
		return
	}
	var in core.WidgetIdentify
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	sess, err := s.app.StartWidgetSession(r.Context(), inbox, in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, sess)
}

func (s *Server) widgetVisitor(w http.ResponseWriter, r *http.Request) (*core.Inbox, *core.Contact) {
	inbox := s.widgetInbox(w, r)
	if inbox == nil {
		return nil, nil
	}
	tok := r.Header.Get("X-Visitor-Token")
	if tok == "" {
		tok = r.URL.Query().Get("token")
	}
	c, err := s.app.WidgetContact(r.Context(), inbox, tok)
	if err != nil {
		writeJSON(w, 401, map[string]string{"error": "Session expired"})
		return nil, nil
	}
	return inbox, c
}

func (s *Server) widgetMessages(w http.ResponseWriter, r *http.Request) {
	inbox, c := s.widgetVisitor(w, r)
	if c == nil {
		return
	}
	var convID string
	_ = s.app.DB.Row(r.Context(), `SELECT id FROM conversations WHERE inbox_id = ? AND contact_id = ? ORDER BY last_message_at DESC LIMIT 1`, inbox.ID, c.ID).Scan(&convID)
	if convID == "" {
		writeJSON(w, 200, map[string]any{"conversation": nil, "messages": []any{}})
		return
	}
	conv, msgs, err := s.app.PortalConversation(r.Context(), c, convID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"conversation": core.PublicConversation(conv), "messages": publicMessages(msgs)})
}

// publicMessages strips internal fields before messages reach customers.
func publicMessages(msgs []*core.Message) []map[string]any {
	out := []map[string]any{}
	for _, m := range msgs {
		if pm := core.PublicMessage(m); pm != nil {
			out = append(out, pm)
		}
	}
	return out
}

func (s *Server) widgetSend(w http.ResponseWriter, r *http.Request) {
	inbox, c := s.widgetVisitor(w, r)
	if c == nil {
		return
	}
	var in struct {
		Content     string   `json:"content"`
		Attachments []string `json:"attachments"`
	}
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	conv, msg, err := s.app.WidgetSend(r.Context(), inbox, c, in.Content, in.Attachments)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if conv == nil || msg == nil {
		writeJSON(w, 200, map[string]any{"ok": true})
		return
	}
	writeJSON(w, 201, map[string]any{"conversation_id": conv.ID, "message": publicMessages([]*core.Message{msg})[0]})
}

func (s *Server) widgetUpload(w http.ResponseWriter, r *http.Request) {
	_, c := s.widgetVisitor(w, r)
	if c == nil {
		return
	}
	s.handleUpload(w, r)
}

func (s *Server) widgetArticles(w http.ResponseWriter, r *http.Request) {
	inbox := s.widgetInbox(w, r)
	if inbox == nil {
		return
	}
	q := r.URL.Query().Get("q")
	locale := orDefault(r.URL.Query().Get("locale"), "en")
	out := []map[string]string{}
	if strings.TrimSpace(q) != "" {
		seen := map[string]bool{}
		for _, ch := range s.app.SearchKnowledge(r.Context(), q, locale, 8) {
			if seen[ch.ArticleID] {
				continue
			}
			seen[ch.ArticleID] = true
			out = append(out, map[string]string{"title": ch.Title, "url": ch.URL, "snippet": truncateRunes(ch.Text, 140)})
		}
	} else {
		arts, _ := s.app.ListArticles(r.Context(), core.ArticleFilter{Locale: locale, Status: "published"})
		for i, a := range arts {
			if i >= 5 {
				break
			}
			out = append(out, map[string]string{"title": a.Title, "url": s.app.PublicURL() + "/help/" + a.Locale + "/articles/" + a.Slug, "snippet": a.Summary})
		}
	}
	writeJSON(w, 200, out)
}

func (s *Server) widgetCSAT(w http.ResponseWriter, r *http.Request) {
	_, c := s.widgetVisitor(w, r)
	if c == nil {
		return
	}
	var in struct {
		Token   string `json:"token"`
		Rating  int    `json:"rating"`
		Comment string `json:"comment"`
	}
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.app.SubmitCSAT(r.Context(), in.Token, in.Rating, in.Comment); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ---- CSAT pages ----

func (s *Server) csatPage(w http.ResponseWriter, r *http.Request) {
	info, err := s.app.GetCSAT(r.Context(), r.PathValue("token"))
	if err != nil {
		s.renderStatus(w, r, 404, "This survey link isn't valid.")
		return
	}
	g := s.app.General()
	locale := "en"
	if strings.HasPrefix(r.Header.Get("Accept-Language"), "ar") || r.URL.Query().Get("lang") == "ar" {
		locale = "ar"
	}
	pre, _ := strconv.Atoi(r.URL.Query().Get("r"))
	s.render(w, "csat", s.pageData(locale, g, map[string]any{"Info": info, "Prefill": pre}))
}

func (s *Server) csatSubmit(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	rating, _ := strconv.Atoi(r.FormValue("rating"))
	if err := s.app.SubmitCSAT(r.Context(), r.PathValue("token"), rating, r.FormValue("comment")); err != nil {
		msg := "Something went wrong."
		if ve, ok := err.(core.ValidationError); ok {
			msg = ve.Msg
		}
		s.renderStatus(w, r, 422, msg)
		return
	}
	http.Redirect(w, r, "/csat/"+r.PathValue("token"), http.StatusSeeOther)
}

// ---- help center ----

func (s *Server) helpRedirect(w http.ResponseWriter, r *http.Request) {
	locale := s.app.General().DefaultLanguage
	if strings.HasPrefix(r.Header.Get("Accept-Language"), "ar") {
		locale = "ar"
	}
	if locale == "" {
		locale = "en"
	}
	http.Redirect(w, r, "/help/"+locale, http.StatusFound)
}

func validLocale(l string) bool {
	return len(l) >= 2 && len(l) <= 5 && strings.Trim(l, "abcdefghijklmnopqrstuvwxyz-") == ""
}

func (s *Server) helpHome(w http.ResponseWriter, r *http.Request) {
	locale := r.PathValue("locale")
	if !validLocale(locale) {
		http.NotFound(w, r)
		return
	}
	cols, _ := s.app.ListCollections(r.Context(), locale)
	popular, _ := s.app.ListArticles(r.Context(), core.ArticleFilter{Locale: locale, Status: "published"})
	if len(popular) > 6 {
		popular = popular[:6]
	}
	s.render(w, "help_home", s.pageData(locale, s.app.General(), map[string]any{"Collections": cols, "Popular": popular}))
}

func (s *Server) helpCollection(w http.ResponseWriter, r *http.Request) {
	locale := r.PathValue("locale")
	cols, _ := s.app.ListCollections(r.Context(), locale)
	var col *core.Collection
	for i := range cols {
		if cols[i].Slug == r.PathValue("slug") {
			col = &cols[i]
		}
	}
	if col == nil {
		s.renderStatus(w, r, 404, "That collection doesn't exist.")
		return
	}
	arts, _ := s.app.ListArticles(r.Context(), core.ArticleFilter{Locale: locale, CollectionID: col.ID, Status: "published"})
	s.render(w, "help_collection", s.pageData(locale, s.app.General(), map[string]any{"Collection": col, "Articles": arts}))
}

func (s *Server) helpArticle(w http.ResponseWriter, r *http.Request) {
	locale := r.PathValue("locale")
	art, err := s.app.GetArticleBySlug(r.Context(), locale, r.PathValue("slug"))
	if err != nil {
		s.renderStatus(w, r, 404, "That article doesn't exist or was unpublished.")
		return
	}
	s.app.ArticleViewed(r.Context(), art.ID)
	var col *core.Collection
	if art.CollectionID != "" {
		cols, _ := s.app.ListCollections(r.Context(), locale)
		for i := range cols {
			if cols[i].ID == art.CollectionID {
				col = &cols[i]
			}
		}
	}
	var related []*core.Article
	if col != nil {
		all, _ := s.app.ListArticles(r.Context(), core.ArticleFilter{Locale: locale, CollectionID: col.ID, Status: "published"})
		for _, a := range all {
			if a.ID != art.ID && len(related) < 5 {
				related = append(related, a)
			}
		}
	}
	s.render(w, "help_article", s.pageData(locale, s.app.General(), map[string]any{"Article": art, "Collection": col, "Related": related}))
}

func (s *Server) helpSearch(w http.ResponseWriter, r *http.Request) {
	locale := r.PathValue("locale")
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	var results []core.KBChunk
	if q != "" {
		seen := map[string]bool{}
		for _, c := range s.app.SearchKnowledge(r.Context(), q, locale, 20) {
			if !seen[c.ArticleID] {
				seen[c.ArticleID] = true
				c.Text = truncateRunes(stripMD(c.Text), 220)
				results = append(results, c)
			}
		}
	}
	s.render(w, "help_search", s.pageData(locale, s.app.General(), map[string]any{"Query": q, "Results": results}))
}

func (s *Server) helpFeedback(w http.ResponseWriter, r *http.Request) {
	var in struct{ Helpful bool }
	_ = decode(r, &in)
	s.app.ArticleFeedback(r.Context(), r.PathValue("id"), in.Helpful)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func stripMD(s string) string {
	r := strings.NewReplacer("#", "", "*", "", "`", "", "_", "", ">", "")
	return strings.Join(strings.Fields(r.Replace(s)), " ")
}

// ---- portal ----

func (s *Server) portalPage(w http.ResponseWriter, r *http.Request) {
	if !s.app.Portal().Enabled {
		s.renderStatus(w, r, 404, "The support portal is turned off.")
		return
	}
	b, err := fs.ReadFile(s.static, "portal/index.html")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	b = bytes.ReplaceAll(b, []byte("{{VERSION}}"), []byte(core.Version))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(b)
}

func (s *Server) portalLogin(w http.ResponseWriter, r *http.Request) {
	if !s.app.Portal().Enabled {
		s.renderStatus(w, r, 404, "The support portal is turned off.")
		return
	}
	session, err := s.app.ExchangePortalLogin(r.Context(), r.PathValue("token"))
	if err != nil {
		http.Redirect(w, r, "/portal?expired=1", http.StatusFound)
		return
	}
	setCookie(w, r, portalCookie, session, 30*24*time.Hour, "/")
	http.Redirect(w, r, "/portal", http.StatusFound)
}

func (s *Server) portalRequestLink(w http.ResponseWriter, r *http.Request) {
	if !s.app.Portal().Enabled {
		s.fail(w, r, core.ErrNotFound)
		return
	}
	var in struct{ Email string }
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.app.RequestPortalLink(r.Context(), in.Email, clientIP(r)); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) portalLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(portalCookie); err == nil {
		s.app.PortalLogout(r.Context(), c.Value)
	}
	setCookie(w, r, portalCookie, "", -1, "/")
	writeJSON(w, 200, map[string]any{"ok": true})
}

type portalHandler func(w http.ResponseWriter, r *http.Request, c *core.Contact)

func (s *Server) portalAuth(h portalHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.app.Portal().Enabled {
			s.fail(w, r, core.ErrNotFound)
			return
		}
		ck, err := r.Cookie(portalCookie)
		if err != nil {
			writeJSON(w, 401, map[string]string{"error": "Please sign in"})
			return
		}
		c, err := s.app.PortalContact(r.Context(), ck.Value)
		if err != nil {
			writeJSON(w, 401, map[string]string{"error": "Please sign in"})
			return
		}
		if r.Method != http.MethodGet && !sameOrigin(r) {
			writeJSON(w, 403, map[string]string{"error": "Cross-site request blocked"})
			return
		}
		h(w, r, c)
	}
}

func (s *Server) portalMe(w http.ResponseWriter, r *http.Request, c *core.Contact) {
	g := s.app.General()
	writeJSON(w, 200, map[string]any{"contact": map[string]any{"name": c.Name, "email": c.Email}, "workspace": g.Name, "accent": g.Accent, "logo": g.Logo})
}

func (s *Server) portalConversations(w http.ResponseWriter, r *http.Request, c *core.Contact) {
	list, err := s.app.PortalConversations(r.Context(), c)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	out := make([]map[string]any, 0, len(list))
	for _, conv := range list {
		out = append(out, core.PublicConversation(conv))
	}
	writeJSON(w, 200, out)
}

func (s *Server) portalConversation(w http.ResponseWriter, r *http.Request, c *core.Contact) {
	conv, msgs, err := s.app.PortalConversation(r.Context(), c, r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"conversation": core.PublicConversation(conv), "messages": publicMessages(msgs)})
}

func (s *Server) portalReply(w http.ResponseWriter, r *http.Request, c *core.Contact) {
	var in struct {
		Content     string   `json:"content"`
		Attachments []string `json:"attachments"`
	}
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	m, err := s.app.PortalReply(r.Context(), c, r.PathValue("id"), in.Content, in.Attachments)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 201, publicMessages([]*core.Message{m})[0])
}

func (s *Server) portalCreate(w http.ResponseWriter, r *http.Request, c *core.Contact) {
	var in struct {
		Subject     string   `json:"subject"`
		Content     string   `json:"content"`
		Attachments []string `json:"attachments"`
	}
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	conv, err := s.app.PortalNewConversation(r.Context(), c, in.Subject, in.Content, in.Attachments)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 201, map[string]string{"id": conv.ID})
}

func (s *Server) portalUpload(w http.ResponseWriter, r *http.Request, c *core.Contact) {
	s.handleUpload(w, r)
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

var _ = io.EOF
