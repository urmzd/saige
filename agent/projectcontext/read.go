package projectcontext

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/urmzd/humagen-sdk/agent/skills"
)

// scopeOf is the scope of a file that speaks for dir.
func scopeOf(dir string) Scope {
	if dir == "" {
		return Scope{Kind: ScopeRepository}
	}
	return Scope{Kind: ScopeDirectory, Dir: dir}
}

// globsUnder makes globs written relative to owner relative to the root.
func globsUnder(owner string, globs []string) ([]string, error) {
	out := make([]string, 0, len(globs))
	for _, g := range globs {
		g = strings.TrimPrefix(strings.TrimPrefix(g, "./"), "/")
		if g == "" {
			continue
		}
		if owner != "" {
			g = owner + "/" + g
		}
		if !doublestar.ValidatePattern(g) {
			return nil, fmt.Errorf("invalid glob %q", g)
		}
		out = append(out, g)
	}
	return out, nil
}

func scopeKey(s Scope) string {
	return string(s.Kind) + "\x00" + s.Dir + "\x00" + strings.Join(s.Globs, ",")
}

func sortCandidates(cs []candidate) {
	sort.SliceStable(cs, func(i, j int) bool {
		a, b := cs[i], cs[j]
		if depth(a.owner) != depth(b.owner) {
			return depth(a.owner) < depth(b.owner)
		}
		if a.owner != b.owner {
			return a.owner < b.owner
		}
		if formatRank[a.format] != formatRank[b.format] {
			return formatRank[a.format] < formatRank[b.format]
		}
		return a.path < b.path
	})
}

// readInstructions reads instruction files root first, nearest last.
func (d *discovery) readInstructions() error {
	var cs []candidate
	overrides := map[string]bool{}
	for _, c := range d.files {
		if c.kind != kindInstruction {
			continue
		}
		cs = append(cs, c)
		if c.format == FormatAgentsOverride {
			overrides[dirOf(c.path)] = true
		}
	}
	sortCandidates(cs)
	count := 0
	for _, c := range cs {
		if err := d.ctx.Err(); err != nil {
			return err
		}
		if c.format == FormatAgentsMD && overrides[dirOf(c.path)] {
			d.skip(c.path, ReasonOverridden, "AGENTS.override.md in the same directory")
			continue
		}
		if count >= d.limits.Instructions {
			d.skip(c.path, ReasonCount, fmt.Sprintf("more than %d instruction files", d.limits.Instructions))
			continue
		}
		if info, err := fs.Stat(d.fsys, c.path); err == nil && d.totalBytes+info.Size() > d.limits.TotalBytes {
			d.skip(c.path, ReasonTotal, fmt.Sprintf("instructions past %d bytes", d.limits.TotalBytes))
			continue
		}
		text, err := d.readText(c.path, d.limits.InstructionBytes)
		if err != nil {
			if cerr := d.ctx.Err(); cerr != nil {
				return cerr
			}
			d.skipErr(c.path, err)
			continue
		}
		count++
		in, ok, err := d.parseInstruction(c, text)
		if cerr := d.ctx.Err(); cerr != nil {
			return cerr
		}
		if err != nil {
			d.skip(c.path, ReasonMalformed, err.Error())
			continue
		}
		if !ok {
			continue // a Cursor rule read as a skill
		}
		d.addInstruction(in)
	}
	return nil
}

// addInstruction keeps in, folding it into an instruction with the same
// text and scope, or into the files it only imports.
func (d *discovery) addInstruction(in parsed) {
	p := in.Paths[0]
	key := scopeKey(in.Scope)
	for i := range d.instructions {
		have := &d.instructions[i]
		if scopeKey(have.Scope) == key && have.Hash == in.Hash {
			have.Paths = append(have.Paths, p)
			return
		}
	}
	if in.onlyImports && len(in.Imports) > 0 {
		targets := 0
		for _, im := range in.Imports {
			if im.Depth != 1 {
				continue
			}
			for _, have := range d.instructions {
				if scopeKey(have.Scope) == key && have.Paths[0] == im.Path {
					targets++
					break
				}
			}
		}
		direct := 0
		for _, im := range in.Imports {
			if im.Depth == 1 {
				direct++
			}
		}
		if targets == direct {
			for _, im := range in.Imports {
				if im.Depth != 1 {
					continue
				}
				for i := range d.instructions {
					if scopeKey(d.instructions[i].Scope) == key && d.instructions[i].Paths[0] == im.Path {
						d.instructions[i].Paths = append(d.instructions[i].Paths, p)
					}
				}
			}
			return
		}
	}
	if d.totalBytes+int64(in.Bytes) > d.limits.TotalBytes {
		d.skip(p, ReasonTotal, fmt.Sprintf("instructions past %d bytes", d.limits.TotalBytes))
		return
	}
	d.totalBytes += int64(in.Bytes)
	in.onlyImports = false
	d.instructions = append(d.instructions, in.Instruction)
}

// parsed is an Instruction with what addInstruction needs to fold it.
type parsed struct {
	Instruction
	onlyImports bool
}

// parseInstruction reads one instruction file. ok is false when the file
// became a skill instead (a Cursor rule that applies on request).
func (d *discovery) parseInstruction(c candidate, text string) (parsed, bool, error) {
	in := Instruction{Paths: []string{c.path}, Format: c.format, Scope: scopeOf(c.owner)}
	var only bool
	switch c.format {
	case FormatAgentsMD, FormatAgentsOverride, FormatCopilot, FormatCursorRules:
		in.Text = text
	case FormatClaudeMD, FormatGeminiMD:
		if c.format == FormatClaudeMD {
			text = stripBlockComments(text)
		}
		tokens := importTokens(text)
		only = withoutImports(text, tokens) == ""
		in.Text, in.Imports = d.resolveImports(c.path, text, c.format == FormatClaudeMD)
	case FormatClaudeRule:
		h, body := splitHeader(text)
		in.Text, in.Ignored = body, h.ignored("paths", "description")
		if globs := h.list("paths"); len(globs) > 0 {
			g, err := globsUnder(c.owner, globs)
			if err != nil {
				return parsed{}, false, err
			}
			in.Scope = Scope{Kind: ScopeGlobs, Globs: g}
		}
	case FormatCopilotPath:
		h, body := splitHeader(text)
		in.Text, in.Ignored = body, h.ignored("applyTo", "excludeAgent", "description")
		globs := h.list("applyTo")
		if len(globs) == 0 {
			return parsed{}, false, errors.New("no applyTo")
		}
		g, err := globsUnder(c.owner, globs)
		if err != nil {
			return parsed{}, false, err
		}
		in.Scope = Scope{Kind: ScopeGlobs, Globs: g}
		in.ExcludeAgents = h.list("excludeAgent")
	case FormatCursorRule:
		h, body := splitHeader(text)
		in.Ignored = h.ignored("description", "globs", "alwaysApply")
		globs := h.list("globs")
		switch {
		case h.truthy("alwaysApply"):
			in.Text = body
		case len(globs) > 0:
			g, err := globsUnder(c.owner, globs)
			if err != nil {
				return parsed{}, false, err
			}
			in.Text, in.Scope = body, Scope{Kind: ScopeGlobs, Globs: g}
		default:
			return parsed{}, false, d.cursorSkill(c, text, h.first("description"), body, in.Ignored)
		}
	default:
		return parsed{}, false, fmt.Errorf("unknown format %s", c.format)
	}
	in.Hash, in.Bytes = hashText([]byte(in.Text)), len(in.Text)
	return parsed{Instruction: in, onlyImports: only}, true, nil
}

// resolveImports appends each file text imports, depth first, after the
// text, under a line naming it. An import resolves inside the tree only,
// never through a link in any component, at most Limits.ImportDepth hops
// and Limits.Imports files, and within the instruction budget, which is
// checked before each file is read. A cycle skips that import.
func (d *discovery) resolveImports(from, text string, strip bool) (string, []Import) {
	var (
		b       strings.Builder
		imports []Import
		lookups int
		stopped bool
		done    = map[string]bool{from: true}
	)
	b.WriteString(text)
	stop := func(p string, r Reason, detail string) {
		d.skip(p, r, detail)
		stopped = true
	}
	var visit func(file, text string, depth int, chain map[string]bool)
	visit = func(file, text string, depth int, chain map[string]bool) {
		for _, tok := range importTokens(text) {
			if stopped || d.ctx.Err() != nil {
				return
			}
			if lookups++; lookups > 4*d.limits.Imports {
				stop(from, ReasonImportCount, fmt.Sprintf("more than %d @ references", 4*d.limits.Imports))
				return
			}
			target, ok := resolveImport(file, tok)
			if !ok {
				d.skip(file, ReasonImportOutside, "@"+tok)
				continue
			}
			if refusedPath(target) {
				d.skip(target, ReasonRefused, "imported by "+file)
				continue
			}
			e, reason, ok := d.realPath(target)
			if reason != "" {
				d.skip(target, reason, "imported by "+file)
				continue
			}
			if !ok || !e.Type().IsRegular() {
				continue // not a file: an @ that is not an import
			}
			if chain[target] {
				d.skip(target, ReasonImportCycle, "imported by "+file)
				continue
			}
			if done[target] {
				continue
			}
			if depth > d.limits.ImportDepth {
				d.skip(target, ReasonImportDepth, fmt.Sprintf("more than %d hops from %s", d.limits.ImportDepth, from))
				continue
			}
			if len(imports) >= d.limits.Imports {
				stop(target, ReasonImportCount, fmt.Sprintf("more than %d imports in %s", d.limits.Imports, from))
				return
			}
			if info, err := fs.Stat(d.fsys, target); err == nil && d.totalBytes+int64(b.Len())+info.Size() > d.limits.TotalBytes {
				stop(target, ReasonTotal, fmt.Sprintf("instructions past %d bytes", d.limits.TotalBytes))
				return
			}
			body, err := d.readText(target, d.limits.InstructionBytes)
			if err != nil {
				if d.ctx.Err() != nil {
					return
				}
				d.skipErr(target, err)
				continue
			}
			if strip {
				body = stripBlockComments(body)
			}
			done[target] = true
			imports = append(imports, Import{Path: target, Hash: hashText([]byte(body)), Bytes: len(body), Depth: depth})
			fmt.Fprintf(&b, "\n\n@%s:\n%s", target, body)
			next := map[string]bool{target: true}
			for k := range chain {
				next[k] = true
			}
			visit(target, body, depth+1, next)
		}
	}
	visit(from, text, 1, map[string]bool{from: true})
	return b.String(), imports
}

// cursorSkill keeps a Cursor rule that applies on request as a skill.
func (d *discovery) cursorSkill(c candidate, text, description, body string, ignored []string) error {
	stem := strings.TrimSuffix(path.Base(c.path), ".mdc")
	if rest := strings.SplitN(c.path, ".cursor/rules/", 2); len(rest) == 2 {
		stem = strings.TrimSuffix(rest[1], ".mdc")
	}
	inv, desc := InvocationModel, description
	if desc == "" {
		inv, desc = InvocationPerson, "Cursor rule "+c.path
	}
	pkg, err := d.fileSkill(c.path, stem, desc, nil, body, text)
	if err != nil {
		return err
	}
	d.ruleSkills = append(d.ruleSkills, Skill{Path: c.path, Format: c.format, Scope: scopeOf(c.owner), Invocation: inv, Ignored: ignored, Package: pkg})
	return nil
}

func (d *discovery) fileSkill(p, stem, desc string, allowed []string, body, raw string) (skills.Skill, error) {
	name := skills.SkillName(stem)
	if name == "" {
		return skills.Skill{}, fmt.Errorf("no skill name can be made from %q", p)
	}
	if len([]rune(desc)) > skills.MaxDescriptionLength {
		desc = string([]rune(desc)[:skills.MaxDescriptionLength])
	}
	fm := skills.Frontmatter{"name": name, "description": desc}
	if len(allowed) > 0 {
		fm["allowed-tools"] = allowed
	}
	return skills.FileSkill(fm, body, []byte(raw), d.snapshotOptions(p))
}

func (d *discovery) snapshotOptions(p string) skills.SnapshotOptions {
	return skills.SnapshotOptions{
		Source:      "repo:" + p,
		Trusted:     false,
		NameFromDir: true,
		Bounds: skills.Bounds{
			MaxFiles:      d.limits.SkillFiles,
			MaxFileBytes:  d.limits.SkillFileBytes,
			MaxTotalBytes: d.limits.SkillBytes,
		},
	}
}

// Fields a skill's frontmatter may set that are honored: scope and
// disclosure only. Everything else is listed as ignored.
var skillHonored = []string{"name", "description", "license", "compatibility", "metadata", "allowed-tools", "disable-model-invocation", "user-invocable", "paths", "when_to_use", "argument-hint"}

// readSkills reads skill packages and single-file skills, then keeps the
// first skill of each name in the order ADR 0049 gives.
func (d *discovery) readSkills() error {
	found := append([]Skill(nil), d.ruleSkills...)
	for _, c := range d.packages {
		s, err := d.readPackage(c)
		if cerr := d.ctx.Err(); cerr != nil {
			return cerr
		}
		if err != nil {
			d.skipErr(c.path+"/"+skills.SkillFile, err)
			continue
		}
		if s != nil {
			found = append(found, *s)
		}
	}
	for _, c := range d.files {
		if c.kind != kindCommand {
			continue
		}
		s, err := d.readCommand(c)
		if cerr := d.ctx.Err(); cerr != nil {
			return cerr
		}
		if err != nil {
			d.skipErr(c.path, err)
			continue
		}
		found = append(found, s)
	}

	sort.SliceStable(found, func(i, j int) bool {
		a, b := found[i], found[j]
		if skillRank[a.Format] != skillRank[b.Format] {
			return skillRank[a.Format] < skillRank[b.Format]
		}
		if depth(a.Scope.Dir) != depth(b.Scope.Dir) {
			return depth(a.Scope.Dir) < depth(b.Scope.Dir)
		}
		return a.Path < b.Path
	})
	first := map[string]string{}
	for _, s := range found {
		if p, ok := first[s.Package.Name]; ok {
			d.skip(s.Path, ReasonDuplicate, "same name as "+p)
			continue
		}
		if len(d.skills) >= d.limits.Skills {
			d.skip(s.Path, ReasonCount, fmt.Sprintf("more than %d skills", d.limits.Skills))
			continue
		}
		first[s.Package.Name] = s.Path
		d.skills = append(d.skills, s)
	}
	return nil
}

// readPackage reads one skill package under the rules every other read
// follows: refused files are left out and listed, a link rejects the
// package, the directory, depth, file and byte limits hold before each
// read, and the context is checked on every entry. A directory without a
// SKILL.md is not a package and gives nil.
func (d *discovery) readPackage(c candidate) (*Skill, error) {
	file := c.path + "/" + skills.SkillFile
	e, reason, ok := d.realPath(file)
	switch {
	case reason != "":
		return nil, &errSkip{reason, "symbolic links are not followed"}
	case !ok:
		return nil, nil
	case !e.Type().IsRegular():
		return nil, &errSkip{ReasonSymlink, "SKILL.md is not a regular file"}
	}
	files := map[string][]byte{}
	var total int64
	err := fs.WalkDir(d.fsys, c.path, func(p string, e fs.DirEntry, err error) error {
		if cerr := d.ctx.Err(); cerr != nil {
			return cerr
		}
		if err != nil {
			return &errSkip{ReasonUnreadable, err.Error()}
		}
		rel := strings.TrimPrefix(p, c.path+"/")
		if p == c.path {
			return nil
		}
		if refusedPath(p) {
			d.skip(p, ReasonRefused, "runs code or grants permission")
			if e.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if e.Type()&fs.ModeSymlink != 0 {
			return &errSkip{ReasonSymlink, rel + " is a symbolic link"}
		}
		if e.IsDir() {
			if depth(p) > d.limits.Depth {
				return &errSkip{ReasonDepth, rel + " is deeper than the limit"}
			}
			if d.dirs++; d.dirs > d.limits.Directories {
				d.skip(p, ReasonDirectories, fmt.Sprintf("stopped after %d directories", d.limits.Directories))
				return &errSkip{ReasonDirectories, "the package needs more directories than the limit"}
			}
			return nil
		}
		if !e.Type().IsRegular() {
			return nil
		}
		if len(files) >= d.limits.SkillFiles {
			return &errSkip{ReasonTooLarge, fmt.Sprintf("more than %d files", d.limits.SkillFiles)}
		}
		info, err := e.Info()
		if err != nil {
			return &errSkip{ReasonUnreadable, err.Error()}
		}
		if total+info.Size() > d.limits.SkillBytes {
			return &errSkip{ReasonTooLarge, fmt.Sprintf("more than %d bytes in the package", d.limits.SkillBytes)}
		}
		data, err := d.readBytes(p, d.limits.SkillFileBytes)
		if err != nil {
			return err
		}
		total += int64(len(data))
		files[rel] = data
		return nil
	})
	if err != nil {
		return nil, err
	}
	h, _ := splitHeader(strings.ReplaceAll(strings.TrimPrefix(string(files[skills.SkillFile]), "\ufeff"), "\r\n", "\n"))
	if !h.has("description") {
		return nil, &errSkip{ReasonMalformed, "no description"}
	}
	pkg, err := skills.SnapshotFiles(path.Base(c.path), files, d.snapshotOptions(file))
	if err != nil {
		return nil, &errSkip{skillReason(err), err.Error()}
	}
	s := Skill{Path: file, Format: c.format, Scope: scopeOf(c.owner), Invocation: InvocationModel, Ignored: h.ignored(skillHonored...), Package: pkg}
	if h.truthy("disable-model-invocation") {
		s.Invocation = InvocationPerson
	}
	if globs := h.list("paths"); len(globs) > 0 {
		if g, err := globsUnder(c.owner, globs); err == nil {
			s.Scope = Scope{Kind: ScopeGlobs, Globs: g}
		}
	}
	return &s, nil
}

func skillReason(err error) Reason {
	switch {
	case errors.Is(err, skills.ErrBoundsExceeded):
		return ReasonTooLarge
	case errors.Is(err, skills.ErrOutsideSkillRoot):
		return ReasonSymlink
	}
	return ReasonMalformed
}

// readCommand reads a slash command as a skill a person names.
func (d *discovery) readCommand(c candidate) (Skill, error) {
	raw, err := d.readText(c.path, d.limits.SkillFileBytes)
	if err != nil {
		return Skill{}, err
	}
	var (
		stem, desc, body string
		allowed, ignored []string
	)
	switch c.format {
	case FormatClaudeCommand:
		h, b := splitHeader(raw)
		stem = strings.TrimSuffix(afterSegment(c.path, "commands"), ".md")
		desc, body = h.first("description"), b
		allowed = h.list("allowed-tools")
		if len(allowed) == 1 {
			allowed = strings.Fields(allowed[0])
		}
		ignored = h.ignored("description", "allowed-tools", "argument-hint", "disable-model-invocation")
	case FormatGeminiCommand:
		t := tomlStrings(raw)
		prompt, ok := t["prompt"]
		if !ok {
			return Skill{}, &errSkip{ReasonMalformed, "no prompt"}
		}
		stem = strings.TrimSuffix(afterSegment(c.path, "commands"), ".toml")
		desc, body = t["description"], prompt
	}
	if desc == "" {
		desc = "Command " + c.path
	}
	pkg, err := d.fileSkill(c.path, stem, desc, allowed, body, raw)
	if err != nil {
		return Skill{}, &errSkip{ReasonMalformed, err.Error()}
	}
	return Skill{Path: c.path, Format: c.format, Scope: scopeOf(c.owner), Invocation: InvocationPerson, Ignored: ignored, Package: pkg}, nil
}

// afterSegment is the part of p after the first segment named seg.
func afterSegment(p, seg string) string {
	if _, rest, ok := strings.Cut(p, "/"+seg+"/"); ok {
		return rest
	}
	return path.Base(p)
}

// readAgents records subagent definitions without running them.
func (d *discovery) readAgents() error {
	for _, c := range d.files {
		if c.kind != kindAgent {
			continue
		}
		if err := d.ctx.Err(); err != nil {
			return err
		}
		if len(d.agents) >= d.limits.Skills {
			d.skip(c.path, ReasonCount, fmt.Sprintf("more than %d subagent files", d.limits.Skills))
			continue
		}
		raw, err := d.readText(c.path, d.limits.InstructionBytes)
		if err != nil {
			d.skipErr(c.path, err)
			continue
		}
		h, _ := splitHeader(raw)
		d.agents = append(d.agents, AgentFile{
			Path: c.path, Format: c.format,
			Name: h.first("name"), Description: h.first("description"),
			Hash: hashText([]byte(raw)), Bytes: len(raw),
		})
	}
	return nil
}
