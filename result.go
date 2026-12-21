package ga

// RunResult 是一次 Run 的快照，与所属会话无关：会话继续往下跑不会改写它。
type RunResult struct {
	Message  *Message   // 本次 Run 的最后一条 assistant 消息，没有则为 nil
	Reason   StopReason // 本次 Run 为什么停
	StopTool *ToolCall  // Reason 为 StopByTool 时，是那个主动暂停的调用
	Turn     int        // 本次 Run 跑了几轮（一轮 = 一次模型调用 + 其工具执行）
	Usage    Usage      // 本次 Run 内所有轮次模型调用的累计用量，不是最后一轮
	Added    []*Message // 本次 Run 新增的消息（不含上一轮遗留）
}

// Text 是本次 Run 的回答正文。
func (r *RunResult) Text() string {
	if r == nil || r.Message == nil {
		return ""
	}
	return r.Message.Text()
}

// StopMessage 是 Reason 为 StopByTool 时那条工具返回的消息（比如要向用户提问的内容）。
// 从本次 Run 新增的消息里找，不回读会话。
func (r *RunResult) StopMessage() *Message {
	if r == nil || r.StopTool == nil {
		return nil
	}
	for i := len(r.Added) - 1; i >= 0; i-- {
		m := r.Added[i]
		if m.Role == RoleTool && m.ToolCallID == r.StopTool.ID {
			return m
		}
	}
	return nil
}

// Empty 表示这次 Run 没有产出任何回答。
func (r *RunResult) Empty() bool {
	return r == nil || r.Message == nil || r.Message.Empty()
}

// Failed 表示这次 Run 因为故障结束，而不是模型答完、预算耗尽或用户主动停止。
// 只用 Reason 判定，所以 err 是否为 nil 不影响它（取消也附带 error）。
func (r *RunResult) Failed() bool {
	return r != nil && r.Reason.Failed()
}

// Cancelled 表示这次 Run 是调用方取消了 ctx 而结束的，等价于 errors.Is(err, context.Canceled)
func (r *RunResult) Cancelled() bool {
	return r != nil && r.Reason == StopCanceled
}

// snapshot 按会话记账现算一份 RunResult，loop 收尾时用。
func (c *Context) snapshot() *RunResult {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	r := &RunResult{
		Message:  c.Final,
		Reason:   c.StopReason,
		StopTool: c.StopTool,
		Turn:     c.Turn,
		Usage:    c.runUsage,
		Added:    append([]*Message(nil), c.runAdded...),
	}
	c.mu.Unlock()
	return r
}
