// Package workload holds workload identity federation settings that the
// anthropic and openai adapters share. A workload proves who it is with an
// identity token from its platform (a Google-signed ID token from the
// metadata server, or a projected Kubernetes service account token in a
// file). The provider's SDK exchanges that token for a short-lived access
// token and refreshes it, so no API key is stored.
//
// This package only supplies the identity token and the provider's IDs. The
// exchange, the access token cache and its refresh belong to the official
// SDKs (anthropic-sdk-go option.WithFederationTokenProvider, openai-go
// option.WithWorkloadIdentity).
package workload

import (
	"context"
	"errors"
	"sync"
)

// Kind is the kind of identity token a Source returns. OpenAI's exchange
// names it; Anthropic's does not need it.
type Kind string

const (
	// IDToken is an OpenID Connect ID token, such as one from the Google
	// metadata server.
	IDToken Kind = "id_token"
	// JWT is any other signed JWT, such as a projected Kubernetes service
	// account token.
	JWT Kind = "jwt"
)

// Source returns the workload's identity token. The SDK calls Token each
// time it exchanges, so Token returns a token that is valid now.
type Source interface {
	Token(ctx context.Context) (string, error)
	Kind() Kind
}

// ErrInvalid is returned for an Identity that is missing what its provider
// needs, or that sets a field for the other provider.
var ErrInvalid = errors.New("workload identity: invalid configuration")

// Identity is the workload identity configuration of one model provider.
// The anthropic and openai adapters take it in their Config in place of an
// API key. Each adapter reads the fields of its own provider and refuses the
// fields of the other one.
//
// Build an Identity once and pass the same pointer to every adapter that
// uses it: adapters built from one Identity share one access token, so a new
// adapter per turn does not exchange again. Do not copy an Identity after
// its first use.
type Identity struct {
	// Source supplies the identity token. Required.
	Source Source

	// ServiceAccount is the provider's service account the workload acts
	// as. Anthropic: an optional "svac_" ID, checked against the federation
	// rule's target. OpenAI: required.
	ServiceAccount string

	// FederationRule is Anthropic's federation rule ID ("fdrl_"). Required
	// for Anthropic.
	FederationRule string
	// Organization is Anthropic's organization ID (a UUID). Required for
	// Anthropic.
	Organization string
	// Workspace is an optional Anthropic workspace ID ("wrkspc_"), or
	// "default". Left out, the federation rule decides.
	Workspace string

	// IdentityProvider is OpenAI's workload identity provider ID. Required
	// for OpenAI.
	IdentityProvider string

	mu     sync.Mutex
	shared map[string]any
}

// Shared returns the value build makes for key, built once per Identity.
// Adapters keep their SDK credential option here, so every adapter built
// from this Identity uses one token cache.
func (id *Identity) Shared(key string, build func() any) any {
	id.mu.Lock()
	defer id.mu.Unlock()
	if v, ok := id.shared[key]; ok {
		return v
	}
	if id.shared == nil {
		id.shared = map[string]any{}
	}
	v := build()
	id.shared[key] = v
	return v
}
