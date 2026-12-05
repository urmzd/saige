package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
	"unicode/utf8"
)

// DefaultMaxResponseBytes caps one encoded JSON response or server-sent
// event before the MCP SDK decodes JSON and base64 content. It is large
// enough for the default binary result budget after base64 expansion.
const DefaultMaxResponseBytes int64 = 16 << 20

// DefaultMaxResponsePages caps one paginated remote listing.
const DefaultMaxResponsePages = 100

// DefaultMaxResponseItems caps decoded items retained from one remote request
// or paginated listing.
const DefaultMaxResponseItems = 1000

// DefaultMaxCatalogBytes caps the aggregate names, descriptions and schemas
// retained from a remote tool, resource or prompt catalog.
const DefaultMaxCatalogBytes int64 = 4 << 20

// DefaultMaxResultBytes caps the text in one tool result when the spec sets
// no limit. One oversized response is stored in the transcript and resent on
// every later model turn, so the cap protects the context window.
const DefaultMaxResultBytes = 256 << 10

// DefaultMaxBinaryBytes caps image, audio and blob bytes in one tool result.
const DefaultMaxBinaryBytes = 5 << 20

func (s ServerSpec) maxResponseBytes() int64 {
	if s.MaxResponseBytes > 0 {
		return s.MaxResponseBytes
	}
	return DefaultMaxResponseBytes
}

func (s ServerSpec) maxResponsePages() int {
	if s.MaxResponsePages > 0 {
		return s.MaxResponsePages
	}
	return DefaultMaxResponsePages
}

func (s ServerSpec) maxResponseItems() int {
	if s.MaxResponseItems > 0 {
		return s.MaxResponseItems
	}
	return DefaultMaxResponseItems
}

func (s ServerSpec) maxCatalogBytes() int64 {
	if s.MaxCatalogBytes > 0 {
		return s.MaxCatalogBytes
	}
	return DefaultMaxCatalogBytes
}

// byteBudget rejects an aggregate before another decoded copy is retained.
type byteBudget struct {
	name  string
	limit int64
	used  int64
}

func newByteBudget(name string, limit int64) *byteBudget {
	return &byteBudget{name: name, limit: limit}
}

func (b *byteBudget) take(sizes ...int) error {
	var n int64
	for _, size := range sizes {
		n += int64(size)
	}
	if n > b.limit-b.used {
		return fmt.Errorf("mcp: %s exceeds the %d-byte limit", b.name, b.limit)
	}
	b.used += n
	return nil
}

var errResponseTooLarge = errors.New("mcp: remote response exceeds its encoded byte limit")

// messageLimitTransport limits bodies below credentials and retries, so every
// HTTP attempt is bounded before the SDK sees bytes to decode. JSON responses
// are one message; event streams are limited independently at each blank-line
// frame boundary so a long-lived stream is not mistaken for one message.
type messageLimitTransport struct {
	base http.RoundTripper
	max  int64
}

func (t *messageLimitTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil || resp.Body == nil {
		return resp, err
	}
	mediaType, _, mediaErr := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if mediaErr == nil && strings.EqualFold(mediaType, "text/event-stream") {
		resp.Body = &limitedReadCloser{
			Reader: &eventLimitReader{reader: resp.Body, max: t.max},
			Closer: resp.Body,
		}
		return resp, nil
	}
	if resp.ContentLength > t.max {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("%w: content length %d, limit %d", errResponseTooLarge, resp.ContentLength, t.max)
	}
	resp.Body = &limitedReadCloser{
		Reader: &messageLimitReader{reader: resp.Body, left: t.max, max: t.max},
		Closer: resp.Body,
	}
	return resp, nil
}

type limitedReadCloser struct {
	io.Reader
	io.Closer
}

// messageLimitReader permits exactly max bytes and probes once for overflow,
// so a response at the limit still reaches EOF normally.
type messageLimitReader struct {
	reader io.Reader
	left   int64
	max    int64
	err    error
}

func (r *messageLimitReader) Read(p []byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	if r.left < int64(len(p)) {
		p = p[:int(r.left)+1]
	}
	n, err := r.reader.Read(p)
	if int64(n) <= r.left {
		r.left -= int64(n)
		return n, err
	}
	allowed := int(r.left)
	r.left = 0
	r.err = fmt.Errorf("%w: limit %d", errResponseTooLarge, r.max)
	return allowed, r.err
}

// eventLimitReader counts encoded SSE bytes without buffering an event. It
// accepts CRLF, LF and CR line endings, as required by the event-stream format.
type eventLimitReader struct {
	reader    io.Reader
	max       int64
	used      int64
	lineBytes int64
	afterCR   bool
	err       error
}

func (r *eventLimitReader) Read(p []byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	n, err := r.reader.Read(p)
	for i := 0; i < n; i++ {
		if r.track(p[i]) {
			r.err = fmt.Errorf("%w: event limit %d", errResponseTooLarge, r.max)
			return i, r.err
		}
	}
	return n, err
}

// track reports overflow at the byte that crosses the limit. A CRLF pair is
// one line ending; a second empty line ends the event and resets its budget.
func (r *eventLimitReader) track(b byte) bool {
	r.used++
	over := r.used > r.max
	if r.afterCR {
		r.afterCR = false
		if b == '\n' {
			return over
		}
	}
	switch b {
	case '\r':
		blank := r.lineBytes == 0
		r.lineBytes = 0
		r.afterCR = true
		if blank {
			r.used = 0
		}
	case '\n':
		blank := r.lineBytes == 0
		r.lineBytes = 0
		if blank {
			r.used = 0
		}
	default:
		r.lineBytes++
	}
	return over
}

// responsePageBudget travels on the listing context. The HTTP boundary sees
// each page request before retries, so it can reject cursor cycles and cap even
// a malicious sequence of empty pages hidden by the SDK iterator.
type responsePageBudget struct {
	mu      sync.Mutex
	server  string
	method  string
	max     int
	used    int
	cursors map[string]struct{}
}

type responsePageBudgetKey struct{}

func withResponsePageBudget(ctx context.Context, server, method string, max int) context.Context {
	budget := &responsePageBudget{server: server, method: method, max: max, cursors: map[string]struct{}{}}
	return context.WithValue(ctx, responsePageBudgetKey{}, budget)
}

type pageLimitTransport struct{ base http.RoundTripper }

func (t *pageLimitTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if budget, _ := req.Context().Value(responsePageBudgetKey{}).(*responsePageBudget); budget != nil {
		if err := budget.take(req); err != nil {
			return nil, err
		}
	}
	return t.base.RoundTrip(req)
}

func (b *responsePageBudget) take(req *http.Request) error {
	method, cursor, inspected := inspectPageRequest(req)
	if inspected && method != b.method {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.used >= b.max {
		return fmt.Errorf("mcp: list %s on %q exceeds the %d-page limit", b.method, b.server, b.max)
	}
	if inspected {
		if _, exists := b.cursors[cursor]; exists {
			return fmt.Errorf("mcp: list %s on %q repeated cursor %q", b.method, b.server, cursor)
		}
		b.cursors[cursor] = struct{}{}
	}
	b.used++
	return nil
}

// inspectPageRequest reads only a replayable copy of the outgoing request.
// When a custom transport did not provide GetBody, the page count still
// applies, but cursor-cycle detection conservatively stays unavailable.
func inspectPageRequest(req *http.Request) (method, cursor string, ok bool) {
	if req.Method != http.MethodPost || req.GetBody == nil {
		return "", "", false
	}
	body, err := req.GetBody()
	if err != nil {
		return "", "", false
	}
	defer func() { _ = body.Close() }()
	var message struct {
		Method string `json:"method"`
		Params struct {
			Cursor string `json:"cursor"`
		} `json:"params"`
	}
	if json.NewDecoder(io.LimitReader(body, 64<<10)).Decode(&message) != nil || message.Method == "" {
		return "", "", false
	}
	return message.Method, message.Params.Cursor, true
}

// resultLimits tracks the remaining text and binary budget of one result.
// A negative budget means unlimited.
type resultLimits struct {
	textLeft   int
	binaryLeft int
}

func newResultLimits(spec ServerSpec) *resultLimits {
	return &resultLimits{
		textLeft:   pickResultLimit(spec.MaxResultBytes, DefaultMaxResultBytes),
		binaryLeft: pickResultLimit(spec.MaxBinaryBytes, DefaultMaxBinaryBytes),
	}
}

func pickResultLimit(value, defaultValue int) int {
	switch {
	case value == 0:
		return defaultValue
	case value < 0:
		return -1
	default:
		return value
	}
}

// text returns s cut to the remaining text budget, on a rune boundary, with a
// marker naming how much was dropped.
func (l *resultLimits) text(s string) string {
	if l.textLeft < 0 {
		return s
	}
	if len(s) <= l.textLeft {
		l.textLeft -= len(s)
		return s
	}
	cut := l.textLeft
	for cut > 0 && cut < len(s) && !utf8.RuneStart(s[cut]) {
		cut--
	}
	l.textLeft = 0
	return fmt.Sprintf("%s\n[truncated %d bytes]", s[:cut], len(s)-cut)
}

// take reserves n bytes of text budget whole, or reports that they do not fit.
func (l *resultLimits) take(n int) bool {
	if l.textLeft < 0 {
		return true
	}
	if n > l.textLeft {
		return false
	}
	l.textLeft -= n
	return true
}

// binary reserves n bytes of binary budget whole, or reports that they do not
// fit. Binary content is never cut: half an image is not an image.
func (l *resultLimits) binary(n int) bool {
	if l.binaryLeft < 0 {
		return true
	}
	if n > l.binaryLeft {
		return false
	}
	l.binaryLeft -= n
	return true
}
