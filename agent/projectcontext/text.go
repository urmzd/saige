package projectcontext

import (
	"path"
	"regexp"
	"strconv"
	"strings"
)

// header is a leniently read frontmatter block: top-level keys with a
// scalar, a flow list or a block list. Agent files are often written for a
// tool that reads YAML loosely, such as unquoted globs (*.ts) that strict
// YAML reads as an alias, so nothing here fails: an unreadable line is
// dropped.
type header struct {
	keys   []string
	values map[string][]string
}

func (h header) has(k string) bool { _, ok := h.values[k]; return ok }

func (h header) first(k string) string {
	if v := h.values[k]; len(v) > 0 {
		return v[0]
	}
	return ""
}

// list returns a key's values, each split at commas outside quotes, braces
// and brackets, so a glob such as src/**/*.{ts,tsx} stays whole.
func (h header) list(k string) []string {
	var out []string
	for _, v := range h.values[k] {
		for _, part := range splitTopLevel(v) {
			if part = unquote(part); part != "" {
				out = append(out, part)
			}
		}
	}
	return out
}

// splitTopLevel splits s at commas that are outside quotes, braces and
// brackets.
func splitTopLevel(s string) []string {
	var (
		out   []string
		quote byte
		level int
		start int
	)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == '\\' && quote == '"' {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '{' || c == '[':
			level++
		case (c == '}' || c == ']') && level > 0:
			level--
		case c == ',' && level == 0:
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

func (h header) truthy(k string) bool { return strings.EqualFold(h.first(k), "true") }

// ignored lists the keys outside honored, in file order.
func (h header) ignored(honored ...string) []string {
	var out []string
	for _, k := range h.keys {
		keep := false
		for _, x := range honored {
			if k == x {
				keep = true
				break
			}
		}
		if !keep {
			out = append(out, k)
		}
	}
	return out
}

// splitHeader splits text into its frontmatter and body. Text without a
// leading --- line, or without a closing one, is all body.
func splitHeader(text string) (header, string) {
	h := header{values: map[string][]string{}}
	if !strings.HasPrefix(text, "---\n") {
		return h, text
	}
	rest := text[len("---\n"):]
	var raw, body string
	switch end := strings.Index(rest, "\n---\n"); {
	case strings.HasPrefix(rest, "---\n"):
		body = rest[len("---\n"):]
	case end >= 0:
		raw, body = rest[:end], rest[end+len("\n---\n"):]
	case strings.HasSuffix(rest, "\n---"):
		raw = strings.TrimSuffix(rest, "\n---")
	default:
		return h, text
	}
	key, block := "", false
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			switch {
			case key == "":
			case strings.HasPrefix(trimmed, "- "):
				h.values[key] = append(h.values[key], unquote(strings.TrimPrefix(trimmed, "- ")))
			case block:
				v := h.values[key]
				if len(v) == 0 {
					h.values[key] = []string{trimmed}
				} else {
					v[len(v)-1] += " " + trimmed
				}
			}
			continue
		}
		k, v, ok := strings.Cut(trimmed, ":")
		if !ok {
			key = ""
			continue
		}
		key, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if _, seen := h.values[key]; !seen {
			h.keys = append(h.keys, key)
		}
		h.values[key] = nil
		block = v == "|" || v == ">" || v == "|-" || v == ">-"
		switch {
		case v == "" || block:
		case strings.HasPrefix(v, "[") && strings.HasSuffix(v, "]"):
			for _, part := range splitTopLevel(v[1 : len(v)-1]) {
				if part = unquote(part); part != "" {
					h.values[key] = append(h.values[key], part)
				}
			}
		default:
			h.values[key] = []string{unquote(v)}
		}
	}
	return h, strings.TrimLeft(body, "\n")
}

func unquote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		switch {
		case s[0] == '"' && s[len(s)-1] == '"':
			if u, err := strconv.Unquote(s); err == nil {
				return strings.TrimSpace(u)
			}
			return strings.TrimSpace(s[1 : len(s)-1])
		case s[0] == '\'' && s[len(s)-1] == '\'':
			return strings.TrimSpace(strings.ReplaceAll(s[1:len(s)-1], "''", "'"))
		}
	}
	return s
}

// isFence reports whether a line opens or closes a fenced code block.
func isFence(line string) bool {
	t := strings.TrimLeft(line, " ")
	return strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~")
}

// stripBlockComments removes HTML comments that start a line outside code
// fences, as Claude Code does before it sends a CLAUDE.md.
func stripBlockComments(text string) string {
	var out []string
	inFence, inComment := false, false
	for _, line := range strings.Split(text, "\n") {
		if inComment {
			if i := strings.Index(line, "-->"); i >= 0 {
				inComment = false
				if rest := line[i+3:]; strings.TrimSpace(rest) != "" {
					out = append(out, rest)
				}
			}
			continue
		}
		if isFence(line) {
			inFence = !inFence
		}
		if !inFence && strings.HasPrefix(strings.TrimSpace(line), "<!--") {
			t := strings.TrimSpace(line)
			if i := strings.Index(t[4:], "-->"); i >= 0 {
				if rest := t[4+i+3:]; strings.TrimSpace(rest) != "" {
					out = append(out, rest)
				}
				continue
			}
			inComment = true
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

var (
	inlineCode  = regexp.MustCompile("`[^`]*`")
	importToken = regexp.MustCompile(`(?:^|[\s(])@([^\s()` + "`" + `]+)`)
)

// importTokens returns the @path tokens in text, in order and once each,
// outside fenced blocks and inline code. Only a token that looks like a
// path (it holds "/" or ".") is returned, so @someone is not an import.
func importTokens(text string) []string {
	var out []string
	seen := map[string]bool{}
	inFence := false
	for _, line := range strings.Split(text, "\n") {
		if isFence(line) {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		line = inlineCode.ReplaceAllString(line, " ")
		for _, m := range importToken.FindAllStringSubmatch(line, -1) {
			tok := strings.TrimRight(m[1], ".,;:!?")
			if !strings.ContainsAny(tok, "/.") || seen[tok] {
				continue
			}
			seen[tok] = true
			out = append(out, tok)
		}
	}
	return out
}

// withoutImports is text with every import token removed, to tell a file
// that only imports others.
func withoutImports(text string, tokens []string) string {
	for _, t := range tokens {
		text = strings.ReplaceAll(text, "@"+t, "")
	}
	return strings.TrimSpace(text)
}

// resolveImport turns a token into a path relative to the root. ok is
// false when the token is absolute, starts at a home directory, or leaves
// the root.
func resolveImport(from, tok string) (string, bool) {
	if strings.HasPrefix(tok, "/") || strings.HasPrefix(tok, "~") || strings.Contains(tok, "\\") {
		return "", false
	}
	p := path.Clean(path.Join(path.Dir(from), tok))
	if p == ".." || strings.HasPrefix(p, "../") || p == "." {
		return "", false
	}
	return p, true
}

// tomlStrings reads the top-level string keys of a Gemini CLI command
// file: basic, literal and multi-line strings. Tables, arrays and other
// values are left out.
func tomlStrings(text string) map[string]string {
	out := map[string]string{}
	lines := strings.Split(text, "\n")
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			break // a table: the top level is over
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k, v = strings.Trim(strings.TrimSpace(k), `"'`), strings.TrimSpace(v)
		for _, q := range []string{`"""`, `'''`} {
			if !strings.HasPrefix(v, q) {
				continue
			}
			rest := strings.TrimPrefix(v, q)
			var b strings.Builder
			for {
				if j := strings.Index(rest, q); j >= 0 {
					b.WriteString(rest[:j])
					break
				}
				b.WriteString(rest)
				i++
				if i >= len(lines) {
					return out // unterminated: drop the key
				}
				b.WriteString("\n")
				rest = lines[i]
			}
			s := strings.TrimPrefix(b.String(), "\n")
			if q == `"""` {
				s = strings.NewReplacer(`\"`, `"`, `\\`, `\`, `\n`, "\n", `\t`, "\t").Replace(s)
			}
			out[k] = s
			v = ""
			break
		}
		switch {
		case v == "":
		case strings.HasPrefix(v, `"`):
			if end := closingQuote(v); end > 0 {
				if u, err := strconv.Unquote(v[:end+1]); err == nil {
					out[k] = u
				}
			}
		case strings.HasPrefix(v, `'`):
			if end := strings.Index(v[1:], `'`); end >= 0 {
				out[k] = v[1 : end+1]
			}
		}
	}
	return out
}

// closingQuote is the index of the quote that ends a basic string at s[0].
func closingQuote(s string) int {
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			return i
		}
	}
	return -1
}
