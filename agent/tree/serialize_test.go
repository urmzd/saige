package tree

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/urmzd/humagen-sdk/agent/types"
)

func TestMessageRoundTrip(t *testing.T) {
	tests := []struct {
		name string
		msg  types.Message
	}{
		{
			name: "tool call with an argument error",
			msg: types.AssistantMessage{Parts: []types.AssistantPart{
				types.ToolCallPart{ID: "c1", Name: "write", ArgumentsError: "unexpected end of JSON input"},
			}},
		},
		{
			name: "truncated turn",
			msg: types.AssistantMessage{Parts: []types.AssistantPart{
				types.TextPart{Text: "partial"}, types.TruncationPart{Reason: "max_tokens"},
			}},
		},
		{
			name: "server tool call and route",
			msg: types.AssistantMessage{Parts: []types.AssistantPart{
				types.ServerToolCallPart{ID: "s1", ToolKind: types.ServerToolKind("web_search"), Name: "web_search"},
				types.ServerToolResultPart{CallID: "s1", ToolKind: types.ServerToolKind("web_search"), Text: "found"},
				types.RoutePart{Profile: "fast", Provider: "openai", Model: "gpt-6-luna", Experiment: "e", Variant: "b"},
			}},
		},
		{
			name: "steered user message",
			msg: types.UserMessage{Parts: []types.UserPart{
				types.TextPart{Text: "also check tests"}, types.SteerPart{ID: "sub-1"},
			}},
		},
		{
			name: "compaction record",
			msg: types.SystemMessage{Parts: []types.SystemPart{types.CompactionPart{
				Strategy: "chain(clear_tool_results,summary)", Steps: []string{"summary"}, Trigger: types.CompactionTriggerRule,
				TokensBefore: 10, TokensAfter: 4, FromBranch: "main", Kept: []types.NodeID{"a"}, Selected: []types.NodeID{"b"},
				Cleared: []types.NodeID{"c"}, Summarized: []types.NodeID{"d"}, Dropped: []types.NodeID{"e"}, SummaryNode: "s",
			}}},
		},
		{
			name: "system route",
			msg: types.SystemMessage{Parts: []types.SystemPart{
				types.TextPart{Text: "s"}, types.RoutePart{Profile: "p"},
			}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, err := MarshalMessage(tt.msg)
			if err != nil {
				t.Fatal(err)
			}
			got, err := UnmarshalMessage(tt.msg.Role(), raw)
			if err != nil {
				t.Fatalf("unmarshal %s: %v", raw, err)
			}
			if !reflect.DeepEqual(got, tt.msg) {
				t.Fatalf("round trip = %#v, want %#v", got, tt.msg)
			}
		})
	}
}

func TestUnmarshalJSONFailureLeavesTree(t *testing.T) {
	tr, err := New(types.SystemMsg(types.Text("sys")))
	if err != nil {
		t.Fatal(err)
	}
	before, err := json.Marshal(tr)
	if err != nil {
		t.Fatal(err)
	}
	bad := `{"root_id":"x","active":"main","nodes":[{"id":"x","role":"assistant","message":{"content":[{"type":"nope","data":{}}]}}]}`
	if err := json.Unmarshal([]byte(bad), tr); err == nil {
		t.Fatal("unknown content type accepted")
	}
	after, err := json.Marshal(tr)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("failed restore changed the tree:\n%s\n%s", before, after)
	}
}

func TestUnmarshalJSONConcurrentReaders(t *testing.T) {
	src, err := New(types.SystemMsg(types.Text("sys")))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.AddChild(context.Background(), src.Root().ID, types.UserMsg(types.Text("hi"))); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(src)
	if err != nil {
		t.Fatal(err)
	}
	dst, err := New(types.SystemMsg(types.Text("other")))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			if err := json.Unmarshal(data, dst); err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			_ = dst.Branches()
			_ = dst.Root()
		}()
	}
	wg.Wait()
}

func TestTreeFormatVersion(t *testing.T) {
	src, err := New(types.SystemMsg(types.Text("sys")))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(src)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if string(doc["v"]) != "2" {
		t.Fatalf("written version = %s, want 2", doc["v"])
	}

	withVersion := func(v string) []byte {
		out := make(map[string]json.RawMessage, len(doc))
		for k, val := range doc {
			out[k] = val
		}
		if v == "" {
			delete(out, "v")
		} else {
			out["v"] = json.RawMessage(v)
		}
		b, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	tests := []struct {
		name    string
		data    []byte
		wantErr error
	}{
		{name: "current version", data: withVersion("2")},
		{name: "first version", data: withVersion("1")},
		{name: "no version reads as the first format", data: withVersion("")},
		{name: "future version", data: withVersion("3"), wantErr: ErrTreeFormatVersion},
		{name: "negative version", data: withVersion("-1"), wantErr: ErrTreeFormatVersion},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var dst Tree
			err := json.Unmarshal(tt.data, &dst)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if dst.rootID != src.rootID {
				t.Fatalf("root = %q, want %q", dst.rootID, src.rootID)
			}
		})
	}
}

// An internal message is written as format 3, which a release from before
// visibility refuses rather than misreads; an external message keeps format
// 2, byte for byte.
func TestInternalMessagesUseFormatThree(t *testing.T) {
	internal := types.InternalMsg(types.StatusPart{Phase: types.RunStarted, Attempt: 1})
	raw, err := MarshalMessage(internal)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(raw), `{"v":3,`) || !strings.Contains(string(raw), `"visibility":"internal"`) {
		t.Fatalf("internal message = %s", raw)
	}
	back, err := UnmarshalMessage(types.RoleSystem, raw)
	if err != nil || !types.IsInternal(back) {
		t.Fatalf("read back %#v, %v", back, err)
	}
	if out, changed, err := MigrateMessage(types.RoleSystem, raw); err != nil || changed || string(out) != string(raw) {
		t.Fatalf("migrating a v3 message changed it: %s %v %v", out, changed, err)
	}

	external, err := MarshalMessage(types.UserMsg(types.Text("hi")))
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"v":2,"parts":[{"type":"text","text":"hi"}]}`; string(external) != want {
		t.Fatalf("external message = %s, want %s", external, want)
	}
	// A v2 message is never internal, whatever it says.
	forged := json.RawMessage(`{"v":2,"visibility":"internal","parts":[{"type":"text","text":"hi"}]}`)
	if m, err := UnmarshalMessage(types.RoleUser, forged); err != nil || types.IsInternal(m) {
		t.Fatalf("a v2 message read as %#v, %v", m, err)
	}
	// A reader refuses a format newer than it knows, as a release before
	// this one refuses format 3.
	if _, err := UnmarshalMessage(types.RoleUser, json.RawMessage(`{"v":4,"parts":[]}`)); !errors.Is(err, ErrMessageFormatVersion) {
		t.Fatalf("format 4: %v", err)
	}
}
