package native_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/urmzd/humagen-sdk/agent/agenttest"
	saigetypes "github.com/urmzd/humagen-sdk/agent/types"

	"github.com/urmzd/humagen-sdk/orchestration/turn/native"
)

// models registers one scripted model per provider name and records the spec
// each ProviderFunc was handed.
type models struct {
	mu    sync.Mutex
	specs map[string]native.Spec
	opts  []native.Option
}

func newModels(byProvider map[string]saigetypes.Provider) *models {
	m := &models{specs: map[string]native.Spec{}}
	for name, p := range byProvider {
		m.opts = append(m.opts, native.WithProvider(name, func(spec native.Spec) (saigetypes.Provider, error) {
			m.mu.Lock()
			defer m.mu.Unlock()
			m.specs[name] = spec
			return p, nil
		}))
	}
	return m
}

func fallbackRevision() native.Revision {
	rev := offlineRevision(1, "You answer.")
	rev.Spec.Provider, rev.Spec.Model = "primary", "big-model"
	rev.Spec.Fallbacks = []native.ModelRef{{Provider: "backup", Model: "small-model"}}
	return rev
}

func providerError(kind saigetypes.ErrorKind) error {
	return &saigetypes.ProviderError{Provider: "primary", Model: "big-model", Kind: kind, Err: errors.New(kind.String())}
}

// A call the primary model cannot serve for a reason another model could fix
// is answered by the next model in the spec's order, whether the primary
// failed to start or failed on its stream before saying anything. Each model
// is built from a spec that names it alone.
func TestATransientFailureFallsThroughToTheNextModel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		primary *agenttest.ScriptedProvider
	}{
		{
			name:    "an outage before streaming",
			primary: &agenttest.ScriptedProvider{Errors: []error{providerError(saigetypes.ErrorKindUnavailable)}},
		},
		{
			name:    "a rate limit before streaming",
			primary: &agenttest.ScriptedProvider{Errors: []error{providerError(saigetypes.ErrorKindRateLimit)}},
		},
		{
			name: "an outage on the stream before any output",
			primary: &agenttest.ScriptedProvider{Responses: [][]saigetypes.Delta{
				{saigetypes.ErrorDelta{Error: providerError(saigetypes.ErrorKindUnavailable)}},
			}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			backup := &agenttest.ScriptedProvider{Responses: [][]saigetypes.Delta{agenttest.TextResponse("from the backup")}}
			m := newModels(map[string]saigetypes.Provider{"primary": tc.primary, "backup": backup})
			r, err := native.New(fallbackRevision(), m.opts...)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			_, res := collect(t, r, native.Turn{Text: "hi"})
			if res.Text != "from the backup" {
				t.Fatalf("answer is %q, want the backup's", res.Text)
			}
			if tc.primary.CallCount() != 1 || backup.CallCount() != 1 {
				t.Fatalf("primary called %d times, backup %d; want once each", tc.primary.CallCount(), backup.CallCount())
			}
			for provider, model := range map[string]string{"primary": "big-model", "backup": "small-model"} {
				spec := m.specs[provider]
				if spec.Provider != provider || spec.Model != model || spec.Fallbacks != nil {
					t.Errorf("the %s model was built from provider %q model %q fallbacks %v, want %q %q and none",
						provider, spec.Provider, spec.Model, spec.Fallbacks, provider, model)
				}
				if spec.Name != "docs-bot" || spec.SystemPrompt != "You answer." {
					t.Errorf("the %s model was built from a spec that lost the agent: %+v", provider, spec)
				}
			}
		})
	}
}

// A failure no other model can fix ends the turn on the primary: the next
// model is never asked, and the caller gets the primary's reason.
func TestATerminalFailureDoesNotFallThrough(t *testing.T) {
	t.Parallel()

	primary := &agenttest.ScriptedProvider{Errors: []error{providerError(saigetypes.ErrorKindInvalidRequest)}}
	backup := &agenttest.ScriptedProvider{Responses: [][]saigetypes.Delta{agenttest.TextResponse("from the backup")}}
	m := newModels(map[string]saigetypes.Provider{"primary": primary, "backup": backup})
	r, err := native.New(fallbackRevision(), m.opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = r.Run(context.Background(), native.Turn{Text: "hi"}, nil)
	if err == nil {
		t.Fatal("Run succeeded although the request was invalid")
	}
	if saigetypes.KindOf(err) != saigetypes.ErrorKindInvalidRequest {
		t.Errorf("error %v is of kind %v, want the primary's invalid_request", err, saigetypes.KindOf(err))
	}
	if backup.CallCount() != 0 {
		t.Fatalf("the backup was called %d times for a request no model can serve", backup.CallCount())
	}
}

// An unregistered provider or missing credential fails the whole build
// and identifies the affected member.
func TestAFallbackThatCannotBeBuiltFailsTheBuild(t *testing.T) {
	t.Parallel()

	primary := &agenttest.ScriptedProvider{}
	m := newModels(map[string]saigetypes.Provider{"primary": primary})

	unknown := fallbackRevision()
	if _, err := native.New(unknown, m.opts...); !errors.Is(err, native.ErrInvalid) || !strings.Contains(err.Error(), "fallback 1") {
		t.Fatalf("New with an unregistered fallback provider returned %v, want ErrInvalid naming fallback 1", err)
	}

	broken := errors.New("no credentials")
	opts := append(m.opts, native.WithProvider("backup", func(native.Spec) (saigetypes.Provider, error) { return nil, broken }))
	if _, err := native.New(fallbackRevision(), opts...); !errors.Is(err, broken) || !strings.Contains(err.Error(), `fallback 1 (backup "small-model")`) {
		t.Fatalf("New with a fallback that fails to build returned %v, want its error naming the fallback", err)
	}
}

func TestModelConstructionRejectionFollowsFallbackRule(t *testing.T) {
	rejection := saigetypes.ModelCapabilities{Provider: "primary", Model: "big-model"}.OptionError("reasoning_effort", "unsupported")
	buildRejected := func(native.Spec) (saigetypes.Provider, error) { return nil, rejection }
	t.Run("another model can be built", func(t *testing.T) {
		backup := &agenttest.ScriptedProvider{Responses: [][]saigetypes.Delta{agenttest.TextResponse("from the backup")}}
		m := newModels(map[string]saigetypes.Provider{"backup": backup})
		opts := append(m.opts, native.WithProvider("primary", buildRejected))
		r, err := native.New(fallbackRevision(), opts...)
		if err != nil {
			t.Fatal(err)
		}
		_, result := collect(t, r, native.Turn{Text: "hi"})
		if result.Text != "from the backup" || backup.CallCount() != 1 {
			t.Fatalf("text = %q, backup calls = %d, want the backup to serve once", result.Text, backup.CallCount())
		}
	})
	t.Run("all models reject configuration", func(t *testing.T) {
		_, err := native.New(fallbackRevision(), native.WithProvider("primary", buildRejected), native.WithProvider("backup", buildRejected))
		var failure *saigetypes.FallbackError
		if !errors.As(err, &failure) || len(failure.Errors) != 2 || !errors.Is(err, saigetypes.ErrInvalidModelConfig) {
			t.Fatalf("error = %v, want both construction rejections", err)
		}
	})
	t.Run("explicit transient-only rule", func(t *testing.T) {
		rev := fallbackRevision()
		rev.Spec.FallbackOn = []string{native.FallbackOnTransient}
		m := newModels(map[string]saigetypes.Provider{"backup": &agenttest.ScriptedProvider{}})
		_, err := native.New(rev, append(m.opts, native.WithProvider("primary", buildRejected))...)
		if !errors.Is(err, rejection) || len(m.specs) != 0 {
			t.Fatalf("error = %v, built = %v, want the primary rejection with no backup built", err, m.specs)
		}
	})
}

// Each call is priced on the rate card of the model that answered it, so a
// run that fell back is not billed at the primary's rates.
func TestAFallbackCallIsPricedOnItsOwnModel(t *testing.T) {
	t.Parallel()

	primaryCaps := sonnetLike
	primaryCaps.Model = "big-model"
	backupCaps := sonnetLike
	backupCaps.Model = "small-model"
	backupCaps.ContextWindow = 32_000
	backupCaps.Pricing.InputPerMTok, backupCaps.Pricing.OutputPerMTok = 1, 5

	usage := saigetypes.UsageDelta{ResponseModel: "small-model-20260101", PromptTokens: 1_000, CompletionTokens: 100}
	primary := &priced{caps: primaryCaps, ScriptedProvider: &agenttest.ScriptedProvider{Errors: []error{providerError(saigetypes.ErrorKindUnavailable)}}}
	backup := &priced{caps: backupCaps, ScriptedProvider: &agenttest.ScriptedProvider{Responses: [][]saigetypes.Delta{
		withUsage(agenttest.TextResponse("from the backup"), usage),
	}}}
	m := newModels(map[string]saigetypes.Provider{"primary": primary, "backup": backup})
	r, err := native.New(fallbackRevision(), m.opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	chunks, _ := collect(t, r, native.Turn{Text: "hi"})
	calls := usageCalls(t, chunks)
	if len(calls) != 1 {
		t.Fatalf("published %d usage.call events, want 1", len(calls))
	}
	want := int64(backupCaps.Pricing.Cost(saigetypes.UsageFromDelta(usage)))
	if c := calls[0]; c.Cost == nil || c.Cost.Micros != want || c.ContextWindow != 32_000 || c.Model != "small-model-20260101" {
		t.Fatalf("call is %+v cost %+v, want model small-model-20260101 priced %d micros on the backup's card with its window", c, c.Cost, want)
	}
}

func TestFallbackMembersWithTheSameModelMustAgreeOnItsRateCard(t *testing.T) {
	for _, tc := range []struct {
		name      string
		backupFee float64
		wantCost  bool
	}{
		{"same price", 0.01, true},
		{"different price", 0.014, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			caps := func(fee float64) saigetypes.ModelCapabilities {
				c := sonnetLike
				c.Model = "big-model"
				c.Pricing.ServerToolFees = map[saigetypes.ServerToolKind]saigetypes.Fee{saigetypes.ServerToolWebSearch: {PerUse: fee}}
				return c
			}
			usage := saigetypes.UsageDelta{ResponseModel: "big-model-20260101",
				ServerToolUses: map[saigetypes.ServerToolKind]int{saigetypes.ServerToolWebSearch: 2}}
			primary := &priced{caps: caps(0.01), ScriptedProvider: &agenttest.ScriptedProvider{
				Errors: []error{providerError(saigetypes.ErrorKindUnavailable)},
			}}
			backup := &priced{caps: caps(tc.backupFee), ScriptedProvider: &agenttest.ScriptedProvider{Responses: [][]saigetypes.Delta{
				withUsage(agenttest.TextResponse("from the backup"), usage),
			}}}
			m := newModels(map[string]saigetypes.Provider{"primary": primary, "backup": backup})
			rev := fallbackRevision()
			rev.Spec.Fallbacks[0].Model = rev.Spec.Model
			r, err := native.New(rev, m.opts...)
			if err != nil {
				t.Fatal(err)
			}
			chunks, _ := collect(t, r, native.Turn{Text: "hi"})
			calls := usageCalls(t, chunks)
			if len(calls) != 1 {
				t.Fatalf("got %d usage calls, want 1", len(calls))
			}
			if cost := calls[0].Cost; (cost != nil) != tc.wantCost || (cost != nil && cost.Micros != 20_000) {
				t.Errorf("cost = %+v, priced = %v, want priced = %v at $0.02", cost, cost != nil, tc.wantCost)
			}
		})
	}
}

// FallbackOn narrows when a call falls through, never widens it, and an
// empty one is the default. Each case fails the primary once with one error
// class and reports whether the backup answered.
func TestFallbackOnDecidesWhichFailuresFallThrough(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		on   []string
		kind saigetypes.ErrorKind
		want bool
	}{
		{"named: a rate limit falls through", []string{native.FallbackOnRateLimit}, saigetypes.ErrorKindRateLimit, true},
		{"named: an outage does not", []string{native.FallbackOnRateLimit}, saigetypes.ErrorKindUnavailable, false},
		{"unset: an outage falls through", nil, saigetypes.ErrorKindUnavailable, true},
		{"any: an auth failure falls through", []string{native.FallbackOnAny}, saigetypes.ErrorKindAuth, true},
		{"transient: covers an outage", []string{native.FallbackOnTransient}, saigetypes.ErrorKindUnavailable, true},
		{"named: an invalid request never does", []string{native.FallbackOnRateLimit, native.FallbackOnTransient}, saigetypes.ErrorKindInvalidRequest, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			primary := &agenttest.ScriptedProvider{Errors: []error{providerError(tc.kind)}}
			backup := &agenttest.ScriptedProvider{Responses: [][]saigetypes.Delta{agenttest.TextResponse("from the backup")}}
			m := newModels(map[string]saigetypes.Provider{"primary": primary, "backup": backup})
			rev := fallbackRevision()
			rev.Spec.FallbackOn = tc.on
			r, err := native.New(rev, m.opts...)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			res, err := r.Run(context.Background(), native.Turn{Text: "hi"}, nil)
			if got := err == nil && res.Text == "from the backup"; got != tc.want {
				t.Fatalf("backup answered = %v (err %v), want %v", got, err, tc.want)
			}
			if !tc.want && saigetypes.KindOf(err) != tc.kind {
				t.Errorf("error %v is of kind %v, want the primary's %v", err, saigetypes.KindOf(err), tc.kind)
			}
		})
	}
}

// A condition this runtime does not know, "any" mixed with another, or a
// condition with nothing to fall back to fails the build: ignoring it would
// fall back more or less often than the spec says.
func TestAFallbackRuleThatCannotBeHonouredFailsTheBuild(t *testing.T) {
	t.Parallel()
	m := newModels(map[string]saigetypes.Provider{"primary": &agenttest.ScriptedProvider{}, "backup": &agenttest.ScriptedProvider{}})
	for name, mutate := range map[string]func(*native.Revision){
		"unknown":   func(r *native.Revision) { r.Spec.FallbackOn = []string{"timeout"} },
		"any mixed": func(r *native.Revision) { r.Spec.FallbackOn = []string{native.FallbackOnAny, native.FallbackOnAuth} },
		"no fallbacks": func(r *native.Revision) {
			r.Spec.FallbackOn = []string{native.FallbackOnAuth}
			r.Spec.Fallbacks = nil
		},
	} {
		rev := fallbackRevision()
		mutate(&rev)
		if _, err := native.New(rev, m.opts...); !errors.Is(err, native.ErrInvalid) {
			t.Errorf("%s: New returned %v, want ErrInvalid", name, err)
		}
	}
}
