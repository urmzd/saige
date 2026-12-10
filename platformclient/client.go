// Package platformclient connects applications to the Humagen platform API.
package platformclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const readyStatus = "ready"

// ErrSignInRequired reports a server behind browser sign-in, such as an
// identity-aware proxy, that answers readiness with a redirect or a refusal.
var ErrSignInRequired = errors.New("the server asks for browser sign-in")

// ErrNotHumagenServer reports an address where something answers HTTP that is
// not a Humagen server, such as another service on the port. EnsureLocal
// returns it rather than start a server there.
var ErrNotHumagenServer = errors.New("not a Humagen server")

// Client targets one server. Credentials are sent only on authenticated API requests.
type Client struct {
	base  url.URL
	token string
	http  *http.Client
}

// New accepts an HTTPS endpoint, or plain HTTP on a loopback address. The
// address is kept in canonical form: a lower-case host, an IP address as Go
// prints it, and a port without leading zeros, so one server has one address.
func New(address, token string) (*Client, error) {
	u, err := url.Parse(address)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return nil, fmt.Errorf("invalid Humagen server address")
	}
	if u.Host, err = canonicalHost(u.Hostname(), u.Port()); err != nil {
		return nil, err
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !loopback(u.Hostname())) {
		return nil, fmt.Errorf("server requires HTTPS or loopback HTTP")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return &Client{base: *u, token: token, http: &http.Client{Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

// canonicalHost joins a host and an optional port in canonical form.
func canonicalHost(host, port string) (string, error) {
	host = strings.ToLower(host)
	if ip := net.ParseIP(host); ip != nil {
		host = ip.String()
	}
	if port == "" {
		if strings.Contains(host, ":") {
			return "[" + host + "]", nil
		}
		return host, nil
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", fmt.Errorf("invalid Humagen server port")
	}
	return net.JoinHostPort(host, strconv.Itoa(n)), nil
}

// sameAddress reports whether two host:port addresses name the same host and
// port once both are in canonical form.
func sameAddress(a, b string) bool {
	canonical := func(addr string) string {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return ""
		}
		c, err := canonicalHost(host, port)
		if err != nil {
			return ""
		}
		return c
	}
	ca := canonical(a)
	return ca != "" && ca == canonical(b)
}

func loopback(host string) bool { return net.ParseIP(host).IsLoopback() || host == "localhost" }

// Console returns the workspace or its settings page. Browser sign-in belongs to that server.
func (c *Client) Console(settings bool) string {
	path := "/"
	if settings {
		path = "/settings/workspace"
	}
	return c.base.String() + path
}

// Status reports the server identity and configured storage engine when available.
type Status struct {
	Status  string `json:"status"`
	Storage string `json:"storage,omitempty"`
}

// Status probes readiness without sending credentials. A Humagen server
// marks its answer with the Humagen-Server header; an answer without it is
// accepted only in the shape of a Humagen readiness report, so servers that
// predate the header still work. Anything else on the address is reported
// with ErrNotHumagenServer.
func (c *Client) Status(ctx context.Context) (Status, error) {
	resp, err := c.get(ctx, "/readyz", false)
	if err != nil {
		return Status{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if err := signInError(resp); err != nil {
		return Status{}, err
	}
	// Readiness asks for no credential, so a refusal is the sign-in in front of it.
	if resp.StatusCode == http.StatusForbidden {
		return Status{}, ErrSignInRequired
	}
	humagen := resp.Header.Get("Humagen-Server") == "1"
	switch {
	case resp.StatusCode == http.StatusNotFound || (!humagen && resp.StatusCode != 200 && resp.StatusCode != 503):
		return Status{}, c.notHumagen(resp.Status)
	case resp.StatusCode != 200 && resp.StatusCode != 503:
		return Status{}, fmt.Errorf("readiness: %s", withSnippet(resp))
	}
	var report struct {
		Status string             `json:"status"`
		Checks *[]json.RawMessage `json:"checks"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&report); err != nil || report.Checks == nil {
		if !humagen {
			return Status{}, c.notHumagen(resp.Status)
		}
		return Status{}, fmt.Errorf("endpoint did not return a Humagen readiness report")
	}
	switch report.Status {
	case readyStatus, "starting", "unavailable", "draining":
	default:
		return Status{}, fmt.Errorf("invalid Humagen readiness status")
	}
	if (resp.StatusCode == 200) != (report.Status == readyStatus) {
		return Status{}, fmt.Errorf("inconsistent Humagen readiness status")
	}
	return Status{Status: report.Status, Storage: resp.Header.Get("Humagen-Storage")}, nil
}

// notHumagen names what answered: the port of a local server, else the host.
func (c *Client) notHumagen(status string) error {
	where := c.base.Host
	if loopback(c.base.Hostname()) && c.base.Port() != "" {
		where = "port " + c.base.Port()
	}
	return fmt.Errorf("%s answers but is %w (readiness: %s)", where, ErrNotHumagenServer, status)
}

func (c *Client) get(ctx context.Context, path string, auth bool) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base.String()+path, nil)
	if err != nil {
		return nil, err
	}
	if auth && c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	return c.http.Do(req)
}

// Workspace returns the current workspace name. A blank name is also returned
// when the server requires browser sign-in or the caller lacks access.
func (c *Client) Workspace(ctx context.Context) (string, error) {
	resp, err := c.get(ctx, "/api/settings", true)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		err := apiError(resp)
		if errors.Is(err, ErrSignInRequired) || resp.StatusCode == http.StatusForbidden {
			return "", nil
		}
		return "", fmt.Errorf("workspace settings: %w", err)
	}
	var s struct {
		Name string `json:"workspace_name"`
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&s)
	return s.Name, err
}

// Settings reads the complete workspace settings visible to this principal.
// It returns ErrSignInRequired when the server sends the caller to sign in.
func (c *Client) Settings(ctx context.Context) (json.RawMessage, error) {
	resp, err := c.get(ctx, "/api/settings", true)
	if err != nil {
		return nil, err
	}
	return readJSON(resp)
}

// ReplaceSettings sends a complete settings document to the selected workspace.
// It returns ErrSignInRequired when the server sends the caller to sign in.
func (c *Client) ReplaceSettings(ctx context.Context, settings json.RawMessage) (json.RawMessage, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(settings, &obj); err != nil || obj == nil {
		return nil, fmt.Errorf("settings must be a JSON object")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.base.String()+"/api/settings", bytes.NewReader(settings))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	return readJSON(resp)
}

func readJSON(resp *http.Response) (json.RawMessage, error) {
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, apiError(resp)
	}
	var value json.RawMessage
	err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&value)
	return value, err
}

// RunSuite starts a saved evaluation suite on the selected server.
// It returns ErrSignInRequired when the server sends the caller to sign in.
func (c *Client) RunSuite(ctx context.Context, name string) (json.RawMessage, error) {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") {
		return nil, fmt.Errorf("invalid suite name")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base.String()+"/api/evals/"+url.PathEscape(name)+"/run", nil)
	if err != nil {
		return nil, err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	return readJSON(resp)
}
