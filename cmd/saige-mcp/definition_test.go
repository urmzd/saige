package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	agentsdk "github.com/urmzd/humagen-sdk/agent"
	"github.com/urmzd/humagen-sdk/agent/agenttest"
	agenttypes "github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/internal/must"
)

func writeDefinition(t *testing.T, dir, name, extra string) {
	t.Helper()
	body := "---\napiVersion: saige/v1\nname: " + name + "\nversion: 1.0.0\ndescription: The " + name + " agent.\n" +
		"model: anthropic/claude-haiku-5-5\n" + extra + "---\nYou are " + name + ".\n"
	if err := os.WriteFile(filepath.Join(dir, name+".agent.md"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestDefinitionSkillCatalogTreatsProjectAsUntrusted(t *testing.T) {
	home, project := t.TempDir(), t.TempDir()
	projectSource := filepath.Join(project, ".agents", "skills")
	homeSource := filepath.Join(home, ".agents", "skills")
	writeSkill := func(root, name, description string) {
		t.Helper()
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		body := "---\nname: " + name + "\ndescription: " + description + "\n---\nInstructions.\n"
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeSkill(projectSource, "shared", "Project replacement.")
	writeSkill(projectSource, "project-only", "Project-only skill.")
	writeSkill(homeSource, "shared", "Trusted home skill.")

	cat, err := newSkillCatalog(context.Background(), project, home)
	if err != nil {
		t.Fatal(err)
	}
	shared, err := cat.Load(context.Background(), "", "shared")
	if err != nil || shared.Source != homeSource || !shared.Trusted {
		t.Fatalf("shared = %+v, %v; want trusted home skill", shared.SkillMeta, err)
	}
	projectOnly, err := cat.Load(context.Background(), "", "project-only")
	if err != nil || projectOnly.Source != projectSource || projectOnly.Trusted {
		t.Fatalf("project-only = %+v, %v; want untrusted project skill", projectOnly.SkillMeta, err)
	}
	if shadowed := cat.Shadowed(); len(shadowed) != 1 || shadowed[0].Source != projectSource {
		t.Fatalf("shadowed = %+v; want project replacement", shadowed)
	}
}

func TestDefinitionTool(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "test-key")
	dir := t.TempDir()
	writeDefinition(t, dir, "searcher", "tools:\n  registry: [kg_search]\n")
	writeDefinition(t, dir, "editor", "tools:\n  harness: [write]\n")
	writeDefinition(t, dir, "executor", "tools:\n  harness: [exec]\n")
	writeDefinition(t, dir, "lead", "subagents: [editor]\n")
	packs := agenttypes.NewToolRegistry(&agenttest.MockTool{Def: agenttypes.ToolDef{Name: "kg_search", Capability: agenttypes.ToolCapabilityRead}})
	flags := func(ref string, set ...string) definitionFlags {
		f := definitionFlags{agentFlags: agentFlags{ref: ref, name: defaultAgentTool}, dir: dir, root: t.TempDir(), set: map[string]bool{}}
		for _, s := range set {
			f.set[s] = true
		}
		return f
	}

	at, ok, err := newDefinitionTool(context.Background(), flags("searcher"), packs)
	if err != nil || !ok {
		t.Fatalf("got %v %v", ok, err)
	}
	if at.name != "searcher" || at.description != "The searcher agent." || at.gated || at.newSession == nil {
		t.Fatalf("tool %+v", at)
	}
	ag, err := at.newSession(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if info := ag.Agent.Info(); info.Name != "searcher" || len(info.Tools) != 1 || info.Tools[0] != "kg_search" {
		t.Fatalf("agent %+v", info)
	}
	ag.Release()

	// Writes carry markers, so the tool is published as gated.
	at, _, err = newDefinitionTool(context.Background(), flags("editor@^1"), packs)
	if err != nil || !at.gated {
		t.Fatalf("editor: %+v %v", at, err)
	}

	// The host policy is installed even for a definition whose declared
	// tools are read-only, while write and exec declarations fail explicitly.
	ro := flags("searcher")
	ro.readOnly = true
	at, ok, err = newDefinitionTool(context.Background(), ro, packs)
	if err != nil || !ok || !at.gated {
		t.Fatalf("read-only searcher: %+v %v %v", at, ok, err)
	}
	ag, err = at.newSession(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if info := ag.Agent.Info(); len(info.Tools) != 1 || info.Tools[0] != "kg_search" {
		t.Fatalf("read-only agent %+v", info)
	}
	ag.Release()
	for _, ref := range []string{"editor", "executor", "lead"} {
		ro = flags(ref)
		ro.readOnly = true
		if _, _, err := newDefinitionTool(context.Background(), ro, packs); err == nil || !strings.Contains(err.Error(), "--read-only") {
			t.Errorf("%s: got %v, want a read-only harness error", ref, err)
		}
	}

	// Explicit flags win; an unknown name falls back to a preset.
	f := flags("searcher", "agent-tool", "agent-description")
	f.name, f.description = "lookup", "Look things up."
	if at, _, _ = newDefinitionTool(context.Background(), f, packs); at.name != "lookup" || at.description != "Look things up." {
		t.Fatalf("flags ignored: %+v", at)
	}
	if _, ok, err := newDefinitionTool(context.Background(), flags("anthropic"), packs); ok || err != nil {
		t.Fatalf("a preset name was taken for a definition: %v %v", ok, err)
	}
	if _, _, err := newDefinitionTool(context.Background(), flags("searcher", "agent-system"), packs); err == nil {
		t.Fatal("--agent-system was combined with a definition")
	}
	clash := agenttypes.NewToolRegistry(&agenttest.MockTool{Def: agenttypes.ToolDef{Name: "searcher"}}, &agenttest.MockTool{Def: agenttypes.ToolDef{Name: "kg_search"}})
	if _, _, err := newDefinitionTool(context.Background(), flags("searcher"), clash); err == nil || !strings.Contains(err.Error(), "collides") {
		t.Fatalf("got %v", err)
	}
	writeDefinition(t, dir, "broken", "tools:\n  registry: [nowhere]\n")
	if _, _, err := newDefinitionTool(context.Background(), flags("broken"), packs); err == nil || !strings.Contains(err.Error(), "nowhere") {
		t.Fatalf("got %v", err)
	}
}

func TestReadOnlyToolGate(t *testing.T) {
	// AllowAllGate represents a definition policy that explicitly allows the
	// call: the host denial must remain the more restrictive outcome.
	gate := agenttypes.Gates(readOnlyToolGate(), agenttypes.AllowAllGate{})
	for _, tt := range []struct {
		name string
		cap  agenttypes.ToolCapability
		want agenttypes.GateOutcome
	}{
		{"read", agenttypes.ToolCapabilityRead, agenttypes.GateAllow},
		{"write", agenttypes.ToolCapabilityWrite, agenttypes.GateDeny},
		{"execute", agenttypes.ToolCapabilityDestructive, agenttypes.GateDeny},
		{"unknown", agenttypes.ToolCapabilityUnknown, agenttypes.GateDeny},
	} {
		got := gate.Check(context.Background(), agenttypes.ToolDef{Name: tt.name, Capability: tt.cap}, nil)
		if got.Outcome != tt.want {
			t.Errorf("%s: got %v, want %v", tt.name, got.Outcome, tt.want)
		}
		if tt.want == agenttypes.GateDeny && !strings.Contains(got.Reason, "--read-only") {
			t.Errorf("%s: denial reason %q", tt.name, got.Reason)
		}
	}
}

// TestAgentToolBindsPerCall checks that a definition-backed agent tool binds
// for each call and releases the binding afterwards.
func TestAgentToolBindsPerCall(t *testing.T) {
	var binds, releases atomic.Int32
	p := &agenttest.ScriptedProvider{Responses: [][]agenttypes.Delta{agenttest.TextResponse("one"), agenttest.TextResponse("two")}}
	at := agentTool{name: defaultAgentTool, description: "test", newBound: func(context.Context) (*agentsdk.Agent, func(), error) {
		binds.Add(1)
		return must.Get(agentsdk.New(agentsdk.Config{Name: "t", Provider: p})), func() { releases.Add(1) }, nil
	}}
	cs := agentSession(t, bridge{approval: approvalElicit}, at, nil)
	for _, want := range []string{"one", "two"} {
		res := callAgent(t, cs, "go")
		if text := res.Content[0].(*mcp.TextContent).Text; text != want {
			t.Fatalf("got %q, want %q", text, want)
		}
	}
	if binds.Load() != 2 || releases.Load() != 2 {
		t.Fatalf("binds %d releases %d", binds.Load(), releases.Load())
	}
}
