package openai

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/czasg/go-agent"
)

type Config struct {
	APIKey          string
	BaseURL         string
	Model           string
	MaxTokens       int
	HTTPClient      *http.Client
	Headers         map[string]string
	OrgID           string
	ReplayReasoning *bool
	ContextWindow   int
}

type Client struct {
	cfg Config
	hc  *http.Client
}

func New(cfg Config) *Client {
	cfg, hc := normalize(cfg)
	return &Client{cfg: cfg, hc: hc}
}

func normalize(cfg Config) (Config, *http.Client) {
	cfg.BaseURL = strings.TrimSpace(cfg.BaseURL)
	cfg.APIKey = strings.TrimSpace(cfg.APIKey)
	cfg.Model = strings.TrimSpace(cfg.Model)
	cfg.OrgID = strings.TrimSpace(cfg.OrgID)
	if cfg.MaxTokens < 0 {
		cfg.MaxTokens = 0
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = "https://api.openai.com/v1"
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	if cfg.Headers == nil {
		cfg.Headers = map[string]string{}
	}
	for k, v := range cfg.Headers {
		cfg.Headers[k] = strings.TrimSpace(v)
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{}
	}
	return cfg, hc
}

func (c *Client) Name() string {
	if c.cfg.Model == "" {
		return "openai"
	}
	return c.cfg.Model
}

func (c *Client) ContextWindow() int { return c.cfg.ContextWindow }

func (c *Client) Generate(s *ga.Context, req *ga.ModelRequest) (*ga.ModelResponse, error) {
	p, err := c.payload(req, false)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	httpReq, err := newRequest(s.RunContext(), c.cfg, "/chat/completions", body)
	if err != nil {
		return nil, err
	}
	data, err := postJSON(c.hc, httpReq)
	if err != nil {
		return nil, err
	}
	var out chatResponse
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("openai: decode response: %w", err)
	}
	if out.Error != nil && out.Error.Message != "" {
		return nil, errors.New("openai: " + out.Error.Message)
	}
	return out.toGA()
}

func (c *Client) Stream(s *ga.Context, req *ga.ModelRequest) (ga.ModelStream, error) {
	p, err := c.payload(req, true)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	httpReq, err := newRequest(s.RunContext(), c.cfg, "/chat/completions", body)
	if err != nil {
		return nil, err
	}
	rc, sc, err := openStream(c.hc, httpReq)
	if err != nil {
		return nil, err
	}
	return &sseStream{body: rc, sc: sc}, nil
}

func (c *Client) payload(req *ga.ModelRequest, stream bool) (map[string]any, error) {
	p := map[string]any{"model": c.cfg.Model}
	if c.cfg.MaxTokens > 0 {
		p["max_tokens"] = c.cfg.MaxTokens
	}

	msgs := make([]any, 0, len(req.Messages)+1)
	if req.SystemPrompt != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": req.SystemPrompt})
	}
	lastUser := -1
	for i, m := range req.Messages {
		if m != nil && m.Role == ga.RoleUser {
			lastUser = i
		}
	}
	replay := c.cfg.ReplayReasoning == nil || *c.cfg.ReplayReasoning
	for i, m := range req.Messages {
		if m == nil {
			continue
		}
		mj, err := messageJSON(m)
		if err != nil {
			return nil, err
		}
		if replay && replayReasoning(req.Messages, i, lastUser) {
			mj["reasoning_content"] = m.ReasoningContent
		}
		msgs = append(msgs, mj)
	}
	p["messages"] = msgs

	if len(req.Tools) > 0 {
		tools := make([]any, 0, len(req.Tools))
		for _, t := range req.Tools {
			params := t.Parameters
			if params == nil {
				params = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			tools = append(tools, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        t.Name,
					"description": t.Description,
					"parameters":  params,
				},
			})
		}
		p["tools"] = tools
	}

	for k, v := range req.Params {
		p[k] = v
	}
	for k, v := range req.Extra {
		p[k] = v
	}
	if stream {
		p["stream"] = true
		p["stream_options"] = map[string]any{"include_usage": true}
	}
	return p, nil
}

func replayReasoning(msgs []*ga.Message, i, lastUser int) bool {
	if i <= lastUser || msgs[i].Role != ga.RoleAssistant || msgs[i].ReasoningContent == "" {
		return false
	}
	return i+1 < len(msgs) && msgs[i+1] != nil && msgs[i+1].Role == ga.RoleTool
}

func messageJSON(m *ga.Message) (map[string]any, error) {
	out := map[string]any{"role": string(m.Role)}

	if m.Role == ga.RoleTool {
		for _, p := range m.MultiContent {
			if p.Type == ga.PartImage {
				return nil, fmt.Errorf("openai: 工具 %q 的结果带图片，Chat Completions 的 tool 消息只接受文本；请改成文本结果，或改用 Responses API", m.Name)
			}
		}
		out["content"] = m.Text()
		if m.ToolCallID != "" {
			out["tool_call_id"] = m.ToolCallID
		}
		if m.Name != "" {
			out["name"] = m.Name
		}
		return out, nil
	}

	if len(m.MultiContent) > 0 {
		parts := make([]any, 0, len(m.MultiContent)+1)
		if m.Content != "" {
			parts = append(parts, map[string]any{"type": "text", "text": m.Content})
		}
		for _, p := range m.MultiContent {
			switch p.Type {
			case ga.PartImage:
				img := map[string]any{"url": imageURL(p)}
				if p.Detail != "" {
					img["detail"] = p.Detail
				}
				parts = append(parts, map[string]any{"type": "image_url", "image_url": img})
			case ga.PartText:
				parts = append(parts, map[string]any{"type": "text", "text": p.Text})
			}
		}
		if len(parts) == 0 {
			out["content"] = " "
		} else {
			out["content"] = parts
		}
	} else {
		out["content"] = m.Content
	}

	if len(m.ToolCalls) > 0 {
		calls := make([]any, 0, len(m.ToolCalls))
		for _, tc := range m.ToolCalls {
			args := strings.TrimSpace(string(tc.Arguments))
			if args == "" {
				args = "{}"
			}
			calls = append(calls, map[string]any{
				"id":   tc.ID,
				"type": "function",
				"function": map[string]any{
					"name":      tc.Name,
					"arguments": args,
				},
			})
		}
		out["tool_calls"] = calls
	}
	if m.Name != "" {
		out["name"] = m.Name
	}
	return out, nil
}

func imageURL(p ga.Part) string {
	if p.Data == "" {
		return p.URL
	}
	mime := p.MimeType
	if mime == "" {
		mime = "image/png"
	}
	return "data:" + mime + ";base64," + p.Data
}

type chatResponse struct {
	Choices []struct {
		Message struct {
			Role             string  `json:"role"`
			Content          *string `json:"content"`
			ReasoningContent string  `json:"reasoning_content"`
			Reasoning        string  `json:"reasoning"`
			ToolCalls        []struct {
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage usageJSON `json:"usage"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}

type usageJSON struct {
	PromptTokens          int `json:"prompt_tokens"`
	CompletionTokens      int `json:"completion_tokens"`
	TotalTokens           int `json:"total_tokens"`
	PromptCacheHitTokens  int `json:"prompt_cache_hit_tokens"`
	PromptCacheMissTokens int `json:"prompt_cache_miss_tokens"`
	PromptTokensDetails   struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails struct {
		ReasoningTokens int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

func (u usageJSON) toGA() ga.Usage {
	out := ga.Usage{
		PromptTokens:     u.PromptTokens,
		CompletionTokens: u.CompletionTokens,
		TotalTokens:      u.TotalTokens,
		ReasoningTokens:  u.CompletionTokensDetails.ReasoningTokens,
	}
	cached := u.PromptTokensDetails.CachedTokens
	if u.PromptCacheHitTokens > 0 {
		cached = u.PromptCacheHitTokens
	}
	out.CacheReadTokens = cached
	if out.TotalTokens == 0 {
		out.TotalTokens = out.PromptTokens + out.CompletionTokens
	}
	return out
}

func (r chatResponse) toGA() (*ga.ModelResponse, error) {
	if len(r.Choices) == 0 {
		return nil, errors.New("openai: empty choices")
	}
	ch := r.Choices[0]
	msg := &ga.Message{Role: ga.RoleAssistant}
	if ch.Message.Content != nil {
		msg.Content = *ch.Message.Content
	}
	if t := firstNonEmpty(ch.Message.ReasoningContent, ch.Message.Reasoning); t != "" {
		msg.ReasoningContent = t
	}
	for _, tc := range ch.Message.ToolCalls {
		args := strings.TrimSpace(tc.Function.Arguments)
		if args == "" {
			args = "{}"
		}
		name := tc.Function.Name
		id := tc.ID
		if id == "" {
			id = "call_" + name
		}
		msg.ToolCalls = append(msg.ToolCalls, ga.ToolCall{
			ID:        id,
			Name:      name,
			Arguments: json.RawMessage(args),
		})
	}
	usage := r.Usage.toGA()
	u := usage
	msg.Usage = &u
	return &ga.ModelResponse{
		Message:      msg,
		Usage:        usage,
		FinishReason: ch.FinishReason,
		Raw:          r,
	}, nil
}

type sseStream struct {
	body io.ReadCloser
	sc   *bufio.Scanner
	done bool
}

func (s *sseStream) Recv() (*ga.StreamChunk, error) {
	if s.done {
		return nil, io.EOF
	}
	for s.sc.Scan() {
		line := strings.TrimSpace(s.sc.Text())
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" {
			continue
		}
		if data == "[DONE]" {
			s.done = true
			return nil, io.EOF
		}
		var chunk chatChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return nil, fmt.Errorf("openai: decode chunk: %w", err)
		}
		if chunk.Error != nil && chunk.Error.Message != "" {
			s.done = true
			return nil, errors.New("openai: " + chunk.Error.Message)
		}
		out := chunk.toGA()
		if out == nil {
			continue
		}
		return out, nil
	}
	if err := s.sc.Err(); err != nil {
		s.done = true
		return nil, err
	}
	s.done = true
	return nil, io.EOF
}

func (s *sseStream) Close() error {
	return s.body.Close()
}

type chatChunk struct {
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
			Reasoning        string `json:"reasoning"`
			ToolCalls        []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *usageJSON `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func (c chatChunk) toGA() *ga.StreamChunk {
	out := &ga.StreamChunk{}
	if c.Usage != nil {
		u := c.Usage.toGA()
		out.Usage = &u
	}
	if len(c.Choices) == 0 {
		if out.Usage == nil {
			return nil
		}
		return out
	}
	ch := c.Choices[0]
	out.TextDelta = ch.Delta.Content
	out.ThinkingDelta = firstNonEmpty(ch.Delta.ReasoningContent, ch.Delta.Reasoning)
	out.FinishReason = ch.FinishReason
	for _, tc := range ch.Delta.ToolCalls {
		out.ToolCalls = append(out.ToolCalls, ga.ToolCallDelta{
			Index:     tc.Index,
			ID:        tc.ID,
			Name:      tc.Function.Name,
			Arguments: tc.Function.Arguments,
		})
	}
	return out
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
