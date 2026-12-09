package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/urmzd/humagen-sdk/agent/provider/ollama"
)

const cliProfile = `apiVersion: saige/v1alpha1
kind: HarnessProfile
version: 0.1.0
entrypoints:
  review: {agent: lead}
agents:
  lead: {ref: coordinator@1.0.0}
  reviewer: {ref: specialist@1.0.0}
links:
  - {from: lead, to: reviewer, mode: delegate}
`

func TestProfileValidateChecksWorkspaceAndMCP(t *testing.T) {
	_, project := agentsSandbox(t)
	dir := filepath.Join(project, "agents")
	writeFile(t, filepath.Join(dir, "coordinator.agent.md"), definitionFile("coordinator", "1.0.0", "", "Lead."))
	writeFile(t, filepath.Join(dir, "specialist.agent.md"), definitionFile("specialist", "1.0.0", "tools:\n  mcp: [review-tools]\n", "Review."))
	file := filepath.Join(project, "review.saige.yml")
	config := writeFile(t, filepath.Join(project, "mcp.json"), `{"mcpServers":{"review-tools":{"command":"intentionally-unavailable"}}}`)
	if err := os.Symlink(t.TempDir(), filepath.Join(project, "escaped")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, policy, want string
		flags              []string
		code               int
	}{
		{name: "profile must allow host MCP", flags: []string{"--mcp-config", config}, want: "policy.mcp", code: exitInvalid},
		{name: "MCP must be configured by host", policy: "policy: {mcp: [review-tools]}\n", want: "not configured by the host", code: exitInvalid},
		{name: "workspace stays confined", policy: "policy: {workspace: {root: escaped}}\n", want: "workspace root leaves", code: exitInvalid},
		{name: "configured reference validates without starting it", policy: "policy: {mcp: [review-tools]}\n", flags: []string{"--mcp-config", config}, want: "lead delegates to reviewer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeFile(t, file, cliProfile+tc.policy)
			args := append([]string{"profile", "validate", file, "--agents-dir", dir}, tc.flags...)
			code, out := runCLI(t, args...)
			if code != tc.code || !strings.Contains(out, tc.want) {
				t.Fatalf("validate: %d %s", code, out)
			}
		})
	}
}

func TestProfileRunDelegates(t *testing.T) {
	_, project := agentsSandbox(t)
	dir := filepath.Join(project, "agents")
	const model = "model: ollama/llama3.1\n"
	writeFile(t, filepath.Join(dir, "coordinator.agent.md"), definitionFile("coordinator", "1.0.0", model+"subagents: [hidden]\n", "Coordinate review."))
	writeFile(t, filepath.Join(dir, "specialist.agent.md"), definitionFile("specialist", "1.0.0", model, "Review the repo."))
	writeFile(t, filepath.Join(dir, "hidden.agent.md"), definitionFile("hidden", "1.0.0", model, "This member has no link."))
	file := writeFile(t, filepath.Join(project, "review.saige.yml"), cliProfile)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/version" {
			w.Write([]byte(`{"version":"0.40.0"}`))
			return
		}
		if r.URL.Path != "/api/chat" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Messages []ollama.ChatMessage `json:"messages"`
			Tools    []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		msg := ollama.ChatMessage{Role: "assistant"}
		switch {
		case len(req.Messages) > 0 && strings.Contains(req.Messages[0].Content, "Review the repo."):
			msg.Content = "Specialist finding."
		case slices.ContainsFunc(req.Messages, func(m ollama.ChatMessage) bool { return strings.Contains(m.Content, "Specialist finding.") }):
			msg.Content = "Review complete with specialist finding."
		default:
			hasTool := func(name string) bool {
				for _, tool := range req.Tools {
					if tool.Function.Name == name {
						return true
					}
				}
				return false
			}
			if hasTool("delegate_to_hidden") || !hasTool("delegate_to_reviewer") {
				t.Error("profile must expose only the declared delegation")
				http.Error(w, "wrong delegation tools", http.StatusBadRequest)
				return
			}
			msg.ToolCalls = []ollama.ToolCall{{ID: "review-call", Function: ollama.ToolCallFunction{
				Name: "delegate_to_reviewer", Arguments: map[string]any{"task": "Review this fixture."},
			}}}
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		_ = json.NewEncoder(w).Encode(ollama.ChatChunk{Message: msg, Done: true, DoneReason: "stop"})
	}))
	defer server.Close()

	code, validation := runCLI(t, "profile", "validate", file, "--agents-dir", dir, "--format", "json")
	var profile struct{ Digest string }
	if code != 0 || json.Unmarshal([]byte(validation), &profile) != nil || profile.Digest == "" {
		t.Fatalf("validate: %d %s", code, validation)
	}
	code, out := runCLI(t, "profile", "run", file, "review", "Review the fixture.",
		"--agents-dir", dir, "--ollama-host", server.URL, "--trace")
	if code != 0 || !strings.Contains(out, "Review complete with specialist finding.") ||
		!strings.Contains(out, profile.Digest) {
		t.Fatalf("run: %d %s", code, out)
	}
}
