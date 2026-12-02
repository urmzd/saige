package workload_test

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/urmzd/saige/agent/provider/workload"
	"github.com/urmzd/saige/agent/provider/workload/workloadtest"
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
