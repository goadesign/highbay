// This file supplies explicit saved evaluation snapshots for build-unit tests.
// It replaces no runtime producer: native workflow tests use refresh_story.
package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/designversion"
	"github.com/goadesign/highbay/internal/gitread"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/stretchr/testify/require"
)

type (
	// cachedFixtureTreeEntry stores one immutable directory, symlink, or file
	// inside an in-memory test repository template.
	cachedFixtureTreeEntry struct {
		rel  string
		mode fs.FileMode
		dir  bool
		link string
		data []byte
	}

	// cachedFixtureTree memoizes an immutable directory tree across tests.
	cachedFixtureTree struct {
		once    sync.Once
		owner   string
		ready   bool
		entries []cachedFixtureTreeEntry
		err     error
	}
)

var (
	// buildFixtureGitTrees memoizes initial .git directories keyed by workspace content digest.
	buildFixtureGitTrees sync.Map
)

// buildableChange confirms a unit fixture whose saved evaluation snapshot is
// supplied explicitly before confirmation. confirmedChange remains the helper
// for legacy cards without metadata and tests of producer behavior.
func buildableChange(t *testing.T, cp *ControlPlane, changeID string) *genhighbay.ChangeCard {
	t.Helper()
	proposed := saveProposedCardFixture(t, cp, "alice@example.com", changeID,
		"Refunds up to $50 are instant.", refundAnalysis("Refunds up to $50 are instant."))
	proposed = attachBuildSnapshot(t, cp, proposed.ChangeID)
	confirmed, err := cp.ConfirmIntent(asCaller("alice@example.com", CallerUser), &genhighbay.ConfirmIntentPayload{
		ChangeID: changeID, RequestRevision: proposed.RequestRevision, Answers: map[string]string{}, Examples: proposed.Examples,
	})
	require.NoError(t, err)
	return confirmed
}

// saveBuildStoryCard supplies the same explicit snapshot for an already
// constructed Story unit fixture; it does not claim to exercise evaluation.
func saveBuildStoryCard(
	t *testing.T, cp *ControlPlane, changeID, status string, stories []designeval.StorySummary,
) *genhighbay.ChangeCard {
	t.Helper()
	saveStoryCard(t, cp, changeID, status, stories)
	return attachBuildSnapshot(t, cp, changeID)
}

// attachBuildSnapshot saves a canonical authored design, module and provenance
// with the card. A card whose evaluation names no service gets a design the
// owner can agree to and build. The design's digest names the actual snapshot
// rather than a sentinel value.
func attachBuildSnapshot(t *testing.T, cp *ControlPlane, changeID string) *genhighbay.ChangeCard {
	t.Helper()
	workspace, _, _ := cp.currentWorkspaceTarget()
	require.NotEmpty(t, workspace, "a build fixture must bind its real project folder")
	module, err := os.ReadFile(filepath.Join(workspace, "go.mod"))
	require.NoError(t, err)
	base := productionBuildGit(t, workspace, "rev-parse", "HEAD")
	record := loadMetadataRecord(t, cp, changeID)
	files := authoredDesignFixture(t, cp, record.designCommit)
	if len(files) == 0 {
		files = map[string]string{"design/build_fixture.go": buildStorySource(t, record.stories)}
	}
	entries := make(map[string][]madeFromVersion, len(files))
	_, _, committed, err := (draftWorkspace{directory: workspace}).committedDesign(t.Context())
	require.NoError(t, err)
	root, err := os.OpenRoot(workspace)
	require.NoError(t, err)
	folder, readErr := designeval.ReadDesignFilesFromRoot(workspace, root, "design")
	require.NoError(t, errors.Join(readErr, root.Close()))
	original := map[string]string{}
	for file, text := range folder {
		canonical, err := designversion.Canonical(file, text)
		require.NoError(t, err)
		folder[file] = canonical
		original[file] = designversion.Version(file, canonical)
	}
	// A consumer fixture includes the actual initial committed/live versions,
	// then its authored design. It does not claim those came from refresh.
	for _, file := range designPaths(nil, committed, folder, files) {
		for _, source := range []map[string]string{committed, folder} {
			version := designFileVersion(source, file)
			if _, found := enteredVersion(entries[file], version); !found {
				entries[file] = append(entries[file], madeFromVersion{Version: version, Entered: 1})
			}
		}
	}
	snapshot := map[string]string{"go.mod": string(module)}
	if sum, err := os.ReadFile(filepath.Join(workspace, "go.sum")); err == nil {
		snapshot["go.sum"] = string(sum)
	} else {
		require.ErrorIs(t, err, os.ErrNotExist)
	}
	for path, source := range files {
		canonical, err := designversion.Canonical(path, source)
		require.NoError(t, err)
		files[path], snapshot[path] = canonical, canonical
		version := designversion.Version(path, canonical)
		if _, found := enteredVersion(entries[path], version); !found {
			entries[path] = append(entries[path], madeFromVersion{Version: version, Entered: 1})
		}
	}
	record.designCommit = saveDesignFixture(t, cp, snapshot)
	record.madeFrom = &madeFromSnapshot{
		Start: madeFromStart{Write: 1, ProjectCommit: base, FolderVersions: original}, Entries: entries,
	}
	if record.architecture == nil {
		record.architecture = &savedArchitecture{}
	}
	record.architecture.DesignDigest = designeval.SnapshotDigest(snapshot)
	record.card.RequestRevision, err = computeCanonicalRevision(record.card, record.owner, record.designCommit)
	require.NoError(t, err)
	if !isStudioBuildCard(record) {
		setAgreeableDesign(t, cp, &record, "refund")
	}
	saveMetadataRecord(t, cp, record)
	return record.card
}

// makeAgreeable saves what the owner's agreement needs with changeID's waiting
// design, for tests that agree to a design and don't look at its evaluation.
func makeAgreeable(t *testing.T, cp *ControlPlane, changeID, flowKey string) {
	t.Helper()
	record := loadMetadataRecord(t, cp, changeID)
	setAgreeableDesign(t, cp, &record, flowKey)
	saveMetadataRecord(t, cp, record)
}

// setAgreeableDesign gives record's latest design an evaluation with one
// finished flow and the service that the build fixtures assign, the Skeptic's
// finished review, and the comparison of its Go dependencies. It renews the
// design's request revision. A revision of an agreed design needs another
// flowKey, because Highbay refuses a revision that changes no finished flow.
func setAgreeableDesign(t *testing.T, cp *ControlPlane, record *storedChangeCard, flowKey string) {
	t.Helper()
	design := record.latest()
	eval := evaluationFixture()
	eval.Flows = []*genhighbay.StudioFlow{{Key: flowKey, Title: "Refund an order", Complete: true}}
	eval.ServiceContracts = []*genhighbay.StudioServiceContract{{ServiceKey: "shop", Title: "shop"}}
	dependencies, err := fixtureDependencyChanges(cp, t.Context(), cp.currentWorkspaceDir(), design.designCommit, design.madeFrom)
	require.NoError(t, err)
	if record.proposed != nil {
		record.proposed.systemEval, record.proposed.evaluation = eval, evaluationBinding{}
		record.proposed.dependencyReview = dependencies
	} else {
		record.systemEval, record.evaluation = eval, evaluationBinding{}
		record.dependencyReview = dependencies
	}
	pass := newSkepticPass(design.draftSeq)
	pass.ReportDigest = strings.Repeat("a", 64)
	record.setProposalReview(skepticStatusReviewed, pass)
	design.card.RequestRevision, err = computeCanonicalRevisionWithEvidence(
		design.card, record.owner, design.designCommit, design.designDeps, design.stories,
		design.decisionAnswers, design.decisionChanges, dependencies,
		design.architectureReview.revisionIdentity(design.baselineCommit), design.madeFrom,
	)
	require.NoError(t, err)
}

// fixtureOpenBuild constructs the record of an explicitly snapshotted card at
// the fixture repository's actual base. Tests then vary the field they own.
func fixtureOpenBuild(
	t *testing.T, cp *ControlPlane, card *genhighbay.ChangeCard, roles string,
) buildFile {
	t.Helper()
	record := loadMetadataRecord(t, cp, card.ChangeID)
	require.NotNil(t, record.madeFrom)
	workspace, _, _ := cp.currentWorkspaceTarget()
	repo, prefix, err := resolveStarterRepo(t.Context(), workspace)
	require.NoError(t, err)
	base := productionBuildGit(t, workspace, "rev-parse", "HEAD")
	generatedBase := base
	_, hasInventory, err := readGitBlob(t.Context(), repo, base,
		filepath.ToSlash(filepath.Join(prefix, importguard.InventoryPath)))
	require.NoError(t, err)
	if !hasInventory {
		generatedBase = writeAssignmentInventoryFixture(t, cp, base, shopInventoryFixture)
	}
	targetID, err := newStudioAttemptID()
	require.NoError(t, err)
	return buildFile{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, StartedAt: time.Now().UTC(),
		Number: 1, Base: base, AttemptID: targetID,
		BaseCommits: map[int]string{0: generatedBase},
		WorkerSlots: []savedBuilderWorkerSlot{{Slot: 0, Handle: "builder"}},
		Slices:      []sliceAssignment{{ServiceKey: "shop", WorkerSlot: 0, WorkerHandle: "builder", State: "active"}},
		Targets: []publishedBuildTarget{{buildTarget: buildTarget{
			ID: targetID, ProjectCommit: base, DesignCommit: record.designCommit, Cause: buildTargetAgreement,
			Agreements: []buildAgreement{{ChangeID: card.ChangeID, RequestRevision: card.RequestRevision}},
		}, BaseCommit: generatedBase}},
		TargetSetup: buildTargetSetup{State: "ready"},
		MadeFrom:    *record.madeFrom, Roles: roles,
		Stories: cloneStorySummaries(record.stories), DesignCommit: record.designCommit, DesignDeps: record.designDeps,
		Answers: nonNilSlice(confirmedAnswers(card)), Examples: nonNilSlice(card.Examples),
		PreservedBehaviors: nonNilSlice(card.PreservedBehaviors),
		TestWriter:         testWriterAssignment{State: testsAssigned},
	}
}

// saveAssignedBuildFixture records a numbered attempt for a consumer test
// that supplies its own branch contents and exercises assignment or verdict
// reads. A replacement gets a different identity even at the same revision.
func saveAssignedBuildFixture(t *testing.T, cp *ControlPlane, card *genhighbay.ChangeCard) buildFile {
	t.Helper()
	roles := buildRolesBuilderAndTestWriter
	if cp.storedEvaluator() {
		roles = buildRolesBuilderOnly
	}
	saved := fixtureOpenBuild(t, cp, card, roles)
	cp.mu.Lock()
	state, err := cp.cards.loadProjectBuilds()
	if err == nil {
		if n := len(state.Finished); n > 0 {
			saved.Number = state.Finished[n-1].Number + 1
		}
		if state.Current != nil {
			saved.Number = state.Current.Number + 1
		}
		state.Current = &saved
		err = cp.cards.saveProjectBuilds(state)
	}
	cp.mu.Unlock()
	require.NoError(t, err)
	return saved
}

// saveStudioWorkerBuildFixture seeds an active shop slice and the test
// assignment, including the generated base and initial slice references.
// Each linked copy keeps its current branch until its worker reads again.
func saveStudioWorkerBuildFixture(t *testing.T, cp *ControlPlane, card *genhighbay.ChangeCard) buildFile {
	t.Helper()
	saved := fixtureOpenBuild(t, cp, card, buildRolesBuilderAndTestWriter)
	generatedBase := saved.CurrentBaseCommit()
	cp.mu.Lock()
	state, err := cp.cards.loadProjectBuilds()
	if err == nil {
		if n := len(state.Finished); n > 0 {
			saved.Number = state.Finished[n-1].Number + 1
		}
		if state.Current != nil {
			saved.Number = state.Current.Number + 1
		}
		state.Current = &saved
		err = cp.cards.saveProjectBuilds(state)
	}
	cp.mu.Unlock()
	require.NoError(t, err)

	workspace := cp.currentWorkspaceDir()
	role := testwriter.BuilderSlotRole(0)
	slice := testwriter.SliceBranch(saved.Number, "shop")
	productionBuildGit(t, workspace, "branch", testwriter.BaseBranch(saved.Number, 0), generatedBase)
	productionBuildGit(t, workspace, "branch", slice, generatedBase)
	_, err = testwriter.MakeCopy(t.Context(), workspace, role, slice, generatedBase)
	require.NoError(t, err)
	_, err = testwriter.MakeCopy(
		t.Context(), workspace, testwriter.TestsRole, testwriter.TestsRole.Branch(saved.Number), generatedBase,
	)
	require.NoError(t, err)
	return saved
}

// saveMarkingReadBuild supplies the durable state a Studio start writes before
// the test writer reads an assignment. The marking read owns preparation.
func saveMarkingReadBuild(
	t *testing.T, cp *ControlPlane, card *genhighbay.ChangeCard,
) *genhighbay.ChangeCard {
	t.Helper()
	saved := fixtureOpenBuild(t, cp, card, buildRolesBuilderAndTestWriter)
	saved.AttemptID = "test-writer-marking-read"
	cp.mu.Lock()
	err := cp.cards.saveOpenBuild(saved)
	cp.mu.Unlock()
	require.NoError(t, err)
	return card
}

// saveStoredCardBuildFixture supplies authored card and build records for
// persistence/approval consumer tests, without claiming a runtime refresh.
func saveStoredCardBuildFixture(
	t *testing.T, cp *ControlPlane, approval *genhighbay.PromotionApproval,
) *genhighbay.ChangeCard {
	t.Helper()
	saveCard(t, cp, nil)
	card := attachBuildSnapshot(t, cp, "chg")
	build := saveStoredBuildFixture(t, cp, card)
	if approval != nil {
		saveAssembledCandidateFixture(t, cp, build.CurrentBaseCommit())
		build = mustOpenBuildFile(t, cp)
		report := passingReport(t, card.RequestRevision, build.AssembledCommit, reportSpec{
			SuiteID: approval.SuiteID, SuiteCommit: approval.SuiteCommit,
			Environment: approval.Environment, Artifacts: approval.Artifacts,
		})
		run := writeTargetVerificationFixture(t, cp, build, report)
		recorded := *approval
		recorded.CandidateCommit = build.AssembledCommit
		recorded.RunID, recorded.TargetID = run.RunID, genhighbay.BuildTargetID(run.StoryContext.TargetID)
		recorded.ReportDigest, recorded.ScenarioCount = report.Digest, report.Counts.Required
		recorded.Agreements = []*genhighbay.AgreedChangeSummary{{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Summary: card.Summary,
		}}
		recorded.TestSource = approvalTestSource(run.Plan.Tests, run.Plan.SuiteCommit)
		stored := loadMetadataRecord(t, cp, card.ChangeID)
		stored.card.Approval = &recorded
		saveMetadataRecord(t, cp, stored)
		card = stored.card
	}
	return card
}

// saveStoredBuildFixture supplies an explicit builder-only numbered record for
// stored-evaluator unit tests. It exercises consumers, not build production.
func saveStoredBuildFixture(t *testing.T, cp *ControlPlane, card *genhighbay.ChangeCard) buildFile {
	t.Helper()
	cp.builderCopyTurn <- struct{}{}
	defer func() { <-cp.builderCopyTurn }()
	build := fixtureOpenBuild(t, cp, card, buildRolesBuilderOnly)
	cp.mu.Lock()
	err := cp.cards.saveOpenBuild(build)
	cp.mu.Unlock()
	require.NoError(t, err)
	return build
}

// singleAgreementStart returns the newly accepted setup and the public build
// view used by fixture assertions.
type singleAgreementStart struct {
	Progress *genhighbay.BuildTargetProgress
	Build    *genhighbay.StartedBuild
}

// addSingleAgreement starts the first target through the same request the
// browser sends, waits for server-owned target preparation to settle, then
// reads the saved build for assignment assertions.
func addSingleAgreement(
	cp *ControlPlane, ctx context.Context, agreement *genhighbay.BuildAgreement,
) (*singleAgreementStart, error) {
	result, err := cp.AddToBuild(ctx, &genhighbay.AddToBuildPayload{
		Agreements: []*genhighbay.BuildAgreement{agreement},
		Base:       genhighbay.NewActiveBuildStateNoOpenBuild(&genhighbay.ActiveBuildStateBranchNoOpenBuild{}),
	})
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(2 * time.Minute)
	for result.Setup.Progress.Kind() == genhighbay.BuildSetupStateKindPreparing && time.Now().Before(deadline) {
		view, viewErr := cp.GetBuild(ctx, &genhighbay.GetBuildPayload{ChangeID: agreement.ChangeID})
		if viewErr != nil {
			return nil, viewErr
		}
		started, ok := view.Build.AsStarted()
		if !ok || started.TargetProgress == nil {
			break
		}
		result = started.TargetProgress
		if result.Setup.Progress.Kind() != genhighbay.BuildSetupStateKindPreparing {
			return &singleAgreementStart{Progress: result, Build: started}, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	view, err := cp.GetBuild(ctx, &genhighbay.GetBuildPayload{ChangeID: agreement.ChangeID})
	if err != nil {
		return nil, err
	}
	build, _ := view.Build.AsStarted()
	if build != nil && build.TargetProgress != nil {
		result = build.TargetProgress
	}
	return &singleAgreementStart{Progress: result, Build: build}, nil
}

// fixtureTestWriterFolder derives the same project-relative copy path as the
// assignment owner, including projects below the repository root.
func fixtureTestWriterFolder(t *testing.T, cp *ControlPlane) string {
	t.Helper()
	workspace, _, _ := cp.currentWorkspaceTarget()
	_, prefix, err := resolveStarterRepo(t.Context(), workspace)
	require.NoError(t, err)
	return filepath.Join(workspace, testwriter.Folder, filepath.FromSlash(prefix))
}

// ensureBuildFixtureRepository creates only a missing test repository and its
// first commit. Existing repositories and their histories remain untouched.
// Plain initial file trees get their repository from commitPlainFixtureTree.
func ensureBuildFixtureRepository(t *testing.T, workspace string) {
	t.Helper()
	if hasEnclosingGitMarker(workspace) {
		return
	}
	if commitPlainFixtureTree(t, workspace) {
		return
	}
	initGitWorktreeForBoundaryTest(t, workspace)
	for _, setting := range []string{"user.name=Build Tester", "user.email=build@example.com", "commit.gpgsign=false", "core.hooksPath=/dev/null", "core.fsmonitor=false", "maintenance.auto=false", "gc.auto=0"} {
		key, value, _ := strings.Cut(setting, "=")
		runGitForTest(t, workspace, "config", key, value)
	}
	runGitForTest(t, workspace, "add", "--all")
	runGitForTest(t, workspace, "commit", "--quiet", "--allow-empty", "-m", "Create the build fixture")
}

// commitPlainFixtureTree makes dir a new repository whose one commit, made
// by initCommittedFixtureGit, holds dir's files, even when dir is inside
// another repository. Identical trees share one in-memory .git snapshot, and
// each dir gets its own copy of it, so tests do not spawn ten Git processes
// per repository. It reports false, changing nothing, when dir holds
// anything other than directories and regular files.
func commitPlainFixtureTree(t *testing.T, dir string) bool {
	t.Helper()
	digest, files, ok := plainWorkspaceDigest(dir)
	if !ok {
		return false
	}
	raw, _ := buildFixtureGitTrees.LoadOrStore(digest, &cachedFixtureTree{})
	entry := raw.(*cachedFixtureTree)
	entry.once.Do(func() {
		entry.owner = t.Name()
		var tmp string
		tmp, entry.err = os.MkdirTemp("", "highbay-build-git-*")
		if entry.err != nil {
			return
		}
		defer os.RemoveAll(tmp)
		if entry.err = materializeFixtureTree(tmp, files); entry.err != nil {
			return
		}
		if entry.err = initCommittedFixtureGit(tmp); entry.err != nil {
			return
		}
		entry.entries, entry.err = snapshotFixtureTree(filepath.Join(tmp, ".git"))
		entry.ready = entry.err == nil
	})
	require.NoError(t, entry.err)
	require.Truef(t, entry.ready, "fixture repository setup failed in %s", entry.owner)
	require.NoError(t, materializeFixtureTree(filepath.Join(dir, ".git"), entry.entries))
	return true
}

// buildStorySource writes the fixture's actors and linear flows with an
// explicit predecessor for each step after the start.
func buildStorySource(t *testing.T, stories []designeval.StorySummary) string {
	t.Helper()
	var source strings.Builder
	source.WriteString("package design\n")
	if len(stories) == 0 {
		return source.String()
	}
	source.WriteString("import . \"github.com/goadesign/highbay/story/dsl\"\n")
	for _, story := range stories {
		fmt.Fprintf(&source, "var _ = Story(%q, func() {\n", story.Name)
		fmt.Fprintf(&source, "Description(%q)\n", story.Description)
		for _, actor := range story.Actors {
			fmt.Fprintf(&source, "Actor(%q, %q, func() { Description(%q) })\n", actor.Key, actor.Title, actor.Description)
		}
		for _, flow := range story.Flows {
			fmt.Fprintf(&source, "Flow(%q, %q, func() {\nDescription(%q)\n", flow.Key, flow.Title, flow.Description)
			for i, step := range flow.Steps {
				switch step.Kind {
				case "start":
					fmt.Fprintf(&source, "Trigger(%q, %q, %q, func() {\n", step.Key, step.ActorKey, step.Summary)
				case "step", "outcome":
					fmt.Fprintf(&source, "Happens(%q, %q, func() {\n", step.Key, step.Summary)
					if i > 0 {
						fmt.Fprintf(&source, "After(%q)\n", flow.Steps[i-1].Key)
					}
					if step.Kind == "outcome" {
						source.WriteString("AsOutcome()\n")
					}
				default:
					t.Fatalf("fixture step %q has unknown kind %q", step.Key, step.Kind)
				}
				fmt.Fprintf(&source, "Description(%q)\n", step.Description)
				source.WriteString("})\n")
			}
			source.WriteString("})\n")
		}
		source.WriteString("})\n")
	}
	canonical, err := designversion.Canonical("design/build_fixture.go", source.String())
	require.NoError(t, err)
	return canonical
}

// hasEnclosingGitMarker checks whether dir or any ancestor inside the temp
// tree already holds a .git directory or worktree file.
func hasEnclosingGitMarker(dir string) bool {
	cur := filepath.Clean(dir)
	for {
		if _, err := os.Lstat(filepath.Join(cur, ".git")); err == nil {
			return true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return false
		}
		cur = parent
	}
}

// plainWorkspaceDigest snapshots a small directory containing only directories
// and regular files and returns a deterministic SHA-256 digest of its paths,
// permissions, and contents.
func plainWorkspaceDigest(root string) (string, []cachedFixtureTreeEntry, bool) {
	entries, err := snapshotFixtureTree(root)
	if err != nil {
		return "", nil, false
	}
	h := sha256.New()
	for _, e := range entries {
		if e.link != "" {
			return "", nil, false
		}
		fmt.Fprintf(h, "%s\x00%o\x00%t\x00%d\x00", e.rel, e.mode, e.dir, len(e.data))
		h.Write(e.data)
	}
	return hex.EncodeToString(h.Sum(nil)), entries, true
}

// initCommittedFixtureGit initializes a standalone repository at dir with
// deterministic test identity, hooks disabled, and one initial commit.
func initCommittedFixtureGit(dir string) error {
	run := func(args ...string) error {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(gitread.Environment(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("git %v: %w: %s", args, err, string(out))
		}
		return nil
	}
	if err := run("init", "--quiet"); err != nil {
		return err
	}
	for _, kv := range [][2]string{
		{"user.name", "Build Tester"},
		{"user.email", "build@example.com"},
		{"commit.gpgsign", "false"},
		{"core.hooksPath", "/dev/null"},
		{"core.fsmonitor", "false"},
		{"maintenance.auto", "false"},
		{"gc.auto", "0"},
	} {
		if err := run("config", kv[0], kv[1]); err != nil {
			return err
		}
	}
	if err := run("add", "--all"); err != nil {
		return err
	}
	return run("commit", "--quiet", "--allow-empty", "-m", "Create the build fixture")
}

// snapshotFixtureTree reads every directory, regular file, and symlink under
// root into immutable memory slices in lexical WalkDir order.
func snapshotFixtureTree(root string) ([]cachedFixtureTreeEntry, error) {
	var out []cachedFixtureTreeEntry
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == root {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			out = append(out, cachedFixtureTreeEntry{rel: rel, link: target})
			return nil
		}
		if d.IsDir() {
			out = append(out, cachedFixtureTreeEntry{rel: rel, mode: info.Mode().Perm() | 0o700, dir: true})
			return nil
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unsupported fixture file mode %v at %s", info.Mode(), rel)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out = append(out, cachedFixtureTreeEntry{rel: rel, mode: info.Mode().Perm(), data: data})
		return nil
	})
	return out, err
}

// materializeFixtureTree writes a snapshotted directory tree under dst.
func materializeFixtureTree(dst string, entries []cachedFixtureTreeEntry) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	for _, e := range entries {
		target := filepath.Join(dst, e.rel)
		switch {
		case e.dir:
			if err := os.MkdirAll(target, e.mode); err != nil {
				return err
			}
		case e.link != "":
			if err := os.Symlink(e.link, target); err != nil {
				return err
			}
		default:
			if err := os.WriteFile(target, e.data, e.mode); err != nil {
				return err
			}
		}
	}
	return nil
}

// fixtureDependencyChanges computes the manifest comparison a fixture saves
// before the normal proposal reader verifies it.
func fixtureDependencyChanges(
	cp *ControlPlane, ctx context.Context, workspace, designCommit string, basis *madeFromSnapshot,
) (*savedDependencyReview, error) {
	manifests, err := readDependencyManifests(
		ctx, filepath.Join(cp.cards.dir, designRepoName), "", designCommit, dependencyFiles[:],
	)
	if err != nil {
		return nil, err
	}
	return compareProposalDependencies(ctx, workspace, basis, manifests)
}
