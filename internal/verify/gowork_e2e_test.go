//go:build e2e

// This file exercises real module-only verification with explicit repositories.
package verify

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPrepareUsesCommittedModuleReplacements builds a candidate and a separately
// committed operator evaluator. Each uses the local replacement it declares.
func TestPrepareUsesCommittedModuleReplacements(t *testing.T) {
	if testing.Short() {
		t.Skip("native verification preparation runs in hosted e2e")
	}
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOTOOLCHAIN", "local")
	candidateRepo, candidateCommit := moduleVerificationFixture(t)
	suiteRepo, _ := moduleVerificationFixture(t)
	git(t, suiteRepo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "--quiet", "--allow-empty", "-m", "Pin the independent evaluator")
	suiteCommit := strings.TrimSpace(git(t, suiteRepo, "rev-parse", "HEAD"))
	plan := moduleVerificationPlan(candidateRepo, candidateCommit, filepath.Join(t.TempDir(), "run"))
	plan.SuiteRepo, plan.SuiteCommit = suiteRepo, suiteCommit
	t.Setenv("GOWORK", filepath.Join(candidateRepo, "go.work"))
	prepared, err := Prepare(t.Context(), plan, t.TempDir())
	require.NoError(t, err)
	assert.Equal(t, candidateCommit, prepared.Binding.CandidateCommit)
	assert.Equal(t, suiteCommit, prepared.Binding.SuiteCommit)
	assert.NotEmpty(t, prepared.Binding.Artifacts["app"])
	assert.FileExists(t, prepared.SuiteBin)
}
