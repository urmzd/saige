// Package main demonstrates concurrent sub-agent execution. A parent
// "coordinator" agent delegates to two specialist sub-agents: a researcher
// and a fact-checker: in parallel. When the LLM returns multiple
// delegate_to_ tool calls in one response, the SDK executes them
// concurrently via goroutines.
package main

import (
	"context"
	"fmt"
	"log"
	"sync/atomic"
	"time"

	agentsdk "github.com/urmzd/humagen-sdk/agent"
	"github.com/urmzd/humagen-sdk/agent/provider/ollama"
	"github.com/urmzd/humagen-sdk/agent/types"
)

func main() {
	adapter, err := ollama.New(ollama.Config{Host: "http://localhost:11434", Model: "llama3.2"})
	if err != nil {
		log.Fatal(err)
	}

	// Track concurrent execution with an atomic counter.
	var running int32

	// Mock search tool for the researcher.
	searchTool := &types.ToolFunc{
		Def: types.ToolDef{
			Name:        "search",
			Description: "Search the web for information on a topic",
			Parameters: types.ParameterSchema{
				Type:     "object",
				Required: []string{"query"},
				Properties: map[string]types.PropertyDef{
					"query": {Type: "string", Description: "Search query"},
				},
			},
		},
		Fn: func(ctx context.Context, args map[string]any) (string, error) {
			query, _ := args["query"].(string)
			n := atomic.AddInt32(&running, 1)
			fmt.Printf("  [search] started (concurrent tasks: %d)\n", n)
			time.Sleep(500 * time.Millisecond) // simulate latency
			atomic.AddInt32(&running, -1)
			return fmt.Sprintf("Results for %q: Go 1.24 adds generic type aliases, "+
				"improved range-over-func iterators, and Swiss Tables map implementation.", query), nil
		},
	}

	// Mock verify tool for the fact-checker.
	verifyTool := &types.ToolFunc{
		Def: types.ToolDef{
			Name:        "verify",
			Description: "Verify a factual claim",
			Parameters: types.ParameterSchema{
				Type:     "object",
				Required: []string{"claim"},
				Properties: map[string]types.PropertyDef{
					"claim": {Type: "string", Description: "The claim to verify"},
				},
			},
		},
		Fn: func(ctx context.Context, args map[string]any) (string, error) {
			claim, _ := args["claim"].(string)
			n := atomic.AddInt32(&running, 1)
			fmt.Printf("  [verify] started (concurrent tasks: %d)\n", n)
			time.Sleep(500 * time.Millisecond) // simulate latency
			atomic.AddInt32(&running, -1)
			return fmt.Sprintf("Verified: %q is accurate according to official Go release notes.", claim), nil
		},
	}

	agent, err := agentsdk.New(agentsdk.Config{
		Name: "coordinator",
		SystemPrompt: `You coordinate research and fact-checking tasks.
You have two specialists available:
- researcher: searches for information
- fact_checker: verifies factual claims

IMPORTANT: Always delegate to BOTH specialists at the same time by calling
delegate_to_researcher AND delegate_to_fact_checker in the same response.
This allows them to work concurrently.`,
		Provider: adapter,
		SubAgents: []agentsdk.SubAgentDef{
			{
				Name:         "researcher",
				Description:  "A research specialist that searches for information on topics",
				SystemPrompt: "You are a research assistant. Use the search tool to find information. Be concise.",
				Provider:     adapter,
				Tools:        types.NewToolRegistry(searchTool),
			},
			{
				Name:         "fact_checker",
				Description:  "A fact-checking specialist that verifies claims for accuracy",
				SystemPrompt: "You are a fact-checker. Use the verify tool to check claims. Be concise.",
				Provider:     adapter,
				Tools:        types.NewToolRegistry(verifyTool),
			},
		},
	})
	if err != nil {
		log.Fatal(err)
	}

	stream := agent.Invoke(context.Background(), []types.Message{
		types.UserMsg(types.Text("Research the latest Go 1.24 features and verify that Go 1.24 introduced generic type aliases.")),
	})

	// Consume deltas, showing sub-agent attribution.
	for delta := range stream.Deltas() {
		switch d := delta.(type) {
		case types.PartDelta:
			fmt.Print(d.Text)
		case types.ToolExecStartDelta:
			fmt.Printf("\n[tool-start] %s (id=%s)\n", d.Name, d.ToolCallID)
		case types.ToolExecDelta:
			if inner, ok := d.Inner.(types.PartDelta); ok {
				fmt.Printf("  [sub-agent %s] %s", d.ToolCallID, inner.Text)
			}
		case types.ToolExecEndDelta:
			fmt.Printf("\n[tool-end] id=%s\n", d.ToolCallID)
		case types.ErrorDelta:
			log.Fatal(d.Error)
		case types.DoneDelta:
			fmt.Println()
		}
	}

	if err := stream.Wait(); err != nil {
		log.Fatal(err)
	}
}
