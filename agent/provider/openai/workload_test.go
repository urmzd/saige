package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/openai/openai-go/v3/option"
	"github.com/urmzd/humagen-sdk/agent/provider/workload"
	"github.com/urmzd/humagen-sdk/agent/provider/workload/workloadtest"
	"github.com/urmzd/humagen-sdk/agent/types"
)

// fakeOpenAI answers OpenAI's token exchange and Chat Completions. Each
// exchange issues a new access token that lives expiresIn seconds.
type fakeOpenAI struct {
	*httptest.Server
	expiresIn         int
	failStatus        int
	failBody          string
	embeddingFailures int

	mu         sync.Mutex
	exchanges  []map[string]any
	issued     []string
	authHeader []string
	headers    []http.Header
	embeddings int
}

func newFakeOpenAI(t *testing.T, expiresIn int) *fakeOpenAI {
	f := &fakeOpenAI{expiresIn: expiresIn}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeOpenAI) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.URL.Path {
	case "/oauth/token":
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		f.exchanges = append(f.exchanges, body)
		if f.failStatus != 0 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(f.failStatus)
			body := f.failBody
			if body == "" {
				body = `{"error":"invalid_grant"}`
			}
			_, _ = io.WriteString(w, body)
			return
		}
		tok := fmt.Sprintf("openai-wif-test-%d", len(f.issued)+1)
		f.issued = append(f.issued, tok)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"access_token":%q,"issued_token_type":"urn:ietf:params:oauth:token-type:access_token","token_type":"Bearer","expires_in":%d}`, tok, f.expiresIn)
	case "/chat/completions":
		f.authHeader = append(f.authHeader, r.Header.Get("Authorization"))
		f.headers = append(f.headers, r.Header.Clone())
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, chunk(`"delta":{"content":"ok"}`)+finish("stop")+usageChunk+"data: [DONE]\n\n")
	case "/embeddings":
		f.embeddings++
		w.Header().Set("Content-Type", "application/json")
		if f.embeddings <= f.embeddingFailures {
			w.Header().Set("Retry-After-Ms", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"message":"slow down","type":"rate_limit"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.5,0.25]}],"model":"text-embedding-3-small"}`)
	default:
		http.NotFound(w, r)
	}
}

// toFake sends every request to the fake server, so the SDK's fixed
// exchange address (auth.openai.com) reaches it too.
type toFake struct{ target *url.URL }

func (t toFake) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host, r.Host = t.target.Scheme, t.target.Host, t.target.Host
	return http.DefaultTransport.RoundTrip(r)
}

func (f *fakeOpenAI) options() []Option {
	u, _ := url.Parse(f.URL)
	return []Option{WithBaseURL(f.URL), WithRequestOptions(option.WithHTTPClient(&http.Client{Transport: toFake{u}}))}
}

func gcpIdentity(t *testing.T, md *workloadtest.Metadata) *workload.Identity {
	t.Helper()
	src, err := workload.NewGCP(workload.GCPConfig{Audience: "https://api.openai.com/v1", MetadataURL: md.URL})
	if err != nil {
		t.Fatal(err)
	}
	return &workload.Identity{Source: src, IdentityProvider: "idp_placeholder", ServiceAccount: "sa_placeholder"}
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
// exchanges again once that token has expired.
func TestWorkloadIdentityExchangesAndRefreshes(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-env-must-not-be-used")
	md := workloadtest.NewMetadata(t)
	api := newFakeOpenAI(t, 0) // expired at once: every request exchanges
	a, err := New(Config{Identity: gcpIdentity(t, md), Model: "gpt-4o"}, api.options()...)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := streamOnce(t, a); err != nil {
			t.Fatal(err)
		}
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	if len(api.issued) != 2 || len(api.authHeader) != 2 {
		t.Fatalf("exchanges = %d, requests = %d", len(api.issued), len(api.authHeader))
	}
	for i, h := range api.authHeader {
		if h != "Bearer "+api.issued[i] {
			t.Fatalf("request %d sent %q, want the token from exchange %d", i, h, i)
		}
	}
	ex := api.exchanges[0]
	if ex["grant_type"] != "urn:ietf:params:oauth:grant-type:token-exchange" || ex["subject_token"] != md.Tokens()[0] ||
		ex["subject_token_type"] != "urn:ietf:params:oauth:token-type:id_token" ||
		ex["identity_provider_id"] != "idp_placeholder" || ex["service_account_id"] != "sa_placeholder" {
		t.Fatalf("exchange body = %v", ex)
	}
	if md.Requests() != 1 {
		t.Fatalf("metadata requests = %d, want 1: the ID token lives an hour", md.Requests())
	}
}

// The headers the SDK takes from the environment are not sent with a
// workload identity's token; a header the caller sets is.
func TestWorkloadIdentityDropsEnvironmentHeaders(t *testing.T) {
	t.Setenv("OPENAI_ORG_ID", "org-env")
	t.Setenv("OPENAI_PROJECT_ID", "proj-env")
	t.Setenv("OPENAI_CUSTOM_HEADERS", "X-Env-One: 1\nX-Env-Two: 2")
	md := workloadtest.NewMetadata(t)
	api := newFakeOpenAI(t, 3600)
	opts := append(api.options(), WithRequestOptions(option.WithHeader("X-Caller", "kept")))
	a, err := New(Config{Identity: gcpIdentity(t, md), Model: "gpt-4o"}, opts...)
	if err != nil {
		t.Fatal(err)
	}
	if err := streamOnce(t, a); err != nil {
		t.Fatal(err)
	}
	api.mu.Lock()
	h := api.headers[0]
	api.mu.Unlock()
	for _, name := range []string{"OpenAI-Organization", "OpenAI-Project", "X-Env-One", "X-Env-Two"} {
		if v := h.Get(name); v != "" {
			t.Errorf("%s: %q was sent", name, v)
		}
	}
	if h.Get("X-Caller") != "kept" {
		t.Errorf("the caller's header was dropped: %v", h)
	}

	// With a key, the environment's headers are still sent.
	keyed, err := New(Config{APIKey: "k", Model: "gpt-4o"}, api.options()...)
	if err != nil {
		t.Fatal(err)
	}
	if err := streamOnce(t, keyed); err != nil {
		t.Fatal(err)
	}
	api.mu.Lock()
	h = api.headers[1]
	api.mu.Unlock()
	if h.Get("OpenAI-Project") != "proj-env" || h.Get("X-Env-One") != "1" {
		t.Errorf("a keyed adapter lost the environment's headers: %v", h)
	}
}

// Adapters built from one Identity share the access token.
func TestWorkloadIdentitySharesTheTokenAcrossAdapters(t *testing.T) {
	md := workloadtest.NewMetadata(t)
	api := newFakeOpenAI(t, 3600)
	id := gcpIdentity(t, md)
	for range 3 {
		a, err := New(Config{Identity: id, Model: "gpt-4o"}, api.options()...)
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

// A projected Kubernetes token in a file is sent as a JWT.
func TestWorkloadIdentityFromATokenFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("projected.token.value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	api := newFakeOpenAI(t, 3600)
	id := &workload.Identity{Source: workload.File(path), IdentityProvider: "idp_placeholder", ServiceAccount: "sa_placeholder"}
	a, err := New(Config{Identity: id, Model: "gpt-4o"}, api.options()...)
	if err != nil {
		t.Fatal(err)
	}
	if err := streamOnce(t, a); err != nil {
		t.Fatal(err)
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	if ex := api.exchanges[0]; ex["subject_token"] != "projected.token.value" || ex["subject_token_type"] != "urn:ietf:params:oauth:token-type:jwt" {
		t.Fatalf("exchange body = %v", ex)
	}
}

func TestWorkloadIdentityFailedExchangeIsAnError(t *testing.T) {
	md := workloadtest.NewMetadata(t)
	api := newFakeOpenAI(t, 3600)
	api.failStatus = http.StatusUnauthorized
	a, err := New(Config{Identity: gcpIdentity(t, md), Model: "gpt-4o"}, api.options()...)
	if err != nil {
		t.Fatal(err)
	}
	err = streamOnce(t, a)
	if err == nil {
		t.Fatal("a refused exchange streamed")
	}
	t.Logf("refused exchange: %v", err)
	if !strings.Contains(err.Error(), "invalid_grant") {
		t.Fatalf("err = %v", err)
	}
	api.mu.Lock()
	defer api.mu.Unlock()
	if len(api.authHeader) != 0 {
		t.Fatalf("a chat request was sent without a token: %v", api.authHeader)
	}
}

func TestWorkloadIdentityConfigIsChecked(t *testing.T) {
	src := workload.File("/nonexistent")
	for name, cfg := range map[string]Config{
		"key and identity":     {APIKey: "k", Identity: &workload.Identity{Source: src, IdentityProvider: "p", ServiceAccount: "s"}, Model: "gpt-4o"},
		"no source":            {Identity: &workload.Identity{IdentityProvider: "p", ServiceAccount: "s"}, Model: "gpt-4o"},
		"no identity provider": {Identity: &workload.Identity{Source: src, ServiceAccount: "s"}, Model: "gpt-4o"},
		"no service account":   {Identity: &workload.Identity{Source: src, IdentityProvider: "p"}, Model: "gpt-4o"},
		"anthropic's field":    {Identity: &workload.Identity{Source: src, IdentityProvider: "p", ServiceAccount: "s", FederationRule: "fdrl_x"}, Model: "gpt-4o"},
	} {
		if _, err := New(cfg); !errors.Is(err, types.ErrInvalidConfig) {
			t.Errorf("%s: err = %v", name, err)
		}
		if _, err := NewEmbedder(cfg); !errors.Is(err, types.ErrInvalidConfig) {
			t.Errorf("%s: embedder err = %v", name, err)
		}
	}
}
