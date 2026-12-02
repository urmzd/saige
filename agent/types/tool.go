package types

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
)

// ToolDef describes a tool's schema for the LLM.
type ToolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  ParameterSchema `json:"parameters"`
	// Capability classifies the tool's side effects so a policy can allow,
	// ask, or deny by class. It is never sent to the provider. The zero value
	// is treated as ToolCapabilityUnknown.
	Capability ToolCapability `json:"capability,omitempty"`
	// Volatile marks a tool that the same agent is not offered on every
	// turn, or whose definition differs from one caller to the next: a
	// person's own plugins, a tool server's catalog, a tool added for one
	// turn. ToolRegistry lists volatile tools after the others, so the tools
	// every turn shares stay one byte-stable prefix, and a provider that
	// caches a request prefix ends its tool breakpoint before them. It is
	// never sent to the provider.
	Volatile bool `json:"volatile,omitempty"`
}

// ToolCapability classifies what a tool can change.
type ToolCapability string

const (
	// ToolCapabilityUnknown means the side effects are not declared. Policies
	// should treat it like the most dangerous class they handle (fail closed).
	ToolCapabilityUnknown ToolCapability = "unknown"
	// ToolCapabilityRead reads state and changes nothing.
	ToolCapabilityRead ToolCapability = "read"
	// ToolCapabilityWrite creates or changes state that can be restored.
	ToolCapabilityWrite ToolCapability = "write"
	// ToolCapabilityDestructive deletes data, spends money, or has effects
	// outside this process that cannot be undone.
	ToolCapabilityDestructive ToolCapability = "destructive"
)

// Effective maps the zero value and unrecognized values to ToolCapabilityUnknown.
func (c ToolCapability) Effective() ToolCapability {
	switch c {
	case ToolCapabilityRead, ToolCapabilityWrite, ToolCapabilityDestructive:
		return c
	default:
		return ToolCapabilityUnknown
	}
}

// JSON Schema type names for ParameterSchema.Type and PropertyDef.Type.
const (
	SchemaObject  = "object"
	SchemaString  = "string"
	SchemaInteger = "integer"
	SchemaNumber  = "number"
	SchemaBoolean = "boolean"
	SchemaArray   = "array"
	SchemaNull    = "null"
)

// ParameterSchema is a JSON-Schema-like definition for tool parameters. Its
// json tags match JSON Schema keywords, so a standard object schema
// unmarshals into it; keywords it does not model are ignored.
type ParameterSchema struct {
	Type       string                 `json:"type"`
	Required   []string               `json:"required,omitempty"`
	Properties map[string]PropertyDef `json:"properties,omitempty"`
}

// PropertyDef describes a single parameter property using JSON Schema fields.
type PropertyDef struct {
	// Nullable permits JSON null in addition to Type.
	// The parent schema's Required list controls field presence.
	Nullable    bool                   `json:"nullable,omitempty"`
	Type        string                 `json:"type"`
	Description string                 `json:"description,omitempty"`
	Enum        []string               `json:"enum,omitempty"`
	Items       *PropertyDef           `json:"items,omitempty"`
	Properties  map[string]PropertyDef `json:"properties,omitempty"`
	Required    []string               `json:"required,omitempty"`
	Default     any                    `json:"default,omitempty"`
}

// Tool is the base interface all tools implement.
//
// Execute must be safe for concurrent use unless the agent uses
// WithSequentialTools: two calls in one turn run on the same instance
// concurrently.
type Tool interface {
	Definition() ToolDef
	Execute(ctx context.Context, args map[string]any) (string, error)
}

// ── Rich (multi-modal) tool output ──────────────────────────────────

// ToolResult is the structured, multi-modal output of a tool execution and the
// return value of the optional RichTool interface. Parts is the output in
// order; its text projection (Text) is what humans see in
// ToolExecEndDelta.Result. A result whose parts a model cannot take natively
// is handled by the modality conversion policy, which rejects it by default.
type ToolResult struct {
	Parts   []ToolOutputPart
	IsError bool // true when this result represents a tool error
	// Citations attributes this result to its sources. A search or retrieval
	// tool fills it so its sources land in the same run-wide registry, and get
	// the same numbering, as sources the provider found through its own
	// server-side search. Producers leave Ordinal zero; the agent assigns it.
	Citations []Citation
}

// Text is the text projection of the result: its text and JSON parts joined
// by newlines.
func (r ToolResult) Text() string { return outputText(r.Parts) }

// HasMedia reports whether the result carries a media part.
func (r ToolResult) HasMedia() bool { return outputHasMedia(r.Parts) }

// RichTool is an OPTIONAL extension interface. A tool that implements it can
// return structured multi-modal output. The agent loop prefers ExecuteRich when
// a tool implements RichTool; otherwise it calls Execute and wraps the string.
// RichTool embeds Tool, so a RichTool is always a valid Tool: Execute remains
// the text-only fallback (typically `r, err := ExecuteRich(...); return r.Text(), err`).
type RichTool interface {
	Tool
	ExecuteRich(ctx context.Context, args map[string]any) (ToolResult, error)
}

// TextResult builds a plain-text ToolResult.
func TextResult(text string) ToolResult { return ToolResult{Parts: []ToolOutputPart{Text(text)}} }

// ImageResult builds a ToolResult carrying text followed by one image.
func ImageResult(text string, mediaType MediaType, data []byte) ToolResult {
	return ToolResult{Parts: []ToolOutputPart{Text(text), Image(Bytes(mediaType, data))}}
}

// ToolFunc adapts a plain function into a Tool.
type ToolFunc struct {
	Def ToolDef
	Fn  func(ctx context.Context, args map[string]any) (string, error)
}

// Definition calls f.
func (t *ToolFunc) Definition() ToolDef {
	return t.Def
}

// Execute calls f.
func (t *ToolFunc) Execute(ctx context.Context, args map[string]any) (string, error) {
	return t.Fn(ctx, args)
}

// ToolRegistry holds named tools. It is safe for concurrent use, and its
// zero value is an empty registry ready to use.
type ToolRegistry struct {
	mu    sync.RWMutex
	tools map[string]Tool
}

// NewToolRegistry creates a registry from the given tools.
func NewToolRegistry(tools ...Tool) *ToolRegistry {
	r := &ToolRegistry{tools: make(map[string]Tool, len(tools))}
	for _, t := range tools {
		r.tools[t.Definition().Name] = t
	}
	return r
}

// Get returns a tool by name.
func (r *ToolRegistry) Get(name string) (Tool, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.tools[name]
	return t, ok
}

// Register adds a tool to the registry.
func (r *ToolRegistry) Register(t Tool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.tools == nil {
		r.tools = map[string]Tool{}
	}
	r.tools[t.Definition().Name] = t
}

// ErrToolExists reports a registration whose name is already taken.
var ErrToolExists = errors.New("tool already registered")

// RegisterUnique adds a tool unless a tool with the same name is registered.
// The check and the insert happen under one lock, so two concurrent callers
// cannot both register the name. The error wraps ErrToolExists and names the
// tool.
func (r *ToolRegistry) RegisterUnique(t Tool) error {
	name := t.Definition().Name
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.tools[name]; ok {
		return fmt.Errorf("%w: %s", ErrToolExists, name)
	}
	if r.tools == nil {
		r.tools = map[string]Tool{}
	}
	r.tools[name] = t
	return nil
}

// Unregister removes the named tool and reports whether it was registered.
func (r *ToolRegistry) Unregister(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.tools[name]
	delete(r.tools, name)
	return ok
}

// As finds the first tool of type T in the chain that starts at t and
// follows Unwrap() Tool methods, as decorators such as tracing and caching
// implement. It reports false when no tool in the chain has type T.
func As[T any](t Tool) (T, bool) {
	for t != nil {
		if v, ok := t.(T); ok {
			return v, true
		}
		u, ok := t.(interface{ Unwrap() Tool })
		if !ok {
			break
		}
		t = u.Unwrap()
	}
	var zero T
	return zero, false
}

// Definitions returns all tool definitions.
func (r *ToolRegistry) Definitions() []ToolDef {
	r.mu.RLock()
	defer r.mu.RUnlock()
	defs := make([]ToolDef, 0, len(r.tools))
	for _, t := range r.tools {
		defs = append(defs, t.Definition())
	}
	sort.Slice(defs, func(i, j int) bool { return toolBefore(defs[i], defs[j]) })
	return defs
}

// toolBefore is the order a registry lists tools in: every tool that is not
// Volatile, then the volatile ones, each group by name. A turn that gains or
// loses a volatile tool then sends the same bytes up to the last stable one.
func toolBefore(a, b ToolDef) bool {
	if a.Volatile != b.Volatile {
		return !a.Volatile
	}
	return a.Name < b.Name
}

// All returns every registered tool, sorted by name so callers that rebuild a
// registry (Configure, snapshotting) produce a deterministic order.
func (r *ToolRegistry) All() []Tool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.tools))
	for n := range r.tools {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]Tool, 0, len(names))
	for _, n := range names {
		out = append(out, r.tools[n])
	}
	return out
}

// Execute runs a tool by name.
func (r *ToolRegistry) Execute(ctx context.Context, name string, args map[string]any) (string, error) {
	r.mu.RLock()
	t, ok := r.tools[name]
	r.mu.RUnlock()
	if !ok {
		return "", r.NotFound(name)
	}
	return t.Execute(ctx, args)
}
