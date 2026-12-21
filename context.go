package ga

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Scope int

const (
	ScopeHistory Scope = -1 // 落历史，不挂请求
	ScopeCall    Scope = 1  // 只挂下一次请求
)

// ScopeFor 让注入的消息连续挂接下来 n 次模型调用，不落历史。
func ScopeFor(n int) Scope {
	if n < 0 {
		return ScopeHistory
	}
	if n == 0 {
		return ScopeCall
	}
	return Scope(n)
}

// staged 是一条等待结算的注入消息。live 为负表示结算时落历史，否则是还能活几次请求。
type staged struct {
	msg  *Message
	live int
}

type EventsMode int

const (
	EventsSilent EventsMode = iota
	EventsTransparent
	EventsOwn
)

// Context 是一条会话：历史、注入、用量。用 NewContext 建，c.Run(ctx, input...) 推进。
type Context struct {
	Agent  *Agent
	RunID  string
	Parent string
	Root   string
	Depth  int
	Runs   int

	tools *ToolBox

	Turn       int
	StopTool   *ToolCall
	Final      *Message
	StopReason StopReason

	mu       sync.Mutex
	emitter  Emitter
	span     string
	parent   *Context
	mode     EventsMode
	internal bool

	instruction string
	messages    []*Message
	staged      []staged
	runAdded    []*Message
	turnAdded   []*Message
	sysSec      map[string]string
	usage       Usage
	turnUsage   Usage
	runUsage    Usage
	data        map[string]string

	aborted atomic.Bool
	closed  atomic.Bool

	// 最近一次 Run 的取消链。
	ctx context.Context

	running atomic.Bool

	stampMu    sync.Mutex
	stampRun   time.Time
	stampTurn  time.Time
	stampModel time.Time
}

// RunContext 是本次 Run 的取消链，工具/hook 从 ctx 取值时用它。
func (c *Context) RunContext() context.Context {
	if c == nil || c.ctx == nil {
		return context.Background()
	}
	return c.ctx
}

// setRunContext 记录这一次 Run 的取消链。
func (c *Context) setRunContext(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	c.ctx = ctx
}

func (c *Context) Tools() *ToolBox {
	if c == nil {
		return nil
	}
	return c.tools
}

// Inject 把消息挂进暂存区，模型调用前统一结算。
// 那之前历史可能是「tool_calls 已发、结果未回」，工具里、钩子里、别的 goroutine 里随时调都安全。
func (c *Context) Inject(m *Message, s Scope) {
	if c == nil || m == nil {
		return
	}
	c.mu.Lock()
	c.staged = append(c.staged, staged{msg: m, live: int(s)})
	c.mu.Unlock()
}

// settleStaged 在模型调用前结算：负数 live 落历史，其余挂本次请求。
// 返回本次请求要附上的全部注入消息（含刚落历史的那几条）。
func (c *Context) settleStaged() []*Message {
	c.mu.Lock()
	queue := c.staged
	c.staged = nil
	c.mu.Unlock()

	out := make([]*Message, 0, len(queue))
	var history []*Message
	var kept []staged
	for _, s := range queue {
		out = append(out, s.msg)
		if s.live < 0 {
			history = append(history, s.msg)
			continue
		}
		if s.live--; s.live > 0 {
			kept = append(kept, s)
		}
	}

	c.produce(history...)
	if len(kept) > 0 {
		c.mu.Lock()
		c.staged = kept
		c.mu.Unlock()
	}
	return out
}

// dropStaged 没进过任何请求，落历史也没有意义，直接丢弃。
func (c *Context) dropStaged() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.staged = nil
	c.mu.Unlock()
}

func (c *Context) InjectText(role Role, text string, s Scope) {
	c.Inject(&Message{Role: role, Content: text}, s)
}

func (c *Context) Emit(ev Event) {
	if c == nil {
		return
	}
	c.emit(ev)
}

func (c *Context) currentEmitter() Emitter {
	c.mu.Lock()
	em := c.emitter
	c.mu.Unlock()
	return em
}

// setEmitter 替换 emitter（主要给 RunAsync 用），返回恢复函数。
func (c *Context) setEmitter(fn Emitter) func() {
	c.mu.Lock()
	prev := c.emitter
	c.emitter = fn
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		c.emitter = prev
		c.mu.Unlock()
	}
}

// emit 是事件的唯一出口：补齐跟踪字段与耗时后交给 emitter。
func (c *Context) emit(ev Event) {
	if c == nil {
		return
	}
	c.fillEvent(&ev)
	em := c.currentEmitter()
	if em == nil {
		return
	}
	if ev.Time.IsZero() {
		ev.Time = time.Now()
	}
	c.stamp(&ev)
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "ga: emitter panicked on %s: %v\n", ev.Type, r)
		}
	}()
	em(ev)
}

func (c *Context) SetSystemSection(key, text string) {
	if c == nil {
		return
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if strings.TrimSpace(text) == "" {
		delete(c.sysSec, key)
		return
	}
	if c.sysSec == nil {
		c.sysSec = map[string]string{}
	}
	c.sysSec[key] = text
}

func (c *Context) SystemSection(key string) string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sysSec[strings.TrimSpace(key)]
}

func (c *Context) SystemSections() []string {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.sysSec) == 0 {
		return nil
	}
	keys := make([]string, 0, len(c.sysSec))
	for k := range c.sysSec {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, c.sysSec[k])
	}
	return out
}

// GetState 取 state 并断言为目标类型；键不存在或存的是别的类型都返回 false。
func GetState[T any](c *Context, k string) (T, bool) {
	var zero T
	if c == nil {
		return zero, false
	}
	v, ok := c.State(k)
	if !ok {
		return zero, false
	}
	var t T
	if err := json.Unmarshal([]byte(v), &t); err != nil {
		return zero, false
	}
	return t, true
}

func (c *Context) AbortTool() {
	if c == nil {
		return
	}
	c.aborted.Store(true)
}

func (c *Context) beginRun() {
	c.mu.Lock()
	c.staged = nil
	c.runAdded = nil
	c.turnAdded = nil
	c.Turn = 0
	c.StopReason = StopNone
	c.StopTool = nil
	c.Final = nil
	c.turnUsage = Usage{}
	c.runUsage = Usage{}
	c.aborted.Store(false)
	c.mu.Unlock()
}

func (c *Context) beginTurn() {
	c.mu.Lock()
	c.turnAdded = nil
	c.turnUsage = Usage{}
	c.mu.Unlock()
}

func (c *Context) TurnMessages() []*Message {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]*Message(nil), c.turnAdded...)
}

func (c *Context) RunMessages() []*Message {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]*Message(nil), c.runAdded...)
}

// produce 登记一条引擎自己产出的消息。
func (c *Context) produce(msgs ...*Message) {
	if c == nil {
		return
	}
	c.mu.Lock()
	for _, m := range msgs {
		if m = c.admit(m); m != nil {
			c.messages = append(c.messages, m)
			c.runAdded = append(c.runAdded, m)
			c.turnAdded = append(c.turnAdded, m)
		}
	}
	c.mu.Unlock()
}

func (c *Context) Text() string {
	if c == nil || c.Final == nil {
		return ""
	}
	return c.Final.Text()
}

func (c *Context) TurnUsage() Usage {
	if c == nil {
		return Usage{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.turnUsage
}

// RunUsage 是当前（或刚结束的）这次 Run 内所有轮次的累计用量；OnRunEnd 里可用它记账。
func (c *Context) RunUsage() Usage {
	if c == nil {
		return Usage{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.runUsage
}

// TotalUsage 是这条会话从头到现在的累计用量（含所有 Run）。
func (c *Context) TotalUsage() Usage { return c.Usage() }

func (c *Context) Usage() Usage {
	if c == nil {
		return Usage{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.usage
}

// account 把一次模型调用的用量计入会话、本次 Run、本轮：
// runUsage 是本 Run 内所有轮的累加，快照时给 RunResult.Usage；turnUsage 只到本轮结束。
func (c *Context) account(u Usage) {
	if c == nil || u.Zero() {
		return
	}
	c.mu.Lock()
	c.usage = c.usage.Add(u)
	c.turnUsage = c.turnUsage.Add(u)
	c.runUsage = c.runUsage.Add(u)
	c.mu.Unlock()
}

// Child 从本会话派生一条子会话：事件归属、深度与 span 挂在本会话下，历史取自 a 的种子。
func (c *Context) Child(a *Agent, mode EventsMode) *Context {
	child := &Context{
		ctx:      c.ctx,
		Agent:    a,
		RunID:    newID(),
		Parent:   c.RunID,
		Root:     c.Root,
		Depth:    c.Depth + 1,
		parent:   c,
		mode:     mode,
		internal: mode != EventsOwn,
		tools:    a.Tools.Clone(),
	}
	child.span = c.span + "/" + child.RunID
	child.instruction = a.instruction
	child.data = cloneState(a.initial)
	child.messages = append([]*Message(nil), a.seed...)
	switch mode {
	case EventsSilent:
		child.emitter = nil
	case EventsOwn:
		child.emitter = a.Emitter
	default:
		child.emitter = c.currentEmitter()
	}
	child.fireStart()
	return child
}

func (c *Context) Close() {
	if c == nil || c.parent == nil {
		return
	}
	if !c.closed.CompareAndSwap(false, true) {
		return
	}
	c.mu.Lock()
	u := c.usage
	c.usage = Usage{}
	c.mu.Unlock()
	if u.Zero() {
		return
	}
	p := c.parent
	if p.Agent != nil {
		p.account(u)
		return
	}
	p.mu.Lock()
	p.usage = p.usage.Add(u)
	p.mu.Unlock()
}

// Run 推进这条会话：model → tool → model 直到停止，返回本次 Run 的结果快照。
func (c *Context) Run(ctx context.Context, input ...*Message) (*RunResult, error) {
	if ctx == nil {
		return nil, &RunError{Stage: "run", Err: errors.New("ga: context empty")}
	}
	if c == nil || c.Agent == nil {
		return nil, &RunError{Stage: "run", Err: errors.New("ga: context has no agent")}
	}
	a := c.Agent
	if a.Model == nil {
		return nil, &RunError{Stage: "model", Err: errors.New("ga: model not set")}
	}
	if err := ctx.Err(); err != nil {
		return nil, &RunError{Stage: "run", Err: err}
	}
	if !c.running.CompareAndSwap(false, true) {
		return nil, &RunError{Stage: "run", Err: ErrRunBusy}
	}
	defer c.running.Store(false)
	c.Tools().freeze()
	c.setRunContext(ctx)
	return a.loop(c, input)
}

func (c *Context) stamp(ev *Event) {
	if c == nil {
		return
	}
	at := ev.Time
	if at.IsZero() {
		at = time.Now()
	}
	c.stampMu.Lock()
	defer c.stampMu.Unlock()
	switch ev.Type {
	case EvRunStart:
		c.stampRun = at
	case EvRunEnd:
		ev.Dur = spanSince(c.stampRun, at)
	case EvTurnStart:
		c.stampTurn = at
	case EvTurnEnd:
		ev.Dur = spanSince(c.stampTurn, at)
	case EvModelStart:
		c.stampModel = at
	case EvModelEnd:
		ev.Dur = spanSince(c.stampModel, at)
	}
}

func spanSince(from, to time.Time) time.Duration {
	if from.IsZero() || to.IsZero() || to.Before(from) {
		return 0
	}
	return to.Sub(from)
}

func (c *Context) fillEvent(ev *Event) {
	ev.RootID = c.Root
	ev.RunID = c.RunID
	ev.ParentID = c.Parent
	ev.Depth = c.Depth
	ev.Span = c.span
	ev.Turn = c.Turn
	if ev.Owner == "" {
		ev.Owner = c.Agent.Name
	}
	ev.Internal = c.internal
	ev.TraceID = TraceIDFrom(c.ctx)
}

// settle 收尾：把本轮结论与最终回答固定在会话上，并累计 Runs。
// 随后由 snapshot 兑换成对外返回的 RunResult。
func settle(c *Context, reason StopReason) {
	c.mu.Lock()
	c.Runs++
	c.StopReason = reason
	c.Final = lastAssistant(c.runAdded)
	c.mu.Unlock()
}

func lastAssistant(msgs []*Message) *Message {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == RoleAssistant {
			return msgs[i]
		}
	}
	return nil
}
