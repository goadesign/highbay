// This file passes the pinned startup snapshot and selected development values
// to the suite and removes the run's Docker resources after it exits.
package verify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/goadesign/highbay/verify/candidate"
	"github.com/goadesign/highbay/verify/suite"
)

// launchInvocation carries a durable snapshot's location and its in-memory
// values. Only the location is passed as a command-line argument.
type launchInvocation struct {
	file   string
	setup  suite.LaunchSetup
	values map[string]string
}

// launchSnapshotFile names the run-private snapshot the suite reads.
const launchSnapshotFile = "launch-setup.json"

// errStartupReadinessUnconfirmed means a suite returned without confirming
// that a scenario reached the approved services.
var errStartupReadinessUnconfirmed = errors.New("the suite did not confirm its services were ready")

// prepareLaunchInvocation binds the setup and selected values to this
// candidate checkout.
func prepareLaunchInvocation(
	ctx context.Context, setup *ServiceStartup, prep Prepared, values map[string]string,
) (*launchInvocation, error) {
	if setup == nil {
		return nil, nil
	}
	workDir := filepath.Dir(prep.EvidenceDir)
	snapshot := suite.LaunchSnapshot{
		Setup: setup.Launch, ModuleDir: prep.CandidateModuleDir, Owner: suite.StartupOwner(workDir),
	}
	if len(setup.Launch.Dependencies) != 0 {
		config := suite.StartupDockerConfigDir(workDir)
		if err := os.Mkdir(config, 0o700); err != nil {
			return nil, stageError(StageSuite, "Preparing local dependencies failed.", err)
		}
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		engine, err := candidate.NewContainerRunner().Open(ctx, config)
		if err != nil {
			resource := slices.Sorted(maps.Keys(setup.Launch.Dependencies))[0]
			return nil, startupStageError(suite.StartupFailure{
				Resource: resource, Kind: suite.StartupDependency, Cause: suite.StartupEngineUnavailable,
			}, err)
		}
		snapshot.Engine = &suite.DependencyEngine{Docker: engine.Docker(), Host: engine.Host()}
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return nil, stageError(StageSuite, "Preparing the approved launch setup failed.", err)
	}
	name := filepath.Join(workDir, launchSnapshotFile)
	if err := os.WriteFile(name, raw, 0o600); err != nil {
		return nil, stageError(StageSuite, "Saving the approved launch setup failed.", err)
	}
	return &launchInvocation{file: name, setup: snapshot.Setup, values: values}, nil
}

// SeparateDevelopmentValues selects approved values before evaluator settings
// are bound. The ordinary process environment retains the other names.
func SeparateDevelopmentValues(environ, names []string) ([]string, map[string]string) {
	if len(names) == 0 {
		return environ, nil
	}
	values := make(map[string]string)
	filtered := make([]string, 0, len(environ))
	for _, entry := range environ {
		key, value, found := strings.Cut(entry, "=")
		if found && slices.Contains(names, key) {
			values[key] = value
		} else {
			filtered = append(filtered, entry)
		}
	}
	return filtered, values
}

// runSuiteCommand transfers the selected values through one inherited pipe.
// A suite that exits before reading it cannot leave a blocked writer behind.
func runSuiteCommand(cmd *exec.Cmd, launch *launchInvocation, onReady func() error) error {
	if launch == nil {
		return cmd.Run()
	}
	ready, reportReady, err := os.Pipe()
	if err != nil {
		return err
	}
	wait, err := startSuiteWithValues(cmd, launch.values, reportReady)
	closeErr := reportReady.Close()
	if err != nil {
		return errors.Join(err, closeErr, ready.Close())
	}
	checked := make(chan error, 1)
	go func() {
		var signal [1]byte
		_, err := io.ReadFull(ready, signal[:])
		if err == nil && signal[0] == 1 {
			err = onReady()
		} else {
			err = errStartupReadinessUnconfirmed
		}
		checked <- errors.Join(err, ready.Close())
	}()
	runErr := wait()
	// A child holding the descriptor after suite exit cannot delay the result.
	var readyErr error
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case readyErr = <-checked:
	case <-timer.C:
		err := ready.Close()
		if errors.Is(err, os.ErrClosed) {
			err = nil
		}
		readyErr = errors.Join(<-checked, err)
	}
	if runErr != nil {
		return runErr
	}
	return errors.Join(closeErr, readyErr)
}

// startSuiteWithValues sends the selected development inputs to one suite
// without adding them to either its argument list or its environment.
func startSuiteWithValues(
	cmd *exec.Cmd, values map[string]string, extra ...*os.File,
) (func() error, error) {
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.ExtraFiles = append([]*os.File{reader}, extra...)
	if err := cmd.Start(); err != nil {
		return nil, errors.Join(err, reader.Close(), writer.Close())
	}
	closeErr := reader.Close()
	done := make(chan error, 1)
	go func() {
		err := json.NewEncoder(writer).Encode(values)
		done <- errors.Join(err, writer.Close())
	}()
	return func() error {
		runErr := cmd.Wait()
		var transferErr error
		select {
		case transferErr = <-done:
		default:
			if err := writer.Close(); !errors.Is(err, os.ErrClosed) {
				closeErr = errors.Join(closeErr, err)
			}
			transferErr = <-done
		}
		if runErr != nil {
			return runErr
		}
		if transferErr != nil {
			return errors.New("the suite did not receive its selected development values")
		}
		return closeErr
	}, nil
}

// validFailure rejects unknown resource keys and cause classes before the
// verifier reports a suite's startup outcome to the person.
func (launch launchInvocation) validFailure(failure suite.StartupFailure) bool {
	if failure.Check() != nil {
		return false
	}
	if failure.Kind == suite.StartupService {
		_, ok := launch.setup.Services[failure.Resource]
		return ok
	}
	_, ok := launch.setup.Dependencies[failure.Resource]
	return ok
}

// startupStageError wraps private failure details with the safe typed outcome.
func startupStageError(failure suite.StartupFailure, err error) error {
	return &StageError{Stage: StageStartup, Summary: failure.Error(), Err: err, Startup: &failure}
}

// CleanupServiceStartup removes dependencies still owned by a run after its
// suite and executor have exited. It uses the same engine and label as startup.
func CleanupServiceStartup(workDir string) error {
	var snapshot suite.LaunchSnapshot
	err := decodeFile(filepath.Join(workDir, launchSnapshotFile), &snapshot)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read startup snapshot for cleanup: %w", err)
	}
	if snapshot.Engine == nil {
		return nil
	}
	if snapshot.Owner != suite.StartupOwner(workDir) {
		return errors.New("startup snapshot belongs to a different run")
	}
	engine := candidate.NewContainerRunner().Reopen(
		snapshot.Engine.Docker, snapshot.Engine.Host, suite.StartupDockerConfigDir(workDir),
	)
	names, err := engine.ListDependencies(snapshot.Owner)
	if err != nil {
		return err
	}
	var removeErr error
	for _, name := range names {
		removeErr = errors.Join(removeErr, engine.Remove(name))
	}
	remaining, err := engine.ListDependencies(snapshot.Owner)
	if len(remaining) != 0 {
		err = errors.Join(err, fmt.Errorf("a run dependency still exists: %s", remaining[0]))
	}
	return errors.Join(removeErr, err)
}
