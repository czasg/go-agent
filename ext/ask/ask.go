package ask

import (
	"encoding/json"
	"strings"

	ga "github.com/czasg/go-agent"
)

const toolName = "ask"

type Option struct {
	Label       string `json:"label" desc:"选项文本" required:"true"`
	Description string `json:"description,omitempty" desc:"选项的补充说明"`
}

type Question struct {
	Question    string    `json:"question" desc:"问题内容" required:"true"`
	Header      string    `json:"header,omitempty" desc:"问题的简短标题"`
	Options     []*Option `json:"options,omitempty" desc:"选项列表"`
	MultiSelect bool      `json:"multiSelect,omitempty" desc:"是否允许多选"`
}

type Params struct {
	Questions []*Question `json:"questions" desc:"问题列表，1-4 个" required:"true"`
}

const description = `向用户提问并等待回复。支持一次提 1-4 个问题，每个问题包含标题、选项列表，并可设置单选或多选。
注意事项：
- 每个问题提供 2-4 个具体的、有实际意义的选项
- 禁止在选项中包含"其他"、"自定义"、"以上都不是"等兜底选项
- 选项应当互斥且覆盖主要场景`

// New 创建提问工具。工具返回 AsStop，调用它的那一轮就地结束，Run 带着
// Reason=StopByTool 返回；用户作答后用 Reply 把答案写回那条 tool 消息，
// 再把同一个 Context 交给 Run 即可接着走。
//
//	a := ga.New(ga.WithModel(m), ga.WithTools(ask.New()))
//
//	c := a.NewContext()
//	r, _ := c.Run(ctx, ga.UserMessage("帮我选个数据库"))
//	if qs := ask.Parse(r); len(qs) > 0 {
//		answer := promptUser(qs)
//		ask.Reply(c, answer)
//		r, _ = c.Run(ctx) // 不传输入即续写同一份历史
//	}
//
// Parse 与 Reply 只在 res.StopTool 确实是本工具时才生效，其它原因结束的 run
// 返回空列表 / false；res 传 nil 时退回读会话记账。
func New() *ga.Tool {
	return ga.NewTool(toolName, description,
		func(c *ga.Context, in Params) *ga.ToolResult {
			payload, err := json.Marshal(in.Questions)
			if err != nil {
				return ga.Err(err)
			}
			return ga.Result(string(payload)).AsStop()
		})
}

func Parse(res *ga.RunResult) []*Question {
	if res == nil || res.Reason != ga.StopByTool || res.StopTool == nil {
		return nil
	}
	if res.StopTool.Name != toolName {
		return nil
	}
	var in Params
	if err := json.Unmarshal(res.StopTool.Arguments, &in); err != nil {
		return nil
	}
	return in.Questions
}

// Reply 把用户答案写回 c 里那条提问工具的返回消息，之后 c.Run(...) 即可接着走。
func Reply(c *ga.Context, answer string) bool {
	return ReplyTo(c, nil, answer)
}

// ReplyTo 依据 res 判定"这次 Run 停在提问工具上"；res 为 nil 时看会话记账。
func ReplyTo(c *ga.Context, res *ga.RunResult, answer string) bool {
	if c == nil {
		return false
	}
	var stop *ga.ToolCall
	if res != nil {
		if res.Reason != ga.StopByTool {
			return false
		}
		stop = res.StopTool
	} else {
		if c.StopTool == nil {
			return false
		}
		stop = c.StopTool
	}
	if stop == nil || stop.Name != toolName {
		return false
	}
	var msg *ga.Message
	for _, m := range c.Messages() {
		if m.Role == ga.RoleTool && m.ToolCallID == stop.ID {
			msg = m
			break
		}
	}
	if msg == nil {
		return false
	}
	answer = strings.TrimSpace(answer)
	if answer == "" {
		return false
	}
	return c.Update(msg.ID, func(m *ga.Message) {
		m.Content = answer
		m.MultiContent = nil
	})
}
