package projectcontext

import (
	"path"
	"sort"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
)

// Select returns the instructions that apply to work on paths, root first
// and nearest last, so a nearer file takes precedence when read in order.
// Repository-scoped instructions always apply. A directory-scoped one
// applies when a path is under its directory, and a glob-scoped one when a
// path matches one of its globs. With no paths, only repository-scoped
// instructions apply.
func (m Manifest) Select(paths []string) []Instruction {
	clean := make([]string, 0, len(paths))
	for _, p := range paths {
		p = path.Clean(strings.TrimPrefix(p, "/"))
		if p != "." && p != ".." && !strings.HasPrefix(p, "../") {
			clean = append(clean, p)
		}
	}
	var out []Instruction
	for _, in := range m.Instructions {
		if applies(in.Scope, clean) {
			out = append(out, in)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return scopeDepth(out[i].Scope) < scopeDepth(out[j].Scope) })
	return out
}

func applies(s Scope, paths []string) bool {
	switch s.Kind {
	case ScopeRepository:
		return true
	case ScopeDirectory:
		for _, p := range paths {
			if strings.HasPrefix(p, s.Dir+"/") {
				return true
			}
		}
	case ScopeGlobs:
		for _, p := range paths {
			for _, g := range s.Globs {
				if ok, _ := doublestar.Match(g, p); ok {
					return true
				}
			}
		}
	}
	return false
}

// scopeDepth orders scopes from the root down: a directory by its depth,
// globs by the depth of their fixed prefix, after a directory at that depth.
func scopeDepth(s Scope) int {
	switch s.Kind {
	case ScopeDirectory:
		return 2 * depth(s.Dir)
	case ScopeGlobs:
		min := -1
		for _, g := range s.Globs {
			base, _ := doublestar.SplitPattern(g)
			if d := depth(base); min < 0 || d < min {
				min = d
			}
		}
		return 2*min + 1
	}
	return 0
}
