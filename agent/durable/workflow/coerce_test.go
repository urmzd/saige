package workflow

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

// stringEdits sends one write call whose "edits" is the JSON string `["a"]`,
// then answers.
type stringEdits struct{}

func (stringEdits) Stream(_ context.Context, req types.Request) (<-chan types.Delta, error) {
	deltas := agenttest.TextResponse("done")
	if len(req.Messages.All()) <= 2 {
		deltas = agenttest.ToolCallResponse("c1", "write", map[string]any{"edits": `["a"]`})
	}
	out := make(chan types.Delta, len(deltas))
	for _, d := range deltas {
		out <- d
	}
	close(out)
	return out, nil
}

// approvedWrite parks a run on an approval of the write, approves it as
// asked, switches the schema of "edits" to resume, and waits for the run.
// gate, when set, may rewrite the call before it is asked about.
func approvedWrite(t *testing.T, park, resume string, gate func(attempt int32) types.ToolGate) (got []any, writes int32, err error) {
	t.Helper()
	ctx := testContext(t)
	e := newEngine()
	var ran, attempts atomic.Int32
	var schema atomic.Pointer[string]
	schema.Store(&park)
	var seen atomic.Value
	wf := e.Register("", func(string) *agent.Agent {
		attempt := attempts.Add(1)
		write := &types.ToolFunc{Def: types.ToolDef{Name: "write", Parameters: types.ParameterSchema{Type: "object",
			Properties: map[string]types.PropertyDef{"edits": {Type: *schema.Load()}}}},
			Fn: func(_ context.Context, args map[string]any) (string, error) {
				ran.Add(1)
				seen.Store(args["edits"])
				return "written", nil
			}}
		cfg := agent.Config{SystemPrompt: "s", Provider: stringEdits{},
			Tools: types.NewToolRegistry(types.WithMarkers(write, types.Marker{Kind: "approval"}))}
		if gate != nil {
			cfg.ToolGate = gate(attempt)
		}
		return must.Get(agent.New(cfg))
	})
	startWorker(t, e)
	input := []types.Message{types.UserMsg(types.Text("go"))}
	if _, err := e.Run(ctx, wf, "r", input); !errors.Is(err, types.ErrSuspended) {
		t.Fatalf("first run: %v", err)
	}
	schema.Store(&resume)
	if err := e.Decide(ctx, "r", "marker/c1", "k", types.ApprovalDecision{Approved: true}); err != nil {
		t.Fatal(err)
	}
	_, err = e.Wait(ctx, "r")
	got, _ = seen.Load().([]any)
	return got, ran.Load(), err
}

// The recorded approval request holds the call as the model sent it, so a
// schema change between park and resume replays it unchanged, and the call
// runs with the arguments decoded under the schema it runs with.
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
			got, writes, err := approvedWrite(t, tc.park, tc.resume, nil)
			if err != nil {
				t.Fatalf("resume: %v", err)
			}
			if writes != 1 || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("write ran %d times with %#v, want once with %#v", writes, got, tc.want)
			}
		})
	}
}

// An approval covers the value it was asked about: a replay that would run
// the call with another value fails the run, and the call does not run.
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
	_, writes, err := approvedWrite(t, "array", "array", rewrite)
	if !errors.Is(err, ErrFailed) {
		t.Fatalf("resume = %v, want the run to fail", err)
	}
	if writes != 0 {
		t.Fatalf("write ran %d times on an approval of another value", writes)
	}
}
