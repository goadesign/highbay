// This journey checks that Build hands a Builder the existing service
// directory and keeps the adopted repository's entrypoint.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"go/format"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/genpublish"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/procgroup"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/goadesign/highbay/verify/candidate"
	"github.com/goadesign/highbay/verify/suite"
)

// TestBuildAdoptedMissingServiceReasonKeepsRecovery exercises the saved reason
// when the Architect needs to recover many removed existing services.
func TestBuildAdoptedMissingServiceReasonKeepsRecovery(t *testing.T) {
	var missing []string
	for i := range 30 {
		missing = append(missing, fmt.Sprintf("scheduled_report_processing_worker_%02d", i))
	}
	err := missingAgreedServicesError(nil, missing)
	require.Error(t, err)
	reason := boundedBuildReason(err.Error())
	assert.Contains(t, reason, "missing agreed code for existing services (30 affected)")
	assert.Contains(t, reason, "update the draft, refresh the design and propose a revision before building")
	assert.Contains(t, reason, missing[0])
	assert.NoError(t, missingAgreedServicesError(missing, missing))
}

const shopInventoryFixture = `{"shop":{"service_package":"gen/shop","composition":"highbay",
	"implementation_dir":"services/shop","command_dir":"services/shop/cmd/shop","generated":[],"clients":[]}}`

const adoptedCommand = "services/alpha-api/cmd/run/main.go"

// adoptedFixtureModule is the original module path in the shared Studio fixture.
const adoptedFixtureModule = "example.com/studiobuild"

// adoptedDependencies is a project-owned file with its original generation header.
const adoptedDependencies = "services/alpha-api/dependencies_gen.go"

const adoptedMain = `package main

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

// TestCommittedServicePackagesKeepThePublishedBytes checks that Git checkout
// attributes do not change the command contents used to recognize ownership.
func TestCommittedServicePackagesKeepThePublishedBytes(t *testing.T) {
	repo := t.TempDir()
	const command = "services/orders/cmd/orders/main.go"
	writeWorkspaceFiles(t, repo, map[string]string{
		"go.mod":         "module example.com/orders\n\ngo 1.27.3\n",
		".gitattributes": command + " text eol=crlf\n",
	})
	root, err := os.OpenRoot(repo)
	require.NoError(t, err)
	_, publishErr := genpublish.Publish(t.Context(), root, map[string][]byte{
		command:                               []byte("package main\n\nfunc main() {}\n"),
		"services/orders/dependencies_gen.go": []byte("package orders\n"),
		importguard.InventoryPath: []byte(`{"orders":{
			"service_package":"gen/orders","composition":"highbay",
			"implementation_dir":"services/orders","command_dir":"services/orders/cmd/orders",
			"generated":[],"clients":[]
		}}`),
	})
	require.NoError(t, root.Close())
	require.NoError(t, publishErr)
	require.NoError(t, initCommittedFixtureGit(repo))
	commit := productionBuildGit(t, repo, "rev-parse", "HEAD")
	cp := newControlPlane(t, Options{WorkspaceDir: repo})
	// The new design replaces Orders. The pinned publication still tells
	// Highbay who owns the repository's command.
	contracts := map[string]string{"refunds": "example.com/orders/gen/refunds"}
	project, err := cp.readCommittedServicePackages(t.Context(), repo, "", commit, "design",
		&designeval.SystemEvaluation{ServicePackages: contracts})
	require.NoError(t, err)
	assert.True(t, project.Managed["orders"])
	locations, _, issues := designeval.ResolveProjectServiceLocations(contracts, project)
	assert.Empty(t, issues)
	assert.Equal(t, importguard.HighbayServiceLocation("refunds"), locations["refunds"])

	staged := t.TempDir()
	require.NoError(t, exportCommitToDir(t.Context(), repo, commit, staged))
	stageRoot, err := os.OpenRoot(staged)
	require.NoError(t, err)
	defer func() { assert.NoError(t, stageRoot.Close()) }()
	managed, _, err := genpublish.ServiceOwnership(stageRoot)
	require.NoError(t, err)
	assert.True(t, managed["orders"], "Build must preserve the same committed digests as proposal evaluation")
}

// TestBuildAdoptedAgentWorkerKeepsItsCommand follows a worker-only service through
// the pinned proposal read and real contract generation.
func TestBuildAdoptedAgentWorkerKeepsItsCommand(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the staged Go generator")
	}
	repo := t.TempDir()
	const worker = "cmd/report-worker"
	const implementation = "services/reports"
	const ledgerCommand = "cmd/ledger"
	const ledgerImplementation = "services/ledger"
	authored := map[string]string{
		"design/design.go": `package design
import (
	_ "example.com/studiobuild/diagram/model"
	. "goa.design/goa/v3/dsl"
)
var _ = API("reports", func() {})
`,
		"services/reports/design/design.go": `package design
import (
	ai "goa.design/goa-ai/dsl"
	. "goa.design/goa/v3/dsl"
)
var Reports = Service("reports", func() {
	ai.Agent("summarizer", "Summarizes reports", func() {})
})
`,
		"services/ledger/design/design.go": `package design
import . "goa.design/goa/v3/dsl"
var Ledger = Service("ledger", func() { Method("ping", func() {}) })
`,
		"diagram/model/model.go": `package model
import (
	ledger "example.com/studiobuild/services/ledger/design"
	reports "example.com/studiobuild/services/reports/design"
	. "goa.design/model/dsl"
)
var _ = Design("Reports", "Report worker.", func() {
	SoftwareSystem("Reports", "Publishes summaries.", func() {
		Key("reports_system")
		Container(reports.Reports, "Summarizes reports.", func() {
			Key("reports")
			Prop("implementationPackage", "services/reports")
			Prop("commandPackage", "cmd/report-worker")
		})
		Container(ledger.Ledger, "Records ledger entries.", func() {
			Key("ledger")
			Prop("implementationPackage", "services/ledger")
			Prop("commandPackage", "cmd/ledger")
		})
	})
})
`,
		"docs/design/index.md": "# Reports\n\n@service:reports summarizes reports.\n@service:ledger records entries.\n",
	}
	files := testmodule.Module(t, "example.com/studiobuild", "", authored)
	manifests := map[string]string{"go.mod": files["go.mod"], "go.sum": files["go.sum"]}
	files[worker+"/main.go"] = `package main
import (
	"example.com/studiobuild/gen/reports/agents/summarizer"
	"example.com/studiobuild/services/reports/jobs"
)
func main() { jobs.Prepare(summarizer.Definition()) }
`
	files[implementation+"/jobs/jobs.go"] = "package jobs\n\nfunc Prepare[T any](_ T) {}\n"
	files[ledgerImplementation+"/ledger.go"] = `package ledger
import (
	"context"
	"example.com/studiobuild/gen/ledger"
)
type Service struct{}
func (Service) Ping(context.Context) error { return nil }
var _ ledger.Service = Service{}
`
	files[ledgerCommand+"/main.go"] = `package main
import (
	"example.com/studiobuild/gen/ledger"
	impl "example.com/studiobuild/services/ledger"
)
func main() { var _ ledger.Service = impl.Service{} }
`
	files["eval/go.mod"] = "module example.com/studiobuild/eval\n\ngo 1.27.3\n"
	// Another command keeps the project populated after removing both services.
	files["cmd/status/main.go"] = "package main\n\nfunc main() {}\n"
	writeWorkspaceFiles(t, repo, files)
	require.NoError(t, initCommittedFixtureGit(repo))
	commit := productionBuildGit(t, repo, "rev-parse", "HEAD")
	cp := newControlPlane(t, Options{WorkspaceDir: repo, BuildCacheDir: testmodule.CompilerCache(t)})
	evaluated, err := cp.evaluator.EvaluateSystem(t.Context(), designeval.SystemSnapshot{
		Authored: authored, Manifests: manifests,
	})
	require.NoError(t, err)
	require.NoError(t, cp.resolveProposalServices(t.Context(), repo, "", commit, "design", evaluated))
	want := importguard.ServiceLocation{
		Composition: importguard.ProjectComposition, Implementation: implementation, Command: worker,
	}
	assert.Equal(t, want, evaluated.ServiceLocations["reports"], "%+v", evaluated.Diagnostics)
	assert.Equal(t, ledgerCommand, evaluated.ServiceLocations["ledger"].Command)
	assert.Empty(t, evaluated.NewServiceCode)

	root, err := os.OpenRoot(repo)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, root.Close()) })
	snapshot, err := designeval.ReadModuleSnapshotFromRoot(t.Context(), repo, root)
	require.NoError(t, err)
	generated, err := cp.evaluator.GenerateRepository(t.Context(), root, designeval.ModuleSnapshot{
		Files: snapshot, Source: designeval.SourceFromRoot(root),
	}, "design")
	require.NoError(t, err)
	inventory, err := importguard.ParseInventory(generated[importguard.InventoryPath])
	require.NoError(t, err)
	assert.Equal(t, want, inventory.Locations()["reports"])
	assert.Contains(t, generated, "gen/reports/agents/summarizer/agent.go")
	assert.NotContains(t, generated, worker+"/main.go")

	t.Run("generated sources cannot establish worker ownership in Studio", func(t *testing.T) {
		generatedOnly := commitStudioMutation(t, repo, commit, "generated-jobs", map[string]string{
			implementation + "/jobs/jobs.go": "// Code generated by a tool; DO NOT EDIT.\n\npackage jobs\n\nfunc Prepare[T any](_ T) {}\n",
		})
		unresolved := *evaluated
		unresolved.Diagnostics = slices.Clone(evaluated.Diagnostics)
		require.NoError(t, cp.resolveProposalServices(t.Context(), repo, "", generatedOnly, "design", &unresolved))
		assert.NotContains(t, unresolved.ServiceLocations, "reports")
		assert.Contains(t, unresolved.ServiceLocations, "ledger")
		assert.True(t, slices.ContainsFunc(unresolved.Diagnostics, func(diagnostic *genhighbay.StudioDesignDiagnostic) bool {
			return diagnostic.Code == "service_location" && derefStr(diagnostic.TargetKey) == "reports" &&
				strings.Contains(diagnostic.Message, "must directly import an authored Go package")
		}))
	})

	t.Run("Build rejects replacing existing services with new code", func(t *testing.T) {
		saved := maps.Clone(authored)
		maps.Copy(saved, manifests)
		design, err := cp.cards.prepareDesignCommit(t.Context(), saved, "design")
		require.NoError(t, err)
		revision := storedRevision{
			designCommit: design.commit,
			designDeps:   evaluated.DesignDeps,
			systemEval:   evaluated,
			madeFrom:     &madeFromSnapshot{ProjectCommit: commit},
		}
		moved := commit
		for _, removed := range []struct{ branch, file string }{
			{"remove-worker-main", worker + "/main.go"},
			{"remove-worker-code", implementation + "/jobs/jobs.go"},
			{"remove-ledger-main", ledgerCommand + "/main.go"},
			{"remove-ledger-code", ledgerImplementation + "/ledger.go"},
		} {
			moved = commitStudioDeletion(t, repo, moved, removed.branch, removed.file)
		}
		_, _, err = cp.synthesizeBuildTargetBase(t.Context(), revision, testSourceWrittenSuite,
			repo, "", buildTarget{ProjectCommit: moved}, 1, 1, buildFile{})
		require.ErrorContains(t, err, "missing agreed code")
		assert.ErrorContains(t, err, "ledger")
		assert.ErrorContains(t, err, "reports")
	})
}

// adoptedStudioBuildProject commits a C4 design and its existing application
// before the Architect proposes a change. Verification already has a suite.
func adoptedStudioBuildProject(t *testing.T, modulePath string, configure ...func(*Options)) (
	string, *ControlPlane, map[string]string, map[string]string, string,
) {
	t.Helper()
	if testing.Short() {
		t.Skip("runs the staged Go generator")
	}
	repo, _, cp := newStudioBuildHarness(t, func(opts *Options) {
		opts.BuildCacheDir = testmodule.CompilerCache(t)
		opts.Verification = &VerificationConfig{RunsDir: t.TempDir()}
		for _, set := range configure {
			set(opts)
		}
	})
	cp.studioGenerate = nil
	files := studioTwoServiceFiles()
	module, _ := studioManifests(t)
	data := files["services/alpha/design/design.go"]
	delete(files, "services/alpha/design/design.go")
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
	manifests := map[string]string{
		"go.mod": strings.ReplaceAll(module, adoptedFixtureModule, modulePath),
		"go.sum": string(sums),
	}

	baseline := maps.Clone(files)
	baseline["gen/alpha/assets/labels"] = "project labels\n"
	baseline[adoptedCommand] = adoptedMain
	baseline[adoptedDependencies] = "// Code generated by highbay; DO NOT EDIT.\npackage alpha\n"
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
	for name, source := range files {
		files[name] = strings.ReplaceAll(source, adoptedFixtureModule, modulePath)
	}
	for name, source := range baseline {
		baseline[name] = strings.ReplaceAll(source, adoptedFixtureModule, modulePath)
	}
	baseline["go.mod"] = manifests["go.mod"]
	for name, content := range baseline {
		full := filepath.Join(repo, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o700))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
	}
	root, err := os.OpenRoot(repo)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, root.Close()) })
	moduleFiles, err := designeval.ReadModuleSnapshotFromRoot(t.Context(), repo, root)
	require.NoError(t, err)
	generated, err := cp.evaluator.GenerateRepository(t.Context(), root,
		designeval.ModuleSnapshot{Files: moduleFiles, Source: designeval.SourceFromRoot(root)}, "design")
	require.NoError(t, err)
	_, err = genpublish.Publish(t.Context(), root, generated)
	require.NoError(t, err)
	paths := slices.Sorted(maps.Keys(baseline))
	paths = append(paths, "gen", "diagram/design.json")
	productionBuildGit(t, repo, append([]string{"add", "--"}, paths...)...)
	productionBuildGit(t, repo, "commit", "-m", "Adopt the running service")
	project := productionBuildGit(t, repo, "rev-parse", "HEAD")
	return repo, cp, files, manifests, project
}

// TestAdoptionSeedsTestModuleBeforeFirstBuild follows a browser brief for an
// existing Goa package through the draft, Agreement, Build and Tester delivery.
func TestAdoptionSeedsTestModuleBeforeFirstBuild(t *testing.T) {
	t.Parallel()
	checkGo := newFakeCheckGo(t)
	runtimeVersion, err := testmodule.AdoptedSuiteRuntimeVersion(filepath.Join("..", ".."))
	require.NoError(t, err)

	const modulePath = "example.com/my-service"
	type afterInspectionKey struct{}
	repo, cp, files, _, _ := adoptedStudioBuildProject(t, modulePath, func(opts *Options) {
		opts.CheckHelper = checkGo.checkHelper(t)
		opts.Verification = nil
		opts.ObserveWorkspace = func(ctx context.Context, dir string) (WorkspaceObservation, error) {
			observation, err := ObserveLocalWorkspace(ctx, dir)
			if edit, ok := ctx.Value(afterInspectionKey{}).(func()); err == nil && ok {
				edit()
			}
			return observation, err
		}
		opts.HighbayVersion = runtimeVersion
	})
	const entryDir = "api/public"
	const entry = entryDir + "/design.go"
	const assetSource = entryDir + "/asset.go"
	const assetFile = entryDir + "/limits.txt"
	const approvedAsset = "Approved refund limits.\n"
	require.NoError(t, os.MkdirAll(filepath.Join(repo, entryDir), 0o700))
	productionBuildGit(t, repo, "mv", "--", "design/design.go", entry)
	productionBuildGit(t, repo, "rm", "-r", "--", "eval")
	writeWorkspaceFiles(t, repo, map[string]string{
		assetSource: "package design\n\nimport _ \"embed\"\n\n//go:embed limits.txt\nvar refundLimits string\n",
		assetFile:   approvedAsset,
	})
	productionBuildGit(t, repo, "add", "--", assetSource, assetFile)
	productionBuildGit(t, repo, "commit", "-m", "Keep the public API without a test module")
	base := productionBuildGit(t, repo, "rev-parse", "HEAD")
	branch := productionBuildGit(t, repo, "symbolic-ref", "--short", "HEAD")
	user := asCaller(studioOwner, CallerUser)
	guide := asCaller(studioOwner, CallerGuide)
	tester := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "tester", Kind: CallerTestWriter})

	brief, err := cp.StartRepositoryBrief(user, &genhighbay.StartRepositoryBriefPayload{
		Progress:      "start",
		SubmissionKey: "7d6baf82-52cf-433c-afe4-3ccc7c0562e5",
		Brief:         "Describe where the service reports accepted pings.",
		Attachments:   []*genhighbay.TeamMessageAttachment{},
		Commit:        genhighbay.RepositoryCommit(base),
		Strategy:      new(genhighbay.RepositoryStrategy("adopt_with_request")),
	})
	require.NoError(t, err)
	require.EventuallyWithT(t, func(probe *assert.CollectT) {
		workspace, err := cp.GetWorkspace(user)
		if assert.NoError(probe, err) && assert.NotNil(probe, workspace.Adoption) {
			assert.Equal(probe, "send_request", string(workspace.Adoption.NextAction))
		}
	}, 60*time.Second, 100*time.Millisecond)
	_, err = cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: brief.ChangeID})
	require.NoError(t, err)

	// A different checkout cannot supply the package to the approved Start.
	productionBuildGit(t, repo, "switch", "-c", "move-api-after-start")
	const movedDir = "api/moved"
	require.NoError(t, os.MkdirAll(filepath.Join(repo, movedDir), 0o700))
	productionBuildGit(t, repo, "mv", "--", entry, movedDir+"/design.go")
	productionBuildGit(t, repo, "commit", "-m", "Move the API after Start")
	_, err = cp.RefreshStory(guide)
	assertRefusalSays(t, err, "unprocessable",
		"its project checks have not passed. Call get_brief for the change you are designing")
	assert.NoDirExists(t, filepath.Join(repo, draftFolderName))
	productionBuildGit(t, repo, "switch", branch)

	const occupied = "eval/README.md"
	writeWorkspaceFiles(t, repo, map[string]string{occupied: "This package belongs to the project."})
	_, err = cp.UpdateDraft(guide)
	assertRefusalSays(t, err, "unprocessable", "Move that path aside and commit the change")
	preserved, err := os.ReadFile(filepath.Join(repo, occupied))
	require.NoError(t, err)
	assert.Equal(t, "This package belongs to the project.", string(preserved))
	require.NoError(t, os.Remove(filepath.Join(repo, occupied)))
	require.NoError(t, os.Remove(filepath.Join(repo, "eval")))

	// Working-copy changes made after readiness is read cannot enter the draft.
	approvedGo, err := os.ReadFile(filepath.Join(repo, entry))
	require.NoError(t, err)
	approvedMod, err := os.ReadFile(filepath.Join(repo, "go.mod"))
	require.NoError(t, err)
	editedAfterInspection := false
	capture := context.WithValue(guide, afterInspectionKey{}, func() {
		editedAfterInspection = true
		writeWorkspaceFiles(t, repo, map[string]string{
			entry:     string(approvedGo) + "\nconst workingCopyOnly = true\n",
			"go.mod":  string(approvedMod) + "\n// Local dependency changes\n",
			assetFile: "Uncommitted refund limits.\n",
		})
	})
	draft, err := cp.UpdateDraft(capture)
	require.NoError(t, err)
	require.True(t, editedAfterInspection, "the working files changed after Discover read the checkout")
	draftGo, err := os.ReadFile(filepath.Join(draft.DraftFolder, entry))
	require.NoError(t, err)
	require.NotContains(t, string(draftGo), "workingCopyOnly")
	draftMod, err := os.ReadFile(filepath.Join(draft.DraftFolder, "go.mod"))
	require.NoError(t, err)
	require.Equal(t, approvedMod, draftMod)
	draftAsset, err := os.ReadFile(filepath.Join(draft.DraftFolder, assetFile))
	require.NoError(t, err)
	require.Equal(t, approvedAsset, string(draftAsset))
	writeWorkspaceFiles(t, repo, map[string]string{
		entry: string(approvedGo), "go.mod": string(approvedMod), assetFile: approvedAsset,
	})
	assert.NoFileExists(t, filepath.Join(draft.DraftFolder, "services/alpha-api/service.go"))
	seedModule, err := os.ReadFile(filepath.Join(draft.DraftFolder, "eval", "go.mod"))
	require.NoError(t, err)
	assert.Contains(t, string(seedModule), "module "+modulePath+"/eval")
	assert.Contains(t, string(seedModule), "github.com/goadesign/highbay "+runtimeVersion)
	seedDesign, err := os.ReadFile(filepath.Join(draft.DraftFolder, "eval", "design", "design.go"))
	require.NoError(t, err)
	assert.Contains(t, string(seedDesign), `_ "`+modulePath+"/"+entryDir+`"`)
	assert.NoDirExists(t, filepath.Join(repo, "eval"))
	assert.Equal(t, base, productionBuildGit(t, repo, "rev-parse", "HEAD"))
	const spec = "docs/design/alpha.md"
	const model = "diagram/model/model.go"
	// The project commit has no regions.txt, so test generation must read the
	// draft's own embedded files.
	writeWorkspaceFiles(t, draft.DraftFolder, map[string]string{
		spec:                      files[spec] + "\nThe dashboard reports accepted pings.\n",
		model:                     studioModelWithContext(t, files[model]),
		assetSource:               "package design\n\nimport \"embed\"\n\n//go:embed limits.txt regions.txt\nvar refundFiles embed.FS\n",
		entryDir + "/regions.txt": "Refund regions.\n",
	})

	refresh, err := cp.RefreshStory(guide)
	require.NoError(t, err)
	if refresh.State == "running" {
		require.EventuallyWithT(t, func(probe *assert.CollectT) {
			var readErr error
			refresh, readErr = cp.GetStoryRefresh(guide)
			if assert.NoError(probe, readErr) {
				assert.NotEqual(probe, "running", refresh.State)
			}
		}, 90*time.Second, 100*time.Millisecond)
	}
	require.Equal(t, "succeeded", refresh.State, "%s %+v", derefStr(refresh.Diagnostic), refresh.Diagnostics)
	proposed, err := testchange.OpenedDesignCard(cp.ProposeChange(guide, &genhighbay.ProposeChangePayload{
		ChangeID: brief.ChangeID, StoryRefreshOpID: refresh.OpID,
		Analysis: &genhighbay.CP1Analysis{
			Summary:            "Describe how the dashboard reports accepted pings.",
			Ambiguities:        []*genhighbay.CP1AnalysisAmbiguity{},
			Examples:           []*genhighbay.CP1AnalysisExample{},
			PreservedBehaviors: []string{},
		},
	}))
	require.NoError(t, err)
	studio, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &proposed.ChangeID, RequestRevision: &proposed.RequestRevision,
	})
	require.NoError(t, err)
	require.NotNil(t, studio.ProposalArchitecture)
	assert.EqualValues(t, "missing", studio.ProposalArchitecture.Original.SystemContext)
	assert.EqualValues(t, "present", studio.ProposalArchitecture.Original.Services)
	assert.EqualValues(t, "present", studio.ProposalArchitecture.Proposed.SystemContext)
	assert.Equal(t, []string{"context"}, studio.ProposalArchitecture.SystemContextViewKeys)
	assert.Equal(t, []string{"containers"}, studio.ProposalArchitecture.ServicesViewKeys)
	checked, known := studio.ProposalArchitecture.InheritedImports.AsChecked()
	require.True(t, known)
	assert.Zero(t, checked.Occurrences)
	assert.Contains(t, studio.Agreement.Blockers, &genhighbay.StudioAgreementBlocker{
		Kind: "architecture_choice", Message: "Choose whether to include the architecture with this request.",
	})
	workspace, err := cp.GetWorkspace(user)
	require.NoError(t, err)
	assert.False(t, slices.ContainsFunc(workspace.ReadyProposals, func(item *genhighbay.WorkspaceProposal) bool {
		return item.ChangeID == proposed.ChangeID
	}), "Work does not mark a proposal ready before the architecture choice")
	assert.True(t, slices.ContainsFunc(workspace.Waiting, func(item *genhighbay.WorkspaceAttention) bool {
		waiting, ok := item.Request.AsProposal()
		return ok && waiting.ChangeID == proposed.ChangeID && waiting.RequestRevision == proposed.RequestRevision
	}), "Work opens the exact proposal for the architecture decision")
	_, err = submitDesignReviewFixture(t, cp, asCaller(studioOwner, CallerSkeptic), &genhighbay.SubmitDesignReviewPayload{
		ChangeID: proposed.ChangeID, ReviewedRevision: proposed.RequestRevision,
		Findings: []*genhighbay.ReportedSkepticFinding{},
		Rechecks: []*genhighbay.ReportedSkepticRecheck{},
	})
	require.NoError(t, err)
	require.Empty(t, proposed.Examples, "this proposal's examples are on its Story flows")
	handler := NewHTTPHandler(cp, fixtureCredentials(map[string]Principal{
		"user": {ID: studioOwner, CallerID: "browser", Kind: CallerUser},
	}))
	agree := func(explicitChoice string) *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{"change_id":%q,"request_revision":%q,"reviewed_predecessors":[],"reviewed_choices":[],"reviewed_removals":[],"answers":{},"examples":[]%s}`,
			proposed.ChangeID, proposed.RequestRevision, explicitChoice)
		request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/changes/confirm", strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer user")
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set(BrowserBuildHeader, ViewsPageScriptSHA256)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	withoutChoice := agree("")
	require.Equal(t, http.StatusUnprocessableEntity, withoutChoice.Code, withoutChoice.Body.String())
	assert.Contains(t, withoutChoice.Body.String(), "include the architecture with this request")
	withChoice := agree(`,"keep_architecture":{}`)
	require.Equal(t, http.StatusOK, withChoice.Code, withChoice.Body.String())
	agreed := mustGetChange(t, cp, user, proposed.ChangeID)
	assert.Equal(t, StatusConfirmed, agreed.Status)
	assert.NoDirExists(t, filepath.Join(repo, "eval"))
	// The first Build uses the saved seed even after the draft is edited again.
	writeWorkspaceFiles(t, draft.DraftFolder, map[string]string{"eval/go.mod": "not the agreed module"})
	_, err = cp.AddToBuild(user, &genhighbay.AddToBuildPayload{
		Agreements: []*genhighbay.BuildAgreement{{ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision}},
		Base:       genhighbay.NewActiveBuildStateNoOpenBuild(&genhighbay.ActiveBuildStateBranchNoOpenBuild{}),
	})
	require.NoError(t, err)
	var setupState genhighbay.BuildSetupState
	require.Eventually(t, func() bool {
		view, err := cp.GetBuild(user, &genhighbay.GetBuildPayload{ChangeID: agreed.ChangeID})
		if err != nil {
			return false
		}
		started, ok := view.Build.AsStarted()
		if !ok || started.TargetProgress == nil {
			return false
		}
		setupState = started.TargetProgress.Setup.Progress
		return setupState.Kind() == genhighbay.BuildSetupStateKindReady ||
			setupState.Kind() == genhighbay.BuildSetupStateKindStopped
	}, 90*time.Second, 100*time.Millisecond)
	stopped, _ := setupState.AsStopped()
	require.Equal(t, genhighbay.BuildSetupStateKindReady, setupState.Kind(), "Build setup stopped: %+v", stopped)
	outcome, err := cp.GetTestWriterAssignment(tester)
	require.NoError(t, err)
	startup, ok := outcome.Work.AsStartup()
	require.True(t, ok, "Tester got %s", outcome.Work.Kind())
	assert.Equal(t, "services/alpha-api/cmd/run", startup.Commands["alpha"])
	_, found, err := readGitBlob(t.Context(), repo, startup.SourceCommit, entry)
	require.NoError(t, err)
	assert.True(t, found, "the Build base includes the selected Goa entry")
	asset, found, err := readGitBlob(t.Context(), repo, startup.SourceCommit, assetFile)
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, approvedAsset, string(asset))
	published, found, err := readGitBlob(t.Context(), repo, startup.SourceCommit, "eval/go.mod")
	require.NoError(t, err)
	require.True(t, found)
	saved := loadChange(t, cp, agreed.ChangeID)
	resolved, err := cp.cards.readDraftSuiteCommit(t.Context(), saved.designCommit)
	require.NoError(t, err)
	assert.Equal(t, resolved["eval/go.mod"], string(published))
	assert.Contains(t, string(published), "module "+modulePath+"/eval")
	assert.Contains(t, string(published), "github.com/goadesign/highbay "+runtimeVersion)
	assert.NoDirExists(t, filepath.Join(repo, "eval"))
	assertDrawingReviewStopsOnVersions(t, cp, repo, base, saved)
	assertProposalNamesTestModuleProblem(t, cp, repo, base, saved)

	// Submitting the startup proposal releases the ordinary test assignment
	// while the owner reviews the setup. Preparation must use the same base.
	setup := suite.LaunchSetup{Services: make(map[string]suite.ServiceLaunch, len(startup.Commands))}
	for service, command := range startup.Commands {
		address := suite.LaunchEndpoint{
			Service: service, Listener: suite.HTTPListener, Format: suite.EndpointAddress,
		}
		setup.Services[service] = suite.ServiceLaunch{
			Env:       map[string]suite.LaunchValue{"HTTP_ADDR": {{Endpoint: &address}}},
			Listeners: []suite.ListenerKind{suite.HTTPListener},
			Readiness: suite.LaunchReadiness{Listener: suite.HTTPListener, Probe: suite.ProbeTCP},
			Sources:   []suite.StartupCitation{{File: path.Join(command, "main.go"), Section: "main"}},
		}
	}
	_, err = cp.ProposeServiceStartup(tester, &genhighbay.ProposeServiceStartupPayload{
		TargetID: startup.TargetID, Setup: launchSetupResult(setup),
	})
	require.NoError(t, err)
	after, err := cp.GetTestWriterAssignment(tester)
	require.NoError(t, err)
	assigned, ok := after.Work.AsAssigned()
	require.True(t, ok, "Tester got %s after proposing startup: %v", after.Work.Kind(), mustOpenBuildFile(t, cp).TestWriter.Findings)
	assert.FileExists(t, filepath.Join(assigned.Assignment.WorkingFolder, "eval", "design", "story_tests.go"))
	const command = "./gen/cmd/highbay-evals"
	commandFile := path.Join("eval", command, "main.go")
	assert.FileExists(t, filepath.Join(assigned.Assignment.WorkingFolder, filepath.FromSlash(commandFile)))
	load := exec.CommandContext(t.Context(), "go", "list", "-mod=readonly", "-deps", command)
	load.Dir = filepath.Join(assigned.Assignment.WorkingFolder, "eval")
	load.Env = designeval.GoEnv()
	loaded, err := load.CombinedOutput()
	require.NoError(t, err, "the delivered test module must load its generated command unedited: %s", loaded)
	productionBuildGit(t, assigned.Assignment.WorkingFolder, "add", "-f", "--", commandFile)
	productionBuildGit(t, assigned.Assignment.WorkingFolder, "commit", "-m", "Record the generated suite command")
	testsCommit := productionBuildGit(t, assigned.Assignment.WorkingFolder, "rev-parse", "HEAD")
	plan, err := cp.writtenTestPlanAt(t.Context(), startup.SourceCommit, testsCommit, startup.SourceCommit, testWriterActs)
	require.NoError(t, err)
	assert.Equal(t, command, plan.SuiteCommand)
	assert.Equal(t, "./services/alpha-api/cmd/run", plan.Binaries["alpha"])
}

// Build saves one bounded reason even when several services need a decision.
func TestBuildLocationError(t *testing.T) {
	issues := map[string]error{"alpha": errors.New("choose the alpha command")}
	assert.ErrorContains(t, buildLocationError(issues), "choose the alpha command")

	for _, key := range []string{"beta", "gamma", "zeta"} {
		issues[key] = errors.New(key + strings.Repeat(" matching command and implementation,", 12))
	}
	reason := boundedBuildReason(buildLocationError(issues).Error())
	assert.Contains(t, reason, "alpha, beta, gamma, zeta")
	assert.Contains(t, reason, "update the draft, refresh the design and propose a revision")
}

// TestBuildAdoptedServiceKeepsExistingMain runs real contract generation and
// Build. Verification is configured so this test stops at Builder delivery.
func TestBuildAdoptedServiceKeepsExistingMain(t *testing.T) {
	repo, cp, files, manifests, project := adoptedStudioBuildProject(t, adoptedFixtureModule)
	files["docs/design/alpha.md"] += "\nReport an accepted ping in the service dashboard.\n"
	// The project already works with a Golden Path layout. Build must use
	// the linked model at the alternate source path in the approved draft.
	const model = "design/architecture/model.go"
	files[model] = files["diagram/model/model.go"]
	delete(files, "diagram/model/model.go")
	rootDesign := strings.ReplaceAll(files["design/design.go"], "/diagram/model\"", "/design/architecture\"")
	formatted, err := format.Source([]byte(rootDesign))
	require.NoError(t, err)
	files["design/design.go"] = string(formatted)
	files[model] = strings.Replace(files[model], `Key("alpha")`, `Key("alpha")
			Uses("Studio Build System/Service beta", "Checks a peer's ping", func() {
				Transport("http")
				Calls("ping")
			})`, 1)
	const stories = "design/stories/flows.go"
	files[stories] = strings.Replace(files[stories], `Happens("ping_recorded"`, `Reaction("peer_checked", "Alpha checks Beta's ping", func() {
			When("call_ping")
			InArea("area_alpha")
			Calls("beta", "ping")
		})
		Happens("ping_recorded"`, 1)
	files[stories] = strings.Replace(files[stories], `After("call_ping")`, `After("peer_checked")`, 1)
	files[stories] = strings.Replace(files[stories], "Alpha recorded item", "Alpha recorded the peer's ping", 1)
	evaluated, err := cp.evaluator.EvaluateSystem(t.Context(), designeval.SystemSnapshot{
		Authored: files, Manifests: manifests,
	})
	require.NoError(t, err)
	require.NotEqual(t, designeval.OutcomeFailed, evaluated.Outcome)
	t.Run("ambiguous command blocks Agreement until the Architect selects it", func(t *testing.T) {
		const second = "services/alpha-api/cmd/second"
		ambiguous := commitStudioMutation(t, repo, project, "second-command", map[string]string{
			second + "/main.go": strings.ReplaceAll(adoptedMain, "/gen/alpha\"", `/gen/\x61lpha"`),
		})
		unresolved := *evaluated
		unresolved.Diagnostics = slices.Clone(evaluated.Diagnostics)
		err := cp.resolveProposalServices(t.Context(), repo, "", ambiguous, "design", &unresolved)
		require.NoError(t, err)
		assert.NotContains(t, unresolved.ServiceLocations, "alpha")
		diagnostics := studioPersonDiagnostics(unresolved.Diagnostics, nil, unfinishedFlowKeysOf(&unresolved))
		readiness := computeAgreementFromWorkflow(storedRevision{}, flowWorkflowOf(&unresolved),
			revisionDecisionAssessment{}, studioBaseline{}, nil, storyRefreshStateSucceeded, diagnostics, nil)
		assert.Equal(t, "blocked", readiness.State)
		require.NotEmpty(t, readiness.Blockers)
		assert.Equal(t, "diagnostic", readiness.Blockers[0].Kind)
		assert.Equal(t, "alpha", derefStr(readiness.Blockers[0].TargetKey))
		locationAt := slices.IndexFunc(unresolved.Diagnostics, func(d *genhighbay.StudioDesignDiagnostic) bool {
			return d.Code == "service_location" && derefStr(d.TargetKey) == "alpha" && strings.Contains(d.Message, second)
		})
		require.GreaterOrEqual(t, locationAt, 0)
		assert.Equal(t, unresolved.Diagnostics[locationAt].Message, readiness.Blockers[0].Message,
			"the blocker carries the evaluator's message unchanged")

		chosen := maps.Clone(files)
		chosen[model] = strings.Replace(chosen[model], `Key("alpha")`,
			"Key(\"alpha\")\n\t\t\tProp(\"commandPackage\", \"services/alpha-api/cmd/second\")", 1)
		resolved, err := cp.evaluator.EvaluateSystem(t.Context(), designeval.SystemSnapshot{
			Authored: chosen, Manifests: manifests,
		})
		require.NoError(t, err)
		require.NotEqual(t, designeval.OutcomeFailed, resolved.Outcome, "%+v", resolved.Diagnostics)
		err = cp.resolveProposalServices(t.Context(), repo, "", ambiguous, "design", resolved)
		require.NoError(t, err)
		assert.Equal(t, second, resolved.ServiceLocations["alpha"].Command)
		readiness = computeAgreementFromWorkflow(storedRevision{}, flowWorkflowOf(resolved),
			revisionDecisionAssessment{}, studioBaseline{}, nil, storyRefreshStateSucceeded, resolved.Diagnostics, nil)
		assert.Equal(t, "ready", readiness.State)
	})
	t.Run("Architect names an implementation imported alongside the contract", func(t *testing.T) {
		const implementation = "services/alpha-api"
		indirect := commitStudioMutation(t, repo, project, "structural-service", map[string]string{
			implementation + "/service.go": `package alpha

import "context"

type Service struct{}
func (Service) Ping(_ context.Context, text string) (string, error) { return text, nil }
`,
		})
		unresolved := *evaluated
		unresolved.Diagnostics = slices.Clone(evaluated.Diagnostics)
		err := cp.resolveProposalServices(t.Context(), repo, "", indirect, "design", &unresolved)
		require.NoError(t, err)
		assert.NotContains(t, unresolved.ServiceLocations, "alpha")

		chosen := maps.Clone(files)
		chosen[model] = strings.Replace(chosen[model], `Key("alpha")`,
			"Key(\"alpha\")\n\t\t\tProp(\"implementationPackage\", \"services/alpha-api\")", 1)
		resolved, err := cp.evaluator.EvaluateSystem(t.Context(), designeval.SystemSnapshot{
			Authored: chosen, Manifests: manifests,
		})
		require.NoError(t, err)
		require.NotEqual(t, designeval.OutcomeFailed, resolved.Outcome, "%+v", resolved.Diagnostics)
		err = cp.resolveProposalServices(t.Context(), repo, "", indirect, "design", resolved)
		require.NoError(t, err)
		assert.Equal(t, importguard.ServiceLocation{
			Composition: importguard.ProjectComposition, Implementation: implementation, Command: "services/alpha-api/cmd/run",
		}, resolved.ServiceLocations["alpha"])
	})
	err = cp.resolveProposalServices(t.Context(), repo, "", project, "design", evaluated)
	require.NoError(t, err)
	require.Contains(t, evaluated.ServiceLocations, "alpha")
	require.Contains(t, evaluated.ServiceLocations, "beta")
	files["go.sum"] = manifests["go.sum"]
	card := confirmStudioChange(t, cp, "chg-adopted", project, files, manifests["go.mod"], evaluated.DesignDeps, evaluated)
	t.Run("moving the agreed command requires a revised proposal", func(t *testing.T) {
		const replacement = "services/alpha-api/cmd/alternate/main.go"
		moved := commitStudioMutation(t, repo, project, "moved-command", map[string]string{
			adoptedCommand: "package main\n\nfunc main() {}\n",
			replacement:    adoptedMain,
		})
		revision, found, err := loadChange(t, cp, card.ChangeID).revisionAt(card.RequestRevision)
		require.NoError(t, err)
		require.True(t, found)
		commit, _, err := cp.synthesizeBuildTargetBase(t.Context(), revision, testSourceStoredEvaluator,
			repo, "", buildTarget{ProjectCommit: moved}, 1, 0, buildFile{})
		assert.Empty(t, commit)
		assert.ErrorContains(t, err, "service locations changed")
		assert.ErrorContains(t, err, "update the draft, refresh the design and propose a revision")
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
	const client = "services/alpha-api/clients/beta/client_gen.go"
	labels, err := os.ReadFile(filepath.Join(assignment.WorkingFolder, "gen/alpha/assets/labels"))
	require.NoError(t, err)
	assert.Equal(t, "project labels\n", string(labels))
	assert.FileExists(t, filepath.Join(assignment.WorkingFolder, filepath.FromSlash(client)))
	assert.FileExists(t, filepath.Join(assignment.WorkingFolder, "diagram", "design.json"))
	assert.NoFileExists(t, filepath.Join(assignment.WorkingFolder, "diagram", "model", "model.go"))
	assert.FileExists(t, filepath.Join(assignment.WorkingFolder, filepath.FromSlash(adoptedDependencies)))
	assert.Contains(t, assignment.HighbayGeneratedFiles, client)
	assert.NotContains(t, assignment.HighbayGeneratedFiles, adoptedDependencies)
	assert.True(t, slices.IsSorted(assignment.HighbayGeneratedFiles))
	// The Builder can change the local record, but the next assignment
	// still uses the original record from the shared base.
	writeWorkspaceFiles(t, assignment.WorkingFolder, map[string]string{genpublish.ManifestPath: "{}\n"})
	srv := httptest.NewServer(NewHTTPHandler(cp, fixtureCredentials(map[string]Principal{
		"builder": {ID: studioOwner, CallerID: "builder", Kind: CallerBuilder},
	})))
	t.Cleanup(srv.Close)
	failure, result := mcpToolCall(t, srv.URL, "builder", "get_builder_assignment", `{}`)
	require.Empty(t, failure)
	work, err := genhighbay.DecodeBuilderAssignmentOutcome(result)
	require.NoError(t, err)
	reopened := builderOutcomeAssignment(work)
	require.NotNil(t, reopened)
	assert.Equal(t, assignment.BaseCommit, reopened.BaseCommit)
	assert.Equal(t, assignment.HighbayGeneratedFiles, reopened.HighbayGeneratedFiles)
	got, err := os.ReadFile(filepath.Join(assignment.WorkingFolder, filepath.FromSlash(adoptedCommand)))
	require.NoError(t, err)
	assert.Equal(t, adoptedMain, string(got))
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
		updatedManifests := map[string]string{
			"go.mod": string(mod) + "\nrequire golang.org/x/time v0.16.0\n",
			"go.sum": string(sum) +
				"golang.org/x/time v0.16.0 h1:vMb6ptszcQMkcwiRTAuNNU50gom6++Q/6gY2hDM6VDE=\n" +
				"golang.org/x/time v0.16.0/go.mod h1:rVKOqvZeKvrDKTQiAHJ7wmwP0RzleSphoEA9RcdLA0s=\n",
		}
		changed, err := cp.verifyBaseManifestInvariants(t.Context(), repo, "", base, saved, updatedManifests)
		require.NoError(t, err)
		assert.Equal(t, []string{"go.mod", "go.sum"}, changed)

		incomplete := commitStudioDeletion(t, repo, base, "base-missing-output-record", genpublish.OutputsPath)
		_, err = cp.verifyBaseManifestInvariants(t.Context(), repo, "", incomplete, saved, updatedManifests)
		var refusal interface{ GoaErrorName() string }
		require.ErrorAs(t, err, &refusal)
		assert.Equal(t, "unprocessable", refusal.GoaErrorName())
		assert.ErrorContains(t, err, "updated dependencies altered generated ContractFilesClosure bytes")
	})
}

// TestBuildAdoptedProjectAddsNewService follows a hand-committed contract
// through Refresh, Agreement, and a project-owned Builder command.
func TestBuildAdoptedProjectAddsNewService(t *testing.T) {
	repo, cp, baseline, _, _ := adoptedStudioBuildProject(t, adoptedFixtureModule)
	files := buildMinimalStudioDesign([]string{"alpha", "beta", "gamma"})
	delete(files, "services/alpha/design/design.go")
	files["services/alpha-api/design/design.go"] = baseline["services/alpha-api/design/design.go"]
	for _, name := range []string{"design/design.go", "diagram/model/model.go"} {
		files[name] = strings.ReplaceAll(files[name], "services/alpha/design", "services/alpha-api/design")
	}
	const model = "diagram/model/model.go"
	files[model] = strings.Replace(files[model], "\n\t})\n\tViews(", `
		Uses("Studio Build System/Service gamma", "Sends a second ping", "HTTPS", func() {
			Key("call_gamma_edge")
			Transport("http")
			Calls("ping")
		})
	})
	Views(`, 1)
	const stories = "design/stories/flows.go"
	const flowEnd = "})\n"
	gammaDesign := buildMinimalStudioDesign([]string{"gamma"})[stories]
	_, gammaFlow, found := strings.Cut(gammaDesign, "\tFlow(")
	require.True(t, found)
	gammaFlow = strings.NewReplacer("ping_flow", "gamma_ping_flow", "Ping first service", "Ping gamma",
		"Alpha recorded item", "Gamma recorded item").Replace(strings.TrimSuffix(gammaFlow, flowEnd))
	files[stories] = strings.TrimSuffix(files[stories], flowEnd) + "\tFlow(" + gammaFlow + flowEnd

	// A manually committed service already exists in the design. Its unrelated
	// implementation has no contract link, and an Architect can mistype its path.
	files["services/gamma-api/old.go"] = "package gamma\n"
	writeWorkspaceFiles(t, repo, files)
	productionBuildGit(t, repo, append([]string{"add", "--"}, slices.Sorted(maps.Keys(files))...)...)
	productionBuildGit(t, repo, "commit", "-m", "Commit the service design before its command")
	readDraftForTest(t, cp)
	guide := asCaller(studioOwner, CallerGuide)
	user := asCaller(studioOwner, CallerUser)
	missing := mustRefreshStory(t, cp, guide)
	assert.True(t, slices.ContainsFunc(missing.Diagnostics, func(diag *genhighbay.StudioDesignDiagnostic) bool {
		return diag.Code == "service_location" && derefStr(diag.TargetKey) == "gamma" &&
			strings.Contains(diag.Message, "services/alpha-api/cmd/run")
	}))

	const implementation = "services/gama-api"
	const command = implementation + "/cmd/run"
	files[model] = strings.Replace(files[model], `Key("gamma")`,
		`Key("gamma")
		Prop("implementationPackage", "`+implementation+`")
		Prop("commandPackage", "`+command+`")`, 1)
	files[stories] = strings.Replace(files[stories], `Expect("Gamma recorded item")`,
		`Expect("Gamma records the item submitted to its new command")`, 1)
	writeWorkspaceFiles(t, missing.DraftFolder, map[string]string{model: files[model], stories: files[stories]})
	refreshed := mustRefreshStory(t, cp, guide)
	assert.Contains(t, refreshed.ServicePlacements, &genhighbay.ServicePlacement{
		ServiceKey: "gamma", ImplementationDir: implementation, CommandDir: new(command), Code: "new",
	})
	assert.Contains(t, refreshed.ServicePlacements, &genhighbay.ServicePlacement{
		ServiceKey: "alpha", ImplementationDir: "services/alpha-api",
		CommandDir: new("services/alpha-api/cmd/run"), Code: "existing",
	})
	card, err := proposeWithBriefFixture(t, cp, guide, "Build the new service", &genhighbay.ProposeChangePayload{
		ChangeID: "chg-new-service", StoryRefreshOpID: refreshed.OpID, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	proposal, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{ChangeID: &card.ChangeID})
	require.NoError(t, err)
	assert.Equal(t, []*genhighbay.ServicePlacement{{
		ServiceKey: "gamma", ImplementationDir: implementation, CommandDir: new(command), Code: "new",
	}}, proposal.NewServiceCode)
	card, err = confirmStudioFixture(t, cp, user, &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		Answers: map[string]string{}, Examples: card.Examples, WaiveSkeptic: true,
	})
	require.NoError(t, err)
	started, err := addSingleAgreement(cp, user, &genhighbay.BuildAgreement{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
	})
	require.NoError(t, err)
	require.Equal(t, genhighbay.BuildSetupStateKindReady, started.Progress.Setup.Progress.Kind(), "%+v", started.Progress.Setup)
	saved := mustOpenBuildFile(t, cp)
	index := slices.IndexFunc(saved.Slices, func(slice sliceAssignment) bool { return slice.ServiceKey == "gamma" })
	require.GreaterOrEqual(t, index, 0)
	builder := WithPrincipal(t.Context(), Principal{
		ID: studioOwner, CallerID: saved.Slices[index].WorkerHandle, Kind: CallerBuilder,
	})
	assignment, err := getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	require.NotNil(t, assignment.ImplementationDir)
	assert.Equal(t, implementation, *assignment.ImplementationDir)
	require.NotNil(t, assignment.WritableCommandDir)
	assert.Equal(t, command, *assignment.WritableCommandDir)
	assert.Empty(t, assignment.HighbayGeneratedFiles)
	assert.NoFileExists(t, filepath.Join(assignment.WorkingFolder, command, "main.go"))
	assert.NoFileExists(t, filepath.Join(assignment.WorkingFolder, implementation, "dependencies_gen.go"))
	assert.NoFileExists(t, filepath.Join(assignment.WorkingFolder, "services/gamma/cmd/gamma/main.go"))
	writeWorkspaceFiles(t, assignment.WorkingFolder, map[string]string{
		implementation + "/service.go": `package gamma
import "context"
type Service struct{}
func (Service) Ping(_ context.Context, text string) (string, error) { return text, nil }
`,
		command + "/main.go": `package main
import (
	contracts "example.com/studiobuild/gen/gamma"
	"example.com/studiobuild/` + implementation + `"
)
func main() { var _ contracts.Service = gamma.Service{} }
`,
	})
	buildDir := t.TempDir()
	env, err := exec.CommandContext(t.Context(), "go", "env", "GOROOT", "GOMODCACHE").Output()
	require.NoError(t, err)
	settings := strings.Split(strings.TrimSpace(string(env)), "\n")
	require.Len(t, settings, 2)
	binary := filepath.Join(buildDir, "gamma")
	require.NoError(t, candidate.BuildModule(t.Context(), candidate.BuildSpec{
		SourceDir: assignment.WorkingFolder, ModuleDir: assignment.WorkingFolder,
		Package: "./" + command, Out: binary, GOROOT: settings[0], ModCache: settings[1],
		BuildCacheDir: testmodule.CompilerCache(t), WorkDir: buildDir, LogFile: filepath.Join(buildDir, "build.log"),
	}, func(cmd *exec.Cmd) error {
		run, stop := procgroup.Run(cmd, syscall.SIGKILL, time.Second, time.Second)
		return errors.Join(run, stop)
	}))
	assert.FileExists(t, binary)

	// A person can keep the placement in the design and drop the Build
	// without bringing its Builder's package into the project.
	writeWorkspaceFiles(t, repo, map[string]string{model: files[model]})
	productionBuildGit(t, repo, "add", "--", model)
	productionBuildGit(t, repo, "commit", "-m", "Record the agreed service placement only")
	_, err = cp.DropBuild(asCaller(studioOwner, CallerUser), &genhighbay.DropBuildPayload{
		ChangeID: card.ChangeID, StartedAt: saved.StartedAt.UTC().Format(time.RFC3339Nano),
	})
	require.NoError(t, err)
	readDraftForTest(t, cp)
	afterDrop := mustRefreshStory(t, cp, guide)
	assert.Equal(t, refreshed.ServicePlacements, afterDrop.ServicePlacements)
}

// TestAdoptedProposalRejectsUnlinkedExistingService exercises both a usable
// baseline and the authored design recovered after baseline evaluation fails.
func TestAdoptedProposalRejectsUnlinkedExistingService(t *testing.T) {

	repo, cp, files, manifests, project := adoptedStudioBuildProject(t, adoptedFixtureModule)
	evaluated, err := cp.evaluator.EvaluateSystem(t.Context(), designeval.SystemSnapshot{
		Authored: files, Manifests: manifests,
	})
	require.NoError(t, err)
	require.Equal(t, designeval.OutcomeSucceeded, evaluated.Outcome, "%+v", evaluated.Diagnostics)
	for _, scenario := range []struct {
		label, branch string
		authoredOnly  bool
	}{
		{label: "evaluated baseline", branch: "remove-beta-link"},
		{label: "authored-only baseline", branch: "remove-beta-link-and-break-design", authoredOnly: true},
	} {
		t.Run(scenario.label, func(t *testing.T) {
			mutations := map[string]string{"services/beta/service.go": "package beta\n"}
			if scenario.authoredOnly {
				const beta = "services/beta/design/design.go"
				mutations[beta] = files[beta] + "\nvar _ = unavailableDesignDeclaration\n"
			}
			commit := commitStudioMutation(t, repo, project, scenario.branch, mutations)
			unresolved := *evaluated
			unresolved.Diagnostics = slices.Clone(evaluated.Diagnostics)
			err := cp.resolveProposalServices(t.Context(), repo, "", commit, "design", &unresolved)
			require.NoError(t, err)
			assert.NotContains(t, unresolved.ServiceLocations, "beta")
			diagnostics := studioPersonDiagnostics(unresolved.Diagnostics, nil, unfinishedFlowKeysOf(&unresolved))
			readiness := computeAgreementFromWorkflow(storedRevision{}, flowWorkflowOf(&unresolved),
				revisionDecisionAssessment{}, studioBaseline{}, nil, storyRefreshStateSucceeded, diagnostics, nil)
			assert.Equal(t, "blocked", readiness.State)
			require.NotEmpty(t, readiness.Blockers)
			assert.Equal(t, "diagnostic", readiness.Blockers[0].Kind)
			assert.Equal(t, "beta", derefStr(readiness.Blockers[0].TargetKey))
			locationAt := slices.IndexFunc(unresolved.Diagnostics, func(d *genhighbay.StudioDesignDiagnostic) bool {
				return d.Code == "service_location" && derefStr(d.TargetKey) == "beta" &&
					strings.Contains(d.Message, "no committed implementation found")
			})
			require.GreaterOrEqual(t, locationAt, 0)
			assert.Equal(t, unresolved.Diagnostics[locationAt].Message, readiness.Blockers[0].Message,
				"the blocker carries the evaluator's message unchanged")
		})
	}

}

// writeAssignmentInventoryFixture keeps the original project checkout at the
// source commit and creates a separate build base with the selected inventory.
func writeAssignmentInventoryFixture(t *testing.T, cp *ControlPlane, base, inventory string) string {
	t.Helper()
	repo, prefix, err := resolveStarterRepo(t.Context(), cp.currentWorkspaceDir())
	require.NoError(t, err)
	scratch := t.TempDir()
	tree := filepath.Join(scratch, "tree")
	require.NoError(t, os.Mkdir(tree, 0o700))
	require.NoError(t, exportCommitToDir(t.Context(), repo, base, tree))
	module := filepath.Join(tree, filepath.FromSlash(prefix))
	require.NoError(t, os.MkdirAll(filepath.Join(module, "gen"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(module, importguard.InventoryPath), []byte(inventory), 0o600))
	commit, err := commitStagedModuleTree(t.Context(), repo, prefix, base, module,
		filepath.Join(scratch, "base.index"), "Create Build inventory fixture")
	require.NoError(t, err)
	return commit
}

// assertDrawingReviewStopsOnVersions seeds the test module for a drawing
// review of saved's design when the project selects older dependencies. The
// owner's saved reason must keep the way back to the feature however many
// versions differ.
func assertDrawingReviewStopsOnVersions(
	t *testing.T, cp *ControlPlane, repo, base string, saved storedChangeCard,
) {
	t.Helper()
	files, entryDir, err := cp.cards.readDesignCommit(t.Context(), saved.designCommit)
	require.NoError(t, err)
	authored, manifests := splitAuthoredAndManifests(files, entryDir)
	source := gitread.NewModuleSource(t.Context(), repo, "", base)
	embedded := gitread.NewModuleSource(t.Context(), filepath.Join(cp.cards.dir, designRepoName), "", saved.designCommit)
	defer func() { assert.NoError(t, errors.Join(source.Close(), embedded.Close())) }()
	starting := *saved.systemEval
	starting.DesignDeps = maps.Clone(starting.DesignDeps)
	starting.DesignDeps["goa.design/goa/v3"] = "v3.0.1#h1:older"
	for i := range 20 {
		starting.DesignDeps[fmt.Sprintf("zz.example.com/shared/module-%02d", i)] = "v1.0.0#h1:shared"
	}
	_, err = cp.stageDrawingVerificationInputs(t.Context(), nil, drawingReviewPrerequisites{seedSuite: true},
		designeval.SystemSnapshot{
			Authored: authored, Manifests: manifests, Source: source, Embedded: embedded, EntryDir: entryDir,
		}, &starting)
	assertRefusalSays(t, err, "unprocessable", "Use Set aside in Build, then Abandon drawing review on the original proposal")
	reason := stoppedBuildReason(err)
	assert.Contains(t, reason, "resolve the versions with that feature")
	assert.Contains(t, reason, "goa.design/goa/v3 (project v3.0.1, test module v3.")
	assert.True(t, strings.HasSuffix(reason, "…"), "a shortened version list says so: %s", reason)
}

// assertProposalNamesTestModuleProblem resolves saved's new test module when
// two flows share a test name, then when the project selects an older version.
// The refresh status names each cause and who acts. Studio gets neither.
func assertProposalNamesTestModuleProblem(
	t *testing.T, cp *ControlPlane, repo, base string, saved storedChangeCard,
) {
	t.Helper()
	files, entryDir, err := cp.cards.readDesignCommit(t.Context(), saved.designCommit)
	require.NoError(t, err)
	authored, manifests := splitAuthoredAndManifests(files, entryDir)
	resolve := func(evaluated designeval.SystemEvaluation) error {
		_, err := cp.resolveDraftSuiteAt(t.Context(), repo, "", base, preparedDesignCommit{commit: saved.designCommit},
			authored, manifests, entryDir, &evaluated)
		require.Error(t, err)
		return err
	}
	explain := func(err error, source assignedStoryTarget) (string, string) {
		op := &storyRefreshOp{state: storyRefreshStateFailed}
		op.diagnostic, op.callerDetails = storyRefreshDiagnostic(err, storyRefreshResolvingTests, time.Minute, false, source)
		status := storyRefreshResultFromOp(op, repo)
		require.NotNil(t, status.Diagnostic)
		return op.diagnostic.Message, *status.Diagnostic
	}
	conflicting := *saved.systemEval
	conflicting.Stories = append(slices.Clone(conflicting.Stories), designeval.StorySummary{
		Name: "Refunds", Flows: []designeval.StoryFlow{{Key: "a-b", Complete: true}, {Key: "a_b", Complete: true}},
	})
	studio, status := explain(resolve(conflicting), nil)
	assert.Equal(t, "Story refresh failed while resolving the test module. Check the design again after resolving the problem.", studio)
	assert.Contains(t, status, `flow "a-b" in story "Refunds" and flow "a_b" in story "Refunds" both map to scenario "a_b"`)
	assert.NotContains(t, status, "go get", "a name conflict is not a version problem")

	older := *saved.systemEval
	older.DesignDeps = maps.Clone(older.DesignDeps)
	older.DesignDeps["goa.design/goa/v3"] = "v3.0.1#h1:older"
	const command = "GOWORK=off go get goa.design/goa/v3@v3."
	err = resolve(older)
	studio, status = explain(err, nil)
	assert.Contains(t, studio, "goa.design/goa/v3 (project v3.0.1, test module v3.")
	assert.NotContains(t, studio, "go get", "the Architect passes on the command")
	assert.Contains(t, status, "It tells the owner which versions differ")
	assert.Contains(t, status, "If they agree, they run this in the project folder and commit go.mod and go.sum: "+command)

	_, status = explain(err, designUpdateRefreshTarget{changeID: saved.card.ChangeID})
	assert.Contains(t, status, "It calls report_design_update_attention with cannot_apply")
	assert.Contains(t, status, "they withdraw this request, then run this in the project folder and commit go.mod and go.sum: "+command)
	assert.NotContains(t, status, "only in the draft", "the assigned folder is not the ordinary draft")
}
