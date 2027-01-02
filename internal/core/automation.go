package core

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aijacob/hollr/internal/db"
)

// Automation rules run when conversations are created, receive a customer
// message or change. Each rule has conditions and actions.
type Automation struct {
	Event          string      `json:"event"` // conversation.created, message.incoming, conversation.updated
	Match          string      `json:"match"` // all or any
	Conditions     []Condition `json:"conditions"`
	Actions        []Action    `json:"actions"`
	StopProcessing bool        `json:"stop_processing"`
}

type Condition struct {
	Field string `json:"field"`
	Op    string `json:"op"`
	Value string `json:"value"`
}

type Action struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

var AutomationFields = []string{
	"status", "priority", "inbox_id", "channel", "team_id", "assignee_id", "tags", "subject", "message", "language",
	"contact.email", "contact.name", "contact.phone", "business_hours", "attributes.*", "contact.attributes.*",
}

var AutomationActions = []string{
	"assign_agent", "assign_team", "set_priority", "set_status", "add_tag", "remove_tag", "add_note", "send_reply",
	"set_attribute", "snooze_hours", "notify_agent", "ai_handoff", "ai_takeover",
}

func (a *App) runAutomations(ctx context.Context, event string, conv *Conversation, msg *Message, changes map[string]any) {
	trigger := event
	if event == "message.created" {
		if msg == nil || msg.Kind != "incoming" {
			return
		}
		trigger = "message.incoming"
	}
	rules := typedConfig[Automation](a, ctx, "automation")
	if len(rules) == 0 {
		return
	}
	var contact *Contact
	for _, r := range rules {
		if r.Data.Event != trigger {
			continue
		}
		if contact == nil {
			contact, _ = a.GetContact(ctx, conv.Contact.ID)
			if contact == nil {
				return
			}
		}
		if !a.matches(ctx, r.Data, conv, contact, msg) {
			continue
		}
		actor := Actor{Type: "system", ID: r.Item.ID, Name: "Automation “" + r.Item.Name + "”"}
		for _, act := range r.Data.Actions {
			if err := a.runAction(ctx, nil, actor, conv, act); err != nil {
				a.Log.Warn("automation action failed", "rule", r.Item.Name, "action", act.Type, "err", err)
			}
			if fresh, err := a.getConv(ctx, conv.ID); err == nil {
				conv = fresh
			}
		}
		if r.Data.StopProcessing {
			return
		}
	}
}

func (a *App) matches(ctx context.Context, r Automation, conv *Conversation, contact *Contact, msg *Message) bool {
	if len(r.Conditions) == 0 {
		return true
	}
	any := r.Match == "any"
	for _, c := range r.Conditions {
		ok := a.evalCondition(ctx, c, conv, contact, msg)
		if any && ok {
			return true
		}
		if !any && !ok {
			return false
		}
	}
	return !any
}

func (a *App) fieldValue(ctx context.Context, field string, conv *Conversation, contact *Contact, msg *Message) (string, []string) {
	switch field {
	case "status":
		return conv.Status, nil
	case "priority":
		return conv.Priority, nil
	case "inbox_id":
		return conv.InboxID, nil
	case "channel":
		return conv.Channel, nil
	case "team_id":
		return conv.TeamID, nil
	case "assignee_id":
		return conv.AssigneeID, nil
	case "tags":
		return strings.Join(conv.Tags, ","), conv.Tags
	case "subject":
		return conv.Subject, nil
	case "message":
		if msg != nil {
			if msg.ContentType == "html" {
				return stripHTML(msg.Content), nil
			}
			return msg.Content, nil
		}
		return "", nil
	case "language":
		return conv.Language, nil
	case "contact.email":
		return contact.Email, nil
	case "contact.name":
		return contact.Name, nil
	case "contact.phone":
		return contact.Phone, nil
	case "business_hours":
		if a.InBusinessHours(ctx, "", time.Now()) {
			return "open", nil
		}
		return "closed", nil
	}
	if k, ok := strings.CutPrefix(field, "contact.attributes."); ok {
		return fmt.Sprint(orEmpty(contact.Attributes[k])), nil
	}
	if k, ok := strings.CutPrefix(field, "attributes."); ok {
		return fmt.Sprint(orEmpty(conv.Attributes[k])), nil
	}
	return "", nil
}

func orEmpty(v any) any {
	if v == nil {
		return ""
	}
	return v
}

func (a *App) evalCondition(ctx context.Context, c Condition, conv *Conversation, contact *Contact, msg *Message) bool {
	val, list := a.fieldValue(ctx, c.Field, conv, contact, msg)
	lv, lw := strings.ToLower(val), strings.ToLower(strings.TrimSpace(c.Value))
	split := func() []string {
		var out []string
		for _, p := range strings.Split(lw, ",") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
		return out
	}
	switch c.Op {
	case "eq":
		if list != nil {
			return slices.Contains(list, lw)
		}
		return lv == lw
	case "neq":
		if list != nil {
			return !slices.Contains(list, lw)
		}
		return lv != lw
	case "contains":
		return strings.Contains(lv, lw)
	case "not_contains":
		return !strings.Contains(lv, lw)
	case "contains_any":
		for _, w := range split() {
			if strings.Contains(lv, w) {
				return true
			}
		}
		return false
	case "starts_with":
		return strings.HasPrefix(lv, lw)
	case "ends_with":
		return strings.HasSuffix(lv, lw)
	case "in":
		return slices.Contains(split(), lv)
	case "not_in":
		return !slices.Contains(split(), lv)
	case "is_set":
		return strings.TrimSpace(val) != ""
	case "is_not_set":
		return strings.TrimSpace(val) == ""
	case "gt", "lt":
		x, err1 := strconv.ParseFloat(val, 64)
		y, err2 := strconv.ParseFloat(c.Value, 64)
		if err1 != nil || err2 != nil {
			return false
		}
		if c.Op == "gt" {
			return x > y
		}
		return x < y
	case "matches":
		re, err := regexp.Compile("(?i)" + c.Value)
		return err == nil && re.MatchString(val)
	}
	return false
}

// runAction applies one automation or macro action. u is the agent applying a
// macro, or nil for automation rules; every change goes through
// UpdateConversation as u so a macro can never do more than its user could by
// hand.
func (a *App) runAction(ctx context.Context, u *User, actor Actor, conv *Conversation, act Action) error {
	v := strings.TrimSpace(act.Value)
	switch act.Type {
	case "assign_agent":
		if v == "auto" || v == "round_robin" {
			if u != nil && !u.Can("conversations:assign") {
				return ErrForbidden
			}
			a.autoAssign(ctx, conv)
			return nil
		}
		_, err := a.UpdateConversation(ctx, u, actor, conv.ID, ConvUpdate{AssigneeID: &v})
		return err
	case "assign_team":
		_, err := a.UpdateConversation(ctx, u, actor, conv.ID, ConvUpdate{TeamID: &v})
		if err == nil {
			if fresh, err := a.getConv(ctx, conv.ID); err == nil && fresh.AssigneeID == "" {
				a.autoAssign(ctx, fresh)
			}
		}
		return err
	case "set_priority":
		_, err := a.UpdateConversation(ctx, u, actor, conv.ID, ConvUpdate{Priority: &v})
		return err
	case "set_status":
		_, err := a.UpdateConversation(ctx, u, actor, conv.ID, ConvUpdate{Status: &v})
		return err
	case "add_tag":
		_, err := a.UpdateConversation(ctx, u, actor, conv.ID, ConvUpdate{AddTags: strings.Split(v, ",")})
		return err
	case "remove_tag":
		_, err := a.UpdateConversation(ctx, u, actor, conv.ID, ConvUpdate{RemoveTags: strings.Split(v, ",")})
		return err
	case "set_attribute":
		k, val, ok := strings.Cut(v, "=")
		if !ok {
			return Invalid("set_attribute expects key=value")
		}
		_, err := a.UpdateConversation(ctx, u, actor, conv.ID, ConvUpdate{Attributes: map[string]any{strings.TrimSpace(k): strings.TrimSpace(val)}})
		return err
	case "snooze_hours":
		h, err := strconv.ParseFloat(v, 64)
		if err != nil || h <= 0 {
			return Invalid("snooze_hours expects a number")
		}
		until := time.Now().Add(time.Duration(h * float64(time.Hour))).UnixMilli()
		st := "snoozed"
		_, err = a.UpdateConversation(ctx, u, actor, conv.ID, ConvUpdate{Status: &st, SnoozedUntil: &until})
		return err
	case "add_note":
		_, err := a.addMessage(ctx, conv, Message{Kind: "note", SenderType: "system", SenderID: actor.ID, Content: a.renderTemplate(ctx, v, conv)}, nil)
		return err
	case "send_reply":
		// An autoresponder that ignores Auto-Submitted could bounce replies
		// back and forth forever; three automated replies an hour is plenty.
		var recent int
		_ = a.DB.Row(ctx, `SELECT COUNT(*) FROM messages WHERE conversation_id = ? AND kind = 'outgoing' AND sender_type = 'system' AND created_at > ?`,
			conv.ID, time.Now().Add(-time.Hour).UnixMilli()).Scan(&recent)
		if recent >= 3 {
			return Invalid("skipped: this conversation already had %d automated replies in the last hour", recent)
		}
		_, err := a.SystemReply(ctx, conv, a.renderTemplate(ctx, v, conv), "system")
		return err
	case "notify_agent":
		target := v
		if target == "" || target == "assignee" {
			target = conv.AssigneeID
		}
		if u != nil && target != conv.AssigneeID && !u.Can("conversations:assign") {
			return ErrForbidden
		}
		a.notifyIfVisible(ctx, target, conv, "automation", actor.Name, fmt.Sprintf("#%d %s", conv.Number, conv.Subject))
		return nil
	case "ai_handoff":
		t := true
		_, err := a.UpdateConversation(ctx, u, actor, conv.ID, ConvUpdate{AIActive: &t})
		return err
	case "ai_takeover":
		f := false
		_, err := a.UpdateConversation(ctx, u, actor, conv.ID, ConvUpdate{AIActive: &f})
		return err
	}
	return Invalid("unknown action %q", act.Type)
}

// SystemReply sends a customer-visible message that isn't an answer: an
// automation's text, a handoff notice. The customer is still waiting.
func (a *App) SystemReply(ctx context.Context, conv *Conversation, content, senderType string) (*Message, error) {
	return a.systemReply(ctx, conv, content, senderType, false)
}

// systemReply sends a message no agent wrote. answer marks a real answer by
// the AI, which ends the customer's wait and counts as the first response.
func (a *App) systemReply(ctx context.Context, conv *Conversation, content, senderType string, answer bool) (*Message, error) {
	if strings.TrimSpace(content) == "" {
		return nil, nil
	}
	bot := a.BotUser(ctx)
	before, err := a.getConv(ctx, conv.ID)
	if err != nil {
		return nil, err
	}
	m, err := a.storeOutgoing(ctx, conv, Message{SenderType: senderType, SenderID: bot.ID, Content: content}, nil, func(tx *db.Tx, m *Message) error {
		_, err := tx.X(ctx, `UPDATE conversations SET last_message_at = ?, last_preview = ?, updated_at = ?,
			waiting_since = CASE WHEN ? = 1 THEN 0 ELSE waiting_since END,
			first_responder_id = CASE WHEN ? = 1 AND first_response_at = 0 THEN ? ELSE first_responder_id END,
			first_response_at = CASE WHEN ? = 1 AND first_response_at = 0 THEN ? ELSE first_response_at END WHERE id = ?`,
			m.CreatedAt, truncate(content, 140), m.CreatedAt, b2i(answer), b2i(answer), bot.ID, b2i(answer), m.CreatedAt, conv.ID)
		return err
	})
	if err != nil {
		return nil, err
	}
	if answer {
		a.recordLateAnswer(ctx, before, m.CreatedAt)
	}
	if fresh, err := a.getConv(ctx, conv.ID); err == nil {
		conv = fresh
	}
	a.emit(ctx, "message.created", conv, m, nil)
	return m, nil
}

// renderTemplate fills {{contact.name}}-style placeholders in macros and
// automation replies.
func (a *App) renderTemplate(ctx context.Context, tpl string, conv *Conversation) string {
	if !strings.Contains(tpl, "{{") {
		return tpl
	}
	contact, _ := a.GetContact(ctx, conv.Contact.ID)
	first := ""
	if contact != nil {
		first = strings.Fields(contact.DisplayName() + " ")[0]
	}
	repl := map[string]string{
		"{{conversation.number}}":  strconv.FormatInt(conv.Number, 10),
		"{{conversation.subject}}": conv.Subject,
		"{{agent.name}}":           conv.AssigneeName,
		"{{workspace.name}}":       a.General().Name,
		"{{contact.first_name}}":   first,
	}
	if contact != nil {
		repl["{{contact.name}}"] = contact.DisplayName()
		repl["{{contact.email}}"] = contact.Email
		repl["{{contact.phone}}"] = contact.Phone
	}
	out := tpl
	for k, v := range repl {
		out = strings.ReplaceAll(out, k, v)
	}
	return out
}

// ---- macros ----

type Macro struct {
	Content    string   `json:"content"`
	Actions    []Action `json:"actions"`
	Visibility string   `json:"visibility"` // all, team, user
	TeamID     string   `json:"team_id"`
	UserID     string   `json:"user_id"`
	UseCount   int      `json:"use_count"`
}

// MacrosFor lists the macros visible to u.
func (a *App) MacrosFor(ctx context.Context, u *User) ([]ConfigItem, error) {
	items, err := a.ListConfig(ctx, "macro")
	if err != nil {
		return nil, err
	}
	out := []ConfigItem{}
	for _, it := range items {
		var m Macro
		_ = jsonUnmarshal(it.Data, &m)
		if m.visibleTo(u) {
			out = append(out, it)
		}
	}
	return out, nil
}

// macroAllowed applies UpdateConversation's rules to one macro action ahead
// of time, so ApplyMacro can refuse before changing anything.
func macroAllowed(u *User, conv *Conversation, act Action) error {
	v := strings.TrimSpace(act.Value)
	assign := u.Can("conversations:assign")
	switch act.Type {
	case "send_reply", "add_note":
		return nil
	case "assign_agent":
		if v == "auto" || v == "round_robin" {
			if !assign {
				return ErrForbidden
			}
			return nil
		}
		if v != conv.AssigneeID && !assign {
			claim := v == u.ID && conv.AssigneeID == ""
			release := v == "" && conv.AssigneeID == u.ID
			if !claim && !release {
				return ErrForbidden
			}
		}
	case "assign_team":
		if v != conv.TeamID && !assign {
			return ErrForbidden
		}
	case "notify_agent":
		if v != "" && v != "assignee" && v != conv.AssigneeID && !assign {
			return ErrForbidden
		}
		return nil
	}
	if !u.Can("conversations:update") {
		return ErrForbidden
	}
	return nil
}

// visibleTo reports whether u may see and apply the macro. Personal macros
// belong to their owner alone, even for macro admins.
func (m *Macro) visibleTo(u *User) bool {
	switch m.Visibility {
	case "team":
		return u.InTeam(m.TeamID) || u.Can("macros:write")
	case "user":
		return m.UserID == u.ID
	}
	return true
}

// ApplyMacro runs a macro's actions and returns its rendered reply text, which
// the UI drops into the composer for the agent to review before sending.
func (a *App) ApplyMacro(ctx context.Context, u *User, ip, convID, macroID string) (string, *Conversation, error) {
	conv, err := a.GetConversation(ctx, u, convID)
	if err != nil {
		return "", nil, err
	}
	item, err := a.GetConfig(ctx, macroID)
	if err != nil || item.Kind != "macro" {
		return "", nil, ErrNotFound
	}
	var m Macro
	_ = jsonUnmarshal(item.Data, &m)
	if !m.visibleTo(u) {
		return "", nil, ErrNotFound
	}
	actor := UserActor(u, ip)
	actor.Name = u.Name + " (macro “" + item.Name + "”)"
	// Check every action before changing anything, so a macro is applied
	// whole or not at all. Assignment goes last (team and agent together),
	// since it can take the conversation out of the agent's view.
	var updates, notifies []Action
	var assign ConvUpdate
	autoAssign := false
	for _, act := range m.Actions {
		if err := macroAllowed(u, conv, act); err != nil {
			return "", nil, err
		}
		v := strings.TrimSpace(act.Value)
		switch act.Type {
		case "send_reply", "add_note":
		case "assign_team":
			assign.TeamID = &v
		case "assign_agent":
			if v == "auto" || v == "round_robin" {
				autoAssign = true
			} else {
				assign.AssigneeID = &v
			}
		case "notify_agent":
			notifies = append(notifies, act)
		default:
			updates = append(updates, act)
		}
	}
	for _, act := range updates {
		if err := a.runAction(ctx, u, actor, conv, act); err != nil {
			return "", nil, err
		}
		if fresh, err := a.getConv(ctx, conv.ID); err == nil {
			conv = fresh
		}
	}
	if assign.TeamID != nil || assign.AssigneeID != nil {
		fresh, err := a.UpdateConversation(ctx, u, actor, conv.ID, assign)
		if err != nil {
			return "", nil, err
		}
		conv = fresh
	}
	if autoAssign {
		if fresh, err := a.getConv(ctx, conv.ID); err == nil && fresh.AssigneeID == "" {
			a.autoAssign(ctx, fresh)
		}
	}
	if fresh, err := a.getConv(ctx, conv.ID); err == nil {
		conv = fresh
	}
	for _, act := range notifies {
		_ = a.runAction(ctx, nil, actor, conv, act) // permission checked above
	}
	m.UseCount++
	_, _ = a.DB.X(ctx, `UPDATE config_items SET data = ? WHERE id = ? AND kind = 'macro'`, mustJSON(m), item.ID)
	conv, _ = a.getConv(ctx, conv.ID)
	return a.renderTemplate(ctx, m.Content, conv), conv, nil
}
