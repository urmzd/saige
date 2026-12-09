package eval

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestToolReplayConsumesMatchingOutcomesInOrder(t *testing.T) {
	replay, err := NewToolReplay([]RecordedToolResult{
		{Name: "read", Arguments: json.RawMessage(`{"q":"file","id":9007199254740993}`), Result: "first"},
		{Name: "read", Arguments: json.RawMessage(`{"id":9007199254740993,"q":"file"}`), Result: "partial", Error: "timed out"},
	})
	if err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"id": json.Number("9007199254740993"), "q": "file"}
	if got, err := replay.Execute("read", args); err != nil || got != "first" {
		t.Fatalf("first outcome = %q, %v", got, err)
	}
	if got, err := replay.Execute("read", args); err == nil || err.Error() != "recorded tool failure: timed out" || got != "partial" {
		t.Fatalf("recorded failure = %q, %v", got, err)
	}
	if err := replay.Err(); err != nil {
		t.Fatalf("recorded failure classified as a replay miss: %v", err)
	}
	if _, err := replay.Execute("read", args); !errors.Is(err, ErrToolReplayMiss) {
		t.Fatalf("exhausted recording: %v", err)
	}
}

func TestToolReplayRejectsNewArgumentsWithoutConsumingTheRecording(t *testing.T) {
	replay, err := NewToolReplay([]RecordedToolResult{
		{Name: "read", Arguments: json.RawMessage(`{"id":9007199254740993}`), Result: "recorded"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result, err := replay.Execute("read", map[string]any{"id": json.Number("9007199254740992")}); result != "" || !errors.Is(err, ErrToolReplayMiss) {
		t.Fatalf("unrecorded call = %q, %v", result, err)
	}
	if result, err := replay.Execute("read", map[string]any{"id": json.Number("9007199254740993")}); result != "recorded" || err != nil {
		t.Fatalf("recorded call = %q, %v", result, err)
	}
	if err := replay.Err(); !errors.Is(err, ErrToolReplayMiss) {
		t.Fatalf("replay lost its first miss: %v", err)
	}
}

func TestNewToolReplayRejectsMalformedRecordings(t *testing.T) {
	for _, test := range []RecordedToolResult{
		{Arguments: json.RawMessage(`{}`)},
		{Name: "read", Arguments: json.RawMessage(`null`)},
		{Name: "read", Arguments: json.RawMessage(`[]`)},
		{Name: "read", Arguments: json.RawMessage(`{} {}`)},
	} {
		if _, err := NewToolReplay([]RecordedToolResult{test}); err == nil {
			t.Errorf("accepted %q with arguments %s", test.Name, test.Arguments)
		}
	}
}
