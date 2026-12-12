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
			if err := a.runAction(ctx, actor, conv, act); err != nil {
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

func (a *App) runAction(ctx context.Context, actor Actor, conv *Conversation, act Action) error {
	v := strings.TrimSpace(act.Value)
	switch act.Type {
	case "assign_agent":
		if v == "auto" || v == "round_robin" {
			a.autoAssign(ctx, conv)
			return nil
		}
		_, err := a.UpdateConversation(ctx, nil, actor, conv.ID, ConvUpdate{AssigneeID: &v})
		return err
	case "assign_team":
		_, err := a.UpdateConversation(ctx, nil, actor, conv.ID, ConvUpdate{TeamID: &v})
		if err == nil {
			if fresh, err := a.getConv(ctx, conv.ID); err == nil && fresh.AssigneeID == "" {
				a.autoAssign(ctx, fresh)
			}
		}
		return err
	case "set_priority":
		_, err := a.UpdateConversation(ctx, nil, actor, conv.ID, ConvUpdate{Priority: &v})
		return err
	case "set_status":
		_, err := a.UpdateConversation(ctx, nil, actor, conv.ID, ConvUpdate{Status: &v})
		return err
	case "add_tag":
		_, err := a.UpdateConversation(ctx, nil, actor, conv.ID, ConvUpdate{AddTags: strings.Split(v, ",")})
		return err
	case "remove_tag":
		_, err := a.UpdateConversation(ctx, nil, actor, conv.ID, ConvUpdate{RemoveTags: strings.Split(v, ",")})
		return err
	case "set_attribute":
		k, val, ok := strings.Cut(v, "=")
		if !ok {
			return Invalid("set_attribute expects key=value")
		}
		_, err := a.UpdateConversation(ctx, nil, actor, conv.ID, ConvUpdate{Attributes: map[string]any{strings.TrimSpace(k): strings.TrimSpace(val)}})
		return err
	case "snooze_hours":
		h, err := strconv.ParseFloat(v, 64)
		if err != nil || h <= 0 {
			return Invalid("snooze_hours expects a number")
		}
		until := time.Now().Add(time.Duration(h * float64(time.Hour))).UnixMilli()
		st := "snoozed"
		_, err = a.UpdateConversation(ctx, nil, actor, conv.ID, ConvUpdate{Status: &st, SnoozedUntil: &until})
		return err
	case "add_note":
		_, err := a.addMessage(ctx, conv, Message{Kind: "note", SenderType: "system", SenderID: actor.ID, Content: a.renderTemplate(ctx, v, conv)}, nil)
		return err
	case "send_reply":
		_, err := a.SystemReply(ctx, conv, a.renderTemplate(ctx, v, conv), "system")
		return err
	case "notify_agent":
		target := v
		if target == "" || target == "assignee" {
			target = conv.AssigneeID
		}
		a.Notify(ctx, target, "automation", actor.Name, fmt.Sprintf("#%d %s", conv.Number, conv.Subject), conv.ID)
		return nil
	case "ai_handoff":
		t := true
		_, err := a.UpdateConversation(ctx, nil, actor, conv.ID, ConvUpdate{AIActive: &t})
		return err
	case "ai_takeover":
		f := false
		_, err := a.UpdateConversation(ctx, nil, actor, conv.ID, ConvUpdate{AIActive: &f})
		return err
	}
	return Invalid("unknown action %q", act.Type)
}

// SystemReply sends a customer-visible message not written by a human agent
// (automations, AI, CSAT prompts).
func (a *App) SystemReply(ctx context.Context, conv *Conversation, content, senderType string) (*Message, error) {
	if strings.TrimSpace(content) == "" {
		return nil, nil
	}
	bot := a.BotUser(ctx)
	m, err := a.addMessage(ctx, conv, Message{Kind: "outgoing", SenderType: senderType, SenderID: bot.ID, Content: content, Status: "pending"}, nil)
	if err != nil {
		return nil, err
	}
	now := db.Now()
	_, _ = a.DB.X(ctx, `UPDATE conversations SET last_message_at = ?, last_preview = ?, updated_at = ? WHERE id = ?`, now, truncate(content, 140), now, conv.ID)
	a.Enqueue(ctx, "send_message", map[string]string{"message_id": m.ID}, 0)
	fresh, _ := a.getConv(ctx, conv.ID)
	if fresh != nil {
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
		switch m.Visibility {
		case "team":
			if !u.InTeam(m.TeamID) && !u.Can("macros:write") {
				continue
			}
		case "user":
			if m.UserID != u.ID {
				continue
			}
		}
		out = append(out, it)
	}
	return out, nil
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
	actor := UserActor(u, ip)
	actor.Name = u.Name + " (macro “" + item.Name + "”)"
	for _, act := range m.Actions {
		if act.Type == "send_reply" || act.Type == "add_note" {
			continue
		}
		if err := a.runAction(ctx, actor, conv, act); err != nil {
			return "", nil, err
		}
	}
	m.UseCount++
	_, _ = a.DB.X(ctx, `UPDATE config_items SET data = ? WHERE id = ?`, mustJSON(m), item.ID)
	conv, _ = a.getConv(ctx, conv.ID)
	return a.renderTemplate(ctx, m.Content, conv), conv, nil
}
