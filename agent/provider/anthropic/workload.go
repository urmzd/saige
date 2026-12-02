package anthropic

import (
	"fmt"
	"net/http"
	"time"

	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/urmzd/saige/agent/provider/workload"
	"github.com/urmzd/saige/agent/types"
)

// federation is the SDK option that authenticates with id: the SDK's own
// workload identity federation (option.WithFederationTokenProvider), which
// exchanges the identity token and refreshes the access token. It is built
// once per Identity, so every adapter built from id shares one token cache.
func federation(id *workload.Identity) (option.RequestOption, error) {
	switch {
	case id.Source == nil:
		return nil, fmt.Errorf("%w: anthropic: workload identity needs a token source", types.ErrInvalidConfig)
	case id.FederationRule == "" || id.Organization == "":
		return nil, fmt.Errorf("%w: anthropic: workload identity needs a federation rule and an organization", types.ErrInvalidConfig)
	case id.IdentityProvider != "":
		return nil, fmt.Errorf("%w: anthropic: workload identity takes no identity provider; that is OpenAI's", types.ErrInvalidConfig)
	}
	o := id.Shared(providerName, func() any {
		return option.Join(
			// The Identity is the credential: an ANTHROPIC_API_KEY, profile
			// or base URL in the environment must not replace it.
			option.WithoutEnvironmentDefaults(),
			// One HTTP client per Identity: the SDK keeps a token cache per
			// client, so adapters that share it share the token.
			option.WithHTTPClient(httpClient()),
			option.WithFederationTokenProvider(id.Source.Token, option.FederationOptions{
				FederationRuleID: id.FederationRule,
				OrganizationID:   id.Organization,
				ServiceAccountID: id.ServiceAccount,
				WorkspaceID:      id.Workspace,
			}),
		)
	})
	return o.(option.RequestOption), nil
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
