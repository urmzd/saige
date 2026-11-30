package event_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/urmzd/saige/flow/event"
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
	data, err := os.ReadFile(filepath.Join("testdata", event.TypeCompleted+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var env event.Envelope
	if err := json.Unmarshal(data, &env); err != nil {
		t.Fatal(err)
	}
	if got := env.Data.(event.Completed); got.Forced || got.ForcedReason != "" {
		t.Errorf("decoded %+v, want it not forced", got)
	}
}
