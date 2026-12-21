package task

import (
	"encoding/json"
	"fmt"
	"strings"

	ga "github.com/czasg/go-agent"
)

const (
	toolName        = "task"
	selfName        = "self"
	defaultMaxDepth = 2
)

type Options struct {
	agents   map[string]*ga.Agent
	order    []string
	events   ga.EventsMode
	history  HistoryMode
	maxDepth int
	filter   func(a *ga.Agent) *ga.Agent
}

// HistoryMode 决定子智能体起步时的历史。
type HistoryMode string

const (
	HistoryNoneMode    HistoryMode = "none"
	HistoryInheritMode HistoryMode = "inherit"
)

type Option func(*Options)

// WithHistory 指定子智能体的历史来源：
//
//	HistoryNoneMode    空历史起步（默认，子任务必须自包含）
//	HistoryInheritMode 继承调用方的全部历史
func WithHistory(h HistoryMode) Option {
	return func(o *Options) {
		switch h {
		case HistoryNoneMode, HistoryInheritMode:
			o.history = h
		}
	}
}

func WithMaxDepth(n int) Option {
	return func(o *Options) {
		if n > 0 {
			o.maxDepth = n
		}
	}
}

// WithFilter 在克隆子智能体之后再过一道：调工具集、换模型、缩轮次都在这做。
func WithFilter(fn func(a *ga.Agent) *ga.Agent) Option {
	return func(o *Options) {
		if fn != nil {
			o.filter = fn
		}
	}
}

func WithAgent(a *ga.Agent) Option {
	if a == nil {
		panic("task.WithAgent: agent 不能为 nil")
	}
	if a.Name == "" {
		panic("task.WithAgent: agent 名称不能为空，请用 ga.WithName 设置")
	}
	if a.Description == "" {
		panic("task.WithAgent: agent 描述不能为空，请用 ga.WithDescription 设置")
	}
	if a.Name == selfName {
		panic("task.WithAgent: 名称 " + selfName + " 是当前智能体的保留名，请改名")
	}
	return func(o *Options) {
		if o.agents == nil {
			o.agents = map[string]*ga.Agent{}
		}
		if _, ok := o.agents[a.Name]; !ok {
			o.order = append(o.order, a.Name)
		}
		o.agents[a.Name] = a
	}
}

func WithEvents(mode ga.EventsMode) Option {
	return func(o *Options) { o.events = mode }
}

type Task struct {
	opts Options
	tool *ga.Tool
}

// New 创建派活工具：模型可以把一段独立子任务交给另一轮智能体去跑，返回值是它的最终回答。
//
//	helper := ga.New(
//		ga.WithName("explorer"),
//		ga.WithDescription("只读探索者：检索并阅读代码，返回自包含的结论"),
//		ga.WithModel(m),
//	)
//	t := task.New(task.WithAgent(helper))
//	a := ga.New(ga.WithModel(m), t.Options()...)
//
// 不传 WithAgent 时目标只有 self，即当前智能体自己的克隆（工具与配置相同）。
// 子 agent 起步历史由 WithHistory 决定，默认空、并摘掉 task 工具本身，最多嵌套 2 层。
// 事件默认透传给父（EventsTransparent），可用 WithEvents 改。WithAgent 缺 Name 或
// Description 会在构造时 panic，因为这两项要写进工具描述给模型看。
func New(opts ...Option) *Task {
	o := Options{events: ga.EventsTransparent, history: HistoryNoneMode, maxDepth: defaultMaxDepth}
	for _, fn := range opts {
		if fn != nil {
			fn(&o)
		}
	}

	t := &Task{opts: o}
	t.tool = ga.NewToolRaw(toolName, t.description(), t.params(), t.execute)
	return t
}

func (t *Task) Tool() *ga.Tool { return t.tool }

func (t *Task) Tools() []*ga.Tool { return []*ga.Tool{t.tool} }

func (t *Task) Names() []string {
	return append([]string(nil), t.opts.order...)
}

func (t *Task) description() string {
	base := "把一段独立的子任务派给一个智能体去跑：它只带自己的 system 与工具，看不到本次对话，" +
		"所以 task 描述必须自包含（目标 + 输入 + 验收标准）。"
	if len(t.opts.order) == 0 {
		return base + "目标只有 self：当前智能体自己的另一轮，工具与配置相同。"
	}
	targets := append([]string{selfName + "（当前智能体自己，工具与配置相同）"}, t.describeAgents()...)
	return base + "可用目标：" + strings.Join(targets, "；")
}

func (t *Task) describeAgents() []string {
	out := make([]string, 0, len(t.opts.order))
	for _, name := range t.opts.order {
		out = append(out, name+"（"+t.opts.agents[name].Description+"）")
	}
	return out
}

type args struct {
	Agent string `json:"agent"`
	Task  string `json:"task"`
}

func (t *Task) params() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"agent": map[string]any{
				"type":        "string",
				"description": "目标智能体名称",
				"enum":        append([]string{selfName}, t.Names()...),
			},
			"task": map[string]any{
				"type":        "string",
				"description": "子任务的完整描述，须自包含（智能体看不到本次对话），包含目标与验收标准",
			},
		},
		"required":             []string{"agent", "task"},
		"additionalProperties": false,
	}
}

func (t *Task) Options() []ga.Option {
	return []ga.Option{ga.WithTools(t.tool)}
}

func (t *Task) execute(c *ga.Context, raw json.RawMessage) *ga.ToolResult {
	var in args
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &in); err != nil {
			return ga.Result("参数解析失败: " + err.Error()).AsErr()
		}
	}
	if c == nil || c.Agent == nil {
		return ga.Result("task 缺少父 agent").AsErr()
	}
	prompt := strings.TrimSpace(in.Task)
	if prompt == "" {
		return ga.Result("task 不能为空").AsErr()
	}
	name := strings.TrimSpace(in.Agent)
	var sub *ga.Agent
	if name == selfName {
		sub = c.Agent.Clone()
	} else {
		target, ok := t.opts.agents[name]
		if !ok {
			return ga.Result("智能体不存在: " + name + "；可用：" + strings.Join(append([]string{selfName}, t.opts.order...), "、")).AsErr()
		}
		sub = target.Clone()
	}
	sub = sub.WithoutHistory()
	sub.Tools.Remove(toolName)
	if t.opts.filter != nil {
		if next := t.opts.filter(sub); next != nil {
			sub = next
		}
	}

	var history []*ga.Message
	if t.opts.history == HistoryInheritMode {
		history = inherited(c.Messages())
	}

	out, err := runSub(c, sub, t.opts.events, history, prompt, t.opts.maxDepth)
	if err != nil {
		return ga.Err(err)
	}
	return ga.Result(out)
}

func inherited(msgs []*ga.Message) []*ga.Message {
	if n := len(msgs); n > 0 {
		if last := msgs[n-1]; last != nil && len(last.ToolCalls) > 0 {
			msgs = msgs[:n-1]
		}
	}
	return msgs
}

func runSub(c *ga.Context, sub *ga.Agent, mode ga.EventsMode, history []*ga.Message, prompt string, maxDepth int) (string, error) {
	if maxDepth > 0 && c.Depth+1 > maxDepth {
		return "", fmt.Errorf("子智能体嵌套超过 %d 层，已中止", maxDepth)
	}
	child := c.Child(sub, mode)
	defer child.Close()
	if len(history) > 0 {
		child.Append(history...)
	}
	res, err := child.Run(child.RunContext(), ga.UserMessage(prompt))
	if err != nil {
		return "", err
	}
	if res == nil || res.Message == nil || res.Message.Text() == "" {
		return "(子任务完成但没有输出)", nil
	}
	ans := res.Message.Text()
	switch res.Reason {
	case ga.StopMaxTurns:
		return ans + "\n\n[子任务达到轮次上限，结果可能不完整]", nil
	case ga.StopTruncated:
		return ans + "\n\n[子任务输出被截断（达到 max_tokens），结果不完整]", nil
	}
	return ans, nil
}
