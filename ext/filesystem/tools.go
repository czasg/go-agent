package filesystem

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	ga "github.com/czasg/go-agent"
)

const (
	readDefaultLines = 2000
	readMaxChars     = 200_000
	readBufSize      = 64 * 1024
	// readScanMax 之内的文件会顺带数一遍总行数，超出的只报到「后面还有内容」，
	// 免得为了一个页脚把整个大文件扫一遍。
	readScanMax = 8 << 20
)

type readArgs struct {
	Path   string `json:"path" desc:"文件路径" required:"true"`
	Offset int    `json:"offset,omitempty" desc:"起始行号，1 起，默认 1"`
	Limit  int    `json:"limit,omitempty" desc:"读取行数，默认 2000"`
}

func readTool(f *FS) *ga.Tool {
	return ga.NewTool("read_file",
		"按行读取文件内容（默认第 1 行起 2000 行，可指 offset/limit 翻页；单次最多返回 200000 字符，超出截断）",
		func(c *ga.Context, in readArgs) *ga.ToolResult {
			if in.Path == "" {
				return ga.Result("path 不能为空").AsErr()
			}
			if in.Offset <= 0 {
				in.Offset = 1
			}
			if in.Limit <= 0 {
				in.Limit = readDefaultLines
			}

			file, err := os.Open(f.resolve(in.Path))
			if err != nil {
				return ga.Err(err)
			}
			defer file.Close()

			wantTotal := true
			if info, err := file.Stat(); err == nil && info.Size() > readScanMax {
				wantTotal = false
			}

			page, err := readRange(bufio.NewReaderSize(file, readBufSize), in.Offset, in.Limit, wantTotal)
			if err != nil {
				return ga.Err(err)
			}
			return ga.Result(page.render(in.Offset))
		})
}

// readPage 是一次读取的结果。total 为 -1 表示没把文件读完、总行数未知。
type readPage struct {
	text      string
	start     int
	end       int
	total     int
	more      bool
	truncated bool
}

func (p *readPage) render(offset int) string {
	if p.total == 0 {
		return ""
	}
	if p.start == 0 {
		if p.total >= 0 {
			return fmt.Sprintf("offset %d 超出文件总行数 %d", offset, p.total)
		}
		return fmt.Sprintf("offset %d 超出文件内容（文件较大，未统计总行数）", offset)
	}
	out := p.text
	if p.truncated {
		return out + fmt.Sprintf("\n[本次已读 %d 字符，超出单次 %d 字符上限已截断；继续读取请设 offset=%d]",
			utf8.RuneCountInString(out), readMaxChars, p.end+1)
	}
	switch {
	case p.more && p.total < 0:
		out += fmt.Sprintf("\n[已读第 %d-%d 行，后面还有内容；继续读取请设 offset=%d]", p.start, p.end, p.end+1)
	case p.more:
		out += fmt.Sprintf("\n[已读第 %d-%d 行，共 %d 行；继续读取请设 offset=%d]", p.start, p.end, p.total, p.end+1)
	}
	return out
}

// readRange 流式扫过文件，只保留 [offset, offset+limit) 这段。内存占用与 limit 和字符预算
// 挂钩，与文件大小无关：跳过的行只消费不拼接，超长单行也会在预算处停下。
func readRange(r *bufio.Reader, offset, limit int, wantTotal bool) (*readPage, error) {
	p := &readPage{total: -1}
	var out strings.Builder
	var cur []byte
	lineNo := 0
	lineOpen := false
	keeping := false
	used, curRunes := 0, 0

	flush := func() {
		// ReadLine 已经把行尾的 \r\n 去掉；只剩文件末尾孤立的 \r 要自己清。
		if n := len(cur); n > 0 && cur[n-1] == '\r' {
			cur = cur[:n-1]
		}
		if p.start == 0 {
			p.start = lineNo
		}
		p.end = lineNo
		if out.Len() > 0 {
			out.WriteByte('\n')
		}
		out.Write(cur)
		used += curRunes
		cur = cur[:0]
		curRunes = 0
	}

	for {
		frag, isPrefix, err := r.ReadLine()
		if err == io.EOF {
			p.total = lineNo
			break
		}
		if err != nil {
			return nil, err
		}
		if !lineOpen {
			lineNo++
			lineOpen = true
			cur = cur[:0]
			curRunes = 0
			keeping = lineNo >= offset && lineNo < offset+limit
			// 已经越过窗口，且不需要总行数：剩下的不必再扫。窗口之前的行不能停，
			// 否则 offset > 1 时会一行都不读就直接报越界。
			if !keeping && !wantTotal && lineNo-offset >= limit {
				p.more = true
				break
			}
		}
		if keeping {
			cur = append(cur, frag...)
			curRunes += utf8.RuneCount(frag)
			if used+curRunes >= readMaxChars {
				if left := readMaxChars - used; left > 0 {
					cur = cutRunes(cur, left)
					curRunes = left
					flush()
				}
				p.truncated = true
				p.more = true
				break
			}
		}
		if isPrefix {
			continue
		}
		lineOpen = false
		if keeping {
			flush()
		}
	}

	p.text = out.String()
	if p.total >= 0 {
		p.more = p.total > p.end
	}
	return p, nil
}

func cutRunes(b []byte, n int) []byte {
	if n <= 0 {
		return b[:0]
	}
	count := 0
	for i := 0; i < len(b); count++ {
		if count == n {
			return b[:i]
		}
		_, size := utf8.DecodeRune(b[i:])
		i += size
	}
	return b
}

type writeArgs struct {
	Path    string `json:"path" desc:"文件路径" required:"true"`
	Content string `json:"content" desc:"写入的完整内容"`
}

func writeTool(f *FS) *ga.Tool {
	return ga.NewTool("write_file", "写入文件（覆盖），自动创建父目录",
		func(c *ga.Context, in writeArgs) *ga.ToolResult {
			if in.Path == "" {
				return ga.Result("path 不能为空").AsErr()
			}
			p := f.resolve(in.Path)
			unlock := f.lockPath(p)
			defer unlock()
			if dir := filepath.Dir(p); dir != "" {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					return ga.Err(err)
				}
			}
			if err := os.WriteFile(p, []byte(in.Content), 0o644); err != nil {
				return ga.Err(err)
			}
			return ga.Result(fmt.Sprintf("已写入 %d 字节到 %s", len(in.Content), in.Path))
		})
}

type editArgs struct {
	Path       string `json:"path" desc:"文件路径" required:"true"`
	OldText    string `json:"old_text" desc:"待替换的原文，必须在文件中唯一命中" required:"true"`
	NewText    string `json:"new_text,omitempty" desc:"替换后的新文本，留空即删除 old_text"`
	ReplaceAll bool   `json:"replace_all,omitempty" desc:"old_text 命中多处时是否全部替换，默认 false（多处命中报错）"`
}

func editTool(f *FS) *ga.Tool {
	return ga.NewTool("edit_file", "对现有文件做查找替换：old_text 必须唯一命中；确实要全部替换时显式设 replace_all=true",
		func(c *ga.Context, in editArgs) *ga.ToolResult {
			if in.Path == "" || in.OldText == "" {
				return ga.Result("path 与 old_text 不能为空").AsErr()
			}
			p := f.resolve(in.Path)
			unlock := f.lockPath(p)
			defer unlock()
			data, err := os.ReadFile(p)
			if err != nil {
				return ga.Err(err)
			}
			content := string(data)
			oldText, newText := in.OldText, in.NewText
			crlf := isCRLF(content)
			if crlf {
				content, oldText, newText = toLF(content), toLF(oldText), toLF(newText)
			}
			n := strings.Count(content, oldText)
			if n == 0 {
				return ga.Result(fmt.Sprintf("在 %s 中未找到 old_text", in.Path)).AsErr()
			}
			if n > 1 && !in.ReplaceAll {
				return ga.Result(fmt.Sprintf("在 %s 中命中 %d 处 old_text（第 %s 行），未做修改。请补足上下文使其唯一，或设 replace_all=true 全部替换",
					in.Path, n, hitLines(content, oldText))).AsErr()
			}
			out := strings.ReplaceAll(content, oldText, newText)
			if crlf {
				out = toCRLF(out)
			}
			if err := os.WriteFile(p, []byte(out), 0o644); err != nil {
				return ga.Err(err)
			}
			return ga.Result(fmt.Sprintf("在 %s 中替换了 %d 处", in.Path, n))
		})
}

func isCRLF(s string) bool {
	return strings.Contains(s, "\r\n") && strings.Count(s, "\r\n") == strings.Count(s, "\n")
}

func toLF(s string) string {
	return strings.ReplaceAll(s, "\r\n", "\n")
}

func toCRLF(s string) string {
	return strings.ReplaceAll(s, "\n", "\r\n")
}

func hitLines(content, old string) string {
	var b strings.Builder
	idx, line, scanned, first, last := 0, 0, 0, true, -1
	for {
		i := strings.Index(content[idx:], old)
		if i < 0 {
			return b.String()
		}
		start := idx + i
		line += strings.Count(content[scanned:start], "\n")
		scanned = start
		if line != last {
			if !first {
				b.WriteString("、")
			}
			first = false
			fmt.Fprintf(&b, "%d", line+1)
			last = line
		}
		idx = start + len(old)
	}
}

type terminalArgs struct {
	Command string `json:"command" desc:"完整终端命令，语法须与当前系统一致" required:"true"`
	Timeout int    `json:"timeout,omitempty" desc:"超时秒数，默认 120，最大 3600"`
}

func terminalTool(f *FS) *ga.Tool {
	return ga.NewTool("terminal", terminalDesc(),
		func(c *ga.Context, in terminalArgs) *ga.ToolResult {
			if strings.TrimSpace(in.Command) == "" {
				return ga.Result("command 不能为空").AsErr()
			}
			d := 120 * time.Second
			if in.Timeout > 0 {
				d = time.Duration(in.Timeout) * time.Second
			}
			d = min(max(d, time.Second), 3600*time.Second)
			ctx, cancel := context.WithTimeout(c.RunContext(), d)
			defer cancel()

			cmd := terminalCmd(ctx, in.Command, f.workspace)
			out, err := cmd.CombinedOutput()
			text := strings.TrimSpace(decodeOutput(out))
			if ctx.Err() == context.DeadlineExceeded {
				return ga.Result(fmt.Sprintf("%s\n[命令超时，已终止（上限 %s）；如需更长时间请设 timeout 参数]", text, d)).AsErr()
			}
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				return ga.Result(text + fmt.Sprintf("\n[exit code %d]", exitErr.ExitCode()))
			}
			if err != nil {
				return ga.Result(text + fmt.Sprintf("\n执行失败: %v", err)).AsErr()
			}
			return ga.Result(text)
		})
}

func decodeOutput(b []byte) string {
	b = bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF})
	if utf8.Valid(b) {
		return string(b)
	}
	return strings.ToValidUTF8(string(b), "")
}

func terminalDesc() string {
	if runtime.GOOS == "windows" {
		return "在系统终端执行命令（当前系统 Windows，cmd 语法：dir、type、findstr、&、&&、|）；" +
			"非零退出码时输出与错误码一并返回，据此修正命令"
	}
	return "在系统终端执行命令（当前系统 " + runtime.GOOS + "，POSIX sh 语法：ls、cat、grep、管道与 &&）；" +
		"非零退出码时输出与错误码一并返回，据此修正命令"
}
