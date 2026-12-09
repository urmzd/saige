package runtime_test

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/urmzd/humagen-sdk/agent/agenttest"
	saigetypes "github.com/urmzd/humagen-sdk/agent/types"
	dqueue "github.com/urmzd/humagen-sdk/durable/queue"
	drun "github.com/urmzd/humagen-sdk/durable/run"

	"github.com/urmzd/humagen-sdk/orchestration/bus"
	"github.com/urmzd/humagen-sdk/orchestration/event"
	runjournal "github.com/urmzd/humagen-sdk/orchestration/journal"
	"github.com/urmzd/humagen-sdk/orchestration/runtime"
	"github.com/urmzd/humagen-sdk/orchestration/turn"
	"github.com/urmzd/humagen-sdk/orchestration/turn/native"
)

// ── fixtures ────────────────────────────────────────────────────────

// stored reads a run's durable journal back as a host reads it: every entry
// durable.Emit recorded, decoded from its stored bytes (runtime.DecodeEntry).
// A queue that keeps no journal, as the Postgres queue these tests run on
// under SAIGE_TEST_POSTGRES_DSN does not, records nothing durable.Emit
// writes: the run's events are then read from the bus instead, each through
// its stored bytes, so the test still runs against that ledger.
func stored(t *testing.T, w *world, runID string) []event.Envelope {
	t.Helper()
	log, ok := w.queue.(dqueue.DeltaLog)
	if !ok {
		t.Logf("the queue %T keeps no journal: reading the run's events from the bus", w.queue)
		var out []event.Envelope
		for _, e := range w.bus.of(runID) {
			if e.Seq == runtime.SeqAccepted || (e.Seq == runtime.SeqAccepted+1 && e.Type == event.TypeMessage) {
				continue // published before the run, never journaled
			}
			raw, err := json.Marshal(e)
			if err != nil {
				t.Fatal(err)
			}
			back, err := runtime.DecodeEntry(raw)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, back)
		}
		return out
	}
	deltas, _, err := log.Read(context.Background(), runID, "", 0)
	if err != nil {
		t.Fatalf("read the journal: %v", err)
	}
	var out []event.Envelope
	for _, d := range deltas {
		if d.Kind == drun.DeltaAttempt || d.Kind == drun.DeltaSeal || len(d.Payload) == 0 {
			continue
		}
		e, err := runtime.DecodeEntry(d.Payload)
		if err != nil {
			t.Fatalf("decode journal entry %s: %v", d.Payload, err)
		}
		out = append(out, e)
	}
	slices.SortStableFunc(out, func(a, b event.Envelope) int { return compareSeq(a.Seq, b.Seq) })
	return out
}

func compareSeq(a, b uint64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// legacyOnly is a journal as a deployment that published only the legacy run
// types would have stored it.
func legacyOnly(events []event.Envelope) []event.Envelope {
	return slices.DeleteFunc(slices.Clone(events), func(e event.Envelope) bool {
		return e.Type == event.TypeMessage || e.Type == event.TypeMessageDelta
	})
}

// readJournal reads a journal into messages, failing the test on an error.
func readJournal(t *testing.T, events []event.Envelope) []saigetypes.Message {
	t.Helper()
	msgs, err := runjournal.Messages(events)
	if err != nil {
		t.Fatalf("journal.Messages: %v", err)
	}
	return msgs
}

// statuses returns the run's own status parts in order.
func statuses(msgs []saigetypes.Message) []saigetypes.StatusPart {
	var out []saigetypes.StatusPart
	for _, m := range msgs {
		for _, s := range saigetypes.Each[saigetypes.StatusPart](m) {
			if s.Run == "" {
				out = append(out, s)
			}
		}
	}
	return out
}

func phases(ss []saigetypes.StatusPart) []saigetypes.RunPhase {
	out := make([]saigetypes.RunPhase, len(ss))
	for i, s := range ss {
		out[i] = s.Phase
	}
	return out
}

// conversation returns the external messages: what the model was part of.
func conversation(msgs []saigetypes.Message) []saigetypes.Message {
	var out []saigetypes.Message
	for _, m := range msgs {
		if !saigetypes.IsInternal(m) {
			out = append(out, m)
		}
	}
	return out
}

// describe renders messages one per line, for a failure message.
func describe(msgs []saigetypes.Message) string {
	var b strings.Builder
	for _, m := range msgs {
		w, _ := saigetypes.ToWire(m)
		fmt.Fprintf(&b, "%s %s:", w.Role, w.Visibility)
		for _, p := range w.Parts {
			b.WriteString(" ")
			b.Write(p)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// unexecutedArgsCleared returns msgs with the arguments of every tool call
// that has no result cleared.
func unexecutedArgsCleared(msgs []saigetypes.Message) []saigetypes.Message {
	ran := map[string]bool{}
	for _, m := range msgs {
		for _, r := range saigetypes.Each[saigetypes.ToolResultPart](m) {
			ran[r.CallID] = true
		}
	}
	out := make([]saigetypes.Message, len(msgs))
	for i, m := range msgs {
		a, ok := m.(saigetypes.AssistantMessage)
		if !ok {
			out[i] = m
			continue
		}
		parts := slices.Clone(a.Parts)
		for j, p := range parts {
			if c, ok := p.(saigetypes.ToolCallPart); ok && !ran[c.ID] {
				c.Arguments = nil
				parts[j] = c
			}
		}
		a.Parts = parts
		out[i] = a
	}
	return out
}

// deployer is the parking world's agent with its deploy tool free to run: no
// approval.
func deployer(t *testing.T, w *world, script ...[]saigetypes.Delta) *parking {
	t.Helper()
	return newParkingWith(t, w, func(s *native.Spec) { s.Approvals = nil }, script...)
}

// slowDeployer is deployer over a model that takes a few milliseconds to
// answer, so each call's timing is measurable in whole milliseconds.
func slowDeployer(t *testing.T, w *world, script ...[]saigetypes.Delta) *parking {
	t.Helper()
	p := deployer(t, w, script...)
	p.exec = sandboxOf(t, w.specs, map[string]saigetypes.Provider{"ops": slow{p.model}},
		runtime.WithCatalog(func(runtime.Request, func(event.Action) error) (native.Tools, error) {
			return native.StaticTools(p.deploy), nil
		}))
	return p
}

// slow is a provider that waits before it answers.
type slow struct{ *agenttest.ScriptedProvider }

func (s slow) Stream(ctx context.Context, req saigetypes.Request) (<-chan saigetypes.Delta, error) {
	time.Sleep(5 * time.Millisecond)
	return s.ScriptedProvider.Stream(ctx, req)
}

// untimed returns msgs with the timing of each usage part cleared: the legacy
// run.usage.v1 never carried it.
func untimed(msgs []saigetypes.Message) []saigetypes.Message {
	out := make([]saigetypes.Message, len(msgs))
	for i, m := range msgs {
		out[i] = m
		sm, ok := m.(saigetypes.SystemMessage)
		if !ok {
			continue
		}
		parts := slices.Clone(sm.Parts)
		for j, p := range parts {
			if u, ok := p.(saigetypes.UsagePart); ok {
				u.FirstTokenMS, u.DurationMS = 0, 0
				parts[j] = u
			}
		}
		sm.Parts = parts
		out[i] = sm
	}
	return out
}

// ── tests ───────────────────────────────────────────────────────────

// A run that publishes both models stores one journal that reads into the
// same messages either way: from its run.message.v1 events, and, with those
// left out, from its legacy run types through the legacy reader. The
// messages are the conversation the model was part of and the run's own
// record around it.
func TestARunJournalReadsIntoTheSameMessagesFromEitherModel(t *testing.T) {
	w := newWorld(t)
	p := slowDeployer(t, w,
		sayThenCall("Deploying.", "c1", "deploy", map[string]any{"env": "prod"}),
		agenttest.TextResponse("Deployed to prod."))
	rt := p.rt(t, runtime.WithEvents(turn.EventsDual))
	p.workers(t, rt, 1, 0)
	runID := p.accept(t, rt, tag("ops", "evt-1", "ship the fix"))
	if out := p.result(t, rt, runID); !strings.HasSuffix(out.Text, "Deployed to prod.") {
		t.Fatalf("Output = %+v", out)
	}

	journaled := stored(t, w, runID)
	modern := readJournal(t, journaled)
	legacy := readJournal(t, legacyOnly(journaled))
	// The legacy types never carried a call's timing; everything else
	// reads back the same.
	if !reflect.DeepEqual(untimed(modern), legacy) {
		t.Fatalf("the journal reads differently from the two models\nmessage model:\n%s\nlegacy types:\n%s",
			describe(modern), describe(legacy))
	}
	// The bus saw the same run the journal kept, announced first: the run
	// is accepted before any attempt exists, so its status is on the bus
	// alone.
	accepted := saigetypes.InternalMsg(saigetypes.StatusPart{Phase: saigetypes.RunAccepted})
	if live := readJournal(t, p.bus.of(runID)); !reflect.DeepEqual(live, append([]saigetypes.Message{accepted}, modern...)) {
		t.Fatalf("the bus and the journal disagree\nbus:\n%s\njournal:\n%s", describe(live), describe(modern))
	}

	want := []saigetypes.Message{
		saigetypes.AssistantMsg(saigetypes.Text("Deploying."),
			saigetypes.ToolCallPart{ID: "c1", Name: "deploy", Arguments: map[string]any{"env": "prod"}}),
		saigetypes.ToolResults(saigetypes.ToolOK("c1", saigetypes.Text("deployed to prod"))),
		saigetypes.AssistantMsg(saigetypes.Text("Deployed to prod.")),
	}
	got := conversation(modern)
	if describe(got) != describe(want) {
		t.Fatalf("conversation =\n%s\nwant\n%s", describe(got), describe(want))
	}
	if ph := phases(statuses(modern)); !slices.Equal(ph, []saigetypes.RunPhase{saigetypes.RunStarted, saigetypes.RunCompleted}) {
		t.Fatalf("status phases = %v, want started then completed", ph)
	}
	var usage []saigetypes.UsagePart
	for _, m := range modern {
		for _, u := range saigetypes.Each[saigetypes.UsagePart](m) {
			usage = append(usage, u)
		}
	}
	if len(usage) != 2 {
		t.Fatalf("usage records = %+v, want one per model call", usage)
	}
	for _, u := range usage {
		if u.DurationMS < 5 || u.FirstTokenMS < 5 || u.FirstTokenMS > u.DurationMS {
			t.Errorf("usage timing first token %dms, duration %dms: want both measured", u.FirstTokenMS, u.DurationMS)
		}
	}
	for _, e := range journaled {
		if e.Type == event.TypeUsageCall {
			raw, _ := json.Marshal(e)
			if strings.Contains(string(raw), "first_token_ms") || strings.Contains(string(raw), "duration_ms") {
				t.Errorf("run.usage.v1 carries timing: %s", raw)
			}
		}
	}
	for _, m := range modern {
		for _, p := range saigetypes.PartsOf(m) {
			if saigetypes.IsMetadata(p) != saigetypes.IsInternal(m) {
				t.Errorf("%s part in a message of visibility %s", p.Kind(), saigetypes.VisibilityOf(m))
			}
		}
	}
}

// A subscriber to the message model receives the tool's execution as it
// happens: the start and the end of each call, with its output. A
// subscriber to "run" receives none of it: the message model is opt-in.
func TestToolExecutionDeltasReachASubscriber(t *testing.T) {
	w := newWorld(t)
	p := deployer(t, w,
		sayThenCall("Deploying.", "c1", "deploy", map[string]any{"env": "staging"}),
		agenttest.TextResponse("Done."))
	rt := p.rt(t, runtime.WithEvents(turn.EventsDual))
	p.workers(t, rt, 1, 0)
	tg := tag("ops", "evt-1", "ship")

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	sub := func(types ...string) bus.Stream {
		s, err := w.bus.Subscribe(ctx, bus.Subscription{Tenant: "acme", Channels: []string{tg.event().Channel}, Types: types})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	messages, everything := sub("run.message"), sub("run")

	runID := p.accept(t, rt, tg)
	p.result(t, rt, runID)

	var start, end bool
	for !start || !end {
		e, err := messages.Recv(ctx)
		if err != nil {
			t.Fatalf("the subscriber stopped before the tool's end: %v (start %v, end %v)", err, start, end)
		}
		b, ok := e.Data.(event.MessageDelta)
		if !ok {
			continue
		}
		d, parent, err := runjournal.DecodeDelta(b)
		if err != nil {
			t.Fatal(err)
		}
		switch v := d.(type) {
		case saigetypes.ToolExecStartDelta:
			start = start || (v.ToolCallID == "c1" && v.Name == "deploy" && len(parent) == 0)
		case saigetypes.ToolExecEndDelta:
			if v.ToolCallID == "c1" {
				if v.Result != "deployed to staging" {
					t.Fatalf("tool end = %+v", v)
				}
				end = true
			}
		}
	}

	for {
		e, err := everything.Recv(ctx)
		if err != nil {
			t.Fatalf("the run subscriber never saw the run end: %v", err)
		}
		if e.Type == event.TypeMessage || e.Type == event.TypeMessageDelta {
			t.Fatalf("a subscriber to \"run\" received %s", e.Type)
		}
		if e.Type == event.TypeCompleted {
			break
		}
	}
	// The model was never sent a delta: its second call holds the
	// conversation and nothing else.
	if reqs := p.model.Requests(); len(reqs) != 2 || strings.Contains(renderMessages(reqs[1].Messages), "tool.exec") {
		t.Fatalf("model requests = %d", len(reqs))
	}
}

// Each lifecycle step the ledger takes a run through is reported as an
// internal status message, after the ledger recorded it: a run that parks
// on a question waits pending with a parked status, and ends as the ledger
// ends it, completed, stopped or failed.
func TestStatusMessagesFollowTheLedger(t *testing.T) {
	approve := func(t *testing.T, p *parking, rt *runtime.Runtime, runID string, q event.Question) {
		p.answer(t, rt, runID, q.ID, event.Answer{Decision: event.DecisionApprove})
	}
	stop := func(t *testing.T, p *parking, rt *runtime.Runtime, runID string, _ event.Question) {
		p.stop(t, rt, "acme", runID, "Not today", "U1")
	}
	for _, tc := range []struct {
		name   string
		then   func(*testing.T, *parking, *runtime.Runtime, string, event.Question)
		phases []saigetypes.RunPhase
		ledger drun.RunStatus
	}{
		{"answered", approve, []saigetypes.RunPhase{saigetypes.RunStarted, saigetypes.RunParked, saigetypes.RunResumed,
			saigetypes.RunCompleted}, drun.StatusSucceeded},
		// The stop is announced by the attempt that reads it, which resumes
		// the run to end it.
		{"stopped while parked", stop, []saigetypes.RunPhase{saigetypes.RunStarted, saigetypes.RunParked,
			saigetypes.RunResumed, saigetypes.RunStopped}, drun.StatusSucceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			p := newParking(t, w, sayThenCall("Deploying.", "c1", "deploy", map[string]any{"env": "prod"}),
				agenttest.TextResponse("Done."))
			rt := p.rt(t, runtime.WithEvents(turn.EventsDual))
			p.workers(t, rt, 2, 0)
			runID := p.accept(t, rt, tag("ops", "evt-1", "ship"))
			q := p.parkedOn(t, rt, runID)

			parked := statuses(readJournal(t, p.bus.of(runID)))
			if ph := phases(parked); !slices.Equal(ph, []saigetypes.RunPhase{saigetypes.RunAccepted, saigetypes.RunStarted, saigetypes.RunParked}) {
				t.Fatalf("while parked the statuses are %v", ph)
			}
			if qs, err := runjournal.Questions(parked[2]); err != nil || len(qs) != 1 || qs[0].ID != q.ID {
				t.Fatalf("the parked status carries %+v (%v), want the question", qs, err)
			}
			if rec, err := p.ledger.GetRun(context.Background(), runID); err != nil || rec.Status != drun.StatusPending {
				t.Fatalf("the ledger has the parked run %v (%v), want pending", rec.Status, err)
			}

			tc.then(t, p, rt, runID, q)
			p.result(t, rt, runID)
			rec, err := p.ledger.GetRun(context.Background(), runID)
			if err != nil || rec.Status != tc.ledger {
				t.Fatalf("the ledger has the run %v (%v), want %v", rec.Status, err, tc.ledger)
			}
			msgs := readJournal(t, stored(t, w, runID))
			if ph := phases(statuses(msgs)); !slices.Equal(ph, tc.phases) {
				t.Fatalf("status phases = %v, want %v", ph, tc.phases)
			}
			// A legacy journal carries a call's arguments only once the
			// call executes: the one thing it cannot give back is the
			// arguments of a call a stop ended before it ran.
			if legacy := readJournal(t, legacyOnly(stored(t, w, runID))); !reflect.DeepEqual(unexecutedArgsCleared(legacy), unexecutedArgsCleared(untimed(msgs))) {
				t.Fatalf("the legacy reading differs\nmessage model:\n%s\nlegacy types:\n%s", describe(msgs), describe(legacy))
			}
		})
	}

	t.Run("failed", func(t *testing.T) {
		w := newWorld(t)
		p := deployer(t, w)
		p.model.Errors = []error{fmt.Errorf("%w: the test refuses", saigetypes.ErrInvalidModelConfig)}
		p.model.Responses = [][]saigetypes.Delta{nil}
		rt := p.rt(t, runtime.WithEvents(turn.EventsDual))
		p.workers(t, rt, 1, 0)
		runID := p.accept(t, rt, tag("ops", "evt-1", "ship"))
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, err := rt.Result(ctx, runID); err == nil {
			t.Fatal("the run did not fail")
		}
		rec, err := p.ledger.GetRun(context.Background(), runID)
		if err != nil || rec.Status != drun.StatusFailed {
			t.Fatalf("the ledger has the run %v (%v), want failed", rec.Status, err)
		}
		ss := statuses(readJournal(t, stored(t, w, runID)))
		if ph := phases(ss); !slices.Equal(ph, []saigetypes.RunPhase{saigetypes.RunStarted, saigetypes.RunFailed}) {
			t.Fatalf("status phases = %v, want started then failed", ph)
		}
		if f := ss[1]; !f.Terminal || !strings.Contains(f.Error, "the test refuses") {
			t.Fatalf("failed status = %+v, want terminal with the error", f)
		}
	})
}

type stopOnParkBus struct {
	bus.Bus
	stop func(context.Context, string) error
}

func (b *stopOnParkBus) Publish(ctx context.Context, e event.Envelope) error {
	if err := b.Bus.Publish(ctx, e); err != nil || e.Type != event.TypeParked {
		return err
	}
	return b.stop(ctx, e.Run)
}

func TestStopDuringParkAnnouncementGetsItsOwnSequenceBand(t *testing.T) {
	b := &stopOnParkBus{Bus: newBroker(t)}
	w := newWorldOn(t, b)
	p := newParking(t, w, sayThenCall("Deploying.", "c1", "deploy", map[string]any{"env": "prod"}))
	rt := p.rt(t, runtime.WithEvents(turn.EventsDual))
	b.stop = func(ctx context.Context, runID string) error {
		return rt.Stop(ctx, runtime.StopRequest{Tenant: "acme", RunID: runID, Reason: "Not today", By: "U1"})
	}
	p.workers(t, rt, 2, 0)
	runID := p.accept(t, rt, tag("ops", "evt-1", "ship"))
	if out := p.result(t, rt, runID); out.Stopped == nil || out.Stopped.Reason != "Not today" {
		t.Fatalf("result = %+v, want the recorded stop", out)
	}
	want := []saigetypes.RunPhase{saigetypes.RunStarted, saigetypes.RunParked, saigetypes.RunResumed, saigetypes.RunStopped}
	if got := phases(statuses(readJournal(t, stored(t, w, runID)))); !slices.Equal(got, want) {
		t.Fatalf("status phases = %v, want %v", got, want)
	}
}

// Under the message model alone, a run publishes no legacy run type but its
// announcement, and its journal still reads into the full run.
func TestTheMessageModelAloneReplacesTheLegacyTypes(t *testing.T) {
	w := newWorld(t)
	p := deployer(t, w,
		sayThenCall("Deploying.", "c1", "deploy", map[string]any{"env": "prod"}),
		agenttest.TextResponse("Deployed to prod."))
	rt := p.rt(t, runtime.WithEvents(turn.EventsMessages))
	p.workers(t, rt, 1, 0)
	runID := p.accept(t, rt, tag("ops", "evt-1", "ship"))
	p.result(t, rt, runID)

	events := p.bus.of(runID)
	for _, e := range events {
		if runjournal.Legacy(e.Type) {
			t.Errorf("published legacy %s under the message model", e.Type)
		}
	}
	msgs := readJournal(t, stored(t, w, runID))
	if ph := phases(statuses(msgs)); !slices.Equal(ph, []saigetypes.RunPhase{saigetypes.RunStarted, saigetypes.RunCompleted}) {
		t.Fatalf("status phases = %v", ph)
	}
	// The announcement is a status too, in run.accepted.v1's place.
	if first := events[0]; first.Seq != runtime.SeqAccepted || first.Type != event.TypeMessage {
		t.Fatalf("the run was announced with %s at %d", first.Type, first.Seq)
	} else if ph, ok := first.Data.(event.Message).Status(); !ok || ph != string(saigetypes.RunAccepted) {
		t.Fatalf("the announcement reports %q", ph)
	}
	if got := conversation(msgs); len(got) != 3 {
		t.Fatalf("conversation =\n%s", describe(got))
	}
}

// The default publishes what a deployment always published: nothing of the
// message model.
func TestTheDefaultPublishesOnlyTheLegacyTypes(t *testing.T) {
	w := newWorld(t)
	p := deployer(t, w, agenttest.TextResponse("Hi."))
	rt := p.rt(t)
	p.workers(t, rt, 1, 0)
	runID := p.accept(t, rt, tag("ops", "evt-1", "hello"))
	p.result(t, rt, runID)
	for _, e := range p.bus.of(runID) {
		if e.Type == event.TypeMessage || e.Type == event.TypeMessageDelta {
			t.Fatalf("published %s by default", e.Type)
		}
	}
}

func TestLiveTextProvenanceSurvivesTheJournal(t *testing.T) {
	longText := strings.Repeat("界", event.MaxToolOutput/2) + "private tail"
	wantLegacy := []event.Text{
		{Text: longText, Parent: []string{"outer", "inner"}},
		{Text: "child", Parent: []string{"outer"}},
		{Text: "root"},
	}
	// The script supplies the same wrapped frames as a nested agent, while
	// the turn and durable publisher exercise the real publication modes.
	var script []saigetypes.Delta
	for _, fragment := range wantLegacy {
		for _, d := range agenttest.TextResponse(fragment.Text) {
			script = append(script, runjournal.Nest(fragment.Parent, d))
		}
	}
	for _, tc := range []struct {
		mode turn.Events
		want event.TextProvenance
	}{
		{turn.EventsLegacy, ""},
		{turn.EventsDual, event.TextTwin},
		{turn.EventsMessages, event.TextSole},
	} {
		t.Run(tc.mode.String(), func(t *testing.T) {
			w := newWorld(t)
			p := deployer(t, w, script)
			rt := p.rt(t, runtime.WithEvents(tc.mode))
			p.workers(t, rt, 1, 0)
			runID := p.accept(t, rt, tag("ops", "evt-1", "ship"))
			p.result(t, rt, runID)

			var legacy, typed []event.Text
			var previous event.Envelope
			for _, e := range stored(t, w, runID) {
				switch b := e.Data.(type) {
				case event.Text:
					legacy = append(legacy, b)
				case event.MessageDelta:
					d, path, err := runjournal.DecodeDelta(b)
					if err != nil {
						t.Fatal(err)
					}
					part, ok := d.(saigetypes.PartDelta)
					if !ok || part.Text == "" {
						if b.TextProvenance != "" || b.LegacyTextSeq != 0 {
							t.Errorf("%s claims text provenance %q", b.Kind, b.TextProvenance)
						}
						break
					}
					if b.TextProvenance != tc.want {
						t.Errorf("path %q provenance = %q, want %q", path, b.TextProvenance, tc.want)
					}
					if b.TextProvenance == event.TextTwin {
						if twin, ok := previous.Data.(event.Text); !ok || b.LegacyTextSeq != previous.Seq || !slices.Equal(twin.Parent, path) || runjournal.Clip(twin.Text) != part.Text {
							t.Errorf("path %q typed text has no corresponding legacy fragment before it", path)
						}
					} else if b.LegacyTextSeq != 0 {
						t.Errorf("path %q has a legacy sequence without a published twin", path)
					}
					typed = append(typed, event.Text{Text: part.Text, Parent: path})
				}
				previous = e
			}
			wantLegacy, wantTyped := wantLegacy, slices.Clone(wantLegacy)
			if !tc.mode.Legacy() {
				wantLegacy = nil
			}
			if !reflect.DeepEqual(legacy, wantLegacy) {
				t.Errorf("legacy text fragments = %d, want %d with matching paths and text", len(legacy), len(wantLegacy))
			}
			wantTyped[0].Text = runjournal.Clip(longText)
			if !tc.mode.Messages() {
				wantTyped = nil
			}
			if !reflect.DeepEqual(typed, wantTyped) {
				t.Fatalf("typed text fragments = %d, want %d with matching paths and clipped text", len(typed), len(wantTyped))
			}
			if tc.mode.Messages() && (!utf8.ValidString(typed[0].Text) || len(typed[0].Text) > event.MaxToolOutput || strings.Contains(typed[0].Text, "private tail")) {
				t.Error("nested typed fragment must be bounded at a character boundary")
			}
		})
	}
}

func TestOlderLiveTextHasUnknownProvenance(t *testing.T) {
	const raw = `{"v":2,"kind":"part.delta","data":{"index":0,"text":"hello"}}`
	b, err := event.Decode(event.TypeMessageDelta, json.RawMessage(raw))
	if err != nil {
		t.Fatal(err)
	}
	if got := b.(event.MessageDelta); got.TextProvenance != "" || got.LegacyTextSeq != 0 {
		t.Fatalf("old text provenance = %q at %d, want unknown", got.TextProvenance, got.LegacyTextSeq)
	}
	encoded, err := json.Marshal(b)
	if err != nil || string(encoded) != raw {
		t.Fatalf("old text round trip = %s, %v, want %s", encoded, err, raw)
	}
}
