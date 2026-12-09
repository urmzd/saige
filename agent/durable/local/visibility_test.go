package local

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/urmzd/humagen-sdk/agent"
	"github.com/urmzd/humagen-sdk/agent/agenttest"
	"github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/internal/must"
)

// recording answers like provider and keeps every request's text.
type recording struct {
	mu   sync.Mutex
	sent []string
	n    int
}

func (p *recording) Stream(_ context.Context, req types.Request) (<-chan types.Delta, error) {
	p.mu.Lock()
	for _, m := range req.Messages.All() {
		if types.IsInternal(m) {
			p.sent = append(p.sent, "INTERNAL "+string(m.Role()))
		}
		p.sent = append(p.sent, types.TextOf(m))
	}
	p.n++
	first := p.n == 1
	p.mu.Unlock()
	out := make(chan types.Delta, 20)
	re := agenttest.Reindexer()
	resp := agenttest.TextResponse("done")
	if first {
		resp = agenttest.ToolCallResponse("approval-call", "write", map[string]any{"value": "x"})
	}
	for _, d := range resp {
		out <- re(d)
	}
	close(out)
	return out, nil
}

// An internal message in a run's input stays internal across a suspend and
// a resume: the engine's record keeps its visibility, so the resumed run
// never sends it to the model.
func TestInternalInputStaysInternalAcrossResume(t *testing.T) {
	ctx := context.Background()
	engine := New(t.TempDir())
	model := &recording{}
	write := types.WithMarkers(&types.ToolFunc{Def: types.ToolDef{Name: "write"},
		Fn: func(context.Context, map[string]any) (string, error) { return "written", nil }}, types.Marker{Kind: "approval"})
	factory := func() *agent.Agent {
		return must.Get(agent.New(agent.Config{Provider: model, SystemPrompt: "rules", Tools: types.NewToolRegistry(write)}))
	}
	input := []types.Message{
		types.UserMsg(types.Text("go")),
		types.SystemMessage{Parts: []types.SystemPart{types.Text("SECRET-internal record")}, Visibility: types.VisibilityInternal},
	}
	if _, err := engine.Run(ctx, "run", "v1", factory, input); !errors.Is(err, types.ErrSuspended) {
		t.Fatal(err)
	}
	engine = New(engine.Directory)
	if err := engine.Decide("run", "v1", "marker/approval-call", "key", types.ApprovalDecision{Approved: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Run(ctx, "run", "v1", factory, input); err != nil {
		t.Fatal(err)
	}
	if model.n != 2 {
		t.Fatalf("model calls = %d, want 2", model.n)
	}
	if all := strings.Join(model.sent, "\n"); strings.Contains(all, "SECRET") || strings.Contains(all, "INTERNAL") {
		t.Fatalf("the model was sent an internal message:\n%s", all)
	}
	state, err := engine.Inspect("run")
	if err != nil {
		t.Fatal(err)
	}
	var stored []types.Message
	if err := decode(state.Input, &stored); err != nil {
		t.Fatal(err)
	}
	if len(stored) != 2 || !types.IsInternal(stored[1]) || types.IsInternal(stored[0]) {
		t.Fatalf("the stored input lost its visibility: %#v", stored)
	}
}
