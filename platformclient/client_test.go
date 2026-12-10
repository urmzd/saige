package platformclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestServerIdentitySettingsAndTokenScope(t *testing.T) {
	var puts int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/base/readyz":
			if r.Header.Get("Authorization") != "" {
				t.Error("credential on readiness request")
			}
			w.Header().Set("Humagen-Server", "1")
			w.Header().Set("Humagen-Storage", "postgres")
			fmt.Fprint(w, `{"status":"ready","checks":[]}`)
		case "/base/api/settings":
			if r.Header.Get("Authorization") != "Bearer team" {
				t.Error("missing workspace credential")
			}
			if r.Method == http.MethodPut {
				puts++
			}
			fmt.Fprint(w, `{"workspace_name":"Team"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c, err := New(srv.URL+"/base/", "team")
	if err != nil {
		t.Fatal(err)
	}
	status, err := c.Status(t.Context())
	if err != nil || status.Storage != "postgres" {
		t.Fatal(status, err)
	}
	name, err := c.Workspace(t.Context())
	if err != nil || name != "Team" {
		t.Fatal(name, err)
	}
	if _, err = c.ReplaceSettings(t.Context(), []byte(`{"workspace_name":"Team"}`)); err != nil || puts != 1 {
		t.Fatal(puts, err)
	}
	if got := c.Console(true); got != srv.URL+"/base/settings/workspace" {
		t.Fatal(got)
	}
	if _, err = c.EnsureLocal(context.Background(), LocalStart{}); err == nil {
		t.Fatal("started server for a subpath")
	}
}

func TestClientRejectsUnsafeAddresses(t *testing.T) {
	for _, v := range []string{"http://remote.example", "https://user:pw@remote.example", "https://remote.example/?token=secret", "file:///tmp/server", "http://127.0.0.1:0", "http://127.0.0.1:65536", "https://remote.example:99999"} {
		if _, err := New(v, ""); err == nil {
			t.Errorf("accepted %s", v)
		}
	}
}

// One server has one address: the host, IP address and port are kept in
// canonical form, which names the local server's lock, record and -addr.
func TestNewKeepsTheAddressInCanonicalForm(t *testing.T) {
	for address, want := range map[string]string{
		"http://127.0.0.1:08080":          "http://127.0.0.1:8080",
		"http://LocalHost:8080/":          "http://localhost:8080",
		"http://[0:0::1]:0080":            "http://[::1]:80",
		"http://[::ffff:127.0.0.1]:8080":  "http://127.0.0.1:8080",
		"https://Remote.Example/base/":    "https://remote.example/base",
		"https://[2001:DB8::1]/":          "https://[2001:db8::1]",
		"https://remote.example:0443/api": "https://remote.example:443/api",
	} {
		c, err := New(address, "")
		if err != nil {
			t.Errorf("%s: %v", address, err)
			continue
		}
		if got := c.base.String(); got != want {
			t.Errorf("%s: %s, want %s", address, got, want)
		}
	}
	c, err := New("http://127.0.0.1:08080", "")
	if err != nil {
		t.Fatal(err)
	}
	if port, err := c.localPort(); err != nil || port != 8080 {
		t.Fatalf("local port: %d %v", port, err)
	}
	for a, b := range map[string]string{"127.0.0.1:08080": "127.0.0.1:8080", "[0::1]:80": "[::1]:080", "LOCALHOST:1": "localhost:01"} {
		if !sameAddress(a, b) {
			t.Errorf("%s and %s are not the same address", a, b)
		}
	}
	for _, pair := range [][2]string{{"127.0.0.1:8080", "127.0.0.2:8080"}, {"127.0.0.1:8080", "127.0.0.1:8081"}, {"", ""}} {
		if sameAddress(pair[0], pair[1]) {
			t.Errorf("%q and %q are the same address", pair[0], pair[1])
		}
	}
}

// Every authenticated call reports a redirect to sign-in, or 401, with
// ErrSignInRequired, as Status does, and names no more of the redirect than its host.
func TestAuthenticatedCallsReportSignIn(t *testing.T) {
	for name, respond := range map[string]http.HandlerFunc{
		"redirect": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://idp.example/login?state=secret-state&next=/api", http.StatusFound)
		},
		"401": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(respond)
			defer srv.Close()
			c, err := New(srv.URL, "token")
			if err != nil {
				t.Fatal(err)
			}
			calls := map[string]func() error{
				"Status": func() error { _, err := c.Status(t.Context()); return err },
				"Settings": func() error {
					_, err := c.Settings(t.Context())
					return err
				},
				"ReplaceSettings": func() error {
					_, err := c.ReplaceSettings(t.Context(), json.RawMessage(`{}`))
					return err
				},
				"RunSuite": func() error {
					_, err := c.RunSuite(t.Context(), "smoke")
					return err
				},
			}
			for call, run := range calls {
				err := run()
				if !errors.Is(err, ErrSignInRequired) {
					t.Errorf("%s: %v", call, err)
					continue
				}
				if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "login") {
					t.Errorf("%s: the error names more of the redirect than its host: %v", call, err)
				}
				if name == "redirect" && !strings.Contains(err.Error(), "idp.example") {
					t.Errorf("%s: the error does not name the sign-in host: %v", call, err)
				}
			}
			if workspace, err := c.Workspace(t.Context()); workspace != "" || err != nil {
				t.Errorf("Workspace: %q %v", workspace, err)
			}
		})
	}
}

// A refusal of an authenticated call is the server's answer for this
// principal, not a sign-in, and keeps its status.
func TestAuthenticatedRefusalIsNotSignIn(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	c, err := New(srv.URL, "token")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Settings(t.Context()); err == nil || errors.Is(err, ErrSignInRequired) || !strings.Contains(err.Error(), "403") {
		t.Fatalf("settings: %v", err)
	}
}

func TestServerErrorsQuoteABoundedLineOfTheBody(t *testing.T) {
	long := strings.Repeat("é", 300)
	for name, tc := range map[string]struct {
		contentType, body string
		want, not         []string
	}{
		"JSON":       {"application/json", `{"error":"request body is not the expected JSON"}`, []string{"400 Bad Request: request body is not the expected JSON"}, nil},
		"text":       {"text/plain; charset=utf-8", "upstream\n\tunavailable\r\n  try later\n", []string{"400 Bad Request: upstream unavailable try later"}, nil},
		"HTML title": {"text/html", "<!DOCTYPE html><html><head><title>Bad &amp; wrong</title><style>p{}</style></head><body><p>details</p></body></html>", []string{": Bad & wrong"}, []string{"<", "details"}},
		"HTML text":  {"text/html", "<html><script>var token = 1</script><body><h1>Gateway</h1>\n<p>refused</p></body></html>", []string{": Gateway refused"}, []string{"<", "token"}},
		"long text":  {"text/plain", long, []string{"…"}, nil},
		"binary":     {"application/octet-stream", "\x00\x01secret", []string{"server returned 400 Bad Request"}, []string{"secret", ": "}},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			c, err := New(srv.URL, "")
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.ReplaceSettings(t.Context(), []byte(`{}`))
			if err == nil {
				t.Fatal("no error")
			}
			msg := err.Error()
			if strings.ContainsAny(msg, "\n\r\t") || len(msg) > len("server returned 400 Bad Request: ")+snippetLimit+len("…") {
				t.Errorf("not one bounded line (%d bytes): %q", len(msg), msg)
			}
			for _, want := range tc.want {
				if !strings.Contains(msg, want) {
					t.Errorf("%q does not contain %q", msg, want)
				}
			}
			for _, not := range tc.not {
				if strings.Contains(msg, not) {
					t.Errorf("%q contains %q", msg, not)
				}
			}
		})
	}
}

// htmlPanicSeeds are HTML bodies whose lowering changes their length: a
// Windows-1252 page, whose bytes are not UTF-8, and Kelvin signs, which lower
// to a shorter "k".
var htmlPanicSeeds = map[string]struct{ body, want string }{
	"Windows-1252": {"<meta name=\"description\" content=\"Gr\xfc\xdfe f\xfcr \xe4\xf6\xfc\"><title>Fehler</title>", ": Fehler"},
	"Kelvin signs": {strings.Repeat("\u212a", 30) + "<b>hello</b><i>world</i>", "hello world"},
	"comment":      {"<p>a</p><!-- <p>hidden</p> -> > --><p>b</p>", ": a b"},
	"tag names":    {"<scripts>x</scripts><styled>y</styled><SCRIPT type=x>z</Script >w", ": x y w"},
}

// HTML whose case-folded form has another length is quoted, not panicked on.
func TestHTMLErrorBodiesOfAnyEncodingAreQuoted(t *testing.T) {
	for name, tc := range htmlPanicSeeds {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/html")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			c, err := New(srv.URL, "")
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.Settings(t.Context())
			if err == nil || !strings.Contains(err.Error(), "500 Internal Server Error") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%v, want %q", err, tc.want)
			}
		})
	}
}

// FuzzHTMLText checks that an HTML error body of any bytes gives one bounded
// line of valid UTF-8, and never a panic.
func FuzzHTMLText(f *testing.F) {
	for _, tc := range htmlPanicSeeds {
		f.Add([]byte(tc.body))
	}
	f.Add([]byte("<title>\xff</TITLE\xff><script"))
	f.Fuzz(func(t *testing.T, body []byte) {
		got := bodySnippet("text/html", body)
		if len(got) > snippetLimit+len("…") || !utf8.ValidString(got) || strings.ContainsAny(got, "\n\r\t") {
			t.Fatalf("not one bounded line of UTF-8 (%d bytes): %q", len(got), got)
		}
	})
}

// Readiness tells a Humagen server from another service on the address by
// the Humagen-Server header, and accepts a server older than the header by
// the shape of its report.
func TestStatusTellsAHumagenServerFromAnotherService(t *testing.T) {
	for name, tc := range map[string]struct {
		header bool
		code   int
		body   string
		err    error
		want   string
	}{
		"Humagen":                       {true, 200, `{"status":"ready","checks":[]}`, nil, ""},
		"Humagen before the header":     {false, 503, `{"status":"starting","checks":[]}`, nil, ""},
		"SearXNG":                       {false, 404, "<html><title>404</title></html>", ErrNotHumagenServer, "answers but is not a Humagen server (readiness: 404 Not Found)"},
		"another service answering 200": {false, 200, "OK", ErrNotHumagenServer, "answers but is not a Humagen server"},
		"another JSON service":          {false, 200, `{"status":"ready"}`, ErrNotHumagenServer, "answers but is not a Humagen server"},
		"another service failing":       {false, 500, "", ErrNotHumagenServer, "answers but is not a Humagen server"},
		"Humagen failing":               {true, 500, "database unreachable", nil, "readiness: 500 Internal Server Error: database unreachable"},
		"Humagen with a broken report":  {true, 200, "OK", nil, "did not return a Humagen readiness report"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.header {
					w.Header().Set("Humagen-Server", "1")
				}
				w.Header().Set("Content-Type", "text/plain")
				w.WriteHeader(tc.code)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			c, err := New(srv.URL, "")
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.Status(t.Context())
			switch {
			case tc.want == "" && err != nil:
				t.Fatal(err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("%v, want %q", err, tc.want)
			case tc.err != nil && !errors.Is(err, tc.err):
				t.Fatalf("%v is not %v", err, tc.err)
			case tc.err == nil && errors.Is(err, ErrNotHumagenServer):
				t.Fatalf("a Humagen server was reported as another service: %v", err)
			}
		})
	}
	if c, err := New("http://127.0.0.1:8080", ""); err != nil || !strings.HasPrefix(c.notHumagen("404 Not Found").Error(), "port 8080 answers") {
		t.Fatalf("a local server is not named by its port: %v", err)
	}
}

func TestSignInAndServerErrorsAreNamed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/readyz":
			http.Redirect(w, r, "https://idp.example/login", http.StatusFound)
		case "/api/settings":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"request body is not the expected JSON"}`)
		}
	}))
	defer srv.Close()
	c, err := New(srv.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Status(t.Context()); !errors.Is(err, ErrSignInRequired) {
		t.Fatalf("readiness behind sign-in: %v", err)
	}
	if _, err := c.ReplaceSettings(t.Context(), []byte(`{}`)); err == nil || !strings.Contains(err.Error(), "not the expected JSON") {
		t.Fatalf("server error: %v", err)
	}
}
