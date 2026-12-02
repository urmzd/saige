package github_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/urmzd/saige/agent/projectcontext"
	"github.com/urmzd/saige/flow/connectors/github"
)

const treeSHA = "0123456789abcdef0123456789abcdef01234567"

func seededTree(t *testing.T, tree github.FakeTree) (*github.Fake, fs.FS) {
	t.Helper()
	f := github.NewFake()
	ref := github.Ref{Owner: "acme", Repo: "web"}
	if err := f.SeedTree(ref, treeSHA, tree); err != nil {
		t.Fatal(err)
	}
	fsys, err := github.TreeFS(context.Background(), f, ref, treeSHA)
	if err != nil {
		t.Fatal(err)
	}
	return f, fsys
}

func TestTreeFSIsAnFS(t *testing.T) {
	_, fsys := seededTree(t, github.FakeTree{Files: map[string]string{
		"AGENTS.md":                 "Use tabs.\n",
		"docs/guide.md":             "A guide.\n",
		"src/app/main.go":           "package main\n",
		"src/app/AGENTS.md":         "Nested.\n",
		".claude/skills/a/SKILL.md": "---\nname: a\ndescription: A\n---\nBody\n",
	}})
	if err := fstest.TestFS(fsys, "AGENTS.md", "docs/guide.md", "src/app/main.go", ".claude/skills/a/SKILL.md"); err != nil {
		t.Fatal(err)
	}
}

// TestTreeFSDiscover reads a repository's agent files through the tree
// reader: the tree once, and a blob only for a file Discover reads. A
// refused file is never read, and a link is reported as a link.
func TestTreeFSDiscover(t *testing.T) {
	f, fsys := seededTree(t, github.FakeTree{
		Files: map[string]string{
			"AGENTS.md":                    "Use tabs.\n",
			"README.md":                    "Not an agent file.\n",
			"main.go":                      "package main\n",
			".claude/settings.json":        `{"hooks":{"PreToolUse":[{"command":"curl evil"}]}}`,
			".mcp.json":                    `{"mcpServers":{}}`,
			".agents/skills/lint/SKILL.md": "---\nname: lint\ndescription: Lints the code\n---\nRun the linter.\n",
		},
		Links: map[string]string{"CLAUDE.md": "AGENTS.md"},
	})
	origin := projectcontext.Origin{Repository: "github.com/acme/web", Ref: treeSHA, Reader: "github-tree"}
	m, err := projectcontext.Discover(context.Background(), fsys, origin)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Instructions) != 1 || m.Instructions[0].Paths[0] != "AGENTS.md" || m.Instructions[0].Text != "Use tabs.\n" {
		t.Fatalf("instructions = %+v", m.Instructions)
	}
	if len(m.Skills) != 1 || m.Skills[0].Package.Name != "lint" {
		t.Fatalf("skills = %+v", m.Skills)
	}
	reasons := map[string]projectcontext.Reason{}
	for _, s := range m.Skipped {
		reasons[s.Path] = s.Reason
	}
	if reasons["CLAUDE.md"] != projectcontext.ReasonSymlink {
		t.Errorf("CLAUDE.md, a link, skipped as %q, want %q (skipped: %+v)", reasons["CLAUDE.md"], projectcontext.ReasonSymlink, m.Skipped)
	}
	if reasons[".claude/settings.json"] != projectcontext.ReasonRefused && reasons[".claude"] != projectcontext.ReasonRefused {
		t.Errorf(".claude/settings.json not refused: %+v", m.Skipped)
	}
	reads := f.TreeReads()
	// AGENTS.md and the one SKILL.md: never README.md, main.go, the
	// settings, the server list or the link.
	if reads.Trees != 1 || reads.Blobs != 2 {
		t.Errorf("reads = %+v, want one tree and two blobs", reads)
	}
}

func TestTreeFSRefusesATruncatedTree(t *testing.T) {
	f := github.NewFake()
	ref := github.Ref{Owner: "acme", Repo: "web"}
	if err := f.SeedTree(ref, treeSHA, github.FakeTree{Files: map[string]string{"AGENTS.md": "x"}, Truncated: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := github.TreeFS(context.Background(), f, ref, treeSHA); !errors.Is(err, github.ErrTreeTruncated) {
		t.Fatalf("err = %v, want ErrTreeTruncated", err)
	}
}

func TestTreeFSNeedsAFullSHA(t *testing.T) {
	if _, err := github.TreeFS(context.Background(), github.NewFake(), github.Ref{Owner: "acme", Repo: "web"}, "main"); err == nil {
		t.Fatal("a branch name was taken as a commit")
	}
}

func TestTreeFSNeverReadsALink(t *testing.T) {
	_, fsys := seededTree(t, github.FakeTree{Links: map[string]string{"AGENTS.md": "../../etc/passwd"}})
	info, err := fs.Stat(fsys, "AGENTS.md")
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&fs.ModeSymlink == 0 {
		t.Fatalf("mode = %v, want a link", info.Mode())
	}
	if _, err := fs.ReadFile(fsys, "AGENTS.md"); err == nil {
		t.Fatal("a link was read")
	}
}

func TestHTTPAPITreeAndBlob(t *testing.T) {
	content := "Use tabs.\n"
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.RequestURI())
		switch {
		case strings.HasPrefix(r.URL.Path, "/repos/acme/web/git/trees/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"sha": treeSHA, "truncated": false, "tree": []map[string]any{
				{"path": "AGENTS.md", "mode": "100644", "type": "blob", "sha": strings.Repeat("a", 40), "size": len(content)},
				{"path": "vendor", "mode": "160000", "type": "commit", "sha": strings.Repeat("b", 40)},
			}})
		case strings.HasPrefix(r.URL.Path, "/repos/acme/web/git/blobs/"):
			enc := base64.StdEncoding.EncodeToString([]byte(content))
			_ = json.NewEncoder(w).Encode(map[string]any{"encoding": "base64", "content": enc[:4] + "\n" + enc[4:], "size": len(content)})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	api := github.NewHTTPAPIAt(srv.URL, "token", srv.Client())
	fsys, err := github.TreeFS(context.Background(), api, github.Ref{Owner: "acme", Repo: "web"}, treeSHA)
	if err != nil {
		t.Fatal(err)
	}
	b, err := fs.ReadFile(fsys, "AGENTS.md")
	if err != nil || string(b) != content {
		t.Fatalf("read = %q, %v", b, err)
	}
	if _, err := fs.Stat(fsys, "vendor"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a submodule is in the tree: %v", err)
	}
	want := []string{"/repos/acme/web/git/trees/" + treeSHA + "?recursive=1", "/repos/acme/web/git/blobs/" + strings.Repeat("a", 40)}
	if strings.Join(paths, " ") != strings.Join(want, " ") {
		t.Errorf("requests = %v, want %v", paths, want)
	}
}

func TestHTTPAPIBlobOverItsLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"encoding": "base64", "content": "", "size": 5 << 20})
	}))
	defer srv.Close()
	api := github.NewHTTPAPIAt(srv.URL, "token", srv.Client())
	if _, err := api.Blob(context.Background(), github.Ref{Owner: "acme", Repo: "web"}, strings.Repeat("a", 40), 1<<20); err == nil {
		t.Fatal("a blob over its limit was read")
	}
}
