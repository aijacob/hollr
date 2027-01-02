package core

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"time"
)

type ReportFilter struct {
	From    int64
	To      int64
	InboxID string
	TeamID  string
}

type AgentStat struct {
	ID              string  `json:"id"`
	Name            string  `json:"name"`
	Assigned        int     `json:"assigned"`
	Resolved        int     `json:"resolved"`
	Replies         int     `json:"replies"`
	MedianFirstMins float64 `json:"median_first_response_mins"`
	CSATAvg         float64 `json:"csat_avg"`
	CSATCount       int     `json:"csat_count"`
	OpenNow         int     `json:"open_now"`
}

type Report struct {
	From               int64          `json:"from"`
	To                 int64          `json:"to"`
	Created            int            `json:"created"`
	Resolved           int            `json:"resolved"`
	Reopened           int            `json:"reopened"`
	OpenNow            int            `json:"open_now"`
	PendingNow         int            `json:"pending_now"`
	UnassignedNow      int            `json:"unassigned_now"`
	MedianFirstMins    float64        `json:"median_first_response_mins"`
	P90FirstMins       float64        `json:"p90_first_response_mins"`
	MedianResolveHours float64        `json:"median_resolution_hours"`
	CSATAvg            float64        `json:"csat_avg"`
	CSATCount          int            `json:"csat_count"`
	CSATSent           int            `json:"csat_sent"`
	CSATDist           [5]int         `json:"csat_distribution"`
	SLATracked         int            `json:"sla_tracked"`
	SLABreached        int            `json:"sla_breached"`
	AIResolved         int            `json:"ai_resolved"`
	AIReplies          int            `json:"ai_replies"`
	Daily              []DayPoint     `json:"daily"`
	ByChannel          map[string]int `json:"by_channel"`
	TopTags            []TagCount     `json:"top_tags"`
	Agents             []AgentStat    `json:"agents"`
	Heatmap            [7][24]int     `json:"heatmap"`
	RecentCSAT         []CSATRow      `json:"recent_csat"`
}

type DayPoint struct {
	Day      string `json:"day"`
	Created  int    `json:"created"`
	Resolved int    `json:"resolved"`
}

type TagCount struct {
	Tag   string `json:"tag"`
	Count int    `json:"count"`
}

type CSATRow struct {
	Number      int64  `json:"number"`
	ConvID      string `json:"conversation_id"`
	Rating      int    `json:"rating"`
	Comment     string `json:"comment"`
	Agent       string `json:"agent"`
	Contact     string `json:"contact"`
	RespondedAt int64  `json:"responded_at"`
}

func percentile(vals []float64, p float64) float64 {
	if len(vals) == 0 {
		return 0
	}
	sort.Float64s(vals)
	idx := int(float64(len(vals)-1) * p)
	return vals[idx]
}

func (a *App) Report(ctx context.Context, f ReportFilter) (*Report, error) {
	if f.To == 0 {
		f.To = time.Now().UnixMilli() + 1 // the end is exclusive
	}
	if f.From == 0 {
		f.From = time.UnixMilli(f.To).AddDate(0, 0, -30).UnixMilli()
	}
	r := &Report{From: f.From, To: f.To, ByChannel: map[string]int{}, TopTags: []TagCount{}, Agents: []AgentStat{}, RecentCSAT: []CSATRow{}}

	scope := ``
	var sargs []any
	if f.InboxID != "" {
		scope += ` AND c.inbox_id = ?`
		sargs = append(sargs, f.InboxID)
	}
	if f.TeamID != "" {
		scope += ` AND c.team_id = ?`
		sargs = append(sargs, f.TeamID)
	}
	inRange := func(col string) (string, []any) {
		return ` AND ` + col + ` >= ? AND ` + col + ` < ?` + scope, append([]any{f.From, f.To}, sargs...)
	}

	// Every number comes from a query that can fail. A failure is reported as
	// one; a zero that only means "the query broke" would mislead.
	var failed error
	one := func(q string, args []any, dest ...any) {
		if failed == nil {
			failed = a.DB.Row(ctx, q, args...).Scan(dest...)
		}
	}
	each := func(q string, args []any, scan func(rows *sql.Rows) error) {
		if failed != nil {
			return
		}
		rows, err := a.DB.Q(ctx, q, args...)
		if err != nil {
			failed = err
			return
		}
		defer rows.Close()
		for rows.Next() {
			if failed = scan(rows); failed != nil {
				return
			}
		}
		failed = rows.Err()
	}

	w, args := inRange("c.created_at")
	one(`SELECT COUNT(*) FROM conversations c WHERE 1=1`+w, args, &r.Created)
	// Resolutions are counted from their history, so a conversation that was
	// reopened later still counts for the day it was resolved.
	w, args = inRange("s.resolved_at")
	one(`SELECT COUNT(DISTINCT s.conversation_id) FROM resolutions s JOIN conversations c ON c.id = s.conversation_id WHERE 1=1`+w, args, &r.Resolved)
	w, args = inRange("s.reopened_at")
	one(`SELECT COUNT(*) FROM resolutions s JOIN conversations c ON c.id = s.conversation_id WHERE s.reopened_at > 0`+w, args, &r.Reopened)
	one(`SELECT
		COALESCE(SUM(CASE WHEN c.status IN `+a.statusesIn(ctx, "open")+` THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN c.status IN `+a.statusesIn(ctx, "pending")+` THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN c.status IN `+a.statusesIn(ctx, "open", "pending")+` AND c.assignee_id IS NULL THEN 1 ELSE 0 END),0)
		FROM conversations c WHERE 1=1`+scope, sargs, &r.OpenNow, &r.PendingNow, &r.UnassignedNow)

	// Response and resolution times. The first response belongs to whoever
	// gave it, not to whoever has the conversation now.
	w, args = inRange("c.created_at")
	var firsts, resolves []float64
	agentFirst := map[string][]float64{}
	each(`SELECT c.created_at, c.first_response_at, c.resolved_at, c.first_responder_id, c.sla_policy_id, c.sla_breached
		FROM conversations c WHERE 1=1`+w, args, func(rows *sql.Rows) error {
		var created, first, resolved int64
		var responder, policy string
		var breached int
		if err := rows.Scan(&created, &first, &resolved, &responder, &policy, &breached); err != nil {
			return err
		}
		if first > 0 {
			mins := float64(first-created) / 60000
			firsts = append(firsts, mins)
			if responder != "" {
				agentFirst[responder] = append(agentFirst[responder], mins)
			}
		}
		if resolved > 0 {
			resolves = append(resolves, float64(resolved-created)/3600000)
		}
		if policy != "" {
			r.SLATracked++
			r.SLABreached += breached
		}
		return nil
	})
	r.MedianFirstMins = percentile(firsts, 0.5)
	r.P90FirstMins = percentile(firsts, 0.9)
	r.MedianResolveHours = percentile(resolves, 0.5)

	// CSAT.
	w, args = inRange("s.created_at")
	one(`SELECT COUNT(*) FROM csat s JOIN conversations c ON c.id = s.conversation_id WHERE 1=1`+w, args, &r.CSATSent)
	w, args = inRange("s.responded_at")
	total := 0
	each(`SELECT s.rating, COUNT(*) FROM csat s JOIN conversations c ON c.id = s.conversation_id
		WHERE s.rating > 0`+w+` GROUP BY s.rating`, args, func(rows *sql.Rows) error {
		var rating, n int
		if err := rows.Scan(&rating, &n); err != nil {
			return err
		}
		if rating >= 1 && rating <= 5 {
			r.CSATDist[rating-1] = n
			r.CSATCount += n
			total += rating * n
		}
		return nil
	})
	if r.CSATCount > 0 {
		r.CSATAvg = float64(total) / float64(r.CSATCount)
	}
	each(`SELECT c.number, c.id, s.rating, s.comment, COALESCE(u.name,''), ct.name, ct.email, s.responded_at
		FROM csat s JOIN conversations c ON c.id = s.conversation_id JOIN contacts ct ON ct.id = c.contact_id
		LEFT JOIN users u ON u.id = s.agent_id WHERE s.rating > 0`+w+` ORDER BY s.responded_at DESC LIMIT 12`, args, func(rows *sql.Rows) error {
		var row CSATRow
		var name, email string
		if err := rows.Scan(&row.Number, &row.ConvID, &row.Rating, &row.Comment, &row.Agent, &name, &email, &row.RespondedAt); err != nil {
			return err
		}
		row.Contact = orDefault(name, email)
		r.RecentCSAT = append(r.RecentCSAT, row)
		return nil
	})

	// Daily series.
	loc := a.Location()
	days := map[string]*DayPoint{}
	var order []string
	start := time.UnixMilli(f.From).In(loc)
	lastDay := time.UnixMilli(f.To).In(loc).Format("2006-01-02")
	for t := time.Date(start.Year(), start.Month(), start.Day(), 12, 0, 0, 0, loc); t.Format("2006-01-02") <= lastDay; t = t.AddDate(0, 0, 1) {
		k := t.Format("2006-01-02")
		days[k] = &DayPoint{Day: k}
		order = append(order, k)
	}
	w, args = inRange("c.created_at")
	each(`SELECT c.created_at, i.channel FROM conversations c JOIN inboxes i ON i.id = c.inbox_id WHERE 1=1`+w, args, func(rows *sql.Rows) error {
		var ts int64
		var ch string
		if err := rows.Scan(&ts, &ch); err != nil {
			return err
		}
		if d := days[time.UnixMilli(ts).In(loc).Format("2006-01-02")]; d != nil {
			d.Created++
		}
		r.ByChannel[ch]++
		return nil
	})
	w, args = inRange("s.resolved_at")
	each(`SELECT s.resolved_at FROM resolutions s JOIN conversations c ON c.id = s.conversation_id WHERE 1=1`+w, args, func(rows *sql.Rows) error {
		var ts int64
		if err := rows.Scan(&ts); err != nil {
			return err
		}
		if d := days[time.UnixMilli(ts).In(loc).Format("2006-01-02")]; d != nil {
			d.Resolved++
		}
		return nil
	})
	r.Daily = []DayPoint{}
	for _, k := range order {
		r.Daily = append(r.Daily, *days[k])
	}

	// Tags.
	w, args = inRange("c.created_at")
	each(`SELECT t.tag, COUNT(*) AS n FROM conversation_tags t JOIN conversations c ON c.id = t.conversation_id
		WHERE 1=1`+w+` GROUP BY t.tag ORDER BY n DESC LIMIT 10`, args, func(rows *sql.Rows) error {
		var tc TagCount
		err := rows.Scan(&tc.Tag, &tc.Count)
		r.TopTags = append(r.TopTags, tc)
		return err
	})

	// Heatmap of incoming messages by weekday and hour.
	w, args = inRange("m.created_at")
	each(`SELECT m.created_at FROM messages m JOIN conversations c ON c.id = m.conversation_id
		WHERE m.kind = 'incoming'`+w+` LIMIT 50000`, args, func(rows *sql.Rows) error {
		var ts int64
		err := rows.Scan(&ts)
		t := time.UnixMilli(ts).In(loc)
		r.Heatmap[t.Weekday()][t.Hour()]++
		return err
	})

	// AI. "Resolved by AI alone" means the assistant answered, nobody on the
	// team did, and it never had to hand over.
	w, args = inRange("m.created_at")
	one(`SELECT COUNT(*) FROM messages m JOIN conversations c ON c.id = m.conversation_id
		WHERE m.kind = 'outgoing' AND m.sender_type = 'bot'`+w, args, &r.AIReplies)
	w, args = inRange("c.resolved_at")
	one(`SELECT COUNT(*) FROM conversations c WHERE c.resolved_at > 0 AND c.ai_handoff_at = 0`+w+`
		AND EXISTS (SELECT 1 FROM messages m WHERE m.conversation_id = c.id AND m.sender_type = 'bot' AND m.kind = 'outgoing')
		AND NOT EXISTS (SELECT 1 FROM messages m WHERE m.conversation_id = c.id AND m.sender_type = 'agent' AND m.kind = 'outgoing')`, args, &r.AIResolved)

	// Agents.
	users, err := a.ListUsers(ctx, false)
	if err != nil {
		return nil, err
	}
	active := a.statusesIn(ctx, "open", "pending")
	for _, u := range users {
		s := AgentStat{ID: u.ID, Name: u.Name}
		mine := func(args []any) []any { return append([]any{u.ID}, args...) }
		w, args = inRange("c.created_at")
		one(`SELECT COUNT(*) FROM conversations c WHERE c.assignee_id = ?`+w, mine(args), &s.Assigned)
		w, args = inRange("s.resolved_at")
		one(`SELECT COUNT(DISTINCT s.conversation_id) FROM resolutions s JOIN conversations c ON c.id = s.conversation_id WHERE s.agent_id = ?`+w, mine(args), &s.Resolved)
		w, args = inRange("m.created_at")
		one(`SELECT COUNT(*) FROM messages m JOIN conversations c ON c.id = m.conversation_id
			WHERE m.kind = 'outgoing' AND m.sender_id = ?`+w, mine(args), &s.Replies)
		w, args = inRange("s.responded_at")
		var sum float64
		one(`SELECT COALESCE(SUM(s.rating),0), COUNT(*) FROM csat s JOIN conversations c ON c.id = s.conversation_id
			WHERE s.rating > 0 AND s.agent_id = ?`+w, mine(args), &sum, &s.CSATCount)
		if s.CSATCount > 0 {
			s.CSATAvg = sum / float64(s.CSATCount)
		}
		one(`SELECT COUNT(*) FROM conversations c WHERE c.assignee_id = ? AND c.status IN `+active+scope, mine(sargs), &s.OpenNow)
		s.MedianFirstMins = percentile(agentFirst[u.ID], 0.5)
		r.Agents = append(r.Agents, s)
	}
	if failed != nil {
		return nil, fmt.Errorf("report: %w", failed)
	}
	sort.Slice(r.Agents, func(i, j int) bool { return r.Agents[i].Resolved > r.Agents[j].Resolved })
	return r, nil
}
