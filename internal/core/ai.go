package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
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

	// MaxTokens is the output budget of one answer. Reasoning models spend
	// part of it on thinking, so it is generous.
	MaxTokens int `json:"max_tokens"`
	// Reasoning says whether the model is a reasoning model ("on", "off" or
	// "" to go by its name); ReasoningEffort is passed on when set.
	Reasoning       string `json:"reasoning"`
	ReasoningEffort string `json:"reasoning_effort"`
}

const defaultMaxTokens = 4096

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
		MaxTokens:        defaultMaxTokens,
	}
	a.Setting("ai", &s)
	return s
}

// PublicAI hides the API key.
func (s AISettings) Public() AISettings {
	if s.APIKey != "" {
		s.APIKey = Masked
	}
	return s
}

// CheckAI validates AI settings before they are saved and puts the stored key
// back where the form sent the mask, unless the key would now go somewhere
// else.
func (a *App) CheckAI(in AISettings) (AISettings, error) {
	in.BaseURL = strings.TrimRight(strings.TrimSpace(in.BaseURL), "/")
	if in.BaseURL != "" {
		u, err := url.Parse(in.BaseURL)
		if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil {
			return in, Invalid("The API base URL must be a full address, like https://api.openai.com/v1")
		}
	}
	old := a.AI()
	if in.APIKey == Masked {
		if old.APIKey != "" && (in.BaseURL != strings.TrimRight(strings.TrimSpace(old.BaseURL), "/") || in.Provider != old.Provider) {
			return in, ErrSecretMoved
		}
		in.APIKey = old.APIKey
	}
	if in.MaxTokens <= 0 {
		in.MaxTokens = defaultMaxTokens
	}
	if in.MaxTokens < 256 || in.MaxTokens > 200_000 {
		return in, Invalid("The answer budget must be between 256 and 200000 tokens")
	}
	switch in.Reasoning {
	case "", "on", "off":
	default:
		return in, Invalid("Unknown reasoning setting")
	}
	switch in.ReasoningEffort {
	case "", "minimal", "low", "medium", "high":
	default:
		return in, Invalid("Unknown reasoning effort")
	}
	return in, nil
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
	// Extra is provider data that must go back with the call unchanged, such
	// as Gemini's thought signatures.
	Extra json.RawMessage `json:"extra,omitempty"`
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
	Truncated bool // cut off by the token budget, even after a second try
}

var ErrAIDisabled = errors.New("AI is not configured")

var errTruncated = Invalid("The AI ran out of its token budget before finishing. Raise it in Settings → AI")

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
		req.MaxTokens = s.MaxTokens
	}
	if req.Temperature == 0 {
		req.Temperature = s.Temperature
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	r, err := a.chatOnce(ctx, s, req)
	if err == nil && r.Truncated {
		// Mostly a reasoning model that thought its budget away: once more,
		// with room to finish.
		req.MaxTokens = min(req.MaxTokens*3, 200_000)
		r, err = a.chatOnce(ctx, s, req)
	}
	return r, err
}

// chatOnce sends one request. Models disagree about which parameters they
// take, so a request refused over one of them is repeated without it.
func (a *App) chatOnce(ctx context.Context, s AISettings, req ChatRequest) (*ChatResponse, error) {
	opts := chatOptions{reasoning: s.Reasoning == "on" || s.Reasoning == "" && looksReasoning(req.Model)}
	for try := 0; ; try++ {
		var r *ChatResponse
		var err error
		if s.Provider == "anthropic" {
			r, err = a.chatAnthropic(ctx, s, req, opts)
		} else {
			r, err = a.chatOpenAI(ctx, s, req, opts)
		}
		var he httpError
		if err == nil || try >= 3 || !errors.As(err, &he) || he.Status != http.StatusBadRequest {
			return r, err
		}
		msg := strings.ToLower(he.Body)
		switch {
		case !opts.noTemperature && strings.Contains(msg, "temperature"):
			opts.noTemperature = true
		case !opts.noEffort && strings.Contains(msg, "reasoning_effort"):
			opts.noEffort = true
		case !opts.reasoning && strings.Contains(msg, "max_completion_tokens"):
			opts.reasoning = true
		default:
			return nil, err
		}
	}
}

type chatOptions struct{ reasoning, noTemperature, noEffort bool }

var reasoningModelRe = regexp.MustCompile(`^(o\d|gpt-(5|[6-9]|\d\d))`)

// looksReasoning recognises OpenAI's reasoning models, which take
// max_completion_tokens and no temperature.
func looksReasoning(model string) bool {
	m := strings.ToLower(model)
	return reasoningModelRe.MatchString(m[strings.LastIndex(m, "/")+1:])
}

// httpError is a provider's refusal.
type httpError struct {
	URL    string
	Status int
	Body   string
}

func (e httpError) Error() string {
	return fmt.Sprintf("%s returned %d: %s", e.URL, e.Status, truncate(e.Body, 300))
}

func (a *App) postJSON(ctx context.Context, addr string, headers map[string]string, body any, out any) error {
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, addr, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	// Thinking can take longer than ordinary API calls; ctx is the limit.
	cl := *a.HTTP
	cl.Timeout = 0
	resp, err := cl.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode >= 300 {
		return httpError{addr, resp.StatusCode, string(raw)}
	}
	return json.Unmarshal(raw, out)
}

// ---- OpenAI-compatible (OpenAI, Ollama, LM Studio, vLLM, Groq, OpenRouter ...) ----

func (a *App) chatOpenAI(ctx context.Context, s AISettings, req ChatRequest, opts chatOptions) (*ChatResponse, error) {
	type fn struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	}
	type tc struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function fn     `json:"function"`
		// Gemini's thought signature travels here and has to come back.
		Extra json.RawMessage `json:"extra_content,omitempty"`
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
			om.ToolCalls = append(om.ToolCalls, tc{ID: c.ID, Type: "function", Function: fn{Name: c.Name, Arguments: string(c.Arguments)}, Extra: c.Extra})
		}
		msgs = append(msgs, om)
	}
	body := map[string]any{"model": req.Model, "messages": msgs}
	if opts.reasoning {
		body["max_completion_tokens"] = req.MaxTokens
	} else {
		body["max_tokens"] = req.MaxTokens
		if !opts.noTemperature {
			body["temperature"] = req.Temperature
		}
	}
	if s.ReasoningEffort != "" && !opts.noEffort {
		body["reasoning_effort"] = s.ReasoningEffort
	}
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
			FinishReason string `json:"finish_reason"`
			Message      struct {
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
	r := &ChatResponse{Content: strings.TrimSpace(out.Choices[0].Message.Content), Truncated: out.Choices[0].FinishReason == "length"}
	for _, c := range out.Choices[0].Message.ToolCalls {
		args := c.Function.Arguments
		if args == "" {
			args = "{}"
		}
		if !json.Valid([]byte(args)) {
			args = mustJSON(args) // refused by validation, but still sendable
		}
		r.ToolCalls = append(r.ToolCalls, ToolCall{ID: c.ID, Name: c.Function.Name, Arguments: json.RawMessage(args), Extra: c.Extra})
	}
	return r, nil
}

// ---- Anthropic Messages API ----

func (a *App) chatAnthropic(ctx context.Context, s AISettings, req ChatRequest, opts chatOptions) (*ChatResponse, error) {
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
	body := map[string]any{"model": req.Model, "max_tokens": req.MaxTokens, "messages": msgs}
	if !opts.noTemperature {
		body["temperature"] = min(req.Temperature, 1)
	}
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
		StopReason string `json:"stop_reason"`
	}
	err := a.postJSON(ctx, base+"/messages", map[string]string{"x-api-key": s.APIKey, "anthropic-version": "2023-06-01"}, body, &out)
	if err != nil {
		return nil, err
	}
	r := &ChatResponse{Truncated: out.StopReason == "max_tokens"}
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
	r, err := a.Chat(ctx, ChatRequest{Messages: []ChatMessage{{Role: "user", Content: "Reply with exactly: OK"}}})
	if err != nil {
		return "", err
	}
	if r.Content == "" {
		if r.Truncated {
			return "", errTruncated
		}
		return "", errors.New("the model answered, but its reply was empty")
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
		Temperature: 0.1,
	})
	if err != nil {
		return "", err
	}
	if r.Truncated {
		return "", errTruncated // never send a customer half a message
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
