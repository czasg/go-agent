package modelretry

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"time"

	ga "github.com/czasg/go-agent"
)

const EventRetry ga.EventType = "modelretry.retry"

type RetryInfo struct {
	Attempt     int
	MaxAttempts int
	Delay       time.Duration
	Err         error
}

type Options struct {
	MaxAttempts int
	BaseDelay   time.Duration
	RetryIf     func(error) bool
}

func WithMaxAttempts(n int) func(*Options) {
	return func(o *Options) {
		if n > 0 {
			o.MaxAttempts = n
		}
	}
}

func WithBaseDelay(d time.Duration) func(*Options) {
	return func(o *Options) {
		if d > 0 {
			o.BaseDelay = d
		}
	}
}

func WithRetryIf(fn func(error) bool) func(*Options) {
	return func(o *Options) {
		if fn != nil {
			o.RetryIf = fn
		}
	}
}

// Model 给 Model 加一层重试，只能在 ga.UseModel 或 New 里包到 provider 外面：
//
//	m := modelretry.New(openai.New(key, model), modelretry.WithMaxAttempts(5))
//	a := ga.New(ga.WithModel(m))
//
// 默认重试 3 次，指数退避（BaseDelay 起跳，带 20% 抖动）。默认只重试可重试的错误：
// 实现了 Retryable() bool 且返回 true 的（如 APIError 的 429/5xx），以及网络层错误；
// 取消/超时、4xx（除 429）、实现 Retryable() 返回 false 的一律不重试。
// RetryIf 可整体替换判定；每次等待前发出 EventRetry 事件。
//
// 只重试 Stream 建立失败，流已经开始后的 Recv 错误不会重试。
func Model(opts ...func(*Options)) ga.ModelMiddleware {
	o := Options{MaxAttempts: 3, BaseDelay: 500 * time.Millisecond}
	for _, fn := range opts {
		if fn != nil {
			fn(&o)
		}
	}
	if o.MaxAttempts < 1 {
		o.MaxAttempts = 1
	}
	if o.BaseDelay <= 0 {
		o.BaseDelay = 500 * time.Millisecond
	}
	if o.RetryIf == nil {
		o.RetryIf = retryable
	}
	return func(m ga.Model) ga.Model {
		r := &retry{inner: m, opts: o}
		return ga.WrapModel(m, r.call, r.stream)
	}
}

func New(m ga.Model, opts ...func(*Options)) ga.Model {
	return Model(opts...)(m)
}

type retryableError interface{ Retryable() bool }

// retryable 默认只放行明确可重试的错误：实现了 Retryable() 的按其结论，
// 其余一律不重试。401/403 这类确定性失败重试只会白跑，默认判 false。
func retryable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var r retryableError
	if errors.As(err, &r) {
		return r.Retryable()
	}
	return isTransportError(err)
}

// isTransportError 认连接被拒/重置、DNS 失败、无可用路由这类“请求没发出去”的错误，
// 它们与状态码无关，重试一次通常就能好。
func isTransportError(err error) bool {
	s := err.Error()
	for _, k := range []string{
		"connection refused",
		"connection reset",
		"broken pipe",
		"no such host",
		"network is unreachable",
		"temporary failure in name resolution",
		"i/o timeout",
		"TLS handshake timeout",
	} {
		if strings.Contains(s, k) {
			return true
		}
	}
	return false
}

type retry struct {
	inner ga.Model
	opts  Options
}

func (r *retry) call(s *ga.Context, req *ga.ModelRequest) (*ga.ModelResponse, error) {
	var resp *ga.ModelResponse
	err := r.attempt(s, func() error {
		var e error
		resp, e = r.inner.Generate(s, req)
		return e
	})
	return resp, err
}

func (r *retry) stream(s *ga.Context, req *ga.ModelRequest) (ga.ModelStream, error) {
	sm, ok := r.inner.(ga.StreamModel)
	if !ok {
		return nil, fmt.Errorf("modelretry: %q 不支持流式", r.inner.Name())
	}
	var st ga.ModelStream
	err := r.attempt(s, func() error {
		var e error
		st, e = sm.Stream(s, req)
		return e
	})
	return st, err
}

// attempt 重试到成功、不可重试或次数耗尽。只重试建立阶段，流中途的错误不在重试范围内。
func (r *retry) attempt(s *ga.Context, do func() error) error {
	var last error
	for i := 0; i < r.opts.MaxAttempts; i++ {
		if i > 0 {
			if err := r.wait(s, i, last); err != nil {
				return err
			}
		}
		if last = do(); last == nil {
			return nil
		}
		if !r.opts.RetryIf(last) {
			return last
		}
	}
	return fmt.Errorf("modelretry: 重试 %d 次后仍失败: %w", r.opts.MaxAttempts, last)
}

func (r *retry) wait(s *ga.Context, attempt int, cause error) error {
	delay := r.opts.BaseDelay << (attempt - 1)
	delay += time.Duration(float64(delay) * 0.2 * rand.Float64())
	s.Emit(ga.Event{
		Type: EventRetry,
		Data: &RetryInfo{Attempt: attempt + 1, MaxAttempts: r.opts.MaxAttempts, Delay: delay, Err: cause},
	})
	timer := time.NewTimer(delay)
	defer timer.Stop()
	ctx := s.RunContext()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
