package types

import (
	"encoding/json"
	"reflect"
	"testing"
)

// The run records are metadata: no role but system holds them, and none is
// sent to a model.
func TestRunRecordsAreSystemMetadata(t *testing.T) {
	for _, p := range []Part{StatusPart{}, UsagePart{}, ActionPart{}, RepositoryContextPart{}} {
		if !IsMetadata(p) {
			t.Errorf("%T is not metadata", p)
		}
		if _, ok := p.(UserPart); ok {
			t.Errorf("%T is a user part", p)
		}
		if _, ok := p.(AssistantPart); ok {
			t.Errorf("%T is an assistant part", p)
		}
	}
}

// ForModel keeps the conversation and drops the system's own record: every
// internal message, whatever it holds, and every metadata part.
func TestForModelDropsInternalMessages(t *testing.T) {
	msgs := []Message{
		SystemMsg(Text("You are helpful.")),
		UserMsg(Text("hello"), SteerPart{ID: "s1"}),
		InternalMsg(StatusPart{Phase: RunStarted, Attempt: 1}),
		InternalMsg(UsagePart{AccountingID: "a1", PromptTokens: 9}),
		SystemMessage{Parts: []SystemPart{Text("tool output streamed to people")}, Visibility: VisibilityInternal},
		AssistantMessage{Parts: []AssistantPart{Text("a note for people")}, Visibility: VisibilityInternal},
		&UserMessage{Parts: []UserPart{Text("a person's aside")}, Visibility: VisibilityInternal},
		AssistantMsg(Text("hi"), RoutePart{Model: "m"}),
		SystemMsg(ConfigPart{MaxIter: 3}),
	}
	got := ForModel(msgs).All()
	want := []Message{
		SystemMsg(Text("You are helpful.")),
		UserMsg(Text("hello")),
		AssistantMsg(Text("hi")),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ForModel =\n%#v\nwant\n%#v", got, want)
	}
	for _, m := range got {
		if IsInternal(m) {
			t.Errorf("internal message reached the model: %#v", m)
		}
	}
}

func TestVisibilityDefaultsToExternal(t *testing.T) {
	if VisibilityOf(UserMsg(Text("x"))) != VisibilityExternal {
		t.Fatal("a message with no visibility is not external")
	}
	m := WithVisibility(AssistantMsg(Text("x")), VisibilityInternal)
	if !IsInternal(m) {
		t.Fatal("WithVisibility did not mark the message internal")
	}
	if IsInternal(WithVisibility(m, VisibilityExternal)) {
		t.Fatal("WithVisibility did not clear it")
	}
}

func TestWireMessageRoundTrip(t *testing.T) {
	for _, m := range []Message{
		InternalMsg(StatusPart{Phase: RunCompleted, Attempt: 2, Forced: true, ForcedReason: "limit"}),
		AssistantMsg(Text("hi"), ToolCallPart{ID: "c1", Name: "search", Arguments: map[string]any{"q": "x"}}),
		ToolResults(ToolOK("c1", Text("3 hits"))),
	} {
		w, err := ToWire(m)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(w)
		if err != nil {
			t.Fatal(err)
		}
		var back WireMessage
		if err := json.Unmarshal(raw, &back); err != nil {
			t.Fatal(err)
		}
		got, err := back.Message()
		if err != nil {
			t.Fatal(err)
		}
		again, _ := ToWire(got)
		if !reflect.DeepEqual(again, w) || IsInternal(got) != IsInternal(m) || got.Role() != m.Role() {
			t.Fatalf("round trip of %s changed it: %s", m.Role(), raw)
		}
	}
	if _, err := (WireMessage{Role: RoleUser, Parts: []json.RawMessage{json.RawMessage(`{"type":"status","phase":"started"}`)}}).Message(); err == nil {
		t.Fatal("a status part decoded in a user message")
	}
}

// What All returns is a copy: writing an internal message into it does not
// put one in the request a provider reads.
func TestModelMessagesCannotBeChangedThroughAll(t *testing.T) {
	m := ForModel([]Message{UserMsg(Text("hello"))})
	got := m.All()
	got[0] = InternalMsg(StatusPart{Phase: RunStarted, Reason: "SECRET"})
	_ = append(got[:0], InternalMsg(StatusPart{Phase: RunFailed}))
	req := Request{Messages: m}
	for _, msg := range req.Messages.All() {
		if IsInternal(msg) {
			t.Fatalf("the request carries an internal message: %#v", msg)
		}
	}
	if TextOf(req.Messages.All()[0]) != "hello" {
		t.Fatalf("the request changed: %#v", req.Messages.All())
	}
}
