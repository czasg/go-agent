package ga

import (
	"fmt"
	"reflect"
)

// hook 的唯一派发点。

// isNil 用于跳过 OnXxx(nil)。
func isNil(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Func, reflect.Ptr, reflect.Map, reflect.Slice, reflect.Chan, reflect.Interface:
		return rv.IsNil()
	}
	return false
}

// fireHooks 按注册序派发一组 hook：任一返回非 Next 立即短路，后面的不再评估。
func fireHooks[H any](c *Context, hooks []H, name string, call func(H) Decision) Decision {
	for _, h := range hooks {
		if isNil(h) {
			continue
		}
		if d := c.runHook(name, func() Decision { return call(h) }); d.Kind != KindNext {
			return d
		}
	}
	return Next()
}

// firePlain 不拦 panic。OnStart 在 NewContext 里同步跑，panic 直接冒给调用方。
func firePlain[H any](hooks []H, call func(H)) {
	for _, h := range hooks {
		if isNil(h) {
			continue
		}
		call(h)
	}
}

func (c *Context) hook(name string, fn func() Decision) (d Decision) {
	defer func() {
		if r := recover(); r != nil {
			d = Fail(fmt.Errorf("hook %s panicked: %v", name, r))
		}
	}()
	d = fn()
	if d.Kind == KindFail {
		if d.Err == nil {
			d.Err = errHookFail
		}
		d.Err = asRunError("hook:"+name, d.Err)
	}
	if d.Kind != KindNext {
		c.emit(Event{Type: EvHook, Data: HookEvent{Name: name, Kind: kindName(d.Kind), Msg: d.Msg}})
	}
	return d
}

func (c *Context) runHook(name string, fn func() Decision) Decision {
	d := c.hook(name, fn)
	if d.Kind == KindFail && d.Err != nil {
		c.emit(Event{Type: EvError, Data: ErrorEvent{Stage: "hook:" + name, Err: d.Err}})
	}
	return d
}

func (c *Context) fireStart() {
	firePlain(c.Agent.Hooks.Start, func(h StartHook) { h(c) })
}

// fireRunStart 拦 panic，转成错误由 loop 终止 Run。
func (c *Context) fireRunStart() (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("ga: OnRunStart panicked: %v", r)
		}
	}()
	firePlain(c.Agent.Hooks.RunStart, func(h RunStartHook) { h(c) })
	return nil
}

func (c *Context) fireTurnStart() Decision {
	return fireHooks(c, c.Agent.Hooks.TurnStart, "OnTurnStart", func(h TurnStartHook) Decision { return h(c) })
}

func (c *Context) fireModelStart(req *ModelRequest) Decision {
	return fireHooks(c, c.Agent.Hooks.ModelStart, "OnModelStart", func(h ModelStartHook) Decision { return h(c, req) })
}

func (c *Context) fireModelEnd(resp *ModelResponse) Decision {
	return fireHooks(c, c.Agent.Hooks.ModelEnd, "OnModelEnd", func(h ModelEndHook) Decision { return h(c, resp) })
}

func (c *Context) fireToolStart(call *ToolCall, t *Tool) Decision {
	return fireHooks(c, c.Agent.Hooks.ToolStart, "OnToolStart", func(h ToolStartHook) Decision { return h(c, call, t) })
}

func (c *Context) fireToolEnd(call *ToolCall, res *ToolResult) Decision {
	return fireHooks(c, c.Agent.Hooks.ToolEnd, "OnToolEnd", func(h ToolEndHook) Decision { return h(c, call, res) })
}

func (c *Context) fireTurnEnd() Decision {
	return fireHooks(c, c.Agent.Hooks.TurnEnd, "OnTurnEnd", func(h TurnEndHook) Decision { return h(c) })
}

func (c *Context) fireShouldStop() Decision {
	return fireHooks(c, c.Agent.Hooks.ShouldStop, "OnShouldStop", func(h ShouldStopHook) Decision { return h(c) })
}

func (c *Context) fireMaxTurns() Decision {
	return fireHooks(c, c.Agent.Hooks.MaxTurns, "OnMaxTurns", func(h MaxTurnsHook) Decision { return h(c) })
}

func (c *Context) fireError(err error) Decision {
	return fireHooks(c, c.Agent.Hooks.Error, "OnError", func(h ErrorHook) Decision { return h(c, err) })
}

func (c *Context) fireRunEnd(reason StopReason) {
	// Run 已结束，panic 只发事件：此时没有更合适的出口。
	for _, h := range c.Agent.Hooks.RunEnd {
		if isNil(h) {
			continue
		}
		func() {
			defer func() {
				if r := recover(); r != nil {
					c.emit(Event{Type: EvError, Data: ErrorEvent{Stage: "hook", Err: fmt.Errorf("hook OnRunEnd panicked: %v", r)}})
				}
			}()
			h(c, reason)
		}()
	}
}
