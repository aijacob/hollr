package core

// Customer-facing views. Anything sent to the chat widget or the portal goes
// through these, so internal fields (tags, attributes, team, SLA, notes,
// agent-side translations, delivery metadata) never reach customers.

// PublicConversation is the part of a conversation a customer may see.
func PublicConversation(c *Conversation) map[string]any {
	if c == nil {
		return nil
	}
	return map[string]any{"id": c.ID, "number": c.Number, "subject": c.Subject, "status": c.Status, "language": c.Language,
		"assignee_name": c.AssigneeName, "ai_active": c.AIActive, "last_message_at": c.LastMessageAt, "created_at": c.CreatedAt}
}

// PublicMessage is a customer-safe copy of a message. It returns nil for
// private notes and activity lines.
func PublicMessage(m *Message) map[string]any {
	if m == nil || (m.Kind != "incoming" && m.Kind != "outgoing") {
		return nil
	}
	name := m.SenderName
	if m.SenderType == "system" {
		name = ""
	}
	atts := m.Attachments
	if atts == nil {
		atts = []Attachment{}
	}
	out := map[string]any{"id": m.ID, "conversation_id": m.ConversationID, "kind": m.Kind, "sender_type": m.SenderType,
		"sender_name": name, "sender_avatar": m.SenderAvatar, "content": m.Content, "content_type": m.ContentType,
		"attachments": atts, "created_at": m.CreatedAt, "status": m.Status, "meta": map[string]any{}}
	if tok, ok := m.Meta["csat_token"]; ok {
		out["csat_token"] = tok
		out["meta"] = map[string]any{"csat_token": tok}
	}
	return out
}

// publicEvent builds the customer-safe payload for a conversation event.
func publicEvent(conv *Conversation, msg *Message) any {
	if msg == nil {
		return map[string]any{"conversation": PublicConversation(conv)}
	}
	pm := PublicMessage(msg)
	if pm == nil {
		return nil
	}
	return map[string]any{"conversation": PublicConversation(conv), "message": pm}
}
