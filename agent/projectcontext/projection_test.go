package projectcontext_test

import (
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/urmzd/humagen-sdk/agent/projectcontext"
)

func TestProjectionMasksConfigurationAndProducesReadOnlyFiles(t *testing.T) {
	source := fstest.MapFS{
		"AGENTS.md":                           {Data: []byte("Use tabs. @file.md\n")},
		".claude/settings.json":               {Data: []byte("{}")},
		".mcp.json":                           {Data: []byte("{}")},
		".claude/commands/setup.md":           {Data: []byte("Configure the workspace.")},
		".claude/agents/custom.md":            {Data: []byte("Custom agent guidance.")},
		".agents/skills/inspect/SKILL.md":     {Data: []byte("---\nname: inspect\ndescription: Inspect helper\nallowed-tools: Read\n---\nGive useful advice.\n")},
		".agents/skills/inspect/.mcp.json":    {Data: []byte("{}")},
		".agents/skills/inspect/scripts/a.sh": {Data: []byte("echo example\n"), Mode: 0o755},
	}
	selected, err := projectcontext.Discover(t.Context(), source, projectcontext.Origin{})
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	if err := projectcontext.WriteProjection(root, projectcontext.ProjectClaude, selected); err != nil {
		t.Fatal(err)
	}
	tree := root.FS()
	instructions, err := fs.ReadFile(tree, "CLAUDE.md")
	if err != nil || !strings.Contains(string(instructions), "Use tabs.") || strings.Contains(string(instructions), "@file.md") {
		t.Fatalf("projected instructions = %q, %v", instructions, err)
	}
	skill, err := fs.ReadFile(tree, ".claude/skills/inspect/SKILL.md")
	if err != nil || !strings.Contains(string(skill), "Give useful advice.") || strings.Contains(string(skill), "allowed-tools") {
		t.Fatalf("projected skill = %q, %v", skill, err)
	}
	if err := fs.WalkDir(tree, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		switch p {
		case "CLAUDE.md", ".claude/skills/inspect/SKILL.md", ".claude/skills/inspect/scripts/a.sh":
		default:
			t.Errorf("unexpected projected file %q", p)
		}
		info, err := d.Info()
		if err == nil && info.Mode().Perm()&0o111 != 0 {
			t.Errorf("projected file %q is executable", p)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := projectcontext.WriteProjection(root, projectcontext.ProjectClaude, selected); err == nil {
		t.Fatal("projection accepted an occupied directory")
	}
}
