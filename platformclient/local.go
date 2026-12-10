package platformclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gofrs/flock"
)

// LocalStart configures startup of the independently installed humagenctl binary.
type LocalStart struct {
	Directory string
	// SetupInput is a terminal for guided first-run setup. Nil selects server defaults.
	SetupInput io.Reader
	Output     io.Writer
}

// startTimeout bounds one wait for a local server to become ready.
var startTimeout = 30 * time.Second

// serverBinary is the server executable EnsureLocal starts and StopLocal stops.
const serverBinary = "humagenctl"

// EnsureLocal connects to a local server, starting it only on connection
// refusal. Startup is serialized per port for this user. A server this user
// started that is still starting is waited for, never started again. Another
// service on the port is reported with ErrNotHumagenServer, and a record of
// the port it cannot attribute is reported, never overwritten.
func (c *Client) EnsureLocal(ctx context.Context, opts LocalStart) (Status, error) {
	port, err := c.localPort()
	if err != nil {
		return Status{}, err
	}
	if status, err := c.Status(ctx); !refused(err) {
		return c.untilReady(ctx, status, err)
	}
	if err := os.MkdirAll(opts.Directory, 0700); err != nil {
		return Status{}, err
	}
	lock, pidPath, err := lockLocal(ctx, port)
	if err != nil {
		return Status{}, err
	}
	defer func() { _ = lock.Close() }()
	if status, err := c.Status(ctx); !refused(err) {
		return c.untilReady(ctx, status, err)
	}
	r, ok, err := readRecord(pidPath, port)
	if err != nil {
		return Status{}, err
	}
	if ok && r.alive() {
		if !sameAddress(r.addr, c.base.Host) {
			return Status{}, fmt.Errorf("port %d is held by the local server started for %s: use that address, or stop it there first", port, r.addr)
		}
		watched, stop := context.WithCancel(ctx)
		defer stop()
		return c.waitReady(ctx, gone(watched, r), r.log)
	}
	binary, err := exec.LookPath(serverBinary)
	if err != nil {
		return Status{}, fmt.Errorf("install the Humagen server executable humagenctl to start a local workspace: %w", err)
	}
	if opts.SetupInput != nil {
		setup := exec.CommandContext(ctx, binary, "setup", "-if-missing") //nolint:gosec // executable comes from LookPath for the fixed humagenctl name
		setup.Stdin, setup.Stdout, setup.Stderr = opts.SetupInput, opts.Output, opts.Output
		if err := setup.Run(); err != nil {
			return Status{}, fmt.Errorf("server setup: %w", err)
		}
	}
	logPath := filepath.Join(opts.Directory, fmt.Sprintf("server-%d.log", port))
	log, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600) //nolint:gosec // private application directory and numeric port
	if err != nil {
		return Status{}, err
	}
	cmd := exec.Command(binary, "start", "-yes", "-addr", c.base.Host) //nolint:gosec // fixed executable and loopback address
	cmd.Stdout, cmd.Stderr = log, log
	detach(cmd)
	err = cmd.Start()
	_ = log.Close()
	if err != nil {
		return Status{}, err
	}
	pid := cmd.Process.Pid
	stamp, err := stampProcess(pid)
	if err == nil {
		err = writeRecord(pidPath, fmt.Appendf(nil, "%d\n%s\n%s\n%s\n", pid, logPath, stamp, c.base.Host))
	}
	if err != nil {
		// Unstamped or unrecorded, the server could never be stopped: do not leave it running.
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return Status{}, fmt.Errorf("local server could not be recorded, so it was not left running: %w", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	return c.waitReady(ctx, exited, logPath)
}

// StopLocal stops the local server this user started on the client's port.
// It reports false when no such server is running. A record it cannot take
// for this client's server, one in another format or for another address,
// is kept and reported as an error.
func (c *Client) StopLocal(ctx context.Context) (bool, error) {
	port, err := c.localPort()
	if err != nil {
		return false, err
	}
	lock, pidPath, err := lockLocal(ctx, port)
	if err != nil {
		return false, err
	}
	defer func() { _ = lock.Close() }()
	r, ok, err := readRecord(pidPath, port)
	if err != nil || !ok {
		return false, err
	}
	if !r.alive() {
		_ = os.Remove(pidPath)
		return false, nil
	}
	if !sameAddress(r.addr, c.base.Host) {
		// The record belongs to that address's server: keep it so it can still be stopped.
		return false, fmt.Errorf("the local server on port %d was started for %s: stop it with that address", port, r.addr)
	}
	if err := stopProcess(ctx, r); err != nil {
		return false, err
	}
	return true, os.Remove(pidPath)
}

// waitGone waits up to startTimeout for a recorded server to stop running.
func waitGone(ctx context.Context, r record) error {
	wait, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for r.alive() {
		select {
		case <-wait.Done():
			return fmt.Errorf("local server (process %d) did not stop: %w", r.pid, wait.Err())
		case <-tick.C:
		}
	}
	return nil
}

func (c *Client) localPort() (int, error) {
	host := c.base.Hostname()
	if c.base.Scheme != "http" || !net.ParseIP(host).IsLoopback() || c.base.Port() == "" || c.base.Path != "" {
		return 0, fmt.Errorf("automatic startup requires a loopback IP and explicit port")
	}
	// New keeps the port in canonical form, so the lock, the record and the
	// server's -addr all name the port the same way.
	port, err := strconv.Atoi(c.base.Port())
	if err != nil {
		return 0, fmt.Errorf("invalid local port")
	}
	return port, nil
}

// lockLocal takes this user's lock for the port. The lock and the record of
// the started process sit in the user cache directory, so every caller of
// this user shares them whatever its own directory.
func lockLocal(ctx context.Context, port int) (*flock.Flock, string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return nil, "", err
	}
	dir = filepath.Join(dir, "humagen")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, "", err
	}
	lock := flock.New(filepath.Join(dir, fmt.Sprintf("server-%d.lock", port)))
	acquired, err := lock.TryLockContext(ctx, 100*time.Millisecond)
	if err != nil {
		return nil, "", err
	}
	if !acquired {
		return nil, "", fmt.Errorf("local startup lock unavailable")
	}
	return lock, filepath.Join(dir, fmt.Sprintf("server-%d.pid", port)), nil
}

// record is what EnsureLocal wrote for a port: the process, its log, its
// process stamp (Windows) and the address it was started for.
type record struct {
	pid              int
	log, stamp, addr string
}

// alive reports whether the recorded server still runs.
func (r record) alive() bool { return serverAlive(r.pid, r.addr, r.stamp) }

// stampProcess is processStamp, which tests replace to see a failure handled.
var stampProcess = processStamp

// writeRecordData writes a record's data to its file, which tests replace to
// see a failed write handled.
var writeRecordData = func(f *os.File, data []byte) (int, error) { return f.Write(data) }

// writeRecord replaces the record at path with data as one step: it writes a
// file beside it, then renames that over it, so a write that fails or is cut
// short never leaves part of a record, which no caller could take for one.
// On any failure the file written is removed. The caller holds the port's lock.
func writeRecord(path string, data []byte) (err error) {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(f.Name())
		}
	}()
	_, err = writeRecordData(f, data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// readRecord reads the record EnsureLocal wrote for port. It reports false
// when there is none. A record it cannot take for this port's, one in another
// format or naming another port, is an error, and the record is left in place,
// unless it starts with the ID of a process that the system reports no longer
// exists, when there is nothing left to stop and it is removed. The caller
// holds the port's lock.
func readRecord(path string, port int) (record, bool, error) {
	r, ok, err := parseRecord(path, port)
	if err != nil && staleRecord(path) {
		if rerr := os.Remove(path); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
			return record{}, false, rerr
		}
		return record{}, false, nil
	}
	return r, ok, err
}

// staleRecord reports whether the record at path starts with the ID of a
// process the system reports no longer exists.
func staleRecord(path string) bool {
	data, err := os.ReadFile(path) //nolint:gosec // private cache directory and numeric port
	if err != nil {
		return false
	}
	first, _, _ := strings.Cut(string(data), "\n")
	pid, err := strconv.ParseInt(first, 10, 32)
	return err == nil && pid > 0 && processGone(int(pid))
}

// parseRecord is readRecord without the removal of a stale record.
func parseRecord(path string, port int) (record, bool, error) {
	data, err := os.ReadFile(path) //nolint:gosec // private cache directory and numeric port
	if errors.Is(err, fs.ErrNotExist) {
		return record{}, false, nil
	}
	if err != nil {
		return record{}, false, err
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	unknown := fmt.Errorf("the local server record %s is not one this version wrote, so it was kept: stop any server it names, then remove it", path)
	if len(lines) != 4 || lines[3] == "" {
		return record{}, false, unknown
	}
	pid, err := strconv.Atoi(lines[0])
	if err != nil || pid <= 0 {
		return record{}, false, unknown
	}
	r := record{pid: pid, log: lines[1], stamp: lines[2], addr: lines[3]}
	_, got, err := net.SplitHostPort(r.addr)
	if err != nil {
		return record{}, false, unknown
	}
	if n, err := strconv.Atoi(got); err != nil || n != port {
		return record{}, false, fmt.Errorf("the local server record %s names %s, not port %d, so it was kept", path, r.addr, port)
	}
	return r, true, nil
}

// gone reports on the returned channel when a server another caller started
// stops running, until ctx ends, so a crash during startup is not waited out.
func gone(ctx context.Context, r record) <-chan error {
	ended := make(chan error, 1)
	go func() {
		tick := time.NewTicker(200 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if !r.alive() {
					ended <- fmt.Errorf("process %d is gone", r.pid)
					return
				}
			}
		}
	}()
	return ended
}

// untilReady returns a ready status, waits for one that is starting, and
// passes any other answer through.
func (c *Client) untilReady(ctx context.Context, status Status, err error) (Status, error) {
	if err != nil || status.Status == readyStatus {
		return status, err
	}
	return c.waitReady(ctx, nil, "")
}

// waitReady polls readiness until the server is ready, the started process
// exits, or startTimeout passes. A nil exited waits on a server started earlier.
func (c *Client) waitReady(ctx context.Context, exited <-chan error, logPath string) (Status, error) {
	see := ""
	if logPath != "" {
		see = "; see " + logPath
	}
	wait, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-wait.Done():
			if ctx.Err() != nil {
				return Status{}, ctx.Err()
			}
			return Status{}, fmt.Errorf("local server is not ready after %s%s", startTimeout, see)
		case err := <-exited:
			return Status{}, fmt.Errorf("local server exited (%v)%s", err, see)
		case <-tick.C:
			status, err := c.Status(wait)
			if wait.Err() != nil {
				continue
			}
			if err == nil && status.Status == readyStatus {
				return status, nil
			}
			if err != nil && !refused(err) {
				return Status{}, err
			}
		}
	}
}
