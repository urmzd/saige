package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/urmzd/humagen-sdk/agent/provider/workload"
	"github.com/urmzd/humagen-sdk/agent/provider/workload/workloadtest"
	"github.com/urmzd/humagen-sdk/agent/types"
)

// fakeAnthropic answers the federation exchange and the Messages API. Each
// exchange issues a new access token that lives expiresIn seconds.
type fakeAnthropic struct {
	*httptest.Server
	expiresIn  int
	failStatus int

	mu         sync.Mutex
	exchanges  []map[string]any
	issued     []string
	authHeader []string
	apiKeys    []string
}

func newFakeAnthropic(t *testing.T, expiresIn int) *fakeAnthropic {
	f := &fakeAnthropic{expiresIn: expiresIn}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeAnthropic) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.URL.Path {
	case "/v1/oauth/token":
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		f.exchanges = append(f.exchanges, body)
		if f.failStatus != 0 {
			w.WriteHeader(f.failStatus)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"authentication_error","message":"Authentication failed"}}`)
			return
		}
		tok := fmt.Sprintf("sk-ant-oat01-test-%d", len(f.issued)+1)
		f.issued = append(f.issued, tok)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"access_token":%q,"token_type":"Bearer","expires_in":%d}`, tok, f.expiresIn)
	case "/v1/messages":
		f.authHeader = append(f.authHeader, r.Header.Get("Authorization"))
		f.apiKeys = append(f.apiKeys, r.Header.Get("X-Api-Key"))
		w.Header().Set("Content-Type", "text/event-stream")
		for _, e := range []sseEvent{{"message_start", evStart}, {"message_delta", evMessageDelta("end_turn", 1)}, {"message_stop", evStop}} {
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e.kind, e.data)
		}
	default:
		http.NotFound(w, r)
	}
}

func identity(t *testing.T, md *workloadtest.Metadata) *workload.Identity {
	t.Helper()
	src, err := workload.NewGCP(workload.GCPConfig{Audience: "https://api.anthropic.com", MetadataURL: md.URL})
	if err != nil {
		t.Fatal(err)
	}
	return &workload.Identity{
		Source:         src,
		FederationRule: "fdrl_placeholder",
		Organization:   "00000000-0000-0000-0000-000000000000",
		ServiceAccount: "svac_placeholder",
		Workspace:      "wrkspc_placeholder",
	}
}

func streamOnce(t *testing.T, a *Adapter) error {
	t.Helper()
	ch, err := a.Stream(context.Background(), types.Request{Messages: types.ForModel([]types.Message{types.UserMsg(types.Text("hi"))})})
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

// A model with a workload identity sends no key: the SDK exchanges the
// metadata server's ID token and sends the bearer token it gets back, and
// exchanges again when that token expires.
func TestWorkloadIdentityExchangesAndRefreshes(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-env-must-not-be-used")
	md := workloadtest.NewMetadata(t)
	// One second of life is inside the SDK's mandatory refresh window, so
	// every request exchanges again.
	api := newFakeAnthropic(t, 1)
	id := identity(t, md)
	for range 2 {
		a, err := New(Config{Identity: id, Model: "claude-haiku-5-5"}, WithBaseURL(api.URL))
		if err != nil {
			t.Fatal(err)
		}
		if err := streamOnce(t, a); err != nil {
			t.Fatal(err)
		}
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	for i, k := range api.apiKeys {
		if k != "" {
			t.Fatalf("request %d sent an API key", i)
		}
	}
	if len(api.issued) != 2 || len(api.authHeader) != 2 {
		t.Fatalf("exchanges = %d, requests = %d", len(api.issued), len(api.authHeader))
	}
	for i, h := range api.authHeader {
		if h != "Bearer "+api.issued[i] {
			t.Fatalf("request %d sent %q, want the token from exchange %d", i, h, i)
		}
	}
	ex := api.exchanges[0]
	if ex["grant_type"] != "urn:ietf:params:oauth:grant-type:jwt-bearer" || ex["assertion"] != md.Tokens()[0] ||
		ex["federation_rule_id"] != "fdrl_placeholder" || ex["organization_id"] != "00000000-0000-0000-0000-000000000000" ||
		ex["service_account_id"] != "svac_placeholder" || ex["workspace_id"] != "wrkspc_placeholder" {
		t.Fatalf("exchange body = %v", ex)
	}
	// The ID token lives an hour, so the second exchange reuses it.
	if md.Requests() != 1 {
		t.Fatalf("metadata requests = %d, want 1", md.Requests())
	}
}

// Adapters built from one Identity share the access token: a token with
// time left is not exchanged again for a new adapter.
func TestWorkloadIdentitySharesTheTokenAcrossAdapters(t *testing.T) {
	md := workloadtest.NewMetadata(t)
	api := newFakeAnthropic(t, 3600)
	id := identity(t, md)
	for range 3 {
		a, err := New(Config{Identity: id, Model: "claude-haiku-5-5"}, WithBaseURL(api.URL))
		if err != nil {
			t.Fatal(err)
		}
		if err := streamOnce(t, a); err != nil {
			t.Fatal(err)
		}
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	if len(api.issued) != 1 || len(api.authHeader) != 3 {
		t.Fatalf("exchanges = %d, requests = %d", len(api.issued), len(api.authHeader))
	}
}

// paths records the path of every request a client sends.
type paths struct {
	mu   sync.Mutex
	seen []string
}

func (p *paths) RoundTrip(r *http.Request) (*http.Response, error) {
	p.mu.Lock()
	p.seen = append(p.seen, r.URL.Path)
	p.mu.Unlock()
	return http.DefaultTransport.RoundTrip(r)
}

// A caller's HTTP client carries the exchange too, not only the API calls,
// and adapters given the same client still share one token.
func TestWorkloadIdentityExchangesWithTheCallersClient(t *testing.T) {
	md := workloadtest.NewMetadata(t)
	api := newFakeAnthropic(t, 3600)
	id := identity(t, md)
	seen := &paths{}
	client := &http.Client{Transport: seen}
	for range 2 {
		a, err := New(Config{Identity: id, Model: "claude-haiku-5-5"}, WithBaseURL(api.URL), WithRequestOptions(option.WithHTTPClient(client)))
		if err != nil {
			t.Fatal(err)
		}
		if err := streamOnce(t, a); err != nil {
			t.Fatal(err)
		}
	}
	seen.mu.Lock()
	defer seen.mu.Unlock()
	want := []string{"/v1/oauth/token", "/v1/messages", "/v1/messages"}
	if strings.Join(seen.seen, " ") != strings.Join(want, " ") {
		t.Fatalf("the caller's client sent %v, want %v", seen.seen, want)
	}
}

func TestWorkloadIdentityFailedExchangeIsAnError(t *testing.T) {
	md := workloadtest.NewMetadata(t)
	api := newFakeAnthropic(t, 3600)
	api.failStatus = http.StatusUnauthorized
	a, err := New(Config{Identity: identity(t, md), Model: "claude-haiku-5-5"}, WithBaseURL(api.URL))
	if err != nil {
		t.Fatal(err)
	}
	err = streamOnce(t, a)
	if err == nil {
		t.Fatal("a refused exchange streamed")
	}
	t.Logf("refused exchange: %v", err)
	if !strings.Contains(err.Error(), "credentials token") || !strings.Contains(err.Error(), "401") {
		t.Fatalf("err = %v", err)
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	if len(api.authHeader) != 0 {
		t.Fatalf("a message request was sent without a token: %v", api.authHeader)
	}
}

func TestWorkloadIdentityMetadataFailureIsAnError(t *testing.T) {
	md := workloadtest.NewMetadata(t)
	md.Fail = http.StatusNotFound
	api := newFakeAnthropic(t, 3600)
	a, err := New(Config{Identity: identity(t, md), Model: "claude-haiku-5-5"}, WithBaseURL(api.URL))
	if err != nil {
		t.Fatal(err)
	}
	if err := streamOnce(t, a); err == nil || !strings.Contains(err.Error(), "gcp metadata server answered 404") {
		t.Fatalf("err = %v", err)
	}
}

func TestWorkloadIdentityConfigIsChecked(t *testing.T) {
	md := workloadtest.NewMetadata(t)
	full := identity(t, md)
	for name, cfg := range map[string]Config{
		"key and identity":   {APIKey: "k", Identity: full, Model: "claude-haiku-5-5"},
		"no source":          {Identity: &workload.Identity{FederationRule: "fdrl_x", Organization: "o"}, Model: "claude-haiku-5-5"},
		"no federation rule": {Identity: &workload.Identity{Source: full.Source, Organization: "o"}, Model: "claude-haiku-5-5"},
		"no organization":    {Identity: &workload.Identity{Source: full.Source, FederationRule: "fdrl_x"}, Model: "claude-haiku-5-5"},
		"openai's field":     {Identity: &workload.Identity{Source: full.Source, FederationRule: "fdrl_x", Organization: "o", IdentityProvider: "p"}, Model: "claude-haiku-5-5"},
	} {
		if _, err := New(cfg); !errors.Is(err, types.ErrInvalidConfig) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}
