package workload

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/urmzd/humagen-sdk/agent/types"
)

// DefaultMetadataURL is the Google metadata server every Google Cloud
// workload reaches, including a GKE pod with Workload Identity.
const DefaultMetadataURL = "http://metadata.google.internal"

// identityPath is the metadata server's ID token endpoint for the
// workload's own service account.
const identityPath = "/computeMetadata/v1/instance/service-accounts/default/identity"

// DefaultRefreshBefore is how long before its expiry a cached GCP ID token
// is fetched again.
const DefaultRefreshBefore = 5 * time.Minute

// FetchTimeout bounds one metadata request, as openai-go's
// GCPIDTokenProvider does.
const FetchTimeout = 5 * time.Second

// maxTokenBytes bounds an identity token read from a server or a file.
const maxTokenBytes = 64 << 10

// GCPConfig configures a GCP Source.
type GCPConfig struct {
	// Audience is the aud claim the ID token carries. It must equal the
	// audience the provider's federation rule expects, such as
	// https://api.anthropic.com. Required.
	Audience string
	// MetadataURL is the metadata server's address. Empty is
	// DefaultMetadataURL. Tests point it at a fake server.
	MetadataURL string
	// HTTPClient sends the metadata request. Nil is http.DefaultClient's
	// transport. Each request is bounded by FetchTimeout either way.
	HTTPClient *http.Client
	// RefreshBefore is how long before expiry a cached token is replaced.
	// Zero is DefaultRefreshBefore.
	RefreshBefore time.Duration
}

// GCP is a Source that reads a Google-signed ID token from the metadata
// server. It asks for format=full, so the token carries the service
// account's email claim. It caches the token and fetches a new one
// RefreshBefore its expiry. It is safe for concurrent use: callers that
// need a new token share one fetch, and each waits only as long as its own
// context allows. It never prints its token (String, GoString, LogValue).
type GCP struct {
	cfg      GCPConfig
	endpoint string
	now      func() time.Time
	timeout  time.Duration

	mu       sync.Mutex
	token    string
	expiry   time.Time
	inflight *gcpFetch
}

// gcpFetch is one metadata request that several callers may wait on.
type gcpFetch struct {
	done chan struct{}
	tok  string
	err  error
}

// NewGCP returns a GCP Source. An empty audience or a malformed metadata
// address wraps ErrInvalid.
func NewGCP(cfg GCPConfig) (*GCP, error) {
	if cfg.Audience == "" {
		return nil, fmt.Errorf("%w: gcp source needs an audience", ErrInvalid)
	}
	base := cfg.MetadataURL
	if base == "" {
		base = DefaultMetadataURL
	}
	u, err := url.Parse(strings.TrimSuffix(base, "/") + identityPath)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("%w: gcp metadata address %q", ErrInvalid, base)
	}
	u.RawQuery = url.Values{"audience": {cfg.Audience}, "format": {"full"}}.Encode()
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{}
	}
	if cfg.RefreshBefore <= 0 {
		cfg.RefreshBefore = DefaultRefreshBefore
	}
	return &GCP{cfg: cfg, endpoint: u.String(), now: time.Now, timeout: FetchTimeout}, nil
}

// Kind implements Source: the metadata server returns an ID token.
func (g *GCP) Kind() Kind { return IDToken }

// String describes the source without its token.
func (g *GCP) String() string { return fmt.Sprintf("workload.GCP{audience: %q}", g.cfg.Audience) }

// GoString is String, so %#v does not print the token either.
func (g *GCP) GoString() string { return g.String() }

// LogValue implements slog.LogValuer without the token.
func (g *GCP) LogValue() slog.Value {
	return slog.GroupValue(slog.String("source", "gcp"), slog.String("audience", g.cfg.Audience))
}

// Token implements Source. It returns the cached token while more than
// RefreshBefore of its life remains, and otherwise fetches a new one. A
// fetch already under way is shared. The fetch runs apart from ctx, bounded
// by FetchTimeout, so one caller giving up does not fail the others; ctx
// only bounds how long this caller waits.
func (g *GCP) Token(ctx context.Context) (string, error) {
	g.mu.Lock()
	if g.token != "" && g.now().Add(g.cfg.RefreshBefore).Before(g.expiry) {
		tok := g.token
		g.mu.Unlock()
		return tok, nil
	}
	f := g.inflight
	if f == nil {
		f = &gcpFetch{done: make(chan struct{})}
		g.inflight = f
		go g.run(context.WithoutCancel(ctx), f)
	}
	g.mu.Unlock()
	select {
	case <-f.done:
		return f.tok, f.err
	case <-ctx.Done():
		return "", fmt.Errorf("workload identity: waiting for the gcp metadata server: %w", ctx.Err())
	}
}

// run makes one metadata request and publishes its result to every waiter.
func (g *GCP) run(ctx context.Context, f *gcpFetch) {
	ctx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()
	tok, err := g.fetch(ctx)
	g.mu.Lock()
	defer g.mu.Unlock()
	if err == nil {
		g.token, g.expiry = "", time.Time{}
		if exp, ok := expiryOf(tok); ok {
			g.token, g.expiry = tok, exp
		}
	}
	f.tok, f.err = tok, err
	g.inflight = nil
	close(f.done)
}

func (g *GCP) fetch(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.endpoint, nil)
	if err != nil {
		return "", fmt.Errorf("workload identity: gcp metadata request: %w", err)
	}
	req.Header.Set("Metadata-Flavor", "Google")
	client := *g.cfg.HTTPClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := client.Do(req)
	if err != nil {
		return "", &Error{Kind: types.ErrorKindUnavailable, Err: fmt.Errorf("workload identity: gcp metadata server unreachable: %w", err)}
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(res.Body, maxTokenBytes+1))
	if err != nil {
		return "", &Error{Kind: types.ErrorKindUnavailable, Err: fmt.Errorf("workload identity: gcp metadata read: %w", err)}
	}
	if res.StatusCode != http.StatusOK {
		return "", &Error{
			Kind:   StatusKind(res.StatusCode, false),
			Status: res.StatusCode,
			Err:    fmt.Errorf("workload identity: gcp metadata server answered %d: %s", res.StatusCode, snippet(body)),
		}
	}
	if res.Header.Get("Metadata-Flavor") != "Google" {
		return "", fmt.Errorf("workload identity: gcp metadata answer lacks Metadata-Flavor: Google")
	}
	if len(body) > maxTokenBytes {
		return "", fmt.Errorf("workload identity: gcp metadata token is larger than %d bytes", maxTokenBytes)
	}
	tok := strings.TrimSpace(string(body))
	if tok == "" {
		return "", fmt.Errorf("workload identity: gcp metadata server returned an empty token")
	}
	return tok, nil
}

// File returns a Source that reads a JWT from path on every call, such as a
// projected Kubernetes service account token that the kubelet rotates.
// Surrounding whitespace is trimmed, and an empty file is an error.
func File(path string) Source { return fileSource(path) }

type fileSource string

func (fileSource) Kind() Kind { return JWT }

func (f fileSource) Token(context.Context) (string, error) {
	h, err := os.Open(string(f))
	if err != nil {
		return "", fmt.Errorf("workload identity: token file: %w", err)
	}
	defer func() { _ = h.Close() }()
	b, err := io.ReadAll(io.LimitReader(h, maxTokenBytes+1))
	if err != nil {
		return "", fmt.Errorf("workload identity: token file: %w", err)
	}
	if len(b) > maxTokenBytes {
		return "", fmt.Errorf("workload identity: token file %s is larger than %d bytes", string(f), maxTokenBytes)
	}
	tok := strings.TrimSpace(string(b))
	if tok == "" {
		return "", fmt.Errorf("workload identity: token file %s is empty", string(f))
	}
	return tok, nil
}

// expiryOf reads a JWT's exp claim, without checking its signature: the
// value only decides when to fetch again. ok is false for a token whose
// expiry cannot be read, which is then not cached.
func expiryOf(jwt string) (time.Time, bool) {
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		return time.Time{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return time.Time{}, false
	}
	var claims struct {
		Exp json.Number `json:"exp"`
	}
	if json.Unmarshal(raw, &claims) != nil {
		return time.Time{}, false
	}
	sec, err := claims.Exp.Int64()
	if err != nil || sec <= 0 {
		return time.Time{}, false
	}
	return time.Unix(sec, 0), true
}

// snippet is the start of an error body, for a message.
func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 200 {
		s = s[:200] + "..."
	}
	return s
}
