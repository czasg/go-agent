package compact

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	ga "github.com/czasg/go-agent"
)

type recallParams struct {
	Query   string `json:"query,omitempty" desc:"关键词，大小写不敏感；留空则列出最近的归档片段"`
	Context int    `json:"context,omitempty" desc:"每个命中前后带几行，默认 2" default:"2"`
	Limit   int    `json:"limit,omitempty" desc:"最多返回多少条命中，默认 8" default:"8"`
}

const recallDesc = `在被压缩的对话归档里按关键词检索原文。

压缩只是把早期对话移出上下文，原文都在磁盘上。忘了细节、需要原始工具输出或某次具体
讨论时用它取回，不要靠猜。

query 留空则按时间倒序列出最近的片段。返回内容会带归档文件路径，命中不够可以自己
用文件工具读全文。`

const (
	defaultRecallContext = 2
	defaultRecallLimit   = 8
	maxRecallChars       = 8000
)

func (h *Hook) recallTool() *ga.Tool {
	return ga.NewTool(toolRecall, recallDesc, func(c *ga.Context, in recallParams) *ga.ToolResult {
		if c == nil {
			return ga.Err(fmt.Errorf("compact: 缺少 context"))
		}
		paths := h.listArchives(c)
		if len(paths) == 0 {
			return ga.Result("没有归档内容：还没有发生过压缩。")
		}
		span := in.Context
		if span <= 0 {
			span = defaultRecallContext
		}
		limit := in.Limit
		if limit <= 0 {
			limit = defaultRecallLimit
		}
		q := strings.ToLower(strings.TrimSpace(in.Query))
		return ga.Result(h.search(paths, q, span, limit))
	})
}

func (h *Hook) search(paths []string, q string, span, limit int) string {
	var b strings.Builder
	hits := 0
	for i := len(paths) - 1; i >= 0 && hits < limit; i-- {
		lines, err := readRecords(paths[i])
		if err != nil {
			continue
		}
		b.WriteString("== " + paths[i] + "\n")
		for j, line := range lines {
			if q != "" && !strings.Contains(strings.ToLower(line), q) {
				continue
			}
			if hits >= limit {
				break
			}
			from, to := j-span, j+span+1
			if q == "" {
				from, to = j, j+1
			}
			if from < 0 {
				from = 0
			}
			if to > len(lines) {
				to = len(lines)
			}
			for _, l := range lines[from:to] {
				b.WriteString("  " + l + "\n")
			}
			if to-from < span*2+1 {
				b.WriteString("  ...\n")
			}
			b.WriteString("\n")
			hits++
		}
	}
	if hits == 0 {
		if q == "" {
			return "归档里没有内容。"
		}
		return fmt.Sprintf("归档里没找到 %q。换个关键词，或去掉 query 列出最近片段。", q)
	}
	out := b.String()
	if len([]rune(out)) > maxRecallChars {
		runes := []rune(out)
		out = string(runes[:maxRecallChars]) + "\n...（已截断，用文件工具读上方路径获取全文）"
	}
	return out
}

func readRecords(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var out []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		raw := strings.TrimSpace(sc.Text())
		if raw == "" {
			continue
		}
		var r record
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			continue
		}
		out = append(out, r.line())
	}
	return out, sc.Err()
}
