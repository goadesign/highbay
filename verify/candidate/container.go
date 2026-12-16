package candidate

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

type (
	// ContainerRunner runs checks and scenario dependencies in Linux containers
	// on the local Docker engine, using the docker command-line tool with direct
	// argument tokens. A ContainerRunner holds no engine state: each operation
	// calls Open, so a docker installed or started after the server started
	// works without a restart.
	ContainerRunner struct {
		// lookPath finds the docker executable; tests replace it.
		lookPath func(string) (string, error)
		// command runs one docker invocation; tests replace it with a
		// scripted runner.
		command commandFunc
	}

	// Engine is one operation's resolved Docker engine: the docker executable,
	// the local endpoint every command of the operation targets with --host,
	// and the operation's private, empty Docker configuration directory. The
	// empty configuration keeps the CLI from injecting the operator's proxy
	// variables or registry credentials into containers.
	Engine struct {
		// runner is the ContainerRunner that resolved this engine.
		runner *ContainerRunner
		// dockerPath is the absolute path of the docker executable.
		dockerPath string
		// host is the resolved local endpoint, such as unix:///var/run/docker.sock.
		host string
		// configDir is the operation-owned empty DOCKER_CONFIG directory.
		configDir string
	}

	// Mount is one bind mount of a host directory into a container.
	Mount struct {
		// Source is the absolute host directory.
		Source string
		// Target is the absolute path inside the container.
		Target string
		// ReadOnly mounts the directory read-only.
		ReadOnly bool
		// NonRecursive excludes other filesystems mounted below Source.
		// A file proxy grants only its own directory tree to the container.
		NonRecursive bool
	}

	// ContainerSpec describes one container that runs the Go command.
	ContainerSpec struct {
		// Name is the operation-owned container name, chosen before create so
		// a lost create reply can still be removed by name.
		Name string
		// Operation is the owning operation ID, recorded as the
		// highbay.check label.
		Operation string
		// Network is "none" for running candidate tests, or "bridge" for
		// module downloads.
		Network string
		// User is the "uid:gid" the container runs as.
		User string
		// WorkDir is the working directory inside the container.
		WorkDir string
		// Mounts are the bind mounts.
		Mounts []Mount
		// Env is the complete container environment; nothing else is passed.
		Env []string
		// Args are the arguments to the go command, such as ["test", "./..."].
		Args []string
		// ToolsImage is the immutable image prepared for this check. Only
		// offline Go tests can consume it. An empty value uses CheckImage.
		ToolsImage string
	}

	// DependencySpec supplies the approved image and private storage for one
	// dependency container. The engine allocates its published loopback port.
	DependencySpec struct {
		// Name is chosen by the scenario before sending the create request.
		Name string
		// RunID identifies the verification that owns this container.
		RunID string
		// Image is the approved digest-pinned image reference.
		Image string
		// Port is the container TCP port to publish.
		Port uint16
		// State mounts only the scenario's own writable data directory.
		State Mount
		// Env gives the image its selected development environment.
		Env []string
		// Args are tokens for the image's entrypoint.
		Args []string
	}

	// CleanupError reports a container whose removal could not be confirmed.
	// The caller must keep every directory a started container may mount
	// until a later removal is confirmed.
	CleanupError struct {
		// Name is the container name to remove with docker rm -f.
		Name string
		// Err is the removal failure.
		Err error
	}

	// commandFunc runs docker with explicit input, arguments and environment.
	commandFunc func(context.Context, string, []string, []string, io.Reader, io.Writer, io.Writer) error
)

const (
	// CheckImage is the official Go image every check container runs, pinned
	// by its multi-arch index digest. Containers run with GOTOOLCHAIN=auto, so
	// Go itself selects and installs any newer toolchain a module requires.
	CheckImage = "golang:1.27.3@sha256:e519d3b0a5b285e5aa53ab9eef02bc6bbb9cb04608389b743a136a9ce75f0d1e"
	// checkLabel labels every check container with its operation ID.
	checkLabel = "highbay.check"
	// dependencyLabel labels scenario dependencies with their owning verification run.
	dependencyLabel = "highbay.verification"
	// removeTimeout bounds the cleanup work a cancellation may still do: one
	// docker rm -f, run with a fresh context so it survives the cancellation
	// that triggered it, and the wait for the answer to a create already sent
	// when the cancellation came.
	removeTimeout = 30 * time.Second
	// pidsLimit bounds the processes one check container may start.
	pidsLimit = "4096"
	// goEntrypoint is the Go command inside CheckImage.
	goEntrypoint = "/usr/local/go/bin/go"
)

// ErrEngineUnavailable reports that no usable local Docker engine was
// reached: docker is not installed, the engine does not answer, the
// endpoint is not local, or the check image cannot be pulled.
var ErrEngineUnavailable = errors.New("local Docker engine unavailable")

// NewContainerRunner returns a runner that uses the docker executable found
// on PATH at each Open.
func NewContainerRunner() *ContainerRunner {
	return &ContainerRunner{lookPath: exec.LookPath, command: runDocker}
}

// Open resolves the docker executable and the local engine endpoint for one
// operation, using the operator's Docker configuration only for this
// resolution. Every later command uses configDir, which the caller creates
// empty and owns. It fails with ErrEngineUnavailable when docker is missing,
// the endpoint is not a local unix socket (a remote engine resolves bind
// mounts on its own machine), or the engine does not answer.
func (r *ContainerRunner) Open(ctx context.Context, configDir string) (*Engine, error) {
	docker, err := r.lookPath("docker")
	if err != nil {
		return nil, fmt.Errorf("%w: docker is not installed or not on PATH for the project server: %v", ErrEngineUnavailable, err)
	}
	host := os.Getenv("DOCKER_HOST")
	if host == "" {
		var out bytes.Buffer
		args := []string{"context", "inspect", "--format", "{{.Endpoints.docker.Host}}"}
		if err := r.command(ctx, docker, args, operatorEnv(), nil, &out, io.Discard); err != nil {
			return nil, fmt.Errorf("%w: resolve the active Docker context: %v", ErrEngineUnavailable, err)
		}
		host = strings.TrimSpace(out.String())
	}
	if !strings.HasPrefix(host, "unix://") {
		return nil, fmt.Errorf("%w: Highbay needs a local Docker engine, but the endpoint is %q", ErrEngineUnavailable, host)
	}
	e := r.Reopen(docker, host, configDir)
	var out bytes.Buffer
	if err := e.docker(ctx, &out, io.Discard, "version", "--format", "{{.Server.Os}}"); err != nil {
		return nil, fmt.Errorf("%w: the Docker engine at %s does not answer; start Docker: %v", ErrEngineUnavailable, host, err)
	}
	if engineOS := strings.TrimSpace(out.String()); engineOS != "linux" {
		return nil, fmt.Errorf("%w: the Docker engine at %s runs %q containers, not linux", ErrEngineUnavailable, host, engineOS)
	}
	return e, nil
}

// Reopen returns the engine for a recorded docker path and endpoint, such as
// the ones an earlier operation saved for retrying a container removal.
func (r *ContainerRunner) Reopen(docker, host, configDir string) *Engine {
	return &Engine{runner: r, dockerPath: docker, host: host, configDir: configDir}
}

// Docker returns the docker executable path this engine uses.
func (e *Engine) Docker() string {
	return e.dockerPath
}

// Host returns the resolved endpoint every command of the operation targets.
func (e *Engine) Host() string {
	return e.host
}

// EnsureImage makes CheckImage available on the engine, pulling it by digest
// only when it is missing. A failed pull is ErrEngineUnavailable.
func (e *Engine) EnsureImage(ctx context.Context) error {
	return e.ensureImage(ctx, CheckImage)
}

// ensureImage loads the exact image the operation is allowed to start.
func (e *Engine) ensureImage(ctx context.Context, image string) error {
	if err := e.docker(ctx, io.Discard, io.Discard, "image", "inspect", image); err == nil {
		return nil
	}
	var stderr bytes.Buffer
	if err := e.docker(ctx, io.Discard, &stderr, "pull", image); err != nil {
		return fmt.Errorf("%w: pull %s: %v: %s", ErrEngineUnavailable, image, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// Create creates the container spec describes without starting it. It
// returns nil only when docker create exited 0, which means the engine
// answered that the container exists. A caller records spec.Name before
// calling Create and may start the container only after a nil return.
//
// Once sent, the request is not abandoned when ctx ends: it gets
// removeTimeout more to be answered, so a cancellation does not turn a
// create the engine is completing into one whose outcome nobody observed.
// Any error, including a create stopped at that bound, means the caller
// cannot know whether the container exists or will still appear, and must
// keep its name recorded.
func (e *Engine) Create(ctx context.Context, spec ContainerSpec) error {
	create, err := e.createArgs(spec)
	if err != nil {
		return err
	}
	return e.create(ctx, spec.Name, create, nil)
}

// CreateDependency creates one dependency with an allocated IPv4 loopback
// port. It passes environment values through Docker's stdin, so command
// arguments contain the names of neither development values nor their contents.
// The caller records spec.Name before creating and owns its removal.
func (e *Engine) CreateDependency(ctx context.Context, spec DependencySpec) error {
	if err := e.ensureImage(ctx, spec.Image); err != nil {
		return err
	}
	mount, err := mountOption(spec.State)
	if err != nil {
		return err
	}
	var input strings.Builder
	for _, kv := range spec.Env {
		if strings.ContainsAny(kv, "\x00\r\n") {
			name, _, _ := strings.Cut(kv, "=")
			return fmt.Errorf("container environment variable %q must fit on one line", name)
		}
		input.WriteString(kv)
		input.WriteByte('\n')
	}
	args := []string{
		"create", "--name", spec.Name, "--label", dependencyLabel + "=" + spec.RunID,
		"--security-opt", "no-new-privileges", "--pids-limit", pidsLimit,
		"--log-driver", "none", "--publish", fmt.Sprintf("127.0.0.1::%d/tcp", spec.Port),
		"--mount", mount, "--env-file", "/dev/stdin", spec.Image,
	}
	return e.create(ctx, spec.Name, append(args, spec.Args...), strings.NewReader(input.String()))
}

// PublishedAddress reads the IPv4 loopback address the engine bound for the
// running container's selected TCP port.
func (e *Engine) PublishedAddress(ctx context.Context, name string, port uint16) (string, error) {
	var out, stderr bytes.Buffer
	if err := e.docker(ctx, &out, &stderr, "port", name, fmt.Sprintf("%d/tcp", port)); err != nil {
		return "", fmt.Errorf("read port for dependency %s: %w: %s", name, err, strings.TrimSpace(stderr.String()))
	}
	address := strings.TrimSpace(out.String())
	host, assignedPort, err := net.SplitHostPort(address)
	portNumber, portErr := strconv.ParseUint(assignedPort, 10, 16)
	if err != nil || host != "127.0.0.1" || portErr != nil || portNumber == 0 {
		return "", fmt.Errorf("dependency %s has no IPv4 loopback address for port %d", name, port)
	}
	return address, nil
}

// create preserves the engine's answer to an outstanding create request.
func (e *Engine) create(ctx context.Context, name string, args []string, stdin io.Reader) error {
	answer, stop := answerContext(ctx, removeTimeout)
	defer stop()
	var stderr bytes.Buffer
	if err := e.dockerInput(answer, stdin, io.Discard, &stderr, args...); err != nil {
		return fmt.Errorf("create container %s: %w: %s", name, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// Start starts the container name that Create created, streams its
// combined output to out from the first byte, waits for it to exit, and
// returns its exit code from docker wait. A non-zero exit code is an
// outcome, not an error. When ctx ends, the docker commands stop and Start
// returns an error wrapping ctx's error; the container keeps whatever state
// it reached, and the caller removes it with Remove.
func (e *Engine) Start(ctx context.Context, name string, out io.Writer) (int, error) {
	// docker start --attach streams the output. When the container exits
	// non-zero, start exits with the same status; any other start failure
	// means the stream, and so the captured evidence, is incomplete.
	startErr := e.docker(ctx, out, out, "start", "--attach", name)
	if startErr != nil && ctx.Err() != nil {
		return -1, fmt.Errorf("run container %s: %w", name, ctx.Err())
	}
	var waitOut, stderr bytes.Buffer
	if err := e.docker(ctx, &waitOut, &stderr, "wait", name); err != nil {
		return -1, fmt.Errorf("wait for container %s: %w: %s", name, err, strings.TrimSpace(stderr.String()))
	}
	code, err := strconv.Atoi(strings.TrimSpace(waitOut.String()))
	if err != nil {
		return -1, fmt.Errorf("container %s exit status %q: %w", name, waitOut.String(), err)
	}
	if startErr != nil && !mirrorsExit(startErr, code) {
		return -1, fmt.Errorf("stream the output of container %s, which exited %d: %w", name, code, startErr)
	}
	return code, nil
}

// Remove force-removes the named container with a fresh context bounded by
// removeTimeout, so it runs after the cancellation that triggered it. It
// returns nil when docker rm --force exited 0, which says only that the
// command ran: rm --force can exit 0 for a container that does not exist. A
// nil result therefore never proves the container is gone; callers confirm
// absence with List. Any other exit is a *CleanupError.
func (e *Engine) Remove(name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), removeTimeout)
	defer cancel()
	var stderr bytes.Buffer
	if err := e.docker(ctx, io.Discard, &stderr, "rm", "--force", name); err != nil {
		return &CleanupError{Name: name, Err: fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))}
	}
	return nil
}

// List returns the names of the containers, in every state, that carry the
// highbay.check label of operation op, from docker container ls --all filtered
// by that label. Like Remove it uses a fresh context bounded by
// removeTimeout. A nil error means the listing completed; callers compare
// the names exactly, and a name missing from them is a container the engine
// did not list at that moment. A container whose create was never answered
// may still appear later, so its absence proves nothing about it. Any
// failure returns an error and proves nothing about which containers exist.
func (e *Engine) List(op string) ([]string, error) {
	return e.list(checkLabel, op)
}

// ListDependencies returns the dependency containers owned by a verification run.
func (e *Engine) ListDependencies(runID string) ([]string, error) {
	return e.list(dependencyLabel, runID)
}

// list reads the containers with an exact operation label, including stopped ones.
func (e *Engine) list(label, op string) ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), removeTimeout)
	defer cancel()
	var out, stderr bytes.Buffer
	if err := e.docker(ctx, &out, &stderr, "container", "ls", "--all", "--filter", "label="+label+"="+op, "--format", "{{.Names}}"); err != nil {
		return nil, fmt.Errorf("list the containers of operation %s: %w: %s", op, err, strings.TrimSpace(stderr.String()))
	}
	names := []string{}
	for _, line := range strings.Split(out.String(), "\n") {
		// A container with several names lists them comma-separated.
		for _, name := range strings.Split(strings.TrimSpace(line), ",") {
			if name != "" {
				names = append(names, name)
			}
		}
	}
	return names, nil
}

// Error implements error.
func (e *CleanupError) Error() string {
	return fmt.Sprintf("container %s may still exist; remove it with docker rm -f %s: %v", e.Name, e.Name, e.Err)
}

// Unwrap returns the removal failure.
func (e *CleanupError) Unwrap() error {
	return e.Err
}

// operatorEnv is the environment for resolving the operator's Docker
// context: the server's own environment, which holds DOCKER_CONFIG and
// DOCKER_CONTEXT when the operator set them.
func operatorEnv() []string {
	return os.Environ()
}

// answerContext returns a context for a request that must not be abandoned
// the moment ctx ends: it ends grace after ctx does, or when stop is called.
// Create uses it so a create already sent can still be answered.
func answerContext(ctx context.Context, grace time.Duration) (context.Context, context.CancelFunc) {
	answer, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stopAfter := context.AfterFunc(ctx, func() {
		timer := time.AfterFunc(grace, cancel)
		context.AfterFunc(answer, func() { timer.Stop() })
	})
	return answer, func() {
		stopAfter()
		cancel()
	}
}

// runDocker is the production commandFunc.
func runDocker(ctx context.Context, docker string, args, env []string, stdin io.Reader, stdout, stderr io.Writer) error {
	cmd := exec.CommandContext(ctx, docker, args...)
	cmd.Env = env
	cmd.Stdin = stdin
	cmd.Stdout, cmd.Stderr = stdout, stderr
	return cmd.Run()
}

// createArgs builds the docker create arguments for spec. Every container
// is read-only with no capabilities, no privilege escalation, a process
// limit, no Docker-kept logs, and only spec's environment and mounts.
func (e *Engine) createArgs(spec ContainerSpec) ([]string, error) {
	image := CheckImage
	if spec.ToolsImage != "" {
		if spec.Network != "none" || !validImageID(spec.ToolsImage) {
			return nil, errors.New("prepared check tools require an immutable image and an offline test")
		}
		image = spec.ToolsImage
	}
	args := []string{
		"create",
		"--name", spec.Name,
		"--label", checkLabel + "=" + spec.Operation,
		"--read-only",
		"--cap-drop", "ALL",
		"--security-opt", "no-new-privileges",
		"--pids-limit", pidsLimit,
		"--log-driver", "none",
		"--network", spec.Network,
		"--user", spec.User,
		"--entrypoint", goEntrypoint,
		"--workdir", spec.WorkDir,
	}
	for _, m := range spec.Mounts {
		opt, err := mountOption(m)
		if err != nil {
			return nil, err
		}
		args = append(args, "--mount", opt)
	}
	for _, kv := range spec.Env {
		args = append(args, "--env", kv)
	}
	args = append(args, image)
	return append(args, spec.Args...), nil
}

// mirrorsExit reports whether err is a docker start --attach exit that only
// repeats the container's non-zero exit code.
func mirrorsExit(err error, code int) bool {
	var exitErr *exec.ExitError
	return code != 0 && errors.As(err, &exitErr) && exitErr.ExitCode() == code
}

// mountOption encodes m as a docker --mount value. Docker splits the value
// as one CSV record, so each field is CSV-encoded and a path containing a
// comma or quote stays one field.
func mountOption(m Mount) (string, error) {
	fields := []string{"type=bind", "source=" + m.Source, "target=" + m.Target}
	if m.ReadOnly {
		fields = append(fields, "readonly")
	}
	if m.NonRecursive {
		fields = append(fields, "bind-recursive=disabled")
	}
	var b strings.Builder
	if err := csv.NewWriter(&b).WriteAll([][]string{fields}); err != nil {
		return "", fmt.Errorf("encode mount %s: %w", m.Source, err)
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}

// docker runs one command against this engine's endpoint with only the
// operation's empty configuration directory and the server's PATH.
func (e *Engine) docker(ctx context.Context, stdout, stderr io.Writer, args ...string) error {
	return e.dockerInput(ctx, nil, stdout, stderr, args...)
}

// dockerInput supplies an optional stream without adding host environment
// entries to Docker's invocation.
func (e *Engine) dockerInput(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, args ...string) error {
	full := append([]string{"--host", e.host}, args...)
	env := []string{"DOCKER_CONFIG=" + e.configDir, "PATH=" + os.Getenv("PATH")}
	return e.runner.command(ctx, e.dockerPath, full, env, stdin, stdout, stderr)
}
