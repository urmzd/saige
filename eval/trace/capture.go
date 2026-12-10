package evaltrace

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/orchestration/event"
	"github.com/urmzd/humagen-sdk/orchestration/journal"
)

// Capture converts the events of one authorized run to a portable case.
// Dual-published journals carry the same call twice. Prefer the legacy
// completion stream when present to preserve the existing capture contract.
func Capture(run, id, input string, checks []Check, retrieval *Retrieval, events []event.Envelope) (Case, error) {
	events = slices.Clone(events)
	for _, e := range events {
		if e.Run != "" && e.Run != run {
			return Case{}, fmt.Errorf("%w: mixed run journal", ErrInvalid)
		}
	}
	sequenced := !slices.ContainsFunc(events, func(e event.Envelope) bool { return e.Seq == 0 })
	slices.SortStableFunc(events, func(a, b event.Envelope) int {
		if sequenced {
			return cmp.Compare(a.Seq, b.Seq)
		}
		return a.Time.Compare(b.Time)
	})
	type callKey struct{ path, id string }
	key := func(path []string, id string) callKey {
		raw, _ := json.Marshal(path)
		if len(path) == 0 {
			raw = nil
		}
		return callKey{string(raw), id}
	}
	legacy := map[callKey]bool{}
	for _, e := range events {
		if d, ok := e.Data.(event.ToolDone); ok && d.ID != "" {
			legacy[key(d.Parent, d.ID)] = true
		}
	}
	t := Trace{Run: run, Tools: []ToolResult{}, Retrieval: retrieval}
	seen := map[string]bool{}
	for _, e := range events {
		if e.ID != "" && seen[e.ID] {
			continue
		}
		seen[e.ID] = true
		var done event.ToolDone
		switch b := e.Data.(type) {
		case event.ToolDone:
			done = b
		case event.MessageDelta:
			if b.Kind != types.WireToolExecEnd {
				continue
			}
			d, _, err := journal.DecodeDelta(b)
			if err != nil {
				return Case{}, err
			}
			end := d.(types.ToolExecEndDelta)
			if legacy[key(b.Parent, end.ToolCallID)] {
				continue
			}
			done = event.ToolDone{Name: end.Name, Result: end.Result, Error: end.Error}
			if end.Arguments != nil {
				done.Arguments = end.Arguments.JSON
				done.ArgumentsBytes = end.Arguments.Bytes
			}
		default:
			continue
		}
		if done.ArgumentsBytes > len(done.Arguments) || len(done.Arguments) == 0 {
			return Case{}, fmt.Errorf("%w: recorded tool arguments were omitted; this run cannot replay", ErrInvalid)
		}
		t.Tools = append(t.Tools, ToolResult{Name: done.Name, Arguments: bytes.Clone(done.Arguments), Result: done.Result, Error: done.Error})
	}
	if err := t.Validate(); err != nil {
		return Case{}, err
	}
	return Case{ID: id, Input: input, Checks: slices.Clone(checks), Trace: &t}, nil
}
