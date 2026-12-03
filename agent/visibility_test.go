package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/urmzd/saige/agent/agenttest"
	"github.com/urmzd/saige/agent/types"
	"github.com/urmzd/saige/internal/must"
)

// internalHistory is a conversation with the system's own record of a run
// mixed in: lifecycle status, a model call's usage, tool output streamed to
// people, and internal notes of every role. Each carries a marker that must
// never reach a provider.
func internalHistory() []types.Message {
	return []types.Message{
		types.UserMsg(types.Text("first question")),
		types.InternalMsg(types.StatusPart{Phase: types.RunStarted, Attempt: 1, Reason: "SECRET-status"}),
		types.InternalMsg(types.UsagePart{AccountingID: "SECRET-usage", PromptTokens: 9, FirstTokenMS: 5, DurationMS: 50}),
		types.SystemMessage{Parts: []types.SystemPart{types.Text("SECRET-tool-exec output streamed to people")},
			Visibility: types.VisibilityInternal},
		types.AssistantMessage{Parts: []types.AssistantPart{types.Text("SECRET-assistant note")},
			Visibility: types.VisibilityInternal},
		types.UserMessage{Parts: []types.UserPart{types.Text("SECRET-user aside")}, Visibility: types.VisibilityInternal},
		types.AssistantMsg(types.Text("first answer")),
		types.UserMsg(types.Text("second question")),
	}
}

// The provider path sends only external messages: an internal status, usage
// or tool execution record never reaches the model, on the first call or on
// the call after a tool ran.
func TestInternalMessagesNeverReachTheProvider(t *testing.T) {
	script := &agenttest.ScriptedProvider{Responses: [][]types.Delta{
		agenttest.ToolCallResponse("c1", "lookup", map[string]any{"q": "x"}),
		agenttest.TextResponse("done"),
	}}
	tool := &agenttest.MockTool{Def: types.ToolDef{Name: "lookup", Description: "look up"}, Result: "found"}
	a := must.Get(New(Config{Provider: script, SystemPrompt: "sys", MaxIter: 3, Tools: types.NewToolRegistry(tool)}))
	stream := a.Invoke(context.Background(), internalHistory())
	agenttest.AssertNoErrors(t, agenttest.CollectDeltas(stream.Deltas()))
	if err := stream.Wait(); err != nil {
		t.Fatal(err)
	}
	calls := script.Requests()
	if len(calls) != 2 {
		t.Fatalf("provider calls = %d, want 2", len(calls))
	}
	for i, call := range calls {
		var said []string
		for _, m := range call.Messages {
			if types.IsInternal(m) {
				t.Errorf("call %d: internal %s message reached the provider: %#v", i, m.Role(), m)
			}
			for _, p := range types.PartsOf(m) {
				if types.IsMetadata(p) {
					t.Errorf("call %d: metadata part %s reached the provider", i, p.Kind())
				}
			}
			said = append(said, types.TextOf(m))
		}
		all := strings.Join(said, "\n")
		if strings.Contains(all, "SECRET") {
			t.Errorf("call %d: the provider was sent an internal record:\n%s", i, all)
		}
		for _, want := range []string{"first question", "first answer", "second question"} {
			if !strings.Contains(all, want) {
				t.Errorf("call %d: the conversation lost %q:\n%s", i, want, all)
			}
		}
	}
}

// Each model call's usage reports how long the call took to stream its first
// output and how long it took in all.
func TestUsageReportsTimeToFirstToken(t *testing.T) {
	script := &agenttest.ScriptedProvider{Responses: [][]types.Delta{agenttest.TextResponse("hi")}}
	a := must.Get(New(Config{Provider: script, SystemPrompt: "sys", MaxIter: 1}))
	stream := a.Invoke(context.Background(), []types.Message{types.UserMsg(types.Text("hello"))})
	var usage []types.UsageDelta
	for d := range stream.Deltas() {
		if u, ok := d.(types.UsageDelta); ok {
			usage = append(usage, u)
		}
	}
	if err := stream.Wait(); err != nil {
		t.Fatal(err)
	}
	if len(usage) != 1 {
		t.Fatalf("usage deltas = %d, want 1", len(usage))
	}
	if u := usage[0]; u.FirstToken <= 0 || u.Latency < u.FirstToken {
		t.Fatalf("first token %v, latency %v: want 0 < first token <= latency", u.FirstToken, u.Latency)
	}
}
