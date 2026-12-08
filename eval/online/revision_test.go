package online_test

import (
	"testing"

	"github.com/urmzd/humagen-sdk/agent/agenttest"
	"github.com/urmzd/humagen-sdk/eval/online"
)

func TestOnlineGeneratorRevisionTracksSystemPrompt(t *testing.T) {
	p := &agenttest.ScriptedProvider{}
	base := &online.BudgetedGenerator{Provider: p}
	changed := &online.BudgetedGenerator{Provider: p, System: "new system prompt"}
	if base.Revision() == changed.Revision() {
		t.Fatal("online generator lost system configuration")
	}
}
