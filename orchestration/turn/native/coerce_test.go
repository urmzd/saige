package native_test

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/urmzd/humagen-sdk/agent/agenttest"
	saigetypes "github.com/urmzd/humagen-sdk/agent/types"

	"github.com/urmzd/humagen-sdk/orchestration/event"
	"github.com/urmzd/humagen-sdk/orchestration/turn/native"
)

var idsSchema = saigetypes.ParameterSchema{
	Type: "object", Required: []string{"ids"},
	Properties: map[string]saigetypes.PropertyDef{"ids": {Type: "array"}},
}

// approveAndResume parks a turn on the call c1, approves it as asked, and
// runs the continuation.
func approveAndResume(t *testing.T, r *native.Runner) event.Question {
	t.Helper()
	sink := func(context.Context, event.Body) error { return nil }
	res, err := r.Run(context.Background(), native.Turn{Text: "go", Park: true, Accounting: "r/a1"}, sink)
	if err != nil || res.Parked == nil {
		t.Fatalf("park: %v, parked %+v", err, res.Parked)
	}
	q := res.Parked.Question
	resume := *res.Parked
	resume.Answers = map[string]event.Answer{"c1": {QuestionID: q.ID, Decision: event.DecisionApprove, By: "ana"}}
	if _, err := r.Run(context.Background(), native.Turn{Text: "go", Park: true, Accounting: "r/a2", Resume: &resume}, sink); err != nil {
		t.Fatalf("resume: %v", err)
	}
	return q
}

// A large integer inside a JSON string for an array property reaches the
// handler exactly as the same number sent as a real array does, and the
// question shows the call as the model sent it.
func TestApprovedJSONStringRunsWithExactNumbers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		ids  any
		show string
	}{
		{"real array", []any{json.Number("9007199254740993")}, `{"ids":[9007199254740993]}`},
		{"JSON string", `[9007199254740993]`, `{"ids":"[9007199254740993]"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			model := &agenttest.ScriptedProvider{Responses: [][]saigetypes.Delta{
				toolCalls(saigetypes.ToolCallPart{ID: "c1", Name: "deploy", Arguments: map[string]any{"ids": tc.ids}}),
				agenttest.TextResponse("done"),
			}}
			deploy := &agenttest.MockTool{Def: saigetypes.ToolDef{Name: "deploy", Parameters: idsSchema}, Result: "deployed"}
			rev := offlineRevision(1, "You deploy things.")
			rev.Spec.Tools, rev.Spec.Approvals = []string{"deploy"}, []string{"deploy"}
			r, err := native.New(rev, native.WithTools(native.StaticTools(deploy)),
				native.WithProvider(native.ProviderOffline, func(native.Spec) (saigetypes.Provider, error) { return model, nil }))
			if err != nil {
				t.Fatal(err)
			}
			q := approveAndResume(t, r)
			if q.Tool == nil || string(q.Tool.Arguments) != tc.show {
				t.Errorf("question shows %s, want %s", q.Tool.Arguments, tc.show)
			}
			if len(deploy.Calls) != 1 {
				t.Fatalf("deploy ran %d times, want once", len(deploy.Calls))
			}
			if want := []any{json.Number("9007199254740993")}; !reflect.DeepEqual(deploy.Calls[0]["ids"], want) {
				t.Fatalf("handler got ids %#v, want %#v", deploy.Calls[0]["ids"], want)
			}
		})
	}
}

// guardedIDs asks for approval only for a call whose ids is an array, so it
// answers differently for a JSON string and its decoded value.
type guardedIDs struct{ *agenttest.MockTool }

func (guardedIDs) Approval(call saigetypes.ToolCallPart) (native.ApprovalRequest, bool) {
	if _, ok := call.Arguments["ids"].([]any); !ok {
		return native.ApprovalRequest{}, false
	}
	return native.ApprovalRequest{Prompt: "Deploy these?"}, true
}

// An Approving tool decides on the decoded value both when the turn parks
// and when the call runs, so a JSON string for an array is asked about once
// and runs once approved.
func TestApprovingToolDecidesOnTheDecodedValue(t *testing.T) {
	t.Parallel()
	model := &agenttest.ScriptedProvider{Responses: [][]saigetypes.Delta{
		toolCalls(saigetypes.ToolCallPart{ID: "c1", Name: "deploy", Arguments: map[string]any{"ids": `["a"]`}}),
		agenttest.TextResponse("done"),
	}}
	tool := guardedIDs{&agenttest.MockTool{Def: saigetypes.ToolDef{Name: "deploy", Parameters: idsSchema}, Result: "deployed"}}
	rev := offlineRevision(1, "You deploy things.")
	rev.Spec.Tools = []string{"deploy"}
	r, err := native.New(rev, native.WithTools(native.StaticTools(tool)),
		native.WithProvider(native.ProviderOffline, func(native.Spec) (saigetypes.Provider, error) { return model, nil }))
	if err != nil {
		t.Fatal(err)
	}
	q := approveAndResume(t, r)
	if q.Kind != event.QuestionApproval || q.Prompt != "Deploy these?" {
		t.Fatalf("question = %+v, want the tool's approval", q)
	}
	if len(tool.Calls) != 1 || !reflect.DeepEqual(tool.Calls[0]["ids"], []any{"a"}) {
		t.Fatalf("deploy calls = %#v, want one with the decoded ids", tool.Calls)
	}
}
