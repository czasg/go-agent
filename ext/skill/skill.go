package skill

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	ga "github.com/czasg/go-agent"
)

const (
	defaultToolName = "skill"
	skillFileName   = "SKILL.md"
)

type Skill struct {
	Name        string
	Description string
	Content     string
	Path        string
}

type Option func(*Registry)

func WithDir(dir string) Option {
	return func(r *Registry) {
		if dir = strings.TrimSpace(dir); dir == "" {
			return
		}
		if abs, err := filepath.Abs(dir); err == nil {
			r.dirs = append(r.dirs, abs)
		}
	}
}

func WithToolName(name string) Option {
	return func(r *Registry) {
		if name = strings.TrimSpace(name); name != "" {
			r.toolName = name
		}
	}
}

type Registry struct {
	dirs     []string
	skills   map[string]Skill
	names    []string
	toolName string
	tool     *ga.Tool
}

// New 创建技能注册表：扫描每个 dir 下的 <name>/SKILL.md，把技能清单写进技能工具的描述，
// 模型通过调用该工具拿到某个技能的正文。
//
//	r := skill.New(skill.WithDir("./skills"), skill.WithDir("./extra-skills"))
//	a := ga.New(ga.WithModel(m), r.Options()...)
//
// 技能名就是目录名。description 优先取 SKILL.md frontmatter 里的 description，
// 没有则取正文第一行。技能正文只在模型主动加载时才进上下文，清单始终在工具描述里。
// 目录不存在或读不到就跳过，不会报错。
func New(opts ...Option) *Registry {
	r := &Registry{skills: map[string]Skill{}, toolName: defaultToolName}
	for _, o := range opts {
		if o != nil {
			o(r)
		}
	}
	for _, dir := range r.dirs {
		r.loadDir(dir)
	}
	for name := range r.skills {
		r.names = append(r.names, name)
	}
	sort.Strings(r.names)
	r.tool = r.buildTool()
	return r
}

func (r *Registry) loadDir(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		path := filepath.Join(dir, e.Name(), skillFileName)
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
			continue
		}
		r.loadPath(e.Name(), path)
	}
}

func (r *Registry) loadPath(name, path string) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	fm, body, _ := splitFrontmatter(string(data))
	desc := strings.TrimSpace(fm.values["description"])
	if desc == "" {
		desc = firstLine(body)
	}
	r.skills[name] = Skill{Name: name, Description: desc, Content: strings.TrimSpace(body), Path: path}
}

func firstLine(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#")); line != "" {
			return line
		}
	}
	return ""
}

func (r *Registry) Tool() *ga.Tool { return r.tool }

func (r *Registry) Tools() []*ga.Tool { return []*ga.Tool{r.tool} }

func (r *Registry) Options() []ga.Option { return []ga.Option{ga.WithTools(r.tool)} }
