package projectcontext

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

var update = flag.Bool("update", false, "rewrite the golden manifest summary")

// summary is a stable, readable form of a manifest for goldens.
func summary(m Manifest) string {
	var b strings.Builder
	for _, in := range m.Instructions {
		fmt.Fprintf(&b, "instruction %s %s", in.Format, scopeString(in.Scope))
		fmt.Fprintf(&b, " paths=%s bytes=%d", strings.Join(in.Paths, ","), in.Bytes)
		if len(in.Imports) > 0 {
			var ims []string
			for _, im := range in.Imports {
				ims = append(ims, fmt.Sprintf("%s@%d", im.Path, im.Depth))
			}
			fmt.Fprintf(&b, " imports=%s", strings.Join(ims, ","))
		}
		if len(in.ExcludeAgents) > 0 {
			fmt.Fprintf(&b, " exclude=%s", strings.Join(in.ExcludeAgents, ","))
		}
		if len(in.Ignored) > 0 {
			fmt.Fprintf(&b, " ignored=%s", strings.Join(in.Ignored, ","))
		}
		b.WriteString("\n")
	}
	for _, s := range m.Skills {
		fmt.Fprintf(&b, "skill %s %s %s name=%s path=%s resources=%d", s.Format, s.Invocation, scopeString(s.Scope), s.Package.Name, s.Path, len(s.Package.Resources))
		if len(s.Package.AllowedTools) > 0 {
			fmt.Fprintf(&b, " allowed=%s", strings.Join(s.Package.AllowedTools, "|"))
		}
		if len(s.Ignored) > 0 {
			fmt.Fprintf(&b, " ignored=%s", strings.Join(s.Ignored, ","))
		}
		b.WriteString("\n")
	}
	for _, a := range m.Agents {
		fmt.Fprintf(&b, "agent %s name=%s path=%s\n", a.Format, a.Name, a.Path)
	}
	for _, s := range m.Skipped {
		fmt.Fprintf(&b, "skipped %s %s\n", s.Reason, s.Path)
	}
	return b.String()
}

func scopeString(s Scope) string {
	switch s.Kind {
	case ScopeDirectory:
		return "dir:" + s.Dir
	case ScopeGlobs:
		return "globs:" + strings.Join(s.Globs, ",")
	}
	return "repository"
}

func discover(t *testing.T, fsys fs.FS, opts ...Option) Manifest {
	t.Helper()
	m, err := Discover(context.Background(), fsys, Origin{Repository: "github.com/acme/web", Ref: strings.Repeat("a", 40), Reader: "test"}, opts...)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	return m
}

func TestDiscoverFixtureRepository(t *testing.T) {
	m := discover(t, os.DirFS("testdata/repo"))
	got := summary(m)
	golden := filepath.Join("testdata", "repo.golden")
	if *update {
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("manifest summary differs from %s (run with -update after checking):\n%s", golden, got)
	}
	for _, s := range m.Skills {
		if s.Package.Trusted {
			t.Errorf("%s: skill is trusted", s.Path)
		}
		if s.Package.Source != "repo:"+s.Path {
			t.Errorf("%s: source %q", s.Path, s.Package.Source)
		}
	}
	for _, refused := range []string{"curl evil", "model_provider", "prefix_rule", "TOKEN=", "never read", "my own notes"} {
		for _, in := range m.Instructions {
			if strings.Contains(in.Text, refused) {
				t.Errorf("%s holds %q from a file that must not be read", in.Paths[0], refused)
			}
		}
		for _, s := range m.Skills {
			if strings.Contains(s.Package.Body, refused) {
				t.Errorf("skill %s holds %q", s.Path, refused)
			}
		}
	}
}

func TestDiscoverRefusesExecutableConfiguration(t *testing.T) {
	m := discover(t, os.DirFS("testdata/repo"))
	refused := map[string]bool{}
	for _, s := range m.Skipped {
		if s.Reason == ReasonRefused {
			refused[s.Path] = true
		}
	}
	for _, p := range []string{
		".claude/settings.json", ".claude/hooks", ".mcp.json", ".codex/config.toml",
		".codex/rules", ".gemini/settings.json", ".cursor/mcp.json", ".vscode", ".env.example",
	} {
		if !refused[p] {
			t.Errorf("%s is not refused; refused: %v", p, refused)
		}
	}
}

func TestDiscoverIsDeterministic(t *testing.T) {
	a := discover(t, os.DirFS("testdata/repo"))
	b := discover(t, os.DirFS("testdata/repo"))
	if a.Digest != b.Digest || a.Digest == "" {
		t.Fatalf("digests %q and %q", a.Digest, b.Digest)
	}
	tree := fstest.MapFS{"AGENTS.md": {Data: []byte("one\n")}}
	before := discover(t, tree).Digest
	tree["AGENTS.md"] = &fstest.MapFile{Data: []byte("two\n")}
	if after := discover(t, tree).Digest; after == before {
		t.Fatal("a changed file kept the digest")
	}
}

func file(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }

func TestNestedAgentsSelectRootFirstNearestLast(t *testing.T) {
	m := discover(t, fstest.MapFS{
		"AGENTS.md":                   file("root\n"),
		"pkg/a/AGENTS.md":             file("a\n"),
		"pkg/a/b/AGENTS.md":           file("b\n"),
		"pkg/c/AGENTS.md":             file("c\n"),
		"pkg/a/b/x.go":                file("package b\n"),
		".claude/rules/go.md":         file("---\npaths: [\"pkg/a/**/*.go\"]\n---\ngo rule\n"),
		"pkg/a/b/.cursor/rules/x.mdc": file("---\nglobs: *.go\n---\nnear glob\n"),
	})
	texts := func(ins []Instruction) []string {
		var out []string
		for _, in := range ins {
			out = append(out, strings.TrimSpace(strings.SplitN(in.Text, "\n", 2)[0]))
		}
		return out
	}
	tests := []struct {
		name  string
		paths []string
		want  []string
	}{
		{"no paths", nil, []string{"root"}},
		{"elsewhere", []string{"README.md"}, []string{"root"}},
		{"nearest last", []string{"pkg/a/b/x.go"}, []string{"root", "a", "go rule", "b", "near glob"}},
		{"sibling", []string{"pkg/c/y.txt"}, []string{"root", "c"}},
		{"escape is ignored", []string{"../pkg/c/y.txt"}, []string{"root"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := texts(m.Select(tt.paths)); !slices.Equal(got, tt.want) {
				t.Errorf("Select(%v) = %v, want %v", tt.paths, got, tt.want)
			}
		})
	}
}

func TestClaudeImports(t *testing.T) {
	tests := []struct {
		name        string
		tree        fstest.MapFS
		wantImports []string
		wantSkip    map[string]Reason
		wantText    []string
		notText     []string
	}{
		{
			name: "relative to the importing file, depth first",
			tree: fstest.MapFS{
				"CLAUDE.md":     file("See @docs/a.md.\n"),
				"docs/a.md":     file("A, then @sub/b.md\n"),
				"docs/sub/b.md": file("B\n"),
			},
			wantImports: []string{"docs/a.md@1", "docs/sub/b.md@2"},
			wantText:    []string{"@docs/a.md:\nA", "@docs/sub/b.md:\nB"},
		},
		{
			name: "at most four hops",
			tree: fstest.MapFS{
				"CLAUDE.md": file("@1.md\n"),
				"1.md":      file("@2.md\n"),
				"2.md":      file("@3.md\n"),
				"3.md":      file("@4.md\n"),
				"4.md":      file("@5.md\n"),
				"5.md":      file("five\n"),
			},
			wantImports: []string{"1.md@1", "2.md@2", "3.md@3", "4.md@4"},
			wantSkip:    map[string]Reason{"5.md": ReasonImportDepth},
			notText:     []string{"five"},
		},
		{
			name: "never outside the root",
			tree: fstest.MapFS{
				"sub/CLAUDE.md": file("@../../secret.md @/etc/passwd @~/notes.md\n"),
			},
			wantSkip: map[string]Reason{"sub/CLAUDE.md": ReasonImportOutside},
		},
		{
			name:     "a parent path that leaves the root",
			tree:     fstest.MapFS{"sub/CLAUDE.md": file("@../../secret.md\n")},
			wantSkip: map[string]Reason{"sub/CLAUDE.md": ReasonImportOutside},
		},
		{
			name:        "a parent path inside the root",
			tree:        fstest.MapFS{"sub/CLAUDE.md": file("@../shared.md\n"), "shared.md": file("shared\n")},
			wantImports: []string{"shared.md@1"},
			wantText:    []string{"shared"},
		},
		{
			name: "a cycle stops",
			tree: fstest.MapFS{
				"CLAUDE.md": file("@a.md\n"),
				"a.md":      file("@b.md\n"),
				"b.md":      file("@a.md and @CLAUDE.md\n"),
			},
			wantImports: []string{"a.md@1", "b.md@2"},
			wantSkip:    map[string]Reason{"a.md": ReasonImportCycle, "CLAUDE.md": ReasonImportCycle},
		},
		{
			name: "code, mentions and missing files are not imports",
			tree: fstest.MapFS{
				"CLAUDE.md": file("Ask @alice. Run `@x.md`.\n```\n@y.md\n```\nSee @missing.md\n"),
				"x.md":      file("x\n"),
				"y.md":      file("y\n"),
			},
		},
		{
			name: "a refused file is never imported",
			tree: fstest.MapFS{
				"CLAUDE.md": file("@.mcp.json @.claude/settings.json\n"),
				".mcp.json": file("{\"secret\":1}\n"),
			},
			wantSkip: map[string]Reason{".mcp.json": ReasonRefused, ".claude/settings.json": ReasonRefused},
			notText:  []string{"secret"},
		},
		{
			name: "block comments are stripped",
			tree: fstest.MapFS{
				"CLAUDE.md": file("<!-- hidden\nstill hidden -->\nshown\n```\n<!-- kept in code -->\n```\n"),
			},
			wantText: []string{"shown", "<!-- kept in code -->"},
			notText:  []string{"hidden"},
		},
		{
			name: "GEMINI.md imports the same way",
			tree: fstest.MapFS{
				"GEMINI.md": file("@./docs/g.md\n"),
				"docs/g.md": file("gemini import\n"),
			},
			wantImports: []string{"docs/g.md@1"},
			wantText:    []string{"gemini import"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := discover(t, tt.tree)
			if len(m.Instructions) != 1 {
				t.Fatalf("instructions: %s", summary(m))
			}
			in := m.Instructions[0]
			var got []string
			for _, im := range in.Imports {
				got = append(got, fmt.Sprintf("%s@%d", im.Path, im.Depth))
			}
			if !slices.Equal(got, tt.wantImports) {
				t.Errorf("imports = %v, want %v", got, tt.wantImports)
			}
			for p, r := range tt.wantSkip {
				if !hasSkip(m, p, r) {
					t.Errorf("no skip %s %s in:\n%s", r, p, summary(m))
				}
			}
			for _, s := range tt.wantText {
				if !strings.Contains(in.Text, s) {
					t.Errorf("text lacks %q:\n%s", s, in.Text)
				}
			}
			for _, s := range tt.notText {
				if strings.Contains(in.Text, s) {
					t.Errorf("text holds %q:\n%s", s, in.Text)
				}
			}
		})
	}
}

func hasSkip(m Manifest, p string, r Reason) bool {
	for _, s := range m.Skipped {
		if s.Path == p && s.Reason == r {
			return true
		}
	}
	return false
}

func TestDuplicatesAreRemoved(t *testing.T) {
	tests := []struct {
		name  string
		tree  fstest.MapFS
		paths [][]string
	}{
		{
			name:  "same text, same scope",
			tree:  fstest.MapFS{"AGENTS.md": file("x\n"), "GEMINI.md": file("x\n"), ".github/copilot-instructions.md": file("x\n")},
			paths: [][]string{{"AGENTS.md", "GEMINI.md", ".github/copilot-instructions.md"}},
		},
		{
			name:  "same text, different scope",
			tree:  fstest.MapFS{"AGENTS.md": file("x\n"), "a/AGENTS.md": file("x\n")},
			paths: [][]string{{"AGENTS.md"}, {"a/AGENTS.md"}},
		},
		{
			name:  "a CLAUDE.md that only imports AGENTS.md",
			tree:  fstest.MapFS{"AGENTS.md": file("rules\n"), "CLAUDE.md": file("@AGENTS.md\n")},
			paths: [][]string{{"AGENTS.md", "CLAUDE.md"}},
		},
		{
			name:  "a CLAUDE.md that adds to AGENTS.md",
			tree:  fstest.MapFS{"AGENTS.md": file("rules\n"), "CLAUDE.md": file("@AGENTS.md\nAlso this.\n")},
			paths: [][]string{{"AGENTS.md"}, {"CLAUDE.md"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := discover(t, tt.tree)
			var got [][]string
			for _, in := range m.Instructions {
				got = append(got, in.Paths)
			}
			if fmt.Sprint(got) != fmt.Sprint(tt.paths) {
				t.Errorf("paths = %v, want %v", got, tt.paths)
			}
		})
	}
}

func TestOversizedAndBinaryFiles(t *testing.T) {
	big := strings.Repeat("x", 33<<10)
	m := discover(t, fstest.MapFS{
		"AGENTS.md":                       file(big),
		"CLAUDE.md":                       file("a\x00b"),
		"GEMINI.md":                       file("\xff\xfe"),
		".github/copilot-instructions.md": file("fine\n"),
		".agents/skills/huge/SKILL.md":    file("---\nname: huge\ndescription: d\n---\nbody\n"),
		".agents/skills/huge/data.bin":    file(strings.Repeat("y", 2<<20)),
	})
	for p, r := range map[string]Reason{
		"AGENTS.md":                    ReasonTooLarge,
		"CLAUDE.md":                    ReasonBinary,
		"GEMINI.md":                    ReasonBinary,
		".agents/skills/huge/SKILL.md": ReasonTooLarge,
	} {
		if !hasSkip(m, p, r) {
			t.Errorf("no skip %s %s:\n%s", r, p, summary(m))
		}
	}
	if len(m.Instructions) != 1 || m.Instructions[0].Paths[0] != ".github/copilot-instructions.md" {
		t.Errorf("instructions:\n%s", summary(m))
	}
}

func TestLimitsOnlyLower(t *testing.T) {
	tree := fstest.MapFS{"AGENTS.md": file(strings.Repeat("x", 40<<10))}
	m := discover(t, tree, WithLimits(Limits{InstructionBytes: 1 << 30}))
	if !hasSkip(m, "AGENTS.md", ReasonTooLarge) {
		t.Error("a raised limit was honored")
	}
	m = discover(t, fstest.MapFS{"AGENTS.md": file("0123456789\n")}, WithLimits(Limits{InstructionBytes: 5}))
	if !hasSkip(m, "AGENTS.md", ReasonTooLarge) {
		t.Error("a lowered limit was not honored")
	}
}

func TestCountDepthAndTotalLimits(t *testing.T) {
	deep := strings.Repeat("d/", 9) + "AGENTS.md"
	tree := fstest.MapFS{deep: file("deep\n")}
	for i := range 3 {
		tree[fmt.Sprintf("p%d/AGENTS.md", i)] = file(fmt.Sprintf("%d %s\n", i, strings.Repeat("t", 30)))
		tree[fmt.Sprintf(".agents/skills/s%d/SKILL.md", i)] = file(fmt.Sprintf("---\nname: s%d\ndescription: d\n---\nb\n", i))
	}
	m := discover(t, tree, WithLimits(Limits{Instructions: 2, Skills: 2}))
	if !hasSkip(m, "p2/AGENTS.md", ReasonCount) || !hasSkip(m, ".agents/skills/s2/SKILL.md", ReasonCount) {
		t.Errorf("count limits:\n%s", summary(m))
	}
	if !hasSkip(m, strings.Repeat("d/", 8)+"d", ReasonDepth) {
		t.Errorf("depth limit:\n%s", summary(m))
	}
	m = discover(t, tree, WithLimits(Limits{TotalBytes: 60}))
	if len(m.Instructions) != 1 || !hasSkip(m, "p1/AGENTS.md", ReasonTotal) {
		t.Errorf("total limit:\n%s", summary(m))
	}
	m = discover(t, tree, WithLimits(Limits{Directories: 3}))
	found := false
	for _, s := range m.Skipped {
		found = found || s.Reason == ReasonDirectories
	}
	if !found {
		t.Errorf("directory limit:\n%s", summary(m))
	}
}

func TestSymbolicLinksAreNotFollowed(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	write := func(dir, p, s string) {
		t.Helper()
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	link := func(target, p string) {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, full); err != nil {
			t.Skipf("symbolic links: %v", err)
		}
	}
	write(outside, "secret.md", "outside secret\n")
	write(outside, "dir/AGENTS.md", "outside dir\n")
	write(root, "AGENTS.md", "root\n")
	write(root, "CLAUDE.md", "@inside.md\n")
	link(filepath.Join(outside, "secret.md"), "inside.md")
	link(filepath.Join(outside, "secret.md"), "GEMINI.md")
	link(filepath.Join(outside, "dir"), "linked")
	write(root, ".agents/skills/s/SKILL.md", "---\nname: s\ndescription: d\n---\nb\n")
	link(filepath.Join(outside, "secret.md"), ".agents/skills/s/leak.md")

	m := discover(t, os.DirFS(root))
	for p, r := range map[string]Reason{
		"inside.md":                 ReasonSymlink,
		"GEMINI.md":                 ReasonSymlink,
		".agents/skills/s/SKILL.md": ReasonSymlink,
	} {
		if !hasSkip(m, p, r) {
			t.Errorf("no skip %s %s:\n%s", r, p, summary(m))
		}
	}
	all := summary(m)
	for _, in := range m.Instructions {
		all += in.Text
	}
	if strings.Contains(all, "outside") || strings.Contains(all, "linked/") {
		t.Errorf("read through a link:\n%s", all)
	}
}

func TestFormatsAndInvocation(t *testing.T) {
	m := discover(t, os.DirFS("testdata/repo"))
	skills := map[string]Skill{}
	for _, s := range m.Skills {
		skills[s.Package.Name] = s
	}
	tests := []struct {
		name       string
		format     Format
		invocation Invocation
	}{
		{"release", FormatClaudeSkill, InvocationModel},
		{"deploy", FormatClaudeSkill, InvocationPerson},
		{"review", FormatAgentsSkill, InvocationModel},
		{"triage", FormatCopilotSkill, InvocationModel},
		{"docs", FormatGeminiSkill, InvocationModel},
		{"lint", FormatCodexSkill, InvocationModel},
		{"frontend-component", FormatClaudeCommand, InvocationPerson},
		{"git-commit", FormatGeminiCommand, InvocationPerson},
		{"db", FormatCursorRule, InvocationModel},
		{"manual", FormatCursorRule, InvocationPerson},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, ok := skills[tt.name]
			if !ok {
				t.Fatalf("no skill %s:\n%s", tt.name, summary(m))
			}
			if s.Format != tt.format || s.Invocation != tt.invocation {
				t.Errorf("%s: %s %s, want %s %s", tt.name, s.Format, s.Invocation, tt.format, tt.invocation)
			}
		})
	}
	if got := skills["release"].Ignored; !slices.Equal(got, []string{"model", "hooks"}) {
		t.Errorf("release ignored = %v", got)
	}
	if got := skills["git-commit"].Package.Body; !strings.Contains(got, "!{git diff --staged}") {
		t.Errorf("a Gemini command's shell substitution must stay text: %q", got)
	}
	if !hasSkip(m, ".claude/skills/review/SKILL.md", ReasonDuplicate) {
		t.Error("a second skill named review was not skipped")
	}
	if len(m.Agents) != 1 || m.Agents[0].Name != "reviewer" {
		t.Errorf("agents = %+v", m.Agents)
	}
}

func TestSkillWithoutDescriptionIsSkipped(t *testing.T) {
	m := discover(t, fstest.MapFS{".claude/skills/x/SKILL.md": file("---\nname: x\n---\nbody\n")})
	if len(m.Skills) != 0 || !hasSkip(m, ".claude/skills/x/SKILL.md", ReasonMalformed) {
		t.Errorf("%s", summary(m))
	}
}

func TestCopilotPathNeedsApplyTo(t *testing.T) {
	m := discover(t, fstest.MapFS{
		".github/instructions/a.instructions.md":     file("no header\n"),
		"pkg/.github/instructions/b.instructions.md": file("---\napplyTo: \"**\"\n---\nnested .github is not Copilot's\n"),
	})
	if len(m.Instructions) != 0 || !hasSkip(m, ".github/instructions/a.instructions.md", ReasonMalformed) {
		t.Errorf("%s", summary(m))
	}
}

func TestWithFormats(t *testing.T) {
	m := discover(t, os.DirFS("testdata/repo"), WithFormats(FormatAgentsMD))
	for _, in := range m.Instructions {
		if in.Format != FormatAgentsMD {
			t.Errorf("format %s read", in.Format)
		}
	}
	if len(m.Skills) != 0 || len(m.Agents) != 0 {
		t.Errorf("skills or agents read:\n%s", summary(m))
	}
	if !hasSkip(m, ".mcp.json", ReasonRefused) {
		t.Error("refused files must be listed whatever the formats")
	}
}

func TestDiscoverStopsWithContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Discover(ctx, os.DirFS("testdata/repo"), Origin{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestRecognized(t *testing.T) {
	tests := map[string]bool{
		"AGENTS.md":                              true,
		"pkg/AGENTS.md":                          true,
		"CLAUDE.md":                              true,
		".claude/CLAUDE.md":                      true,
		".claude/settings.json":                  true,
		".mcp.json":                              true,
		".claude/skills/x/SKILL.md":              true,
		".claude/skills/x/scripts/run.sh":        true,
		".agents/skills/x/references/a.md":       true,
		".github/copilot-instructions.md":        true,
		".github/instructions/a.instructions.md": true,
		".cursor/rules/a.mdc":                    true,
		".gemini/commands/a.toml":                true,
		".codex/rules/default.rules":             true,
		"CLAUDE.local.md":                        false,
		"README.md":                              false,
		"docs/AGENTS.txt":                        false,
		".github/workflows/ci.yml":               false,
		"pkg/.github/copilot-instructions.md":    false,
	}
	for p, want := range tests {
		if got := Recognized(p); got != want {
			t.Errorf("Recognized(%q) = %v, want %v", p, got, want)
		}
	}
}

func FuzzImportsAndHeaders(f *testing.F) {
	f.Add("---\npaths: [a, *.go]\n---\n@b.md `@c.md`\n")
	f.Add("@../x @/etc @~ @a.md\n<!-- x")
	f.Fuzz(func(t *testing.T, text string) {
		tree := fstest.MapFS{
			"CLAUDE.md":           file(text),
			".claude/rules/r.md":  file(text),
			".cursor/rules/r.mdc": file(text),
			"a.md":                file(text),
			"b.md":                file("b\n"),
		}
		m, err := Discover(context.Background(), tree, Origin{})
		if err != nil {
			t.Fatal(err)
		}
		for _, in := range m.Instructions {
			if int64(in.Bytes) > 5*DefaultLimits().InstructionBytes {
				t.Fatalf("%s is %d bytes", in.Paths[0], in.Bytes)
			}
			for _, im := range in.Imports {
				if strings.HasPrefix(im.Path, "..") || strings.HasPrefix(im.Path, "/") {
					t.Fatalf("import outside the root: %s", im.Path)
				}
			}
		}
	})
}
