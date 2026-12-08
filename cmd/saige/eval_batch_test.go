package main

import (
	"context"
	"testing"

	"github.com/urmzd/humagen-sdk/agent/batch"
	"github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/eval/harness"
	"github.com/urmzd/humagen-sdk/internal/must"
)

type nopProvider struct{}

func (nopProvider) Stream(_ context.Context, _ types.Request) (<-chan types.Delta, error) {
	ch := make(chan types.Delta)
	close(ch)
	return ch, nil
}

func TestApplyEvalBatch(t *testing.T) {
	if err := applyEvalBatch(&harness.Client{}, must.Get(harness.New(harness.Config{Client: &harness.Client{}})), 3, "", "s"); err == nil {
		t.Fatal("--batch accepted the OpenAI-compatible HTTP transport")
	}
	client := harness.NewProviderClient(nopProvider{})
	runner := must.Get(harness.New(harness.Config{Client: &harness.Client{}, Concurrency: 1}))
	if err := applyEvalBatch(client, runner, 3, t.TempDir(), "suite"); err != nil {
		t.Fatal(err)
	}
	if _, ok := client.Provider.(*batch.Coalescer); !ok {
		t.Fatalf("provider = %T, want a coalescer", client.Provider)
	}
	if runner.Concurrency != 3 {
		t.Fatalf("concurrency = %d, want every script at once", runner.Concurrency)
	}
	cmd := newEvalRunCmd(context.Background())
	for _, name := range []string{"batch", "batch-store"} {
		if cmd.Flags().Lookup(name) == nil {
			t.Fatalf("flag --%s missing", name)
		}
	}
}
