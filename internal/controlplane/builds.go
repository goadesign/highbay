// This file owns builds: the user's decision to build a confirmed change at
// one revision, saved once per project beside the change cards, and the
// builder's and the test writer's assignments for that build.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
)

type (
	// heldBuild is a saved build together with its change card and whether it
	// is for its change's revision in force, as every read of a build or an
	// assignment reports.
	heldBuild struct {
		// file is the saved build.
		file buildFile
		// record is the saved Change Card for file.ChangeID.
		record storedChangeCard
		// inForce is buildInForce for file and its change's card.
		inForce bool
		// storedEvaluator is true when projectTestSource answers that the
		// project verifies with its stored evaluator (storedEvaluator): then
		// no test writer is used, whatever file records.
		storedEvaluator bool
	}

	// builderAssignment is the builder's saved assignment for one build. It
	// has no state: it exists from the moment the user starts the build, and
	// verification of the build's revision, not the assignment, judges the
	// builder's work.
	builderAssignment struct {
		// Read records that the builder read the assignment in full.
		Read bool `json:"read"`
		// LastCheckPassed and LastCheckAt record the builder's latest
		// completed check_project of this build: its verdict and when it
		// completed. Both are absent until one completed; a new build
		// starts without them.
		LastCheckPassed *bool      `json:"last_check_passed,omitempty"`
		LastCheckAt     *time.Time `json:"last_check_at,omitempty"`
	}
)

const (
	// buildRolesBuilderOnly records a build made with a stored evaluator.
	buildRolesBuilderOnly = "builder_only"
	// buildRolesBuilderAndTestWriter records a build with its own test-writer copy.
	buildRolesBuilderAndTestWriter = "builder_and_test_writer"
	// testsAssigned is the test writer's state until it reports.
	testsAssigned = "assigned"
	// testsReported is the test writer's state after it reported its tests
	// finished and before they are judged.
	testsReported = "reported"
	// testsNeedChanges is the test writer's state after a check found problems.
	testsNeedChanges = "needs_changes"
	// testsAccepted is the test writer's state after a check accepted the tests.
	testsAccepted = "accepted"
	// testsCouldNotRun is the test writer's state after a check could not run
	// for a cause the test writer cannot fix.
	testsCouldNotRun = "could_not_run"
	// maxCheckReason and maxCheckStep bound, in characters, the reason and
	// the user's step of testsCouldNotRun, as the design's TestsCouldNotRun
	// declares.
	maxCheckReason = 1024
	maxCheckStep   = 512
	// testsNotJudged is the sentence every accepted result of the test
	// writer's tests carries, the one value the design's TestsAccepted
	// not_judged allows.
	testsNotJudged = "Highbay checked that these tests build into the generated test program and declare every required scenario; it did not judge what they assert."
)

// GetBuild returns the owner's change's usable build or the landed result for
// its current agreed revision. It returns not_started when neither applies.
// It fails for an unknown change (not_found) or another owner's change
// (forbidden) and changes nothing.
func (c *ControlPlane) GetBuild(ctx context.Context, p *genhighbay.GetBuildPayload) (*genhighbay.ChangeBuild, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	c.mu.RLock()
	record, err := c.ownedCard(principal, p.ChangeID)
	var state projectBuilds
	var provenance madeFromRecord
	if err == nil {
		state, err = c.cards.loadProjectBuilds()
	}
	if err == nil {
		provenance, _, err = c.cards.loadMadeFrom()
	}
	c.mu.RUnlock()
	if err != nil {
		return nil, err
	}
	var saved buildFile
	found := state.Current != nil
	if found {
		saved = *state.Current
	}
	result, runs, err := c.changeBuild(ctx, record, saved, found, draftedBeforeDrop(record, provenance))
	if err != nil {
		return nil, err
	}
	if _, notStarted := result.Build.AsNotStarted(); notStarted {
		landing := state.mergedAgreements()[p.ChangeID].change(record)
		if landing != nil && landing.RequestRevision == record.agreedRevision() {
			result.Build = genhighbay.NewChangeBuildStateMerged(landing)
		}
	} else if build, started := result.Build.AsStarted(); started && saved.newestAcceptedTarget() != nil {
		observed, err := c.team.Service.ReadWorkspaceTeam(ctx)
		if err != nil {
			return nil, err
		}
		_, reviewReady := build.Taking.AsPassed()
		build.TargetProgress, err = c.targetProgress(saved, record, observed, runs, reviewReady)
		if err != nil {
			return nil, err
		}
	}
	return result, nil
}

// GetTestFindings returns, for the owner's page, the text of the findings of
// the owner's change's build, with the build's revision and start time, the
// report checked and the verdict's time; get_build carries only their number.
// It fails for an unknown change or a change with no build (not_found),
// another owner's change (forbidden), and a build whose tests do not need
// changes (conflict), and changes nothing.
func (c *ControlPlane) GetTestFindings(ctx context.Context, p *genhighbay.GetTestFindingsPayload) (*genhighbay.TestFindings, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	held, err := c.ownedBuild(principal, p.ChangeID)
	if err != nil {
		return nil, err
	}
	saved := held.file
	if state := testWriterProgress(held).Tests.Kind(); state != genhighbay.WrittenTestProgressKindNeedsChanges {
		return nil, genhighbay.MakeConflict(fmt.Errorf(
			"the tests of change %q do not need changes: their state is %s, which get_build shows", p.ChangeID, state))
	}
	return &genhighbay.TestFindings{
		ChangeID:        saved.ChangeID,
		RequestRevision: saved.RequestRevision,
		StartedAt:       saved.StartedAt.UTC().Format(time.RFC3339Nano),
		Report:          saved.ReportNumber,
		CheckedAt:       verdictTime(saved.TestWriter.CheckedAt),
		Findings:        slices.Clone(saved.TestWriter.Findings),
	}, nil
}

// ListBuilderAssignments returns the open build's builder assignment while the
// builder has work on it, or an empty list otherwise. It records nothing.
func (c *ControlPlane) ListBuilderAssignments(ctx context.Context) (*genhighbay.BuilderAssignmentList, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	builds, err := c.ownedBuilds(principal.ID)
	if err != nil {
		return nil, err
	}
	items := make([]*genhighbay.BuilderAssignment, 0, len(builds))
	for _, held := range builds {
		hasWork, err := c.builderHasWork(ctx, principal.ID, held)
		if err != nil {
			return nil, err
		}
		if !hasWork {
			continue
		}
		work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
		if held.file.StudioBuild {
			slot, slotOK := resolveBuilderSlot(held.file, principal.CallerID)
			if !slotOK {
				cancel()
				continue
			}
			slotWork := studioSlotHasWork(held.file, slot, hasWork)
			repairPending, rErr := c.slotHasUnrepairedStudioFailure(ctx, held.file, held.record, principal.ID, slot)
			if rErr != nil {
				cancel()
				return nil, rErr
			}
			if !slotWork && !repairPending {
				cancel()
				continue
			}
			_, folder, _, fErr := builderSlotCopyFolder(work, c.activeWorkspaceDir, slot)
			cancel()
			if fErr != nil {
				return nil, fErr
			}
			repair, repairErr := c.readBuilderRepairMaterial(held, slot)
			if repairErr != nil {
				return nil, repairErr
			}
			assign := studioBuilderAssignmentForSlot(held, slot, folder, repair)
			if repairPending {
				assign.Read = false
			}
			items = append(items, assign)
			continue
		}
		_, folder, copyRoot, fErr := builderCopyFolder(work, c.activeWorkspaceDir)
		cancel()
		if fErr != nil {
			return nil, fErr
		}
		if fErr := validateBuilderFolder(folder, copyRoot); fErr != nil {
			return nil, fErr
		}
		items = append(items, builderAssignmentResult(held, folder))
	}
	return &genhighbay.BuilderAssignmentList{Assignments: items}, nil
}

// ListTestWriterAssignments returns the open build's test-writer assignment
// while the test writer has work on it, or an empty list otherwise. It records
// nothing.
func (c *ControlPlane) ListTestWriterAssignments(ctx context.Context) (*genhighbay.TestWriterAssignmentList, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	builds, err := c.ownedBuilds(principal.ID)
	if err != nil {
		return nil, err
	}
	items := make([]*genhighbay.TestWriterAssignmentSummary, 0, len(builds))
	for _, held := range builds {
		if testWriterHasWork(held) {
			items = append(items, testWriterAssignmentItem(held))
		}
	}
	return &genhighbay.TestWriterAssignmentList{Assignments: items}, nil
}

// changeBuild reads and renders record's usable build without changing it.
// The caller has authorized access to record and captured draftPredatesDrop
// from that record and the same locked provenance read. Git and run reads
// happen after the card lock is released.
func (c *ControlPlane) changeBuild(
	ctx context.Context, record storedChangeCard, saved buildFile, found, draftPredatesDrop bool,
) (*genhighbay.ChangeBuild, []verifyrun.Run, error) {
	changeID := record.card.ChangeID
	if !found || saved.ChangeID != changeID || !c.usableBuild(saved) {
		return &genhighbay.ChangeBuild{
			ChangeID: changeID, DraftedBeforeDrop: draftPredatesDrop,
			Build: genhighbay.NewChangeBuildStateNotStarted(&genhighbay.BuildNotStarted{}),
		}, nil, nil
	}
	held := heldBuild{file: saved, record: record, inForce: buildInForce(saved, record), storedEvaluator: c.storedEvaluator()}
	build, runs, err := c.readStartedBuildAt(ctx, record.owner, held, "")
	if err != nil {
		return nil, nil, err
	}
	if record.owner == c.team.Owner {
		for i, slice := range build.Slices {
			if slice.UpdateState == nil || *slice.UpdateState != "waiting" || slice.WorkerHandle == nil {
				continue
			}
			owed, err := studioSliceNotice(saved, saved.Slices[i], *slice.WorkerHandle)
			if err != nil {
				return nil, nil, err
			}
			if c.team.Service.AssignmentNotified(owed) {
				state := "notified"
				slice.UpdateState = &state
			}
		}
	}
	// The branch's current commit is a fact of a build still in progress.
	// Once a verification passed, the build names the verified commit and
	// stays the same when its branch later moves or disappears.
	if _, building := build.Taking.AsBuilding(); building {
		head, err := c.builderBranchHead(ctx, saved)
		if err != nil {
			return nil, nil, err
		}
		if head != "" {
			build.Builder.HeadCommit = &head
		}
	}
	return &genhighbay.ChangeBuild{
		ChangeID: changeID, DraftedBeforeDrop: draftPredatesDrop,
		Build: genhighbay.NewChangeBuildStateStarted(build),
	}, runs, nil
}

// buildInForce reports whether saved is a build of record's agreed revision
// (see storedChangeCard.agreedRevision); get_build and every assignment read
// report it as in_force.
func buildInForce(saved buildFile, record storedChangeCard) bool {
	return saved.RequestRevision == record.agreedRevision()
}

// startedBuild converts a held build into its transport form, rejecting a
// saved Story whose required tests cannot be named by the generator.
func startedBuild(held heldBuild, taking genhighbay.BuildDisposition) (*genhighbay.StartedBuild, error) {
	required, err := requiredStoryTests(held.file.Stories)
	if err != nil {
		return nil, fmt.Errorf("name the required tests of change %q: %w", held.file.ChangeID, err)
	}
	var baseGen *int
	if held.file.StudioBuild {
		bg := held.file.BaseGeneration
		baseGen = &bg
	}
	var earlyReview *genhighbay.EarlyAgreementReview
	if held.inForce {
		earlyReview = earlyAgreementReviewItem(held.record.earlyAgreementReview)
	}
	return &genhighbay.StartedBuild{
		RequestRevision:      held.file.RequestRevision,
		StartedAt:            held.file.StartedAt.UTC().Format(time.RFC3339Nano),
		InForce:              held.inForce,
		BaseGeneration:       baseGen,
		Slices:               studioSliceProgressItems(held.file),
		Builder:              builderProgress(held.file.Builder, held.file.Number),
		TestWriter:           testWriterProgress(held),
		RequiredTestCount:    len(required),
		RequiredTests:        required,
		Answers:              held.file.Answers,
		Examples:             held.file.Examples,
		CoverageStatements:   acceptedCoverageStatements(held),
		EarlyAgreementReview: earlyReview,
		Taking:               taking,
	}, nil
}

// requiredStoryTests shares the generator's mapping across build, assignment
// and run-review reads, preserving declaration order and excluding drafts.
func requiredStoryTests(stories []designeval.StorySummary) ([]*genhighbay.RequiredTest, error) {
	scenarios, _, err := designeval.StoryScenarios(stories)
	if err != nil {
		return nil, err
	}
	required := make([]*genhighbay.RequiredTest, len(scenarios))
	for i, scenario := range scenarios {
		item := &genhighbay.RequiredTest{
			Story: scenario.Story, FlowKey: scenario.Key,
			Scenario: scenario.Scenario, Hook: scenario.Hook, TouchingAgreements: []*genhighbay.BuildAgreement{},
		}
		if len(scenario.ExampleIDs) > 0 {
			item.ExampleIds = slices.Clone(scenario.ExampleIDs)
		}
		required[i] = item
	}
	return required, nil
}

// builderAssignmentResult converts a held build into the builder's
// assignment.
func builderAssignmentResult(held heldBuild, folder string) *genhighbay.BuilderAssignment {
	return &genhighbay.BuilderAssignment{
		ChangeID:        held.file.ChangeID,
		RequestRevision: held.file.RequestRevision,
		InForce:         held.inForce,
		Read:            held.file.Builder.Read,
		WrittenTests:    writtenTests(held),
		WorkingFolder:   folder,
	}
}

// testWriterAssignmentItem converts a held build into the test writer's
// assignment summary.
func testWriterAssignmentItem(held heldBuild) *genhighbay.TestWriterAssignmentSummary {
	return &genhighbay.TestWriterAssignmentSummary{
		ChangeID:        held.file.ChangeID,
		RequestRevision: held.file.RequestRevision,
		InForce:         held.inForce,
		Progress:        testWriterProgress(held),
	}
}

// builderProgress converts the builder's saved assignment of build number.
// It leaves head_commit to the reads that look at the repository.
func builderProgress(saved builderAssignment, number int) *genhighbay.BuilderProgress {
	branch := testwriter.BuilderRole.Branch(number)
	progress := &genhighbay.BuilderProgress{Read: saved.Read, Branch: &branch, LastCheckPassed: saved.LastCheckPassed}
	if saved.LastCheckAt != nil {
		at := saved.LastCheckAt.UTC().Format(time.RFC3339Nano)
		progress.LastCheckAt = &at
	}
	return progress
}

// builderBranchHead returns the commit the builder's branch of saved points
// at, or "" while the branch is missing or still at the build's base.
func (c *ControlPlane) builderBranchHead(ctx context.Context, saved buildFile) (string, error) {
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	workspace, _, _ := c.currentWorkspaceTarget()
	repo, _, err := resolveStarterRepo(work, workspace)
	if err != nil {
		return "", err
	}
	branch := testwriter.BuilderRole.Branch(saved.Number)
	tipBytes, err := runGitRead(work, repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch+"^{commit}")
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return "", nil
		}
		return "", err
	}
	if tip := strings.TrimSpace(string(tipBytes)); tip != saved.Base {
		return tip, nil
	}
	return "", nil
}

// testWriterProgress converts the test writer's saved assignment and the
// build's report number. A build that uses an existing suite or a configured
// evaluator reads not_used.
// decodeBuild accepted only the five saved states below, each with exactly
// its fields.
func testWriterProgress(held heldBuild) *genhighbay.TestWriterProgress {
	saved := held.file.TestWriter
	var tests genhighbay.WrittenTestProgress
	switch {
	case held.storedEvaluator || held.file.existingSuiteCommit() != "":
		tests = genhighbay.NewWrittenTestProgressNotUsed(&genhighbay.TestsNotUsed{})
	case saved.State == testsAssigned:
		tests = genhighbay.NewWrittenTestProgressAssigned(&genhighbay.TestsAssigned{})
	case saved.State == testsReported:
		tests = genhighbay.NewWrittenTestProgressReported(&genhighbay.TestsReported{})
	case saved.State == testsNeedChanges:
		tests = genhighbay.NewWrittenTestProgressNeedsChanges(&genhighbay.TestsNeedChanges{
			FindingCount: len(saved.Findings),
			CheckedAt:    verdictTime(saved.CheckedAt),
		})
	case saved.State == testsAccepted:
		tests = genhighbay.NewWrittenTestProgressAccepted(acceptedTests(saved))
	case saved.State == testsCouldNotRun:
		tests = genhighbay.NewWrittenTestProgressCouldNotRun(&genhighbay.TestsCouldNotRun{
			Reason:    saved.Reason,
			Step:      saved.Step,
			CheckedAt: verdictTime(saved.CheckedAt),
		})
	}
	return &genhighbay.TestWriterProgress{Tests: tests, Read: saved.Read, Report: held.file.ReportNumber}
}

// writtenTests renders, for the builder, where the test writer's tests for
// held stand: not used, not yet accepted, or accepted at a commit. It reads
// the same test selection and saved report as testWriterProgress.
func writtenTests(held heldBuild) genhighbay.AcceptedTestSnapshot {
	saved := held.file.TestWriter
	switch {
	case held.storedEvaluator || held.file.existingSuiteCommit() != "":
		return genhighbay.NewAcceptedTestSnapshotNotUsed(&genhighbay.TestsNotUsed{})
	case saved.State == testsAccepted:
		return genhighbay.NewAcceptedTestSnapshotAccepted(acceptedTests(saved))
	default:
		return genhighbay.NewAcceptedTestSnapshotNotYetAccepted(&genhighbay.TestsNotYetAccepted{})
	}
}

// testWriterHasWork reports whether held needs the test writer: only when the
// build uses Highbay's test writer and its tests are not yet accepted.
func testWriterHasWork(held heldBuild) bool {
	return !held.storedEvaluator &&
		(held.file.Roles == buildRolesBuilderAndTestWriter || held.file.Roles == buildRolesTestWriterOnly) &&
		held.file.TestWriter.State != testsAccepted
}

// acceptedTests renders the test writer's saved acceptance, which every
// reader sees the same way, with the sentence saying what Highbay did not
// judge.
func acceptedTests(saved testWriterAssignment) *genhighbay.TestsAccepted {
	return &genhighbay.TestsAccepted{Commit: saved.Commit, CheckedAt: verdictTime(saved.CheckedAt), NotJudged: testsNotJudged}
}

// verdictTime formats a saved verdict time as its transport form.
func verdictTime(at time.Time) string {
	return at.UTC().Format(time.RFC3339Nano)
}

// recordBuildError records err on span as a failure unless it is a refusal
// the design declares, and returns err.
func recordBuildError(span trace.Span, err error, status string) error {
	var offBranch *genhighbay.CopyOffBranch
	if errors.As(err, &offBranch) {
		return err
	}
	var refused *goa.ServiceError
	if !errors.As(err, &refused) || refused.Fault {
		span.RecordError(err)
		span.SetStatus(codes.Error, status)
	}
	return err
}

// boundedText reports whether s is non-empty and at most limit runes long.
func boundedText(s string, limit int) bool {
	return s != "" && utf8.RuneCountInString(s) <= limit
}

// buildableCard loads the caller's card for changeID and checks that it is
// confirmed at revision. Callers hold c.mu.
func (c *ControlPlane) buildableCard(principal Principal, changeID, revision string) (storedChangeCard, error) {
	record, err := c.ownedCard(principal, changeID)
	if err != nil {
		return storedChangeCard{}, err
	}
	agreed := record.agreedRevision()
	if agreed == "" {
		return storedChangeCard{}, genhighbay.MakeConflict(fmt.Errorf("change_id %q must be confirmed before it is built (status %q)", changeID, record.card.Status))
	}
	if agreed != revision {
		return storedChangeCard{}, genhighbay.MakeConflict(fmt.Errorf("request_revision %q is not the agreed revision of %q, %q; a proposed revision is built only after the user adopts it", revision, changeID, agreed))
	}
	if record.designCommit == "" {
		return storedChangeCard{}, genhighbay.MakeConflict(errors.New("The agreed revision records no design, so there is nothing to build from. Ask your coding agent to propose a revision from its draft, adopt it, then build."))
	}
	return record, nil
}

// ownedCard loads the card for changeID and checks that principal owns it.
// Callers hold c.mu.
func (c *ControlPlane) ownedCard(principal Principal, changeID string) (storedChangeCard, error) {
	record, ok, err := c.cards.load(changeID)
	if err != nil {
		return storedChangeCard{}, err
	}
	if !ok {
		return storedChangeCard{}, genhighbay.MakeNotFound(fmt.Errorf("unknown change_id %q", changeID))
	}
	if record.owner != principal.ID {
		return storedChangeCard{}, genhighbay.MakeForbidden(fmt.Errorf("principal %q is not the owner of change_id %q", principal.ID, changeID))
	}
	return record, nil
}

// ownedBuild loads the build of the caller's change changeID, failing with
// not_found when the change or its build does not exist. Callers hold c.mu.
func (c *ControlPlane) ownedBuild(principal Principal, changeID string) (heldBuild, error) {
	record, err := c.ownedCard(principal, changeID)
	if err != nil {
		return heldBuild{}, err
	}
	saved, found, err := c.cards.loadOpenBuild()
	if err != nil {
		return heldBuild{}, err
	}
	if !found || saved.ChangeID != changeID || !c.usableBuild(saved) {
		return heldBuild{}, genhighbay.MakeNotFound(fmt.Errorf("change_id %q has no usable build; start a new build on the views page", changeID))
	}
	provenance, hasProvenance, err := c.cards.loadMadeFrom()
	if err != nil {
		return heldBuild{}, err
	}
	if hasProvenance && buildDropped(provenance, saved) {
		return heldBuild{}, genhighbay.MakeNotFound(fmt.Errorf("The user dropped change %s: stop work on it; make no more edits or commits for it. The user starts builds on the views page.", saved.ChangeID))
	}
	return heldBuild{file: saved, record: record, inForce: buildInForce(saved, record), storedEvaluator: c.storedEvaluator()}, nil
}

// ownedBuilds returns only the project's one usable build when owner owns its
// card. A corrupt record or required card fails rather than being omitted.
func (c *ControlPlane) ownedBuilds(owner string) ([]heldBuild, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	saved, found, err := c.cards.loadOpenBuild()
	if err != nil || !found {
		return nil, err
	}
	record, found, err := c.cards.load(saved.ChangeID)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("open build names missing change %q", saved.ChangeID)
	}
	provenance, hasProvenance, err := c.cards.loadMadeFrom()
	if err != nil {
		return nil, err
	}
	if hasProvenance && buildDropped(provenance, saved) {
		return nil, nil
	}
	if record.owner != owner || !c.usableBuild(saved) {
		return nil, nil
	}
	return []heldBuild{{file: saved, record: record, inForce: buildInForce(saved, record), storedEvaluator: c.storedEvaluator()}}, nil
}

// usableBuild is the single predicate for every build read and consumer. A build
// started without a writer uses its existing project suite or the configured
// evaluator. A writer build retains its saved copy,
// snapshots and unread work even when its revision is no longer in force.
// Callers pass a build validated by the project record owner.
func (c *ControlPlane) usableBuild(saved buildFile) bool {
	switch saved.Roles {
	case buildRolesBuilderAndTestWriter:
		return true
	case buildRolesBuilderOnly:
		if saved.existingSuiteCommit() != "" {
			return !c.storedEvaluator()
		}
		return c.storedEvaluator()
	case buildRolesTestWriterOnly:
		return !c.storedEvaluator()
	default:
		return false
	}
}

// newestPassedBuild reads every run of this change and returns the newest pass
// accepted for this start's revision, including one accepted exactly at start.
// A later failed run never erases a pass. Missing run storage proves no pass.
func (c *ControlPlane) newestPassedBuild(ctx context.Context, owner string, saved buildFile) (*verifyrun.Run, error) {
	runs, err := c.eligibleBuildRuns(ctx, owner, saved)
	if err != nil || len(runs) == 0 {
		return nil, err
	}
	return &runs[0], nil
}

// builderHasWork reports whether held needs the builder: while no verification
// of this start's change and revision accepted at or after StartedAt has
// passed with inputs that are still current (verificationInputsCurrent). A
// failed run read returns an error rather than reporting no work.
func (c *ControlPlane) builderHasWork(ctx context.Context, owner string, held heldBuild) (bool, error) {
	if held.file.TestWriterOnly {
		return false, nil
	}
	if held.file.StudioBuild {
		if !allSlicesCheckedAt(held.file) || held.file.AssembledCommit == "" {
			return true, nil
		}
		if held.file.AutoVerifyFailure != nil && held.file.AutoVerifyFailure.AssembledCommit == held.file.AssembledCommit {
			return false, nil
		}
		// Highbay starts verification automatically once all Studio slices and
		// tests are ready; assembled Studio builds only owe Builder work when an
		// unrepaired failed verification run needs repair.
		failed, err := c.latestCurrentStudioFailedRun(ctx, held.file, held.record, owner)
		return failed != nil, err
	}
	runs, err := c.eligibleBuildRuns(ctx, owner, held.file)
	if err != nil {
		return false, err
	}
	for _, run := range runs {
		if c.verificationInputsCurrent(held.record, held.file, true, run.Request) {
			return false, nil
		}
	}
	return true, nil
}

// startedBuild renders current run and branch facts outside the card lock.
// Branch names identify the numbered build where its commits were verified;
// later ref changes do not erase a pass or block reads and recovery.
func (c *ControlPlane) startedBuild(ctx context.Context, owner string, held heldBuild) (*genhighbay.StartedBuild, error) {
	return c.startedBuildAt(ctx, owner, held, "")
}

// startedBuildAt uses the caller's captured project commit when provided.
func (c *ControlPlane) startedBuildAt(ctx context.Context, owner string, held heldBuild, project string) (*genhighbay.StartedBuild, error) {
	build, _, err := c.readStartedBuildAt(ctx, owner, held, project)
	return build, err
}

// readStartedBuildAt also returns the history used for the disposition so the
// workspace and build view can show attempts from that same read.
func (c *ControlPlane) readStartedBuildAt(
	ctx context.Context, owner string, held heldBuild, project string,
) (*genhighbay.StartedBuild, []verifyrun.Run, error) {
	c.mu.RLock()
	provenance, found, err := c.cards.loadMadeFrom()
	c.mu.RUnlock()
	if err != nil {
		return nil, nil, err
	}
	if found && buildDropped(provenance, held.file) {
		work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
		defer cancel()
		workspace, _, _ := c.currentWorkspaceTarget()
		repo, _, err := resolveStarterRepo(work, workspace)
		if err != nil {
			return nil, nil, err
		}
		tips, err := buildBranchTips(work, repo, held.file.Number, held.file.StudioBuild)
		if err != nil {
			return nil, nil, err
		}
		branches, err := keptBuildBranches(work, repo, held.file.Base, tips)
		if err != nil {
			return nil, nil, err
		}
		build, err := startedBuild(held, genhighbay.NewBuildDispositionDropped(&genhighbay.BuildDropped{KeptBranches: branches}))
		return build, nil, err
	}
	history, err := c.readBuildRuns(ctx, owner, held.file)
	if err != nil {
		return nil, nil, err
	}
	passed := eligibleBuildRuns(held.file, history)
	if len(passed) == 0 {
		build, err := startedBuild(held, genhighbay.NewBuildDispositionBuilding(&genhighbay.BuildBuilding{}))
		return build, history, err
	}
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	workspace, _, _ := c.currentWorkspaceTarget()
	repo, _, err := resolveStarterRepo(work, workspace)
	if err != nil {
		return nil, nil, err
	}
	if project == "" {
		projectBytes, err := runGitRead(work, repo, "rev-parse", "--verify", "HEAD^{commit}")
		if err != nil {
			return nil, nil, err
		}
		project = strings.TrimSpace(string(projectBytes))
	}
	merged, err := buildRunTaken(work, repo, project, passed)
	if err != nil {
		return nil, nil, err
	}
	if merged != nil {
		build, err := startedBuild(held, genhighbay.NewBuildDispositionMerged(&genhighbay.BuildMerged{
			TargetID: genhighbay.BuildTargetID(merged.Request.StoryContext.TargetID), RunID: merged.Request.RunID,
		}))
		return build, history, err
	}
	run := passingTargetRun(held.file, passed)
	if run == nil {
		build, err := startedBuild(held, genhighbay.NewBuildDispositionBuilding(&genhighbay.BuildBuilding{}))
		return build, history, err
	}
	candidateBranch := testwriter.BuilderRole.Branch(held.file.Number)
	tests := genhighbay.NewMergeableTestSuiteEvaluator(&genhighbay.OperatorEvaluatorTests{})
	if run.Request.Plan.Tests == verify.TestsWritten {
		branch := testwriter.TestsRole.Branch(held.file.Number)
		if held.file.existingSuiteCommit() != "" {
			branch = testwriter.BaseBranch(held.file.Number, held.file.BaseGeneration)
		}
		tests = genhighbay.NewMergeableTestSuiteWrittenTests(&genhighbay.BuildPassedTests{
			Commit: run.Request.Plan.SuiteCommit, Branch: branch,
		})
	}
	baseInBranch, err := buildCommitInHistory(work, repo, held.file.Base, project)
	if err != nil {
		return nil, nil, err
	}
	build, err := startedBuild(held, genhighbay.NewBuildDispositionPassed(&genhighbay.BuildPassed{
		RunID: run.Request.RunID, CandidateCommit: run.Request.Plan.CandidateCommit,
		CandidateBranch: candidateBranch, Tests: tests, BaseInBranch: baseInBranch,
	}))
	return build, history, err
}

// buildCommitInHistory distinguishes a normal non-ancestor from a failed Git
// read; callers supply validated commits and Highbay-owned branch names or HEAD.
func buildCommitInHistory(ctx context.Context, repo, commit, tip string) (bool, error) {
	_, err := runGitRead(ctx, repo, "merge-base", "--is-ancestor", commit, tip)
	if err == nil {
		return true, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return false, fmt.Errorf("check build commit history: %w", err)
}

// activeBuildFound derives the written-test selection from one provenance read.
// Callers hold c.mu and retain found separately when rendering a dropped build.
func (c *ControlPlane) activeBuildFound(saved buildFile, found bool) (bool, error) {
	if !found {
		return false, nil
	}
	provenance, exists, err := c.cards.loadMadeFrom()
	if err != nil {
		return false, err
	}
	return !exists || !buildDropped(provenance, saved), nil
}
