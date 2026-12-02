// Package workloadtest is a fake Google metadata server and fake identity
// tokens, for tests of workload identity federation.
package workloadtest

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// JWT returns an unsigned token whose payload carries aud, sub and exp. Only
// its shape is real: nothing checks its signature in a test.
func JWT(aud, sub string, exp time.Time) string {
	enc := base64.RawURLEncoding
	head := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	body := enc.EncodeToString(fmt.Appendf(nil, `{"iss":"https://accounts.google.com","aud":%q,"sub":%q,"exp":%d}`, aud, sub, exp.Unix()))
	return head + "." + body + ".c2ln"
}

// Metadata is a fake Google metadata server. Each identity request returns a
// new token that expires after Lifetime.
type Metadata struct {
	*httptest.Server
	// Lifetime is how long each token lives. Zero is one hour.
	Lifetime time.Duration
	// Fail, when set, is the status every request answers with.
	Fail int
	// Hold, when set before a request, keeps each request waiting until it
	// is closed or the request is canceled.
	Hold chan struct{}

	mu        sync.Mutex
	requests  int
	audiences []string
	tokens    []string
}

// NewMetadata starts a fake metadata server, closed when t ends.
func NewMetadata(t testing.TB) *Metadata {
	t.Helper()
	m := &Metadata{}
	m.Server = httptest.NewServer(http.HandlerFunc(m.serve))
	t.Cleanup(m.Close)
	return m
}

func (m *Metadata) serve(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	hold := m.Hold
	m.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-r.Context().Done():
			return
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests++
	if r.URL.Path != "/computeMetadata/v1/instance/service-accounts/default/identity" || r.Header.Get("Metadata-Flavor") != "Google" {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if m.Fail != 0 {
		http.Error(w, "metadata failure", m.Fail)
		return
	}
	if r.URL.Query().Get("format") != "full" {
		http.Error(w, "want format=full", http.StatusBadRequest)
		return
	}
	aud := r.URL.Query().Get("audience")
	life := m.Lifetime
	if life == 0 {
		life = time.Hour
	}
	tok := JWT(aud, fmt.Sprintf("10000000000000000000%d", len(m.tokens)), time.Now().Add(life))
	m.audiences = append(m.audiences, aud)
	m.tokens = append(m.tokens, tok)
	w.Header().Set("Metadata-Flavor", "Google")
	_, _ = w.Write([]byte(tok))
}

// SetHold sets Hold while the server runs.
func (m *Metadata) SetHold(c chan struct{}) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Hold = c
}

// Requests is how many requests the server answered.
func (m *Metadata) Requests() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.requests
}

// Tokens are the tokens the server issued, in order.
func (m *Metadata) Tokens() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.tokens...)
}

// Audiences are the audiences the issued tokens were asked for, in order.
func (m *Metadata) Audiences() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.audiences...)
}
