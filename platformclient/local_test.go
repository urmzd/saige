//go:build !windows

package platformclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestMain runs this test binary as a fake humagenctl when EnsureLocal
// starts it: it says it started, waits PLATFORMCLIENT_FAKE_DELAY, then
// answers readiness on the -addr it was given.
func TestMain(m *testing.M) {
	if os.Getenv("PLATFORMCLIENT_FAKE_SERVER") != "1" {
		os.Exit(m.Run())
	}
	fmt.Println("started")
	if d, err := time.ParseDuration(os.Getenv("PLATFORMCLIENT_FAKE_DELAY")); err == nil {
		time.Sleep(d)
	}
	ln, err := net.Listen("tcp", os.Args[len(os.Args)-1])
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	_ = http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Humagen-Storage", "memory")
		_, _ = io.WriteString(w, `{"status":"ready","checks":[]}`)
	}))
}

// fakeLocal puts a fake humagenctl first on PATH, gives this test its own
// cache directory, and returns a client for a free loopback port.
func fakeLocal(t *testing.T, delay time.Duration) *Client {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	data, err := os.ReadFile(self) //nolint:gosec // the test binary itself
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, serverBinary), data, 0o700); err != nil { //nolint:gosec // an executable for the test
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("PATH", bin)
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	t.Setenv("PLATFORMCLIENT_FAKE_SERVER", "1")
	t.Setenv("PLATFORMCLIENT_FAKE_DELAY", delay.String())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	c, err := New("http://"+addr, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = c.StopLocal(context.Background()) })
	return c
}

// starts counts the fake servers started, across the callers' directories.
func starts(t *testing.T, dirs ...string) int {
	t.Helper()
	n := 0
	for _, dir := range dirs {
		logs, _ := filepath.Glob(filepath.Join(dir, "server-*.log"))
		for _, path := range logs {
			data, _ := os.ReadFile(path) //nolint:gosec // a test directory
			n += strings.Count(string(data), "started")
		}
	}
	return n
}

func TestCallersWithTheirOwnDirectoriesStartOneLocalServer(t *testing.T) {
	c := fakeLocal(t, 500*time.Millisecond)
	dirs := []string{t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()}
	var wg sync.WaitGroup
	errs := make([]error, len(dirs))
	for i, dir := range dirs {
		wg.Go(func() {
			_, errs[i] = c.EnsureLocal(t.Context(), LocalStart{Directory: dir})
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("caller %d: %v", i, err)
		}
	}
	if n := starts(t, dirs...); n != 1 {
		t.Fatalf("%d servers started, want 1", n)
	}
}

func TestASlowLocalServerIsWaitedForNotStartedAgain(t *testing.T) {
	c := fakeLocal(t, 1500*time.Millisecond)
	defer func(d time.Duration) { startTimeout = d }(startTimeout)
	startTimeout = 300 * time.Millisecond
	dir := t.TempDir()
	if _, err := c.EnsureLocal(t.Context(), LocalStart{Directory: dir}); err == nil || !strings.Contains(err.Error(), "not ready") {
		t.Fatalf("first call: %v", err)
	}
	startTimeout = 10 * time.Second
	other := t.TempDir()
	status, err := c.EnsureLocal(t.Context(), LocalStart{Directory: other})
	if err != nil || status.Status != readyStatus {
		t.Fatalf("second call: %+v %v", status, err)
	}
	if n := starts(t, dir, other); n != 1 {
		t.Fatalf("%d servers started, want 1", n)
	}
}

func TestStopLocalStopsTheServerItStarted(t *testing.T) {
	c := fakeLocal(t, 0)
	if _, err := c.EnsureLocal(t.Context(), LocalStart{Directory: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	stopped, err := c.StopLocal(t.Context())
	if err != nil || !stopped {
		t.Fatalf("stop: %v %v", stopped, err)
	}
	if _, err := c.Status(t.Context()); !refused(err) {
		t.Fatalf("after stop, readiness: %v", err)
	}
	if stopped, err := c.StopLocal(t.Context()); err != nil || stopped {
		t.Fatalf("second stop: %v %v", stopped, err)
	}
}

// A pid file that names another port's humagenctl, as after a crash and a
// reused process ID, is neither stopped nor waited on.
func TestAnotherPortsServerIsNeverTakenForThisPorts(t *testing.T) {
	other := fakeLocal(t, 0)
	if _, err := other.EnsureLocal(t.Context(), LocalStart{Directory: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	otherPort, _ := other.localPort()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	c, err := New("http://"+addr, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = c.StopLocal(context.Background()) })
	port, _ := c.localPort()
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	record := func(p int) string { return filepath.Join(cache, "humagen", fmt.Sprintf("server-%d.pid", p)) }
	data, err := os.ReadFile(record(otherPort)) //nolint:gosec // a test directory
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(record(port), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if stopped, err := c.StopLocal(t.Context()); err != nil || stopped {
		t.Fatalf("stop on this port: %v %v", stopped, err)
	}
	if _, err := other.Status(t.Context()); err != nil {
		t.Fatalf("the other port's server was stopped: %v", err)
	}
	if err := os.WriteFile(record(port), data, 0o600); err != nil {
		t.Fatal(err)
	}
	defer func(d time.Duration) { startTimeout = d }(startTimeout)
	startTimeout = 10 * time.Second
	if status, err := c.EnsureLocal(t.Context(), LocalStart{Directory: t.TempDir()}); err != nil || status.Status != readyStatus {
		t.Fatalf("this port was not started: %+v %v", status, err)
	}
}

// A client naming the same port by another loopback address neither stops
// the server nor drops its record, so that server can still be stopped.
func TestAnotherAddressOnTheSamePortLeavesTheServerAlone(t *testing.T) {
	c := fakeLocal(t, 0)
	if _, err := c.EnsureLocal(t.Context(), LocalStart{Directory: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	other, err := New("http://127.0.0.2:"+c.base.Port(), "")
	if err != nil {
		t.Fatal(err)
	}
	if stopped, err := other.StopLocal(t.Context()); stopped || err == nil || !strings.Contains(err.Error(), c.base.Host) {
		t.Fatalf("stop from another address: %v %v", stopped, err)
	}
	if _, err := other.EnsureLocal(t.Context(), LocalStart{Directory: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "held by") {
		t.Fatalf("ensure from another address: %v", err)
	}
	if stopped, err := c.StopLocal(t.Context()); err != nil || !stopped {
		t.Fatalf("the server can no longer be stopped: %v %v", stopped, err)
	}
}

func TestStartedForMatchesOnlyTheCommandEnsureLocalRuns(t *testing.T) {
	for command, want := range map[string]bool{
		"/usr/local/bin/humagenctl start -yes -addr 127.0.0.1:8080":               true,
		"/Users/a b/My Apps/humagenctl start -yes -addr 127.0.0.1:8080":           true,
		`C:\Program Files\Humagen\humagenctl.exe start -yes -addr 127.0.0.1:8080`: true,
		"/usr/local/bin/humagenctl start -yes -addr 127.0.0.1:8081":               false,
		"/usr/local/bin/humagenctl start -yes -addr 127.0.0.1:80800":              false,
		"/usr/local/bin/humagen start -yes -addr 127.0.0.1:8080":                  false,
		"/usr/local/bin/humagenctl serve -addr 127.0.0.1:8080":                    false,
	} {
		if got := startedFor(command, "127.0.0.1:8080"); got != want {
			t.Errorf("startedFor(%q) = %v, want %v", command, got, want)
		}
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
