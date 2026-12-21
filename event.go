package ga

import (
	"context"
	"encoding/json"
	"time"
)

type EventType string

const (
	EvRunStart      EventType = "run_start"
	EvTurnStart     EventType = "turn_start"
	EvModelStart    EventType = "model_start"
	EvTextDelta     EventType = "text_delta"
	EvThinkingDelta EventType = "thinking_delta"
	EvToolDelta     EventType = "tool_delta"
	EvModelEnd      EventType = "model_end"
	EvToolStart     EventType = "tool_start"
	EvToolEnd       EventType = "tool_end"
	EvTurnEnd       EventType = "turn_end"
	EvHook          EventType = "hook"
	EvError         EventType = "error"
	EvRunEnd        EventType = "run_end"
)

type Event struct {
	Time time.Time
	Dur  time.Duration
	Type EventType
	Data any

	TraceID string

	RootID   string
	RunID    string
	ParentID string
	Depth    int
	Span     string
	Turn     int
	Owner    string

	Internal bool
}

type RunStartEvent struct {
	Input []*Message
}

type RunEndEvent struct {
	Reason StopReason
	Result *RunResult
}

type TurnEvent struct {
	Turn     int
	Usage    Usage
	Messages []*Message
}

type ModelStartEvent struct {
	MsgCount  int
	ToolCount int
}

type ModelEndEvent struct {
	Message      *Message
	Usage        Usage
	FinishReason string
}

type DeltaEvent struct {
	Text string
}

type ToolDeltaEvent struct {
	CallID    string
	Name      string
	Index     int
	ArgsChunk string
}

type ToolEvent struct {
	CallID   string
	Name     string
	Args     json.RawMessage
	Result   *ToolResult
	Err      error
	Duration time.Duration
}

type HookEvent struct {
	Name string
	Kind string
	Msg  *Message
}

type ErrorEvent struct {
	Stage string
	Err   error
}

type Emitter func(Event)

type traceKey struct{}

func WithTraceID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, traceKey{}, id)
}

func TraceIDFrom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if v, ok := ctx.Value(traceKey{}).(string); ok {
		return v
	}
	return ""
}

func kindName(k Kind) string {
	switch k {
	case KindStop:
		return "stop"
	default:
		return "fail"
	}
}
