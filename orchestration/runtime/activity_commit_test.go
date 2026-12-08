package runtime_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/urmzd/humagen-sdk/agent/agenttest"
	drun "github.com/urmzd/humagen-sdk/durable/run"
	"github.com/urmzd/humagen-sdk/orchestration/event"
	"github.com/urmzd/humagen-sdk/orchestration/runtime"
	"github.com/urmzd/humagen-sdk/orchestration/turn"
	"github.com/urmzd/humagen-sdk/orchestration/turn/native"
)

type outcomeRecordFault struct {
	durableLedger
	agent  atomic.Bool
	commit atomic.Bool
}

func (l *outcomeRecordFault) Record(ctx context.Context, rec drun.Record) (drun.Record, error) {
	if rec.Name == runtime.ActivityAgent && l.agent.CompareAndSwap(false, true) {
		return drun.Record{}, errors.New("failed to record the first model outcome")
	}
	if rec.Name == runtime.ActivityCommit && l.commit.CompareAndSwap(false, true) {
		return drun.Record{}, errors.New("failed to record the first publication")
	}
	return l.durableLedger.Record(ctx, rec)
}

func TestActivityCommitUsesOnlyTheRecordedAttempt(t *testing.T) {
	w := newWorld(t)
	w.ledger = &outcomeRecordFault{durableLedger: w.ledger}
	var mu sync.Mutex
	var staged, published []runtime.TurnActivity
	exec := turn.Func(func(ctx context.Context, _ turn.Pinned, _ turn.Input, _ func(context.Context, event.Body) error) (turn.Result, error) {
		a, ok := runtime.ActivityFrom(ctx)
		req, _ := runtime.RequestFrom(ctx)
		if !ok || a.Key == "" || a.Attempt != req.Attempt || a.RunID != req.RunID || a.Tenant != req.Tenant {
			return turn.Result{}, fmt.Errorf("turn has wrong activity reference: %+v", a)
		}
		mu.Lock()
		staged = append(staged, a)
		mu.Unlock()
		return turn.Result{Text: "completed"}, nil
	})
	commit := func(ctx context.Context, a runtime.TurnActivity) error {
		_, records, err := w.ledger.Load(ctx, a.RunID)
		if err != nil {
			return err
		}
		for _, rec := range records {
			if rec.Name != runtime.ActivityAgent || rec.Status != drun.RecordOK {
				continue
			}
			var outcome runtime.Outcome
			if err := json.Unmarshal(rec.Output, &outcome); err != nil {
				return err
			}
			if outcome.RecordedActivity != nil && *outcome.RecordedActivity == a {
				mu.Lock()
				published = append(published, a)
				mu.Unlock()
				return nil
			}
		}
		return fmt.Errorf("activity %+v published before its outcome was recorded", a)
	}
	rt := w.runtime(t, newExecutor(""), runtime.WithRuntime(exec), runtime.WithActivityCommit(commit))
	w.work(t, rt, nil)
	runID := w.accept(t, rt, tag("docs-bot", "record-retries", "write"))
	w.result(t, rt, runID)

	mu.Lock()
	defer mu.Unlock()
	if len(staged) != 2 || staged[0].Key != staged[1].Key || staged[0].Attempt == staged[1].Attempt {
		t.Fatalf("staged activities = %+v", staged)
	}
	if len(published) != 2 || published[0] != staged[1] || published[1] != staged[1] {
		t.Fatalf("published activities = %+v, want two attempts of %+v", published, staged[1])
	}
}

func TestActivityCommitPublishesBeforeParkingAndUsesANewKeyOnResume(t *testing.T) {
	w := newWorld(t)
	p := newParking(t, w,
		call("c1", native.AskPersonToolName, map[string]any{"question": "Continue?"}),
		agenttest.TextResponse("Done."))
	published := make(chan runtime.TurnActivity, 2)
	rt := p.rt(t, runtime.WithActivityCommit(func(_ context.Context, a runtime.TurnActivity) error {
		select {
		case published <- a:
			return nil
		default:
			return errors.New("activity published more than once")
		}
	}))
	p.workers(t, rt, 1, 0)
	runID := p.accept(t, rt, tag("ops", "publish-before-park", "ship"))
	question := p.parkedOn(t, rt, runID)
	var first runtime.TurnActivity
	select {
	case first = <-published:
	default:
		t.Fatal("question published before staged effects")
	}
	p.answer(t, rt, runID, question.ID, event.Answer{Text: "yes"})
	p.result(t, rt, runID)
	select {
	case second := <-published:
		if second.Key == first.Key || first.RunID != runID || second.RunID != runID {
			t.Fatalf("park and resume activities = %+v, %+v", first, second)
		}
	default:
		t.Fatal("resumed activity's effects were not published")
	}
}
