package platformclient

import (
	"context"
	"fmt"
	"io"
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
// started that is still starting is waited for, never started again.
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
	if r, ok := readRecord(pidPath, c.base.Host); ok && r.alive() {
		if r.addr != c.base.Host {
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
	if err := os.WriteFile(pidPath, fmt.Appendf(nil, "%d\n%s\n%s\n%s\n", pid, logPath, processStamp(pid), c.base.Host), 0600); err != nil {
		// Unrecorded, the server could never be stopped: do not leave it running.
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return Status{}, err
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	return c.waitReady(ctx, exited, logPath)
}

// StopLocal stops the local server this user started on the client's port.
// It reports false when no such server is running.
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
	r, ok := readRecord(pidPath, c.base.Host)
	if !ok || !r.alive() {
		_ = os.Remove(pidPath)
		return false, nil
	}
	if r.addr != c.base.Host {
		// The record belongs to that address's server: keep it so it can still be stopped.
		return false, fmt.Errorf("the local server on port %d was started for %s: stop it with that address", port, r.addr)
	}
	pid := r.pid
	if err := terminate(pid); err != nil {
		return false, err
	}
	wait, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for r.alive() {
		select {
		case <-wait.Done():
			return false, fmt.Errorf("local server (process %d) did not stop: %w", pid, wait.Err())
		case <-tick.C:
		}
	}
	return true, os.Remove(pidPath)
}

func (c *Client) localPort() (int, error) {
	host := c.base.Hostname()
	if c.base.Scheme != "http" || !net.ParseIP(host).IsLoopback() || c.base.Port() == "" || c.base.Path != "" {
		return 0, fmt.Errorf("automatic startup requires a loopback IP and explicit port")
	}
	port, err := strconv.Atoi(c.base.Port())
	if err != nil || port < 1 || port > 65535 {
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

// readRecord reads the record EnsureLocal wrote. Records written before the
// address was kept are taken to be for addr; a record naming another port is
// not this port's, whatever its process.
func readRecord(path, addr string) (record, bool) {
	data, err := os.ReadFile(path) //nolint:gosec // private cache directory and numeric port
	if err != nil {
		return record{}, false
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	for len(lines) < 4 {
		lines = append(lines, "")
	}
	pid, err := strconv.Atoi(lines[0])
	r := record{pid: pid, log: lines[1], stamp: lines[2], addr: lines[3]}
	if r.addr == "" {
		r.addr = addr
	}
	_, want, _ := net.SplitHostPort(addr)
	_, got, _ := net.SplitHostPort(r.addr)
	return r, err == nil && pid > 0 && got == want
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
