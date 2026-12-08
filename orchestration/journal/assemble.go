package journal

import (
	"encoding/json"

	saigetypes "github.com/urmzd/humagen-sdk/agent/types"
)

// Assembler folds the steps of one agent's turn into messages: assistant
// messages, the system messages that hold the results of the tools the SDK
// ran, and the run's records between them.
//
// It is the one folding both readings of a run use. The native runtime feeds
// it saige's deltas as they stream and publishes what it returns; the legacy
// reader feeds it the older run events of a stored journal. Each step below
// names what triggers it on either side, and the order of the messages follows
// from the steps alone:
//
//   - Text, Thinking and Refusal append to the open assistant message, after
//     closing any open tool results.
//   - Call adds a tool call to the open assistant message, after closing any
//     open tool results.
//   - Args sets the arguments of a call that has not been taken yet.
//   - Executing closes the open assistant message: its calls are running.
//   - Result closes the open assistant message and adds a tool result to the
//     open results message.
//   - Record closes both and adds a record of the run (a status, a model
//     call's usage, a compaction). Async adds one without closing anything:
//     a record raised while tools run, such as an action a tool took.
//   - Flush closes both, at the end of a turn.
//
// An Assembler is not safe for concurrent use.
type Assembler struct {
	asst    *saigetypes.AssistantMessage
	results []saigetypes.SystemPart
	out     []saigetypes.Message
	taken   int
}

// Text appends a fragment of the answer.
func (a *Assembler) Text(s string) {
	if s == "" {
		return
	}
	m := a.assistant()
	if n := len(m.Parts); n > 0 {
		if t, ok := m.Parts[n-1].(saigetypes.TextPart); ok {
			t.Text += s
			m.Parts[n-1] = t
			return
		}
	}
	m.Parts = append(m.Parts, saigetypes.TextPart{Text: s})
}

// Thinking appends a fragment of reasoning. Its signature is never kept: a
// journal is for people, not for sending the reasoning back to a provider.
func (a *Assembler) Thinking(s string) {
	if s == "" {
		return
	}
	m := a.assistant()
	if n := len(m.Parts); n > 0 {
		if t, ok := m.Parts[n-1].(saigetypes.ThinkingPart); ok {
			t.Text += s
			m.Parts[n-1] = t
			return
		}
	}
	m.Parts = append(m.Parts, saigetypes.ThinkingPart{Text: s})
}

// Refusal appends a fragment of a refusal.
func (a *Assembler) Refusal(s string) {
	if s == "" {
		return
	}
	m := a.assistant()
	if n := len(m.Parts); n > 0 {
		if t, ok := m.Parts[n-1].(saigetypes.RefusalPart); ok {
			t.Text += s
			m.Parts[n-1] = t
			return
		}
	}
	m.Parts = append(m.Parts, saigetypes.RefusalPart{Text: s})
}

// Call adds a tool call the model is making. A call already in the open
// assistant message, by id, is not added twice.
func (a *Assembler) Call(id, name string) {
	m := a.assistant()
	if id != "" && a.find(m, id) >= 0 {
		return
	}
	m.Parts = append(m.Parts, saigetypes.ToolCallPart{ID: id, Name: name})
}

// Args sets a call's arguments, given as the JSON object an event carries:
// already redacted, and nil when they were left out. A call that is no longer
// held (taken, or never seen) is left as it is.
func (a *Assembler) Args(id string, args json.RawMessage) {
	if id == "" || len(args) == 0 {
		return
	}
	var parsed map[string]any
	if json.Unmarshal(args, &parsed) != nil {
		return
	}
	set := func(m *saigetypes.AssistantMessage) bool {
		i := a.find(m, id)
		if i < 0 {
			return false
		}
		c := m.Parts[i].(saigetypes.ToolCallPart)
		c.Arguments = parsed
		m.Parts[i] = c
		return true
	}
	if a.asst != nil && set(a.asst) {
		return
	}
	// A call whose message closed when an earlier call of it started
	// executing, as a parallel batch does.
	for i := len(a.out) - 1; i >= a.taken; i-- {
		if m, ok := a.out[i].(saigetypes.AssistantMessage); ok {
			if set(&m) {
				a.out[i] = m
			}
			return
		}
	}
}

// Executing closes the open assistant message.
func (a *Assembler) Executing() { a.closeAssistant() }

// Result adds the result of a tool the SDK ran: its text projection, or its
// error, bounded by Clip.
func (a *Assembler) Result(callID, result, errText string) {
	a.closeAssistant()
	p := saigetypes.ToolResultPart{CallID: callID, Parts: []saigetypes.ToolOutputPart{saigetypes.TextPart{Text: Clip(result)}}}
	if errText != "" {
		p.Parts = []saigetypes.ToolOutputPart{saigetypes.TextPart{Text: Clip(errText)}}
		p.IsError = true
	}
	a.results = append(a.results, p)
}

// Record closes the open messages and adds m, a record of the run.
func (a *Assembler) Record(m saigetypes.Message) {
	a.Flush()
	a.out = append(a.out, m)
}

// Async adds m, a record raised while tools run, without closing anything.
func (a *Assembler) Async(m saigetypes.Message) { a.out = append(a.out, m) }

// Flush closes the open assistant message and the open tool results.
func (a *Assembler) Flush() {
	a.closeAssistant()
	a.closeResults()
}

// Take returns the messages closed since the last Take. A message taken is
// final: Args no longer changes it.
func (a *Assembler) Take() []saigetypes.Message {
	out := a.out[a.taken:]
	a.taken = len(a.out)
	return out
}

func (a *Assembler) assistant() *saigetypes.AssistantMessage {
	a.closeResults()
	if a.asst == nil {
		a.asst = &saigetypes.AssistantMessage{}
	}
	return a.asst
}

func (a *Assembler) find(m *saigetypes.AssistantMessage, id string) int {
	for i, p := range m.Parts {
		if c, ok := p.(saigetypes.ToolCallPart); ok && c.ID == id {
			return i
		}
	}
	return -1
}

func (a *Assembler) closeAssistant() {
	if a.asst == nil {
		return
	}
	if len(a.asst.Parts) > 0 {
		a.out = append(a.out, *a.asst)
	}
	a.asst = nil
}

func (a *Assembler) closeResults() {
	if len(a.results) == 0 {
		return
	}
	a.out = append(a.out, saigetypes.SystemMessage{Parts: a.results})
	a.results = nil
}
