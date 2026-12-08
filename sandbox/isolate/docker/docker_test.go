package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/urmzd/humagen-sdk/sandbox/isolate"
	"github.com/urmzd/humagen-sdk/sandbox/isolate/isolatetest"
	"github.com/urmzd/humagen-sdk/sandbox/workspace"
)

// testImage has a shell, busybox tools and python3. Override it with
// SANDBOX_DOCKER_TEST_IMAGE.
const testImage = "python:3.13-alpine"

// The arguments every container starts with carry the whole boundary, so
// they are checked without a daemon.
func TestRunArgsLockTheContainerDown(t *testing.T) {
	d := &Driver{bin: "docker", runtime: RuntimeGVisor, idle: []string{"sleep", "infinity"}}
	args := d.runArgs("i-1", container{
		name: "sandbox-i-1", compartment: isolate.Workload, image: "img", user: "1000:1000",
		resources: isolate.Resources{CPUMillis: 250}, workDir: "/work", mounts: []string{"type=volume,source=sandbox-i-1-work,target=/work,volume-nocopy"},
	}, map[string]string{"team": "a"})
	joined := " " + strings.Join(args, " ") + " "
	for _, want := range []string{
		" --runtime runsc ", " --network none ", " --read-only ", " --cap-drop ALL ",
		" --security-opt no-new-privileges ", " --security-opt seccomp=/dev/stdin ", " --user 1000:1000 ", " --pids-limit 1088 ",
		" --memory 536870912 ", " --memory-swap 536870912 ", " --cpus 0.250 ",
		" --tmpfs /tmp:rw,nosuid,nodev,mode=1777,size=268435456 ", " --init ",
		" --label sandbox.instance=i-1 ", " --label sandbox.compartment=workload ", " --label team=a ",
		" --mount type=volume,source=sandbox-i-1-work,target=/work,volume-nocopy ", " --entrypoint sleep img infinity ",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("run args lack %q:\n%s", want, joined)
		}
	}
}

// Writable volumes are tmpfs mounts whose independent limits are passed to
// the daemon; the remote project volume remains ordinary and root-owned.
func TestWritableVolumesCarryLimits(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "args")
	bin := filepath.Join(dir, "docker")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$LOG\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	d := &Driver{bin: bin, env: []string{"LOG=" + log}}
	i := &instance{d: d, id: "i-1", remote: true}
	mounts, err := i.createVolumes(t.Context(), isolate.Resources{WorkBytes: 7, PersonBytes: 11})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(mounts, " "); got != "type=volume,source=sandbox-i-1-work,target=/work,volume-nocopy type=volume,source=sandbox-i-1-me,target=/me,volume-nocopy type=volume,source=sandbox-i-1-project,target=/project,volume-nocopy" {
		t.Fatalf("mounts = %q", got)
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 3 {
		t.Fatalf("volume creates = %q", lines)
	}
	for index, want := range []string{
		"--opt type=tmpfs --opt device=tmpfs --opt o=nosuid,nodev,mode=0777,size=7 --label sandbox.instance=i-1 sandbox-i-1-work",
		"--opt type=tmpfs --opt device=tmpfs --opt o=nosuid,nodev,mode=0777,size=11 --label sandbox.instance=i-1 sandbox-i-1-me",
	} {
		if !strings.Contains(lines[index], want) {
			t.Errorf("create %d = %q, want %q", index, lines[index], want)
		}
	}
	if strings.Contains(lines[2], "--opt") || !strings.HasSuffix(lines[2], "sandbox-i-1-project") {
		t.Errorf("project create = %q", lines[2])
	}
}

// Production cannot fall back to a runtime that shares the host kernel
// without saying so.
func TestNewRequiresASandboxRuntime(t *testing.T) {
	bin, err := os.Executable() // any binary: New does not run it
	if err != nil {
		t.Fatal(err)
	}
	for _, rt := range []string{RuntimeRunc, "crun", "io.containerd.runc.v2"} {
		if _, err := New(Config{Binary: bin, Runtime: rt}); !errors.Is(err, ErrInsecureRuntime) {
			t.Errorf("%s: err = %v, want ErrInsecureRuntime", rt, err)
		}
	}
	d, err := New(Config{Binary: bin})
	if err != nil || d.runtime != RuntimeGVisor {
		t.Fatalf("default runtime: %v, %v", d, err)
	}
	var log strings.Builder
	d, err = New(Config{Binary: bin, Runtime: RuntimeRunc, InsecureDevelopmentRuntime: true, Log: &log})
	if err != nil || d.runtime != RuntimeRunc {
		t.Fatalf("opted in: %v, %v", d, err)
	}
	if !strings.Contains(log.String(), "NOT a boundary") {
		t.Fatalf("no warning: %q", log.String())
	}
}

// The profile is Docker's default with the denied syscalls never allowed,
// whatever capabilities a rule is conditioned on.
func TestSeccompProfileDeniesTheListedSyscalls(t *testing.T) {
	var p struct {
		DefaultAction   string `json:"defaultAction"`
		DefaultErrnoRet *int   `json:"defaultErrnoRet"`
		Syscalls        []struct {
			Names  []string          `json:"names"`
			Action string            `json:"action"`
			Args   []json.RawMessage `json:"args"`
		} `json:"syscalls"`
	}
	if err := json.Unmarshal(seccompProfile, &p); err != nil {
		t.Fatal(err)
	}
	if p.DefaultAction != "SCMP_ACT_ERRNO" || p.DefaultErrnoRet == nil || *p.DefaultErrnoRet != 1 {
		t.Fatalf("default: %s %v, want SCMP_ACT_ERRNO with EPERM", p.DefaultAction, p.DefaultErrnoRet)
	}
	allowed := map[string]bool{}
	for _, r := range p.Syscalls {
		for _, n := range r.Names {
			if r.Action != "SCMP_ACT_ALLOW" {
				continue
			}
			if slices.Contains(deniedSyscalls, n) {
				t.Errorf("%s is allowed", n)
			}
			if n == "personality" && len(r.Args) == 0 {
				t.Error("personality is allowed with any argument")
			}
			allowed[n] = true
		}
	}
	// What a workload needs is still there.
	for _, n := range []string{"read", "write", "execve", "clone", "openat", "socket", "personality"} {
		if !allowed[n] {
			t.Errorf("%s is not allowed", n)
		}
	}
}

// Under gVisor the host cgroup's PIDs limit bounds gVisor's own threads,
// so it gets room for them; the workload's limit is set in the sandbox.
func TestHostPIDsLimit(t *testing.T) {
	if got := (&Driver{runtime: RuntimeRunc}).hostPIDs(64); got != 64 {
		t.Errorf("runc: %d", got)
	}
	if got := (&Driver{runtime: RuntimeGVisor}).hostPIDs(64); got != 64*gvisorThreadsPerTask+gvisorThreadsBase {
		t.Errorf("runsc: %d", got)
	}
}

func TestBindRefusesCSVInjection(t *testing.T) {
	if _, err := bind("/a,target=/etc", "/work", false); !errors.Is(err, isolate.ErrUnsupported) {
		t.Fatalf("err = %v", err)
	}
	m, err := bind("/p", "/project", true)
	if err != nil || m != "type=bind,source=/p,target=/project,readonly" {
		t.Fatalf("%q, %v", m, err)
	}
}

func TestDefaultUserIsNeverRoot(t *testing.T) {
	if got := defaultUser("7:7"); got != "7:7" {
		t.Fatalf("explicit user replaced: %q", got)
	}
	uid, _, err := isolate.ParseUser(defaultUser(""))
	if err != nil || uid <= 0 {
		t.Fatalf("default user %q: %v", defaultUser(""), err)
	}
}

func TestCLIFailures(t *testing.T) {
	for _, c := range []struct {
		code   int
		stderr string
		want   bool
	}{
		{127, "OCI runtime exec failed: exec failed: executable file not found", true},
		{127, "sh: nope: not found", false},
		{1, "Error response from daemon: container x is not running", true},
		{1, "some failure", false},
		{3, "Error response from daemon:", false},
	} {
		if got := cliFailed(c.code, c.stderr); got != c.want {
			t.Errorf("cliFailed(%d, %q) = %v", c.code, c.stderr, got)
		}
	}
}

// What the daemon says of a container decides whether an instance died.
func TestDeadState(t *testing.T) {
	for _, c := range []struct {
		state string
		want  string
		dead  bool
	}{
		{`{"Status":"running","Running":true,"OOMKilled":false,"ExitCode":0,"Error":""}`, "", false},
		{`{"Status":"paused","Running":true,"Paused":true,"ExitCode":0}`, "", false},
		{`{"Status":"exited","Running":false,"OOMKilled":true,"ExitCode":137,"Error":""}`, "the container is exited with exit code 137, killed at its memory limit", true},
		{`{"Status":"exited","Running":false,"OOMKilled":false,"ExitCode":2,"Error":"boom"}`, "the container is exited with exit code 2: boom", true},
		{`{"Status":"dead","Running":false,"ExitCode":0}`, "the container is dead with exit code 0", true},
		// Not an answer: the command's own result stands.
		{`{"Status":"created","Running":false,"ExitCode":0}`, "", false},
		{`not json`, "", false},
		{`{}`, "", false},
		{``, "", false},
	} {
		if got, dead := deadState([]byte(c.state)); got != c.want || dead != c.dead {
			t.Errorf("deadState(%s) = %q, %v, want %q, %v", c.state, got, dead, c.want, c.dead)
		}
	}
}

// Only an exit a runtime gives a command it lost makes the driver wait
// for the daemon to report the container's end.
func TestLostCommand(t *testing.T) {
	for _, c := range []struct {
		code   int
		stderr string
		want   bool
	}{
		{128, `waiting on pid 21: waiting on PID 21 in sandbox "eb8f": urpc method "containerManager.WaitPID" failed: EOF`, true},
		{128, "fatal: not a git repository", false},
		{137, "", true},
		{127, "sh: nope: not found", false},
		{1, `urpc method "containerManager.WaitPID" failed: EOF`, false},
		{0, "", false},
	} {
		if got := lostCommand(c.code, c.stderr); got != c.want {
			t.Errorf("lostCommand(%d, %q) = %v", c.code, c.stderr, got)
		}
	}
}

// A restart ends its container's commands on purpose: a command that
// crossed one, or started under one, is not asked whether the instance died.
func TestRestartedCommandsAreNotAskedAboutDeath(t *testing.T) {
	i := &instance{}
	since := 0
	if i.restarted("c", since) {
		t.Fatal("restarted before any restart")
	}
	done := i.restart("c")
	if !i.restarted("c", since) || !i.restarted("c", 1) {
		t.Fatal("a restart under way is not seen")
	}
	if i.restarted("other", 0) {
		t.Fatal("a restart of one container is seen on another")
	}
	done()
	if !i.restarted("c", since) {
		t.Fatal("a command from before the restart does not see it")
	}
	if i.restarted("c", 1) {
		t.Fatal("a command from after the restart sees it")
	}
}

// runningDocker is a docker CLI that says every container runs, and
// counts how often it was asked.
func runningDocker(t *testing.T) (*Driver, func() int) {
	t.Helper()
	dir := t.TempDir()
	count := filepath.Join(dir, "count")
	bin := filepath.Join(dir, "docker")
	script := "#!/bin/sh\necho x >> \"$COUNT\"\necho '{\"Status\":\"running\",\"Running\":true}'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	asked := func() int {
		b, err := os.ReadFile(count)
		if errors.Is(err, os.ErrNotExist) {
			return 0
		}
		if err != nil {
			t.Fatal(err)
		}
		return strings.Count(string(b), "x")
	}
	return &Driver{bin: bin, runtime: RuntimeGVisor, env: []string{"COUNT=" + count}}, asked
}

// A workload can make Exec wait for the daemon (exit 137), so the wait
// asks the daemon a few times with growing pauses, not every 50 ms.
func TestDiedAsksTheDaemonWithBackoff(t *testing.T) {
	d, asked := runningDocker(t)
	start := time.Now()
	if state, dead := d.died(context.Background(), "c", deathGrace); dead {
		t.Fatalf("died = %q, true for a running container", state)
	}
	if took := time.Since(start); took < deathGrace {
		t.Errorf("gave up after %s, before the grace of %s", took, deathGrace)
	}
	// 50, 100, 200 and 400 ms, then 500 ms: at most 11 questions in 3
	// seconds. A loaded host asks fewer, never more.
	if n := asked(); n < 1 || n > 12 {
		t.Errorf("asked the daemon %d times in %s", n, deathGrace)
	}
}

// expired is a context whose end reads as a passed deadline.
type expired struct{ context.Context }

func (e expired) Err() error {
	if e.Context.Err() != nil {
		return context.DeadlineExceeded
	}
	return nil
}

// A caller that ends during the wait, or had ended before it, gets its own
// error back at once: not the exit code, and no more questions to the
// daemon. The caller ends on a signal (the daemon's first question), never
// after a fixed time, so a loaded host cannot miss the window.
func TestOutcomeAnswersAnEndedCallerAtOnce(t *testing.T) {
	for _, c := range []struct {
		name string
		// When the caller ends: before outcome, or at the first question.
		before bool
		wrap   func(context.Context) context.Context
		want   error
	}{
		{"cancelled during the wait", false, func(ctx context.Context) context.Context { return ctx }, context.Canceled},
		{"deadline during the wait", false, func(ctx context.Context) context.Context { return expired{ctx} }, context.DeadlineExceeded},
		{"cancelled before", true, func(ctx context.Context) context.Context { return ctx }, context.Canceled},
		{"deadline before", true, func(ctx context.Context) context.Context { return expired{ctx} }, context.DeadlineExceeded},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, asked := runningDocker(t)
			i := &instance{d: d}
			inner, cancel := context.WithCancel(context.Background())
			defer cancel()
			ctx := c.wrap(inner)
			atEnd := make(chan int, 1)
			returned := make(chan struct{})
			if c.before {
				cancel()
				atEnd <- 0
			} else {
				go func() {
					deadline := time.Now().Add(time.Minute)
					for asked() == 0 && time.Now().Before(deadline) {
						select {
						case <-returned:
							atEnd <- -1
							return
						case <-time.After(5 * time.Millisecond):
						}
					}
					n := asked()
					cancel()
					atEnd <- n
				}()
			}
			st, err := i.outcome(ctx, "c", 0, 137, "", "")
			close(returned)
			n := <-atEnd
			if n < 0 || (!c.before && n == 0) {
				t.Fatalf("outcome = %+v, %v before the daemon was asked", st, err)
			}
			if !errors.Is(err, c.want) || errors.Is(err, isolate.ErrInstanceDied) {
				t.Errorf("outcome = %+v, %v, want %v", st, err, c.want)
			}
			// At most the question under way when the caller ended.
			if more := asked() - n; more > 1 {
				t.Errorf("asked the daemon %d more times after the caller ended", more)
			}
		})
	}
	// A caller that is still there gets the command's exit code after the
	// grace, when the daemon says the container runs.
	d, _ := runningDocker(t)
	if st, err := (&instance{d: d}).outcome(context.Background(), "c", 0, 137, "", ""); err != nil || st.Code != 137 {
		t.Errorf("outcome = %+v, %v, want exit 137", st, err)
	}
}

// A configured shared bridge cannot turn a proxy into the compartment's only
// route, so both workload and connector proxy requests fail before daemon use.
func TestStartRefusesProxyOnSharedNetwork(t *testing.T) {
	bin, err := os.Executable() // New does not run it, and Start rejects before daemon inspection.
	if err != nil {
		t.Fatal(err)
	}
	d, err := New(Config{
		Binary: bin, Runtime: RuntimeRunc, InsecureDevelopmentRuntime: true,
		Log: io.Discard, WorkRoot: t.TempDir(), EgressNetwork: "shared-egress",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, spec := range []isolate.Spec{
		{Image: "img", Network: isolate.Network{Proxy: "gate:3128"}},
		{Image: "img", Connectors: &isolate.ConnectorSpec{Network: isolate.Network{Proxy: "gate:3128"}}},
	} {
		if _, err := d.Start(context.Background(), spec); !errors.Is(err, isolate.ErrUnsupported) {
			t.Fatalf("a proxy with a configured shared network: err = %v", err)
		}
	}
}

// dockerDriver returns a driver against a reachable daemon with the test
// image pulled, or skips; with SANDBOX_DOCKER_TEST_REQUIRED set it fails
// instead, so a CI job cannot pass by skipping.
func dockerDriver(t *testing.T, cfg Config) (*Driver, isolatetest.Options) {
	t.Helper()
	skip := t.Skip
	if os.Getenv("SANDBOX_DOCKER_TEST_REQUIRED") != "" {
		skip = t.Fatal
	}
	if testing.Short() {
		skip("docker tests are skipped in -short mode")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		skip("docker is not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := exec.CommandContext(ctx, "docker", "info").Run(); err != nil {
		skip("the docker daemon is not reachable")
	}
	image := os.Getenv("SANDBOX_DOCKER_TEST_IMAGE")
	if image == "" {
		image = testImage
	}
	if exec.Command("docker", "image", "inspect", image).Run() != nil {
		if out, err := exec.Command("docker", "pull", image).CombinedOutput(); err != nil {
			skip(fmt.Sprintf("cannot pull %s: %v: %s", image, err, out))
		}
	}
	// Docker Desktop and Colima share only some host directories with
	// their VM; the user cache directory is under HOME, which they do.
	base := os.Getenv("SANDBOX_DOCKER_TEST_DIR")
	if base == "" {
		cache, err := os.UserCacheDir()
		if err != nil {
			t.Fatal(err)
		}
		base = filepath.Join(cache, "sandbox-test")
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	tempDir := func(t testing.TB) string {
		dir, err := os.MkdirTemp(base, "t-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		return dir
	}
	cfg.WorkRoot = tempDir(t)
	// The runtime under test: runc by default, which needs the
	// development opt-in, or SANDBOX_DOCKER_TEST_RUNTIME (runsc in CI).
	if cfg.Runtime == "" {
		cfg.Runtime = os.Getenv("SANDBOX_DOCKER_TEST_RUNTIME")
	}
	if cfg.Runtime == "" {
		cfg.Runtime = RuntimeRunc
	}
	cfg.InsecureDevelopmentRuntime = !sandboxRuntimes[cfg.Runtime]
	cfg.Log = io.Discard
	d, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	d.track = func(id string) { started.Store(id, true) }
	return d, isolatetest.Options{
		Image:    image,
		Env:      map[string]string{"PATH": "/usr/local/bin:/usr/bin:/bin"},
		TempDir:  tempDir,
		Isolated: true,
	}
}

func TestConformance(t *testing.T) {
	d, opts := dockerDriver(t, Config{})
	isolatetest.Run(t, d, opts)
	assertNoLeftovers(t, d)
}

// Every container runs under the driver's runtime.
func TestRuntimeIsHonored(t *testing.T) {
	d, opts := dockerDriver(t, Config{})
	inst, err := d.Start(context.Background(), isolate.Spec{Image: opts.Image, Connectors: &isolate.ConnectorSpec{}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inst.Close(context.Background()) }()
	i := inst.(*instance)
	out, err := exec.Command("docker", "inspect", "--format", "{{.HostConfig.Runtime}}", i.workload, i.connectors).Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Fields(string(out)); len(got) != 2 || got[0] != d.runtime || got[1] != d.runtime {
		t.Fatalf("runtimes %q, want %s", got, d.runtime)
	}
	t.Logf("runtime %s", d.runtime)
}

// A runtime the daemon does not have fails the start, so the runtime flag
// is passed and honored rather than silently dropped.
func TestUnknownRuntimeFailsToStart(t *testing.T) {
	d, opts := dockerDriver(t, Config{Runtime: "sandbox-no-such-runtime"})
	inst, err := d.Start(context.Background(), isolate.Spec{Image: opts.Image})
	if !errors.Is(err, isolate.ErrStart) {
		if inst != nil {
			_ = inst.Close(context.Background())
		}
		t.Fatalf("err = %v, want ErrStart", err)
	}
	assertNoLeftovers(t, d)
}

func TestCloseRemovesEverything(t *testing.T) {
	d, opts := dockerDriver(t, Config{})
	inst, err := d.Start(context.Background(), isolate.Spec{Image: opts.Image, Connectors: &isolate.ConnectorSpec{}})
	if err != nil {
		t.Fatal(err)
	}
	root := inst.(*instance).root
	if err := inst.Me().Write(context.Background(), "memory/note.md", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	if err := inst.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("instance directory survived: %v", err)
	}
	assertNoLeftovers(t, d)
}

// An instance whose container ended under a command says so, with the
// daemon's account, instead of handing back the exit code the CLI reports
// for a command it lost. Every later command says the same.
func TestExecReportsADeadInstance(t *testing.T) {
	d, opts := dockerDriver(t, Config{})
	ctx := context.Background()
	inst, err := d.Start(ctx, isolate.Spec{Image: opts.Image})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := inst.Close(ctx); err != nil {
			t.Errorf("close: %v", err)
		}
		assertNoLeftovers(t, d)
	})
	env := map[string]string{"PATH": opts.Env["PATH"]}

	// A command that ends itself with a signal is the command's exit, in
	// an instance that lives on.
	st, err := inst.Exec(ctx, isolate.Command{Argv: []string{"/bin/sh", "-c", "kill -9 $$"}, Env: env}, isolate.Stdio{})
	if err != nil || st.Code != 137 {
		t.Fatalf("a killed command: %+v, %v, want exit 137", st, err)
	}
	if st, err := inst.Exec(ctx, isolate.Command{Argv: []string{"/no/such/binary"}, Env: env}, isolate.Stdio{}); !errors.Is(err, isolate.ErrStart) || errors.Is(err, isolate.ErrInstanceDied) {
		t.Fatalf("a missing binary: %+v, %v, want ErrStart", st, err)
	}

	type outcome struct {
		st  isolate.ExitStatus
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		st, err := inst.Exec(ctx, isolate.Command{Argv: []string{"/bin/sh", "-c", "touch started; sleep 60"}, Env: env}, isolate.Stdio{})
		done <- outcome{st, err}
	}()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if rc, err := inst.Files().Read(ctx, "started"); err == nil {
			rc.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the command did not start")
		}
		time.Sleep(50 * time.Millisecond)
	}
	// The sandbox ends under the command, as it does when the host kills it.
	if out, err := exec.Command("docker", "kill", inst.(*instance).workload).CombinedOutput(); err != nil {
		t.Fatalf("docker kill: %v: %s", err, out)
	}
	select {
	case o := <-done:
		if !errors.Is(o.err, isolate.ErrInstanceDied) {
			t.Fatalf("the running command: %+v, %v, want ErrInstanceDied", o.st, o.err)
		}
		if !strings.Contains(o.err.Error(), "exit code 137") {
			t.Errorf("the error does not carry the container's state: %v", o.err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the command outlived its instance")
	}
	if st, err := inst.Exec(ctx, isolate.Command{Argv: []string{"true"}, Env: env}, isolate.Stdio{}); !errors.Is(err, isolate.ErrInstanceDied) {
		t.Fatalf("a later command: %+v, %v, want ErrInstanceDied", st, err)
	}
}

// The workload can end its own instance: the first process runs as the
// workload's user, and ending it ends the compartment. Exec reports that as
// a dead instance, which is why ErrInstanceDied is not a host fault.
func TestTheWorkloadCanEndItsInstance(t *testing.T) {
	d, opts := dockerDriver(t, Config{})
	ctx := context.Background()
	inst, err := d.Start(ctx, isolate.Spec{Image: opts.Image})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := inst.Close(ctx); err != nil {
			t.Errorf("close: %v", err)
		}
		assertNoLeftovers(t, d)
	})
	env := map[string]string{"PATH": opts.Env["PATH"]}
	st, err := inst.Exec(ctx, isolate.Command{Argv: []string{"/bin/sh", "-c", "kill -TERM 1; sleep 60"}, Env: env, Timeout: 2 * time.Minute}, isolate.Stdio{})
	if errors.Is(err, isolate.ErrInstanceDied) {
		return
	}
	// A daemon slower than the grace reports the end later: the command
	// still did not finish, and the next command learns of the end.
	if err != nil || st.Code == 0 {
		t.Fatalf("kill -TERM 1: %+v, %v, want ErrInstanceDied or a lost command", st, err)
	}
	deadline := time.Now().Add(time.Minute)
	for {
		st, err := inst.Exec(ctx, isolate.Command{Argv: []string{"true"}, Env: env}, isolate.Stdio{})
		if errors.Is(err, isolate.ErrInstanceDied) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("after kill -TERM 1: %+v, %v, want ErrInstanceDied", st, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// Under gVisor the memory limit bounds the whole sandbox, so a workload
// that reaches it ends the instance, and Exec names the limit. A runtime
// that shares the host kernel loses only the process: an exit status.
func TestMemoryLimitEndsAGVisorInstance(t *testing.T) {
	d, opts := dockerDriver(t, Config{})
	ctx := context.Background()
	inst, err := d.Start(ctx, isolate.Spec{Image: opts.Image, Resources: isolate.Resources{MemoryBytes: 128 << 20}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := inst.Close(ctx); err != nil {
			t.Errorf("close: %v", err)
		}
		assertNoLeftovers(t, d)
	})
	var stderr strings.Builder
	st, err := inst.Exec(ctx, isolate.Command{
		Argv: []string{"python3", "-c", "x = b'x' * (512 << 20)"},
		Env:  map[string]string{"PATH": opts.Env["PATH"]},
	}, isolate.Stdio{Stderr: &stderr})
	if d.runtime != RuntimeGVisor {
		if err != nil || st.Code == 0 {
			t.Fatalf("over the memory limit: %+v, %v, stderr %q, want a failed command", st, err, stderr.String())
		}
		return
	}
	if !errors.Is(err, isolate.ErrInstanceDied) || !strings.Contains(err.Error(), "memory limit") {
		t.Fatalf("over the memory limit: %+v, %v, stderr %q, want ErrInstanceDied naming the memory limit", st, err, stderr.String())
	}
}

// A pool over the real driver: leases are fresh instances, and nothing is
// left once leases are released and the pool is closed.
func TestPoolOverDocker(t *testing.T) {
	d, opts := dockerDriver(t, Config{})
	pool := isolate.NewPool(d, isolate.PoolConfig{Warm: 2, Max: 4})
	spec := isolate.Spec{Image: opts.Image}
	ctx := context.Background()
	seen := map[string]bool{}
	for range 4 {
		l, err := pool.Lease(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		if seen[l.ID()] {
			t.Fatalf("instance %s leased twice", l.ID())
		}
		seen[l.ID()] = true
		st, err := l.Exec(ctx, isolate.Command{Argv: []string{"/bin/sh", "-c", "test ! -e marker && touch marker"}}, isolate.Stdio{})
		if err != nil || st.Code != 0 {
			t.Fatalf("a leased instance was not fresh: %+v, %v", st, err)
		}
		if err := l.Release(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := pool.Close(ctx); err != nil {
		t.Fatal(err)
	}
	assertNoLeftovers(t, d)
}

// started holds every instance ID this test process's drivers made, so
// assertNoLeftovers ignores containers another process (a parallel run in
// another checkout) owns on the same daemon.
var started sync.Map

// assertNoLeftovers checks that no container, volume or work directory of
// an instance this process started is left. The docker tests in one
// process run one at a time, so any of them still there is a leak.
func assertNoLeftovers(t *testing.T, d *Driver) {
	t.Helper()
	for _, args := range [][]string{
		{"ps", "--all", "--filter", "label=" + InstanceLabel, "--format", `{{.Names}} {{.Label "` + InstanceLabel + `"}}`},
		{"volume", "ls", "--filter", "label=" + InstanceLabel, "--format", `{{.Name}} {{.Label "` + InstanceLabel + `"}}`},
	} {
		out, err := exec.Command("docker", args...).Output()
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			name, id, _ := strings.Cut(line, " ")
			if _, ours := started.Load(id); ours {
				t.Errorf("left behind: %s", name)
			}
		}
	}
	if entries, _ := os.ReadDir(d.workRoot); len(entries) > 0 {
		t.Errorf("work directories left behind: %d", len(entries))
	}
}

func TestHostArgs(t *testing.T) {
	tls := t.TempDir()
	for _, f := range []string{"ca.pem", "cert.pem", "key.pem"} {
		if err := os.WriteFile(filepath.Join(tls, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		host, tls string
		want      string // joined flags, or "" for an error
	}{
		{"", "", "  "},
		{"unix:///run/sandbox.sock", "", " --host unix:///run/sandbox.sock "},
		{"ssh://me@sandbox", "", " --host ssh://me@sandbox "},
		{"tcp://sandbox:2376", tls, " --host tcp://sandbox:2376 --tlsverify --tlscacert " + tls + "/ca.pem --tlscert " + tls + "/cert.pem --tlskey " + tls + "/key.pem "},
		// A daemon on plain TCP is root for anyone who reaches it.
		{"tcp://sandbox:2375", "", ""},
		{"tcp://sandbox:2376", t.TempDir(), ""}, // no certificates
		{"tcp://sandbox:2376", "rel", ""},
		{"", tls, ""},
		{"http://sandbox", "", ""},
		{"sandbox:2376", "", ""},
		{"--tlsverify=false", "", ""},
		{"unix:///a b", "", ""},
	} {
		args, err := hostArgs(c.host, c.tls)
		got := " " + strings.Join(args, " ") + " "
		if c.want == "" {
			if err == nil {
				t.Errorf("hostArgs(%q, %q) = %q, want an error", c.host, c.tls, got)
			}
			continue
		}
		if err != nil || got != c.want {
			t.Errorf("hostArgs(%q, %q) = %q, %v, want %q", c.host, c.tls, got, err, c.want)
		}
	}
}

// A remote daemon does not share this machine's users.
func TestRemoteDefaultUser(t *testing.T) {
	d := &Driver{bin: "docker", runtime: RuntimeRunc, remote: true}
	if got := d.userOr(""); got != DefaultUser {
		t.Errorf("remote default user %q, want %s", got, DefaultUser)
	}
}

// remoteDriver is dockerDriver driving the local daemon as if it were
// remote: through its endpoint, with the work directory in a volume.
func remoteDriver(t *testing.T) (*Driver, isolatetest.Options) {
	t.Helper()
	dockerDriver(t, Config{}) // skips without a daemon
	out, err := exec.Command("docker", "context", "inspect", "--format", "{{.Endpoints.docker.Host}}").Output()
	if err != nil {
		t.Fatalf("docker context inspect: %v", err)
	}
	d, opts := dockerDriver(t, Config{Host: strings.TrimSpace(string(out))})
	if !d.remote {
		t.Fatal("the driver is not remote")
	}
	return d, opts
}

func TestRemoteConformance(t *testing.T) {
	d, opts := remoteDriver(t)
	isolatetest.Run(t, d, opts)
	assertNoLeftovers(t, d)
}

// Files on a remote instance treat links the workload plants as it does
// not own: never read, listed or written through, and files outlive a
// command that timed out.
func TestRemoteFilesIgnorePlantedLinks(t *testing.T) {
	d, opts := remoteDriver(t)
	ctx := context.Background()
	inst, err := d.Start(ctx, isolate.Spec{Image: opts.Image})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inst.Close(ctx) }()
	sh := func(script string, timeout time.Duration) error {
		st, err := inst.Exec(ctx, isolate.Command{Argv: []string{"/bin/sh", "-c", script}, Env: opts.Env, Timeout: timeout}, isolate.Stdio{})
		if err == nil && st.Code != 0 {
			err = fmt.Errorf("exit %d", st.Code)
		}
		return err
	}
	if err := sh("echo secret > /tmp/target && ln -s /etc/hostname leak && ln -s /tmp/target over && mkdir d && echo x > d/f", time.Minute); err != nil {
		t.Fatal(err)
	}
	files := inst.Files()
	if _, err := files.Read(ctx, "leak"); !errors.Is(err, workspace.ErrNotFound) {
		t.Errorf("read through a link: err = %v, want ErrNotFound", err)
	}
	if err := files.Delete(ctx, "leak"); !errors.Is(err, workspace.ErrNotFound) {
		t.Errorf("delete a link: err = %v, want ErrNotFound", err)
	}
	if keys, err := files.List(ctx, ""); err != nil || strings.Join(keys, ",") != "d/f" {
		t.Errorf("list = %v, %v, want only d/f", keys, err)
	}
	if keys, err := files.List(ctx, "d"); err != nil || strings.Join(keys, ",") != "d/f" {
		t.Errorf("list d = %v, %v", keys, err)
	}
	if keys, err := files.List(ctx, "dd"); err != nil || len(keys) != 0 {
		t.Errorf("list dd = %v, %v, want none (a sibling prefix)", keys, err)
	}
	if err := files.Write(ctx, "over", strings.NewReader("mine")); err != nil {
		t.Fatal(err)
	}
	if err := sh(`[ ! -L over ] && [ "$(cat over)" = mine ] && [ "$(cat /tmp/target)" = secret ]`, time.Minute); err != nil {
		t.Errorf("write went through the link: %v", err)
	}
	if _, err := files.Read(ctx, "../etc/passwd"); !errors.Is(err, workspace.ErrInvalidKey) {
		t.Errorf("traversal: err = %v", err)
	}
	if _, err := files.Read(ctx, "missing"); !errors.Is(err, workspace.ErrNotFound) {
		t.Errorf("missing: err = %v", err)
	}
	// A timed-out command restarts the container; the volume stays.
	if err := sh("sleep 30", 300*time.Millisecond); !errors.Is(err, isolate.ErrTimeout) {
		t.Fatalf("err = %v, want ErrTimeout", err)
	}
	rc, err := files.Read(ctx, "over")
	if err != nil {
		t.Fatalf("after a restart: %v", err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != "mine" {
		t.Fatalf("after a restart: %q", got)
	}
	if err := files.Delete(ctx, "over"); err != nil {
		t.Fatal(err)
	}
	if err := inst.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := files.List(ctx, ""); !errors.Is(err, isolate.ErrClosed) {
		t.Errorf("list after close: err = %v, want ErrClosed", err)
	}
	assertNoLeftovers(t, d)
}
