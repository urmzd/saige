// Package main demonstrates composing retry and fallback providers for
// resilient LLM calls. A primary adapter is wrapped with retry logic,
// then combined with a secondary adapter via fallback. If the primary
// fails after retries, the fallback adapter is tried automatically.
package main

import (
	"context"
	"fmt"
	"log"
	"time"

	agentsdk "github.com/urmzd/humagen-sdk/agent"
	"github.com/urmzd/humagen-sdk/agent/provider/fallback"
	"github.com/urmzd/humagen-sdk/agent/provider/ollama"
	"github.com/urmzd/humagen-sdk/agent/provider/retry"
	"github.com/urmzd/humagen-sdk/agent/types"
)

func main() {
	// Primary provider: llama3.2 with retry.
	primaryAdapter, err := ollama.New(ollama.Config{Host: "http://localhost:11434", Model: "llama3.2"})
	if err != nil {
		log.Fatal(err)
	}

	retryProvider, err := retry.New(primaryAdapter, retry.Config{
		MaxAttempts: 3,
		BaseDelay:   500 * time.Millisecond,
		MaxDelay:    5 * time.Second,
		Multiplier:  2.0,
	})
	if err != nil {
		log.Fatal(err)
	}

	// Secondary provider: different model as fallback.
	secondaryAdapter, err := ollama.New(ollama.Config{Host: "http://localhost:11434", Model: "mistral"})
	if err != nil {
		log.Fatal(err)
	}

	// Compose: retry the primary, then fall back to the secondary.
	composed, err := fallback.Of(retryProvider, secondaryAdapter)
	if err != nil {
		log.Fatal(err)
	}

	// Build agent with the composed provider.
	agent, err := agentsdk.New(agentsdk.Config{
		Name:         "resilient-agent",
		SystemPrompt: "You are a helpful assistant.",
		Provider:     composed,
	})
	if err != nil {
		log.Fatal(err)
	}

	// Invoke and stream the response.
	stream := agent.Invoke(context.Background(), []types.Message{
		types.UserMsg(types.Text("Explain the benefits of retry and fallback patterns in distributed systems.")),
	})

	for delta := range stream.Deltas() {
		switch d := delta.(type) {
		case types.PartDelta:
			fmt.Print(d.Text)
		case types.UsageDelta:
			fmt.Printf("\n[usage] prompt=%d completion=%d latency=%s\n",
				d.PromptTokens, d.CompletionTokens, d.Latency)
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
