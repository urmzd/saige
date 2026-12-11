package event

import (
	"encoding/json"
	"strings"
)

// Message model types. A run publishes its conversation and its own record as
// humagen messages and deltas: run.message.v1 for each message, and
// run.message.delta.v1 for each delta streamed while it is made. Both are
// opt-in (a subscription names "run.message" to receive them) and sensitive,
// so no subscriber to "run" and no egress adapter receives them by accident.
//
// This package does not import humagen: the bodies hold humagen's own JSON forms
// (its part codec and its delta wire codec). Package orchestration/journal reads them
// as humagen messages and deltas, and reads a journal written with the older
// run types into the same messages.
const (
	TypeMessage      = "run.message.v1"
	TypeMessageDelta = "run.message.delta.v1"
)

// MaxToolOutput bounds the text a run publishes in the message model for one
// piece of tool output: one delta's text, or one tool result. Longer text is
// cut at a character boundary and marked (journal.Clip), never sent whole.
const MaxToolOutput = 8 << 10

// Message visibilities, as humagen names them.
const (
	VisibilityExternal = "external"
	VisibilityInternal = "internal"
)

// TextProvenance describes which event models published a live text fragment.
// The zero value indicates unknown provenance, including in older journals.
type TextProvenance string

const (
	// TextTwin means the run also published the fragment as run.delta.text.v1.
	TextTwin TextProvenance = "twin"
	// TextSole means the run published the fragment only in the message model.
	TextSole TextProvenance = "sole"
)

// Message is the body of run.message.v1: one humagen message of the run, as
// humagen's types.WireMessage writes it. An internal message is the run's own
// record (its status, what a model call cost): it is shown to people and
// never sent to a model.
type Message struct {
	Role string `json:"role"`
	// Visibility is VisibilityInternal for the run's own record, and empty
	// for a message that is part of the conversation.
	Visibility string `json:"visibility,omitempty"`
	// Parts are the message's parts in humagen's part codec, each an object
	// whose "type" names its kind.
	Parts []json.RawMessage `json:"parts"`
	// Parent is the path of tool call ids, from the run's own agent down, of
	// the nested agent whose message this is. Empty is the run's own agent.
	Parent []string `json:"parent,omitempty"`
}

// MessageDelta is the body of run.message.delta.v1: one humagen delta, as
// humagen's delta wire codec writes it. A delta from an agent the run's agent
// runs as a tool arrives unwrapped, with Parent naming the tool calls it came
// through, as on the older delta bodies. Tool execution deltas (tool output
// streamed to people) are published here and never sent to a model.
type MessageDelta struct {
	// V is the wire version and Kind the wire kind, such as "part.delta" or
	// "tool.exec.end".
	V    int             `json:"v"`
	Kind string          `json:"kind"`
	Data json.RawMessage `json:"data,omitempty"`
	// Parent is the path of tool call ids, from the run's own agent down, of
	// the nested agent that produced the delta. Empty is the run's own agent.
	Parent []string `json:"parent,omitempty"`
	// TextProvenance is set on live text when the publisher knows whether it
	// also published a legacy event for the fragment.
	TextProvenance TextProvenance `json:"text_provenance,omitempty"`
	// LegacyTextSeq identifies the twin in the same run when the durable
	// publisher assigned its sequence. It is zero when no sequence is known.
	LegacyTextSeq uint64 `json:"legacy_text_seq,omitempty"`
}

// Internal reports whether the message is the run's own record.
func (m Message) Internal() bool { return m.Visibility == VisibilityInternal }

// Status returns the lifecycle phase an internal status message reports, such
// as "completed", and false for any other message. It reads the phase alone:
// orchestration/journal reads the whole status.
func (m Message) Status() (string, bool) {
	if !m.Internal() {
		return "", false
	}
	for _, raw := range m.Parts {
		var p struct {
			Type  string `json:"type"`
			Phase string `json:"phase"`
			Run   string `json:"run"`
		}
		if json.Unmarshal(raw, &p) == nil && p.Type == "status" && p.Run == "" {
			return p.Phase, true
		}
	}
	return "", false
}

// Type implements Body.
func (Message) Type() string { return TypeMessage }

// Type implements Body.
func (MessageDelta) Type() string { return TypeMessageDelta }

func (Message) isBody()      {}
func (MessageDelta) isBody() {}

// renderMessage is the text a model may read of a message: the text of its
// parts, joined. An internal message renders nothing: it is never sent to a
// model.
func renderMessage(m Message) string {
	if m.Internal() {
		return ""
	}
	var texts []string
	for _, raw := range m.Parts {
		var p struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(raw, &p) == nil && p.Type == "text" && p.Text != "" {
			texts = append(texts, p.Text)
		}
	}
	return strings.Join(texts, "\n")
}

// renderDelta is the text fragment a part delta of the run's own agent
// carries. Every other delta renders nothing: tool output is streamed to
// people, never to a model.
func renderDelta(d MessageDelta) string {
	if d.Kind != "part.delta" || len(d.Parent) > 0 {
		return ""
	}
	var p struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(d.Data, &p) != nil {
		return ""
	}
	return p.Text
}

func init() {
	for _, e := range []Entry{
		{Type: TypeMessage, OptIn: true, Sensitive: true, New: func() Body { return new(Message) },
			Render: render(func(_ Envelope, b Message) string { return renderMessage(b) })},
		{Type: TypeMessageDelta, OptIn: true, Sensitive: true, New: func() Body { return new(MessageDelta) },
			Render: render(func(_ Envelope, b MessageDelta) string { return renderDelta(b) })},
	} {
		Register(e)
	}
}
