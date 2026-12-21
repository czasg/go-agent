package compact

import (
	"fmt"

	ga "github.com/czasg/go-agent"
)

func (h *Hook) overLimit(c *ga.Context) bool {
	if c == nil || c.Agent == nil {
		return false
	}
	return calcTokens(c) >= h.limit(c)
}

func calcTokens(c *ga.Context) int {
	total := ga.Tokens(c.Messages())
	for _, s := range c.SystemSections() {
		total += ga.UserMessage(s).EstimateTokens()
	}
	return total
}

func (h *Hook) hint(c *ga.Context) string {
	total := calcTokens(c)
	return fmt.Sprintf(`[上下文提醒] 当前约 %d tokens，已到阈值 %d。历史不会自动删除，但继续堆积会挤掉后面的推理空间。

由你决定怎么压，顺序建议：
1. 先用 %[3]s 写下压缩后仍然必须知道的东西：约束、"不要动 X"这类禁令、已定的方案及理由、当前步骤、下一步、未验证的假设。
2. 再调 %[4]s，digest 参数给出更早对话的摘要：留决策、结论、文件路径、关键数值，省略中间试错过程。
3. 之后忘了细节就调 %[5]s 按关键词取回原文，被压缩的内容已归档到磁盘。

拿不准就先 %[3]s 再 %[4]s。`, total, h.limit(c), toolNote, toolCompact, toolRecall)
}
