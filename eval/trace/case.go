// Package evaltrace captures and replays recorded evaluation cases.
package evaltrace

import (
	"errors"

	"github.com/urmzd/humagen-sdk/agent/types"
)

// ErrInvalid identifies malformed or inconsistent replay evidence.
var ErrInvalid = errors.New("evals: invalid")

func init() { types.RegisterWireSentinel("eval.trace.invalid", ErrInvalid) }

// CheckKind is one deterministic test of an answer.
type CheckKind string

const (
	// Contains passes when the answer includes the value, ignoring case.
	Contains CheckKind = "contains"
	// NotContains passes when the answer does not include the value.
	NotContains CheckKind = "not_contains"
	// Matches passes when the answer matches the value as a regular expression.
	Matches CheckKind = "matches"
	// Equals passes when the answer is the value, ignoring surrounding space.
	Equals CheckKind = "equals"
	// Within passes when the run ended within the value, in milliseconds.
	Within CheckKind = "within_ms"
)

// Check is one test applied to an agent's answer.
type Check struct {
	Kind  CheckKind `json:"kind"`
	Value string    `json:"value"`
}

// Case is one input and what a good result looks like.
type Case struct {
	Trace *Trace `json:"trace,omitempty"`
	ID    string `json:"id"`
	// Input is the request sent to an agent, or the query sent to a source.
	Input string `json:"input"`
	// Checks apply to an agent's answer. Every one must pass.
	Checks []Check `json:"checks,omitempty"`
	// Expect names the documents, by title, that a knowledge query should
	// retrieve. The case passes when at least one ranks in the top K.
	Expect []string `json:"expect,omitempty"`
}
