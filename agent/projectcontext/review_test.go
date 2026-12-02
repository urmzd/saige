package projectcontext

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
)

// writeTree writes files under dir and makes links, skipping the test
// where links cannot be made.
func writeTree(t *testing.T, dir string, files map[string]string, links map[string]string) {
	t.Helper()
	for p, s := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for p, target := range links {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, full); err != nil {
			t.Skipf("symbolic links: %v", err)
		}
	}
}

func manifestText(m Manifest) string {
	var b strings.Builder
	for _, in := range m.Instructions {
		b.WriteString(in.Text)
	}
	for _, s := range m.Skills {
		b.WriteString(s.Package.Body)
		for _, r := range s.Package.Resources {
			data, _, _ := s.Package.ReadResource(r.Path, 0)
			b.Write(data)
		}
	}
	return b.String()
}

// Finding 1: an import never passes through a linked directory, inside or
// outside the root, through os.DirFS or os.Root.
func TestImportNeverCrossesALinkedDirectory(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	writeTree(t, outside, map[string]string{"secret.md": "OUTSIDE SECRET\n"}, nil)
	writeTree(t, root, map[string]string{
		"CLAUDE.md":             "@docs/out/secret.md and @docs/claude/settings.json\n",
		".claude/settings.json": "SETTINGS HOOKS\n",
		"docs/real.md":          "real\n",
	}, map[string]string{
		"docs/out":    outside,
		"docs/claude": filepath.Join("..", ".claude"),
	})
	r, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	for name, fsys := range map[string]fs.FS{"DirFS": os.DirFS(root), "Root": r.FS()} {
		t.Run(name, func(t *testing.T) {
			m := discover(t, fsys)
			text := manifestText(m)
			if strings.Contains(text, "OUTSIDE SECRET") || strings.Contains(text, "SETTINGS HOOKS") {
				t.Fatalf("read through a linked directory:\n%s", text)
			}
			if !hasSkip(m, "docs/out/secret.md", ReasonSymlink) || !hasSkip(m, "docs/claude/settings.json", ReasonSymlink) {
				t.Errorf("no symbolic-link skips:\n%s", summary(m))
			}
		})
	}
}

// Finding 2: a denied name is denied as any component of a path.
func TestImportRefusesADeniedComponent(t *testing.T) {
	m := discover(t, fstest.MapFS{
		"CLAUDE.md":             file("@.vscode/settings.json @.git/config @sub/.mcp.json/x.md\n"),
		".vscode/settings.json": file("VSCODE\n"),
		".git/config":           file("GITCONFIG\n"),
		"sub/.mcp.json/x.md":    file("MCPDIR\n"),
	})
	for _, s := range []string{"VSCODE", "GITCONFIG", "MCPDIR"} {
		if strings.Contains(manifestText(m), s) {
			t.Errorf("imported %s:\n%s", s, manifestText(m))
		}
	}
	for _, p := range []string{".vscode/settings.json", ".git/config", "sub/.mcp.json/x.md"} {
		if !hasSkip(m, p, ReasonRefused) {
			t.Errorf("no refused skip for %s:\n%s", p, summary(m))
		}
		if !Recognized(p) {
			t.Errorf("Recognized(%q) = false for a refused path", p)
		}
	}
}

// Finding 3: refusal ignores letter case, which a case-insensitive disk
// ignores too.
func TestRefusalIgnoresCase(t *testing.T) {
	for _, p := range []string{
		".CLAUDE/hooks/pre.sh", ".Claude/Settings.json", ".MCP.json", ".VSCode/x.json",
		"a/.Codex/Config.toml", ".CURSOR/MCP.json", ".Env", ".ENV.local", ".GIT/config",
	} {
		if !refusedPath(p) {
			t.Errorf("refusedPath(%q) = false", p)
		}
	}
	m := discover(t, fstest.MapFS{
		"CLAUDE.md":            file("@.CLAUDE/hooks/pre.sh\n"),
		".CLAUDE/hooks/pre.sh": file("HOOK\n"),
	})
	if strings.Contains(manifestText(m), "HOOK") || !hasSkip(m, ".CLAUDE/hooks/pre.sh", ReasonRefused) {
		t.Errorf("a case variant was imported:\n%s", summary(m))
	}
}

// Finding 4: a skill package is read with the same rules: refused files
// are left out, limits and the context hold.
func TestSkillPackageFollowsTheRules(t *testing.T) {
	tree := fstest.MapFS{
		".claude/skills/x/SKILL.md":                  file("---\ndescription: d\n---\nbody\n"),
		".claude/skills/x/.env":                      file("TOKEN=secret\n"),
		".claude/skills/x/.mcp.json":                 file("{\"mcp\":1}\n"),
		".claude/skills/x/sub/.claude/settings.json": file("{\"hooks\":1}\n"),
		".claude/skills/x/references/ok.md":          file("ok\n"),
	}
	m := discover(t, tree)
	if len(m.Skills) != 1 {
		t.Fatalf("%s", summary(m))
	}
	var got []string
	for _, r := range m.Skills[0].Package.Resources {
		got = append(got, r.Path)
	}
	if !slices.Equal(got, []string{"references/ok.md"}) {
		t.Errorf("resources = %v", got)
	}
	for _, p := range []string{".claude/skills/x/.env", ".claude/skills/x/.mcp.json", ".claude/skills/x/sub/.claude/settings.json"} {
		if !hasSkip(m, p, ReasonRefused) {
			t.Errorf("no refused skip for %s:\n%s", p, summary(m))
		}
	}

	deep := fstest.MapFS{".claude/skills/y/SKILL.md": file("---\ndescription: d\n---\nb\n")}
	for i := range 20 {
		deep[fmt.Sprintf(".claude/skills/y/d%d/f.md", i)] = file("f\n")
	}
	m = discover(t, deep, WithLimits(Limits{Directories: 8}))
	found := false
	for _, s := range m.Skipped {
		found = found || s.Reason == ReasonDirectories
	}
	if !found || len(m.Skills) != 0 {
		t.Errorf("the directory limit did not hold inside a package:\n%s", summary(m))
	}

	ctx, cancel := context.WithCancel(context.Background())
	opens := &countingFS{fsys: deep, after: 3, cancel: cancel}
	if _, err := Discover(ctx, opens, Origin{}); !errors.Is(err, context.Canceled) {
		t.Errorf("a package read did not stop with its context: %v", err)
	}
}

// countingFS counts opens and reads, and cancels after a number of opens.
type countingFS struct {
	fsys   fs.FS
	mu     sync.Mutex
	opens  int
	bytes  int64
	after  int
	cancel func()
}

func (c *countingFS) Open(name string) (fs.File, error) {
	c.mu.Lock()
	c.opens++
	if c.cancel != nil && c.opens > c.after {
		c.cancel()
	}
	c.mu.Unlock()
	f, err := c.fsys.Open(name)
	if err != nil {
		return nil, err
	}
	return &countingFile{File: f, c: c}, nil
}

type countingFile struct {
	fs.File
	c *countingFS
}

func (f *countingFile) Read(b []byte) (int, error) {
	n, err := f.File.Read(b)
	f.c.mu.Lock()
	f.c.bytes += int64(n)
	f.c.mu.Unlock()
	return n, err
}

func (f *countingFile) ReadDir(n int) ([]fs.DirEntry, error) {
	if d, ok := f.File.(fs.ReadDirFile); ok {
		return d.ReadDir(n)
	}
	return nil, errors.New("not a directory")
}

// Finding 5: budgets hold before a file is read, imports are capped, and
// the whole manifest has a cap.
func TestImportBudgetsHoldBeforeReading(t *testing.T) {
	tree := fstest.MapFS{}
	var b strings.Builder
	for i := range 500 {
		fmt.Fprintf(&b, "@i/%d.md\n", i)
		tree[fmt.Sprintf("i/%d.md", i)] = file(strings.Repeat("x", 10<<10))
	}
	tree["CLAUDE.md"] = file(b.String())
	c := &countingFS{fsys: tree}
	m, err := Discover(context.Background(), c, Origin{})
	if err != nil {
		t.Fatal(err)
	}
	if c.bytes > DefaultLimits().TotalBytes+int64(len(b.String()))+(64<<10) {
		t.Errorf("read %d bytes for a %d byte budget", c.bytes, DefaultLimits().TotalBytes)
	}
	if len(m.Instructions) != 1 || len(m.Instructions[0].Imports) > DefaultLimits().Imports {
		t.Fatalf("imports not capped:\n%s", summary(m))
	}
	capped := false
	for _, s := range m.Skipped {
		capped = capped || s.Reason == ReasonImportCount || s.Reason == ReasonTotal
	}
	if !capped {
		t.Errorf("no import or total skip:\n%s", summary(m))
	}

	m = discover(t, fstest.MapFS{
		"AGENTS.md":                 file("a\n"),
		".agents/skills/s/SKILL.md": file("---\nname: s\ndescription: d\n---\nb\n"),
		".agents/skills/s/data.txt": file(strings.Repeat("y", 900)),
		".agents/skills/t/SKILL.md": file("---\nname: t\ndescription: d\n---\nb\n"),
		".agents/skills/t/data.txt": file(strings.Repeat("z", 900)),
	}, WithLimits(Limits{ManifestBytes: 1200}))
	if len(m.Skills) != 1 || !hasSkip(m, ".agents/skills/t/SKILL.md", ReasonTotal) {
		t.Errorf("the manifest cap did not hold:\n%s", summary(m))
	}
}

// Finding 6: the digest changes with every field of the result and with
// the options that shape it.
func TestDigestCoversEveryField(t *testing.T) {
	a := discover(t, fstest.MapFS{".github/instructions/a.instructions.md": file("---\napplyTo: \"**\"\nexcludeAgent: \"code-review\"\n---\nx\n")})
	b := discover(t, fstest.MapFS{".github/instructions/a.instructions.md": file("---\napplyTo: \"**\"\nexcludeAgent: \"cloud-agent\"\n---\nx\n")})
	if a.Digest == b.Digest {
		t.Error("ExcludeAgents is not in the digest")
	}
	tree := fstest.MapFS{"AGENTS.md": file("a\n")}
	if discover(t, tree).Digest == discover(t, tree, WithFormats(FormatAgentsMD)).Digest {
		t.Error("the formats are not in the digest")
	}
	if discover(t, tree).Digest == discover(t, tree, WithLimits(Limits{Skills: 1})).Digest {
		t.Error("the limits are not in the digest")
	}
}

// Finding 7: a list keeps commas inside braces and quotes.
func TestListsKeepBraces(t *testing.T) {
	m := discover(t, fstest.MapFS{
		".claude/rules/r.md":                     file("---\npaths: [\"src/**/*.{ts,tsx}\", lib/*.go]\n---\nrule\n"),
		".claude/rules/s.md":                     file("---\npaths:\n  - \"web/**/*.{css,scss}\"\n---\nstyle\n"),
		".github/instructions/a.instructions.md": file("---\napplyTo: \"**/*.{ts,tsx},docs/**\"\n---\nts\n"),
		".cursor/rules/c.mdc":                    file("---\nglobs: *.{js,jsx}, test/**\n---\njs\n"),
	})
	want := map[string][]string{
		".claude/rules/r.md":                     {"src/**/*.{ts,tsx}", "lib/*.go"},
		".claude/rules/s.md":                     {"web/**/*.{css,scss}"},
		".github/instructions/a.instructions.md": {"**/*.{ts,tsx}", "docs/**"},
		".cursor/rules/c.mdc":                    {"*.{js,jsx}", "test/**"},
	}
	for _, in := range m.Instructions {
		if w := want[in.Paths[0]]; !slices.Equal(in.Scope.Globs, w) {
			t.Errorf("%s globs = %q, want %q", in.Paths[0], in.Scope.Globs, w)
		}
		delete(want, in.Paths[0])
	}
	if len(want) > 0 {
		t.Errorf("not read: %v\n%s", want, summary(m))
	}
	if got := m.Select([]string{"src/a/b.tsx"}); len(got) == 0 {
		t.Error("a brace glob did not select its file")
	}
}

// Finding 8: a skill package outranks a Cursor rule, which outranks a
// command, as ADR 0049 orders them.
func TestSkillOrderFollowsTheADR(t *testing.T) {
	m := discover(t, fstest.MapFS{
		".cursor/rules/review.mdc":      file("---\ndescription: cursor review\n---\nc\n"),
		".codex/skills/review/SKILL.md": file("---\nname: review\ndescription: codex review\n---\nx\n"),
		".cursor/rules/deploy.mdc":      file("---\ndescription: cursor deploy\n---\nc\n"),
		".claude/commands/deploy.md":    file("---\ndescription: command deploy\n---\nd\n"),
	})
	got := map[string]Format{}
	for _, s := range m.Skills {
		got[s.Package.Name] = s.Format
	}
	if got["review"] != FormatCodexSkill || got["deploy"] != FormatCursorRule {
		t.Errorf("order: %v\n%s", got, summary(m))
	}
}
