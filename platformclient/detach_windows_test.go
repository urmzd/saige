package platformclient

import (
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

// withoutConsoleEnv marks a run of this test binary that runWithoutConsole
// started, so it never starts another.
const withoutConsoleEnv = "PLATFORMCLIENT_WITHOUT_CONSOLE"

// stopIsGraceful reports whether StopLocal, called from this process, asks
// the server to stop: only a process without a console of its own does.
func stopIsGraceful() bool {
	graceful := !hasConsole()
	if !graceful && os.Getenv(withoutConsoleEnv) == "1" {
		panic("a process started without a console has one")
	}
	return graceful
}

// runWithoutConsole runs the named test of this test binary again in a
// process started without a console, and fails if it does not pass there.
func runWithoutConsole(t *testing.T, name string) {
	t.Helper()
	if os.Getenv(withoutConsoleEnv) == "1" {
		t.Fatal("already in a process without a console")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), self, "-test.run=^"+name+"$", "-test.count=1", "-test.v") //nolint:gosec // this test binary
	cmd.Env = append(os.Environ(), withoutConsoleEnv+"=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.DETACHED_PROCESS}
	out, err := cmd.CombinedOutput()
	t.Logf("in a process without a console:\n%s", out)
	if err != nil {
		t.Fatalf("the test failed without a console: %v", err)
	}
	if !strings.Contains(string(out), "StopLocal asks the server to stop") {
		t.Fatal("the test did not run without a console")
	}
}
