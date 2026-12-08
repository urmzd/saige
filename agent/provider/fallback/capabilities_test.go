package fallback

import (
	"context"
	"errors"
	"testing"

	"github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/internal/must"
)

// stubProvider reports a fixed identity and capability set.
type stubProvider struct {
	name  string
	model string
	caps  *types.ModelCapabilities // nil = does not report
}

func (s *stubProvider) Stream(_ context.Context, _ types.Request) (<-chan types.Delta, error) {
	ch := make(chan types.Delta)
	close(ch)
	return ch, nil
}
func (s *stubProvider) Name() string  { return s.name }
func (s *stubProvider) Model() string { return s.model }
func (s *stubProvider) Capabilities() types.ModelCapabilities {
	if s.caps == nil {
		return types.ModelCapabilities{}
	}
	return *s.caps
}

// bareStub reports neither capabilities nor content support.
type bareStub struct{ stubProvider }

func (b *bareStub) Capabilities() types.ModelCapabilities { return types.ModelCapabilities{} }

func mk(caps ...types.Capability) *types.ModelCapabilities {
	m := map[types.Capability]bool{}
	for _, c := range caps {
		m[c] = true
	}
	return &types.ModelCapabilities{Caps: m, Known: true}
}

func TestModelReportsThePrimary(t *testing.T) {
	f := must.Get(Of(&stubProvider{name: "a", model: "primary-model"}, &stubProvider{name: "b", model: "secondary-model"}))
	if got := types.ProviderModel(f); got != "primary-model" {
		t.Errorf("Model() = %q, want the primary's model", got)
	}
	if _, err := Of(); !errors.Is(err, types.ErrInvalidConfig) {
		t.Errorf("an empty chain: %v", err)
	}
}

func TestCapabilitiesAreTheIntersection(t *testing.T) {
	// The primary reasons, the secondary does not. A caller that trusted the
	// primary's declaration would enable thinking and get a 400 the moment the
	// chain fell through.
	f := must.Get(Of(
		&stubProvider{name: "a", caps: mk(types.CapTools, types.CapReasoning, types.CapTemperature)},
		&stubProvider{name: "b", caps: mk(types.CapTools, types.CapTemperature)},
	))
	caps, ok := types.ProviderCapabilities(f)
	if !ok {
		t.Fatal("fallback must report capabilities")
	}
	if caps.Supports(types.CapReasoning) {
		t.Error("a capability only the primary has must not be advertised by the chain")
	}
	if !caps.Supports(types.CapTools) || !caps.Supports(types.CapTemperature) {
		t.Error("shared capabilities must survive the intersection")
	}
}

func TestCapabilitiesCollapseWhenAMemberDoesNotReport(t *testing.T) {
	f := must.Get(Of(&stubProvider{name: "a", caps: mk(types.CapTools, types.CapStructuredOutput)}, &bareStub{}))
	caps, _ := types.ProviderCapabilities(f)
	if len(caps.List()) != 0 {
		t.Errorf("caps = %v, want nothing: an unreporting member makes the chain unknown", caps.List())
	}
	if caps.Known {
		t.Error("Known must be false when a member is unknown")
	}
}

func TestSingleMemberChainPassesCapabilitiesThrough(t *testing.T) {
	f := must.Get(Of(&stubProvider{name: "a", caps: mk(types.CapTools, types.CapReasoning)}))
	caps, _ := types.ProviderCapabilities(f)
	if !caps.SupportsAll(types.CapTools, types.CapReasoning) {
		t.Errorf("a one-member chain must report exactly that member, got %v", caps.List())
	}
}
