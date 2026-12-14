// This file starts each evaluation scenario's candidate services on their own
// sockets. The scenario owns those processes and all of its temporary files.
package suite

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/goadesign/highbay/verify/candidate"
)

type (
	// ListenerKind names an inherited candidate listener selected by generation.
	ListenerKind string

	// CandidateService supplies one generated composition root to a scenario.
	CandidateService struct {
		// Key names the service and its verifier-pinned artifact.
		Key string
		// Listeners includes HTTPListener for the health endpoints and any
		// additional transport selected by the service design.
		Listeners []ListenerKind
		// Environment binds dependencies after every sibling's listener has
		// been allocated. Address reads a service's TCP host and port.
		Environment func(address func(string, ListenerKind) string) []string
	}

	// CandidateProcesses owns one scenario's candidate service processes. It
	// stops every sibling when the scenario ends or a process exits early.
	CandidateProcesses struct {
		// bindings holds the scenario-only listener addresses.
		bindings map[string]map[ListenerKind]string
		// startup holds the verifier's approved inputs for adopted commands.
		startup *startupSession
		// dependencies owns the containers started for this scenario.
		dependencies *scenarioDependencies
		// dependencyAddresses holds the IPv4 loopback mappings Docker returned.
		dependencyAddresses map[string]string
		// cancel requests shutdown through the context passed to candidate.ExecGracefully.
		cancel context.CancelFunc
		// done closes after all processes and scenario files are released.
		done chan struct{}
		// err describes unexpected termination or cleanup failure. The watcher
		// writes it once before closing done.
		err error
	}

	// scenarioLaunch keeps the unclaimed descriptors until the child starts.
	scenarioLaunch struct {
		service CandidateService
		adopted *ServiceLaunch
		files   []*os.File
		env     []string
	}

	// scenarioExit reports the first service that ended before the scenario did.
	scenarioExit struct {
		key           string
		process       *candidate.Process
		dependencyErr error
	}
)

const (
	// HTTPListener carries HTTP, MCP and health checks for a candidate.
	HTTPListener ListenerKind = "http"
	// GRPCListener carries a candidate's gRPC endpoints.
	GRPCListener ListenerKind = "grpc"
	// candidateReadinessTimeout bounds the time to reach all health endpoints.
	candidateReadinessTimeout = 30 * time.Second
	// candidateShutdownGrace lets services finish local cleanup while their
	// dependencies are available, leaving time for the suite to report within
	// the verifier's 30-second stop grace.
	candidateShutdownGrace = 25 * time.Second
)

// StartCandidateProcesses starts the pinned services with their own listener
// descriptors and private state directories under runDir. The readiness
// checks require every service to answer /livez and /readyz. A startup failure
// stops only this scenario's processes. The caller owns Close after success.
func StartCandidateProcesses(
	ctx context.Context, runDir string, pinned map[string]candidate.Artifact, services []CandidateService,
) (_ *CandidateProcesses, retErr error) {
	if !filepath.IsAbs(runDir) {
		return nil, errors.New("the scenario run directory must be absolute")
	}
	if err := validateCandidateServices(pinned, services); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(runDir, "scenario-")
	if err != nil {
		return nil, fmt.Errorf("create scenario directory: %w", err)
	}
	processCtx, cancel := context.WithCancel(ctx)
	running := &CandidateProcesses{
		bindings: make(map[string]map[ListenerKind]string, len(services)),
		startup:  scenarioStartup(ctx),
		cancel:   cancel,
		done:     make(chan struct{}),
	}
	launches := make([]scenarioLaunch, len(services))
	processes := make([]scenarioExit, 0, len(services))
	defer func() {
		if retErr == nil {
			return
		}
		cancel()
		for i := range launches {
			retErr = errors.Join(retErr, launches[i].closeFiles())
		}
		retErr = errors.Join(retErr, running.closeResources(dir, processes, false))
	}()

	// Bind the entire scenario before a child receives any peer address.
	for i, service := range services {
		launches[i].service = service
		launch := &launches[i]
		listeners := service.Listeners
		if running.startup != nil {
			if adopted, ok := running.startup.snapshot.Setup.Services[service.Key]; ok {
				launch.adopted = &adopted
				listeners = adopted.Listeners
			}
		}
		addresses := make(map[ListenerKind]string, len(listeners))
		running.bindings[service.Key] = addresses
		for _, kind := range listeners {
			f, addr, err := bindCandidateListener()
			if err != nil {
				if launch.adopted != nil {
					return nil, running.startup.fail(service.Key, StartupService, StartupPortRefused, err)
				}
				return nil, fmt.Errorf("bind %s %s: %w", service.Key, kind, err)
			}
			addresses[kind] = addr
			if launch.adopted == nil {
				launch.env = append(launch.env, listenerEnv(kind)+"="+strconv.Itoa(3+len(launch.files)))
			}
			launch.files = append(launch.files, f)
		}
	}

	// The supervisor waits for each process exactly once. Its failure event can
	// interrupt the readiness wait or end the running scenario.
	exitCount := len(services)
	if running.startup != nil {
		exitCount += len(running.startup.snapshot.Setup.Dependencies)
	}
	exited := make(chan scenarioExit, exitCount)
	if err := running.startDependencies(processCtx, dir, exited); err != nil {
		return nil, err
	}
	for i := range launches {
		launch := &launches[i]
		key := launch.service.Key
		state := filepath.Join(dir, "services", key)
		if err := os.MkdirAll(state, 0o700); err != nil {
			return nil, fmt.Errorf("create state for %s: %w", key, err)
		}
		spec, err := running.processSpec(launch, state)
		if err != nil {
			return nil, running.startup.fail(key, StartupService, StartupProcessFailed, err)
		}
		proc, startErr := candidate.ExecGracefully(processCtx, pinned[key], spec, candidateShutdownGrace)
		if startErr == nil {
			child := scenarioExit{key: key, process: proc}
			processes = append(processes, child)
			go watchScenarioExit(child, exited)
		}
		if err := errors.Join(startErr, launch.closeFiles()); err != nil {
			if launch.adopted != nil {
				return nil, running.startup.fail(key, StartupService, StartupProcessFailed, err)
			}
			return nil, fmt.Errorf("start %s: %w", key, err)
		}
	}

	readyCtx, stopWaiting := context.WithTimeout(processCtx, candidateReadinessTimeout)
	defer stopWaiting()
	if err := waitForCandidateReadiness(readyCtx, services, running, exited); err != nil {
		return nil, err
	}
	if err := running.startup.notifyReady(); err != nil {
		return nil, fmt.Errorf("report service startup readiness: %w", err)
	}
	go running.supervise(processCtx, dir, processes, exited)
	return running, nil
}

// processSpec keeps inherited sockets for Highbay's commands and releases the
// reserved ports just before an adopted binary binds them itself.
func (p *CandidateProcesses) processSpec(launch *scenarioLaunch, state string) (candidate.Spec, error) {
	spec := candidate.Spec{StateDir: state, LogFile: filepath.Join(state, "service.log")}
	if launch.adopted == nil {
		spec.Env = slices.Concat(launch.service.Environment(p.Address), launch.env)
		spec.ExtraFiles = launch.files
		return spec, nil
	}
	args, env, err := p.launchBindings(launch.adopted.Args, launch.adopted.Env)
	if err != nil {
		return candidate.Spec{}, err
	}
	if err := launch.closeFiles(); err != nil {
		return candidate.Spec{}, err
	}
	spec.Args, spec.Env = args, env
	return spec, nil
}

// Address returns the scenario's reserved host and port for the named
// listener. A caller can ask for an optional transport and receive "".
func (p *CandidateProcesses) Address(service string, kind ListenerKind) string {
	return p.bindings[service][kind]
}

// Wait waits for all the scenario's processes and files to be released.
// It returns the first unexpected service exit or any cleanup failure.
func (p *CandidateProcesses) Wait() error {
	<-p.done
	return p.err
}

// Close stops the scenario and waits for its owned resources. It is safe to
// call more than once or concurrently with Wait.
func (p *CandidateProcesses) Close() error {
	p.cancel()
	return p.Wait()
}

// validateCandidateServices admits the generated bindings before any process
// or listener is created. One HTTP listener owns health for every service.
func validateCandidateServices(pinned map[string]candidate.Artifact, services []CandidateService) error {
	if len(pinned) == 0 || len(pinned) != len(services) {
		return errors.New("the scenario must bind each pinned candidate service")
	}
	keys := make(map[string]bool, len(services))
	for _, service := range services {
		key := service.Key
		_, exists := pinned[key]
		if !exists || keys[key] || key == "." || !fs.ValidPath(key) || strings.Contains(key, "/") {
			return fmt.Errorf("invalid or repeated candidate service %q", key)
		}
		keys[key] = true
		if service.Environment == nil || !slices.Contains(service.Listeners, HTTPListener) {
			return fmt.Errorf("candidate service %q requires HTTP health and an environment binding", key)
		}
		seen := make(map[ListenerKind]bool, len(service.Listeners))
		for _, kind := range service.Listeners {
			if seen[kind] || (kind != HTTPListener && kind != GRPCListener) {
				return fmt.Errorf("invalid or repeated listener %q for service %q", kind, key)
			}
			seen[kind] = true
		}
	}
	return nil
}

// bindCandidateListener keeps the duplicate descriptor open for ExtraFiles
// after releasing the original listener. That descriptor reserves the port.
func bindCandidateListener() (*os.File, string, error) {
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return nil, "", err
	}
	addr := listener.Addr().String()
	file, err := listener.File()
	if err := errors.Join(err, listener.Close()); err != nil {
		if file != nil {
			err = errors.Join(err, file.Close())
		}
		return nil, "", err
	}
	return file, addr, nil
}

// listenerEnv names the descriptor used by the service's composition root.
func listenerEnv(kind ListenerKind) string {
	return "HIGHBAY_" + strings.ToUpper(string(kind)) + "_LISTENER_FD"
}

// watchScenarioExit sends one event after the process has closed its logs.
func watchScenarioExit(child scenarioExit, exited chan<- scenarioExit) {
	<-child.process.Done()
	exited <- child
}

// closeResources reaps services before stopping the dependencies they might
// use on shutdown. A dependency which may still exist keeps its state directory.
func (p *CandidateProcesses) closeResources(dir string, processes []scenarioExit, reportShutdown bool) error {
	var err error
	for _, child := range processes {
		if waitErr := child.process.Wait(); waitErr != nil && reportShutdown {
			err = errors.Join(err, child.err())
		}
	}
	if depErr := p.dependencies.close(); depErr != nil {
		return errors.Join(err, depErr)
	}
	return errors.Join(err, os.RemoveAll(dir))
}

// closeFiles releases the harness's descriptor copies after the spawn attempt.
func (l *scenarioLaunch) closeFiles() error {
	var err error
	for _, f := range l.files {
		err = errors.Join(err, f.Close())
	}
	l.files = nil
	return err
}

// supervise owns cleanup after the scenario became ready. A stopped scenario
// reports a cleanup failure alone. An unexpected exit also reports its cause.
func (p *CandidateProcesses) supervise(
	ctx context.Context, dir string, processes []scenarioExit, exited <-chan scenarioExit,
) {
	select {
	case <-ctx.Done():
	case exit := <-exited:
		if ctx.Err() == nil {
			p.err = exit.err()
		}
	}
	p.cancel()
	p.err = errors.Join(p.err, p.closeResources(dir, processes, p.err == nil))
	close(p.done)
}

// err identifies the service that exited and keeps a bounded private excerpt
// to diagnose startup or runtime failures in the test writer's evidence.
func (e scenarioExit) err() error {
	if e.dependencyErr != nil {
		return fmt.Errorf("candidate dependency %q exited: %w", e.key, e.dependencyErr)
	}
	exitErr := e.process.Wait()
	if exitErr == nil {
		exitErr = errors.New("the process stopped before the scenario ended")
	}
	excerpt, _, err := e.process.Excerpt(8 << 10)
	if len(excerpt) > 0 {
		exitErr = fmt.Errorf("%w\n%s", exitErr, excerpt)
	}
	return fmt.Errorf("candidate service %q exited: %w", e.key, errors.Join(exitErr, err))
}
