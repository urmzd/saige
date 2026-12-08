package event_test

import (
	"encoding/json"
	"testing"

	"github.com/urmzd/humagen-sdk/orchestration/event"
)

// A forced answer's flag and reason travel on run.completed.v1, and the
// renderer still renders the answer alone, so a thread that replays the
// run reads the same bytes whether or not it was forced.
func TestACompletedBodyCarriesWhetherItsAnswerWasForced(t *testing.T) {
	t.Parallel()
	b := event.Completed{Attempt: 1, Text: "I stopped at my step limit.", Forced: true, ForcedReason: "agent: max iterations reached"}
	data, err := json.Marshal(sample(b))
	if err != nil {
		t.Fatal(err)
	}
	var env event.Envelope
	if err := json.Unmarshal(data, &env); err != nil {
		t.Fatal(err)
	}
	got, ok := env.Data.(event.Completed)
	if !ok {
		t.Fatalf("decoded %T, want event.Completed", env.Data)
	}
	if got != b {
		t.Errorf("decoded %+v, want %+v", got, b)
	}
	e, _ := event.Lookup(event.TypeCompleted)
	if r, err := e.Render(env); err != nil || r != b.Text {
		t.Errorf("Render = %q, %v, want the answer alone", r, err)
	}
}

// A run.completed.v1 written before the field existed decodes as not
// forced.
func TestACompletedBodyWrittenBeforeForcedIsNotForced(t *testing.T) {
	t.Parallel()
	var env event.Envelope
	old := `{"id":"e1","source":"orchestration://run/r1","type":"run.completed.v1","channel":"slack://T1/C1","tenant":"acme","run":"r1","seq":3,"data":{"attempt":1,"text":"Deployed."}}`
	if err := json.Unmarshal([]byte(old), &env); err != nil {
		t.Fatal(err)
	}
	if got := env.Data.(event.Completed); got.Forced || got.ForcedReason != "" || got.Text != "Deployed." {
		t.Errorf("decoded %+v, want it not forced", got)
	}
}
