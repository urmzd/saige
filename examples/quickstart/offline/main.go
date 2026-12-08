// The offline example runs a typed tool with an emulator and fixture data.
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/urmzd/humagen-sdk/agent"
	"github.com/urmzd/humagen-sdk/agent/agenttest"
	"github.com/urmzd/humagen-sdk/agent/types"
)

type weatherInput struct {
	City string `json:"city" enum:"Lisbon"`
}

func main() {
	weather := agent.Func("weather", "Read the sample weather report",
		func(_ agent.RunContext[agent.NoDeps], input weatherInput) (string, error) {
			result := "sunny in " + input.City
			fmt.Printf("Tool      weather(city=%q)\n", input.City)
			fmt.Printf("Result    %s\n", result)
			return result, nil
		})

	model := agenttest.NewToolCallEmulator(agenttest.EmulatorConfig{})
	a, err := agent.New(agent.Config{
		Provider: model,
		Tools:    types.NewToolRegistry(weather),
	})
	if err != nil {
		log.Fatal(err)
	}
	const question = "What is the weather in Lisbon?"
	fmt.Println("Question ", question)
	answer, err := agent.CollectText(a.Prompt(context.Background(), question))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("Answer   ", answer)
}
