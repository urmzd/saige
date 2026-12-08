package main

import (
	"strings"
	"testing"
	"time"

	"github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/cmd/internal/approvals"
)

func TestApprovalsCommands(t *testing.T) {
	agentsSandbox(t)
	dir := t.TempDir()
	store, err := approvals.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	suffix := strings.Repeat("safe-prefix-", 24) + "; dangerous suffix"
	put := func(maxGrant types.GrantScope) string {
		p := approvals.Pending{Token: approvals.NewToken(), Agent: "helper@1.0.0", Tool: "write_file",
			Arguments: map[string]any{"path": "a.txt", "content": suffix}, MaxGrant: maxGrant, CreatedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour)}
		if err := store.Put(p); err != nil {
			t.Fatal(err)
		}
		return p.Token
	}
	if code, out := runCLI(t, "approvals", "list", "--dir", dir); code != 0 || !strings.Contains(out, "no held approvals") {
		t.Fatalf("empty list: %d %s", code, out)
	}
	a, b, c, d, unconfirmed := put(""), put(types.GrantOnce), put(""), put(""), put("")
	if code, out := runCLI(t, "approvals", "list", "--dir", dir); code != 0 || !strings.Contains(out, a) || !strings.Contains(out, suffix) {
		t.Fatalf("list: %d %s", code, out)
	}
	e, _ := store.Get(a)
	if code, out := runCLI(t, "approvals", "approve", a, "--grant", "tool", "--yes", "--dir", dir); code != 0 || !strings.Contains(out, "approved") || !strings.Contains(out, suffix) || !strings.Contains(out, e.ArgumentsDigest) {
		t.Fatalf("approve: %d %s", code, out)
	}
	if e, _ := store.Get(a); e.Decision == nil || !e.Decision.Approved || e.Decision.Grant.Scope != types.GrantTool {
		t.Fatalf("decision = %+v", e.Decision)
	}
	if code, out := runCLI(t, "approvals", "approve", b, "--grant", "session", "--yes", "--dir", dir); code != exitInvalid || !strings.Contains(out, "allows grants up to") {
		t.Fatalf("grant beyond the cap: %d %s", code, out)
	}
	if code, out := runCLI(t, "approvals", "deny", c, "--message", "not now", "--dir", dir); code != 0 || !strings.Contains(out, "denied") {
		t.Fatalf("deny: %d %s", code, out)
	}
	if code, _ := runCLI(t, "approvals", "deny", c, "--dir", dir); code != exitInvalid {
		t.Fatal("a token decided twice")
	}
	if out, err := runApprovalsWithInput("yes\n", "approve", d, "--dir", dir); err != nil || !strings.Contains(out, "Approve this exact call") {
		t.Fatalf("interactive approve: %v %s", err, out)
	}
	if _, err := runApprovalsWithInput("", "approve", unconfirmed, "--dir", dir); err == nil {
		t.Fatal("end of input approved a held call")
	}
	if e, _ := store.Get(unconfirmed); e.Decision != nil {
		t.Fatalf("unconfirmed decision = %+v", e.Decision)
	}
	if code, out := runCLI(t, "approvals", "list", "--dir", dir, "--format", "json"); code != 0 || !strings.Contains(out, `"approved": true`) {
		t.Fatalf("json list: %d %s", code, out)
	}
}

func runApprovalsWithInput(input string, args ...string) (string, error) {
	var out strings.Builder
	cmd := newApprovalsCmd()
	cmd.SetIn(strings.NewReader(input))
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), err
}
