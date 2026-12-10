package platformclient

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestServerIdentitySettingsAndTokenScope(t *testing.T) {
	var puts int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/base/readyz":
			if r.Header.Get("Authorization") != "" {
				t.Error("credential on readiness request")
			}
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
	for _, v := range []string{"http://remote.example", "https://user:pw@remote.example", "https://remote.example/?token=secret", "file:///tmp/server"} {
		if _, err := New(v, ""); err == nil {
			t.Errorf("accepted %s", v)
		}
	}
}
