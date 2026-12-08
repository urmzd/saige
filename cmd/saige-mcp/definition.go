package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	agentsdk "github.com/urmzd/humagen-sdk/agent"
	"github.com/urmzd/humagen-sdk/agent/definition"
	"github.com/urmzd/humagen-sdk/agent/definition/bind"
	"github.com/urmzd/humagen-sdk/agent/provider/catalog"
	"github.com/urmzd/humagen-sdk/agent/provider/preset"
	"github.com/urmzd/humagen-sdk/agent/skills"
	agenttypes "github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/cmd/internal/agenthost"
	"github.com/urmzd/humagen-sdk/tools"
)

// definitionFlags are what --agent needs to run a definition.
type definitionFlags struct {
	agentFlags
	// dir holds the definitions; root confines their harness tools.
	dir, root string
	// readOnly is the host policy; definitions cannot override it.
	readOnly bool
	// set names the flags given on the command line, so a definition's
	// own values apply unless one overrides them.
	set map[string]bool
}

// newDefinitionTool publishes the definition --agent names as the agent
// tool. ok is false when no definition in the directory has that name, so
// --agent falls back to a preset or provider/model. The definition's tools
// come from its own declaration: harness groups under --root, and registry
// tools from the packs this server exposes.
func newDefinitionTool(ctx context.Context, f definitionFlags, packs *agenttypes.ToolRegistry) (at agentTool, ok bool, err error) {
	if f.set["agent-system"] {
		return agentTool{}, false, errors.New("--agent-system cannot be combined with an agent definition, which declares its own system prompt")
	}
	cat := catalog.Default()
	if f.catalog != "" {
		if cat, err = catalog.LoadFile(f.catalog); err != nil {
			return agentTool{}, false, err
		}
	}
	home, _ := os.UserHomeDir()
	sk, err := newSkillCatalog(ctx, f.root, home)
	if err != nil {
		return agentTool{}, false, err
	}
	reg := definition.NewRegistry(definition.DirSource(f.dir), definition.Checks{Model: bind.ModelCheck(cat), Skill: bind.SkillCheck(sk)})
	if _, err := reg.Load(ctx); err != nil {
		return agentTool{}, false, fmt.Errorf("--agents-dir %s: %w", f.dir, err)
	}
	res, err := reg.Resolve(f.ref)
	if errors.Is(err, definition.ErrNotFound) {
		return agentTool{}, false, nil
	}
	if err != nil {
		return agentTool{}, false, fmt.Errorf("--agent %s: %w", f.ref, err)
	}
	if f.readOnly {
		if err := rejectMutatingHarness(res); err != nil {
			return agentTool{}, false, err
		}
	}
	env := bind.Env{Catalog: cat, PresetOptions: preset.Options{}, Harness: tools.HarnessOptions{Root: f.root}, Skills: sk}
	if f.readOnly {
		env.ToolGate = readOnlyToolGate()
	}
	if len(packs.Definitions()) > 0 {
		env.Tools = packs
	}
	var opts []agentsdk.Option
	if f.set["agent-max-iter"] {
		opts = append(opts, agentsdk.WithMaxIter(f.maxIter))
	}
	var schema *agenttypes.ParameterSchema
	if f.schemaFile != "" {
		if schema, err = loadSchema(f.schemaFile); err != nil {
			return agentTool{}, false, err
		}
		opts = append(opts, agentsdk.WithResponseSchema(schema))
	}
	// Bind once now, so a definition this server cannot run fails at start.
	first, err := bind.Bind(ctx, res, env)
	if err != nil {
		return agentTool{}, false, fmt.Errorf("--agent %s: %w", f.ref, err)
	}
	gated := boundGated(first)
	_ = first.Close(ctx)

	at = agentTool{name: f.name, description: f.description, schema: schema, timeout: f.timeout, gated: gated,
		// Each call binds the resolution pinned at start, so calls share no
		// tools, scratch workspace or budget.
		newSession: func(ctx context.Context) (agenthost.Agent, error) {
			b, err := bind.Bind(ctx, res, env)
			if err != nil {
				return agenthost.Agent{}, err
			}
			return agenthost.FromBound(b, opts...)
		},
	}
	if !f.set["agent-tool"] {
		at.name = res.Name
	}
	if !f.set["agent-description"] {
		at.description = res.Description
		if at.description == "" {
			at.description = "Hand a task to the " + res.Name + " agent, which works on it with its own tools and returns the final answer."
		}
	}
	if _, clash := packs.Get(at.name); clash {
		return agentTool{}, false, fmt.Errorf("agent tool %q collides with a pack tool; set --agent-tool", at.name)
	}
	return at, true, nil
}

// rejectMutatingHarness makes an incompatible definition fail at startup
// instead of silently changing the toolset it declares. The host gate below
// remains necessary for write-capable registry tools and scratch_write.
func rejectMutatingHarness(res *definition.Resolved) error {
	if res.Tools != nil {
		for _, group := range res.Tools.Harness {
			if group == string(tools.GroupWrite) || group == string(tools.GroupExec) {
				return fmt.Errorf("--read-only: agent %s requests mutating harness group %q", res.Name, group)
			}
		}
	}
	for _, sub := range res.Subagents {
		if err := rejectMutatingHarness(sub.Agent); err != nil {
			return err
		}
	}
	return nil
}

// readOnlyToolGate is the host's immutable last word on every definition
// tool call. Unknown tools fail closed because their effects are not proven
// read-only; definition approval rules cannot weaken a denial when composed.
func readOnlyToolGate() agenttypes.ToolGate {
	return agenttypes.GateFunc(func(_ context.Context, def agenttypes.ToolDef, _ map[string]any) agenttypes.GateDecision {
		class := def.Capability.Effective()
		if class == agenttypes.ToolCapabilityRead {
			return agenttypes.Allow()
		}
		return agenttypes.Deny(fmt.Sprintf("tool %s is %s and denied by --read-only", def.Name, class))
	})
}

func newSkillCatalog(ctx context.Context, projectDir, homeDir string) (*skills.Catalog, error) {
	return skills.NewCatalog(ctx, skills.StandardSources(projectDir, homeDir, skills.Untrusted()))
}

// boundGated reports whether a bound agent may stop for an approval: a tool
// with a marker, an approval gate, or sub-agents whose calls may ask.
func boundGated(b *bind.Bound) bool {
	if _, open := b.Config.ToolGate.(agenttypes.AllowAllGate); !open || len(b.Config.SubAgents) > 0 {
		return true
	}
	return b.Config.Tools != nil && anyGated(b.Config.Tools)
}
