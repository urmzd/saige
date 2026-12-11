package native_test

import (
	"testing"

	"github.com/urmzd/humagen-sdk/agent/agenttest"
	saigetypes "github.com/urmzd/humagen-sdk/agent/types"

	"github.com/urmzd/humagen-sdk/orchestration/turn/native"
)

// A spec's effort reaches the primary model's ProviderFunc and never a
// fallback's: it was chosen for the primary, and a fallback given none runs
// at its own default.
func TestEffortReachesThePrimaryOnly(t *testing.T) {
	t.Parallel()

	m := newModels(map[string]saigetypes.Provider{
		"primary": &agenttest.ScriptedProvider{},
		"backup":  &agenttest.ScriptedProvider{},
	})
	rev := fallbackRevision()
	rev.Spec.Effort = "high"
	if _, err := native.New(rev, m.opts...); err != nil {
		t.Fatal(err)
	}
	if got := m.specs["primary"].Effort; got != "high" {
		t.Errorf("the primary was built with effort %q, want high", got)
	}
	if got := m.specs["backup"].Effort; got != "" {
		t.Errorf("the fallback was built with effort %q, want none", got)
	}
}

// A fallback given an effort of its own is built with it, whatever the
// primary's: models take different efforts, so each in a chain has its own.
func TestAFallbackRunsAtItsOwnEffort(t *testing.T) {
	t.Parallel()

	m := newModels(map[string]saigetypes.Provider{
		"primary": &agenttest.ScriptedProvider{},
		"backup":  &agenttest.ScriptedProvider{},
	})
	rev := fallbackRevision()
	rev.Spec.Effort = "low"
	rev.Spec.Fallbacks[0].Effort = "high"
	if _, err := native.New(rev, m.opts...); err != nil {
		t.Fatal(err)
	}
	if got := m.specs["primary"].Effort; got != "low" {
		t.Errorf("the primary was built with effort %q, want low", got)
	}
	if got := m.specs["backup"].Effort; got != "high" {
		t.Errorf("the fallback was built with effort %q, want high", got)
	}
}
