package docker

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/urmzd/saige/sandbox/isolate"
)

func fakeInspect(t *testing.T, operation string, answer string) *Driver {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "docker")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n[ \"$1\" = \"$OPERATION\" ] && printf '%s\\n' \"$ANSWER\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return &Driver{bin: bin, runtime: RuntimeGVisor, egress: "gate", env: []string{"OPERATION=" + operation, "ANSWER=" + answer}}
}

func TestGVisorRuntimeRequiresTheBoundarySettings(t *testing.T) {
	for _, tt := range []struct {
		name       string
		info       string
		connectors bool
		want       error
	}{
		{"missing runtime", `null`, false, isolate.ErrUnsupported},
		{"missing seccomp", `{"path":"runsc","runtimeArgs":["--host-uds=all"]}`, false, isolate.ErrUnsupported},
		{"disabled cgroups", `{"path":"runsc","runtimeArgs":["--oci-seccomp","--ignore-cgroups"]}`, false, isolate.ErrUnsupported},
		{"disabled cgroups with a short flag", `{"path":"runsc","runtimeArgs":["--oci-seccomp","-ignore-cgroups=1"]}`, false, isolate.ErrUnsupported},
		{"disabled seccomp", `{"path":"runsc","runtimeArgs":["--oci-seccomp","--oci-seccomp=false"]}`, false, isolate.ErrUnsupported},
		{"missing host UDS with connectors", `{"path":"runsc","runtimeArgs":["--oci-seccomp"]}`, true, isolate.ErrUnsupported},
		{"workload only", `{"path":"runsc","runtimeArgs":["--oci-seccomp=true"]}`, false, nil},
		{"both compartments", `{"path":"runsc","runtimeArgs":["--oci-seccomp","--host-uds=all"]}`, true, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := fakeInspect(t, "info", `{"memory":true,"swap":true,"pids":true,"cpu":true,"runsc":`+tt.info+`}`)
			if err := d.checkDaemon(t.Context(), tt.connectors); !errors.Is(err, tt.want) {
				t.Fatalf("checkDaemon = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestDockerWithoutCgroupsRefusesToStart(t *testing.T) {
	d := fakeInspect(t, "info", `{"memory":false,"swap":false,"pids":false,"cpu":false}`)
	d.runtime = RuntimeRunc
	if _, err := d.Start(t.Context(), isolate.Spec{Image: "img"}); !errors.Is(err, isolate.ErrUnsupported) {
		t.Fatalf("Start = %v, want ErrUnsupported", err)
	}
}

func TestEgressUsesVerifiedNetworkIDAndRechecksIt(t *testing.T) {
	id := strings.Repeat("a", 64)
	d := fakeInspect(t, "network", id)
	got, err := d.egressNetworkID(t.Context())
	if err != nil || network(isolate.Network{Proxy: "gate:3128"}, got) != id {
		t.Fatalf("first check = %q, %v", got, err)
	}
	d.env[1] = "ANSWER=" // A replacement under the same name is no longer internal.
	if _, err := d.egressNetworkID(t.Context()); !errors.Is(err, isolate.ErrUnsupported) {
		t.Fatalf("replacement check = %v, want ErrUnsupported", err)
	}
	if got := network(isolate.Network{}, id); got != "none" {
		t.Fatalf("network without a proxy = %q", got)
	}
}

func TestWorkMountProbeRejectsASeparateFilesystemAndCleansUp(t *testing.T) {
	dirs := []string{t.TempDir(), t.TempDir(), t.TempDir()}
	// Simulate docker exec succeeding against an unrelated VM directory.
	d := fakeInspect(t, "exec", "")
	i := &instance{d: d, work: dirs[0], project: dirs[1], me: dirs[2]}
	if err := i.checkWorkMounts(t.Context()); err == nil {
		t.Fatal("a separate filesystem passed the mount probe")
	}
	for _, dir := range dirs {
		files, err := os.ReadDir(dir)
		if err != nil || len(files) != 0 {
			t.Fatalf("probe left files in %q: %v, %v", dir, files, err)
		}
	}
}

func TestWorkMountProbeSupportsAnImageWithoutShell(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(t.TempDir(), "docker")
	const script = `#!/bin/sh
set -eu
case "$1" in
    exec) exit 127 ;;
    cp)
        if [ "$2" = '-' ]; then
            tar -xf - -C "$MOUNT_TEST_ROOT${3#*:}"
        else
            item=${2#*:}
            tar -cf - -C "$MOUNT_TEST_ROOT${item%/*}" "${item##*/}"
        fi ;;
    *) exit 2 ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	d := &Driver{bin: bin, env: []string{"PATH=" + os.Getenv("PATH"), "MOUNT_TEST_ROOT=" + root}}
	i := &instance{d: d, workload: "example", work: filepath.Join(root, "work"), project: filepath.Join(root, "project"), me: filepath.Join(root, "me")}
	for _, dir := range []string{i.work, i.project, i.me} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := i.checkWorkMounts(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{i.work, i.project, i.me} {
		files, err := os.ReadDir(dir)
		if err != nil || len(files) != 0 {
			t.Fatalf("probe left files in %q: %v, %v", dir, files, err)
		}
	}
}
