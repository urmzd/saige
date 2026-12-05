package mcp

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type limitRoundTripper func(*http.Request) (*http.Response, error)

func (f limitRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestMessageLimitBoundsBeforeDecode(t *testing.T) {
	tests := []struct {
		name          string
		body          string
		contentLength int64
		contentType   string
		max           int64
		want          string
		wantError     bool
	}{
		{name: "exact limit remains valid", body: "1234", contentLength: -1, contentType: "application/json", max: 4, want: "1234"},
		{name: "chunked overflow is rejected", body: "12345", contentLength: -1, contentType: "application/json", max: 4, wantError: true},
		{name: "declared overflow is rejected", body: "12345", contentLength: 5, contentType: "application/json", max: 4, wantError: true},
		{name: "invalid event type is one message", body: "a\n\nb", contentLength: -1, contentType: "text/event-streamx", max: 3, wantError: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			transport := &messageLimitTransport{
				max: test.max,
				base: limitRoundTripper(func(*http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode:    http.StatusOK,
						Header:        http.Header{"Content-Type": {test.contentType}},
						Body:          io.NopCloser(strings.NewReader(test.body)),
						ContentLength: test.contentLength,
					}, nil
				}),
			}
			request, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://example.com/mcp", nil)
			if err != nil {
				t.Fatal(err)
			}
			response, err := transport.RoundTrip(request)
			if err == nil {
				defer response.Body.Close()
				var raw []byte
				raw, err = io.ReadAll(response.Body)
				if string(raw) != test.want && !test.wantError {
					t.Fatalf("body = %q, want %q", raw, test.want)
				}
			}
			if test.wantError != errors.Is(err, errResponseTooLarge) {
				t.Fatalf("error = %v, want response-too-large=%v", err, test.wantError)
			}
		})
	}
}

func TestMessageLimitTreatsSSEEventsSeparately(t *testing.T) {
	for _, test := range []struct {
		name      string
		body      string
		max       int64
		wantError bool
	}{
		{name: "multiple bounded events", body: "data: a\n\ndata: b\n\n", max: 9},
		{name: "oversized event", body: "data: abcdef\n\n", max: 9, wantError: true},
		{name: "CRLF framing", body: "data: a\r\n\r\ndata: b\r\n\r\n", max: 11},
	} {
		t.Run(test.name, func(t *testing.T) {
			transport := &messageLimitTransport{
				max: test.max,
				base: limitRoundTripper(func(*http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"text/event-stream; charset=utf-8"}},
						Body:       io.NopCloser(strings.NewReader(test.body)),
					}, nil
				}),
			}
			request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://example.com/mcp", nil)
			if err != nil {
				t.Fatal(err)
			}
			response, err := transport.RoundTrip(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			_, err = io.ReadAll(response.Body)
			if test.wantError != errors.Is(err, errResponseTooLarge) {
				t.Fatalf("error = %v, want response-too-large=%v", err, test.wantError)
			}
		})
	}
}

func TestPageLimitRejectsCyclesAndOverflow(t *testing.T) {
	base := limitRoundTripper(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: http.NoBody}, nil
	})
	request := func(ctx context.Context, cursor string) *http.Request {
		body := []byte(`{"jsonrpc":"2.0","method":"tools/list","params":{"cursor":"` + cursor + `"}}`)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://example.com/mcp", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		return req
	}

	t.Run("repeated cursor", func(t *testing.T) {
		ctx := withResponsePageBudget(context.Background(), "remote", "tools/list", 3)
		transport := &pageLimitTransport{base: base}
		if _, err := transport.RoundTrip(request(ctx, "same")); err != nil {
			t.Fatal(err)
		}
		if _, err := transport.RoundTrip(request(ctx, "same")); err == nil || !strings.Contains(err.Error(), "repeated cursor") {
			t.Fatalf("error = %v, want repeated cursor", err)
		}
	})

	t.Run("page count", func(t *testing.T) {
		ctx := withResponsePageBudget(context.Background(), "remote", "tools/list", 2)
		transport := &pageLimitTransport{base: base}
		for _, cursor := range []string{"one", "two"} {
			if _, err := transport.RoundTrip(request(ctx, cursor)); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := transport.RoundTrip(request(ctx, "three")); err == nil || !strings.Contains(err.Error(), "page limit") {
			t.Fatalf("error = %v, want page limit", err)
		}
	})
}

func TestByteBudgetPreservesInLimitContent(t *testing.T) {
	budget := newByteBudget("catalog", 5)
	if err := budget.take(2, 3); err != nil {
		t.Fatalf("in-limit content: %v", err)
	}
	if err := budget.take(1); err == nil {
		t.Fatal("over-limit content was accepted")
	}
}
