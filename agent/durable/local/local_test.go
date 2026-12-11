package local

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"

	"github.com/urmzd/humagen-sdk/agent"
	"github.com/urmzd/humagen-sdk/agent/agenttest"
	"github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/internal/must"
)

type provider struct{ calls *atomic.Int32 }

func (p provider) Stream(_ context.Context, req types.Request) (<-chan types.Delta, error) {
	m := req.Messages
	p.calls.Add(1)
	out := make(chan types.Delta, 20)
	re := agenttest.Reindexer()
	if len(m.All()) <= 2 {
		for _, d := range agenttest.ToolCallResponse("approval-call", "write", map[string]any{"value": "original"}) {
			out <- re(d)
		}
		for _, d := range agenttest.ToolCallResponse("independent-call", "read", nil) {
			out <- re(d)
		}
	} else {
		for _, d := range agenttest.TextResponse("done") {
			out <- re(d)
		}
	}
	close(out)
	return out, nil
}
func TestSuspendReleaseResumeAndReplay(t *testing.T) {
	ctx := context.Background()
	engine := New(t.TempDir())
	var calls, writes, reads atomic.Int32
	write := &types.ToolFunc{Def: types.ToolDef{Name: "write"}, Fn: func(_ context.Context, args map[string]any) (string, error) {
		writes.Add(1)
		if args["value"] != "approved" {
			t.Errorf("wrong args %v", args)
		}
		args["value"] = "mutated"
		return "written", nil
	}}
	read := &types.ToolFunc{Def: types.ToolDef{Name: "read"}, Fn: func(context.Context, map[string]any) (string, error) { reads.Add(1); return "read", nil }}
	factory := func() *agent.Agent {
		return must.Get(agent.New(agent.Config{Provider: provider{&calls}, SystemPrompt: "rules", Tools: types.NewToolRegistry(types.WithMarkers(write, types.Marker{Kind: "approval"}), read), MaxParallelTools: 1}))
	}
	input := []types.Message{types.UserMsg(types.Text("go"))}
	_, err := engine.Run(ctx, "run", "v1", factory, input)
	if !errors.Is(err, types.ErrSuspended) {
		t.Fatal(err)
	}
	if writes.Load() != 0 || reads.Load() != 1 || calls.Load() != 1 {
		t.Fatalf("calls=%d reads=%d writes=%d", calls.Load(), reads.Load(), writes.Load())
	}
	// Reopen the engine to prove decisions and completed siblings survive restart.
	engine = New(engine.Directory)
	state, err := engine.Inspect("run")
	if err != nil {
		t.Fatal(err)
	}
	if state.Status != "suspended" || len(state.Interrupts) != 1 {
		t.Fatalf("%+v", state)
	}
	decision := types.ApprovalDecision{Approved: true, ModifiedArgs: map[string]any{"value": "approved"}}
	if err := engine.Decide("run", "wrong", "marker/approval-call", "key", decision); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if err := engine.Decide("run", "v1", "marker/approval-call", "key", decision); err != nil {
		t.Fatal(err)
	}
	if err := engine.Decide("run", "v1", "marker/approval-call", "key", decision); err != nil {
		t.Fatal(err)
	}
	if err := engine.Decide("run", "v1", "marker/approval-call", "other", types.ApprovalDecision{}); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	result, err := engine.Run(ctx, "run", "v1", factory, input)
	if err != nil || result == nil {
		t.Fatalf("%v %v", result, err)
	}
	if writes.Load() != 1 || reads.Load() != 1 || calls.Load() != 2 {
		t.Fatalf("calls=%d reads=%d writes=%d", calls.Load(), reads.Load(), writes.Load())
	}
	if _, err = engine.Run(ctx, "run", "v1", factory, input); err != nil {
		t.Fatal(err)
	}
	if writes.Load() != 1 || reads.Load() != 1 || calls.Load() != 2 {
		t.Fatal("replayed effects")
	}
}
func TestUncertainAttemptNeedsReconciliation(t *testing.T) {
	e := New(t.TempDir())
	path, release, err := e.acquire("run")
	if err != nil {
		t.Fatal(err)
	}
	r := &runner{path: path, state: State{Version: 1, RunID: "run", Revision: "v1", Steps: map[string]Step{}, Interrupts: map[string]Interrupt{}}}
	_, err = r.RunStep(context.Background(), "write", func(context.Context) (types.StepResult, error) { panic("after external write") })
	if err == nil {
		t.Fatal("panic hidden")
	}
	_, err = r.RunStep(context.Background(), "write", func(context.Context) (types.StepResult, error) {
		t.Fatal("repeated uncertain write")
		return types.StepResult{}, nil
	})
	if !errors.Is(err, ErrIndeterminate) {
		t.Fatal(err)
	}
	release()
	result := types.StepResult{Kind: types.StepKindTool, ToolResult: "verified written", ToolParts: []types.ToolOutputPart{types.Image(types.Bytes(types.MediaPNG, []byte{1, 2}))}}
	if err := e.Reconcile("run", "v1", "write", &result); err != nil {
		t.Fatal(err)
	}
	saved, err := e.Inspect("run")
	if err != nil {
		t.Fatal(err)
	}
	var restored types.StepResult
	if err := decode(saved.Steps["write"].Result, &restored); err != nil {
		t.Fatal(err)
	}
	if restored.ToolParts[0].(types.ImagePart).Source.Inline[1] != 2 {
		t.Fatal("lost bytes")
	}
}
func TestWorkerLockAcrossProcesses(t *testing.T) {
	if path := os.Getenv("HUMAGEN_LOCK_PROBE"); path != "" {
		_, err := lock(path)
		if !errors.Is(err, ErrBusy) {
			os.Exit(2)
		}
		return
	}
	path := t.TempDir() + "/worker.lock"
	release, err := lock(path)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	cmd := exec.Command(os.Args[0], "-test.run=^TestWorkerLockAcrossProcesses$")
	cmd.Env = append(os.Environ(), "HUMAGEN_LOCK_PROBE="+path)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v", output, err)
	}
}
func TestApprovalExpiryAndCancellation(t *testing.T) {
	e := New(t.TempDir())
	path, release, err := e.acquire("run")
	if err != nil {
		t.Fatal(err)
	}
	r := &runner{path: path, ttl: time.Hour, state: State{Version: 1, RunID: "run", Revision: "v1", Steps: map[string]Step{}, Interrupts: map[string]Interrupt{}}}
	req := types.ApprovalRequest{ID: "approval", ToolCall: types.ToolCallPart{ID: "call", Arguments: map[string]any{"integer": 9007199254740993}}}
	if _, err := r.ResolveApproval(context.Background(), req); !errors.Is(err, types.ErrSuspended) {
		t.Fatal(err)
	}
	p := r.state.Interrupts[req.ID]
	p.ExpiresAt = time.Now().Add(-time.Second)
	r.state.Interrupts[req.ID] = p
	if err := r.save(); err != nil {
		t.Fatal(err)
	}
	release()
	if err := e.Decide("run", "v1", req.ID, "key", types.ApprovalDecision{Approved: true}); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
	if err := e.Cancel("run", "v1"); err != nil {
		t.Fatal(err)
	}
	if err := e.Decide("run", "v1", req.ID, "key", types.ApprovalDecision{Approved: true}); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
}

func TestProcessCrashDoesNotRepeatUncertainStep(t *testing.T) {
	if dir := os.Getenv("HUMAGEN_CRASH_PROBE"); dir != "" {
		e := New(dir)
		path, release, err := e.acquire("crash")
		if err != nil {
			os.Exit(2)
		}
		defer release()
		r := &runner{path: path, state: State{Version: 1, RunID: "crash", Revision: "v1", Steps: map[string]Step{}, Interrupts: map[string]Interrupt{}}}
		_, _ = r.RunStep(context.Background(), "side-effect", func(ctx context.Context) (types.StepResult, error) {
			receipt := types.BudgetReceipt{ID: "crashed-attempt", Cost: types.USD(.25), Usage: types.TokenUsage{Requests: 1, InputTokens: 100}, Uncertain: true}
			if err := r.RecordReservation(ctx, "side-effect", receipt); err != nil {
				os.Exit(4)
			}
			os.Exit(17)
			return types.StepResult{}, nil
		})
		os.Exit(3)
	}
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestProcessCrashDoesNotRepeatUncertainStep$")
	cmd.Env = append(os.Environ(), "HUMAGEN_CRASH_PROBE="+dir)
	if err := cmd.Run(); err == nil {
		t.Fatal("helper did not crash")
	}
	e := New(dir)
	if leased, err := e.Leased("crash"); err != nil || leased {
		t.Fatalf("crashed run leased=%v err=%v, want an unleased orphan", leased, err)
	}
	path, release, err := e.acquire("crash")
	if err != nil {
		t.Fatal("crash did not release lease", err)
	}
	defer release()
	state, err := e.Inspect("crash")
	if err != nil {
		t.Fatal(err)
	}
	var pending types.StepResult
	if err := decode(state.Steps["side-effect"].Result, &pending); err != nil {
		t.Fatal(err)
	}
	if pending.Receipt == nil || pending.Receipt.Cost != types.USD(.25) || !pending.Receipt.Uncertain {
		t.Fatalf("lost crash accounting: %+v", pending.Receipt)
	}
	r := &runner{path: path, state: state}
	_, err = r.RunStep(context.Background(), "side-effect", func(context.Context) (types.StepResult, error) {
		t.Fatal("repeated external effect")
		return types.StepResult{}, nil
	})
	if !errors.Is(err, ErrIndeterminate) {
		t.Fatal(err)
	}
}

func TestBudgetReplayRestoresUnknownSettlement(t *testing.T) {
	e := New(t.TempDir())
	var calls atomic.Int32
	var current *types.Budget
	factory := func() *agent.Agent {
		current = types.NewBudget(types.BudgetPolicy{MaxRequests: 5, PerCallTokens: 100})
		p := &agenttest.ScriptedProvider{Responses: [][]types.Delta{agenttest.TextResponse("done")}}
		calls.Add(1)
		return must.Get(agent.New(agent.Config{Provider: p, Budget: current}))
	}
	input := []types.Message{types.UserMsg(types.Text("go"))}
	if _, err := e.Run(context.Background(), "budget", "v1", factory, input); err != nil {
		t.Fatal(err)
	}
	if current.Uncertain() != 1 || current.Usage().Total() != 100 || current.Usage().Requests != 1 {
		t.Fatalf("%+v", current.Usage())
	}
	if _, err := e.Run(context.Background(), "budget", "v1", factory, input); err != nil {
		t.Fatal(err)
	}
	if current.Uncertain() != 1 || current.Usage().Total() != 100 || current.Usage().Requests != 1 {
		t.Fatalf("replay %+v", current.Usage())
	}
}

type stagedProvider struct {
	calls *atomic.Int32
	first []types.Delta
}

func (p stagedProvider) Stream(_ context.Context, req types.Request) (<-chan types.Delta, error) {
	messages := req.Messages
	p.calls.Add(1)
	deltas := agenttest.TextResponse("done")
	if len(messages.All()) <= 2 {
		deltas = p.first
	}
	out := make(chan types.Delta, len(deltas)+1)
	for _, d := range deltas {
		out <- d
	}
	out <- types.UsageDelta{PromptTokens: 10, CompletionTokens: 2}
	close(out)
	return out, nil
}
func (p stagedProvider) Capabilities() types.ModelCapabilities {
	return types.ModelCapabilities{Pricing: types.Pricing{Free: true}}
}

func TestChildApprovalReplaysParentAndChildWithoutRepeatingEffects(t *testing.T) {
	var parentCalls, childCalls, writes atomic.Int32
	e := New(t.TempDir())
	factory := func() *agent.Agent {
		write := &types.ToolFunc{Def: types.ToolDef{Name: "write"}, Fn: func(context.Context, map[string]any) (string, error) { writes.Add(1); return "written", nil }}
		return must.Get(agent.New(agent.Config{SystemPrompt: "parent", Provider: stagedProvider{&parentCalls, agenttest.ToolCallResponse("child-call", "delegate_to_child", map[string]any{"task": "write"})}, Budget: types.NewBudget(types.BudgetPolicy{MaxRequests: 10}), SubAgents: []agent.SubAgentDef{{Name: "child", SystemPrompt: "child", Provider: stagedProvider{&childCalls, agenttest.ToolCallResponse("write-call", "write", nil)}, Tools: types.NewToolRegistry(types.WithMarkers(write, types.Marker{Kind: "approval"}))}}}))
	}
	input := []types.Message{types.UserMsg(types.Text("go"))}
	if _, err := e.Run(context.Background(), "child", "v1", factory, input); !errors.Is(err, types.ErrSuspended) {
		t.Fatal(err)
	}
	state, err := e.Inspect("child")
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Interrupts) != 1 || writes.Load() != 0 {
		t.Fatalf("pending=%d writes=%d", len(state.Interrupts), writes.Load())
	}
	for id := range state.Interrupts {
		if err := e.Decide("child", "v1", id, "decision", types.ApprovalDecision{Approved: true}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ {
		if _, err := e.Run(context.Background(), "child", "v1", factory, input); err != nil {
			t.Fatal(err)
		}
	}
	if writes.Load() != 1 || parentCalls.Load() != 2 || childCalls.Load() != 2 {
		t.Fatalf("writes=%d parent=%d child=%d", writes.Load(), parentCalls.Load(), childCalls.Load())
	}
}

func TestAdmissionApprovalPersistsBeforeProviderAndRestoresGrant(t *testing.T) {
	e := New(t.TempDir())
	var calls atomic.Int32
	var budget *types.Budget
	factory := func() *agent.Agent {
		budget = types.NewBudget(types.BudgetPolicy{Limit: types.USD(.25), PerCallCost: types.USD(.4), OnExceed: types.BudgetRequireApproval})
		return must.Get(agent.New(agent.Config{SystemPrompt: "system", Provider: stagedProvider{&calls, agenttest.TextResponse("done")}, Budget: budget}))
	}
	input := []types.Message{types.UserMsg(types.Text("go"))}
	if _, err := e.Run(context.Background(), "grant", "v1", factory, input); !errors.Is(err, types.ErrSuspended) {
		t.Fatal(err)
	}
	state, err := e.Inspect("grant")
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 0 || len(state.Steps) != 0 || len(state.Interrupts) != 1 {
		t.Fatalf("provider=%d steps=%d interrupts=%d", calls.Load(), len(state.Steps), len(state.Interrupts))
	}
	for id := range state.Interrupts {
		if err := e.Decide("grant", "v1", id, "decision", types.ApprovalDecision{Approved: true}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ {
		if _, err := e.Run(context.Background(), "grant", "v1", factory, input); err != nil {
			t.Fatal(err)
		}
		if budget.Remaining() != types.USD(.5) || budget.Usage().Requests != 1 {
			t.Fatalf("remaining=%v usage=%+v", budget.Remaining(), budget.Usage())
		}
	}
	if calls.Load() != 1 {
		t.Fatal("repeated provider call")
	}
}

func TestIndependentChildBudgetFailsBeforeChildDispatch(t *testing.T) {
	e := New(t.TempDir())
	var parentCalls, childCalls atomic.Int32
	factory := func() *agent.Agent {
		return must.Get(agent.New(agent.Config{SystemPrompt: "parent", Provider: stagedProvider{&parentCalls, agenttest.ToolCallResponse("child-call", "delegate_to_child", map[string]any{"task": "go"})}, Budget: types.NewBudget(types.BudgetPolicy{MaxRequests: 10}), SubAgents: []agent.SubAgentDef{{Name: "child", Provider: stagedProvider{&childCalls, agenttest.TextResponse("done")}, Options: []agent.Option{agent.WithBudget(types.NewBudget(types.BudgetPolicy{MaxRequests: 5}))}}}}))
	}
	_, err := e.Run(context.Background(), "separate", "v1", factory, []types.Message{types.UserMsg(types.Text("go"))})
	if err == nil || childCalls.Load() != 0 {
		t.Fatalf("independent child dispatched: %d, err=%v", childCalls.Load(), err)
	}
}

func TestIdempotentAttemptRepeats(t *testing.T) {
	e := New(t.TempDir())
	path, release, err := e.acquire("run")
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	r := &runner{path: path, state: State{Version: 1, RunID: "run", Revision: "v1", Steps: map[string]Step{}, Interrupts: map[string]Interrupt{}}}
	ctx := types.WithIdempotentStep(context.Background())
	if _, err := r.RunStep(ctx, "put", func(context.Context) (types.StepResult, error) { panic("crash mid-call") }); err == nil {
		t.Fatal("panic hidden")
	}
	res, err := r.RunStep(ctx, "put", func(context.Context) (types.StepResult, error) {
		return types.StepResult{Kind: types.StepKindTool, ToolResult: "stored"}, nil
	})
	if err != nil || res.ToolResult != "stored" {
		t.Fatalf("idempotent step not repeated: %v %+v", err, res)
	}
	if !r.state.Steps["put"].Idempotent || r.state.Steps["put"].Status != statusCompleted {
		t.Fatalf("step = %+v", r.state.Steps["put"])
	}
}

// grantProvider asks for one write, then for a second write next to a
// destructive call, then answers.
type grantProvider struct{}

func (grantProvider) Stream(_ context.Context, req types.Request) (<-chan types.Delta, error) {
	m := req.Messages
	out := make(chan types.Delta, 20)
	var deltas []types.Delta
	switch {
	case len(m.All()) <= 2:
		deltas = agenttest.ToolCallResponse("c1", "write", map[string]any{"v": "1"})
	case len(m.All()) <= 4:
		deltas = append(agenttest.ToolCallResponse("c2", "write", map[string]any{"v": "2"}),
			agenttest.ToolCallResponse("c3", "drop", nil)...)
	default:
		deltas = agenttest.TextResponse("done")
	}
	re := agenttest.Reindexer()
	for _, d := range deltas {
		out <- re(d)
	}
	close(out)
	return out, nil
}

func TestGrantVerdictReplaysAfterExpiry(t *testing.T) {
	ctx := context.Background()
	engine := New(t.TempDir())
	start := time.Now()
	var now atomic.Int64
	now.Store(start.UnixNano())
	var writes, drops atomic.Int32
	write := &types.ToolFunc{Def: types.ToolDef{Name: "write", Capability: types.ToolCapabilityWrite}, Fn: func(context.Context, map[string]any) (string, error) {
		writes.Add(1)
		return "written", nil
	}}
	drop := &types.ToolFunc{Def: types.ToolDef{Name: "drop", Capability: types.ToolCapabilityDestructive}, Fn: func(context.Context, map[string]any) (string, error) {
		drops.Add(1)
		return "dropped", nil
	}}
	factory := func() *agent.Agent {
		return must.Get(agent.New(agent.Config{Provider: grantProvider{}, Tools: types.NewToolRegistry(write, drop), MaxParallelTools: 1},
			agent.WithApprovalPolicy(agent.ApprovalPolicy{RiskDefaults: true, Now: func() time.Time { return time.Unix(0, now.Load()) }})))
	}
	input := []types.Message{types.UserMsg(types.Text("go"))}
	if _, err := engine.Run(ctx, "run", "v1", factory, input); !errors.Is(err, types.ErrSuspended) {
		t.Fatal(err)
	}
	grant := &types.GrantRequest{Scope: types.GrantTool, ExpiresAt: start.Add(time.Hour)}
	if err := engine.Decide("run", "v1", "gate/c1", "k1", types.ApprovalDecision{Approved: true, Approver: "ops", Grant: grant}); err != nil {
		t.Fatal(err)
	}
	// The grant approves c2 without asking; the destructive c3 still asks.
	if _, err := engine.Run(ctx, "run", "v1", factory, input); !errors.Is(err, types.ErrSuspended) {
		t.Fatal(err)
	}
	if writes.Load() != 2 || drops.Load() != 0 {
		t.Fatalf("writes=%d drops=%d", writes.Load(), drops.Load())
	}
	state, err := engine.Inspect("run")
	if err != nil {
		t.Fatal(err)
	}
	if _, asked := state.Interrupts["gate/c2"]; asked {
		t.Fatal("the grant did not cover c2")
	}
	// The grant has expired by the time the run resumes. The replay must
	// still reach the recorded verdict for c2 instead of asking again.
	now.Store(start.Add(2 * time.Hour).UnixNano())
	if err := engine.Decide("run", "v1", "gate/c3", "k3", types.ApprovalDecision{Approved: true}); err != nil {
		t.Fatal(err)
	}
	result, err := engine.Run(ctx, "run", "v1", factory, input)
	if err != nil || result == nil {
		t.Fatalf("%v %v", result, err)
	}
	if writes.Load() != 2 || drops.Load() != 1 {
		t.Fatalf("writes=%d drops=%d", writes.Load(), drops.Load())
	}
	state, err = engine.Inspect("run")
	if err != nil {
		t.Fatal(err)
	}
	if _, asked := state.Interrupts["gate/c2"]; asked {
		t.Fatal("replay asked about c2 again")
	}
	if _, ok := state.Steps["approval-gate-c2"]; !ok {
		t.Fatalf("verdict not recorded: %v", state.Steps)
	}
}
