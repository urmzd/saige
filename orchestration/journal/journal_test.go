package journal_test

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	saigetypes "github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/orchestration/event"
	"github.com/urmzd/humagen-sdk/orchestration/journal"
)

var at = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

// storedJournal returns bodies as a run published them, each through JSON
// and back, as a host reads a stored journal.
func storedJournal(t *testing.T, bodies ...event.Body) []event.Envelope {
	t.Helper()
	out := make([]event.Envelope, 0, len(bodies))
	for i, b := range bodies {
		e := event.Envelope{ID: "r1:" + string(rune('a'+i)), Source: "orchestration://run/r1", Type: b.Type(),
			Channel: "slack://T1/C1", Time: at, Hops: 1, Tenant: "acme", Run: "r1", Seq: uint64(i + 1), Data: b}
		raw, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		var back event.Envelope
		if err := json.Unmarshal(raw, &back); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
		out = append(out, back)
	}
	return out
}

func raw(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// messages reads a journal and fails the test on an error.
func messages(t *testing.T, j []event.Envelope) []saigetypes.Message {
	t.Helper()
	got, err := journal.Messages(j)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// encoded is each message as its run.message.v1 body, for comparing.
func encoded(t *testing.T, msgs []saigetypes.Message) []string {
	t.Helper()
	out := make([]string, len(msgs))
	for i, m := range msgs {
		b, err := journal.EncodeMessage(m, nil)
		if err != nil {
			t.Fatal(err)
		}
		out[i] = string(raw(t, b))
	}
	return out
}

// A journal written with the legacy run types reads into the message model:
// each record becomes an internal system message, and the deltas of the
// run's own agent fold into its assistant messages and tool results.
func TestALegacyJournalReadsIntoMessages(t *testing.T) {
	q := event.Question{ID: "q1", Kind: event.QuestionApproval, Prompt: "May I deploy?",
		Tool: &event.QuestionTool{Name: "deploy", CallID: "c2", Arguments: json.RawMessage(`{"env":"prod"}`)}}
	ans := event.Answer{QuestionID: "q1", Decision: event.DecisionApprove, By: "ana", At: at}
	cost := &event.Cost{Micros: 1250, Currency: "USD", AsOf: "2026-07-24"}
	j := storedJournal(t,
		event.Accepted{},
		event.Started{Attempt: 1},
		event.ContextLoaded{Repository: "github.com/acme/site", Ref: "abc", Digest: "sha256:m",
			Files: []event.ContextFile{{Path: "AGENTS.md", Format: "agents-md", Hash: "h", Bytes: 4, Status: "given"}}},
		event.Citation{Label: "[1]", Text: "a passage", Source: event.Provenance{SourceURI: "kb://doc"}},
		event.Thinking{Text: "Look it "},
		event.Thinking{Text: "up."},
		event.Text{Text: "Let me "},
		event.Text{Text: "check."},
		event.ToolCall{ID: "c1", Name: "search", Phase: event.PhaseRequested},
		event.ToolCall{ID: "c1", Name: "search", Phase: event.PhaseRequested, ArgumentsBytes: 1100},
		event.UsageCall{AccountingID: "r1/a1/1", Agent: "ops", Model: "m", Requests: 1, PromptTokens: 900,
			CompletionTokens: 40, Cost: cost, ContextWindow: 200000,
			ServerToolUses: map[string]int{"web_search": 1}},
		event.ToolCall{ID: "c1", Name: "search", Phase: event.PhaseExecuting, Arguments: json.RawMessage(`{"q":"orchestration","n":3}`)},
		// A nested agent's output is not one of the run's messages.
		event.Text{Text: "nested", Parent: []string{"c1"}},
		event.Action{Name: "post", Target: "slack://T1/C1", Summary: "posted", Data: json.RawMessage(`{"ts":"1"}`)},
		event.ToolDone{ID: "c1", Name: "search", Result: "3 hits", Arguments: json.RawMessage(`{"n":3,"q":"orchestration"}`)},
		event.Text{Text: "Deploying."},
		event.ToolCall{ID: "c2", Name: "deploy", Phase: event.PhaseRequested},
		event.ToolMarker{ID: "c2", Name: "deploy", Markers: []event.Marker{{Kind: "human_approval"}}},
		event.Parked{Attempt: 1, Reason: "waiting on a person", Question: &q},
		event.Resumed{Attempt: 2, Answer: &ans},
		event.ToolCall{ID: "c2", Name: "deploy", Phase: event.PhaseExecuting, Arguments: json.RawMessage(`{"env":"prod"}`)},
		event.ToolDone{ID: "c2", Name: "deploy", Error: "denied by policy"},
		event.UsageChild{AccountingID: "run:r2", RunID: "r2", Agent: "deployer", Depth: 1,
			Usage: event.Usage{ModelCalls: 2, PromptTokens: 10, CompletionTokens: 5, Cost: cost}},
		event.ChildParked{RunID: "r2", Agent: "deployer", Question: q},
		event.Compaction{Trigger: "input_pressure", Strategy: "summary", TokensBefore: 9000, TokensAfter: 2000, Summarized: 30, Kept: 4},
		event.Text{Text: "It failed."},
		event.Completed{Attempt: 2, Text: "Let me check.Deploying.It failed.", Forced: true, ForcedReason: "step limit"},
	)

	qRaw, aRaw := raw(t, q), raw(t, ans)
	want := []saigetypes.Message{
		saigetypes.InternalMsg(saigetypes.StatusPart{Phase: saigetypes.RunAccepted}),
		saigetypes.InternalMsg(saigetypes.StatusPart{Phase: saigetypes.RunStarted, Attempt: 1}),
		saigetypes.InternalMsg(saigetypes.RepositoryContextPart{Repository: "github.com/acme/site", Ref: "abc", Digest: "sha256:m",
			Files: []saigetypes.RepositoryContext{{Path: "AGENTS.md", Format: "agents-md", Hash: "h", Bytes: 4, Status: "given"}}}),
		// The usage record closes the model's message; the call's
		// arguments arrive as it executes and still land on it.
		saigetypes.AssistantMsg(saigetypes.ThinkingPart{Text: "Look it up."}, saigetypes.Text("Let me check."),
			saigetypes.ToolCallPart{ID: "c1", Name: "search", Arguments: map[string]any{"q": "orchestration", "n": 3}}),
		saigetypes.InternalMsg(saigetypes.UsagePart{AccountingID: "r1/a1/1", Agent: "ops", Model: "m", Requests: 1,
			PromptTokens: 900, CompletionTokens: 40, Cost: &saigetypes.Money{Micros: 1250, Currency: "USD", AsOf: "2026-07-24"},
			ContextWindow: 200000, ServerToolUses: map[saigetypes.ServerToolKind]int{saigetypes.ServerToolWebSearch: 1}}),
		saigetypes.InternalMsg(saigetypes.ActionPart{Name: "post", Target: "slack://T1/C1", Summary: "posted",
			Detail: json.RawMessage(`{"ts":"1"}`)}),
		saigetypes.ToolResults(saigetypes.ToolOK("c1", saigetypes.Text("3 hits"))),
		saigetypes.AssistantMsg(saigetypes.Text("Deploying."),
			saigetypes.ToolCallPart{ID: "c2", Name: "deploy", Arguments: map[string]any{"env": "prod"}}),
		saigetypes.InternalMsg(saigetypes.StatusPart{Phase: saigetypes.RunParked, Attempt: 1, Reason: "waiting on a person",
			Questions: []json.RawMessage{qRaw}}),
		saigetypes.InternalMsg(saigetypes.StatusPart{Phase: saigetypes.RunResumed, Attempt: 2, Answers: []json.RawMessage{aRaw}}),
		saigetypes.InternalMsg(saigetypes.UsagePart{AccountingID: "run:r2", Child: "r2", Agent: "deployer", Depth: 1, Calls: 2,
			PromptTokens: 10, CompletionTokens: 5, Cost: &saigetypes.Money{Micros: 1250, Currency: "USD", AsOf: "2026-07-24"}}),
		saigetypes.InternalMsg(saigetypes.StatusPart{Phase: saigetypes.RunParked, Run: "r2", Agent: "deployer",
			Questions: []json.RawMessage{qRaw}}),
		saigetypes.ToolResults(saigetypes.ToolResultPart{CallID: "c2",
			Parts: []saigetypes.ToolOutputPart{saigetypes.Text("denied by policy")}, IsError: true}),
		saigetypes.InternalMsg(saigetypes.CompactionPart{Strategy: "summary", Trigger: saigetypes.CompactionTriggerInputPressure,
			TokensBefore: 9000, TokensAfter: 2000, SummarizedCount: 30, KeptCount: 4}),
		saigetypes.AssistantMsg(saigetypes.Text("It failed.")),
		saigetypes.InternalMsg(saigetypes.StatusPart{Phase: saigetypes.RunCompleted, Attempt: 2, Forced: true, ForcedReason: "step limit"}),
	}
	got := messages(t, j)
	if g, w := encoded(t, got), encoded(t, want); !reflect.DeepEqual(g, w) {
		t.Fatalf("legacy journal read as\n%v\nwant\n%v", g, w)
	}
	if qs, err := journal.Questions(saigetypes.PartsOf(got[8])[0].(saigetypes.StatusPart)); err != nil || len(qs) != 1 || qs[0].ID != "q1" {
		t.Fatalf("the parked status's questions read back as %+v, %v", qs, err)
	}
}

// A journal that holds the message model is read from it alone: a run that
// published both models wrote every message twice.
func TestAJournalWithMessagesIsReadFromThem(t *testing.T) {
	status, err := journal.EncodeMessage(saigetypes.InternalMsg(saigetypes.StatusPart{Phase: saigetypes.RunStarted, Attempt: 1}), nil)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := journal.EncodeMessage(saigetypes.AssistantMsg(saigetypes.Text("Hi.")), nil)
	if err != nil {
		t.Fatal(err)
	}
	nested, err := journal.EncodeMessage(saigetypes.AssistantMsg(saigetypes.Text("nested")), []string{"c1"})
	if err != nil {
		t.Fatal(err)
	}
	j := storedJournal(t, event.Started{Attempt: 1}, status, event.Text{Text: "Hi."}, nested, answer)
	got := messages(t, j)
	want := []saigetypes.Message{
		saigetypes.InternalMsg(saigetypes.StatusPart{Phase: saigetypes.RunStarted, Attempt: 1}),
		saigetypes.AssistantMsg(saigetypes.Text("Hi.")),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("read %#v, want %#v", got, want)
	}
	if !reflect.DeepEqual(messages(t, j[:1:1]), want[:1]) {
		t.Fatal("the legacy events alone do not read into the same status")
	}
}

// A nested agent's delta is published unwrapped, with the calls it came
// through as its Parent, and wraps back into the delta saige streamed.
func TestDeltasRoundTripNested(t *testing.T) {
	for _, d := range []saigetypes.Delta{
		saigetypes.PartDelta{Index: 0, Text: "hi"},
		saigetypes.ToolExecStartDelta{ToolCallID: "c1", Name: "build"},
		saigetypes.ToolExecDelta{ToolCallID: "c1", Inner: saigetypes.ToolExecDelta{ToolCallID: "c2",
			Inner: saigetypes.PartDelta{Index: 0, Text: "compiling"}}},
		saigetypes.ToolExecEndDelta{ToolCallID: "c1", Name: "build", Result: "ok"},
		saigetypes.ToolExecDelta{ToolCallID: "parent", Inner: saigetypes.ToolExecEndDelta{
			ToolCallID: "c1", Name: "build", Result: "ok", Arguments: &saigetypes.ToolExecArguments{
				JSON: json.RawMessage(`{"env":"staging"}`), FromExecution: true,
			},
		}},
	} {
		b, err := journal.EncodeDelta(d)
		if err != nil {
			t.Fatal(err)
		}
		env := storedJournal(t, b)[0]
		inner, parent, err := journal.DecodeDelta(env.Data.(event.MessageDelta))
		if err != nil {
			t.Fatal(err)
		}
		if got := journal.Nest(parent, inner); !reflect.DeepEqual(got, d) {
			t.Fatalf("%T round tripped to %#v, parent %v", d, got, parent)
		}
	}
	b, _ := journal.EncodeDelta(saigetypes.ToolExecDelta{ToolCallID: "c1", Inner: saigetypes.PartDelta{Text: "x"}})
	if want := []string{"c1"}; !reflect.DeepEqual(b.Parent, want) || b.Kind != saigetypes.WirePartDelta {
		t.Fatalf("nested delta body = %+v", b)
	}
}

// An internal message renders nothing for a model; the conversation renders
// its text.
func TestOnlyExternalMessagesRenderForAModel(t *testing.T) {
	internal, _ := journal.EncodeMessage(saigetypes.InternalMsg(saigetypes.StatusPart{Phase: saigetypes.RunStarted}), nil)
	tool, _ := journal.EncodeMessage(saigetypes.SystemMessage{Parts: []saigetypes.SystemPart{saigetypes.Text("streamed output")},
		Visibility: saigetypes.VisibilityInternal}, nil)
	answer, _ := journal.EncodeMessage(saigetypes.AssistantMsg(saigetypes.Text("Hi.")), nil)
	execEnd, _ := journal.EncodeDelta(saigetypes.ToolExecEndDelta{ToolCallID: "c1", Result: "secret output"})
	for _, tc := range []struct {
		b    event.Body
		want string
	}{{internal, ""}, {tool, ""}, {answer, "Hi."}, {execEnd, ""}} {
		e := storedJournal(t, tc.b)[0]
		if got, err := event.Render(e); err != nil || got != tc.want {
			t.Errorf("Render(%s) = %q, %v; want %q", tc.b.Type(), got, err, tc.want)
		}
	}
}

// A journal delivered at least once and out of order reads as the run
// published it: each event once, in sequence.
func TestRedeliveredAndReorderedEventsReadOnce(t *testing.T) {
	j := storedJournal(t,
		event.Started{Attempt: 1},
		event.Text{Text: "Hel"},
		event.Text{Text: "lo"},
		event.Completed{Attempt: 1},
	)
	messy := []event.Envelope{j[0], j[2], j[1], j[2], j[3], j[1], j[3]}
	want := messages(t, j)
	if got := messages(t, messy); !reflect.DeepEqual(got, want) {
		t.Fatalf("read %v, want %v", encoded(t, got), encoded(t, want))
	}
	if text := saigetypes.TextOf(want[1]); text != "Hello" {
		t.Fatalf("answer = %q", text)
	}
	// The message model too.
	m, _ := journal.EncodeMessage(saigetypes.AssistantMsg(saigetypes.Text("Hello")), nil)
	mj := storedJournal(t, m)
	if got := messages(t, []event.Envelope{mj[0], mj[0]}); len(got) != 1 {
		t.Fatalf("a redelivered message read %d times", len(got))
	}
}
