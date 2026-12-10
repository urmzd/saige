package platformclient

import (
	"encoding/json"
	"fmt"
	"html"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

// snippetLimit bounds the part of an error body an error quotes, in bytes.
const snippetLimit = 200

// signInError reports a response that sends the caller to sign in: a redirect,
// which the API never answers with otherwise, or 401. Of a redirect it names
// only the host, never the path or query, which can carry state or tokens.
func signInError(resp *http.Response) error {
	switch {
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		if host := redirectHost(resp.Header.Get("Location")); host != "" {
			return fmt.Errorf("%w (redirected to %s)", ErrSignInRequired, host)
		}
		return ErrSignInRequired
	case resp.StatusCode == http.StatusUnauthorized:
		return ErrSignInRequired
	}
	return nil
}

// hostRunes are the characters of a host name or address as a URL holds it.
const hostRunes = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789.-:"

// redirectHost is the host of a redirect's location, when it is a plain host name or address.
func redirectHost(location string) string {
	u, err := url.Parse(location)
	if err != nil {
		return ""
	}
	host := u.Hostname()
	if len(host) > 253 || strings.IndexFunc(host, func(r rune) bool {
		return !strings.ContainsRune(hostRunes, r)
	}) >= 0 {
		return ""
	}
	return host
}

// apiError describes an API response that is not a success: ErrSignInRequired
// for a redirect or 401, else the status with the server's JSON error or a
// line of its text or HTML body.
func apiError(resp *http.Response) error {
	if err := signInError(resp); err != nil {
		return err
	}
	return fmt.Errorf("server returned %s", withSnippet(resp))
}

// withSnippet is the response status, followed by what its body says: the
// error of a JSON body, or a single bounded line of a text or HTML body.
func withSnippet(resp *http.Response) string {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var report struct {
		Error string `json:"error"`
	}
	text := ""
	if json.Unmarshal(body, &report) == nil && report.Error != "" {
		text = oneLine(report.Error)
	} else {
		text = bodySnippet(resp.Header.Get("Content-Type"), body)
	}
	if text == "" {
		return resp.Status
	}
	return resp.Status + ": " + text
}

// bodySnippet is a single bounded line of a text/plain or HTML body: for
// HTML, its title, or else its text without markup. Other bodies give "".
func bodySnippet(contentType string, body []byte) string {
	mediaType, _, _ := mime.ParseMediaType(contentType)
	switch mediaType {
	case "text/plain":
		return oneLine(string(body))
	case "text/html", "application/xhtml+xml":
		return oneLine(htmlText(string(body)))
	}
	return ""
}

// htmlText is the title of an HTML document, or its text with comments and
// elements removed. Every index it takes is into the one string it slices: a
// case-insensitive search that lowered the document first would find indices
// in a string of another length, as lowering changes the size of invalid
// UTF-8 and of characters such as the Kelvin sign.
func htmlText(doc string) string {
	doc = strings.ToValidUTF8(doc, "\uFFFD")
	if start := indexTag(doc, 0, "<title"); start >= 0 {
		if open := strings.IndexByte(doc[start:], '>'); open >= 0 {
			rest := start + open + 1
			if end := indexTag(doc, rest, "</title"); end >= 0 {
				if title := strings.TrimSpace(html.UnescapeString(doc[rest:end])); title != "" {
					return title
				}
			}
		}
	}
	var text strings.Builder
	for i := 0; i < len(doc); {
		if doc[i] != '<' {
			next := strings.IndexByte(doc[i:], '<')
			if next < 0 {
				next = len(doc) - i
			}
			text.WriteString(doc[i : i+next])
			text.WriteByte(' ')
			i += next
			continue
		}
		if strings.HasPrefix(doc[i:], "<!--") {
			end := strings.Index(doc[i+len("<!--"):], "-->")
			if end < 0 {
				break
			}
			i += len("<!--") + end + len("-->")
			continue
		}
		// Skip the element, and the whole of a script or style element.
		from := i
		for _, tag := range []string{"script", "style"} {
			if tagAt(doc, i, "<"+tag) {
				if from = indexTag(doc, i+1+len(tag), "</"+tag); from < 0 {
					return html.UnescapeString(text.String())
				}
			}
		}
		gt := strings.IndexByte(doc[from:], '>')
		if gt < 0 {
			break
		}
		i = from + gt + 1
	}
	return html.UnescapeString(text.String())
}

// indexTag is the index in s, at or after from, of the start of tag, an
// opening or closing tag name such as "<title" or "</title" in lower case, in
// any ASCII case and followed by the end of the name. It is -1 when there is none.
func indexTag(s string, from int, tag string) int {
	for i := from; i < len(s); i++ {
		next := strings.IndexByte(s[i:], '<')
		if next < 0 {
			return -1
		}
		i += next
		if tagAt(s, i, tag) {
			return i
		}
	}
	return -1
}

// tagAt reports whether s holds tag, as indexTag matches it, at index i.
func tagAt(s string, i int, tag string) bool {
	if len(s)-i < len(tag) {
		return false
	}
	for j := 0; j < len(tag); j++ {
		c := s[i+j]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != tag[j] {
			return false
		}
	}
	if end := i + len(tag); end < len(s) {
		switch s[end] {
		case '>', '/', ' ', '\t', '\n', '\r', '\f':
		default:
			return false
		}
	}
	return true
}

// oneLine collapses whitespace and control characters to single spaces and
// cuts the result to snippetLimit bytes on a character boundary.
func oneLine(s string) string {
	s = strings.Join(strings.FieldsFunc(strings.ToValidUTF8(s, ""), func(r rune) bool {
		return unicode.IsSpace(r) || !unicode.IsPrint(r)
	}), " ")
	if len(s) <= snippetLimit {
		return s
	}
	cut := snippetLimit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}
