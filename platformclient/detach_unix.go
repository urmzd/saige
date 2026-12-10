//go:build !windows

package platformclient

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

func detach(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }

func refused(err error) bool { return errors.Is(err, syscall.ECONNREFUSED) }

// processStamp is empty on Unix: the server's command line names its address,
// which tells a reused process ID apart.
func processStamp(int) (string, error) { return "", nil }

// serverAlive reports whether pid is a running humagenctl started for addr, so
// a reused process ID, or the server of another port, is never taken for it.
func serverAlive(pid int, addr, _ string) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	command, zombie, ok := processCommand(pid)
	return ok && !zombie && startedFor(command, addr)
}

// processCommand reads pid's command line, and whether it has exited and
// waits to be reaped: from /proc where there is one, else from ps.
func processCommand(pid int) (string, bool, bool) {
	if cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid)); err == nil {
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			return "", false, false
		}
		// The state follows the parenthesized command name, which may hold spaces.
		_, rest, _ := strings.Cut(string(stat[strings.LastIndexByte(string(stat), ')')+1:]), " ")
		return strings.Join(strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00"), " "), strings.HasPrefix(rest, "Z"), true
	}
	ps, err := exec.LookPath("ps")
	if err != nil {
		ps = "/bin/ps"
	}
	out, err := exec.Command(ps, "-ww", "-o", "stat=", "-o", "command=", "-p", strconv.Itoa(pid)).Output() //nolint:gosec // ps from PATH and a numeric process ID
	if err != nil {
		return "", false, false
	}
	state, command, _ := strings.Cut(strings.TrimSpace(string(out)), " ")
	return strings.TrimSpace(command), strings.HasPrefix(state, "Z"), true
}

// processGone reports whether the system has no process pid, so a record of
// it, attributable or not, names nothing left to stop.
func processGone(pid int) bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) }

// startedFor reports whether a command line is the one EnsureLocal runs for
// addr: humagenctl start -yes -addr addr.
func startedFor(command, addr string) bool {
	suffix := " start -yes -addr " + addr
	binary, ok := strings.CutSuffix(command, suffix)
	if !ok {
		return false
	}
	base := binary[strings.LastIndexAny(binary, `/\`)+1:]
	return strings.EqualFold(strings.TrimSuffix(strings.ToLower(base), ".exe"), serverBinary)
}

// stopProcess asks the recorded server to stop with SIGTERM and waits for it.
func stopProcess(ctx context.Context, r record) error {
	if err := syscall.Kill(r.pid, syscall.SIGTERM); err != nil {
		return err
	}
	return waitGone(ctx, r)
}
