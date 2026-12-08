package egress

import (
	"encoding/json"
	"testing"

	"github.com/urmzd/humagen-sdk/orchestration/event"
)

// A lane ends at the event that ends its run's attempt, in either model: the
// legacy terminal events, or the status message that reports one.
func TestTerminalInEitherModel(t *testing.T) {
	status := func(phase, run string) event.Envelope {
		part, _ := json.Marshal(map[string]string{"type": "status", "phase": phase, "run": run})
		return event.Envelope{Type: event.TypeMessage, Data: event.Message{Role: "system",
			Visibility: event.VisibilityInternal, Parts: []json.RawMessage{part}}}
	}
	for _, tc := range []struct {
		name string
		e    event.Envelope
		want bool
	}{
		{"completed", event.Envelope{Type: event.TypeCompleted, Data: event.Completed{}}, true},
		{"text", event.Envelope{Type: event.TypeText, Data: event.Text{Text: "hi"}}, false},
		{"completed status", status("completed", ""), true},
		{"failed status", status("failed", ""), true},
		{"stopped status", status("stopped", ""), true},
		{"parked status", status("parked", ""), false},
		{"a child's status", status("completed", "r2"), false},
		{"conversation", event.Envelope{Type: event.TypeMessage, Data: event.Message{Role: "assistant",
			Parts: []json.RawMessage{json.RawMessage(`{"type":"text","text":"completed"}`)}}}, false},
	} {
		if got := terminal(tc.e); got != tc.want {
			t.Errorf("%s: terminal = %v, want %v", tc.name, got, tc.want)
		}
	}
}
