package tool_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	agenttypes "github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/rag/tool"
	"github.com/urmzd/humagen-sdk/rag/types"
)

// markerFor returns the approval markers for the named tool, or nil if the tool
// is not present or carries no markers.
func markerFor(tools []agenttypes.Tool, name string) []agenttypes.Marker {
	for _, tl := range tools {
		mt, ok := tl.(*agenttypes.MarkedTool)
		if !ok {
			continue
		}
		if mt.Definition().Name == name {
			return mt.Markers
		}
	}
	return nil
}

func hasTool(tools []agenttypes.Tool, name string) bool {
	for _, tl := range tools {
		if tl.Definition().Name == name {
			return true
		}
	}
	return false
}

func TestMutatingToolsCarryApprovalMarker(t *testing.T) {
	tools := tool.NewTools(&mockPipeline{})

	for _, name := range []string{"rag_update", "rag_delete"} {
		markers := markerFor(tools, name)
		if len(markers) == 0 {
			t.Fatalf("%s: expected at least one marker", name)
		}
		found := false
		for _, m := range markers {
			if m.Kind == "human_approval" {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s: expected a human_approval marker, got %+v", name, markers)
		}
	}

	// Read tools must NOT be gated.
	for _, name := range []string{"rag_search", "rag_lookup", "rag_reconstruct"} {
		if markerFor(tools, name) != nil {
			t.Fatalf("%s: read tool should not carry an approval marker", name)
		}
	}
}

func TestReadOnlyOmitsMutatingTools(t *testing.T) {
	tools := tool.NewTools(&mockPipeline{}, tool.ReadOnly())

	for _, name := range []string{"rag_update", "rag_delete"} {
		if hasTool(tools, name) {
			t.Fatalf("read-only mode must omit mutating tool %s", name)
		}
	}
	for _, name := range []string{"rag_search", "rag_lookup", "rag_reconstruct"} {
		if !hasTool(tools, name) {
			t.Fatalf("read-only mode must keep read tool %s", name)
		}
	}
}

type mockPipeline struct {
	searchResult      *types.SearchPipelineResult
	searchErr         error
	lookupResult      *types.SearchHit
	lookupErr         error
	deleteErr         error
	reconstructResult *types.Document
	reconstructErr    error
}

func (m *mockPipeline) Ingest(_ context.Context, _ *types.RawDocument) (*types.IngestResult, error) {
	return &types.IngestResult{DocumentUUID: "new-doc"}, nil
}
func (m *mockPipeline) Search(_ context.Context, _ string, _ ...types.SearchOption) (*types.SearchPipelineResult, error) {
	return m.searchResult, m.searchErr
}
func (m *mockPipeline) Lookup(_ context.Context, _ string) (*types.SearchHit, error) {
	return m.lookupResult, m.lookupErr
}
func (m *mockPipeline) Update(_ context.Context, _ string, _ *types.RawDocument) (*types.IngestResult, error) {
	return &types.IngestResult{DocumentUUID: "updated-doc"}, nil
}
func (m *mockPipeline) Delete(_ context.Context, _ string) error {
	return m.deleteErr
}
func (m *mockPipeline) Reconstruct(_ context.Context, _ string) (*types.Document, error) {
	return m.reconstructResult, m.reconstructErr
}
func (m *mockPipeline) Close(_ context.Context) error { return nil }

func TestSearchToolExecute(t *testing.T) {
	mp := &mockPipeline{
		searchResult: &types.SearchPipelineResult{
			Hits: []types.SearchHit{
				{
					Variant:    types.ContentVariant{UUID: "v1", ContentType: types.ContentText},
					Score:      0.95,
					Provenance: types.Provenance{DocumentUUID: "d1", SourceURI: "http://example.com"},
				},
			},
		},
	}

	tools := tool.NewTools(mp)
	searchTool := tools[0] // SearchTool is first

	result, err := searchTool.Execute(context.Background(), map[string]any{
		"query": "test query",
		"limit": float64(5),
	})
	if err != nil {
		t.Fatal(err)
	}

	var hits []map[string]any
	if err := json.Unmarshal([]byte(result), &hits); err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 {
		t.Fatalf("expected 1 hit, got %d", len(hits))
	}
	if hits[0]["variant_uuid"] != "v1" {
		t.Errorf("expected variant_uuid v1, got %v", hits[0]["variant_uuid"])
	}
}

func TestSearchToolMissingQuery(t *testing.T) {
	tools := tool.NewTools(&mockPipeline{})
	searchTool := tools[0]

	_, err := searchTool.Execute(context.Background(), map[string]any{})
	if err == nil {
		t.Fatal("expected error for missing query")
	}
}

func TestLookupToolExecute(t *testing.T) {
	mp := &mockPipeline{
		lookupResult: &types.SearchHit{
			Variant: types.ContentVariant{UUID: "v1", Text: "content"},
			Score:   1.0,
		},
	}

	tools := tool.NewTools(mp)
	lookupTool := tools[1]

	result, err := lookupTool.Execute(context.Background(), map[string]any{
		"variant_uuid": "v1",
	})
	if err != nil {
		t.Fatal(err)
	}

	if result == "" {
		t.Fatal("expected non-empty result")
	}
}

func TestLookupToolMissingUUID(t *testing.T) {
	tools := tool.NewTools(&mockPipeline{})
	lookupTool := tools[1]

	_, err := lookupTool.Execute(context.Background(), map[string]any{})
	if err == nil {
		t.Fatal("expected error for missing variant_uuid")
	}
}

func TestDeleteToolExecute(t *testing.T) {
	tools := tool.NewTools(&mockPipeline{})
	deleteTool := tools[3]

	result, err := deleteTool.Execute(context.Background(), map[string]any{
		"document_uuid": "d1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result != `{"status":"deleted"}` {
		t.Errorf("unexpected result: %s", result)
	}
}

func TestDeleteToolError(t *testing.T) {
	mp := &mockPipeline{deleteErr: fmt.Errorf("delete failed")}
	tools := tool.NewTools(mp)
	deleteTool := tools[3]

	_, err := deleteTool.Execute(context.Background(), map[string]any{
		"document_uuid": "d1",
	})
	if err == nil {
		t.Fatal("expected error from delete failure")
	}
}

func TestDeleteToolMissingUUID(t *testing.T) {
	tools := tool.NewTools(&mockPipeline{})
	deleteTool := tools[3]

	_, err := deleteTool.Execute(context.Background(), map[string]any{})
	if err == nil {
		t.Fatal("expected error for missing document_uuid")
	}
}

func TestReconstructToolExecute(t *testing.T) {
	mp := &mockPipeline{
		reconstructResult: &types.Document{UUID: "d1", Title: "Test"},
	}
	tools := tool.NewTools(mp)
	reconstructTool := tools[4]

	result, err := reconstructTool.Execute(context.Background(), map[string]any{
		"document_uuid": "d1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result == "" {
		t.Fatal("expected non-empty result")
	}
}

func TestToolDefinitions(t *testing.T) {
	tools := tool.NewTools(&mockPipeline{})

	expectedNames := []string{"rag_search", "rag_lookup", "rag_update", "rag_delete", "rag_reconstruct"}
	if len(tools) != len(expectedNames) {
		t.Fatalf("expected %d tools, got %d", len(expectedNames), len(tools))
	}

	for i, tool := range tools {
		def := tool.Definition()
		if def.Name != expectedNames[i] {
			t.Errorf("tool %d: expected name %q, got %q", i, expectedNames[i], def.Name)
		}
		if def.Description == "" {
			t.Errorf("tool %d (%s): missing description", i, def.Name)
		}
	}
}

func TestToolsDeclareCapability(t *testing.T) {
	want := map[string]agenttypes.ToolCapability{
		"rag_search":      agenttypes.ToolCapabilityRead,
		"rag_lookup":      agenttypes.ToolCapabilityRead,
		"rag_reconstruct": agenttypes.ToolCapabilityRead,
		"rag_update":      agenttypes.ToolCapabilityWrite,
		"rag_delete":      agenttypes.ToolCapabilityDestructive,
	}
	tools := tool.NewTools(&mockPipeline{})
	if len(tools) != len(want) {
		t.Fatalf("tools = %d, want %d", len(tools), len(want))
	}
	for _, tl := range tools {
		def := tl.Definition()
		if def.Capability != want[def.Name] {
			t.Errorf("%s capability = %q, want %q", def.Name, def.Capability, want[def.Name])
		}
	}
}
