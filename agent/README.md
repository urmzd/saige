# agent

Streaming-first AI agent framework: typed delta events, parallel tool execution, sub-agent delegation, human-in-the-loop markers, conversation tree persistence, and multi-provider resilience.

```go
import "github.com/urmzd/humagen-sdk/agent"
```

Full API reference: [pkg.go.dev/github.com/urmzd/humagen-sdk/agent](https://pkg.go.dev/github.com/urmzd/humagen-sdk/agent)

## Contents

- [Quick Start](#quick-start)
- [Provider Interface](#provider-interface)
- [Messages](#messages)
- [Deltas](#deltas)
- [Tools](#tools)
- [Sub-Agents](#sub-agents)
- [Markers (Human-in-the-Loop)](#markers-human-in-the-loop)
- [Structured Output](#structured-output)
- [Provider Resilience](#provider-resilience)
- [Compaction](#compaction)
- [Conversation Tree](#conversation-tree)
- [Feedback (RLHF)](#feedback-rlhf)
- [Media and conversion](#media-and-conversion)
- [TUI](#tui)
- [Testing](#testing)

## Quick Start

```go
import (
    "github.com/urmzd/humagen-sdk/agent"
    "github.com/urmzd/humagen-sdk/agent/types"
    "github.com/urmzd/humagen-sdk/agent/provider/ollama"
)

provider, err := ollama.New(ollama.Config{Host: "http://localhost:11434", Model: "qwen3.5:4b"})
if err != nil {
    return err
}
a, err := agent.New(agent.Config{
    Name:         "assistant",
    SystemPrompt: "You are a helpful assistant.",
    Provider:     provider,
    Tools:        types.NewToolRegistry(myTool),
},
    agent.WithMaxIter(20),
    agent.WithLogger(slog.Default()),
)
if err != nil {
    return err
}

stream := a.Invoke(ctx, []types.Message{types.UserMsg(types.Text("Hello!"))})
for delta := range stream.Deltas() {
    switch d := delta.(type) {
    case types.PartDelta:
        fmt.Print(d.Text)
    }
}
```

See [`examples/agent/`](../examples/agent/) for runnable programs covering every feature below.

## Provider Interface

The interface is named `Provider`, but each implementation is an **adapter**: a Go type that speaks one serving API. An adapter can target a model vendor's API (Anthropic, OpenAI, Google) or a local runtime such as Ollama, which serves open-weight models like qwen and gemma. Implement one method to add another backend:

```go
type Provider interface {
    Stream(ctx context.Context, req Request) (<-chan Delta, error)
}
```

**Built-in adapters:**

| Adapter for | Serving API | Package | Structured Output | Native media input | Embedder |
|-------------|-------------|---------|:-:|:-:|:-:|
| Ollama (local runtime) | Ollama native API | `agent/provider/ollama` | yes | JPEG, PNG (inline) | yes |
| OpenAI (vendor) | Chat Completions, Responses | `agent/provider/openai` | yes | Images, PDF, WAV and MP3 audio (Chat); images and documents (Responses) | yes |
| Anthropic (vendor) | Messages | `agent/provider/anthropic` | yes | JPEG, PNG, GIF, WebP, PDF, plain text | no |
| Google (vendor) | Gemini API, Vertex AI | `agent/provider/google` | yes | Images, audio, video, PDF, text | yes |

What a given model takes, with its limits and locators, is declared per offering in the [catalog](../docs/reference/catalog.md); media it cannot take is rejected or converted by the [conversion policy](../docs/guides/modality-conversion.md). See [parts](../docs/guides/parts.md) for how to send each modality.

The OpenAI package has two adapters. `openai.New` uses Chat Completions, and `openai.NewResponses` uses the Responses API. The Responses adapter takes the same options, sends each request statelessly (`store: false`), and rejects seed, stop sequences, and the frequency and presence penalties, which that API does not have.

> **Note:** Anthropic does not offer an embedding API. When Anthropic serves the chat model
> and you use RAG or Knowledge Graph features, supply a separate embedder from another
> vendor or from Ollama. In the CLI: `--provider anthropic` with an additional API key set
> (e.g. `OPENAI_API_KEY`). In Go code: construct the Anthropic adapter for `Provider`
> and a separate OpenAI/Google/Ollama adapter for the `Embedder`.

### Ollama generation options

Ollama applies the daemon's own defaults unless a request says otherwise, and
the default context window is small enough that long prompts are truncated
silently. Set it explicitly when prompts are large:

```go
client, err := ollama.NewClient(ollama.Config{Host: "http://localhost:11434", Model: "qwen3.5:9b"},
    ollama.WithChatOptions(ollama.Options{NumCtx: 16384, Temperature: 0.4}),
)
if err != nil {
    return err
}
provider, err := ollama.New(ollama.Config{Client: client})
```

| Option | Effect |
|--------|--------|
| `WithChatOptions(any)` | Sets the `options` object on chat requests (`num_ctx`, `temperature`, `num_predict`, `top_p`, `seed`, `stop`). Accepts `ollama.Options` or any value that marshals to ollama's shape. |
| `WithThink(bool)` | Turns a reasoning model's thinking phase on or off. Unset leaves the model's own default. |
| `WithHTTPClient(*http.Client)` | Replaces the transport, for custom timeouts or proxies. |

A request with a response schema (sent as Ollama's `format`) disables thinking
automatically unless `WithThink` says otherwise. The format grammar constrains every token the model emits, so a
reasoning model left to think produces grammar-shaped reasoning and returns no
usable content.

Reasoning content arrives as a thinking part (`PartStart` with `KindThinking`,
then `PartDelta.Thinking`), always closed before any text or tool-call part
opens.

## Messages

Three roles. Each message is an ordered list of typed parts, and the role seals which part kinds it may hold. Tool results are parts, not a separate role. See [parts](../docs/guides/parts.md) for every kind, media sources, part deltas and the wire format.

| Type | Role | Parts |
|------|------|-------|
| `SystemMessage` | system | `TextPart`, `ToolResultPart`, metadata parts (`ConfigPart`, `RoutePart`, ...) |
| `UserMessage` | user | `TextPart`, `ToolResultPart`, media parts (`ImagePart`, `AudioPart`, `VideoPart`, `DocumentPart`, `FilePart`), `ConfigPart`, `SteerPart`, `StopPart`, `FeedbackPart` |
| `AssistantMessage` | assistant | `TextPart`, `ThinkingPart`, `ToolCallPart`, `ServerToolCallPart`, `ServerToolResultPart`, `CitationPart`, `RefusalPart`, generated media (`ImageOutPart`, `AudioOutPart`, `VideoOutPart`) |

Build messages with `types.SystemMsg`, `types.UserMsg`, `types.AssistantMsg`, `types.ToolResults` and `types.UserToolResults`, for example `types.UserMsg(types.Text("Describe this"), types.Image(types.Bytes(types.MediaPNG, png)))`.

`ToolResultPart` carries an `IsError` field that signals whether the text represents an error or a successful result. This distinction is preserved through to the LLM: Anthropic passes it natively, Google uses an `error` key in the function response, and OpenAI/Ollama prefix the text with `[TOOL ERROR]`.

## Deltas

The main delta types, by category: LLM-side, execution-side, marker, feedback, metadata and terminal.

| Type | Category | Purpose |
|------|----------|---------|
| `PartStart` | LLM | A text, thinking, tool-call or media part opened at `Index` |
| `PartDelta` | LLM | A chunk of an open part: text, thinking, signature, arguments or data |
| `PartEnd` | LLM | A part closed; a tool call's carries the complete `ToolCallPart` |
| `ToolExecStartDelta` | Execution | Tool began executing |
| `ToolExecDelta` | Execution | Streaming delta from tool/sub-agent |
| `ToolExecEndDelta` | Execution | Tool finished |
| `MarkerDelta` | Marker | Tool gated pending approval |
| `FeedbackDelta` | Feedback | RLHF rating recorded on a node |
| `UsageDelta` | Metadata | Token usage + wall-clock timing |
| `ErrorDelta` | Terminal | Provider or tool error |
| `DoneDelta` | Terminal | Stream complete |

## Tools

```go
tool := &types.ToolFunc{
    Def: types.ToolDef{
        Name:        "greet",
        Description: "Greet a person",
        Parameters: types.ParameterSchema{
            Type:     "object",
            Required: []string{"name"},
            Properties: map[string]types.PropertyDef{
                "name": {Type: "string", Description: "Person's name"},
            },
        },
    },
    Fn: func(ctx context.Context, args map[string]any) (string, error) {
        return fmt.Sprintf("Hello, %s!", args["name"]), nil
    },
}
```

`agent.Func` builds the same kind of tool from a typed function. The schema
comes from the input struct, arguments are decoded strictly, and the function
receives typed dependencies in a `RunContext`. See
[typed function tools](../docs/guides/func-tools.md).

```go
greet := agent.Func("greet", "Greet a person",
    func(rc agent.RunContext[agent.NoDeps], in struct {
        Name string `json:"name" description:"Person's name"`
    }) (string, error) {
        return "Hello, " + in.Name + "!", nil
    })
```

When the LLM requests multiple tool calls in one turn, they run concurrently on
the same tool instances. Every `Tool`, `ToolGate`, result policy and result sink
must therefore be safe for concurrent use, unless the agent uses
`WithSequentialTools`. An `Agent` is safe for concurrent use by runs on
different branches, but one run holds a branch at a time: a second `Invoke` or
`Continue` on a busy branch fails with `agent.ErrRunActive`. Use
`Agent.Submit` to queue or steer input into the active run instead.

`stream.Stop(agent.StopRequest{Reason: "Stopped by a user"})` ends a run early
and wraps the turn up: the text produced so far is kept, open tool calls get a
result that says they were stopped, and the reason is recorded, so the next
message continues from there. The run reports `types.StoppedDelta` and `Wait`
returns nil. `stream.Cancel()` abandons the run instead. See
[Stop a run and keep the turn](../docs/architecture/orchestration-policies.md#stop-a-run-and-keep-the-turn).

Tools that share mutable state, or whose contract depends on call order, need a
total order instead. `agent.WithSequentialTools()` runs the calls one at a time,
in the order the model requested them:

```go
a, err := agent.New(cfg, agent.WithSequentialTools())
if err != nil {
    return err
}
```

It is sugar for `agent.WithMaxParallelTools(1)`. A larger cap bounds regular tool
execution without ordering it. Approval waits do not hold those execution slots.
Delegated children apply their own inherited limits; the parent cap is not a global worker limit.
Durable runners execute serially unless they implement `ConcurrentStepRunner`.

For saved approvals and process recovery, use [durable execution](../docs/architecture/durable-execution.md): the local engine on one machine, or the workflow engine on Postgres.
Both engines save requests before suspension and preserve completed results during replay.

## Sub-Agents

Sub-agents are registered as tools and execute within parallel tool dispatch. Their deltas are forwarded through the parent's stream. **Sub-agents are stateless**: a fresh agent is constructed for each delegation, so conversation history is not preserved between calls. This is intentional. Sub-agents are task executors, not persistent conversational partners.

```go
a, err := agent.New(agent.Config{
    Provider: adapter,
    SubAgents: []agent.SubAgentDef{
        {
            Name:         "researcher",
            Description:  "Searches the web for information",
            SystemPrompt: "You are a research assistant.",
            Provider:     adapter,
            Tools:        types.NewToolRegistry(searchTool),
            Timeout:      2 * time.Minute, // bounds the whole delegated run
        },
    },
})
if err != nil {
    return err
}
```

`SubAgentDef.Timeout` bounds the whole delegated run, apart from time spent
waiting for approvals. The child's own `LLMTimeout` and `ToolTimeout` still
apply per call; the parent's `ToolTimeout` does not cover a delegation.

`SubAgentDef.Mode` picks how the child runs:

| Mode | Tool | Behavior |
|------|------|----------|
| `SubAgentDelegate` (default) | `delegate_to_<name>` | The parent's tool call waits for the child's answer |
| `SubAgentSpawn` | `spawn_<name>` | Starts the child in the background and returns a handle; `await_subagent`, `send_subagent`, `cancel_subagent`, `list_subagents`, `search_subagent` and `read_subagent` manage it |

`SubAgentDef.Context` picks what the child starts with: `ContextTaskOnly`
(default, the task alone), `ContextFork` (the parent's branch up to the
delegating turn, without thinking parts), or `ContextFiltered` (the messages
`ContextFilter` selects from that history).

Register `agent.ClarificationTool()` to give the model an `ask_user` tool. Its
question reaches the consumer as an interrupt, like an approval, and the answer
is the tool result.

## Markers (Human-in-the-Loop)

Gate tool execution pending consumer approval:

```go
safeTool := types.WithMarkers(myTool,
    types.Marker{Kind: "human_approval", Message: "This modifies production data."},
)

// Consumer resolves; the error reports a marker that is unknown, expired or
// already answered:
err := stream.ResolveMarkerErr(d.ToolCallID, agent.Resolution{Approved: approved})
```

`agent.WithInterruptExpiry(ttl, policy)` bounds how long a decision may wait.
An expired approval is denied by default (`types.InterruptExpireDeny`);
`InterruptExpireFail` stops the run and `InterruptExpireEscalate` asks the
caller one level up.

A stream produced in another process can be consumed the same way.
`types.MarshalDelta` and `types.UnmarshalDelta` encode each delta as a
versioned wire envelope, and `agent.NewRemoteStream(deltas, wait, cancel,
resolve)` wraps the decoded deltas in an `EventStream`, forwarding
`ResolveMarkerErr` calls through `resolve`.

## Structured Output

Constrain LLM responses to a JSON schema:

```go
schema := types.SchemaFrom[MyResponse]()
a, err := agent.New(agent.Config{
    Provider: adapter,
}, agent.WithResponseSchema(schema))
if err != nil {
    return err
}
```

Without tools every turn is sent with the schema. With tools, turns are sent
with the tools and without the schema, since most providers cannot combine
them; when a turn ends without tool calls and its text does not already
satisfy the schema, the loop asks once more with the schema and no tools, and
that reply is the final answer. A provider that cannot enforce a schema fails
the run with `types.ErrInvalidModelConfig`, also behind retry, fallback and
tracing decorators. The schema is never dropped.

`agent.Config.ServerTools` (`WithServerTools`) is informational: the loop
neither sends nor validates it. Enable provider-run tools on the adapter with
`anthropic.WithServerTools` or `google.WithServerTools`.

## Provider Resilience

```go
import (
    "github.com/urmzd/humagen-sdk/agent/provider/retry"
    "github.com/urmzd/humagen-sdk/agent/provider/fallback"
)

first, err := retry.New(primary, retry.DefaultConfig())
if err != nil {
    return err
}
second, err := retry.New(backup, retry.DefaultConfig())
if err != nil {
    return err
}
provider, err := fallback.Of(first, second)
if err != nil {
    return err
}
```

To fall back only on some failures, name them: `fallback.Rule(fallback.OnRateLimit, fallback.OnUnavailable)` returns the predicate for `fallback.WithFallbackOn`.
The names (`any`, `auth`, `content_filter`, `context_length`, `rate_limit`, `transient`, `unavailable`, listed by `fallback.Conditions`) are the ones a configuration writes.
A named class narrows `DefaultFallbackOn` and never widens it, and an unknown name is an error wrapping `types.ErrInvalidConfig`.

## Compaction

Data-driven context management:

| Strategy | Behavior |
|----------|----------|
| `CompactNone` | No compaction |
| `CompactSlidingWindow` | Keep system prompt + last N messages |
| `CompactSummarize` | Summarize older messages via the provider |
| `CompactClearToolResults` | Replace older tool results with a stub |
| `CompactKeepRecent` | Keep the system prompt, the task and the last N turns |
| `CompactSummary` | Keep the last N turns and a system-role summary of the rest |
| `CompactRelevantPlusSummary` | Also keep the K older spans most relevant to the latest user turn (BM25) |
| `CompactChain` | Apply strategies in order until the history fits `TargetTokens` |

Every compaction streams a `CompactionDelta` and records a `CompactionPart` on its new branch. See [context management](../docs/guides/context-management.md).

## Conversation Tree

Persistent branching conversation graph with checkpoints, rewind, and archive. All mutation methods (`AddChild`, `Branch`, `UpdateUserMessage`, `AddFeedback`) accept a `context.Context` for cancellation, deadlines, and tracing, including WAL writes:

```go
tr := a.Tree()
tr.AddChild(ctx, parentID, msg)
tr.Branch(ctx, nodeID, "experiment", msg)
tr.UpdateUserMessage(ctx, nodeID, newMsg)
tr.Checkpoint(branchID, "before-refactor")
tr.Rewind(checkpointID)
```

## Feedback (RLHF)

Attach positive/negative ratings and comments to any node in the conversation tree. Feedback is stored as permanent leaf nodes branching off the target: never sent to the LLM, available for post-analysis and training.

```go
// Rate an assistant response.
tip, _ := a.Tree().Tip(a.Tree().Active())
a.Feedback(ctx, tip.ID, types.RatingPositive, "Clear and helpful")
a.Feedback(ctx, tip.ID, types.RatingNegative, "Too verbose")

// Collect all feedback across the tree.
for _, entry := range a.FeedbackSummary() {
    fmt.Printf("node=%s rating=%d comment=%q\n",
        entry.TargetNodeID, entry.Rating, entry.Comment)
}
```

Feedback nodes have `NodeFeedback` state. They cannot have children added, forming dead-end branches that do not interfere with the conversation flow. During `Replay`, feedback emits `FeedbackDelta` for consumers that track ratings.

## Media and conversion

Resolvers fetch media bytes by URI scheme. A part the serving model cannot take natively is rejected unless the conversion policy permits an action for its modality (see [Modality conversion](../docs/guides/modality-conversion.md)):

```go
a, err := agent.New(agent.Config{
    Provider: adapter,
},
    agent.WithResolvers(map[string]types.Resolver{
        "file": myFileResolver,
        "s3":   myS3Resolver,
    }),
    agent.WithConversion(types.ConversionPolicy{
        Dial: types.ModalityDial{Per: map[types.Modality][]types.ModalityAction{
            types.ModalityDocument: {types.ActExtract, types.ActOmit},
            types.ModalityAudio:    {types.ActTranscribe},
        }},
        Converters: []types.Converter{convert.Documents(), convert.Transcribe(gemini)},
    }),
)
if err != nil {
    return err
}
```

## TUI

Three modes for streaming agent interaction:

```go
import "github.com/urmzd/humagen-sdk/agent/tui"

// Non-interactive (works in pipes/CI)
result := tui.StreamVerbose(header, stream.Deltas(), os.Stdout)

// Interactive single-stream (bubbletea); quitting early cancels the run
model := tui.NewStreamModel(header, stream.Deltas()).WithCancel(stream.Cancel)
tea.NewProgram(model).Run()

// Multi-turn conversation loop (reads input, resolves markers, loops until /quit)
runner := &tui.Runner{Title: "My Agent"}
runner.Run(ctx, myAgent)
```

In the runner, Enter queues a message for the active run, Ctrl-J or Alt-Enter
steers it at the next safe point, Esc stops the run, Ctrl-C twice quits, and
`/continue` resumes a turn that was stopped or cut short. `*tui.JSONOutput`
writes one wire envelope per line.

## Testing

```go
import "github.com/urmzd/humagen-sdk/agent/agenttest"

provider := &agenttest.ScriptedProvider{
    Responses: [][]types.Delta{
        agenttest.ToolCallResponse("id-1", "greet", map[string]any{"name": "Alice"}),
        agenttest.TextResponse("Hello, Alice!"),
    },
}
```

Pick the test model by what the reply depends on:

| Model | Use it when |
|-------|-------------|
| `ScriptedProvider` | The turns are known in advance |
| `FunctionModel` | The reply depends on the request: the messages, the offered tools, the options, the dial report or the response schema |
| `NewToolCallEmulator` | You test tool plumbing (schemas, decoding, gates, markers, results) and any schema-valid arguments will do |

### FunctionModel

`FunctionModel` calls a Go function for every request. The function sees the messages, the tools, and an `agenttest.Request` with the call index, the options the caller sent, the effective options after the model's configured `Options` and the dials are applied, the `DialReport`, and the response schema. It returns an `agenttest.Response`: thinking, text (whole or in chunks), tool calls, usage, a finish reason, extra deltas, or a mid-stream error. An error returned by the function fails the call before anything streams.

```go
model := &agenttest.FunctionModel{
    Fn: func(ctx context.Context, msgs []types.Message, tools []types.ToolDef, req agenttest.Request) (agenttest.Response, error) {
        if req.Schema != nil {
            return agenttest.Response{Text: `{"city": "Paris"}`}, nil
        }
        if len(tools) > 0 && req.Index == 0 {
            return agenttest.Response{ToolCalls: []types.ToolCallPart{
                {Name: "greet", Arguments: map[string]any{"name": "Ada"}},
            }}, nil
        }
        return agenttest.Response{
            TextChunks:   []string{"Hello, ", "Ada!"},
            Usage:        &types.UsageDelta{PromptTokens: 12, CompletionTokens: 4},
            FinishReason: "stop",
        }, nil
    },
}
```

It implements `OptionsProvider`, `StructuredOutputProvider`, `CapabilityReporter`, `OptionsReporter`, `NamedProvider` and `ModelProvider`, so a tool choice, a response schema and dials reach it as they reach a real adapter. `Requests()` returns every call.

Capabilities come from `Caps`, then from the catalog row `CatalogModel` names, then `agenttest.DefaultCapabilities()`: a model that streams, calls tools, accepts a tool choice and enforces a schema natively. With `Caps` or `CatalogModel` set, each request is checked against the declaration before the function runs, as an adapter does. A model declared without tools, for example, refuses a request that offers them with `types.ErrInvalidModelConfig`:

```go
model := &agenttest.FunctionModel{CatalogModel: "anthropic/claude-haiku-4-5", Fn: fn}
```

### Tool-call emulator

`NewToolCallEmulator` returns a `FunctionModel` that calls tools without an LLM. On each tool-calling turn it calls the offered tools with arguments that `agenttest.FakeArguments` builds from each tool's `ParameterSchema`, then it answers with one `name: result` line per tool result. The output depends only on the request, so the run is deterministic.

```go
model := agenttest.NewToolCallEmulator(agenttest.EmulatorConfig{
    Tools:  []string{"search"}, // empty calls every offered tool
    Rounds: 2,                  // tool-calling turns before the answer
})
a, err := agent.New(agent.Config{Provider: model, Tools: registry})
if err != nil {
    return err
}
text, err := agent.CollectText(a.Invoke(ctx, []types.Message{types.UserMsg(types.Text("go"))}))
```

A fake argument is the property's default, then its first enum value, then a fixed sample for its type. `RequiredOnly` leaves optional properties out. The emulator honors the tool choice (`none` answers at once, a named choice calls only that tool), and a call with a response schema gets `FakeValue` JSON for the schema. Set `Caps` or `CatalogModel` on the returned model to test capability checks.

## Related

- [`agent/eval`](eval/): stream timing and tool-call scorers for the [eval framework](../eval/README.md)
- [Root README](../README.md): project overview and installation
