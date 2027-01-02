package core

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// MCPServer is a remote Model Context Protocol server (Streamable HTTP
// transport). Its tools become available to the AI assistant.
type MCPServer struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Allow   []string          `json:"allow"` // optional allow-list of tool names
	// Customers opens the tools named in Allow to the customer-facing
	// assistant. Without it only agents use them, through the copilot.
	Customers bool `json:"customers"`
}

type mcpTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
	Annotations struct {
		ReadOnly bool `json:"readOnlyHint"`
	} `json:"annotations"`
}

type mcpSession struct {
	mu        sync.Mutex
	id        string
	tools     []mcpTool
	fetchedAt time.Time
	nextID    int
}

var (
	mcpMu       sync.Mutex
	mcpSessions = map[string]*mcpSession{}
)

func (a *App) mcpCall(ctx context.Context, srv MCPServer, sess *mcpSession, method string, params any, notify bool) (json.RawMessage, error) {
	payload := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		payload["params"] = params
	}
	id := 0
	if !notify {
		sess.nextID++
		id = sess.nextID
		payload["id"] = id
	}
	b, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-06-18")
	if sess.id != "" {
		req.Header.Set("Mcp-Session-Id", sess.id)
	}
	for k, v := range srv.Headers {
		req.Header.Set(k, v)
	}
	resp, err := a.HTTP.Do(req)
	if err != nil {
		return nil, scrubURL(err)
	}
	defer resp.Body.Close()
	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" {
		sess.id = sid
	}
	if notify {
		return nil, nil
	}
	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2000))
		return nil, fmt.Errorf("mcp %s: %d %s", method, resp.StatusCode, truncate(string(raw), 200))
	}
	type rpcResp struct {
		ID     any             `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	parse := func(raw []byte) (json.RawMessage, bool, error) {
		var r rpcResp
		if json.Unmarshal(raw, &r) != nil {
			return nil, false, nil
		}
		if fmt.Sprint(r.ID) != fmt.Sprint(id) {
			return nil, false, nil
		}
		if r.Error != nil {
			return nil, true, fmt.Errorf("mcp %s: %s", method, r.Error.Message)
		}
		return r.Result, true, nil
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		sc := bufio.NewScanner(io.LimitReader(resp.Body, 8<<20))
		sc.Buffer(make([]byte, 0, 64<<10), 8<<20)
		var data strings.Builder
		for sc.Scan() {
			line := sc.Text()
			if d, ok := strings.CutPrefix(line, "data:"); ok {
				data.WriteString(strings.TrimSpace(d))
				continue
			}
			if line == "" && data.Len() > 0 {
				if res, ok, err := parse([]byte(data.String())); ok {
					return res, err
				}
				data.Reset()
			}
		}
		if data.Len() > 0 {
			if res, ok, err := parse([]byte(data.String())); ok {
				return res, err
			}
		}
		return nil, errors.New("mcp: no response in event stream")
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	res, ok, err := parse(raw)
	if !ok && err == nil {
		return nil, errors.New("mcp: unexpected response")
	}
	return res, err
}

func (a *App) mcpSession(ctx context.Context, key string, srv MCPServer) (*mcpSession, error) {
	key += hashToken(mustJSON(srv)) // an edited server starts a new session
	mcpMu.Lock()
	sess := mcpSessions[key]
	if sess == nil {
		sess = &mcpSession{}
		mcpSessions[key] = sess
	}
	mcpMu.Unlock()
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.id != "" || sess.tools != nil {
		return sess, nil
	}
	_, err := a.mcpCall(ctx, srv, sess, "initialize", map[string]any{
		"protocolVersion": "2025-06-18",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]string{"name": "hollr", "version": Version},
	}, false)
	if err != nil {
		return nil, err
	}
	_, _ = a.mcpCall(ctx, srv, sess, "notifications/initialized", nil, true)
	return sess, nil
}

// MCPTools lists a server's tools, cached for five minutes.
func (a *App) MCPTools(ctx context.Context, key string, srv MCPServer) ([]mcpTool, error) {
	sess, err := a.mcpSession(ctx, key, srv)
	if err != nil {
		return nil, err
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	if sess.tools != nil && time.Since(sess.fetchedAt) < 5*time.Minute {
		return sess.tools, nil
	}
	raw, err := a.mcpCall(ctx, srv, sess, "tools/list", map[string]any{}, false)
	if err != nil {
		sess.id = "" // force re-initialise next time
		return nil, err
	}
	var out struct {
		Tools []mcpTool `json:"tools"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	var allowed []mcpTool
	for _, t := range out.Tools {
		if len(srv.Allow) > 0 && !containsStr(srv.Allow, t.Name) {
			continue
		}
		if len(t.InputSchema) == 0 {
			t.InputSchema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		allowed = append(allowed, t)
	}
	sess.tools, sess.fetchedAt = allowed, time.Now()
	return allowed, nil
}

func (a *App) MCPCallTool(ctx context.Context, key string, srv MCPServer, name string, args json.RawMessage) (string, error) {
	sess, err := a.mcpSession(ctx, key, srv)
	if err != nil {
		return "", err
	}
	sess.mu.Lock()
	defer sess.mu.Unlock()
	var params map[string]any
	_ = json.Unmarshal(args, &params)
	callParams := map[string]any{"name": name, "arguments": params}
	if key, ok := ctx.Value(idempotencyKey).(string); ok {
		callParams["_meta"] = map[string]any{"hollr/idempotencyKey": key}
	}
	raw, err := a.mcpCall(ctx, srv, sess, "tools/call", callParams, false)
	if err != nil {
		return "", err
	}
	var out struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return truncate(string(raw), 4000), nil
	}
	var b strings.Builder
	for _, c := range out.Content {
		if c.Type == "text" {
			b.WriteString(c.Text)
			b.WriteString("\n")
		}
	}
	text := strings.TrimSpace(b.String())
	if out.IsError {
		return "", errors.New(truncate(text, 500))
	}
	return truncate(text, 6000), nil
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
