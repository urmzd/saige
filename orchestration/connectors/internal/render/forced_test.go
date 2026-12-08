package render_test

import (
	"encoding/json"
	"testing"

	"github.com/urmzd/humagen-sdk/orchestration/connectors/internal/render"
	"github.com/urmzd/humagen-sdk/orchestration/event"
)

// A run whose answer was forced at a step limit is done, and its view says
// it was forced and why, so a sink and a host hook can tell the person.
// The flag survives a snapshot.
func TestAForcedRunsViewSaysItWasForced(t *testing.T) {
	d := render.New()
	d.Apply(ev(1, event.TypeStarted, ""))
	d.Apply(ev(2, event.TypeCompleted, `{"text":"partial","forced":true,"forced_reason":"agent: max iterations reached"}`))
	v := d.View()
	if v.Status != render.StatusDone || !v.Forced || v.ForcedReason != "agent: max iterations reached" {
		t.Fatalf("View = status %q forced %v reason %q, want done and forced by the iteration limit", v.Status, v.Forced, v.ForcedReason)
	}
	data, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	var back render.Doc
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if got := back.View(); !got.Forced || got.ForcedReason != v.ForcedReason {
		t.Errorf("after a snapshot the view is forced %v reason %q", got.Forced, got.ForcedReason)
	}

	plain := render.New()
	plain.Apply(ev(1, event.TypeCompleted, `{"text":"done"}`))
	if v := plain.View(); v.Forced || v.ForcedReason != "" {
		t.Errorf("a run that finished on its own reads as forced: %+v", v)
	}
}
