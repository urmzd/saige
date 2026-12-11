package native

import (
	"bytes"
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"

	sdkagent "github.com/urmzd/humagen-sdk/agent"
	sdktypes "github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/orchestration/event"
)

// Translator converts humagen's typed deltas into event bodies.
//
// Its state is the arguments of the turn's tool calls and the citations it
// has published. humagen names the tool on every tool delta, but it does not
// repeat the arguments: they arrive once, on the PartEnd that completes the
// model's call, and again on the BeforeTool hook as the tool is about to run
// with them. The translator keeps them by call id so that the executing
// ToolCall and the ToolDone can carry them. A Translator is made per turn with
// NewTranslator and is safe for concurrent use, because hooks call it from the
// goroutines that run tools.
type Translator struct {
	redact ToolArguments

	mu sync.Mutex
	// asked holds the arguments the model sent for each call, and ran the
	// ones each call ran with, rendered, by scoped call id. They are kept
	// apart because a tool can start running (and an approval can have
	// edited its arguments) before its executing event is translated.
	asked map[string]rendered
	ran   map[string]rendered
	// parts maps an open tool call part to its call id and the argument
	// fragments streamed for it, by scoped part index.
	parts map[string]*openCall
	// cited holds the citations published so far, by citeKey.
	cited map[string]struct{}
}

// rendered is a call's arguments as an event carries them.
type rendered struct {
	json  json.RawMessage
	bytes int
}

type openCall struct {
	id   string
	name string
	args strings.Builder
	// steps is how many steps of event.ToolArgumentsStep the arguments had
	// passed when their size was last published.
	steps int
}

// ToolArguments rewrites a tool call's arguments before any event carries
// them. It receives the tool's name and the arguments as compact JSON, and
// returns what to publish: the same bytes, a scrubbed JSON object, or nil to
// leave them out. What it returns is not checked for being JSON beyond what
// publishing needs; a result that is not valid JSON is left out.
//
// It changes only what is published. The tool runs with, and the model sees,
// the arguments it was called with.
type ToolArguments func(tool string, args json.RawMessage) json.RawMessage

// NewTranslator returns a translator for one turn. A zero Translator works
// too.
func NewTranslator() *Translator { return newTranslator(nil) }

func newTranslator(redact ToolArguments) *Translator {
	return &Translator{redact: redact}
}

// maps makes the zero value usable. The caller holds mu.
func (t *Translator) maps() {
	if t.asked == nil {
		t.asked = map[string]rendered{}
	}
	if t.ran == nil {
		t.ran = map[string]rendered{}
	}
	if t.parts == nil {
		t.parts = map[string]*openCall{}
	}
	if t.cited == nil {
		t.cited = map[string]struct{}{}
	}
}

// Delta maps one humagen delta to an event body. The second result reports
// whether this delta becomes an event at all.
//
// Most deltas do not. humagen's delta set is a rendering protocol (part starts
// and ends, token usage, handoffs), while the catalog is a published
// contract. Rather than invent types for the rest, this package publishes the
// ones that mean something to a subscriber and drops the framing:
//
//	PartDelta with Text                          -> run.delta.text.v1
//	PartDelta with Thinking                      -> run.delta.thinking.v1
//	PartStart of a tool_call, ToolExecStartDelta -> run.delta.tool.call.v1
//	ToolExecEndDelta                             -> run.delta.tool.done.v1
//	CitationDelta                                -> run.delta.citation.v1
//	MarkerDelta                                  -> run.delta.tool.marker.v1
//	ToolExecDelta                                -> its inner delta's, nested
//
// A ToolExecDelta wraps a delta of an agent the turn's agent runs as a tool,
// at any depth. Its inner delta translates as above, and the body's Parent is
// the path of tool call ids, from the turn's own agent down, of the calls it
// came through, so that a nested agent's text never reads as part of the
// turn's answer. The turn's own agent's bodies have no Parent. A nested
// agent's MarkerDelta is not wrapped: humagen forwards it with the call ids
// below the turn's agent joined by "/" in front of its own, and the
// translator splits them back into Parent.
//
// The executing delta.tool.call and the delta.tool.done carry the call's
// arguments (see event.MaxToolArguments and ToolArguments). The requested
// one never does: it is published as the model starts the call, before its
// arguments exist, and no argument is published before the call is complete,
// because ToolArguments scrubs whole arguments and cannot scrub a fragment.
// A delta.tool.marker carries none: a subscriber finds them on the call it
// names.
//
// A model can take a long time to write a call's arguments, a file's whole
// content for one, and until it has there is nothing else to publish. So the
// requested delta.tool.call is repeated while the arguments arrive, with the
// same id, name and Parent, and ArgumentsBytes set to the bytes received so
// far: once each time they pass another event.ToolArgumentsStep, not once per
// fragment, so a long call cannot flood the bus. Arguments that never reach
// the first step repeat nothing, and neither does a call with no id, which a
// subscriber could not tell from a second call. A producer that sends a call
// whole, with no fragments, repeats nothing either.
//
// A CitationDelta is a source a tool attributed its result to, numbered by
// the citing agent: its label is the marker that agent's answer uses. The
// turn's retrieved passages are published as citations too, before the agent
// starts (see Citations). A citation is published once per agent, marker and
// source: a CitationDelta that repeats one already published, by retrieval
// or by an earlier call, is dropped, and the first one stands. One that names
// a source already published under another marker is kept, because the answer
// can use that marker and a reader has to be able to resolve it.
//
// Three deltas are not translated here, for reasons worth stating:
//
//   - ErrorDelta becomes the turn's error, not an event. Failure is a run
//     lifecycle fact and orchestration/runtime publishes it with the attempt and
//     terminality a subscriber needs; a bare error event mid-stream would say
//     less and could contradict the lifecycle event that follows.
//   - StoppedDelta becomes Result.Stopped for the same reason: a stopped run
//     is announced by the host as run.stopped.v1, once, with the attempt.
//   - UsageDelta is accounting, and Runner.Run publishes it as run.usage.v1
//     with what only the runner knows: the call's key, the model's price and
//     its context window. Connectors do not render that kind, so token counts
//     never reach a Slack thread.
func (t *Translator) Delta(d sdktypes.Delta) (event.Body, bool) { return t.delta(nil, d) }

// delta translates d, a delta of the agent at path: the tool call ids, from
// the turn's own agent down, of the calls it runs under, nil for the turn's
// own agent. Part and call ids are only unique within one agent's stream, so
// a nested agent's are kept apart from its parent's by the path's scope.
func (t *Translator) delta(path []string, d sdktypes.Delta) (event.Body, bool) {
	scope := scopeOf(path)
	switch v := d.(type) {
	case sdktypes.PartDelta:
		switch {
		case v.Text != "":
			return event.Text{Text: v.Text, Parent: path}, true
		case v.Thinking != "":
			return event.Thinking{Text: v.Thinking, Parent: path}, true
		case v.Args != "":
			c, ok := t.fragment(scope, v.Index, v.Args)
			if !ok {
				return nil, false
			}
			c.Parent = path
			return c, true
		default:
			return nil, false
		}

	case sdktypes.PartStart:
		if v.Kind != sdktypes.KindToolCall {
			// A tool call part that never ended is over once another
			// part starts at its index: what streams there now is not
			// that call's arguments.
			t.forget(scope, v.Index)
			return nil, false
		}
		t.open(scope, v.Index, v.ID, v.Name)
		return event.ToolCall{
			ID: v.ID, Name: v.Name, Phase: event.PhaseRequested, Parent: path,
		}, true

	case sdktypes.PartEnd:
		t.close(scope, v)
		return nil, false

	case sdktypes.ToolExecStartDelta:
		args := t.requested(keyInScope(scope, v.ToolCallID))
		return event.ToolCall{
			ID: v.ToolCallID, Name: v.Name, Phase: event.PhaseExecuting,
			Arguments: args.json, ArgumentsBytes: args.bytes, Parent: path,
		}, true

	case sdktypes.ToolExecEndDelta:
		args, recorded := t.executed(keyInScope(scope, v.ToolCallID))
		return event.ToolDone{
			ID:                     v.ToolCallID,
			Name:                   v.Name,
			Result:                 v.Result,
			Error:                  v.Error,
			Arguments:              args.json,
			ArgumentsBytes:         args.bytes,
			Parent:                 path,
			ArgumentsFromExecution: recorded,
		}, true

	case sdktypes.CitationDelta:
		return t.citation(path, v)

	case sdktypes.MarkerDelta:
		return marker(path, v), true

	case sdktypes.ToolExecDelta:
		// A streaming tool or sub-agent nested inside a tool call. Its inner
		// deltas are the agent's work, so they translate the same way, under
		// the call. The full slice expression keeps a sibling's path from
		// sharing this one's backing array.
		return t.delta(append(path[:len(path):len(path)], v.ToolCallID), v.Inner)

	default:
		return nil, false
	}
}

// citation translates a source a tool attributed its result to. A citation
// with nothing to show (no source and no quote) is dropped, and so is one
// already published (see Delta).
func (t *Translator) citation(path []string, v sdktypes.CitationDelta) (event.Body, bool) {
	c := v.Citation
	quote := strings.TrimSpace(c.Quote)
	if c.URI == "" && c.Title == "" && quote == "" {
		return nil, false
	}
	body := event.Citation{
		Label:      c.Marker(),
		Text:       quote,
		Source:     event.Provenance{SourceURI: c.URI, DocumentTitle: c.Title},
		Index:      max(c.Ordinal-1, 0),
		ToolCallID: v.ToolCallID,
		Parent:     path,
	}
	if !t.cite(body) {
		return nil, false
	}
	return body, true
}

// published records citations published without the translator, the turn's
// retrieved passages, so that a CitationDelta repeating one is dropped.
func (t *Translator) published(bodies []event.Body) {
	for _, b := range bodies {
		if c, ok := b.(event.Citation); ok {
			t.cite(c)
		}
	}
}

// cite records c and reports whether it is new.
func (t *Translator) cite(c event.Citation) bool {
	key := citeKey(c)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.maps()
	if _, dup := t.cited[key]; dup {
		return false
	}
	t.cited[key] = struct{}{}
	return true
}

// citeKey is what makes two citations the same: the agent that cites, the
// marker, and the source. A source is its URI when it has one, as humagen's
// citation registry identifies it, then its document id, then its title.
func citeKey(c event.Citation) string {
	src := c.Source
	var key string
	switch {
	case src.SourceURI != "":
		key = "uri:" + strings.ToLower(src.SourceURI)
	case src.DocumentUUID != "":
		key = "doc:" + src.DocumentUUID
	default:
		key = "title:" + strings.ToLower(src.DocumentTitle)
	}
	return scopeOf(c.Parent) + "|" + c.Label + "|" + key
}

// marker translates a tool call that waits for a decision. Its arguments and
// each marker's metadata are left out: the arguments are published, redacted,
// on the call's own events, and the metadata is the consumer's, with no
// contract to publish. So is the interrupt's payload, which for an approval
// is the call with its arguments.
func marker(path []string, v sdktypes.MarkerDelta) event.ToolMarker {
	ids := append(path[:len(path):len(path)], strings.Split(v.ToolCallID, "/")...)
	out := event.ToolMarker{ID: ids[len(ids)-1], Name: v.ToolName}
	if len(ids) > 1 {
		out.Parent = ids[:len(ids)-1]
	}
	for _, m := range v.Markers {
		out.Markers = append(out.Markers, event.Marker{Kind: m.Kind, Message: m.Message})
	}
	if in := v.Interrupt; in != nil {
		out.Interrupt = &event.MarkerInterrupt{ID: in.ID, Kind: string(in.Kind), ExpiresAt: in.ExpiresAt}
	}
	return out
}

// Ran records the arguments a tool call is about to run with. They are what
// the ToolDone for the call carries, because an approval may have edited the
// ones the model sent; the executing ToolCall keeps carrying the model's. A
// call that never reaches its tool (its arguments did not parse, say) is
// reported with the model's. path is the tool call ids from the root agent
// down to the agent that made the call, empty for the root's own calls, as
// humagen's hooks report it (sdkagent.HookRun.Path).
func (t *Translator) Ran(callID, tool string, args map[string]any, path ...string) {
	if callID == "" {
		return
	}
	r := t.render(tool, args)
	t.mu.Lock()
	t.maps()
	t.ran[keyInScope(scopeOf(path), callID)] = r
	t.mu.Unlock()
}

// scopeOf encodes the agent's path without conflating one call ID containing a
// separator with several nested calls.
func scopeOf(path []string) string {
	var b strings.Builder
	for _, id := range path {
		b.WriteString(strconv.Itoa(len(id)))
		b.WriteByte(':')
		b.WriteString(id)
	}
	return b.String()
}

// keyInScope keeps the scope and local identifier distinct even when an ID
// contains punctuation.
func keyInScope(scope, id string) string { return strconv.Itoa(len(scope)) + ":" + scope + id }

// hooks feeds the translator the arguments each tool runs with.
func (t *Translator) hooks() sdkagent.Hooks {
	return sdkagent.Hooks{
		Name: "orchestration-tool-arguments",
		BeforeTool: func(_ context.Context, ev *sdkagent.BeforeToolEvent) error {
			t.Ran(ev.Call.ID, ev.Call.Name, ev.Arguments, ev.Path...)
			return nil
		},
	}
}

func partKey(scope string, index int) string { return keyInScope(scope, strconv.Itoa(index)) }

func (t *Translator) open(scope string, index int, id, name string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.maps()
	t.parts[partKey(scope, index)] = &openCall{id: id, name: name}
}

// forget drops the open tool call part at index, if there is one.
func (t *Translator) forget(scope string, index int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.parts, partKey(scope, index))
}

// fragment keeps a fragment of an open tool call part's arguments. When it
// takes them past another event.ToolArgumentsStep, it returns the requested
// ToolCall that reports their size so far. A fragment that passes several
// steps at once is reported once, with the size it reached. The body carries
// the size alone, never the fragments. A fragment for a part that was never
// opened is dropped.
func (t *Translator) fragment(scope string, index int, args string) (event.ToolCall, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	c := t.parts[partKey(scope, index)]
	if c == nil {
		return event.ToolCall{}, false
	}
	c.args.WriteString(args)
	steps := c.args.Len() / event.ToolArgumentsStep
	if steps <= c.steps {
		return event.ToolCall{}, false
	}
	c.steps = steps
	if c.id == "" {
		return event.ToolCall{}, false
	}
	return event.ToolCall{
		ID: c.id, Name: c.name, Phase: event.PhaseRequested, ArgumentsBytes: c.args.Len(),
	}, true
}

// close records the arguments of a completed tool call part: the part's own,
// when the producer sent it whole, or the fragments streamed for it.
func (t *Translator) close(scope string, end sdktypes.PartEnd) {
	key := partKey(scope, end.Index)
	t.mu.Lock()
	open := t.parts[key]
	delete(t.parts, key)
	t.mu.Unlock()

	var r rendered
	var id string
	switch p := end.Part.(type) {
	case sdktypes.ToolCallPart:
		if p.ArgumentsError != "" {
			return
		}
		id = p.ID
		r = t.render(p.Name, p.Arguments)
	case nil:
		if open == nil {
			return
		}
		// A call streamed with no fragments was made with no arguments.
		var args map[string]any
		if open.args.Len() > 0 {
			if err := json.Unmarshal([]byte(open.args.String()), &args); err != nil {
				return
			}
		}
		id = open.id
		r = t.render(open.name, args)
	default:
		return
	}
	if id == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.maps()
	t.asked[keyInScope(scope, id)] = r
}

// seed records the arguments of the root agent's tool calls in msg, a model
// message whose deltas the translator will not see.
func (t *Translator) seed(msg sdktypes.AssistantMessage) {
	for _, part := range msg.Parts {
		p, ok := part.(sdktypes.ToolCallPart)
		if !ok || p.ID == "" || p.ArgumentsError != "" {
			continue
		}
		r := t.render(p.Name, p.Arguments)
		t.mu.Lock()
		t.maps()
		t.asked[keyInScope("", p.ID)] = r
		t.mu.Unlock()
	}
}

// requested returns the arguments the model sent for a call.
func (t *Translator) requested(key string) rendered {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.asked[key]
}

// executed returns the arguments and whether the pre-dispatch hook captured
// them. If the hook was never reached, the arguments come from the model.
// It forgets the call after taking its arguments for ToolDone.
func (t *Translator) executed(key string) (rendered, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	r, ok := t.ran[key]
	if !ok {
		r = t.asked[key]
	}
	delete(t.ran, key)
	delete(t.asked, key)
	return r, ok
}

// render turns arguments into what an event carries: compact JSON with keys
// in sorted order, scrubbed by the deployment's ToolArguments, and left out
// when over event.MaxToolArguments. A call made with no arguments carries the
// empty object, so a reader can tell it from a call whose arguments were left
// out.
func (t *Translator) render(tool string, args map[string]any) rendered {
	if len(args) == 0 {
		return rendered{json: json.RawMessage(`{}`)}
	}
	b, err := json.Marshal(args)
	if err != nil {
		return rendered{}
	}
	if t.redact != nil {
		b = t.redact(tool, b)
		if len(bytes.TrimSpace(b)) == 0 {
			return rendered{}
		}
		var buf bytes.Buffer
		if err := json.Compact(&buf, b); err != nil {
			return rendered{}
		}
		b = buf.Bytes()
	}
	if len(b) > event.MaxToolArguments {
		return rendered{bytes: len(b)}
	}
	return rendered{json: b}
}
