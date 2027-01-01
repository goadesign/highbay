// This file tests 4-layer System Studio build lifecycle invariants:
// immutable highbay/base-<n>-g0 synthesis, 1-worker (|S| == 1..2) sequential
// slice pulls, min(|S|, 4) (|S| >= 3) parallel Builder worker slots, working-tree
// vs. commit slice checks and path ownership, g0 -> g1 UpdateDependencies with
// dirty-tree protection, checked-slice transplantation, DesignDeps invariance
// refusal, PendingBaseGen startup crash recovery, and |S| == 0 Tester-only builds.
package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/designversion"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/internal/verify"
)

type (
	// studioDesignSeed shares one real evaluation. Each caller gets its own
	// authored files and dependencies so edits cannot leak into another test.
	studioDesignSeed struct {
		// once guards evaluation of this design only.
		once sync.Once
		// result is read-only after evaluation.
		result *designeval.SystemEvaluation
	}

	// studioGenerationSeed shares the real generator output for the fixed
	// two-service starter. Build setup publishes it into each test's own repo.
	studioGenerationSeed struct {
		once      sync.Once
		inputs    map[string]string
		generated map[string][]byte
	}

	// studioTeamTracker wraps teamServiceFixture to record registered BuildFolders and populate handles.
	studioTeamTracker struct {
		*teamServiceFixture
		// mu guards registered.
		mu sync.Mutex
		// registered holds the latest BuildFolders passed to RegisterBuildRoles.
		registered BuildFolders
	}
)

var (
	// studioBuildSeed shares the module manifests across both designs. Tests
	// that only edit source files need neither a repository nor an evaluation.
	studioBuildSeed struct {
		// module guards the read of both fixture manifests.
		module sync.Once
		// goMod and goSum pin every import shared by the two designs.
		goMod, goSum string
		// starter holds the committed repository, including its eval module.
		starter cachedFixtureTree
		// two and five are evaluated independently by their build tests.
		two, five studioDesignSeed
		// twoServiceGeneration supplies files to tests of what happens after generation.
		twoServiceGeneration studioGenerationSeed
		// cacheOnce creates a cache only when the runner supplies none.
		cacheOnce sync.Once
		// privateCache belongs to this test binary and is removed by TestMain.
		privateCache string
		// privateCacheErr reports a failed allocation to every fixture caller.
		privateCacheErr error
	}
)

// TestStudioBuildGoSumPresence distinguishes a committed empty file from a
// draft empty file that adds no checksum lines to a project without go.sum.
func TestStudioBuildGoSumPresence(t *testing.T) {
	t.Parallel()
	sum, present := studioBuildGoSum(map[string]string{"go.sum": ""}, "", nil)
	assert.True(t, present, "a committed empty file remains present")
	assert.Empty(t, sum)

	sum, present = studioBuildGoSum(nil, "", nil)
	assert.False(t, present, "an empty draft checksum file adds nothing to an absent file")
	assert.Empty(t, sum)
}

// TestStudioBuildCombinesProjectAndDesignChecksums reads the generated Build's
// checksum file when the real generator needs new checksums from the draft.
func TestStudioBuildCombinesProjectAndDesignChecksums(t *testing.T) {
	t.Parallel()
	repo, _, cp := newStudioBuildHarness(t)
	files, evaluation, dependencies, goMod := studioTwoServiceDesign(t)
	files["go.sum"] = studioBuildSeed.goSum
	const goaPrefix = "goa.design/goa/v3 "
	designLines := strings.Split(strings.TrimSpace(files["go.sum"]), "\n")
	projectLines := slices.DeleteFunc(slices.Clone(designLines), func(line string) bool {
		return strings.HasPrefix(line, goaPrefix)
	})
	starting := strings.Join(append(projectLines, studioProjectChecksum), "\n") + "\n"
	combined := append(designLines, studioProjectChecksum)
	slices.Sort(combined)
	require.Contains(t, files["go.sum"], goaPrefix)
	require.NotContains(t, starting, goaPrefix)
	require.NoError(t, os.WriteFile(filepath.Join(repo, "go.sum"), []byte(starting), 0o600))
	productionBuildGit(t, repo, "add", "--", "go.sum")
	productionBuildGit(t, repo, "commit", "-m", "Save project checksums")
	base := productionBuildGit(t, repo, "rev-parse", "HEAD")
	card := confirmStudioChange(t, cp, "chg-sums", base, files, goMod, dependencies, evaluation)
	_, err := addSingleAgreement(cp, asCaller(studioOwner, CallerUser), &genhighbay.BuildAgreement{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
	})
	require.NoError(t, err, "the real generator needs the draft checksums in readonly module mode")
	generated := waitForGitRef(t, repo, "refs/heads/"+testwriter.BaseBranch(1, 0))
	got, found, err := readGitBlob(t.Context(), repo, generated, "go.sum")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, strings.Join(combined, "\n")+"\n", string(got))
}

// TestStudioBuildTwoServicesSequentialAndOwnership verifies that |S| == 2
// registers 1 sequential Builder worker (.highbay-build) + Tester (.highbay-tests),
// enforces slice path ownership, distinguishes uncommitted working-tree checks
// from committed slice proofs, pulls the queued second slice automatically, and
// assembles highbay/build-<n>.
func TestStudioBuildTwoServicesSequentialAndOwnership(t *testing.T) {

	daemon := newFakeCheckGo(t)
	var missingHostSum atomic.Bool
	daemon.onRun = func(command *checkGoCommand) (string, string, int) {
		if missingHostSum.Load() && command.Args[0] == "list" {
			if slices.Contains(command.Args, "-mod=mod") {
				missingHostSum.Store(false)
				return "", "", 0
			}
			return "", "missing go.sum entry for verification host dependency\n", 1
		}
		return "", "", 0
	}

	repo, team, cp := newStudioBuildHarness(t, func(opts *Options) { opts.CheckHelper = daemon.checkHelper(t) })
	head := productionBuildGit(t, repo, "rev-parse", "HEAD")

	twoFiles, twoEval, twoDeps, goMod := studioTwoServiceDesign(t)
	card := confirmStudioChange(t, cp, "chg-two-svc", head, twoFiles, goMod, twoDeps, twoEval)

	userCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})
	register := team.register
	team.register = func(ctx context.Context, folders BuildFolders) error {
		require.True(t, cp.mu.TryRLock(), "role registration must not hold the card lock")
		saved, found, err := cp.cards.loadOpenBuild()
		cp.mu.RUnlock()
		require.NoError(t, err)
		require.True(t, found, "role registration follows the durable save")
		assert.NotEmpty(t, saved.AttemptID)
		assert.Len(t, saved.Slices, 2)
		return register(ctx, folders)
	}
	team.start = func(ctx context.Context) (*genhighbay.ProjectTeam, error) {
		release, obtained := cp.acquireAllBuilderSlotTurns()
		require.True(t, obtained, "window work must release every builder slot turn")
		release()
		select {
		case cp.workingCopyTurn <- struct{}{}:
			<-cp.workingCopyTurn
		default:
			t.Error("window work retained the copy turn")
		}
		require.True(t, cp.mu.TryRLock(), "window work must release the card lock")
		cp.mu.RUnlock()
		_, getErr := cp.GetBuild(userCtx, &genhighbay.GetBuildPayload{ChangeID: card.ChangeID})
		assert.NoError(t, getErr)
		_, bounded := ctx.Deadline()
		assert.False(t, bounded, "StartAgents receives its own server-owned lifetime")
		return &genhighbay.ProjectTeam{Team: "team", Roles: []*genhighbay.ProjectTeamRole{}, Step: "Read the fixture assignments."}, nil
	}
	startRes, err := addSingleAgreement(cp, userCtx, &genhighbay.BuildAgreement{
		ChangeID:        card.ChangeID,
		RequestRevision: card.RequestRevision,
	})
	require.NoError(t, err)
	assert.Equal(t, card.RequestRevision, startRes.Build.RequestRevision)
	assert.True(t, startRes.Build.InForce)
	assert.False(t, startRes.Build.Builder.Read)
	assert.False(t, startRes.Build.TestWriter.Read)
	assert.Equal(t, genhighbay.WrittenTestProgressKindAssigned, startRes.Build.TestWriter.Tests.Kind())
	startedAt, err := time.Parse(time.RFC3339Nano, startRes.Build.StartedAt)
	require.NoError(t, err)
	assert.WithinDuration(t, time.Now(), startedAt, time.Minute)
	assert.Equal(t, startRes.Build, mustStartedBuild(t, cp, userCtx, card.ChangeID))
	require.NotNil(t, startRes.Build.BaseGeneration)
	assert.Equal(t, 0, *startRes.Build.BaseGeneration)
	require.Len(t, startRes.Build.Slices, 2)
	assert.Equal(t, "alpha", startRes.Build.Slices[0].ServiceKey)
	assert.Equal(t, "active", startRes.Build.Slices[0].State)
	assert.Equal(t, "beta", startRes.Build.Slices[1].ServiceKey)
	assert.Equal(t, "queued", startRes.Build.Slices[1].State)

	// Verify 1 Builder worker (slot 0) + Tester were registered.
	var sliceRegs SliceBuilders
	require.IsType(t, SliceBuilders{}, team.lastRegisteredFolders())
	sliceRegs = team.lastRegisteredFolders().(SliceBuilders)
	require.Len(t, sliceRegs.Builders, 1)
	assert.Equal(t, 0, sliceRegs.Builders[0].Slot)
	assert.NotEmpty(t, sliceRegs.TestWriterFolder)

	// Verify highbay/base-1-g0 exists and Tester copy starts on g0.
	g0 := waitForGitRef(t, repo, "refs/heads/"+testwriter.BaseBranch(1, 0))
	assert.NotEqual(t, head, g0)
	testsCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "tester", Kind: CallerTestWriter})
	twAssign, err := getTestWriterMaterial(cp, testsCtx)
	require.NoError(t, err)
	assert.Equal(t, g0, strings.TrimSpace(productionBuildGit(t, twAssign.WorkingFolder, "rev-parse", "HEAD")))

	builderCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "builder", Kind: CallerBuilder})
	assign1, err := getBuilderMaterial(cp, builderCtx)
	require.NoError(t, err)
	require.NotNil(t, assign1.ServiceKey)
	assert.Equal(t, "alpha", *assign1.ServiceKey)
	assert.Equal(t, testwriter.SliceBranch(1, "alpha"), assign1.Branch)
	assert.Equal(t, 0, *assign1.BaseGeneration)

	missingHostSum.Store(true)
	hostCheck, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	hostCheckDone := requireCheckCompleted(t, hostCheck)
	assert.False(t, hostCheckDone.Passed)
	assert.Contains(t, hostCheckDone.Message, "missing go.sum entry for verification host dependency")
	_, err = cp.UpdateDependencies(builderCtx)
	require.NoError(t, err)
	require.False(t, missingHostSum.Load(), "update_dependencies must resolve the verifier's target")
	draft := filepath.Join(assign1.WorkingFolder, "services", "alpha", "draft.go")
	require.NoError(t, os.WriteFile(draft, []byte("package alpha\n"), 0o600))
	repaired, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	assert.True(t, requireCheckCompleted(t, repaired).Passed)
	require.NoError(t, os.Remove(draft))

	// An added Go file in the agreed package fails before the check reads it.
	const companion = "design/late_gen.go"
	companionPath := filepath.Join(assign1.WorkingFolder, companion)
	require.NoError(t, os.WriteFile(companionPath, []byte("invalid Go source\n"), 0o600))
	refusedDesign, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	assert.False(t, requireCheckCompleted(t, refusedDesign).Passed)
	preflightOutput, err := cp.ReadCheckOutput(builderCtx, &genhighbay.ReadCheckOutputPayload{OpID: &refusedDesign.OpID})
	require.NoError(t, err)
	assert.Contains(t, preflightOutput.Text, companion+" is part of the agreed Goa design")
	require.NoError(t, os.Remove(companionPath))

	// 1. Disallowed working-tree edit (cmd/alpha/main.go) fails CheckProject!
	mainPath := filepath.Join(assign1.WorkingFolder, "services", "alpha", "cmd", "alpha", "main.go")
	origMain, mainReadErr := os.ReadFile(mainPath)
	hadMain := mainReadErr == nil
	require.NoError(t, os.MkdirAll(filepath.Dir(mainPath), 0o700))
	require.NoError(t, os.WriteFile(mainPath, append(origMain, []byte("package main\n// mutated\n")...), 0o600))
	badCheck, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	badCheckDone := requireCheckCompleted(t, badCheck)
	assert.False(t, badCheckDone.Passed)
	assert.Contains(t, badCheckDone.Message, "Slice ownership check failed")
	assert.Contains(t, badCheckDone.Message, "services/alpha/cmd/alpha/main.go")
	if hadMain {
		require.NoError(t, os.WriteFile(mainPath, origMain, 0o600))
	} else {
		require.NoError(t, os.RemoveAll(filepath.Join(assign1.WorkingFolder, "services", "alpha", "cmd")))
	}

	// Failed CheckProject transitions alpha to needs_changes while keeping it assigned on slot 0.
	afterBadBuild, err := cp.GetBuild(userCtx, &genhighbay.GetBuildPayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	afterBadStarted, ok := afterBadBuild.Build.AsStarted()
	require.True(t, ok)
	assert.Equal(t, "needs_changes", afterBadStarted.Slices[0].State)
	assert.GreaterOrEqual(t, afterBadStarted.Slices[0].FindingCount, 1)
	needsChangesAssign, err := getBuilderMaterial(cp, builderCtx)
	require.NoError(t, err)
	require.NotNil(t, needsChangesAssign.ServiceKey)
	assert.Equal(t, "alpha", *needsChangesAssign.ServiceKey)
	assert.NotEmpty(t, needsChangesAssign.Findings)

	// 2. Valid uncommitted edit in services/alpha/handler.go passes working-tree check
	// without sealing SliceCommit yet, and clears the stale needs_changes findings.
	alphaHandler := filepath.Join(assign1.WorkingFolder, "services", "alpha", "handler.go")
	require.NoError(t, os.WriteFile(alphaHandler, []byte("package alpha\n\nconst Ready = true\n"), 0o600))
	wtCheck, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	wtCheckDone := requireCheckCompleted(t, wtCheck)
	assert.True(t, wtCheckDone.Passed)
	assert.Contains(t, wtCheckDone.Message, "uncommitted files were present when check_project started")

	afterWTBuild, err := cp.GetBuild(userCtx, &genhighbay.GetBuildPayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	afterWTStarted, ok := afterWTBuild.Build.AsStarted()
	require.True(t, ok)
	assert.Equal(t, "active", afterWTStarted.Slices[0].State, "passing uncommitted check must clear needs_changes")
	assert.Equal(t, 0, afterWTStarted.Slices[0].FindingCount)
	require.NotNil(t, afterWTStarted.Slices[0].LastCheckPassed)
	assert.True(t, *afterWTStarted.Slices[0].LastCheckPassed)
	afterWTAssign, err := getBuilderMaterial(cp, builderCtx)
	require.NoError(t, err)
	assert.Empty(t, afterWTAssign.Findings)

	// Verify slice target scoping passed ./services/alpha/... (never ./services/beta/...).
	lastArgs := daemon.lastTestArgs()
	assert.Contains(t, lastArgs, "./services/alpha/...")
	assert.NotContains(t, lastArgs, "./...")

	// 3. Commit on highbay/build-1-alpha and call CheckProject -> seals alpha and claims queued beta!
	productionBuildGit(t, assign1.WorkingFolder, "add", "services/alpha/handler.go")
	productionBuildGit(t, assign1.WorkingFolder, "commit", "-m", "Implement alpha")
	sealedAlpha, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	sealedAlphaDone := requireCheckCompleted(t, sealedAlpha)
	assert.True(t, sealedAlphaDone.Passed)
	assert.Contains(t, sealedAlphaDone.Message, `Assigned next queued slice "beta"`)

	// 4. GetBuilderAssignment switches .highbay-build to highbay/build-1-beta.
	assign2, err := getBuilderMaterial(cp, builderCtx)
	require.NoError(t, err)
	require.NotNil(t, assign2.ServiceKey)
	assert.Equal(t, "beta", *assign2.ServiceKey)
	assert.Equal(t, testwriter.SliceBranch(1, "beta"), assign2.Branch)

	betaHandler := filepath.Join(assign2.WorkingFolder, "services", "beta", "handler.go")
	require.NoError(t, os.WriteFile(betaHandler, []byte("package beta\n\nconst Ready = true\n"), 0o600))
	productionBuildGit(t, assign2.WorkingFolder, "add", "services/beta/handler.go")
	productionBuildGit(t, assign2.WorkingFolder, "commit", "-m", "Implement beta")

	// A Git ref lock failure during candidate assembly leaves beta active and
	// retryable rather than stranding allSlicesCheckedAt with empty AssembledCommit.
	buildLockPath := strings.TrimSpace(productionBuildGit(
		t, repo, "rev-parse", "--path-format=absolute", "--git-path", "refs/heads/"+testwriter.BuilderRole.Branch(1)+".lock",
	))
	require.NoError(t, os.MkdirAll(filepath.Dir(buildLockPath), 0o700))
	require.NoError(t, os.WriteFile(buildLockPath, []byte("locked\n"), 0o600))
	_, asmFailErr := cp.CheckProject(builderCtx)
	require.ErrorContains(t, asmFailErr, "assemble Studio candidate after slice beta passed (call check_project again)")
	afterAsmFail, err := cp.GetBuild(userCtx, &genhighbay.GetBuildPayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	asmFailStarted, ok := afterAsmFail.Build.AsStarted()
	require.True(t, ok)
	assert.Equal(t, "active", asmFailStarted.Slices[1].State, "failed assembly must not persist checked slice without AssembledCommit")
	assert.Nil(t, asmFailStarted.TargetProgress.AssembledCommit)
	require.NoError(t, os.Remove(buildLockPath))

	sealedBeta, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	sealedBetaDone := requireCheckCompleted(t, sealedBeta)
	assert.True(t, sealedBetaDone.Passed)
	assert.Contains(t, sealedBetaDone.Message, "assembled candidate commit")

	assert.Empty(t, sealedBetaDone.NextActions, "Highbay owns the next step once it assembles")
	finished := mustStartedBuild(t, cp, userCtx, card.ChangeID)
	require.NotNil(t, finished.TargetProgress.AssembledCommit)
	assembled := *finished.TargetProgress.AssembledCommit
	assert.Equal(t, assembled, strings.TrimSpace(productionBuildGit(t, repo, "rev-parse", "refs/heads/"+testwriter.BuilderRole.Branch(1))))
	assert.Contains(t, productionBuildGit(t, repo, "show", assembled+":services/alpha/handler.go"), "const Ready = true")
	assert.Contains(t, productionBuildGit(t, repo, "show", assembled+":services/beta/handler.go"), "const Ready = true")

	// 5. Once every slice assigned to slot 0 is checked, both check_project and
	// update_dependencies return HTTP 409 conflict through the generated transport.
	srv := httptest.NewServer(NewHTTPHandler(cp, fixtureCredentials(map[string]Principal{
		"builder-tok": {ID: studioOwner, CallerID: "builder", Kind: CallerBuilder},
	})))
	defer srv.Close()
	for _, endpoint := range []string{"/workspace/check", "/workspace/dependencies"} {
		req, reqErr := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+endpoint, nil)
		require.NoError(t, reqErr)
		req.Header.Set("Authorization", "Bearer builder-tok")
		resp, doErr := http.DefaultClient.Do(req)
		require.NoError(t, doErr)
		body, readErr := io.ReadAll(resp.Body)
		require.NoError(t, errors.Join(readErr, resp.Body.Close()))
		assert.Equal(t, http.StatusConflict, resp.StatusCode, "%s body: %s", endpoint, string(body))
		assert.Contains(t, string(body), `"name":"conflict"`)
	}

	// 6. After DropBuild on an in-flight Studio build (before candidate assembly),
	// every late slice-check path (saveFailedSliceCheck, recordUnsealedPassingSliceCheck,
	// recordStudioSliceCheck, and commitStudioCandidateAssembly after DropBuild
	// races createStudioCandidateCommit) sees activeBuildFound == false and leaves
	// both build.json and refs/heads/highbay/build-<n> untouched.
	_, err = cp.DropBuild(userCtx, &genhighbay.DropBuildPayload{
		ChangeID:  card.ChangeID,
		StartedAt: startRes.Build.StartedAt,
	})
	require.NoError(t, err)

	card2 := confirmStudioChange(t, cp, "chg-two-svc-drop", head, twoFiles, goMod, twoDeps, twoEval)
	startRes2, err := addSingleAgreement(cp, userCtx, &genhighbay.BuildAgreement{
		ChangeID:        card2.ChangeID,
		RequestRevision: card2.RequestRevision,
	})
	require.NoError(t, err)
	replacement, err := cp.GetBuilderAssignment(builderCtx)
	require.NoError(t, err)
	replaced, ok := replacement.Work.AsReplaced()
	require.True(t, ok, "Builder outcome: %s", replacement.Work.Kind())
	assert.Equal(t, card.ChangeID, replaced.ChangeID)
	assert.Equal(t, card2.ChangeID, replaced.ReplacementChangeID)

	assign2Alpha, err := getBuilderMaterial(cp, builderCtx)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(assign2Alpha.WorkingFolder, "services", "alpha", "handler.go"), []byte("package alpha\n\nconst Ready = true\n"), 0o600))
	productionBuildGit(t, assign2Alpha.WorkingFolder, "add", "services/alpha/handler.go")
	productionBuildGit(t, assign2Alpha.WorkingFolder, "commit", "-m", "Implement alpha in build 2")
	sealed2Alpha, err := cp.CheckProject(builderCtx)
	require.NoError(t, err)
	require.True(t, requireCheckCompleted(t, sealed2Alpha).Passed)

	assign2Beta, err := getBuilderMaterial(cp, builderCtx)
	require.NoError(t, err)
	require.NotNil(t, assign2Beta.ServiceKey)
	require.Equal(t, "beta", *assign2Beta.ServiceKey)
	require.NoError(t, os.WriteFile(filepath.Join(assign2Beta.WorkingFolder, "services", "beta", "handler.go"), []byte("package beta\n\nconst Ready = true\n"), 0o600))
	productionBuildGit(t, assign2Beta.WorkingFolder, "add", "services/beta/handler.go")
	productionBuildGit(t, assign2Beta.WorkingFolder, "commit", "-m", "Implement beta in build 2")

	ready2Beta, err := cp.builderCopyReadyForSlot(builderCtx, "", "check_project", 0)
	require.NoError(t, err)
	snap2Beta, err := cp.prepareStudioSliceCheckSnapshot(t.Context(), ready2Beta)
	require.NoError(t, err)
	require.NoError(t, cp.saveFailedSliceCheck(ready2Beta.build.file.AttemptID, 0, "beta", 1, "pre-drop failure"))

	cp.mu.RLock()
	preDrop2, hasPreDrop2, loadErr := cp.cards.loadOpenBuild()
	cp.mu.RUnlock()
	require.NoError(t, loadErr)
	require.True(t, hasPreDrop2)
	require.Equal(t, "needs_changes", preDrop2.Slices[1].State)
	require.Equal(t, &sliceCheckFailure{Count: 1, Message: "pre-drop failure"}, preDrop2.Slices[1].LatestCheckFailure)

	// Prepare a merged candidate commit object before dropping build 2 to exercise
	// the exact race window where DropBuild lands while createStudioCandidateCommit runs.
	stagedForRace := preDrop2
	stagedForRace.Slices = slices.Clone(preDrop2.Slices)
	stagedForRace.Slices[1].State = "checked"
	stagedForRace.Slices[1].SliceCommit = snap2Beta.commit
	stagedForRace.Slices[1].LatestCheckFailure = nil
	unpubCandidateOID, err := createStudioCandidateCommit(t.Context(), repo, stagedForRace)
	require.NoError(t, err)

	_, err = cp.DropBuild(userCtx, &genhighbay.DropBuildPayload{
		ChangeID:  card2.ChangeID,
		StartedAt: startRes2.Build.StartedAt,
	})
	require.NoError(t, err)

	require.NoError(t, cp.saveFailedSliceCheck(preDrop2.AttemptID, 0, "beta", 2, "late failure after drop"))
	require.NoError(t, cp.recordUnsealedPassingSliceCheck(preDrop2.AttemptID, 0, "beta"))
	lateRes := &genhighbay.ProjectCheckCompleted{Passed: true, Message: "ok"}
	require.NoError(t, cp.recordStudioSliceCheck(t.Context(), ready2Beta, snap2Beta, "op-late-drop", lateRes))
	require.NoError(t, cp.commitStudioCandidateAssembly(
		t.Context(), ready2Beta, stagedForRace, "beta", preDrop2.Slices[1].WorkerHandle,
		snap2Beta.baseGen, snap2Beta.commit, unpubCandidateOID,
		func(sl *sliceAssignment) {
			sl.State = "checked"
			sl.SliceCommit = snap2Beta.commit
			sl.TreeDigest = preDrop2.Slices[0].TreeDigest
			sl.ProofDigest = preDrop2.Slices[0].ProofDigest
			sl.Findings = nil
			sl.FindingCount = 0
			sl.LatestCheckFailure = nil
		},
		func(string, string, int) error { return nil },
		lateRes,
	))

	cp.mu.RLock()
	afterDrop2, hasAfterDrop2, loadErr := cp.cards.loadOpenBuild()
	cp.mu.RUnlock()
	require.NoError(t, loadErr)
	require.True(t, hasAfterDrop2)
	assert.Equal(t, "needs_changes", afterDrop2.Slices[1].State)
	assert.Equal(t, 1, afterDrop2.Slices[1].openFindingCount())
	assert.Equal(t, preDrop2.Slices[1].LatestCheckFailure, afterDrop2.Slices[1].LatestCheckFailure)
	assert.Empty(t, afterDrop2.AssembledCommit)
	published, err := copyBranchExists(t.Context(), repo, testwriter.BuilderRole.Branch(2))
	require.NoError(t, err)
	assert.False(t, published, "dropped build 2 must never publish refs/heads/%s", testwriter.BuilderRole.Branch(2))
}

// TestStudioWorkerPlanUsesTheCurrentParallelLimit checks the slot planner
// before it assigns queued services. The plan for an existing build stays
// separate from the next read of the project's preference.
func TestStudioWorkerPlanUsesTheCurrentParallelLimit(t *testing.T) {
	t.Parallel()
	cp := &ControlPlane{}
	team := &teamServiceFixture{}
	first, err := cp.planStudioWorkerSlots(t.Context(), team, 5)
	require.NoError(t, err)
	require.Len(t, first, 4)

	require.NoError(t, team.SaveParallelBuilderLimit(t.Context(), 2))
	second, err := cp.planStudioWorkerSlots(t.Context(), team, 5)
	require.NoError(t, err)
	require.Len(t, second, 2)
	assert.Len(t, first, 4)

	testOnly, err := cp.planStudioWorkerSlots(t.Context(), team, 0)
	require.NoError(t, err)
	assert.Empty(t, testOnly)
}

// TestStudioBuildFiveServicesFourWorkersBaseGenAndRecovery verifies:
//   - |S| == 5 spawns min(|S|, 4) = 4 parallel Builder workers (.highbay-build-1..4)
//     with s5 queued and pulled automatically by the first finishing worker;
//   - g0 -> g1 UpdateDependencies: rechecks s1 from its saved commit and
//     preserves its open checkout, rebases clean active caller s3 onto g1,
//     leaves dirty active s2 worktree
//     untouched with CopyOffBranch recovery prose until committed, and rejects
//     DesignDeps-changing manifest edits;
//   - PendingBaseGen startup crash recovery reconciles highbay/base-<n>-g<k+1>.
func TestStudioBuildFiveServicesFourWorkersBaseGenAndRecovery(t *testing.T) {

	var tidyMutate func(workDir string)
	daemon := newFakeCheckGo(t)
	daemon.onRun = func(c *checkGoCommand) (string, string, int) {
		if len(c.Args) >= 2 && c.Args[0] == "list" && c.Args[1] == "-mod=mod" && tidyMutate != nil {
			tidyMutate(c.Dir)
		}
		return "", "", 0
	}

	repo, team, cp := newStudioBuildHarness(t, func(opts *Options) { opts.CheckHelper = daemon.checkHelper(t) })
	head := productionBuildGit(t, repo, "rev-parse", "HEAD")
	fiveFiles, fiveEval, fiveDeps, goMod := studioFiveServiceDesign(t)
	card := confirmStudioChange(t, cp, "chg-five-svc", head, fiveFiles, goMod, fiveDeps, fiveEval)

	userCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})
	startRes, err := addSingleAgreement(cp, userCtx, &genhighbay.BuildAgreement{
		ChangeID:        card.ChangeID,
		RequestRevision: card.RequestRevision,
	})
	require.NoError(t, err)
	require.Len(t, startRes.Build.Slices, 5)

	sliceRegs, ok := team.lastRegisteredFolders().(SliceBuilders)
	require.True(t, ok)
	require.Len(t, sliceRegs.Builders, 4, "|S| == 5 must register min(5, 4) == 4 parallel Builder slots")
	for i := 0; i < 4; i++ {
		assert.Equal(t, i+1, sliceRegs.Builders[i].Slot)
		assert.Equal(t, "active", startRes.Build.Slices[i].State)
	}
	assert.Equal(t, "queued", startRes.Build.Slices[4].State)

	bCtx := func(slot int) context.Context {
		return WithPrincipal(t.Context(), Principal{
			ID:       studioOwner,
			CallerID: fmt.Sprintf("builder-%d", slot),
			Kind:     CallerBuilder,
		})
	}

	// All 4 parallel slots join their initial slice branches (s1..s4).
	assigns := make([]*genhighbay.BuilderAssignment, 5)
	for slot := 1; slot <= 4; slot++ {
		a, aErr := getBuilderMaterial(cp, bCtx(slot))
		require.NoError(t, aErr)
		assigns[slot] = a
		assert.Equal(t, fmt.Sprintf("s%d", slot), *a.ServiceKey)
	}

	// Slot 1 finishes s1 -> automatically claims queued s5!
	commitSliceWork(t, assigns[1].WorkingFolder, "s1", "v1")
	chk1, err := cp.CheckProject(bCtx(1))
	require.NoError(t, err)
	chk1Done := requireCheckCompleted(t, chk1)
	assert.True(t, chk1Done.Passed)
	assert.Contains(t, chk1Done.Message, `Assigned next queued slice "s5"`)

	// The next assignment has not moved the checked service's open checkout.
	s1Folder := assigns[1].WorkingFolder
	s1Branch := testwriter.SliceBranch(1, "s1")
	s1Head := productionBuildGit(t, s1Folder, "rev-parse", "HEAD")
	s1Index := productionBuildGit(t, s1Folder, "rev-parse", "--path-format=absolute", "--git-path", "index")
	s1Manifest := filepath.Join(s1Folder, "go.mod")
	const laterPath = "services/s1/after_check.go"
	const laterText = "package s1\n// saved after Highbay checked this service\n"
	require.NoError(t, os.WriteFile(filepath.Join(s1Folder, laterPath), []byte(laterText), 0o600))
	indexBefore, err := os.ReadFile(s1Index)
	require.NoError(t, err)
	manifestBefore, err := os.ReadFile(s1Manifest)
	require.NoError(t, err)

	// Slot 2 owns a commit and more edits on its assigned slice branch.
	commitSliceWork(t, assigns[2].WorkingFolder, "s2", "implementation")
	s2Head := productionBuildGit(t, assigns[2].WorkingFolder, "rev-parse", "HEAD")
	dirtyFile := filepath.Join(assigns[2].WorkingFolder, "services", "s2", "dirty.go")
	require.NoError(t, os.WriteFile(dirtyFile, []byte("package s2\n// uncommitted work\n"), 0o600))
	dirtyCheck, err := cp.CheckProject(bCtx(2))
	require.NoError(t, err)
	assert.True(t, requireCheckCompleted(t, dirtyCheck).Passed)
	assert.Empty(t, mustOpenBuildFile(t, cp).CopyReviews, "an in-scope check must not ask the person to review the Builder's work")

	// 1. Slot 3 attempts UpdateDependencies that alters DesignDeps (goa.design/model version) -> REFUSED & restored!
	tidyMutate = func(srcDir string) {
		modFile := filepath.Join(srcDir, "go.mod")
		raw, rErr := os.ReadFile(modFile)
		if rErr == nil {
			mutated := strings.Replace(string(raw), "goa.design/model ", "goa.design/model v0.0.0-invalid ", 1)
			require.NoError(t, os.WriteFile(modFile, []byte(mutated), 0o600))
		}
	}
	_, err = cp.UpdateDependencies(bCtx(3))
	require.Error(t, err, "manifest altering DesignDeps must be rejected")
	liveModAfterReject, err := os.ReadFile(filepath.Join(assigns[3].WorkingFolder, "go.mod"))
	require.NoError(t, err)
	assert.NotContains(t, string(liveModAfterReject), "v0.0.0-invalid", "rejected manifest must be restored to g0")

	// 2. Slot 3 runs valid UpdateDependencies (tidying go.mod comment/formatting without changing DesignDeps) -> advances g0 -> g1!
	tidyMutate = func(srcDir string) {
		modFile := filepath.Join(srcDir, "go.mod")
		raw, rErr := os.ReadFile(modFile)
		if rErr == nil {
			require.NoError(t, os.WriteFile(modFile, append(raw, []byte("\n// runtime tidy g1\n")...), 0o600))
		}
	}
	updRes, err := cp.UpdateDependencies(bCtx(3))
	tidyMutate = nil
	require.NoError(t, err)
	assert.Contains(t, updRes.FilesWritten, "go.mod")

	buildAfterG1, err := cp.GetBuild(userCtx, &genhighbay.GetBuildPayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	startedG1, ok := buildAfterG1.Build.AsStarted()
	require.True(t, ok)
	require.NotNil(t, startedG1.BaseGeneration)
	assert.Equal(t, 1, *startedG1.BaseGeneration)
	g1 := strings.TrimSpace(productionBuildGit(t, repo, "rev-parse", "refs/heads/"+testwriter.BaseBranch(1, 1)))
	require.Equal(t, "checked", startedG1.Slices[0].State, "s1 passed on g1 while its Builder's copy was still open")
	assert.Equal(t, 1, startedG1.Slices[0].BaseGeneration)
	require.NotNil(t, startedG1.Slices[0].SliceCommit)
	s1Checked := *startedG1.Slices[0].SliceCommit
	assert.NotEqual(t, s1Head, s1Checked)
	assert.Equal(t, s1Branch, productionBuildGit(t, s1Folder, "branch", "--show-current"))
	assert.Equal(t, s1Head, productionBuildGit(t, s1Folder, "rev-parse", "HEAD"))
	indexAfter, err := os.ReadFile(s1Index)
	require.NoError(t, err)
	assert.Equal(t, indexBefore, indexAfter)
	assertFileContent(t, s1Manifest, string(manifestBefore))
	assertFileContent(t, filepath.Join(s1Folder, laterPath), laterText)
	checkedFiles, err := cp.ListServiceCommitFiles(userCtx, &genhighbay.ListServiceCommitFilesPayload{
		TargetID: startedG1.TargetProgress.Target.ID, ServiceKey: "s1",
	})
	require.NoError(t, err)
	assert.Equal(t, s1Checked, string(checkedFiles.Commit))

	// The Builder can keep a separate commit on s1 before taking s5.
	productionBuildGit(t, s1Folder, "add", "--", laterPath)
	productionBuildGit(t, s1Folder, "commit", "-m", "Save separate s1 work")
	s1Later := productionBuildGit(t, s1Folder, "rev-parse", "HEAD")
	assignS5, err := getBuilderMaterial(cp, bCtx(1))
	require.NoError(t, err)
	assert.Equal(t, "s5", *assignS5.ServiceKey)

	// 3. Slot 2 (dirty .highbay-build-2) calls CheckProject -> refused with CopyOffBranch, dirty file untouched!
	_, err = cp.CheckProject(bCtx(2))
	var offBranch *genhighbay.CopyOffBranch
	require.ErrorAs(t, err, &offBranch)
	assert.Contains(t, offBranch.Message, "Highbay kept the copy")
	assert.Empty(t, mustOpenBuildFile(t, cp).CopyReviews, "a blocked rebase on the assigned branch needs no owner review")
	assert.Equal(t, s2Head, productionBuildGit(t, assigns[2].WorkingFolder, "rev-parse", "HEAD"))
	stillDirty, err := os.ReadFile(dirtyFile)
	require.NoError(t, err)
	assert.Equal(t, "package s2\n// uncommitted work\n", string(stillDirty))

	// Slot 2 commits dirty.go, then CheckProject rebases s2 onto g1 and seals s2!
	productionBuildGit(t, assigns[2].WorkingFolder, "add", "services/s2/dirty.go")
	productionBuildGit(t, assigns[2].WorkingFolder, "commit", "-m", "Implement s2")
	chk2, err := cp.CheckProject(bCtx(2))
	require.NoError(t, err)
	assert.True(t, requireCheckCompleted(t, chk2).Passed)

	// Finish s3, s4, and s5 across slots 3, 4, and 1 -> candidate assembled on g1!
	commitSliceWork(t, assigns[3].WorkingFolder, "s3", "v1")
	chk3, err := cp.CheckProject(bCtx(3))
	require.NoError(t, err)
	assert.True(t, requireCheckCompleted(t, chk3).Passed)

	// Non-verifier finished slots (slot 2 and slot 3) report zero remaining assignments while s4/s5 run.
	list2, err := builderStateForTest(cp, bCtx(2))
	require.NoError(t, err)
	assert.Equal(t, "sibling_slices", list2.reason)

	commitSliceWork(t, assigns[4].WorkingFolder, "s4", "v1")
	chk4, err := cp.CheckProject(bCtx(4))
	require.NoError(t, err)
	assert.True(t, requireCheckCompleted(t, chk4).Passed)

	commitSliceWork(t, assignS5.WorkingFolder, "s5", "v1")
	chk5, err := cp.CheckProject(bCtx(1))
	require.NoError(t, err)
	chk5Done := requireCheckCompleted(t, chk5)
	assert.True(t, chk5Done.Passed)
	assert.Contains(t, chk5Done.Message, "assembled candidate commit")

	finalS1 := mustStartedBuild(t, cp, userCtx, card.ChangeID)
	require.NotNil(t, finalS1.TargetProgress.AssembledCommit)
	anc, err := buildCommitInHistory(t.Context(), repo, g1, *finalS1.TargetProgress.AssembledCommit)
	require.NoError(t, err)
	assert.True(t, anc, "assembled candidate commit must descend from g1")
	assert.Equal(t, s1Later, productionBuildGit(t, repo, "rev-parse", "refs/heads/"+s1Branch))
	assert.Empty(t, productionBuildGit(t, repo, "ls-tree", "--name-only", *finalS1.TargetProgress.AssembledCommit, "--", laterPath))

	// 4. Simulate interrupted PendingBaseGen (g2) before server crash and verify startup reconciliation.
	cardsDir := cp.cards.dir
	recoveryID, err := newStudioAttemptID()
	require.NoError(t, err)
	cp.mu.Lock()
	saved, found, err := cp.cards.loadOpenBuild()
	var saveOpenErr error
	if err == nil && found {
		target := *saved.newestAcceptedTarget()
		target.ID, target.Cause = recoveryID, buildTargetDependencies
		saved.PendingBaseGen = &pendingBaseGeneration{
			Generation: 2,
			Target:     &target,
			GoMod:      readDesignFixture(t, cp, saved.DesignCommit)["go.mod"] + "// recovered g2\n",
		}
		saved.TargetSetup = buildTargetSetup{State: "preparing", Step: "prepare_base"}
		saveOpenErr = cp.cards.saveOpenBuild(saved)
	}
	cp.mu.Unlock()
	require.NoError(t, err)
	require.True(t, found)
	require.NoError(t, saveOpenErr)
	require.NoError(t, cp.Close())

	reopened, err := newControlPlaneFixture(Options{
		CardsDir:      cardsDir,
		WorkspaceDir:  repo,
		Team:          &TeamBinding{Owner: studioOwner, Service: team},
		CheckHelper:   daemon.checkHelper(t),
		CheckTimeout:  3 * time.Minute,
		BuildCacheDir: testmodule.CompilerCacheSetting(),
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, reopened.Close()) })

	reconciledBuild, err := reopened.GetBuild(userCtx, &genhighbay.GetBuildPayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	startedG2, ok := reconciledBuild.Build.AsStarted()
	require.True(t, ok)
	require.NotNil(t, startedG2.BaseGeneration)
	assert.Equal(t, 2, *startedG2.BaseGeneration)
	g2Commit := strings.TrimSpace(productionBuildGit(t, repo, "rev-parse", "refs/heads/"+testwriter.BaseBranch(1, 2)))
	assert.NotEmpty(t, g2Commit)
	assert.Equal(t, genhighbay.BuildTargetID(recoveryID), startedG2.TargetProgress.Target.ID)
	current := mustOpenBuildFile(t, reopened)
	assert.Equal(t, g2Commit, current.Targets[len(current.Targets)-1].BaseCommit)
	require.Len(t, startedG2.Slices, 5)
	for _, sl := range startedG2.Slices {
		assert.Equal(t, "checked", sl.State, "startup recovery must preserve checked slice %s on g2", sl.ServiceKey)
		assert.Equal(t, 2, sl.BaseGeneration)
		require.NotNil(t, sl.SliceCommit)
	}
	reconciled := mustStartedBuild(t, reopened, userCtx, card.ChangeID)
	require.NotNil(t, reconciled.TargetProgress.AssembledCommit)
	ancG2, err := buildCommitInHistory(t.Context(), repo, g2Commit, *reconciled.TargetProgress.AssembledCommit)
	require.NoError(t, err)
	assert.True(t, ancG2, "re-assembled candidate commit after crash recovery must descend from g2")

	// Base ref immutability: calling commitManifestBaseGeneration again with the
	// same manifests returns the exact existing g2Commit, while different
	// manifests are refused without overwriting refs/heads/highbay/base-1-g2.
	sameG2, err := reopened.commitManifestBaseGeneration(t.Context(), repo, "", g1, 1, 2, saved.PendingBaseGen.GoMod, saved.PendingBaseGen.GoSum)
	require.NoError(t, err)
	assert.Equal(t, g2Commit, sameG2)
	_, err = reopened.commitManifestBaseGeneration(t.Context(), repo, "", g1, 1, 2, saved.PendingBaseGen.GoMod+"// tamper\n", saved.PendingBaseGen.GoSum)
	require.Error(t, err)
	assert.Equal(t, g2Commit, strings.TrimSpace(productionBuildGit(t, repo, "rev-parse", "refs/heads/"+testwriter.BaseBranch(1, 2))))

	// Drop reports the actual editing branches and retains the checked objects.
	beforeDrop := productionBuildGit(t, repo, "for-each-ref", "--format=%(refname) %(objectname)")
	dropped, err := reopened.DropBuild(userCtx, &genhighbay.DropBuildPayload{
		ChangeID: card.ChangeID, StartedAt: reconciled.StartedAt,
	})
	require.NoError(t, err)
	droppedBuild, ok := dropped.Build.AsStarted()
	require.True(t, ok)
	disposition, ok := droppedBuild.Taking.AsDropped()
	require.True(t, ok)
	assert.Contains(t, disposition.KeptBranches, s1Branch)
	assert.Contains(t, disposition.KeptBranches, testwriter.BaseBranch(1, 2))
	assert.Equal(t, beforeDrop, productionBuildGit(t, repo, "for-each-ref", "--format=%(refname) %(objectname)"))
}

// TestStudioBuildTesterOnlyResumeAndZeroDiffRefusal verifies:
//   - Unchanged Studio design + flows/examples refuses StartBuild cleanly;
//   - Flow-step refinement (|S| == 0) starts a TestWriterOnly build with 0
//     Builders and preserves TestWriterOnly, AssembledCommit == BaseCommit, and
//     the Tester branch tip across PauseBuild and ResumeBuild after project moves.
func TestStudioBuildTesterOnlyResumeAndZeroDiffRefusal(t *testing.T) {
	t.Parallel()

	repo, team, cp := newStudioBuildHarness(t, func(opts *Options) {
		opts.RunsDir = realTempDir(t)
		if opts.BuildCacheDir == "" {
			opts.BuildCacheDir = realTempDir(t)
		}
		opts.WrittenTestRuns = &WrittenTestRuns{ReportDir: realTempDir(t), Timeout: time.Minute}
	})
	// This fixture tests which builds need a Tester and how their branches
	// move. Its minimal evaluator files only record whether a suite exists.
	testCopy := &buildCopyFixture{folder: filepath.Join(repo, testwriter.Folder)}
	cp.buildCopyFactory = func(context.Context, string) (buildCopy, error) {
		return testCopy, nil
	}
	starterHead := productionBuildGit(t, repo, "rev-parse", "HEAD")
	twoFiles, twoEval, twoDeps, goMod := studioTwoServiceDesign(t)
	baseManifests := map[string]string{"go.mod": goMod, "go.sum": studioBuildSeed.goSum}

	// Confirm zeroCard while repo is still at starterHead, then commit twoFiles
	// directly onto repo HEAD so StartBuild sees zero diff from HEAD.
	zeroCard := confirmStudioChange(t, cp, "chg-zero-diff", starterHead, twoFiles, goMod, twoDeps, twoEval)

	writeWorkspaceFiles(t, repo, twoFiles)
	require.NoError(t, os.WriteFile(filepath.Join(repo, "go.mod"), []byte(goMod), 0o600))
	productionBuildGit(t, repo, "add", ".")
	productionBuildGit(t, repo, "commit", "-m", "Commit Day-1 two-service baseline")
	day1Head := productionBuildGit(t, repo, "rev-parse", "HEAD")

	userCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})

	// 1. Zero-diff Studio card relative to current HEAD refuses StartBuild cleanly.
	_, err := addSingleAgreement(cp, userCtx, &genhighbay.BuildAgreement{
		ChangeID:        zeroCard.ChangeID,
		RequestRevision: zeroCard.RequestRevision,
	})
	var svcErr *goa.ServiceError
	require.ErrorAs(t, err, &svcErr)
	assert.Equal(t, "unprocessable", svcErr.GoaErrorName())
	assert.Contains(t, err.Error(), "No service contracts, specifications, flows, or examples changed")
	_, err = cp.SetAsideChange(userCtx, &genhighbay.SetAsideChangePayload{
		Agreement: &genhighbay.BuildAgreement{ChangeID: zeroCard.ChangeID, RequestRevision: zeroCard.RequestRevision},
		From:      genhighbay.NewAgreementPlacementWaiting(&genhighbay.BuildWaitingAgreement{}),
	})
	require.NoError(t, err)

	// 2. |S| == 0 Flow-step refinement (no service contract, doc, or
	// service-bound Example change) starts a TestWriterOnly build.
	flowOnlyFiles := maps.Clone(twoFiles)
	flowOnlyFiles["design/stories/flows.go"] = strings.Replace(
		flowOnlyFiles["design/stories/flows.go"],
		`Happens("ping_recorded", "Ping outcome recorded", func() {`,
		`Happens("ping_audited", "External E2E audit check", func() {
			After("call_ping")
			InArea("area_alpha")
		})
		Happens("ping_recorded", "Ping outcome recorded", func() {`,
		1,
	)
	flowOnlyEval, err := cp.evaluator.EvaluateSystem(t.Context(), designeval.SystemSnapshot{Authored: flowOnlyFiles, Manifests: baseManifests})
	require.NoError(t, err)
	assert.Empty(t, designeval.AffectedServices(twoEval, flowOnlyEval, twoFiles, flowOnlyFiles, nil))
	flowCard := confirmStudioChange(t, cp, "chg-flow-only", day1Head, flowOnlyFiles, goMod, twoDeps, flowOnlyEval)

	twRes, err := addSingleAgreement(cp, userCtx, &genhighbay.BuildAgreement{
		ChangeID:        flowCard.ChangeID,
		RequestRevision: flowCard.RequestRevision,
	})
	require.NoError(t, err)
	assert.Empty(t, twRes.Build.Slices, "Tester-only build must have zero Builder slices")
	require.IsType(t, TestWriterOnly{}, team.lastRegisteredFolders())

	builderCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "builder", Kind: CallerBuilder})
	bList, err := builderStateForTest(cp, builderCtx)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.BuilderWorkKindNoWork, bList.kind)

	testsCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "tester", Kind: CallerTestWriter})
	twList, err := getTestWriterOutcome(cp, testsCtx)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.TestWriterWorkKindAssigned, twList.Work.Kind())
	testBranch := testwriter.TestsRole.Branch(1)
	originalTestTip := productionBuildGit(t, repo, "rev-parse", "refs/heads/"+testBranch)
	_, err = cp.PauseBuild(userCtx, &genhighbay.PauseBuildPayload{TargetID: twRes.Progress.Target.ID})
	require.NoError(t, err)
	branch := productionBuildGit(t, repo, "branch", "--show-current")
	productionBuildGit(t, repo, "switch", "-c", "changed-module")
	projectMod, err := os.ReadFile(filepath.Join(repo, "go.mod"))
	require.NoError(t, err)
	writeWorkspaceFiles(t, repo, map[string]string{
		"go.mod": string(projectMod) + "\nexclude example.com/unused v1.0.0\n",
	})
	productionBuildGit(t, repo, "commit", "-m", "Exclude an unused version", "--", "go.mod")
	beforeResume := mustOpenBuildFile(t, cp)
	_, err = cp.ResumeBuild(userCtx, &genhighbay.ResumeBuildPayload{TargetID: twRes.Progress.Target.ID})
	require.ErrorContains(t, err, "go.mod")
	assertRefusalSays(t, err, "conflict", "go.mod")
	require.ErrorContains(t, err, "check out a local branch at commit "+twRes.Progress.Target.ProjectCommit)
	assert.Equal(t, beforeResume, mustOpenBuildFile(t, cp), "the refused repin keeps the paused target")
	productionBuildGit(t, repo, "switch", branch)
	resume, err := cp.ResumeBuild(userCtx, &genhighbay.ResumeBuildPayload{TargetID: twRes.Progress.Target.ID})
	require.NoError(t, err)
	assert.Equal(t, twRes.Progress.Target, resume.Target)
	assert.False(t, resume.Paused)
	assert.Equal(t, genhighbay.BuildSetupStateKindReady, resume.Setup.Progress.Kind())
	_, err = cp.PauseBuild(userCtx, &genhighbay.PauseBuildPayload{TargetID: resume.Target.ID})
	require.NoError(t, err)

	writeWorkspaceFiles(t, repo, map[string]string{"later.txt": "advance the project\n"})
	productionBuildGit(t, repo, "add", "later.txt")
	productionBuildGit(t, repo, "commit", "-m", "Advance the project while paused")
	updated, err := cp.ResumeBuild(userCtx, &genhighbay.ResumeBuildPayload{TargetID: twRes.Progress.Target.ID})
	require.NoError(t, err)
	assert.NotEqual(t, twRes.Progress.Target.ID, updated.Target.ID)
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		view, err := cp.GetWorkspace(userCtx)
		if !assert.NoError(c, err) || !assert.NotNil(c, view.OpenBuild) {
			return
		}
		assert.Equal(c, updated.Target, view.OpenBuild.TargetProgress.Target)
		assert.Equal(c, genhighbay.BuildSetupStateKindReady, view.OpenBuild.TargetProgress.Setup.Progress.Kind())
	}, time.Minute, 100*time.Millisecond)
	current := mustOpenBuildFile(t, cp)
	assert.True(t, current.TestWriterOnly)
	assert.Equal(t, current.CurrentBaseCommit(), current.AssembledCommit)
	assert.Equal(t, current.AssembledCommit, productionBuildGit(t, repo, "rev-parse", "refs/heads/"+testwriter.BuilderRole.Branch(1)))
	assert.Equal(t, originalTestTip, productionBuildGit(t, repo, "rev-parse", "refs/heads/"+testBranch))
}

// TestStudioBuildSmallChangeExistingSuiteAndSuccessorFlow verifies how a
// project with a committed evaluator chooses between reusing that suite and
// assigning a Tester across initial, replacement, and successor targets:
//   - An initial one-service change that edits an Example assigns both a Builder
//     and a Tester despite the committed suite;
//   - A specification-only change reuses the committed suite, supersedes the
//     dropped build's Tester cycle with no_work, and delivers Replaced to Builder;
//   - A successor proposed on the open Build's commit can enter it after the
//     project checkout changes. Its edited Example requires accepted tests.
func TestStudioBuildSmallChangeExistingSuiteAndSuccessorFlow(t *testing.T) {
	t.Parallel()

	repo, team, cp := newStudioBuildHarness(t, func(opts *Options) {
		opts.RunsDir = realTempDir(t)
		if opts.BuildCacheDir == "" {
			opts.BuildCacheDir = realTempDir(t)
		}
		opts.WrittenTestRuns = &WrittenTestRuns{ReportDir: realTempDir(t), Timeout: time.Minute}
	})
	testCopy := &buildCopyFixture{folder: filepath.Join(repo, testwriter.Folder)}
	cp.buildCopyFactory = func(context.Context, string) (buildCopy, error) {
		return testCopy, nil
	}
	twoFiles, _, twoDeps, goMod := studioTwoServiceDesign(t)
	baseManifests := map[string]string{"go.mod": goMod, "go.sum": studioBuildSeed.goSum}

	// Commit the Day-1 two-service design and an existing evaluator as an
	// established project would have before its next build.
	const suite = "eval/gen/cmd/studiobuild-evals/main.go"
	writeWorkspaceFiles(t, repo, twoFiles)
	writeWorkspaceFiles(t, repo, map[string]string{
		"go.mod": goMod,
		suite:    "package main\nfunc main() {}\n",
	})
	productionBuildGit(t, repo, "add", ".")
	productionBuildGit(t, repo, "commit", "-m", "Commit Day-1 baseline and existing evaluator")
	suiteBase := productionBuildGit(t, repo, "rev-parse", "HEAD")

	userCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: studioOwner, Kind: CallerUser})
	builderCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "builder", Kind: CallerBuilder})
	testsCtx := WithPrincipal(t.Context(), Principal{ID: studioOwner, CallerID: "tester", Kind: CallerTestWriter})

	// Construct the specification edit and the isolated example edit on top of
	// it so both the initial small build and the later successor request use
	// the exact same evaluated input by construction.
	specFiles := maps.Clone(twoFiles)
	specFiles["docs/design/alpha.md"] += "\nUse the same status rule throughout the service.\n"
	exampleFiles := maps.Clone(specFiles)
	exampleFiles["design/stories/flows.go"] = strings.Replace(
		exampleFiles["design/stories/flows.go"], `Expect("Alpha recorded item")`,
		`Expect("Alpha recorded the item once")`, 1,
	)
	exampleEval, err := cp.evaluator.EvaluateSystem(t.Context(), designeval.SystemSnapshot{Authored: exampleFiles, Manifests: baseManifests})
	require.NoError(t, err)

	// A changed example still needs a Tester when starting a numbered build.
	smallCard := confirmStudioChange(t, cp, "chg-small-alpha", suiteBase, exampleFiles, goMod, twoDeps, exampleEval)
	smallRes, err := addSingleAgreement(cp, userCtx, &genhighbay.BuildAgreement{
		ChangeID:        smallCard.ChangeID,
		RequestRevision: smallCard.RequestRevision,
	})
	require.NoError(t, err)
	require.Len(t, smallRes.Build.Slices, 1)
	assert.Equal(t, "alpha", smallRes.Build.Slices[0].ServiceKey)
	assert.Equal(t, "active", smallRes.Build.Slices[0].State)
	twList, err := getTestWriterOutcome(cp, testsCtx)
	require.NoError(t, err)
	assignedSmall, ok := twList.Work.AsAssigned()
	require.True(t, ok, "a changed flow needs new tests despite the committed suite, got %s", twList.Work.Kind())
	assert.Equal(t, smallCard.ChangeID, assignedSmall.Assignment.ChangeID)

	// A specification-only change uses the committed suite in its generated
	// base, even though there is a service for the Builder to check.
	_, err = cp.DropBuild(userCtx, &genhighbay.DropBuildPayload{
		ChangeID: smallCard.ChangeID, StartedAt: smallRes.Build.StartedAt,
	})
	require.NoError(t, err)
	specEval, err := cp.evaluator.EvaluateSystem(t.Context(), designeval.SystemSnapshot{Authored: specFiles, Manifests: baseManifests})
	require.NoError(t, err)
	spec := confirmStudioChange(t, cp, "chg-specification-only", suiteBase, specFiles, goMod, twoDeps, specEval)
	specRes, err := addSingleAgreement(cp, userCtx, &genhighbay.BuildAgreement{
		ChangeID: spec.ChangeID, RequestRevision: spec.RequestRevision,
	})
	require.NoError(t, err)
	require.Len(t, specRes.Build.Slices, 1)
	assert.Equal(t, genhighbay.WrittenTestProgressKindNotUsed, specRes.Build.TestWriter.Tests.Kind())
	folders, ok := team.lastRegisteredFolders().(SliceBuilders)
	require.True(t, ok)
	assert.Empty(t, folders.TestWriterFolder)
	// The specification-only build started after the small build was
	// dropped, so it supersedes that build's dropped cycle even though it
	// has no test writer: dropped describes a build that is not open.
	// The no-work read waits out the bound; keep it short for this read.
	cp.assignmentWait, cp.assignmentPoll = 400*time.Millisecond, 20*time.Millisecond
	twList, err = getTestWriterOutcome(cp, testsCtx)
	cp.assignmentWait, cp.assignmentPoll = 0, 0
	require.NoError(t, err)
	assert.Equal(t, genhighbay.TestWriterWorkKindNoWork, twList.Work.Kind())

	replacement, err := cp.GetBuilderAssignment(builderCtx)
	require.NoError(t, err)
	replaced, ok := replacement.Work.AsReplaced()
	require.True(t, ok, "Builder outcome: %s", replacement.Work.Kind())
	assert.Equal(t, smallCard.ChangeID, replaced.ChangeID)
	assert.Equal(t, spec.ChangeID, replaced.ReplacementChangeID)

	builder, err := getBuilderMaterial(cp, builderCtx)
	require.NoError(t, err)
	assert.Equal(t, genhighbay.AcceptedTestSnapshotKindNotUsed, builder.WrittenTests.Kind())
	principal, _ := PrincipalFromContext(builderCtx)
	baseCommit := mustOpenBuildFile(t, cp).testsBaseCommit()
	cfg, coverage, err := cp.verificationPlan(t.Context(), principal, spec.ChangeID, spec.RequestRevision, baseCommit)
	require.NoError(t, err)
	assert.Equal(t, baseCommit, cfg.Plan.SuiteCommit)
	assert.Equal(t, "./gen/cmd/studiobuild-evals", cfg.Plan.SuiteCommand)
	assert.Nil(t, coverage, "using the committed suite creates no Writer report")

	// The proposed Example changes on the Build's prepared source. Move the
	// checkout after proposing it, then agree and add to that paused Build.
	const nextChangeID = "chg-example-update"
	key, op := prepareStudioDraftFixture(t, cp, nextChangeID, suiteBase, exampleFiles, goMod, twoDeps, exampleEval)
	proposal := proposeStudioDraftFixture(t, cp, key, op, genhighbay.ProposeChangePayload{
		ChangeID: nextChangeID, Analysis: studioCP1Analysis(),
	})
	paused, err := cp.PauseBuild(userCtx, &genhighbay.PauseBuildPayload{TargetID: specRes.Progress.Target.ID})
	require.NoError(t, err)
	require.True(t, paused.Paused)
	branch := productionBuildGit(t, repo, "branch", "--show-current")
	productionBuildGit(t, repo, "switch", "-c", "project-module-update")
	const checkoutOnly = "// Dependencies for a different Build."
	writeWorkspaceFiles(t, repo, map[string]string{"go.mod": goMod + "\n" + checkoutOnly + "\n"})
	productionBuildGit(t, repo, "commit", "-m", "Change the checked-out project module", "--", "go.mod")
	advanced := productionBuildGit(t, repo, "rev-parse", "HEAD")
	require.NotEqual(t, suiteBase, advanced)
	view, err := cp.GetStudioSnapshot(userCtx, &genhighbay.GetStudioSnapshotPayload{ChangeID: &proposal.ChangeID})
	require.NoError(t, err)
	_, compared := view.DependencyChanges.AsCompared()
	require.True(t, compared, "the newer checkout does not replace the proposal's dependency comparison")
	assert.Equal(t, genhighbay.ProposalRecovery{}, view.ProposalRecovery, "the open Build can still use this proposal")
	next, err := confirmStudioFixture(t, cp, userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID: proposal.ChangeID, RequestRevision: proposal.RequestRevision, Answers: map[string]string{},
		ReviewedPredecessors: proposal.BasedOn,
		Examples:             proposal.Examples, WaiveSkeptic: true,
	})
	require.NoError(t, err)
	nextTarget, err := cp.AddToBuild(userCtx, &genhighbay.AddToBuildPayload{
		Agreements: []*genhighbay.BuildAgreement{{ChangeID: next.ChangeID, RequestRevision: next.RequestRevision}},
		Base:       genhighbay.NewActiveBuildStateCurrentTarget(&genhighbay.ActiveBuildStateBranchCurrentTarget{TargetID: specRes.Progress.Target.ID}),
	})
	require.NoError(t, err)
	assert.True(t, nextTarget.Paused)
	require.EventuallyWithT(t, func(c *assert.CollectT) {
		cp.mu.RLock()
		published, found, err := cp.cards.loadOpenBuild()
		cp.mu.RUnlock()
		if assert.NoError(c, err) && assert.True(c, found) {
			assert.Equal(c, string(nextTarget.Target.ID), published.Targets[len(published.Targets)-1].ID)
			assert.Equal(c, "ready", published.TargetSetup.State)
		}
	}, time.Minute, 100*time.Millisecond)
	successor := mustOpenBuildFile(t, cp)
	assert.Equal(t, suiteBase, successor.newestAcceptedTarget().ProjectCommit)
	assert.Equal(t, advanced, productionBuildGit(t, repo, "rev-parse", "HEAD"))
	stagedModule, found, err := readGitBlob(t.Context(), repo, successor.CurrentBaseCommit(), "go.mod")
	require.NoError(t, err)
	require.True(t, found)
	assert.NotContains(t, string(stagedModule), checkoutOnly)

	// Resume the prepared target on its branch before reading the new
	// Tester assignment. Its example needs coverage from a new test suite.
	productionBuildGit(t, repo, "switch", branch)
	_, err = cp.ResumeBuild(userCtx, &genhighbay.ResumeBuildPayload{TargetID: nextTarget.Target.ID})
	require.NoError(t, err)
	require.Equal(t, buildRolesBuilderAndTestWriter, successor.Roles)
	twList, err = getTestWriterOutcome(cp, testsCtx)
	require.NoError(t, err)
	assignedNext, ok := twList.Work.AsAssigned()
	require.True(t, ok, "a successor with a changed example needs a Tester, got %s", twList.Work.Kind())
	assert.Equal(t, next.ChangeID, assignedNext.Assignment.ChangeID)
	nextBase := successor.testsBaseCommit()
	_, _, err = cp.verificationPlan(t.Context(), principal, next.ChangeID, next.RequestRevision, nextBase)
	assertRefused(t, err, "tests_not_accepted")

	// Supplying the new target's accepted suite unblocks verification with
	// exactly that commit, independently of the earlier suite.
	testsCommit := commitStudioMutation(t, repo, nextBase, "write-updated-tests", map[string]string{
		"eval/acceptance/once.go": "package acceptance\n",
	})
	acceptTests(t, cp, next.ChangeID, testsCommit)
	nextPlan, _, err := cp.verificationPlan(t.Context(), principal, next.ChangeID, next.RequestRevision, nextBase)
	require.NoError(t, err)
	assert.Equal(t, verify.TestsWritten, nextPlan.Plan.Tests)
	assert.Equal(t, testsCommit, nextPlan.Plan.SuiteCommit)
}

// studioTwoServiceFiles creates fresh editable sources without running Go or Git.
func studioTwoServiceFiles() map[string]string {
	return buildMinimalStudioDesign([]string{"alpha", "beta"})
}

// studioModelWithContext draws the existing caller's connection to the system.
func studioModelWithContext(t *testing.T, model string) string {
	t.Helper()
	drawn := strings.Replace(model, "Views(func() {", `AddImpliedRelationships()
	Views(func() {
		SystemContextView(Sys, "context", "System context", func() { AddAll() })`, 1)
	require.NotEqual(t, model, drawn, "the Studio fixture declares a Views block")
	return drawn
}

// studioTwoServiceModule adds the manifests required to save a complete draft.
func studioTwoServiceModule(t *testing.T) map[string]string {
	t.Helper()
	files := studioTwoServiceFiles()
	files["go.mod"], files["go.sum"] = studioManifests(t)
	return files
}

// useStudioTwoServiceGeneration shares a real generation for callers testing
// publication or later build behavior. Callers with different inputs or tests
// of generation itself use the normal generator.
func useStudioTwoServiceGeneration(t *testing.T, cp *ControlPlane) {
	t.Helper()
	seed := &studioBuildSeed.twoServiceGeneration
	seed.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), defaultBuildStartTimeout)
		defer cancel()
		inputs := studioTwoServiceModule(t)
		maps.DeleteFunc(inputs, func(name, _ string) bool {
			return strings.HasPrefix(name, "docs/design/")
		})
		evaluator, err := designeval.NewEvaluatorWithCache("", studioFixtureBuildCache(t))
		require.NoError(t, err)
		defer func() { assert.NoError(t, evaluator.Close()) }()
		generated, err := evaluator.Generate(ctx, designeval.ModuleSnapshot{Files: inputs})
		require.NoError(t, err)
		inventory, err := importguard.ParseInventory(generated[importguard.InventoryPath])
		require.NoError(t, err)
		require.ElementsMatch(t, []string{"alpha", "beta"}, slices.Collect(maps.Keys(inventory)))
		for _, service := range inventory {
			require.Empty(t, service.ExternalClients)
		}
		seed.inputs, seed.generated = inputs, generated
	})
	require.NotEmpty(t, seed.generated, "the two-service fixture must be generated")

	cp.studioGenerate = func(ctx context.Context, snapshot designeval.ModuleSnapshot) (map[string][]byte, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// The fixed design has no local replacements, embedded files or
		// external clients. Its staged Go files contain all its project imports.
		if !maps.Equal(snapshot.Files, seed.inputs) {
			return nil, errors.New("staged generator inputs differ from the two-service build fixture")
		}
		return seed.generated, nil
	}
}

// studioManifests reads the committed design manifests for both service counts.
func studioManifests(t *testing.T) (string, string) {
	t.Helper()
	studioBuildSeed.module.Do(func() {
		manifests := testmodule.FixtureManifests(t, "../testmodule/testdata/studio-build-design")
		studioBuildSeed.goMod = manifests["go.mod"]
		studioBuildSeed.goSum = manifests["go.sum"]
	})
	require.NotEmpty(t, studioBuildSeed.goMod, "Studio module setup failed")
	return studioBuildSeed.goMod, studioBuildSeed.goSum
}

// studioStarterTree commits both modules once for tests that open a real workspace.
func studioStarterTree(t *testing.T) []cachedFixtureTreeEntry {
	t.Helper()
	starter := &studioBuildSeed.starter
	starter.once.Do(func() {
		starter.owner = t.Name()
		goMod, goSum := studioManifests(t)
		// Seed the starter's eval module with the declared Goa and Goa-AI
		// dependencies. The starter has no authored evaluator yet.
		evalManifests := testmodule.FixtureManifests(t, filepath.Join("..", "testmodule", "testdata", "goa-goaai-dsl"))
		evalManifests = testmodule.Replace(t, evalManifests, "go.mod",
			"module example.com/design\n", "module example.com/studiobuild/eval\n")

		starterFiles := map[string]string{
			"go.mod":                goMod,
			"go.sum":                goSum,
			"eval/go.mod":           evalManifests["go.mod"],
			"eval/go.sum":           evalManifests["go.sum"],
			"eval/design/design.go": "package design\n",
		}
		tmpDir := t.TempDir()
		writeWorkspaceFiles(t, tmpDir, starterFiles)
		productionBuildGit(t, tmpDir, "init", "-b", "main")
		productionBuildGit(t, tmpDir, "add", ".")
		productionBuildGit(t, tmpDir, "commit", "-m", "Initial starter layout")
		// Each materialized repo keeps its own config and the neutral identity
		// required by the real test-writer check.
		productionBuildGit(t, tmpDir, "config", "user.name", "Responder")
		productionBuildGit(t, tmpDir, "config", "user.email", studioOwner)
		starter.entries, starter.err = snapshotFixtureTree(tmpDir)
		starter.ready = starter.err == nil
	})
	require.NoError(t, starter.err)
	require.Truef(t, starter.ready, "Studio starter setup failed in %s", starter.owner)
	return starter.entries
}

// buildMinimalStudioDesign builds a complete, valid 4-layer Studio file map for services.
func buildMinimalStudioDesign(services []string) map[string]string {
	files := make(map[string]string)
	var rootImports strings.Builder
	var indexDoc strings.Builder
	var modelImports strings.Builder
	var modelContainers strings.Builder
	var storyAreas strings.Builder

	indexDoc.WriteString("# System Overview\n\n")
	for _, svc := range services {
		fmt.Fprintf(&rootImports, "\t_ \"example.com/studiobuild/services/%s/design\"\n", svc)
		fmt.Fprintf(&indexDoc, "- @service:%s handles %s requests via @method:%s.ping.\n", svc, svc, svc)
		fmt.Fprintf(&modelImports, "\t%sdesign \"example.com/studiobuild/services/%s/design\"\n", svc, svc)
		fmt.Fprintf(&modelContainers, "\t\t_ = Container(%sdesign.ServiceDef, %q, func() {\n\t\t\tKey(%q)\n\t\t})\n", svc, "Service "+svc, svc)
		fmt.Fprintf(&storyAreas, "\tArea(\"area_%s\", \"Area %s\", func() {\n\t\tInContainer(%q)\n\t})\n", svc, svc, svc)

		files["services/"+svc+"/design/design.go"] = fmt.Sprintf(`package design

import . "goa.design/goa/v3/dsl"

var ServiceDef = Service(%q, func() {
	Description("Service %s.")
	Method("ping", func() {
		Payload(String)
		Result(String)
		HTTP(func() {
			POST("/%s/ping")
			Response(StatusOK)
		})
	})
})
`, svc, svc, svc)
		files["docs/design/"+svc+".md"] = fmt.Sprintf("# Service %s\n\n@service:%s implements @method:%s.ping.\n", svc, svc, svc)
	}

	files["design/design.go"] = fmt.Sprintf(`package design

import (
	_ "example.com/studiobuild/design/stories"
	_ "example.com/studiobuild/diagram/model"
%s	. "goa.design/goa/v3/dsl"
)

var _ = API("studiobuild", func() {
	Title("Studio Build System")
})
`, rootImports.String())

	files["docs/design/index.md"] = indexDoc.String()

	files["diagram/model/model.go"] = fmt.Sprintf(`package model

import (
%s	. "goa.design/model/dsl"
)

var _ = Design("Studio Build System", "Multi-service test system.", func() {
	Sys := SoftwareSystem("Studio Build System", "Test system.", func() {
		Key("studiobuild")
%s	})
	Person("Caller", "External API caller.", func() {
		Key("caller")
		Uses("Studio Build System/Service %s", "Sends ping", "HTTPS", func() {
			Key("call_ping_edge")
			Transport("http")
			Calls("ping")
		})
	})
	Views(func() {
		ContainerView(Sys, "containers", "Containers.", func() {
			AddAll()
		})
	})
})
`, modelImports.String(), modelContainers.String(), services[0])

	first := services[0]
	files["design/stories/flows.go"] = fmt.Sprintf(`package stories

import . "github.com/goadesign/highbay/story/dsl"

var _ = Story("Core Flow", func() {
	Actor("caller", "Caller", func() {
		Description("External API caller.")
	})
%s
	Flow("ping_flow", "Ping first service", func() {
		Trigger("call_ping", "caller", "Caller sends ping", func() {
			InArea("area_%s")
			Calls(%q, "ping")
		})
		Happens("ping_recorded", "Ping outcome recorded", func() {
			After("call_ping")
			InArea("area_%s")
			AsOutcome()
		})
		Example("basic_ping", "Ping succeeds", func() {
			Input("hello")
			Expect("Alpha recorded item")
			Kind("deterministic")
		})
	})
})
`, storyAreas.String(), first, first, first)

	return files
}

// studioTwoServiceDesign prepares the sequential Builder's contracts.
func studioTwoServiceDesign(t *testing.T) (
	map[string]string, *designeval.SystemEvaluation, map[string]string, string,
) {
	t.Helper()
	files := studioTwoServiceFiles()
	evaluation := studioBuildSeed.two.evaluate(t, files)
	return files, evaluation, maps.Clone(evaluation.DesignDeps), studioBuildSeed.goMod
}

// studioFiveServiceDesign prepares the parallel Builders' contracts.
func studioFiveServiceDesign(t *testing.T) (
	map[string]string, *designeval.SystemEvaluation, map[string]string, string,
) {
	t.Helper()
	files := buildMinimalStudioDesign([]string{"s1", "s2", "s3", "s4", "s5"})
	evaluation := studioBuildSeed.five.evaluate(t, files)
	return files, evaluation, maps.Clone(evaluation.DesignDeps), studioBuildSeed.goMod
}

// newStudioBuildHarness creates a fresh Git workspace and ControlPlane for Studio build tests.
func newStudioBuildHarness(
	t *testing.T, configure ...func(*Options),
) (string, *studioTeamTracker, *ControlPlane) {
	t.Helper()
	baseDir := realTempDir(t)
	repo := filepath.Join(baseDir, "repo")
	require.NoError(t, materializeFixtureTree(repo, studioStarterTree(t)))

	baseFixture := &teamServiceFixture{}
	tracker := &studioTeamTracker{teamServiceFixture: baseFixture}
	baseFixture.register = func(_ context.Context, folders BuildFolders) error {
		tracker.mu.Lock()
		tracker.registered = folders
		tracker.mu.Unlock()

		baseFixture.mu.Lock()
		defer baseFixture.mu.Unlock()
		var roles []*genhighbay.TeamRoleState
		switch f := folders.(type) {
		case SliceBuilders:
			for _, b := range f.Builders {
				handle := "builder"
				if b.Slot > 0 {
					handle = fmt.Sprintf("builder-%d", b.Slot)
				}
				svc := b.ServiceKey
				roles = append(roles, &genhighbay.TeamRoleState{
					Role:       "builder",
					Handle:     handle,
					ServiceKey: &svc,
				})
			}
			if f.TestWriterFolder != "" {
				roles = append(roles, &genhighbay.TeamRoleState{Role: "test_writer", Handle: "tester"})
			}
		case TestWriterOnly:
			roles = append(roles, &genhighbay.TeamRoleState{Role: "test_writer", Handle: "tester"})
		}
		baseFixture.snapshot.Roles = roles
		return nil
	}

	opts := Options{
		CardsDir:      filepath.Join(baseDir, "cards"),
		WorkspaceDir:  repo,
		Team:          &TeamBinding{Owner: studioOwner, Service: tracker},
		CheckHelper:   testCheckHelper(t),
		CheckTimeout:  3 * time.Minute,
		BuildCacheDir: testmodule.CompilerCacheSetting(),
	}
	for _, set := range configure {
		set(&opts)
	}
	cp, err := newControlPlaneFixture(opts)
	require.NoError(t, err)
	// This fixture models a managed starter before its first committed service.
	cp.studioGenerate = cp.evaluator.Generate
	t.Cleanup(func() { assert.NoError(t, cp.Close()) })
	return repo, tracker, cp
}

// confirmTwoServiceBuild gives a preflight or start test a card with two
// evaluated service contracts at the workspace's current commit.
func confirmTwoServiceBuild(t *testing.T, cp *ControlPlane, repo, changeID string) *genhighbay.ChangeCard {
	t.Helper()
	files, evaluation, dependencies, goMod := studioTwoServiceDesign(t)
	base := productionBuildGit(t, repo, "rev-parse", "HEAD")
	return confirmStudioChange(t, cp, changeID, base, files, goMod, dependencies, evaluation)
}

// confirmStudioChange seeds a StoryRefreshOp with authored design + SystemEvaluation,
// proposes a Change Card, and confirms it ready for StartBuild.
func confirmStudioChange(
	t *testing.T,
	cp *ControlPlane,
	changeID, baseCommit string,
	authored map[string]string,
	goMod string,
	designDeps map[string]string,
	sysEval *designeval.SystemEvaluation,
) *genhighbay.ChangeCard {
	t.Helper()
	key, op := prepareStudioDraftFixture(t, cp, changeID, baseCommit, authored, goMod, designDeps, sysEval)
	return confirmStudioDraftFixture(t, cp, key, op, genhighbay.ProposeChangePayload{
		ChangeID: changeID, Analysis: studioCP1Analysis(),
	})
}

// prepareStudioDraftFixture records authored source and provenance for an
// evaluated draft. Each caller binds the draft to its own workspace.
func prepareStudioDraftFixture(
	t *testing.T, cp *ControlPlane, changeID, baseCommit string,
	authored map[string]string, goMod string, designDeps map[string]string,
	sysEval *designeval.SystemEvaluation,
) (storyRefreshKey, *storyRefreshOp) {
	t.Helper()
	encoded, err := designSourceFromModuleSnapshot(authored)
	require.NoError(t, err)
	sum := sha256.Sum256([]byte(encoded))
	digest := hex.EncodeToString(sum[:])

	wsDir, wsDev, wsIno := cp.currentWorkspaceTarget()
	_, _, committed, err := (draftWorkspace{directory: wsDir}).committedDesign(t.Context())
	require.NoError(t, err)

	canonicalCommitted := make(map[string]string, len(committed))
	for file, text := range committed {
		canonical, cErr := designversion.Canonical(file, text)
		require.NoError(t, cErr)
		canonicalCommitted[file] = canonical
	}

	cp.mu.Lock()
	prov, provExists, provErr := cp.cards.loadMadeFrom()
	if provErr == nil && (!provExists || prov.Start.ProjectCommit != baseCommit || len(prov.Entries) == 0) {
		prov.Write++
		original := make(map[string]string, len(canonicalCommitted))
		entries := make(map[string][]madeFromVersion, len(canonicalCommitted))
		for file, canonical := range canonicalCommitted {
			ver, sErr := cp.cards.saveDesignVersionForPath(file, canonical)
			if sErr != nil {
				provErr = sErr
				break
			}
			original[file] = ver
			entries[file] = []madeFromVersion{{Version: ver, Entered: prov.Write}}
		}
		if provErr == nil {
			prov.Start = madeFromStart{
				Write:          prov.Write,
				ProjectCommit:  baseCommit,
				FolderVersions: original,
				Dropped:        prov.Start.Dropped,
			}
			prov.Entries = entries
			prov.Taken = nil
			prov.Pending = nil
			provErr = cp.cards.saveMadeFrom(prov)
		}
	}
	var snapMadeFrom *madeFromSnapshot
	var order []draftDesignRevision
	if provErr == nil {
		snapMadeFrom = cloneMadeFromSnapshot(&madeFromSnapshot{
			Start:   prov.Start,
			Entries: prov.Entries,
		})
		order, provErr = cp.draftRevisionOrder(t.Context(), cp.team.Owner, prov)
	}
	cp.mu.Unlock()
	require.NoError(t, provErr)

	opID := strings.ReplaceAll(changeID, "-", "")
	if len(opID) < 32 {
		opID = (opID + strings.Repeat("a", 32))[:32]
	} else {
		opID = opID[:32]
	}
	key := storyRefreshKey{
		owner:        cp.team.Owner,
		workspaceDir: wsDir,
		workspaceDev: wsDev,
		workspaceIno: wsIno,
	}
	require.NotNil(t, sysEval)
	files := decodeFixtureDesign(t, encoded, goMod)
	if sum, ok := authored["go.sum"]; ok {
		files["go.sum"] = sum
	}
	repo, prefix, _, err := currentProjectCommit(t.Context(), wsDir)
	require.NoError(t, err)
	source := gitread.NewModuleSource(t.Context(), repo, prefix, baseCommit)
	defer func() { require.NoError(t, source.Close()) }()
	assets, err := designeval.EmbeddedDesignPaths(t.Context(), files, source, "design")
	require.NoError(t, err)
	prepared, err := cp.cards.prepareDesignTree(t.Context(), files, "design", embeddedDesignInputs{names: assets, source: source})
	require.NoError(t, err)
	op := &storyRefreshOp{
		id:             opID,
		prepared:       prepared,
		state:          storyRefreshStateSucceeded,
		evalOutcome:    sysEval.Outcome,
		snapshotDigest: digest,
		stories:        sysEval.Stories,
		architecture:   &savedArchitecture{DesignDigest: digest, SystemName: "Studio Build System"},
		systemEval:     sysEval,
		files:          files,
		designDeps:     maps.Clone(designDeps),
		madeFrom:       snapMadeFrom,
		revisions:      order,
	}
	return key, op
}

// confirmStudioDraftFixture makes the saved refresh available, then submits
// the proposal and agrees through the same operations as the user.
func confirmStudioDraftFixture(
	t *testing.T, cp *ControlPlane, key storyRefreshKey, op *storyRefreshOp,
	proposal genhighbay.ProposeChangePayload,
) *genhighbay.ChangeCard {
	t.Helper()
	card := proposeStudioDraftFixture(t, cp, key, op, proposal)
	userCtx := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, CallerID: cp.team.Owner, Kind: CallerUser})
	confirmed, err := confirmStudioFixture(t, cp, userCtx, &genhighbay.ConfirmIntentPayload{
		ChangeID:             proposal.ChangeID,
		RequestRevision:      card.RequestRevision,
		ReviewedPredecessors: card.BasedOn,
		Answers:              map[string]string{},
		Examples:             card.Examples,
		WaiveSkeptic:         true,
	})
	require.NoError(t, err)
	return confirmed
}

// proposeStudioDraftFixture offers the recorded evaluation without saving Agreement.
func proposeStudioDraftFixture(
	t *testing.T, cp *ControlPlane, key storyRefreshKey, op *storyRefreshOp,
	proposal genhighbay.ProposeChangePayload,
) *genhighbay.ChangeCard {
	t.Helper()
	cp.storyRefreshMu.Lock()
	if cp.storyRefreshes == nil {
		cp.storyRefreshes = make(map[storyRefreshKey]*storyRefreshOp)
	}
	cp.storyRefreshes[key] = op
	cp.storyRefreshMu.Unlock()

	guideCtx := WithPrincipal(t.Context(), Principal{ID: cp.team.Owner, CallerID: "guide-1", Kind: CallerGuide})
	proposal.StoryRefreshOpID = &op.id
	card, err := proposeWithBriefFixture(t, cp, guideCtx, "Build "+proposal.ChangeID, &proposal)
	require.NoError(t, err)
	return card
}

// commitSliceWork writes and commits a handwritten file inside services/<svc>/ in folder.
func commitSliceWork(t *testing.T, folder, svc, tag string) {
	t.Helper()
	rel := filepath.Join("services", svc, "impl_"+tag+".go")
	full := filepath.Join(folder, rel)
	require.NoError(t, os.WriteFile(full, []byte(fmt.Sprintf("package %s\n\nconst Tag_%s = %q\n", svc, tag, tag)), 0o600))
	productionBuildGit(t, folder, "add", filepath.ToSlash(rel))
	productionBuildGit(t, folder, "commit", "-m", fmt.Sprintf("Implement %s (%s)", svc, tag))
}

// lastRegisteredFolders returns the latest BuildFolders passed to RegisterBuildRoles.
func (tr *studioTeamTracker) lastRegisteredFolders() BuildFolders {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.registered
}

// lastTestArgs returns the Go CLI arguments of the latest native test command on d.
func (d *fakeCheckGo) lastTestArgs() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := len(d.commands) - 1; i >= 0; i-- {
		if len(d.commands[i].Args) > 0 && d.commands[i].Args[0] == "test" {
			return append([]string(nil), d.commands[i].Args...)
		}
	}
	return nil
}

// studioFixtureBuildCache selects the runner's cache or the fixture cache
// TestMain owns. All real fixture compilations use the same directory.
func studioFixtureBuildCache(t *testing.T) string {
	t.Helper()
	if cache := testmodule.CompilerCacheSetting(); cache != "" {
		return cache
	}
	studioBuildSeed.cacheOnce.Do(func() {
		studioBuildSeed.privateCache, studioBuildSeed.privateCacheErr = os.MkdirTemp("", "highbay-studio-build-cache-*")
	})
	require.NoError(t, studioBuildSeed.privateCacheErr)
	return studioBuildSeed.privateCache
}

// evaluate runs the real compiler once for the design shared by the build tests.
func (seed *studioDesignSeed) evaluate(
	t *testing.T, files map[string]string,
) *designeval.SystemEvaluation {
	t.Helper()
	seed.once.Do(func() {
		goMod, goSum := studioManifests(t)
		ev, err := designeval.NewEvaluatorWithCache(t.TempDir(), studioFixtureBuildCache(t))
		require.NoError(t, err)
		defer func() { assert.NoError(t, ev.Close()) }()
		result, err := ev.EvaluateSystem(t.Context(), designeval.SystemSnapshot{
			Authored:  files,
			Manifests: map[string]string{"go.mod": goMod, "go.sum": goSum},
		})
		require.NoError(t, err)
		seed.result = result
	})
	require.NotNil(t, seed.result, "Studio design evaluation failed")
	return seed.result
}
