package render

import (
	"encoding/json"
	"testing"
)

// A call made with no arguments carries {} on the wire and shows nothing,
// as a call with no arguments field does.
func TestCompactShowsNoArgumentsForTheEmptyObject(t *testing.T) {
	for raw, want := range map[string]string{"": "", "null": "", "{}": "", "{ }": "", `{"q": 1}`: `{"q":1}`} {
		if got := compact(json.RawMessage(raw)); got != want {
			t.Errorf("compact(%q) = %q, want %q", raw, got, want)
		}
	}
}
