package types

import (
	"encoding/json"
	"fmt"
)

// WireMessage is a message in a form that survives JSON: its role, its
// visibility, and its parts in the part codec (MarshalPart). Media a part
// holds inline is written as MarshalPart writes it.
//
//	{"role":"system","visibility":"internal","parts":[{"type":"status","phase":"started"}]}
type WireMessage struct {
	Role       Role              `json:"role"`
	Visibility Visibility        `json:"visibility,omitempty"`
	Parts      []json.RawMessage `json:"parts"`
}

// ToWire encodes m. An external message is written with no visibility.
func ToWire(m Message) (WireMessage, error) {
	if m == nil {
		return WireMessage{}, fmt.Errorf("%w: nil message", ErrInvalidRequest)
	}
	w := WireMessage{Role: m.Role(), Parts: []json.RawMessage{}}
	if IsInternal(m) {
		w.Visibility = VisibilityInternal
	}
	for _, p := range PartsOf(m) {
		raw, err := MarshalPart(p)
		if err != nil {
			return WireMessage{}, fmt.Errorf("encode %s message: %w", m.Role(), err)
		}
		w.Parts = append(w.Parts, raw)
	}
	return w, nil
}

// Message decodes w, checking that each part is allowed in its role.
func (w WireMessage) Message() (Message, error) {
	vis := w.Visibility
	switch vis {
	case "", VisibilityExternal:
		vis = ""
	case VisibilityInternal:
	default:
		return nil, fmt.Errorf("%w: visibility %q", ErrInvalidRequest, w.Visibility)
	}
	switch w.Role {
	case RoleSystem:
		parts, err := rolePartsOf[SystemPart](w.Role, w.Parts)
		return SystemMessage{Parts: parts, Visibility: vis}, err
	case RoleUser:
		parts, err := rolePartsOf[UserPart](w.Role, w.Parts)
		return UserMessage{Parts: parts, Visibility: vis}, err
	case RoleAssistant:
		parts, err := rolePartsOf[AssistantPart](w.Role, w.Parts)
		return AssistantMessage{Parts: parts, Visibility: vis}, err
	default:
		return nil, fmt.Errorf("%w: role %q", ErrInvalidRequest, w.Role)
	}
}

func rolePartsOf[T Part](role Role, raw []json.RawMessage) ([]T, error) {
	out := make([]T, 0, len(raw))
	for _, r := range raw {
		p, err := UnmarshalRolePart[T](r)
		if err != nil {
			return nil, fmt.Errorf("decode %s message: %w", role, err)
		}
		out = append(out, p)
	}
	return out, nil
}
