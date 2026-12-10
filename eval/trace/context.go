package evaltrace

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/urmzd/humagen-sdk/orchestration/turn/native"
	ragtypes "github.com/urmzd/humagen-sdk/rag/types"
)

// recordedRetriever has no store or network dependency. Even an empty result
// is replayed exactly, instead of falling through to a live source.
type recordedRetriever struct{ snapshot Retrieval }

func (r recordedRetriever) Retrieve(_ context.Context, query string) (*ragtypes.AssembledContext, error) {
	if query != r.snapshot.Input {
		return nil, fmt.Errorf("recorded retrieval input changed")
	}
	if err := r.snapshot.Validate(); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(r.snapshot)
	if err != nil {
		return nil, err
	}
	var out ragtypes.AssembledContext
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ReplayRetrieval binds the case to its recorded sources and prompt.
// Trace.Runtime serves the same recording on its own, so a caller may hand
// the returned retriever on to it without retrieving twice.
func (c Case) ReplayRetrieval(sources []native.Source) (native.Retriever, []native.Source, error) {
	if c.Trace == nil || c.Trace.Retrieval == nil {
		if len(sources) > 0 {
			return nil, nil, fmt.Errorf("recorded retrieval context is required")
		}
		return nil, sources, nil
	}
	if err := c.Trace.Retrieval.Validate(); err != nil {
		return nil, nil, err
	}
	if c.Trace.Retrieval.Input != c.Input {
		return nil, nil, fmt.Errorf("recorded retrieval input changed")
	}
	return c.Trace.retrieval(sources)
}

// retrieval returns the recorded retriever and every recorded source, after
// checking that each source a definition names has recorded context. A
// trace without a recording retrieves nothing and admits no source.
func (t Trace) retrieval(sources []native.Source) (native.Retriever, []native.Source, error) {
	if t.Retrieval == nil {
		if len(sources) > 0 {
			return nil, nil, fmt.Errorf("recorded retrieval context is required")
		}
		return nil, nil, nil
	}
	r := *t.Retrieval.clone()
	if err := r.Validate(); err != nil {
		return nil, nil, err
	}
	for _, src := range sources {
		if !slices.Contains(r.Sources, src.Name) {
			return nil, nil, fmt.Errorf("no recorded context for source %s", src.Name)
		}
	}
	// Include sources inherited from the original project as well as those
	// declared by the definition. Native retrieval is invoked only with sources.
	selected := make([]native.Source, 0, len(r.Sources))
	for _, name := range r.Sources {
		selected = append(selected, native.Source{Name: name})
	}
	return recordedRetriever{snapshot: r}, selected, nil
}
