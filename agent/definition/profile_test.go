package definition

import (
	"strings"
	"testing"
)

const profileDocument = `apiVersion: saige/v1alpha1
kind: HarnessProfile
version: 0.1.0
entrypoints:
  review: {agent: lead}
agents:
  lead: {ref: coordinator@1.0.0}
  reviewer: {ref: assistant@^1}
links:
  - {from: lead, to: reviewer, mode: delegate, context: task_only}
`

func TestParseProfile(t *testing.T) {
	profile, err := ParseProfile([]byte(profileDocument), "review.saige.yml")
	if err != nil || profile.Name != "review" || profile.Entrypoints["review"].Agent != "lead" {
		t.Fatalf("profile: %+v, %v", profile, err)
	}
	for _, tc := range []struct {
		name, input, filename, want string
	}{
		{"suffix", profileDocument, "review.yaml", "expected a <profile>.saige.yml filename"},
		{"explicit name", profileDocument + "name: other\n", "review.saige.yml", "must match filename"},
		{"unknown key", profileDocument + "typo: true\n", "review.saige.yml", "unknown key"},
		{"duplicate key", profileDocument + "version: 2.0.0\n", "review.saige.yml", "duplicate key"},
		{"extra document", profileDocument + "---\nname: other\n", "review.saige.yml", "exactly one YAML document"},
		{"unknown entry", strings.Replace(profileDocument, "agent: lead", "agent: other", 1), "review.saige.yml", "unknown agent"},
		{"unsupported mode", strings.Replace(profileDocument, "mode: delegate", "mode: handoff", 1), "review.saige.yml", "only delegate"},
		{"empty file", "", "review.saige.yml", "EOF"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseProfile([]byte(tc.input), tc.filename)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestResolveProfilePinsAllowedAgents(t *testing.T) {
	r := loaded(t, Checks{},
		def(t, "coordinator", "1.0.0", "subagents: [hidden]\n"),
		def(t, "hidden", "1.0.0", ""),
		def(t, "assistant", "1.0.0", ""),
		def(t, "assistant", "1.1.0", ""),
	)
	p, err := ParseProfile([]byte(profileDocument), "review.saige.yml")
	if err != nil {
		t.Fatal(err)
	}
	res, err := r.ResolveProfile(p)
	if err != nil {
		t.Fatal(err)
	}
	root := res.Agents["lead"]
	if len(root.Subagents) != 1 || root.Subagents[0].Agent.Name != "reviewer" || root.Subagents[0].Agent.Version != "1.1.0" {
		t.Fatalf("resolved links: %+v", root.Subagents)
	}
	standalone, err := r.Resolve("coordinator")
	if err != nil || len(standalone.Subagents) != 1 || standalone.Subagents[0].Agent.Name != "hidden" {
		t.Fatalf("standalone resolution changed: %+v, %v", standalone, err)
	}
	p.Links = nil
	changed, err := r.ResolveProfile(p)
	if err != nil || changed.Digest == res.Digest || len(changed.Agents["lead"].Subagents) != 0 {
		t.Fatalf("resolution after removing link: %+v, %v", changed, err)
	}
	p.Links = []ProfileLink{
		{From: "lead", To: "reviewer", Mode: "delegate"},
		{From: "reviewer", To: "lead", Mode: "delegate"},
	}
	if _, err := r.ResolveProfile(p); err == nil || !strings.Contains(err.Error(), "delegation cycle") {
		t.Fatalf("cycle: %v", err)
	}
}
