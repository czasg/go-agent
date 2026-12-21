package skill

import (
	"fmt"
	"path/filepath"
	"strings"

	ga "github.com/czasg/go-agent"
)

type args struct {
	Name string `json:"name" desc:"技能名"`
}

func (r *Registry) buildTool() *ga.Tool {
	return ga.NewTool(r.toolName, r.description(), func(c *ga.Context, in args) *ga.ToolResult {
		name := strings.TrimSpace(in.Name)
		s, ok := r.skills[name]
		if !ok {
			return ga.Result(fmt.Sprintf("技能不存在：%s\n可用技能：%s", name, strings.Join(r.names, ", "))).AsErr()
		}
		return ga.Result(fmt.Sprintf("# %s\n\n目录：%s\n\n%s", s.Name, filepath.Dir(s.Path), s.Content)).WithMeta("skill", s.Name)
	})
}

func (r *Registry) description() string {
	if len(r.names) == 0 {
		return "加载技能。当前没有可用技能（技能目录下放置 <name>/SKILL.md）。"
	}
	var b strings.Builder
	b.WriteString("加载技能。可用技能：\n")
	for _, name := range r.names {
		fmt.Fprintf(&b, "- %s: %s\n", name, r.skills[name].Description)
	}
	return strings.TrimRight(b.String(), "\n")
}
