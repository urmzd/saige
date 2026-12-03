// Package docker is an isolate.Driver that runs each instance as Docker
// containers, driven through the docker CLI (no SDK dependency). The
// runtime is runsc (gVisor) unless the program opts into another: gVisor
// puts a user-space kernel between each instance and the host, which is
// the boundary for code you do not trust. runc shares the host kernel and
// isolates only with namespaces, cgroups, seccomp and no capabilities, so
// New accepts it only with Config.InsecureDevelopmentRuntime.
//
// Every container starts with no network (--network none), a read-only
// root filesystem, all capabilities dropped, no-new-privileges, a seccomp
// profile stricter than Docker's default (see deniedSyscalls), a non-root
// user, and CPU, memory (no swap), process and scratch-disk limits. The
// scratch directory /tmp is a size-limited tmpfs. The work directory is a
// host directory bind-mounted at /work, so Files reads and writes it
// directly; the project is bind-mounted read only at /project and the
// person volume read and write at /me.
//
// A spec with Connectors gets a second container that mounts none of the
// workload's directories and shares exactly one with it: a 1 MiB tmpfs
// Docker volume at /run/playscape, for unix sockets. The two containers
// have separate process, network and mount namespaces.
//
// Commands run with docker exec. Their environment variables reach the CLI
// through its own environment (docker exec -e NAME), never on its command
// line, so they do not show in the host's process list.
//
// # Remote daemons
//
// With Config.Host set, the driver drives that daemon instead of the local
// one, for example a sandbox host reached over TLS, so the program does not
// hold a Docker socket on its own machine. A remote daemon does not see this
// machine's files, so the work, project and person directories are Docker
// volumes on the daemon's machine instead of host directories, and Files,
// Project and Me reach them through the workload container: each call is
// one docker exec of a small shell script. Nothing outside the sandbox
// opens the run's files, so a link the workload plants is resolved inside
// it. The project volume is owned by root, which in the container has no
// capabilities: the host writes it as root, and the workload's non-root
// user can only read it. The image needs sh, cat, mkdir, dirname, rm, find
// and chmod (busybox has them all).
//
// Orthogonality boundary: this package owns containers, their volumes and
// one host directory per instance; it knows nothing about pools or runs.
package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/urmzd/saige/sandbox/isolate"
	"github.com/urmzd/saige/sandbox/workspace"
)

// flagWorkdir is the docker flag that sets a command's working directory.
const flagWorkdir = "--workdir"

// Runtimes the driver knows by name. Any other OCI runtime registered with
// the daemon can be named in Config.Runtime too, with
// Config.InsecureDevelopmentRuntime.
const (
	RuntimeRunc   = "runc"
	RuntimeGVisor = "runsc"
)

// sandboxRuntimes are the runtimes that give each container a kernel of its
// own, so New accepts them without InsecureDevelopmentRuntime. A microVM
// runtime joins this set once the conformance suite runs against it in CI.
var sandboxRuntimes = map[string]bool{RuntimeGVisor: true}

// ErrInsecureRuntime is returned by New for a runtime that shares the host
// kernel when Config.InsecureDevelopmentRuntime is not set.
var ErrInsecureRuntime = errors.New("isolate: docker: the runtime shares the host kernel")

// DefaultUser is the user containers run as when the spec names none and
// the host program runs as root. Otherwise the default is the host
// program's own uid and gid, so it can manage the files a run leaves in
// the work directory.
const DefaultUser = "65532:65532"

// Labels the driver sets on every container and volume.
const (
	InstanceLabel    = isolate.LabelPrefix + "instance"
	CompartmentLabel = isolate.LabelPrefix + "compartment"
)

const (
	namePrefix  = "playscape-"
	socketBytes = 1 << 20
	// cleanupTimeout bounds the restart after a timed-out command.
	cleanupTimeout = 30 * time.Second
	// deathGrace is how long the daemon has to report the end of a
	// container whose command the runtime lost (lostCommand): the
	// command's exit reaches the CLI before the container's reaches the
	// daemon.
	deathGrace = 3 * time.Second
	// deathPollFirst is the first wait between two questions to the
	// daemon in deathGrace. Each wait doubles, up to deathPollMax, so a
	// whole grace asks about 10 times.
	deathPollFirst = 50 * time.Millisecond
	deathPollMax   = 500 * time.Millisecond
)

// Config configures a Driver.
type Config struct {
	// Binary is the docker CLI; empty means "docker" on PATH.
	Binary string
	// Runtime is the OCI runtime for every container; empty means
	// RuntimeGVisor, which the daemon must have registered.
	Runtime string
	// InsecureDevelopmentRuntime lets New accept a runtime that shares the
	// host kernel, such as RuntimeRunc. A kernel bug is then a way out of
	// every instance. Set it only where the code that runs is your own:
	// development machines without gVisor, and tests. New warns on Log
	// when it is set.
	InsecureDevelopmentRuntime bool
	// Log receives New's warning about an insecure runtime; nil means
	// os.Stderr.
	Log io.Writer
	// WorkRoot is the host directory instance work directories are
	// created in; empty means the system temporary directory on Linux and
	// a directory in the user's cache on macOS. The Docker
	// daemon must be able to bind-mount it: with Docker Desktop or Colima
	// that means a directory shared with the VM. The driver does not
	// limit how much a run writes there; give WorkRoot a filesystem of
	// its own so a run cannot fill the host's disk.
	WorkRoot string
	// IdleCommand keeps a container running between commands; empty
	// means ["sleep", "infinity"]. The image must have it.
	IdleCommand []string
	// EgressNetwork is the Docker network a compartment whose Spec has a
	// Network.Proxy joins instead of none. It must be created with
	// --internal, so it has no route out, and the egress gate must be
	// reachable on it at the spec's proxy address. Empty refuses every
	// spec with a proxy (ErrUnsupported).
	EgressNetwork string
	// Host is the daemon to drive, passed to the CLI as --host:
	// "tcp://sandbox.internal:2376", "ssh://user@sandbox" or
	// "unix:///path/to/docker.sock". Empty means the CLI's default
	// daemon. A set Host is treated as remote: see Remote daemons in the
	// package doc. WorkRoot is then unused.
	Host string
	// TLSDir holds ca.pem, cert.pem and key.pem. With it the CLI checks
	// the daemon's certificate and presents its own (--tlsverify). A
	// tcp:// Host requires it: a daemon on plain TCP is root on its
	// machine for anyone who can reach the port.
	TLSDir string
}

// Driver starts Docker-backed instances. It is safe for concurrent use.
type Driver struct {
	bin      string
	global   []string        // CLI flags before every subcommand: --host and TLS
	remote   bool            // the daemon does not share this machine's files
	track    func(id string) // tests only: told each instance ID before it is used
	runtime  string
	workRoot string
	idle     []string
	env      []string // the CLI's own environment
	egress   string
}

var _ isolate.Driver = (*Driver)(nil)

var runtimeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// New returns a driver. It finds the CLI but does not contact the daemon.
func New(cfg Config) (*Driver, error) {
	if cfg.Runtime == "" {
		cfg.Runtime = RuntimeGVisor
	}
	if !runtimeName.MatchString(cfg.Runtime) {
		return nil, fmt.Errorf("isolate: docker: runtime %q", cfg.Runtime)
	}
	if !sandboxRuntimes[cfg.Runtime] {
		if !cfg.InsecureDevelopmentRuntime {
			return nil, fmt.Errorf("%w: %q (use %q, or set InsecureDevelopmentRuntime for development)", ErrInsecureRuntime, cfg.Runtime, RuntimeGVisor)
		}
		log := cfg.Log
		if log == nil {
			log = os.Stderr
		}
		fmt.Fprintf(log, "sandbox: isolate/docker: runtime %q shares the host kernel: instances are NOT a boundary for untrusted code (InsecureDevelopmentRuntime is set)\n", cfg.Runtime)
	}
	if cfg.Binary == "" {
		cfg.Binary = "docker"
	}
	bin, err := exec.LookPath(cfg.Binary)
	if err != nil {
		return nil, fmt.Errorf("isolate: docker: %w", err)
	}
	global, err := hostArgs(cfg.Host, cfg.TLSDir)
	if err != nil {
		return nil, err
	}
	remote := cfg.Host != ""
	var root string
	if !remote {
		if cfg.WorkRoot == "" {
			cfg.WorkRoot, err = defaultWorkRoot()
			if err != nil {
				return nil, fmt.Errorf("isolate: docker: work root: %w", err)
			}
		}
		// Docker resolves bind sources on the daemon's side, where the
		// client's relative paths and symlinks may not exist.
		absolute, err := filepath.Abs(cfg.WorkRoot)
		if err != nil {
			return nil, fmt.Errorf("isolate: docker: work root: %w", err)
		}
		if root, err = filepath.EvalSymlinks(absolute); err != nil {
			return nil, fmt.Errorf("isolate: docker: work root: %w", err)
		}
	}
	if len(cfg.IdleCommand) == 0 {
		cfg.IdleCommand = []string{"sleep", "infinity"}
	}
	if cfg.EgressNetwork != "" && !runtimeName.MatchString(cfg.EgressNetwork) {
		return nil, fmt.Errorf("isolate: docker: egress network %q", cfg.EgressNetwork)
	}
	return &Driver{
		bin: bin, global: global, remote: remote, runtime: cfg.Runtime, workRoot: root,
		idle: cfg.IdleCommand, env: cliEnv(remote), egress: cfg.EgressNetwork,
	}, nil
}

func defaultWorkRoot() (string, error) {
	if runtime.GOOS != "darwin" {
		return os.TempDir(), nil
	}
	// A macOS Docker VM generally shares the user's home, whereas the
	// system's temporary directory can live on an unshared volume.
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	root := filepath.Join(cache, "playscape", "sandbox")
	return root, os.MkdirAll(root, 0o700)
}

// hostArgs checks a Config's Host and TLSDir and returns the CLI flags that
// select them.
func hostArgs(host, tlsDir string) ([]string, error) {
	if host == "" {
		if tlsDir != "" {
			return nil, errors.New("isolate: docker: TLSDir without a Host")
		}
		return nil, nil
	}
	scheme, rest, ok := strings.Cut(host, "://")
	if !ok || rest == "" || strings.ContainsAny(host, " \t\n\x00") {
		return nil, fmt.Errorf("isolate: docker: host %q: want tcp://, ssh:// or unix://", host)
	}
	switch scheme {
	case "tcp":
		if tlsDir == "" {
			return nil, fmt.Errorf("isolate: docker: host %q: a tcp:// daemon needs TLSDir", host)
		}
	case "ssh", "unix":
	default:
		return nil, fmt.Errorf("isolate: docker: host %q: want tcp://, ssh:// or unix://", host)
	}
	args := []string{"--host", host}
	if tlsDir == "" {
		return args, nil
	}
	if !filepath.IsAbs(tlsDir) {
		return nil, fmt.Errorf("isolate: docker: TLSDir %q: want an absolute path", tlsDir)
	}
	args = append(args, "--tlsverify")
	for _, f := range []struct{ flag, file string }{{"--tlscacert", "ca.pem"}, {"--tlscert", "cert.pem"}, {"--tlskey", "key.pem"}} {
		p := filepath.Join(tlsDir, f.file)
		if _, err := os.Stat(p); err != nil {
			return nil, fmt.Errorf("isolate: docker: TLSDir: %w", err)
		}
		args = append(args, f.flag, p)
	}
	return args, nil
}

// cliEnv is the environment the docker CLI runs with: the variables it
// reads, and DOCKER_CONFIG pinned so a command's HOME cannot move it. With
// remote set the daemon comes from Config alone, so the variables that
// would pick another one are dropped.
func cliEnv(remote bool) []string {
	var env []string
	hasConfig := false
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		switch {
		case remote && (k == "DOCKER_HOST" || k == "DOCKER_CONTEXT" || k == "DOCKER_TLS_VERIFY" || k == "DOCKER_CERT_PATH"):
			continue
		case strings.HasPrefix(k, "DOCKER_"):
			hasConfig = hasConfig || k == "DOCKER_CONFIG"
		case k == "HOME", k == "PATH", k == "TMPDIR", k == "USER", k == "SSH_AUTH_SOCK", strings.HasPrefix(k, "XDG_"):
		default:
			continue
		}
		env = append(env, kv)
	}
	if home, err := os.UserHomeDir(); err == nil && !hasConfig {
		env = append(env, "DOCKER_CONFIG="+filepath.Join(home, ".docker"))
	}
	return env
}

// Start implements isolate.Driver.
func (d *Driver) Start(ctx context.Context, spec isolate.Spec) (isolate.Instance, error) {
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	var egressID string
	if spec.Network.Proxy != "" || (spec.Connectors != nil && spec.Connectors.Network.Proxy != "") {
		var err error
		egressID, err = d.egressNetworkID(ctx)
		if err != nil {
			return nil, err
		}
	}
	if err := d.checkDaemon(ctx, spec.Connectors != nil); err != nil {
		return nil, err
	}
	if d.remote {
		return d.startRemote(ctx, spec, egressID)
	}
	user := defaultUser(spec.User)
	id := d.newID()
	root := filepath.Join(d.workRoot, namePrefix+id)
	inst := &instance{
		d:        d,
		id:       id,
		workload: namePrefix + id,
		root:     root,
		work:     filepath.Join(root, "work"),
		project:  filepath.Join(root, "project"),
		me:       filepath.Join(root, "me"),
	}
	if err := os.Mkdir(root, 0o700); err != nil {
		return nil, fmt.Errorf("%w: docker: instance directory: %w", isolate.ErrStart, err)
	}
	if err := inst.layout(user); err != nil {
		_ = os.RemoveAll(root)
		return nil, fmt.Errorf("%w: docker: instance directory: %w", isolate.ErrStart, err)
	}
	if err := inst.start(ctx, spec, user, egressID); err != nil {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()
		_ = inst.destroy(cctx)
		return nil, err
	}
	return inst, nil
}

var networkID = regexp.MustCompile(`^[a-f0-9]{64}$`)

// egressNetworkID pins the verified internal network for this start. A
// daemon can remove and recreate a network under the same name.
func (d *Driver) egressNetworkID(ctx context.Context) (string, error) {
	if d.egress == "" {
		return "", fmt.Errorf("%w: docker: egress through a proxy needs Config.EgressNetwork", isolate.ErrUnsupported)
	}
	ctx, cancel := context.WithTimeout(ctx, preflightTimeout)
	defer cancel()
	out, err := d.cli(ctx, nil, "network", "inspect", "--format", "{{if .Internal}}{{.Id}}{{end}}", d.egress)
	if err != nil {
		return "", fmt.Errorf("%w: docker: egress network: %w", isolate.ErrStart, err)
	}
	id := strings.TrimSpace(string(out))
	if !networkID.MatchString(id) {
		return "", fmt.Errorf("%w: docker: egress network %q must be an --internal network", isolate.ErrUnsupported, d.egress)
	}
	return id, nil
}

// network is the --network value for a compartment with n.
func network(n isolate.Network, egressID string) string {
	if n.Proxy != "" {
		return egressID
	}
	return "none"
}

// defaultUser returns user, or the default when it is empty.
func defaultUser(user string) string {
	if user != "" {
		return user
	}
	if uid := os.Getuid(); uid > 0 {
		if gid := os.Getgid(); gid > 0 {
			return strconv.Itoa(uid) + ":" + strconv.Itoa(gid)
		}
		return strconv.Itoa(uid)
	}
	return DefaultUser
}

// container describes one container of an instance, for runArgs.
type container struct {
	name        string
	compartment isolate.Compartment
	image       string
	user        string
	resources   isolate.Resources
	network     string // "none" or the egress network
	workDir     string
	mounts      []string // --mount values
}

// runArgs is the docker run argv (after the binary) for c.
func (d *Driver) runArgs(id string, c container, labels map[string]string) []string {
	r := c.resources.WithDefaults()
	args := []string{
		"run", "--detach", "--init",
		"--name", c.name,
		"--runtime", d.runtime,
		"--network", c.network,
		"--read-only",
		"--cap-drop", "ALL",
		"--security-opt", "no-new-privileges",
		"--security-opt", "seccomp=/dev/stdin", // seccompProfile, on stdin
		"--user", c.user,
		"--pids-limit", strconv.FormatInt(d.hostPIDs(r.PIDs), 10),
		"--memory", strconv.FormatInt(r.MemoryBytes, 10),
		"--memory-swap", strconv.FormatInt(r.MemoryBytes, 10),
		"--cpus", strconv.FormatFloat(float64(r.CPUMillis)/1000, 'f', 3, 64),
		"--tmpfs", "/tmp:rw,nosuid,nodev,mode=1777,size=" + strconv.FormatInt(r.DiskBytes, 10),
		"--log-driver", "none",
		flagWorkdir, c.workDir,
		"--label", InstanceLabel + "=" + id,
		"--label", CompartmentLabel + "=" + c.compartment.String(),
	}
	for _, k := range sortedKeys(labels) {
		args = append(args, "--label", k+"="+labels[k])
	}
	for _, m := range c.mounts {
		args = append(args, "--mount", m)
	}
	args = append(args, "--entrypoint", d.idle[0], c.image)
	return append(args, d.idle[1:]...)
}

// gVisor runs a sandbox's processes as its own tasks, on host threads of
// the sandbox: about 35 when idle and 2 more per task. Docker's PIDs limit
// is the host cgroup's, so under gVisor it bounds those threads, and a
// workload reaching it starves gVisor and ends the instance. The driver
// instead enforces the limit inside the sandbox (guestPIDs) and gives the
// host cgroup room for gVisor's own threads.
//
// The memory limit has no such room: it is the host cgroup's alone, and
// gVisor's own memory counts against it (measured with release 20261012:
// 24 to 42 MiB for an idle instance, up to 69 MiB with 64 processes). A
// workload that reaches it does not see a failed allocation. The host
// kills the whole sandbox, and Exec reports isolate.ErrInstanceDied.
const (
	gvisorThreadsPerTask = 4
	gvisorThreadsBase    = 64
)

// hostPIDs is the --pids-limit for a compartment limited to pids.
func (d *Driver) hostPIDs(pids int64) int64 {
	if d.runtime == RuntimeGVisor {
		return pids*gvisorThreadsPerTask + gvisorThreadsBase
	}
	return pids
}

// guestPIDs sets the PIDs limit inside a gVisor sandbox: its cgroupfs's
// pids.max, which gVisor enforces when a task is created (EAGAIN). It runs
// as root, the owner of the file, with the image's /bin/sh; the workload's
// user cannot change it. Other runtimes need nothing: the host cgroup's
// limit is the processes' own.
func (d *Driver) guestPIDs(ctx context.Context, name string, pids int64) error {
	if d.runtime != RuntimeGVisor {
		return nil
	}
	_, err := d.cli(ctx, nil, "exec", "--user", "0", name, "/bin/sh", "-c",
		`echo "$1" > /sys/fs/cgroup/pids/pids.max && [ "$(cat /sys/fs/cgroup/pids/pids.max)" = "$1" ]`, "sh", strconv.FormatInt(pids, 10))
	if err != nil {
		return fmt.Errorf("setting the PIDs limit in the sandbox: %w", err)
	}
	return nil
}

func sortedKeys(m map[string]string) []string {
	return slices.Sorted(maps.Keys(m))
}

// bind returns a --mount value for a bind mount. Docker's --mount syntax
// is CSV, so a source with a comma or quote is refused rather than escaped.
func bind(src, dst string, readOnly bool) (string, error) {
	if strings.ContainsAny(src, ",\"\r\n") {
		return "", fmt.Errorf("%w: docker: mount source %q contains a comma, quote or line break", isolate.ErrUnsupported, src)
	}
	m := "type=bind,source=" + src + ",target=" + dst
	if readOnly {
		m += ",readonly"
	}
	return m, nil
}

type instance struct {
	d          *Driver
	id         string
	workload   string // container names
	connectors string
	volume     string // socket volume, when there are connectors
	root       string // host instance directory, holding the three below
	work       string // host directories bound at WorkDir, ProjectDir and MeDir
	project    string
	me         string
	remote     bool     // the directories below are volumes, not host directories
	volumes    []string // the work, project and person volumes, when remote
	files      workspace.Workspace
	projectWS  workspace.Workspace
	meWS       workspace.Workspace
	locals     []*workspace.Local // the workspaces above, when local
	pids       map[string]int64   // each container's PIDs limit, by name

	mu      sync.Mutex
	closed  bool
	running sync.WaitGroup
	once    sync.Once
	err     error

	// The restarts of each container that began and that are under way,
	// by name, guarded by mu. A restart ends the container's commands on
	// purpose, so a command it crossed is not asked whether the instance
	// died.
	restarts   map[string]int
	restarting map[string]int
}

// layout makes the instance's work, project and person directories. When
// the container's user does not own them, the work and person directories
// are opened to every user; the project directory is only ever read inside.
func (i *instance) layout(user string) error {
	shared := false
	if uid, _, _ := isolate.ParseUser(user); uid != os.Getuid() {
		shared = true
	}
	for _, dir := range []struct {
		path     string
		writable bool
	}{{i.work, true}, {i.project, false}, {i.me, true}} {
		if err := os.Mkdir(dir.path, 0o755); err != nil { //nolint:gosec // read inside the instance
			return err
		}
		if shared && dir.writable {
			if err := os.Chmod(dir.path, 0o777); err != nil { //nolint:gosec // the run's own directory
				return err
			}
		}
	}
	return nil
}

func (i *instance) start(ctx context.Context, spec isolate.Spec, user, egressID string) error {
	mounts := make([]string, 0, 4)
	if i.remote {
		m, err := i.createVolumes(ctx)
		if err != nil {
			return err
		}
		mounts = append(mounts, m...)
	} else {
		for _, b := range []struct {
			src, dst string
			readOnly bool
		}{{i.work, isolate.WorkDir, false}, {i.project, isolate.ProjectDir, true}, {i.me, isolate.MeDir, false}} {
			m, err := bind(b.src, b.dst, b.readOnly)
			if err != nil {
				return err
			}
			mounts = append(mounts, m)
		}
	}
	var connector container
	if c := spec.Connectors; c != nil {
		i.volume = namePrefix + i.id + "-sockets"
		_, err := i.d.cli(ctx, nil, "volume", "create", "--driver", "local",
			"--opt", "type=tmpfs", "--opt", "device=tmpfs",
			"--opt", "o=size="+strconv.Itoa(socketBytes)+",mode=1777",
			"--label", InstanceLabel+"="+i.id, i.volume)
		if err != nil {
			return fmt.Errorf("%w: docker: socket volume: %w", isolate.ErrStart, err)
		}
		sock := "type=volume,source=" + i.volume + ",target=" + isolate.SocketDir
		mounts = append(mounts, sock)
		image := c.Image
		if image == "" {
			image = spec.Image
		}
		i.connectors = namePrefix + i.id + "-connectors"
		connector = container{
			name: i.connectors, compartment: isolate.Connectors, image: image,
			user: i.d.userOr(c.User), resources: c.Resources, network: network(c.Network, egressID), workDir: "/tmp",
			mounts: []string{sock},
		}
	}
	workload := container{
		name: i.workload, compartment: isolate.Workload, image: spec.Image,
		user: user, resources: spec.Resources, network: network(spec.Network, egressID), workDir: isolate.WorkDir, mounts: mounts,
	}
	i.pids = map[string]int64{workload.name: workload.resources.WithDefaults().PIDs}
	if _, err := i.d.run(ctx, i.d.runArgs(i.id, workload, spec.Labels)); err != nil {
		return fmt.Errorf("%w: docker: %w", isolate.ErrStart, err)
	}
	if err := i.d.guestPIDs(ctx, workload.name, i.pids[workload.name]); err != nil {
		return fmt.Errorf("%w: docker: %w", isolate.ErrStart, err)
	}
	if !i.remote {
		if err := i.checkWorkMounts(ctx); err != nil {
			return fmt.Errorf("%w: docker: work root %q must be shared and writable in the Docker host: %w", isolate.ErrStart, i.d.workRoot, err)
		}
	}
	if i.remote {
		// New volumes are owned by root. Root in the container has no
		// capabilities, but as the owner it may still open the work and
		// person volumes to the workload. The project volume stays root's.
		if _, err := i.d.cli(ctx, nil, "exec", "--user", "0", workload.name, "chmod", "0777", isolate.WorkDir, isolate.MeDir); err != nil {
			return fmt.Errorf("%w: docker: volumes: %w", isolate.ErrStart, err)
		}
	}
	if i.connectors != "" {
		i.pids[connector.name] = connector.resources.WithDefaults().PIDs
		if _, err := i.d.run(ctx, i.d.runArgs(i.id, connector, spec.Labels)); err != nil {
			return fmt.Errorf("%w: docker: connectors: %w", isolate.ErrStart, err)
		}
		if err := i.d.guestPIDs(ctx, connector.name, i.pids[connector.name]); err != nil {
			return fmt.Errorf("%w: docker: connectors: %w", isolate.ErrStart, err)
		}
	}
	if i.remote {
		i.files = execFiles{i: i, dir: isolate.WorkDir}
		i.projectWS = execFiles{i: i, dir: isolate.ProjectDir, root: true}
		i.meWS = execFiles{i: i, dir: isolate.MeDir}
		return nil
	}
	for dir, ws := range map[string]*workspace.Workspace{i.work: &i.files, i.project: &i.projectWS, i.me: &i.meWS} {
		l, err := workspace.NewLocal(dir)
		if err != nil {
			return fmt.Errorf("%w: docker: %w", isolate.ErrStart, err)
		}
		*ws = l
		i.locals = append(i.locals, l)
	}
	return nil
}

// run runs docker run with args from runArgs, which read the seccomp
// profile from standard input.
func (d *Driver) run(ctx context.Context, args []string) ([]byte, error) {
	return d.cliIn(ctx, bytes.NewReader(seccompProfile), nil, args...)
}

// cli runs the docker CLI with args and returns its stdout. extraEnv is
// added to the CLI's environment. A failure carries the CLI's stderr.
func (d *Driver) cli(ctx context.Context, extraEnv []string, args ...string) ([]byte, error) {
	return d.cliIn(ctx, nil, extraEnv, args...)
}

// cliIn is cli with stdin as the CLI's standard input.
func (d *Driver) cliIn(ctx context.Context, stdin io.Reader, extraEnv []string, args ...string) ([]byte, error) {
	cmd := d.command(ctx, args...)
	cmd.Env = append(append([]string{}, d.env...), extraEnv...)
	cmd.Stdin = stdin
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("docker %s: %w: %s", args[0], err, msg)
		}
		return nil, fmt.Errorf("docker %s: %w", args[0], err)
	}
	return stdout.Bytes(), nil
}

// newID returns a new instance ID and tells the test hook about it.
func (d *Driver) newID() string {
	id := isolate.NewID()
	if d.track != nil {
		d.track(id)
	}
	return id
}

// command is the docker CLI with the daemon flags and then args.
func (d *Driver) command(ctx context.Context, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, d.bin, append(slices.Clip(d.global), args...)...) //nolint:gosec // running the docker CLI is this driver's job
}

func (i *instance) ID() string                 { return i.id }
func (i *instance) Files() workspace.Workspace { return i.files }

// Project implements isolate.Instance: the host directory bound read only
// at ProjectDir.
func (i *instance) Project() workspace.Workspace { return i.projectWS }

// Me implements isolate.Instance: the host directory bound at MeDir.
func (i *instance) Me() workspace.Workspace { return i.meWS }

// Exec implements isolate.Instance. A command that times out or whose ctx
// ends restarts its compartment: docker exec cannot end the processes it
// started any other way. The restart ends every process in that
// compartment, other running commands included, and clears its /tmp; the
// work directory and the mounts are kept.
//
// When the compartment itself has ended (the host killed the sandbox at
// its memory limit, the runtime crashed, or the workload ended the
// compartment's first process), Exec fails with isolate.ErrInstanceDied
// and the daemon's account of the end, not with the exit code the CLI
// reports for a command it lost.
func (i *instance) Exec(ctx context.Context, c isolate.Command, stdio isolate.Stdio) (isolate.ExitStatus, error) {
	if err := c.Validate(); err != nil {
		return isolate.ExitStatus{}, err
	}
	for k := range c.Env {
		if strings.HasPrefix(k, "DOCKER_") {
			return isolate.ExitStatus{}, fmt.Errorf("%w: docker: env %q: DOCKER_ variables are the CLI's own", isolate.ErrInvalidCommand, k)
		}
	}
	name := i.workload
	dir := path.Join(isolate.WorkDir, c.Dir)
	if c.In == isolate.Connectors {
		if i.connectors == "" {
			return isolate.ExitStatus{}, fmt.Errorf("%w: the instance has no connectors compartment", isolate.ErrInvalidCommand)
		}
		name, dir = i.connectors, "/tmp"
	}
	i.mu.Lock()
	if i.closed {
		i.mu.Unlock()
		return isolate.ExitStatus{}, isolate.ErrClosed
	}
	i.running.Add(1)
	restarts := i.restarts[name]
	i.mu.Unlock()
	defer i.running.Done()

	args := []string{"exec", flagWorkdir, dir}
	if stdio.Stdin != nil {
		args = append(args, "--interactive")
	}
	env := make([]string, 0, len(c.Env))
	for _, k := range sortedKeys(c.Env) {
		args = append(args, "--env", k)
		env = append(env, k+"="+c.Env[k])
	}
	args = append(append(args, name), c.Argv...)

	timeout := c.TimeoutOrDefault()
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := i.d.command(runCtx, args...)
	cmd.Env = append(append([]string{}, i.d.env...), env...)
	cmd.Stdin = stdio.Stdin
	var mu sync.Mutex
	// The CLI reports a failed exec on stdout or stderr, depending on
	// the failure, so the end of both is kept to recognize it.
	outTail, errTail := &tailBuffer{max: 4096}, &tailBuffer{max: 4096}
	cmd.Stdout = &lockedWriter{mu: &mu, w: io.MultiWriter(orDiscard(stdio.Stdout), outTail)}
	cmd.Stderr = &lockedWriter{mu: &mu, w: io.MultiWriter(orDiscard(stdio.Stderr), errTail)}
	cmd.WaitDelay = 2 * time.Second

	runErr := cmd.Run()
	if i.isClosed() {
		return isolate.ExitStatus{}, isolate.ErrClosed
	}
	if runCtx.Err() != nil {
		rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer rcancel()
		defer i.restart(name)()
		if _, err := i.d.cli(rctx, nil, "restart", "--time", "0", name); err != nil && !i.isClosed() {
			return isolate.ExitStatus{}, fmt.Errorf("isolate: docker: ending a stopped command: %w", err)
		}
		// A restarted gVisor sandbox is a new kernel, without the limit.
		if err := i.d.guestPIDs(rctx, name, i.pids[name]); err != nil && !i.isClosed() {
			return isolate.ExitStatus{}, fmt.Errorf("isolate: docker: after ending a stopped command: %w", err)
		}
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
			return isolate.ExitStatus{}, fmt.Errorf("%w: after %s", isolate.ErrTimeout, timeout)
		}
		return isolate.ExitStatus{}, fmt.Errorf("isolate: docker: %w", ctx.Err())
	}
	var exitErr *exec.ExitError
	if runErr != nil && !errors.As(runErr, &exitErr) {
		return isolate.ExitStatus{}, fmt.Errorf("%w: docker exec: %w", isolate.ErrStart, runErr)
	}
	return i.outcome(ctx, name, restarts, cmd.ProcessState.ExitCode(), errTail.String(), outTail.String())
}

// outcome is Exec's result for a docker exec that ended with code, given
// the ends of what the CLI wrote and the restarts of the container name
// when the command began.
func (i *instance) outcome(ctx context.Context, name string, restarts, code int, stderr, stdout string) (isolate.ExitStatus, error) {
	failed := ""
	for _, msg := range []string{stderr, stdout} {
		if failed == "" && code != 0 && cliFailed(code, msg) {
			failed = lastLine(msg)
		}
	}
	// An exit the command may not have chosen: the CLI's own failure, or a
	// code a shell keeps for a command that could not run or was killed.
	// Ask whether the compartment is still there before calling it the
	// command's result.
	// The asking is on the caller's time: a caller that ended gets its own
	// error at once, not the wait.
	if (failed != "" || code < 0 || code >= 125) && !i.restarted(name, restarts) {
		if err := ctx.Err(); err != nil {
			return isolate.ExitStatus{}, fmt.Errorf("isolate: docker: %w", err)
		}
		sctx, cancel := context.WithTimeout(ctx, cleanupTimeout)
		defer cancel()
		var grace time.Duration
		if lostCommand(code, stderr) {
			grace = deathGrace
		}
		state, dead := i.d.died(sctx, name, grace)
		if err := ctx.Err(); err != nil {
			return isolate.ExitStatus{}, fmt.Errorf("isolate: docker: %w", err)
		}
		if dead {
			if i.isClosed() {
				return isolate.ExitStatus{}, isolate.ErrClosed
			}
			return isolate.ExitStatus{}, fmt.Errorf("%w: docker: %s", isolate.ErrInstanceDied, state)
		}
	}
	if failed != "" {
		return isolate.ExitStatus{}, fmt.Errorf("%w: docker exec: %s", isolate.ErrStart, failed)
	}
	return isolate.ExitStatus{Code: code}, nil
}

// restart records that a restart of the container name begins, and returns
// the function that records its end.
func (i *instance) restart(name string) func() {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.restarts == nil {
		i.restarts, i.restarting = map[string]int{}, map[string]int{}
	}
	i.restarts[name]++
	i.restarting[name]++
	return func() {
		i.mu.Lock()
		defer i.mu.Unlock()
		i.restarting[name]--
	}
}

// restarted reports whether a restart of the container name began after a
// command read since from restarts, or is under way.
func (i *instance) restarted(name string, since int) bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.restarts[name] != since || i.restarting[name] > 0
}

// lostCommand reports whether a docker exec exit is the one a runtime gives
// a command it lost with its sandbox, not one the command chose: SIGKILL,
// which ends every process of a container whose first process ended, or
// runsc failing to reach its sandbox.
func lostCommand(code int, stderr string) bool {
	switch code {
	case 137:
		return true
	case 128:
		return strings.Contains(stderr, "urpc method")
	}
	return false
}

// died asks the daemon whether the container name has ended, and returns
// what the daemon knows about why. It asks again for up to grace while the
// daemon says the container runs. Only the daemon's word makes an instance
// dead: a daemon that does not answer, or says the container runs, leaves
// the command's own result standing.
func (d *Driver) died(ctx context.Context, name string, grace time.Duration) (string, bool) {
	deadline := time.Now().Add(grace)
	wait := deathPollFirst
	for {
		out, err := d.cli(ctx, nil, "inspect", "--type", "container", "--format", "{{json .State}}", name)
		if err != nil {
			if strings.Contains(err.Error(), "No such container") {
				return "the container is gone", true
			}
			return "", false
		}
		if state, dead := deadState(out); dead {
			return state, true
		}
		left := time.Until(deadline)
		if left <= 0 {
			return "", false
		}
		t := time.NewTimer(min(wait, left))
		select {
		case <-ctx.Done():
			t.Stop()
			return "", false
		case <-t.C:
		}
		wait = min(2*wait, deathPollMax)
	}
}

// deadState reads docker inspect's State and reports whether the container
// has ended, with a description of how.
func deadState(state []byte) (string, bool) {
	var st struct {
		Status    string
		Running   bool
		OOMKilled bool
		ExitCode  int
		Error     string
	}
	if err := json.Unmarshal(state, &st); err != nil || st.Running || (st.Status != "exited" && st.Status != "dead") {
		return "", false
	}
	msg := fmt.Sprintf("the container is %s with exit code %d", st.Status, st.ExitCode)
	if st.OOMKilled {
		msg += ", killed at its memory limit"
	}
	if st.Error != "" {
		msg += ": " + st.Error
	}
	return msg, true
}

// cliFailed reports whether a docker exec exit came from the CLI or the
// runtime rather than the command: the command could not be started, or
// the daemon refused the exec.
func cliFailed(code int, stderr string) bool {
	switch code {
	case 126, 127:
		return strings.Contains(stderr, "OCI runtime exec failed")
	case 1:
		return strings.Contains(stderr, "Error response from daemon:")
	}
	return false
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return s[i+1:]
	}
	return s
}

func (i *instance) isClosed() bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.closed
}

// Close implements isolate.Instance: it removes the containers and the
// socket volume, then the instance's directories.
func (i *instance) Close(ctx context.Context) error {
	i.once.Do(func() {
		i.mu.Lock()
		i.closed = true
		i.mu.Unlock()
		i.err = i.destroy(ctx)
		i.running.Wait()
		if i.err != nil {
			i.err = fmt.Errorf("isolate: docker: close %s: %w", i.id, i.err)
		}
	})
	return i.err
}

// destroy removes whatever start created. Parts that were never created
// are skipped.
func (i *instance) destroy(ctx context.Context) error {
	var errs []error
	names := []string{i.workload}
	if i.connectors != "" {
		names = append(names, i.connectors)
	}
	if _, err := i.d.cli(ctx, nil, append([]string{"rm", "--force", "--volumes"}, names...)...); err != nil && !strings.Contains(err.Error(), "No such container") {
		errs = append(errs, err)
	}
	for _, v := range append([]string{i.volume}, i.volumes...) {
		if v == "" {
			continue
		}
		if _, err := i.d.cli(ctx, nil, "volume", "rm", "--force", v); err != nil {
			errs = append(errs, err)
		}
	}
	for _, l := range i.locals {
		errs = append(errs, l.Close())
	}
	if i.root != "" {
		errs = append(errs, os.RemoveAll(i.root))
	}
	return errors.Join(errs...)
}

func orDiscard(w io.Writer) io.Writer {
	if w == nil {
		return io.Discard
	}
	return w
}

// lockedWriter serializes writes through a mutex shared by a command's
// stdout and stderr, which may be the same writer.
type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	max int
	buf []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - t.max; over > 0 {
		t.buf = t.buf[over:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string { return string(t.buf) }
