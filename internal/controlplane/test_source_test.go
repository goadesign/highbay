// This file checks test selection at pinned project and Agreement commits.
package controlplane

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testSourceRootManifest  = "module example.com/shop\n\ngo 1.27\n"
	testSourceSuiteManifest = "module example.com/shop/eval\n\ngo 1.27\n"
)

// TestBuildTestSourceUsesPinnedFiles checks which suite the initial Build
// selects, including a suite added after the Agreement and a conflict.
func TestBuildTestSourceUsesPinnedFiles(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name        string
		root        string
		files       map[string]string
		seed        bool
		want        testSource
		wantCommand string
		wantErr     string
	}{
		{name: "published suite", files: map[string]string{"eval/go.mod": testSourceSuiteManifest}, want: testSourceWrittenSuite, wantCommand: "./gen/cmd/shop-evals"},
		{
			name: "published suite in an adopted module",
			root: "module example.com/my-service\n\ngo 1.27\n",
			files: map[string]string{
				"eval/go.mod": "module example.com/my-service/eval\n\ngo 1.27\nreplace example.com/my-service => ..\n",
			},
			want:        testSourceWrittenSuite,
			wantCommand: "./gen/cmd/highbay-evals",
		},
		{name: "existing suite takes precedence", files: map[string]string{"eval/go.mod": testSourceSuiteManifest}, seed: true, want: testSourceWrittenSuite, wantCommand: "./gen/cmd/shop-evals"},
		{name: "agreed seed", seed: true, want: testSourceWrittenSuite},
		{name: "occupied eval path", files: map[string]string{"eval/README": "owned files"}, seed: true, wantErr: "Move that path aside"},
		{name: "different test module", files: map[string]string{"eval/go.mod": testSourceRootManifest}, seed: true, wantErr: "Move that path aside"},
		{name: "no suite or seed", wantErr: "Refresh the draft and agree to the updated design"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			project := t.TempDir()
			root := tt.root
			if root == "" {
				root = testSourceRootManifest
			}
			writeWorkspaceFiles(t, project, map[string]string{"go.mod": root})
			writeWorkspaceFiles(t, project, tt.files)
			require.NoError(t, initCommittedFixtureGit(project))
			base := productionBuildGit(t, project, "rev-parse", "HEAD")
			cp := newControlPlane(t, Options{WorkspaceDir: project})

			var agreement string
			if tt.seed {
				prepared, err := cp.cards.prepareDesignCommit(ctx, map[string]string{
					"go.mod": testSourceRootManifest, "eval/go.mod": testSourceSuiteManifest,
				}, "design")
				require.NoError(t, err)
				agreement = prepared.commit
			}
			// An untracked edit in the owner's checkout cannot select a suite.
			writeWorkspaceFiles(t, project, map[string]string{"eval/go.mod": "invalid in the checkout"})
			got, err := cp.buildTestSource(ctx, project, "", base, agreement, "ordinary-feature")
			if tt.wantErr != "" {
				assert.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
			if tt.files["eval/go.mod"] != "" {
				command, workspace, err := cp.buildSuiteCommand(ctx, base)
				require.NoError(t, err)
				assert.Equal(t, cp.currentWorkspaceDir(), workspace)
				assert.Equal(t, tt.wantCommand, command)
			}
		})
	}
	t.Run("configured evaluator", func(t *testing.T) {
		project := t.TempDir()
		cp := newControlPlane(t, Options{
			WorkspaceDir:  project,
			BuildCacheDir: t.TempDir(),
			Verification:  &VerificationConfig{RunsDir: filepath.Join(t.TempDir(), "runs")},
		})
		got, err := cp.buildTestSource(t.Context(), project, "", "", "", "ordinary-feature")
		require.NoError(t, err)
		assert.Equal(t, testSourceStoredEvaluator, got)
	})
}
