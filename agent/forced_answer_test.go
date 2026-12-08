package agent_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/urmzd/humagen-sdk/agent"
	"github.com/urmzd/humagen-sdk/agent/agenttest"
	"github.com/urmzd/humagen-sdk/agent/types"
)

func lookupTool() *agenttest.MockTool {
	return &agenttest.MockTool{Def: types.ToolDef{Name: "lookup", Parameters: types.ParameterSchema{Type: "object"}}, Result: "x"}
}

func runForced(t *testing.T, cfg agent.Config) (reason string, forced bool, err error) {
	t.Helper()
	a, err := agent.New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	s := a.Invoke(context.Background(), []types.Message{types.UserMsg(types.Text("go"))})
	for range s.Deltas() {
	}
	err = s.Wait()
	reason, forced = s.Forced()
	return reason, forced, err
}

// A forced reply that holds no text, such as reasoning alone, is no answer:
// the run fails with the limit's error.
func TestAForcedReplyWithNoTextFailsWithTheLimitsError(t *testing.T) {
	t.Parallel()
	for name, final := range map[string][]types.Delta{
		"thinking only": {
			types.PartStart{Index: 0, Kind: types.KindThinking},
			types.PartEnd{Index: 0, Part: types.ThinkingPart{Text: "hmm"}},
		},
		"blank text": agenttest.TextResponse("  \n"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := &agenttest.ScriptedProvider{Responses: [][]types.Delta{
				agenttest.ToolCallResponse("c0", "lookup", map[string]any{"n": 0}), final,
			}}
			_, forced, err := runForced(t, agent.Config{Provider: p, Tools: types.NewToolRegistry(lookupTool()), MaxIter: 1, OnMaxIter: agent.MaxIterForceFinal})
			if !errors.Is(err, types.ErrMaxIterations) {
				t.Fatalf("err = %v, want ErrMaxIterations", err)
			}
			if forced {
				t.Error("Forced is set for a run that failed")
			}
		})
	}
}

// A forced answer is checked against the response schema like any final
// answer. One that does not match fails with the limit's error; one that
// matches is the answer.
func TestAForcedAnswerIsCheckedAgainstTheResponseSchema(t *testing.T) {
	t.Parallel()
	schema := &types.ParameterSchema{Type: "object", Required: []string{"verdict"}, Properties: map[string]types.PropertyDef{"verdict": {Type: "string"}}}
	for _, mode := range []agent.OutputMode{agent.OutputPrompt, agent.OutputTool} {
		for name, tc := range map[string]struct {
			answer string
			fails  bool
		}{
			"prose":    {answer: "I ran out of steps, but it looks fine.", fails: true},
			"matching": {answer: `{"verdict":"incomplete"}`},
		} {
			t.Run(fmt.Sprint(mode, " ", name), func(t *testing.T) {
				t.Parallel()
				p := &agenttest.ScriptedProvider{Responses: [][]types.Delta{
					agenttest.ToolCallResponse("c0", "lookup", map[string]any{"n": 0}),
					agenttest.TextResponse(tc.answer),
				}}
				_, forced, err := runForced(t, agent.Config{Provider: p, Tools: types.NewToolRegistry(lookupTool()), MaxIter: 1,
					OnMaxIter: agent.MaxIterForceFinal, ResponseSchema: schema, OutputMode: mode})
				if tc.fails {
					if !errors.Is(err, types.ErrMaxIterations) {
						t.Fatalf("err = %v, want ErrMaxIterations", err)
					}
					if forced {
						t.Error("Forced is set for a run that failed")
					}
					return
				}
				if err != nil || !forced {
					t.Fatalf("err = %v, forced %v, want a forced answer", err, forced)
				}
			})
		}
	}
}

// ForceFinalLimits narrows the limits a forced answer replaces. A limit not
// named fails the run with its own error and makes no forced call.
func TestForceFinalLimitsNarrowsTheLimitsThatAreForced(t *testing.T) {
	t.Parallel()
	broken := &agenttest.MockTool{Def: types.ToolDef{Name: "lookup", Parameters: types.ParameterSchema{Type: "object"}}, Err: errors.New("boom")}
	p := &agenttest.ScriptedProvider{Responses: [][]types.Delta{
		agenttest.ToolCallResponse("c0", "lookup", map[string]any{"n": 0}),
		agenttest.ToolCallResponse("c1", "lookup", map[string]any{"n": 1}),
		agenttest.TextResponse("All checks passed."),
	}}
	_, forced, err := runForced(t, agent.Config{Provider: p, Tools: types.NewToolRegistry(broken), MaxIter: 10,
		OnMaxIter: agent.MaxIterForceFinal, ForceFinalLimits: []error{types.ErrMaxIterations}})
	if !errors.Is(err, agent.ErrToolErrorLimit) {
		t.Fatalf("err = %v, want ErrToolErrorLimit", err)
	}
	if forced || p.CallCount() != 2 {
		t.Errorf("forced %v after %d calls, want no forced call", forced, p.CallCount())
	}
}
