package platformclient

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// detach starts the server in a process group of its own, on a console of its
// own without a window. The console keeps it running when the caller's closes,
// and lets a caller without a console of its own send the group CTRL_BREAK,
// which Go programs receive as os.Interrupt.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW}
}

// refused matches a refused connection, which Windows reports as WSAECONNREFUSED.
func refused(err error) bool {
	return errors.Is(err, windows.WSAECONNREFUSED) || errors.Is(err, syscall.ECONNREFUSED)
}

// stillActive is the exit code of a process that has not exited.
const stillActive = 259

// processStamp is pid's creation time, recorded with it so a reused process
// ID, even of another humagenctl, is never taken for the server. Windows does
// not expose another process's command line without reading its memory.
func processStamp(pid int) (string, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid)) //nolint:gosec // process IDs fit in uint32
	if err != nil {
		return "", fmt.Errorf("process %d: %w", pid, err)
	}
	defer func() { _ = windows.CloseHandle(h) }()
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &created, &exited, &kernel, &user); err != nil {
		return "", fmt.Errorf("process %d creation time: %w", pid, err)
	}
	return strconv.FormatInt(created.Nanoseconds(), 10), nil
}

// processGone is false on Windows, which reuses process IDs readily: a
// record this version cannot attribute carries no stamp to tie it to its
// process, so it is kept, with its message, for its owner to remove.
func processGone(int) bool { return false }

// serverAlive reports whether pid is the running humagenctl that was
// recorded with stamp: the creation time ties it to the port it was started for.
func serverAlive(pid int, _ string, stamp string) bool {
	if stamp == "" {
		return false
	}
	if got, err := processStamp(pid); err != nil || got != stamp {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid)) //nolint:gosec // process IDs fit in uint32
	if err != nil {
		return false
	}
	defer func() { _ = windows.CloseHandle(h) }()
	var code uint32
	if windows.GetExitCodeProcess(h, &code) != nil || code != stillActive {
		return false
	}
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n := uint32(windows.MAX_LONG_PATH)
	if windows.QueryFullProcessImageName(h, 0, &buf[0], &n) != nil {
		return false
	}
	return strings.EqualFold(strings.TrimSuffix(filepath.Base(windows.UTF16ToString(buf[:n])), ".exe"), serverBinary)
}

// stopProcess sends the recorded server CTRL_BREAK, when this process can
// without touching a console of its own, and waits for it to stop, as Unix
// waits after SIGTERM. A server that is not sent the event, or that does not
// stop in that time, is terminated.
func stopProcess(ctx context.Context, r record) error {
	if interrupt(r.pid) == nil {
		err := waitGone(ctx, r)
		if err == nil || ctx.Err() != nil {
			return err
		}
	}
	p, err := os.FindProcess(r.pid)
	if err == nil {
		err = p.Kill()
	}
	if err != nil && r.alive() {
		return err
	}
	return waitGone(ctx, r)
}

var (
	kernel32                  = windows.NewLazySystemDLL("kernel32.dll")
	procAttachConsole         = kernel32.NewProc("AttachConsole")
	procFreeConsole           = kernel32.NewProc("FreeConsole")
	procGetConsoleProcessList = kernel32.NewProc("GetConsoleProcessList")

	// consoleMu serializes interrupt, which attaches this process to a console.
	consoleMu sync.Mutex

	// errOwnConsole is why a server is not sent CTRL_BREAK from a process with a console.
	errOwnConsole = errors.New("this process has a console of its own")
)

// interrupt sends CTRL_BREAK to the process group of pid, which detach made
// pid the root of. The event reaches only processes on the sender's console,
// so this process attaches to the server's console for the call and frees it
// after. It does so only when it has no console of its own. One it has is
// never left, even for the call: Go caches the standard handles of the
// console at startup, and output written while they named another console,
// or after a return to the caller's failed, would be lost or fail, and the
// caller could be left with no console at all. Such a caller terminates the
// server instead. A server started without a console, as earlier versions
// started it, cannot be attached to, and is terminated too.
func interrupt(pid int) error {
	consoleMu.Lock()
	defer consoleMu.Unlock()
	if hasConsole() {
		return errOwnConsole
	}
	if ok, _, err := procAttachConsole.Call(uintptr(pid)); ok == 0 {
		return err
	}
	defer func() { _, _, _ = procFreeConsole.Call() }()
	return windows.GenerateConsoleCtrlEvent(windows.CTRL_BREAK_EVENT, uint32(pid)) //nolint:gosec // process IDs fit in uint32
}

// hasConsole reports whether this process is attached to a console. It asks
// for the console's processes rather than its window, which a console
// created without one, as detach creates the server's, does not have.
func hasConsole() bool {
	var pid uint32
	n, _, _ := procGetConsoleProcessList.Call(uintptr(unsafe.Pointer(&pid)), 1) //nolint:gosec // a buffer of the length passed
	return n != 0
}
