package controlplane

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// TestBaselineTestEvidenceAnchorsTheOriginalLog distinguishes interlaced
// subtests with the same name, and preserves ordinary non-event output.
func TestBaselineTestEvidenceAnchorsTheOriginalLog(t *testing.T) {
	dir := t.TempDir()
	output, err := newTestCapWriter(t, dir)
	require.NoError(t, err)
	const source = "/operation/src"
	var observed []goTestProgress
	progress := &checkHelperStream{tool: checkToolBaseline, observe: func(record checkHelperProgress) {
		observed = append(observed, *record.Packages)
	}}
	report := newCheckProgressReporter(progress, 0)
	defer report.close()
	capture := baselineTestCapture{output: output, source: source, report: report}
	const stream = `{"Action":"start","Package":"example.com/a"}
{"Action":"start","Package":"example.com/b"}
{"Action":"pass","Package":"example.com/success"}
{"Action":"skip","Package":"example.com/no_tests"}
{"Action":"output","Package":"example.com/a","Test":"TestPass","Output":"a passing test's diagnostic\n"}
{"Action":"pass","Package":"example.com/a","Test":"TestPass"}
{"Action":"output","Package":"example.com/a","Test":"TestRun/one","Output":"    ` + source + `/a/run_test.go:8: first failure\n","OutputType":"error"}
{"Action":"output","Package":"example.com/b","Test":"TestRun/one","Output":"    ` + source + `/b/run_test.go:4: second failure\n","OutputType":"error"}
{"Action":"output","Package":"example.com/a","Test":"TestRun/one","Output":"    ` + source + `/a/run_test.go:9: another failure\n","OutputType":"error"}
{"Action":"output","Package":"example.com/b","Test":"TestRun/one","Output":"    ` + source + `/a/run_test.go:9: ordinary log\n"}
{"Action":"fail","Package":"example.com/b","Test":"TestRun/one"}
{"Action":"fail","Package":"example.com/a","Test":"TestRun/one"}
{"Action":"fail","Package":"example.com/b"}
{"Action":"fail","Package":"example.com/a"}
{"Action":"build-output","ImportPath":"example.com/compile","Output":"cannot compile\n"}
{"Action":"fail","Package":"example.com/compile","FailedBuild":"example.com/compile"}
plain fallback diagnostic
{"Action":"fail","Package":"example.com/a","Test":"TestIncomplete"`
	for index := 0; index < len(stream); index += 27 {
		part := stream[index:min(index+27, len(stream))]
		written, err := capture.Write([]byte(part))
		require.NoError(t, err)
		require.Equal(t, len(part), written)
	}
	assert.Equal(t, []goTestProgress{
		{Finished: 1, LastCompleted: &goTestPackageResult{Package: "example.com/success", Action: "pass"}},
		{Finished: 2, LastCompleted: &goTestPackageResult{Package: "example.com/no_tests", Action: "skip"}},
		{Finished: 3, Failed: 1, LastCompleted: &goTestPackageResult{Package: "example.com/b", Action: "fail"}},
		{Finished: 4, Failed: 2, LastCompleted: &goTestPackageResult{Package: "example.com/a", Action: "fail"}},
		{Finished: 5, Failed: 3, LastCompleted: &goTestPackageResult{Package: "example.com/compile", Action: "fail"}},
	}, observed)
	require.NoError(t, capture.Flush())
	require.NoError(t, capture.save(true))
	require.NoError(t, output.close())
	log, err := os.ReadFile(filepath.Join(dir, outputFile))
	require.NoError(t, err)
	const passingOutput = "a passing test's diagnostic\n"
	const firstFailure = "    " + source + "/a/run_test.go:8: first failure\n"
	assert.Equal(t, passingOutput+firstFailure+"    "+source+"/b/run_test.go:4: second failure\n"+
		"    "+source+"/a/run_test.go:9: another failure\n    "+source+"/a/run_test.go:9: ordinary log\n"+
		"cannot compile\nplain fallback diagnostic\n"+
		`{"Action":"fail","Package":"example.com/a","Test":"TestIncomplete"`, string(log))
	record, err := readBaselineTestFailures(dir)
	require.NoError(t, err)
	assert.False(t, record.Complete)
	assert.Equal(t, []baselineTestFailure{
		{Package: "example.com/b", Test: "TestRun/one", Offset: new(int64(len(passingOutput + firstFailure))),
			Reported: &baselineTestSite{Path: "b/run_test.go", Line: 4}},
		{Package: "example.com/a", Test: "TestRun/one", Offset: new(int64(len(passingOutput)))},
	}, record.Failures)
}

// TestBaselineTestEvidenceKeepsOnlyRetainedAnchors proves that a real
// failure beyond the saved output limit still has a name but no cursor.
func TestBaselineTestEvidenceKeepsOnlyRetainedAnchors(t *testing.T) {
	dir := t.TempDir()
	output, err := newTestCapWriter(t, dir)
	require.NoError(t, err)
	output.limit = int64(len("retained\n") + 3)
	capture := baselineTestCapture{output: output}
	const stream = `{"Action":"start","Package":"example.com/a"}
{"Action":"output","Package":"example.com/a","Test":"TestRetained","Output":"retained\n"}
{"Action":"fail","Package":"example.com/a","Test":"TestRetained"}
{"Action":"output","Package":"example.com/a","Test":"TestCut","Output":"clipped\n"}
{"Action":"fail","Package":"example.com/a","Test":"TestCut"}
{"Action":"fail","Package":"example.com/a"}
`
	_, err = capture.Write([]byte(stream))
	require.NoError(t, err)
	require.NoError(t, capture.Flush())
	require.NoError(t, capture.save(true))
	require.NoError(t, output.close())
	record, err := readBaselineTestFailures(dir)
	require.NoError(t, err)
	assert.True(t, record.Complete)
	assert.Equal(t, []baselineTestFailure{
		{Package: "example.com/a", Test: "TestRetained", Offset: new(int64(0))},
		{Package: "example.com/a", Test: "TestCut"},
	}, record.Failures)
}

// TestBaselineTestEvidenceReadsAnOldCheck opens the original output even
// when an earlier build saved no named-evidence file.
func TestBaselineTestEvidenceReadsAnOldCheck(t *testing.T) {
	team := testTeamBinding()
	cp := newControlPlane(t, Options{CardsDir: t.TempDir(), Team: team})
	owner := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	opID := strings.Repeat("a", 32)
	commit := genhighbay.RepositoryCommit(strings.Repeat("b", 40))
	baseline := &genhighbay.BaselineCheck{OpID: opID, Commit: commit, State: "tests_failed"}
	require.NoError(t, cp.cards.saveAdoption(savedAdoption{Baseline: baseline}))
	cp.checkWorkDir = t.TempDir()
	request := &genhighbay.GetBaselineTestFailuresPayload{OpID: opID, LogDetails: new(true)}
	missing, err := cp.GetBaselineTestFailures(owner, request)
	require.NoError(t, err)
	assert.Equal(t, new("absent"), missing.LogStatus)
	assert.Empty(t, missing.Failures)
	writeTree(t, filepath.Join(cp.checkWorkDir, opID), map[string]string{
		outputFile:     "old output",
		outputMetaFile: `{"captured":10,"dropped":0}`,
	})

	page, err := cp.GetBaselineTestFailures(owner, &genhighbay.GetBaselineTestFailuresPayload{OpID: opID})
	require.NoError(t, err)
	assert.Equal(t, "unavailable", page.Capture)
	assert.Equal(t, commit, page.Commit)
	assert.Empty(t, page.Failures)
	assert.Nil(t, page.LogStatus, "the old reader receives its original shape")
	retained, err := cp.GetBaselineTestFailures(owner, request)
	require.NoError(t, err)
	assert.Equal(t, new("available"), retained.LogStatus)
	assert.Empty(t, retained.Failures)
	output, err := cp.ReadCheckOutput(owner, &genhighbay.ReadCheckOutputPayload{OpID: &opID})
	require.NoError(t, err)
	assert.Equal(t, "old output", output.Text)

	_, err = cp.GetBaselineTestFailures(owner, &genhighbay.GetBaselineTestFailuresPayload{
		OpID: opID, Cursor: new(encodeCursor(opID, 1)),
	})
	require.ErrorContains(t, err, "cursor does not address this baseline")
	_, err = cp.GetBaselineTestFailures(owner, &genhighbay.GetBaselineTestFailuresPayload{OpID: strings.Repeat("c", 32)})
	require.ErrorContains(t, err, "do not address this baseline")
	outsider := WithPrincipal(t.Context(), Principal{ID: "not-owner", Kind: CallerUser})
	_, err = cp.GetBaselineTestFailures(outsider, &genhighbay.GetBaselineTestFailuresPayload{OpID: opID})
	require.ErrorContains(t, err, "only the project owner")
}

// TestBaselineTestEvidenceContinuesFromTheSavedCheck verifies cursors stay
// with the originating check and only link to retained text.
func TestBaselineTestEvidenceContinuesFromTheSavedCheck(t *testing.T) {
	team := testTeamBinding()
	spans := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	cp := newControlPlane(t, Options{CardsDir: t.TempDir(), Team: team, TracerProvider: provider})
	owner := WithPrincipal(t.Context(), Principal{ID: team.Owner, Kind: CallerUser})
	opID := strings.Repeat("a", 32)
	commit := genhighbay.RepositoryCommit(strings.Repeat("b", 40))
	baseline := &genhighbay.BaselineCheck{OpID: opID, Commit: commit, State: "tests_failed"}
	require.NoError(t, cp.cards.saveAdoption(savedAdoption{Baseline: baseline}))
	cp.checkWorkDir = t.TempDir()
	dir := filepath.Join(cp.checkWorkDir, opID)
	request := &genhighbay.GetBaselineTestFailuresPayload{OpID: opID, LogDetails: new(true)}
	absent, err := cp.GetBaselineTestFailures(owner, request)
	require.NoError(t, err)
	assert.Equal(t, new("absent"), absent.LogStatus)

	record := baselineTestFailures{Complete: true}
	for index := range baselineTestFailurePageSize + 1 {
		record.Failures = append(record.Failures, baselineTestFailure{
			Package: "example.com/service", Test: fmt.Sprintf("TestBehavior/case-%d", index),
			Offset: new(int64(0)),
		})
	}
	raw, err := json.Marshal(record)
	require.NoError(t, err)
	writeTree(t, dir, map[string]string{
		baselineTestFailuresFile: string(raw),
		outputFile:               "failure",
		outputMetaFile:           `{"captured":7,"dropped":0}`,
	})

	first, err := cp.GetBaselineTestFailures(owner, request)
	require.NoError(t, err)
	require.Len(t, first.Failures, baselineTestFailurePageSize)
	require.NotNil(t, first.NextCursor)
	require.NotNil(t, first.Failures[0].OutputCursor)
	assert.Equal(t, new("available"), first.LogStatus)

	require.NoError(t, os.Remove(filepath.Join(dir, outputFile)))
	request.Cursor = first.NextCursor
	second, err := cp.GetBaselineTestFailures(owner, request)
	require.NoError(t, err)
	require.Len(t, second.Failures, 1)
	assert.Equal(t, record.Failures[baselineTestFailurePageSize].Test, second.Failures[0].Test)
	assert.Nil(t, second.Failures[0].OutputCursor)
	assert.Nil(t, second.NextCursor)
	assert.Equal(t, new("unreadable"), second.LogStatus)

	// Missing details leave the legacy response closed, but the same failed
	// file read still needs to appear in the trace.
	legacy, err := cp.GetBaselineTestFailures(owner, &genhighbay.GetBaselineTestFailuresPayload{
		OpID: opID, Cursor: first.NextCursor,
	})
	require.NoError(t, err)
	assert.Nil(t, legacy.LogStatus)
	assert.Equal(t, second.Failures, legacy.Failures)
	var statuses []codes.Code
	for _, span := range spans.Ended() {
		if span.Name() != "highbay.controlplane.open_saved_check_output" {
			continue
		}
		statuses = append(statuses, span.Status().Code)
		if span.Status().Code == codes.Error {
			require.Len(t, span.Events(), 1)
			assert.Equal(t, "exception", span.Events()[0].Name)
		}
	}
	assert.Equal(t, []codes.Code{codes.Unset, codes.Unset, codes.Error, codes.Error}, statuses)

	writeTree(t, dir, map[string]string{
		outputFile:       "",
		outputMetaFile:   `{"captured":0,"dropped":0}`,
		importReportFile: "Appended import report\n",
	})
	request.Cursor = nil
	withReport, err := cp.GetBaselineTestFailures(owner, request)
	require.NoError(t, err)
	require.NotEmpty(t, withReport.Failures)
	assert.Nil(t, withReport.Failures[0].OutputCursor, "the appended report is not the test's output")
	assert.Equal(t, new("available"), withReport.LogStatus)
	log, err := cp.ReadCheckOutput(owner, &genhighbay.ReadCheckOutputPayload{OpID: &opID})
	require.NoError(t, err)
	assert.Equal(t, "Appended import report\n", log.Text)

	request.Cursor = new(baselineTestCursorPrefix + encodeCursor(strings.Repeat("c", 32), 1))
	_, err = cp.GetBaselineTestFailures(owner, request)
	require.ErrorContains(t, err, "cursor does not address this baseline")
}
