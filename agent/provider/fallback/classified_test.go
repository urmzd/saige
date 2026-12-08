package fallback

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/urmzd/humagen-sdk/agent/agenttest"
	"github.com/urmzd/humagen-sdk/agent/provider/retry"
	"github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/internal/must"
)

func TestDefaultFallbackOn(t *testing.T) {
	kind := func(k types.ErrorKind) error { return &types.ProviderError{Kind: k, Err: errors.New("x")} }
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"plain error", errors.New("boom"), true},
		{"transient", kind(types.ErrorKindTransient), true},
		{"rate limit", kind(types.ErrorKindRateLimit), true},
		{"unavailable", kind(types.ErrorKindUnavailable), true},
		{"auth", kind(types.ErrorKindAuth), true},
		{"context length", kind(types.ErrorKindContextLength), true},
		{"content filter", kind(types.ErrorKindContentFilter), true},
		{"invalid request", kind(types.ErrorKindInvalidRequest), false},
		{"local configuration", fmt.Errorf("%w: temperature", types.ErrInvalidModelConfig), true},
		{"media unavailable", fmt.Errorf("part at index 0: %w", types.ErrMediaUnavailable), false},
		{"canceled", fmt.Errorf("call: %w", context.Canceled), false},
		{"budget exceeded", types.ErrBudgetExceeded, false},
		{"budget busy", types.ErrBudgetBusy, false},
		{"nil", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := DefaultFallbackOn(tc.err); got != tc.want {
				t.Fatalf("DefaultFallbackOn = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDefaultPolicyStopsOnTerminalErrors(t *testing.T) {
	for _, tc := range []struct {
		name          string
		primary       func() *scriptProvider
		syncErr       error
		wantSecondary bool
	}{
		{"invalid request mid-stream", func() *scriptProvider {
			return &scriptProvider{deltas: []types.Delta{types.ErrorDelta{Error: &types.ProviderError{Kind: types.ErrorKindInvalidRequest, Err: errors.New("bad field")}}}}
		}, nil, false},
		{"media unavailable", nil, fmt.Errorf("part at index 0: %w", types.ErrMediaUnavailable), false},
		{"modality rejection with a media cause", nil, errors.Join(types.ErrModalityUnsupported, types.ErrMediaUnavailable), true},
		{"context length reaches a larger model", func() *scriptProvider {
			return &scriptProvider{deltas: []types.Delta{types.ErrorDelta{Error: &types.ProviderError{Kind: types.ErrorKindContextLength, Err: errors.New("too long")}}}}
		}, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var primary types.Provider
			if tc.primary != nil {
				primary = tc.primary()
			} else {
				primary = &errorProviderSimple{err: tc.syncErr}
			}
			secondary := &scriptProvider{deltas: []types.Delta{types.PartStart{Index: 0, Kind: types.KindText}, types.PartDelta{Index: 0, Text: "backup"}, types.PartEnd{Index: 0}}}
			ch, err := must.Get(Of(primary, secondary)).Stream(context.Background(), types.Request{})
			if err == nil {
				collect(ch)
			}
			if got := secondary.callCount() > 0; got != tc.wantSecondary {
				t.Fatalf("secondary called = %v, want %v", got, tc.wantSecondary)
			}
		})
	}
}

func TestInvalidModelConfigChangesModelWithoutRetryingTheRejectedCall(t *testing.T) {
	rejection := types.ModelCapabilities{Provider: "primary", Model: "one"}.OptionError("temperature", "unsupported")
	for _, tc := range []struct {
		name       string
		first      *agenttest.ScriptedProvider
		rule       func(error) bool
		wantText   string
		wantBackup int
	}{
		{
			name:  "call rejection",
			first: &agenttest.ScriptedProvider{Errors: []error{rejection}}, wantText: "backup", wantBackup: 1,
		},
		{
			name:     "rejection before output",
			first:    &agenttest.ScriptedProvider{Responses: [][]types.Delta{{types.ErrorDelta{Error: rejection}}}},
			wantText: "backup", wantBackup: 1,
		},
		{
			name: "rejection after output",
			first: &agenttest.ScriptedProvider{Responses: [][]types.Delta{{
				types.PartDelta{Index: 0, Text: "partial"}, types.ErrorDelta{Error: rejection},
			}}},
			wantText: "partial",
		},
		{
			name:  "transient-only rule",
			first: &agenttest.ScriptedProvider{Errors: []error{rejection}}, rule: must.Get(Rule(OnTransient)),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			primary := must.Get(retry.New(tc.first, retry.DefaultConfig()))
			backup := &agenttest.ScriptedProvider{Responses: [][]types.Delta{agenttest.TextResponse("backup")}}
			f := must.Get(New(Config{Providers: []types.Provider{primary, backup}, FallbackOn: tc.rule}))

			ch, err := f.Stream(t.Context(), types.Request{})
			var gotText string
			if err == nil {
				text, failures := collect(ch)
				gotText = text
				if len(failures) > 0 {
					err = failures[0].Error
				}
			}
			if gotText != tc.wantText || tc.first.CallCount() != 1 || backup.CallCount() != tc.wantBackup {
				t.Errorf("text = %q, primary calls = %d, backup calls = %d", gotText, tc.first.CallCount(), backup.CallCount())
			}
			if tc.wantBackup == 0 && !errors.Is(err, types.ErrInvalidModelConfig) || tc.wantBackup == 1 && err != nil {
				t.Errorf("unexpected stream error: %v", err)
			}
		})
	}
}

func TestSchemaSkipsMembersThatCannotEnforceIt(t *testing.T) {
	failing := &schemaScriptProvider{&scriptProvider{deltas: []types.Delta{
		types.ErrorDelta{Error: &types.ProviderError{Kind: types.ErrorKindUnavailable, Err: errors.New("down")}},
	}}}
	plain := &scriptProvider{deltas: []types.Delta{types.PartStart{Index: 0, Kind: types.KindText}, types.PartDelta{Index: 0, Text: "free text"}, types.PartEnd{Index: 0}}}
	schema := &types.ParameterSchema{Type: "object"}

	ch, err := must.Get(Of(failing, plain)).Stream(context.Background(), types.Request{Schema: schema})
	if err != nil {
		t.Fatal(err)
	}
	text, errs := collect(ch)
	var fe *types.FallbackError
	if text != "" || len(errs) != 1 || !errors.As(errs[0].Error, &fe) {
		t.Fatalf("text = %q errors = %v, want a FallbackError and no text", text, errs)
	}
	if plain.callCount() != 0 {
		t.Fatal("a member without schema support served a schema request")
	}

	_, err = must.Get(Of(plain, &scriptProvider{})).Stream(context.Background(), types.Request{Schema: schema})
	if !errors.As(err, &fe) || !errors.Is(err, types.ErrInvalidModelConfig) || plain.callCount() != 0 {
		t.Fatalf("err = %v, want a FallbackError matching ErrInvalidModelConfig", err)
	}
}

func TestSchemaSkipsDecoratedMembersThatCannotEnforceIt(t *testing.T) {
	schema := &types.ParameterSchema{Type: "object"}
	text := []types.Delta{types.PartStart{Index: 0, Kind: types.KindText}, types.PartDelta{Index: 0, Text: "{}"}, types.PartEnd{Index: 0}}
	for _, tc := range []struct {
		name     string
		members  func(plain, capable types.Provider) []types.Provider
		wantText string
		wantErr  bool
	}{
		{
			name: "retry wrapped plain then capable",
			members: func(plain, capable types.Provider) []types.Provider {
				return []types.Provider{must.Get(retry.New(plain, retry.DefaultConfig())), must.Get(retry.New(capable, retry.DefaultConfig()))}
			},
			wantText: "{}",
		},
		{
			name: "plain wrapped twice then capable",
			members: func(plain, capable types.Provider) []types.Provider {
				return []types.Provider{must.Get(retry.New(must.Get(retry.New(plain, retry.DefaultConfig())), retry.DefaultConfig())), capable}
			},
			wantText: "{}",
		},
		{
			name: "outside decorator reporting the exported sentinel then capable",
			members: func(plain, capable types.Provider) []types.Provider {
				return []types.Provider{sentinelDecorator{plain}, capable}
			},
			wantText: "{}",
		},
		{
			name: "only retry wrapped plain",
			members: func(plain, _ types.Provider) []types.Provider {
				return []types.Provider{must.Get(retry.New(plain, retry.DefaultConfig()))}
			},
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plain := &scriptProvider{deltas: text}
			capable := &schemaScriptProvider{&scriptProvider{deltas: text}}
			ch, err := must.Get(Of(tc.members(plain, capable)...)).Stream(context.Background(), types.Request{Schema: schema})
			if plain.callCount() != 0 {
				t.Fatal("a member without schema support served a schema request")
			}
			if tc.wantErr {
				var fe *types.FallbackError
				if !errors.As(err, &fe) || !errors.Is(err, types.ErrInvalidModelConfig) {
					t.Fatalf("err = %v, want a FallbackError matching ErrInvalidModelConfig", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got, errs := collect(ch)
			if got != tc.wantText || len(errs) != 0 || capable.callCount() != 1 {
				t.Fatalf("text = %q errors = %v capable calls = %d", got, errs, capable.callCount())
			}
		})
	}
}

// sentinelDecorator stands for a decorator outside this module tree, such
// as a tracing layer, that reports an unsupported schema through the exported
// sentinel.
type sentinelDecorator struct{ types.Provider }

func (d sentinelDecorator) Stream(ctx context.Context, req types.Request) (<-chan types.Delta, error) {
	if req.Schema == nil {
		return d.Provider.Stream(ctx, req)
	}
	return nil, &types.ProviderError{Kind: types.ErrorKindPermanent, Err: types.ErrSchemaUnsupported}
}

func (sentinelDecorator) SupportsSchema() bool { return true }

// optionsScript accepts request options and records that it received them.
type optionsScript struct {
	*scriptProvider
	got int
}

func (p *optionsScript) Stream(ctx context.Context, req types.Request) (<-chan types.Delta, error) {
	if req.Options != nil {
		p.got++
	}
	return p.scriptProvider.Stream(ctx, req)
}

func (p *optionsScript) SupportsOptions() bool { return true }

func TestOptionsSkipMembersThatCannotReceiveThem(t *testing.T) {
	choice := types.ToolChoice{Mode: types.ToolChoiceRequired}
	opts := types.RequestOptions{ToolChoice: &choice}
	plain := &scriptProvider{deltas: []types.Delta{types.PartDelta{Index: 0, Text: "dropped options"}}}
	accepting := &optionsScript{scriptProvider: &scriptProvider{deltas: []types.Delta{types.PartDelta{Index: 0, Text: "forced"}}}}
	for _, tc := range []struct {
		name    string
		members []types.Provider
		want    string
		wantErr bool
	}{
		{"skips a member without options", []types.Provider{plain, accepting}, "forced", false},
		{"no member accepts options", []types.Provider{plain}, "", true},
		{"through a retry decorator", []types.Provider{must.Get(retry.New(plain, retry.DefaultConfig())), accepting}, "forced", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ch, err := must.Get(Of(tc.members...)).Stream(context.Background(), types.Request{Options: &opts})
			if err != nil {
				if !tc.wantErr || !errors.Is(err, types.ErrInvalidModelConfig) {
					t.Fatalf("err = %v", err)
				}
				return
			}
			var text string
			for d := range ch {
				if v, ok := d.(types.PartDelta); ok {
					text += v.Text
				}
			}
			if text != tc.want {
				t.Fatalf("text = %q", text)
			}
		})
	}
	if plain.callCount() != 0 {
		t.Fatalf("a member without options was called %d times", plain.callCount())
	}
}
