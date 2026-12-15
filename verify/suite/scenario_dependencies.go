// This file starts and releases a scenario's approved local container dependencies.
package suite

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/goadesign/highbay/verify/candidate"
)

// scenarioDependencies owns the containers a scenario starts. Names are
// recorded before create so a lost reply can still be cleaned up.
type scenarioDependencies struct {
	engine    *candidate.Engine
	owner     string
	names     []string
	uncertain bool
}

// startDependencies starts each local container and waits for its mapped
// loopback port before a service tries to use it.
func (p *CandidateProcesses) startDependencies(
	ctx context.Context, dir string, exited chan scenarioExit,
) error {
	if p.startup == nil || len(p.startup.snapshot.Setup.Dependencies) == 0 {
		return nil
	}
	setup := p.startup.snapshot
	p.dependencies = &scenarioDependencies{engine: p.startup.engine, owner: setup.Owner}
	p.dependencyAddresses = make(map[string]string, len(setup.Setup.Dependencies))
	ready, stop := context.WithTimeout(ctx, candidateReadinessTimeout)
	defer stop()
	for _, key := range slices.Sorted(maps.Keys(setup.Setup.Dependencies)) {
		dep := setup.Setup.Dependencies[key]
		addr, cause, err := p.startDependency(ctx, ready, dir, key, dep, exited)
		if err != nil {
			var failure StartupFailure
			if errors.As(err, &failure) {
				return err
			}
			return p.startup.fail(key, StartupDependency, cause, err)
		}
		p.dependencyAddresses[key] = addr
	}
	return nil
}

// startDependency creates the container with its own state, begins streaming
// its diagnostics and waits for the port published by Docker.
func (p *CandidateProcesses) startDependency(
	ctx, ready context.Context, dir, key string, dep DependencyLaunch, exited chan scenarioExit,
) (string, StartupCause, error) {
	state := filepath.Join(dir, "dependencies", key)
	if err := os.MkdirAll(state, 0o700); err != nil {
		return "", StartupProcessFailed, err
	}
	args, env, err := p.launchBindings(dep.Args, dep.Env)
	if err != nil {
		return "", StartupProcessFailed, err
	}
	name := "highbay-startup-" + StartupOwner(state)
	p.dependencies.names = append(p.dependencies.names, name)
	spec := candidate.DependencySpec{
		Name: name, RunID: p.dependencies.owner, Image: dep.Image, Port: dep.Port,
		State: candidate.Mount{Source: state, Target: dep.DataDir},
		Args:  args, Env: env,
	}
	if err := p.dependencies.engine.CreateDependency(ready, spec); err != nil {
		p.dependencies.uncertain = true
		return "", StartupProcessFailed, err
	}
	log, err := os.OpenFile(filepath.Join(dir, "dependency-"+key+".log"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", StartupProcessFailed, err
	}
	go watchDependency(ctx, p.dependencies.engine, key, name, log, exited)
	return p.waitForDependency(ready, name, dep.Port, exited)
}

// launchBindings renders the exact tokens and environment for a child.
func (p *CandidateProcesses) launchBindings(
	args []LaunchValue, env map[string]LaunchValue,
) ([]string, []string, error) {
	argv := make([]string, len(args))
	for i, value := range args {
		text, err := p.launchValue(value)
		if err != nil {
			return nil, nil, err
		}
		argv[i] = text
	}
	bindings := make([]string, 0, len(env))
	for _, name := range slices.Sorted(maps.Keys(env)) {
		text, err := p.launchValue(env[name])
		if err != nil {
			return nil, nil, err
		}
		bindings = append(bindings, name+"="+text)
	}
	return argv, bindings, nil
}

// launchValue resolves approved references without a shell or access to the
// live project's checkout.
func (p *CandidateProcesses) launchValue(value LaunchValue) (string, error) {
	var out strings.Builder
	for _, part := range value {
		switch {
		case part.Literal != nil:
			out.WriteString(*part.Literal)
		case part.ProjectFile != "":
			out.WriteString(filepath.Join(p.startup.snapshot.ModuleDir, filepath.FromSlash(part.ProjectFile)))
		case part.DevelopmentEnv != "":
			value, exists := p.startup.values[part.DevelopmentEnv]
			if !exists {
				return "", fmt.Errorf("development variable %q is unavailable", part.DevelopmentEnv)
			}
			out.WriteString(value)
		case part.Endpoint != nil:
			text, err := p.launchAddress(*part.Endpoint)
			if err != nil {
				return "", err
			}
			out.WriteString(text)
		}
	}
	return out.String(), nil
}

// launchAddress renders the specified component of a reserved loopback address.
func (p *CandidateProcesses) launchAddress(ref LaunchEndpoint) (string, error) {
	addr := p.dependencyAddresses[ref.Dependency]
	if ref.Service != "" {
		addr = p.Address(ref.Service, ref.Listener)
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", errors.New("an approved startup address was not allocated")
	}
	switch ref.Format {
	case EndpointHost:
		return host, nil
	case EndpointPort:
		return port, nil
	default:
		return addr, nil
	}
}

// watchDependency waits for Docker's running container and delivers its exit
// into the same lifecycle as a service process.
func watchDependency(
	ctx context.Context, engine *candidate.Engine, key, name string,
	log io.WriteCloser, exited chan<- scenarioExit,
) {
	code, err := engine.Start(ctx, name, log)
	err = errors.Join(err, log.Close())
	if err == nil {
		err = fmt.Errorf("container exited with status %d", code)
	}
	exited <- scenarioExit{key: key, dependencyErr: err}
}

// waitForDependency waits for the engine's port mapping and a TCP connection
// on it. The scenario deadline bounds both operations.
func (p *CandidateProcesses) waitForDependency(
	ctx context.Context, name string, port uint16, exited <-chan scenarioExit,
) (string, StartupCause, error) {
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	dialer := net.Dialer{Timeout: 250 * time.Millisecond}
	var pending error
	for {
		addr, err := p.dependencies.engine.PublishedAddress(ctx, name, port)
		if err == nil {
			conn, err := dialer.DialContext(ctx, "tcp4", addr)
			if err == nil {
				return addr, StartupProcessFailed, conn.Close()
			}
			pending = err
		} else {
			pending = err
		}
		select {
		case done := <-exited:
			return "", StartupProcessFailed, p.startupExitError(done)
		case <-ctx.Done():
			return "", StartupReadinessTimeout, errors.Join(ctx.Err(), pending)
		case <-ticker.C:
		}
	}
}

// close removes only the scenario's recorded names and confirms their absence
// before its state directories can be deleted.
func (d *scenarioDependencies) close() error {
	if d == nil {
		return nil
	}
	var err error
	for _, name := range d.names {
		err = errors.Join(err, d.engine.Remove(name))
	}
	names, listErr := d.engine.ListDependencies(d.owner)
	err = errors.Join(err, listErr)
	for _, name := range d.names {
		if slices.Contains(names, name) {
			err = errors.Join(err, fmt.Errorf("dependency container %s still exists", name))
		}
	}
	if d.uncertain {
		err = errors.Join(err, errors.New("a dependency create could not be confirmed"))
	}
	return err
}
