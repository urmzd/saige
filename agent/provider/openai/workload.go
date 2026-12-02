package openai

import (
	"context"
	"fmt"

	"github.com/openai/openai-go/v3/auth"
	"github.com/openai/openai-go/v3/option"
	"github.com/urmzd/saige/agent/provider/workload"
	"github.com/urmzd/saige/agent/types"
)

// DefaultBaseURL is OpenAI's own API address.
const DefaultBaseURL = "https://api.openai.com/v1/"

// workloadIdentity is the SDK option that authenticates with id: the SDK's
// own workload identity federation (option.WithWorkloadIdentity), which
// exchanges the identity token and refreshes the access token. It is built
// once per Identity, so every adapter built from id shares one token cache.
func workloadIdentity(id *workload.Identity) (option.RequestOption, error) {
	switch {
	case id.Source == nil:
		return nil, fmt.Errorf("%w: openai: workload identity needs a token source", types.ErrInvalidConfig)
	case id.IdentityProvider == "" || id.ServiceAccount == "":
		return nil, fmt.Errorf("%w: openai: workload identity needs an identity provider and a service account", types.ErrInvalidConfig)
	case id.FederationRule != "" || id.Organization != "" || id.Workspace != "":
		return nil, fmt.Errorf("%w: openai: workload identity takes no federation rule, organization or workspace; those are Anthropic's", types.ErrInvalidConfig)
	}
	kind := auth.SubjectTokenTypeJWT
	if id.Source.Kind() == workload.IDToken {
		kind = auth.SubjectTokenTypeID
	}
	o := id.Shared(providerName, func() any {
		return option.WithWorkloadIdentity(auth.WorkloadIdentity{
			IdentityProviderID: id.IdentityProvider,
			ServiceAccountID:   id.ServiceAccount,
			Provider:           subjectToken{src: id.Source, kind: kind},
		})
	})
	return o.(option.RequestOption), nil
}

// subjectToken is a workload.Source as the SDK's subject token provider.
type subjectToken struct {
	src  workload.Source
	kind auth.SubjectTokenType
}

func (s subjectToken) TokenType() auth.SubjectTokenType { return s.kind }

func (s subjectToken) GetToken(ctx context.Context, _ auth.HTTPDoer) (string, error) {
	return s.src.Token(ctx)
}
