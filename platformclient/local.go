package platformclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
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

// EnsureLocal connects to a local server, starting it only on connection
// refusal. Startup is serialized per address across invocations.
func (c *Client) EnsureLocal(ctx context.Context, opts LocalStart) (Status, error) {
	host := c.base.Hostname()
	if c.base.Scheme != "http" || !net.ParseIP(host).IsLoopback() || c.base.Port() == "" || c.base.Path != "" {
		return Status{}, fmt.Errorf("automatic startup requires a loopback IP and explicit port")
	}
	port, err := strconv.Atoi(c.base.Port())
	if err != nil || port < 1 || port > 65535 {
		return Status{}, fmt.Errorf("invalid local port")
	}
	if status, err := c.Status(ctx); !errors.Is(err, syscall.ECONNREFUSED) {
		return status, err
	}
	if err := os.MkdirAll(opts.Directory, 0700); err != nil {
		return Status{}, err
	}
	lock := flock.New(filepath.Join(opts.Directory, fmt.Sprintf("server-%d.lock", port)))
	acquired, err := lock.TryLockContext(ctx, 100*time.Millisecond)
	if err != nil {
		return Status{}, err
	}
	if !acquired {
		return Status{}, fmt.Errorf("local startup lock unavailable")
	}
	defer func() { _ = lock.Close() }()
	if status, err := c.Status(ctx); !errors.Is(err, syscall.ECONNREFUSED) {
		return status, err
	}
	binary, err := exec.LookPath("humagenctl")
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
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	wait, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-wait.Done():
			return Status{}, fmt.Errorf("waiting for local server (%s): %w", logPath, wait.Err())
		case err := <-exited:
			return Status{}, fmt.Errorf("local server exited (%v); see %s", err, logPath)
		case <-tick.C:
			status, err := c.Status(wait)
			if err == nil && status.Status == readyStatus {
				return status, nil
			}
			if err != nil && !errors.Is(err, syscall.ECONNREFUSED) {
				return Status{}, err
			}
		}
	}
}
