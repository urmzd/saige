package anthropic

import (
	"fmt"
	"net/http"
	"time"

	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/urmzd/humagen-sdk/agent/provider/workload"
	"github.com/urmzd/humagen-sdk/agent/types"
)

// federationOptions are the SDK options that authenticate with id, the
// SDK's own workload identity federation (option.WithFederationTokenProvider),
// which exchanges the identity token and refreshes the access token. They
// are built once per Identity, so every adapter built from id shares one
// token cache.
//
// base goes before the caller's request options and auth after them. The
// SDK binds its token cache, and the client the exchange is sent with, to
// the HTTP client set when auth is applied: a client the caller sets with
// WithRequestOptions therefore carries /v1/oauth/token as well as
// /v1/messages. Without one, base's client is used, one per Identity, so
// adapters share it and its cache. auth is also the innermost middleware,
// so a caller's middleware never sees the bearer token.
type federationOptions struct {
	base, auth option.RequestOption
}

func federation(id *workload.Identity) (federationOptions, error) {
	switch {
	case id.Source == nil:
		return federationOptions{}, fmt.Errorf("%w: anthropic: workload identity needs a token source", types.ErrInvalidConfig)
	case id.FederationRule == "" || id.Organization == "":
		return federationOptions{}, fmt.Errorf("%w: anthropic: workload identity needs a federation rule and an organization", types.ErrInvalidConfig)
	case id.IdentityProvider != "":
		return federationOptions{}, fmt.Errorf("%w: anthropic: workload identity takes no identity provider; that is OpenAI's", types.ErrInvalidConfig)
	}
	o := id.Shared(providerName, func() any {
		return federationOptions{
			base: option.Join(
				// The Identity is the credential: an ANTHROPIC_API_KEY, profile
				// or base URL in the environment must not replace it.
				option.WithoutEnvironmentDefaults(),
				option.WithHTTPClient(httpClient()),
			),
			auth: option.WithFederationTokenProvider(id.Source.Token, option.FederationOptions{
				FederationRuleID: id.FederationRule,
				OrganizationID:   id.Organization,
				ServiceAccountID: id.ServiceAccount,
				WorkspaceID:      id.Workspace,
			}),
		}
	})
	return o.(federationOptions), nil
}

// httpClient is the SDK's default client: the default transport with a
// ten-minute wait for response headers.
func httpClient() *http.Client {
	if t, ok := http.DefaultTransport.(*http.Transport); ok {
		t = t.Clone()
		t.ResponseHeaderTimeout = 10 * time.Minute
		return &http.Client{Transport: t}
	}
	return &http.Client{Transport: http.DefaultTransport}
}
