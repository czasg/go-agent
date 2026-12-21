// Package repetition 检测并中断模型输出里的复读退化。
//
// LLM 偶尔会卡在循环里，把同一句"我需要先调用工具"或同一个片段一路写下去，直到 max_tokens
// 耗尽。输出本身语法正确、不触发任何错误，代价是一次完整的 token 预算白烧掉，所以要在流式
// 过程中尽早发现。Model 给流式模型加一层检测，命中后从 Recv 返回 *Error（Retryable=false），
// agent 随即结束本轮：
//
//	model = repetition.New(model, repetition.WithThinkingThreshold(4))
//
// 判定依据是尾部缓冲区里「与 p 个字符之前相同」的连续片段，长度达到 (threshold-1)*p 即认定
// 周期 p 的复读。重复单元不要求紧贴末尾 —— 模型复读之后常常再补"哈哈哈哈"、句号、分隔线，
// 按末位对齐会把这类明确循环判成正常输出。
//
// 思考与正文分开计数：思考里反复推演往往比正文复读更早出现，调低 ThinkingThreshold 能更早
// 掐断，两者默认都是 6 次。周期小于 MinPeriod（默认 8）的重复不报 —— 叠词、分隔线、省略号
// 是正常排版，不是退化。
package repetition

import (
	"fmt"

	ga "github.com/czasg/go-agent"
)

const (
	defaultMaxPeriod = 200
	defaultMinPeriod = 8
	defaultThreshold = 6
)

type Options struct {
	MaxPeriod         int
	MinPeriod         int
	ThinkingThreshold int
	TextThreshold     int
}

type Option func(*Options)

func WithMaxPeriod(n int) Option {
	return func(o *Options) {
		if n > 0 {
			o.MaxPeriod = n
		}
	}
}

func WithMinPeriod(n int) Option {
	return func(o *Options) {
		if n > 0 {
			o.MinPeriod = n
		}
	}
}

func WithThinkingThreshold(n int) Option {
	return func(o *Options) {
		if n > 0 {
			o.ThinkingThreshold = n
		}
	}
}

func WithTextThreshold(n int) Option {
	return func(o *Options) {
		if n > 0 {
			o.TextThreshold = n
		}
	}
}

type Error struct {
	Field   string
	Pattern string
	Period  int
	Repeat  int
	Chars   int
}

func (e *Error) Error() string {
	field := e.Field
	if field == "" {
		field = "thinking"
	}
	return fmt.Sprintf("repetition: %s 连续重复 %d 次 (period %d, pattern %q, buffer %d chars)", field, e.Repeat, e.Period, e.Pattern, e.Chars)
}

func (e *Error) Retryable() bool { return false }

func Model(opts ...Option) ga.ModelMiddleware {
	o := defaults(opts)
	return func(m ga.Model) ga.Model {
		sm, ok := m.(ga.StreamModel)
		if !ok {
			return m
		}
		return &streamModel{StreamModel: sm, opts: o}
	}
}

func New(m ga.Model, opts ...Option) ga.Model {
	return Model(opts...)(m)
}

func defaults(opts []Option) Options {
	o := Options{MaxPeriod: defaultMaxPeriod, MinPeriod: defaultMinPeriod}
	for _, fn := range opts {
		if fn != nil {
			fn(&o)
		}
	}
	if o.MaxPeriod < 1 {
		o.MaxPeriod = defaultMaxPeriod
	}
	if o.MinPeriod < 1 {
		o.MinPeriod = defaultMinPeriod
	}
	if o.MinPeriod > o.MaxPeriod {
		o.MinPeriod = o.MaxPeriod
	}
	if o.ThinkingThreshold < 1 {
		o.ThinkingThreshold = defaultThreshold
	}
	if o.TextThreshold < 1 {
		o.TextThreshold = defaultThreshold
	}
	return o
}

type streamModel struct {
	ga.StreamModel
	opts Options
}

func (m *streamModel) Stream(s *ga.Context, req *ga.ModelRequest) (ga.ModelStream, error) {
	st, err := m.StreamModel.Stream(s, req)
	if err != nil {
		return nil, err
	}
	return &checkedStream{
		inner:    st,
		thinking: newDetector("thinking", m.opts, m.opts.ThinkingThreshold),
		text:     newDetector("text", m.opts, m.opts.TextThreshold),
	}, nil
}

type checkedStream struct {
	inner    ga.ModelStream
	thinking *detector
	text     *detector
}

func (s *checkedStream) Recv() (*ga.StreamChunk, error) {
	chunk, err := s.inner.Recv()
	if err != nil || chunk == nil {
		return chunk, err
	}
	if e := s.thinking.check(chunk.ThinkingDelta); e != nil {
		return nil, e
	}
	if e := s.text.check(chunk.TextDelta); e != nil {
		return nil, e
	}
	return chunk, nil
}

func (s *checkedStream) Close() error { return s.inner.Close() }

type detector struct {
	field     string
	maxPeriod int
	minPeriod int
	threshold int
	buf       []rune

	// 增量检测状态：buf 每追加一个字，只更新各周期在末尾的连续匹配长度，不再每块
	// 从头扫一遍。
	cur     []int  // cur[p]：以 buf 末尾为终点的、周期 p 的连续匹配数
	reached []bool // reached[p]：本块内刚越过阈值，等块结束统一核对
	muted   []bool // muted[p]：该周期已被判为短片段循环，等连续段断开再启用
}

func newDetector(field string, o Options, threshold int) *detector {
	n := o.MaxPeriod
	return &detector{
		field:     field,
		maxPeriod: o.MaxPeriod,
		minPeriod: o.MinPeriod,
		threshold: threshold,
		buf:       make([]rune, 0, n*threshold),
		cur:       make([]int, n+1),
		reached:   make([]bool, n+1),
		muted:     make([]bool, n+1),
	}
}

func (d *detector) check(s string) error {
	if s == "" {
		return nil
	}
	for _, r := range s {
		d.buf = append(d.buf, r)
		d.step(len(d.buf) - 1)
	}
	d.trim()
	return d.hit()
}

// step 用新字符更新各周期的末尾连续匹配长度。和最长公共前后缀一样，周期 p 的匹配
// 只依赖 buf[i] 与 buf[i-p]，逐字推进即可，单字成本是 O(maxPeriod - minPeriod)。
func (d *detector) step(i int) {
	r := d.buf[i]
	limit := d.maxPeriod
	if limit > i {
		limit = i
	}
	for p := d.minPeriod; p <= limit; p++ {
		if d.buf[i-p] != r {
			d.cur[p] = 0
			d.muted[p] = false
			continue
		}
		d.cur[p]++
		// 用 >= 而不是 ==：块尾裁剪可能把越线那段的开头裁掉，导致当块按整条缓冲区
		// 核算时长度差一点。保持 reached，下一块补齐后会再核一次。
		if !d.muted[p] && d.cur[p] >= (d.threshold-1)*p {
			d.reached[p] = true
		}
	}
}

// trim 只保留尾部 maxPeriod*threshold 个字。就地左移，避免每块重新分配一个等长切片。
func (d *detector) trim() {
	maxLen := d.maxPeriod * d.threshold
	if len(d.buf) <= maxLen {
		return
	}
	copy(d.buf, d.buf[len(d.buf)-maxLen:])
	d.buf = d.buf[:maxLen]
}

// hit 核对本块内越过阈值的周期。判定仍以整条尾部缓冲区为准：循环之后模型常补
// "哈哈哈哈"、句号、分隔线，重复段不要求紧贴末尾，所以用最长连续段计算重复次数和
// 末位；增量状态只负责尽早发现「有周期越过了阈值」。
func (d *detector) hit() error {
	for p := d.minPeriod; p <= d.maxPeriod; p++ {
		if !d.reached[p] {
			continue
		}
		run, end := longestRun(d.buf, p)
		if run < (d.threshold-1)*p {
			// 连续段还在（cur[p] 未断）时只是被裁掉了开头，保留 reached 等下一块补满；
			// 段已经断了说明整条缓冲区里确实没有够长的重复，等下次重新越线。
			if d.cur[p] == 0 {
				d.reached[p] = false
			}
			continue
		}
		// 周期 8 以下的重复（叠词、分隔线、省略号）不报：候选块自身就是短片段循环时跳过，
		// 否则 "----------" 会被当成周期 8 重复 5 次。
		if shortCycle(d.buf[end-p:end], d.minPeriod) {
			d.muted[p] = true
			d.reached[p] = false
			continue
		}
		return &Error{Field: d.field, Pattern: short(d.buf[end-p:end], 80), Period: p, Repeat: run/p + 1, Chars: len(d.buf)}
	}
	return nil
}

// longestRun 找出 buf 中最长的「与 p 位之前相同」连续片段，返回片段长度和结束位置。
func longestRun(buf []rune, p int) (int, int) {
	best, bestEnd := 0, 0
	start := -1
	for i := p; i < len(buf); i++ {
		if buf[i] != buf[i-p] {
			start = -1
			continue
		}
		if start < 0 {
			start = i
		}
		if i-start+1 > best {
			best = i - start + 1
			bestEnd = i + 1
		}
	}
	return best, bestEnd
}

// shortCycle 判断候选块本身是不是更短周期的循环（叠词、分隔线、省略号）。
// 按环状串检查：候选块是某个重复单元的一段，窗口落在单元的不同位置时只是旋转，
// 用前缀周期会把旋转后恰好首尾相同的块误判成短周期。
func shortCycle(block []rune, minPeriod int) bool {
	n := len(block)
	for p := 1; p < minPeriod && p < n; p++ {
		ok := true
		for i := 0; i < n; i++ {
			if block[i] != block[(i-p+n)%n] {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

func short(r []rune, n int) string {
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n]) + "..."
}

var _ ga.StreamModel = (*streamModel)(nil)
var _ ga.ModelStream = (*checkedStream)(nil)
