package projectcontext

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strings"
	"unicode/utf8"
)

// discovery holds one Discover call's state.
type discovery struct {
	ctx    context.Context
	fsys   fs.FS
	limits Limits
	allow  map[Format]bool // nil reads every format

	files    []candidate // instruction, command and agent files, in walk order
	packages []candidate // skill package directories

	instructions []Instruction
	skills       []Skill
	agents       []AgentFile
	skipped      []Skip
	ruleSkills   []Skill // Cursor rules that apply on request
	totalBytes   int64
}

// candidate is one file or package directory to read.
type candidate struct {
	path string
	class
}

func (d *discovery) skip(p string, r Reason, detail string) {
	d.skipped = append(d.skipped, Skip{Path: p, Reason: r, Detail: detail})
}

func (d *discovery) allowed(f Format) bool { return d.allow == nil || d.allow[f] }

func depth(rel string) int {
	if rel == "" || rel == "." {
		return 0
	}
	return strings.Count(rel, "/") + 1
}

// walk finds candidates within the depth and directory limits. It never
// follows a symbolic link: fs.WalkDir does not descend one, and a link
// named like an agent file is skipped.
func (d *discovery) walk() error {
	dirs, deeper := 0, ""
	err := fs.WalkDir(d.fsys, ".", func(p string, e fs.DirEntry, err error) error {
		if cerr := d.ctx.Err(); cerr != nil {
			return cerr
		}
		if err != nil {
			if p == "." {
				return err
			}
			d.skip(p, ReasonUnreadable, err.Error())
			if e != nil && e.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if e.IsDir() {
			if p == "." {
				dirs++
				return nil
			}
			if skippedDirs[e.Name()] {
				return fs.SkipDir
			}
			if refusedPath(p) {
				d.skip(p, ReasonRefused, "runs code or grants permission")
				return fs.SkipDir
			}
			if depth(p) > d.limits.Depth {
				if deeper == "" {
					deeper = p
				}
				return fs.SkipDir
			}
			dirs++
			if dirs > d.limits.Directories {
				d.skip(p, ReasonDirectories, fmt.Sprintf("stopped after %d directories", d.limits.Directories))
				return fs.SkipAll
			}
			if f, owner, ok := skillPackageDir(p); ok {
				if d.allowed(f) {
					d.packages = append(d.packages, candidate{path: p, class: class{format: f, owner: owner}})
				}
				return fs.SkipDir
			}
			return nil
		}
		c := classify(p)
		switch c.kind {
		case kindNone:
			return nil
		case kindRefused:
			d.skip(p, ReasonRefused, "runs code or grants permission")
			return nil
		case kindPersonal:
			d.skip(p, ReasonPersonal, "a person's own file")
			return nil
		}
		if !d.allowed(c.format) {
			return nil
		}
		if e.Type()&fs.ModeSymlink != 0 {
			d.skip(p, ReasonSymlink, "symbolic links are not followed")
			return nil
		}
		if !e.Type().IsRegular() {
			return nil
		}
		d.files = append(d.files, candidate{path: p, class: c})
		return nil
	})
	if deeper != "" {
		d.skip(deeper, ReasonDepth, fmt.Sprintf("directories deeper than %d are not read", d.limits.Depth))
	}
	if errors.Is(err, fs.SkipAll) {
		err = nil
	}
	return err
}

// entry returns the directory entry for p without following a link, or
// false when p does not exist.
func (d *discovery) entry(p string) (fs.DirEntry, bool) {
	entries, err := fs.ReadDir(d.fsys, dirOrDot(path.Dir(p)))
	if err != nil {
		return nil, false
	}
	base := path.Base(p)
	for _, e := range entries {
		if e.Name() == base {
			return e, true
		}
	}
	return nil, false
}

func dirOrDot(p string) string {
	if p == "" {
		return "."
	}
	return p
}

// errSkip carries the reason a file was not read.
type errSkip struct {
	reason Reason
	detail string
}

func (e *errSkip) Error() string { return string(e.reason) + ": " + e.detail }

// readText reads a regular file of at most limit bytes as UTF-8 text with
// LF line ends and no byte order mark.
func (d *discovery) readText(p string, limit int64) (string, error) {
	info, err := fs.Stat(d.fsys, p)
	if err != nil {
		return "", &errSkip{ReasonUnreadable, err.Error()}
	}
	if info.Size() > limit {
		return "", &errSkip{ReasonTooLarge, fmt.Sprintf("%d bytes, limit %d", info.Size(), limit)}
	}
	f, err := d.fsys.Open(p)
	if err != nil {
		return "", &errSkip{ReasonUnreadable, err.Error()}
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return "", &errSkip{ReasonUnreadable, err.Error()}
	}
	if int64(len(data)) > limit {
		return "", &errSkip{ReasonTooLarge, fmt.Sprintf("larger than %d bytes", limit)}
	}
	if !utf8.Valid(data) || strings.ContainsRune(string(data), 0) {
		return "", &errSkip{ReasonBinary, "not UTF-8 text"}
	}
	text := strings.TrimPrefix(string(data), "\ufeff")
	return strings.ReplaceAll(text, "\r\n", "\n"), nil
}

func (d *discovery) skipErr(p string, err error) {
	var s *errSkip
	if errors.As(err, &s) {
		d.skip(p, s.reason, s.detail)
		return
	}
	d.skip(p, ReasonMalformed, err.Error())
}
