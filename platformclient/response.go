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

// htmlText is the title of an HTML document, or its text with elements removed.
func htmlText(doc string) string {
	lower := strings.ToLower(doc)
	if start := strings.Index(lower, "<title"); start >= 0 {
		if open := strings.IndexByte(lower[start:], '>'); open >= 0 {
			rest := start + open + 1
			if end := strings.Index(lower[rest:], "</title"); end >= 0 {
				if title := strings.TrimSpace(html.UnescapeString(doc[rest : rest+end])); title != "" {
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
		// Skip the element, and the whole of a script or style element.
		skipTo := ">"
		for _, tag := range []string{"script", "style"} {
			if strings.HasPrefix(lower[i+1:], tag) {
				skipTo = "</" + tag
			}
		}
		end := strings.Index(lower[i+1:], skipTo)
		if end < 0 {
			break
		}
		i += 1 + end + len(skipTo)
		if skipTo != ">" {
			if gt := strings.IndexByte(lower[i:], '>'); gt >= 0 {
				i += gt + 1
			} else {
				break
			}
		}
	}
	return html.UnescapeString(text.String())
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
