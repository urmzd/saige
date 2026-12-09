package openai

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openai/openai-go/v3/packages/ssestream"
	"github.com/urmzd/humagen-sdk/agent/provider/fallback"
	"github.com/urmzd/humagen-sdk/agent/provider/retry"
	"github.com/urmzd/humagen-sdk/agent/provider/workload/workloadtest"
	"github.com/urmzd/humagen-sdk/agent/types"
	"github.com/urmzd/humagen-sdk/internal/must"
	"github.com/urmzd/humagen-sdk/rag/embedderregistry"
	ragtypes "github.com/urmzd/humagen-sdk/rag/types"
)

// stream sends one request through p and returns the error that ended it.
func stream(p types.Provider) error {
	ch, err := p.Stream(context.Background(), types.Request{Messages: types.ForModel([]types.Message{types.UserMsg(types.Text("hi"))})})
	if err != nil {
		return err
	}
	for d := range ch {
		if e, ok := d.(types.ErrorDelta); ok {
			return e.Error
		}
	}
	return nil
}

// backup is a fallback member that answers and counts its calls.
type backup struct{ calls atomic.Int32 }

func (b *backup) Stream(context.Context, types.Request) (<-chan types.Delta, error) {
	b.calls.Add(1)
	ch := make(chan types.Delta, 1)
	ch <- types.PartDelta{Text: "from backup"}
	close(ch)
	return ch, nil
}

// failure is one way a workload identity can fail.
type failure struct {
	name     string
	exchange int // status of the failed exchange, 0 for none
	metadata int // status of the failed metadata request, 0 for none
	down     bool
	kind     types.ErrorKind
	status   int
}

var failures = []failure{
	{name: "exchange 400 invalid_grant", exchange: 400, kind: types.ErrorKindAuth, status: 400},
	{name: "exchange 401", exchange: 401, kind: types.ErrorKindAuth, status: 401},
	{name: "exchange 403", exchange: 403, kind: types.ErrorKindAuth, status: 403},
	{name: "exchange 429", exchange: 429, kind: types.ErrorKindRateLimit, status: 429},
	{name: "exchange 500", exchange: 500, kind: types.ErrorKindUnavailable, status: 500},
	{name: "exchange 503", exchange: 503, kind: types.ErrorKindUnavailable, status: 503},
	{name: "exchange 418", exchange: 418, kind: types.ErrorKindPermanent, status: 418},
	{name: "metadata 401", metadata: 401, kind: types.ErrorKindAuth, status: 401},
	{name: "metadata 403", metadata: 403, kind: types.ErrorKindAuth, status: 403},
	{name: "metadata 404", metadata: 404, kind: types.ErrorKindPermanent, status: 404},
	{name: "metadata 429", metadata: 429, kind: types.ErrorKindRateLimit, status: 429},
	{name: "metadata 500", metadata: 500, kind: types.ErrorKindUnavailable, status: 500},
	{name: "metadata 503", metadata: 503, kind: types.ErrorKindUnavailable, status: 503},
	{name: "metadata unreachable", down: true, kind: types.ErrorKindUnavailable},
}

// newFailing builds an adapter whose workload identity fails as f says, and
// returns it with the fake servers, so a test can count their requests.
func newFailing(t *testing.T, f failure) (*Adapter, *fakeOpenAI, *workloadtest.Metadata) {
	t.Helper()
	md := workloadtest.NewMetadata(t)
	api := newFakeOpenAI(t, 3600)
	api.failStatus = f.exchange
	md.Fail = f.metadata
	id := gcpIdentity(t, md)
	if f.down {
		md.Close()
	}
	a, err := New(Config{Identity: id, Model: "gpt-4o"}, api.options()...)
	if err != nil {
		t.Fatal(err)
	}
	return a, api, md
}

func exchangeCount(api *fakeOpenAI) int {
	api.mu.Lock()
	defer api.mu.Unlock()
	return len(api.exchanges)
}

func TestWorkloadIdentityEmbedderDoesNotStackExchangeRetries(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts []Option
	}{
		{name: "SDK retries"},
		{name: "decorator retries", opts: []Option{WithMaxRetries(0)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newFakeOpenAI(t, 3600)
			api.failStatus = http.StatusServiceUnavailable
			id := gcpIdentity(t, workloadtest.NewMetadata(t))
			emb := must.Get(NewEmbedder(Config{Identity: id, Model: "text-embedding-3-small"}, append(api.options(), tc.opts...)...))
			retrying := embedderregistry.NewRetrying(embedderregistry.Text(emb), retry.Config{
				MaxAttempts: 3, BaseDelay: time.Millisecond, DisableJitter: true, ShouldRetry: types.IsTransient,
			})
			_, err := retrying.Embed(t.Context(), []ragtypes.ContentVariant{{Text: "hi"}})
			var pe *types.ProviderError
			if !types.IsUnavailable(err) || !errors.As(err, &pe) || pe.Code != http.StatusServiceUnavailable {
				t.Fatalf("err = %v, want unavailable exchange with HTTP 503", err)
			}
			if got := exchangeCount(api); got != 3 {
				t.Fatalf("exchange requests = %d, want 3", got)
			}
		})
	}
}

func TestWorkloadIdentityEmbedderRetriesAuthenticatedAPIRequests(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts []Option
	}{
		{name: "SDK retries"},
		{name: "decorator retries", opts: []Option{WithMaxRetries(0)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := newFakeOpenAI(t, 3600)
			api.embeddingFailures = 1
			id := gcpIdentity(t, workloadtest.NewMetadata(t))
			emb := must.Get(NewEmbedder(Config{Identity: id, Model: "text-embedding-3-small"}, append(api.options(), tc.opts...)...))
			retrying := embedderregistry.NewRetrying(embedderregistry.Text(emb), retry.Config{BaseDelay: time.Millisecond})
			vectors, err := retrying.Embed(t.Context(), []ragtypes.ContentVariant{{Text: "hi"}})
			if err != nil || len(vectors) != 1 || len(vectors[0]) != 2 {
				t.Fatalf("embeddings = %v, err = %v", vectors, err)
			}
			api.mu.Lock()
			defer api.mu.Unlock()
			if len(api.exchanges) != 1 || api.embeddings != 2 {
				t.Fatalf("exchanges = %d, embedding requests = %d, want 1 and 2", len(api.exchanges), api.embeddings)
			}
		})
	}
}

// A failed identity token exchange is classified by what went wrong, not
// always permanent, and its message holds no token.
func TestWorkloadIdentityFailureKind(t *testing.T) {
	for _, f := range failures {
		t.Run(f.name, func(t *testing.T) {
			a, api, md := newFailing(t, f)
			err := stream(a)
			if err == nil {
				t.Fatal("a failed identity streamed")
			}
			if got := types.KindOf(err); got != f.kind {
				t.Fatalf("kind = %v, want %v; err = %v", got, f.kind, err)
			}
			var pe *types.ProviderError
			if !errors.As(err, &pe) || pe.Code != f.status {
				t.Fatalf("err = %#v, want a ProviderError with code %d", err, f.status)
			}
			if f.kind == types.ErrorKindAuth != types.IsAuth(err) ||
				f.kind == types.ErrorKindUnavailable != types.IsUnavailable(err) ||
				f.kind == types.ErrorKindRateLimit != types.IsRateLimit(err) {
				t.Fatalf("sentinels disagree with kind %v: %v", f.kind, err)
			}
			if f.kind.Transient() != types.IsTransient(err) {
				t.Fatalf("transient = %v for %v", types.IsTransient(err), f.kind)
			}
			for _, tok := range md.Tokens() {
				if strings.Contains(err.Error(), tok) {
					t.Fatalf("the error holds the identity token: %v", err)
				}
			}
			api.mu.Lock()
			defer api.mu.Unlock()
			for _, ex := range api.exchanges {
				if a, _ := ex["subject_token"].(string); a != "" && strings.Contains(err.Error(), a) {
					t.Fatalf("the error holds the subject token: %v", err)
				}
			}
			if len(api.authHeader) != 0 {
				t.Fatalf("a message request went out without a token: %v", api.authHeader)
			}
		})
	}
}

// Retry retries a failed exchange when its kind is retryable, and only then.
func TestWorkloadIdentityFailureRetry(t *testing.T) {
	const attempts = 3
	for _, f := range failures {
		t.Run(f.name, func(t *testing.T) {
			a, api, md := newFailing(t, f)
			p := must.Get(retry.New(a, retry.Config{MaxAttempts: attempts, BaseDelay: time.Millisecond, MaxDelay: time.Millisecond, DisableJitter: true}))
			if err := stream(p); types.KindOf(err) != f.kind {
				t.Fatalf("kind = %v, want %v; err = %v", types.KindOf(err), f.kind, err)
			}
			want := 1
			if f.kind.Transient() {
				want = attempts
			}
			got := exchangeCount(api)
			if f.metadata != 0 || f.down {
				got = md.Requests()
			}
			if f.down {
				return // a closed server counts no request
			}
			if got != want {
				t.Fatalf("identity requests = %d, want %d", got, want)
			}
		})
	}
}

// A fallback rule that names the kind moves on to the next member, and one
// that names another kind does not.
func TestWorkloadIdentityFailureFallback(t *testing.T) {
	conditions := []string{fallback.OnAuth, fallback.OnUnavailable, fallback.OnRateLimit, fallback.OnTransient, fallback.OnAny}
	for _, f := range failures {
		for _, cond := range conditions {
			t.Run(f.name+"/"+cond, func(t *testing.T) {
				a, _, _ := newFailing(t, f)
				rule := must.Get(fallback.Rule(cond))
				b := &backup{}
				p := must.Get(fallback.New(fallback.Config{Providers: []types.Provider{a, b}, FallbackOn: rule}))
				err := stream(p)
				want := false
				switch cond {
				case fallback.OnAuth:
					want = f.kind == types.ErrorKindAuth
				case fallback.OnUnavailable:
					want = f.kind == types.ErrorKindUnavailable
				case fallback.OnRateLimit:
					want = f.kind == types.ErrorKindRateLimit
				case fallback.OnTransient:
					want = f.kind.Transient()
				case fallback.OnAny:
					want = true
				}
				if fell := b.calls.Load() == 1; fell != want {
					t.Fatalf("fell back = %v, want %v; err = %v", fell, want, err)
				}
				if want && err != nil {
					t.Fatalf("the backup answered but err = %v", err)
				}
				if !want && types.KindOf(err) != f.kind {
					t.Fatalf("kind = %v, want %v; err = %v", types.KindOf(err), f.kind, err)
				}
			})
		}
	}
}

// The status of a refused exchange survives the wrapping, whatever else the
// server sends back.
func TestWorkloadIdentityFailureNeedsNoBody(t *testing.T) {
	a, _, _ := newFailing(t, failure{exchange: http.StatusServiceUnavailable})
	if err := stream(a); !types.IsUnavailable(err) {
		t.Fatalf("err = %v", err)
	}
}

// The OAuth error code of a refused exchange decides its kind, not the
// status alone: a 400 that reports an outage is an outage.
func TestWorkloadIdentityOAuthCodeKind(t *testing.T) {
	for _, tc := range []struct {
		code   string
		status int
		kind   types.ErrorKind
	}{
		{"invalid_grant", 400, types.ErrorKindAuth},
		{"invalid_client", 401, types.ErrorKindAuth},
		{"invalid_subject_token", 400, types.ErrorKindAuth},
		{"unauthorized_client", 400, types.ErrorKindAuth},
		{"access_denied", 403, types.ErrorKindAuth},
		{"temporarily_unavailable", 400, types.ErrorKindUnavailable},
		{"temporarily_unavailable", 503, types.ErrorKindUnavailable},
		{"server_error", 400, types.ErrorKindUnavailable},
		{"server_error", 500, types.ErrorKindUnavailable},
		{"unknown_code", 400, types.ErrorKindAuth},
		{"unknown_code", 401, types.ErrorKindAuth},
	} {
		t.Run(fmt.Sprintf("%s/%d", tc.code, tc.status), func(t *testing.T) {
			md := workloadtest.NewMetadata(t)
			api := newFakeOpenAI(t, 3600)
			api.failStatus = tc.status
			api.failBody = fmt.Sprintf(`{"error":%q}`, tc.code)
			a, err := New(Config{Identity: gcpIdentity(t, md), Model: "gpt-4o"}, api.options()...)
			if err != nil {
				t.Fatal(err)
			}
			p := must.Get(retry.New(a, retry.Config{MaxAttempts: 3, BaseDelay: time.Millisecond, MaxDelay: time.Millisecond}))
			err = stream(p)
			if got := types.KindOf(err); got != tc.kind {
				t.Fatalf("kind = %v, want %v; err = %v", got, tc.kind, err)
			}
			var pe *types.ProviderError
			if !errors.As(err, &pe) || pe.Code != tc.status {
				t.Fatalf("err = %#v, want code %d", err, tc.status)
			}
			want := 1
			if tc.kind.Transient() {
				want = 3
			}
			if got := exchangeCount(api); got != want {
				t.Fatalf("exchanges = %d, want %d", got, want)
			}
		})
	}
}

// An adapter with an API key has no exchange: an error that only reads like
// one stays what the generic classifier makes of it.
func TestKeyedAdapterErrorIsNotAnExchangeFailure(t *testing.T) {
	a, err := New(Config{APIKey: "k", Model: "gpt-4o"})
	if err != nil {
		t.Fatal(err)
	}
	for _, msg := range []string{"tool said: token exchange failed with status 503", "tool said: OAuth error (status 401): invalid_grant"} {
		out := a.classify(errors.New(msg), true)
		var pe *types.ProviderError
		if !errors.As(out, &pe) || pe.Code != 0 || pe.Kind != types.ErrorKindPermanent {
			t.Fatalf("%q classified as %#v", msg, out)
		}
	}
}

// An error event inside a stream is classified as an event, on a workload
// adapter as on a keyed one, whatever its text says.
func TestFederatedStreamEventIsNotAnExchangeFailure(t *testing.T) {
	ev := &ssestream.StreamError{
		Message: "token exchange failed with status 401",
		Event:   ssestream.Event{Type: "error", Data: []byte(`{"error":{"type":"server_error","message":"token exchange failed with status 401"}}`)},
	}
	for _, federated := range []bool{false, true} {
		out := classifyOpenAIError("m", ev, true, federated)
		var pe *types.ProviderError
		if !errors.As(out, &pe) || pe.Code != 0 || pe.Kind != types.ErrorKindUnavailable {
			t.Fatalf("federated=%v: classified as %#v", federated, out)
		}
	}
}
