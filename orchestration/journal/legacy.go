package journal

import (
	"fmt"

	saigetypes "github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/orchestration/event"
)

// legacyMessages reads a journal written with the legacy run types into the
// messages the message model holds for the same run.
//
// The mapping, type by type:
//
//	run.accepted, run.started, run.resumed,
//	run.parked, run.completed, run.failed,
//	run.stopped                            -> internal system message, status part
//	run.child.parked                       -> internal system message, status part naming the child run
//	run.usage, run.usage.child             -> internal system message, usage part
//	run.context.compacted                  -> internal system message, compaction part
//	run.context.loaded                     -> internal system message, repository_context part
//	run.action.taken                       -> internal system message, action part
//	run.delta.text, run.delta.thinking     -> text and thinking parts of an assistant message
//	run.delta.tool.call                    -> a tool_call part; its executing phase sets the arguments
//	run.delta.tool.done                    -> a tool_result part of a system message
//	run.delta.citation, run.delta.tool.marker -> nothing: in the message model they are deltas only
//	run.feedback, control.*                -> nothing: not part of the run's messages
//
// A delta of a nested agent (one with a Parent) is not one of the run's own
// messages and is skipped, as the native runtime skips it.
//
// What the legacy types never carried is absent: the arguments of a call that
// never executed, the parts of a tool result beyond its text, and the
// assistant parts the legacy types had no event for (citations the model
// made, server tool calls, media).
func legacyMessages(journal []event.Envelope) ([]saigetypes.Message, error) {
	var a Assembler
	for _, e := range journal {
		if err := legacyStep(&a, e.Data); err != nil {
			return nil, fmt.Errorf("journal: %s seq %d: %w", e.Run, e.Seq, err)
		}
	}
	a.Flush()
	out := a.Take()
	for i, m := range out {
		n, err := normalize(m)
		if err != nil {
			return nil, err
		}
		out[i] = n
	}
	return out, nil
}

// legacyStep feeds one legacy event to a.
func legacyStep(a *Assembler, b event.Body) error {
	switch v := b.(type) {
	case event.Text:
		if len(v.Parent) == 0 {
			a.Text(v.Text)
		}
		return nil
	case event.Thinking:
		if len(v.Parent) == 0 {
			a.Thinking(v.Text)
		}
		return nil
	case event.ToolCall:
		if len(v.Parent) > 0 {
			return nil
		}
		if v.Phase == event.PhaseExecuting {
			a.Args(v.ID, v.Arguments)
			a.Executing()
			return nil
		}
		a.Call(v.ID, v.Name)
		return nil
	case event.ToolDone:
		if len(v.Parent) == 0 {
			a.Result(v.ID, v.Result, v.Error)
		}
		return nil
	}
	m, ok, err := Record(b)
	if err != nil || !ok {
		return err
	}
	if async(b) {
		a.Async(m)
	} else {
		a.Record(m)
	}
	return nil
}
