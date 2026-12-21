package ga

func cloneState(src map[string]string) map[string]string {
	if src == nil {
		return map[string]string{}
	}
	out := make(map[string]string, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

// SetState 是会话级键值存储：随 Context 走，不同会话互不干扰。
func (c *Context) SetState(k, v string) {
	if c == nil || k == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if v == "" {
		delete(c.data, k)
		return
	}
	if c.data == nil {
		c.data = map[string]string{}
	}
	c.data[k] = v
}

func (c *Context) State(k string) (string, bool) {
	if c == nil {
		return "", false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.data[k]
	return v, ok
}

func (c *Context) StateKeys() []string {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, 0, len(c.data))
	for k := range c.data {
		out = append(out, k)
	}
	return out
}

func (c *Context) ClearState() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.data = map[string]string{}
	c.mu.Unlock()
}

func (c *Context) stateSnapshot() map[string]string {
	if c == nil {
		return map[string]string{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return cloneState(c.data)
}
