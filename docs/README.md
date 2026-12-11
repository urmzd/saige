# Build agents with the Humagen SDK

<img class="humagen-mascot" src="assets/humagen-mascot.webp" alt="The Humagen SDK’s graphite robot mascot with a moss-green frame" width="560" height="560">

The Humagen SDK lets you build agents in Go with typed tools, memory, and evaluations.

Start with one tool call. A local emulator runs the example without an API key.

[Run the example](#run-the-example){ .md-button .md-button--primary } [Browse guides](#choose-a-guide){ .quickstart-guides }

## Run the example

Install Go 1.26.11 or newer. Clone the repository and run the offline example.

```sh
git clone https://github.com/urmzd/humagen-sdk.git
cd humagen-sdk
go run ./examples/quickstart/offline
```

![The terminal shows the question, the weather tool call, its result, and the answer](assets/agent-basic.png){ .humagen-demo }

The tool returns fixture weather for Lisbon. The emulator reads the tool result and uses it to answer.

## Follow the call

1. **Register the tool.** `agent.Func` derives a schema from the Go input type. `types.NewToolRegistry` exposes the function to the agent.
2. **Run one turn.** The emulator requests `weather` with a city. The agent calls the function and returns the result to the emulator.
3. **Read the answer.** `agent.CollectText` drains the stream and returns the final text.

[Read the offline example](https://github.com/urmzd/humagen-sdk/blob/main/examples/quickstart/offline/main.go) · [Define a typed tool](guides/func-tools.md)

## Choose a guide

| I want to | Start here |
| --- | --- |
| Build an agent with my model | [Run the model-backed example](https://github.com/urmzd/humagen-sdk/blob/main/examples/quickstart/tool/main.go) and [configure a model preset](reference/catalog.md). |
| Run agents with other tools | [Define an agent](guides/agent-definitions.md) and run it in another harness with the [Humagen CLI](https://github.com/urmzd/humagen-cli). |
| Check and operate agents | [Inspect a run](guides/observability.md) and [set approval rules](guides/approval-policy.md). |

[Browse all guides and decisions](guide-index.md)
