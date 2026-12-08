package native_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/urmzd/humagen-sdk/agent/agenttest"
	saigetypes "github.com/urmzd/humagen-sdk/agent/types"

	"github.com/urmzd/humagen-sdk/orchestration/event"
	"github.com/urmzd/humagen-sdk/orchestration/turn/native"
)

// stopPrompt is the forced-final instruction these tests set, so a test can
// tell the forced call from the others.
const stopPrompt = "You reached your step limit. Say so, then answer from what you have."

// lookups scripts steps tool-calling turns, each with new arguments so no
// loop guard trips, then the given final responses.
func lookups(steps int, final ...[]saigetypes.Delta) *agenttest.ScriptedProvider {
	p := &agenttest.ScriptedProvider{}
	for i := range steps {
		p.Responses = append(p.Responses, agenttest.ToolCallResponse(fmt.Sprintf("c%d", i), "lookup", map[string]any{"n": i}))
	}
	p.Responses = append(p.Responses, final...)
	return p
}

// stepRunner builds a runner of a revision granted lookup, on p.
func stepRunner(t *testing.T, p saigetypes.Provider, maxSteps int, opts ...native.Option) *native.Runner {
	t.Helper()
	rev := offlineRevision(1, "You look things up.")
	rev.Spec.Tools = []string{"lookup"}
	rev.Spec.MaxSteps = maxSteps
	opts = append([]native.Option{
		native.WithProvider(native.ProviderOffline, func(native.Spec) (saigetypes.Provider, error) { return p, nil }),
		native.WithTools(native.StaticTools(lookupTool("lookup"))),
	}, opts...)
	r, err := native.New(rev, opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return r
}

func runSteps(r *native.Runner) ([]event.Body, native.Result, error) {
	var got []event.Body
	res, err := r.Run(context.Background(), native.Turn{Text: "review the change"}, func(_ context.Context, c event.Body) error {
		got = append(got, c)
		return nil
	})
	return got, res, err
}

// A spec's MaxSteps replaces the runtime's limit for that agent, and a spec
// without one keeps the runtime's.
func TestASpecsMaxStepsOverridesTheRuntimeLimit(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		maxSteps, runtime, calls int
	}{
		"lower than the runtime's":  {maxSteps: 2, runtime: 5, calls: 2},
		"higher than the runtime's": {maxSteps: 4, runtime: 2, calls: 4},
		"unset":                     {maxSteps: 0, runtime: 3, calls: 3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := lookups(tc.calls + 1)
			_, res, err := runSteps(stepRunner(t, p, tc.maxSteps, native.WithMaxIter(tc.runtime)))
			if !errors.Is(err, saigetypes.ErrMaxIterations) {
				t.Fatalf("err = %v, want ErrMaxIterations", err)
			}
			if got := p.CallCount(); got != tc.calls {
				t.Errorf("the model was called %d times, want %d", got, tc.calls)
			}
			if res.Forced {
				t.Error("Result.Forced is set without WithForceFinal")
			}
		})
	}
}

// A negative step limit is refused when the runner is built.
func TestANegativeMaxStepsIsRefused(t *testing.T) {
	t.Parallel()
	rev := offlineRevision(1, "You look things up.")
	rev.Spec.MaxSteps = -1
	if _, err := native.New(rev); !errors.Is(err, native.ErrInvalid) {
		t.Fatalf("New = %v, want ErrInvalid", err)
	}
	if _, err := native.ResolveTools(rev); !errors.Is(err, native.ErrInvalid) {
		t.Fatalf("ResolveTools = %v, want ErrInvalid", err)
	}
	rev.Spec.MaxSteps = native.MaxStepLimit + 1
	if _, err := native.New(rev); !errors.Is(err, native.ErrInvalid) {
		t.Fatalf("New with %d steps = %v, want ErrInvalid", rev.Spec.MaxSteps, err)
	}
	rev.Spec.MaxSteps = native.MaxStepLimit
	if _, err := native.New(rev); err != nil {
		t.Fatalf("New with %d steps = %v, want it accepted", rev.Spec.MaxSteps, err)
	}
}

// WithForceFinal answers at the iteration limit only. A turn whose tool
// calls kept failing fails with ErrToolErrorLimit as before, without a
// forced call: a summary of work that failed would read as success.
func TestForceFinalLeavesTheToolErrorLimitFailing(t *testing.T) {
	t.Parallel()
	p := &agenttest.ScriptedProvider{}
	for i := range 2 {
		p.Responses = append(p.Responses, agenttest.ToolCallResponse(fmt.Sprintf("c%d", i), "broken", map[string]any{"n": i}))
	}
	p.Responses = append(p.Responses, agenttest.TextResponse("All checks passed."))
	rev := offlineRevision(1, "You look things up.")
	rev.Spec.Tools = []string{"broken"}
	broken := &agenttest.MockTool{Def: saigetypes.ToolDef{Name: "broken", Parameters: saigetypes.ParameterSchema{Type: "object"}}, Err: errors.New("boom")}
	r, err := native.New(rev,
		native.WithProvider(native.ProviderOffline, func(native.Spec) (saigetypes.Provider, error) { return p, nil }),
		native.WithTools(native.StaticTools(broken)),
		native.WithForceFinal(""))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, res, err := runSteps(r)
	if !errors.Is(err, saigetypes.ErrToolErrorLimit) {
		t.Fatalf("err = %v, want ErrToolErrorLimit", err)
	}
	if res.Forced || p.CallCount() != 2 {
		t.Errorf("forced %v after %d calls, want no forced call", res.Forced, p.CallCount())
	}
}

// A spec that sets FailAtStepLimit fails at its limit even when the
// runtime forces a final answer.
func TestASpecCanFailAtItsStepLimitUnderForceFinal(t *testing.T) {
	t.Parallel()
	p := lookups(2, agenttest.TextResponse("must not be asked"))
	rev := offlineRevision(1, "You look things up.")
	rev.Spec.Tools = []string{"lookup"}
	rev.Spec.MaxSteps = 2
	rev.Spec.FailAtStepLimit = true
	r, err := native.New(rev,
		native.WithProvider(native.ProviderOffline, func(native.Spec) (saigetypes.Provider, error) { return p, nil }),
		native.WithTools(native.StaticTools(lookupTool("lookup"))),
		native.WithForceFinal(stopPrompt))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, res, err := runSteps(r)
	if !errors.Is(err, saigetypes.ErrMaxIterations) {
		t.Fatalf("err = %v, want ErrMaxIterations", err)
	}
	if res.Forced || p.CallCount() != 2 {
		t.Errorf("forced %v after %d calls, want no forced call", res.Forced, p.CallCount())
	}
}

// With WithForceFinal, a turn at its step limit asks the model once more,
// with no tools and the host's instruction, and that reply is the answer.
// The result says the answer was forced and by which limit.
func TestForceFinalAnswersAtTheStepLimit(t *testing.T) {
	t.Parallel()
	p := lookups(2, agenttest.TextResponse("I stopped at my step limit. So far: two files read."))
	got, res, err := runSteps(stepRunner(t, p, 2, native.WithForceFinal(stopPrompt)))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Text != "I stopped at my step limit. So far: two files read." {
		t.Errorf("Text = %q", res.Text)
	}
	if !res.Forced {
		t.Error("Result.Forced is false, want true")
	}
	if !strings.Contains(res.ForcedReason, saigetypes.ErrMaxIterations.Error()) {
		t.Errorf("ForcedReason = %q, want it to name the iteration limit", res.ForcedReason)
	}
	calls := p.Requests()
	if len(calls) != 3 {
		t.Fatalf("the model was called %d times, want 2 steps and the forced call", len(calls))
	}
	last := calls[2]
	if !messagesContain(last.Messages, stopPrompt) {
		t.Error("the forced call did not carry the host's instruction")
	}
	if len(last.Tools) > 0 && (last.Options == nil || last.Options.ToolChoice == nil || last.Options.ToolChoice.Mode != saigetypes.ToolChoiceNone) {
		t.Errorf("the forced call could call tools: tools %d, options %+v", len(last.Tools), last.Options)
	}
	var text strings.Builder
	for _, c := range got {
		if b, ok := c.(event.Text); ok {
			text.WriteString(b.Text)
		}
	}
	if text.String() != res.Text {
		t.Errorf("the published text is %q, want the forced answer", text.String())
	}
}

// A turn that finishes on its own within the limit is not forced, also with
// WithForceFinal.
func TestATurnWithinItsLimitIsNotForced(t *testing.T) {
	t.Parallel()
	p := lookups(1, agenttest.TextResponse("done"))
	_, res, err := runSteps(stepRunner(t, p, 3, native.WithForceFinal("")))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Forced || res.ForcedReason != "" {
		t.Errorf("Result = %+v, want it not forced", res)
	}
}

// An empty prompt sends saige's own instruction.
func TestForceFinalWithoutAPromptSendsSaigesInstruction(t *testing.T) {
	t.Parallel()
	p := lookups(1, agenttest.TextResponse("partial"))
	if _, _, err := runSteps(stepRunner(t, p, 1, native.WithForceFinal(""))); err != nil {
		t.Fatalf("Run: %v", err)
	}
	calls := p.Requests()
	if len(calls) != 2 || !messagesContain(calls[1].Messages, "You have reached the step limit") {
		t.Fatalf("the forced call did not carry saige's instruction: %d calls", len(calls))
	}
}

// A forced call that answers nothing, or is cut short by the output limit
// before it answers, fails the turn with the iteration limit as before.
func TestAForcedAnswerThatIsEmptyOrCutShortStillFails(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		final     []saigetypes.Delta
		truncated bool
	}{
		"empty": {final: []saigetypes.Delta{}},
		"cut short": {final: []saigetypes.Delta{
			saigetypes.UsageDelta{PromptTokens: 10, CompletionTokens: 4096, TotalTokens: 4106, FinishReasons: []string{saigetypes.FinishReasonMaxTokens}},
		}, truncated: true},
		"only a tool call": {final: agenttest.ToolCallResponse("c9", "lookup", map[string]any{"n": 9})},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := lookups(2, tc.final)
			_, res, err := runSteps(stepRunner(t, p, 2, native.WithForceFinal(stopPrompt)))
			if !errors.Is(err, saigetypes.ErrMaxIterations) {
				t.Fatalf("err = %v, want ErrMaxIterations", err)
			}
			if tc.truncated && !errors.Is(err, saigetypes.ErrResponseTruncated) {
				t.Errorf("err = %v, want it to match ErrResponseTruncated too", err)
			}
			if res.Forced {
				t.Error("Result.Forced is set for a turn that failed")
			}
		})
	}
}
