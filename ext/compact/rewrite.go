package compact

import (
	"fmt"
	"strings"

	ga "github.com/czasg/go-agent"
)

type compactParams struct {
	Digest string `json:"digest" desc:"更早对话的摘要：保留决策、结论、文件路径、关键数值、被否决的方案及原因；省略中间试错过程"`
}

const compactDesc = `压缩更早的对话历史，腾出上下文空间。

会在本轮结束时执行：把更早的对话归档到磁盘（可用 %[1]s 取回原文），然后用你的 digest
替换掉它们。最近若干轮对话和全部工作笔记保持原样。

什么时候用：到上下文阈值、或你自己判断早期细节已经收敛成结论时。
写 digest 前先想清楚哪些东西一旦丢了就再也推不出来 —— 那类内容应该先进 %[2]s，或者直接写进 digest。

digest 写法：不要复述对话，写压缩后仍然必要的事实。约束和禁令不要放这里（它们该进 %[2]s 或 system prompt）。

重要：这次压缩会整体替换掉当前摘要（system prompt 里 [历史摘要] 那段）。旧摘要里仍然
有效的结论、已否决的方案及其原因，必须原样带进新的 digest；只写这一轮的新内容，会让
更早的决策从上下文里消失。旧摘要已备份到本次归档，%[1]s 能找回，但别指望每次都去翻。`

func (h *Hook) compactTool() *ga.Tool {
	desc := fmt.Sprintf(compactDesc, toolRecall, toolNote)
	return ga.NewTool(toolCompact, desc, func(c *ga.Context, in compactParams) *ga.ToolResult {
		if c == nil || c.Agent == nil {
			return ga.Err(fmt.Errorf("compact: 缺少 context"))
		}
		digest := strings.TrimSpace(in.Digest)
		if digest == "" {
			return ga.Err(fmt.Errorf("compact: digest 不能为空；确实没有可总结的内容就别调用"))
		}
		if n := len([]rune(digest)); n > h.opts.MaxDigest {
			return ga.Err(fmt.Errorf("compact: digest %d 字，超过上限 %d 字。删掉中间试错过程，只留决策、结论、路径和关键数值；旧摘要里仍然有效的结论必须带上", n, h.opts.MaxDigest))
		}
		if head, cut := h.splitPoint(c.Messages()); head == cut {
			return ga.Err(fmt.Errorf("compact: 当前没有可压缩的更早对话（最近 %d 轮会保留）", h.opts.KeepRounds))
		}
		hasDigest := readText(h.digestPath(c)) != ""
		c.SetState(statePending, digest)
		msg := "已登记压缩，本轮结束时才生效；本轮若异常中断，这次压缩不会落地，需要重新调用。后续细节可用 " + toolRecall + " 取回。"
		if hasDigest {
			msg += " 新摘要会替换当前摘要，确认已把旧摘要里仍然有效的结论带上。"
		}
		return ga.Result(msg)
	})
}

// splitPoint 划出可压缩区间 [head, cut)：head 跳过开头的 system 消息，cut 之后是
// 要保留的最近若干轮。没有可压内容时返回 head==cut。
func (h *Hook) splitPoint(msgs []*ga.Message) (int, int) {
	cut := cutIndex(msgs, h.opts.KeepRounds)
	if cut <= 0 {
		return 0, 0
	}
	head := 0
	for head < cut && msgs[head].Role == ga.RoleSystem {
		head++
	}
	if cut-head < 2 {
		return head, head
	}
	return head, cut
}

func (h *Hook) OnTurnEnd(c *ga.Context) ga.Decision {
	if c == nil || c.Agent == nil {
		return ga.Next()
	}
	pending := stateString(c, statePending)
	if strings.TrimSpace(pending) == "" {
		return ga.Next()
	}
	c.SetState(statePending, "")

	msgs := c.Messages()
	head, cut := h.splitPoint(msgs)
	if head == cut {
		return ga.Next()
	}
	dropped := msgs[head:cut]

	path, err := h.archive(c, dropped, readText(h.digestPath(c)))
	if err != nil {
		c.Emit(ga.Event{Type: ga.EvError, Data: ga.ErrorEvent{Stage: "compact", Err: err}})
		return ga.Next()
	}
	if err := writeText(h.digestPath(c), pending); err != nil {
		c.Emit(ga.Event{Type: ga.EvError, Data: ga.ErrorEvent{Stage: "compact", Err: err}})
		return ga.Next()
	}

	next := make([]*ga.Message, 0, len(msgs)-len(dropped)+1)
	next = append(next, msgs[:head]...)
	if cut < len(msgs) && msgs[cut].Role == ga.RoleAssistant {
		next = append(next, ga.UserMessage("[更早的对话已压缩，摘要见系统提示；原文可用 "+toolRecall+" 取回]"))
	}
	next = append(next, msgs[cut:]...)

	c.Edit(func([]*ga.Message) []*ga.Message { return next })
	h.render(c)

	c.Emit(ga.Event{Type: EvCompact, Data: Event{
		Digest:  pending,
		Dropped: len(dropped),
		Archive: path,
		Kept:    len(next),
	}})
	return ga.Next()
}
