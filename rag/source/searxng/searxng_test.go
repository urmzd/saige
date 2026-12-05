package searxng

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSearchPreservesResults(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"results":[`+
			`{"title":"First","url":"https://example.com/1","content":"one"},`+
			`{"title":"Duplicate","url":"https://example.com/1","content":"ignored"},`+
			`{"title":"Missing URL","content":"ignored"},`+
			`{"title":"Second","url":"https://example.com/2","content":"two"}]}`)
	}))
	defer server.Close()

	results, err := New(server.URL).Search(context.Background(), "bounded search")
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 {
		t.Fatalf("got %d results, want 2", len(results))
	}
	if results[0] != (Result{Title: "First", URL: "https://example.com/1", Snippet: "one"}) {
		t.Fatalf("first result = %+v", results[0])
	}
	if results[1].URL != "https://example.com/2" {
		t.Fatalf("second result = %+v", results[1])
	}
}

func TestSearchRejectsDeclaredOversizedResponse(t *testing.T) {
	body := &trackingReadCloser{Reader: strings.NewReader(`{"results":[]}`)}
	client := New("https://search.example")
	client.http.Transport = roundTripFunc(func(request *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode:    http.StatusOK,
			Body:          body,
			ContentLength: maxResponseBytes + 1,
			Request:       request,
		}, nil
	})

	_, err := client.Search(context.Background(), "oversized")
	if err == nil || !strings.Contains(err.Error(), "Content-Length") {
		t.Fatalf("error = %v, want Content-Length rejection", err)
	}
	if body.reads != 0 {
		t.Fatalf("body was read %d times before declared length rejection", body.reads)
	}
}

func TestSearchRejectsCompressedExpansion(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		writer := gzip.NewWriter(w)
		_, _ = fmt.Fprintf(writer, `{"results":[{"url":"https://example.com","content":%q}]}`, strings.Repeat("x", int(maxResponseBytes)))
		_ = writer.Close()
	}))
	defer server.Close()

	_, err := New(server.URL).Search(context.Background(), "compressed")
	if err == nil || !strings.Contains(err.Error(), "response exceeds") {
		t.Fatalf("error = %v, want decompressed response limit rejection", err)
	}
}

func TestDecodeResponseEnforcesResultBudgets(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{
			name: "response bytes",
			body: fmt.Sprintf(`{"ignored":%q}`, strings.Repeat("x", int(maxResponseBytes))),
			want: "response exceeds",
		},
		{
			name: "result count",
			body: `{"results":[` + strings.Repeat(`{"url":"x"},`, maxDecodedResults) + `{"url":"x"}]}`,
			want: "results exceed",
		},
		{
			name: "field bytes",
			body: fmt.Sprintf(`{"results":[{"url":%q}]}`, strings.Repeat("x", maxURLBytes+1)),
			want: "field \"url\" exceeds",
		},
		{
			name: "aggregate bytes",
			body: `{"results":[` + strings.Repeat(fmt.Sprintf(`{"content":%q},`, strings.Repeat("x", maxContentBytes)), maxAggregateResultBytes/maxContentBytes) + fmt.Sprintf(`{"content":%q}]}`, "x"),
			want: "aggregate bytes",
		},
		{
			name: "nesting depth",
			body: `{"ignored":` + strings.Repeat("[", maxJSONDepth+1) + "0" + strings.Repeat("]", maxJSONDepth+1) + "}",
			want: "JSON nesting exceeds",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := decodeResponse(strings.NewReader(test.body))
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want substring %q", err, test.want)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

type trackingReadCloser struct {
	io.Reader
	reads int
}

func (r *trackingReadCloser) Read(p []byte) (int, error) {
	r.reads++
	return r.Reader.Read(p)
}

func (*trackingReadCloser) Close() error { return nil }

func TestSearchLogsCountWithoutQuery(t *testing.T) {
	const query = "private customer token canary"

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("q"); got != query {
			t.Errorf("query = %q, want %q", got, query)
		}
		_, _ = fmt.Fprint(w, `{"results":[{"title":"Example","url":"https://example.com","content":"Result"}]}`)
	}))
	t.Cleanup(server.Close)

	var output bytes.Buffer
	previousOutput := log.Writer()
	previousFlags := log.Flags()
	previousPrefix := log.Prefix()
	log.SetOutput(&output)
	log.SetFlags(0)
	log.SetPrefix("")
	t.Cleanup(func() {
		log.SetOutput(previousOutput)
		log.SetFlags(previousFlags)
		log.SetPrefix(previousPrefix)
	})

	results, err := New(server.URL).Search(context.Background(), query)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Title != "Example" {
		t.Fatalf("results = %+v", results)
	}
	if got := output.String(); strings.Contains(got, query) {
		t.Fatalf("search log contains query: %q", got)
	} else if !strings.Contains(got, "searxng returned 1 results") {
		t.Fatalf("search log omits result count: %q", got)
	}
}
