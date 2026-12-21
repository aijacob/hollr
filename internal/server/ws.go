package server

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/aijacob/hollr/internal/core"
	"github.com/coder/websocket"
)

type wsIn struct {
	Type           string `json:"type"`
	ConversationID string `json:"conversation_id"`
	Typing         bool   `json:"typing"`
	Text           string `json:"text"`
}

// pump relays hub events to the socket. alive, if set, is checked on every
// keep-alive ping; when it reports false the socket is closed.
func (s *Server) pump(ctx context.Context, c *websocket.Conn, sub *core.Subscriber, alive func() bool, onMsg func(wsIn)) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		defer cancel()
		for {
			_, data, err := c.Read(ctx)
			if err != nil {
				return
			}
			var m wsIn
			if json.Unmarshal(data, &m) == nil {
				onMsg(m)
			}
		}
	}()
	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case b := <-sub.C:
			wctx, wcancel := context.WithTimeout(ctx, 10*time.Second)
			err := c.Write(wctx, websocket.MessageText, b)
			wcancel()
			if err != nil {
				return
			}
		case <-ping.C:
			if alive != nil && !alive() {
				_ = c.Close(websocket.StatusPolicyViolation, "signed out")
				return
			}
			pctx, pcancel := context.WithTimeout(ctx, 10*time.Second)
			err := c.Ping(pctx)
			pcancel()
			if err != nil {
				return
			}
		}
	}
}

func (s *Server) agentWS(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	c, err := websocket.Accept(w, r, nil) // enforces same-origin
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(64 << 10)
	sub := &core.Subscriber{User: u, C: make(chan []byte, 256)}
	s.app.Hub.Add(sub)
	defer s.app.Hub.Remove(sub)
	s.app.Hub.Publish(core.Event{Type: "agent.presence", Data: map[string]any{"id": u.ID, "online": true}})
	defer s.app.Hub.Publish(core.Event{Type: "agent.presence", Data: map[string]any{"id": u.ID, "online": false}})

	ctx := context.WithoutCancel(r.Context())
	var cur atomic.Pointer[core.User]
	cur.Store(u)
	// A disabled agent, a revoked key or a signed-out session loses the live
	// feed within one ping instead of keeping it until the tab closes, and a
	// changed role or team applies from the next ping.
	alive := func() bool {
		fresh := s.reauthorize(ctx, r, u.ID)
		if fresh == nil {
			return false
		}
		cur.Store(fresh)
		s.app.Hub.SetUser(sub, fresh)
		return true
	}
	s.pump(r.Context(), c, sub, alive, func(m wsIn) {
		if m.ConversationID == "" {
			return
		}
		u := cur.Load()
		conv, err := s.app.GetConversation(ctx, u, m.ConversationID)
		if err != nil {
			return
		}
		switch m.Type {
		case "typing":
			// Seen by the customer (widget) and by colleagues (collision warning).
			s.app.Hub.Publish(core.Event{Type: "typing", Data: map[string]any{"conversation_id": conv.ID, "who": u.Name, "user_id": u.ID,
				"typing": m.Typing}, ConversationID: conv.ID, TeamID: conv.TeamID, AssigneeID: conv.AssigneeID,
				Public: map[string]any{"conversation_id": conv.ID, "who": u.Name, "typing": m.Typing}})
		case "viewing":
			s.app.Hub.Publish(core.Event{Type: "viewing", Data: map[string]any{"conversation_id": conv.ID, "user_id": u.ID, "name": u.Name},
				ConversationID: conv.ID, TeamID: conv.TeamID, AssigneeID: conv.AssigneeID, AgentsOnly: true})
		}
	})
}

func (s *Server) widgetWS(w http.ResponseWriter, r *http.Request) {
	inbox, err := s.app.GetInbox(r.Context(), r.PathValue("inbox"))
	if err != nil || inbox.Channel != "livechat" || !inbox.Enabled {
		http.NotFound(w, r)
		return
	}
	contact, err := s.app.WidgetContact(r.Context(), inbox, r.URL.Query().Get("token"))
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	// The socket is opened by the widget frame, which is served from our own
	// origin (embedding is limited by the frame's frame-ancestors policy), so
	// Accept's same-origin check is the right one here.
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	c.SetReadLimit(16 << 10)
	sub := &core.Subscriber{C: make(chan []byte, 64), Conversations: map[string]bool{}}
	rows, err := s.app.DB.Q(r.Context(), `SELECT id FROM conversations WHERE inbox_id = ? AND contact_id = ?`, inbox.ID, contact.ID)
	if err == nil {
		for rows.Next() {
			var id string
			if rows.Scan(&id) == nil {
				sub.Conversations[id] = true
			}
		}
		rows.Close()
	}
	s.app.Hub.Add(sub)
	defer s.app.Hub.Remove(sub)
	ctx := context.WithoutCancel(r.Context())
	s.pump(r.Context(), c, sub, nil, func(m wsIn) {
		var owner string
		if s.app.DB.Row(ctx, `SELECT contact_id FROM conversations WHERE id = ? AND inbox_id = ?`, m.ConversationID, inbox.ID).Scan(&owner) != nil || owner != contact.ID {
			return
		}
		switch m.Type {
		case "watch":
			s.app.Hub.Watch(sub, m.ConversationID)
		case "typing":
			preview := ""
			if len(m.Text) > 0 {
				preview = truncateRunes(m.Text, 120) // live preview of what the visitor is typing
			}
			conv, err := s.app.GetConversation(ctx, nil, m.ConversationID)
			if err != nil {
				return
			}
			s.app.Hub.Publish(core.Event{Type: "visitor.typing", Data: map[string]any{"conversation_id": conv.ID, "typing": m.Typing,
				"preview": preview}, ConversationID: conv.ID, TeamID: conv.TeamID, AssigneeID: conv.AssigneeID, AgentsOnly: true})
		}
	})
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
