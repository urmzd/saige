# Concepts

The words humagen uses, and how the pieces connect. Each section links to the guide that covers it in depth.

- [How the pieces fit](#how-the-pieces-fit)
- [Vendors, runtimes and adapters](#vendors-runtimes-and-adapters)
- [Vocabulary](#vocabulary)
- [Glossary](#glossary)

## How the pieces fit

```mermaid
flowchart LR
    catalog[Catalog: models and presets] -->|preset.Build| bundle[Preset bundle: adapters behind a router]
    bundle -->|agent.WithPreset| agent[Agent loop]
    dials[Dials] -->|compiled per model| bundle
    tools[Tools: agent.Func, MCP, tool packs] --> agent
    rag[RAG pipeline: pgvector + pg_search] -->|as tools| agent
    agent --> tree[Conversation tree]
    durable[Durable engine] -->|step runner| agent
    eval[Evals] -->|score runs| agent
    tree --> pg[(Postgres 18)]
    rag --> pg
    durable --> pg
```

An **agent** runs the loop: call the model, run the tools it asks for, send the results back, repeat until it answers. The **catalog** says what each model accepts and names **presets**, ordered chains of complete configurations. `preset.Build` turns a preset into **adapters** behind one router, so a failover moves to another configuration someone wrote. **Dials** state intents such as "focused" or "think hard" and are compiled for whichever model serves each attempt. **RAG** and the knowledge graph plug in as tools. A **durable engine** journals each model and tool step so a crashed run resumes. **Evals** score agents, retrieval and graphs with the same interfaces. Postgres 18 holds the durable state: conversation trees, RAG documents, the knowledge graph and anchor runs.

## Vendors, runtimes and adapters

"Provider" is overloaded, so these docs use four terms:

| Term | Meaning | Examples |
| --- | --- | --- |
| **Model vendor** | A company that trains models and sells API access to them | Anthropic, OpenAI, Google |
| **Runtime** | Software that serves open-weight models you run yourself | Ollama, and OpenAI-compatible servers such as vLLM or llama.cpp |
| **Serving API** | The wire protocol an adapter speaks | Anthropic Messages; OpenAI Chat Completions and Responses; the Gemini API and Vertex AI; Ollama's native API; OpenAI-compatible endpoints |
| **Model** | The weights that answer, served by a vendor or a runtime | claude-haiku-5-5, gpt-6-luna, gemini-3.1-flash-lite; qwen3.5:4b run through Ollama |
| **humagen adapter** | A Go type implementing the `types.Provider` interface for one serving API | `anthropic.Adapter`, `openai.Adapter` (Chat Completions) and `openai.ResponsesAdapter`, `google.Adapter` (Gemini API or Vertex AI), `ollama.Adapter` |

The interface is named `Provider` and the adapters live under `agent/provider/`, but an adapter does not have to target a vendor: `ollama.Adapter` targets a local runtime, and `openai.WithBaseURL` points the OpenAI adapter at any OpenAI-compatible server. The CLI's `--provider` flag likewise names an adapter: `--provider ollama` means "serve through a local Ollama runtime", and `--model` picks the model it serves.

Embeddings follow the same split. Anthropic has no embedding API, so a RAG setup that chats with Claude embeds through OpenAI, Google or a model on Ollama.

## Vocabulary

Each word has one meaning in these docs. Where the code uses a word for several things, the qualified term below names each one. Use the qualified term in docs, errors and comments.

| Word | One meaning | Qualified terms |
| --- | --- | --- |
| **session** | An agent's continuing conversation, keyed by tenant, parent, agent and label (`orchestration/session`). It owns identity and links, not the transcript. | **router session** for the sticky routing state of one conversation (`agent/provider/router`). Never use bare "session" for it. |
| **run** | One execution of an agent for one request, from accepted to a final status. | **agent run** is one pass of the agent loop (`agent`). **durable run** is a run recorded in a ledger that resumes after a crash (`durable`, `agent/durable`). **orchestration run** is a durable run started from an event (`orchestration/runtime`). |
| **turn** | One model call and the tool calls it asks for, repeated until the model stops asking. A run holds one or more turns. | **durable turn** is a turn executed on the durable engine (`orchestration/runtime`). |
| **message** | One entry in a conversation: a role and an ordered list of parts (`types.Message`). | **journal message** is a message stored as a `run.message.v1` event. |
| **part** | One typed piece of a message: text, media, tool call, tool result, citation, refusal or metadata (`types.Part`). | **part delta** is a streamed fragment of a part. |
| **tree** | The conversation tree: nodes with branching, compaction and a write-ahead log (`agent/tree`). | **session tree** is the tree that belongs to one session. |
| **thread** | The append-only journal of what was said in one place, such as a Slack thread, read by the next run there (`orchestration/thread`). | Not a tree and not an OS thread. Say "goroutine" for the latter. |
| **harness** | The set of tools and limits an agent runs inside: `tools.Harness` builds it from packs. | **harness profile** is the file that binds agents to entry points (`*.humagen.yml`). **editor harness** is a program such as Claude Code that hosts an agent. |
| **profile** | Alone, a **harness profile**: a `*.humagen.yml` file naming agents, entry points and allowed delegation links. | **router profile** is a fully configured provider that a router can route to (`router.Profile`). |
| **toolset** | The value `tools.Harness` returns: the curated tools, plus their workspace and spill store. | **tool pack** is one group under `tools/` (fs, exec, fetch, research). |
| **workspace** | A place tools read and write. | **scratch workspace** is the content-addressed store of a run (`agent/workspace`, `humagen-artifact://` refs). **sandbox workspace** is the shared file store of the sandbox (`sandbox/workspace`). **project root** is the directory the `fs` pack is confined to. |
| **catalog** | Alone, the **model catalog**: models, endpoints, offerings and presets as data (`agent/provider/catalog`). | **skill catalog** lists skills an agent may load. **event catalog** lists event body types (`orchestration/event`). **MCP catalog** is the tool list of an MCP server. |
| **replay** | Re-running a durable run from its ledger, with each recorded step returned from memory (`durable/replay`). | **journal replay** rebuilds messages from a run's events. **trace replay** serves recorded model calls to an eval (`eval/trace`). |
| **fork** | A new branch that starts from an earlier point of existing history. | **tree fork** branches a conversation tree. **context fork** copies the parent's branch into a sub-agent (`ContextFork`). **trace fork** keeps a recorded prefix and changes one outcome (`eval/trace`). |

## Glossary

| Concept | One line | Guide |
| --- | --- | --- |
| Agent | The streaming loop: model turn, tool calls, results, repeat | [agent/README.md](https://github.com/urmzd/humagen-sdk/blob/main/agent/README.md) |
| Parts | A message is an ordered list of typed parts (text, media with a `Source`, tool calls, citations); output streams as part deltas | [parts.md](../guides/parts.md) |
| Adapter | `types.Provider` implementation for one serving API | [agent/README.md](https://github.com/urmzd/humagen-sdk/blob/main/agent/README.md#provider-interface) |
| Catalog and presets | Models, endpoints and offerings (a model on an endpoint, with its parameters, modalities, pricing and tiers), and named chains, as data | [catalog.md](../reference/catalog.md) |
| Modality conversion | Media the serving model cannot take is rejected by default, or converted per attempt by a permitted action | [modality-conversion.md](../guides/modality-conversion.md) |
| Dials | Model-neutral settings compiled per attempt | [dials.md](../guides/dials.md) |
| Tools | Client tools, server tools, parallelism and tool choice | [tool-calling.md](tool-calling.md), [func-tools.md](../guides/func-tools.md) |
| Delegation | Handoffs and sub-agents | [delegation.md](../guides/delegation.md), [orchestration-policies.md](orchestration-policies.md) |
| Approvals | Gates, markers, grants and denial limits | [approval-policy.md](../guides/approval-policy.md) |
| RAG | Ingest, chunk, embed, hybrid search, citations | [rag/README.md](https://github.com/urmzd/humagen-sdk/blob/main/rag/README.md) |
| Knowledge graph | Entity and relation extraction as a RAG backend | [rag/knowledge/README.md](https://github.com/urmzd/humagen-sdk/blob/main/rag/knowledge/README.md) |
| Evals | Scorers, gates, comparisons, live harness | [eval/README.md](https://github.com/urmzd/humagen-sdk/blob/main/eval/README.md) |
| Durable runs | Resume after a crash, saved approvals, budget receipts | [durable-execution.md](durable-execution.md) |
| Deployment | One Postgres 18 with pgvector and pg_search | [deployment.md](../guides/deployment.md) |
