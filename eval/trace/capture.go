package evaltrace

import (
	"bytes"
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/orchestration/event"
	"github.com/urmzd/humagen-sdk/orchestration/journal"
)

// Capture converts the events of one authorized run to a portable case.
// Dual-published journals carry the same call twice. Prefer the legacy
// completion stream when present to preserve the existing capture contract.
//
// Only the calls of the run's own agent are captured. A nested agent's calls
// (events with a Parent) belong to the outcome of the call that delegated to
// it. Capture refuses a run whose journal does not hold a call's arguments or
// holds only a cut result for it. The case keeps its own copy of retrieval.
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
	legacy := map[string]bool{}
	for _, e := range events {
		if d, ok := e.Data.(event.ToolDone); ok && d.ID != "" && len(d.Parent) == 0 {
			legacy[d.ID] = true
		}
	}
	t := Trace{Run: run, Tools: []ToolResult{}, Retrieval: retrieval.clone()}
	seen := map[string]bool{}
	for _, e := range events {
		if e.ID != "" && seen[e.ID] {
			continue
		}
		seen[e.ID] = true
		var done event.ToolDone
		switch b := e.Data.(type) {
		case event.ToolDone:
			if len(b.Parent) > 0 {
				continue
			}
			done = b
		case event.MessageDelta:
			if b.Kind != types.WireToolExecEnd || len(b.Parent) > 0 {
				continue
			}
			d, _, err := journal.DecodeDelta(b)
			if err != nil {
				return Case{}, err
			}
			end := d.(types.ToolExecEndDelta)
			if legacy[end.ToolCallID] {
				continue
			}
			// The message model publishes a result cut to MaxToolOutput.
			// A cut result is not the outcome the model saw.
			if clipped(end.Result) || clipped(end.Error) {
				return Case{}, fmt.Errorf("%w: the journal holds only a cut result for call %q to %s; this run cannot replay", ErrInvalid, end.ToolCallID, end.Name)
			}
			done = event.ToolDone{ID: end.ToolCallID, Name: end.Name, Result: end.Result, Error: end.Error}
			if end.Arguments != nil {
				done.Arguments = end.Arguments.JSON
				done.ArgumentsBytes = end.Arguments.Bytes
			}
		default:
			continue
		}
		// A call made with no arguments is recorded as {}. No arguments at
		// all means the journal left them out: over the event bound, or
		// scrubbed away by the deployment.
		if done.ArgumentsBytes > len(done.Arguments) || len(done.Arguments) == 0 {
			return Case{}, fmt.Errorf("%w: the journal has no arguments for call %s (%s): they were over the event bound, scrubbed, or not valid JSON; this run cannot replay", ErrInvalid, done.ID, done.Name)
		}
		t.Tools = append(t.Tools, ToolResult{Name: done.Name, Arguments: bytes.Clone(done.Arguments), Result: done.Result, Error: done.Error})
	}
	if err := t.Validate(); err != nil {
		return Case{}, err
	}
	return Case{ID: id, Input: input, Checks: slices.Clone(checks), Trace: &t}, nil
}

// clippedSuffix ends the marker journal.Clip puts on text it cuts.
const clippedSuffix = " more bytes left out]"

// clipped reports whether s is text journal.Clip cut: at most MaxToolOutput
// bytes, ending in a marker whose count puts the original over the bound.
func clipped(s string) bool {
	if len(s) > event.MaxToolOutput || !strings.HasSuffix(s, clippedSuffix) {
		return false
	}
	cut := strings.LastIndex(s, "\n[")
	if cut < 0 {
		return false
	}
	left, err := strconv.Atoi(s[cut+2 : len(s)-len(clippedSuffix)])
	return err == nil && left > 0 && cut+left > event.MaxToolOutput
}
