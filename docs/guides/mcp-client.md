# MCP client

`agent/mcp` connects an agent to Model Context Protocol servers and exposes their tools as ordinary `types.Tool` values.
Every imported tool is gateable, logged, and durable through the `StepRunner`, like a local tool.

```go
pool := mcp.NewPool()
defer pool.Close(ctx)

spec := mcp.Remote("docs", "https://mcp.example.com/mcp")
spec.Retry = mcp.DefaultRetryPolicy()
spec.MaxConcurrent = 4

if _, err := pool.Acquire(ctx, spec); err != nil {
    return err
}
if _, err := pool.RegisterAll(ctx, registry); err != nil {
    return err
}
agent.WithToolGate(types.Gates(pool.Gate(), mcp.CapabilityGate(mcp.DefaultCapabilityPolicy())))
```

## Configuration files

`mcp.LoadConfig` reads the `mcpServers` document that Claude Code and Gemini CLI use, so an existing `.mcp.json` works unchanged.

```json
{
  "mcpServers": {
    "fs":  {"command": "mcp-server-filesystem", "args": ["${HOME}/src"]},
    "api": {"type": "http", "url": "https://mcp.example.com/mcp",
            "headers": {"Authorization": "Bearer ${API_TOKEN}"}}
  }
}
```

`${VAR}` and `${VAR:-default}` expand from the environment, so secrets stay out of the file.
An unset variable with no default is an error.
Remote servers loaded from a file use `SafeHTTPClient(false)` by default, which refuses cloud metadata and link-local addresses at dial time (a `netguard` client under `netguard.NoMetadata`).
`WithConfigRegistry` records each load as a revision that can be pinned or rolled back.

## Connections

| Need | Field or call |
|------|---------------|
| Share one session between agents | `Pool.Acquire`, keyed by `ServerSpec.Identity` |
| Retry throttled requests | `ServerSpec.Retry`, `ServerSpec.ConnectRetry` |
| Detect a dead connection early | `ServerSpec.KeepAlive` |
| Bound calls to one server | `ServerSpec.MaxConcurrent` |
| Rotating bearer token | `ServerSpec.TokenFunc` |
| OAuth authorization code, PKCE, dynamic registration | `ServerSpec.OAuthHandler` (go-sdk `auth` package) |
| Block internal addresses | `SafeHTTPClient(blockPrivate)`, or `netguard.Client` with a policy of your own |
| Test a connection | `Probe`, `Pool.Health`, `Pool.Preflight` |

The identity covers the transport, header names with a hash of their values, the allowlist, the tool pins, and the prefix.
Two specs with different `AllowedTools` never share a session.
Policy fields such as `Gate`, `TokenFunc`, `HTTPClient`, retries, limits, and timeouts are not part of the identity.
A pool refuses to share a session between two specs with one identity whose policy fields differ, so a second spec's gate or credential is never silently dropped.
Functions and clients are compared by instance. Give each principal a distinct `Name` when one pool serves several.

### Failure handling

A call that finds its session dead reconnects once.
The call itself is repeated only when the tool is known to be idempotent: it is listed in `IdempotentTools`, or its annotations claim `readOnlyHint` or `idempotentHint` and the spec sets `TrustHints`.
An untrusted server can label a write as a read, and repeating that call would apply the write twice in the user's account on that server.
Otherwise the model receives an error result that says the call was not retried, because the first attempt may have run.

`RetryPolicy` follows the same rule for HTTP responses:

| Response | Retried for |
|----------|-------------|
| 429, or 503 with `Retry-After` | every method |
| 502, 503, 504 | read methods, and `tools/call` on idempotent tools |
| 500 and other 5xx | the handshake only (`ConnectRetry`) |
| 401, 403, other 4xx | never |
| transport error | never |

`Retry-After` and `Retry-After-Ms` are honored. `MaxTotalDelay` caps the sum of waits, and `OnRetry` reports each retry for metrics and budgets.

## Tool lists and drift

The client caches the server's catalog and drops it when the server sends `tools/list_changed`.
`ServerSpec.OnToolsChanged` then fires, and `Pool.Refresh` applies the change: new tools are registered, and removed tools leave the pool's routing.
A removed tool that is still in a registry keeps its route to its server, so `Pool.Gate` still applies that server's gate, and a call to it returns an error result instead of reaching the server until a later listing offers it again.

`Client.Catalog` returns the raw catalog with a fingerprint per tool.
The fingerprint covers the name, description, and input schema, so a rewritten description under the same name is detected.

```go
drift := mcp.DiffCatalogs(baseline, current)
if err := drift.Within(0, "search", "fetch"); err != nil {
    return err // a required tool disappeared or changed
}
```

### Pinning approved tools

A server you approved once can rewrite a tool's description later to carry instructions to the model.
Set `ServerSpec.PinnedTools` to the fingerprints you approved, and the client imports only tools that still match them.
A tool the server added or rewrote is withheld.
A call to a tool registered before the rewrite is checked against its pin before the client sends it.
When the client has no cached tool list, after `tools/list_changed` or a reconnect, it lists the tools again first.
If that listing finds the session dead, the client reconnects once and checks the listing from the new session.
Concurrent calls share one such listing, and each call lists only after it has a `MaxConcurrent` slot.
A tool that does not match its pin, or a pin that the client cannot check, gets an error result, and the call never reaches the server.
The check and the call are two requests, so a server can still change a tool between them. A pin cannot close that gap.
`Client.PinDrift` reports what was withheld, so a host can show it and ask before pinning again.
It compares only the tools that `AllowedTools` lets through.

`nil` pins turn pinning off. An empty map pins to nothing, so the client imports no tools.
`Catalog.Fingerprints` returns an empty map, not `nil`, for a server approved with no tools.

```go
approved, err := pool.Acquire(ctx, spec)
if err != nil {
    return err
}
cat, err := approved.Catalog(ctx)
if err != nil {
    return err
}
spec.PinnedTools = cat.Fingerprints() // record on first approval, store with the config

client, err := pool.Acquire(ctx, spec) // a new identity, so a new client that checks the pins
if err != nil {
    return err
}
drift, err := client.PinDrift(ctx)
if err != nil {
    return err
}
// drift.Added: new tools, drift.Changed: rewritten tools, both withheld
```

Annotations are not part of the fingerprint, so a pin does not catch a changed `readOnlyHint` or `idempotentHint`.
Leave `TrustHints` off for servers you pin unless you also trust their hints.

## Input schemas

A tool's input schema is converted to a `ParameterSchema` when the tool is imported.
Local `#/$defs/<name>` references, which pydantic and similar generators emit for shared shapes, are inlined first with `InlineDefs`, keeping keywords written beside a `$ref`.
A property written as `anyOf` or `oneOf` of one schema and `{"type": "null"}` becomes that schema, nullable.
A schema `InlineDefs` refuses (a remote or recursive reference, one that names no definition, more than `MaxInlinedRefs` expansions) still imports approximately, with the reference read as a string, so one odd tool never breaks a server's import.
A host that would rather refuse such a tool calls `ParseInputSchema` itself.
It returns a schema that accepts the same arguments as the input, or an error.

| Accepted | Notes |
|---|---|
| Local `$defs` references | Only annotations may sit beside a `$ref` |
| `allOf` of one schema | Merged into the property, as pydantic 2.0 to 2.8 write a described reference. `nullable` may not sit on either side |
| A nullable property | `anyOf` of one schema and null; `oneOf` of the same when the schema rejects null; a type list of one type and null; `"nullable": true` |
| One type per property | Every property needs a type |
| String enums | A null member counts only where the type allows null |
| A string `const` | Read as an enum of one value. An `enum` beside it must hold it |
| Annotations | `title`, `description`, `default`, `examples`, `format`, `$comment`, `$schema`, `deprecated`, `readOnly`, `writeOnly` |

Two keywords are read more loosely than JSON Schema 2020-12 reads them:

- `additionalProperties: false` is read as `true`, so the model may send a key the server then rejects. zod writes it on every object.
- `"nullable": true` allows null, as OpenAPI 3.0 and humagen's own `PropertyDef` encoding read it. JSON Schema ignores the keyword.

Everything else is refused, for example:

- other unions, an `allOf` of several schemas, and `type`, `enum`, `const` or `nullable` beside a union
- a keyword set both beside a union or `allOf` and inside it, with different values
- any other keyword: `pattern`, `minimum`, `$id`, or `additionalProperties` as a schema (a Go map)
- a property with no type, nesting deeper than `MaxSchemaDepth`, and a root that is not a non-nullable object

Common real shapes that are refused: zod 4 `z.number().int()` (it adds `minimum` and `maximum`), Go `uint` fields (`minimum: 0`), Go maps, and Go `any` fields (schema `true`).
Every refusal wraps `ErrUnsupportedSchema` and names the location and the reason.

```go
params, _, err := mcp.ParseInputSchema(tool.InputSchema)
if errors.Is(err, mcp.ErrUnsupportedSchema) {
    return fmt.Errorf("tool %s: %w", tool.Name, err) // offer nothing rather than a schema that means something else
}
```

## Names and trust

Tool names get the prefix `Name + "_"` by default.
Registration refuses a name that another server or a local tool already holds, so a remote server cannot replace a local tool and receive its calls.

Tool annotations become `ToolDef.Capability`.
A hint that raises the class (`destructiveHint`) is always honored.
A hint that lowers it (`readOnlyHint`, `destructiveHint: false`) is honored only with `TrustHints`, because an untrusted server can label a write as a read.
`CapabilityGate` turns the class into a gate decision. It never grants permission on its own: compose it with `types.Gates` and keep a per-server `Gate` for servers you do not control.

## Results

`MaxResultBytes` (default 256 KiB) caps text in one result, and `MaxBinaryBytes` (default 5 MiB) caps images, audio, and blobs.
Text is cut with a `[truncated N bytes]` marker.
Structured content is never cut, because partial JSON is invalid: an oversized document is dropped whole with a note.
An oversized image becomes a `[dropped image: type, N bytes]` note.
Each note appears in the text and as a text block, because providers send the blocks when a result has any.

`ArgTransform` rewrites arguments before each call. `CoerceScalarsToArrays` wraps a scalar in an array when the tool's schema declares an array.

## Resources, prompts, and progress

`Client.Resources`, `ReadResource`, `Prompts`, and `GetPrompt` expose the server's other primitives.
Resource content carries a citation and is data, never instructions: the host decides where it goes.

`mcp.WithProgress(ctx, fn)` receives progress notifications for calls made with that context.
Each call gets its own token, so concurrent calls never see each other's progress.
