package research

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/urmzd/humagen-sdk/agent/types"
	kgtypes "github.com/urmzd/humagen-sdk/rag/knowledge/types"
)

// SearchKnowledgeTool implements types.Tool for knowledge graph search.
type SearchKnowledgeTool struct {
	graph   kgtypes.Graph
	groupID string
}

// NewSearchKnowledgeTool returns a tool that searches graph.
func NewSearchKnowledgeTool(graph kgtypes.Graph) *SearchKnowledgeTool {
	return &SearchKnowledgeTool{graph: graph}
}

// WithGroupID limits the tool to one graph group.
func (t *SearchKnowledgeTool) WithGroupID(id string) *SearchKnowledgeTool {
	return &SearchKnowledgeTool{graph: t.graph, groupID: id}
}

// Definition implements types.Tool.
func (t *SearchKnowledgeTool) Definition() types.ToolDef {
	return types.ToolDef{
		Name:        "search_knowledge",
		Capability:  types.ToolCapabilityRead,
		Description: "Search the knowledge graph for previously stored facts and entities. Returns up to 10 relevant facts.",
		Parameters: types.ParameterSchema{
			Type:     types.SchemaObject,
			Required: []string{argQuery},
			Properties: map[string]types.PropertyDef{
				argQuery: {Type: types.SchemaString, Description: "The search query for knowledge retrieval"},
			},
		},
	}
}

// Execute implements types.Tool.
func (t *SearchKnowledgeTool) Execute(ctx context.Context, args map[string]any) (string, error) {
	query, _ := args[argQuery].(string)
	if query == "" {
		return "", fmt.Errorf("search_knowledge: query is required")
	}

	opts := []kgtypes.SearchOption{kgtypes.WithLimit(10)}
	if t.groupID != "" {
		opts = append(opts, kgtypes.WithGroupID(t.groupID))
	}

	// A partial failure still carries usable results: surface them rather
	// than failing the tool call.
	resp, err := t.graph.SearchFacts(ctx, query, opts...)
	if err != nil && !errors.Is(err, kgtypes.ErrPartialSearch) {
		return "", err
	}

	var b strings.Builder
	for _, f := range resp.Facts {
		fmt.Fprintf(&b, "- %s -> %s: %s\n", f.SourceNode.Name, f.TargetNode.Name, f.FactText)
	}

	if b.Len() == 0 {
		return "No relevant knowledge found.", nil
	}
	return b.String(), nil
}
