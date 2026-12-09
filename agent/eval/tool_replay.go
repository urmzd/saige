package eval

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
)

// ErrToolReplayMiss means no unused recording matches the call.
var ErrToolReplayMiss = errors.New("eval: no matching recorded tool result")

// RecordedToolResult stores the outcome of one tool call. Arguments must be a JSON object.
type RecordedToolResult struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
	Result    string          `json:"result,omitempty"`
	Error     string          `json:"error,omitempty"`
}

type replayCall struct {
	name      string
	arguments string
}

type replayOutcome struct {
	result string
	err    string
}

// ToolReplay returns recorded outcomes without calling live tools. Create one per evaluation.
// It is safe for concurrent calls and returns repeated outcomes in their recorded order.
type ToolReplay struct {
	mu       sync.Mutex
	outcomes map[replayCall][]replayOutcome
	err      error
}

// NewToolReplay prepares the recorded outcomes. The caller retains ownership of results.
func NewToolReplay(results []RecordedToolResult) (*ToolReplay, error) {
	replay := &ToolReplay{outcomes: make(map[replayCall][]replayOutcome)}
	for i, result := range results {
		arguments, err := replayArguments(result.Arguments)
		if result.Name == "" || err != nil {
			return nil, fmt.Errorf("eval: invalid recorded tool call at index %d", i)
		}
		call := replayCall{name: result.Name, arguments: arguments}
		replay.outcomes[call] = append(replay.outcomes[call], replayOutcome{result: result.Result, err: result.Error})
	}
	return replay, nil
}

// Execute consumes one outcome. A recorded tool failure returns its result and error.
func (r *ToolReplay) Execute(name string, args map[string]any) (string, error) {
	raw, err := json.Marshal(args)
	var arguments string
	if err == nil {
		arguments, err = replayArguments(raw)
	}
	call := replayCall{name: name, arguments: arguments}

	r.mu.Lock()
	defer r.mu.Unlock()
	outcomes := r.outcomes[call]
	if err != nil || len(outcomes) == 0 {
		miss := fmt.Errorf("%w for %q", ErrToolReplayMiss, name)
		if r.err == nil {
			r.err = miss
		}
		return "", miss
	}
	outcome := outcomes[0]
	if len(outcomes) == 1 {
		delete(r.outcomes, call)
	} else {
		outcomes[0] = replayOutcome{}
		r.outcomes[call] = outcomes[1:]
	}
	if outcome.err != "" {
		return outcome.result, fmt.Errorf("recorded tool failure: %s", outcome.err)
	}
	return outcome.result, nil
}

// Err returns the first replay miss, even when the agent handled that miss as a tool error.
// Recorded tool failures do not count as replay misses.
func (r *ToolReplay) Err() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.err
}

// Match structurally equivalent objects without rounding numbers. Recorded and live
// arguments must keep the same JSON number spelling.
func replayArguments(raw []byte) (string, error) {
	if !json.Valid(raw) {
		return "", errors.New("invalid JSON arguments")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var object map[string]any
	if err := decoder.Decode(&object); err != nil || object == nil {
		return "", errors.New("arguments must be a JSON object")
	}
	key, err := json.Marshal(object)
	return string(key), err
}
