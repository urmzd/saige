package turn

import "github.com/urmzd/humagen-sdk/orchestration/event"

// RepositoryContext carries repository files selected by the host for a turn.
// The host pins its digest before accepting a run and checks it on each
// attempt. Text stays untrusted and cannot change the definition or tools.
type RepositoryContext struct {
	Repository   string              `json:"repository"`
	Ref          string              `json:"ref"`
	Digest       string              `json:"digest"`
	Unavailable  bool                `json:"unavailable,omitempty"`
	Skipped      []event.ContextFile `json:"skipped,omitempty"`
	Instructions []RepositoryText    `json:"instructions,omitempty"`
	Scoped       []RepositoryText    `json:"scoped,omitempty"`
	Skills       []RepositorySkill   `json:"skills,omitempty"`
}

// RepositoryText is one selected instruction and its provenance.
type RepositoryText struct {
	Path   string   `json:"path"`
	Format string   `json:"format"`
	Hash   string   `json:"hash"`
	Bytes  int      `json:"bytes"`
	Scope  []string `json:"scope,omitempty"`
	Text   string   `json:"text"`
}

// RepositorySkill describes a repository skill that the host can load. The
// body stays in the host's pinned manifest.
type RepositorySkill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Hash        string `json:"hash"`
	Path        string `json:"path"`
	Format      string `json:"format"`
	Invocation  string `json:"invocation"`
}
