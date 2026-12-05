package searxng

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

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
