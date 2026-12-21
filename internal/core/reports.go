package core

import (
	"context"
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
		f.To = time.Now().UnixMilli()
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

	w, args := inRange("c.created_at")
	_ = a.DB.Row(ctx, `SELECT COUNT(*) FROM conversations c WHERE 1=1`+w, args...).Scan(&r.Created)
	w, args = inRange("c.resolved_at")
	_ = a.DB.Row(ctx, `SELECT COUNT(*) FROM conversations c WHERE c.resolved_at > 0`+w, args...).Scan(&r.Resolved)
	_ = a.DB.Row(ctx, `SELECT
		COALESCE(SUM(CASE WHEN c.status IN `+a.statusesIn(ctx, "open")+` THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN c.status IN `+a.statusesIn(ctx, "pending")+` THEN 1 ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN c.status IN `+a.statusesIn(ctx, "open", "pending")+` AND c.assignee_id IS NULL THEN 1 ELSE 0 END),0)
		FROM conversations c WHERE 1=1`+scope, sargs...).Scan(&r.OpenNow, &r.PendingNow, &r.UnassignedNow)

	// Response and resolution times.
	w, args = inRange("c.created_at")
	rows, err := a.DB.Q(ctx, `SELECT c.created_at, c.first_response_at, c.resolved_at, COALESCE(c.assignee_id,''), c.sla_policy_id, c.sla_breached
		FROM conversations c WHERE 1=1`+w, args...)
	if err != nil {
		return nil, err
	}
	var firsts, resolves []float64
	agentFirst := map[string][]float64{}
	for rows.Next() {
		var created, first, resolved int64
		var assignee, policy string
		var breached int
		if rows.Scan(&created, &first, &resolved, &assignee, &policy, &breached) != nil {
			continue
		}
		if first > 0 {
			mins := float64(first-created) / 60000
			firsts = append(firsts, mins)
			if assignee != "" {
				agentFirst[assignee] = append(agentFirst[assignee], mins)
			}
		}
		if resolved > 0 {
			resolves = append(resolves, float64(resolved-created)/3600000)
		}
		if policy != "" {
			r.SLATracked++
			r.SLABreached += breached
		}
	}
	rows.Close()
	r.MedianFirstMins = percentile(firsts, 0.5)
	r.P90FirstMins = percentile(firsts, 0.9)
	r.MedianResolveHours = percentile(resolves, 0.5)

	// CSAT.
	w, args = inRange("s.created_at")
	_ = a.DB.Row(ctx, `SELECT COUNT(*) FROM csat s JOIN conversations c ON c.id = s.conversation_id WHERE 1=1`+w, args...).Scan(&r.CSATSent)
	w, args = inRange("s.responded_at")
	crow, err := a.DB.Q(ctx, `SELECT s.rating, COUNT(*) FROM csat s JOIN conversations c ON c.id = s.conversation_id
		WHERE s.rating > 0`+w+` GROUP BY s.rating`, args...)
	if err == nil {
		total := 0
		for crow.Next() {
			var rating, n int
			if crow.Scan(&rating, &n) == nil && rating >= 1 && rating <= 5 {
				r.CSATDist[rating-1] = n
				r.CSATCount += n
				total += rating * n
			}
		}
		crow.Close()
		if r.CSATCount > 0 {
			r.CSATAvg = float64(total) / float64(r.CSATCount)
		}
	}
	rc, err := a.DB.Q(ctx, `SELECT c.number, c.id, s.rating, s.comment, COALESCE(u.name,''), ct.name, ct.email, s.responded_at
		FROM csat s JOIN conversations c ON c.id = s.conversation_id JOIN contacts ct ON ct.id = c.contact_id
		LEFT JOIN users u ON u.id = s.agent_id WHERE s.rating > 0`+w+` ORDER BY s.responded_at DESC LIMIT 12`, args...)
	if err == nil {
		for rc.Next() {
			var row CSATRow
			var name, email string
			if rc.Scan(&row.Number, &row.ConvID, &row.Rating, &row.Comment, &row.Agent, &name, &email, &row.RespondedAt) == nil {
				row.Contact = name
				if row.Contact == "" {
					row.Contact = email
				}
				r.RecentCSAT = append(r.RecentCSAT, row)
			}
		}
		rc.Close()
	}

	// Daily series.
	loc := a.Location()
	days := map[string]*DayPoint{}
	var order []string
	start := time.UnixMilli(f.From).In(loc)
	end := time.UnixMilli(f.To).In(loc)
	lastDay := end.Format("2006-01-02")
	for t := time.Date(start.Year(), start.Month(), start.Day(), 12, 0, 0, 0, loc); t.Format("2006-01-02") <= lastDay; t = t.AddDate(0, 0, 1) {
		k := t.Format("2006-01-02")
		days[k] = &DayPoint{Day: k}
		order = append(order, k)
	}
	w, args = inRange("c.created_at")
	if dr, err := a.DB.Q(ctx, `SELECT c.created_at, c.channel_hint FROM (SELECT c.created_at, i.channel AS channel_hint, c.inbox_id, c.team_id
		FROM conversations c JOIN inboxes i ON i.id = c.inbox_id) c WHERE 1=1`+w, args...); err == nil {
		for dr.Next() {
			var ts int64
			var ch string
			if dr.Scan(&ts, &ch) == nil {
				if d := days[time.UnixMilli(ts).In(loc).Format("2006-01-02")]; d != nil {
					d.Created++
				}
				r.ByChannel[ch]++
			}
		}
		dr.Close()
	}
	w, args = inRange("c.resolved_at")
	if dr, err := a.DB.Q(ctx, `SELECT c.resolved_at FROM conversations c WHERE c.resolved_at > 0`+w, args...); err == nil {
		for dr.Next() {
			var ts int64
			if dr.Scan(&ts) == nil {
				if d := days[time.UnixMilli(ts).In(loc).Format("2006-01-02")]; d != nil {
					d.Resolved++
				}
			}
		}
		dr.Close()
	}
	for _, k := range order {
		r.Daily = append(r.Daily, *days[k])
	}

	// Tags.
	w, args = inRange("c.created_at")
	if tr, err := a.DB.Q(ctx, `SELECT t.tag, COUNT(*) AS n FROM conversation_tags t JOIN conversations c ON c.id = t.conversation_id
		WHERE 1=1`+w+` GROUP BY t.tag ORDER BY n DESC LIMIT 10`, args...); err == nil {
		for tr.Next() {
			var tc TagCount
			if tr.Scan(&tc.Tag, &tc.Count) == nil {
				r.TopTags = append(r.TopTags, tc)
			}
		}
		tr.Close()
	}

	// Heatmap of incoming messages by weekday and hour.
	w, args = inRange("m.created_at")
	if hr, err := a.DB.Q(ctx, `SELECT m.created_at FROM messages m JOIN conversations c ON c.id = m.conversation_id
		WHERE m.kind = 'incoming'`+w+` LIMIT 50000`, args...); err == nil {
		for hr.Next() {
			var ts int64
			if hr.Scan(&ts) == nil {
				t := time.UnixMilli(ts).In(loc)
				r.Heatmap[t.Weekday()][t.Hour()]++
			}
		}
		hr.Close()
	}

	// AI.
	w, args = inRange("m.created_at")
	_ = a.DB.Row(ctx, `SELECT COUNT(*) FROM messages m JOIN conversations c ON c.id = m.conversation_id
		WHERE m.kind = 'outgoing' AND m.sender_type = 'bot'`+w, args...).Scan(&r.AIReplies)
	w, args = inRange("c.resolved_at")
	_ = a.DB.Row(ctx, `SELECT COUNT(*) FROM conversations c WHERE c.resolved_at > 0`+w+`
		AND EXISTS (SELECT 1 FROM messages m WHERE m.conversation_id = c.id AND m.sender_type = 'bot' AND m.kind = 'outgoing')
		AND NOT EXISTS (SELECT 1 FROM messages m WHERE m.conversation_id = c.id AND m.sender_type = 'agent' AND m.kind = 'outgoing')`, args...).Scan(&r.AIResolved)

	// Agents.
	users, _ := a.ListUsers(ctx, false)
	for _, u := range users {
		s := AgentStat{ID: u.ID, Name: u.Name}
		w, args = inRange("c.created_at")
		_ = a.DB.Row(ctx, `SELECT COUNT(*) FROM conversations c WHERE c.assignee_id = ?`+w, append([]any{u.ID}, args...)...).Scan(&s.Assigned)
		w, args = inRange("c.resolved_at")
		_ = a.DB.Row(ctx, `SELECT COUNT(*) FROM conversations c WHERE c.resolved_at > 0 AND c.assignee_id = ?`+w, append([]any{u.ID}, args...)...).Scan(&s.Resolved)
		w, args = inRange("m.created_at")
		_ = a.DB.Row(ctx, `SELECT COUNT(*) FROM messages m JOIN conversations c ON c.id = m.conversation_id
			WHERE m.kind = 'outgoing' AND m.sender_id = ?`+w, append([]any{u.ID}, args...)...).Scan(&s.Replies)
		w, args = inRange("s.responded_at")
		var sum float64
		_ = a.DB.Row(ctx, `SELECT COALESCE(SUM(s.rating),0), COUNT(*) FROM csat s JOIN conversations c ON c.id = s.conversation_id
			WHERE s.rating > 0 AND s.agent_id = ?`+w, append([]any{u.ID}, args...)...).Scan(&sum, &s.CSATCount)
		if s.CSATCount > 0 {
			s.CSATAvg = sum / float64(s.CSATCount)
		}
		_ = a.DB.Row(ctx, `SELECT COUNT(*) FROM conversations c WHERE c.assignee_id = ? AND c.status IN `+a.statusesIn(ctx, "open", "pending")+scope,
			append([]any{u.ID}, sargs...)...).Scan(&s.OpenNow)
		s.MedianFirstMins = percentile(agentFirst[u.ID], 0.5)
		r.Agents = append(r.Agents, s)
	}
	sort.Slice(r.Agents, func(i, j int) bool { return r.Agents[i].Resolved > r.Agents[j].Resolved })
	return r, nil
}
