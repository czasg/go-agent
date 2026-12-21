package compact

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	ga "github.com/czasg/go-agent"
)

type record struct {
	Role  string   `json:"role"`
	Text  string   `json:"text,omitempty"`
	Name  string   `json:"name,omitempty"`
	Calls []string `json:"calls,omitempty"`
	ID    string   `json:"id,omitempty"`
	At    string   `json:"at,omitempty"`
}

// sessionDir 是本次 run 的会话目录。Clone 出来的子 agent 与父共用同一个 Hook 实例，
// opts.Dir 也一样；嵌套 run 必须各用子目录，否则子任务会把父会话的摘要和笔记覆盖掉，
// 也会在启动时就读到父会话的 [历史摘要]。顶层 run 仍直接用 Dir，短生命周期的 Agent
// 指向同一个 Dir 时才能接上前一次的摘要。
func (h *Hook) sessionDir(c *ga.Context) string {
	dir := strings.TrimSpace(h.opts.Dir)
	if dir == "" {
		dir = defaultDir
	}
	if dir == "~" {
		dir = homeDir()
	} else if strings.HasPrefix(dir, "~/") || strings.HasPrefix(dir, `~\`) {
		dir = filepath.Join(homeDir(), dir[2:])
	}
	if c != nil && c.Depth > 0 {
		dir = filepath.Join(dir, c.RunID)
	}
	return dir
}

func homeDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "."
	}
	return home
}

func (h *Hook) digestPath(c *ga.Context) string { return filepath.Join(h.sessionDir(c), "digest.md") }
func (h *Hook) notesPath(c *ga.Context) string  { return filepath.Join(h.sessionDir(c), "notes.md") }

func readText(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func writeText(path, text string) error {
	if strings.TrimSpace(text) == "" {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(text), 0o644)
}

func (h *Hook) listArchives(c *ga.Context) []string {
	var out []string
	filepath.WalkDir(h.sessionDir(c), func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if strings.HasPrefix(d.Name(), "compact-") && strings.HasSuffix(d.Name(), ".jsonl") {
			out = append(out, p)
		}
		return nil
	})
	sort.Strings(out)
	return out
}

func (h *Hook) archive(c *ga.Context, msgs []*ga.Message, digest string) (string, error) {
	dir := filepath.Join(h.sessionDir(c), time.Now().Format("20060102"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path, err := filepath.Abs(filepath.Join(dir, fmt.Sprintf("compact-%d.jsonl", time.Now().UnixNano())))
	if err != nil {
		return "", err
	}

	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if strings.TrimSpace(digest) != "" {
		prev := record{Role: "digest", Text: digest, At: time.Now().Format(time.RFC3339)}
		if err := enc.Encode(prev); err != nil {
			return "", err
		}
	}
	for _, m := range msgs {
		if m == nil {
			continue
		}
		r := record{Role: string(m.Role), Text: m.Text(), Name: m.Name, ID: m.ID}
		if !m.CreatedAt.IsZero() {
			r.At = m.CreatedAt.Format(time.RFC3339)
		}
		for _, tc := range m.ToolCalls {
			r.Calls = append(r.Calls, tc.Name+"("+string(tc.Arguments)+")")
		}
		if r.Text == "" && len(r.Calls) == 0 {
			continue
		}
		if err := enc.Encode(r); err != nil {
			return "", err
		}
	}
	if err := os.WriteFile(path, []byte(buf.String()), 0o644); err != nil {
		return "", err
	}
	return path, nil
}

func (r record) line() string {
	switch {
	case r.Role == "digest":
		return "[本轮压缩前的摘要] " + r.Text
	case len(r.Calls) > 0 && r.Text != "":
		return r.Role + ": " + r.Text + " [调用 " + strings.Join(r.Calls, "; ") + "]"
	case len(r.Calls) > 0:
		return r.Role + " [调用 " + strings.Join(r.Calls, "; ") + "]"
	case r.Name != "":
		return r.Role + "(" + r.Name + "): " + r.Text
	}
	return r.Role + ": " + r.Text
}
