package ga

import (
	"context"
	"errors"
	"fmt"
)

// Agent 是只读装配（模型/工具/钩子/instruction），可被多条会话并发 Run。
type Agent struct {
	ID    string
	Name  string
	Model Model

	Description string

	Tools   *ToolBox
	Hooks   Hooks
	Emitter Emitter

	instruction string
	seed        []*Message
	initial     map[string]string

	cfg Config
}

func New(opts ...Option) *Agent {
	a := &Agent{
		ID:    newID(),
		Tools: NewToolBox(),
		cfg:   Config{MaxTurns: defaultMaxTurns, MaxParallel: defaultMaxParallel},
	}
	for _, o := range opts {
		if o != nil {
			o(a)
		}
	}
	if a.Tools == nil {
		a.Tools = NewToolBox()
	}
	return a
}

// Run 新开一条会话并跑完；续聊用 c.Run(ctx, input...)。
func (a *Agent) Run(ctx context.Context, input ...*Message) (*RunResult, error) {
	if a.Model == nil {
		return nil, &RunError{Stage: "model", Err: errors.New("ga: model not set")}
	}
	c, err := a.NewContext()
	if err != nil {
		return nil, err
	}
	return c.Run(ctx, input...)
}

// NewContext 创建一条新会话，之后用 c.Run(ctx, input...) 推进。
// OnStart 的 panic 在这里转成错误：会话建不起来就别交给调用方一个半初始化的壳子。
func (a *Agent) NewContext() (c *Context, err error) {
	defer func() {
		if r := recover(); r != nil {
			c, err = nil, &RunError{Stage: "hook:OnStart", Err: fmt.Errorf("OnStart panicked: %v", r)}
		}
	}()
	c = &Context{
		Agent:   a,
		RunID:   newID(),
		emitter: a.Emitter,
		data:    cloneState(a.initial),
		tools:   a.Tools.Clone(),
	}
	c.Root = c.RunID
	c.span = c.RunID
	c.instruction = a.instruction
	c.messages = append([]*Message(nil), a.seed...)
	c.fireStart()
	return c, nil
}

func (a *Agent) Config() Config { return a.cfg }

// Instruction 返回模板的初始 instruction（WithInstruction 注入的那份）；
// 会话内改请用 c.SetInstruction。
func (a *Agent) Instruction() string { return a.instruction }

// WithoutHistory 返回一份不带初始历史的模板副本，其余装配原样保留，原模板不受影响。
func (a *Agent) WithoutHistory() *Agent {
	out := a.Clone()
	out.seed = nil
	return out
}

// Clone 复制一份装配
func (a *Agent) Clone() *Agent {
	out := &Agent{
		ID:          newID(),
		Name:        a.Name,
		Description: a.Description,
		Model:       a.Model,
		Tools:       a.Tools.Clone(),
		Hooks:       a.Hooks.Clone(),
		Emitter:     a.Emitter,
		instruction: a.instruction,
		initial:     cloneState(a.initial),
		cfg:         a.cfg,
	}
	out.seed = make([]*Message, 0, len(a.seed))
	for _, m := range a.seed {
		out.seed = append(out.seed, m.Clone())
	}
	return out
}
