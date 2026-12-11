package google

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"cloud.google.com/go/auth"
	"cloud.google.com/go/auth/credentials"
	"cloud.google.com/go/auth/httptransport"
	"github.com/urmzd/humagen-sdk/agent/types"
	"google.golang.org/genai"
)

// backend selects the Gen AI service and how requests authenticate. The
// adapter and the embedder share it, so both reach Vertex AI the same way.
type backend struct {
	kind        genai.Backend
	project     string
	location    string
	httpClient  *http.Client
	credentials *auth.Credentials
}

// quotaProjectHeader names the project a Google Cloud request is billed and
// rate limited against.
const quotaProjectHeader = "X-Goog-User-Project"

// geminiAPIVersion is the Gemini Developer API version humagen uses. Context
// caching and the Live API exist only on v1beta.
const geminiAPIVersion = "v1beta"

// errVertexTarget reports a Vertex backend without a project or location.
var errVertexTarget = fmt.Errorf("%w: google: vertex backend requires both project and location", types.ErrInvalidConfig)

// detectCredentials finds Application Default Credentials. Tests replace it.
var detectCredentials = func() (*auth.Credentials, error) {
	return credentials.DetectDefault(&credentials.DetectOptions{
		Scopes: []string{"https://www.googleapis.com/auth/cloud-platform"},
	})
}

// newClient builds the SDK client. The client always gets an HTTP client
// (it carries the Retry-After capture), and the SDK skips its own credential
// lookup when given one, so Vertex credentials are attached here: the ones
// passed with WithCredentials, else Application Default Credentials. A
// caller-supplied HTTP client without credentials is trusted to
// authenticate by itself.
func (b backend) newClient(ctx context.Context, apiKey string) (*genai.Client, error) {
	cc := &genai.ClientConfig{APIKey: apiKey, Backend: b.kind, HTTPClient: withHeaderTransport(b.httpClient)}
	// humagen's retry layer owns retries; one attempt keeps the SDK's own
	// retry loop off even if its default changes.
	cc.HTTPOptions.RetryOptions = &genai.HTTPRetryOptions{Attempts: genai.Ptr[int32](1)}
	if b.kind != genai.BackendVertexAI {
		// genai 1.78 moved the Gemini Developer API default to v1, which
		// serves neither context caching nor the Live API. Pin v1beta;
		// Vertex AI keeps its own default (v1beta1).
		cc.HTTPOptions.APIVersion = geminiAPIVersion
	}
	if b.kind == genai.BackendVertexAI {
		if b.project == "" || b.location == "" {
			return nil, errVertexTarget
		}
		cc.APIKey, cc.Project, cc.Location = "", b.project, b.location
		creds := b.credentials
		if creds == nil && b.httpClient == nil {
			var err error
			if creds, err = detectCredentials(); err != nil {
				return nil, errors.Join(errors.New("google: vertex: no Application Default Credentials"), err)
			}
		}
		if creds != nil {
			if err := httptransport.AddAuthorizationMiddleware(cc.HTTPClient, creds); err != nil {
				return nil, err
			}
			cc.Credentials = creds
			// Requests outside a project path, such as the publisher model
			// list, are billed to the quota project only when it is named in
			// a header; without it they fall to the OAuth client's project,
			// which usually has Vertex AI disabled.
			if qp, err := creds.QuotaProjectID(ctx); err == nil && qp != "" {
				cc.HTTPOptions.Headers = http.Header{quotaProjectHeader: {qp}}
			}
		}
	}
	return genai.NewClient(ctx, cc)
}
