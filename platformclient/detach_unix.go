//go:build !windows

package platformclient

import (
	"errors"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func detach(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }

func refused(err error) bool { return errors.Is(err, syscall.ECONNREFUSED) }

// serverAlive reports whether pid is a running humagenctl, so a reused
// process ID is never taken for the server.
func serverAlive(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	out, err := exec.Command("/bin/ps", "-o", "comm=", "-p", strconv.Itoa(pid)).Output() //nolint:gosec // numeric process ID
	return err == nil && filepath.Base(strings.TrimSpace(string(out))) == serverBinary
}

func terminate(pid int) error { return syscall.Kill(pid, syscall.SIGTERM) }
