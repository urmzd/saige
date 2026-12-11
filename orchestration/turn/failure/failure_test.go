package failure_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	sdktypes "github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/orchestration/turn"
	"github.com/urmzd/humagen-sdk/orchestration/turn/failure"
)

func provider(kind sdktypes.ErrorKind) error {
	return &sdktypes.ProviderError{Provider: "p", Model: "m", Kind: kind, Err: errors.New("refused"), RetryAfter: time.Second}
}

func chain(members ...error) error { return &sdktypes.FallbackError{Errors: members} }

var cases = []struct {
	name    string
	err     error
	repeats bool
}{
	{"nil", nil, false},
	{"an unknown error", errors.New("boom"), false},

	{"max iterations", sdktypes.ErrMaxIterations, true},
	{"repeated tool calls", sdktypes.ErrRepeatedToolCalls, true},
	{"invalid model config", sdktypes.ErrInvalidModelConfig, true},
	{"media unavailable", sdktypes.ErrMediaUnavailable, true},
	{"context length", provider(sdktypes.ErrorKindContextLength), true},
	{"wrapped twice", fmt.Errorf("outer: %w", fmt.Errorf("inner: %w", sdktypes.ErrMaxIterations)), true},
	{"after retries", &sdktypes.RetryError{Attempts: 3, Last: provider(sdktypes.ErrorKindContextLength)}, true},
	// The output limit: each attempt spends the whole of it and ends the same way.
	{"output limit, as a provider reports it", provider(sdktypes.ErrorKindTruncated), true},
	{"output limit, a tool call cut off", &sdktypes.ResponseTruncatedError{FinishReason: sdktypes.FinishReasonMaxTokens, OutputTokens: 4096}, true},
	{"output limit, nothing produced", &sdktypes.ResponseTruncatedError{FinishReason: sdktypes.FinishReasonMaxTokens, OutputTokens: 4096, Empty: true}, true},
	{"output limit, wrapped", fmt.Errorf("turn: %w", &sdktypes.ResponseTruncatedError{FinishReason: sdktypes.FinishReasonMaxTokens}), true},

	{"tool error limit", sdktypes.ErrToolErrorLimit, false},
	{"guardrail tripped", sdktypes.ErrGuardrailTripped, false},
	// Both stay retried with an output limit somewhere under them: the
	// retry's tools may not fail, and its check sees new output.
	{"tool error limit, its forced answer cut short", fmt.Errorf("%w: the forced final answer was cut short: %w", sdktypes.ErrToolErrorLimit,
		&sdktypes.ResponseTruncatedError{FinishReason: sdktypes.FinishReasonMaxTokens, OutputTokens: 4096, Empty: true}), false},
	{"guardrail tripped, its check cut short", fmt.Errorf("%w: check failed: %w", sdktypes.ErrGuardrailTripped,
		&sdktypes.ResponseTruncatedError{FinishReason: sdktypes.FinishReasonMaxTokens, OutputTokens: 4096}), false},
	{"guardrail tripped, its check cut short at the provider", fmt.Errorf("%w: check failed: %w", sdktypes.ErrGuardrailTripped,
		provider(sdktypes.ErrorKindTruncated)), false},
	// The step limit repeats, and so does the limit that cut its forced
	// answer short.
	{"max iterations, its forced answer cut short", fmt.Errorf("%w: the forced final answer was cut short: %w", sdktypes.ErrMaxIterations,
		&sdktypes.ResponseTruncatedError{FinishReason: sdktypes.FinishReasonMaxTokens, OutputTokens: 4096, Empty: true}), true},
	{"budget exceeded", sdktypes.ErrBudgetExceeded, false},
	{"transient", provider(sdktypes.ErrorKindTransient), false},
	{"rate limited", provider(sdktypes.ErrorKindRateLimit), false},
	{"unavailable", provider(sdktypes.ErrorKindUnavailable), false},
	{"auth", provider(sdktypes.ErrorKindAuth), false},
	{"permanent", provider(sdktypes.ErrorKindPermanent), false},
	{"invalid request", provider(sdktypes.ErrorKindInvalidRequest), false},
	{"content filter", provider(sdktypes.ErrorKindContentFilter), false},
	{"rate limited after retries", &sdktypes.RetryError{Attempts: 3, Last: provider(sdktypes.ErrorKindRateLimit)}, false},

	// A stream that ended early with a call open may be a dropped connection.
	{"a stream that ended with a tool call open", fmt.Errorf("%w: stream ended with open tool calls [c1]", sdktypes.ErrResponseTruncated), false},

	{"canceled", context.Canceled, false},
	{"deadline exceeded", context.DeadlineExceeded, false},
	{"stream canceled", sdktypes.ErrStreamCanceled, false},
	{"max iterations as the context ended", errors.Join(context.Canceled, sdktypes.ErrMaxIterations), false},
	{"max iterations as the deadline passed", errors.Join(context.DeadlineExceeded, sdktypes.ErrMaxIterations), false},

	{"chain: context length twice", chain(provider(sdktypes.ErrorKindContextLength), provider(sdktypes.ErrorKindContextLength)), true},
	{"chain: auth, then context length", chain(provider(sdktypes.ErrorKindAuth), provider(sdktypes.ErrorKindContextLength)), true},
	{"chain: invalid model config twice", chain(sdktypes.ErrInvalidModelConfig, fmt.Errorf("backup: %w", sdktypes.ErrInvalidModelConfig)), true},
	{"chain: rate limited, then context length", chain(provider(sdktypes.ErrorKindRateLimit), provider(sdktypes.ErrorKindContextLength)), false},
	// TestARouterThatFailedOverFromAPassingFailureIsRetried in
	// orchestration/turn/native builds this chain through a real router: this package
	// may not import humagen's providers.
	{"chain: unavailable, then invalid model config", chain(provider(sdktypes.ErrorKindUnavailable), sdktypes.ErrInvalidModelConfig), false},
	{"chain: transient, then media unavailable", chain(provider(sdktypes.ErrorKindTransient), sdktypes.ErrMediaUnavailable), false},
	{"chain: canceled, then context length", chain(context.Canceled, provider(sdktypes.ErrorKindContextLength)), false},
	{"chain: context length, then rate limited", chain(provider(sdktypes.ErrorKindContextLength), provider(sdktypes.ErrorKindRateLimit)), false},
	{"chain in a chain: rate limited inside", chain(chain(provider(sdktypes.ErrorKindRateLimit), provider(sdktypes.ErrorKindAuth)), provider(sdktypes.ErrorKindContextLength)), false},
	{"chain, wrapped: rate limited, then context length", fmt.Errorf("turn: %w", chain(provider(sdktypes.ErrorKindRateLimit), provider(sdktypes.ErrorKindContextLength))), false},
	{"chain: output limit twice", chain(provider(sdktypes.ErrorKindTruncated), provider(sdktypes.ErrorKindTruncated)), true},
	{"chain: rate limited, then output limit", chain(provider(sdktypes.ErrorKindRateLimit), provider(sdktypes.ErrorKindTruncated)), false},
	{"chain: empty", chain(), false},
}

func TestRepeats(t *testing.T) {
	t.Parallel()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := failure.Repeats(tc.err); got != tc.repeats {
				t.Errorf("Repeats(%v) = %v, want %v", tc.err, got, tc.repeats)
			}
		})
	}
}

// The decision crosses a task boundary as it was made, through JSON, and the
// rebuilt error keeps its message and the sentinels it matched.
func TestTheDecisionSurvivesTheWire(t *testing.T) {
	t.Parallel()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			raw, err := json.Marshal(failure.Encode(tc.err))
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			var wire *failure.Wire
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			back := wire.Err()
			if tc.err == nil {
				if back != nil {
					t.Fatalf("a nil error came back as %v", back)
				}
				return
			}
			if back == nil {
				t.Fatal("the error came back nil")
			}
			if back.Error() != tc.err.Error() {
				t.Errorf("message %q, want %q", back.Error(), tc.err.Error())
			}
			wrapped := fmt.Errorf("task: %w", back)
			if got := failure.Repeats(wrapped); got != tc.repeats {
				t.Errorf("Repeats after the wire = %v, want %v", got, tc.repeats)
			}
			for _, sentinel := range []error{
				sdktypes.ErrMaxIterations, sdktypes.ErrRepeatedToolCalls, sdktypes.ErrToolErrorLimit,
				sdktypes.ErrContextLength, sdktypes.ErrInvalidModelConfig, sdktypes.ErrGuardrailTripped,
				sdktypes.ErrRateLimited, context.Canceled,
			} {
				if errors.Is(tc.err, sentinel) && !errors.Is(wrapped, sentinel) {
					t.Errorf("the error no longer matches %v", sentinel)
				}
			}
			if sdktypes.IsTransient(tc.err) != sdktypes.IsTransient(wrapped) {
				t.Errorf("IsTransient changed across the wire")
			}
		})
	}
}

// An error whose form carried no decision is retried, whatever it matches.
func TestAFormWithoutADecisionIsRetried(t *testing.T) {
	t.Parallel()
	var wire failure.Wire
	if err := json.Unmarshal([]byte(`{"error":{"message":"max iterations reached","kind":"permanent","retryable":false,"codes":["max_iterations"]}}`), &wire); err != nil {
		t.Fatal(err)
	}
	err := wire.Err()
	if !errors.Is(err, sdktypes.ErrMaxIterations) {
		t.Fatalf("the error does not match its sentinel: %v", err)
	}
	if failure.Repeats(err) {
		t.Error("Repeats is true for a form that did not say so")
	}
	if (&failure.Wire{}).Err() != nil || (*failure.Wire)(nil).Err() != nil {
		t.Error("an empty form is not a nil error")
	}
}

// A decision a Runtime already made is the answer, whatever the error matches.
func TestADecisionAlreadyMadeIsKept(t *testing.T) {
	t.Parallel()
	if failure.Repeats(fmt.Errorf("task: %w", turn.WithRepeats(sdktypes.ErrMaxIterations, false))) {
		t.Error("Repeats is true for an error decided not to repeat")
	}
	if !failure.Repeats(fmt.Errorf("task: %w", turn.WithRepeats(errors.New("boom"), true))) {
		t.Error("Repeats is false for an error decided to repeat")
	}
	if turn.WithRepeats(nil, true) != nil {
		t.Error("a nil error did not stay nil")
	}
	if _, ok := turn.Repeats(sdktypes.ErrMaxIterations); ok {
		t.Error("an unmarked error reports a decision")
	}
}
