package core

import (
	"encoding/json"
	"sync"
)

// Event is pushed to connected clients over WebSocket.
type Event struct {
	Type string `json:"type"`
	Data any    `json:"data"`

	// Routing hints, not sent to clients.
	ConversationID string `json:"-"`
	TeamID         string `json:"-"`
	AssigneeID     string `json:"-"`
	UserID         string `json:"-"` // set for events meant for one user only
	Perm           string `json:"-"` // agents need this permission to receive it
	AgentsOnly     bool   `json:"-"` // never forwarded to contact sockets (notes, internal state)

	// Public is the only payload customer sockets (widget, portal) ever get.
	// Events without one stay with agents.
	Public any `json:"-"`
}

// Subscriber is one live connection. Agents set User; widget and portal
// sockets set Conversations instead.
type Subscriber struct {
	User          *User
	Conversations map[string]bool
	C             chan []byte
}

type Hub struct {
	mu   sync.RWMutex
	subs map[*Subscriber]struct{}
}

func NewHub() *Hub { return &Hub{subs: map[*Subscriber]struct{}{}} }

func (h *Hub) Add(s *Subscriber) {
	s.User.Can("") // build the permission set before concurrent readers see it
	h.mu.Lock()
	h.subs[s] = struct{}{}
	h.mu.Unlock()
}

// SetUser swaps the agent behind a subscriber, so a role or team change
// takes effect on an open socket.
func (h *Hub) SetUser(s *Subscriber, u *User) {
	u.Can("")
	h.mu.Lock()
	s.User = u
	h.mu.Unlock()
}

func (h *Hub) Remove(s *Subscriber) {
	h.mu.Lock()
	delete(h.subs, s)
	h.mu.Unlock()
}

func (h *Hub) Watch(s *Subscriber, conversationID string) {
	h.mu.Lock()
	if s.Conversations == nil {
		s.Conversations = map[string]bool{}
	}
	s.Conversations[conversationID] = true
	h.mu.Unlock()
}

// Online returns the ids of agents with an open connection.
func (h *Hub) Online() map[string]bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := map[string]bool{}
	for s := range h.subs {
		if s.User != nil {
			out[s.User.ID] = true
		}
	}
	return out
}

func (h *Hub) Publish(e Event) {
	b, err := json.Marshal(e)
	if err != nil {
		return
	}
	var pub []byte
	if e.Public != nil && !e.AgentsOnly {
		pub, _ = json.Marshal(Event{Type: e.Type, Data: e.Public})
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for s := range h.subs {
		if !h.allowed(s, e) {
			continue
		}
		out := b
		if s.User == nil {
			out = pub
		}
		select {
		case s.C <- out:
		default: // slow consumer; drop rather than block everyone
		}
	}
}

func (h *Hub) allowed(s *Subscriber, e Event) bool {
	if s.User == nil {
		return !e.AgentsOnly && e.Public != nil && e.ConversationID != "" && s.Conversations[e.ConversationID]
	}
	if e.UserID != "" {
		return s.User.ID == e.UserID
	}
	if e.Perm != "" && !s.User.Can(e.Perm) {
		return false
	}
	if e.ConversationID == "" {
		return true
	}
	return s.User.CanSeeConversation(e.TeamID, e.AssigneeID)
}

// CustomerWatching reports whether a customer has the conversation open in
// the widget or portal.
func (h *Hub) CustomerWatching(conversationID string) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for s := range h.subs {
		if s.User == nil && s.Conversations[conversationID] {
			return true
		}
	}
	return false
}
