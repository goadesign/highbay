// This file loads the verifier's pinned startup inputs into the existing
// suite. Development values travel separately as a single inherited stream.
package suite

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"

	"github.com/goadesign/highbay/verify/candidate"
)

type (
	// LaunchSnapshot is the private file the verifier provides to the suite.
	// It names the candidate module prepared from the accepted commit.
	LaunchSnapshot struct {
		// Setup supplies the approved service and dependency inputs.
		Setup LaunchSetup `json:"setup"`
		// ModuleDir locates cited files in the verifier's candidate checkout.
		ModuleDir string `json:"module_dir"`
		// Owner identifies the Docker containers this run must clean up.
		Owner string `json:"owner"`
		// Engine identifies the local Docker engine used by this run's dependencies.
		Engine *DependencyEngine `json:"engine,omitempty"`
	}

	// DependencyEngine identifies the Docker engine the verifier opened.
	DependencyEngine struct {
		// Docker is the resolved executable.
		Docker string `json:"docker"`
		// Host is the engine's local Unix socket endpoint.
		Host string `json:"host"`
	}

	// StartupFailure is the safe typed outcome of one failed startup. Child
	// command output stays in the scenario's private diagnostic log.
	StartupFailure struct {
		// Resource names the service or dependency that could not start.
		Resource string `json:"resource"`
		// Kind distinguishes a service from a local dependency.
		Kind StartupResource `json:"resource_kind"`
		// Cause describes what needs attention before retrying.
		Cause StartupCause `json:"cause"`
	}

	// StartupResource distinguishes the two kinds of resources in a setup.
	StartupResource string

	// StartupCause classifies a startup failure without command diagnostics.
	StartupCause string

	// startupSession keeps references and selected values for one suite run.
	startupSession struct {
		snapshot  LaunchSnapshot
		engine    *candidate.Engine
		values    map[string]string
		mu        sync.Mutex
		failure   *StartupFailure
		details   error
		ready     *os.File
		readyOnce sync.Once
		readyErr  error
	}

	// startupSessionKey is private to the existing suite lifecycle.
	startupSessionKey struct{}
)

const (
	// StartupService identifies an approved service command.
	StartupService StartupResource = "service"
	// StartupDependency identifies an approved local container.
	StartupDependency StartupResource = "dependency"
	// StartupEngineUnavailable means the local container engine did not answer.
	StartupEngineUnavailable StartupCause = "container_engine_unavailable"
	// StartupPortRefused means a required loopback endpoint could not be assigned.
	StartupPortRefused StartupCause = "port_refused"
	// StartupReadinessTimeout means the resource did not become ready in time.
	StartupReadinessTimeout StartupCause = "readiness_timeout"
	// StartupProcessFailed means the resource did not start or exited early.
	StartupProcessFailed StartupCause = "process_failed"
	// startupValuesFD is the first descriptor the verifier gives the suite.
	startupValuesFD = 3
	// startupReadyFD reports when the first scenario can reach its services.
	startupReadyFD = 4
)

// StartupOwner derives a label value from the verifier's private work directory.
// The suite and the verifier use the same label when removing dependencies.
func StartupOwner(workDir string) string {
	sum := sha256.Sum256([]byte(workDir))
	return hex.EncodeToString(sum[:16])
}

// StartupDockerConfigDir names the empty Docker configuration that the
// verifier owns for all dependency containers in a run.
func StartupDockerConfigDir(workDir string) string {
	return filepath.Join(workDir, "startup-docker")
}

// DevelopmentEnvironment returns the names the setup approved for child
// environments. The verifier selects only these values for its handoff.
func (s LaunchSetup) DevelopmentEnvironment() []string {
	names := make(map[string]struct{})
	collect := func(env map[string]LaunchValue) {
		for name := range DevelopmentVariables(env) {
			names[name] = struct{}{}
		}
	}
	for _, service := range s.Services {
		collect(service.Env)
	}
	for _, dependency := range s.Dependencies {
		collect(dependency.Env)
	}
	return slices.Sorted(maps.Keys(names))
}

// DevelopmentVariables yields the variable names referenced in one command's
// environment bindings. Repeated references yield the name each time.
func DevelopmentVariables(env map[string]LaunchValue) iter.Seq[string] {
	return func(yield func(string) bool) {
		for _, value := range env {
			for _, part := range value {
				if part.DevelopmentEnv != "" && !yield(part.DevelopmentEnv) {
					return
				}
			}
		}
	}
}

// Check verifies that a reported startup problem uses only known resource and
// cause types. The verifier also checks the key against its accepted snapshot.
func (f StartupFailure) Check() error {
	if !launchKey.MatchString(f.Resource) || (f.Kind != StartupService && f.Kind != StartupDependency) {
		return errors.New("invalid startup failure resource")
	}
	switch f.Cause {
	case StartupEngineUnavailable:
		if f.Kind != StartupDependency {
			return errors.New("only a dependency needs the container engine")
		}
	case StartupPortRefused, StartupReadinessTimeout, StartupProcessFailed:
	default:
		return errors.New("invalid startup failure cause")
	}
	return nil
}

// Error gives the person a summary that contains no child output.
func (f StartupFailure) Error() string {
	switch f.Cause {
	case StartupEngineUnavailable:
		return fmt.Sprintf("The local container engine could not start %s. Open Docker, then retry startup.", f.Resource)
	case StartupPortRefused:
		return fmt.Sprintf("Highbay could not assign a local port for %s. Retry startup.", f.Resource)
	case StartupReadinessTimeout:
		return fmt.Sprintf("%s did not become ready in time. Retry startup.", f.Resource)
	default:
		return fmt.Sprintf("%s could not start. Check the launch setup and try again.", f.Resource)
	}
}

// openStartupSession reads the pinned setup and consumes the inherited values
// once. The descriptor is closed before any scenario child starts.
func openStartupSession(name string, reportScenarioReady bool) (*startupSession, error) {
	if !filepath.IsAbs(name) {
		return nil, errors.New("the launch setup must be an absolute file path")
	}
	raw, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	var snapshot LaunchSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return nil, errors.New("could not decode the launch setup")
	}
	if err := snapshot.Setup.Validate(); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(snapshot.ModuleDir) || snapshot.Owner != StartupOwner(filepath.Dir(name)) {
		return nil, errors.New("the launch setup does not identify this run and candidate module")
	}
	if (len(snapshot.Setup.Dependencies) != 0) != (snapshot.Engine != nil) {
		return nil, errors.New("the launch setup must identify a Docker engine exactly when it starts dependencies")
	}
	syscall.CloseOnExec(startupValuesFD)
	stream := os.NewFile(startupValuesFD, "startup-values")
	if stream == nil {
		return nil, errors.New("the launch setup has no development value stream")
	}
	defer stream.Close()
	var values map[string]string
	dec := json.NewDecoder(stream)
	if err := dec.Decode(&values); err != nil {
		return nil, errors.New("could not read selected development values")
	}
	if err := dec.Decode(new(struct{})); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected data after selected development values")
	}
	names := snapshot.Setup.DevelopmentEnvironment()
	for key := range values {
		if !slices.Contains(names, key) {
			return nil, errors.New("unapproved development value in the startup input")
		}
	}
	session := &startupSession{snapshot: snapshot, values: values}
	if reportScenarioReady {
		syscall.CloseOnExec(startupReadyFD)
		session.ready = os.NewFile(startupReadyFD, "startup-ready")
	}
	if engine := snapshot.Engine; engine != nil {
		session.engine = candidate.NewContainerRunner().Reopen(
			engine.Docker, engine.Host, StartupDockerConfigDir(filepath.Dir(name)),
		)
	}
	return session, nil
}

// notifyReady tells the verifier when the first scenario reaches its approved
// services. All other scenarios still perform their own readiness checks.
func (s *startupSession) notifyReady() error {
	if s == nil || s.ready == nil {
		return nil
	}
	s.readyOnce.Do(func() {
		_, err := s.ready.Write([]byte{1})
		s.readyErr = errors.Join(err, s.ready.Close())
	})
	return s.readyErr
}

// fail records a safe startup outcome and preserves the private error for the
// scenario's own diagnostics.
func (s *startupSession) fail(resource string, kind StartupResource, cause StartupCause, err error) error {
	failure := StartupFailure{Resource: resource, Kind: kind, Cause: cause}
	s.mu.Lock()
	if s.failure == nil {
		s.failure = &failure
		s.details = err
	}
	s.mu.Unlock()
	return failure
}

// startupFailure returns the startup problem reported by a scenario, if any.
func (s *startupSession) startupFailure() (*StartupFailure, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failure, s.details
}

// scenarioStartup returns the approved setup only when the verifier supplied
// one for this suite invocation.
func scenarioStartup(ctx context.Context) *startupSession {
	startup, _ := ctx.Value(startupSessionKey{}).(*startupSession)
	return startup
}
