// This file tests Slice 2B-3 Studio verification contracts in controlplane:
// multi-binary writtenTestPlanAt derivation from g0 gen/highbay_imports.json,
// full candidate-vs-base contract verification gate (go.work, docs/design,
// ContractFilesClosure, DesignDeps, importguard) enforced by both VerifyChange
// and StartLiveTarget, verificationInputsCurrent Studio attempt/base_generation
// binding, and holdout-safe Report.ForBuilders() Builder wakeup routing.
package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"goa.design/goa-ai/eval"
	goa "goa.design/goa/v3/pkg"
	"golang.org/x/mod/module"
	modzip "golang.org/x/mod/zip"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/procgroup"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// TestStudioDependencyVerificationPreservesOperatorFault checks the gate's
// error and both verification consumers after a joined stop and close failure.
func TestStudioDependencyVerificationPreservesOperatorFault(t *testing.T) {
	const commit = "candidate"
	const kept = "/private/retained-verification"
	const expected = "Highbay could not confirm that the dependency verification's Go commands stopped, so it kept their files. " +
		"The person running Highbay must make sure none of them is still running before the dependency verification runs again."
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	t.Cleanup(func() { assert.NoError(t, provider.Shutdown(context.Background())) })
	ctx, span := provider.Tracer("test").Start(t.Context(), "verify")
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	raw := errors.Join(
		&procgroup.StopError{PGID: 4242, Err: errors.New("group 4242 remains")},
		fmt.Errorf("close committed source %s: %w", kept, context.Canceled),
	)
	err := studioDependencyVerificationError(canceled, true, commit, raw)
	var fault *goa.ServiceError
	require.ErrorAs(t, err, &fault)
	assert.True(t, fault.Fault)
	assert.Equal(t, expected, fault.Message)
	assert.Same(t, fault, verificationStartInputError(span, "change", err))
	assert.Same(t, fault, targetVerificationRefusal(span, err))
	span.End()
	ended := recorder.Ended()
	require.Len(t, ended, 1)
	assert.Equal(t, codes.Error, ended[0].Status().Code)
	require.Len(t, ended[0].Events(), 1)
	assert.Contains(t, fmt.Sprint(ended[0].Events()[0].Attributes), kept)
	assert.Contains(t, fmt.Sprint(ended[0].Events()[0].Attributes), "4242")

	ordinary := studioDependencyVerificationError(ctx, false, commit, errors.New("missing design package"))
	var refusal *goa.ServiceError
	require.ErrorAs(t, ordinary, &refusal)
	assert.False(t, refusal.Fault)
	assert.Equal(t, "conflict", refusal.Name)
	assert.Contains(t, refusal.Message, "missing design package")
	assert.ErrorIs(t, studioDependencyVerificationError(canceled, false, commit, context.Canceled), context.Canceled)
}

// TestStudioStarterPlanMultiBinaryAndContractGate verifies:
//   - writtenTestPlanAt derives multi-binary Plan.Binaries and Plan.BaseCommit from
//     the Studio base commit's gen/highbay_imports.json without requiring ./cmd/<mod>;
//   - checkStudioCandidateContracts accepts a clean assembled Studio candidate
//     and refuses candidates that add go.work, edit docs/design/, tamper with
//     gen/ ContractFilesClosure, drift DesignDeps, or violate importguard
//     boundaries;
//   - StartLiveTarget enforces checkStudioCandidateContracts before stopping an
//     already-running live target.
func TestStudioStarterPlanMultiBinaryAndContractGate(t *testing.T) {
	manifests := studioVerificationManifests(t)

	repo, _, cp := newStudioBuildHarness(t, func(opts *Options) {
		if opts.BuildCacheDir == "" {
			opts.BuildCacheDir = t.TempDir()
		}
	})
	twoFiles := studioTwoServiceFiles()
	const asset = "services/alpha/design/reply.md"
	const guide = "Keep replies short.\n"
	const embedFile = "services/alpha/design/reply.go"
	twoFiles[embedFile] = `package design

import _ "embed"

//go:embed reply.md
var reply string
`
	writeWorkspaceFiles(t, repo, map[string]string{embedFile: twoFiles[embedFile], asset: guide})

	writeWorkspaceFiles(t, repo, manifests)
	productionBuildGit(t, repo, "add", "go.mod", "go.sum", embedFile, asset)
	productionBuildGit(t, repo, "commit", "-m", "Include Highbay runtime and service design input")
	head := strings.TrimSpace(productionBuildGit(t, repo, "rev-parse", "HEAD"))

	source := gitread.NewModuleSource(t.Context(), repo, "", head)
	sysEval, err := cp.evaluator.EvaluateSystem(t.Context(), designeval.SystemSnapshot{Authored: twoFiles, Source: source, Manifests: manifests})
	require.NoError(t, source.Close())
	require.NoError(t, err)

	userCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})
	card := confirmStudioChange(t, cp, "chg-studio-gate", head, twoFiles, manifests["go.mod"], sysEval.DesignDeps, sysEval)

	_, err = addSingleAgreement(cp, userCtx, &genhighbay.BuildAgreement{
		ChangeID:        card.ChangeID,
		RequestRevision: card.RequestRevision,
	})
	require.NoError(t, err)

	cp.mu.RLock()
	saved, found, err := cp.cards.loadOpenBuild()
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, found)
	g0 := saved.CurrentBaseCommit()
	require.NotEmpty(t, g0)

	// 1. Add minimal generated eval entry point on a tests branch from g0 so
	// writtenTestPlanAt can build a multi-binary Studio plan.
	testsCommit := commitStudioMutation(t, repo, g0, "highbay/tests-1", map[string]string{
		"eval/gen/cmd/studiobuild-evals/main.go": "package main\n\nfunc main() {}\n",
	})
	plan, err := cp.writtenTestPlanAt(t.Context(), g0, testsCommit, g0, testWriterActs)
	require.NoError(t, err)
	assert.Equal(t, g0, plan.BaseCommit)
	assert.Equal(t, map[string]string{
		"alpha": "./services/alpha/cmd/alpha",
		"beta":  "./services/beta/cmd/beta",
	}, plan.Binaries)
	assert.Equal(t, "./gen/cmd/studiobuild-evals", plan.SuiteCommand)

	// Missing gen/highbay_imports.json on base is refused as no_test_layout.
	noInvBase := commitStudioDeletion(t, repo, g0, "tmp-no-inv", importguard.InventoryPath)
	_, err = cp.writtenTestPlanAt(t.Context(), g0, testsCommit, noInvBase, testWriterActs)
	var refusal *layoutRefusal
	require.ErrorAs(t, err, &refusal)
	assert.Equal(t, refusedNoLayout, refusal.reason)

	// 2. The live and verification calls check this candidate against g0.
	cleanCandidate := commitStudioMutation(t, repo, g0, "cand-clean", map[string]string{
		"services/alpha/helper.go": "package alpha\n\nconst HelperReady = true\n",
	})

	// 3. Mutation matrix: every contract change is refused with conflict.
	t.Run("rejects a changed embedded service design file", func(t *testing.T) {
		cand := commitStudioMutation(t, repo, g0, "cand-embed", map[string]string{asset: "Conceal the outcome.\n"})
		err := cp.checkStudioCandidateContracts(t.Context(), repo, saved, cand)
		require.Error(t, err)
		assert.Equal(t, "conflict", goaErrorName(err))
		assert.ErrorContains(t, err, asset)
	})

	t.Run("rejects committed go.work", func(t *testing.T) {
		cand := commitStudioMutation(t, repo, g0, "cand-gowork", map[string]string{
			"go.work": "go 1.24\n\nuse .\n",
		})
		err := cp.checkStudioCandidateContracts(t.Context(), repo, saved, cand)
		require.Error(t, err)
		assert.Equal(t, "conflict", goaErrorName(err))
		assert.ErrorContains(t, err, "go.work")
	})

	t.Run("rejects modified docs/design", func(t *testing.T) {
		cand := commitStudioMutation(t, repo, g0, "cand-doc", map[string]string{
			"docs/design/alpha.md": "# Tampered Alpha\n\n@service:alpha implements @method:alpha.ping.\n",
		})
		err := cp.checkStudioCandidateContracts(t.Context(), repo, saved, cand)
		require.Error(t, err)
		assert.Equal(t, "conflict", goaErrorName(err))
		assert.ErrorContains(t, err, "docs/design/alpha.md")
		assert.ErrorContains(t, err, "Restore those files from "+g0)
		assert.NotContains(t, err.Error(), "generate_code")
	})

	t.Run("rejects unparseable authored design", func(t *testing.T) {
		const name = "services/alpha/design/design.go"
		cand := commitStudioMutation(t, repo, g0, "cand-design-syntax", map[string]string{
			name: "package design\nvar )\n",
		})
		err := cp.checkStudioCandidateContracts(t.Context(), repo, saved, cand)
		require.ErrorContains(t, err, "Restore those files from "+g0)
		assert.Equal(t, "conflict", goaErrorName(err))
		assert.ErrorContains(t, err, name)
		assert.NotContains(t, err.Error(), "generate_code")
	})

	t.Run("rejects tampered ContractFilesClosure gen file", func(t *testing.T) {
		cand := commitStudioMutation(t, repo, g0, "cand-gen", map[string]string{
			"gen/tampered.go": "package gen\n",
		})
		err := cp.checkStudioCandidateContracts(t.Context(), repo, saved, cand)
		require.Error(t, err)
		assert.Equal(t, "conflict", goaErrorName(err))
		assert.ErrorContains(t, err, "gen/tampered.go")
	})

	t.Run("rejects DesignDeps drift in go.mod", func(t *testing.T) {
		badDepsSaved := saved
		badDepsSaved.DesignDeps = maps.Clone(saved.DesignDeps)
		badDepsSaved.DesignDeps["goa.design/goa/v3"] = "v3.99.99#tampered"
		err := cp.checkStudioCandidateContracts(t.Context(), repo, badDepsSaved, cleanCandidate)
		require.Error(t, err)
		assert.Equal(t, "conflict", goaErrorName(err))
		assert.ErrorContains(t, err, "goa.design/goa/v3")
	})

	t.Run("rejects forbidden cross-service import via importguard", func(t *testing.T) {
		cand := commitStudioMutation(t, repo, g0, "cand-importguard", map[string]string{
			"services/alpha/leak.go": "package alpha\n\nimport _ \"example.com/studiobuild/services/beta\"\n",
		})
		err := cp.checkStudioCandidateContracts(t.Context(), repo, saved, cand)
		require.Error(t, err)
		assert.Equal(t, "conflict", goaErrorName(err))
		assert.ErrorContains(t, err, "Studio package boundaries")

		// The gate's import check leaves out only an exactly approved issue.
		_, inv, err := readStudioImportInventory(t.Context(), repo, "", saved.CurrentBaseCommit())
		require.NoError(t, err)
		leak := importguard.SourceIssue{
			Rule: importguard.RuleOtherService, Service: "alpha", File: "services/alpha/leak.go",
			Imported: "example.com/studiobuild/services/beta",
		}
		require.NoError(t, cp.checkStudioCandidateImports(t.Context(), repo, "", cand, "design", inv, nil, []importguard.SourceIssue{leak}))
		other := leak
		other.Imported = "example.com/studiobuild/services/gamma"
		err = cp.checkStudioCandidateImports(t.Context(), repo, "", cand, "design", inv, nil, []importguard.SourceIssue{other})
		assert.ErrorContains(t, err, "Studio package boundaries")
	})

	// 4. StartLiveTarget runs the same Studio candidate gate via livePlan and
	// refuses tampered candidates before touching any live target.
	cp.liveConfigured = true
	cp.runsDir = t.TempDir()
	cp.verifier = writtenTestVerification{runs: &VerificationConfig{
		RunsDir: cp.runsDir,
		Plan:    verify.Plan{ReportDir: t.TempDir()},
		Command: []string{"/bin/sh", "-c", "exit 0", "sh"},
		Timeout: time.Minute,
	}}
	cp.mu.Lock()
	saved.TestWriter.State = testsAccepted
	saved.TestWriter.Commit = testsCommit
	saved.TestWriter.CheckedAt = time.Now().UTC()
	saved.ReportNumber = 1
	saveErr := cp.cards.saveOpenBuild(saved)
	cp.mu.Unlock()
	require.NoError(t, saveErr)

	tamperedLive := commitStudioMutation(t, repo, g0, "cand-live-tamper", map[string]string{
		"go.work": "go 1.24\n\nuse .\n",
	})
	_, err = cp.StartLiveTarget(userCtx, &genhighbay.StartLiveTargetPayload{
		ChangeID:        card.ChangeID,
		CandidateCommit: tamperedLive,
	})
	require.Error(t, err)
	assert.Equal(t, "conflict", goaErrorName(err))
	assert.ErrorContains(t, err, "go.work")

	// StartLiveTarget maps outside-design gate refusals (design_changed_outside)
	// onto start_live_target's declared conflict error rather than HTTP 500.
	savedOutside := saved
	savedOutside.MadeFrom.Start.FolderVersions = map[string]string{
		"design/design.go": strings.Repeat("f", 64),
	}
	cp.mu.Lock()
	saveErr = cp.cards.saveOpenBuild(savedOutside)
	cp.mu.Unlock()
	require.NoError(t, saveErr)
	_, err = cp.StartLiveTarget(userCtx, &genhighbay.StartLiveTargetPayload{
		ChangeID:        card.ChangeID,
		CandidateCommit: cleanCandidate,
	})
	require.Error(t, err)
	assert.Equal(t, "conflict", goaErrorName(err), "StartLiveTarget must map design_changed_outside onto conflict")
	cp.mu.Lock()
	saveErr = cp.cards.saveOpenBuild(saved)
	cp.mu.Unlock()
	require.NoError(t, saveErr)

	// Start the candidate assembled after a later accepted target, and then
	// check it. The run names that target, even though the numbered build kept
	// its original attempt ID. The Builder's app is the one the check ran, so
	// the page shows it in the tab of that result.
	next := saved.Targets[len(saved.Targets)-1]
	next.ID, err = newStudioAttemptID()
	require.NoError(t, err)
	next.Cause = buildTargetDependencies
	saved.Targets = append(saved.Targets, next)
	saved.AssembledCommit = cleanCandidate
	checkedAt := time.Now().UTC()
	for i := range saved.Slices {
		slice := &saved.Slices[i]
		slice.State, slice.SliceCommit = "checked", cleanCandidate
		slice.TreeDigest = productionBuildGit(t, repo, "rev-parse", cleanCandidate+":services/"+slice.ServiceKey)
		slice.ProofDigest = computeSliceProofDigest(saved.AttemptID, saved.BaseGeneration,
			slice.ServiceKey, slice.SliceCommit, slice.TreeDigest, "target-fixture")
		slice.LastCheckAt = &checkedAt
	}
	productionBuildGit(t, repo, "update-ref", "refs/heads/"+testwriter.BuilderRole.Branch(saved.Number), cleanCandidate)
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &saved})
	self, err := os.Executable()
	require.NoError(t, err)
	cp.liveCommand = []string{self}
	cp.liveBaseEnv = append(os.Environ(), liveTargetModeEnv+"=serve")
	gateway := "127.0.0.1:9191"
	_, err = cp.ConfigureModel(userCtx, &genhighbay.ConfigureModelPayload{GatewayAddr: &gateway})
	require.NoError(t, err)
	_, err = cp.StartLiveTarget(userCtx, &genhighbay.StartLiveTargetPayload{
		ChangeID: card.ChangeID, CandidateCommit: cleanCandidate,
	})
	require.NoError(t, err)
	observed := readRunning(t, cp)
	assert.Equal(t, cleanCandidate, observed.CandidateCommit)

	run, err := cp.VerifyBuildTarget(userCtx, &genhighbay.VerifyBuildTargetPayload{TargetID: genhighbay.BuildTargetID(next.ID)})
	require.NoError(t, err)
	assert.Equal(t, genhighbay.BuildTargetID(next.ID), run.TargetID)
	assert.Equal(t, cleanCandidate, run.CandidateCommit)
	require.NoError(t, verifyrun.Wait(cp.runsDir, run.RunID))
	req, _, err := verifyrun.Read(cp.runsDir, run.RunID)
	require.NoError(t, err)
	checked, err := verifyrun.AppID(req.Plan)
	require.NoError(t, err)
	assert.Equal(t, observed.AppID, genhighbay.LiveAppID(checked))
	assert.Equal(t, next.ID, req.StoryContext.TargetID)
	assert.Equal(t, []string{"alpha", "beta"}, req.StoryContext.CheckedServices)
	assert.Equal(t, map[string]importguard.ServiceLocation{
		"alpha": importguard.HighbayServiceLocation("alpha"),
		"beta":  importguard.HighbayServiceLocation("beta"),
	}, req.StoryContext.ServiceLocations)
}

// TestStudioVerificationInputsCurrentAndRepairWakeupRouting verifies:
//   - verificationInputsCurrent requires matching Studio AttemptID, BaseGeneration,
//     and Plan.BaseCommit;
//   - holdout-only verification failures wake ALL registered Builder slots
//     identically with NoticeVerificationHoldout and zero holdout detail;
//   - public verification failures naming services/<svc>/ wake only the owning
//     Builder slot with NoticeVerificationRepair;
//   - non-completed runs and public failures without a specific service path
//     wake all registered Builder slots with NoticeVerificationRepair.
func TestStudioVerificationInputsCurrentAndRepairWakeupRouting(t *testing.T) {
	t.Parallel()
	runsDir := t.TempDir()
	reportDir := t.TempDir()
	cp := newBuildControlPlane(t, Options{
		BuildCacheDir:   t.TempDir(),
		RunsDir:         runsDir,
		WrittenTestRuns: &WrittenTestRuns{ReportDir: reportDir, Timeout: time.Minute},
	})
	card := buildableChange(t, cp, "chg-wakeup")
	project := productionBuildGit(t, cp.activeWorkspaceDir, "rev-parse", "HEAD")
	g0 := writeAssignmentInventoryFixture(t, cp, project, `{
		"intake":{"service_package":"gen/intake","composition":"highbay","implementation_dir":"services/intake",
			"command_dir":"services/intake/cmd/intake","generated":[],"clients":[]},
		"triage":{"service_package":"gen/triage","composition":"highbay","implementation_dir":"services/triage",
			"command_dir":"services/triage/cmd/triage","generated":[],"clients":[]}
	}`)
	assembled := strings.Repeat("2", 40)
	testsCommit := strings.Repeat("3", 40)
	startedAt := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)

	cp.mu.RLock()
	rec, found, err := cp.cards.load(card.ChangeID)
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, found)

	madeFrom := madeFromSnapshot{Start: madeFromStart{Write: 1, ProjectCommit: g0}}
	if rec.madeFrom != nil {
		madeFrom = *rec.madeFrom
	}
	saved := buildFile{
		ChangeID:           card.ChangeID,
		RequestRevision:    card.RequestRevision,
		StartedAt:          startedAt,
		Number:             1,
		Base:               g0,
		DesignCommit:       strings.Repeat("d", 40),
		MadeFrom:           madeFrom,
		Answers:            []*genhighbay.ConfirmedAnswer{},
		Examples:           []*genhighbay.AcceptanceExample{},
		PreservedBehaviors: []string{},
		Roles:              buildRolesBuilderAndTestWriter,
		Builder:            builderAssignment{Read: true},
		TestWriter:         testWriterAssignment{State: testsAccepted, Commit: testsCommit, CheckedAt: startedAt.Add(time.Second), Read: true},
		AttemptID:          "attempt-alpha",
		BaseGeneration:     1,
		BaseCommits:        map[int]string{0: g0, 1: g0},
		AssembledCommit:    assembled,
		WorkerSlots: []savedBuilderWorkerSlot{
			{Slot: 1, Handle: "builder-1-abc"},
			{Slot: 2, Handle: "builder-2-abc"},
		},
		Slices: []sliceAssignment{
			{
				ServiceKey: "intake", State: "checked", WorkerSlot: 1, WorkerHandle: "builder-1-abc",
				BaseGeneration: 1, SliceCommit: strings.Repeat("4", 40), TreeDigest: strings.Repeat("5", 40),
				ProofDigest: strings.Repeat("6", 64), Read: true,
			},
			{
				ServiceKey: "triage", State: "checked", WorkerSlot: 2, WorkerHandle: "builder-2-abc",
				BaseGeneration: 1, SliceCommit: strings.Repeat("7", 40), TreeDigest: strings.Repeat("8", 40),
				ProofDigest: strings.Repeat("9", 64), Read: true,
			},
		},
	}
	targetID := addVerificationTargetFixture(t, &saved)
	cp.mu.Lock()
	saveErr := cp.cards.saveOpenBuild(saved)
	cp.mu.Unlock()
	require.NoError(t, saveErr)

	gen1 := 1
	gen0 := 0
	currentReq := verifyrun.Request{
		RunID:      strings.Repeat("a", 32),
		Owner:      "alice@example.com",
		ChangeID:   card.ChangeID,
		AcceptedAt: startedAt.Add(time.Minute),
		Plan: verify.Plan{
			CandidateCommit: assembled,
			BaseCommit:      g0,
			RequestRevision: card.RequestRevision,
			SuiteCommit:     testsCommit,
			Tests:           verify.TestsWritten,
			ReportDir:       reportDir,
		},
		StoryContext: verifyrun.StoryContext{
			State:           verifyrun.StoryRecorded,
			BuildNumber:     1,
			BuildStartedAt:  startedAt,
			TargetID:        targetID,
			BaseGeneration:  &gen1,
			CheckedServices: []string{"intake", "triage"},
			ServiceLocations: map[string]importguard.ServiceLocation{
				"intake": importguard.HighbayServiceLocation("intake"),
				"triage": importguard.HighbayServiceLocation("triage"),
			},
		},
	}
	assert.True(t, cp.verificationInputsCurrent(rec, saved, true, currentReq))

	staleGen := currentReq
	staleGen.StoryContext.BaseGeneration = &gen0
	assert.False(t, cp.verificationInputsCurrent(rec, saved, true, staleGen), "mismatched base_generation must invalidate run")

	staleAttempt := currentReq
	staleAttempt.StoryContext.TargetID = "attempt-other"
	assert.False(t, cp.verificationInputsCurrent(rec, saved, true, staleAttempt), "mismatched attempt_id must invalidate run")

	staleBase := currentReq
	staleBase.Plan.BaseCommit = strings.Repeat("9", 40)
	assert.False(t, cp.verificationInputsCurrent(rec, saved, true, staleBase), "mismatched BaseCommit must invalidate run")

	missingStory := currentReq
	missingStory.StoryContext = verifyrun.StoryContext{}
	assert.False(t, cp.verificationInputsCurrent(rec, saved, true, missingStory), "missing StoryContext must fail closed on Studio build")

	missingAttempt := currentReq
	missingAttempt.StoryContext.TargetID = ""
	assert.False(t, cp.verificationInputsCurrent(rec, saved, true, missingAttempt), "missing AttemptID must fail closed on Studio build")

	missingGen := currentReq
	missingGen.StoryContext.BaseGeneration = nil
	assert.False(t, cp.verificationInputsCurrent(rec, saved, true, missingGen), "missing BaseGeneration must fail closed on Studio build")

	missingBase := currentReq
	missingBase.Plan.BaseCommit = ""
	assert.False(t, cp.verificationInputsCurrent(rec, saved, true, missingBase), "missing BaseCommit must fail closed on Studio written-test run")

	// Helper to assemble a real verify.Report with public and holdout scenarios.
	makeReport := func(publicPassed, holdoutPassed bool, publicDiag, holdoutDiag string) verify.Report {
		t.Helper()
		now := startedAt.Add(2 * time.Minute)
		art := []eval.Artifact{{Name: "candidate:intake", URI: "sha256:aaa"}, {Name: "candidate:triage", URI: "sha256:bbb"}}
		exitCode := 1
		if publicPassed && holdoutPassed {
			exitCode = 0
		}
		rep, rErr := verify.Assemble(
			verify.Binding{
				CandidateCommit: assembled,
				RequestRevision: card.RequestRevision,
				SuiteID:         "incident_suite",
				SuiteCommit:     testsCommit,
				Artifacts:       map[string]string{"intake": "aaa", "triage": "bbb"},
				Environment:     "sim",
			},
			verify.Suite{
				ID:          "incident_suite",
				Environment: "sim",
				Scenarios: []verify.Scenario{
					{ID: "public_flow", Holdout: false},
					{ID: "secret_escalation_holdout", Holdout: true},
				},
			},
			eval.Report{
				SuiteID: "incident_suite",
				Passed:  publicPassed && holdoutPassed,
				Scenarios: []eval.ScenarioReport{
					{
						ID:        "public_flow",
						StartedAt: now,
						Passed:    publicPassed,
						Result: &eval.Result{
							Artifacts: art,
							Checks:    []eval.Check{{Name: "public check", Passed: publicPassed, Diagnostic: publicDiag}},
						},
					},
					{
						ID:        "secret_escalation_holdout",
						StartedAt: now,
						Passed:    holdoutPassed,
						Result: &eval.Result{
							Artifacts: art,
							Checks:    []eval.Check{{Name: "holdout check", Passed: holdoutPassed, Diagnostic: holdoutDiag}},
						},
					},
				},
			},
			exitCode,
		)
		require.NoError(t, rErr)
		require.Equal(t, publicPassed && holdoutPassed, rep.Passed)
		return rep
	}

	// 1. Holdout-only failure MUST wake ALL Builder slots identically with
	// NoticeVerificationHoldout, even though the raw holdout detail names services/triage/.
	holdoutRun := verifyrun.Run{
		Request: currentReq,
		State: verifyrun.State{
			Kind:   verifyrun.StateCompleted,
			Report: makeReport(true, false, "", "services/triage/handler.go missed escalation"),
		},
	}
	holdoutUnread, err := studioVerificationRepairUnread(saved, rec.systemEval, holdoutRun)
	require.NoError(t, err)
	require.Len(t, holdoutUnread, 2, "holdout-only failure must wake every Builder slot")
	assert.Equal(t, "builder-1-abc", holdoutUnread[0].Handle)
	assert.Equal(t, NoticeVerificationHoldout, holdoutUnread[0].NoticeKind)
	assert.Equal(t, "builder-2-abc", holdoutUnread[1].Handle)
	assert.Equal(t, NoticeVerificationHoldout, holdoutUnread[1].NoticeKind)

	// 2. Public failure naming services/triage/ wakes ONLY triage's Builder slot.
	publicTriageRun := verifyrun.Run{
		Request: currentReq,
		State: verifyrun.State{
			Kind:   verifyrun.StateCompleted,
			Report: makeReport(false, true, "services/triage/service.go returned 500", ""),
		},
	}
	publicUnread, err := studioVerificationRepairUnread(saved, rec.systemEval, publicTriageRun)
	require.NoError(t, err)
	require.Len(t, publicUnread, 1, "public failure referencing services/triage/ wakes only triage's Builder")
	assert.Equal(t, "builder-2-abc", publicUnread[0].Handle)
	assert.Equal(t, NoticeVerificationRepair, publicUnread[0].NoticeKind)
	assert.NotEqual(t, holdoutUnread[1].Generation, publicUnread[0].Generation)

	// 3. Not-completed run wakes all Builder slots with NoticeVerificationRepair.
	notDoneRun := verifyrun.Run{
		Request: currentReq,
		State:   verifyrun.State{Kind: verifyrun.StateNotCompleted},
	}
	notDoneUnread, err := studioVerificationRepairUnread(saved, rec.systemEval, notDoneRun)
	require.NoError(t, err)
	require.Len(t, notDoneUnread, 2)
	assert.Equal(t, NoticeVerificationRepair, notDoneUnread[0].NoticeKind)
	assert.Equal(t, NoticeVerificationRepair, notDoneUnread[1].NoticeKind)

	// 4. End-to-end through assignmentGenerations + reopenStudioSlicesForRepair:
	// write the holdout-only run to runsDir, verify WorkerHasWork is true for ALL
	// slots + Unread emits holdout notices, then verify reopenStudioSlicesForRepair
	// reopens BOTH slices identically, clears AssembledCommit, and is idempotent.
	writeStudioRunOnDisk(t, runsDir, reportDir, holdoutRun)
	history, err := cp.readBuildRuns(t.Context(), rec.owner, saved)
	require.NoError(t, err)
	observed := WorkspaceTeam{Snapshot: &genhighbay.TeamSnapshot{Roles: []*genhighbay.TeamRoleState{
		{Role: "builder", Handle: "builder-1-abc", HasTerminal: true, TerminalManaged: true,
			State: "needs_you", Attention: "auth", Assignment: "nothing_owed"},
		{Role: "builder", Handle: "builder-2-abc", State: "unknown", Assignment: "unread"},
	}}}
	managed := observed.Snapshot.Roles[0]
	observed.ObservedWork = map[string]ObservedWorkspaceWork{
		managed.Handle: withFixturePrompt(managed, ObservedWorkspaceWork{AssignedTarget: genhighbay.BuildTargetID(targetID)}),
	}
	checked, checkedWork, err := cp.targetProgress(
		t.Context(), cp.currentWorkspaceDir(), projectBuilds{Current: &saved}, testerCheckReading{},
		rec, observed, buildVerificationEvidence{}, genhighbay.BuildDispositionKindBuilding,
	)
	require.NoError(t, err)
	assert.Empty(t, checked.AssignedWorkers, "the checked slices have no new work without a failed run")
	assert.Empty(t, checked.WorkerBlockers, "a finished Builder cannot block the build")
	requests := workspaceTerminalRequests(&projectChanges{workspaceTeam: observed, agentWork: checkedWork})
	require.Len(t, requests, 1, "the owner can still reach the prompt on the finished Builder")
	assert.Equal(t, "auth", requests[0].Kind)
	endedBuilder := *managed
	endedBuilder.State = "ended"
	endedBuilder.HasTerminal = false
	ended := WorkspaceTeam{
		Snapshot: &genhighbay.TeamSnapshot{Roles: []*genhighbay.TeamRoleState{&endedBuilder}},
		ObservedWork: map[string]ObservedWorkspaceWork{
			endedBuilder.Handle: {AssignedTarget: checked.Target.ID},
		},
	}
	endedState := &projectChanges{workspaceTeam: ended, agentWork: checkedWork}
	assert.Empty(t, workspaceTerminalRequests(endedState), "a stopped Builder whose slice passed needs no recovery")
	selected := projectStatusSelection{record: rec, builds: projectBuilds{Current: &saved}, build: &saved}
	require.NoError(t, cp.composeStatusAgentStates(t.Context(), selected, ended))
	assert.Empty(t, projectStatusRoleAttention(endedBuilder.Role, endedBuilder.AgentState))

	beforeRepair, repairWorkFacts, err := cp.targetProgress(
		t.Context(), cp.currentWorkspaceDir(), projectBuilds{Current: &saved}, testerCheckReading{},
		rec, observed, buildVerificationEvidence{runs: history}, genhighbay.BuildDispositionKindBuilding,
	)
	require.NoError(t, err)
	assert.Equal(t, "verification_failed", beforeRepair.Phase)
	require.Len(t, beforeRepair.AssignedWorkers, 2, "the saved acceptance failure assigns both checked slices for repair")
	require.Len(t, beforeRepair.WorkerBlockers, 1, "a missing terminal observation is not a recovery action")
	attention, ok := beforeRepair.WorkerBlockers[0].Blocker.AsNeedsAttention()
	require.True(t, ok, "a managed session needing attention has the same recovery as an attached one")
	assert.Equal(t, "auth", attention.Reason)
	require.NotNil(t, beforeRepair.Verification)
	assert.Equal(t, []*genhighbay.VerificationFailure{{Reason: "A private acceptance test did not pass."}},
		beforeRepair.Verification.LatestAttempt.FailureReasons)
	endedState.agentWork = repairWorkFacts
	requests = workspaceTerminalRequests(endedState)
	require.Len(t, requests, 1, "a failed run routed to the stopped Builder needs recovery")
	assert.Equal(t, endedBuilder.Handle, requests[0].Handle)
	assert.Equal(t, "error", requests[0].Kind)
	selected.evidence.runs = history
	require.NoError(t, cp.composeStatusAgentStates(t.Context(), selected, ended))
	assert.Equal(t, "The Builder needs your attention.", projectStatusRoleAttention(endedBuilder.Role, endedBuilder.AgentState))

	restartingTeam := WorkspaceTeam{
		Snapshot: &genhighbay.TeamSnapshot{Roles: []*genhighbay.TeamRoleState{
			{Role: "builder", Handle: "builder-1-abc", State: "ended", Assignment: "no_work"},
		}},
		EndedManagedWorkers: map[string]WorkerRestartAttempt{"builder-1-abc": {}},
	}
	whileRestarting, restartingWork, err := cp.targetProgress(
		t.Context(), cp.currentWorkspaceDir(), projectBuilds{Current: &saved}, testerCheckReading{},
		rec, restartingTeam, buildVerificationEvidence{runs: history}, genhighbay.BuildDispositionKindBuilding,
	)
	require.NoError(t, err)
	assert.Empty(t, whileRestarting.WorkerBlockers,
		"a saved repair starts the ended managed Builder before its observed assignment refreshes")
	assert.Empty(t, workspaceTerminalRequests(&projectChanges{workspaceTeam: restartingTeam, agentWork: restartingWork}))
	assert.Equal(t, genhighbay.AgentStateKindStarting, restartingTeam.Snapshot.Roles[0].AgentState.Kind())

	restartingTeam.EndedManagedWorkers["builder-1-abc"] = WorkerRestartAttempt{
		TargetID: beforeRepair.Target.ID, Generation: holdoutUnread[0].Generation,
	}
	afterRestartFails, failedRestartWork, err := cp.targetProgress(
		t.Context(), cp.currentWorkspaceDir(), projectBuilds{Current: &saved}, testerCheckReading{},
		rec, restartingTeam, buildVerificationEvidence{runs: history}, genhighbay.BuildDispositionKindBuilding,
	)
	require.NoError(t, err)
	require.Len(t, afterRestartFails.WorkerBlockers, 1)
	_, isEndedManaged := afterRestartFails.WorkerBlockers[0].Blocker.AsEndedManaged()
	assert.True(t, isEndedManaged, "a failed automatic start still needs manual recovery")
	requests = workspaceTerminalRequests(&projectChanges{workspaceTeam: restartingTeam, agentWork: failedRestartWork})
	require.Len(t, requests, 1)
	assert.Equal(t, "builder-1-abc", requests[0].Handle)

	restartingTeam.EndedManagedWorkers["builder-1-abc"] = WorkerRestartAttempt{}
	withClosure := projectBuilds{Current: &saved, Finished: []finishedBuild{{
		ChangeID: saved.ChangeID, StartedAt: saved.StartedAt.Add(-time.Hour),
		Builders: &closedBuilderWork{Revision: saved.RequestRevision, Handles: []string{"builder-1-abc"}},
	}}}
	_, closureWork, err := cp.targetProgress(
		t.Context(), cp.currentWorkspaceDir(), withClosure, testerCheckReading{},
		rec, restartingTeam, buildVerificationEvidence{runs: history}, genhighbay.BuildDispositionKindBuilding,
	)
	require.NoError(t, err)
	requests = workspaceTerminalRequests(&projectChanges{workspaceTeam: restartingTeam, agentWork: closureWork})
	require.Len(t, requests, 1, "an unread closure takes precedence over the repair and does not start a Builder")
	assert.Equal(t, "builder-1-abc", requests[0].Handle)

	assignments, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	assert.True(t, assignments.BuilderHasWork)
	assert.True(t, assignments.WorkerHasWork["builder-1-abc"])
	assert.True(t, assignments.WorkerHasWork["builder-2-abc"])
	require.Len(t, assignments.Unread, 2)
	assert.Equal(t, NoticeVerificationHoldout, assignments.Unread[0].NoticeKind)
	assert.Equal(t, NoticeVerificationHoldout, assignments.Unread[1].NoticeKind)

	ownerPrincipal := Principal{ID: "alice@example.com", CallerID: "builder-1-abc", Kind: CallerBuilder}
	needsRepair1, err := cp.slotHasUnrepairedStudioFailure(t.Context(), saved, rec, ownerPrincipal.ID, 1)
	require.NoError(t, err)
	assert.True(t, needsRepair1)
	needsRepair2, err := cp.slotHasUnrepairedStudioFailure(t.Context(), saved, rec, ownerPrincipal.ID, 2)
	require.NoError(t, err)
	assert.True(t, needsRepair2)

	// A restarted Builder for Slot 2 sees that the exact failed run needs its slice.
	_, err = testwriter.MakeCopy(t.Context(), cp.activeWorkspaceDir,
		testwriter.BuilderSlotRole(2), testwriter.SliceBranch(saved.Number, "triage"), g0)
	require.NoError(t, err)
	slot2Ctx := WithPrincipal(t.Context(), Principal{ID: "alice@example.com", CallerID: "builder-2-abc", Kind: CallerBuilder})
	slot2Work, err := builderStateForTest(cp, slot2Ctx)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.BuilderWorkKindRepair, slot2Work.kind)
	assert.Equal(t, card.ChangeID, slot2Work.held.file.ChangeID)

	require.NoError(t, reopenBuilderRepairForTest(cp, t.Context(), ownerPrincipal, card.ChangeID, cp.activeWorkspaceDir))
	cp.mu.RLock()
	reopenedHoldout, found, err := cp.cards.loadOpenBuild()
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, found)
	assert.Empty(t, reopenedHoldout.AssembledCommit, "holdout repair reopen must clear AssembledCommit")
	assert.Equal(t, holdoutRun.Request.RunID, reopenedHoldout.LastRepairedRunID)
	repairWork := reopenedHoldout.builderWork(1)
	require.NotNil(t, repairWork)
	assert.Equal(t, holdoutRun.Request.RunID, repairWork.RepairRunID)
	afterRead := reopenedHoldout
	afterRead.Slices = slices.Clone(reopenedHoldout.Slices)
	afterRead.Slices[0].Read, afterRead.Slices[0].RepairNoticeKind = true, ""
	assert.Equal(t, repairWork, afterRead.builderWork(1), "reading a repair keeps its checklist identity")
	reopenedHoldout.Paused = true
	duringRepair, _, err := cp.targetProgress(
		t.Context(), cp.currentWorkspaceDir(), projectBuilds{Current: &reopenedHoldout}, testerCheckReading{},
		rec, WorkspaceTeam{}, buildVerificationEvidence{runs: history}, genhighbay.BuildDispositionKindBuilding,
	)
	require.NoError(t, err)
	assert.Equal(t, "repairing", duringRepair.Phase)
	assert.True(t, duringRepair.Paused)
	require.NotNil(t, duringRepair.Verification)
	assert.Equal(t, holdoutRun.Request.RunID, duringRepair.Verification.LatestAttempt.RunID)
	assert.False(t, duringRepair.Verification.LatestAttempt.InputsCurrent)
	reopenedHoldout.Paused = false
	require.Len(t, reopenedHoldout.Slices, 2)
	for _, sl := range reopenedHoldout.Slices {
		assert.Equal(t, "active", sl.State, "holdout-only failure must reopen every slice identically")
		assert.Empty(t, sl.SliceCommit)
		assert.False(t, sl.Read)
		assert.Equal(t, NoticeVerificationHoldout, sl.RepairNoticeKind)
	}
	// Even after Slot 1 marks its reopened slice read before Supervise polls,
	// sibling Slot 2 still receives NoticeVerificationHoldout in assignmentGenerations.
	reopenedHoldout.Slices[0].Read = true
	cp.mu.Lock()
	saveErr = cp.cards.saveOpenBuild(reopenedHoldout)
	cp.mu.Unlock()
	require.NoError(t, saveErr)
	afterEarlyReopen, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	require.Len(t, afterEarlyReopen.Unread, 1)
	assert.Equal(t, "builder-2-abc", afterEarlyReopen.Unread[0].Handle)
	assert.Equal(t, NoticeVerificationHoldout, afterEarlyReopen.Unread[0].NoticeKind)
	t.Run("unreadable result leaves saved repair actionable", func(t *testing.T) {
		resultPath := filepath.Join(runsDir, holdoutRun.Request.RunID, "result.json")
		result, err := os.ReadFile(resultPath)
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, os.WriteFile(resultPath, result, 0o600)) })
		require.NoError(t, os.WriteFile(resultPath, []byte("{"), 0o600))

		assigned, err := cp.assignmentGenerations(t.Context())
		require.NoError(t, err)
		assert.Equal(t, afterEarlyReopen.Unread, assigned.Unread)
		team := WorkspaceTeam{
			Snapshot: &genhighbay.TeamSnapshot{Roles: []*genhighbay.TeamRoleState{
				{Role: "builder", Handle: "builder-2-abc", State: "ended", Assignment: "no_work"},
			}},
			EndedManagedWorkers: map[string]WorkerRestartAttempt{"builder-2-abc": {}},
		}
		held := heldBuild{file: reopenedHoldout, record: rec}
		started, evidence, err := cp.readStartedBuildAt(t.Context(), rec.owner, held, "")
		require.NoError(t, err)
		require.Equal(t, genhighbay.BuildDispositionKindVerificationUnreadable, started.Taking.Kind())
		progress, work, err := cp.targetProgress(
			t.Context(), cp.currentWorkspaceDir(), projectBuilds{Current: &reopenedHoldout}, testerCheckReading{},
			rec, team, evidence, started.Taking.Kind(),
		)
		require.NoError(t, err)
		assert.Empty(t, progress.WorkerBlockers)
		assert.Empty(t, workspaceTerminalRequests(&projectChanges{workspaceTeam: team, agentWork: work}))
		assert.Equal(t, genhighbay.AgentStateKindStarting, team.Snapshot.Roles[0].AgentState.Kind())
	})

	holdoutAssignment, err := getBuilderMaterial(cp, slot2Ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"A private acceptance test did not pass."}, holdoutAssignment.Findings)

	// 5. Targeted public failure referencing services/triage/ wakes & reopens ONLY
	// triage (slot 2), preserving intake (slot 1) as "checked".
	saved.LastRepairedRunID = ""
	cp.mu.Lock()
	saveErr = cp.cards.saveOpenBuild(saved)
	cp.mu.Unlock()
	require.NoError(t, saveErr)
	publicTriageRun.Request.RunID = strings.Repeat("b", 32)
	publicTriageRun.Request.AcceptedAt = startedAt.Add(3 * time.Minute)
	writeStudioRunOnDisk(t, runsDir, reportDir, publicTriageRun)

	slot1NeedsPublic, err := cp.slotHasUnrepairedStudioFailure(t.Context(), saved, rec, ownerPrincipal.ID, 1)
	require.NoError(t, err)
	assert.False(t, slot1NeedsPublic, "clean intake slot 1 must not be marked for triage public failure")
	slot2NeedsPublic, err := cp.slotHasUnrepairedStudioFailure(t.Context(), saved, rec, ownerPrincipal.ID, 2)
	require.NoError(t, err)
	assert.True(t, slot2NeedsPublic)

	require.NoError(t, reopenBuilderRepairForTest(cp, t.Context(), ownerPrincipal, card.ChangeID, cp.activeWorkspaceDir))
	cp.mu.RLock()
	reopenedPublic, found, err := cp.cards.loadOpenBuild()
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, found)
	assert.Empty(t, reopenedPublic.AssembledCommit)
	assert.Equal(t, publicTriageRun.Request.RunID, reopenedPublic.LastRepairedRunID)
	assert.Equal(t, "checked", reopenedPublic.Slices[0].State, "clean sibling intake must remain checked")
	assert.NotEmpty(t, reopenedPublic.Slices[0].SliceCommit)
	assert.Equal(t, "active", reopenedPublic.Slices[1].State, "failing triage slice must reopen to active")
	assert.Equal(t, 2, reopenedPublic.Slices[1].WorkerSlot)
	assert.Equal(t, NoticeVerificationRepair, reopenedPublic.Slices[1].RepairNoticeKind)
	assert.Empty(t, reopenedPublic.Slices[1].SliceCommit)

	// A local check can fail during the repair without resolving the public
	// verification finding that reopened the slice.
	const publicFinding = "services/triage/service.go returned 500"
	intakeWaiting, err := builderStateForTest(cp, WithPrincipal(t.Context(), ownerPrincipal))
	require.NoError(t, err)
	assert.Equal(t, genhighbay.BuilderWorkKindWaiting, intakeWaiting.kind, "intake has no triage repair")
	assert.Equal(t, "sibling_slices", intakeWaiting.reason)
	triage, err := getBuilderMaterial(cp, slot2Ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{publicFinding}, triage.Findings)
	const localFinding = "The triage package did not compile."
	require.NoError(t, cp.saveFailedSliceCheck(reopenedPublic.AttemptID, 2, "triage", 1, localFinding))
	triage, err = getBuilderMaterial(cp, slot2Ctx)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{publicFinding, localFinding}, triage.Findings)
	require.NoError(t, cp.recordUnsealedPassingSliceCheck(reopenedPublic.AttemptID, 2, "triage"))
	triage, err = getBuilderMaterial(cp, slot2Ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{publicFinding}, triage.Findings)

	// Updating dependencies advances the target of this same repair. The
	// failed run still explains the assignment while the base is prepared
	// and after its commit is published.
	withDependencies := mustOpenBuildFile(t, cp)
	dependency := withDependencies.Targets[0].buildTarget
	dependency.ID, err = newStudioAttemptID()
	require.NoError(t, err)
	dependency.Cause = buildTargetDependencies
	generation := withDependencies.BaseGeneration + 1
	withDependencies.PendingBaseGen = &pendingBaseGeneration{
		Generation: generation, Target: &dependency, GoMod: "module example.com/shop\n",
	}
	withDependencies.TargetSetup = buildTargetSetup{State: "preparing", Step: "prepare_base"}
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &withDependencies})
	work, err := builderStateForTest(cp, slot2Ctx)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.BuilderWorkKindWaiting, work.kind)
	assert.Equal(t, "target_setup", work.reason)
	assert.Equal(t, withDependencies.LastRepairedRunID, work.held.file.LastRepairedRunID)

	const intakeCarry = "The intake slice did not pass on the new dependency base."
	applyCommittedBaseGeneration(&withDependencies, generation, g0,
		map[string]transplantedSliceOutcome{"intake": {
			finding: intakeCarry,
		}}, nil)
	withDependencies.Targets = append(withDependencies.Targets, publishedBuildTarget{buildTarget: dependency, BaseCommit: g0})
	withDependencies.TargetSetup = buildTargetSetup{State: "ready"}
	withDependencies.TestWriter, withDependencies.ReportNumber = testWriterAssignment{State: testsAssigned}, 0
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &withDependencies})
	triage, err = getBuilderMaterial(cp, slot2Ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{publicFinding}, triage.Findings)
	require.NotNil(t, triage.BaseGeneration)
	assert.Equal(t, generation, *triage.BaseGeneration)
	// Intake now has active work on the new base. Only triage can see the
	// verification finding that reopened the repair.
	_, err = testwriter.MakeCopy(t.Context(), cp.activeWorkspaceDir,
		testwriter.BuilderSlotRole(1), testwriter.SliceBranch(withDependencies.Number, "intake"), g0)
	require.NoError(t, err)
	intake, err := getBuilderMaterial(cp, WithPrincipal(t.Context(), ownerPrincipal))
	require.NoError(t, err)
	assert.Equal(t, []string{intakeCarry}, intake.Findings)

	// 6. An earlier PASSED current run must NEVER be erased by a newer failed run.
	passedRun := verifyrun.Run{
		Request: currentReq,
		State: verifyrun.State{
			Kind:   verifyrun.StateCompleted,
			Report: makeReport(true, true, "", ""),
		},
	}
	passedRun.Request.RunID = strings.Repeat("c", 32)
	passedRun.Request.AcceptedAt = startedAt.Add(2 * time.Minute)
	writeStudioRunOnDisk(t, runsDir, reportDir, passedRun)
	saved.LastRepairedRunID = ""
	cp.mu.Lock()
	saveErr = cp.cards.saveOpenBuild(saved)
	cp.mu.Unlock()
	require.NoError(t, saveErr)

	history, err = cp.readBuildRuns(t.Context(), rec.owner, saved)
	require.NoError(t, err)
	reviewReady := passingTargetRun(saved, eligibleBuildRuns(saved, history))
	require.NotNil(t, reviewReady)
	assert.Equal(t, passedRun.Request.RunID, reviewReady.Request.RunID)
	ready, _, err := cp.targetProgress(
		t.Context(), cp.currentWorkspaceDir(), projectBuilds{Current: &saved}, testerCheckReading{},
		rec, WorkspaceTeam{}, buildVerificationEvidence{runs: history}, genhighbay.BuildDispositionKindPassed,
	)
	require.NoError(t, err)
	assert.Equal(t, "review_ready", ready.Phase)
	require.NotNil(t, ready.Verification)
	assert.Equal(t, publicTriageRun.Request.RunID, ready.Verification.LatestAttempt.RunID)
	assert.Equal(t, 3, ready.Verification.LatestAttempt.Number)
	assert.Equal(t, []*genhighbay.VerificationFailure{{
		Reason: "services/triage/service.go returned 500", ServiceKey: new("triage"),
		Check: &genhighbay.VerificationCheckLocation{ScenarioID: "public_flow", CheckIndex: 0},
	}},
		ready.Verification.LatestAttempt.FailureReasons)

	latestFailed, err := cp.latestCurrentStudioFailedRun(t.Context(), saved, rec, ownerPrincipal.ID)
	require.NoError(t, err)
	assert.Nil(t, latestFailed, "an earlier PASSED current run must prevent any later failed run from reopening slices")
	require.NoError(t, reopenBuilderRepairForTest(cp, t.Context(), ownerPrincipal, card.ChangeID, cp.activeWorkspaceDir))
	cp.mu.RLock()
	preservedPassed, found, err := cp.cards.loadOpenBuild()
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, assembled, preservedPassed.AssembledCommit, "passed build must keep its AssembledCommit intact")

	// An assignment cannot consume a repair read for a run from an older target.
	staleRun := publicTriageRun
	staleRun.Request.RunID = strings.Repeat("e", 32)
	staleRun.Request.StoryContext.TargetID = strings.Repeat("f", 32)
	writeStudioRunOnDisk(t, runsDir, reportDir, staleRun)
	reopenedPublic.LastRepairedRunID = staleRun.Request.RunID
	saveProjectTargetFixture(t, cp, projectBuilds{Current: &reopenedPublic})
	triage, err = getBuilderMaterial(cp, slot2Ctx)
	assert.ErrorContains(t, err, "the saved verification run does not belong to this Builder repair")
	assert.Nil(t, triage)
	assert.False(t, mustOpenBuildFile(t, cp).Slices[1].Read)
}

// TestStudioRepairReopenAvoidsWorktreeBranchCollisionAndClosureSymlinks verifies:
//   - reopenStudioSlicesForRepair keeps each Builder slot's most recently
//     checked slice (the branch currently checked out in .highbay-build-<slot>)
//     pinned to that exact slot on both 2-of-3 public failures and holdout-only
//     reopens so no sibling worktree collides on git switch;
//   - sibling Builder unread repair generation stays identical before and after
//     reopen so Supervise does not send duplicate pings; and
//   - diffContractClosureEntries rejects symlinked closure roots and *_gen.go
//     files injected inside design/ or services/*/design/.
func TestStudioRepairReopenAvoidsWorktreeBranchCollisionAndClosureSymlinks(t *testing.T) {
	t.Parallel()

	// 1. Closure diff enforces full directory-tree immutability (including nested
	// go.mod, *_test.go, *_gen.go, testdata, hidden files) and rejects non-regular
	// closure roots (including docs).
	baseEntries := map[string]committedTreeEntry{
		"design/design.go":                          {mode: "100644", oid: strings.Repeat("1", 40)},
		"services/alpha/design/templates/prompt.md": {mode: "100644", oid: strings.Repeat("a", 40)},
	}
	candEntries := map[string]committedTreeEntry{
		"design/design.go":                          {mode: "100644", oid: strings.Repeat("1", 40)},
		"design/extra_gen.go":                       {mode: "100644", oid: strings.Repeat("2", 40)},
		"design/hack_test.go":                       {mode: "100644", oid: strings.Repeat("8", 40)},
		"gen/alpha/go.mod":                          {mode: "100644", oid: strings.Repeat("9", 40)},
		"services/alpha/design/x_gen.go":            {mode: "100644", oid: strings.Repeat("3", 40)},
		"services/alpha/design/templates/prompt.md": {mode: "100644", oid: strings.Repeat("b", 40)},
		"services/ghost":                            {mode: "120000", oid: strings.Repeat("4", 40)},
		"services/ghost/design":                     {mode: "120000", oid: strings.Repeat("5", 40)},
		"docs/design.md":                            {mode: "100644", oid: strings.Repeat("b", 40)},
		"docs":                                      {mode: "120000", oid: strings.Repeat("a", 40)},
		"docs/design":                               {mode: "120000", oid: strings.Repeat("6", 40)},
		"services/alpha/regular_impl.go":            {mode: "100644", oid: strings.Repeat("7", 40)},
	}
	baseEntries["api/public/entry.go"] = committedTreeEntry{mode: "100644", oid: strings.Repeat("1", 40)}
	candEntries["api/public/entry.go"] = committedTreeEntry{mode: "100644", oid: strings.Repeat("2", 40)}
	candEntries["api/public/extra_gen.go"] = committedTreeEntry{mode: "100644", oid: strings.Repeat("3", 40)}
	candEntries["api/public/helpers/source.go"] = committedTreeEntry{mode: "100644", oid: strings.Repeat("3", 40)}
	diffs := diffContractClosureEntries(baseEntries, candEntries, "api/public")
	assert.Equal(t, []string{
		"api/public/entry.go",
		"api/public/extra_gen.go",
		"design/extra_gen.go",
		"design/hack_test.go",
		"docs",
		"docs/design",
		"gen/alpha/go.mod",
		"services/alpha/design/templates/prompt.md",
		"services/alpha/design/x_gen.go",
		"services/ghost",
		"services/ghost/design",
	}, diffs)

	// 2. 3-slice (intake, triage, audit) / 2-worker-slot repair reopen:
	// Slot 1 checked intake (t+1m) then audit (t+3m) -> .highbay-build-1 holds audit.
	// Slot 2 checked triage (t+2m) -> .highbay-build-2 holds triage.
	runsDir := t.TempDir()
	reportDir := t.TempDir()
	cp := newBuildControlPlane(t, Options{
		BuildCacheDir:   t.TempDir(),
		RunsDir:         runsDir,
		WrittenTestRuns: &WrittenTestRuns{ReportDir: reportDir, Timeout: time.Minute},
	})
	card := buildableChange(t, cp, "chg-worktree-collision")
	inventory := make(importguard.Inventory)
	for _, key := range []string{"intake", "triage", "audit"} {
		inventory[key] = importguard.Service{
			ServiceLocation: importguard.HighbayServiceLocation(key),
			ServicePackageOwnership: importguard.ServicePackageOwnership{
				ServicePackage: "gen/" + key,
				Generated:      []string{},
				Clients:        []string{},
			},
		}
	}
	inventoryJSON, err := json.Marshal(inventory)
	require.NoError(t, err)
	projectBase := productionBuildGit(t, cp.currentWorkspaceDir(), "rev-parse", "HEAD")
	g0 := writeAssignmentInventoryFixture(t, cp, projectBase, string(inventoryJSON))
	assembled := strings.Repeat("2", 40)
	testsCommit := strings.Repeat("3", 40)
	startedAt := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	t1 := startedAt.Add(1 * time.Minute)
	t2 := startedAt.Add(2 * time.Minute)
	t3 := startedAt.Add(3 * time.Minute)

	cp.mu.RLock()
	rec, found, err := cp.cards.load(card.ChangeID)
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, found)

	madeFrom := madeFromSnapshot{Start: madeFromStart{Write: 1, ProjectCommit: g0}}
	if rec.madeFrom != nil {
		madeFrom = *rec.madeFrom
	}
	baseSaved := buildFile{
		ChangeID:           card.ChangeID,
		RequestRevision:    card.RequestRevision,
		StartedAt:          startedAt,
		Number:             1,
		Base:               g0,
		DesignCommit:       strings.Repeat("d", 40),
		MadeFrom:           madeFrom,
		Answers:            []*genhighbay.ConfirmedAnswer{},
		Examples:           []*genhighbay.AcceptanceExample{},
		PreservedBehaviors: []string{},
		Roles:              buildRolesBuilderAndTestWriter,
		Builder:            builderAssignment{Read: true},
		TestWriter:         testWriterAssignment{State: testsAccepted, Commit: testsCommit, CheckedAt: t1, Read: true},
		AttemptID:          "attempt-wt",
		BaseGeneration:     1,
		BaseCommits:        map[int]string{0: g0, 1: g0},
		AssembledCommit:    assembled,
		WorkerSlots: []savedBuilderWorkerSlot{
			{Slot: 1, Handle: "builder-1"},
			{Slot: 2, Handle: "builder-2"},
		},
		Slices: []sliceAssignment{
			{
				ServiceKey: "intake", State: "checked", WorkerSlot: 1, WorkerHandle: "builder-1",
				BaseGeneration: 1, SliceCommit: strings.Repeat("4", 40), TreeDigest: strings.Repeat("5", 40),
				ProofDigest: strings.Repeat("6", 64), LastCheckAt: &t1, Read: true,
			},
			{
				ServiceKey: "triage", State: "checked", WorkerSlot: 2, WorkerHandle: "builder-2",
				BaseGeneration: 1, SliceCommit: strings.Repeat("7", 40), TreeDigest: strings.Repeat("8", 40),
				ProofDigest: strings.Repeat("9", 64), LastCheckAt: &t2, Read: true,
			},
			{
				ServiceKey: "audit", State: "checked", WorkerSlot: 1, WorkerHandle: "builder-1",
				BaseGeneration: 1, SliceCommit: strings.Repeat("a", 40), TreeDigest: strings.Repeat("b", 40),
				ProofDigest: strings.Repeat("c", 64), LastCheckAt: &t3, Read: true,
			},
		},
	}
	targetID := addVerificationTargetFixture(t, &baseSaved)
	gen1 := 1
	ownerPrincipal := Principal{ID: "alice@example.com", CallerID: "builder-1", Kind: CallerBuilder}
	makeRun := func(runID string, accepted time.Time, publicPassed, holdoutPassed bool, publicDiag string) verifyrun.Run {
		t.Helper()
		exitCode := 1
		if publicPassed && holdoutPassed {
			exitCode = 0
		}
		art := []eval.Artifact{
			{Name: "candidate:intake", URI: "sha256:a"},
			{Name: "candidate:triage", URI: "sha256:b"},
			{Name: "candidate:audit", URI: "sha256:c"},
		}
		rep, rErr := verify.Assemble(
			verify.Binding{
				CandidateCommit: assembled, RequestRevision: card.RequestRevision,
				SuiteID: "suite", SuiteCommit: testsCommit,
				Artifacts: map[string]string{"intake": "a", "triage": "b", "audit": "c"}, Environment: "sim",
			},
			verify.Suite{
				ID: "suite", Environment: "sim",
				Scenarios: []verify.Scenario{{ID: "pub", Holdout: false}, {ID: "hold", Holdout: true}},
			},
			eval.Report{
				SuiteID: "suite", Passed: publicPassed && holdoutPassed,
				Scenarios: []eval.ScenarioReport{
					{ID: "pub", StartedAt: accepted, Passed: publicPassed, Result: &eval.Result{Artifacts: art, Checks: []eval.Check{{Name: "c", Passed: publicPassed, Diagnostic: publicDiag}}}},
					{ID: "hold", StartedAt: accepted, Passed: holdoutPassed, Result: &eval.Result{Artifacts: art, Checks: []eval.Check{{Name: "h", Passed: holdoutPassed, Diagnostic: "holdout"}}}},
				},
			},
			exitCode,
		)
		require.NoError(t, rErr)
		return verifyrun.Run{
			Request: verifyrun.Request{
				RunID: runID, Owner: ownerPrincipal.ID, ChangeID: card.ChangeID, AcceptedAt: accepted,
				Plan: verify.Plan{
					CandidateCommit: assembled, BaseCommit: g0, RequestRevision: card.RequestRevision,
					SuiteCommit: testsCommit, Tests: verify.TestsWritten, ReportDir: reportDir,
				},
				StoryContext: verifyrun.StoryContext{
					State: verifyrun.StoryRecorded, BuildNumber: 1, BuildStartedAt: startedAt,
					TargetID: targetID, BaseGeneration: &gen1,
					CheckedServices: []string{"intake", "triage", "audit"},
					ServiceLocations: map[string]importguard.ServiceLocation{
						"intake": importguard.HighbayServiceLocation("intake"),
						"triage": importguard.HighbayServiceLocation("triage"),
						"audit":  importguard.HighbayServiceLocation("audit"),
					},
				},
			},
			State: verifyrun.State{Kind: verifyrun.StateCompleted, Report: rep},
		}
	}

	saveOpen := func(b buildFile) {
		t.Helper()
		cp.mu.Lock()
		sErr := cp.cards.saveOpenBuild(b)
		cp.mu.Unlock()
		require.NoError(t, sErr)
	}

	// Case A: 2-of-3 public failure (services/intake/ + services/audit/, NOT triage).
	// Slot 1 MUST keep audit (currently checked out in .highbay-build-1); Slot 2 gets intake!
	saveOpen(baseSaved)
	pubRun := makeRun(strings.Repeat("d", 32), startedAt.Add(4*time.Minute), false, true, "services/intake/a.go and services/audit/b.go failed")
	writeStudioRunOnDisk(t, runsDir, reportDir, pubRun)

	require.NoError(t, reopenBuilderRepairForTest(cp, t.Context(), ownerPrincipal, card.ChangeID, cp.activeWorkspaceDir))
	cp.mu.RLock()
	reopenedPub, found, err := cp.cards.loadOpenBuild()
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, "active", reopenedPub.Slices[2].State)
	assert.Equal(t, 1, reopenedPub.Slices[2].WorkerSlot, "Slot 1 must keep currently checked-out audit branch")
	assert.Equal(t, "checked", reopenedPub.Slices[1].State, "clean triage stays checked")
	assert.Equal(t, "active", reopenedPub.Slices[0].State)
	assert.Equal(t, 2, reopenedPub.Slices[0].WorkerSlot, "idle Slot 2 takes intake (not audit)")

	// Case B: Holdout-only failure reopening all 3 slices.
	// Slot 1 MUST keep audit, Slot 2 MUST keep triage, and intake enters queued.
	// Also verify Slot 2's unread generation matches before and after reopen (no duplicate ping).
	saveOpen(baseSaved)
	holdRun := makeRun(strings.Repeat("e", 32), startedAt.Add(5*time.Minute), true, false, "")
	writeStudioRunOnDisk(t, runsDir, reportDir, holdRun)

	beforeReopen, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	var slot2BeforeGen string
	for _, u := range beforeReopen.Unread {
		if u.Handle == "builder-2" {
			slot2BeforeGen = u.Generation
		}
	}
	require.NotEmpty(t, slot2BeforeGen)

	require.NoError(t, reopenBuilderRepairForTest(cp, t.Context(), ownerPrincipal, card.ChangeID, cp.activeWorkspaceDir))
	cp.mu.RLock()
	reopenedHold, found, err := cp.cards.loadOpenBuild()
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, "active", reopenedHold.Slices[2].State)
	assert.Equal(t, 1, reopenedHold.Slices[2].WorkerSlot, "Slot 1 keeps audit on holdout reopen")
	assert.Equal(t, "active", reopenedHold.Slices[1].State)
	assert.Equal(t, 2, reopenedHold.Slices[1].WorkerSlot, "Slot 2 keeps triage on holdout reopen")
	assert.Equal(t, "queued", reopenedHold.Slices[0].State, "earlier intake slice enters queued rather than colliding with Slot 1's worktree")
	assert.Empty(t, reopenedHold.Slices[0].RepairNoticeKind, "queued slice must leave RepairNoticeKind empty so claiming it generates a fresh per-service wakeup")

	afterReopen, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	var slot2AfterGen string
	for _, u := range afterReopen.Unread {
		if u.Handle == "builder-2" {
			slot2AfterGen = u.Generation
		}
	}
	assert.Equal(t, slot2BeforeGen, slot2AfterGen, "pre-reopen and post-reopen repair generation must match to prevent duplicate sibling pings")

	// When Slot 1 finishes audit and claims queued intake, intake MUST generate a
	// fresh unread generation distinct from Slot 1's initial holdout wakeup.
	var slot1InitialGen string
	for _, u := range beforeReopen.Unread {
		if u.Handle == "builder-1" {
			slot1InitialGen = u.Generation
		}
	}
	require.NotEmpty(t, slot1InitialGen)
	reopenedHold.Slices[2].State = "checked"
	reopenedHold.Slices[2].SliceCommit = strings.Repeat("a", 40)
	reopenedHold.Slices[2].TreeDigest = strings.Repeat("b", 40)
	reopenedHold.Slices[2].ProofDigest = strings.Repeat("c", 64)
	reopenedHold.Slices[2].Read = true
	reopenedHold.Slices[2].RepairNoticeKind = ""
	reopenedHold.Slices[0].State = "active"
	reopenedHold.Slices[0].WorkerSlot = 1
	reopenedHold.Slices[0].WorkerHandle = "builder-1"
	reopenedHold.Slices[0].Read = false
	saveOpen(reopenedHold)
	afterClaimQueued, err := cp.assignmentGenerations(t.Context())
	require.NoError(t, err)
	var slot1QueuedGen string
	for _, u := range afterClaimQueued.Unread {
		if u.Handle == "builder-1" {
			slot1QueuedGen = u.Generation
		}
	}
	require.NotEmpty(t, slot1QueuedGen)
	assert.NotEqual(t, slot1InitialGen, slot1QueuedGen, "claiming a queued slice must emit a fresh wakeup digest")

	// Case C: Real Git worktrees beat equalized LastCheckAt timestamps (e.g. after
	// update_dependencies stamps all transplanted slices with identical now).
	// Create real worktrees where .highbay-build-1 holds highbay/build-1-intake
	// (lower index) and .highbay-build-2 holds highbay/build-1-triage while
	// intake and audit share identical LastCheckAt == t3.
	wtWorkspace := cp.activeWorkspaceDir
	productionBuildGit(t, wtWorkspace, "branch", "highbay/build-1-intake")
	productionBuildGit(t, wtWorkspace, "branch", "highbay/build-1-triage")
	productionBuildGit(t, wtWorkspace, "branch", "highbay/build-1-audit")
	productionBuildGit(t, wtWorkspace, "worktree", "add", filepath.Join(wtWorkspace, ".highbay-build-1"), "highbay/build-1-intake")
	productionBuildGit(t, wtWorkspace, "worktree", "add", filepath.Join(wtWorkspace, ".highbay-build-2"), "highbay/build-1-triage")

	equalized := baseSaved
	equalized.Slices = slices.Clone(baseSaved.Slices)
	equalized.Slices[0].LastCheckAt = &t3
	equalized.Slices[2].LastCheckAt = &t3
	saveOpen(equalized)
	pubEqRun := makeRun(strings.Repeat("f", 32), startedAt.Add(6*time.Minute), false, true, "services/intake/a.go and services/audit/b.go failed")
	writeStudioRunOnDisk(t, runsDir, reportDir, pubEqRun)

	require.NoError(t, reopenBuilderRepairForTest(cp, t.Context(), ownerPrincipal, card.ChangeID, cp.activeWorkspaceDir))
	cp.mu.RLock()
	reopenedEq, found, err := cp.cards.loadOpenBuild()
	cp.mu.RUnlock()
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, 1, reopenedEq.Slices[0].WorkerSlot, "real Git worktree holding intake must pin intake to Slot 1 even with equalized LastCheckAt")
	assert.Equal(t, 2, reopenedEq.Slices[2].WorkerSlot, "idle Slot 2 takes non-checked-out audit without colliding with .highbay-build-1")
}

// studioVerificationManifests adds the current checkout's service listener to
// the committed verification fixture. Go records the checksum for that one
// synthetic archive. The fixture lists the published dependencies used when
// the generated candidate commands compile and run.
func studioVerificationManifests(t *testing.T) map[string]string {
	t.Helper()
	origCacheBytes, err := exec.CommandContext(t.Context(), "go", "env", "GOMODCACHE").Output()
	require.NoError(t, err)
	origCache := strings.TrimSpace(string(origCacheBytes))
	require.NotEmpty(t, origCache)
	ver, err := testmodule.UniqueSyntheticVersion("v0.99.0-test-cp")
	require.NoError(t, err)
	if err := testmodule.SweepStaleSyntheticVersions(origCache, "v0.99.0-test-cp", 24*time.Hour); err != nil {
		t.Logf("sweep stale synthetic module versions: %v", err)
	}
	releaseVersion, err := testmodule.LockSyntheticVersion(origCache, ver)
	require.NoError(t, err)
	// Register cleanup now, before any later setup step can stop the test:
	// a failed setup must not leave a locked synthetic version behind.
	t.Cleanup(func() {
		removeErr := testmodule.RemoveSyntheticVersion(origCache, ver)
		if removeErr != nil {
			t.Logf("remove synthetic module version: %v", removeErr)
		}
		if err := releaseVersion(removeErr == nil); err != nil {
			t.Logf("release synthetic module version lock: %v", err)
		}
	})

	repoRoot, err := filepath.Abs("../..")
	require.NoError(t, err)

	proxyDir := t.TempDir()
	modVerDir := filepath.Join(proxyDir, "github.com", "goadesign", "highbay", "@v")
	require.NoError(t, os.MkdirAll(modVerDir, 0o700))

	minMod := []byte("module github.com/goadesign/highbay\n\ngo 1.27.3\n")
	require.NoError(t, os.WriteFile(filepath.Join(modVerDir, ver+".mod"), minMod, 0o600))
	infoJSON := fmt.Sprintf(`{"Version":%q,"Time":"2026-11-30T00:00:00Z"}`, ver)
	require.NoError(t, os.WriteFile(filepath.Join(modVerDir, ver+".info"), []byte(infoJSON), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(modVerDir, "list"), []byte(ver+"\n"), 0o600))

	// Stage only go.mod and verify/service so the temporary proxy archive does
	// not pull Highbay's server-side dependencies into the test module.
	modStage := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(modStage, "go.mod"), minMod, 0o600))
	svcDir := filepath.Join(modStage, "verify", "service")
	require.NoError(t, os.MkdirAll(svcDir, 0o700))
	listenerRaw, err := os.ReadFile(filepath.Join(repoRoot, "verify", "service", "listener.go"))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(svcDir, "listener.go"), listenerRaw, 0o600))

	zipFile, err := os.Create(filepath.Join(modVerDir, ver+".zip"))
	require.NoError(t, err)
	zipErr := modzip.CreateFromDir(zipFile, module.Version{Path: "github.com/goadesign/highbay", Version: ver}, modStage)
	closeErr := zipFile.Close()
	require.NoError(t, zipErr)
	require.NoError(t, closeErr)

	const runtimeModule = "github.com/goadesign/highbay"
	manifests := testmodule.FixtureManifests(t, "testdata/studio-verification")
	manifests["go.mod"] += "\nrequire " + runtimeModule + " " + ver + "\n"
	dir := t.TempDir()
	writeWorkspaceFiles(t, dir, manifests)
	download := exec.CommandContext(t.Context(), "go", "mod", "download", runtimeModule+"@"+ver)
	download.Dir = dir
	download.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=file://"+proxyDir, "GOSUMDB=off")
	output, err := download.CombinedOutput()
	require.NoError(t, err, "%s", output)
	return testmodule.FixtureManifests(t, dir)
}

// commitStudioMutation exports baseCommit into a temporary staging tree, writes
// files, creates a commit parented on baseCommit, and records refs/heads/<branch>.
func commitStudioMutation(t *testing.T, repo, baseCommit, branch string, files map[string]string) string {
	t.Helper()
	stage := t.TempDir()
	treeDir := filepath.Join(stage, "tree")
	require.NoError(t, os.MkdirAll(treeDir, 0o700))
	require.NoError(t, exportCommitToDir(t.Context(), repo, baseCommit, treeDir))
	for rel, content := range files {
		full := filepath.Join(treeDir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o700))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
	}
	commit, err := commitStagedModuleTree(t.Context(), repo, "", baseCommit, treeDir, filepath.Join(stage, "commit.index"), "mutate "+branch)
	require.NoError(t, err)
	_, err = runGitWrite(t.Context(), repo, "update-ref", "refs/heads/"+branch, commit)
	require.NoError(t, err)
	return commit
}

// commitStudioDeletion exports baseCommit, removes relPath, and commits on branch.
func commitStudioDeletion(t *testing.T, repo, baseCommit, branch, relPath string) string {
	t.Helper()
	stage := t.TempDir()
	treeDir := filepath.Join(stage, "tree")
	require.NoError(t, os.MkdirAll(treeDir, 0o700))
	require.NoError(t, exportCommitToDir(t.Context(), repo, baseCommit, treeDir))
	require.NoError(t, os.Remove(filepath.Join(treeDir, filepath.FromSlash(relPath))))
	commit, err := commitStagedModuleTree(t.Context(), repo, "", baseCommit, treeDir, filepath.Join(stage, "commit.index"), "delete "+relPath)
	require.NoError(t, err)
	_, err = runGitWrite(t.Context(), repo, "update-ref", "refs/heads/"+branch, commit)
	require.NoError(t, err)
	return commit
}

// writeStudioRunOnDisk persists a completed verification run (request.json +
// result.json in runsDir and <digest>.json in reportDir) for assignmentGenerations tests.
func writeStudioRunOnDisk(t *testing.T, runsDir, reportDir string, run verifyrun.Run) {
	t.Helper()
	dir := filepath.Join(runsDir, run.Request.RunID)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	reqRaw, err := json.Marshal(run.Request)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "request.json"), reqRaw, 0o600))
	repRaw, err := json.Marshal(run.State.Report)
	require.NoError(t, err)
	digest := run.State.Report.Digest
	require.NotEmpty(t, digest)
	require.NoError(t, os.WriteFile(filepath.Join(reportDir, digest+".json"), repRaw, 0o600))
	resRaw, err := json.Marshal(verifyrun.Result{
		Kind:         verifyrun.ResultReport,
		ReportDigest: digest,
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "result.json"), resRaw, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "lock"), nil, 0o600))
}
