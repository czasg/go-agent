package ga

import (
	"context"
	"fmt"
)

const eventBuffer = 256

// RunHandle 是 RunAsync 的句柄：Events 消费实时事件，Cancel 中断，Wait 取最终结果。
type RunHandle struct {
	events chan Event
	cancel context.CancelFunc
	done   chan struct{}
	c      *Context
	res    *RunResult
	err    error
}

func (h *RunHandle) Events() <-chan Event { return h.events }

// Cancel 中断本次 Run（幂等）。
func (h *RunHandle) Cancel() { h.cancel() }

func (h *RunHandle) Wait() (*RunResult, error) {
	for {
		select {
		case <-h.done:
			return h.res, h.err
		case <-h.events:
		}
	}
}

// Session 返回这条会话本身，可接着 Run 或读历史。
func (h *RunHandle) Session() *Context { return h.c }

// RunAsync 在独立 goroutine 里跑一次 Run，事件经 Events 通道给出。
func (c *Context) RunAsync(ctx context.Context, input ...*Message) *RunHandle {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithCancel(ctx)
	events := make(chan Event, eventBuffer)
	h := &RunHandle{events: events, cancel: cancel, done: make(chan struct{}), c: c}
	deadline := ctx.Done()

	prev := c.currentEmitter()
	restore := c.setEmitter(func(e Event) {
		select {
		case events <- e:
		case <-deadline:
		}
		if prev != nil {
			prev(e)
		}
	})

	go func() {
		defer close(h.done)
		defer close(events)
		defer restore()
		// goroutine 边界：漏出去的 panic 会直接杀掉进程，也会让 Wait 永远阻塞。
		defer func() {
			if r := recover(); r != nil {
				h.err = fmt.Errorf("ga: run panicked: %v", r)
			}
		}()
		h.res, h.err = c.Run(ctx, input...)
	}()
	return h
}
