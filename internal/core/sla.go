package core

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

type SLAPolicy struct {
	FirstResponseMins int      `json:"first_response_mins"`
	ResolutionMins    int      `json:"resolution_mins"`
	BusinessHoursID   string   `json:"business_hours_id"`
	InboxIDs          []string `json:"inbox_ids"`
	Priorities        []string `json:"priorities"`
	Channels          []string `json:"channels"`
	WarnBeforeMins    int      `json:"warn_before_mins"`
}

type BusinessHours struct {
	Timezone   string                `json:"timezone"`
	AlwaysOpen bool                  `json:"always_open"`
	Days       map[string][]TimeSpan `json:"days"`     // mon..sun
	Holidays   []string              `json:"holidays"` // YYYY-MM-DD
}

type TimeSpan struct {
	Start string `json:"start"` // 09:00
	End   string `json:"end"`   // 18:00
}

var dayKeys = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

func (bh *BusinessHours) loc() *time.Location {
	if l, err := time.LoadLocation(bh.Timezone); err == nil {
		return l
	}
	return time.UTC
}

func parseHM(s string) (int, bool) {
	var h, m int
	if _, err := fmt.Sscanf(s, "%d:%d", &h, &m); err != nil || h < 0 || h > 24 || m < 0 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}

// openSpans returns the open intervals for the calendar day containing t.
func (bh *BusinessHours) openSpans(t time.Time) [][2]time.Time {
	day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
	if slices.Contains(bh.Holidays, day.Format("2006-01-02")) {
		return nil
	}
	var out [][2]time.Time
	for _, sp := range bh.Days[dayKeys[day.Weekday()]] {
		s, ok1 := parseHM(sp.Start)
		e, ok2 := parseHM(sp.End)
		if !ok1 || !ok2 || e <= s {
			continue
		}
		out = append(out, [2]time.Time{day.Add(time.Duration(s) * time.Minute), day.Add(time.Duration(e) * time.Minute)})
	}
	return out
}

func (bh *BusinessHours) IsOpen(t time.Time) bool {
	if bh.AlwaysOpen {
		return true
	}
	t = t.In(bh.loc())
	for _, sp := range bh.openSpans(t) {
		if !t.Before(sp[0]) && t.Before(sp[1]) {
			return true
		}
	}
	return false
}

// AddBusinessMinutes moves forward from start, counting only open time.
func (bh *BusinessHours) AddBusinessMinutes(start time.Time, mins int) time.Time {
	if bh == nil || bh.AlwaysOpen || len(bh.Days) == 0 {
		return start.Add(time.Duration(mins) * time.Minute)
	}
	remaining := time.Duration(mins) * time.Minute
	cur := start.In(bh.loc())
	for i := 0; i < 400 && remaining > 0; i++ {
		for _, sp := range bh.openSpans(cur) {
			if !cur.Before(sp[1]) {
				continue
			}
			from := cur
			if from.Before(sp[0]) {
				from = sp[0]
			}
			avail := sp[1].Sub(from)
			if avail >= remaining {
				return from.Add(remaining)
			}
			remaining -= avail
			cur = sp[1]
		}
		y, m, d := cur.Date()
		cur = time.Date(y, m, d+1, 0, 0, 0, 0, cur.Location())
	}
	return start.Add(time.Duration(mins) * time.Minute) // never-open schedule: fall back to wall clock
}

func (a *App) businessHours(ctx context.Context, id string) *BusinessHours {
	for _, b := range typedConfig[BusinessHours](a, ctx, "business_hours") {
		if id == "" || b.Item.ID == id {
			bh := b.Data
			return &bh
		}
	}
	return nil
}

// InBusinessHours reports whether the given schedule (or the first one) is
// open. With no schedules configured, the team is treated as always open.
func (a *App) InBusinessHours(ctx context.Context, id string, t time.Time) bool {
	bh := a.businessHours(ctx, id)
	if bh == nil {
		return true
	}
	return bh.IsOpen(t)
}

func (p SLAPolicy) applies(c *Conversation) bool {
	if len(p.InboxIDs) > 0 && !slices.Contains(p.InboxIDs, c.InboxID) {
		return false
	}
	if len(p.Priorities) > 0 && !slices.Contains(p.Priorities, c.Priority) {
		return false
	}
	if len(p.Channels) > 0 && !slices.Contains(p.Channels, c.Channel) {
		return false
	}
	return true
}

// applySLA (re)computes the SLA targets for a conversation.
// applySLA picks the policy for conv and sets its due times. restart starts
// the resolution clock now (a reopened conversation) and clears an earlier
// breach; otherwise the clock keeps its start (creation or the last reopen)
// and a recorded breach stays recorded.
func (a *App) applySLA(ctx context.Context, conv *Conversation, restart bool) {
	var policyID string
	var first, resolve int64
	started := conv.CreatedAt
	if restart {
		started = time.Now().UnixMilli()
		_, _ = a.DB.X(ctx, `UPDATE conversations SET sla_started_at = ? WHERE id = ?`, started, conv.ID)
	} else {
		var s int64
		if a.DB.Row(ctx, `SELECT sla_started_at FROM conversations WHERE id = ?`, conv.ID).Scan(&s) == nil && s > 0 {
			started = s
		}
	}
	for _, p := range typedConfig[SLAPolicy](a, ctx, "sla") {
		if !p.Data.applies(conv) {
			continue
		}
		policyID = p.Item.ID
		bh := a.businessHours(ctx, p.Data.BusinessHoursID)
		now := time.Now()
		if p.Data.FirstResponseMins > 0 && conv.FirstResponseAt == 0 {
			start := time.UnixMilli(conv.CreatedAt)
			if conv.WaitingSince > 0 {
				start = time.UnixMilli(conv.WaitingSince)
			}
			if start.After(now) {
				start = now
			}
			first = bh.AddBusinessMinutes(start, p.Data.FirstResponseMins).UnixMilli()
		}
		if p.Data.ResolutionMins > 0 {
			resolve = bh.AddBusinessMinutes(time.UnixMilli(started), p.Data.ResolutionMins).UnixMilli()
		}
		break
	}
	q := `UPDATE conversations SET sla_policy_id = ?, sla_first_due = ?, sla_resolve_due = ? WHERE id = ?`
	if restart {
		q = `UPDATE conversations SET sla_policy_id = ?, sla_first_due = ?, sla_resolve_due = ?, sla_breached = 0 WHERE id = ?`
	}
	_, _ = a.DB.X(ctx, q, policyID, first, resolve, conv.ID)
}

// recordLateAnswer and recordLateResolve catch targets missed between two
// sweeps: the answer or resolution came late, but before the next check.
func (a *App) recordLateAnswer(ctx context.Context, conv *Conversation, at int64) {
	if conv.FirstResponseAt == 0 && conv.SLAFirstDue > 0 && at > conv.SLAFirstDue {
		a.recordBreach(ctx, conv, "first response")
	}
}

func (a *App) recordLateResolve(ctx context.Context, conv *Conversation, at int64) {
	switch {
	case conv.FirstResponseAt == 0 && conv.SLAFirstDue > 0 && at > conv.SLAFirstDue:
		a.recordBreach(ctx, conv, "first response")
	case conv.SLAResolveDue > 0 && at > conv.SLAResolveDue:
		a.recordBreach(ctx, conv, "resolution")
	}
}

// recordBreach marks a missed target once and reports whether it was new.
func (a *App) recordBreach(ctx context.Context, conv *Conversation, what string) bool {
	res, err := a.DB.X(ctx, `UPDATE conversations SET sla_breached = 1 WHERE id = ? AND sla_breached = 0 AND sla_policy_id <> ''`, conv.ID)
	if err != nil {
		return false
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false
	}
	a.addActivity(ctx, conv, Actor{Type: "system", Name: "SLA"}, "Missed the "+what+" target")
	return true
}

var (
	slaWarnMu sync.Mutex
	slaWarned = map[string]int64{} // "conv:due" -> due, pruned once due is long past
)

func (a *App) checkSLAs(ctx context.Context) {
	now := time.Now().UnixMilli()
	rows, err := a.DB.Q(ctx, `SELECT id, sla_policy_id, sla_first_due, sla_resolve_due, first_response_at FROM conversations
		WHERE status IN `+a.statusesIn(ctx, "open", "pending")+` AND sla_breached = 0 AND sla_policy_id <> '' AND (sla_first_due > 0 OR sla_resolve_due > 0)`)
	if err != nil {
		return
	}
	type row struct {
		id, policy             string
		first, resolve, firstR int64
	}
	var items []row
	for rows.Next() {
		var r row
		if rows.Scan(&r.id, &r.policy, &r.first, &r.resolve, &r.firstR) == nil {
			items = append(items, r)
		}
	}
	rows.Close()
	policies := map[string]SLAPolicy{}
	for _, p := range typedConfig[SLAPolicy](a, ctx, "sla") {
		policies[p.Item.ID] = p.Data
	}
	for _, r := range items {
		var what string
		switch {
		case r.firstR == 0 && r.first > 0 && r.first < now:
			what = "first response"
		case r.resolve > 0 && r.resolve < now:
			what = "resolution"
		}
		if what == "" {
			// Warn ahead of a breach, once per target.
			warn := int64(policies[r.policy].WarnBeforeMins) * 60000
			if warn > 0 {
				due := r.resolve
				if r.firstR == 0 && r.first > 0 {
					due = r.first
				}
				key := fmt.Sprintf("%s:%d", r.id, due)
				slaWarnMu.Lock()
				_, seen := slaWarned[key]
				if !seen && due > 0 && due-now < warn {
					slaWarned[key] = due
				}
				for k, d := range slaWarned {
					if d < now-24*3600*1000 {
						delete(slaWarned, k)
					}
				}
				slaWarnMu.Unlock()
				if !seen && due > 0 && due-now < warn {
					if conv, err := a.getConv(ctx, r.id); err == nil {
						a.Notify(ctx, conv.AssigneeID, "sla", fmt.Sprintf("#%d is close to its SLA", conv.Number), conv.Subject, conv.ID)
					}
				}
			}
			continue
		}
		conv, err := a.getConv(ctx, r.id)
		if err != nil || !a.recordBreach(ctx, conv, what) {
			continue
		}
		conv.SLABreached = true
		if conv.AssigneeID != "" {
			a.Notify(ctx, conv.AssigneeID, "sla", fmt.Sprintf("SLA missed on #%d", conv.Number), strings.ToUpper(what[:1])+what[1:]+" target passed", conv.ID)
		}
		a.emit(ctx, "conversation.updated", conv, nil, map[string]any{"sla_breached": what})
	}
}
