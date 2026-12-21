package ga

import (
	"time"
)

// Messages 返回历史切片副本；元素只读，修改走 Update/Set/Edit。
func (c *Context) Messages() []*Message {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]*Message(nil), c.messages...)
}

func (c *Context) Len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.messages)
}

func (c *Context) Last() *Message {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.messages) == 0 {
		return nil
	}
	return c.messages[len(c.messages)-1]
}

func (c *Context) Find(fn func(*Message) bool) *Message {
	if c == nil || fn == nil {
		return nil
	}
	for _, m := range c.Messages() {
		if fn(m) {
			return m
		}
	}
	return nil
}

func (c *Context) FindLast(fn func(*Message) bool) *Message {
	if c == nil || fn == nil {
		return nil
	}
	msgs := c.Messages()
	for i := len(msgs) - 1; i >= 0; i-- {
		if fn(msgs[i]) {
			return msgs[i]
		}
	}
	return nil
}

func (c *Context) IndexOf(id string) int {
	if c == nil {
		return -1
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, m := range c.messages {
		if m.ID == id {
			return i
		}
	}
	return -1
}

// admit 给缺 ID / 缺时间的消息补上，已带的原样保留。
func (c *Context) admit(m *Message) *Message {
	if m == nil {
		return nil
	}
	if m.ID == "" {
		m.ID = newID()
	}
	if m.CreatedAt.IsZero() {
		m.CreatedAt = time.Now()
	}
	return m
}

// Append 追加消息。
func (c *Context) Append(msgs ...*Message) {
	if c == nil {
		return
	}
	c.mu.Lock()
	for _, m := range msgs {
		if m = c.admit(m); m != nil {
			c.messages = append(c.messages, m)
		}
	}
	c.mu.Unlock()
}

// Insert 在下标 i 插入一条。
func (c *Context) Insert(i int, m *Message) {
	if c == nil || m == nil {
		return
	}
	c.mu.Lock()
	if i < 0 {
		i = 0
	}
	if i > len(c.messages) {
		i = len(c.messages)
	}
	c.messages = append(c.messages, nil)
	copy(c.messages[i+1:], c.messages[i:])
	c.messages[i] = c.admit(m)
	c.mu.Unlock()
}

func (c *Context) InsertBefore(id string, m *Message) bool {
	i := c.IndexOf(id)
	if i < 0 {
		return false
	}
	c.Insert(i, m)
	return true
}

func (c *Context) Set(i int, m *Message) bool {
	if c == nil || m == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if i < 0 || i >= len(c.messages) {
		return false
	}
	if m.ID == "" {
		m.ID = newID()
	}
	c.messages[i] = m
	return true
}

// Update 在副本上改一条消息再替换指针，ID 不变。
func (c *Context) Update(id string, fn func(*Message)) bool {
	if c == nil || fn == nil {
		return false
	}
	c.mu.Lock()
	idx := -1
	for i, cur := range c.messages {
		if cur.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		c.mu.Unlock()
		return false
	}
	target := c.messages[idx].Clone()
	c.mu.Unlock()

	fn(target)

	c.mu.Lock()
	defer c.mu.Unlock()
	for i, cur := range c.messages {
		if cur.ID == id {
			c.messages[i] = target
			return true
		}
	}
	return false
}

// Remove 按下标删一条，下标越界返回 false。
func (c *Context) Remove(i int) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if i < 0 || i >= len(c.messages) {
		return false
	}
	c.messages = append(c.messages[:i], c.messages[i+1:]...)
	return true
}

// RemoveWhere 删掉所有命中的消息，返回条数。
func (c *Context) RemoveWhere(fn func(*Message) bool) int {
	if c == nil || fn == nil {
		return 0
	}
	drop := map[*Message]struct{}{}
	for _, m := range c.Messages() {
		if fn(m) {
			drop[m] = struct{}{}
		}
	}
	if len(drop) == 0 {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	kept := make([]*Message, 0, len(c.messages))
	removed := 0
	for _, m := range c.messages {
		if _, ok := drop[m]; ok {
			removed++
			continue
		}
		kept = append(kept, m)
	}
	c.messages = kept
	return removed
}

// Edit 整块替换历史。fn 里不要回调 Context 的方法。
func (c *Context) Edit(fn func([]*Message) []*Message) {
	if c == nil || fn == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	next := fn(append([]*Message(nil), c.messages...))

	clean := make([]*Message, 0, len(next))
	for _, m := range next {
		if m = c.admit(m); m != nil {
			clean = append(clean, m)
		}
	}
	c.messages = clean
}

// Instruction 初始值来自模板，会话内可独立修改。
func (c *Context) Instruction() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.instruction
}

func (c *Context) SetInstruction(s string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.instruction = s
	c.mu.Unlock()
}

// Clear 清空历史；keepInstruction 为 false 时连 instruction 一起清。
func (c *Context) Clear(keepInstruction bool) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.messages = nil
	c.runAdded = nil
	c.turnAdded = nil
	if !keepInstruction {
		c.instruction = ""
	}
	c.mu.Unlock()
}

func (c *Context) Rounds() []Round {
	return Rounds(c.Messages())
}

func (c *Context) ContextTokens() int { return Tokens(c.Messages()) }

// appendSeed 补齐 ID/时间后存入模板种子历史。
func (a *Agent) appendSeed(msgs []*Message) {
	for _, m := range msgs {
		if m == nil {
			continue
		}
		if m.ID == "" {
			m.ID = newID()
		}
		if m.CreatedAt.IsZero() {
			m.CreatedAt = time.Now()
		}
		a.seed = append(a.seed, m)
	}
}

type Round struct {
	Start    int
	End      int
	Messages []*Message
}

func Rounds(msgs []*Message) []Round {
	var rounds []Round
	start := -1
	for i, m := range msgs {
		if m == nil || m.Role != RoleUser {
			continue
		}
		if start >= 0 {
			rounds = append(rounds, Round{Start: start, End: i, Messages: msgs[start:i]})
		}
		start = i
	}
	if start >= 0 {
		rounds = append(rounds, Round{Start: start, End: len(msgs), Messages: msgs[start:]})
	}
	return rounds
}

func (r Round) Tokens() int { return Tokens(r.Messages) }
