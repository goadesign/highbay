// This journey checks that Build hands a Builder the existing service
// directory and keeps the adopted repository's entrypoint.
package controlplane

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/testmodule"
)

const shopInventoryFixture = `{"shop":{"service_package":"gen/shop","composition":"highbay",
	"implementation_dir":"services/shop","command_dir":"services/shop/cmd/shop","generated":[],"clients":[]}}`

// TestBuildAdoptedServiceKeepsExistingMain runs real contract generation and
// Build. Verification is configured so this test stops at Builder delivery.
func TestBuildAdoptedServiceKeepsExistingMain(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the staged Go generator")
	}
	repo, _, cp := newStudioBuildHarness(t, func(opts *Options) {
		opts.BuildCacheDir = testmodule.CompilerCache(t)
		opts.Verification = &VerificationConfig{RunsDir: t.TempDir()}
	})
	cp.studioGenerate = nil
	files, _, _, module := studioTwoServiceDesign(t)
	delete(files, "services/alpha/design/design.go")
	data := buildMinimalStudioDesign([]string{"alpha", "beta"})["services/alpha/design/design.go"]
	data = strings.Replace(data, "var ServiceDef", `var audit = Interceptor("audit", func() {
	Description("Record a ping.")
})
var ServiceDef`, 1)
	data = strings.Replace(data, "Method(\"ping\",", "ServerInterceptor(audit)\n\tMethod(\"ping\",", 1)
	files["services/alpha-api/design/design.go"] = data
	for _, name := range []string{"design/design.go", "diagram/model/model.go"} {
		files[name] = strings.ReplaceAll(files[name], "services/alpha/design", "services/alpha-api/design")
	}

	sums, err := os.ReadFile(filepath.Join(repo, "go.sum"))
	require.NoError(t, err)
	manifests := map[string]string{"go.mod": module, "go.sum": string(sums)}

	const command = "services/alpha-api/cmd/run/main.go"
	const mainSource = `package main

import (
	contracts "example.com/studiobuild/gen/alpha"
	"example.com/studiobuild/services/alpha-api"
	"example.com/studiobuild/services/alpha-api/testdep"
)

func main() {
	var app contracts.Service = alpha.Service{}
	testdep.Prepare(app)
}
`
	baseline := maps.Clone(files)
	baseline[command] = mainSource
	baseline["services/alpha-api/service.go"] = `package alpha

import (
	"context"

	contracts "example.com/studiobuild/gen/alpha"
)

type Service struct{}
func (Service) Ping(_ context.Context, text string) (string, error) { return text, nil }
var _ contracts.Service = Service{}
`
	baseline["services/alpha-api/testdep/start.go"] = "package testdep\n\nfunc Prepare[T any](_ T) {}\n"
	baseline["services/beta/service.go"] = `package beta

import "example.com/studiobuild/gen/beta"

type Service = beta.Service
`
	for name, content := range baseline {
		full := filepath.Join(repo, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o700))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
	}
	root, err := os.OpenRoot(repo)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, root.Close()) })
	moduleFiles, err := designeval.ReadModuleSnapshotFromRoot(repo, root)
	require.NoError(t, err)
	generated, err := cp.evaluator.GenerateRepository(t.Context(), root,
		designeval.ModuleSnapshot{Files: moduleFiles, Source: designeval.SourceFromRoot(root)})
	require.NoError(t, err)
	_, err = genpublish.Publish(t.Context(), root, generated)
	require.NoError(t, err)
	paths := slices.Sorted(maps.Keys(baseline))
	paths = append(paths, "gen", "diagram/design.json")
	productionBuildGit(t, repo, append([]string{"add", "--"}, paths...)...)
	productionBuildGit(t, repo, "commit", "-m", "Adopt the running service")
	project := productionBuildGit(t, repo, "rev-parse", "HEAD")

	files["docs/design/alpha.md"] += "\nReport an accepted ping in the service dashboard.\n"
	evaluated, err := cp.evaluator.EvaluateSystem(t.Context(), designeval.SystemSnapshot{
		Authored: files, Manifests: manifests,
	})
	require.NoError(t, err)
	require.NotEqual(t, designeval.OutcomeFailed, evaluated.Outcome)
	t.Run("ambiguous command blocks Agreement until the Architect selects it", func(t *testing.T) {
		const second = "services/alpha-api/cmd/second"
		ambiguous := commitStudioMutation(t, repo, project, "second-command", map[string]string{
			second + "/main.go": strings.ReplaceAll(mainSource, "/gen/alpha\"", `/gen/\x61lpha"`),
		})
		unresolved := *evaluated
		unresolved.Diagnostics = slices.Clone(evaluated.Diagnostics)
		_, err := cp.resolveProposalServices(t.Context(), repo, "", ambiguous, files, &unresolved)
		require.NoError(t, err)
		assert.NotContains(t, unresolved.ServiceLocations, "alpha")
		readiness := computeStudioAgreementReadiness(storedRevision{systemEval: &unresolved},
			revisionDecisionAssessment{}, nil, nil, storyRefreshStateSucceeded, unresolved.Diagnostics, "", nil)
		assert.Equal(t, "blocked", readiness.State)
		require.NotEmpty(t, readiness.Blockers)
		assert.Equal(t, "diagnostic", readiness.Blockers[0].Kind)
		assert.Contains(t, readiness.Blockers[0].Message, second)
		assert.NotContains(t, readiness.Blockers[0].Message, "service_location")

		chosen := maps.Clone(files)
		const model = "diagram/model/model.go"
		chosen[model] = strings.Replace(chosen[model], `Key("alpha")`,
			"Key(\"alpha\")\n\t\t\tProp(\"commandPackage\", \"services/alpha-api/cmd/second\")", 1)
		resolved, err := cp.evaluator.EvaluateSystem(t.Context(), designeval.SystemSnapshot{
			Authored: chosen, Manifests: manifests,
		})
		require.NoError(t, err)
		require.NotEqual(t, designeval.OutcomeFailed, resolved.Outcome, "%+v", resolved.Diagnostics)
		_, err = cp.resolveProposalServices(t.Context(), repo, "", ambiguous, chosen, resolved)
		require.NoError(t, err)
		assert.Equal(t, second, resolved.ServiceLocations["alpha"].Command)
		readiness = computeStudioAgreementReadiness(storedRevision{systemEval: resolved},
			revisionDecisionAssessment{}, nil, nil, storyRefreshStateSucceeded, resolved.Diagnostics, "", nil)
		assert.Equal(t, "ready", readiness.State)
	})
	_, err = cp.resolveProposalServices(t.Context(), repo, "", project, files, evaluated)
	require.NoError(t, err)
	require.Contains(t, evaluated.ServiceLocations, "alpha")
	require.Contains(t, evaluated.ServiceLocations, "beta")
	files["go.sum"] = string(sums)
	card := confirmStudioChange(t, cp, "chg-adopted", project, files, module, evaluated.DesignDeps, evaluated)
	t.Run("moving the agreed command requires a revised proposal", func(t *testing.T) {
		const replacement = "services/alpha-api/cmd/alternate/main.go"
		moved := commitStudioMutation(t, repo, project, "moved-command", map[string]string{
			command:     "package main\n\nfunc main() {}\n",
			replacement: mainSource,
		})
		revision, found, err := loadChange(t, cp, card.ChangeID).revisionAt(card.RequestRevision)
		require.NoError(t, err)
		require.True(t, found)
		commit, _, err := cp.synthesizeBuildTargetBase(t.Context(), revision, testSourceStoredEvaluator,
			repo, "", moved, 1, 0, buildFile{})
		assert.Empty(t, commit)
		assert.ErrorContains(t, err, "service locations changed")
	})

	user := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})
	_, err = cp.AddToBuild(user, &genhighbay.AddToBuildPayload{
		Agreements: []*genhighbay.BuildAgreement{{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision}},
		Base:       genhighbay.NewActiveBuildStateNoOpenBuild(&genhighbay.ActiveBuildStateBranchNoOpenBuild{}),
	})
	require.NoError(t, err)
	var setup genhighbay.BuildSetupState
	require.Eventually(t, func() bool {
		build, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: card.ChangeID})
		if err != nil {
			return false
		}
		started, ok := build.Build.AsStarted()
		if !ok || started.TargetProgress == nil {
			return false
		}
		setup = started.TargetProgress.Setup.Progress
		return setup.Kind() == genhighbay.BuildSetupStateKindReady || setup.Kind() == genhighbay.BuildSetupStateKindStopped
	}, 90*time.Second, 100*time.Millisecond)
	if stopped, ok := setup.AsStopped(); ok {
		t.Fatalf("build setup stopped: %+v", stopped)
	}
	builder := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "builder", Kind: CallerBuilder})
	assignment, err := getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	require.NotNil(t, assignment.ImplementationDir)
	assert.Equal(t, "services/alpha-api", *assignment.ImplementationDir)
	require.NotNil(t, assignment.WritableCommandDir)
	assert.Equal(t, "services/alpha-api/cmd/run", *assignment.WritableCommandDir)
	got, err := os.ReadFile(filepath.Join(assignment.WorkingFolder, filepath.FromSlash(command)))
	require.NoError(t, err)
	assert.Equal(t, mainSource, string(got))
	_, err = os.Stat(filepath.Join(assignment.WorkingFolder, "services/alpha/cmd/alpha/main.go"))
	assert.True(t, os.IsNotExist(err))

	t.Run("dependency changes keep the saved composition", func(t *testing.T) {
		saved := mustOpenBuildFile(t, cp)
		base := saved.CurrentBaseCommit()
		mod, found, err := readGitBlob(t.Context(), repo, base, "go.mod")
		require.NoError(t, err)
		require.True(t, found)
		sum, found, err := readGitBlob(t.Context(), repo, base, "go.sum")
		require.NoError(t, err)
		require.True(t, found)
		changed, err := cp.verifyBaseManifestInvariants(t.Context(), repo, "", base, saved,
			map[string]string{
				"go.mod": string(mod) + "\nrequire golang.org/x/time v0.16.0\n",
				"go.sum": string(sum) +
					"golang.org/x/time v0.16.0 h1:vMb6ptszcQMkcwiRTAuNNU50gom6++Q/6gY2hDM6VDE=\n" +
					"golang.org/x/time v0.16.0/go.mod h1:rVKOqvZeKvrDKTQiAHJ7wmwP0RzleSphoEA9RcdLA0s=\n",
			},
		)
		require.NoError(t, err)
		assert.Equal(t, []string{"go.mod", "go.sum"}, changed)
	})
}

// TestSavedBuildRebuildsOlderServiceInventory proves a ready build with an
// earlier inventory starts a new target from the exact prior inputs.
func TestSavedBuildRebuildsOlderServiceInventory(t *testing.T) {
	cp := newBuildControlPlane(t, Options{})
	card := buildableChange(t, cp, "repair")
	saved := numberedTargetFixture(t, cp, card, 1)
	old := writeAssignmentInventoryFixture(t, cp, saved.Base,
		`{"shop":{"service_package":"gen/shop","generated":[],"clients":[]}}`)
	saved.BaseCommits[0], saved.Targets[0].BaseCommit = old, old
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})

	migrated, err := cp.queueServiceLocationRebuild(saved)
	require.NoError(t, err)
	require.Len(t, migrated.PendingTargets, 1)
	target := migrated.PendingTargets[0]
	assert.Equal(t, saved.Targets[0].ID, target.PredecessorID)
	assert.Equal(t, buildTargetRebuild, target.Cause)
	assert.Equal(t, saved.Targets[0].ProjectCommit, target.ProjectCommit)
	assert.Equal(t, saved.Targets[0].Agreements, target.Agreements)
	assert.Equal(t, saved.Targets[0].DesignCommit, target.DesignCommit)
	assert.Equal(t, old, migrated.CurrentBaseCommit())
	assert.Equal(t, "preparing", migrated.TargetSetup.State)
	assert.Equal(t, migrated.PendingTargets, mustOpenBuildFile(t, cp).PendingTargets)
}

// writeAssignmentInventoryFixture keeps the original project checkout at the
// source commit and creates a separate build base with the selected inventory.
func writeAssignmentInventoryFixture(t *testing.T, cp *ControlPlane, base, inventory string) string {
	t.Helper()
	repo := cp.currentWorkspaceDir()
	scratch := t.TempDir()
	tree := filepath.Join(scratch, "tree")
	require.NoError(t, os.Mkdir(tree, 0o700))
	require.NoError(t, exportCommitToDir(t.Context(), repo, base, filepath.Join(scratch, "read.index"), tree))
	require.NoError(t, os.MkdirAll(filepath.Join(tree, "gen"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(tree, importguard.InventoryPath), []byte(inventory), 0o600))
	commit, err := commitStagedModuleTree(t.Context(), repo, "", base, tree,
		filepath.Join(scratch, "base.index"), "Create Build inventory fixture")
	require.NoError(t, err)
	return commit
}
