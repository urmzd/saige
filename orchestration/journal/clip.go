package journal

import (
	"strconv"
	"unicode/utf8"

	"github.com/urmzd/humagen-sdk/orchestration/event"
)

// Clip returns s bounded by event.MaxToolOutput bytes. Text over the bound is
// cut at a character boundary, never inside one, and ends with a marker that
// says how many bytes were left out.
func Clip(s string) string { return clipTo(s, event.MaxToolOutput) }

func clipTo(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	cut := limit - len(clipMarker(len(s)))
	if cut < 0 {
		cut = 0
	}
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + clipMarker(len(s)-cut)
}

func clipMarker(left int) string {
	return "\n[" + strconv.Itoa(left) + " more bytes left out]"
}
