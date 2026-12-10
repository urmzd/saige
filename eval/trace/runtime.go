package evaltrace

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/orchestration/event"
	"github.com/urmzd/humagen-sdk/orchestration/turn"
	"github.com/urmzd/humagen-sdk/orchestration/turn/native"
)

// Names lists the recorded tool names in first appearance order.
func (t Trace) Names() []string {
	var names []string
	for _, step := range slices.Concat(t.Tools, t.Fixtures) {
		if !slices.Contains(names, step.Name) {
			names = append(names, step.Name)
		}
	}
	return names
}

// Runtime creates an isolated, single-turn evaluator. A fork supplies the
// recorded call/result prefix to the model and replays only unused fixtures.
func (t Trace) Runtime(opts ...native.Option) (turn.Runtime, error) {
	replay, err := NewReplay(t)
	if err != nil {
		return nil, err
	}
	var history []types.Message
	if t.IsFork() {
		for i, step := range t.Tools {
			var args map[string]any
			decoder := json.NewDecoder(bytes.NewReader(step.Arguments))
			decoder.UseNumber()
			if err := decoder.Decode(&args); err != nil {
				return nil, err
			}
			id := fmt.Sprintf("replay_%d", i+1)
			output := step.Result
			if step.Error != "" {
				if output != "" {
					output += "\n"
				}
				output += step.Error
			}
			history = append(history, types.AssistantMsg(types.ToolCallPart{ID: id, Name: step.Name, Arguments: args}), types.ToolResults(types.ToolResultPart{CallID: id, Parts: []types.ToolOutputPart{types.Text(output)}, IsError: step.Error != ""}))
		}
	}
	catalog := native.ToolsFunc(func(name string) (types.Tool, error) { return t.tool(name, replay) })
	engine := native.Runtime{Options: append(slices.Clone(opts), native.WithRecordedTools(catalog, history))}
	return turn.Func(func(ctx context.Context, def turn.Pinned, in turn.Input, emit func(context.Context, event.Body) error) (turn.Result, error) {
		out, err := engine.Turn(ctx, def, in, emit)
		if miss := replay.Error(); miss != nil {
			return out, miss
		}
		return out, err
	}), nil
}

// Run evaluates a local case using the supplied model and only its recorded
// tools and retrieval context. It needs no platform service or live tools.
func (c Case) Run(ctx context.Context, provider types.Provider, system string) (turn.Result, error) {
	if c.Trace == nil || provider == nil {
		return turn.Result{}, fmt.Errorf("%w: a case needs a trace and provider", ErrInvalid)
	}
	retriever, sources, err := c.ReplayRetrieval(nil)
	if err != nil {
		return turn.Result{}, err
	}
	engine, err := c.Trace.Runtime(native.WithRetriever(retriever), native.WithProvider("selected", func(native.Spec) (types.Provider, error) { return provider, nil }))
	if err != nil {
		return turn.Result{}, err
	}
	model := types.ProviderModel(provider)
	if model == "" {
		model = "selected"
	}
	spec := turn.Spec{Name: "trace", Provider: "selected", Model: model, SystemPrompt: system, Tools: c.Trace.Names(), Sources: sources}
	trigger := event.Envelope{Type: event.TypeMessagePosted, Data: event.MessagePosted{Request: event.Request{Text: c.Input}}}
	return engine.Turn(ctx, turn.Pinned{Name: spec.Name, Version: "1", Spec: spec}, turn.Input{Trigger: trigger}, func(context.Context, event.Body) error { return nil })
}
