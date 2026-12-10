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
// and lets StopLocal send the group CTRL_BREAK, which Go programs receive as
// os.Interrupt.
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

// stopProcess sends the recorded server CTRL_BREAK and waits for it to stop,
// as Unix waits after SIGTERM. A server that cannot be sent the event, such as
// one started without a console, or that does not stop in that time, is
// terminated.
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

	// consoleMu serializes interrupt, which moves this process between consoles.
	consoleMu sync.Mutex
)

// interrupt sends CTRL_BREAK to the process group of pid, which detach made
// pid the root of. The event reaches only processes on the sender's console,
// so this process leaves its own console for the server's for the call, then
// returns to its own through another process attached to it. A console no
// other process shares would close when this one left, so then nothing is
// sent and the caller terminates the server instead.
func interrupt(pid int) error {
	consoleMu.Lock()
	defer consoleMu.Unlock()
	own, back := consolePeer()
	if own && back == 0 {
		return errors.New("this process alone holds its console")
	}
	if own {
		if ok, _, err := procFreeConsole.Call(); ok == 0 {
			return err
		}
	}
	defer func() {
		_, _, _ = procFreeConsole.Call()
		if own {
			_, _, _ = procAttachConsole.Call(uintptr(back))
		}
	}()
	if ok, _, err := procAttachConsole.Call(uintptr(pid)); ok == 0 {
		return err
	}
	return windows.GenerateConsoleCtrlEvent(windows.CTRL_BREAK_EVENT, uint32(pid)) //nolint:gosec // process IDs fit in uint32
}

// consolePeer reports whether this process has a console, and another
// process attached to it, through which to attach to it again.
func consolePeer() (bool, uint32) {
	pids := make([]uint32, 16)
	for {
		n, _, _ := procGetConsoleProcessList.Call(uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids))) //nolint:gosec // a buffer of the length passed
		switch {
		case n == 0:
			return false, 0
		case int(n) > len(pids):
			pids = make([]uint32, n)
			continue
		}
		self := windows.GetCurrentProcessId()
		for _, p := range pids[:n] {
			if p != self {
				return true, p
			}
		}
		return true, 0
	}
}
