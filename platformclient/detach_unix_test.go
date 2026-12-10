//go:build !windows

package platformclient

import "testing"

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

// stopIsGraceful reports whether StopLocal asks the server to stop, which on
// Unix it always does.
func stopIsGraceful() bool { return true }

// runWithoutConsole is never needed on Unix, which has no consoles.
func runWithoutConsole(t *testing.T, _ string) {
	t.Helper()
	t.Skip("Unix has no consoles")
}
