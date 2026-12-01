package projectcontext

import (
	"path"
	"strings"
)

// kind is what a path is to Discover.
type kind int

const (
	kindNone        kind = iota
	kindInstruction      // read as an Instruction (a Cursor rule may become a Skill)
	kindCommand          // a single-file skill a person names
	kindAgent            // a subagent definition, recorded only
	kindRefused          // never opened
	kindPersonal         // never opened
)

// class is what classify found for one path.
type class struct {
	kind   kind
	format Format
	// owner is the directory the file speaks for: the directory holding
	// AGENTS.md, or the one holding the .claude, .cursor or .github folder.
	owner string
}

// Directories never descended: they hold no agent files and are large.
var skippedDirs = map[string]bool{".git": true, "node_modules": true, "vendor": true}

// The agent folders whose contents Discover reads, and the names under
// them it treats specially.
const (
	dirAgents = ".agents"
	dirClaude = ".claude"
	dirCodex  = ".codex"
	dirCursor = ".cursor"
	dirGemini = ".gemini"
	dirGitHub = ".github"

	segHooks    = "hooks"
	segRules    = "rules"
	segCommands = "commands"
	segSkills   = "skills"
)

var agentFolders = map[string]bool{dirAgents: true, dirClaude: true, dirCodex: true, dirCursor: true, dirGemini: true, dirGitHub: true}

// skillRoots maps a dot folder to the format of the skill packages in its
// skills directory.
var skillRoots = map[string]Format{
	dirAgents: FormatAgentsSkill,
	dirClaude: FormatClaudeSkill,
	dirGitHub: FormatCopilotSkill,
	dirGemini: FormatGeminiSkill,
	dirCodex:  FormatCodexSkill,
}

// formatRank orders formats: instructions in one directory are read in this
// order, so a CLAUDE.md that only imports AGENTS.md folds into it, and
// skills with one name are offered in this order.
var formatRank = map[Format]int{
	FormatAgentsOverride: 0,
	FormatAgentsMD:       1,
	FormatClaudeMD:       2,
	FormatGeminiMD:       3,
	FormatCopilot:        4,
	FormatCursorRules:    5,
	FormatClaudeRule:     6,
	FormatCopilotPath:    7,
	FormatCursorRule:     8,
	FormatAgentsSkill:    10,
	FormatClaudeSkill:    11,
	FormatCopilotSkill:   12,
	FormatGeminiSkill:    13,
	FormatCodexSkill:     14,
	FormatClaudeCommand:  16,
	FormatGeminiCommand:  17,
	FormatClaudeAgent:    18,
}

// refusedIn lists, per agent folder, the first path segments under it that
// run code, connect servers or grant permission in the tools that read
// them. Discover never opens them.
var refusedIn = map[string]map[string]bool{
	dirClaude: {"settings.json": true, "settings.local.json": true, segHooks: true},
	dirCodex:  {"config.toml": true, segHooks: true, segRules: true},
	dirGemini: {"settings.json": true, "extensions": true, segHooks: true, ".env": true},
	dirCursor: {"mcp.json": true, "hooks.json": true, segHooks: true, "environment.json": true},
	dirGitHub: {segHooks: true},
	dirAgents: {segHooks: true},
}

// refusedAnywhere are names refused in any directory.
var refusedAnywhere = map[string]bool{".mcp.json": true, ".vscode": true}

// splitAgentFolder finds the first agent folder in rel. It returns the
// directory that holds it, the folder, and the segments below it.
func splitAgentFolder(rel string) (owner, folder string, rest []string, ok bool) {
	segs := strings.Split(rel, "/")
	for i, s := range segs {
		if agentFolders[s] {
			return strings.Join(segs[:i], "/"), s, segs[i+1:], true
		}
	}
	return "", "", nil, false
}

func dirOf(rel string) string {
	d := path.Dir(rel)
	if d == "." {
		return ""
	}
	return d
}

func isEnvFile(base string) bool {
	return base == ".env" || strings.HasPrefix(base, ".env.")
}

// refusedPath reports whether rel, a file or a directory, is one Discover
// never opens.
func refusedPath(rel string) bool {
	base := path.Base(rel)
	if refusedAnywhere[base] || isEnvFile(base) {
		return true
	}
	_, folder, rest, ok := splitAgentFolder(rel)
	if !ok || len(rest) == 0 {
		return false
	}
	return refusedIn[folder][rest[0]]
}

// memoryFiles are the instruction files named by their base name.
var memoryFiles = map[string]Format{
	"AGENTS.md":          FormatAgentsMD,
	"CLAUDE.md":          FormatClaudeMD,
	"GEMINI.md":          FormatGeminiMD,
	"AGENTS.override.md": FormatAgentsOverride,
	".cursorrules":       FormatCursorRules,
}

// classify says what a file at rel is. Skill packages are found by
// directory, in walk, not here.
func classify(rel string) class {
	if refusedPath(rel) {
		return class{kind: kindRefused}
	}
	base := path.Base(rel)
	owner, folder, rest, inFolder := splitAgentFolder(rel)
	if f, ok := memoryFiles[base]; ok {
		switch {
		case !inFolder:
			return class{kind: kindInstruction, format: f, owner: dirOf(rel)}
		case len(rest) == 1 && (folder == dirClaude || folder == dirGemini) && f != FormatAgentsOverride && f != FormatCursorRules:
			// .claude/CLAUDE.md speaks for the directory holding .claude.
			return class{kind: kindInstruction, format: f, owner: owner}
		}
		return class{}
	}
	if base == "CLAUDE.local.md" || base == "AGENTS.local.md" {
		if !inFolder || (len(rest) == 1 && folder == dirClaude) {
			return class{kind: kindPersonal}
		}
		return class{}
	}
	if !inFolder || len(rest) == 0 {
		return class{}
	}
	return classifyInFolder(owner, folder, rest, base)
}

// classifyInFolder classifies a file under an agent folder.
func classifyInFolder(owner, folder string, rest []string, base string) class {
	nested := len(rest) >= 2
	switch folder {
	case dirClaude:
		switch {
		case nested && rest[0] == segRules && strings.HasSuffix(base, ".md"):
			return class{kind: kindInstruction, format: FormatClaudeRule, owner: owner}
		case nested && rest[0] == segCommands && strings.HasSuffix(base, ".md"):
			return class{kind: kindCommand, format: FormatClaudeCommand, owner: owner}
		case len(rest) == 2 && rest[0] == "agents" && strings.HasSuffix(base, ".md"):
			return class{kind: kindAgent, format: FormatClaudeAgent, owner: owner}
		}
	case dirGemini:
		if nested && rest[0] == segCommands && strings.HasSuffix(base, ".toml") {
			return class{kind: kindCommand, format: FormatGeminiCommand, owner: owner}
		}
	case dirCursor:
		if nested && rest[0] == segRules && strings.HasSuffix(base, ".mdc") {
			return class{kind: kindInstruction, format: FormatCursorRule, owner: owner}
		}
	case dirGitHub:
		// Copilot reads only the repository's own .github folder.
		switch {
		case owner != "":
		case len(rest) == 1 && rest[0] == "copilot-instructions.md":
			return class{kind: kindInstruction, format: FormatCopilot}
		case nested && rest[0] == "instructions" && strings.HasSuffix(base, ".instructions.md"):
			return class{kind: kindInstruction, format: FormatCopilotPath}
		}
	}
	return class{}
}

// skillPackageDir reports whether dir is a skill package directory: an
// immediate child of a skills folder Discover reads.
func skillPackageDir(dir string) (Format, string, bool) {
	owner, folder, rest, ok := splitAgentFolder(dir)
	if !ok || len(rest) != 2 || rest[0] != segSkills {
		return "", "", false
	}
	f, ok := skillRoots[folder]
	if !ok {
		return "", "", false
	}
	if folder == dirGitHub && owner != "" {
		return "", "", false
	}
	return f, owner, true
}

// Recognized reports whether a change to rel changes what an agent reads
// from the repository: an instruction, a skill, a command or a subagent
// file Discover reads, or a file it refuses because it runs code or grants
// permission. A host uses it to flag a pull request that edits them.
func Recognized(rel string) bool {
	rel = path.Clean(strings.TrimPrefix(rel, "/"))
	if c := classify(rel); c.kind != kindNone && c.kind != kindPersonal {
		return true
	}
	for d := dirOf(rel); d != ""; d = dirOf(d) {
		if _, _, ok := skillPackageDir(d); ok {
			return true
		}
	}
	return false
}
