package types

import "slices"

// Visibility says who a message is for.
//
// An external message is part of the conversation: it is sent to the model.
// An internal message is the system's own record of a run, such as its
// lifecycle status or what a model call cost. It is shown to people and kept
// in the run's journal, and it is never sent to a model.
//
// The zero value is external, so every message written before visibility
// existed keeps its meaning.
type Visibility string

// Message visibilities. They are part of the persisted contract: never rename
// one.
const (
	VisibilityExternal Visibility = "external"
	VisibilityInternal Visibility = "internal"
)

// VisibilityOf returns the visibility of m. A message that names none is
// external.
func VisibilityOf(m Message) Visibility {
	var v Visibility
	switch x := m.(type) {
	case SystemMessage:
		v = x.Visibility
	case *SystemMessage:
		v = x.Visibility
	case UserMessage:
		v = x.Visibility
	case *UserMessage:
		v = x.Visibility
	case AssistantMessage:
		v = x.Visibility
	case *AssistantMessage:
		v = x.Visibility
	}
	if v == VisibilityInternal {
		return VisibilityInternal
	}
	return VisibilityExternal
}

// IsInternal reports whether m is the system's own record, never sent to a
// model.
func IsInternal(m Message) bool { return VisibilityOf(m) == VisibilityInternal }

// InternalMsg returns an internal system message holding parts: a record of
// the run for people, never sent to a model.
func InternalMsg(parts ...SystemPart) SystemMessage {
	return SystemMessage{Parts: parts, Visibility: VisibilityInternal}
}

// WithVisibility returns m with its visibility set to v. It returns m as it
// is when m is not one of the three message types.
func WithVisibility(m Message, v Visibility) Message {
	if v == VisibilityExternal {
		v = ""
	}
	switch x := m.(type) {
	case SystemMessage:
		x.Visibility = v
		return x
	case UserMessage:
		x.Visibility = v
		return x
	case AssistantMessage:
		x.Visibility = v
		return x
	}
	return m
}

// ModelView returns m as a model may see it: its metadata parts dropped. It
// reports false when the model must not see m at all, because m is internal
// or holds nothing but metadata.
//
// It is the one rule for what reaches a provider. The agent loop applies it to
// every message before a model call (see ForModel).
func ModelView(m Message) (Message, bool) {
	if m == nil || IsInternal(m) {
		return nil, false
	}
	switch v := m.(type) {
	case SystemMessage:
		parts := external(v.Parts)
		return SystemMessage{Parts: parts}, len(parts) > 0
	case *SystemMessage:
		return ModelView(*v)
	case UserMessage:
		parts := external(v.Parts)
		return UserMessage{Parts: parts}, len(parts) > 0
	case *UserMessage:
		return ModelView(*v)
	case AssistantMessage:
		parts := external(v.Parts)
		return AssistantMessage{Parts: parts}, len(parts) > 0
	case *AssistantMessage:
		return ModelView(*v)
	}
	return nil, false
}

// ModelMessages is a conversation as a model may see it: no internal message
// and no metadata part. Only ForModel makes a non-empty one, and every
// provider request (Request, BatchRequest) carries its messages as one, so a
// path that would send a model an unfiltered message does not compile.
type ModelMessages struct {
	msgs []Message
}

// ForModel returns the messages of msgs a model may see, in order, each as
// ModelView returns it. Internal messages and messages that hold only
// metadata are left out.
func ForModel(msgs []Message) ModelMessages {
	out := make([]Message, 0, len(msgs))
	for _, m := range msgs {
		if v, ok := ModelView(m); ok {
			out = append(out, v)
		}
	}
	return ModelMessages{msgs: out}
}

// All returns a copy of the messages: changing it never changes what a
// provider is sent. A caller that changes the conversation builds a new one
// with ForModel.
func (m ModelMessages) All() []Message { return slices.Clone(m.msgs) }

// Len returns the number of messages.
func (m ModelMessages) Len() int { return len(m.msgs) }

// external returns the parts of ps that are not metadata, reusing ps when
// none is.
func external[P Part](ps []P) []P {
	n := 0
	for _, p := range ps {
		if !IsMetadata(p) {
			n++
		}
	}
	if n == len(ps) {
		return ps
	}
	out := make([]P, 0, n)
	for _, p := range ps {
		if !IsMetadata(p) {
			out = append(out, p)
		}
	}
	return out
}
