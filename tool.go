package ga

import (
	"encoding/json"
	"sort"
	"strings"
	"sync"
)

type ToolHandler func(c *Context, call *ToolCall) *ToolResult

type ToolHandlerMiddleware func(next ToolHandler, t *Tool) ToolHandler

type Tool struct {
	Name        string
	Description string
	Params      map[string]any
	Handler     ToolHandler

	// SerialKey 是并发分组键：同一轮工具调用里，相同 SerialKey 的调用归为一组，组内串行、组间并行。
	SerialKey string
}

func wrapToolHandler(h ToolHandler, mws []ToolHandlerMiddleware, t *Tool) ToolHandler {
	for i := len(mws) - 1; i >= 0; i-- {
		if mws[i] == nil {
			continue
		}
		h = mws[i](h, t)
	}
	return h
}

func (t *Tool) Wrap(handler ToolHandler) *Tool {
	if t == nil {
		return nil
	}
	out := *t
	out.Handler = handler
	return &out
}

func (t *Tool) Use(mws ...ToolHandlerMiddleware) *Tool {
	if t == nil {
		return nil
	}
	return t.Wrap(wrapToolHandler(t.Handler, mws, t))
}

// 业务错误走 IsError 回给模型自纠；框架级失败直接终止 run。
type ToolResult struct {
	Content      string
	MultiContent []Part
	IsError      bool
	Stop         bool
	Meta         map[string]any
}

func Result(v any) *ToolResult {
	switch t := v.(type) {
	case nil:
		return &ToolResult{Content: "(no output)"}
	case *ToolResult:
		if t == nil {
			return &ToolResult{Content: "(no output)"}
		}
		return t
	case ToolResult:
		r := t
		return &r
	case string:
		if t == "" {
			return &ToolResult{Content: "(no output)"}
		}
		return &ToolResult{Content: t}
	case []Part:
		if len(t) == 0 {
			return &ToolResult{Content: "(no output)"}
		}
		return &ToolResult{MultiContent: t}
	case []byte:
		if len(t) == 0 {
			return &ToolResult{Content: "(no output)"}
		}
		return &ToolResult{Content: string(t)}
	case error:
		return &ToolResult{Content: t.Error(), IsError: true}
	}

	b, err := json.Marshal(v)
	if err != nil {
		return &ToolResult{Content: err.Error(), IsError: true}
	}
	if len(b) == 0 || string(b) == "null" || string(b) == `""` {
		return &ToolResult{Content: "(no output)"}
	}
	return &ToolResult{Content: string(b)}
}

func Err(err error) *ToolResult {
	if err == nil {
		return &ToolResult{Content: "(no output)"}
	}
	return &ToolResult{Content: err.Error(), IsError: true}
}

func (r *ToolResult) AsErr() *ToolResult {
	if r == nil {
		r = &ToolResult{}
	}
	r.IsError = true
	return r
}

func (r *ToolResult) AsStop() *ToolResult {
	if r == nil {
		r = &ToolResult{}
	}
	r.Stop = true
	return r
}

func (r *ToolResult) WithMeta(k string, v any) *ToolResult {
	if r == nil {
		r = &ToolResult{}
	}
	if r.Meta == nil {
		r.Meta = map[string]any{}
	}
	r.Meta[k] = v
	return r
}

func (r *ToolResult) Empty() bool {
	if r == nil {
		return true
	}
	return r.Content == "" && len(r.MultiContent) == 0
}

type ToolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

type ToolBox struct {
	mu      sync.RWMutex
	tools   map[string]*Tool
	order   []string
	rules   []mwRule
	allow   map[string]struct{}
	deny    map[string]struct{}
	wrapped map[string]ToolHandler
	dirty   bool
}

// freeze 装配中间件链，仅在工具/规则变化后重建（工厂有状态，不能重复调用）。
func (b *ToolBox) freeze() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.wrapped != nil && !b.dirty {
		return
	}
	b.wrapAll()
	b.dirty = false
}

// wrapAll 把中间件装配到每个工具上，只在工具或规则变化时跑一次。
func (b *ToolBox) wrapAll() {
	b.wrapped = make(map[string]ToolHandler, len(b.tools))
	for name, t := range b.tools {
		var mws []ToolHandlerMiddleware
		for _, r := range b.rules {
			if r.match(t) {
				mws = append(mws, r.mws...)
			}
		}
		b.wrapped[name] = wrapToolHandler(t.Handler, mws, t)
	}
}

type mwRule struct {
	mws   []ToolHandlerMiddleware
	names map[string]struct{}
}

func (r mwRule) match(t *Tool) bool {
	if r.names == nil {
		return true
	}
	_, ok := r.names[t.Name]
	return ok
}

func nameSet(names []string) map[string]struct{} {
	if len(names) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(names))
	for _, n := range names {
		set[n] = struct{}{}
	}
	return set
}

func NewToolBox(tools ...*Tool) *ToolBox {
	b := &ToolBox{
		tools: map[string]*Tool{},
		allow: map[string]struct{}{},
		deny:  map[string]struct{}{},
	}
	b.Add(tools...)
	return b
}

// serialKey 返回工具的串行分组键；没有 SerialKey 的工具自成一组（空串不与其他组混淆）。
func (b *ToolBox) serialKey(name string) string {
	t, ok := b.Get(name)
	if !ok {
		return name
	}
	return t.SerialKey
}

func (b *ToolBox) Add(tools ...*Tool) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, t := range tools {
		if t == nil || t.Name == "" {
			continue
		}
		if _, ok := b.tools[t.Name]; !ok {
			b.order = append(b.order, t.Name)
		}
		b.tools[t.Name] = t
	}
	b.dirty = true
}

func (b *ToolBox) compose(t *Tool) ToolHandler {
	if t == nil {
		return nil
	}
	b.freeze()
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.wrapped[t.Name]
}

func (b *ToolBox) Use(mws ...ToolHandlerMiddleware) *ToolBox {
	return b.UseFor(nil, mws...)
}

func (b *ToolBox) UseFor(names []string, mws ...ToolHandlerMiddleware) *ToolBox {
	if b == nil {
		return b
	}
	var kept []ToolHandlerMiddleware
	for _, mw := range mws {
		if mw != nil {
			kept = append(kept, mw)
		}
	}
	if len(kept) == 0 {
		return b
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rules = append(b.rules, mwRule{mws: kept, names: nameSet(names)})
	b.dirty = true
	return b
}

func (b *ToolBox) Middlewares() []ToolHandlerMiddleware {
	if b == nil {
		return nil
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	var out []ToolHandlerMiddleware
	for _, r := range b.rules {
		out = append(out, r.mws...)
	}
	return out
}

func (b *ToolBox) Remove(names ...string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, n := range names {
		if _, ok := b.tools[n]; !ok {
			continue
		}
		delete(b.tools, n)
		for i, name := range b.order {
			if name == n {
				b.order = append(b.order[:i], b.order[i+1:]...)
				break
			}
		}
	}
	b.dirty = true
}

func (b *ToolBox) Replace(t *Tool) {
	if b == nil || t == nil || t.Name == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.tools[t.Name]; !ok {
		b.order = append(b.order, t.Name)
	}
	b.tools[t.Name] = t
	b.dirty = true
}

func (b *ToolBox) Get(name string) (*Tool, bool) {
	if b == nil {
		return nil, false
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	t, ok := b.tools[name]
	return t, ok
}

func (b *ToolBox) List() []*Tool {
	if b == nil {
		return nil
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := make([]*Tool, 0, len(b.order))
	for _, n := range b.order {
		if t, ok := b.tools[n]; ok {
			out = append(out, t)
		}
	}
	return out
}

func (b *ToolBox) Names() []string {
	if b == nil {
		return nil
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	return append([]string(nil), b.order...)
}

func (b *ToolBox) Clone() *ToolBox {
	if b == nil {
		return NewToolBox()
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	out := NewToolBox()
	out.rules = append([]mwRule(nil), b.rules...)
	for _, n := range b.order {
		if t, ok := b.tools[n]; ok {
			cp := *t
			out.Add(&cp)
		}
	}
	out.allow = make(map[string]struct{}, len(b.allow))
	for k := range b.allow {
		out.allow[k] = struct{}{}
	}
	out.deny = make(map[string]struct{}, len(b.deny))
	for k := range b.deny {
		out.deny[k] = struct{}{}
	}
	return out
}

func (b *ToolBox) Allow(names ...string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.allow == nil {
		b.allow = map[string]struct{}{}
	}
	for _, n := range names {
		b.allow[n] = struct{}{}
	}
}

func (b *ToolBox) Deny(names ...string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.deny == nil {
		b.deny = map[string]struct{}{}
	}
	for _, n := range names {
		b.deny[n] = struct{}{}
	}
}

func (b *ToolBox) Unallow(names ...string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, n := range names {
		delete(b.allow, n)
	}
}

func (b *ToolBox) Undeny(names ...string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, n := range names {
		delete(b.deny, n)
	}
}

func (b *ToolBox) Reset() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.allow = map[string]struct{}{}
	b.deny = map[string]struct{}{}
}

func (b *ToolBox) allowedLocked(name string) bool {
	if len(b.allow) > 0 {
		if _, ok := b.allow[name]; !ok {
			return false
		}
	}
	_, denied := b.deny[name]
	return !denied
}

func (b *ToolBox) visibleLocked() []*Tool {
	out := make([]*Tool, 0, len(b.order))
	for _, n := range b.order {
		if !b.allowedLocked(n) {
			continue
		}
		if t, ok := b.tools[n]; ok {
			out = append(out, t)
		}
	}
	return out
}

func (b *ToolBox) Allowed(name string) bool {
	if b == nil {
		return false
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	if _, ok := b.tools[name]; !ok {
		return false
	}
	return b.allowedLocked(name)
}

func (b *ToolBox) Visible() []*Tool {
	if b == nil {
		return nil
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.visibleLocked()
}

func (b *ToolBox) Specs() []ToolSpec {
	tools := b.Visible()
	out := make([]ToolSpec, 0, len(tools))
	for _, t := range tools {
		params := t.Params
		if params == nil {
			params = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		out = append(out, ToolSpec{Name: t.Name, Description: t.Description, Parameters: params})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (b *ToolBox) EnableMatching(q string) []string {
	if b == nil {
		return nil
	}
	q = strings.ToLower(strings.TrimSpace(q))
	b.mu.Lock()
	defer b.mu.Unlock()
	var hits []string
	for _, n := range b.order {
		t, ok := b.tools[n]
		if !ok {
			continue
		}
		if q == "" || strings.Contains(strings.ToLower(t.Name), q) || strings.Contains(strings.ToLower(t.Description), q) {
			hits = append(hits, n)
		}
	}
	if len(b.allow) == 0 {
		for _, n := range hits {
			delete(b.deny, n)
		}
	} else {
		for _, n := range hits {
			b.allow[n] = struct{}{}
		}
	}
	return hits
}

func safeCall(name string, h ToolHandler, c *Context, call *ToolCall) (res *ToolResult, err error) {
	defer func() {
		if r := recover(); r != nil {
			res = nil
			err = &ToolPanic{Tool: name, Value: r}
		}
	}()
	return h(c, call), nil
}

// panic 在 Go 里意味着工具自身失控，结果不可信，不能降级成 IsError 交给 LLM；
// 这里只负责拦住它不穿透 goroutine，由上层转成 StopError 终止整个 run。
type ToolPanic struct {
	Tool  string
	Value any
}

func (e *ToolPanic) Error() string {
	return "tool " + e.Tool + " panicked: " + stringify(e.Value)
}

func stringify(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "unknown"
	}
	return string(b)
}
