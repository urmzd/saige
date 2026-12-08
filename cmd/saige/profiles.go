package main

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/urmzd/humagen-sdk/agent/definition"
	"github.com/urmzd/humagen-sdk/agent/definition/bind"
	"github.com/urmzd/humagen-sdk/agent/mcp"
	"github.com/urmzd/humagen-sdk/agent/tui"
	"github.com/urmzd/humagen-sdk/tools"
	"github.com/urmzd/humagen-sdk/tools/exec"
)

func newProfileCmd(ctx context.Context) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "profile",
		Short: "Validate and run harness profiles",
	}
	cmd.AddCommand(newProfileValidateCmd(ctx), newProfileRunCmd(ctx))
	return cmd
}

func newProfileValidateCmd(ctx context.Context) *cobra.Command {
	return &cobra.Command{
		Use:   "validate FILE",
		Short: "Check a <profile>.saige.yml file without starting a run",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, _, err := loadCLIProfile(args[0])
			if err != nil {
				return invalidInput(err)
			}
			cf := persistentFlagVars
			reg, _, err := loadAgents(ctx, cf)
			if err != nil {
				return err
			}
			servers, err := configuredMCPServers()
			if err != nil {
				return invalidInput(err)
			}
			resolved, _, err := resolveCLIProfile(p, reg, servers)
			if err != nil {
				return invalidInput(err)
			}
			return printProfile(cmd.OutOrStdout(), p, resolved, cf.isJSON())
		},
	}
}

func newProfileRunCmd(ctx context.Context) *cobra.Command {
	var trace bool
	cmd := &cobra.Command{
		Use:   "run FILE ENTRYPOINT [question]",
		Short: "Run a named entry point of a harness profile",
		Args:  cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, harness, err := loadCLIProfile(args[0])
			if err != nil {
				return invalidInput(err)
			}
			entry, ok := p.Entrypoints[args[1]]
			if !ok {
				return invalidInput(fmt.Errorf("profile %s has no entry point %q", p.Name, args[1]))
			}
			question := strings.Join(args[2:], " ")
			if question == "" {
				question = readStdin()
			}
			if strings.TrimSpace(question) == "" {
				return invalidInput(fmt.Errorf("provide a question as an argument or on stdin"))
			}
			cf := persistentFlagVars
			// The profile pins agent model references. Use the definition or
			// catalog to change them, so the trace identifies what was run.
			for _, flag := range []string{traceModel, traceProvider, "preset", "base-url"} {
				if cmd.Flags().Changed(flag) {
					return invalidInput(fmt.Errorf("--%s is not supported for profile run; configure the agent model instead", flag))
				}
			}
			host, err := newAgentHost(ctx, cmd, cf, harness, false)
			if err != nil {
				return err
			}
			defer host.cleanup()
			resolved, servers, err := resolveCLIProfile(p, host.reg, host.env.MCPServers)
			if err != nil {
				return invalidInput(err)
			}
			env := host.env
			env.MCPServers = servers
			root := resolved.Agents[entry.Agent]
			bound, err := host.bindResolved(ctx, root.ID(), root, env)
			if err != nil {
				return err
			}
			defer func() { _ = bound.Close(ctx) }()
			a, err := bound.NewAgent()
			if err != nil {
				return err
			}
			tmpl := tui.TemplateByName("minimal")
			tmpl.ShowMarkers = false
			out := tui.ResolveOutputWriters(cf.isJSON(), tmpl, cmd.OutOrStdout(), cmd.ErrOrStderr())
			opts := agentRunOptions{identity: resolved.Digest, definition: p.Agents[entry.Agent].Ref, trace: trace, diagnostics: cmd.ErrOrStderr()}
			opts.event("profile_loaded", map[string]string{traceName: p.Name, "digest": resolved.Digest, "entrypoint": args[1]})
			if err := runAgentTurn(ctx, a, question, out, false, opts); err != nil {
				return reported(out, err)
			}
			if !cf.isJSON() {
				fmt.Fprintln(cmd.OutOrStdout())
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&trace, "trace", false, "Write profile, provider and tool events as JSON lines to stderr")
	return cmd
}

func loadCLIProfile(path string) (*definition.Profile, tools.HarnessOptions, error) {
	var harness tools.HarnessOptions
	raw, err := os.ReadFile(path) //nolint:gosec // the caller explicitly selects the profile file
	if err != nil {
		return nil, harness, err
	}
	p, err := definition.ParseProfile(raw, path)
	if err != nil {
		return nil, harness, err
	}
	dir := cleanPath(filepath.Dir(path))
	root := p.Policy.Workspace.Root
	if root == "" {
		root = "."
	}
	if !filepath.IsLocal(root) {
		return nil, harness, fmt.Errorf("profile %s: workspace root must be relative to the profile directory", path)
	}
	workspace := cleanPath(filepath.Join(dir, root))
	rel, err := filepath.Rel(dir, workspace)
	if err != nil || !filepath.IsLocal(rel) {
		return nil, harness, fmt.Errorf("profile %s: workspace root leaves the profile directory", path)
	}
	info, err := os.Stat(workspace) //nolint:gosec // the canonical path is confined to the explicit profile directory
	if err != nil || !info.IsDir() {
		return nil, harness, fmt.Errorf("profile %s: workspace directory %q does not exist", path, workspace)
	}
	sandbox := tools.SandboxKind(p.Policy.Sandbox)
	switch sandbox {
	case "":
		sandbox = tools.SandboxSubprocess
	case tools.SandboxSubprocess, tools.SandboxDocker:
	default:
		return nil, harness, fmt.Errorf("profile %s: unknown sandbox %q", path, sandbox)
	}
	harness = tools.HarnessOptions{Root: workspace, SandboxKind: sandbox, Network: exec.NetworkDeny}
	return p, harness, nil
}

func resolveCLIProfile(p *definition.Profile, reg *definition.Registry, allServers map[string]mcp.ServerSpec) (*definition.ResolvedProfile, map[string]mcp.ServerSpec, error) {
	res, err := reg.ResolveProfile(p)
	if err != nil {
		return nil, nil, fmt.Errorf("profile %s: %w", p.Name, err)
	}
	servers := make(map[string]mcp.ServerSpec, len(p.Policy.MCP))
	for _, name := range p.Policy.MCP {
		server, ok := allServers[name]
		if !ok {
			return nil, nil, fmt.Errorf("profile %s: MCP server %q is not configured by the host", p.Name, name)
		}
		servers[name] = server
	}
	for _, alias := range slices.Sorted(maps.Keys(res.Agents)) {
		if err := bind.CheckMCPServers(res.Agents[alias].Definition, servers); err != nil {
			return nil, nil, fmt.Errorf("profile %s policy.mcp: %w", p.Name, err)
		}
	}
	return res, servers, nil
}

func printProfile(w io.Writer, p *definition.Profile, resolved *definition.ResolvedProfile, asJSON bool) error {
	agents := make(map[string]string, len(resolved.Agents))
	for alias, agent := range resolved.Agents {
		ref, _ := definition.ParseRef(p.Agents[alias].Ref) // checked when the profile resolved
		agents[alias] = ref.Name + "@" + agent.Version
	}
	if asJSON {
		return writeJSONTo(w, struct {
			Name        string                                  `json:"name"`
			Version     string                                  `json:"version"`
			Digest      string                                  `json:"digest"`
			Entrypoints map[string]definition.ProfileEntrypoint `json:"entrypoints"`
			Agents      map[string]string                       `json:"agents"`
			Links       []definition.ProfileLink                `json:"links,omitempty"`
		}{p.Name, p.Version, resolved.Digest, p.Entrypoints, agents, p.Links})
	}
	if _, err := fmt.Fprintf(w, "%s@%s %s\n", p.Name, p.Version, resolved.Digest); err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(p.Entrypoints)) {
		if _, err := fmt.Fprintf(w, "  %s -> %s\n", name, agents[p.Entrypoints[name].Agent]); err != nil {
			return err
		}
	}
	for _, link := range p.Links {
		if _, err := fmt.Fprintf(w, "  %s delegates to %s (%s)\n", link.From, link.To, agents[link.To]); err != nil {
			return err
		}
	}
	return nil
}
