package research

import (
	"context"
	"fmt"

	"github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/rag/knowledge/graph"
	kgtypes "github.com/urmzd/humagen-sdk/rag/knowledge/types"
)

// GetGraphTool implements types.Tool for knowledge graph visualization.
type GetGraphTool struct {
	graph kgtypes.Graph
}

// NewGetGraphTool returns a tool that reads a node and its neighbors from g.
func NewGetGraphTool(g kgtypes.Graph) *GetGraphTool {
	return &GetGraphTool{graph: g}
}

// Definition implements types.Tool.
func (t *GetGraphTool) Definition() types.ToolDef {
	return types.ToolDef{
		Name:        "get_knowledge_graph",
		Capability:  types.ToolCapabilityRead,
		Description: "Get the knowledge graph structure showing all entities and their relationships. Returns a readable summary of how stored knowledge is connected.",
		Parameters: types.ParameterSchema{
			Type: types.SchemaObject,
			Properties: map[string]types.PropertyDef{
				"limit": {Type: types.SchemaNumber, Description: "Max edges to return (default 100)"},
			},
		},
	}
}

// Execute implements types.Tool.
func (t *GetGraphTool) Execute(ctx context.Context, args map[string]any) (string, error) {
	limit := int64(100)
	if l, ok := args["limit"].(float64); ok && l > 0 {
		limit = int64(l)
	}

	data, err := t.graph.GetGraph(ctx, limit)
	if err != nil {
		return "", fmt.Errorf("get_knowledge_graph: %w", err)
	}

	text := graph.ToText(data)
	if text == "" {
		return "Knowledge graph is empty.", nil
	}
	return text, nil
}
