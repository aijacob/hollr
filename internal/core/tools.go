package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/aijacob/hollr/internal/db"
)

// ---- the tools the AI may use ----

type toolRunner func(ctx context.Context, args json.RawMessage) (string, error)

// tool is one thing the AI can do. Tools that change something (write) run
// at most once per customer message and, in the copilot, only after the
// agent has agreed.
type tool struct {
	def    ToolDef
	label  string // what people see: the action's or server's own name
	write  bool
	strict bool // refuse arguments the schema doesn't list
	run    toolRunner
}

type toolkit struct {
	defs  []ToolDef
	tools map[string]*tool
}

// add registers t. Names are cut and cleaned for the model, so two tools can
// end up with the same one; the later one then gets a suffix of its own
// instead of silently replacing the first.
func (k *toolkit) add(t tool, source string) {
	if _, taken := k.tools[t.def.Name]; taken {
		t.def.Name = suffixed(t.def.Name, source)
		if _, taken := k.tools[t.def.Name]; taken {
			return // the very same tool twice
		}
	}
	k.defs = append(k.defs, t.def)
	k.tools[t.def.Name] = &t
}

func suffixed(name, source string) string {
	if len(name) > 52 {
		name = name[:52]
	}
	return strings.TrimRight(name, "_") + "_" + hashToken(source)[:6]
}

// toolName makes a name the providers accept. Names that lose information
// on the way (too long, or not in Latin letters) get a suffix, which keeps
// them different and stable.
func toolName(prefix, s string) string {
	clean := strings.Trim(toolNameRe.ReplaceAllString(strings.ToLower(s), "_"), "_")
	if clean == "" || len(prefix)+len(clean) > 60 {
		return suffixed(prefix+clean, prefix+s)
	}
	return prefix + clean
}

// toolCallContext identifies what a tool call belongs to, for the log and
// for running each write once.
type toolCallContext struct {
	conv    *Conversation
	trigger string // the customer message, or the agent's approval, behind it
	actor   string // who used the AI: the assistant, or an agent's copilot
}

// call validates, runs and logs one tool call and returns what the model is
// told. Only a handoff comes back as an error.
func (k *toolkit) call(ctx context.Context, a *App, c toolCallContext, tc ToolCall) (string, error) {
	t := k.tools[tc.Name]
	if t == nil {
		return "Unknown tool.", nil
	}
	if err := validateArgs(t.def.Parameters, tc.Arguments, t.strict); err != nil {
		out := "The arguments were refused: " + err.Error()
		a.logToolCall(ctx, c, t, tc, out)
		return out, nil
	}
	var out string
	var err error
	if t.write {
		out, err = a.runOnce(ctx, c, t, tc)
	} else {
		out, err = t.run(ctx, tc.Arguments)
	}
	var h handoffSignal
	if asHandoff(err, &h) {
		a.logToolCall(ctx, c, t, tc, h.reason)
		return "", err
	}
	if err != nil {
		out = "Tool error: " + truncate(err.Error(), 400)
	}
	a.logToolCall(ctx, c, t, tc, out)
	return out, nil
}

const idempotencyKey ctxKey = 3

// runOnce runs a write tool at most once for the same customer message and
// arguments. A job that is retried, or a model that repeats itself, gets the
// first result back.
func (a *App) runOnce(ctx context.Context, c toolCallContext, t *tool, tc ToolCall) (string, error) {
	var canonical bytes.Buffer
	var v any
	if json.Unmarshal(tc.Arguments, &v) == nil {
		canonical.WriteString(mustJSON(v)) // map keys come out sorted
	}
	key := hashToken(strings.Join([]string{c.conv.ID, c.trigger, tc.Name, canonical.String()}, "\x00"))
	res, err := a.DB.X(ctx, `INSERT INTO tool_runs (run_key, conversation_id, tool, status, created_at) VALUES (?, ?, ?, 'running', ?) ON CONFLICT DO NOTHING`,
		key, c.conv.ID, tc.Name, db.Now())
	if err != nil {
		return "", err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		var status, result string
		if err := a.DB.Row(ctx, `SELECT status, result FROM tool_runs WHERE run_key = ?`, key).Scan(&status, &result); err != nil {
			return "", err
		}
		if status == "running" {
			return "This was already started and its outcome isn't known. Don't repeat it; hand over to a person to check.", nil
		}
		return result, nil
	}
	out, err := t.run(context.WithValue(ctx, idempotencyKey, key), tc.Arguments)
	if _, ok := err.(handoffSignal); ok {
		return "", err
	}
	stored := out
	if err != nil {
		stored = "Tool error: " + truncate(err.Error(), 400)
	}
	_, _ = a.DB.X(context.WithoutCancel(ctx), `UPDATE tool_runs SET status = 'done', result = ? WHERE run_key = ?`, stored, key)
	return out, err
}

// logToolCall leaves an agent-only line in the conversation for every tool
// the AI used, so people can see what it did and why.
func (a *App) logToolCall(ctx context.Context, c toolCallContext, t *tool, tc ToolCall, result string) {
	name := t.label
	if name == "" {
		name = tc.Name
	}
	text := fmt.Sprintf("%s used %s %s → %s", c.actor, name, truncate(string(tc.Arguments), 300), truncate(result, 300))
	if tc.Name == "search_knowledge" {
		var p struct{ Query string }
		_ = json.Unmarshal(tc.Arguments, &p)
		text = fmt.Sprintf("%s searched the help center for “%s”", c.actor, truncate(p.Query, 200))
	}
	a.addActivity(context.WithoutCancel(ctx), c.conv, Actor{Type: "bot", ID: a.BotUser(ctx).ID, Name: c.actor}, text)
}

// ---- copilot: actions wait for the agent ----

// ProposedAction is something the copilot wants to do for an agent, shown
// next to the draft. Nothing happens until the agent runs it.
type ProposedAction struct {
	ID        string          `json:"id"`
	Tool      string          `json:"tool"`
	Label     string          `json:"label"`
	Arguments json.RawMessage `json:"arguments"`
}

// RunTool runs an action the agent approved.
func (a *App) RunTool(ctx context.Context, u *User, convID string, p ProposedAction) (string, error) {
	conv, _, err := a.copilotContext(ctx, u, convID)
	if err != nil {
		return "", err
	}
	if !u.Can("conversations:reply") {
		return "", ErrForbidden
	}
	if p.ID == "" {
		return "", Invalid("This action has expired. Ask for a new draft")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	tk := a.assistantTools(ctx, conv, false, orDefault(conv.Language, "en"))
	t := tk.tools[p.Tool]
	if t == nil || !t.write {
		return "", Invalid("This action isn't available any more")
	}
	return tk.call(ctx, a, toolCallContext{conv: conv, trigger: "agent:" + p.ID, actor: u.Name + " (copilot)"}, ToolCall{Name: p.Tool, Arguments: p.Arguments})
}
