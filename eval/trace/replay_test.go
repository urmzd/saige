package evaltrace

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/urmzd/humagen-sdk/agent/agenttest"
	"github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/orchestration/event"
	"github.com/urmzd/humagen-sdk/orchestration/journal"
	"github.com/urmzd/humagen-sdk/orchestration/turn"
	"github.com/urmzd/humagen-sdk/orchestration/turn/native"
)

func TestCaptureBothJournalsAndRejectIncompleteCalls(t *testing.T) {
	raw := json.RawMessage(`{"id":9007199254740993}`)
	done := event.ToolDone{ID: "a", Name: "read", Arguments: raw, Result: "original"}
	modern := func(id string) event.MessageDelta {
		d, err := journal.EncodeDelta(types.ToolExecEndDelta{ToolCallID: id, Name: "read", Arguments: &types.ToolExecArguments{JSON: raw}, Result: "modern"})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	events := []event.Envelope{{ID: "3", Seq: 3, Data: modern("b")}, {ID: "1", Seq: 1, Data: done}, {ID: "2", Seq: 2, Data: modern("a")}}
	c, err := Capture("run", "id", "prompt", nil, nil, append(events, events[0]))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Trace.Tools) != 2 || c.Trace.Tools[0].Result != "original" || c.Trace.Tools[1].Result != "modern" {
		t.Fatal(c.Trace.Tools)
	}
	done.ArgumentsBytes = 512
	if _, err := Capture("run", "id", "prompt", nil, nil, []event.Envelope{{Data: done}}); err == nil {
		t.Fatal("accepted missing arguments")
	}
}

func TestHistoryAndForkContinueWithEditedEvidence(t *testing.T) {
	raw := json.RawMessage(`{}`)
	c := Case{ID: "c", Input: "request", Trace: &Trace{Run: "r", Tools: []ToolResult{
		{Name: "write", Arguments: raw, Result: "first", Effects: []Effect{{Key: "ticket", After: json.RawMessage(`1`)}}},
		{Name: "read", Arguments: raw, Result: "second", Effects: []Effect{{Key: "ticket", Before: json.RawMessage(`1`), After: json.RawMessage(`2`)}}},
		{Name: "read", Arguments: raw, Result: "third"},
	}}}
	branch, err := c.Fork(2, "edited", "")
	if err != nil {
		t.Fatal(err)
	}
	state, err := branch.Trace.History(2)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Calls) != 2 || string(state.State["ticket"]) != "1" || len(state.Definitions) != 2 || c.Trace.Tools[1].Synthetic {
		t.Fatal(state)
	}
	provider := &agenttest.ScriptedProvider{Responses: [][]types.Delta{agenttest.ToolCallResponse("next", "read", map[string]any{}), agenttest.TextResponse("finished")}}
	engine, err := branch.Trace.Runtime(native.WithProvider("script", func(native.Spec) (types.Provider, error) { return provider, nil }))
	if err != nil {
		t.Fatal(err)
	}
	spec := turn.Spec{Name: "agent", Model: "script", Provider: "script", Tools: branch.Trace.Names()}
	trigger := event.Envelope{Type: event.TypeMessagePosted, Data: event.MessagePosted{Request: event.Request{Text: c.Input}}}
	out, err := engine.Turn(t.Context(), turn.Pinned{Name: "agent", Version: "1", Spec: spec}, turn.Input{Trigger: trigger}, func(context.Context, event.Body) error { return nil })
	if err != nil || out.Text != "finished" {
		t.Fatalf("%+v %v", out, err)
	}
	var results []string
	for _, m := range provider.Requests()[1].Messages {
		for _, p := range types.Each[types.ToolResultPart](m) {
			results = append(results, p.Text())
		}
	}
	if len(results) != 3 || results[0] != "first" || results[1] != "edited" || results[2] != "third" {
		t.Fatal(results)
	}
	c.Trace.Tools[1].Effects[0].Before = json.RawMessage(`null`)
	if _, err := c.Trace.History(2); err == nil {
		t.Fatal("accepted inconsistent state evidence")
	}
}
