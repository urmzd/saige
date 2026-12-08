package openai

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/openai/openai-go/v3/auth"
	"github.com/openai/openai-go/v3/option"
	"github.com/urmzd/humagen-sdk/agent/provider/workload"
	"github.com/urmzd/humagen-sdk/agent/types"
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

// withoutEnvironmentHeaders removes the headers openai.NewClient adds from
// OPENAI_ORG_ID, OPENAI_PROJECT_ID and OPENAI_CUSTOM_HEADERS. A workload
// identity names its own project through its service account, and a header
// meant for a key's project must not ride along with its token. A caller
// that wants one sets it with WithRequestOptions, which applies after.
func withoutEnvironmentHeaders() []option.RequestOption {
	opts := []option.RequestOption{option.WithHeaderDel("OpenAI-Organization"), option.WithHeaderDel("OpenAI-Project")}
	// Parsed as openai.DefaultClientOptions parses it.
	for _, line := range strings.Split(os.Getenv("OPENAI_CUSTOM_HEADERS"), "\n") {
		if name, _, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(name) != "" {
			opts = append(opts, option.WithHeaderDel(strings.TrimSpace(name)))
		}
	}
	return opts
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

// exchangeStatus matches openai-go's error for an exchange answer that is
// not an OAuth error body: any status but 400, 401 and 403, or a body that
// is not JSON. The SDK exports no type for it. A test pins the wording.
var exchangeStatus = regexp.MustCompile(`token exchange failed with status (\d{3})`)

// oauthCodeKind maps the OAuth error code of a refused exchange to a kind.
// The code says more than the status: a 400 that reports
// temporarily_unavailable or server_error is an outage, not a refusal.
func oauthCodeKind(code string) (types.ErrorKind, bool) {
	switch code {
	case "invalid_request", "invalid_client", "invalid_grant", "invalid_scope", "invalid_target",
		"unauthorized_client", "unsupported_grant_type", "invalid_subject_token", "access_denied":
		return types.ErrorKindAuth, true
	case "temporarily_unavailable", "server_error":
		return types.ErrorKindUnavailable, true
	}
	return 0, false
}

// classifyExchange says what went wrong in an identity token exchange, or
// in a Source that failed inside it. It returns false for any other error.
// Call it only for errors of an adapter that uses a workload identity.
func classifyExchange(err error) (kind types.ErrorKind, status int, ok bool) {
	var we *workload.Error
	if errors.As(err, &we) {
		return we.Kind, we.Status, true
	}
	var oe *auth.OAuthError
	if errors.As(err, &oe) {
		if k, known := oauthCodeKind(string(oe.ErrorCode)); known {
			return k, oe.StatusCode, true
		}
		return workload.StatusKind(oe.StatusCode, true), oe.StatusCode, true
	}
	if m := exchangeStatus.FindStringSubmatch(err.Error()); m != nil {
		status, _ = strconv.Atoi(m[1])
		return workload.StatusKind(status, true), status, true
	}
	if workload.ClassifyTransport(err) {
		return types.ErrorKindUnavailable, 0, true
	}
	return 0, 0, false
}
