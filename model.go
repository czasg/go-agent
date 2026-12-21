package ga

import (
	"encoding/json"
)

type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`

	CacheReadTokens  int `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int `json:"cache_write_tokens,omitempty"`
	ReasoningTokens  int `json:"reasoning_tokens,omitempty"`
}

func (u Usage) Add(o Usage) Usage {
	return Usage{
		PromptTokens:     u.PromptTokens + o.PromptTokens,
		CompletionTokens: u.CompletionTokens + o.CompletionTokens,
		TotalTokens:      u.TotalTokens + o.TotalTokens,
		CacheReadTokens:  u.CacheReadTokens + o.CacheReadTokens,
		CacheWriteTokens: u.CacheWriteTokens + o.CacheWriteTokens,
		ReasoningTokens:  u.ReasoningTokens + o.ReasoningTokens,
	}
}

func (u Usage) Zero() bool {
	return u.PromptTokens == 0 && u.CompletionTokens == 0 && u.TotalTokens == 0 &&
		u.CacheReadTokens == 0 && u.CacheWriteTokens == 0 && u.ReasoningTokens == 0
}

func (u Usage) CacheHitRate() float64 {
	if u.PromptTokens <= 0 {
		return 0
	}
	r := float64(u.CacheReadTokens) / float64(u.PromptTokens)
	if r < 0 {
		return 0
	}
	if r > 1 {
		return 1
	}
	return r
}

const requestOverhead = 3

type ModelRequest struct {
	SystemPrompt string
	Messages     []*Message
	Tools        []ToolSpec
	Params       map[string]any
	Extra        map[string]any
}

func (r *ModelRequest) EstimateTokens() int {
	if r == nil {
		return 0
	}
	n := requestOverhead + textTokens(r.SystemPrompt)
	for _, m := range r.Messages {
		n += m.EstimateTokens()
	}
	if len(r.Tools) > 0 {
		n += toolSpecTokens(r.Tools)
	}
	return n
}

func toolSpecTokens(specs []ToolSpec) int {
	if len(specs) == 0 {
		return 0
	}
	raw, err := json.Marshal(specs)
	if err != nil {
		return 0
	}
	return textTokens(string(raw))
}

type ModelResponse struct {
	Message      *Message
	Usage        Usage
	FinishReason string
	Raw          any
}

type ToolCallDelta struct {
	Index     int
	ID        string
	Name      string
	Arguments string
}

type StreamChunk struct {
	TextDelta     string
	ThinkingDelta string
	ThinkingIndex int
	Signature     string
	Redacted      string
	Reasoning     *Reasoning
	ToolCalls     []ToolCallDelta
	FinishReason  string
	Usage         *Usage
}

type Model interface {
	Name() string
	Generate(s *Context, req *ModelRequest) (*ModelResponse, error)
}

// Windowed 是 Model 的可选能力：声明上下文窗口（token）
type Windowed interface {
	ContextWindow() int
}

// ContextWindowOf 取模型的上下文窗口
func ContextWindowOf(m Model) int {
	w, ok := m.(Windowed)
	if !ok {
		return 0
	}
	return w.ContextWindow()
}

type ModelStream interface {
	Recv() (*StreamChunk, error)
	Close() error
}

type StreamModel interface {
	Model
	Stream(s *Context, req *ModelRequest) (ModelStream, error)
}

type ModelMiddleware func(next Model) Model

// ModelWrap 是中间件的 "先包 Generate" 部分，它永远只实现 Model。
// 想同时拦截流式，用 WrapModel 构造：内层支持流式时它返回的会是 StreamWrap。
//
//	m := ga.UseModel(raw, func(next ga.Model) ga.Model {
//		return ga.WrapModel(next, func(s *ga.Context, req *ga.ModelRequest) (*ga.ModelResponse, error) {
//			req.Params["temperature"] = 0.2
//			return next.Generate(s, req)
//		}, nil)
//	})
type ModelWrap struct {
	Inner        Model
	GenerateFunc func(s *Context, req *ModelRequest) (*ModelResponse, error)
}

func (w *ModelWrap) Name() string { return w.Inner.Name() }

func (w *ModelWrap) ContextWindow() int { return ContextWindowOf(w.Inner) }

func (w *ModelWrap) Generate(s *Context, req *ModelRequest) (*ModelResponse, error) {
	if w.GenerateFunc == nil {
		return w.Inner.Generate(s, req)
	}
	return w.GenerateFunc(s, req)
}

// StreamWrap 只在内层支持流式时构造，它注定实现 StreamModel。
// StreamFunc 为空则透传内层。
type StreamWrap struct {
	*ModelWrap
	StreamFunc func(s *Context, req *ModelRequest) (ModelStream, error)
}

func (w *StreamWrap) Stream(s *Context, req *ModelRequest) (ModelStream, error) {
	if w.StreamFunc != nil {
		return w.StreamFunc(s, req)
	}
	return w.ModelWrap.Inner.(StreamModel).Stream(s, req)
}

// WrapModel 按内层能否流式决定返回的形态：
// 内层不支持流式就只返回纯 Model，内核不会走流式路径。
func WrapModel(inner Model, gen func(s *Context, req *ModelRequest) (*ModelResponse, error), stream func(s *Context, req *ModelRequest) (ModelStream, error)) Model {
	w := &ModelWrap{Inner: inner, GenerateFunc: gen}
	if _, ok := inner.(StreamModel); ok {
		return &StreamWrap{ModelWrap: w, StreamFunc: stream}
	}
	return w
}

func UseModel(m Model, mws ...ModelMiddleware) Model {
	if m == nil {
		return nil
	}
	for i := len(mws) - 1; i >= 0; i-- {
		if mws[i] == nil {
			continue
		}
		m = mws[i](m)
	}
	return m
}
