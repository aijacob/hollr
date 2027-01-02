package server

import (
	"io/fs"

	"github.com/aijacob/hollr/internal/core"
	"net/http"
)

func (s *Server) routes() {
	m := s.mux
	A := s.auth

	// Static and pages.
	appFS, _ := fs.Sub(s.static, "app")
	m.Handle("GET /assets/", http.StripPrefix("/assets/", cacheFor(http.FileServer(http.FS(appFS)), 3600)))
	widgetFS, _ := fs.Sub(s.static, "widget")
	m.Handle("GET /widget/static/", http.StripPrefix("/widget/static/", cacheFor(http.FileServer(http.FS(widgetFS)), 3600)))
	m.HandleFunc("GET /widget.js", s.widgetLoader)
	m.HandleFunc("GET /widget/frame", s.widgetFrame)
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]string{"status": "ok"}) })
	m.HandleFunc("GET /", s.appShell)

	// Auth and setup.
	m.HandleFunc("GET /api/setup", s.getSetup)
	m.HandleFunc("POST /api/setup", s.limited(s.postSetup))
	m.HandleFunc("POST /api/auth/login", s.limited(s.login))
	m.HandleFunc("POST /api/auth/totp", s.limited(s.verifyTOTP))
	m.HandleFunc("POST /api/auth/logout", s.logout)
	m.HandleFunc("GET /api/auth/providers", s.ssoProviders)
	m.HandleFunc("GET /auth/sso/{id}/start", s.ssoStart)
	m.HandleFunc("GET /auth/sso/{id}/callback", s.ssoCallback)

	// Agent app.
	m.HandleFunc("GET /api/bootstrap", A("", s.bootstrap))
	m.HandleFunc("GET /api/ws", A("", s.agentWS))
	m.HandleFunc("GET /api/search", A("", s.search))
	m.HandleFunc("GET /api/counts", A("", s.counts))

	m.HandleFunc("GET /api/conversations", A("", s.listConversations))
	m.HandleFunc("POST /api/conversations", A("conversations:reply", s.startConversation))
	m.HandleFunc("POST /api/conversations/bulk", A("conversations:update", s.bulkUpdate))
	m.HandleFunc("GET /api/conversations/{id}", A("", s.getConversation))
	m.HandleFunc("PATCH /api/conversations/{id}", A("", s.updateConversation))
	m.HandleFunc("DELETE /api/conversations/{id}", A("conversations:delete", s.deleteConversation))
	m.HandleFunc("GET /api/conversations/{id}/messages", A("", s.listMessages))
	m.HandleFunc("POST /api/conversations/{id}/messages", A("conversations:reply", s.reply))
	m.HandleFunc("POST /api/conversations/{id}/read", A("", s.markRead))
	m.HandleFunc("POST /api/conversations/{id}/macros/{macro}", A("conversations:reply", s.applyMacro))
	m.HandleFunc("POST /api/conversations/{id}/whatsapp-template", A("conversations:reply", s.sendTemplate))
	m.HandleFunc("POST /api/conversations/{id}/ai/draft", A("conversations:reply", s.aiDraft))
	m.HandleFunc("POST /api/conversations/{id}/ai/actions", A("conversations:reply", s.aiRunAction))
	m.HandleFunc("POST /api/messages/{id}/retry", A("conversations:reply", s.retryMessage))
	m.HandleFunc("POST /api/conversations/{id}/ai/summary", A("", s.aiSummary))
	m.HandleFunc("POST /api/ai/rewrite", A("conversations:reply", s.aiRewrite))
	m.HandleFunc("POST /api/ai/ask", A("", s.aiAsk))
	m.HandleFunc("POST /api/ai/test", A("settings:ai", s.aiTest))
	m.HandleFunc("POST /api/uploads", A("", s.upload))

	m.HandleFunc("GET /api/contacts", A("contacts:read", s.listContacts))
	m.HandleFunc("POST /api/contacts", A("contacts:write", s.createContact))
	m.HandleFunc("GET /api/contacts/{id}", A("contacts:read", s.getContact))
	m.HandleFunc("PATCH /api/contacts/{id}", A("contacts:write", s.updateContact))
	m.HandleFunc("DELETE /api/contacts/{id}", A("contacts:delete", s.deleteContact))
	m.HandleFunc("GET /api/contacts/{id}/conversations", A("contacts:read", s.contactConversations))
	m.HandleFunc("GET /api/contacts/{id}/duplicates", A("contacts:read", s.contactDuplicates))
	m.HandleFunc("POST /api/contacts/{id}/merge", A("contacts:merge", s.mergeContacts))

	m.HandleFunc("PATCH /api/me", A("", s.updateMe))
	m.HandleFunc("POST /api/me/availability", A("", s.setAvailability))
	m.HandleFunc("POST /api/me/2fa/setup", A("", sessionOnly(s.totpSetup)))
	m.HandleFunc("POST /api/me/2fa/enable", A("", sessionOnly(s.totpEnable)))
	m.HandleFunc("POST /api/me/2fa/disable", A("", sessionOnly(s.totpDisableMe)))
	m.HandleFunc("GET /api/me/api-keys", A("", sessionOnly(s.myAPIKeys)))
	m.HandleFunc("POST /api/me/api-keys", A("", sessionOnly(s.createAPIKey)))
	m.HandleFunc("DELETE /api/me/api-keys/{id}", A("", sessionOnly(s.deleteMyAPIKey)))
	m.HandleFunc("GET /api/notifications", A("", s.notifications))
	m.HandleFunc("POST /api/notifications/read", A("", s.readNotifications))
	m.HandleFunc("GET /api/macros", A("", s.myMacros))

	// Administration.
	m.HandleFunc("GET /api/users", A("", s.listUsers))
	m.HandleFunc("POST /api/users", A("settings:users", s.createUser))
	m.HandleFunc("PATCH /api/users/{id}", A("settings:users", s.updateUser))
	m.HandleFunc("DELETE /api/users/{id}", A("settings:users", s.deleteUser))
	m.HandleFunc("POST /api/users/{id}/disable-2fa", A("settings:users", s.disableUser2FA))
	m.HandleFunc("GET /api/teams", A("", s.listTeams))
	m.HandleFunc("POST /api/teams", A("settings:teams", s.saveTeam))
	m.HandleFunc("PUT /api/teams/{id}", A("settings:teams", s.saveTeam))
	m.HandleFunc("DELETE /api/teams/{id}", A("settings:teams", s.deleteTeam))
	m.HandleFunc("GET /api/roles", A("", s.listRoles))
	m.HandleFunc("POST /api/roles", A("settings:roles", s.saveRole))
	m.HandleFunc("PUT /api/roles/{id}", A("settings:roles", s.saveRole))
	m.HandleFunc("DELETE /api/roles/{id}", A("settings:roles", s.deleteRole))
	m.HandleFunc("GET /api/inboxes", A("", s.listInboxes))
	m.HandleFunc("POST /api/inboxes", A("settings:inboxes", s.saveInbox))
	m.HandleFunc("PUT /api/inboxes/{id}", A("settings:inboxes", s.saveInbox))
	m.HandleFunc("DELETE /api/inboxes/{id}", A("settings:inboxes", s.deleteInbox))
	m.HandleFunc("POST /api/inboxes/{id}/check", A("settings:inboxes", s.checkInbox))
	m.HandleFunc("GET /api/inboxes/{id}/whatsapp-templates", A("conversations:reply", s.waTemplates))
	m.HandleFunc("GET /api/config/{kind}", A("", s.listConfig))
	m.HandleFunc("POST /api/config/{kind}", A("", s.saveConfig))
	m.HandleFunc("PUT /api/config/{kind}/{id}", A("", s.saveConfig))
	m.HandleFunc("DELETE /api/config/{kind}/{id}", A("", s.deleteConfig))
	m.HandleFunc("GET /api/tags", A("", s.listTags))
	m.HandleFunc("POST /api/tags", A("settings:tags", s.saveTag))
	m.HandleFunc("DELETE /api/tags/{name}", A("settings:tags", s.deleteTag))
	m.HandleFunc("GET /api/settings/{key}", A("", s.getSettings))
	m.HandleFunc("PUT /api/settings/{key}", A("", s.putSettings))
	m.HandleFunc("GET /api/reports", A("reports:read", s.reports))
	m.HandleFunc("GET /api/audit", A("audit:read", s.audit))
	m.HandleFunc("GET /api/api-keys", A("settings:integrations", s.allAPIKeys))
	m.HandleFunc("DELETE /api/api-keys/{id}", A("settings:integrations", s.deleteAnyAPIKey))

	m.HandleFunc("GET /api/hc/collections", A("", s.hcCollections))
	m.HandleFunc("POST /api/hc/collections", A("helpcenter:write", s.hcSaveCollection))
	m.HandleFunc("PUT /api/hc/collections/{id}", A("helpcenter:write", s.hcSaveCollection))
	m.HandleFunc("DELETE /api/hc/collections/{id}", A("helpcenter:write", s.hcDeleteCollection))
	m.HandleFunc("GET /api/hc/articles", A("", s.hcArticles))
	m.HandleFunc("GET /api/hc/articles/{id}", A("", s.hcArticle))
	m.HandleFunc("POST /api/hc/articles", A("helpcenter:write", s.hcSaveArticle))
	m.HandleFunc("PUT /api/hc/articles/{id}", A("helpcenter:write", s.hcSaveArticle))
	m.HandleFunc("DELETE /api/hc/articles/{id}", A("helpcenter:write", s.hcDeleteArticle))

	// Public surfaces.
	m.HandleFunc("GET /files/{id}/{name}", s.serveFile)
	m.HandleFunc("GET /webhooks/meta", s.app.HandleMetaWebhook)
	m.HandleFunc("POST /webhooks/meta", s.app.HandleMetaWebhook)
	m.HandleFunc("GET /webhooks/{channel}/{inbox}", s.webhook)
	m.HandleFunc("POST /webhooks/{channel}/{inbox}", s.webhook)
	m.HandleFunc("GET /csat/{token}", s.csatPage)
	m.HandleFunc("POST /csat/{token}", s.limited(s.csatSubmit))
	m.HandleFunc("GET /help", s.helpRedirect)
	m.HandleFunc("GET /help/{locale}", s.helpHome)
	m.HandleFunc("GET /help/{locale}/collections/{slug}", s.helpCollection)
	m.HandleFunc("GET /help/{locale}/articles/{slug}", s.helpArticle)
	m.HandleFunc("GET /help/{locale}/search", s.helpSearch)
	m.HandleFunc("POST /help/feedback/{id}", s.limited(s.helpFeedback))

	m.HandleFunc("OPTIONS /api/widget/{inbox}/{rest...}", s.widgetCORS)
	m.HandleFunc("GET /api/widget/{inbox}/config", s.widgetConfig)
	m.HandleFunc("POST /api/widget/{inbox}/session", s.limited(s.widgetSession))
	m.HandleFunc("GET /api/widget/{inbox}/messages", s.widgetMessages)
	m.HandleFunc("POST /api/widget/{inbox}/messages", s.limited(s.widgetSend))
	m.HandleFunc("POST /api/widget/{inbox}/uploads", s.limited(s.uploadLimited(s.widgetUpload)))
	m.HandleFunc("GET /api/widget/{inbox}/articles", s.widgetArticles)
	m.HandleFunc("POST /api/widget/{inbox}/csat", s.limited(s.widgetCSAT))
	m.HandleFunc("GET /api/widget/{inbox}/ws", s.widgetWS)

	m.HandleFunc("GET /portal", s.portalPage)
	m.HandleFunc("GET /portal/login/{token}", s.portalLogin)
	m.HandleFunc("POST /api/portal/request-link", s.limited(s.portalRequestLink))
	m.HandleFunc("POST /api/portal/logout", s.portalLogout)
	m.HandleFunc("GET /api/portal/me", s.portalAuth(s.portalMe))
	m.HandleFunc("GET /api/portal/conversations", s.portalAuth(s.portalConversations))
	m.HandleFunc("POST /api/portal/conversations", s.portalAuth(s.portalCreate))
	m.HandleFunc("GET /api/portal/conversations/{id}", s.portalAuth(s.portalConversation))
	m.HandleFunc("POST /api/portal/conversations/{id}/messages", s.portalAuth(s.portalReply))
	m.HandleFunc("POST /api/portal/uploads", s.uploadLimited(s.portalAuth(s.portalUpload)))
}

func cacheFor(h http.Handler, seconds int) http.Handler {
	// Embedded files have no modification time, so revalidate with a
	// version-based ETag: cheap 304s, and a new release busts every cache.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		etag := `"` + core.Version + "-" + r.URL.Path + `"`
		w.Header().Set("ETag", etag)
		w.Header().Set("Cache-Control", "no-cache")
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		h.ServeHTTP(w, r)
	})
}
