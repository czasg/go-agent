package plan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	ga "github.com/czasg/go-agent"
)

const (
	statusPending    = "pending"
	statusInProgress = "in_progress"
	statusCompleted  = "completed"

	defaultToolName = "plan"
	stateKey        = "plan"
	planFile        = "plan.json"
	maxSteps        = 20
)

type Step struct {
	Title  string `json:"title" desc:"步骤标题，祈使句形式，如 '为 plan 包补齐单测'" required:"true"`
	Status string `json:"status" desc:"步骤状态：pending 待处理、in_progress 进行中、completed 已完成" enum:"pending,in_progress,completed" default:"pending"`
	Note   string `json:"note,omitempty" desc:"补充说明，如产出物或验证方式"`
}

type Plan struct {
	Goal      string    `json:"goal"`
	Steps     []Step    `json:"steps"`
	UpdatedAt time.Time `json:"updatedAt"`
}

func (p Plan) Done() bool {
	if len(p.Steps) == 0 {
		return false
	}
	for _, s := range p.Steps {
		if s.Status != statusCompleted {
			return false
		}
	}
	return true
}

func (p Plan) Progress() (int, int) {
	done := 0
	for _, s := range p.Steps {
		if s.Status == statusCompleted {
			done++
		}
	}
	return done, len(p.Steps)
}

func (p Plan) Active() (Step, bool) {
	for _, s := range p.Steps {
		if s.Status == statusInProgress {
			return s, true
		}
	}
	return Step{}, false
}

func (p Plan) String() string {
	var b strings.Builder
	if p.Goal != "" {
		b.WriteString("目标：" + p.Goal + "\n")
	}
	for i, s := range p.Steps {
		b.WriteString(fmt.Sprintf("%d. %s %s", i+1, mark(s.Status), s.Title))
		if s.Note != "" {
			b.WriteString("（" + s.Note + "）")
		}
		b.WriteString("\n")
	}
	if done, total := p.Progress(); total > 0 {
		b.WriteString(fmt.Sprintf("进度：%d/%d 完成", done, total))
	}
	return strings.TrimRight(b.String(), "\n")
}

func (p Plan) block() string {
	return "## 当前计划\n" + p.String()
}

func mark(status string) string {
	switch status {
	case statusCompleted:
		return "[x]"
	case statusInProgress:
		return "[~]"
	}
	return "[ ]"
}

type Decision struct {
	Approved bool
	Reason   string
}

type Confirm func(ctx context.Context, plan Plan) (Decision, error)

type Option func(*Planner)

func WithPrompt(prompt string) Option {
	return func(p *Planner) {
		if strings.TrimSpace(prompt) != "" {
			p.prompt = prompt
		}
	}
}

func WithToolName(name string) Option {
	return func(p *Planner) {
		if name = strings.TrimSpace(name); name != "" {
			p.toolName = name
		}
	}
}

func WithConfirm(fn Confirm) Option {
	return func(p *Planner) {
		p.confirm = fn
	}
}

// WithDir 指定会话目录，计划落到 <dir>/plan.json。不传则只存在内存 state 里。
func WithDir(dir string) Option {
	return func(p *Planner) {
		if dir = strings.TrimSpace(dir); dir != "" {
			p.dir = dir
		}
	}
}

type Planner struct {
	toolName string
	prompt   string
	confirm  Confirm
	dir      string
	tool     *ga.Tool
}

// New 创建规划插件：一个 plan 工具加一段规划模式 prompt。
//
//	p := plan.New()
//	a := ga.New(ga.WithModel(m), p.Options()...)
//
// 提交计划不会中断本轮：首次提交直接生效并继续执行；传 WithConfirm 就在同轮问一次，
// 通过则继续、拒绝则只把拒绝原因回给模型（计划不生效，本轮照常往下走）：
//
//	plan.New(plan.WithConfirm(func(ctx context.Context, p plan.Plan) (plan.Decision, error) {
//		return plan.Decision{Approved: askUser(p), Reason: "方案要先补测试"}, nil
//	}))
//
// 计划默认存在会话 state 里，每次提交全量覆盖，所有步骤 completed 后自动清除；
// 每轮以 ScopeCall 注入，子 agent（Depth>0）自动隐藏该工具。Current / Apply / Clear
// 供程序侧直接读写计划，不经过模型。
//
// 会话 state 随 Context 结束而失效；需要跨会话保留时传 WithDir 把计划落到 <dir>/plan.json：
//
//	p := plan.New(plan.WithDir(sessionDir))
//
// 读取顺序是内存 state → 文件，文件缺失或损坏就当没有计划；写入走临时文件 + rename。
func New(opts ...Option) *Planner {
	p := &Planner{toolName: defaultToolName}
	for _, o := range opts {
		if o != nil {
			o(p)
		}
	}
	if p.prompt == "" {
		p.prompt = defaultPrompt(p.toolName, p.confirm != nil)
	}
	p.tool = ga.NewTool(p.toolName, description(p.confirm != nil), p.execute)
	p.tool.SerialKey = p.toolName
	return p
}

func (p *Planner) Tool() *ga.Tool { return p.tool }

func (p *Planner) Tools() []*ga.Tool { return []*ga.Tool{p.tool} }

func (p *Planner) Options() []ga.Option {
	return []ga.Option{
		ga.WithTools(p.tool),
		ga.WithHooks(p),
	}
}

func (p *Planner) Current(c *ga.Context) (Plan, bool, error) {
	return p.load(c)
}

func (p *Planner) Clear(c *ga.Context) error {
	return p.save(c, Plan{})
}

func (p *Planner) Apply(c *ga.Context, goal string, steps []Step) (string, error) {
	if c == nil {
		return "", fmt.Errorf("缺少 Context")
	}
	next, err := build(goal, steps, Plan{})
	if err != nil {
		return "", err
	}
	if next.Done() {
		if err := p.save(c, Plan{}); err != nil {
			return "", err
		}
		return "全部步骤已完成，计划已清除，规划模式结束。目标：" + next.Goal, nil
	}
	if err := p.save(c, next); err != nil {
		return "", err
	}
	return next.String(), nil
}

func (p *Planner) OnStart(c *ga.Context) {
	if c.Depth > 0 {
		return
	}
	if p.prompt != "" {
		c.SetSystemSection("plan", p.prompt)
	}
}

func (p *Planner) OnModelStart(c *ga.Context, req *ga.ModelRequest) ga.Decision {
	if c.Depth > 0 {
		req.Tools = withoutTool(req.Tools, p.toolName)
		return ga.Next()
	}
	if cur, ok, err := p.load(c); err != nil {
		return ga.Fail(err)
	} else if ok {
		c.Inject(ga.UserMessage(cur.block()), ga.ScopeCall)
	}
	return ga.Next()
}

type args struct {
	Goal  string `json:"goal,omitempty" desc:"计划目标：做成什么样算完成，一句话说清；首次提交必填，之后省略则沿用原目标"`
	Steps []Step `json:"steps" desc:"完整步骤列表，每次全量覆盖，1-20 个"`
}

func withoutTool(specs []ga.ToolSpec, name string) []ga.ToolSpec {
	out := make([]ga.ToolSpec, 0, len(specs))
	for _, s := range specs {
		if s.Name != name {
			out = append(out, s)
		}
	}
	return out
}

func (p *Planner) execute(c *ga.Context, in args) *ga.ToolResult {
	if c.Depth > 0 {
		return ga.Result("子任务里不需要提交计划，直接干活即可。").AsErr()
	}
	prev, had, err := p.load(c)
	if err != nil {
		return ga.Err(err)
	}
	next, err := build(in.Goal, in.Steps, prev)
	if err != nil {
		return ga.Err(err)
	}

	if next.Done() {
		if err := p.save(c, Plan{}); err != nil {
			return ga.Err(err)
		}
		return ga.Result("全部步骤已完成，计划已清除，规划模式结束。目标：" + next.Goal)
	}

	if had && same(prev, next) {
		done, total := next.Progress()
		out := fmt.Sprintf("计划没有变化，已在执行中：%d/%d 完成", done, total)
		if active, ok := next.Active(); ok {
			out += "，当前：" + active.Title
		}
		return ga.Result(out + "。继续推进，不要重复提交计划。")
	}

	if !had {
		if p.confirm == nil {
			if err := p.save(c, next); err != nil {
				return ga.Err(err)
			}
			return ga.Result("计划已提交，开始执行。\n\n" + next.String())
		}
		d, err := p.confirm(c.RunContext(), next)
		if err != nil {
			return ga.Err(err)
		}
		if !d.Approved {
			reason := d.Reason
			if reason == "" {
				reason = "用户未确认该计划"
			}
			return ga.Result(reason + "，计划未生效，请调整后重新提交或直接开工。\n\n" + next.String())
		}
		if err := p.save(c, next); err != nil {
			return ga.Err(err)
		}
		return ga.Result("计划已确认，开始执行。\n\n" + next.String())
	}

	if err := p.save(c, next); err != nil {
		return ga.Err(err)
	}
	done, total := next.Progress()
	out := fmt.Sprintf("计划已更新：%d/%d 完成", done, total)
	if active, ok := next.Active(); ok {
		out += "，当前：" + active.Title
	}
	return ga.Result(out)
}

func same(a, b Plan) bool {
	if a.Goal != b.Goal || len(a.Steps) != len(b.Steps) {
		return false
	}
	for i := range a.Steps {
		if a.Steps[i] != b.Steps[i] {
			return false
		}
	}
	return true
}

func build(goal string, steps []Step, prev Plan) (Plan, error) {
	normalized, err := normalizeSteps(steps)
	if err != nil {
		return Plan{}, err
	}
	goal = strings.TrimSpace(goal)
	if goal == "" {
		goal = prev.Goal
	}
	if goal == "" {
		return Plan{}, fmt.Errorf("goal 不能为空：提交计划需要一句话说明目标")
	}
	return Plan{Goal: goal, Steps: normalized, UpdatedAt: time.Now()}, nil
}

func normalizeSteps(in []Step) ([]Step, error) {
	if len(in) == 0 {
		return nil, fmt.Errorf("steps 不能为空：至少给出 1 个步骤")
	}
	if len(in) > maxSteps {
		return nil, fmt.Errorf("steps 最多 %d 个，收到 %d 个", maxSteps, len(in))
	}
	out := make([]Step, 0, len(in))
	hasActive := false
	for i, s := range in {
		title := strings.TrimSpace(s.Title)
		if title == "" {
			return nil, fmt.Errorf("第 %d 个步骤缺少 title", i+1)
		}
		status := strings.ToLower(strings.TrimSpace(s.Status))
		if status == "" {
			status = statusPending
		}
		switch status {
		case statusPending, statusInProgress, statusCompleted:
		default:
			return nil, fmt.Errorf("第 %d 个步骤状态 %q 非法，只能是 pending / in_progress / completed", i+1, s.Status)
		}
		if status == statusInProgress {
			if hasActive {
				status = statusPending
			}
			hasActive = true
		}
		out = append(out, Step{Title: title, Status: status, Note: strings.TrimSpace(s.Note)})
	}
	return out, nil
}

func (p *Planner) path() string {
	if p.dir == "" {
		return ""
	}
	return filepath.Join(p.dir, planFile)
}

func (p *Planner) save(c *ga.Context, plan Plan) error {
	if c == nil {
		return nil
	}
	raw, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	c.SetState(stateKey, string(raw))
	path := p.path()
	if path == "" {
		return nil
	}
	if len(plan.Steps) == 0 {
		return os.Remove(path)
	}
	return writeFile(path, plan)
}

func (p *Planner) load(c *ga.Context) (Plan, bool, error) {
	if c != nil {
		if plan, ok := ga.GetState[Plan](c, stateKey); ok && len(plan.Steps) > 0 {
			return plan, true, nil
		}
	}
	path := p.path()
	if path == "" {
		return Plan{}, false, nil
	}
	plan, ok, err := readFile(path)
	if err != nil {
		return Plan{}, false, err
	}
	if !ok {
		return Plan{}, false, nil
	}
	if c != nil {
		if raw, err := json.Marshal(plan); err == nil {
			c.SetState(stateKey, string(raw))
		}
	}
	return plan, true, nil
}

func writeFile(path string, plan Plan) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(plan, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// readFile 只有文件不存在或内容为空才算“没有计划”；权限、磁盘、JSON 损坏都要报错，
// 否则上层会把读失败当成空计划重新提交，默默覆盖掉原有的。
func readFile(path string) (Plan, bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Plan{}, false, nil
		}
		return Plan{}, false, err
	}
	var plan Plan
	if err := json.Unmarshal(raw, &plan); err != nil {
		return Plan{}, false, fmt.Errorf("解析 %s 失败: %w", path, err)
	}
	if len(plan.Steps) == 0 {
		return Plan{}, false, nil
	}
	return plan, true, nil
}

func description(confirm bool) string {
	first := "提交计划不会打断执行，首次提交直接生效；之后再次提交用于更新进度（中途根据新情况整体重规划也走这条）。"
	if confirm {
		first = "首次提交计划时由用户同轮确认：确认了继续执行，拒绝则计划不生效、本轮照常往下走；之后再次提交直接生效。"
	}
	return "维护当前任务的结构化计划，用于规划模式。" +
		first +
		"steps 每次全量覆盖，1-20 个，status 取 pending / in_progress / completed，同一时间只保留一个 in_progress；" +
		"全部 completed 后计划自动清除。" +
		"三步以上、或用户给出多个需求时使用，简单任务直接执行。"
}

func defaultPrompt(name string, confirm bool) string {
	first := "提交即生效，不打断执行。"
	if confirm {
		first = "首次提交会在那一步等用户确认：通过就继续，被拒则计划不生效、本轮照常往下走。"
	}
	return fmt.Sprintf(`# 规划模式
三步以上的复杂任务，先用 %s 提交计划，%s
- 提交计划：%s(goal="...", steps=[...])
- 推进进度：%s(steps=[...]) 全量覆盖，不会打断
- 中途根据新情况需要整体重规划时，直接再提交一次即可
- 同一时间只保留一步 in_progress；全部步骤 completed 后计划自动清除
- 一两步的小事直接做，不建计划`, name, first, name, name)
}
