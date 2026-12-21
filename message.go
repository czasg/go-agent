package ga

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"
)

type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

const (
	metaIsError = "is_error"
)

const (
	PartText  = "text"
	PartImage = "image"
)

type Part struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	URL      string `json:"url,omitempty"`
	Data     string `json:"data,omitempty"` // 图片的 base64 内容，不含 data: 前缀
	Detail   string `json:"detail,omitempty"`
	MimeType string `json:"mime_type,omitempty"`
}

type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

type Reasoning struct {
	Type      string `json:"type,omitempty"`
	ID        string `json:"id,omitempty"`
	Text      string `json:"text,omitempty"`
	Signature string `json:"signature,omitempty"`
	Data      string `json:"data,omitempty"`
}

// Message 进入历史后即视为只读：Messages、TurnMessages、RunMessages 返回的都是
// 历史里的同一份指针，任何字段改动都不会被同步回来。要改走 Agent.Update / Set / Edit，
// 它们会克隆并替换指针。框架只回写两类消息：Append 等入历史入口补空 ID、CreatedAt，
// 以及模型刚返回、还没入历史的那条。
type Message struct {
	ID               string         `json:"id"`
	Role             Role           `json:"role"`
	Content          string         `json:"content,omitempty"`
	ReasoningContent string         `json:"reasoning_content,omitempty"`
	Reasoning        []Reasoning    `json:"reasoning,omitempty"`
	MultiContent     []Part         `json:"multi_content,omitempty"`
	ToolCalls        []ToolCall     `json:"tool_calls,omitempty"`
	ToolCallID       string         `json:"tool_call_id,omitempty"`
	Name             string         `json:"name,omitempty"`
	Meta             map[string]any `json:"meta,omitempty"`
	Usage            *Usage         `json:"usage,omitempty"`
	CreatedAt        time.Time      `json:"created_at"`
}

// newID 生成 UUID v4。
func newID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	s := hex.EncodeToString(b[:])
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:]
}

func SystemMessage(s string) *Message {
	return &Message{Role: RoleSystem, Content: s}
}

func UserMessage(s string) *Message {
	return &Message{Role: RoleUser, Content: s}
}

func AssistantMessage(s string) *Message {
	return &Message{Role: RoleAssistant, Content: s}
}

func ToolMessage(callID, name, s string) *Message {
	return &Message{Role: RoleTool, ToolCallID: callID, Name: name, Content: s}
}

func ImagePart(url string) Part {
	return Part{Type: PartImage, URL: url}
}

func ImageData(mimeType, data string) Part {
	return Part{Type: PartImage, MimeType: mimeType, Data: data}
}

func TextPart(s string) Part {
	return Part{Type: PartText, Text: s}
}

func (m *Message) Text() string {
	if m == nil {
		return ""
	}
	if len(m.MultiContent) == 0 {
		return m.Content
	}
	var b strings.Builder
	if m.Content != "" {
		b.WriteString(m.Content)
	}
	for _, p := range m.MultiContent {
		if p.Type != PartText || p.Text == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(p.Text)
	}
	return b.String()
}

const (
	messageOverhead  = 4
	toolCallOverhead = 4
	imageTokens      = 85
)

func (m *Message) EstimateTokens() int {
	if m == nil {
		return 0
	}
	n := messageOverhead + textTokens(m.Content) + textTokens(m.ReasoningContent)
	for _, tc := range m.ToolCalls {
		n += toolCallOverhead + textTokens(tc.Name) + textTokens(string(tc.Arguments))
	}
	for _, p := range m.MultiContent {
		switch p.Type {
		case PartText:
			n += textTokens(p.Text)
		case PartImage:
			n += imageTokens
		}
	}
	return n
}

// textTokens 估算一段文本的 token 系数
const (
	asciiPerToken = 4.0
	cjkWeight     = 0.75
	punctWeight   = 1.2
)

func textTokens(s string) int {
	if s == "" {
		return 0
	}
	ascii, cjk, punct := 0, 0, 0
	for _, r := range s {
		switch {
		case r < utf8.RuneSelf:
			ascii++
		case isWidePunct(r):
			punct++
		default:
			cjk++
		}
	}
	n := float64(ascii)/asciiPerToken + float64(cjk)*cjkWeight + float64(punct)*punctWeight
	if n < 1 {
		return 1
	}
	return int(n + 0.5)
}

func isWidePunct(r rune) bool {
	switch {
	case r >= 0x3000 && r <= 0x303F: // CJK 标点
		return true
	case r >= 0xFF00 && r <= 0xFFEF: // 全角 ASCII、全角标点
		return true
	case r >= 0x2018 && r <= 0x201F: // “”‘’
		return true
	case r == 0x2026 || r == 0x2014 || r == 0x2013: // … — –
		return true
	}
	return false
}

func Tokens(msgs []*Message) int {
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m == nil || m.Role != RoleAssistant || m.Usage == nil || m.Usage.TotalTokens <= 0 {
			continue
		}
		total := m.Usage.TotalTokens
		for _, later := range msgs[i+1:] {
			total += later.EstimateTokens()
		}
		return total
	}
	total := 0
	for _, m := range msgs {
		total += m.EstimateTokens()
	}
	return total
}

func (m *Message) Empty() bool {
	if m == nil {
		return true
	}
	return m.Content == "" && m.ReasoningContent == "" && len(m.Reasoning) == 0 &&
		len(m.MultiContent) == 0 && len(m.ToolCalls) == 0
}

func (m *Message) SetMeta(k string, v any) *Message {
	if m == nil {
		return m
	}
	if m.Meta == nil {
		m.Meta = map[string]any{}
	}
	m.Meta[k] = v
	return m
}

func (m *Message) MetaValue(k string) (any, bool) {
	if m == nil || m.Meta == nil {
		return nil, false
	}
	v, ok := m.Meta[k]
	return v, ok
}

func (m *Message) Clone() *Message {
	if m == nil {
		return nil
	}
	out := *m
	if len(m.Reasoning) > 0 {
		out.Reasoning = append([]Reasoning(nil), m.Reasoning...)
	}
	if len(m.MultiContent) > 0 {
		out.MultiContent = append([]Part(nil), m.MultiContent...)
	}
	if len(m.ToolCalls) > 0 {
		out.ToolCalls = make([]ToolCall, len(m.ToolCalls))
		for i, tc := range m.ToolCalls {
			out.ToolCalls[i] = tc
			if tc.Arguments != nil {
				out.ToolCalls[i].Arguments = append(json.RawMessage(nil), tc.Arguments...)
			}
		}
	}
	if m.Meta != nil {
		out.Meta = make(map[string]any, len(m.Meta))
		for k, v := range m.Meta {
			out.Meta[k] = v
		}
	}
	if m.Usage != nil {
		u := *m.Usage
		out.Usage = &u
	}
	return &out
}
