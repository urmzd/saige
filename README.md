<p align="center">
  <h1 align="center">Humagen SDK</h1>
  <p align="center">
    A Go SDK for building agents with typed tools, memory, and evaluations.
    <br /><br />
    <a href="#quick-start">Quickstart</a>
    &middot;
    <a href="https://docs.urmzd.com/saige/">Documentation</a>
    &middot;
    <a href="https://pkg.go.dev/github.com/urmzd/humagen-sdk">Go Docs</a>
  </p>
</p>

<p align="center">
  <a href="https://github.com/urmzd/humagen-sdk/actions/workflows/ci.yml"><img src="https://github.com/urmzd/humagen-sdk/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://pkg.go.dev/github.com/urmzd/humagen-sdk"><img src="https://pkg.go.dev/badge/github.com/urmzd/humagen-sdk.svg" alt="Go Reference"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache%202.0-blue.svg" alt="License"></a>
</p>

<p align="center">
  <img src="docs/assets/agent-basic.png" alt="A Saige agent calls a typed weather tool and answers with its result" width="551">
</p>

The example above runs a typed tool with fixture data. It needs no API key.

| I want to | Start here |
| --- | --- |
| Run my first agent | [Run the offline example](https://docs.urmzd.com/saige/#run-the-example). |
| Build with my model | [Use a model preset](docs/reference/catalog.md) and [define a typed tool](docs/guides/func-tools.md). |
| Operate my agent | [Configure approvals](docs/guides/approval-policy.md) and [inspect a run](docs/guides/observability.md). |

## Contents

- [Features](#features)
- [Installation](#installation)
- [Quick Start](#quick-start)
- [Examples](#examples)
- [Usage](#usage)
- [Development](#development)
- [Documentation](#documentation)
- [Agent Skill](#agent-skill)
- [License](#license)

## Features

Build agents, supply their context and memory, and evaluate the results through shared Go interfaces.

- **Streaming agents** with typed message parts, parallel tool calls, sub-agents and handoffs. Use [typed Go functions](docs/guides/func-tools.md), [MCP tools](docs/guides/mcp-client.md) or the built-in [harness tools](docs/guides/harness-tools.md).
- **Model adapters and routing** for Anthropic, OpenAI, Google and local Ollama, with [catalog presets](docs/reference/catalog.md), retry, fallback and model-neutral [dials](docs/guides/dials.md).
- **Versioned agent definitions** loaded from Markdown, directories, HTTPS or Postgres. Share one definition across the CLI, HTTP server, MCP and [editor harnesses](docs/guides/harnesses.md). See [agent definitions](docs/guides/agent-definitions.md).
- **Harness profiles** define entry points and delegation for one or more agents in a [`<profile>.saige.yml` file](docs/guides/agent-definitions.md#harness-profiles).
- **Approvals and guardrails** for tool execution and model input/output, with [approval policies](docs/architecture/orchestration-policies.md) and [guardrails](docs/guides/guardrails.md).
- **Context and memory** through branching conversations, hybrid vector/BM25/graph retrieval, citations and approval-gated [long-term memory](docs/guides/memory.md). See [RAG](rag/README.md) and [knowledge graphs](rag/knowledge/README.md).
- **Durable execution** with resumable local or Postgres-backed runs, response caching and [batch jobs](docs/guides/batch.md). See [durable runs](docs/architecture/durable-execution.md).
- **Evals** with composable scorers, regression gates, comparisons, experiments and LLM judges. Run suites with `saige evals` or use the [Go API](eval/README.md).

## Installation

### Prerequisites

| Requirement | When |
| --- | --- |
| Go 1.26.11 or newer | Library use and `go install` |
| One of `ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, Vertex AI credentials (`GOOGLE_GENAI_USE_VERTEXAI=true` and `GOOGLE_CLOUD_PROJECT`) or `GOOGLE_API_KEY`, or a local [Ollama](https://ollama.com) | Model-backed agent calls and live evals |
| PostgreSQL 18 with pgvector and pg_search | Postgres-backed retrieval, memory, conversation trees and durable runs |

Basic agent calls need no database. RAG also supports an in-memory store. For persistent deployments, one Postgres can hold vectors, BM25 indexes, conversation trees and durable runs. See [deployment](docs/guides/deployment.md).

### CLI and MCP server

Install a pre-built binary (Linux and macOS, amd64 and arm64, checksum-verified):

```bash
curl -fsSL https://raw.githubusercontent.com/urmzd/humagen-sdk/main/install.sh | bash
curl -fsSL https://raw.githubusercontent.com/urmzd/humagen-sdk/main/install.sh | BIN=saige-mcp bash
```

Or build from source:

```bash
go install github.com/urmzd/humagen-sdk/cmd/saige@latest
go install github.com/urmzd/humagen-sdk/cmd/saige-mcp@latest
```

Each release also attaches Windows amd64 builds and a `SHA256SUMS` file. Update an installed CLI with `saige update` (`saige update --check` only reports).

### Library

```bash
go get github.com/urmzd/humagen-sdk
```

## Quick Start

Ask a question from the CLI:

```bash
export ANTHROPIC_API_KEY=...   # or OPENAI_API_KEY, or Vertex AI credentials
saige agent run - "What is retrieval-augmented generation?"
```

Or run fully local with Ollama:

```bash
ollama pull qwen3.5:4b
saige agent run - --provider ollama "What is retrieval-augmented generation?"
```

Build the smallest agent in Go. From a clone, run `go run ./examples/quickstart/agent`:

<!-- fsrc src="examples/quickstart/agent/main.go" fence="auto" -->
```go
// The smallest agent: a catalog preset instead of a hand-built adapter.
// "default" serves the cheapest model of each vendor whose credentials are
// set (Anthropic, OpenAI, Google), then a model pulled into a local Ollama,
// failing over in that order.
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/urmzd/humagen-sdk/agent"
	"github.com/urmzd/humagen-sdk/agent/provider/catalog"
	"github.com/urmzd/humagen-sdk/agent/provider/preset"
)

func main() {
	ctx := context.Background()
	bundle, err := preset.Build(ctx, catalog.Default(), "default", nil, preset.Options{})
	if err != nil {
		log.Fatal(err)
	}
	defer bundle.Close(ctx)

	a, err := agent.New(agent.Config{SystemPrompt: "Answer in one sentence."}, agent.WithPreset(bundle))
	if err != nil {
		log.Fatal(err)
	}
	text, err := agent.CollectText(a.Prompt(ctx, "What is RAG?"))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(text)
}
```
<!-- /fsrc -->

## Examples

| Example | Run from the repository root |
| --- | --- |
| [Minimal agent](examples/quickstart/agent/main.go) | `go run ./examples/quickstart/agent` |
| [Typed tool](examples/quickstart/tool/main.go) | `go run ./examples/quickstart/tool` |
| [Structured output](examples/quickstart/structured/main.go) | `go run ./examples/quickstart/structured` |
| [Model-neutral dials](examples/quickstart/dials/main.go) | `go run ./examples/quickstart/dials` |
| [Postgres RAG](examples/quickstart/rag/main.go) | `go run ./examples/quickstart/rag` |

The agent examples require a configured model provider. The RAG example requires the Postgres and Ollama setup in [RAG on Postgres](#rag-on-postgres). See the [full example index](examples/README.md) for sub-agents, handoffs, durability, caching, approvals and knowledge graphs.

## Usage

### Concepts

| Piece | What it is | Guide |
| --- | --- | --- |
| **Agent** | The loop: model turn, tool calls, results, repeat | [agent](agent/README.md) |
| **Adapter** | A `types.Provider` for one serving API: a vendor (Anthropic, OpenAI, Google) or a runtime (Ollama) | [concepts](docs/architecture/concepts.md#vendors-runtimes-and-adapters) |
| **Catalog and presets** | What each model accepts, and named chains of complete configurations | [catalog](docs/reference/catalog.md) |
| **Parts** | Messages and model output as ordered typed parts: text, media, tool calls, citations | [parts](docs/guides/parts.md) |
| **Dials** | Model-neutral settings compiled per attempt | [dials](docs/guides/dials.md) |
| **Tools** | Typed Go functions, MCP imports and tool packs; parallelism and tool choice | [tool calling](docs/architecture/tool-calling.md), [typed tools](docs/guides/func-tools.md) |
| **Delegation** | Handoffs and sub-agents | [delegation](docs/guides/delegation.md) |
| **Agent definitions** | One agent as a versioned Markdown file the CLI, server and MCP server all load | [agent definitions](docs/guides/agent-definitions.md) |
| **RAG** | Ingest, chunk, embed, hybrid search on Postgres, citations | [rag](rag/README.md) |
| **Evals** | Scorers, gates and experiments for agents, retrieval and graphs | [eval](eval/README.md) |
| **Batches** | Many single-turn calls as one vendor batch job, resumable by job ID | [batch processing](docs/guides/batch.md) |
| **Durable runs** | Journaled steps that resume after a crash, on a local engine or Postgres | [durable execution](docs/architecture/durable-execution.md) |

See [concepts](docs/architecture/concepts.md) for the full picture.

### CLI

Without flags, `saige agent run -` uses the default catalog preset and available credentials. `--provider ollama` serves `qwen3.5:4b` or any other chat model you have pulled. `saige agent run NAME --session ID` continues a saved conversation; `--trace` reports what loaded and ran on stderr. See the [CLI reference](cmd/saige/README.md) for `serve`, RAG, knowledge graph, eval and catalog commands, and [catalog presets](docs/reference/catalog.md) for model selection and failover.

To use saige from an editor harness, run `saige-mcp`. See the [MCP server setup](cmd/saige-mcp/README.md).

### A typed tool

`agent.Func` derives the tool's JSON schema from a struct and decodes the model's arguments into it.

<!-- fsrc src="examples/quickstart/tool/main.go" fence="auto" -->
```go
// A typed tool: agent.Func derives the JSON schema from WeatherIn and
// decodes the model's arguments into it.
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/urmzd/humagen-sdk/agent"
	"github.com/urmzd/humagen-sdk/agent/provider/catalog"
	"github.com/urmzd/humagen-sdk/agent/provider/preset"
	"github.com/urmzd/humagen-sdk/agent/types"
)

type WeatherIn struct {
	City string `json:"city" description:"City name"`
}

func main() {
	ctx := context.Background()
	bundle, err := preset.Build(ctx, catalog.Default(), "default", nil, preset.Options{})
	if err != nil {
		log.Fatal(err)
	}
	defer bundle.Close(ctx)

	weather := agent.Func("weather", "Current weather for a city",
		func(rc agent.RunContext[agent.NoDeps], in WeatherIn) (string, error) {
			return "18C and sunny in " + in.City, nil
		})

	a, err := agent.New(agent.Config{Tools: types.NewToolRegistry(weather)}, agent.WithPreset(bundle))
	if err != nil {
		log.Fatal(err)
	}
	text, err := agent.CollectText(a.Prompt(ctx, "What's the weather in Lisbon?"))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(text)
}
```
<!-- /fsrc -->

### Structured output

`agent.Structured[T]` returns the answer as a Go value, checked against the schema derived from `T`, and asks the model to repair an invalid answer.

<!-- fsrc src="examples/quickstart/structured/main.go" fence="auto" -->
```go
// Structured output: agent.Structured decodes the answer into a Go struct,
// checks it against the schema derived from the struct, and asks the model
// to repair an invalid answer.
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/urmzd/humagen-sdk/agent"
	"github.com/urmzd/humagen-sdk/agent/provider/catalog"
	"github.com/urmzd/humagen-sdk/agent/provider/preset"
	"github.com/urmzd/humagen-sdk/agent/types"
)

type Triage struct {
	Priority string `json:"priority" enum:"low,medium,high"`
	Summary  string `json:"summary"`
}

func main() {
	ctx := context.Background()
	bundle, err := preset.Build(ctx, catalog.Default(), "default", nil, preset.Options{})
	if err != nil {
		log.Fatal(err)
	}
	defer bundle.Close(ctx)

	a, err := agent.New(agent.Config{SystemPrompt: "Triage support tickets."}, agent.WithPreset(bundle))
	if err != nil {
		log.Fatal(err)
	}
	ticket := []types.Message{types.UserMsg(types.Text("Checkout returns HTTP 500 for every customer."))}
	out, _, err := agent.Structured(ctx, a, ticket, agent.OutputSpec[Triage]{Repair: 1})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%s: %s\n", out.Priority, out.Summary)
}
```
<!-- /fsrc -->

### Images and documents

A message is an ordered list of typed parts. Media is a part whose `Source` holds bytes, an `https` URL, a workspace reference or a vendor upload:

```go
msg := types.UserMsg(types.Text("What is in this image?"), types.Image(types.Bytes(types.MediaPNG, data)))
```

A part the serving model cannot take is rejected unless you permit a conversion, such as extracting a PDF's text. Full programs: [`examples/parts`](examples/parts/). See [message parts](docs/guides/parts.md) and [modality conversion](docs/guides/modality-conversion.md).

### Dials

Dials name an intent instead of a vendor parameter, and are compiled for whichever model serves each call, so one setting works across vendors and survives a failover:

```go
agent.WithDials(types.Dials{Creativity: new(types.CreativityFocused), Reasoning: &types.ReasoningDial{Depth: types.DepthHigh}})
```

A dial a model cannot honor is mapped to the nearest value or dropped, and reasoning outranks creativity when a model rules out sampling while it thinks. Full program: [`examples/quickstart/dials`](examples/quickstart/dials/main.go). See [dials](docs/guides/dials.md).

### RAG on Postgres

Start Postgres 18 with pgvector and pg_search, and pull a local embedding model:

```bash
docker run -d --name saige-postgres -p 5432:5432 -e POSTGRES_PASSWORD=postgres paradedb/paradedb:0.26.1-pg18
ollama pull nomic-embed-text
```

Then ingest a document and run a hybrid search (vector similarity fused with BM25). `embedderregistry.Text` turns any adapter's text embedder into the pipeline's embedder:

<!-- fsrc src="examples/quickstart/rag/main.go" fence="auto" -->
```go
// RAG on Postgres: ingest a document, then run a hybrid search that fuses
// pgvector similarity with pg_search BM25. Embeddings come from a local
// Ollama runtime serving nomic-embed-text (768 dimensions, the default
// column size).
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/urmzd/humagen-sdk/agent/provider/ollama"
	"github.com/urmzd/humagen-sdk/postgres"
	"github.com/urmzd/humagen-sdk/rag"
	"github.com/urmzd/humagen-sdk/rag/embedderregistry"
	"github.com/urmzd/humagen-sdk/rag/extractor"
	"github.com/urmzd/humagen-sdk/rag/pgstore"
	ragtypes "github.com/urmzd/humagen-sdk/rag/types"
)

const dsn = "postgres://postgres:postgres@localhost:5432/postgres?sslmode=disable"

func main() {
	ctx := context.Background()
	pool, err := postgres.NewPool(ctx, postgres.Config{URL: dsn})
	if err != nil {
		log.Fatal(err)
	}
	defer pool.Close()
	if err := postgres.RunMigrations(ctx, pool, postgres.MigrationOptions{}); err != nil {
		log.Fatal(err)
	}

	client, err := ollama.NewClient(ollama.Config{Host: "http://localhost:11434", EmbeddingModel: "nomic-embed-text"})
	if err != nil {
		log.Fatal(err)
	}
	store, err := pgstore.New(pgstore.Config{Pool: pool})
	if err != nil {
		log.Fatal(err)
	}
	emb := ollama.NewEmbedder(client)
	pipe, err := rag.New(rag.Config{Store: store},
		rag.WithContentExtractor(extractor.NewAuto()),
		rag.WithEmbedders(embedderregistry.NewTextOnly(embedderregistry.Text(emb))),
		rag.WithRecursiveChunker(512, 64),
		rag.WithBM25(nil), // keyword search runs in Postgres through pg_search
	)
	if err != nil {
		log.Fatal(err)
	}
	defer pipe.Close(ctx)

	doc := "saige stores vectors, BM25 indexes and conversation trees in one Postgres 18 database."
	if _, err := pipe.Ingest(ctx, &ragtypes.RawDocument{SourceURI: "notes://saige", MIMEType: "text/plain", Data: []byte(doc)}); err != nil {
		log.Fatal(err)
	}
	res, err := pipe.Search(ctx, "Which database does saige use?", ragtypes.WithLimit(3))
	if err != nil {
		log.Fatal(err)
	}
	for _, hit := range res.Hits {
		fmt.Printf("%.3f %s\n", hit.Score, hit.Variant.Text)
	}
}
```
<!-- /fsrc -->

## Development

```bash
git clone https://github.com/urmzd/humagen-sdk.git
cd humagen-sdk
just check          # lint, vet and test
just test-postgres  # tests against Postgres
fsrc run README.md  # re-embed examples into this README (CI fails on drift)
```

See [CONTRIBUTING.md](CONTRIBUTING.md).

## Documentation

- [Humagen SDK documentation](https://docs.urmzd.com/saige/) · [All guides and decisions](docs/guide-index.md)
- [Go API reference](https://pkg.go.dev/github.com/urmzd/humagen-sdk)
- [agent](agent/README.md): adapters, deltas, tools, sub-agents, conversation tree, testing
- [rag](rag/README.md): chunking, retrieval, reranking, HyDE, tool bindings
- [rag/knowledge](rag/knowledge/README.md): knowledge graph backend
- [eval](eval/README.md): scorers, gates, experiments, LLM judges, `saige evals`
- [CLI reference](cmd/saige/README.md)
- [MCP server](cmd/saige-mcp/README.md)
- [Harness tools](docs/guides/harness-tools.md), [fs](tools/fs/README.md), [exec](tools/exec/README.md), [fetch](tools/fetch/README.md), [research](tools/research/README.md)
- [Examples index](examples/README.md)

## Agent Skill

This repo's conventions are available as portable agent skills in [`skills/`](skills/).

Use [`saige-create-harness`](.agents/skills/saige-create-harness/SKILL.md) to build a profile from a brief or specification.
Use [`saige-mimic-harness`](.agents/skills/saige-mimic-harness/SKILL.md) to reproduce behavior from traces, source, configuration, or examples.
Run the [example authoring agent](examples/harness-authoring/harness-author.agent.md) from this checkout with a configured model.

```bash
saige agent run harness-author --agents-dir examples/harness-authoring \
  "Create a read-only harness that summarizes changelogs in the workspace."
saige agent run harness-author --agents-dir examples/harness-authoring \
  "Recreate the harness behavior shown in reference.trace.jsonl."
```

For another project, copy the skill directories into its `.agents/skills/` and name them in its agent definition.
To let the example agent write files, use an isolated workspace, request saves explicitly, and pass `--approve allow --workspace DIR`.
Validate the output with [`saige profile validate`](docs/guides/agent-definitions.md#harness-profiles).

## License

Apache 2.0. See [LICENSE](LICENSE).
