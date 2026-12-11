---
name: humagen-create-harness
description: Build or change a Humagen SDK harness profile and its versioned agents from a task brief, repository workflow, or written specification. Use when defining entry points, tools, delegation, or execution policy.
---

# Create a Humagen SDK harness

Build a runnable `<name>.humagen.yml` and the `*.agent.md` files it needs. Reuse existing definitions when their behavior fits the request. When the request names a reference harness to reproduce, follow the `humagen-mimic-harness` instructions to derive the behavior first.

## Define the behavior

1. Identify each entry point, its input and output, and the workspace it needs.
2. List the tools, allowed side effects, and approval rules for each agent.
3. Add a delegation link only when a separate agent needs its own task or context. Define what the caller passes and what it expects back.
4. Choose the model, iteration limit, and any budgets or guardrails that the task needs. Use the project's model configuration or a model known to the installed Humagen SDK catalog.

## Write the files

Use this profile shape for a single entry point. The profile name defaults to the filename stem.

```yaml
apiVersion: humagen/v1alpha1
kind: HarnessProfile
version: 0.1.0
entrypoints:
  review: {agent: reviewer, activation: explicit}
agents:
  reviewer: {ref: reviewer@1.0.0}
policy:
  workspace: {root: .}
  sandbox: subprocess
```

Pair it with an agent definition such as `agents/reviewer.agent.md`. Use the model and limits that fit the task.

```markdown
---
apiVersion: humagen/v1
name: reviewer
version: 1.0.0
model: anthropic/claude-haiku-5-5
tools:
  harness: [read]
limits:
  max_iterations: 6
---

Read the files named in the task and return findings with file references.
```

Put the agent's instructions in the Markdown body. Define its skills and approval rules in the frontmatter when needed. Use `humagen agent schema` to check field names.

- Pin agent versions when the profile needs repeatable resolution. Give changed definitions new versions if an existing profile must keep its pins.
- Set `tools.harness` to groups chosen from `read`, `write`, `exec`, and `web`. For example, enable `harness: [read]` and tell the agent to use `list_dir` in its Markdown instructions.
- Put the profile where its workspace can be a relative directory within the profile directory. Use `subprocess` or `docker` for the execution sandbox. Code execution in a profile denies network access.
- Add `links` entries with `from` and `to` set to profile aliases, `mode: delegate`, and `context: task_only`. Standalone definitions use `subagents`. A profile uses its own links.
- When a tool comes from MCP, declare its server in the agent's `tools.mcp` and the profile's `policy.mcp`. Pass the host's server configuration with `--mcp-config`. Use the agent's `allow` list to select remote tool names when needed.
- Match runtime approval behavior to the target host. The profile CLI denies approval requests that reach the interactive marker. A profile smoke run can check that denial. Use a host that supports decisions to check an interactive approval flow.

## Verify the result

Run these commands from the project root. Substitute the actual paths, entry point, and representative task.

```bash
humagen agent validate ./agents
humagen profile validate ./review.humagen.yml --agents-dir ./agents --format json
humagen profile run ./review.humagen.yml review --agents-dir ./agents --trace "Review the fixture" 2>review.trace.jsonl
```

Check that validation resolves the intended versions and links. For the smoke run, use fixture data and check the output, relevant tool results, and workspace effects against the brief. Check a denied or unavailable action when it matters to the workflow. Record the resolved profile digest and what each case proved. Use the installed CLI's help if it lacks a command.

Write the files and run checks when the host permits them. Otherwise, return the complete files by path and give the commands still to run. Report validation and runtime results separately.
