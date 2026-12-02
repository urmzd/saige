package skills

import (
	"bytes"
	"strings"

	"go.yaml.in/yaml/v3"
)

// skillFrontmatter is the agentskills.io frontmatter, in its field order.
type skillFrontmatter struct {
	Name          string            `yaml:"name"`
	Description   string            `yaml:"description"`
	License       string            `yaml:"license,omitempty"`
	Compatibility string            `yaml:"compatibility,omitempty"`
	Metadata      map[string]string `yaml:"metadata,omitempty"`
	AllowedTools  string            `yaml:"allowed-tools,omitempty"`
}

// RenderFile writes a skill's body and the fields admitted by the Agent Skills format.
func RenderFile(s Skill) ([]byte, error) {
	fm := skillFrontmatter{Name: s.Name, Description: s.Description, License: s.License, Compatibility: s.Compatibility,
		Metadata: s.Metadata, AllowedTools: strings.Join(s.AllowedTools, " ")}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(fm); err != nil {
		return nil, err
	}
	return []byte("---\n" + buf.String() + "---\n\n" + strings.TrimLeft(s.Body, "\n")), nil
}
