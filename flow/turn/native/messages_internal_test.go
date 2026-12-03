package native

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	saigetypes "github.com/urmzd/saige/agent/types"
)

// scrubToken is a deployment's ToolArguments: it hides a token argument.
func scrubToken(_ string, args json.RawMessage) json.RawMessage {
	var m map[string]any
	if json.Unmarshal(args, &m) != nil {
		return nil
	}
	if _, ok := m["token"]; ok {
		m["token"] = "[redacted]"
	}
	out, _ := json.Marshal(m)
	return out
}

// A delta is published as people may see it: arguments redacted as the
// legacy events redact them, never in fragments, no signature, no media
// bytes, and nothing of the run's lifecycle or accounting, which the host
// publishes as records. Nested deltas are scrubbed the same way.
func TestPublishedDeltasAreScrubbed(t *testing.T) {
	tr := newTranslator(scrubToken)
	login := saigetypes.ToolCallPart{ID: "c1", Name: "login", Arguments: map[string]any{"token": "s3cret", "user": "ana"}}
	scrubbed := saigetypes.ToolCallPart{ID: "c1", Name: "login", Arguments: map[string]any{"token": "[redacted]", "user": "ana"}}
	for _, tc := range []struct {
		name string
		in   saigetypes.Delta
		want saigetypes.Delta // nil: not published
	}{
		{"argument fragment", saigetypes.PartDelta{Index: 1, Args: `{"token":"s3`}, nil},
		{"text", saigetypes.PartDelta{Index: 0, Text: "hi"}, saigetypes.PartDelta{Index: 0, Text: "hi"}},
		{"signature", saigetypes.PartDelta{Index: 0, Signature: "sig"}, nil},
		{"audio bytes", saigetypes.PartDelta{Index: 0, Data: []byte{1, 2}}, nil},
		{"complete call", saigetypes.PartEnd{Index: 1, Part: login}, saigetypes.PartEnd{Index: 1, Part: scrubbed}},
		{"reasoning", saigetypes.PartEnd{Index: 0, Part: saigetypes.ThinkingPart{Text: "t", Signature: "sig"}},
			saigetypes.PartEnd{Index: 0, Part: saigetypes.ThinkingPart{Text: "t"}}},
		{"nested call", saigetypes.ToolExecDelta{ToolCallID: "a1", Inner: saigetypes.PartEnd{Index: 1, Part: login}},
			saigetypes.ToolExecDelta{ToolCallID: "a1", Inner: saigetypes.PartEnd{Index: 1, Part: scrubbed}}},
		{"nested tool output", saigetypes.ToolExecDelta{ToolCallID: "a1", Inner: saigetypes.PartDelta{Text: "compiling"}},
			saigetypes.ToolExecDelta{ToolCallID: "a1", Inner: saigetypes.PartDelta{Text: "compiling"}}},
		{"marker", saigetypes.MarkerDelta{ToolCallID: "c1", ToolName: "login", Arguments: map[string]any{"token": "s3cret"},
			Interrupt: &saigetypes.Interrupt{ID: "i1", Payload: json.RawMessage(`{"token":"s3cret"}`)}},
			saigetypes.MarkerDelta{ToolCallID: "c1", ToolName: "login", Interrupt: &saigetypes.Interrupt{ID: "i1"}}},
		{"tool end", saigetypes.ToolExecEndDelta{ToolCallID: "c1", Result: "ok",
			Parts: []saigetypes.ToolOutputPart{saigetypes.Image(saigetypes.Bytes(saigetypes.MediaPNG, []byte{1}))}},
			saigetypes.ToolExecEndDelta{ToolCallID: "c1", Result: "ok"}},
		{"usage", saigetypes.UsageDelta{PromptTokens: 3}, nil},
		{"error", saigetypes.ErrorDelta{Error: errors.New("boom")}, nil},
		{"route", saigetypes.RouteDelta{Model: "m"}, nil},
		{"done", saigetypes.DoneDelta{}, nil},
		{"stopped", saigetypes.StoppedDelta{Reason: "r"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := tr.sanitize(tc.in)
			if tc.want == nil {
				if ok {
					t.Fatalf("published %#v", got)
				}
				return
			}
			if !ok || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("sanitize = %#v, %v; want %#v", got, ok, tc.want)
			}
		})
	}
	if login.Arguments["token"] != "s3cret" {
		t.Fatal("sanitizing changed the call the tool runs with")
	}
}
