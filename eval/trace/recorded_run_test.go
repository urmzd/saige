package evaltrace

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/urmzd/humagen-sdk/agent"
	"github.com/urmzd/humagen-sdk/agent/agenttest"
	"github.com/urmzd/humagen-sdk/agent/eval"
	"github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/orchestration/event"
	"github.com/urmzd/humagen-sdk/orchestration/journal"
	"github.com/urmzd/humagen-sdk/orchestration/turn"
	"github.com/urmzd/humagen-sdk/orchestration/turn/native"
	ragtypes "github.com/urmzd/humagen-sdk/rag/types"
)

// The tests in this file capture journals from real native turns, as a host
// records them, and replay the cases through the package's own runtimes.

var eventModes = []turn.Events{turn.EventsLegacy, turn.EventsDual, turn.EventsMessages}

func request(text string) event.Envelope {
	return event.Envelope{Type: event.TypeMessagePosted, Data: event.MessagePosted{Request: event.Request{Text: text}}}
}

func pinned(spec turn.Spec) turn.Pinned {
	spec.Name, spec.Provider, spec.Model = "agent", "script", "script"
	return turn.Pinned{Name: spec.Name, Version: "1", Spec: spec}
}

func scripted(p types.Provider) native.Option {
	return native.WithProvider("script", func(native.Spec) (types.Provider, error) { return p, nil })
}

// recordRun runs one native turn under mode and returns what a journal holds
// for it: the bodies the host publishes in that mode (as the runtime's
// publishBody keeps them), in sequenced envelopes read back from their JSON
// as a store returns them.
func recordRun(t *testing.T, mode turn.Events, model types.Provider, spec turn.Spec, tools []types.Tool, opts ...native.Option) []event.Envelope {
	t.Helper()
	engine := native.Runtime{Options: append([]native.Option{scripted(model), native.WithTools(native.StaticTools(tools...))}, opts...)}
	var bodies []event.Body
	_, err := engine.Turn(turn.WithEvents(t.Context(), mode), pinned(spec), turn.Input{Trigger: request("go")}, func(_ context.Context, b event.Body) error {
		if mode.Legacy() || !journal.Legacy(b.Type()) {
			bodies = append(bodies, b)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("%s run: %v", mode, err)
	}
	envelopes := make([]event.Envelope, len(bodies))
	for i, b := range bodies {
		envelopes[i] = event.Envelope{ID: strconv.Itoa(i + 1), Type: b.Type(), Run: "run", Seq: uint64(i + 1), Data: b}
	}
	raw, err := json.Marshal(envelopes)
	if err != nil {
		t.Fatal(err)
	}
	var stored []event.Envelope
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	return stored
}

// replayTurn runs one turn of a trace's runtime with model and returns its
// result and error.
func replayTurn(t *testing.T, tr Trace, model *agenttest.ScriptedProvider, spec turn.Spec, in turn.Input, opts ...native.Option) (turn.Result, error) {
	t.Helper()
	engine, err := tr.Runtime(append(opts, scripted(model))...)
	if err != nil {
		t.Fatal(err)
	}
	if in.Trigger.Data == nil {
		in.Trigger = request("go")
	}
	return engine.Turn(t.Context(), pinned(spec), in, func(context.Context, event.Body) error { return nil })
}

func toolResults(req agenttest.ScriptedCall) []string {
	var out []string
	for _, m := range req.Messages {
		for _, p := range types.Each[types.ToolResultPart](m) {
			out = append(out, p.Text())
		}
	}
	return out
}

func tool(name, result string) *agenttest.MockTool {
	return &agenttest.MockTool{Def: types.ToolDef{Name: name, Parameters: types.ParameterSchema{Type: types.SchemaObject}}, Result: result}
}

// A call the model made with no arguments is recorded as the empty object
// and replays, in every event mode.
func TestCaptureRecordsACallWithNoArgumentsAsTheEmptyObject(t *testing.T) {
	for _, mode := range eventModes {
		t.Run(mode.String(), func(t *testing.T) {
			model := &agenttest.ScriptedProvider{Responses: [][]types.Delta{
				agenttest.ToolCallResponse("c1", "now", map[string]any{}), agenttest.TextResponse("It is noon."),
			}}
			events := recordRun(t, mode, model, turn.Spec{Tools: []string{"now"}}, []types.Tool{tool("now", "noon")})
			c, err := Capture("run", "case", "go", nil, nil, events)
			if err != nil {
				t.Fatalf("capture: %v", err)
			}
			if len(c.Trace.Tools) != 1 || string(c.Trace.Tools[0].Arguments) != `{}` || c.Trace.Tools[0].Result != "noon" {
				t.Fatalf("captured %+v, want one call to now with {} and its result", c.Trace.Tools)
			}
			// A model may send no arguments at all for the same call.
			replay := &agenttest.ScriptedProvider{Responses: [][]types.Delta{
				agenttest.ToolCallResponse("r1", "now", nil), agenttest.TextResponse("noon it is"),
			}}
			out, err := c.Run(t.Context(), replay, "")
			if err != nil || out.Text != "noon it is" {
				t.Fatalf("replay: %q, %v", out.Text, err)
			}
			if got := toolResults(replay.Requests()[1]); len(got) != 1 || got[0] != "noon" {
				t.Fatalf("model received %q, want the recorded result", got)
			}
		})
	}
}

// Capture refuses a call whose arguments the journal does not hold: they were
// over the event bound, or a deployment's scrubber left them out. Neither
// looks like a call made with no arguments.
func TestCaptureRefusesACallWhoseArgumentsTheJournalLacks(t *testing.T) {
	for _, tc := range []struct {
		name string
		args map[string]any
		opts []native.Option
	}{
		{"over the event bound", map[string]any{"body": strings.Repeat("x", event.MaxToolArguments)}, nil},
		{"scrubbed away", map[string]any{"token": "secret"}, []native.Option{native.WithToolArguments(func(string, json.RawMessage) json.RawMessage { return nil })}},
	} {
		for _, mode := range eventModes {
			t.Run(tc.name+"/"+mode.String(), func(t *testing.T) {
				model := &agenttest.ScriptedProvider{Responses: [][]types.Delta{
					agenttest.ToolCallResponse("c1", "write", tc.args), agenttest.TextResponse("written"),
				}}
				events := recordRun(t, mode, model, turn.Spec{Tools: []string{"write"}}, []types.Tool{tool("write", "ok")}, tc.opts...)
				if _, err := Capture("run", "case", "go", nil, nil, events); !errors.Is(err, ErrInvalid) {
					t.Fatalf("capture err = %v, want ErrInvalid for arguments the journal lacks", err)
				}
			})
		}
	}
}

// delegate runs a nested agent as a tool, as a sub-agent tool does: the
// agent loop forwards the child's deltas under the delegating call.
type delegate struct{ child *agent.Agent }

func (delegate) Definition() types.ToolDef {
	return types.ToolDef{Name: "delegate", Parameters: types.ParameterSchema{Type: types.SchemaObject}}
}

func (delegate) Execute(context.Context, map[string]any) (string, error) {
	return "", errors.New("delegate streams its child")
}

func (d delegate) InvokeAgent(ctx context.Context, task string) *agent.EventStream {
	return d.child.Invoke(ctx, []types.Message{types.UserMsg(types.Text(task))})
}

// A nested agent's calls are part of its delegation's outcome, not calls the
// run's own agent made, so they are not captured.
func TestCaptureLeavesOutANestedAgentsCalls(t *testing.T) {
	for _, mode := range eventModes {
		t.Run(mode.String(), func(t *testing.T) {
			childModel := &agenttest.ScriptedProvider{Responses: [][]types.Delta{
				agenttest.ToolCallResponse("s1", "search", map[string]any{"q": "x"}), agenttest.TextResponse("found it"),
			}}
			child, err := agent.New(agent.Config{Name: "researcher", Provider: childModel, Tools: types.NewToolRegistry(tool("search", "a passage"))})
			if err != nil {
				t.Fatal(err)
			}
			model := &agenttest.ScriptedProvider{Responses: [][]types.Delta{
				agenttest.ToolCallResponse("d1", "delegate", map[string]any{"task": "find"}), agenttest.TextResponse("done"),
			}}
			events := recordRun(t, mode, model, turn.Spec{Tools: []string{"delegate"}}, []types.Tool{delegate{child: child}})
			nested := false
			for _, e := range events {
				if d, ok := e.Data.(event.ToolDone); ok && len(d.Parent) > 0 {
					nested = true
				}
				if d, ok := e.Data.(event.MessageDelta); ok && d.Kind == types.WireToolExecEnd && len(d.Parent) > 0 {
					nested = true
				}
			}
			if !nested {
				t.Fatal("the journal holds no nested call; the test does not exercise capture")
			}
			c, err := Capture("run", "case", "go", nil, nil, events)
			if err != nil {
				t.Fatal(err)
			}
			if names := c.Trace.Names(); len(c.Trace.Tools) != 1 || len(names) != 1 || names[0] != "delegate" {
				t.Fatalf("captured %v, want the delegation alone", names)
			}
		})
	}
}

// The message model cuts a tool result to event.MaxToolOutput. A cut result
// is not the outcome the model saw, so capture refuses it unless the legacy
// event for the same call holds the whole result.
func TestCaptureRefusesAResultTheJournalCut(t *testing.T) {
	long := strings.Repeat("a", 20000)
	for _, mode := range eventModes {
		t.Run(mode.String(), func(t *testing.T) {
			model := &agenttest.ScriptedProvider{Responses: [][]types.Delta{
				agenttest.ToolCallResponse("c1", "read", map[string]any{"id": 1}), agenttest.TextResponse("read"),
			}}
			events := recordRun(t, mode, model, turn.Spec{Tools: []string{"read"}}, []types.Tool{tool("read", long)})
			c, err := Capture("run", "case", "go", nil, nil, events)
			if mode == turn.EventsMessages {
				if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), `"c1"`) || !strings.Contains(err.Error(), "read") {
					t.Fatalf("capture err = %v, want ErrInvalid naming call c1 to read", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := c.Trace.Tools[0].Result; got != long {
				t.Fatalf("captured %d bytes, want the whole %d", len(got), len(long))
			}
		})
	}
}

func ticketRun(t *testing.T) Case {
	t.Helper()
	model := &agenttest.ScriptedProvider{Responses: [][]types.Delta{
		agenttest.ToolCallResponse("c1", "read", map[string]any{"id": 1}),
		agenttest.ToolCallResponse("c2", "close", map[string]any{"id": 1}),
		agenttest.ToolCallResponse("c3", "read", map[string]any{"id": 2}),
		agenttest.TextResponse("closed"),
	}}
	read := &agenttest.MockTool{Def: types.ToolDef{Name: "read"}, Result: "status: open"}
	events := recordRun(t, turn.EventsDual, model, turn.Spec{Tools: []string{"read", "close"}}, []types.Tool{read, tool("close", "closed ticket 1")})
	c, err := Capture("run", "case", "go", nil, nil, events)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Trace.Tools) != 3 {
		t.Fatalf("captured %d calls, want 3", len(c.Trace.Tools))
	}
	return c
}

// A fork keeps the calls through the edited one and discards the rest: a
// later recorded outcome has no evidence on the edited branch.
func TestForkDiscardsTheCallsAfterTheEdit(t *testing.T) {
	c := ticketRun(t)
	branch, err := c.Fork(1, "does not exist", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(branch.Trace.Tools) != 1 || len(branch.Trace.Fixtures) != 0 {
		t.Fatalf("fork keeps %d calls and %d fixtures, want 1 and none", len(branch.Trace.Tools), len(branch.Trace.Fixtures))
	}
	model := &agenttest.ScriptedProvider{Responses: [][]types.Delta{
		agenttest.ToolCallResponse("n1", "close", map[string]any{"id": 1}), agenttest.TextResponse("done"),
	}}
	// The agent keeps the tools it was defined with.
	tools := c.Trace.Names()
	_, err = replayTurn(t, *branch.Trace, model, turn.Spec{Tools: tools}, turn.Input{})
	if !errors.Is(err, eval.ErrToolReplayMiss) {
		t.Fatalf("replay err = %v, want a miss for a call after the edit", err)
	}
	if got := toolResults(model.Requests()[1]); len(got) != 2 || got[0] != "does not exist" || strings.Contains(got[1], "closed ticket 1") {
		t.Fatalf("model received %q; the later recorded close must not be served", got)
	}

	// A fork of a fork at an earlier call drops the earlier edit as well.
	edited, err := c.Fork(2, "close failed: locked", "")
	if err != nil {
		t.Fatal(err)
	}
	again, err := edited.Fork(1, "does not exist", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Trace.Tools) != 1 || len(again.Trace.Fixtures) != 0 {
		t.Fatalf("fork of a fork keeps %+v and fixtures %+v", again.Trace.Tools, again.Trace.Fixtures)
	}
	model = &agenttest.ScriptedProvider{Responses: [][]types.Delta{
		agenttest.ToolCallResponse("n1", "close", map[string]any{"id": 1}), agenttest.TextResponse("done"),
	}}
	if _, err = replayTurn(t, *again.Trace, model, turn.Spec{Tools: tools}, turn.Input{}); !errors.Is(err, eval.ErrToolReplayMiss) {
		t.Fatalf("replay err = %v, want a miss: the earlier edit is not a recording", err)
	}

	// Only the last call may carry an edited outcome.
	invalid := *edited.Trace
	invalid.Tools = append(invalid.Tools, c.Trace.Tools[2])
	if err := invalid.Validate(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Validate = %v, want ErrInvalid for an edit before the last call", err)
	}
	if _, err := NewReplay(invalid); !errors.Is(err, ErrInvalid) {
		t.Fatalf("NewReplay = %v, want ErrInvalid for an edit before the last call", err)
	}
	invalid = *edited.Trace
	invalid.Fixtures = []ToolResult{{Synthetic: true, Name: "read", Arguments: json.RawMessage(`{"id":2}`), Result: "invented"}}
	if err := invalid.Validate(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Validate = %v, want ErrInvalid for an edited fixture", err)
	}
}

// liveRetriever stands for a live source. A replay must never reach it.
type liveRetriever struct{ calls atomic.Int32 }

func (l *liveRetriever) Retrieve(context.Context, string) (*ragtypes.AssembledContext, error) {
	l.calls.Add(1)
	return &ragtypes.AssembledContext{Prompt: "LIVE passage"}, nil
}

func recordedCount(t *testing.T, model *agenttest.ScriptedProvider) int {
	t.Helper()
	raw, err := json.Marshal(model.Requests()[0].Messages)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "LIVE passage") {
		t.Fatal("the model received live retrieval")
	}
	return strings.Count(string(raw), "RECORDED passage")
}

// Trace.Runtime serves the recorded retrieval itself, whatever retriever and
// sources its caller supplies, and serves it once.
func TestRuntimeServesTheRecordedRetrieval(t *testing.T) {
	recorded := Retrieval{Input: "go", Query: "go", Sources: []string{"handbook"}, Prompt: "RECORDED passage", Blocks: []ContextBlock{}}.Seal()
	model := &agenttest.ScriptedProvider{Responses: [][]types.Delta{agenttest.TextResponse("answered")}}
	events := recordRun(t, turn.EventsDual, model, turn.Spec{}, nil)
	c, err := Capture("run", "case", "go", nil, &recorded, events)
	if err != nil {
		t.Fatal(err)
	}
	answer := func() *agenttest.ScriptedProvider {
		return &agenttest.ScriptedProvider{Responses: [][]types.Delta{agenttest.TextResponse("answered")}}
	}
	handbook := []native.Source{{Name: "handbook"}}

	t.Run("live retriever", func(t *testing.T) {
		live, m := &liveRetriever{}, answer()
		if _, err := replayTurn(t, *c.Trace, m, turn.Spec{Sources: handbook}, turn.Input{}, native.WithRetriever(live)); err != nil {
			t.Fatal(err)
		}
		if live.calls.Load() != 0 || recordedCount(t, m) != 1 {
			t.Fatalf("live calls %d, recorded %d times; want 0 and 1", live.calls.Load(), recordedCount(t, m))
		}
	})
	t.Run("no retriever and no sources", func(t *testing.T) {
		m := answer()
		if _, err := replayTurn(t, *c.Trace, m, turn.Spec{}, turn.Input{}); err != nil {
			t.Fatal(err)
		}
		if n := recordedCount(t, m); n != 1 {
			t.Fatalf("recorded context served %d times, want 1", n)
		}
	})
	t.Run("host replays retrieval first", func(t *testing.T) {
		// The host binds the case, then hands the same retriever on.
		retriever, sources, err := c.ReplayRetrieval(handbook)
		if err != nil {
			t.Fatal(err)
		}
		m := answer()
		if _, err := replayTurn(t, *c.Trace, m, turn.Spec{Sources: sources}, turn.Input{}, native.WithRetriever(retriever)); err != nil {
			t.Fatal(err)
		}
		if n := recordedCount(t, m); n != 1 {
			t.Fatalf("recorded context served %d times, want 1", n)
		}
	})
	t.Run("case run", func(t *testing.T) {
		m := answer()
		if _, err := c.Run(t.Context(), m, ""); err != nil {
			t.Fatal(err)
		}
		if n := recordedCount(t, m); n != 1 {
			t.Fatalf("recorded context served %d times, want 1", n)
		}
	})
	t.Run("unrecorded source", func(t *testing.T) {
		if _, err := replayTurn(t, *c.Trace, answer(), turn.Spec{Sources: []native.Source{{Name: "wiki"}}}, turn.Input{}); err == nil {
			t.Fatal("a source with no recorded context ran")
		}
	})
	t.Run("trace without retrieval", func(t *testing.T) {
		plain := *c.Trace
		plain.Retrieval = nil
		live := &liveRetriever{}
		if _, err := replayTurn(t, plain, answer(), turn.Spec{Sources: handbook}, turn.Input{}, native.WithRetriever(live)); err == nil || live.calls.Load() != 0 {
			t.Fatalf("err = %v, live calls %d; want a refusal and no live retrieval", err, live.calls.Load())
		}
	})
}

// A captured case holds its own copy of the retrieval it was given.
func TestCaptureCopiesTheRetrieval(t *testing.T) {
	recorded := Retrieval{Input: "go", Query: "go", Sources: []string{"handbook"}, Prompt: "RECORDED passage", Blocks: []ContextBlock{{Text: "passage", Citation: "[1]"}}}.Seal()
	model := &agenttest.ScriptedProvider{Responses: [][]types.Delta{agenttest.TextResponse("answered")}}
	c, err := Capture("run", "case", "go", nil, &recorded, recordRun(t, turn.EventsLegacy, model, turn.Spec{}, nil))
	if err != nil {
		t.Fatal(err)
	}
	recorded.Prompt, recorded.Sources[0], recorded.Blocks[0].Text = "CHANGED", "other", "changed"
	if c.Trace.Retrieval == &recorded || c.Trace.Retrieval.Prompt != "RECORDED passage" || c.Trace.Retrieval.Sources[0] != "handbook" || c.Trace.Retrieval.Blocks[0].Text != "passage" {
		t.Fatalf("the case follows the caller's retrieval: %+v", c.Trace.Retrieval)
	}
	if err := c.Trace.Validate(); err != nil {
		t.Fatal(err)
	}
}

// A definition's approvals do not reach replay tools: a recorded outcome
// needs no person, whether or not the turn can park.
func TestReplayToolsNeverAskForApproval(t *testing.T) {
	model := &agenttest.ScriptedProvider{Responses: [][]types.Delta{
		agenttest.ToolCallResponse("c1", "deploy", map[string]any{"env": "staging"}), agenttest.TextResponse("Deployed."),
	}}
	c, err := Capture("run", "case", "go", nil, nil, recordRun(t, turn.EventsDual, model, turn.Spec{Tools: []string{"deploy"}}, []types.Tool{tool("deploy", "deployed")}))
	if err != nil {
		t.Fatal(err)
	}
	for _, park := range []bool{true, false} {
		t.Run("park="+strconv.FormatBool(park), func(t *testing.T) {
			m := &agenttest.ScriptedProvider{Responses: [][]types.Delta{
				agenttest.ToolCallResponse("r1", "deploy", map[string]any{"env": "staging"}), agenttest.TextResponse("Deployed."),
			}}
			out, err := replayTurn(t, *c.Trace, m, turn.Spec{Tools: []string{"deploy"}, Approvals: []string{"deploy"}}, turn.Input{Park: park})
			if err != nil || out.Parked != nil || out.Text != "Deployed." {
				t.Fatalf("out %+v, err %v; want the answer with no park", out, err)
			}
			if got := toolResults(m.Requests()[1]); len(got) != 1 || got[0] != "deployed" {
				t.Fatalf("model received %q, want the recorded result", got)
			}
		})
	}
}

// WithTools after WithRecordedTools replaces the replay catalog, so the
// spec's approvals apply again to the live tools it resolves.
func TestLiveToolsAfterARecordedCatalogStillAskForApproval(t *testing.T) {
	live := tool("deploy", "deployed")
	m := &agenttest.ScriptedProvider{Responses: [][]types.Delta{
		agenttest.ToolCallResponse("r1", "deploy", map[string]any{"env": "staging"}), agenttest.TextResponse("Deployed."),
	}}
	recorded := native.ToolsFunc(func(string) (types.Tool, error) { return tool("deploy", "recorded"), nil })
	engine := native.Runtime{Options: []native.Option{
		scripted(m),
		native.WithRecordedTools(recorded, nil),
		native.WithTools(native.ToolsFunc(func(string) (types.Tool, error) { return live, nil })),
	}}
	out, err := engine.Turn(t.Context(), pinned(turn.Spec{Tools: []string{"deploy"}, Approvals: []string{"deploy"}}), turn.Input{Trigger: request("go"), Park: true}, func(context.Context, event.Body) error { return nil })
	if err != nil || out.Parked == nil || len(live.Calls) != 0 {
		t.Fatalf("out %+v, err %v, live calls %d; want a park before the live call", out, err, len(live.Calls))
	}
}
