//go:build e2e

package verify

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/goadesign/highbay/internal/testmodule"
)

// TestRunVerifiesTheIncidentsReference runs the whole verifier against this
// repository's committed HEAD: it clones the candidate and the evaluator suite,
// builds all three incidents binaries (intake, correlator, commander), runs the
// Studio-generated acceptance and holdout suite, and assembles a bound report.
// Run with: go test -tags e2e ./internal/verify
func TestRunVerifiesTheIncidentsReference(t *testing.T) {
	repo, err := filepath.Abs(filepath.Join("..", ".."))
	require.NoError(t, err)
	head, err := exec.Command("git", "-C", repo, "rev-parse", "HEAD").Output()
	require.NoError(t, err)
	commit := strings.TrimSpace(string(head))
	work := t.TempDir()

	var progress []Progress
	report, err := Run(t.Context(), Plan{
		CandidateRepo:   repo,
		CandidateCommit: commit,
		CandidateModule: "examples/incidents",
		Binaries: map[string]string{
			"intake":     "./services/intake/cmd/intake",
			"correlator": "./services/correlator/cmd/correlator",
			"commander":  "./services/commander/cmd/commander",
		},
		SuiteRepo:       repo,
		SuiteCommit:     commit,
		SuiteModule:     "examples/incidents/eval",
		SuiteCommand:    "./gen/cmd/incidents-evals",
		RequestRevision: "rev-test",
		WorkDir:         filepath.Join(work, "work"),
		ReportDir:       filepath.Join(work, "reports"),
		Tests:           TestsEvaluator,
	}, os.Environ(), testmodule.CompilerCache(t), func(stage Progress) error {
		progress = append(progress, stage)
		return nil
	})
	require.NoError(t, err)
	for _, s := range report.Scenarios {
		if s.Outcome != OutcomePassed && s.Detail != nil {
			detail, marshalErr := json.MarshalIndent(s.Detail, "", "  ")
			require.NoError(t, marshalErr)
			t.Logf("scenario %s %s:\n%s", s.ID, s.Outcome, detail)
		}
	}
	assert.True(t, report.Passed, "%+v", report.Counts)
	assert.Equal(t, Counts{Required: 6, Passed: 6}, report.Counts)
	total := 6
	assert.Equal(t, []Progress{
		{Stage: StageBuild},
		{Stage: StageCompile},
		{Stage: StageDescribe},
		{Stage: StageSuite, ScenarioTotal: &total},
		{Stage: StageReport, ScenarioTotal: &total},
	}, progress)
	assert.Equal(t, "incidents_acceptance", report.Binding.SuiteID)
	assert.Equal(t, "scripted-model", report.Binding.Environment, "the environment is what the suite declares it ran")
	assert.Len(t, report.Binding.Artifacts, 3)
	assert.FileExists(t, filepath.Join(work, "reports", report.Digest+".json"))
	require.NoError(t, Approve(report.Binding, report))
	view := report.ForBuilders()
	assert.Equal(t, "holdout-1", view.Scenarios[4].ID, "the holdout's name is hidden from builders")
	assert.Empty(t, view.Scenarios[4].Checks, "the holdout's checks are hidden from builders")
}
