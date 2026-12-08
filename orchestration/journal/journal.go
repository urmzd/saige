// Package journal reads and writes a run's events as saige messages and
// deltas.
//
// A run publishes saige's message model as two event types (see
// orchestration/event): run.message.v1 holds one saige message, and
// run.message.delta.v1 one saige delta. This package converts between those
// bodies and saige's types, and replays a run's journal into the messages it
// holds (Messages).
//
// A journal written before the message model holds the older run types
// (run.started.v1, run.delta.text.v1, run.usage.v1 and the rest). Messages
// reads those through a legacy reader that maps each into the same messages
// the message model publishes for the same run: lifecycle events become
// internal status messages, usage becomes internal usage messages, and the
// text, thinking and tool events fold into assistant messages and tool
// results. The runtime publishes the message model's records with the same
// mapping (Record), and the agent's messages with the same folding
// (Assembler), so the two readings agree.
//
// The package imports saige's types and flow's events, nothing else.
package journal

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"

	saigetypes "github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/orchestration/event"
)

// EncodeMessage returns the run.message.v1 body for m, a message of the agent
// at parent: the tool call ids, from the run's own agent down, of the calls it
// runs under, nil for the run's own agent.
func EncodeMessage(m saigetypes.Message, parent []string) (event.Message, error) {
	w, err := saigetypes.ToWire(m)
	if err != nil {
		return event.Message{}, fmt.Errorf("journal: %w", err)
	}
	return event.Message{
		Role: string(w.Role), Visibility: string(w.Visibility), Parts: w.Parts,
		Parent: slices.Clone(parent),
	}, nil
}

// DecodeMessage reads a run.message.v1 body as a saige message.
func DecodeMessage(b event.Message) (saigetypes.Message, error) {
	m, err := saigetypes.WireMessage{
		Role: saigetypes.Role(b.Role), Visibility: saigetypes.Visibility(b.Visibility), Parts: b.Parts,
	}.Message()
	if err != nil {
		return nil, fmt.Errorf("journal: %w", err)
	}
	return m, nil
}

// EncodeDelta returns the run.message.delta.v1 body for d. A delta wrapped in
// ToolExecDelta, at any depth, is unwrapped: the body holds the innermost
// delta, and Parent the tool call ids it came through.
func EncodeDelta(d saigetypes.Delta) (event.MessageDelta, error) {
	path, inner := saigetypes.FlattenDelta(d)
	env, err := saigetypes.NewDeltaEnvelope(inner)
	if err != nil {
		return event.MessageDelta{}, fmt.Errorf("journal: %w", err)
	}
	return event.MessageDelta{V: env.V, Kind: env.Kind, Data: env.Data, Parent: path}, nil
}

// DecodeDelta reads a run.message.delta.v1 body as the saige delta it holds,
// and the tool call ids it came through. Nest wraps it back.
func DecodeDelta(b event.MessageDelta) (saigetypes.Delta, []string, error) {
	d, err := saigetypes.Envelope{V: b.V, Kind: b.Kind, Data: b.Data}.Delta()
	if err != nil {
		return nil, nil, fmt.Errorf("journal: %w", err)
	}
	return d, slices.Clone(b.Parent), nil
}

// Nest wraps d in one ToolExecDelta per tool call id of parent, outermost
// first, as saige's stream delivers a nested agent's delta.
func Nest(parent []string, d saigetypes.Delta) saigetypes.Delta {
	for i := len(parent) - 1; i >= 0; i-- {
		d = saigetypes.ToolExecDelta{ToolCallID: parent[i], Inner: d}
	}
	return d
}

// Legacy reports whether t is a run type the message model replaces: what
// a run publishes only while its deployment still publishes the legacy types
// (turn.Events). Feedback and the control types are not: every deployment
// publishes them.
func Legacy(t string) bool {
	switch t {
	case event.TypeAccepted, event.TypeStarted, event.TypeParked, event.TypeResumed, event.TypeCompleted, event.TypeFailed,
		event.TypeStopped, event.TypeChildParked,
		event.TypeText, event.TypeThinking, event.TypeToolCall, event.TypeToolDone, event.TypeCitation,
		event.TypeToolMarker,
		event.TypeAction, event.TypeUsageCall, event.TypeUsageChild, event.TypeCompacted, event.TypeContextLoaded:
		return true
	}
	return false
}

// Messages replays a run's journal into the messages it holds. The events
// are read in the order of their sequence, whatever order they were given in,
// and an event delivered more than once is read once: the run's own agent's messages and the
// run's internal records, in order. A nested agent's messages are left out.
//
// A journal that holds any run.message.v1 is read from those alone: a
// deployment that published both models (turn.EventsDual) wrote the same
// messages twice. Any other journal is read through the legacy reader. Every
// message is returned as the codec reads it back, so the two readings compare
// equal.
func Messages(journal []event.Envelope) ([]saigetypes.Message, error) {
	journal = ordered(journal)
	modern := slices.ContainsFunc(journal, func(e event.Envelope) bool { return e.Type == event.TypeMessage })
	if !modern {
		return legacyMessages(journal)
	}
	var out []saigetypes.Message
	for _, e := range journal {
		b, ok := e.Data.(event.Message)
		if !ok || len(b.Parent) > 0 {
			continue
		}
		m, err := DecodeMessage(b)
		if err != nil {
			return nil, fmt.Errorf("journal: %s seq %d: %w", e.Run, e.Seq, err)
		}
		out = append(out, m)
	}
	return out, nil
}

// normalize returns m as the codec reads it back, so that a message built in
// memory and one read from a body compare equal (numbers in arguments decode
// as json.Number, for one).
func normalize(m saigetypes.Message) (saigetypes.Message, error) {
	b, err := EncodeMessage(m, nil)
	if err != nil {
		return nil, err
	}
	return DecodeMessage(b)
}

// ordered returns the journal sorted by sequence, each event once. Delivery is
// at least once, so the same event (the same run and sequence, or for an
// event outside a run the same id) can appear twice; the first is kept.
func ordered(journal []event.Envelope) []event.Envelope {
	out := make([]event.Envelope, 0, len(journal))
	seen := make(map[string]bool, len(journal))
	for _, e := range journal {
		key := "id\x00" + e.Tenant + "\x00" + e.ID
		if e.Seq > 0 {
			key = "seq\x00" + e.Run + "\x00" + strconv.FormatUint(e.Seq, 10)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, e)
	}
	slices.SortStableFunc(out, func(a, b event.Envelope) int { return cmp.Compare(a.Seq, b.Seq) })
	return out
}
