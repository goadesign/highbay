// This file checks startup failures at the verifier's launch boundary.
package verify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"goa.design/goa-ai/eval"

	"github.com/goadesign/highbay/verify/candidate"
	"github.com/goadesign/highbay/verify/suite"
)

// TestMain lets verification invoke the real suite protocol. The same binary
// acts as a project-owned command when it receives that fixture's arguments.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "--artifact", "--live", "--describe":
			suite.Main(startupFixtureSuite())
		case "start-fixture-service":
			if err := runStartupFixtureService(); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			os.Exit(0)
		}
	}
	os.Exit(m.Run())
}

// TestApprovedStartupReachesTheSuite drives both suite invocations and the
// candidate through the verifier. A missing selected value is a startup
// failure, and another run of the same setup can pass once the value exists.
func TestApprovedStartupReachesTheSuite(t *testing.T) {
	program, err := os.Executable()
	require.NoError(t, err)
	store := t.TempDir()
	t.Cleanup(func() { assert.NoError(t, candidate.RemoveStore(store)) })
	pin, err := candidate.Pin(store, program)
	require.NoError(t, err)
	commit := strings.Repeat("a", 40)
	start := "start-fixture-service"
	setup := &ServiceStartup{
		ID: strings.Repeat("b", 32), SourceCommit: commit,
		SourceBlobs: map[string]string{"dev.conf": strings.Repeat("c", 40)},
		Commands:    map[string]string{"shop": "cmd/shop"},
		Launch: suite.LaunchSetup{Services: map[string]suite.ServiceLaunch{
			"shop": {
				Args: []suite.LaunchValue{{{Literal: &start}}, {{ProjectFile: "dev.conf"}}},
				Env: map[string]suite.LaunchValue{
					"FIXTURE_SERVICE_ADDR": {{Endpoint: &suite.LaunchEndpoint{
						Service: "shop", Listener: suite.HTTPListener, Format: suite.EndpointAddress,
					}}},
					"FIXTURE_SERVICE_VALUE": {{DevelopmentEnv: "FIXTURE_LOCAL_VALUE"}},
				},
				Listeners: []suite.ListenerKind{suite.HTTPListener},
				Readiness: suite.LaunchReadiness{Listener: suite.HTTPListener, Probe: suite.ProbeHTTP, Path: "/health"},
				Sources:   []suite.StartupCitation{{File: "dev.conf", Section: "app config"}},
			},
		}},
	}
	require.NoError(t, setup.Validate())
	module := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(module, "dev.conf"), []byte("committed config"), 0o600))
	run := func(values map[string]string, oldRuntime bool) (Report, []Stage, error) {
		work := t.TempDir()
		evidence := filepath.Join(work, "evidence")
		require.NoError(t, os.Mkdir(evidence, 0o700))
		prep := Prepared{
			runner: &runner{evidenceDir: evidence},
			Binding: Binding{
				CandidateCommit: commit, RequestRevision: "rev-test", SuiteCommit: commit,
				Artifacts: map[string]string{"shop": pin.Digest()},
			},
			SuiteBin: program, CandidateModuleDir: module, EvidenceDir: evidence, TmpDir: work,
			ArtifactFlags: []string{"--artifact", "shop=" + program},
		}
		plan := Plan{Tests: TestsWritten, ReportDir: filepath.Join(work, "reports"), Startup: setup}
		var stages []Stage
		if oldRuntime {
			prep.SuiteBin = filepath.Join(work, "legacy-suite")
			// The old protocol declares scenarios without a runtime version.
			require.NoError(t, os.WriteFile(prep.SuiteBin, []byte(`#!/bin/sh
[ "$1" = "--describe" ] || exit 2
printf '%s\n' '{"id":"startup","environment":"local","scenarios":[{"id":"startup","tags":[]}]}'
`), 0o700))
		}
		report, err := runPrepared(t.Context(), plan, prep, os.Environ(), values, func(progress Progress) error {
			stages = append(stages, progress.Stage)
			return nil
		})
		raw, readErr := os.ReadFile(filepath.Join(work, launchSnapshotFile))
		if oldRuntime {
			assert.ErrorIs(t, readErr, os.ErrNotExist, "an older declaration must be refused before startup")
		} else {
			require.NoError(t, readErr)
			assert.NotContains(t, string(raw), "sentinel-startup-value")
		}
		return report, stages, err
	}
	_, refusedAt, err := run(nil, true)
	var update *SuiteRuntimeUpdate
	require.ErrorAs(t, err, &update)
	assert.Equal(t, []Stage{StageDescribe}, refusedAt)

	_, stoppedAt, err := run(nil, false)
	var step *StageError
	require.ErrorAs(t, err, &step)
	assert.Equal(t, &suite.StartupFailure{
		Resource: "shop", Kind: suite.StartupService, Cause: suite.StartupProcessFailed,
	}, step.Startup)
	assert.Equal(t, []Stage{StageDescribe, StageStartup}, stoppedAt)
	report, finished, err := run(map[string]string{"FIXTURE_LOCAL_VALUE": "sentinel-startup-value"}, false)
	require.NoError(t, err)
	require.Len(t, report.Scenarios, 1)
	require.NotNil(t, report.Scenarios[0].Detail)
	assert.True(t, report.Passed, "exit %d, scenario error %q", report.SuiteExit, report.Scenarios[0].Detail.Error)
	assert.Equal(t, 1, report.Counts.Passed)
	assert.Equal(t, []Stage{StageDescribe, StageStartup, StageSuite, StageReport}, finished)

	t.Run("live uses the same approved startup", func(t *testing.T) {
		work := t.TempDir()
		evidence := filepath.Join(work, "evidence")
		require.NoError(t, os.Mkdir(evidence, 0o700))
		prep := Prepared{
			runner:   &runner{evidenceDir: evidence},
			SuiteBin: program, CandidateModuleDir: module, EvidenceDir: evidence,
			ArtifactFlags: []string{"--artifact", "shop=" + program},
		}
		ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
		defer stop()
		reader, writer, err := os.Pipe()
		require.NoError(t, err)
		defer reader.Close()
		env := append(os.Environ(), suite.LiveKeyEnv+"=fixture")
		wait, err := StartLiveSuite(ctx, Plan{Tests: TestsWritten, Startup: setup}, prep, env,
			map[string]string{"FIXTURE_LOCAL_VALUE": "sentinel-startup-value"}, writer, os.Stderr)
		require.NoError(t, err)
		defer func() {
			stop()
			assert.ErrorIs(t, wait(), context.Canceled)
		}()
		require.NoError(t, writer.Close())
		require.NoError(t, reader.SetReadDeadline(time.Now().Add(10*time.Second)))
		var ready suite.LiveReady
		require.NoError(t, json.NewDecoder(reader).Decode(&ready))
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, ready.URL+"/health", nil)
		require.NoError(t, err)
		response, err := http.DefaultClient.Do(request)
		require.NoError(t, err)
		assert.Equal(t, http.StatusOK, response.StatusCode)
		assert.NoError(t, response.Body.Close())
	})
}

// startupFixtureSuite checks the pinned project command over HTTP.
func startupFixtureSuite() suite.Command {
	scenario := eval.Scenario{ID: "startup", Timeout: time.Minute}
	services := []suite.CandidateService{{
		Key: "shop", Listeners: []suite.ListenerKind{suite.HTTPListener},
		Environment: func(func(string, suite.ListenerKind) string) []string { return nil },
	}}
	return suite.Command{
		Environment: "local", Binaries: []string{"shop"}, MaxConcurrency: 1,
		Live: func(ctx context.Context, pinned map[string]candidate.Artifact, _ string) (suite.LiveTarget, error) {
			process, err := suite.StartCandidateProcesses(ctx, os.TempDir(), pinned, services)
			if err != nil {
				return suite.LiveTarget{}, err
			}
			done := make(chan error, 1)
			go func() {
				<-ctx.Done()
				done <- process.Close()
			}()
			return suite.LiveTarget{
				URL: "http://" + process.Address("shop", suite.HTTPListener), Done: done,
			}, nil
		},
		Declare: func() (eval.Suite, error) {
			return eval.Suite{ID: "startup", Scenarios: []eval.Scenario{scenario}}, nil
		},
		Suite: func(pinned map[string]candidate.Artifact) (eval.Suite, error) {
			scenario.Run = func(ctx context.Context) (result eval.Result, retErr error) {
				process, err := suite.StartCandidateProcesses(ctx, os.TempDir(), pinned, services)
				if err != nil {
					return result, err
				}
				defer func() { retErr = errors.Join(retErr, process.Close()) }()
				req, err := http.NewRequestWithContext(ctx, http.MethodGet,
					"http://"+process.Address("shop", suite.HTTPListener)+"/health", nil)
				if err != nil {
					return result, err
				}
				res, err := http.DefaultClient.Do(req)
				if err != nil {
					return result, err
				}
				result.Checks = []eval.Check{{Name: "service answered", Passed: res.StatusCode == http.StatusOK}}
				result.Artifacts = []eval.Artifact{pinned["shop"].Evidence("shop")}
				return result, res.Body.Close()
			}
			return eval.Suite{ID: "startup", Scenarios: []eval.Scenario{scenario}}, nil
		},
	}
}

// runStartupFixtureService binds its own listener after checking its ordinary
// configuration argument and the development value selected for this child.
func runStartupFixtureService() error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	if len(os.Args) != 3 {
		return errors.New("expected the committed configuration argument")
	}
	config, err := os.ReadFile(os.Args[2])
	if err != nil {
		return err
	}
	if string(config) != "committed config" || os.Getenv("FIXTURE_SERVICE_VALUE") != "sentinel-startup-value" {
		return errors.New("approved startup inputs did not reach the service")
	}
	listener, err := net.Listen("tcp4", os.Getenv("FIXTURE_SERVICE_ADDR"))
	if err != nil {
		return err
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return server.Close()
	}
}

// TestStartupReportsUnavailableDocker exercises the real engine discovery
// against an absent local socket. The failure names the approved dependency.
func TestStartupReportsUnavailableDocker(t *testing.T) {
	work := t.TempDir()
	t.Setenv("DOCKER_HOST", "unix://"+filepath.Join(work, "stopped.sock"))
	setup := ServiceStartup{
		ID: strings.Repeat("a", 32), SourceCommit: strings.Repeat("b", 40),
		SourceBlobs: map[string]string{"compose.yml": strings.Repeat("c", 40)},
		Commands:    map[string]string{"shop": "cmd/shop"},
		Launch: suite.LaunchSetup{
			Services: map[string]suite.ServiceLaunch{"shop": {
				Listeners: []suite.ListenerKind{suite.HTTPListener},
				Readiness: suite.LaunchReadiness{Listener: suite.HTTPListener, Probe: suite.ProbeTCP},
				Sources:   []suite.StartupCitation{{File: "compose.yml", Section: "services.shop"}},
			}},
			Dependencies: map[string]suite.DependencyLaunch{"cache": {
				Image: "redis@sha256:" + strings.Repeat("d", 64), Port: 6379, DataDir: "/data",
				Sources: []suite.StartupCitation{{File: "compose.yml", Section: "services.cache"}},
			}},
		},
	}
	require.NoError(t, setup.Validate())
	launch, err := prepareLaunchInvocation(t.Context(), &setup, Prepared{
		EvidenceDir: filepath.Join(work, "evidence"), CandidateModuleDir: work,
	}, nil)
	require.Nil(t, launch)
	var step *StageError
	require.ErrorAs(t, err, &step)
	assert.Equal(t, StageStartup, step.Stage)
	assert.Equal(t, &suite.StartupFailure{
		Resource: "cache", Kind: suite.StartupDependency, Cause: suite.StartupEngineUnavailable,
	}, step.Startup)
	assert.Contains(t, step.Summary, "Open Docker, then retry startup")
	assert.NotContains(t, step.Summary, "stopped.sock")
	assert.NoFileExists(t, filepath.Join(work, launchSnapshotFile))
}
