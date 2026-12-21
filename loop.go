package ga

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"
)

func (a *Agent) loop(c *Context, input []*Message) (*RunResult, error) {
	c.beginRun()
	if len(input) > 0 {
		c.Append(input...)
	}
	c.emit(Event{Type: EvRunStart, Data: RunStartEvent{Input: input}})

	if err := c.fireRunStart(); err != nil {
		return finish(c, StopError, asRunError("hook:OnRunStart", err))
	}

	reason, runErr := StopNone, error(nil)
	for i := 0; i < a.cfg.MaxTurns && reason == StopNone; i++ {
		reason, runErr = a.turn(c)
	}
	if reason == StopNone {
		reason, runErr = a.afterTurns(c)
	}

	switch {
	case runErr != nil:
		return finish(c, reason, asRunError("run", runErr))
	case reason == StopCanceled:
		return finish(c, reason, asRunError("run", c.RunContext().Err()))
	}
	return finish(c, reason, nil)
}

// finish 是 Run 的唯一收尾出口：丢弃注入残留 → settle → OnRunEnd → 快照 → EvRunEnd。
// 所有提前返回的路径都走这里，杜绝「某条分支少拼一句」。
func finish(c *Context, reason StopReason, runErr *RunError) (*RunResult, error) {
	c.dropStaged()

	settle(c, reason)
	c.fireRunEnd(reason)
	res := c.snapshot()
	c.emit(Event{Type: EvRunEnd, Data: RunEndEvent{Reason: reason, Result: res}})

	if runErr != nil {
		runErr.Turn = res.Turn
		runErr.Span = c.span
		return res, runErr
	}
	return res, nil
}

// afterTurns 是轮次耗尽后的收尾，OnMaxTurns 可改写结论。
func (a *Agent) afterTurns(c *Context) (StopReason, error) {
	switch d := c.fireMaxTurns(); d.Kind {
	case KindStop:
		if d.Msg != nil {
			c.produce(d.Msg)
		}
		return StopByHook, nil
	case KindFail:
		return StopError, c.fail("hook:OnMaxTurns", d.Err)
	}
	return StopMaxTurns, nil
}

// turn 跑完一轮：模型回答 + 工具执行，然后交给 OnTurnEnd 收尾。
func (a *Agent) turn(c *Context) (reason StopReason, err error) {
	c.Turn++
	c.beginTurn()
	c.emit(Event{Type: EvTurnStart, Data: TurnEvent{Turn: c.Turn}})
	defer func() {
		// 模型或工具 panic 只毁掉本轮，reason/err 由 defer 写回。
		if r := recover(); r != nil {
			reason, err = StopError, c.fail("panic", fmt.Errorf("turn %d panicked: %v", c.Turn, r))
		}
		reason, err = a.endTurn(c, reason, err)
		c.emit(Event{Type: EvTurnEnd, Data: TurnEvent{
			Turn:     c.Turn,
			Usage:    c.TurnUsage(),
			Messages: c.TurnMessages(),
		}})
	}()

	var resp *ModelResponse
	resp, reason, err = a.respond(c)
	if reason == StopNone {
		reason, err = a.applyResponse(c, resp)
	}
	return reason, err
}

// endTurn 是 OnTurnEnd 的裁决点：本轮已有结论时 hook 只能 Fail。
func (a *Agent) endTurn(c *Context, reason StopReason, err error) (StopReason, error) {
	d := c.fireTurnEnd()
	if reason == StopCanceled {
		return reason, err
	}
	if d.Kind == KindFail {
		return StopError, c.fail("hook:OnTurnEnd", d.Err)
	}
	if reason != StopNone {
		return reason, err
	}
	if h := a.halt(c, d); h != nil {
		return h.reason, h.err
	}
	return StopNone, nil
}

func (a *Agent) applyResponse(c *Context, resp *ModelResponse) (StopReason, error) {
	if truncated(resp.FinishReason) {
		return StopTruncated, nil
	}

	if len(resp.Message.ToolCalls) == 0 {
		return StopNoTool, nil
	}

	outcomes, stopCall, failErr := a.execTools(c, resp.Message.ToolCalls)
	for _, o := range outcomes {
		if o.msg != nil {
			c.produce(o.msg)
		}
	}
	if c.RunContext().Err() != nil {
		return StopCanceled, nil
	}
	// 只处理框架级失败（panic/Fail）；业务错误已作为消息回给模型。
	if failErr != nil {
		return StopError, failErr
	}
	if stopCall != nil {
		c.StopTool = stopCall
		return StopByTool, nil
	}
	return StopNone, nil
}

func truncated(finish string) bool {
	switch finish {
	case "length", "max_tokens", "max_output_tokens":
		return true
	}
	return false
}

// respond 是一次模型调用，模型侧 hook 都落在这里。
func (a *Agent) respond(c *Context) (*ModelResponse, StopReason, error) {
	if h := a.halt(c, c.fireTurnStart()); h != nil {
		return nil, h.reason, h.err
	}

	req := a.buildRequest(c)
	if h := a.halt(c, c.fireModelStart(req)); h != nil {
		return nil, h.reason, h.err
	}
	req.Messages = append(req.Messages, c.settleStaged()...)

	resp, err := a.callModel(c, req)
	if err != nil {
		if c.RunContext().Err() != nil {
			return nil, StopCanceled, nil
		}
		// OnError 的三种答复：Next 把原错误抛给调用方，Fail 换成 hook 给的错误，
		// Stop 吞掉错误、按 hook 收尾（所以这里不该是 StopError，否则就是 error 配 nil err）。
		switch ed := c.fireError(err); ed.Kind {
		case KindStop:
			if ed.Msg != nil {
				c.produce(ed.Msg)
			}
			return nil, StopByHook, nil
		case KindFail:
			return nil, StopError, ed.Err
		}
		return nil, StopError, c.fail("model", err)
	}

	resp = normalizeResponse(resp)

	var stop bool
	switch d := c.fireModelEnd(resp); d.Kind {
	case KindFail:
		return nil, StopError, d.Err
	case KindStop:
		resp.Message = droppedMessage(d.Msg)
		resp.Message.Usage = &resp.Usage
		stop = true
	default:
		if truncated(resp.FinishReason) {
			resp.Message.ToolCalls = nil
		} else if len(resp.Message.ToolCalls) == 0 {
			switch sd := c.fireShouldStop(); sd.Kind {
			case KindFail:
				return nil, StopError, sd.Err
			case KindStop:
				stop = true
				if sd.Msg != nil {
					resp.Message = droppedMessage(sd.Msg)
					resp.Message.Usage = &resp.Usage
				}
			}
		}
	}

	if !resp.Message.Empty() {
		c.produce(resp.Message)
	}
	c.emit(Event{Type: EvModelEnd, Data: ModelEndEvent{
		Message:      resp.Message,
		Usage:        resp.Usage,
		FinishReason: resp.FinishReason,
	}})

	if stop {
		return nil, StopByHook, nil
	}
	return resp, StopNone, nil
}

type halt struct {
	reason StopReason
	err    error
}

func (a *Agent) halt(c *Context, d Decision) *halt {
	switch d.Kind {
	case KindFail:
		return &halt{reason: StopError, err: d.Err}
	case KindStop:
		if d.Msg != nil {
			c.produce(d.Msg)
		}
		return &halt{reason: StopByHook}
	}
	return nil
}

func normalizeResponse(resp *ModelResponse) *ModelResponse {
	if resp == nil {
		resp = &ModelResponse{}
	}
	if resp.Message == nil {
		resp.Message = &Message{}
	}
	if resp.Message.Role == "" {
		resp.Message.Role = RoleAssistant
	}
	resp.Message.Usage = &resp.Usage
	return resp
}

func droppedMessage(m *Message) *Message {
	if m == nil {
		return &Message{Role: RoleAssistant}
	}
	m.Role = RoleAssistant
	return m
}

func (a *Agent) buildRequest(c *Context) *ModelRequest {
	all := c.Messages()
	instruction := c.Instruction()

	msgs := make([]*Message, 0, len(all))
	var sysParts []string
	for _, m := range all {
		if m == nil {
			continue
		}
		if m.Role == RoleSystem {
			if t := strings.TrimSpace(m.Text()); t != "" {
				sysParts = append(sysParts, t)
			}
			continue
		}
		msgs = append(msgs, m)
	}

	parts := make([]string, 0, len(sysParts)+len(c.SystemSections())+1)
	if instruction != "" {
		parts = append(parts, instruction)
	}
	parts = append(parts, sysParts...)
	parts = append(parts, c.SystemSections()...)

	return &ModelRequest{
		SystemPrompt: strings.Join(parts, "\n\n"),
		Messages:     msgs,
		Tools:        c.Tools().Specs(),
		Params:       map[string]any{},
		Extra:        map[string]any{},
	}
}

func (a *Agent) callModel(c *Context, req *ModelRequest) (*ModelResponse, error) {
	c.emit(Event{Type: EvModelStart, Data: ModelStartEvent{MsgCount: len(req.Messages), ToolCount: len(req.Tools)}})

	if sm, ok := a.Model.(StreamModel); ok {
		return a.callStream(c, sm, req)
	}
	resp, err := a.Model.Generate(c, req)
	if err != nil {
		c.emit(Event{Type: EvError, Data: ErrorEvent{Stage: "model", Err: err}})
		return nil, err
	}
	if resp == nil {
		resp = &ModelResponse{}
	}
	if (resp.Message == nil || resp.Message.Empty()) && resp.FinishReason == "" && resp.Usage.Zero() {
		if err := c.RunContext().Err(); err != nil {
			return nil, err
		}
		err := fmt.Errorf("ga: empty response from model %q", a.Model.Name())
		c.emit(Event{Type: EvError, Data: ErrorEvent{Stage: "model", Err: err}})
		return nil, err
	}
	c.account(resp.Usage)
	return resp, nil
}

func (a *Agent) callStream(c *Context, sm StreamModel, req *ModelRequest) (*ModelResponse, error) {
	stream, err := sm.Stream(c, req)
	if err != nil {
		c.emit(Event{Type: EvError, Data: ErrorEvent{Stage: "model", Err: err}})
		return nil, err
	}
	defer stream.Close()

	var text strings.Builder
	var thinking strings.Builder
	blocks := map[int]*Reasoning{}
	var blockOrder []int
	calls := map[int]*ToolCall{}
	var order []int
	finish := ""
	var usage Usage

	for {
		chunk, rerr := stream.Recv()
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			c.emit(Event{Type: EvError, Data: ErrorEvent{Stage: "model", Err: rerr}})
			return nil, rerr
		}
		if chunk == nil {
			continue
		}
		if chunk.TextDelta != "" {
			text.WriteString(chunk.TextDelta)
			c.emit(Event{Type: EvTextDelta, Data: DeltaEvent{Text: chunk.TextDelta}})
		}
		if chunk.ThinkingDelta != "" {
			thinking.WriteString(chunk.ThinkingDelta)
			reasoningBlock(blocks, &blockOrder, chunk.ThinkingIndex).Text += chunk.ThinkingDelta
			c.emit(Event{Type: EvThinkingDelta, Data: DeltaEvent{Text: chunk.ThinkingDelta}})
		}
		if chunk.Signature != "" {
			reasoningBlock(blocks, &blockOrder, chunk.ThinkingIndex).Signature += chunk.Signature
		}
		if chunk.Redacted != "" {
			b := reasoningBlock(blocks, &blockOrder, chunk.ThinkingIndex)
			b.Type = "redacted_thinking"
			b.Data = chunk.Redacted
		}
		if chunk.Reasoning != nil {
			b := reasoningBlock(blocks, &blockOrder, chunk.ThinkingIndex)
			if chunk.Reasoning.Type != "" {
				b.Type = chunk.Reasoning.Type
			}
			if chunk.Reasoning.ID != "" {
				b.ID = chunk.Reasoning.ID
			}
			if chunk.Reasoning.Text != "" {
				b.Text += chunk.Reasoning.Text
			}
			if chunk.Reasoning.Data != "" {
				b.Data = chunk.Reasoning.Data
			}
		}
		for _, td := range chunk.ToolCalls {
			slot, ok := calls[td.Index]
			if !ok {
				slot = &ToolCall{}
				calls[td.Index] = slot
				order = append(order, td.Index)
			}
			if td.ID != "" {
				slot.ID = td.ID
			}
			if td.Name != "" {
				if slot.Name == "" {
					slot.Name = td.Name
				}
			}
			if td.Arguments != "" {
				slot.Arguments = append(slot.Arguments, td.Arguments...)
			}
			c.emit(Event{Type: EvToolDelta, Data: ToolDeltaEvent{CallID: slot.ID, Name: slot.Name, Index: td.Index, ArgsChunk: td.Arguments}})
		}
		if chunk.FinishReason != "" {
			finish = chunk.FinishReason
		}
		if chunk.Usage != nil {
			usage = *chunk.Usage
		}
	}

	msg := &Message{Role: RoleAssistant, Content: text.String()}
	msg.ReasoningContent = thinking.String()
	for _, i := range blockOrder {
		if b := blocks[i]; b.Signature != "" || b.Data != "" || b.ID != "" {
			msg.Reasoning = append(msg.Reasoning, *b)
		}
	}
	sort.Ints(order)
	for _, i := range order {
		tc := calls[i]
		if tc == nil || tc.Name == "" {
			continue
		}
		if tc.ID == "" {
			tc.ID = newID()
		}
		if len(tc.Arguments) == 0 {
			tc.Arguments = json.RawMessage("{}")
		}
		msg.ToolCalls = append(msg.ToolCalls, *tc)
	}

	if text.Len() == 0 && thinking.Len() == 0 && len(calls) == 0 && finish == "" && usage.Zero() {
		err := fmt.Errorf("ga: empty stream response from model %q", a.Model.Name())
		c.emit(Event{Type: EvError, Data: ErrorEvent{Stage: "model", Err: err}})
		return nil, err
	}

	c.account(usage)
	return &ModelResponse{Message: msg, Usage: usage, FinishReason: finish}, nil
}

type toolOutcome struct {
	call *ToolCall
	msg  *Message
	stop bool
	fail error
}

// execTools 并行跑本轮工具；业务错误回给模型，框架级失败终止 run。
// 同一个 SerialKey 的调用归为一组，组内顺序执行、组间并行。
func (a *Agent) execTools(c *Context, calls []ToolCall) ([]toolOutcome, *ToolCall, error) {
	out := make([]toolOutcome, len(calls))

	groups := map[string][]int{}
	var keys []string
	for i := range calls {
		key := c.Tools().serialKey(calls[i].Name)
		if key == "" {
			key = fmt.Sprintf("\x00%d", i)
		}
		if _, ok := groups[key]; !ok {
			keys = append(keys, key)
		}
		groups[key] = append(groups[key], i)
	}

	sem := make(chan struct{}, a.cfg.MaxParallel)
	var wg sync.WaitGroup
	for _, key := range keys {
		wg.Add(1)
		go func(idx []int) {
			defer wg.Done()
			for n, i := range idx {
				if c.RunContext().Err() != nil {
					for _, rest := range idx[n:] {
						out[rest] = canceledOutcome(&calls[rest])
					}
					return
				}
				select {
				case sem <- struct{}{}:
				case <-c.RunContext().Done():
					for _, rest := range idx[n:] {
						out[rest] = canceledOutcome(&calls[rest])
					}
					return
				}
				out[i] = a.execOne(c, &calls[i])
				<-sem
			}
		}(groups[key])
	}
	wg.Wait()

	var stopCall *ToolCall
	var failErr error
	for i := range out {
		if out[i].call == nil {
			continue
		}
		if out[i].msg == nil {
			out[i].msg = toolMsg(out[i].call, &ToolResult{Content: "(no output)"})
		}
		if out[i].fail != nil && failErr == nil {
			failErr = out[i].fail
		}
		if out[i].stop && stopCall == nil {
			stopCall = out[i].call
		}
	}
	return out, stopCall, failErr
}

func canceledOutcome(call *ToolCall) toolOutcome {
	return toolOutcome{call: call, msg: toolMsg(call, &ToolResult{Content: "(canceled before start)", IsError: true})}
}

func (a *Agent) execOne(c *Context, call *ToolCall) (out toolOutcome) {
	out = toolOutcome{call: call}
	if call.ID == "" {
		call.ID = newID()
	}

	start := time.Now()
	var res *ToolResult
	var cause error

	ev := Event{Type: EvToolStart, Data: ToolEvent{CallID: call.ID, Name: call.Name, Args: call.Arguments}}
	c.emit(ev)

	defer func() {
		if res == nil {
			res = &ToolResult{Content: "(no output)"}
		}
		elapsed := time.Since(start)
		c.emit(Event{Type: EvToolEnd, Data: ToolEvent{
			CallID: call.ID, Name: call.Name, Args: call.Arguments, Result: res, Err: cause, Duration: elapsed,
		}, Dur: elapsed})
	}()

	tool, ok := c.Tools().Get(call.Name)
	if !ok {
		res = &ToolResult{
			Content: fmt.Sprintf("tool %q not found; available tools: %s", call.Name, strings.Join(c.Tools().Names(), ", ")),
			IsError: true,
		}
		out.msg = toolMsg(call, res)
		return out
	}

	if !c.Tools().Allowed(call.Name) {
		res = &ToolResult{Content: fmt.Sprintf("tool %q 当前不可用", call.Name), IsError: true}
		out.msg = toolMsg(call, res)
		return out
	}

	if c.aborted.Load() {
		res = &ToolResult{Content: "(aborted)", IsError: true}
		out.msg = toolMsg(call, res)
		return out
	}

	if d := c.fireToolStart(call, tool); d.Kind != KindNext {
		if d.Kind == KindFail {
			res = &ToolResult{Content: d.Err.Error(), IsError: true}
			cause = d.Err
			out.fail = d.Err
			out.msg = toolMsg(call, res)
			return out
		}
		res = &ToolResult{Content: textOr(d.Msg, "(stopped)"), IsError: true, Stop: d.Kind == KindStop}
		out.msg = toolMsg(call, res)
		out.stop = res.Stop
		return out
	}

	if len(call.Arguments) == 0 {
		call.Arguments = json.RawMessage("{}")
	}
	h := c.Tools().compose(tool)
	res, cause = safeCall(call.Name, h, c, call)
	if cause != nil {
		// 工具 panic：状态不可信，补一条消息留现场，但以 StopError 终止本轮。
		res = &ToolResult{Content: cause.Error(), IsError: true}
		out.fail = c.fail("tool:"+call.Name, cause)
		cause = out.fail
		out.msg = toolMsg(call, res)
		return out
	}
	if res == nil {
		res = &ToolResult{}
	}
	if res.Content == "" && len(res.MultiContent) == 0 {
		res.Content = "(no output)"
	}

	if d := c.fireToolEnd(call, res); d.Kind != KindNext {
		if d.Kind == KindFail {
			res = &ToolResult{Content: d.Err.Error(), IsError: true}
			cause = d.Err
			out.fail = d.Err
			out.msg = toolMsg(call, res)
			return out
		}
		res = &ToolResult{Content: textOr(d.Msg, "(stopped)"), IsError: res.IsError, Stop: d.Kind == KindStop}
	}

	out.msg = toolMsg(call, res)
	out.stop = res.Stop
	return out
}

func reasoningBlock(blocks map[int]*Reasoning, order *[]int, idx int) *Reasoning {
	b, ok := blocks[idx]
	if !ok {
		b = &Reasoning{Type: "thinking"}
		blocks[idx] = b
		*order = append(*order, idx)
	}
	return b
}

func toolMsg(call *ToolCall, res *ToolResult) *Message {
	if res == nil {
		res = &ToolResult{}
	}
	m := &Message{
		Role:         RoleTool,
		ToolCallID:   call.ID,
		Name:         call.Name,
		Content:      res.Content,
		MultiContent: res.MultiContent,
	}
	if res.IsError || len(res.Meta) > 0 {
		m.Meta = map[string]any{}
		if res.IsError {
			m.Meta[metaIsError] = true
		}
		for k, v := range res.Meta {
			m.Meta[k] = v
		}
	}
	return m
}

func textOr(m *Message, def string) string {
	if m == nil {
		return def
	}
	if s := m.Text(); s != "" {
		return s
	}
	return def
}
