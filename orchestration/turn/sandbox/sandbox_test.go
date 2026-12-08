package sandbox_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/urmzd/humagen-sdk/sandbox/controlplane"
	"github.com/urmzd/humagen-sdk/sandbox/metrics"
	"github.com/urmzd/humagen-sdk/sandbox/node/inproc"
	"github.com/urmzd/humagen-sdk/sandbox/tool"
	"github.com/urmzd/humagen-sdk/sandbox/workspace"

	"github.com/urmzd/humagen-sdk/orchestration/event"
	"github.com/urmzd/humagen-sdk/orchestration/turn"
	"github.com/urmzd/humagen-sdk/orchestration/turn/runtimetest"
	"github.com/urmzd/humagen-sdk/orchestration/turn/sandbox"
)

func plane(t *testing.T) sandbox.Plane {
	t.Helper()
	ws, err := workspace.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tools := tool.NewRegistry()
	return sandbox.Plane{Control: controlplane.NewMemory(inproc.NewFactory(tools, ws), metrics.Nop()), Tools: tools}
}

func pinned() turn.Pinned {
	return turn.Pinned{
		Name:    "echo",
		Version: "1",
		Digest:  "sha256:0123456789abcdef",
		Spec:    turn.Spec{Name: "echo", Provider: "fake", Model: "fake"},
	}
}

func input() turn.Input {
	return turn.Input{Trigger: event.Envelope{
		ID: "e1", Source: "orchestration:test", Type: event.TypeMessagePosted, Channel: "orchestration:test",
		Time:    time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		Data:    event.MessagePosted{Request: event.Request{Text: "say hello"}},
		Private: event.Private{"bot_user": "U0"},
	}}
}

// fake answers in two text deltas, and honours a stop on its context.
func fake(seen func(ctx context.Context, in turn.Input)) turn.Runtime {
	return turn.Func(func(ctx context.Context, _ turn.Pinned, in turn.Input, emit func(context.Context, event.Body) error) (turn.Result, error) {
		if seen != nil {
			seen(ctx, in)
		}
		select {
		case s := <-turn.StopSignal(ctx):
			return turn.Result{Stopped: &s}, nil
		default:
		}
		var text strings.Builder
		for _, part := range []string{"hel", "lo"} {
			if err := emit(ctx, event.Text{Text: part}); err != nil {
				return turn.Result{Text: text.String()}, err
			}
			text.WriteString(part)
		}
		return turn.Result{Text: text.String(), Prompt: "say hello"}, nil
	})
}

func TestSandboxedFakeConforms(t *testing.T) {
	t.Parallel()
	runtimetest.Run(t, runtimetest.Harness{
		New:    func(t *testing.T) turn.Runtime { return sandbox.Sandboxed(fake(nil), plane(t)) },
		Pinned: pinned(),
		Input:  input(),
	})
}

// The task runs with the caller's actor and the trigger's private data,
// neither of which crosses the task input.
func TestTheTaskActsForTheCaller(t *testing.T) {
	t.Parallel()
	var (
		actor   event.Actor
		private event.Private
		ws      bool
	)
	rt := sandbox.Sandboxed(fake(func(ctx context.Context, in turn.Input) {
		actor, _ = event.ActorFrom(ctx)
		private = in.Trigger.Private
		_, ws = sandbox.Workspace(ctx)
	}), plane(t))
	ctx := event.WithActor(t.Context(), event.Actor{ID: "U1"})
	res, err := rt.Turn(ctx, pinned(), input(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "hello" {
		t.Fatalf("Text = %q", res.Text)
	}
	if actor.ID != "U1" {
		t.Errorf("actor = %+v, want the caller's", actor)
	}
	if private["bot_user"] != "U0" {
		t.Errorf("private = %v, want the trigger's", private)
	}
	if !ws {
		t.Error("the task has no workspace")
	}
}

// A failed turn reports its error and what it produced.
func TestAFailedTurnKeepsItsText(t *testing.T) {
	t.Parallel()
	rt := sandbox.Sandboxed(turn.Func(func(ctx context.Context, _ turn.Pinned, _ turn.Input, emit func(context.Context, event.Body) error) (turn.Result, error) {
		_ = emit(ctx, event.Text{Text: "half"})
		return turn.Result{Text: "half"}, errors.New("model went away")
	}), plane(t))
	var got []event.Body
	res, err := rt.Turn(t.Context(), pinned(), input(), func(_ context.Context, b event.Body) error {
		got = append(got, b)
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "model went away") {
		t.Fatalf("err = %v", err)
	}
	if res.Text != "half" || len(got) != 1 {
		t.Fatalf("Text = %q, bodies = %v", res.Text, got)
	}
}

// The inner Runtime's decision whether a retry would repeat a failure
// crosses the task boundary with the error's message; a failure it did not
// decide on stays undecided.
func TestAFailedTurnKeepsItsRetryDecision(t *testing.T) {
	t.Parallel()
	cause := errors.New("model went away")
	for name, tc := range map[string]struct {
		err     error
		repeats bool
		decided bool
	}{
		"repeats":          {err: turn.WithRepeats(cause, true), repeats: true, decided: true},
		"does not repeat":  {err: turn.WithRepeats(cause, false), decided: true},
		"wrapped decision": {err: fmt.Errorf("inner: %w", turn.WithRepeats(cause, true)), repeats: true, decided: true},
		"undecided":        {err: cause},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rt := sandbox.Sandboxed(turn.Func(func(context.Context, turn.Pinned, turn.Input, func(context.Context, event.Body) error) (turn.Result, error) {
				return turn.Result{}, tc.err
			}), plane(t))
			_, err := rt.Turn(t.Context(), pinned(), input(), nil)
			if err == nil || !strings.Contains(err.Error(), "model went away") {
				t.Fatalf("err = %v, want the turn's failure", err)
			}
			repeats, decided := turn.Repeats(fmt.Errorf("run: %w", err))
			if repeats != tc.repeats || decided != tc.decided {
				t.Errorf("Repeats = %v, %v, want %v, %v", repeats, decided, tc.repeats, tc.decided)
			}
		})
	}
}

// A sandbox with nothing to run on fails closed.
func TestAnIncompleteSandboxRefuses(t *testing.T) {
	t.Parallel()
	for name, rt := range map[string]turn.Runtime{
		"inner": sandbox.Sandboxed(nil, plane(t)),
		"plane": sandbox.Sandboxed(fake(nil), sandbox.Plane{}),
	} {
		if _, err := rt.Turn(t.Context(), pinned(), input(), nil); !errors.Is(err, sandbox.ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
}

func TestDeploymentNameCarriesThePin(t *testing.T) {
	t.Parallel()
	if got := sandbox.DeploymentName(pinned()); got != "orchestration-echo-v1-0123456789ab" {
		t.Fatalf("DeploymentName = %q", got)
	}
}
