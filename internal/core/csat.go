package core

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/aijacob/hollr/internal/db"
)

// ---- CSAT ----

func (a *App) jobCSAT(ctx context.Context, payload json.RawMessage) error {
	var p struct {
		ConversationID string `json:"conversation_id"`
	}
	_ = json.Unmarshal(payload, &p)
	conv, err := a.getConv(ctx, p.ConversationID)
	if err != nil || a.statusCategory(ctx, conv.Status) != "resolved" {
		return nil // reopened before the survey went out
	}
	// Resolving, reopening and resolving again queues a job each time; one
	// survey a day is enough.
	var sent int
	_ = a.DB.Row(ctx, `SELECT COUNT(*) FROM csat WHERE conversation_id = ? AND created_at > ?`, conv.ID, time.Now().Add(-24*time.Hour).UnixMilli()).Scan(&sent)
	if sent > 0 {
		return nil
	}
	token := randToken(16)
	if _, err := a.DB.X(ctx, `INSERT INTO csat (id, conversation_id, token, agent_id, created_at) VALUES (?, ?, ?, ?, ?)`,
		db.NewID(), conv.ID, token, conv.AssigneeID, db.Now()); err != nil {
		return err
	}
	link := a.PublicURL() + "/csat/" + token
	text := "Thanks for reaching out! How did we do? Rate this conversation: " + link
	if strings.HasPrefix(conv.Language, "ar") {
		text = "شكراً لتواصلك معنا! كيف كانت تجربتك؟ قيّم المحادثة: " + link
	}
	bot := a.BotUser(ctx)
	m, err := a.addMessage(ctx, conv, Message{Kind: "outgoing", SenderType: "system", SenderID: bot.ID, Content: text, Status: "pending",
		Meta: map[string]any{"csat_token": token}}, nil)
	if err != nil {
		return err
	}
	a.Enqueue(ctx, "send_message", map[string]string{"message_id": m.ID}, 0)
	a.Hub.Publish(Event{Type: "message.created", Data: map[string]any{"conversation": conv, "message": m}, ConversationID: conv.ID,
		TeamID: conv.TeamID, AssigneeID: conv.AssigneeID, Public: publicEvent(conv, m)})
	return nil
}

type CSATInfo struct {
	Token       string `json:"token"`
	Rating      int    `json:"rating"`
	Comment     string `json:"comment"`
	Workspace   string `json:"workspace"`
	Number      int64  `json:"number"`
	AgentName   string `json:"agent_name"`
	RespondedAt int64  `json:"responded_at"`
}

func (a *App) GetCSAT(ctx context.Context, token string) (*CSATInfo, error) {
	var c CSATInfo
	err := a.DB.Row(ctx, `SELECT s.token, s.rating, s.comment, s.responded_at, c.number, COALESCE(u.name, '')
		FROM csat s JOIN conversations c ON c.id = s.conversation_id LEFT JOIN users u ON u.id = s.agent_id WHERE s.token = ?`, token).
		Scan(&c.Token, &c.Rating, &c.Comment, &c.RespondedAt, &c.Number, &c.AgentName)
	if err != nil {
		return nil, ErrNotFound
	}
	c.Workspace = a.General().Name
	return &c, nil
}

func (a *App) SubmitCSAT(ctx context.Context, token string, rating int, comment string) error {
	if rating < 1 || rating > 5 {
		return Invalid("Pick a rating from 1 to 5")
	}
	var convID string
	var created int64
	if err := a.DB.Row(ctx, `SELECT conversation_id, created_at FROM csat WHERE token = ?`, token).Scan(&convID, &created); err != nil {
		return ErrNotFound
	}
	if time.Since(time.UnixMilli(created)) > 30*24*time.Hour {
		return Invalid("This survey has expired")
	}
	res, err := a.DB.X(ctx, `UPDATE csat SET rating = ?, comment = ?, responded_at = ? WHERE token = ? AND responded_at = 0`,
		rating, truncate(comment, 2000), db.Now(), token)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Invalid("Thanks, we already have your rating")
	}
	if conv, err := a.getConv(ctx, convID); err == nil {
		stars := strings.Repeat("★", rating) + strings.Repeat("☆", 5-rating)
		note := "Customer rated this conversation " + stars
		if strings.TrimSpace(comment) != "" {
			note += ": “" + truncate(comment, 300) + "”"
		}
		a.addActivity(ctx, conv, Actor{Type: "contact", ID: conv.Contact.ID, Name: conv.Contact.displayName()}, note)
		a.emit(ctx, "csat.submitted", conv, nil, map[string]any{"rating": rating, "comment": comment})
		if rating <= 2 && conv.AssigneeID != "" {
			a.Notify(ctx, conv.AssigneeID, "csat", fmt.Sprintf("Low rating on #%d", conv.Number), comment, conv.ID)
		}
	}
	return nil
}

// ---- outbound webhooks ----

var WebhookEvents = []string{"conversation.created", "conversation.updated", "message.created", "csat.submitted"}

func (a *App) queueWebhooks(ctx context.Context, event string, data map[string]any) {
	hooks := typedConfig[Webhook](a, ctx, "webhook")
	for _, h := range hooks {
		if len(h.Data.Events) > 0 && !slices.Contains(h.Data.Events, event) {
			continue
		}
		// Activity lines stay internal. Private notes are sent with kind
		// "note" so integrations can keep or drop them.
		if m, ok := data["message"].(*Message); ok && m.Kind == "activity" {
			continue
		}
		a.Enqueue(ctx, "webhook", map[string]any{"webhook_id": h.Item.ID, "event": event, "data": data, "at": time.Now().UTC()}, 0)
	}
}

func (a *App) jobWebhook(ctx context.Context, payload json.RawMessage) error {
	var p struct {
		WebhookID string          `json:"webhook_id"`
		Event     string          `json:"event"`
		Data      json.RawMessage `json:"data"`
		At        time.Time       `json:"at"`
	}
	if err := json.Unmarshal(payload, &p); err != nil {
		return nil
	}
	item, err := a.GetConfig(ctx, p.WebhookID)
	if err != nil || !item.Enabled {
		return nil
	}
	var h Webhook
	_ = json.Unmarshal(item.Data, &h)
	body := mustJSON(map[string]any{"event": p.Event, "data": p.Data, "sent_at": p.At})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.URL, bytes.NewBufferString(body))
	if err != nil {
		return nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Hollr-Webhooks/"+Version)
	req.Header.Set("X-Hollr-Event", p.Event)
	if h.Secret != "" {
		mac := hmac.New(sha256.New, []byte(h.Secret))
		mac.Write([]byte(body))
		req.Header.Set("X-Hollr-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	resp, err := a.Outbound.Do(req)
	if err != nil {
		return blockedErr(err)
	}
	resp.Body.Close()
	if resp.StatusCode >= 500 || resp.StatusCode == 429 {
		return fmt.Errorf("webhook returned %d", resp.StatusCode)
	}
	return nil
}
