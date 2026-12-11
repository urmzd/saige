package native

import (
	"context"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/bmatcuk/doublestar/v4"
	sdkagent "github.com/urmzd/humagen-sdk/agent"
	types "github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/orchestration/event"
	"github.com/urmzd/humagen-sdk/orchestration/turn"
)

type scopedLoad struct {
	suffix string
	record event.ContextLoaded
}

type scopedGuidance struct {
	repo *turn.RepositoryContext

	mu        sync.Mutex
	used      int
	delivered []string
	loads     map[string]scopedLoad
}

func newScopedGuidance(t Turn, given int) *scopedGuidance {
	if t.Repository == nil || t.Repository.Unavailable || len(t.Repository.Scoped) == 0 {
		return nil
	}
	s := &scopedGuidance{repo: t.Repository, used: given, loads: make(map[string]scopedLoad)}
	if t.Resume != nil {
		s.used = max(s.used, t.Resume.RepositoryRunes)
		s.delivered = slices.Clone(t.Resume.RepositoryFiles)
	}
	return s
}

func (s *scopedGuidance) hooks() sdkagent.Hooks {
	return sdkagent.Hooks{AfterTool: func(_ context.Context, e *sdkagent.AfterToolEvent) error {
		file := localFileArgument(e.Call)
		if file == "" || e.Error != "" || len(e.Parts) != 0 {
			return nil
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		var matches []turn.RepositoryText
		for _, in := range s.repo.Scoped {
			if slices.Contains(s.delivered, in.Path) || !matchesRepositoryPath(in.Scope, file) {
				continue
			}
			matches = append(matches, in)
			s.delivered = append(s.delivered, in.Path)
		}
		if len(matches) == 0 {
			return nil
		}
		scoped := *s.repo
		scoped.Instructions = matches
		scoped.Skills = nil
		scoped.Skipped = nil
		block, record, used := repositoryGuidance(&scoped, max(0, maxRepositoryRunes-s.used))
		s.used += used
		load := scopedLoad{record: record}
		if used != 0 {
			load.suffix = "\n\n" + block
			e.Result += load.suffix
		}
		s.loads[e.Call.ID] = load
		return nil
	}}
}

// result removes the model-only appended text from the emitted tool result.
func (s *scopedGuidance) result(tool types.ToolExecEndDelta) (types.ToolExecEndDelta, event.ContextLoaded, bool) {
	if s == nil {
		return tool, event.ContextLoaded{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	load, ok := s.loads[tool.ToolCallID]
	if !ok {
		return tool, event.ContextLoaded{}, false
	}
	delete(s.loads, tool.ToolCallID)
	tool.Result = strings.TrimSuffix(tool.Result, load.suffix)
	return tool, load.record, true
}

// localFileArgument recognizes the native workspace tools with a path
// argument. It does not apply one repository's rules to connector reads.
func localFileArgument(call types.ToolCallPart) string {
	switch call.Name {
	case "read", "write", "edit", "list", "glob", "grep":
		arg, _ := call.Arguments["path"].(string)
		file := path.Clean(arg)
		if file != "." && file != ".." && !path.IsAbs(file) && !strings.HasPrefix(file, "../") {
			return file
		}
	}
	return ""
}

func matchesRepositoryPath(globs []string, file string) bool {
	for _, glob := range globs {
		if ok, _ := doublestar.Match(glob, file); ok {
			return true
		}
	}
	return false
}
