package runtime

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/urmzd/humagen-sdk/orchestration/event"
	"github.com/urmzd/humagen-sdk/orchestration/session"
	"github.com/urmzd/humagen-sdk/orchestration/thread"
)

// session_read takes no session, "", or "current" for the caller's own
// session, as models call it. The word never names another session, and
// the own session goes through the same access check as any other.
func TestSessionReadDefaultsToTheCallersOwnSession(t *testing.T) {
	ctx := context.Background()
	sessions, threads := session.NewMemory(), thread.NewMemory()
	rt := &Runtime{sessions: sessions, threads: threads}
	lead, err := sessions.Open(ctx, "acme", session.Open{Parent: "console://acme/a", Agent: "lead", Label: "work"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := threads.Append(ctx, lead.ThreadKey(), thread.Entry{Role: thread.RoleUser, Text: "the own transcript", RunID: "run-1"}); err != nil {
		t.Fatal(err)
	}
	read := &sessionTool{runtime: rt, request: Request{Tenant: "acme", RunID: "run-1", Session: &lead}, name: "session_read", send: func(event.Body) error { return nil }}
	for _, args := range []map[string]any{{}, {"session": ""}, {"session": "current"}, {"session": " Current "}, {"session": lead.ID}} {
		out, err := read.Execute(ctx, args)
		if err != nil || !strings.Contains(out, "the own transcript") {
			t.Errorf("%v: %q, %v", args, out, err)
		}
	}
	links, err := sessions.Links(ctx, "acme", lead.ID, 0)
	if err != nil || len(links) != 0 {
		t.Errorf("reading the own session linked it: %v, %v", links, err)
	}
	if _, err := read.Execute(ctx, map[string]any{"session": "s_0000"}); !errors.Is(err, session.ErrNotFound) {
		t.Errorf("an unknown session: %v", err)
	}
	// A run whose session record was removed reads nothing through the word.
	gone := session.Record{ID: "s_gone", Key: session.Key{Tenant: "acme"}}
	stale := &sessionTool{runtime: rt, request: Request{Tenant: "acme", RunID: "run-2", Session: &gone}, name: "session_read", send: func(event.Body) error { return nil }}
	if _, err := stale.Execute(ctx, map[string]any{"session": "current"}); !errors.Is(err, session.ErrNotFound) {
		t.Errorf("a session that does not exist was read: %v", err)
	}

	def := read.Definition()
	if slices.Contains(def.Parameters.Required, "session") || def.Parameters.Properties["session"].Description == "" {
		t.Errorf("session_read's session is required or undescribed: %+v", def.Parameters)
	}
}

// session_link resolves the word the same way, and a link from a session
// to itself is refused with a reason the model can act on.
func TestSessionLinkToTheOwnSessionIsRefusedPlainly(t *testing.T) {
	ctx := context.Background()
	sessions := session.NewMemory()
	rt := &Runtime{sessions: sessions}
	lead, err := sessions.Open(ctx, "acme", session.Open{Parent: "console://acme/a", Agent: "lead"})
	if err != nil {
		t.Fatal(err)
	}
	link := &sessionTool{runtime: rt, request: Request{Tenant: "acme", RunID: "run-1", Session: &lead}, name: "session_link", send: func(event.Body) error { return nil }}
	for _, args := range []map[string]any{{}, {"session": "current"}} {
		_, err := link.Execute(ctx, args)
		if !errors.Is(err, session.ErrInvalid) || !strings.Contains(err.Error(), "itself") {
			t.Errorf("%v: %v", args, err)
		}
	}
	if link.Definition().Parameters.Properties["session"].Description == "" {
		t.Error("session_link's session has no description")
	}
}
