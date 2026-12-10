package evaltrace

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
)

// Retrieval is the exact context given to a model, including a recorded empty
// result. Sources and blocks are retained data; replay never dereferences them.
type Retrieval struct {
	Input   string         `json:"input"`
	Query   string         `json:"query"`
	Sources []string       `json:"sources"`
	Prompt  string         `json:"prompt"`
	Blocks  []ContextBlock `json:"blocks"`
	Digest  string         `json:"digest"`
}

// ContextBlock is a passage and its citation in the recorded prompt.
type ContextBlock struct {
	Text       string     `json:"text"`
	Citation   string     `json:"citation"`
	Provenance Provenance `json:"provenance"`
}

// Provenance locates a passage in the source used for retrieval.
type Provenance struct {
	DocumentUUID   string `json:"document_uuid,omitempty"`
	DocumentTitle  string `json:"document_title,omitempty"`
	SourceURI      string `json:"source_uri,omitempty"`
	SectionUUID    string `json:"section_uuid,omitempty"`
	SectionHeading string `json:"section_heading,omitempty"`
	SectionIndex   int    `json:"section_index,omitempty"`
}

// Seal binds the complete snapshot, including its case input and source set.
func (r Retrieval) Seal() Retrieval {
	r.Sources, r.Blocks = slices.Clone(r.Sources), slices.Clone(r.Blocks)
	r.Digest = ""
	raw, _ := json.Marshal(r)
	r.Digest = fmt.Sprintf("%x", sha256.Sum256(raw))
	return r
}

// clone returns an independent copy of r, or nil.
func (r *Retrieval) clone() *Retrieval {
	if r == nil {
		return nil
	}
	c := *r
	c.Sources, c.Blocks = slices.Clone(r.Sources), slices.Clone(r.Blocks)
	return &c
}

// Validate checks the snapshot digest, source names and size limits.
func (r Retrieval) Validate() error {
	raw, _ := json.Marshal(r)
	if len(r.Sources) == 0 || len(r.Sources) > 64 || len(r.Blocks) > 64 || len(raw) > 512000 || r.Digest == "" || r.Seal().Digest != r.Digest {
		return fmt.Errorf("%w: malformed or changed retrieval snapshot", ErrInvalid)
	}
	seen := map[string]bool{}
	for _, name := range r.Sources {
		if name == "" || len(name) > 256 || seen[name] {
			return fmt.Errorf("%w: invalid recorded source", ErrInvalid)
		}
		seen[name] = true
	}
	return nil
}
