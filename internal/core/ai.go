package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode"
)

// AISettings configures the model provider and what the AI is allowed to do.
type AISettings struct {
	Enabled          bool    `json:"enabled"`
	Provider         string  `json:"provider"` // openai (any OpenAI-compatible API, incl. Ollama) or anthropic
	BaseURL          string  `json:"base_url"`
	APIKey           string  `json:"api_key"`
	Model            string  `json:"model"`
	FastModel        string  `json:"fast_model"` // translation and summaries; falls back to Model
	Temperature      float64 `json:"temperature"`
	AssistantEnabled bool    `json:"assistant_enabled"`
	AssistantName    string  `json:"assistant_name"`
	Instructions     string  `json:"instructions"`
	HandoffMessage   string  `json:"handoff_message"`
	MaxTurns         int     `json:"max_turns"` // AI replies per conversation before a forced handoff
	AutoTranslate    bool    `json:"auto_translate"`
	AgentLanguage    string  `json:"agent_language"`
	CopilotEnabled   bool    `json:"copilot_enabled"`
}

func (a *App) AI() AISettings {
	s := AISettings{
		Provider:         "openai",
		BaseURL:          "https://api.openai.com/v1",
		Temperature:      0.3,
		AssistantName:    "Hollr AI",
		HandoffMessage:   "Let me bring in someone from the team. They'll reply here shortly.",
		MaxTurns:         8,
		AgentLanguage:    "en",
		CopilotEnabled:   true,
		AssistantEnabled: true,
	}
	a.Setting("ai", &s)
	return s
}

// PublicAI hides the API key.
func (s AISettings) Public() AISettings {
	if s.APIKey != "" {
		s.APIKey = masked
	}
	return s
}

// ---- provider-neutral chat types ----

type ChatMessage struct {
	Role       string     `json:"role"` // system, user, assistant, tool
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Name       string     `json:"name,omitempty"`
}

type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type ToolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type ChatRequest struct {
	Messages    []ChatMessage
	Tools       []ToolDef
	Model       string
	MaxTokens   int
	Temperature float64
	JSON        bool
}

type ChatResponse struct {
	Content   string
	ToolCalls []ToolCall
}

var ErrAIDisabled = errors.New("AI is not configured")

// Chat sends a request to the configured provider.
func (a *App) Chat(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	s := a.AI()
	if !s.Enabled || s.Model == "" {
		return nil, ErrAIDisabled
	}
	if req.Model == "" {
		req.Model = s.Model
	}
	if req.MaxTokens == 0 {
		req.MaxTokens = 1024
	}
	if req.Temperature == 0 {
		req.Temperature = s.Temperature
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	if s.Provider == "anthropic" {
		return a.chatAnthropic(ctx, s, req)
	}
	return a.chatOpenAI(ctx, s, req)
}

func (a *App) postJSON(ctx context.Context, url string, headers map[string]string, body any, out any) error {
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := a.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s returned %d: %s", url, resp.StatusCode, truncate(string(raw), 300))
	}
	return json.Unmarshal(raw, out)
}

// ---- OpenAI-compatible (OpenAI, Ollama, LM Studio, vLLM, Groq, OpenRouter ...) ----

func (a *App) chatOpenAI(ctx context.Context, s AISettings, req ChatRequest) (*ChatResponse, error) {
	type fn struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	}
	type tc struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function fn     `json:"function"`
	}
	type msg struct {
		Role       string `json:"role"`
		Content    string `json:"content"`
		ToolCalls  []tc   `json:"tool_calls,omitempty"`
		ToolCallID string `json:"tool_call_id,omitempty"`
	}
	var msgs []msg
	for _, m := range req.Messages {
		om := msg{Role: m.Role, Content: m.Content, ToolCallID: m.ToolCallID}
		for _, c := range m.ToolCalls {
			om.ToolCalls = append(om.ToolCalls, tc{ID: c.ID, Type: "function", Function: fn{Name: c.Name, Arguments: string(c.Arguments)}})
		}
		msgs = append(msgs, om)
	}
	body := map[string]any{"model": req.Model, "messages": msgs, "temperature": req.Temperature, "max_tokens": req.MaxTokens}
	if len(req.Tools) > 0 {
		var tools []map[string]any
		for _, t := range req.Tools {
			tools = append(tools, map[string]any{"type": "function", "function": map[string]any{
				"name": t.Name, "description": t.Description, "parameters": t.Parameters}})
		}
		body["tools"] = tools
	}
	if req.JSON {
		body["response_format"] = map[string]string{"type": "json_object"}
	}
	base := strings.TrimRight(s.BaseURL, "/")
	if base == "" {
		base = "https://api.openai.com/v1"
	}
	headers := map[string]string{}
	if s.APIKey != "" {
		headers["Authorization"] = "Bearer " + s.APIKey
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content   string `json:"content"`
				ToolCalls []tc   `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := a.postJSON(ctx, base+"/chat/completions", headers, body, &out); err != nil {
		return nil, err
	}
	if len(out.Choices) == 0 {
		return nil, errors.New("model returned no choices")
	}
	r := &ChatResponse{Content: strings.TrimSpace(out.Choices[0].Message.Content)}
	for _, c := range out.Choices[0].Message.ToolCalls {
		args := c.Function.Arguments
		if args == "" {
			args = "{}"
		}
		r.ToolCalls = append(r.ToolCalls, ToolCall{ID: c.ID, Name: c.Function.Name, Arguments: json.RawMessage(args)})
	}
	return r, nil
}

// ---- Anthropic Messages API ----

func (a *App) chatAnthropic(ctx context.Context, s AISettings, req ChatRequest) (*ChatResponse, error) {
	var system string
	var msgs []map[string]any
	for _, m := range req.Messages {
		switch m.Role {
		case "system":
			system += m.Content + "\n"
		case "user":
			msgs = append(msgs, map[string]any{"role": "user", "content": m.Content})
		case "assistant":
			var blocks []map[string]any
			if m.Content != "" {
				blocks = append(blocks, map[string]any{"type": "text", "text": m.Content})
			}
			for _, c := range m.ToolCalls {
				var input any
				_ = json.Unmarshal(c.Arguments, &input)
				if input == nil {
					input = map[string]any{}
				}
				blocks = append(blocks, map[string]any{"type": "tool_use", "id": c.ID, "name": c.Name, "input": input})
			}
			msgs = append(msgs, map[string]any{"role": "assistant", "content": blocks})
		case "tool":
			block := map[string]any{"type": "tool_result", "tool_use_id": m.ToolCallID, "content": m.Content}
			// Consecutive tool results belong in one user turn.
			if n := len(msgs); n > 0 && msgs[n-1]["role"] == "user" {
				if arr, ok := msgs[n-1]["content"].([]map[string]any); ok {
					msgs[n-1]["content"] = append(arr, block)
					continue
				}
			}
			msgs = append(msgs, map[string]any{"role": "user", "content": []map[string]any{block}})
		}
	}
	if req.JSON {
		system += "\nRespond with a single JSON object and nothing else."
	}
	body := map[string]any{"model": req.Model, "max_tokens": req.MaxTokens, "messages": msgs, "temperature": req.Temperature}
	if system != "" {
		body["system"] = strings.TrimSpace(system)
	}
	if len(req.Tools) > 0 {
		var tools []map[string]any
		for _, t := range req.Tools {
			tools = append(tools, map[string]any{"name": t.Name, "description": t.Description, "input_schema": t.Parameters})
		}
		body["tools"] = tools
	}
	base := strings.TrimRight(s.BaseURL, "/")
	if base == "" || strings.Contains(base, "openai.com") {
		base = "https://api.anthropic.com/v1"
	}
	var out struct {
		Content []struct {
			Type  string          `json:"type"`
			Text  string          `json:"text"`
			ID    string          `json:"id"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		} `json:"content"`
	}
	err := a.postJSON(ctx, base+"/messages", map[string]string{"x-api-key": s.APIKey, "anthropic-version": "2023-06-01"}, body, &out)
	if err != nil {
		return nil, err
	}
	r := &ChatResponse{}
	for _, c := range out.Content {
		switch c.Type {
		case "text":
			r.Content += c.Text
		case "tool_use":
			r.ToolCalls = append(r.ToolCalls, ToolCall{ID: c.ID, Name: c.Name, Arguments: c.Input})
		}
	}
	r.Content = strings.TrimSpace(r.Content)
	return r, nil
}

// TestAI sends a tiny prompt so the settings page can confirm the
// connection works.
func (a *App) TestAI(ctx context.Context) (string, error) {
	r, err := a.Chat(ctx, ChatRequest{Messages: []ChatMessage{{Role: "user", Content: "Reply with exactly: OK"}}, MaxTokens: 10})
	if err != nil {
		return "", err
	}
	return r.Content, nil
}

// ---- language helpers ----

// DetectScript gives a cheap, offline language guess from the script used.
func DetectScript(s string) string {
	var arabic, latin, total int
	for _, r := range s {
		if !unicode.IsLetter(r) {
			continue
		}
		total++
		switch {
		case unicode.Is(unicode.Arabic, r):
			arabic++
		case unicode.Is(unicode.Latin, r):
			latin++
		}
	}
	if total == 0 {
		return ""
	}
	if arabic*2 > total {
		return "ar"
	}
	if latin*2 > total {
		return "en"
	}
	return ""
}

var langNames = map[string]string{
	"en": "English", "ar": "Arabic", "hi": "Hindi", "ur": "Urdu", "ml": "Malayalam", "ta": "Tamil", "fr": "French",
	"es": "Spanish", "de": "German", "ru": "Russian", "zh": "Chinese", "tl": "Filipino", "fa": "Persian", "tr": "Turkish",
	"pt": "Portuguese", "it": "Italian", "bn": "Bengali", "ja": "Japanese", "ko": "Korean", "id": "Indonesian",
}

func LangName(code string) string {
	if n, ok := langNames[strings.ToLower(strings.SplitN(code, "-", 2)[0])]; ok {
		return n
	}
	return code
}

// Translate renders text in the target language with the fast model.
func (a *App) Translate(ctx context.Context, text, target string) (string, error) {
	s := a.AI()
	r, err := a.Chat(ctx, ChatRequest{
		Model: s.FastModel,
		Messages: []ChatMessage{
			{Role: "system", Content: "You are a professional translator for customer support. Translate the user's message into " +
				LangName(target) + ". Keep the meaning, tone, names, numbers, links and formatting. For Arabic use clear Modern Standard Arabic " +
				"that Gulf customers find natural. Output only the translation."},
			{Role: "user", Content: text},
		},
		MaxTokens:   2048,
		Temperature: 0.1,
	})
	if err != nil {
		return "", err
	}
	return r.Content, nil
}

// detectAndTranslate returns the source language and, when it differs from
// target, a translation.
func (a *App) detectAndTranslate(ctx context.Context, text, target string) (lang, translation string, err error) {
	s := a.AI()
	r, err := a.Chat(ctx, ChatRequest{
		Model: s.FastModel,
		JSON:  true,
		Messages: []ChatMessage{
			{Role: "system", Content: `Detect the language of the user's message and translate it into ` + LangName(target) + `.
Return JSON: {"language": "<ISO 639-1 code>", "translation": "<translation, or empty string if already in ` + LangName(target) + `>"}.
Keep names, numbers and links unchanged.`},
			{Role: "user", Content: text},
		},
		MaxTokens:   2048,
		Temperature: 0,
	})
	if err != nil {
		return "", "", err
	}
	var out struct {
		Language    string `json:"language"`
		Translation string `json:"translation"`
	}
	raw := r.Content
	if i := strings.Index(raw, "{"); i >= 0 {
		if j := strings.LastIndex(raw, "}"); j > i {
			raw = raw[i : j+1]
		}
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return "", "", fmt.Errorf("unexpected translator output")
	}
	return strings.ToLower(strings.TrimSpace(out.Language)), strings.TrimSpace(out.Translation), nil
}
