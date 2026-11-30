package types

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The answer to a call to an unknown tool names at most this many of the
// tools the registry holds, in at most this many bytes, and echoes at most
// this many bytes of the name the model sent.
const (
	notFoundNames     = 10
	notFoundListBytes = 512
	notFoundEchoBytes = 128
)

// NotFound returns the error for a call to name, a tool r does not hold. It
// wraps ErrToolNotFound and starts "tool not found: <name>", as before, then
// names the tools r does hold, closest to name first, so a model that guessed
// a name calls one it has instead of guessing again. Only r's tools are
// named: pass the registry the turn was offered, never a wider one. The list
// is capped at 10 names and 512 bytes.
func (r *ToolRegistry) NotFound(name string) error {
	var names []string
	if r != nil {
		r.mu.RLock()
		names = make([]string, 0, len(r.tools))
		for n := range r.tools {
			names = append(names, n)
		}
		r.mu.RUnlock()
	}
	return fmt.Errorf("%w: %s%s", ErrToolNotFound, clip(name, notFoundEchoBytes), toolHint(name, names))
}

// toolHint is the sentence after the unknown name: the closest of names to
// it, or that there are none.
func toolHint(name string, names []string) string {
	if len(names) == 0 {
		return ". This turn has no tools."
	}
	want := nameTokens(name)
	wantKey := squash(name)
	type ranked struct {
		name     string
		shared   int
		distance int
	}
	all := make([]ranked, len(names))
	for i, n := range names {
		all[i] = ranked{name: n, shared: sharedTokens(want, nameTokens(n)), distance: editDistance(wantKey, squash(n))}
	}
	sort.Slice(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if a.shared != b.shared {
			return a.shared > b.shared
		}
		if a.distance != b.distance {
			return a.distance < b.distance
		}
		return a.name < b.name
	})
	var list strings.Builder
	shown := 0
	for _, t := range all {
		if shown == notFoundNames {
			break
		}
		entry := clip(t.name, notFoundEchoBytes)
		if shown > 0 {
			entry = ", " + entry
		}
		if shown > 0 && list.Len()+len(entry) > notFoundListBytes {
			break
		}
		list.WriteString(entry)
		shown++
	}
	return fmt.Sprintf(". Call one of your tools by its exact name. Closest: %s (%d of %d)", list.String(), shown, len(names))
}

// nameTokens splits a tool name into lower-case words at every character
// that is not a letter or a digit: "mcp__gmail__list_threads" and
// "gmail.list_threads" both hold "gmail", "list" and "threads".
func nameTokens(name string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(clip(name, notFoundEchoBytes)), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		out[w] = true
	}
	return out
}

func sharedTokens(a, b map[string]bool) int {
	n := 0
	for w := range a {
		if b[w] {
			n++
		}
	}
	return n
}

// squash is a name in lower case with every separator removed, at most 64
// runes, which bounds the cost of editDistance.
func squash(name string) []rune {
	out := make([]rune, 0, 64)
	for _, r := range strings.ToLower(name) {
		if len(out) == 64 {
			break
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			out = append(out, r)
		}
	}
	return out
}

// editDistance is the Levenshtein distance between a and b.
func editDistance(a, b []rune) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

// clip cuts s to at most n bytes on a rune boundary, marking a cut with "...".
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s + "..."
}
