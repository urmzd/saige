package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/urmzd/saige/sandbox/isolate"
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

// checkWorkMounts confirms that the same directories are seen from both
// sides of the Docker boundary and are writable as the workload user.
// Docker hosts inside a macOS VM can otherwise report mount success for
// a directory that is unshared or mounted read-only by the VM.
func (i *instance) checkWorkMounts(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, preflightTimeout)
	defer cancel()
	probe := ".mount-" + isolate.NewID()
	for _, dir := range []string{i.work, i.project, i.me} {
		p := filepath.Join(dir, probe)
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644) //nolint:gosec // random, nonsensitive token read as the workload user
		if err != nil {
			return err
		}
		defer func() { _ = os.Remove(p) }()
		_, err = io.WriteString(f, probe)
		if err := errors.Join(err, f.Close()); err != nil {
			return err
		}
	}
	for _, dir := range []string{i.work, i.me} {
		defer func() { _ = os.Remove(filepath.Join(dir, probe+".reply")) }()
	}
	const script = `
for dir in /work /project /me; do
    [ "$(cat "$dir/$1")" = "$1" ] || exit 1
done
printf %s "$1" > "/work/$1.reply"
printf %s "$1" > "/me/$1.reply"
`
	if _, err := i.d.cli(ctx, nil, "exec", i.workload, "/bin/sh", "-ec", script, "sh", probe); err != nil {
		return err
	}
	for _, dir := range []string{i.work, i.me} {
		reply, err := os.Lstat(filepath.Join(dir, probe+".reply"))
		if err != nil {
			return err
		}
		if !reply.Mode().IsRegular() || reply.Size() != int64(len(probe)) {
			return fmt.Errorf("mount %q did not return the host probe", filepath.Base(dir))
		}
	}
	return nil
}
