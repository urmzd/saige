package runtime_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/urmzd/humagen-sdk/agent/types"
	drun "github.com/urmzd/humagen-sdk/durable/run"
	"github.com/urmzd/humagen-sdk/orchestration/attachment"
	"github.com/urmzd/humagen-sdk/orchestration/event"
	"github.com/urmzd/humagen-sdk/orchestration/runtime"
	"github.com/urmzd/humagen-sdk/orchestration/turn"
)

type ingressOutboxFunc func(context.Context, event.Envelope, drun.Run) error

func (f ingressOutboxFunc) Accept(ctx context.Context, e event.Envelope, run drun.Run) error {
	return f(ctx, e, run)
}

func TestIngressMessagesRecordTheRequestAcrossTriggerTypes(t *testing.T) {
	ctx := t.Context()
	w := newWorld(t)
	exec := newExecutor("answered")
	rt := w.runtime(t, exec, runtime.WithEvents(turn.EventsDual), runtime.WithIngressMessages())
	w.work(t, rt, nil)

	file := attachment.Attachment{
		Name: "diagram.png", MediaType: "image/png", Size: 12, Digest: strings.Repeat("a", 64),
	}
	req := event.Request{
		Text: "Please check these results", Attachments: []attachment.Attachment{file},
		Ephemeral: "turn-only-personal", Shared: "turn-only-shared",
		Context: map[string]string{"public": "host-context", "_host": "host-private"},
	}
	for _, body := range []event.Body{
		event.MessagePosted{Request: req},
		event.SlackCommandInvoked{Request: req, Command: "/ask"},
		event.GitHubIssueCommentCreated{Request: req, CommentID: 12},
		event.JiraCommentCreated{Request: req, CommentID: "1"},
		event.CronTick{Request: req, Schedule: "daily"},
	} {
		t.Run(body.Type(), func(t *testing.T) {
			trigger := tag("docs-bot", body.Type(), "").event()
			trigger.Type, trigger.Data = body.Type(), body
			trigger.Private = event.Private{"secret": "envelope-private"}
			acc, err := rt.Accept(ctx, trigger, "docs-bot")
			if err != nil {
				t.Fatal(err)
			}
			w.result(t, rt, acc.RunID)
			got := exec.seen()
			wantText, wantContext, _ := event.Prompt(body)
			model := got[len(got)-1]
			if model.Text != wantText || !reflect.DeepEqual(model.Meta, wantContext) ||
				model.Ephemeral != req.Ephemeral || model.Shared != req.Shared || !reflect.DeepEqual(model.Attachments, req.Attachments) {
				t.Fatalf("model got a different request: %+v", model)
			}

			live, log := w.bus.of(acc.RunID), stored(t, w, acc.RunID)
			if len(live) == 0 || live[0].Type != event.TypeAccepted {
				t.Fatalf("acceptance and ingress order = %v", kindsOf(live))
			}
			for _, e := range live {
				if m, ok := e.Data.(event.Message); ok && m.Role == string(types.RoleUser) && e.Seq != runtime.SeqAccepted+2 {
					t.Fatalf("ingress sequence = %d, want %d", e.Seq, runtime.SeqAccepted+2)
				}
			}
			for _, es := range [][]event.Envelope{live, log} {
				messages := ingressUserMessages(t, es)
				if len(messages) != 1 {
					t.Fatalf("user messages = %+v, want one", messages)
				}
				m := messages[0]
				if types.VisibilityOf(m) != types.VisibilityExternal || types.TextOf(m) != req.Text || len(m.Parts) != 2 {
					t.Fatalf("user message = %+v", m)
				}
				p, ok := m.Parts[1].(types.FilePart)
				if !ok || p.Source.Filename != file.Name || p.Source.MediaType != types.MediaType(file.MediaType) ||
					p.Source.Size != file.Size || p.Source.Digest != file.Digest || !p.Source.Elided() {
					t.Fatalf("attachment metadata = %+v", m.Parts[1])
				}
				raw, err := json.Marshal(es)
				if err != nil {
					t.Fatal(err)
				}
				for _, excluded := range []string{req.Ephemeral, req.Shared, "host-context", "host-private", "envelope-private"} {
					if strings.Contains(string(raw), excluded) {
						t.Fatalf("published %q from the prompt context", excluded)
					}
				}
			}
		})
	}
}

func TestIngressMessagePinSurvivesRedeliveryAndModelRetry(t *testing.T) {
	w := newWorld(t)
	exec := newExecutor("answered")
	exec.failNext(1, errors.New("provider timed out"))
	on := w.runtime(t, exec, runtime.WithEvents(turn.EventsMessages), runtime.WithIngressMessages())
	off := w.runtime(t, exec, runtime.WithEvents(turn.EventsMessages))
	asked := tag("docs-bot", "first-delivery", "check once")
	runID := w.accept(t, on, asked)
	if again := w.accept(t, off, asked); again != runID {
		t.Fatalf("redelivery started %s, want %s", again, runID)
	}
	w.work(t, off, nil)
	if out := w.result(t, off, runID); out.Attempt < 2 {
		t.Fatalf("run did not retry: %+v", out)
	}
	for _, es := range [][]event.Envelope{w.bus.of(runID), stored(t, w, runID)} {
		count := 0
		for _, e := range es {
			if m, ok := e.Data.(event.Message); ok && m.Role == string(types.RoleUser) {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("published %d user message bodies across a retry, want one", count)
		}
		if msgs := ingressUserMessages(t, es); len(msgs) != 1 || types.TextOf(msgs[0]) != asked.Text {
			t.Fatalf("user messages after a retry = %+v, want the request once", msgs)
		}
	}
}

func TestIngressMessageFollowsOutboxAcceptanceEvenWhenTheWorkerStartsFirst(t *testing.T) {
	w := newWorld(t)
	var rt *runtime.Runtime
	outbox := ingressOutboxFunc(func(ctx context.Context, e event.Envelope, run drun.Run) error {
		if err := w.ledger.Accept(ctx, run); err != nil {
			return err
		}
		if err := w.bus.Publish(ctx, e); err != nil {
			return err
		}
		// A worker may claim a committed run before the accepting process
		// publishes the secondary status. Force that order here.
		if err := w.queue.Enqueue(ctx, run.ID, 0); err != nil {
			return err
		}
		_, err := rt.Result(ctx, run.ID)
		return err
	})
	rt = w.runtime(t, newExecutor("answered"), runtime.WithEvents(turn.EventsDual), runtime.WithIngressMessages(), runtime.WithOutbox(outbox))
	w.work(t, rt, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	acc, err := accept(ctx, rt, tag("docs-bot", "outbox-ingress", "check this"))
	if err != nil {
		t.Fatal(err)
	}
	events := w.bus.of(acc.RunID)
	if len(events) < 3 || events[0].Type != event.TypeAccepted ||
		events[1].Seq != runtime.SeqAccepted+1 || events[2].Seq != runtime.SeqAccepted+2 {
		t.Fatalf("outbox acceptance and ingress order = %v", kindsOf(events))
	}
	if status, ok := events[1].Data.(event.Message); !ok || !status.Internal() {
		t.Fatalf("expected an accepted status before ingress, got %+v", events[1].Data)
	}
	if msgs := ingressUserMessages(t, events); len(msgs) != 1 || types.TextOf(msgs[0]) != "check this" {
		t.Fatalf("user messages from outbox run = %+v", msgs)
	}
}

func TestIngressMessagesSkipLegacyModeAndDelegatedRequests(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mode    turn.Events
		lineage runtime.Lineage
	}{
		{name: "legacy", mode: turn.EventsLegacy},
		{name: "delegated", mode: turn.EventsDual, lineage: runtime.Lineage{Root: "parent", ParentRun: "parent"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			rt := w.runtime(t, newExecutor("answered"), runtime.WithEvents(tc.mode), runtime.WithIngressMessages())
			ctx := runtime.WithLineage(t.Context(), tc.lineage)
			acc, err := accept(ctx, rt, tag("docs-bot", "guarded", "check this"))
			if err != nil {
				t.Fatal(err)
			}
			w.work(t, rt, nil)
			w.result(t, rt, acc.RunID)
			for _, es := range [][]event.Envelope{w.bus.of(acc.RunID), stored(t, w, acc.RunID)} {
				if msgs := ingressUserMessages(t, es); len(msgs) != 0 {
					t.Fatalf("user messages = %+v, want none", msgs)
				}
			}
		})
	}
}

func ingressUserMessages(t *testing.T, events []event.Envelope) []types.UserMessage {
	t.Helper()
	var out []types.UserMessage
	for _, m := range readJournal(t, events) {
		if v, ok := m.(types.UserMessage); ok {
			out = append(out, v)
		}
	}
	return out
}
