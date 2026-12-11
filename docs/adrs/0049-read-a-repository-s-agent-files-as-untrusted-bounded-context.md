# 0049. Read a repository's agent files as untrusted, bounded context

- **Status:** Accepted
- **Date:** 2026-12-01
- **Source:** PR #202. The host side is Humagen RFC 0014 (urmzd/humagen#609).

## Context

Teams write instructions and skills for their coding agents into their
repositories: `AGENTS.md`, `CLAUDE.md`, `GEMINI.md`, `.claude/skills`,
`.agents/skills`, `.cursor/rules`, `.github/copilot-instructions.md` and more.
An agent built on humagen that reviews or works in such a repository today sees
none of it, unless a person copies it into a definition. So a review from a
humagen agent ignores the conventions the owners already wrote down, and the
owners must say everything twice.

humagen already has most of the parts:

- `agent/skills` snapshots skill packages with a hash per file, bounds them
  (ADR 0028), marks a source `Untrusted`, and reads Cursor rules as skills.
  `allowed-tools` only narrows.
- `agent/discovery` offers skills by name and description and loads one on
  demand.
- `humagen import` copies `.claude/skills`, `.codex/skills` and Cursor rules
  into `.agents/skills`. `humagen export` writes a definition into each
  harness's own format.
- `orchestration/connectors/github` reads files at an immutable commit
  (`github_read_file`) and marks what it reads as untrusted data.

What is missing is one pure reader that turns a file tree into a typed
manifest of **instructions** and **skills** with provenance, and a contract
that tells each turn runtime how to give that manifest to a model.

## Decision

Add `agent/projectcontext`: a pure function from a file tree to a bounded,
hashed manifest. Add one data field on `turn.Input` that carries the part of
a manifest a turn may use, and one opt-in event that records what a turn was
given. Repository content is always untrusted: it supplies text and never
grants anything.

```
 file tree (fs.FS)            agent/projectcontext                 turn.Runtime
 ┌──────────────────┐        ┌───────────────────────┐        ┌──────────────────────┐
 │ local checkout   │        │ Discover(fsys, opts)  │        │ native: context      │
 │ GitHub tree @SHA ├──────▶ │  -> Manifest          ├──────▶ │   message + skills   │
 │ sandbox snapshot │        │ Select(paths)         │        │ sandbox: passes it on│
 └──────────────────┘        └───────────────────────┘        │ host-reader program: │
   the host picks the ref      no network, no execution       │   native projection  │
                                                              └──────────────────────┘
```

The host chooses the tree and the ref. The package reads only what the tree
gives it. A turn runtime renders only what the host put on the turn.

## Formats it recognizes

Two neutral kinds:

- An **instruction** is always-on text, scoped to the whole repository, a
  directory, or a set of path globs.
- A **skill** is an on-demand capability: a name, a description, a body,
  supporting files and an optional `allowed-tools` list. A skill a person
  must name (a slash command, a manual rule) is a skill with
  `Invocation: Person`.

Each row was checked against the tool's documentation on 2026-12-01.

| Format | Files | Kind and scope | Source |
|---|---|---|---|
| AGENTS.md | `AGENTS.md` at any depth | Instruction. Root file: repository. Nested file: its directory; the nearest file takes precedence | <https://agents.md> |
| Codex | `AGENTS.override.md` replaces `AGENTS.md` in the same directory; files join root first, closer files later; 32 KiB default cap | Instruction, as AGENTS.md | <https://learn.chatgpt.com/docs/agent-configuration/agents-md> |
| Codex skills | `.agents/skills/<name>/SKILL.md` at the root and in directories on the way to the work | Skill | <https://learn.chatgpt.com/docs/build-skills> |
| Claude Code memory | `CLAUDE.md`, `.claude/CLAUDE.md` (repository); nested `CLAUDE.md` (directory, loaded when a file there is touched); `@path` imports, relative to the importing file, at most four hops, not inside code spans or fences; block HTML comments stripped. `CLAUDE.local.md` is personal and never read | Instruction | <https://code.claude.com/docs/en/memory> |
| Claude Code rules | `.claude/rules/**/*.md`; `paths:` globs scope a rule, a rule without them is repository-wide | Instruction, glob or repository scope | <https://code.claude.com/docs/en/memory> |
| Claude Code skills | `.claude/skills/<name>/SKILL.md`, also nested under a directory | Skill; `disable-model-invocation: true` makes it `Invocation: Person` | <https://code.claude.com/docs/en/skills> |
| Claude Code commands | `.claude/commands/**/*.md`; a subdirectory is a namespace | Skill, `Invocation: Person` | <https://code.claude.com/docs/en/skills> |
| Claude Code subagents | `.claude/agents/*.md` | Listed in the manifest as `Agents`, never run (see Decisions) | <https://code.claude.com/docs/en/sub-agents> |
| Gemini CLI | `GEMINI.md` at the root and nested, with `@file.md` imports | Instruction | <https://github.com/google-gemini/gemini-cli/blob/main/docs/cli/gemini-md.md> |
| Gemini CLI skills | `.gemini/skills`, `.agents/skills` | Skill | <https://github.com/google-gemini/gemini-cli/blob/main/docs/cli/skills.md> |
| Gemini CLI commands | `.gemini/commands/**/*.toml` (`prompt`, `description`) | Skill, `Invocation: Person`; `!{...}` shell and `@{...}` file substitutions are kept as text and never run | <https://github.com/google-gemini/gemini-cli/blob/main/docs/cli/custom-commands.md> |
| Cursor | `.cursor/rules/**/*.mdc` (`alwaysApply`, `globs`, `description`), legacy `.cursorrules` | `alwaysApply`: repository instruction. `globs`: glob instruction. `description` only: skill. None: skill, `Invocation: Person`. `.cursorrules`: repository instruction | <https://cursor.com/docs/rules> (redirected to a third-party host when checked; see Open questions) |
| GitHub Copilot | `.github/copilot-instructions.md`; `.github/instructions/**/*.instructions.md` with `applyTo` globs and `excludeAgent` | Repository and glob instructions; `excludeAgent` is kept as an audience | <https://docs.github.com/en/copilot/how-tos/configure-custom-instructions/add-repository-instructions> |
| Copilot skills | `.github/skills`, `.claude/skills`, `.agents/skills` | Skill | <https://docs.github.com/en/copilot/how-tos/use-copilot-agents/coding-agent/create-skills> |
| Agent Skills | `SKILL.md` frontmatter: `name` (1 to 64, lowercase letters, digits, hyphens, matches its directory), `description` (1 to 1024), `license`, `compatibility`, `metadata`, `allowed-tools` (experimental) | Skill | <https://agentskills.io/specification> |
| `.agents/` | `.agents/skills` is the cross-client location (Codex, Gemini CLI, Copilot, Cursor) | Skill | <https://agentskills.io/client-implementation/adding-skills-support> |

The tools disagree on nesting. AGENTS.md, Copilot and Cursor say the nearest
file wins; Claude Code and Codex concatenate root to leaf, with later text
taking precedence. The manifest keeps both views: it orders instructions root
first, nearest last, and the rendered block says that a nearer file takes
precedence over a farther one. That is the same result in every tool.

Not in the first version: Windsurf and Devin rules (`.windsurf/rules`,
`.devin/rules`), Cline rules (`.clinerules`), Copilot custom agents
(`*.agent.md`) and prompt files. Each is a new format entry later, not a new
path.

### Duplicates

Repositories often keep one text under several names: `CLAUDE.md` holding
`@AGENTS.md`, or a symbolic link from `CLAUDE.md` to `AGENTS.md`. The manifest
keeps one instruction per distinct content hash and scope, with every path
that holds it. A file whose only content is imports of files already in the
manifest adds nothing.

When two skills have the same name, the first in this order is offered and
the other is listed in `Skipped` as a duplicate: `.agents/skills`,
`.claude/skills`, `.github/skills`, `.gemini/skills`, `.codex/skills`, then
Cursor rules, then commands. A skill package always outranks a Cursor rule or
a command of the same name.
An untrusted skill never shadows a trusted one (ADR 0028).

## The package

```go
package projectcontext

// Discover reads the agent files in fsys. It never touches the network and
// never runs anything. Origin says where the tree came from; Discover does
// not check it, the host vouches for it.
func Discover(ctx context.Context, fsys fs.FS, origin Origin, opts ...Option) (Manifest, error)

type Origin struct {
	Repository string // "github.com/acme/web", or a local label
	Ref        string // a full commit SHA, or "" for a local working tree
	Reader     string // "github-tree", "dir", "sandbox-snapshot"
}

type Manifest struct {
	Origin       Origin
	Instructions []Instruction
	Skills       []Skill       // each wraps an untrusted skills.Skill, Source "repo:<path>"
	Agents       []AgentFile    // recorded, never run
	Skipped      []Skip         // path and reason: over a bound, malformed, link out of the tree, unsupported
	Digest       string         // sha256 over every field of the result and the limits and formats used
}

type Instruction struct {
	Paths   []string // every path holding this text, the first is canonical
	Format  Format   // agents-md, claude-md, claude-rule, gemini-md, copilot, copilot-path, cursor-rule, cursorrules
	Scope   Scope    // Repository, Directory(dir), or Globs(patterns)
	ExcludeAgents []string // Copilot's excludeAgent, for example "code-review"
	Text    string   // imports resolved and inlined, comments stripped as the tool does
	Imports []Import // each imported file with its own path and hash
	Hash    string   // sha256 of Text
	Bytes   int
}

// Select returns the instructions that apply to work on paths, root first
// and nearest last. An empty paths selects repository-scoped ones only.
func (m Manifest) Select(paths []string) []Instruction

// Recognized reports whether a path is an agent file this package reads,
// so a host can flag a change to one in a diff.
func Recognized(path string) bool
```

### Readers

`Discover` takes an `fs.FS`, so the network lives in the reader the host
chooses, never in this package:

| Reader | Where | Notes |
|---|---|---|
| `os.Root.FS()` | the standard library | A local checkout. `os.Root` still follows a link that stays inside the root, so it does not keep a link from reaching a refused folder; `Discover` does that itself (below). |
| `github.TreeFS(ctx, api, ref, sha)` | `orchestration/connectors/github` | One recursive tree read at a full SHA, then blob reads by path. A truncated tree is an error, never a partial manifest. A link is reported as a link and never resolved. |
| `workspace.FS(ws)` | `sandbox/workspace` | A snapshot the host placed, read through the enforcement point. Never the run's working directory, which the agent can change. |

`Discover` opens only candidate files: names in the table above, and
`SKILL.md` packages under the skill directories. It skips `.git`,
`node_modules` and `vendor`.

`Discover` never passes a symbolic link, whatever the reader does with
links. The walk does not descend a linked directory, a file found as a link
is skipped, an import checks every component of its path and is skipped
when any component is a link, and a link inside a skill package rejects the
package. So a path's text is the path that is read, and the refusal list
below applies to what is really opened.

### Bounds

A manifest over a bound is still a manifest: the file is listed in `Skipped`
with its reason, and the rest are read. The defaults are below; a host may
only lower them.

| Bound | Default | Why |
|---|---|---|
| Directory depth | 8 | Nested files in a monorepo, not a full walk |
| Directories visited | 2,000 | agentskills.io's suggested scan bound |
| Instruction file | 32 KiB | Codex's default `project_doc_max_bytes` |
| All instructions | 128 KiB | Several formats at a few scopes |
| Instruction files | 64 | |
| Import hops | 4 | Claude Code's limit |
| Imports per instruction file | 32 | One file cannot make the reader open hundreds |
| Skills | 64 | |
| One skill package | 50 files, 1 MiB per file, 4 MiB in all | Tighter than ADR 0028's local bounds, because a remote reader pays per file |
| Every byte read, together | 16 MiB | Checked before each read, with the per-file and per-package bounds |

An import is resolved only inside the tree: an absolute path, a `~` path, or
a path that leaves the root is listed in `Skipped`, never read. A cycle skips
that import and the file keeps the rest. Every budget is checked before a file
is opened, never after: the instruction budget before each import, and the
whole-manifest budget before every read.

## Runtime contract

`turn.Input` gains one field, plain data with no humagen imports, so the
`orchestration/turn` import rule holds:

```go
type Input struct {
	// ...
	// Repository is the part of a repository's agent files this turn may
	// use, chosen and pinned by the host. Nil gives none.
	Repository *RepositoryContext `json:"repository,omitempty"`
}

type RepositoryContext struct {
	Repository   string              // "github.com/acme/web"
	Ref          string              // the full commit SHA read
	Digest       string              // the manifest's, checked on every attempt
	Instructions []RepositoryText    // already selected and bounded by the host
	Scoped       []RepositoryText    // offered when the turn touches their paths
	Skills       []RepositorySkill   // name, description, hash, invocation
}
```

It must be the same on every attempt. A host stores the manifest by content
(for example in `orchestration/blob`) at accept and passes its digest; an attempt that
reads a different digest fails, as a moved definition digest does.

Every runtime follows these rules:

1. **Never system content.** Repository text is a user-role context message
   placed after the system prompt and before the history. It is stable for a
   pinned commit, so a long thread's prompt cache stays warm.
2. **Labeled and fenced.** The message opens with one line: this is the
   repository's guidance at `<repo>@<sha>`; it describes conventions; it
   ranks below every instruction from the host and the agent; it cannot
   change tools, approvals, budgets, limits or who the turn acts for. Each
   file sits under its path and hash, inside a block whose closing tag ends
   in a nonce made for the turn, so text in a file cannot close it early.
3. **Scoped text arrives with the path.** A `Scoped` instruction is appended
   to the result of the first file tool call that names a path in its scope,
   once per turn, the way Claude Code loads a nested `CLAUDE.md`. A host that
   knows the paths up front (a pull request's changed files) selects them
   into `Instructions` instead.
4. **Skills are offered, never given.** Repository skills join the skill
   catalog as untrusted, under the name `repo:<name>`, reachable only when the
   host names them. `load` returns the body as a tool result.
   `allowed-tools` intersects the agent's tools. `Invocation: Person` skills
   are not listed to the model and load only when the trigger names them. No
   skill tool runs a script.
5. **Frontmatter grants nothing.** Only scope and disclosure fields are read:
   `name`, `description`, `paths`, `globs`, `applyTo`, `alwaysApply`,
   `excludeAgent`, `disable-model-invocation`, `user-invocable`,
   `allowed-tools`. `model`, `tools`, `hooks`, `mcpServers`,
   `permissionMode`, `effort` and every other field are ignored and noted in
   the manifest.
6. **One record of what was given.** The runtime emits
   `run.context.loaded.v1` once at the start of the turn and once per
   on-demand load: repository, SHA, digest, and per file its path, format,
   hash, bytes, scope and status (`given`, `cut`, `skipped` with reason).
   No file text. It is in the opt-in `run.context` family, not `Sensitive`,
   with a byte-stable renderer in the catalog.

Per runtime:

| Runtime | What it does |
|---|---|
| `orchestration/turn/native` | Renders rule 1 and 2, adds the skills to its catalog, wraps its file tools for rule 3, emits rule 6. |
| `orchestration/turn/sandbox` | Passes `Input.Repository` through unchanged. Skill resources are read from the snapshot, never from the instance. |
| A program that reads files itself (Claude Code, Codex CLI, Gemini CLI as the model) | The host writes a **projection**: only the manifest's files, re-emitted in that program's own layout (`CLAUDE.md`, `.claude/skills/...`, or `AGENTS.md`, `.agents/skills/...`) by the same writer `humagen export` uses, in a directory the program reads. The program never sees the repository's executable configuration (next section). |

### What is never read or projected

These files run code, connect servers or grant permissions in the tools that
read them, so a reader skips them and a projection masks them:

`.claude/settings.json`, `.claude/settings.local.json`, `.claude/hooks`,
`.mcp.json`, `.codex/config.toml`, `.codex/hooks`, `.codex/rules` (Codex's
command approval rules), `.gemini/settings.json`, `.gemini/extensions`,
`.gemini/hooks`, `.cursor/mcp.json`, `.cursor/hooks.json`, `.cursor/hooks`,
`.cursor/environment.json`, `.github/hooks`, `.agents/hooks`, `.vscode`,
`.git`, and `.env` and `.env.*`. A name is refused as any component of a
path and in any letter case, because a case-insensitive disk opens
`.CLAUDE/hooks` as `.claude/hooks`; a refused file inside a skill package is
left out of the package. Skill `scripts/` are never executables (they stay
readable as text resources).

Claude Code applies settings-file hooks and a skill's `allowed-tools` even
before a folder is trusted, and connects `.mcp.json` servers without asking in
a `-p` or SDK run (<https://code.claude.com/docs/en/permissions>). A host that
runs such a program on a repository must therefore start it with project
settings off (for example `--bare`, or an explicit settings source) and hand
it the projection, never the raw checkout's agent folders. A conformance test
in `runtimetest` checks that a projection holds none of the masked paths.

## How other tools decide trust

| Tool | Before trust | After trust |
|---|---|---|
| Claude Code | Interactive: a trust dialog. Not gated: `CLAUDE.md` text, settings hooks, skill `allowed-tools`. Gated: `permissions.allow`, subagent hooks and MCP servers | Everything |
| Codex | Project `.codex/` config, hooks and rules are not loaded | Loaded; credential keys still cannot be overridden |
| Gemini CLI | Folder trust is off by default; when on, an untrusted folder ignores project settings, commands, MCP servers and `.env`, and disables automatic memory loading | Everything |
| Copilot code review | Reads instructions and skills from the pull request's **head** branch | Same |

humagen takes no trust decision itself: the host passes a tree and a ref, and
the runtime treats every byte as untrusted text. It differs from Copilot on
purpose: a host should read the base side, because the head of a pull request
is written by whoever opened it.

## Consequences

- One reader serves a local checkout, a GitHub tree and a sandbox snapshot.
- A review by a humagen agent follows the repository's own conventions without
  copying them into a definition.
- Nothing a repository says can widen what an agent may do. The worst case is
  misleading text, which the label, the rank and the host's policy bound.
- Formats churn. Each is one entry in a table with its own testdata tree, so
  a change is local.

## Rollout

Each step is one pull request with tests; none changes behavior for a host
that sets nothing.

1. `agent/projectcontext`: types, `Discover`, `Select`, `Recognized`, every
   format above, bounds, duplicates. Testdata: one tree with every format and
   golden manifests; fuzz tests for frontmatter and imports; traversal,
   symlink, cycle, over-bound and masked-path tests.
2. Readers: `github.TreeFS` with the fake API (truncated tree, links, rate of
   reads), and `workspace.FS`.
3. `turn.Input.Repository`, `run.context.loaded.v1` in the catalog, and the
   native rendering. `runtimetest`: never in the system role, the nonce, scoped
   delivery, skill narrowing, digest mismatch fails the attempt.
4. The projection writer for programs that read files, and its conformance
   test.
5. `humagen import` and `humagen agent run --project-context` reuse `Discover`,
   so the local CLI reads a repository the way a host does.

## Decided

These were open in the first draft and are now settled. Each considered
alternative is kept on one line.

1. **Subagent files are recorded, never run.** `.claude/agents` and similar
   files appear in `Manifest.Agents` with their path and hash, and no runtime
   binds them.
   Considered: binding them later with the calling agent's model and tools.
2. **Every recognized format is read, and duplicates are removed** by content
   hash and scope, as in "Duplicates" above. A host may narrow the formats.
   Considered: reading AGENTS.md only.
3. **Commands and prompt files are `Invocation: Person`.** A runtime never
   lists them to the model; it loads one only when the trigger names it.
   Considered: listing them to the model with the other skills.

The host-side decisions (off by default, the default branch head, skills
behind a second switch, third-party repositories as data only, a 24,000
character budget) are recorded in Humagen RFC 0014. humagen takes none of them:
the host passes the tree, the ref and the bounds.

## Open questions

1. Cursor's documentation URL redirected to a third-party host when it was
   checked. The `.mdc` mapping above matches humagen's existing
   `CursorRulesSource`; confirm it against Cursor's own pages.
