package sink_test

import (
	"testing"

	"github.com/urmzd/humagen-sdk/orchestration/connectors/internal/render"
	"github.com/urmzd/humagen-sdk/orchestration/event"
)

// A forced answer says in the body that the agent stopped at its step
// limit, so a reader does not take it for finished work.
func TestAForcedAnswerSaysItStoppedAtItsStepLimit(t *testing.T) {
	d := render.New()
	d.Apply(ev(1, event.TypeStarted, ""))
	d.Apply(ev(2, event.TypeCompleted, `{"text":"Two files read.","forced":true,"forced_reason":"agent: max iterations reached"}`))
	want := "docs-bot (done)\n\nTwo files read.\n\nstopped at its step limit: the answer may be incomplete"
	if got := layout(d.View()); got != want {
		t.Fatalf("layout = %q, want %q", got, want)
	}

	plain := render.New()
	plain.Apply(ev(1, event.TypeCompleted, `{"text":"All done."}`))
	if got, want := layout(plain.View()), "docs-bot (done)\n\nAll done."; got != want {
		t.Errorf("layout = %q, want %q", got, want)
	}
}
