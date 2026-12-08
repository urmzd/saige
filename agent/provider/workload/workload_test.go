package workload_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/urmzd/humagen-sdk/agent/provider/workload"
	"github.com/urmzd/humagen-sdk/agent/provider/workload/workloadtest"
)

func TestGCPSourceAsksForTheAudienceWithEmail(t *testing.T) {
	md := workloadtest.NewMetadata(t)
	src, err := workload.NewGCP(workload.GCPConfig{Audience: "https://api.anthropic.com", MetadataURL: md.URL})
	if err != nil {
		t.Fatal(err)
	}
	tok, err := src.Token(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := md.Tokens(); len(got) != 1 || got[0] != tok {
		t.Fatalf("token = %q, issued %v", tok, got)
	}
	if got := md.Audiences(); got[0] != "https://api.anthropic.com" {
		t.Fatalf("audience = %v", got)
	}
	if src.Kind() != workload.IDToken {
		t.Fatalf("kind = %q", src.Kind())
	}
}

func TestGCPSourceCachesUntilNearExpiry(t *testing.T) {
	md := workloadtest.NewMetadata(t)
	md.Lifetime = time.Hour
	src, err := workload.NewGCP(workload.GCPConfig{Audience: "aud", MetadataURL: md.URL, RefreshBefore: 5 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	workload.SetClock(src, func() time.Time { return now })
	ctx := context.Background()
	first, _ := src.Token(ctx)
	now = now.Add(50 * time.Minute)
	if again, _ := src.Token(ctx); again != first || md.Requests() != 1 {
		t.Fatalf("a token with 10 minutes left was fetched again: %d requests", md.Requests())
	}
	now = now.Add(6 * time.Minute) // 4 minutes left: inside the refresh window
	next, err := src.Token(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if next == first || md.Requests() != 2 {
		t.Fatalf("a token with 4 minutes left was not replaced: %d requests", md.Requests())
	}
}

func TestGCPSourceConcurrentCallsFetchOnce(t *testing.T) {
	md := workloadtest.NewMetadata(t)
	src, _ := workload.NewGCP(workload.GCPConfig{Audience: "aud", MetadataURL: md.URL})
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			if _, err := src.Token(context.Background()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := md.Requests(); n != 1 {
		t.Fatalf("requests = %d, want 1", n)
	}
}

func TestGCPSourceFailuresAreErrors(t *testing.T) {
	md := workloadtest.NewMetadata(t)
	md.Fail = http.StatusForbidden
	src, _ := workload.NewGCP(workload.GCPConfig{Audience: "aud", MetadataURL: md.URL})
	_, err := src.Token(context.Background())
	if err == nil || !strings.Contains(err.Error(), "gcp metadata server answered 403") {
		t.Fatalf("err = %v", err)
	}

	src, _ = workload.NewGCP(workload.GCPConfig{Audience: "aud", MetadataURL: "http://127.0.0.1:1"})
	if _, err := src.Token(context.Background()); err == nil || !strings.Contains(err.Error(), "unreachable") {
		t.Fatalf("err = %v", err)
	}
}

// A caller waiting for a fetch another started gives up when its own
// context ends, and the fetch still serves the callers that wait for it.
func TestGCPSourceWaiterHonorsItsContext(t *testing.T) {
	md := workloadtest.NewMetadata(t)
	hold := make(chan struct{})
	md.SetHold(hold)
	src, _ := workload.NewGCP(workload.GCPConfig{Audience: "aud", MetadataURL: md.URL})

	patient := make(chan error, 1)
	go func() {
		_, err := src.Token(context.Background())
		patient <- err
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := src.Token(ctx)
	if waited := time.Since(start); err == nil || !errors.Is(err, context.DeadlineExceeded) || waited > time.Second {
		t.Fatalf("a caller with a 100ms deadline returned after %v with %v", waited, err)
	}
	close(hold)
	if err := <-patient; err != nil {
		t.Fatalf("the patient caller: %v", err)
	}
	if n := md.Requests(); n != 1 {
		t.Fatalf("requests = %d, want 1 shared fetch", n)
	}
}

// A metadata server that does not answer fails the fetch at FetchTimeout.
func TestGCPSourceFetchTimesOut(t *testing.T) {
	md := workloadtest.NewMetadata(t)
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold) })
	md.SetHold(hold)
	src, _ := workload.NewGCP(workload.GCPConfig{Audience: "aud", MetadataURL: md.URL})
	workload.SetFetchTimeout(src, 100*time.Millisecond)
	start := time.Now()
	_, err := src.Token(context.Background())
	if waited := time.Since(start); err == nil || !strings.Contains(err.Error(), "unreachable") || waited > 2*time.Second {
		t.Fatalf("returned after %v with %v", waited, err)
	}
	if workload.FetchTimeout != 5*time.Second {
		t.Fatalf("FetchTimeout = %v", workload.FetchTimeout)
	}
}

// A GCP source prints and logs its audience, never its cached token.
func TestGCPSourceNeverPrintsItsToken(t *testing.T) {
	md := workloadtest.NewMetadata(t)
	src, _ := workload.NewGCP(workload.GCPConfig{Audience: "aud", MetadataURL: md.URL})
	tok, err := src.Token(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	slog.New(slog.NewJSONHandler(&logged, nil)).Info("source", "gcp", src)
	for _, out := range []string{fmt.Sprintf("%v", src), fmt.Sprintf("%+v", src), fmt.Sprintf("%#v", src), fmt.Sprint(src), logged.String()} {
		if strings.Contains(out, tok) || !strings.Contains(out, "aud") {
			t.Fatalf("printed %q", out)
		}
	}
}

func TestNewGCPNeedsAnAudience(t *testing.T) {
	if _, err := workload.NewGCP(workload.GCPConfig{}); !errors.Is(err, workload.ErrInvalid) {
		t.Fatalf("err = %v", err)
	}
}

func TestFileSourceReadsEveryCall(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	src := workload.File(path)
	if _, err := src.Token(context.Background()); err == nil {
		t.Fatal("a missing file gave a token")
	}
	if err := os.WriteFile(path, []byte("  one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if tok, err := src.Token(context.Background()); err != nil || tok != "one" {
		t.Fatalf("token = %q, %v", tok, err)
	}
	if err := os.WriteFile(path, []byte("two"), 0o600); err != nil {
		t.Fatal(err)
	}
	if tok, _ := src.Token(context.Background()); tok != "two" {
		t.Fatalf("a rotated file was not read again: %q", tok)
	}
	if err := os.WriteFile(path, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := src.Token(context.Background()); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("err = %v", err)
	}
	if src.Kind() != workload.JWT {
		t.Fatalf("kind = %q", src.Kind())
	}
}

func TestSharedBuildsOnce(t *testing.T) {
	id := &workload.Identity{}
	n := 0
	for range 3 {
		id.Shared("k", func() any { n++; return n })
	}
	if n != 1 {
		t.Fatalf("built %d times", n)
	}
}
