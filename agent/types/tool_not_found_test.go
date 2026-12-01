package types

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func namedTools(names ...string) *ToolRegistry {
	reg := NewToolRegistry()
	for _, n := range names {
		reg.Register(&ToolFunc{Def: ToolDef{Name: n}, Fn: func(context.Context, map[string]any) (string, error) { return "", nil }})
	}
	return reg
}

// A call to a name the registry does not hold is answered with the names it
// does hold, closest first, so the model calls one of them instead of
// guessing again. These are names Gemini invented in production.
func TestToolNotFoundNamesTheClosestTools(t *testing.T) {
	reg := namedTools("calendar_list_events", "gmail_get_thread", "gmail_list_threads", "gmail_send_message", "read_file", "web_search")
	for _, called := range []string{"mcp:gmail:list_messages", "mcp__gmail__list_threads", "gmail.list_threads", "google_gmail_list_threads"} {
		err := reg.NotFound(called)
		if !errors.Is(err, ErrToolNotFound) {
			t.Fatalf("%s: %v is not ErrToolNotFound", called, err)
		}
		msg := err.Error()
		if !strings.HasPrefix(msg, "tool not found: "+called) {
			t.Errorf("%s: message %q does not start with the old text", called, msg)
		}
		hint := msg[len("tool not found: "+called):]
		first := strings.Index(hint, "gmail_")
		if first < 0 || first > strings.Index(hint, "read_file") || first > strings.Index(hint, "web_search") {
			t.Errorf("%s: a gmail tool is not named first: %q", called, msg)
		}
	}
	if msg := reg.NotFound("gmail.list_threads").Error(); !strings.Contains(msg, ": gmail_list_threads,") {
		t.Errorf("the closest name is not first: %q", msg)
	}
	if _, err := reg.Execute(context.Background(), "gmail.list_threads", nil); err == nil || !strings.Contains(err.Error(), "gmail_list_threads") {
		t.Errorf("Execute does not name the tools: %v", err)
	}
}

// The hint is capped in names and in bytes, and an empty registry says so.
func TestToolNotFoundIsBounded(t *testing.T) {
	var names []string
	for i := range 40 {
		names = append(names, fmt.Sprintf("tool_%02d_%s", i, strings.Repeat("x", 50)))
	}
	msg := namedTools(names...).NotFound("tool").Error()
	if n := strings.Count(msg, "tool_"); n > 10 || n == 0 {
		t.Errorf("named %d tools: %q", n, msg)
	}
	if len(msg) > 1024 {
		t.Errorf("message is %d bytes", len(msg))
	}
	if !strings.Contains(msg, "of 40") {
		t.Errorf("message does not say how many tools there are: %q", msg)
	}
	long := strings.Repeat("y", 10_000)
	if msg := namedTools("read_file").NotFound(long).Error(); len(msg) > 1024 || !strings.Contains(msg, "read_file") {
		t.Errorf("a long name is echoed in full or the tools are lost: %d bytes", len(msg))
	}
	if msg := NewToolRegistry().NotFound("anything").Error(); !strings.Contains(msg, "no tools") {
		t.Errorf("an empty registry: %q", msg)
	}
}
