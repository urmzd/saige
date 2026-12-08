package bind

import (
	"context"
	"fmt"
	"slices"

	"github.com/urmzd/humagen-sdk/agent/definition"
	"github.com/urmzd/humagen-sdk/agent/mcp"
	"github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/tools"
)

// bindTools adds the definition's registry tools, harness groups and MCP
// servers to p. Each agent gets its own harness toolset and its own MCP
// pool, closed with the Bound.
func bindTools(ctx context.Context, env *Env, d *definition.Definition, p *parts, unmark func(types.Tool) types.Tool, b *Bound, mcpGate *types.ToolGate) error {
	spec := d.Tools
	for _, name := range spec.Registry {
		if env.Tools == nil {
			return fmt.Errorf("%w: agent %s names tool %q, but the host provides no registry tools", ErrUnsupported, d.Name, name)
		}
		t, ok := env.Tools.Get(name)
		if !ok {
			return fmt.Errorf("%w: agent %s names tool %q, which the host does not provide (available: %v)", ErrUnsupported, d.Name, name, toolNames(env.Tools))
		}
		p.tools = append(p.tools, unmark(t))
	}

	if len(spec.Harness) > 0 {
		opts := env.Harness
		if opts.Root == "" {
			return fmt.Errorf("%w: agent %s uses harness tools, but the host gives them no workspace root", ErrUnsupported, d.Name)
		}
		opts.Groups = nil
		for _, g := range spec.Harness {
			opts.Groups = append(opts.Groups, tools.Group(g))
		}
		set, err := tools.Harness(ctx, opts)
		if err != nil {
			return fmt.Errorf("agent %s: harness: %w", d.Name, err)
		}
		for _, t := range set.Tools {
			p.tools = append(p.tools, unmark(t))
		}
		p.workspace = set.Workspace
	}

	if len(spec.MCP) > 0 {
		pool := mcp.NewPool()
		b.closers = append(b.closers, pool.Close)
		var clients []namedClient
		for _, ref := range spec.MCP {
			server, err := resolveMCPServer(d.Name, ref, env.MCPServers)
			if err != nil {
				return err
			}
			c, err := pool.Add(ctx, server)
			if err != nil {
				return fmt.Errorf("agent %s: MCP server %s: %w", d.Name, ref.Server, err)
			}
			clients = append(clients, namedClient{ref.Server, c})
		}
		reg := types.NewToolRegistry()
		if _, err := pool.RegisterAll(ctx, reg); err != nil {
			return fmt.Errorf("agent %s: MCP tools: %w", d.Name, err)
		}
		for _, t := range reg.All() {
			p.tools = append(p.tools, unmark(t))
		}
		*mcpGate = pool.Gate()
		// tools.discover may hold back a whole server, by the name the
		// definition gives it, so remember which server each tool came from.
		p.mcpServer = map[string]string{}
		for _, nc := range clients {
			list, err := nc.client.Tools(ctx)
			if err != nil {
				return fmt.Errorf("agent %s: MCP tools of %s: %w", d.Name, nc.name, err)
			}
			for _, t := range list {
				p.mcpServer[t.Definition().Name] = nc.name
			}
		}
	}
	p.hold = slices.Clone(spec.Discover)
	return nil
}

// CheckMCPServers checks the host's MCP bindings without connecting.
func CheckMCPServers(d *definition.Definition, servers map[string]mcp.ServerSpec) error {
	if d.Tools != nil {
		for _, ref := range d.Tools.MCP {
			if _, err := resolveMCPServer(d.Name, ref, servers); err != nil {
				return err
			}
		}
	}
	return nil
}

func resolveMCPServer(agent string, ref definition.MCPRef, servers map[string]mcp.ServerSpec) (mcp.ServerSpec, error) {
	server, ok := servers[ref.Server]
	if !ok {
		return server, fmt.Errorf("%w: agent %s names MCP server %q, which the host does not configure", ErrUnsupported, agent, ref.Server)
	}
	if len(ref.Allow) == 0 {
		return server, nil
	}
	for _, name := range ref.Allow {
		if len(server.AllowedTools) > 0 && !slices.Contains(server.AllowedTools, name) {
			return server, fmt.Errorf("%w: agent %s allows %s from MCP server %s, which the host's configuration does not import",
				ErrUnsupported, agent, name, ref.Server)
		}
	}
	server.AllowedTools = slices.Clone(ref.Allow)
	return server, nil
}

// namedClient is an MCP client under the name tools.mcp gives its server.
type namedClient struct {
	name   string
	client *mcp.Client
}

func toolNames(r *types.ToolRegistry) []string {
	var out []string
	for _, d := range r.Definitions() {
		out = append(out, d.Name)
	}
	slices.Sort(out)
	return out
}
