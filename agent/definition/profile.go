package definition

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// ProfileAPIVersion, ProfileKind and ProfileSuffix identify harness profile files.
const (
	ProfileAPIVersion = "humagen/v1alpha1"
	ProfileKind       = "HarnessProfile"
	ProfileSuffix     = ".humagen.yml"
)

// LegacyProfileAPIVersion is the profile apiVersion written before the
// Humagen rename. The reader accepts it as ProfileAPIVersion. Nothing
// writes it. The old .saige.yml file suffix is not read.
const LegacyProfileAPIVersion = "saige/v1alpha1"

// Profile names the agents, explicit entry points and allowed delegation
// links of a harness. Agent definitions still own their tools and prompts.
type Profile struct {
	APIVersion  string                       `json:"apiVersion"`
	Kind        string                       `json:"kind"`
	Name        string                       `json:"name"`
	Version     string                       `json:"version"`
	Entrypoints map[string]ProfileEntrypoint `json:"entrypoints"`
	Agents      map[string]ProfileAgent      `json:"agents"`
	Links       []ProfileLink                `json:"links,omitempty"`
	Policy      ProfilePolicy                `json:"policy,omitzero"`
}

// ProfileEntrypoint names the agent that starts an explicit run.
type ProfileEntrypoint struct {
	Agent      string `json:"agent"`
	Activation string `json:"activation,omitempty"`
}

// ProfileAgent selects a versioned agent definition.
type ProfileAgent struct {
	Ref string `json:"ref"`
}

// ProfileLink allows one agent to delegate to another.
type ProfileLink struct {
	From    string `json:"from"`
	To      string `json:"to"`
	Mode    string `json:"mode"`
	Context string `json:"context,omitempty"`
}

// ProfilePolicy restricts the environment supplied to each member.
type ProfilePolicy struct {
	Workspace ProfileWorkspace `json:"workspace,omitzero"`
	Sandbox   string           `json:"sandbox,omitempty"`
	MCP       []string         `json:"mcp,omitempty"`
}

// ProfileWorkspace selects a root relative to the profile file.
type ProfileWorkspace struct {
	Root string `json:"root,omitempty"`
}

// ParseProfile reads a single strict YAML document. Its name defaults to
// the part of the filename before .humagen.yml.
func ParseProfile(raw []byte, path string) (*Profile, error) {
	name, ok := strings.CutSuffix(filepath.Base(path), ProfileSuffix)
	if !ok {
		return nil, fmt.Errorf("profile %s: expected a <profile>%s filename", path, ProfileSuffix)
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("profile %s: %w", path, err)
	}
	if err := dec.Decode(new(yaml.Node)); err != io.EOF {
		return nil, fmt.Errorf("profile %s: expected exactly one YAML document", path)
	}
	if len(doc.Content) != 1 {
		return nil, fmt.Errorf("profile %s: expected a YAML mapping", path)
	}
	var found issues
	w := walker{found: &found}
	value := w.value(doc.Content[0], reflect.TypeFor[Profile](), "")
	if err := found.asError(path); err != nil {
		return nil, err
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	p := Profile{}
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, fmt.Errorf("profile %s: %w", path, err)
	}
	if p.Name == "" {
		p.Name = name
	}
	if p.Name != name {
		return nil, fmt.Errorf("profile %s: name %q must match filename %q", path, p.Name, name)
	}
	if err := p.validate(); err != nil {
		return nil, fmt.Errorf("profile %s: %w", path, err)
	}
	return &p, nil
}

func (p *Profile) validate() error {
	if p == nil {
		return fmt.Errorf("a profile is required")
	}
	if p.APIVersion == LegacyProfileAPIVersion {
		p.APIVersion = ProfileAPIVersion
	}
	if p.APIVersion != ProfileAPIVersion || p.Kind != ProfileKind {
		return fmt.Errorf("expected apiVersion %s and kind %s", ProfileAPIVersion, ProfileKind)
	}
	if err := checkName(p.Name); err != nil {
		return err
	}
	if _, err := ParseVersion(p.Version); err != nil {
		return fmt.Errorf("version: %w", err)
	}
	if len(p.Agents) == 0 || len(p.Entrypoints) == 0 {
		return fmt.Errorf("at least one agent and one entry point are required")
	}
	for _, name := range slices.Sorted(maps.Keys(p.Agents)) {
		if err := checkName(name); err != nil {
			return fmt.Errorf("agents: %w", err)
		}
		if _, err := ParseRef(p.Agents[name].Ref); err != nil {
			return fmt.Errorf("agents.%s.ref: %w", name, err)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(p.Entrypoints)) {
		entry := p.Entrypoints[name]
		if err := checkName(name); err != nil {
			return fmt.Errorf("entrypoints: %w", err)
		}
		if _, ok := p.Agents[entry.Agent]; !ok {
			return fmt.Errorf("entrypoints.%s.agent: unknown agent %q", name, entry.Agent)
		}
		if entry.Activation != "" && entry.Activation != "explicit" {
			return fmt.Errorf("entrypoints.%s.activation: only explicit is supported", name)
		}
	}
	seen := map[[2]string]bool{}
	for i, link := range p.Links {
		_, from := p.Agents[link.From]
		_, to := p.Agents[link.To]
		if !from || !to {
			return fmt.Errorf("links[%d]: unknown agent in %q to %q", i, link.From, link.To)
		}
		if link.Mode != "delegate" || (link.Context != "" && link.Context != "task_only") {
			return fmt.Errorf("links[%d]: only delegate with task_only context is supported", i)
		}
		edge := [2]string{link.From, link.To}
		if seen[edge] {
			return fmt.Errorf("links[%d]: duplicate link from %q to %q", i, link.From, link.To)
		}
		seen[edge] = true
	}
	return nil
}

// ResolvedProfile pins the referenced definitions and the profile's
// delegation graph. Agents are keyed by their aliases in the profile.
type ResolvedProfile struct {
	Digest string
	Agents map[string]*Resolved
}

// ResolveProfile resolves all references against one registry revision.
// Profile links determine the callable agents. Existing subagents in the
// agent definitions are used by standalone runs through Resolve.
func (r *Registry) ResolveProfile(p *Profile) (*ResolvedProfile, error) {
	if err := p.validate(); err != nil {
		return nil, err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.byName == nil {
		return nil, fmt.Errorf("agent definitions: registry not loaded")
	}
	names := slices.Sorted(maps.Keys(p.Agents))
	children := make(map[string][]string)
	for _, link := range p.Links {
		children[link.From] = append(children[link.From], link.To)
	}
	resolved := &ResolvedProfile{Agents: make(map[string]*Resolved, len(names))}
	active := make(map[string]bool)
	branches := make(map[string]int)
	var resolve func(string) (*Resolved, error)
	resolve = func(name string) (*Resolved, error) {
		if active[name] {
			return nil, fmt.Errorf("delegation cycle at agent %q", name)
		}
		if v := resolved.Agents[name]; v != nil {
			return v, nil
		}
		active[name] = true
		ref, _ := ParseRef(p.Agents[name].Ref) // validated above
		base, err := pick(r.byName, ref)
		if err != nil {
			return nil, fmt.Errorf("agents.%s.ref: %w", name, err)
		}
		d := *base
		d.Name = name
		d.Subagents = nil
		out := &Resolved{Definition: &d}
		// The binder binds a shared child separately for each parent.
		// Count expanded nodes so a small graph cannot exhaust memory.
		size := 1
		for _, child := range children[name] {
			v, err := resolve(child)
			if err != nil {
				return nil, err
			}
			size += branches[child]
			if size > 256 {
				return nil, fmt.Errorf("agent %q exceeds 256 delegation bindings", name)
			}
			call := SubagentRef{Ref: v.ID()}
			out.Subagents = append(out.Subagents, ResolvedSubagent{SubagentRef: call, Agent: v})
		}
		delete(active, name)
		branches[name] = size
		resolved.Agents[name] = out
		return out, nil
	}
	pins := make(map[string]string, len(names))
	for _, name := range names {
		v, err := resolve(name)
		if err != nil {
			return nil, err
		}
		pins[name] = v.Definition.Digest
	}
	data, err := json.Marshal(struct {
		Profile *Profile
		Pins    map[string]string
	}{p, pins})
	if err != nil {
		return nil, err
	}
	resolved.Digest = digest(data)
	for name, v := range resolved.Agents {
		v.Digest = digest([]byte(resolved.Digest + "\n" + name))
	}
	return resolved, nil
}
