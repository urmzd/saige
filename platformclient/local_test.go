package platformclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// TestMain runs this test binary as a fake humagenctl when EnsureLocal
// starts it: it says it started, waits PLATFORMCLIENT_FAKE_DELAY, then
// answers readiness on the -addr it was given. Asked to stop, by SIGTERM or
// on Windows CTRL_BREAK, it says so before it exits.
func TestMain(m *testing.M) {
	if os.Getenv("PLATFORMCLIENT_FAKE_SERVER") != "1" {
		os.Exit(m.Run())
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-stop
		fmt.Println("stopped gracefully")
		os.Exit(0)
	}()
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
		w.Header().Set("Humagen-Server", "1")
		w.Header().Set("Humagen-Storage", "memory")
		_, _ = io.WriteString(w, `{"status":"ready","checks":[]}`)
	}))
}

// fakeLocal puts a fake humagenctl first on PATH, gives this test its own
// cache directory, and returns a client for a free loopback port. A test that
// starts a server stops it before it returns: Windows cannot remove the
// test's directories while the server holds its log open.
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
	name := serverBinary
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if err := os.WriteFile(filepath.Join(bin, name), data, 0o700); err != nil { //nolint:gosec // an executable for the test
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("PATH", bin)
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	t.Setenv("LocalAppData", filepath.Join(home, "cache"))
	t.Setenv("PLATFORMCLIENT_FAKE_SERVER", "1")
	t.Setenv("PLATFORMCLIENT_FAKE_DELAY", delay.String())
	c, err := New("http://"+freeAddr(t), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = c.StopLocal(context.Background()) })
	return c
}

// freeAddr is a loopback address with a port nothing listens on.
func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().String()
}

// recordPath is where EnsureLocal records the server of port in this test's cache.
func recordPath(t *testing.T, port int) string {
	t.Helper()
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(cache, "humagen", fmt.Sprintf("server-%d.pid", port))
}

// stopNow stops c's server when the test body returns, before the test's
// directories are removed.
func stopNow(t *testing.T, c *Client) {
	t.Helper()
	if _, err := c.StopLocal(context.Background()); err != nil {
		t.Error(err)
	}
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
	defer stopNow(t, c)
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
	defer stopNow(t, c)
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

// StopLocal asks the server to stop, SIGTERM on Unix and CTRL_BREAK on
// Windows, rather than end it outright. On Windows only a caller without a
// console of its own asks, and one with a console terminates the server, so
// a test process with a console checks that, then runs this test again in a
// process without one.
func TestStopLocalStopsTheServerItStartedGracefully(t *testing.T) {
	graceful := stopIsGraceful()
	if !graceful {
		t.Run("in a process without a console", func(t *testing.T) {
			runWithoutConsole(t, "TestStopLocalStopsTheServerItStartedGracefully")
		})
	}
	if graceful {
		t.Log("from this process StopLocal asks the server to stop")
	} else {
		t.Log("from this process, which has a console of its own, StopLocal terminates the server")
	}
	c := fakeLocal(t, 0)
	dir := t.TempDir()
	if _, err := c.EnsureLocal(t.Context(), LocalStart{Directory: dir}); err != nil {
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
	logs, _ := filepath.Glob(filepath.Join(dir, "server-*.log"))
	if len(logs) != 1 {
		t.Fatalf("logs: %v", logs)
	}
	data, _ := os.ReadFile(logs[0]) //nolint:gosec // a test directory
	if asked := strings.Contains(string(data), "stopped gracefully"); asked != graceful {
		t.Fatalf("the server was asked to stop: %v, want %v; its log:\n%s", asked, graceful, data)
	}
}

// A client that names the port with leading zeros is the same server's
// client: it finds the record and stops the server.
func TestAZeroPaddedPortStopsTheSameServer(t *testing.T) {
	c := fakeLocal(t, 0)
	defer stopNow(t, c)
	if _, err := c.EnsureLocal(t.Context(), LocalStart{Directory: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	padded, err := New("http://127.0.0.1:0"+c.base.Port(), "")
	if err != nil {
		t.Fatal(err)
	}
	if stopped, err := padded.StopLocal(t.Context()); err != nil || !stopped {
		t.Fatalf("stop by the zero-padded port: %v %v", stopped, err)
	}
}

// The process ID of a crashed server, reused by another port's humagenctl,
// is neither stopped nor waited on.
func TestAnotherPortsServerIsNeverTakenForThisPorts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows tells a reused process ID apart by its creation time, which this test's copied record carries along")
	}
	other := fakeLocal(t, 0)
	if _, err := other.EnsureLocal(t.Context(), LocalStart{Directory: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	otherPort, _ := other.localPort()
	c, err := New("http://"+freeAddr(t), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = c.StopLocal(context.Background()) })
	port, _ := c.localPort()
	data, err := os.ReadFile(recordPath(t, otherPort))
	if err != nil {
		t.Fatal(err)
	}
	// The other server's process, recorded as this port's.
	reused := strings.Replace(string(data), other.base.Host, c.base.Host, 1)
	if err := os.WriteFile(recordPath(t, port), []byte(reused), 0o600); err != nil {
		t.Fatal(err)
	}
	if stopped, err := c.StopLocal(t.Context()); err != nil || stopped {
		t.Fatalf("stop on this port: %v %v", stopped, err)
	}
	if _, err := other.Status(t.Context()); err != nil {
		t.Fatalf("the other port's server was stopped: %v", err)
	}
	if err := os.WriteFile(recordPath(t, port), []byte(reused), 0o600); err != nil {
		t.Fatal(err)
	}
	defer func(d time.Duration) { startTimeout = d }(startTimeout)
	startTimeout = 10 * time.Second
	if status, err := c.EnsureLocal(t.Context(), LocalStart{Directory: t.TempDir()}); err != nil || status.Status != readyStatus {
		t.Fatalf("this port was not started: %+v %v", status, err)
	}
}

// A record this client cannot take for its server's, one naming another port
// or written without the address, is kept, and reported, never removed.
func TestARecordThatIsNotThisPortsIsKept(t *testing.T) {
	other := fakeLocal(t, 0)
	defer stopNow(t, other)
	if _, err := other.EnsureLocal(t.Context(), LocalStart{Directory: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	otherPort, _ := other.localPort()
	data, err := os.ReadFile(recordPath(t, otherPort))
	if err != nil {
		t.Fatal(err)
	}
	c, err := New("http://"+freeAddr(t), "")
	if err != nil {
		t.Fatal(err)
	}
	port, _ := c.localPort()
	threeLines := strings.Join(strings.Split(string(data), "\n")[:3], "\n") + "\n"
	for name, tc := range map[string]struct {
		client *Client
		path   string
		record string
		want   string
		// answers is whether the client's server answers, so EnsureLocal need not read the record.
		answers bool
	}{
		"another port's record":     {c, recordPath(t, port), string(data), "not port", false},
		"a record without the addr": {other, recordPath(t, otherPort), threeLines, "not one this version wrote", true},
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(tc.path, []byte(tc.record), 0o600); err != nil {
				t.Fatal(err)
			}
			if stopped, err := tc.client.StopLocal(t.Context()); stopped || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("stop: %v %v", stopped, err)
			}
			_, err := tc.client.EnsureLocal(t.Context(), LocalStart{Directory: t.TempDir()})
			if tc.answers != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("ensure: %v", err)
			}
			if kept, err := os.ReadFile(tc.path); err != nil || string(kept) != tc.record { //nolint:gosec // a test directory
				t.Fatalf("record not kept: %q %v", kept, err)
			}
			if _, err := other.Status(t.Context()); err != nil {
				t.Fatalf("the server was stopped: %v", err)
			}
		})
	}
	_ = os.Remove(recordPath(t, port))
	if err := os.WriteFile(recordPath(t, otherPort), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A client naming the same port by another loopback address neither stops
// the server nor drops its record, so that server can still be stopped.
func TestAnotherAddressOnTheSamePortLeavesTheServerAlone(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.2:0")
	if err != nil {
		t.Skipf("127.0.0.2 is not a loopback address of this host, as on macOS by default: %v", err)
	}
	_ = ln.Close()
	c := fakeLocal(t, 0)
	defer stopNow(t, c)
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

// A server whose process cannot be stamped could never be stopped, so it is
// ended and its start reported as failed.
func TestAServerThatCannotBeStampedIsNotLeftRunning(t *testing.T) {
	c := fakeLocal(t, 0)
	defer func(f func(int) (string, error)) { stampProcess = f }(stampProcess)
	stampProcess = func(int) (string, error) { return "", errors.New("no creation time") }
	if _, err := c.EnsureLocal(t.Context(), LocalStart{Directory: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "no creation time") {
		t.Fatalf("ensure: %v", err)
	}
	port, _ := c.localPort()
	if _, err := os.Stat(recordPath(t, port)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("record: %v", err)
	}
	if _, err := c.Status(t.Context()); !refused(err) {
		t.Fatalf("the server was left running: %v", err)
	}
}

// Another service on the port, such as SearXNG, is named, and no server is
// started on it.
func TestEnsureLocalStartsNothingOnAPortAnotherServiceHolds(t *testing.T) {
	c := fakeLocal(t, 0)
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	ln, err := net.Listen("tcp", c.base.Host)
	if err != nil {
		t.Fatal(err)
	}
	_ = srv.Listener.Close()
	srv.Listener = ln
	srv.Start()
	defer srv.Close()
	dir := t.TempDir()
	_, err = c.EnsureLocal(t.Context(), LocalStart{Directory: dir})
	if !errors.Is(err, ErrNotHumagenServer) || !strings.Contains(err.Error(), "port "+c.base.Port()+" answers but is not a Humagen server") {
		t.Fatalf("ensure: %v", err)
	}
	if n := starts(t, dir); n != 0 {
		t.Fatalf("%d servers started", n)
	}
}

// The records name this process, which runs, so none is taken for stale.
func TestReadRecordTakesOnlyThisPortsRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server-8080.pid")
	if _, ok, err := readRecord(path, 8080); ok || err != nil {
		t.Fatalf("missing record: %v %v", ok, err)
	}
	self := os.Getpid()
	for record, want := range map[string]string{
		"%d\n/log\nstamp\n127.0.0.1:8080\n":  "",
		"%d\n/log\n\n127.0.0.1:08080\n":      "",
		"%d\n/log\nstamp\n127.0.0.1:8081\n":  "not port 8080",
		"%d\n/log\nstamp\n127.0.0.1:80800\n": "not port 8080",
		"%d\n/log\nstamp\n":                  "not one this version wrote",
		"%d\n/log\nstamp\n\n":                "not one this version wrote",
		"x\n/log\nstamp\n127.0.0.1:8080\n":   "not one this version wrote",
		"0\n/log\nstamp\n127.0.0.1:8080\n":   "not one this version wrote",
		"-1\n/log\nstamp\n":                  "not one this version wrote",
		"%d\n/log\nstamp\n127.0.0.1\n":       "not one this version wrote",
	} {
		if strings.HasPrefix(record, "%d") {
			record = fmt.Sprintf(record, self)
		}
		if err := os.WriteFile(path, []byte(record), 0o600); err != nil {
			t.Fatal(err)
		}
		r, ok, err := readRecord(path, 8080)
		switch {
		case want == "" && (!ok || err != nil || r.pid != self || r.log != "/log"):
			t.Errorf("%q: %+v %v %v", record, r, ok, err)
		case want != "" && (ok || err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%q: %v %v, want %q", record, ok, err, want)
		}
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%q was not kept: %v", record, err)
		}
	}
}

// exitedPID is the ID of a process that has exited and been reaped. It runs
// this test binary, so call it before fakeLocal makes that a fake server.
func exitedPID(t *testing.T) int {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), self, "-test.run=^$") //nolint:gosec // this test binary
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

// On Unix, a record this version cannot attribute whose process no longer
// exists names nothing left to stop: it is removed, and the port is started.
// Windows, without a stamp to tie the record to its process, keeps it.
func TestARecordOfAProcessThatIsGoneIsRemovedOnUnix(t *testing.T) {
	gone := exitedPID(t)
	c := fakeLocal(t, 0)
	defer stopNow(t, c)
	port, _ := c.localPort()
	path := recordPath(t, port)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	unattributable := fmt.Sprintf("%d\n/log\nstamp\n", gone)
	if err := os.WriteFile(path, []byte(unattributable), 0o600); err != nil {
		t.Fatal(err)
	}
	stopped, err := c.StopLocal(t.Context())
	if runtime.GOOS == "windows" {
		if stopped || err == nil || !strings.Contains(err.Error(), "not one this version wrote") {
			t.Fatalf("stop: %v %v", stopped, err)
		}
		if kept, err := os.ReadFile(path); err != nil || string(kept) != unattributable { //nolint:gosec // a test directory
			t.Fatalf("record not kept: %q %v", kept, err)
		}
		_ = os.Remove(path)
		return
	}
	if stopped || err != nil {
		t.Fatalf("stop: %v %v", stopped, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("record: %v", err)
	}
	if err := os.WriteFile(path, []byte(unattributable), 0o600); err != nil {
		t.Fatal(err)
	}
	if status, err := c.EnsureLocal(t.Context(), LocalStart{Directory: t.TempDir()}); err != nil || status.Status != readyStatus {
		t.Fatalf("ensure: %+v %v", status, err)
	}
}

// A record whose write fails leaves nothing behind, neither part of the
// record, which would block the port, nor the file it was written in, and the
// server it was for is not left running. The next start succeeds.
func TestARecordThatCannotBeWrittenLeavesNothingBehind(t *testing.T) {
	c := fakeLocal(t, 0)
	defer stopNow(t, c)
	defer func(f func(*os.File, []byte) (int, error)) { writeRecordData = f }(writeRecordData)
	writeRecordData = func(f *os.File, data []byte) (int, error) {
		n, _ := f.Write(data[:len(data)/2])
		return n, errors.New("disk full")
	}
	if _, err := c.EnsureLocal(t.Context(), LocalStart{Directory: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("ensure: %v", err)
	}
	port, _ := c.localPort()
	path := recordPath(t, port)
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "server-*.pid*")); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	if _, err := c.Status(t.Context()); !refused(err) {
		t.Fatalf("the server was left running: %v", err)
	}
	writeRecordData = func(f *os.File, data []byte) (int, error) { return f.Write(data) }
	if status, err := c.EnsureLocal(t.Context(), LocalStart{Directory: t.TempDir()}); err != nil || status.Status != readyStatus {
		t.Fatalf("ensure after the failed write: %+v %v", status, err)
	}
}

// On Windows a record is tied to its process by the stamp: without it, or
// with another, the running server is not taken for the recorded one.
func TestOnWindowsTheStampTiesARecordToItsServer(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("only Windows ties a record to its process by the stamp; Unix reads the command line")
	}
	c := fakeLocal(t, 0)
	defer stopNow(t, c)
	if _, err := c.EnsureLocal(t.Context(), LocalStart{Directory: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	port, _ := c.localPort()
	r, ok, err := readRecord(recordPath(t, port), port)
	if !ok || err != nil || r.stamp == "" || !r.alive() {
		t.Fatalf("record of the running server: %+v %v %v", r, ok, err)
	}
	for _, stamp := range []string{"", r.stamp + "1"} {
		if other := (record{pid: r.pid, log: r.log, stamp: stamp, addr: r.addr}); other.alive() {
			t.Errorf("a record stamped %q was taken for the server", stamp)
		}
	}
}
