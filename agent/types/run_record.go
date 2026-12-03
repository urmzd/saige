package types

import (
	"encoding/json"
	"maps"
	"slices"
)

// Run record parts. A host that runs agents durably keeps a journal of each
// run as messages: the conversation, and internal system messages that record
// what happened to the run around it. These parts are those records. They are
// metadata: never sent to a provider (see IsMetadata and ModelView).

// RunPhase is a step in a run's lifecycle.
type RunPhase string

// Run phases. They are part of the persisted contract: never rename one.
const (
	RunAccepted  RunPhase = "accepted"
	RunStarted   RunPhase = "started"
	RunParked    RunPhase = "parked"
	RunResumed   RunPhase = "resumed"
	RunCompleted RunPhase = "completed"
	RunFailed    RunPhase = "failed"
	RunStopped   RunPhase = "stopped"
)

// StatusPart reports one step of a run's lifecycle. It travels in an internal
// system message. The host writes one for each step it takes the run through,
// after its ledger has recorded the step. The ledger stays the authority on
// whether a run is over: a status reports a step, and nothing should infer
// an ending from messages.
type StatusPart struct {
	Phase RunPhase `json:"phase"`
	// Attempt is the execution attempt that reached the step, from 1.
	Attempt int `json:"attempt,omitempty"`
	// Run and Agent name the run the status is about when it is not the run
	// whose journal holds it: a child run this run waits on. Both are empty
	// for the run's own status.
	Run   string `json:"run,omitempty"`
	Agent string `json:"agent,omitempty"`
	// Reason says why the run parked or stopped, in the words of whatever it
	// waits for or whoever asked.
	Reason string `json:"reason,omitempty"`
	// By names who asked for a stop. It is never sent to a model.
	By string `json:"by,omitempty"`
	// Questions are what a parked run waits on people for, in the order its
	// tool calls asked them, in the host's own form.
	Questions []json.RawMessage `json:"questions,omitempty"`
	// Answers are what a resumed run was answered with, in the order of the
	// park's questions, in the host's own form.
	Answers []json.RawMessage `json:"answers,omitempty"`
	// Error and Terminal describe a failure. Terminal reports that the host
	// will not try the run again.
	Error    string `json:"error,omitempty"`
	Terminal bool   `json:"terminal,omitempty"`
	// Forced and ForcedReason mark a completed run whose answer was forced at
	// a step limit: the work may be unfinished.
	Forced       bool   `json:"forced,omitempty"`
	ForcedReason string `json:"forced_reason,omitempty"`
}

// Kind implements Part.
func (StatusPart) Kind() PartKind { return KindStatus }
func (StatusPart) isPart()        {}
func (StatusPart) isSystemPart()  {}

// Money is an amount in integer micro-units of a currency: one US dollar is
// Micros 1_000_000 with Currency "USD". AsOf dates the price card it was
// priced from, when it has one.
type Money struct {
	Micros   int64  `json:"micros"`
	Currency string `json:"currency"`
	AsOf     string `json:"as_of,omitempty"`
}

// UsagePart records what model calls cost. It travels in an internal system
// message, one per model call as the call completes, or one for the whole of
// a child run once it has ended (Child set). A run's usage is the sum of its
// usage parts, each AccountingID counted once.
type UsagePart struct {
	// AccountingID keys the record: a reader that sums records counts each
	// one once, however often it is delivered.
	AccountingID string `json:"accounting_id"`
	// CallID is the key the agent loop gave the call (UsageDelta's
	// AccountingID), when it differs from AccountingID.
	CallID string `json:"call_id,omitempty"`
	// Child is the run id of a child run whose whole usage this is. Empty for
	// one model call.
	Child string `json:"child,omitempty"`
	Agent string `json:"agent,omitempty"`
	// Depth is how far below the run's own agent the spender was: 0 for the
	// run's agent.
	Depth int    `json:"depth,omitempty"`
	Model string `json:"model,omitempty"`
	// Calls is the number of model calls the record covers. Zero means one.
	Calls int `json:"calls,omitempty"`
	// Requests is the number of vendor requests, when more than one.
	Requests           int                    `json:"requests,omitempty"`
	PromptTokens       int                    `json:"prompt_tokens,omitempty"`
	CachedPromptTokens int                    `json:"cached_prompt_tokens,omitempty"`
	CacheWriteTokens   int                    `json:"cache_write_tokens,omitempty"`
	CompletionTokens   int                    `json:"completion_tokens,omitempty"`
	ServerToolUses     map[ServerToolKind]int `json:"server_tool_uses,omitempty"`
	CacheHit           bool                   `json:"cache_hit,omitempty"`
	// Cost is what the record cost. OtherCosts holds amounts in other
	// currencies, never converted. Unpriced counts calls with no price.
	Cost       *Money  `json:"cost,omitempty"`
	OtherCosts []Money `json:"other_costs,omitempty"`
	Unpriced   int     `json:"unpriced,omitempty"`
	// ContextWindow is the serving model's context window, in tokens.
	ContextWindow int `json:"context_window,omitempty"`
	// FirstTokenMS is how long the call took to produce its first output,
	// and DurationMS how long it took in all, in milliseconds. Zero when not
	// measured.
	FirstTokenMS int64 `json:"first_token_ms,omitempty"`
	DurationMS   int64 `json:"duration_ms,omitempty"`
}

// Kind implements Part.
func (UsagePart) Kind() PartKind { return KindUsage }
func (UsagePart) isPart()        {}
func (UsagePart) isSystemPart()  {}

// ActionPart records a side effect a run's tool took outside the
// conversation, such as a message a connector posted or an issue it moved.
// Target and Address name what it acted on and what it produced, as the
// host's address URIs, and Detail is the action's own result, as JSON. An
// action that failed is recorded with Error.
type ActionPart struct {
	Name    string          `json:"name"`
	Target  string          `json:"target,omitempty"`
	Summary string          `json:"summary,omitempty"`
	Address string          `json:"address,omitempty"`
	Detail  json.RawMessage `json:"detail,omitempty"`
	Error   string          `json:"error,omitempty"`
}

// Kind implements Part.
func (ActionPart) Kind() PartKind { return KindAction }
func (ActionPart) isPart()        {}
func (ActionPart) isSystemPart()  {}

// RepositoryContextPart records the repository guidance a turn was given, by
// provenance: which files, at which commit, and what became of each. It
// carries no file body.
type RepositoryContextPart struct {
	Repository    string              `json:"repository"`
	Ref           string              `json:"ref"`
	Digest        string              `json:"digest"`
	Files         []RepositoryContext `json:"files"`
	OfferedSkills []string            `json:"offered_skills,omitempty"`
}

// RepositoryContext is one file of a RepositoryContextPart: its path, format
// and hash, and whether it was given, and why not.
type RepositoryContext struct {
	Path     string   `json:"path"`
	Format   string   `json:"format"`
	Hash     string   `json:"hash"`
	Bytes    int      `json:"bytes"`
	Scope    []string `json:"scope,omitempty"`
	Status   string   `json:"status"`
	Reason   string   `json:"reason,omitempty"`
	Stripped int      `json:"stripped,omitempty"`
}

// Kind implements Part.
func (RepositoryContextPart) Kind() PartKind { return KindRepositoryContext }
func (RepositoryContextPart) isPart()        {}
func (RepositoryContextPart) isSystemPart()  {}

func (p StatusPart) clone() StatusPart {
	p.Questions = cloneRaw(p.Questions)
	p.Answers = cloneRaw(p.Answers)
	return p
}

func (p UsagePart) clone() UsagePart {
	if p.Cost != nil {
		c := *p.Cost
		p.Cost = &c
	}
	p.OtherCosts = slices.Clone(p.OtherCosts)
	p.ServerToolUses = maps.Clone(p.ServerToolUses)
	return p
}

func (p RepositoryContextPart) clone() RepositoryContextPart {
	p.Files = slices.Clone(p.Files)
	for i := range p.Files {
		p.Files[i].Scope = slices.Clone(p.Files[i].Scope)
	}
	p.OfferedSkills = slices.Clone(p.OfferedSkills)
	return p
}

func cloneRaw(rs []json.RawMessage) []json.RawMessage {
	if rs == nil {
		return nil
	}
	out := make([]json.RawMessage, len(rs))
	for i, r := range rs {
		out[i] = slices.Clone(r)
	}
	return out
}
