// Package compact 让模型自己管理上下文，而不是由框架替它删历史。
//
// 框架只做两件它才有资格做的事：算 token 用量、到阈值时提醒模型。压什么、留什么、丢掉
// 什么，交给模型在工具调用里决定。三类信息因此各有归处：
//
//	约束与目标   写在 system prompt 里，任何压缩都碰不到
//	决策与进展   compact 工具的 digest 参数，跨压缩存活、整体替换不累积漂移
//	原始证据     归档到磁盘，recall 按需取回
//
// notes 是模型自己的持久便签，不占历史 token。
//
// 摘要、笔记、归档全部落在 Dir 里，每轮由本 hook 读回。Dir 就是会话目录：指向同一个 Dir
// 的两条会话共用同一份摘要与笔记。
//
// Dir 里没有对话历史。messages 只在 Context 里，谁持有会话谁负责恢复：
// 新会话要用 ga.WithHistory(c.Messages()) 把上一次的历史装回去，
// compact 才能接着往下压。
//
// 不传 WithDir 的多个会话共用 .ga/compact，即同一个「默认会话」：摘要互相覆盖，recall 也能
// 搜到别人的归档。按会话隔离 Dir 是调用方的责任。嵌套 run（子 agent）不适用这条：它们
// 一律在 Dir 下按 RunID 开子目录，不会和父会话混在一起。
//
// 重写延后到 OnTurnEnd，而不是在工具里当场改历史，有两个理由：
//
//   - 同轮的工具是并行跑的（execTools 起 goroutine）。在工具里改全局历史，等于多个
//     compact 调用各拿一份快照竞态写回，可能重复归档、互相覆盖。
//   - 工具执行期间本轮还没有结束，此刻改历史让"本轮消息"处于半成品状态，语义上不好解释。
//
// 延后到轮边界后，历史是稳定快照，多次 compact 调用合并成一次重写。
// 切割点始终落在 user 消息边界（见 splitPoint），所以不会把 assistant 的 tool_calls
// 和配对的 tool 结果拆到两边。
package compact

import (
	"strings"

	ga "github.com/czasg/go-agent"
)

const (
	DefaultTokenLimit = 100000
	DefaultRatio      = 0.65
	DefaultKeepRounds = 3
	DefaultMaxNote    = 4000
	DefaultMaxDigest  = 4000

	toolNote    = "compact_note"
	toolCompact = "compact"
	toolRecall  = "compact_recall"

	statePending = "compact.pending"

	sectionDigest = "compact.digest"
	sectionNotes  = "compact.notes"

	defaultDir = ".ga/compact"
)

type Options struct {
	TokenLimit    int
	ContextWindow int
	KeepRounds    int
	MaxNote       int
	MaxDigest     int
	Dir           string
}

type Option func(*Options)

// WithTokenLimit 直接指定触发阈值（绝对 token 数）
func WithTokenLimit(n int) Option {
	return func(o *Options) {
		if n > 0 {
			o.TokenLimit = n
		}
	}
}

// WithContextWindow 显式声明模型的上下文窗口，阈值取窗口的 DefaultRatio
func WithContextWindow(n int) Option {
	return func(o *Options) {
		if n > 0 {
			o.ContextWindow = n
		}
	}
}

// WithKeepRounds 保留最近 n 个用户轮次（一次提问算一轮），压缩不会碰到它们。
func WithKeepRounds(n int) Option {
	return func(o *Options) {
		if n > 0 {
			o.KeepRounds = n
		}
	}
}

func WithMaxNote(n int) Option {
	return func(o *Options) {
		if n > 0 {
			o.MaxNote = n
		}
	}
}

func WithMaxDigest(n int) Option {
	return func(o *Options) {
		if n > 0 {
			o.MaxDigest = n
		}
	}
}

func WithDir(dir string) Option {
	return func(o *Options) {
		if dir = strings.TrimSpace(dir); dir != "" {
			o.Dir = dir
		}
	}
}

type Hook struct {
	opts Options
}

// New 创建压缩插件。Hook 同时是工具提供者和 TurnStart/TurnEnd 钩子，三样一起装上：
//
//	h := compact.New(
//		compact.WithContextWindow(200000),
//		compact.WithDir("./.ga/session-a"),
//	)
//	a := ga.New(
//		ga.WithModel(m),
//		ga.WithHooks(h),
//		ga.WithTools(h.Tools()...),
//	)
//
// 阈值：WithContextWindow 给模型窗口、按 DefaultRatio 折算，WithTokenLimit 直接指定，
// 后者优先。到阈值时 OnTurnStart 注入一条提示（只进本次请求，不落历史），由模型决定
// note 什么、compact 压到哪。压缩在 OnTurnEnd 落地。
//
// 会话隔离靠 Dir：不传则所有会话共用 .ga/compact，摘要互相覆盖；按会话划分目录由调用方负责。
func New(opts ...Option) *Hook {
	o := Options{KeepRounds: DefaultKeepRounds, MaxNote: DefaultMaxNote}
	for _, fn := range opts {
		if fn != nil {
			fn(&o)
		}
	}
	if o.MaxNote <= 0 {
		o.MaxNote = DefaultMaxNote
	}
	if o.MaxDigest <= 0 {
		o.MaxDigest = DefaultMaxDigest
	}
	return &Hook{opts: o}
}

// limit 取所有候选阈值里最小的
func (h *Hook) limit(c *ga.Context) int {
	best := 0
	for _, n := range []int{h.opts.TokenLimit, windowLimit(h.opts.ContextWindow), windowLimit(modelWindow(c))} {
		if n > 0 && (best == 0 || n < best) {
			best = n
		}
	}
	if best == 0 {
		return DefaultTokenLimit
	}
	return best
}

func modelWindow(c *ga.Context) int {
	if c == nil || c.Agent == nil {
		return 0
	}
	return ga.ContextWindowOf(c.Agent.Model)
}

func windowLimit(n int) int {
	if n <= 0 {
		return 0
	}
	return int(float64(n) * DefaultRatio)
}

func (h *Hook) TokenLimit() int { return h.opts.TokenLimit }

func (h *Hook) Tools() []*ga.Tool {
	return []*ga.Tool{h.noteTool(), h.compactTool(), h.recallTool()}
}

func (h *Hook) Hooks() ga.Hooks {
	return ga.Hooks{}.OnTurnStart(h.OnTurnStart).OnTurnEnd(h.OnTurnEnd)
}

func (h *Hook) OnTurnStart(c *ga.Context) ga.Decision {
	h.render(c)
	if !h.overLimit(c) {
		return ga.Next()
	}
	c.Inject(ga.UserMessage(h.hint(c)), ga.ScopeCall)
	return ga.Next()
}

// render 把 digest 和 notes 写进 system section。内容每轮从目录读，目录在就还在。
func (h *Hook) render(c *ga.Context) {
	if c == nil || c.Agent == nil {
		return
	}
	c.SetSystemSection(sectionDigest, h.digestText(c))
	c.SetSystemSection(sectionNotes, h.notesText(c))
}

func stateString(c *ga.Context, key string) string {
	s, _ := c.State(key)
	return s
}

func (h *Hook) digestText(c *ga.Context) string {
	s := readText(h.digestPath(c))
	if strings.TrimSpace(s) == "" {
		return ""
	}
	return "[历史摘要]\n" + s + "\n\n（更早的对话已压缩归档，原文可用 " + toolRecall + " 按关键词取回。）"
}

func (h *Hook) notesText(c *ga.Context) string {
	s := readText(h.notesPath(c))
	if strings.TrimSpace(s) == "" {
		return ""
	}
	return "[工作笔记]\n" + s
}
