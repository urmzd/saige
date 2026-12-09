package docker

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/urmzd/humagen-sdk/sandbox/isolate"
)

const preflightTimeout = 15 * time.Second

// checkDaemon verifies that the daemon can apply the isolation spec.
// Docker can start with resource limits disabled. gVisor's runtime name
// alone does not imply that it applies OCI seccomp or uses host cgroups.
func (d *Driver) checkDaemon(ctx context.Context, connectors bool) error {
	ctx, cancel := context.WithTimeout(ctx, preflightTimeout)
	defer cancel()
	const format = `{"memory":{{json .MemoryLimit}},"swap":{{json .SwapLimit}},"pids":{{json .PidsLimit}},"cpu":{{json .CPUCfsQuota}},"runsc":{{json (index .Runtimes "runsc")}}}`
	out, err := d.cli(ctx, nil, "info", "--format", format)
	if err != nil {
		return fmt.Errorf("%w: docker: inspect daemon: %w", isolate.ErrStart, err)
	}
	var info struct {
		Memory bool
		Swap   bool
		PIDs   bool
		CPU    bool
		Runsc  struct {
			Path string
			Args []string `json:"runtimeArgs"`
		}
	}
	if err := json.Unmarshal(out, &info); err != nil {
		return fmt.Errorf("%w: docker: inspect daemon: %w", isolate.ErrStart, err)
	}
	if !info.Memory || !info.Swap || !info.PIDs || !info.CPU {
		return fmt.Errorf("%w: docker: the daemon must support cgroup limits for memory, swap, processes and CPU", isolate.ErrUnsupported)
	}
	if d.runtime != RuntimeGVisor {
		return nil
	}
	if info.Runsc.Path == "" {
		return fmt.Errorf("%w: docker: runsc is not registered with the Linux Docker daemon", isolate.ErrUnsupported)
	}
	seccomp, ignoreCgroups, hostUDS := false, false, false
	for index, arg := range info.Runsc.Args {
		if arg == "--" {
			break
		}
		if !strings.HasPrefix(arg, "-") {
			continue
		}
		key, value, set := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		switch key {
		case "oci-seccomp":
			enabled, _ := strconv.ParseBool(value)
			seccomp = !set || enabled
		case "ignore-cgroups":
			enabled, err := strconv.ParseBool(value)
			ignoreCgroups = !set || err != nil || enabled
		case "host-uds":
			if !set && index+1 < len(info.Runsc.Args) {
				value = info.Runsc.Args[index+1]
			}
			hostUDS = value == "all"
		}
	}
	if !seccomp || ignoreCgroups || (connectors && !hostUDS) {
		return fmt.Errorf("%w: docker: register runsc with --oci-seccomp and cgroups enabled; connector compartments also require --host-uds=all", isolate.ErrUnsupported)
	}
	return nil
}

// checkProjectMount confirms that the same project directory is seen from
// both sides of the Docker boundary. Docker hosts inside a macOS VM can
// otherwise report mount success for a directory that is not shared.
func (i *instance) checkProjectMount(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, preflightTimeout)
	defer cancel()
	probe := ".mount-" + isolate.NewID()
	want := probe + "\n"
	p := filepath.Join(i.project, probe)
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644) //nolint:gosec // random, nonsensitive token read as the workload user
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(p) }()
	_, err = io.WriteString(f, want)
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	const script = `IFS= read -r token < "/project/$1" && printf '%s\n' "$token"`
	out, err := i.d.cli(ctx, nil, "exec", i.workload, "/bin/sh", "-ec", script, "sh", probe)
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 127 {
			return err
		}
		// An image with an executable idle command need not contain a
		// shell. Verify bind-mount visibility via Docker's copy API.
		return i.copyProjectMountProbe(ctx, probe, want)
	}
	if string(out) != want {
		return errors.New("docker project mount did not expose the host probe's content")
	}
	return nil
}

func (i *instance) copyProjectMountProbe(ctx context.Context, probe, want string) error {
	from := i.workload + ":" + path.Join(isolate.ProjectDir, probe)
	out := &limitBuffer{max: 16 << 10}
	stderr := &tailBuffer{max: 4096}
	cmd := i.d.command(ctx, "cp", from, "-")
	cmd.Env, cmd.Stdout, cmd.Stderr = i.d.env, out, stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("read Docker project mount: %w: %s", err, stderr.String())
	}
	// Inspect one bounded archive entry, without extracting data from the
	// container into the host filesystem.
	tr := tar.NewReader(&out.buf)
	header, err := tr.Next()
	if err != nil || out.over || header.Typeflag != tar.TypeReg || header.Size != int64(len(want)) {
		return errors.New("docker project mount did not expose the host probe")
	}
	data, err := io.ReadAll(io.LimitReader(tr, int64(len(want))+1))
	if err != nil || string(data) != want {
		return errors.New("docker project mount did not expose the host probe's content")
	}
	return nil
}
