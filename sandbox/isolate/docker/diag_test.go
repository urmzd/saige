package docker

// TEMPORARY diagnostics for the gVisor conformance flake. Removed before the
// pull request is final.

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/urmzd/saige/sandbox/isolate"
)

func diagHostCgroup(name string) string {
	out, err := exec.Command("docker", "inspect", "--format", "{{.State.Pid}}", name).Output()
	if err != nil {
		return ""
	}
	b, err := os.ReadFile("/proc/" + strings.TrimSpace(string(out)) + "/cgroup")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if rest, ok := strings.CutPrefix(line, "0::"); ok {
			return filepath.Join("/sys/fs/cgroup", rest)
		}
	}
	return ""
}

func diagRead(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return "err"
	}
	return strings.Join(strings.Fields(string(b)), " ")
}

// TestDiagPids runs the boundary checks up to the PIDs check, which reports
// what it saw, to find why 100 forks sometimes all succeed.
func TestDiagPids(t *testing.T) {
	if os.Getenv("SANDBOX_DIAG") == "" {
		t.Skip("diagnostics only")
	}
	iters, _ := strconv.Atoi(os.Getenv("SANDBOX_DIAG_ITERS"))
	d, opts := dockerDriver(t, Config{})
	before := []string{
		"! touch /etc/x 2>/dev/null",
		"! touch ../project/x 2>/dev/null && ! rm -f ../project/base.txt 2>/dev/null && [ -e ../project/base.txt ]",
		`[ "$(id -u)" != 0 ]`,
		`grep -q '^CapEff:[[:space:]]*0000000000000000$' /proc/self/status`,
		`grep -q '^NoNewPrivs:[[:space:]]*1$' /proc/self/status`,
		`[ "$(awk -F: 'NR > 2 { gsub(/ /, "", $1); print $1 }' /proc/net/dev)" = lo ]`,
	}
	// Only builtins after the forks, as in the suite.
	const pids = `rm -f /tmp/pids; ( i=0; while [ $i -lt 100 ]; do sleep 30 & echo $! >> /tmp/pids; i=$((i+1)); done ) 2>/tmp/err
read max < /sys/fs/cgroup/pids/pids.max; read cur < /sys/fs/cgroup/pids/pids.current
n=0; alive=0; first=; last=; while read p; do [ -z "$first" ] && first=$p; last=$p; [ -d /proc/$p ] && alive=$((alive+1)); kill $p; n=$((n+1)); done < /tmp/pids
read e < /tmp/err
echo "n=$n alive=$alive first=$first last=$last max=$max cur=$cur err=$e"; [ $n -lt 100 ]`
	bad := 0
	hist := map[string]int{}
	num := func(s string) int64 { v, _ := strconv.ParseInt(s, 10, 64); return v }
	var idleMin, idleMax, memPeak, pidsPeak int64
	for it := 0; it < iters; it++ {
		func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			inst, err := d.Start(ctx, isolate.Spec{Image: opts.Image, Resources: isolate.Resources{CPUMillis: 500, MemoryBytes: 256 << 20, PIDs: 64, DiskBytes: 8 << 20}})
			if err != nil {
				t.Errorf("iter %d: start: %v", it, err)
				return
			}
			defer inst.Close(context.Background())
			if err := inst.Project().Write(ctx, "base.txt", strings.NewReader("base")); err != nil {
				t.Fatal(err)
			}
			cg := diagHostCgroup(namePrefix + inst.ID())
			run := func(script string) (isolate.ExitStatus, string, string, error) {
				var out, errb bytes.Buffer
				cmd := isolate.Command{Argv: []string{"/bin/sh", "-c", script}, Env: map[string]string{"PATH": "/usr/local/bin:/usr/bin:/bin"}, Timeout: time.Minute}
				st, err := inst.Exec(context.Background(), cmd, isolate.Stdio{Stdout: &out, Stderr: &errb})
				return st, out.String(), errb.String(), err
			}
			for _, s := range before {
				if st, _, se, err := run(s); err != nil || st.Code != 0 {
					t.Errorf("iter %d: %q: exit %d err %v stderr %q", it, s, st.Code, err, se)
				}
			}
			hostBefore := diagRead(cg + "/pids.current")
			if idle := num(diagRead(cg + "/memory.current")); idle > 0 {
				if idleMin == 0 || idle < idleMin {
					idleMin = idle
				}
				idleMax = max(idleMax, idle)
			}
			st, out, se, err := run(pids)
			line := strings.TrimSpace(out)
			key := line
			if i := strings.Index(line, " first="); i > 0 {
				key = line[:i]
			}
			hist[key]++
			host := "host pids before=" + hostBefore + " peak=" + diagRead(cg+"/pids.peak") + " max=" + diagRead(cg+"/pids.max") + " events{" + diagRead(cg+"/pids.events") + "} mem.peak=" + diagRead(cg+"/memory.peak") + " mem.events{" + diagRead(cg+"/memory.events") + "}"
			memPeak = max(memPeak, num(diagRead(cg+"/memory.peak")))
			pidsPeak = max(pidsPeak, num(diagRead(cg+"/pids.peak")))
			if err != nil || st.Code != 0 {
				bad++
				_, after, _, _ := run(`read max < /sys/fs/cgroup/pids/pids.max; echo "after: max=$max"; ps -o pid,ppid,args | head -40`)
				t.Errorf("iter %d: PIDS CHECK FAILED: exit %d err %v\n  out: %s\n  stderr: %q\n  %s\n  %s", it, st.Code, err, line, se, host, after)
				return
			}
			if it < 3 {
				t.Logf("iter %d: %s | %s", it, line, host)
			}
		}()
	}
	t.Logf("SUMMARY iters=%d failed=%d host memory after six commands min=%dK max=%dK, peak max=%dK, host pids peak max=%d", iters, bad, idleMin>>10, idleMax>>10, memPeak>>10, pidsPeak)
	for k, v := range hist {
		t.Logf("  %4d x %s", v, k)
	}
}
