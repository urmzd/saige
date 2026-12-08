package local

import (
	"context"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/urmzd/humagen-sdk/agent"
	"github.com/urmzd/humagen-sdk/agent/agenttest"
	"github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/internal/must"
)

// approvedWrite parks a run on an approval of a write whose "edits" the
// model sends as the JSON string `["a"]`, approves it as asked, switches the
// tool's schema for "edits" to resume, and resumes. gate, when set, may
// rewrite the call before it is asked about.
func approvedWrite(t *testing.T, park, resume string, gate func(attempt int32) types.ToolGate) (stored map[string]any, got []any, writes int32, err error) {
	t.Helper()
	e := New(t.TempDir())
	var calls, ran, attempts atomic.Int32
	var schema atomic.Pointer[string]
	schema.Store(&park)
	var seen atomic.Value
	factory := func() *agent.Agent {
		attempt := attempts.Add(1)
		write := &types.ToolFunc{Def: types.ToolDef{Name: "write", Parameters: types.ParameterSchema{Type: "object",
			Properties: map[string]types.PropertyDef{"edits": {Type: *schema.Load()}}}},
			Fn: func(_ context.Context, args map[string]any) (string, error) {
				ran.Add(1)
				seen.Store(args["edits"])
				return "written", nil
			}}
		cfg := agent.Config{SystemPrompt: "s",
			Provider: stagedProvider{&calls, agenttest.ToolCallResponse("c1", "write", map[string]any{"edits": `["a"]`})},
			Tools:    types.NewToolRegistry(types.WithMarkers(write, types.Marker{Kind: "approval"}))}
		if gate != nil {
			cfg.ToolGate = gate(attempt)
		}
		return must.Get(agent.New(cfg))
	}
	input := []types.Message{types.UserMsg(types.Text("go"))}
	if _, err := e.Run(context.Background(), "r", "v1", factory, input); !errors.Is(err, types.ErrSuspended) {
		t.Fatalf("first run: %v", err)
	}
	state, err := e.Inspect("r")
	if err != nil {
		t.Fatal(err)
	}
	for id, in := range state.Interrupts {
		stored = in.Request.ToolCall.Arguments
		if err := e.Decide("r", "v1", id, "k", types.ApprovalDecision{Approved: true}); err != nil {
			t.Fatal(err)
		}
	}
	schema.Store(&resume)
	_, err = e.Run(context.Background(), "r", "v1", factory, input)
	got, _ = seen.Load().([]any)
	return stored, got, ran.Load(), err
}

// The approval request holds the call as the model sent it, so a schema
// change between park and resume does not change it: the approved call runs
// with the arguments decoded under the schema it runs with.
func TestApprovedStringCallSurvivesASchemaChange(t *testing.T) {
	for _, tc := range []struct {
		park, resume string
		want         []any
	}{
		{"string", "array", []any{"a"}},
		{"array", "string", nil},
		{"array", "array", []any{"a"}},
	} {
		t.Run(tc.park+" to "+tc.resume, func(t *testing.T) {
			stored, got, writes, err := approvedWrite(t, tc.park, tc.resume, nil)
			if err != nil {
				t.Fatalf("resume: %v", err)
			}
			if stored["edits"] != `["a"]` {
				t.Errorf("stored request edits = %#v, want the string the model sent", stored["edits"])
			}
			if writes != 1 || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("write ran %d times with %#v, want once with %#v", writes, got, tc.want)
			}
		})
	}
}

// An approval covers the value it was asked about: a resume that would run
// the call with another value is a conflict, and the call does not run.
func TestApprovalDoesNotCoverAnotherValue(t *testing.T) {
	rewrite := func(attempt int32) types.ToolGate {
		edits := []any{"a"}
		if attempt > 1 {
			edits = []any{"b"}
		}
		return types.GateFunc(func(_ context.Context, _ types.ToolDef, args map[string]any) types.GateDecision {
			return types.GateDecision{Outcome: types.GateAllow, ModifiedArgs: map[string]any{"edits": edits}}
		})
	}
	_, _, writes, err := approvedWrite(t, "array", "array", rewrite)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("resume = %v, want ErrConflict", err)
	}
	if writes != 0 {
		t.Fatalf("write ran %d times on an approval of another value", writes)
	}
}
