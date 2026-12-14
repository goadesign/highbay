// This file passes the pinned startup snapshot and selected development values
// to the suite and removes the run's Docker resources after it exits.
package verify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
func runSuiteCommand(cmd *exec.Cmd, launch *launchInvocation) error {
	if launch == nil {
		return cmd.Run()
	}
	read, write, err := os.Pipe()
	if err != nil {
		return err
	}
	cmd.ExtraFiles = []*os.File{read}
	if err := cmd.Start(); err != nil {
		return errors.Join(err, read.Close(), write.Close())
	}
	readErr := read.Close()
	done := make(chan error, 1)
	go func() {
		err := json.NewEncoder(write).Encode(launch.values)
		done <- errors.Join(err, write.Close())
	}()
	runErr := cmd.Wait()
	var transferErr error
	select {
	case transferErr = <-done:
	default:
		closeErr := write.Close()
		if errors.Is(closeErr, os.ErrClosed) {
			closeErr = nil
		}
		transferErr = errors.Join(<-done, closeErr)
	}
	if runErr != nil {
		return runErr
	}
	if transferErr != nil {
		return errors.New("the suite did not receive its selected development values")
	}
	return readErr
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
