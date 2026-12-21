package compact

import (
	"fmt"
	"strings"

	ga "github.com/czasg/go-agent"
)

type noteParams struct {
	Action string `json:"action" enum:"append,replace,clear" desc:"append 追加；replace 整体改写；clear 清空"`
	Text   string `json:"text,omitempty" desc:"action 为 append/replace 时必填"`
}

const noteDesc = `维护跨压缩存活的工作笔记。压缩历史不会动它。

适合记：还没落地的约束、"不要动 X"这类禁令、当前步骤、待验证的假设、下一步计划、
被压缩后仍必须知道的事实。不适合记：已经从历史里读得到的对话内容、能随时重查的工具输出。

action：
- append  追加一段（换行分隔）
- replace 整体改写，适合笔记过长时自己收缩
- clear   清空`

func (h *Hook) noteTool() *ga.Tool {
	return ga.NewTool(toolNote, noteDesc, func(c *ga.Context, in noteParams) *ga.ToolResult {
		if c == nil || c.Agent == nil {
			return ga.Err(fmt.Errorf("compact: 缺少 context"))
		}
		cur := readText(h.notesPath(c))
		switch strings.ToLower(strings.TrimSpace(in.Action)) {
		case "append", "":
			text := strings.TrimSpace(in.Text)
			if text == "" {
				return ga.Err(fmt.Errorf("compact: append 需要 text"))
			}
			next := text
			if strings.TrimSpace(cur) != "" {
				next = cur + "\n" + text
			}
			return h.saveNote(c, next)
		case "replace":
			text := strings.TrimSpace(in.Text)
			if text == "" {
				return ga.Err(fmt.Errorf("compact: replace 需要 text，清空请用 action=clear"))
			}
			return h.saveNote(c, text)
		case "clear":
			if err := writeText(h.notesPath(c), ""); err != nil {
				return ga.Err(fmt.Errorf("compact: 清空笔记失败：%v", err))
			}
			c.SetSystemSection(sectionNotes, "")
			return ga.Result("笔记已清空")
		}
		return ga.Err(fmt.Errorf("compact: 未知 action %q，可选 append/replace/clear", in.Action))
	})
}

func (h *Hook) saveNote(c *ga.Context, text string) *ga.ToolResult {
	n := len([]rune(text))
	if n > h.opts.MaxNote {
		return ga.Err(fmt.Errorf("compact: 笔记 %d 字，超过上限 %d 字。用 action=replace 收缩，只留压缩后仍然必要的内容", n, h.opts.MaxNote))
	}
	if err := writeText(h.notesPath(c), text); err != nil {
		return ga.Err(fmt.Errorf("compact: 保存笔记失败：%v", err))
	}
	c.SetSystemSection(sectionNotes, h.notesText(c))
	return ga.Result(fmt.Sprintf("笔记已保存（%d/%d 字）", n, h.opts.MaxNote))
}
