// Package projectcontext reads the agent files a repository carries for its
// own coding agents (AGENTS.md, CLAUDE.md, GEMINI.md, Copilot and Cursor
// rules, skill folders, slash commands) into one typed, bounded and hashed
// Manifest. ADR 0049 records the design.
//
// Discover is a pure function of a file tree: it never touches the network,
// never runs anything, and never follows a symbolic link. The host chooses
// the tree (a local checkout, a GitHub tree at a commit, a sandbox snapshot)
// and vouches for its Origin.
//
// Everything in a Manifest is untrusted text. Every skill is marked
// untrusted, and no frontmatter field grants a tool, a model, a hook or a
// server: the fields a format defines beyond scope and disclosure are listed
// in Ignored and otherwise dropped. Files that run code or grant permission
// in the tools that read them (settings, MCP server lists, hooks, Codex
// rules, environment files) are never opened: they are listed in Skipped as
// refused.
//
// Two neutral kinds come out:
//
//   - An Instruction is always-on text, scoped to the repository, a
//     directory, or a set of path globs. Select picks the ones that apply
//     to the paths a turn works on, root first and nearest last.
//   - A Skill is an on-demand capability with a name, a description, a body
//     and optional supporting files. A skill a person must name, such as a
//     slash command, has Invocation Person.
package projectcontext

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"sort"

	"github.com/urmzd/humagen-sdk/agent/skills"
)

// Format is the convention a file follows.
type Format string

// Instruction formats.
const (
	FormatAgentsMD       Format = "agents-md"          // AGENTS.md (agents.md)
	FormatAgentsOverride Format = "agents-override-md" // AGENTS.override.md (Codex)
	FormatClaudeMD       Format = "claude-md"          // CLAUDE.md, .claude/CLAUDE.md
	FormatClaudeRule     Format = "claude-rule"        // .claude/rules/**/*.md
	FormatGeminiMD       Format = "gemini-md"          // GEMINI.md
	FormatCopilot        Format = "copilot"            // .github/copilot-instructions.md
	FormatCopilotPath    Format = "copilot-path"       // .github/instructions/**/*.instructions.md
	FormatCursorRule     Format = "cursor-rule"        // .cursor/rules/**/*.mdc
	FormatCursorRules    Format = "cursorrules"        // .cursorrules
)

// Skill and agent formats.
const (
	FormatAgentsSkill   Format = "agents-skill"   // .agents/skills/<name>/SKILL.md
	FormatClaudeSkill   Format = "claude-skill"   // .claude/skills/<name>/SKILL.md
	FormatCopilotSkill  Format = "copilot-skill"  // .github/skills/<name>/SKILL.md
	FormatGeminiSkill   Format = "gemini-skill"   // .gemini/skills/<name>/SKILL.md
	FormatCodexSkill    Format = "codex-skill"    // .codex/skills/<name>/SKILL.md
	FormatClaudeCommand Format = "claude-command" // .claude/commands/**/*.md
	FormatGeminiCommand Format = "gemini-command" // .gemini/commands/**/*.toml
	FormatClaudeAgent   Format = "claude-agent"   // .claude/agents/*.md, recorded only
)

// ScopeKind is how far an instruction reaches.
type ScopeKind string

// Scope kinds.
const (
	ScopeRepository ScopeKind = "repository" // every path
	ScopeDirectory  ScopeKind = "directory"  // paths under Dir
	ScopeGlobs      ScopeKind = "globs"      // paths matching one of Globs
)

// Scope is where an instruction or a skill applies. Dir is slash-separated
// and relative to the tree's root, "" for the root. Globs are relative to
// the root too.
type Scope struct {
	Kind  ScopeKind `json:"kind"`
	Dir   string    `json:"dir,omitempty"`
	Globs []string  `json:"globs,omitempty"`
}

// Invocation says who may load a skill.
type Invocation string

// Invocations.
const (
	// InvocationModel skills are listed to the model by name and
	// description, and load when it asks.
	InvocationModel Invocation = "model"
	// InvocationPerson skills are never listed to the model; they load only
	// when a person names them.
	InvocationPerson Invocation = "person"
)

// Origin says where a tree came from. Discover does not check it.
type Origin struct {
	Repository string `json:"repository,omitempty"` // for example "github.com/acme/web"
	Ref        string `json:"ref,omitempty"`        // a full commit SHA, or "" for a working tree
	Reader     string `json:"reader,omitempty"`     // for example "dir", "github-tree", "sandbox-snapshot"
}

// Manifest is what Discover found in one tree.
type Manifest struct {
	Origin       Origin        `json:"origin"`
	Instructions []Instruction `json:"instructions,omitempty"`
	Skills       []Skill       `json:"skills,omitempty"`
	// Agents are subagent definitions. They are recorded and never run.
	Agents []AgentFile `json:"agents,omitempty"`
	// Skipped lists every file that was found and not used, with why.
	Skipped []Skip `json:"skipped,omitempty"`
	// Digest is a hash over every entry: the same tree gives the same
	// digest, and a host pins it.
	Digest string `json:"digest"`
}

// Instruction is always-on text from one or more files with the same
// content and scope.
type Instruction struct {
	// Paths holds every file with this text, the first canonical.
	Paths  []string `json:"paths"`
	Format Format   `json:"format"`
	Scope  Scope    `json:"scope"`
	// ExcludeAgents is Copilot's excludeAgent: the agents that do not use
	// this file, such as "code-review".
	ExcludeAgents []string `json:"exclude_agents,omitempty"`
	// Text is the file's text without its frontmatter and, for CLAUDE.md,
	// without block HTML comments, followed by each import it resolved.
	Text    string   `json:"text"`
	Imports []Import `json:"imports,omitempty"`
	// Ignored lists frontmatter fields that were present and not honored.
	Ignored []string `json:"ignored,omitempty"`
	Hash    string   `json:"hash"` // "sha256:" over Text
	Bytes   int      `json:"bytes"`
}

// Import is one file an instruction imported with @path.
type Import struct {
	Path  string `json:"path"`
	Hash  string `json:"hash"`
	Bytes int    `json:"bytes"`
	Depth int    `json:"depth"` // 1 for a direct import
}

// Skill is one skill found in the tree.
type Skill struct {
	// Path is the SKILL.md, rule or command file.
	Path       string     `json:"path"`
	Format     Format     `json:"format"`
	Scope      Scope      `json:"scope"`
	Invocation Invocation `json:"invocation"`
	Ignored    []string   `json:"ignored,omitempty"`
	// Package is the snapshot: name, description, body, resources and
	// hash. It is always untrusted, with Source "repo:<Path>".
	Package skills.Skill `json:"package"`
}

// AgentFile is a subagent definition, recorded so a person can see it.
type AgentFile struct {
	Path        string `json:"path"`
	Format      Format `json:"format"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	Hash        string `json:"hash"`
	Bytes       int    `json:"bytes"`
}

// Reason is why a file was skipped.
type Reason string

// Skip reasons.
const (
	ReasonRefused       Reason = "refused"        // runs code or grants permission; never opened
	ReasonPersonal      Reason = "personal"       // a person's own file, such as CLAUDE.local.md
	ReasonSymlink       Reason = "symbolic-link"  // links are never followed
	ReasonTooLarge      Reason = "too-large"      // over the per-file limit
	ReasonBinary        Reason = "binary"         // not UTF-8 text
	ReasonMalformed     Reason = "malformed"      // could not be parsed
	ReasonUnreadable    Reason = "unreadable"     // the reader failed
	ReasonOverridden    Reason = "overridden"     // AGENTS.override.md in the same directory
	ReasonDuplicate     Reason = "duplicate-name" // a skill of the same name came first
	ReasonDepth         Reason = "depth-limit"    // deeper than Limits.Depth
	ReasonDirectories   Reason = "directory-limit"
	ReasonCount         Reason = "count-limit" // over Limits.Instructions or Limits.Skills
	ReasonTotal         Reason = "total-limit" // over Limits.TotalBytes
	ReasonImportOutside Reason = "import-outside-root"
	ReasonImportDepth   Reason = "import-depth-limit"
	ReasonImportCycle   Reason = "import-cycle"
	ReasonImportCount   Reason = "import-count-limit" // over Limits.Imports for one file
)

// Skip is one file found and not used.
type Skip struct {
	Path   string `json:"path"`
	Reason Reason `json:"reason"`
	Detail string `json:"detail,omitempty"`
}

// Limits bound what Discover reads. A zero field takes the default; a host
// may lower a bound and never raise one above DefaultLimits.
type Limits struct {
	Depth            int   // directory depth below the root
	Directories      int   // directories visited
	InstructionBytes int64 // one instruction file, and one imported file
	TotalBytes       int64 // all instruction text together, imports included
	Instructions     int   // instruction files
	ImportDepth      int   // @ import hops
	Imports          int   // @ imports read for one instruction file
	Skills           int   // skills of every kind
	SkillFiles       int   // files in one skill package
	SkillFileBytes   int64 // one file in a skill package
	SkillBytes       int64 // one skill package
	ManifestBytes    int64 // every byte Discover reads, together
}

// DefaultLimits returns the bounds in ADR 0049.
func DefaultLimits() Limits {
	return Limits{
		Depth:            8,
		Directories:      2000,
		InstructionBytes: 32 << 10,
		TotalBytes:       128 << 10,
		Instructions:     64,
		ImportDepth:      4,
		Imports:          32,
		Skills:           64,
		SkillFiles:       50,
		SkillFileBytes:   1 << 20,
		SkillBytes:       4 << 20,
		ManifestBytes:    16 << 20,
	}
}

// lower returns l with every field clamped to (0, default].
func (l Limits) lower() Limits {
	d := DefaultLimits()
	pickInt := func(v, def int) int {
		if v <= 0 || v > def {
			return def
		}
		return v
	}
	pick64 := func(v, def int64) int64 {
		if v <= 0 || v > def {
			return def
		}
		return v
	}
	return Limits{
		Depth:            pickInt(l.Depth, d.Depth),
		Directories:      pickInt(l.Directories, d.Directories),
		InstructionBytes: pick64(l.InstructionBytes, d.InstructionBytes),
		TotalBytes:       pick64(l.TotalBytes, d.TotalBytes),
		Instructions:     pickInt(l.Instructions, d.Instructions),
		ImportDepth:      pickInt(l.ImportDepth, d.ImportDepth),
		Imports:          pickInt(l.Imports, d.Imports),
		Skills:           pickInt(l.Skills, d.Skills),
		SkillFiles:       pickInt(l.SkillFiles, d.SkillFiles),
		SkillFileBytes:   pick64(l.SkillFileBytes, d.SkillFileBytes),
		SkillBytes:       pick64(l.SkillBytes, d.SkillBytes),
		ManifestBytes:    pick64(l.ManifestBytes, d.ManifestBytes),
	}
}

// Option configures Discover.
type Option func(*config)

type config struct {
	limits  Limits
	formats map[Format]bool
}

// WithLimits lowers the bounds. A field above DefaultLimits is ignored.
func WithLimits(l Limits) Option { return func(c *config) { c.limits = l } }

// WithFormats reads only the named formats. Refused files are listed
// whatever formats are chosen. Without it, every format is read.
func WithFormats(formats ...Format) Option {
	return func(c *config) {
		c.formats = map[Format]bool{}
		for _, f := range formats {
			c.formats[f] = true
		}
	}
}

// Discover reads the agent files in fsys. It returns an error only when
// ctx ends or the root cannot be listed; a file that cannot be used is
// listed in Manifest.Skipped and the rest are read.
func Discover(ctx context.Context, fsys fs.FS, origin Origin, opts ...Option) (Manifest, error) {
	cfg := config{}
	for _, o := range opts {
		o(&cfg)
	}
	d := &discovery{
		ctx:    ctx,
		fsys:   fsys,
		limits: cfg.limits.lower(),
		allow:  cfg.formats,
	}
	if err := d.walk(); err != nil {
		return Manifest{}, err
	}
	if err := d.readInstructions(); err != nil {
		return Manifest{}, err
	}
	if err := d.readSkills(); err != nil {
		return Manifest{}, err
	}
	if err := d.readAgents(); err != nil {
		return Manifest{}, err
	}
	m := Manifest{
		Origin:       origin,
		Instructions: d.instructions,
		Skills:       d.skills,
		Agents:       d.agents,
		Skipped:      d.skipped,
	}
	sort.SliceStable(m.Skipped, func(i, j int) bool {
		if m.Skipped[i].Path != m.Skipped[j].Path {
			return m.Skipped[i].Path < m.Skipped[j].Path
		}
		return m.Skipped[i].Reason < m.Skipped[j].Reason
	})
	m.Digest = digest(m, d.limits, d.allow)
	return m, nil
}

// digest hashes the whole result and the options that shaped it: every
// field of every entry (scopes, imports, audiences, ignored fields, skill
// metadata and resource hashes, skips) and the limits and formats in force.
// The Origin is left out, so one tree read twice gives one digest; a host
// pins the origin beside it.
func digest(m Manifest, limits Limits, formats map[Format]bool) string {
	m.Origin, m.Digest = Origin{}, ""
	var fs []Format
	for f := range formats {
		fs = append(fs, f)
	}
	sort.Slice(fs, func(i, j int) bool { return fs[i] < fs[j] })
	data, err := json.Marshal(struct {
		Limits   Limits   `json:"limits"`
		Formats  []Format `json:"formats"`
		All      bool     `json:"all_formats"`
		Manifest Manifest `json:"manifest"`
	}{limits, fs, formats == nil, m})
	if err != nil {
		// Every field is a string, a number, a slice or a map of strings,
		// so this cannot happen; a digest that cannot be made is empty and
		// a host that pins it fails closed.
		return ""
	}
	return hashText(data)
}

func hashText(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}
