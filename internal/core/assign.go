package core

import (
	"context"
	"encoding/json"
	"sort"
	"sync"
	"time"
)

type AssignmentSettings struct {
	Enabled           bool   `json:"enabled"`
	Strategy          string `json:"strategy"` // least_busy or round_robin
	OnlyOnline        bool   `json:"only_online"`
	AssignWithoutTeam bool   `json:"assign_without_team"`
	ReassignOnAway    bool   `json:"reassign_on_away"`
}

func (a *App) Assignment() AssignmentSettings {
	s := AssignmentSettings{Enabled: true, Strategy: "least_busy", OnlyOnline: true, AssignWithoutTeam: true}
	a.Setting("assignment", &s)
	return s
}

var (
	rrMu   sync.Mutex
	rrLast = map[string]time.Time{}
)

// autoAssign picks an agent for an unassigned conversation, honouring team
// membership, availability and each agent's open-conversation cap.
func (a *App) autoAssign(ctx context.Context, conv *Conversation) {
	if conv.AssigneeID != "" {
		return
	}
	a.assignTo(ctx, conv, "")
}

// reassignWaiting hands a leaving agent's conversations to colleagues, if
// the customer is waiting for an answer. Ones nobody can take stay put.
func (a *App) reassignWaiting(ctx context.Context, u *User) {
	rows, err := a.DB.Q(ctx, `SELECT id FROM conversations WHERE assignee_id = ? AND waiting_since > 0 AND status IN `+a.statusesIn(ctx, "open")+` ORDER BY waiting_since LIMIT 100`, u.ID)
	if err != nil {
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		if conv, err := a.getConv(ctx, id); err == nil && conv.AssigneeID == u.ID {
			a.assignTo(ctx, conv, u.ID)
		}
	}
}

// assignTo gives conv to the best available agent other than not.
func (a *App) assignTo(ctx context.Context, conv *Conversation, not string) {
	s := a.Assignment()
	if !s.Enabled || conv.AIActive {
		return
	}
	var candidates []string
	if conv.TeamID != "" {
		var auto int
		if a.DB.Row(ctx, `SELECT auto_assign FROM teams WHERE id = ?`, conv.TeamID).Scan(&auto) != nil || auto == 0 {
			return
		}
		rows, err := a.DB.Q(ctx, `SELECT user_id FROM team_members WHERE team_id = ?`, conv.TeamID)
		if err != nil {
			return
		}
		for rows.Next() {
			var id string
			if rows.Scan(&id) == nil {
				candidates = append(candidates, id)
			}
		}
		rows.Close()
	} else if s.AssignWithoutTeam {
		rows, err := a.DB.Q(ctx, `SELECT id FROM users WHERE is_bot = 0 AND status = 'active'`)
		if err != nil {
			return
		}
		for rows.Next() {
			var id string
			if rows.Scan(&id) == nil {
				candidates = append(candidates, id)
			}
		}
		rows.Close()
	}
	if len(candidates) == 0 {
		return
	}
	online := a.Hub.Online()
	type cand struct {
		id   string
		open int
		last time.Time
	}
	var pool []cand
	for _, id := range candidates {
		if id == not {
			continue
		}
		u, err := a.GetUser(ctx, id)
		if err != nil || u.Status != "active" || u.IsBot || !u.Can("conversations:reply") {
			continue
		}
		if s.OnlyOnline && (!online[id] || u.Availability != "online") {
			continue
		}
		var open int
		_ = a.DB.Row(ctx, `SELECT COUNT(*) FROM conversations WHERE assignee_id = ? AND status IN `+a.statusesIn(ctx, "open", "pending"), id).Scan(&open)
		if u.MaxOpen > 0 && open >= u.MaxOpen {
			continue
		}
		rrMu.Lock()
		last := rrLast[id]
		rrMu.Unlock()
		pool = append(pool, cand{id, open, last})
	}
	if len(pool) == 0 {
		return
	}
	sort.SliceStable(pool, func(i, j int) bool {
		if s.Strategy == "round_robin" {
			return pool[i].last.Before(pool[j].last)
		}
		if pool[i].open != pool[j].open {
			return pool[i].open < pool[j].open
		}
		return pool[i].last.Before(pool[j].last)
	})
	pick := pool[0].id
	rrMu.Lock()
	rrLast[pick] = time.Now()
	rrMu.Unlock()
	_, err := a.UpdateConversation(ctx, nil, Actor{Type: "system", Name: "Auto-assignment"}, conv.ID, ConvUpdate{AssigneeID: &pick})
	if err != nil {
		a.Log.Warn("auto-assign failed", "conversation", conv.ID, "err", err)
	}
}

func jsonUnmarshal(raw json.RawMessage, out any) error { return json.Unmarshal(raw, out) }
