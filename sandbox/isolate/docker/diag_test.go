package docker

// TEMPORARY diagnostics for the gVisor conformance flake. Removed before the
// pull request is final.

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/urmzd/saige/sandbox/isolate"
)

func diagEnvInt(name string, def int64) int64 {
	if v, err := strconv.ParseInt(os.Getenv(name), 10, 64); err == nil {
		return v
	}
	return def
}

// hostCgroup is the host cgroup directory of the container's sandbox.
func hostCgroup(name string) (pid, dir string) {
	out, err := exec.Command("docker", "inspect", "--format", "{{.State.Pid}}", name).Output()
	if err != nil {
		return "", ""
	}
	pid = strings.TrimSpace(string(out))
	b, err := os.ReadFile("/proc/" + pid + "/cgroup")
	if err != nil {
		return pid, ""
	}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if rest, ok := strings.CutPrefix(line, "0::"); ok {
			return pid, filepath.Join("/sys/fs/cgroup", rest)
		}
	}
	return pid, ""
}

func readInt(path string) int64 {
	b, err := os.ReadFile(path)
	if err != nil {
		return -1
	}
	v, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil {
		return -2
	}
	return v
}

func readOneLine(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return "err:" + err.Error()
	}
	return strings.Join(strings.Fields(string(b)), " ")
}

func TestDiagBoundary(t *testing.T) {
	if os.Getenv("SANDBOX_DIAG") == "" {
		t.Skip("diagnostics only")
	}
	iters := int(diagEnvInt("SANDBOX_DIAG_ITERS", 20))
	mem := diagEnvInt("SANDBOX_DIAG_MEM", 64<<20)
	gvisorThreadsBase = diagEnvInt("SANDBOX_DIAG_PIDS_BASE", gvisorThreadsBase)
	gvisorThreadsPerTask = diagEnvInt("SANDBOX_DIAG_PIDS_PER_TASK", gvisorThreadsPerTask)
	d, opts := dockerDriver(t, Config{})
	t.Logf("config: mem=%d hostPIDs(64)=%d iters=%d", mem, d.hostPIDs(64), iters)

	checks := []struct{ name, script string }{
		{"noop", "true"},
		{"pids limit", `rm -f /tmp/pids; ( i=0; while [ $i -lt 100 ]; do sleep 30 & echo $! >> /tmp/pids; i=$((i+1)); done ) 2>/dev/null; n=0; while read p; do kill $p; n=$((n+1)); done < /tmp/pids; [ $n -lt 100 ]`},
		{"memory limit", `f=/sys/fs/cgroup/memory.max; [ -e $f ] || f=/sys/fs/cgroup/memory/memory.limit_in_bytes; [ "$(cat $f)" = ` + strconv.FormatInt(mem, 10) + ` ]`},
		{"scratch is bounded", `! dd if=/dev/zero of=/tmp/fill bs=1048576 count=16 2>/dev/null`},
		{"python", `command -v python3 && exec python3 -c 'import ctypes, errno, os, platform, sys; print(1)'`},
	}
	died := 0
	var maxMem, maxPids int64
	for it := 0; it < iters; it++ {
		func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			inst, err := d.Start(ctx, isolate.Spec{Image: opts.Image, Resources: isolate.Resources{CPUMillis: 500, MemoryBytes: mem, PIDs: 64, DiskBytes: 8 << 20}})
			if err != nil {
				t.Errorf("iter %d: start: %v", it, err)
				return
			}
			defer inst.Close(context.Background())
			name := namePrefix + inst.ID()
			pid, cg := hostCgroup(name)
			if it == 0 {
				t.Logf("sandbox pid %s cgroup %s memory.max=%d memory.swap.max=%s pids.max=%d oom.group=%s",
					pid, cg, readInt(cg+"/memory.max"), readOneLine(cg+"/memory.swap.max"), readInt(cg+"/pids.max"), readOneLine(cg+"/memory.oom.group"))
				out, _ := exec.Command("sh", "-c", "ps -eo pid,ppid,nlwp,rss,cgroup:60,args | grep -E 'runsc|PID' | grep -v grep | cut -c1-260").CombinedOutput()
				t.Logf("processes:\n%s", out)
			}
			// Sample the host cgroup while the checks run.
			var peakMem, peakPids atomic.Int64
			stop := make(chan struct{})
			var wg sync.WaitGroup
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stop:
						return
					default:
					}
					if v := readInt(cg + "/memory.current"); v > peakMem.Load() {
						peakMem.Store(v)
					}
					if v := readInt(cg + "/pids.current"); v > peakPids.Load() {
						peakPids.Store(v)
					}
					time.Sleep(2 * time.Millisecond)
				}
			}()
			defer func() { close(stop); wg.Wait() }()
			var line strings.Builder
			for _, c := range checks {
				var out, errb bytes.Buffer
				cmd := isolate.Command{Argv: []string{"/bin/sh", "-c", c.script}, Env: map[string]string{"PATH": "/usr/local/bin:/usr/bin:/bin"}, Timeout: time.Minute}
				st, err := inst.Exec(context.Background(), cmd, isolate.Stdio{Stdout: &out, Stderr: &errb})
				fmt.Fprintf(&line, " [%s: mem=%dK/peak=%dK pids=%d/peak=%d]", c.name,
					readInt(cg+"/memory.current")>>10, readInt(cg+"/memory.peak")>>10, readInt(cg+"/pids.current"), readInt(cg+"/pids.peak"))
				if err != nil || st.Code != 0 {
					died++
					state, _ := exec.Command("docker", "inspect", "--format", "{{json .State}}", name).CombinedOutput()
					t.Errorf("iter %d: DIED at %q: exit %d err %v stderr %q\n  state: %s\n  memory.events: %s\n  pids.events: %s\n  memory.peak=%d pids.peak=%d sampled mem=%d pids=%d\n  memory.stat: %s",
						it, c.name, st.Code, err, errb.String(), bytes.TrimSpace(state),
						readOneLine(cg+"/memory.events"), readOneLine(cg+"/pids.events"),
						readInt(cg+"/memory.peak"), readInt(cg+"/pids.peak"), peakMem.Load(), peakPids.Load(), readOneLine(cg+"/memory.stat"))
					break
				}
			}
			if v := readInt(cg + "/memory.peak"); v > maxMem {
				maxMem = v
			}
			if v := peakMem.Load(); v > maxMem {
				maxMem = v
			}
			if v := readInt(cg + "/pids.peak"); v > maxPids {
				maxPids = v
			}
			if v := peakPids.Load(); v > maxPids {
				maxPids = v
			}
			t.Logf("iter %d:%s sampled peak mem=%dK pids=%d events{%s} pids.events{%s}", it, line.String(), peakMem.Load()>>10, peakPids.Load(),
				readOneLine(cg+"/memory.events"), readOneLine(cg+"/pids.events"))
		}()
	}
	t.Logf("SUMMARY mem=%d hostPIDs=%d iters=%d died=%d max memory=%dK max host pids=%d", mem, d.hostPIDs(64), iters, died, maxMem>>10, maxPids)
}
