package server

import (
	"errors"
	"net/http"
	"strings"

	"github.com/aijacob/hollr/internal/core"
)

func (s *Server) bootstrap(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := userFrom(r)
	users, _ := s.app.ListUsers(ctx, true)
	teams, _ := s.app.ListTeams(ctx)
	roles, _ := s.app.ListRoles(ctx)
	inboxes, _ := s.app.ListInboxes(ctx)
	pubInboxes := []*core.Inbox{}
	for _, in := range inboxes {
		p := s.app.PublicInbox(in)
		if !u.Can("settings:inboxes") {
			p.Config = map[string]any{}
			p.WebhookURL = ""
		}
		pubInboxes = append(pubInboxes, p)
	}
	statuses, _ := s.app.ListConfig(ctx, "status")
	attrs, _ := s.app.ListConfig(ctx, "attribute")
	hours, _ := s.app.ListConfig(ctx, "business_hours")
	tags, _ := s.listTagsData(r)
	counts, _ := s.app.ConversationCounts(ctx, u)
	ai := s.app.AI()
	var meta map[string]string
	if u.Can("settings:inboxes") {
		url, token := s.app.MetaWebhook(ctx)
		meta = map[string]string{"url": url, "verify_token": token}
	}
	writeJSON(w, 200, map[string]any{
		"meta_webhook": meta,
		"me":           u,
		"general":      s.app.General(),
		"users":        users,
		"teams":        teams,
		"roles":        roles,
		"inboxes":      pubInboxes,
		"statuses":     statuses,
		"attributes":   attrs,
		"hours":        hours,
		"tags":         tags,
		"counts":       counts,
		"permissions":  core.Permissions,
		"channels":     core.Channels,
		"ai": map[string]any{
			"enabled": ai.Enabled, "copilot": ai.Enabled && ai.CopilotEnabled, "assistant": ai.Enabled && ai.AssistantEnabled,
			"translate": ai.Enabled, "assistant_name": ai.AssistantName, "agent_language": ai.AgentLanguage,
		},
		"automation":     map[string]any{"fields": core.AutomationFields, "actions": core.AutomationActions},
		"webhook_events": core.WebhookEvents,
		"public_url":     s.app.PublicURL(),
		"version":        core.Version,
	})
}

func (s *Server) counts(w http.ResponseWriter, r *http.Request) {
	c, err := s.app.ConversationCounts(r.Context(), userFrom(r))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, c)
}

func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	u := userFrom(r)
	out := map[string]any{"conversations": []any{}, "contacts": []any{}, "articles": []any{}}
	if q == "" {
		writeJSON(w, 200, out)
		return
	}
	if convs, _, err := s.app.ListConversations(r.Context(), u, core.ConvFilter{Query: q, Limit: 8}); err == nil {
		out["conversations"] = convs
	}
	if u.Can("contacts:read") {
		if cs, _, err := s.app.ListContacts(r.Context(), core.ContactFilter{Query: q, Limit: 6}); err == nil {
			out["contacts"] = cs
		}
	}
	if arts, err := s.app.ListArticles(r.Context(), core.ArticleFilter{Query: q, Status: visibleArticles(u)}); err == nil {
		if len(arts) > 6 {
			arts = arts[:6]
		}
		out["articles"] = arts
	}
	writeJSON(w, 200, out)
}

// ---- conversations ----

func (s *Server) listConversations(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := core.ConvFilter{
		View: q.Get("view"), TeamID: q.Get("team"), Status: q.Get("status"), InboxID: q.Get("inbox"), Tag: q.Get("tag"),
		Priority: q.Get("priority"), Assignee: q.Get("assignee"), ContactID: q.Get("contact"), Query: q.Get("q"), Sort: q.Get("sort"),
		Limit: qint(r, "limit", 50), Offset: qint(r, "offset", 0),
	}
	list, total, err := s.app.ListConversations(r.Context(), userFrom(r), f)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": list, "total": total})
}

func (s *Server) getConversation(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	conv, err := s.app.GetConversation(ctx, userFrom(r), r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	contact, _ := s.app.GetContact(ctx, conv.Contact.ID)
	history, _, _ := s.app.ListConversations(ctx, userFrom(r), core.ConvFilter{ContactID: conv.Contact.ID, Limit: 10})
	others := []*core.Conversation{}
	for _, h := range history {
		if h.ID != conv.ID {
			others = append(others, h)
		}
	}
	writeJSON(w, 200, map[string]any{"conversation": conv, "contact": contact, "history": others})
}

func (s *Server) updateConversation(w http.ResponseWriter, r *http.Request) {
	var up core.ConvUpdate
	if err := decode(r, &up); err != nil {
		s.fail(w, r, err)
		return
	}
	conv, err := s.app.UpdateConversation(r.Context(), userFrom(r), actor(r), r.PathValue("id"), up)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, conv)
}

func (s *Server) bulkUpdate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		IDs    []string        `json:"ids"`
		Update core.ConvUpdate `json:"update"`
	}
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	if len(in.IDs) > 200 {
		s.fail(w, r, core.Invalid("Select at most 200 conversations at once"))
		return
	}
	done, failed := 0, 0
	for _, id := range in.IDs {
		if _, err := s.app.UpdateConversation(r.Context(), userFrom(r), actor(r), id, in.Update); err != nil {
			failed++
		} else {
			done++
		}
	}
	writeJSON(w, 200, map[string]int{"updated": done, "failed": failed})
}

func (s *Server) deleteConversation(w http.ResponseWriter, r *http.Request) {
	if err := s.app.DeleteConversation(r.Context(), userFrom(r), clientIP(r), r.PathValue("id")); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) listMessages(w http.ResponseWriter, r *http.Request) {
	conv, err := s.app.GetConversation(r.Context(), userFrom(r), r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	msgs, err := s.app.ListMessages(r.Context(), conv.ID, true, qint64(r, "before"), qint(r, "limit", 200))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, msgs)
}

func (s *Server) reply(w http.ResponseWriter, r *http.Request) {
	var in core.ReplyInput
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	m, err := s.app.Reply(r.Context(), userFrom(r), clientIP(r), r.PathValue("id"), in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 201, m)
}

func (s *Server) startConversation(w http.ResponseWriter, r *http.Request) {
	var in struct {
		InboxID     string   `json:"inbox_id"`
		ContactID   string   `json:"contact_id"`
		Subject     string   `json:"subject"`
		Content     string   `json:"content"`
		Attachments []string `json:"attachments"`
	}
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	conv, err := s.app.StartConversation(r.Context(), userFrom(r), clientIP(r), in.InboxID, in.ContactID, in.Subject, in.Content, in.Attachments)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 201, conv)
}

func (s *Server) markRead(w http.ResponseWriter, r *http.Request) {
	conv, err := s.app.GetConversation(r.Context(), userFrom(r), r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	_ = s.app.MarkRead(r.Context(), userFrom(r), conv.ID)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) applyMacro(w http.ResponseWriter, r *http.Request) {
	text, conv, err := s.app.ApplyMacro(r.Context(), userFrom(r), clientIP(r), r.PathValue("id"), r.PathValue("macro"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"content": text, "conversation": conv})
}

func (s *Server) myMacros(w http.ResponseWriter, r *http.Request) {
	list, err := s.app.MacrosFor(r.Context(), userFrom(r))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, list)
}

func (s *Server) sendTemplate(w http.ResponseWriter, r *http.Request) {
	var in core.TemplateInput
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	m, err := s.app.SendWhatsAppTemplate(r.Context(), userFrom(r), clientIP(r), r.PathValue("id"), in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 201, m)
}

func (s *Server) waTemplates(w http.ResponseWriter, r *http.Request) {
	list, err := s.app.WhatsAppTemplates(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, list)
}

// ---- AI copilot ----

func (s *Server) aiDraft(w http.ResponseWriter, r *http.Request) {
	var in struct{ Instruction string }
	_ = decode(r, &in)
	draft, err := s.app.DraftReply(r.Context(), userFrom(r), r.PathValue("id"), in.Instruction)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, draft)
}

// aiRunAction runs something the copilot proposed, once the agent agreed.
func (s *Server) aiRunAction(w http.ResponseWriter, r *http.Request) {
	var in core.ProposedAction
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	out, err := s.app.RunTool(r.Context(), userFrom(r), r.PathValue("id"), in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]string{"result": out})
}

func (s *Server) retryMessage(w http.ResponseWriter, r *http.Request) {
	m, err := s.app.RetryMessage(r.Context(), userFrom(r), clientIP(r), r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, m)
}

func (s *Server) aiSummary(w http.ResponseWriter, r *http.Request) {
	text, err := s.app.Summarize(r.Context(), userFrom(r), r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]string{"content": text})
}

func (s *Server) aiRewrite(w http.ResponseWriter, r *http.Request) {
	var in struct{ Text, Mode string }
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	text, err := s.app.Rewrite(r.Context(), in.Text, in.Mode)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]string{"content": text})
}

func (s *Server) aiAsk(w http.ResponseWriter, r *http.Request) {
	var in struct{ Question, Locale string }
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	answer, sources, err := s.app.AskKnowledge(r.Context(), in.Question, in.Locale)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if sources == nil {
		sources = []core.KBChunk{}
	}
	writeJSON(w, 200, map[string]any{"answer": answer, "sources": sources})
}

func (s *Server) aiTest(w http.ResponseWriter, r *http.Request) {
	out, err := s.app.TestAI(r.Context())
	var ve core.ValidationError
	if errors.As(err, &ve) {
		s.fail(w, r, err)
		return
	}
	if err != nil {
		writeJSON(w, 422, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]string{"reply": out})
}

// ---- uploads ----

func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	s.handleUpload(w, r)
}

func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, core.MaxUpload+1<<20)
	f, hdr, err := r.FormFile("file")
	if err != nil {
		s.fail(w, r, core.Invalid("Choose a file up to 25 MB"))
		return
	}
	defer f.Close()
	at, err := s.app.SaveAttachment(r.Context(), hdr.Filename, hdr.Header.Get("Content-Type"), f)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 201, at)
}

// ---- contacts ----

func (s *Server) listContacts(w http.ResponseWriter, r *http.Request) {
	list, total, err := s.app.ListContacts(r.Context(), core.ContactFilter{Query: r.URL.Query().Get("q"), Limit: qint(r, "limit", 50), Offset: qint(r, "offset", 0)})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": list, "total": total})
}

func (s *Server) createContact(w http.ResponseWriter, r *http.Request) {
	var in core.ContactInput
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	c, err := s.app.CreateContact(r.Context(), actor(r), in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 201, c)
}

func (s *Server) getContact(w http.ResponseWriter, r *http.Request) {
	c, err := s.app.GetContact(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, c)
}

func (s *Server) updateContact(w http.ResponseWriter, r *http.Request) {
	var in core.ContactInput
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	cur, err := s.app.GetContact(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	// How a contact is reached, and whether they are heard at all, affects
	// every conversation with them.
	reach := (in.Email != nil && !strings.EqualFold(strings.TrimSpace(*in.Email), cur.Email)) ||
		(in.Phone != nil && strings.TrimSpace(*in.Phone) != cur.Phone) || (in.Blocked != nil && *in.Blocked != cur.Blocked)
	if err := s.guardContact(r, cur.ID, reach); err != nil {
		s.fail(w, r, err)
		return
	}
	c, err := s.app.UpdateContact(r.Context(), actor(r), r.PathValue("id"), in)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, c)
}

// guardContact checks the caller's view of a contact: some of their
// conversations for everyday edits, all of them for anything that reaches
// beyond what the caller can see.
func (s *Server) guardContact(r *http.Request, id string, everything bool) error {
	check := s.app.SeesContact
	if everything {
		check = s.app.SeesAllConversationsOf
	}
	ok, err := check(r.Context(), userFrom(r), id)
	switch {
	case err != nil:
		return err
	case ok:
		return nil
	case everything:
		return core.Invalid("Only someone who can see all of this contact's conversations can do that")
	}
	return core.ErrForbidden
}

func (s *Server) deleteContact(w http.ResponseWriter, r *http.Request) {
	// Deleting a contact deletes their conversations with it.
	if err := s.guardContact(r, r.PathValue("id"), true); err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.app.DeleteContact(r.Context(), actor(r), r.PathValue("id")); err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) contactConversations(w http.ResponseWriter, r *http.Request) {
	list, _, err := s.app.ListConversations(r.Context(), userFrom(r), core.ConvFilter{ContactID: r.PathValue("id"), Limit: 100})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, list)
}

func (s *Server) contactDuplicates(w http.ResponseWriter, r *http.Request) {
	list, err := s.app.DuplicateCandidates(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, list)
}

func (s *Server) mergeContacts(w http.ResponseWriter, r *http.Request) {
	var in struct {
		SourceID string `json:"source_id"`
	}
	if err := decode(r, &in); err != nil {
		s.fail(w, r, err)
		return
	}
	for _, id := range []string{r.PathValue("id"), in.SourceID} {
		ok, err := s.app.SeesAllConversationsOf(r.Context(), userFrom(r), id)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if !ok {
			s.fail(w, r, core.ErrForbidden)
			return
		}
	}
	c, err := s.app.MergeContacts(r.Context(), actor(r), r.PathValue("id"), in.SourceID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, 200, c)
}
