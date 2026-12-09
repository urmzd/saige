package eval

import agenttypes "github.com/urmzd/humagen-sdk/agent/types"

func init() {
	agenttypes.RegisterWireSentinel("agent.eval.tool_replay_miss", ErrToolReplayMiss)
}
