//go:build e2e

// Package acceptance runs the compiled three-service candidate binaries and the
// generated incidents-evals command end to end across --describe, all six
// scenarios, and --live multi-service prompt discovery and override.
package acceptance_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/goadesign/highbay/examples/incidents/eval/scriptedmodel"
	genintakehttp "github.com/goadesign/highbay/examples/incidents/gen/http/intake/client"
	genintake "github.com/goadesign/highbay/examples/incidents/gen/intake"
	"github.com/goadesign/highbay/verify/suite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"goa.design/goa-ai/eval"
	"goa.design/goa-ai/features/model/gateway"
	goahttp "goa.design/goa/v3/http"
	"google.golang.org/grpc"
)

func TestIncidentsAcceptanceSuiteAndLiveTarget(t *testing.T) {
	evalDir, err := os.Getwd()
	require.NoError(t, err)
	evalRoot := filepath.Dir(evalDir)
	sysRoot := filepath.Dir(evalRoot)
	binDir := t.TempDir()
	env := append(os.Environ(), "GOWORK=off")

	// Build all three candidate binaries from the parent system module.
	buildCandidates := exec.CommandContext(t.Context(), "go", "build", "-o", binDir,
		"./services/intake/cmd/intake",
		"./services/correlator/cmd/correlator",
		"./services/commander/cmd/commander",
	)
	buildCandidates.Dir = sysRoot
	buildCandidates.Env = env
	out, err := buildCandidates.CombinedOutput()
	require.NoError(t, err, "build candidate binaries: %s", out)

	// Build the generated evaluator binary.
	evalBin := filepath.Join(binDir, "incidents-evals")
	buildEval := exec.CommandContext(t.Context(), "go", "build", "-o", evalBin, "./gen/cmd/incidents-evals")
	buildEval.Dir = evalRoot
	buildEval.Env = env
	out, err = buildEval.CombinedOutput()
	require.NoError(t, err, "build evaluator binary: %s", out)

	// Give the acceptance scenarios and live target their own execution budget.
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()

	// 1. Verify --describe reports the suite contract without starting processes.
	describeCmd := exec.CommandContext(ctx, evalBin, "--describe")
	describeCmd.Env = []string{}
	out, err = describeCmd.CombinedOutput()
	require.NoError(t, err, "describe suite: %s", out)
	var decl suite.Declaration
	require.NoError(t, json.Unmarshal(out, &decl))
	assert.Equal(t, "incidents_acceptance", decl.ID)
	assert.Equal(t, "scripted-model", decl.Environment)
	require.Len(t, decl.Scenarios, 6)

	artifactArgs := []string{
		"--artifact", "intake=" + filepath.Join(binDir, "intake"),
		"--artifact", "correlator=" + filepath.Join(binDir, "correlator"),
		"--artifact", "commander=" + filepath.Join(binDir, "commander"),
	}

	// 2. Run the full 6-scenario evaluation suite (including Story-generated auto_triage_and_rollback, recovery, and holdout).
	runCmd := exec.CommandContext(ctx, evalBin, artifactArgs...)
	runCmd.Env = env
	var stdout, stderr bytes.Buffer
	runCmd.Stdout = &stdout
	runCmd.Stderr = &stderr
	require.NoError(t, runCmd.Run(), "run suite stderr:\n%s\nstdout:\n%s", stderr.String(), stdout.String())

	var report eval.Report
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &report))
	assert.True(t, report.Passed, "report failed: %+v", report)
	require.Len(t, report.Scenarios, 6)
	for _, sc := range report.Scenarios {
		assert.True(t, sc.Passed, "scenario %s failed (%s): %+v", sc.ID, sc.Error, sc.Result)
		require.NotNil(t, sc.Result, "scenario %s returned nil result", sc.ID)
		assert.Len(t, sc.Result.Artifacts, 3, "scenario %s must record all 3 candidate artifacts", sc.ID)
	}

	// 3. Verify --live starts all 3 services, discovers commander's prompt ID, and accepts live prompt overrides.
	gwSrv, err := gateway.NewServer(gateway.WithProvider(scriptedmodel.New()))
	require.NoError(t, err)
	grpcSrv := grpc.NewServer()
	gateway.RegisterGRPCServer(grpcSrv, gwSrv)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- grpcSrv.Serve(lis)
	}()
	t.Cleanup(func() {
		grpcSrv.Stop()
		if err := <-serveErr; err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			t.Errorf("model gateway serve: %v", err)
		}
		if err := lis.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Errorf("close model gateway listener: %v", err)
		}
	})

	const liveKey = "live-secret-key-test"
	liveArgs := append([]string{"--live"}, artifactArgs...)
	liveCmd := exec.CommandContext(ctx, evalBin, liveArgs...)
	liveCmd.Env = append(slices.Clone(env),
		"HIGHBAY_LIVE_TARGET_KEY="+liveKey,
		"HIGHBAY_LIVE_MODEL_GATEWAY="+lis.Addr().String(),
	)
	liveStdout, err := liveCmd.StdoutPipe()
	require.NoError(t, err)
	var liveStderr bytes.Buffer
	liveCmd.Stderr = &liveStderr
	require.NoError(t, liveCmd.Start())
	liveStopped := false
	t.Cleanup(func() {
		if !liveStopped && liveCmd.Process != nil {
			if sigErr := liveCmd.Process.Signal(syscall.SIGTERM); sigErr != nil && !errors.Is(sigErr, os.ErrProcessDone) {
				t.Errorf("signal live target: %v", sigErr)
			}
			if waitErr := liveCmd.Wait(); waitErr != nil {
				t.Logf("live target cleanup exit: %v", waitErr)
			}
		}
	})

	line, err := bufio.NewReader(liveStdout).ReadBytes('\n')
	if err != nil {
		sigErr := liveCmd.Process.Signal(syscall.SIGTERM)
		if errors.Is(sigErr, os.ErrProcessDone) {
			sigErr = nil
		}
		waitErr := liveCmd.Wait()
		liveStopped = true
		t.Fatalf("read live ready line: %v\n%s", errors.Join(err, sigErr, waitErr), liveStderr.String())
	}
	ready, err := suite.DecodeLiveReady(line)
	require.NoError(t, err)
	require.Contains(t, ready.Services, "commander")
	assert.Contains(t, ready.Services["commander"].PromptIDs, "commander.incident-commander.system")

	// Verify unauthenticated prompt updates are rejected with 401, then apply a live prompt override.
	unauthReq, err := http.NewRequestWithContext(ctx, http.MethodPut,
		ready.Services["commander"].URL+"/prompts/commander.incident-commander.system",
		strings.NewReader(`{"template":"OBSERVE_ONLY during live rehearsal"}`))
	require.NoError(t, err)
	unauthReq.Header.Set("Content-Type", "application/json")
	unauthResp, err := http.DefaultClient.Do(unauthReq)
	require.NoError(t, err)
	require.NoError(t, unauthResp.Body.Close())
	assert.Equal(t, http.StatusUnauthorized, unauthResp.StatusCode)

	putBody := strings.NewReader(`{"template":"OBSERVE_ONLY during live rehearsal"}`)
	putReq, err := http.NewRequestWithContext(ctx, http.MethodPut,
		ready.Services["commander"].URL+"/prompts/commander.incident-commander.system", putBody)
	require.NoError(t, err)
	putReq.Header.Set("X-Live-Target-Key", liveKey)
	putReq.Header.Set("Content-Type", "application/json")
	putResp, err := http.DefaultClient.Do(putReq)
	require.NoError(t, err)
	var overrideResult struct {
		PromptID string `json:"prompt_id"`
		Version  string `json:"version"`
	}
	require.NoError(t, errors.Join(json.NewDecoder(putResp.Body).Decode(&overrideResult), putResp.Body.Close()))
	assert.Equal(t, http.StatusOK, putResp.StatusCode)
	assert.Equal(t, "commander.incident-commander.system", overrideResult.PromptID)
	assert.NotEmpty(t, overrideResult.Version)

	ids, err := suite.DiscoverPromptIDs(ctx, ready.Services["commander"].URL, liveKey)
	require.NoError(t, err)
	assert.Contains(t, ids, "commander.incident-commander.system")

	intakeHost := strings.TrimPrefix(ready.URL, "http://")
	intakeWire := genintakehttp.NewClient("http", intakeHost, http.DefaultClient, goahttp.RequestEncoder, goahttp.ResponseDecoder, false)
	intakeCli := genintake.NewClient(intakeWire.IngestAlert(), nil, nil)
	ingested, err := intakeCli.IngestAlert(ctx, &genintake.IngestAlertPayload{
		ServiceSlug: "checkout",
		Severity:    "sev1",
		Symptom:     "live trial 5xx",
	})
	require.NoError(t, err)
	assert.Equal(t, "opened", ingested.Status)

	require.NoError(t, liveCmd.Process.Signal(syscall.SIGTERM))
	waitErr := liveCmd.Wait()
	liveStopped = true
	require.NoError(t, waitErr, "live target exit stderr:\n%s", liveStderr.String())
}
