package filesystem

import (
	"os"
	"path/filepath"
	"runtime"
	"sync"

	ga "github.com/czasg/go-agent"
)

type FS struct {
	workspace string
	tools     []*ga.Tool
	hint      string

	mu    sync.Mutex
	locks map[string]*pathLock
}

type pathLock struct {
	mu   sync.Mutex
	refs int
}

type Option func(*FS)

func WithDir(dir string) Option {
	return func(f *FS) { f.workspace = dir }
}

// New 创建文件系统插件：四个工具（read_file / write_file / edit_file / terminal）
// 加一段运行环境 system section。
//
//	fs := filesystem.New(filesystem.WithDir(`C:\repo`))
//	a := ga.New(ga.WithModel(m), fs.Options()...)
//
// WithDir 指定的目录既是文件工具解析相对路径的基准，也是 terminal 的工作目录；不传则
// 按进程当前目录走，绝对路径不受影响。同一个路径的并发写会按路径串行。
func New(opts ...Option) *FS {
	f := &FS{locks: map[string]*pathLock{}}
	for _, o := range opts {
		if o != nil {
			o(f)
		}
	}
	if f.workspace != "" {
		_ = os.MkdirAll(f.workspace, 0o755)
	}
	f.hint = buildHint(f.workspace)
	f.tools = []*ga.Tool{
		readTool(f),
		writeTool(f),
		editTool(f),
		terminalTool(f),
	}
	return f
}

func (f *FS) Tools() []*ga.Tool {
	return append([]*ga.Tool(nil), f.tools...)
}

func (f *FS) Options() []ga.Option {
	return []ga.Option{
		ga.WithTools(f.tools...),
		ga.WithHooks(f),
	}
}

func (f *FS) OnStart(c *ga.Context) {
	c.SetSystemSection("env", f.hint)
}

func buildHint(workspace string) string {
	hint := "# 运行环境\n" +
		"操作系统：" + runtime.GOOS +
		"（terminal 用系统原生 shell：Windows 写 cmd 语法 dir/type/findstr，类 Unix 写 POSIX 语法 ls/cat/grep）"
	if workspace != "" {
		hint += "\n工作区：" + workspace + "（文件工具的相对路径以此为基准，绝对路径原样使用）"
	}
	return hint
}

func (f *FS) resolve(path string) string {
	if f.workspace == "" || filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(f.workspace, path)
}

func (f *FS) lockPath(path string) func() {
	f.mu.Lock()
	l, ok := f.locks[path]
	if !ok {
		l = &pathLock{}
		f.locks[path] = l
	}
	l.refs++
	f.mu.Unlock()

	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		f.mu.Lock()
		if l.refs--; l.refs == 0 {
			delete(f.locks, path)
		}
		f.mu.Unlock()
	}
}
