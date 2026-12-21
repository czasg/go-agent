package ga

import (
	"errors"
	"fmt"
)

type StopReason string

const (
	StopNone      StopReason = ""
	StopNoTool    StopReason = "no_tool_calls"
	StopByHook    StopReason = "hook_stop"
	StopByTool    StopReason = "tool_stop"
	StopMaxTurns  StopReason = "max_turns"
	StopTruncated StopReason = "truncated"
	StopError     StopReason = "error"
	StopCanceled  StopReason = "canceled"
)

// Failed 表示这是故障结束（而不是答完、预算耗尽、取消或工具暂停）。
func (r StopReason) Failed() bool { return r == StopError }

type RunError struct {
	Stage string
	Err   error
	Turn  int
	Span  string
}

func (e *RunError) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Span != "" {
		return fmt.Sprintf("ga: %s at %s (turn %d): %v", e.Stage, e.Span, e.Turn, e.Err)
	}
	return fmt.Sprintf("ga: %s (turn %d): %v", e.Stage, e.Turn, e.Err)
}

func (e *RunError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

type APIError struct {
	Provider string
	Status   int
	Message  string
}

func (e *APIError) Error() string {
	if e == nil {
		return "<nil>"
	}
	return fmt.Sprintf("%s: status %d: %s", e.Provider, e.Status, e.Message)
}

func (e *APIError) Retryable() bool {
	if e == nil {
		return false
	}
	return e.Status == 408 || e.Status == 429 || e.Status >= 500
}

var (
	errHookFail = errors.New("ga: hook returned Fail without an error")
	ErrRunBusy  = errors.New("ga: context is already running")
)

func asRunError(stage string, err error) *RunError {
	if err == nil {
		return nil
	}
	if re, ok := err.(*RunError); ok {
		return re
	}
	return &RunError{Stage: stage, Err: err}
}

func (c *Context) fail(stage string, err error) error {
	if err == nil {
		return nil
	}
	if _, ok := err.(*RunError); ok {
		return err
	}
	return &RunError{Stage: stage, Err: err, Turn: c.Turn, Span: c.span}
}
