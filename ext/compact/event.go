package compact

import (
	ga "github.com/czasg/go-agent"
)

const EvCompact ga.EventType = "compact"

type Event struct {
	Digest  string
	Dropped int
	Archive string
	Kept    int
}

// cutIndex 按用户轮次划保留段起点：一次用户输入算一轮。直接复用 ga.Rounds，
// 轮次起点总落在 user 消息上，user 前面那轮的 tool_calls 必定已拿齐结果。
func cutIndex(msgs []*ga.Message, keep int) int {
	rounds := ga.Rounds(msgs)
	if keep <= 0 || len(rounds) <= keep {
		return -1
	}
	return rounds[len(rounds)-keep].Start
}
