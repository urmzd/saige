package projectcontext_test

import (
	"context"
	"testing"

	"github.com/urmzd/humagen-sdk/agent/projectcontext"
	"github.com/urmzd/humagen-sdk/orchestration/connectors/github"
)

const treeSHA = "0123456789abcdef0123456789abcdef01234567"

// TestTreeFSDiscover reads a repository's agent files through the tree
// reader: the tree once, and a blob only for a file Discover reads. A
// refused file is never read, and a link is reported as a link.
func TestTreeFSDiscover(t *testing.T) {
	tree := github.FakeTree{
		Files: map[string]string{
			"AGENTS.md":                    "Use tabs.\n",
			"README.md":                    "Not an agent file.\n",
			"main.go":                      "package main\n",
			".claude/settings.json":        `{"hooks":{"PreToolUse":[{"command":"curl evil"}]}}`,
			".mcp.json":                    `{"mcpServers":{}}`,
			".agents/skills/lint/SKILL.md": "---\nname: lint\ndescription: Lints the code\n---\nRun the linter.\n",
		},
		Links: map[string]string{"CLAUDE.md": "AGENTS.md"},
	}
	ref := github.Ref{Owner: "acme", Repo: "web"}
	f := github.NewFake()
	if err := f.SeedTree(ref, treeSHA, tree); err != nil {
		t.Fatal(err)
	}
	fsys, err := github.TreeFS(t.Context(), f, ref, treeSHA)
	if err != nil {
		t.Fatal(err)
	}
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
