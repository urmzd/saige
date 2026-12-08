package workspace_test

import (
	"context"
	"io"
	"io/fs"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/urmzd/humagen-sdk/agent/projectcontext"
	"github.com/urmzd/humagen-sdk/sandbox/workspace"
)

// countingWS counts the blobs read through it.
type countingWS struct {
	*workspace.Local
	mu    sync.Mutex
	reads []string
}

func (c *countingWS) Read(ctx context.Context, key string) (io.ReadCloser, error) {
	c.mu.Lock()
	c.reads = append(c.reads, key)
	c.mu.Unlock()
	return c.Local.Read(ctx, key)
}

func snapshot(t *testing.T, files map[string]string) *countingWS {
	t.Helper()
	ws, err := workspace.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Close() })
	ctx := context.Background()
	for k, v := range files {
		if err := ws.Write(ctx, k, strings.NewReader(v)); err != nil {
			t.Fatal(err)
		}
	}
	return &countingWS{Local: ws}
}

func TestFSIsAnFS(t *testing.T) {
	ws := snapshot(t, map[string]string{
		"snap/AGENTS.md":     "Use tabs.\n",
		"snap/src/main.go":   "package main\n",
		"snap/src/AGENTS.md": "Nested.\n",
		"other/AGENTS.md":    "Not in the snapshot.\n",
	})
	fsys, err := workspace.FS(context.Background(), ws, "snap")
	if err != nil {
		t.Fatal(err)
	}
	if err := fstest.TestFS(fsys, "AGENTS.md", "src/main.go", "src/AGENTS.md"); err != nil {
		t.Fatal(err)
	}
	if _, err := fs.Stat(fsys, "other"); err == nil {
		t.Fatal("a key outside the prefix is in the snapshot")
	}
}

// TestFSDiscover reads a snapshot's agent files: only the files Discover
// recognizes are read, and a refused one never is.
func TestFSDiscover(t *testing.T) {
	ws := snapshot(t, map[string]string{
		"snap/AGENTS.md":             "Use tabs.\n",
		"snap/main.go":               "package main\n",
		"snap/.claude/settings.json": `{"hooks":{}}`,
		"snap/.env":                  "TOKEN=secret\n",
	})
	fsys, err := workspace.FS(context.Background(), ws, "snap")
	if err != nil {
		t.Fatal(err)
	}
	m, err := projectcontext.Discover(context.Background(), fsys, projectcontext.Origin{Reader: "sandbox-snapshot"})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Instructions) != 1 || m.Instructions[0].Text != "Use tabs.\n" {
		t.Fatalf("instructions = %+v", m.Instructions)
	}
	if strings.Join(ws.reads, " ") != "snap/AGENTS.md" {
		t.Errorf("reads = %v, want only snap/AGENTS.md", ws.reads)
	}
}

func TestFSBoundsABlob(t *testing.T) {
	ws := snapshot(t, map[string]string{"snap/AGENTS.md": strings.Repeat("x", workspace.MaxFSFileBytes+10)})
	fsys, err := workspace.FS(context.Background(), ws, "snap")
	if err != nil {
		t.Fatal(err)
	}
	info, err := fs.Stat(fsys, "AGENTS.md")
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != workspace.MaxFSFileBytes+10 {
		t.Fatalf("size = %d, want %d", info.Size(), workspace.MaxFSFileBytes+10)
	}
	if _, err := fs.ReadFile(fsys, "AGENTS.md"); err == nil {
		t.Fatal("a blob over the bound was read")
	}
	if len(ws.reads) != 0 {
		t.Fatalf("an oversized blob was opened: %v", ws.reads)
	}
}

func TestFSRefusesABadPrefix(t *testing.T) {
	ws := snapshot(t, nil)
	if _, err := workspace.FS(context.Background(), ws, "../etc"); err == nil {
		t.Fatal("a prefix outside the workspace was taken")
	}
}
