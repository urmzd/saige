package runtime_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/urmzd/saige/agent/agenttest"
	saigetypes "github.com/urmzd/saige/agent/types"
	"github.com/urmzd/saige/flow/event"
	"github.com/urmzd/saige/flow/runtime"
	"github.com/urmzd/saige/flow/turn/native"
	"github.com/urmzd/saige/sandbox/controlplane"
	"github.com/urmzd/saige/sandbox/metrics"
	"github.com/urmzd/saige/sandbox/node/inproc"
	"github.com/urmzd/saige/sandbox/tool"
	"github.com/urmzd/saige/sandbox/workspace"
)

const limitPrompt = "You reached your step limit. Say so, then answer from what you have."

// stopsWhenTold asks for a tool on every call, with new arguments each
// time, until a call carries limitPrompt; that one it answers.
type stopsWhenTold struct{ calls atomic.Int64 }

func (m *stopsWhenTold) Stream(_ context.Context, req saigetypes.Request) (<-chan saigetypes.Delta, error) {
	n := m.calls.Add(1)
	deltas := agenttest.ToolCallResponse(fmt.Sprintf("c%d", n), "lookup", map[string]any{"n": n})
	if last := req.Messages[len(req.Messages)-1]; strings.Contains(saigetypes.TextOf(last), limitPrompt) {
		deltas = agenttest.TextResponse("I stopped at my step limit.")
	}
	ch := make(chan saigetypes.Delta, len(deltas))
	for _, d := range deltas {
		ch <- d
	}
	close(ch)
	return ch, nil
}

// A run whose agent reached its step limit completes with the forced
// answer, and run.completed.v1 says it was forced and by which limit.
func TestAForcedAnswerCompletesTheRunAndSaysSo(t *testing.T) {
	t.Parallel()

	ws, err := workspace.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	model := &stopsWhenTold{}
	tools := tool.NewRegistry()
	plane := controlplane.NewMemory(inproc.NewFactory(tools, ws), metrics.Nop())
	s, err := runtime.NewSandbox(plane, tools, newSpecs(), runtime.WithAgentOptions(
		native.WithMaxIter(1),
		native.WithForceFinal(limitPrompt),
		native.WithProvider(native.ProviderOffline, func(native.Spec) (saigetypes.Provider, error) { return model, nil })))
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, newExecutor(""), runtime.WithRuntime(s))
	h.specs.revise("docs-bot", "v1")
	h.work(t)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	acc, err := accept(ctx, h.rt, tag("docs-bot", "Ev-step-limit", "hello"))
	if err != nil {
		t.Fatalf("Accept: %v", err)
	}
	if _, err := h.rt.Result(ctx, acc.RunID); err != nil {
		t.Fatalf("Result: %v", err)
	}
	completed := h.bus.ofKind(event.TypeCompleted)
	if len(completed) != 1 {
		t.Fatalf("got %d completed events, want 1", len(completed))
	}
	body, err := decode[event.Completed](completed[0])
	if err != nil {
		t.Fatalf("decode completed event: %v", err)
	}
	if body.Text != "I stopped at my step limit." {
		t.Errorf("Text = %q", body.Text)
	}
	if !body.Forced {
		t.Error("the completed event is not marked forced")
	}
	if !strings.Contains(body.ForcedReason, saigetypes.ErrMaxIterations.Error()) {
		t.Errorf("ForcedReason = %q, want it to name the iteration limit", body.ForcedReason)
	}
	if n := model.calls.Load(); n != 2 {
		t.Errorf("the model was called %d times, want one step and the forced call", n)
	}
}

// A run that finishes on its own is not marked forced.
func TestACompletedRunIsNotMarkedForced(t *testing.T) {
	t.Parallel()
	h := newHarness(t, newExecutor(""))
	h.specs.revise("docs-bot", "v1")
	h.work(t)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	acc, err := accept(ctx, h.rt, tag("docs-bot", "Ev-not-forced", "hello"))
	if err != nil {
		t.Fatalf("Accept: %v", err)
	}
	if _, err := h.rt.Result(ctx, acc.RunID); err != nil {
		t.Fatalf("Result: %v", err)
	}
	completed := h.bus.ofKind(event.TypeCompleted)
	if len(completed) != 1 {
		t.Fatalf("got %d completed events, want 1", len(completed))
	}
	raw, err := json.Marshal(completed[0].Data)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "forced") {
		t.Errorf("the completed event carries a forced field: %s", raw)
	}
}
