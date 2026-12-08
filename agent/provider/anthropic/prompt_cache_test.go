package anthropic

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/internal/must"
)

// cacheRequest builds a request with two system blocks, two tools, and a
// conversation ending in the given message.
func cacheRequest(last types.Message) anthropic.MessageNewParams {
	msgs := []types.Message{
		types.SystemMsg(types.Text("first")),
		types.SystemMsg(types.Text("last")),
		types.UserMsg(types.Text("question")),
		types.AssistantMessage{Parts: []types.AssistantPart{types.ToolCallPart{ID: "c1", Name: "lookup", Arguments: map[string]any{}}}},
	}
	if last != nil {
		msgs = append(msgs, last)
	}
	system, aMsgs := toParams(msgs)
	return anthropic.MessageNewParams{
		System:   system,
		Messages: aMsgs,
		Tools:    toAnthropicTools([]types.ToolDef{{Name: "lookup"}, {Name: "fetch"}}),
	}
}

// breakpoints reports which of the policy's locations carry a marker.
func breakpoints(p anthropic.MessageNewParams) (tools, system, conversation []string) {
	for i, t := range p.Tools {
		if cc := t.GetCacheControl(); cc != nil && cc.TTL != "" {
			tools = append(tools, string(cc.TTL)+"@"+string(rune('0'+i)))
		}
	}
	for i, b := range p.System {
		if b.CacheControl.TTL != "" {
			system = append(system, string(b.CacheControl.TTL)+"@"+string(rune('0'+i)))
		}
	}
	for mi, m := range p.Messages {
		for bi, b := range m.Content {
			if cc := b.GetCacheControl(); cc != nil && cc.TTL != "" {
				conversation = append(conversation, string(cc.TTL)+"@"+string(rune('0'+mi))+"."+string(rune('0'+bi)))
			}
		}
	}
	return tools, system, conversation
}

func TestPromptCachePolicyBreakpoints(t *testing.T) {
	toolResult := types.UserToolResults(types.ToolResultPart{CallID: "c1", Parts: []types.ToolOutputPart{types.Text("found")}})
	for _, tc := range []struct {
		name             string
		policy           PromptCachePolicy
		last             types.Message
		wantTools        []string
		wantSystem       []string
		wantConversation []string
	}{
		{"system only", PromptCachePolicy{TTL: "1h", System: true}, toolResult, nil, []string{"1h@1"}, nil},
		{"default marks tools, system, and trailing tool result", DefaultPromptCachePolicy("5m"), toolResult,
			[]string{"5m@1"}, []string{"5m@1"}, []string{"5m@2.0"}},
		{"trailing user text", PromptCachePolicy{TTL: "5m", Conversation: true}, types.UserMsg(types.Text("next")),
			nil, nil, []string{"5m@2.0"}},
		{"assistant tail gets no conversation marker", PromptCachePolicy{TTL: "5m", Conversation: true}, nil, nil, nil, nil},
		{"disabled places nothing", PromptCachePolicy{}, toolResult, nil, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := must.Get(New(Config{APIKey: "unused", Model: "claude-sonnet-4-5"}, WithPromptCachePolicy(tc.policy)))
			params := cacheRequest(tc.last)
			if err := a.applyPromptCache(&params, len(params.Tools)); err != nil {
				t.Fatal(err)
			}
			tools, system, conversation := breakpoints(params)
			if !equal(tools, tc.wantTools) || !equal(system, tc.wantSystem) || !equal(conversation, tc.wantConversation) {
				t.Fatalf("tools %v system %v conversation %v", tools, system, conversation)
			}
		})
	}
}

func TestPromptCachePolicyValidation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		model  string
		policy PromptCachePolicy
		params anthropic.MessageNewParams
	}{
		{"bad ttl", "claude-sonnet-4-5", PromptCachePolicy{TTL: "10m", System: true}, cacheRequest(nil)},
		{"system cache without system text", "claude-sonnet-4-5", PromptCachePolicy{TTL: "5m", System: true}, anthropic.MessageNewParams{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := must.Get(New(Config{APIKey: "unused", Model: types.ModelID(tc.model)}, WithPromptCachePolicy(tc.policy)))
			if err := a.applyPromptCache(&tc.params, len(tc.params.Tools)); err == nil {
				t.Fatal("invalid cache policy accepted")
			}
		})
	}
	// The legacy option is the system-only policy.
	a := must.Get(New(Config{APIKey: "unused", Model: "claude-sonnet-4-5"}, WithSystemPromptCache("1h")))
	if a.cachePolicy != (PromptCachePolicy{TTL: "1h", System: true}) {
		t.Fatalf("WithSystemPromptCache = %+v", a.cachePolicy)
	}
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestPromptCachePrefixIgnoresVolatileTools(t *testing.T) {
	a := must.Get(New(Config{APIKey: "unused", Model: "claude-sonnet-4-5"}, WithPromptCachePolicy(DefaultPromptCachePolicy("5m"))))
	messages := []types.Message{types.SystemMsg(types.Text("instructions")), types.UserMsg(types.Text("question"))}
	stable := types.ToolDef{Name: "shared"}
	var prefix []byte
	for _, tools := range [][]types.ToolDef{
		{stable},
		{{Name: "a_plugin", Volatile: true}, stable},
		{stable, {Name: "b_plugin", Volatile: true}},
	} {
		_, params, _, err := a.buildParams(messages, tools, nil, types.RequestOptions{})
		if err != nil {
			t.Fatal(err)
		}
		got, _, _ := breakpoints(params)
		if !equal(got, []string{"5m@0"}) || params.Tools[0].OfTool.Name != "shared" {
			t.Fatalf("shared tool does not close the stable prefix: tools=%v markers=%v", params.Tools, got)
		}
		b := must.Get(json.Marshal(params.Tools[:1]))
		if prefix != nil && !bytes.Equal(prefix, b) {
			t.Fatalf("stable tool prefix changed: %s, want %s", b, prefix)
		}
		prefix = b
	}
}

func TestPromptCacheMarksOnlyNewestSharedBlock(t *testing.T) {
	shared := types.TextPart{Text: "project notes", CacheBoundary: true}
	messages := []types.Message{
		types.SystemMsg(types.Text("instructions")),
		types.UserMsg(types.TextPart{Text: "earlier", CacheBoundary: true}, types.Text("old question")),
		types.AssistantMsg(types.Text("old answer")),
		types.UserMsg(shared, types.Text("private context and question")),
	}
	tools := []types.ToolDef{{Name: "shared"}, {Name: "plugin", Volatile: true}}
	a := must.Get(New(Config{APIKey: "unused", Model: "claude-sonnet-4-5"}, WithPromptCachePolicy(DefaultPromptCachePolicy("5m"))))
	_, params, _, err := a.buildParams(messages, tools, nil, types.RequestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	tool, system, conversation := breakpoints(params)
	if !equal(tool, []string{"5m@0"}) || !equal(system, []string{"5m@0"}) || !equal(conversation, []string{"5m@2.0", "5m@2.1"}) {
		t.Fatalf("tool %v system %v conversation %v", tool, system, conversation)
	}
	if params.Messages[0].Content[0].OfText.CacheControl.Type != "" {
		t.Fatal("the earlier boundary was sent")
	}
	without := must.Get(New(Config{APIKey: "unused", Model: "claude-sonnet-4-5"}))
	_, params, _, err = without.buildParams(messages, tools, nil, types.RequestOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if params.Messages[2].Content[0].OfText.CacheControl.Type != "" {
		t.Fatal("the boundary was sent with caching disabled")
	}
}
