package native_test

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/urmzd/humagen-sdk/agent/agenttest"
	saigeotel "github.com/urmzd/humagen-sdk/agent/otel"
	types "github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/orchestration/turn"
	"github.com/urmzd/humagen-sdk/orchestration/turn/native"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

type budgetTracerProvider struct {
	noop.TracerProvider
	tracer trace.Tracer
}

func (p budgetTracerProvider) Tracer(string, ...trace.TracerOption) trace.Tracer { return p.tracer }

type budgetTracer struct {
	noop.Tracer
	started atomic.Int64
}

func (t *budgetTracer) Start(ctx context.Context, name string, opts ...trace.SpanStartOption) (context.Context, trace.Span) {
	t.started.Add(1)
	return t.Tracer.Start(ctx, name, opts...)
}

func TestTurnBudgetPreventsAnotherProviderRequest(t *testing.T) {
	p := &agenttest.ScriptedProvider{Responses: [][]types.Delta{
		append(agenttest.ToolCallResponse("c1", "unavailable", map[string]any{}), types.UsageDelta{PromptTokens: 1, CompletionTokens: 1, TotalTokens: 2}), agenttest.TextResponse("must not run"),
	}}
	tracer := &budgetTracer{}
	r, err := native.New(offlineRevision(1, "Help."),
		native.WithProvider(native.ProviderOffline, func(native.Spec) (types.Provider, error) { return p, nil }),
		native.WithTracing(saigeotel.Config{TracerProvider: budgetTracerProvider{tracer: tracer}}),
	)
	if err != nil {
		t.Fatal(err)
	}
	result, err := r.Run(context.Background(), native.Turn{Text: "help", Budget: &turn.Budget{Requests: 1}}, nil)
	if err != nil || result.Stopped == nil {
		t.Fatalf("request ceiling: %+v %v", result, err)
	}
	if len(p.Calls) != 1 {
		t.Fatalf("made %d provider calls past cap", len(p.Calls))
	}
	if tracer.started.Load() < 2 {
		t.Fatal("expected spans for the agent and provider")
	}
}
