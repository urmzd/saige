package runtime

import (
	"testing"

	saigetypes "github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/orchestration/event"
	"github.com/urmzd/humagen-sdk/orchestration/journal"
	turnrt "github.com/urmzd/humagen-sdk/orchestration/turn"
)

func TestAnUnverifiedTwinHasUnknownProvenance(t *testing.T) {
	d, err := journal.EncodeDelta(journal.Nest([]string{"outer", "inner"}, saigetypes.PartDelta{Text: "same"}))
	if err != nil {
		t.Fatal(err)
	}
	d.TextProvenance, d.LegacyTextSeq = event.TextTwin, 99
	r := &Runtime{events: turnrt.EventsDual}
	for _, tc := range []struct {
		name     string
		previous publishedText
	}{
		{"missing", publishedText{}},
		{"different path", publishedText{seq: 4, body: event.Text{Text: "same", Parent: []string{"outer/inner"}}}},
		{"different text", publishedText{seq: 4, body: event.Text{Text: "other", Parent: []string{"outer", "inner"}}}},
		{"different sequence", publishedText{seq: 3, body: event.Text{Text: "same", Parent: []string{"outer", "inner"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := r.textProvenance(d, tc.previous, 5)
			if got.TextProvenance != "" || got.LegacyTextSeq != 0 {
				t.Errorf("unverified text provenance = %q at %d, want unknown", got.TextProvenance, got.LegacyTextSeq)
			}
		})
	}
}

func TestAMixedPayloadHasUnknownTextProvenance(t *testing.T) {
	d, err := journal.EncodeDelta(saigetypes.PartDelta{Text: "same", Thinking: "different payload"})
	if err != nil {
		t.Fatal(err)
	}
	d.TextProvenance = event.TextTwin
	for _, events := range []turnrt.Events{turnrt.EventsDual, turnrt.EventsMessages} {
		r := &Runtime{events: events}
		got := r.textProvenance(d, publishedText{seq: 4, body: event.Text{Text: "same"}}, 5)
		if got.TextProvenance != "" || got.LegacyTextSeq != 0 {
			t.Errorf("%s mixed payload provenance = %q at %d, want unknown", events, got.TextProvenance, got.LegacyTextSeq)
		}
	}
}
