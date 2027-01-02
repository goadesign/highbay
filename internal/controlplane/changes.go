// This file lists the owner's saved Change Cards and lets the views page wait
// until that list or the owner's displayed build, Story, team or target changes.
package controlplane

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// projectChanges holds the card, build, and team facts used by both project reads.
type projectChanges struct {
	list               *genhighbay.ChangeList
	records            []storedChangeCard
	pendingBriefs      []briefRecord
	briefSubmissions   briefSubmissionTimes
	held               *genhighbay.StartedBuild
	heldID             string
	target             *genhighbay.BuildTargetProgress
	agentWork          roleAttentionContext
	agreements         agreementPlacements
	checkableMerges    []*genhighbay.BuildTarget
	mergedChanges      []*genhighbay.MergedChange
	currentDesign      *genhighbay.CurrentDesignSource
	targetBranchCommit *string
	waitingEnhancement *genhighbay.WorkspaceProposal
	requiredFixes      []*genhighbay.WorkspaceProposal
	workspaceTeam      WorkspaceTeam
	terminalRequests   []*genhighbay.WorkspaceAgentRequest
	architectOwesWork  bool
	// landed reports that a change has landed on the project, as Merged
	// lists landings, which ends a first use (firstUseEnded). With an
	// unreadable build history it is false, and each first-use step then
	// refuses with that read failure.
	landed           bool
	activity         []*genhighbay.WorkspaceActivity
	testRepair       *genhighbay.TestRepair
	discardedRepairs []*genhighbay.DiscardedRepair
	testerRecovery   *genhighbay.TesterCheckRecovery
	copyUpdates      []*genhighbay.WorkingCopyUpdate
	migration        *genhighbay.RepositoryMigration
	storyEvaluation  storyEvaluationVersion
	unreadableCards  []unreadableChangeFile
	unreadableBriefs []unreadableChangeFile
	unknown          []*genhighbay.UnreadableWorkspaceChange
}

// briefSubmissionTimes orders the changes in one read by their original submission.
type briefSubmissionTimes map[string]time.Time

// briefDirectionVersion lets the workspace follow new private source reads
// without treating them as a new revision of the direction or its corrections.
type briefDirectionVersion struct {
	Revision        int64 `json:"revision"`
	SourceReadCount int   `json:"source_read_count"`
}

const (
	// defaultChangesWait bounds one wait_for_changes call when nothing changes.
	// It stays below the project server's five-second ordered-shutdown grace,
	// so an open page never makes `highbay stop` wait for its request.
	defaultChangesWait = 4 * time.Second
	// defaultChangesPoll is how often a waiting call reads the list again.
	// Verification runs are written by separate processes, so only reading
	// the saved state sees their progress.
	defaultChangesPoll = time.Second
	// waitForChangesSpan names the waiting read's span. Its spans are
	// exported like every operation's but never saved in the diagnostics
	// history (see diagnosticTracer.Start).
	waitForChangesSpan = "highbay.controlplane.wait_for_changes"
)

// ListChanges returns the caller's saved Change Cards for this project, newest
// original brief submission first (ties by change ID), with the state of each
// card's most recently accepted verification run, whether this server can
// record approvals, and a version that changes whenever any listed value
// changes, a build's get_build rendering changes, the owner's Story
// evaluation starts, finishes or is replaced, or the live target starts,
// becomes ready, accepts a draft, ends or is stopped. The model choice is not
// part of it. A card, build or run record that
// cannot be read fails the call rather than being left out of the list.
func (c *ControlPlane) ListChanges(ctx context.Context) (*genhighbay.ChangeList, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.list_changes")
	defer span.End()
	list, err := c.changeList(ctx, span, principal.ID)
	if err != nil {
		return nil, err
	}
	span.SetAttributes(attribute.Int("highbay.change_count", len(list.Changes)))
	return list, nil
}

// WaitForChanges returns the version of the caller's current change list as
// soon as it differs from p.Since, or after a bounded wait with the unchanged
// version. It reads the saved list again every poll interval and ends early
// when the caller goes away; it never changes anything. The views page keeps
// one such call open, so its span is never saved in the diagnostics history,
// and the call returns the unchanged version as soon as the server begins to
// stop, so an open page never holds the server's shutdown.
func (c *ControlPlane) WaitForChanges(
	ctx context.Context,
	p *genhighbay.WaitForChangesPayload,
) (*genhighbay.ChangeListVersion, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, waitForChangesSpan)
	defer span.End()
	wait := cmp.Or(c.changesWait, defaultChangesWait)
	poll := cmp.Or(c.changesPoll, defaultChangesPoll)
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		state, err := c.readProjectChanges(ctx, span, principal.ID)
		if err != nil {
			return nil, err
		}
		list := state.list
		if list.Version != p.Since {
			span.SetAttributes(attribute.Bool("highbay.changed", true))
			return &genhighbay.ChangeListVersion{Version: list.Version}, nil
		}
		select {
		case <-ctx.Done():
			// The page closed or paused its request; nobody reads a result.
			return nil, ctx.Err()
		case <-deadline.C:
			span.SetAttributes(attribute.Bool("highbay.changed", false))
			return &genhighbay.ChangeListVersion{Version: list.Version}, nil
		case <-c.stopping:
			span.SetAttributes(attribute.Bool("highbay.changed", false))
			return &genhighbay.ChangeListVersion{Version: list.Version}, nil
		case <-c.serverCtx.Done():
			span.SetAttributes(attribute.Bool("highbay.changed", false))
			return &genhighbay.ChangeListVersion{Version: list.Version}, nil
		case <-ticker.C:
		}
	}
}

// changeList preserves the agent-facing list's refusal to return a partial result.
func (c *ControlPlane) changeList(ctx context.Context, span trace.Span, owner string) (*genhighbay.ChangeList, error) {
	state, err := c.readProjectChanges(ctx, span, owner)
	if err != nil {
		return nil, err
	}
	// A card or brief that cannot be read stays out of the list — the
	// workspace view names it with its recovery action — instead of
	// refusing every readable change. The failure stays on the span.
	if len(state.unreadableCards) > 0 {
		span.RecordError(state.unreadableCards[0].err)
		span.SetStatus(codes.Error, "read change cards")
	}
	if len(state.unreadableBriefs) > 0 {
		span.RecordError(state.unreadableBriefs[0].err)
		span.SetStatus(codes.Error, "read submitted briefs")
	}
	if principal, _ := PrincipalFromContext(ctx); principal.Kind == CallerGuide && state.migration != nil {
		switch state.migration.State {
		case "waiting_for_architect", "retry_architect", "ready_to_plan":
			state.list.MigrationToFrame = &genhighbay.MigrationAssignment{
				ChangeID: state.migration.MigrationChangeID, StartingCommit: state.migration.StartingCommit,
			}
		}
	}
	return state.list, nil
}

// recordDamagedRuns records the first damaged saved verification run on a
// short span. Callers that contain damaged runs (listing the readable ones)
// still report the failure instead of dropping the record silently.
func (c *ControlPlane) recordDamagedRuns(
	ctx context.Context, name, changeID string, damaged []verifyrun.DamagedRun,
) {
	if len(damaged) == 0 {
		return
	}
	_, span := c.tracer("highbay/controlplane").Start(
		ctx, name, trace.WithAttributes(attribute.String("highbay.change_id", changeID)),
	)
	span.RecordError(damaged[0].Err)
	span.SetStatus(codes.Error, "read verification runs")
	span.End()
}

// damagedRunIDs returns the IDs of damaged runs in listing order, always
// a non-nil slice so a complete listing encodes an empty list.
func damagedRunIDs(damaged []verifyrun.DamagedRun) []string {
	ids := make([]string, 0, len(damaged))
	for _, run := range damaged {
		ids = append(ids, run.RunID)
	}
	return ids
}

// readProjectChanges snapshots the owner's cards and build together, then
// reads verification outside the card lock. One pass keeps the newest run for
// each change and exact requests needed to classify saved merges.
// The version also covers approval availability, the owner's team and Story
// evaluation, the live target, and the served workspace script.
// A card or pending brief that cannot be read stays in the version and outside the readable
// list. A change held by a damaged record newer than its newest readable
// run stays listed with verification_unreadable set and no
// latest_verification; the span records the damage. An unavailable promotion target leaves
// approvals unavailable, and the span records the cause.
func (c *ControlPlane) readProjectChanges(
	ctx context.Context, span trace.Span, owner string,
) (*projectChanges, error) {
	// Held for the whole read: an initialization cannot take the workspace
	// between this read's look at its phase and its reads of the workspace.
	c.initGate.RLock()
	defer c.initGate.RUnlock()
	c.mu.RLock()
	records, unreadable, err := c.cards.scan()
	if err != nil {
		c.mu.RUnlock()
		span.RecordError(err)
		span.SetStatus(codes.Error, "read change cards")
		return nil, errors.New("list changes: saved change cards could not be read")
	}
	briefs, err := c.cards.readUnevaluatedBriefs(owner, records, unreadable)
	if err != nil {
		c.mu.RUnlock()
		span.RecordError(err)
		span.SetStatus(codes.Error, "read submitted briefs")
		return nil, errors.New("list changes: saved briefs could not be read")
	}
	// A card whose original brief cannot be read is unreadable for this list.
	submissions := make(briefSubmissionTimes, len(records)+len(briefs.pending))
	for _, brief := range briefs.pending {
		submissions[brief.ChangeID] = brief.SubmittedAt
	}
	projectBuild, buildsErr := c.cards.loadProjectBuilds()
	var buildWithoutBrief storedChangeCard
	records = slices.DeleteFunc(records, func(record storedChangeCard) bool {
		if record.owner != owner {
			return true
		}
		id := record.card.ChangeID
		brief, err := c.cards.originalBrief(record)
		if err != nil {
			if projectBuild.Current != nil && projectBuild.Current.ChangeID == id {
				buildWithoutBrief = record
			}
			unreadable = append(unreadable, unreadableChangeFile{
				name:          filepath.Base(c.cards.path(id)),
				err:           fmt.Errorf("read original brief for change %q: %w", id, err),
				changeID:      id,
				withoutDesign: record.designCommit == "" && record.latest().designCommit == "",
			})
			return true
		}
		submissions[id] = brief.SubmittedAt
		return false
	})
	var architectWork bool
	var currentMigration migrationAuthorization
	if owner == c.team.Owner {
		starts, err := c.migrationAuthorizationsFor(briefs.pending)
		if err != nil {
			c.mu.RUnlock()
			return nil, err
		}
		architectWork = architectOwesWork(briefs.pending, records, starts)
		currentMigration, err = activeMigration(starts)
		if err != nil {
			c.mu.RUnlock()
			return nil, err
		}
	}
	// The project build history is one file per project, so an unreadable
	// file cannot be attributed to one Change Card. Continue without builds
	// and list the history as unreadable below rather than refusing every
	// change listing.
	var saved buildFile
	found := projectBuild.Current != nil
	if found {
		saved = *projectBuild.Current
	}
	var (
		provenance    madeFromRecord
		madeFromFound bool
		madeFromErr   error
	)
	if buildsErr == nil {
		provenance, madeFromFound, madeFromErr = c.cards.loadMadeFrom()
	}
	activeFound := found && !buildDropped(provenance, saved)
	c.mu.RUnlock()
	if buildsErr != nil {
		span.RecordError(buildsErr)
		span.SetStatus(codes.Error, "saved build history could not be read")
		projectBuild = projectBuilds{}
		saved = buildFile{}
		found = false
		activeFound = false
	}
	if madeFromErr != nil {
		span.RecordError(madeFromErr)
		span.SetStatus(codes.Error, "read made-from records")
		return nil, errors.New("list changes: saved made-from records could not be read")
	}
	// One reading of the Tester check serves the paused check notice and the
	// open build's tests, so both show the same state and both feed the
	// version a waiting page compares.
	tester := c.readTesterCheck(ctx, projectBuild.TesterCheck)
	principal, _ := PrincipalFromContext(ctx)
	var latest map[string]verifyrun.Run
	var mergeRequests map[string]verifyrun.Request
	var damagedChanges map[string]bool
	var verificationHistoryUnreadable bool
	canRunChecksAgain := owner == c.team.Owner && !c.storedEvaluator()
	if runsDir := c.runsDir; runsDir != "" {
		var runIDs map[string]struct{}
		if canRunChecksAgain {
			runIDs = projectBuild.checksAgainRequestIDs()
		}
		var damaged []verifyrun.DamagedRun
		latest, mergeRequests, damaged, err = verifyrun.LatestByChangeWithRequests(runsDir, owner, runIDs)
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "read verification runs")
			verificationHistoryUnreadable = true
		}
		if len(damaged) > 0 {
			span.RecordError(damaged[0].Err)
			span.SetStatus(codes.Error, "read verification runs")
			damagedChanges = make(map[string]bool, len(damaged))
			for _, d := range damaged {
				// Reuse this view's failed exact result reads when offering fresh checks.
				delete(mergeRequests, d.RunID)
				if d.ChangeID != "" {
					damagedChanges[d.ChangeID] = true
				}
			}
		}
	}
	slices.SortFunc(records, func(a, b storedChangeCard) int {
		return submissions.compare(a.card.ChangeID, b.card.ChangeID)
	})
	buildVersions := make([]string, 0, len(records))
	studioVersions := make([]string, 0, len(records))
	var held *genhighbay.StartedBuild
	var heldRecord storedChangeCard
	var heldEvidence buildVerificationEvidence
	var openBuild *genhighbay.OpenBuildSummary
	items := make([]*genhighbay.ChangeSummary, 0, len(records))
	for _, record := range records {
		build, evidence, err := c.changeBuild(ctx, record, saved, found, draftedBeforeDrop(record, provenance), tester)
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "read builds")
			return nil, errors.New("list changes: saved builds could not be read")
		}
		raw, err := genhighbay.EncodeChangeBuild(build)
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "encode builds")
			return nil, errors.New("list changes: saved builds could not be encoded")
		}
		sum := sha256.Sum256(raw)
		buildVersions = append(buildVersions, hex.EncodeToString(sum[:]))
		studioVer, err := studioCardVersionDigest(record)
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "encode studio state")
			return nil, errors.New("list changes: saved studio state could not be encoded")
		}
		studioVersions = append(studioVersions, studioVer)
		if started, ok := build.Build.AsStarted(); ok && activeFound && saved.ChangeID == record.card.ChangeID {
			held = started
			heldRecord, heldEvidence = record, evidence
			if kind := started.Taking.Kind(); kind != genhighbay.BuildDispositionKindMerged && kind != genhighbay.BuildDispositionKindDropped {
				openBuild = &genhighbay.OpenBuildSummary{
					ChangeID: saved.ChangeID, RequestRevision: saved.RequestRevision,
					StartedAt: saved.StartedAt.UTC().Format(time.RFC3339Nano),
				}
			}
		}
		item := &genhighbay.ChangeSummary{
			ChangeID:               record.card.ChangeID,
			Summary:                record.card.Summary,
			Status:                 record.card.Status,
			RequestRevision:        record.card.RequestRevision,
			VerificationUnreadable: verificationHistoryUnreadable || damagedChanges[record.card.ChangeID],
			SavedAt:                record.savedAt.UTC().Format(time.RFC3339Nano),
		}
		if run, ok := latest[record.card.ChangeID]; ok {
			item.LatestVerification = c.latestVerification(principal.Kind, record, saved, activeFound, run)
		}
		if record.proposed != nil {
			item.ProposedRevision = &record.proposed.card.RequestRevision
		}
		items = append(items, item)
	}
	// A merge Git already shows closes the held build here as recording it
	// will: first use, Merged, placement and Run checks again count only its
	// target. The Change Card's last merge stays the one Highbay recorded.
	placed := projectBuild.withObservedMerge(heldEvidence.merge)
	landed := placed.hasLanding()
	// init_project holds the workspace while it prepares the starter.
	// Keep workspace reads, including design refresh state, in the
	// non-initializing path so the page can still poll for progress.
	// initGate keeps initialization from starting during those reads.
	initializing := c.initPhase.Load()
	approvalAvailable := false
	var adoption string
	var slotCheck *genhighbay.RepositoryCheckActivity
	var (
		story            storyEvaluationVersion
		draftState       *string
		testRepair       *genhighbay.TestRepair
		discardedRepairs []*genhighbay.DiscardedRepair
	)
	if initializing == nil {
		if owner == c.team.Owner {
			testRepair, err = c.readTestRepairOverview(ctx)
			if err != nil {
				return nil, err
			}
			discardedRepairs, err = c.discardedRepairViews()
			if err != nil {
				span.RecordError(err)
				span.SetStatus(codes.Error, "read discarded repairs")
				return nil, err
			}
		}
		// The checks follow first use, and after it the recovery of a migration
		// held for a feature (addMigrationRecovery), which the page also shows.
		if !landed || currentMigration.holdsFeature() {
			adoption, slotCheck, err = c.adoptionVersion(ctx)
			if err != nil {
				return nil, err
			}
		}
		_, err = c.resolvePromotion(ctx)
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "resolve promotion target")
		}
		// approve_merge refuses without verification, promotion target or not.
		_, noVerif := c.verifier.(noVerification)
		approvalAvailable = err == nil && !noVerif
		var storyCurrent bool
		story, storyCurrent = c.storyEvaluation(owner, provenance, madeFromFound)
		if len(items) == 0 {
			hasDraft := madeFromFound && c.draftOwner.Load() != nil && *c.draftOwner.Load() == owner
			initCompleted := c.initOwner.Load() != nil && *c.initOwner.Load() == owner
			storyState := storyRefreshStateNone
			if storyCurrent {
				storyState = story.State
			}
			draftState = firstChangeDraftState(storyState, hasDraft, initCompleted)
		}
	}
	// The branch the open build would merge into. Only an open build that has
	// not been merged needs it, and a build implies the project's Git
	// repository exists. A failed read keeps the list working without a merge
	// target, as merge_change reads the branch again before any write; span
	// records the cause.
	var targetBranch, targetBranchCommit *string
	if initializing == nil && openBuild != nil {
		c.workspaceMu.RLock()
		workspace := c.activeWorkspaceDir
		c.workspaceMu.RUnlock()
		branch, attached, err := checkedOutBranch(ctx, workspace)
		switch {
		case err != nil:
			span.RecordError(err)
			span.SetStatus(codes.Error, "read checked-out branch")
		case attached:
			tip, err := runGitRead(ctx, workspace, "rev-parse", "--verify", "refs/heads/"+branch)
			if err != nil {
				span.RecordError(err)
				span.SetStatus(codes.Error, "read branch tip for approval")
			} else {
				targetBranch = &branch
				targetBranchCommit = new(strings.TrimSpace(string(tip)))
			}
		}
	}
	// The team's bounded snapshot includes the observed Chorus version. A
	// changed message ends a wait without reading the full conversation here.
	var team *genhighbay.TeamSnapshot
	var workspaceTeam WorkspaceTeam
	if c.team.Owner == owner {
		workspaceTeam, err = c.team.Service.ReadWorkspaceTeam(ctx)
		if err != nil {
			return nil, err
		}
		team = workspaceTeam.Snapshot
		retireSettledDesignWork(team, workspaceTeam.PendingActivities, records)
		if principal.Kind == CallerGuide || !architectWork && architectRecoveryNeedsWork(workspaceTeam) {
			c.mu.RLock()
			refreshes, err := c.pendingDrawingRefreshes(ctx, records)
			c.mu.RUnlock()
			if err != nil {
				return nil, err
			}
			architectWork = architectWork || slices.ContainsFunc(refreshes, drawingRefreshOwesArchitect)
			if principal.Kind == CallerGuide && len(refreshes) != 0 {
				commits := make(map[string]genhighbay.RepositoryCommit, len(refreshes))
				for _, refresh := range refreshes {
					commits[refresh.task.ChangeID] = refresh.task.StartingCommit
				}
				for _, item := range items {
					if commit, found := commits[item.ChangeID]; found {
						item.DrawingRefresh = &genhighbay.PendingDrawingRefresh{Commit: commit}
					}
				}
			}
		}
	}
	var currentDesign *genhighbay.CurrentDesignSource
	if initializing == nil && owner == c.team.Owner {
		directory, dev, ino := c.currentWorkspaceTarget()
		_, _, head, err := currentProjectCommit(ctx, directory)
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "read Current design commit")
		} else if head != "" {
			layoutVersion, err := currentDesignLayoutVersion(directory, dev, ino)
			if err != nil {
				span.RecordError(err)
				span.SetStatus(codes.Error, "read Current design layout")
			} else {
				currentDesign = &genhighbay.CurrentDesignSource{
					Commit: genhighbay.RepositoryCommit(head), LayoutVersion: layoutVersion,
					Verified: designCommitVerified(owner, head, latest, records),
				}
			}
		}
	}
	designing := make([]*genhighbay.DesigningChange, 0, len(briefs.pending))
	deliveries := make(map[string]*briefDelivery)
	deliveryResults := make(map[string]*genhighbay.BriefDelivery, len(briefs.pending))
	briefOutcomes := make(map[string]briefDirectionVersion)
	for _, brief := range briefs.pending {
		designing = append(designing, &genhighbay.DesigningChange{
			ChangeID: brief.ChangeID, Summary: briefSummary(brief.Brief),
			SubmittedAt: brief.SubmittedAt.Format(time.RFC3339Nano), ArchitectReadAt: formatBriefRead(brief),
		})
		if brief.Delivery != nil {
			deliveries[brief.ChangeID] = brief.Delivery
		}
		deliveryResults[brief.ChangeID] = brief.deliveryResult()
		if brief.Outcomes != nil {
			briefOutcomes[brief.ChangeID] = briefDirectionVersion{
				Revision:        brief.Outcomes.Revision,
				SourceReadCount: len(brief.Outcomes.Direction.SourceReads),
			}
		}
	}
	unknown := make([]*genhighbay.UnreadableWorkspaceChange, 0, len(unreadable)+len(briefs.unreadable)+1)
	var unreadableNames []string
	if owner == c.team.Owner {
		if buildsErr != nil {
			history := unreadableChangeFile{name: openBuildRecordFile, err: buildsErr}
			unreadableNames = append(unreadableNames, history.name)
			unknown = append(unknown, &genhighbay.UnreadableWorkspaceChange{
				Subject: unreadableBuildHistory, Recovery: history.recovery(),
			})
		}
		for _, problem := range append(unreadable, briefs.unreadable...) {
			unreadableNames = append(unreadableNames, problem.name)
			row := &genhighbay.UnreadableWorkspaceChange{Subject: unreadableRequest, Recovery: problem.recovery()}
			if brief := briefs.cardBriefs[problem.name]; brief.ChangeID != "" {
				summary := briefSummary(brief.Brief)
				row.ChangeID, row.Summary = &brief.ChangeID, &summary
			} else if problem.changeID != "" {
				// The card read but its original brief did not, so the
				// card's own ID is the only name this record can carry.
				row.ChangeID = &problem.changeID
			}
			unknown = append(unknown, row)
		}
	}
	var target *genhighbay.BuildTargetProgress
	var agentWork roleAttentionContext
	if activeFound && c.team.Owner == owner && openBuild != nil {
		target, agentWork, err = c.targetProgress(
			ctx, c.currentWorkspaceDir(), projectBuild, tester, heldRecord, workspaceTeam,
			heldEvidence, held.Taking.Kind(),
		)
		if err != nil {
			return nil, err
		}
		if target != nil {
			agreements := target.Target.Agreements
			latestAgreement := agreements[len(agreements)-1]
			openBuild.ChangeID, openBuild.RequestRevision = latestAgreement.ChangeID, latestAgreement.RequestRevision
		}
	} else if activeFound && c.team.Owner == owner && buildWithoutBrief.card != nil && c.usableBuild(saved) {
		// Workers can still read this build even when the owner cannot open its
		// change. Check for a landing before offering recovery for saved work.
		runs, err := c.readBuildRuns(ctx, owner, saved)
		if err != nil && !errors.Is(err, errBuildRunsUnreadable) {
			return nil, err
		}
		evidence := buildVerificationEvidence{runs: runs, listingFailed: errors.Is(err, errBuildRunsUnlisted)}
		landing, err := observedBuildLanding(ctx, c.currentWorkspaceDir(), saved, runs)
		if err != nil {
			return nil, err
		}
		if landing == nil {
			agentWork, err = c.buildAgentWork(projectBuild, buildWithoutBrief, evidence, workspaceTeam)
			if err != nil {
				return nil, err
			}
			err = c.testerRestartWorkAt(ctx, c.currentWorkspaceDir(), workspaceTeam, &agentWork)
			if err != nil {
				return nil, err
			}
		}
	}
	if team != nil {
		facts := milestoneContext{
			build: saved, buildFound: activeFound, runs: heldEvidence.runs,
			records: make(map[string]storedChangeCard, len(records)),
		}
		for _, record := range records {
			if record.card != nil {
				facts.records[record.card.ChangeID] = record
			}
		}
		facts.skepticRecords = facts.records
		c.composeProgressMilestoneEntries(workspaceTeam, facts)
	}
	var agreements agreementPlacements
	var checkable []*genhighbay.BuildTarget
	var merged []*genhighbay.MergedChange
	var migration *genhighbay.RepositoryMigration
	var waitingEnhancement *genhighbay.WorkspaceProposal
	var requiredFixes []*genhighbay.WorkspaceProposal
	recorded := projectBuild.mergedAgreements()
	landings := placed.mergedAgreements()
	for i, record := range records {
		id := record.card.ChangeID
		items[i].LastMerge = recorded[id].change(record)
		if landing := landings[id].change(record); landing != nil {
			merged = append(merged, landing)
		}
	}
	slices.SortFunc(merged, func(a, b *genhighbay.MergedChange) int {
		return cmp.Or(
			cmp.Compare(landings[b.ChangeID].buildNumber, landings[a.ChangeID].buildNumber),
			strings.Compare(a.ChangeID, b.ChangeID),
		)
	})
	if c.team.Owner == owner {
		var targets []*buildTarget
		if canRunChecksAgain && !isOpenTarget(held) {
			targets = c.checkableMerges(ctx, owner, records, placed, mergeRequests, latest)
		}
		agreements, err = c.projectAgreements(ctx, records, placed, provenance, targets...)
		if err != nil {
			return nil, err
		}
		if buildsErr != nil {
			// Without the history, an agreement that already landed looks like
			// one still to build. Keep every agreement listed as waiting and
			// offer none of them for a build.
			agreements.Ready, agreements.Blocker = []*genhighbay.BuildAgreement{}, nil
		}
		checkable = make([]*genhighbay.BuildTarget, 0, len(targets))
		for _, target := range targets {
			checkable = append(checkable, buildTargetResult(target))
		}
		if currentMigration.holds() {
			migration, err = c.readRepositoryMigrationProgress(ctx, currentMigration.changeID)
			if err != nil && !expectedRequestRefusal(err) {
				return nil, err
			}
		}
		if target != nil && projectBuild.Current != nil {
			c.mu.RLock()
			waitingEnhancement, requiredFixes, err = c.targetWaitingProposals(projectBuild, *projectBuild.Current.newestAcceptedTarget())
			c.mu.RUnlock()
			if err != nil {
				return nil, err
			}
		}
	}
	state := &projectChanges{
		list: &genhighbay.ChangeList{
			Changes: items, Designing: designing, UnreadableChanges: unknown, ApprovalAvailable: approvalAvailable,
			InitializingPhase: initializing, DraftState: draftState, TargetBranch: targetBranch, OpenBuild: openBuild,
		},
		records: records, pendingBriefs: briefs.pending, briefSubmissions: submissions,
		held: held, heldID: saved.ChangeID, target: target, agentWork: agentWork, agreements: agreements,
		checkableMerges: checkable, mergedChanges: merged, currentDesign: currentDesign, targetBranchCommit: targetBranchCommit,
		waitingEnhancement: waitingEnhancement, requiredFixes: requiredFixes,
		workspaceTeam: workspaceTeam, testRepair: testRepair, discardedRepairs: discardedRepairs,
		migration: migration, storyEvaluation: story,
		architectOwesWork: architectWork, landed: landed,
		testerRecovery:  tester.recovery(placed.savedOpenBuild(provenance)),
		copyUpdates:     c.workingCopyUpdates(placed.savedOpenBuild(provenance), projectBuild.CopyUpdates),
		unreadableCards: unreadable, unreadableBriefs: briefs.unreadable, unknown: unknown,
	}
	if team != nil {
		state.terminalRequests = workspaceTerminalRequests(state)
		state.activity = selectWorkspaceActivity(state, slotCheck)
	}
	// Use the wire encoders so an absent progress union is omitted from
	// settled runs and a new stage changes the version a browser waits on.
	changeWire := make([]json.RawMessage, len(items))
	for i, item := range items {
		encoded, err := genhighbay.EncodeChangeSummary(item)
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "encode change summary")
			return nil, fmt.Errorf("encode change summary for version: %w", err)
		}
		changeWire[i] = encoded
	}
	var targetWire json.RawMessage
	if target != nil {
		targetWire, err = genhighbay.EncodeBuildTargetProgress(target)
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "encode build target progress")
			return nil, fmt.Errorf("encode build target progress for version: %w", err)
		}
	}
	raw, err := json.Marshal(struct {
		WorkspaceBuild     string                                  `json:"workspace_build"`
		Adoption           string                                  `json:"adoption,omitempty"`
		TestRepair         *genhighbay.TestRepair                  `json:"test_repair,omitempty"`
		DiscardedRepairs   []*genhighbay.DiscardedRepair           `json:"discarded_repairs,omitempty"`
		Migration          *genhighbay.RepositoryMigration         `json:"migration,omitempty"`
		TesterRecovery     *genhighbay.TesterCheckRecovery         `json:"tester_check_recovery,omitempty"`
		CopyUpdates        []*genhighbay.WorkingCopyUpdate         `json:"working_copy_updates,omitempty"`
		Designing          []*genhighbay.DesigningChange           `json:"designing"`
		Deliveries         map[string]*briefDelivery               `json:"brief_deliveries,omitempty"`
		BriefOutcomes      map[string]briefDirectionVersion        `json:"brief_outcomes,omitempty"`
		Changes            []json.RawMessage                       `json:"changes"`
		Builds             []string                                `json:"builds"`
		Studio             []string                                `json:"studio,omitempty"`
		CurrentDesign      *genhighbay.CurrentDesignSource         `json:"current_design,omitempty"`
		ApprovalAvailable  bool                                    `json:"approval_available"`
		Team               *genhighbay.TeamSnapshot                `json:"team"`
		PersonQuestions    []*genhighbay.PersonQuestionRequest     `json:"person_questions,omitempty"`
		StoryEvaluation    storyEvaluationVersion                  `json:"story_evaluation"`
		LiveTarget         liveTargetVersion                       `json:"live_target"`
		Initializing       *string                                 `json:"initializing,omitempty"`
		DraftState         *string                                 `json:"draft_state,omitempty"`
		TargetBranch       *string                                 `json:"target_branch,omitempty"`
		TargetBranchCommit *string                                 `json:"target_branch_commit,omitempty"`
		OpenBuild          *genhighbay.OpenBuildSummary            `json:"open_build,omitempty"`
		BuildTarget        json.RawMessage                         `json:"build_target,omitempty"`
		Agreements         agreementPlacements                     `json:"agreements"`
		RequiredFixes      []*genhighbay.WorkspaceProposal         `json:"required_fixes,omitempty"`
		CheckableMerges    []*genhighbay.BuildTarget               `json:"checkable_merges"`
		UnreadableFiles    []string                                `json:"unreadable_files,omitempty"`
		Unreadable         []*genhighbay.UnreadableWorkspaceChange `json:"unreadable,omitempty"`
		Activity           []*genhighbay.WorkspaceActivity         `json:"activity,omitempty"`
		TerminalRequests   []*genhighbay.WorkspaceAgentRequest     `json:"terminal_requests,omitempty"`
	}{ViewsPageScriptSHA256, adoption, testRepair, discardedRepairs, migration, state.testerRecovery, state.copyUpdates, designing, deliveries, briefOutcomes, changeWire, buildVersions, studioVersions, currentDesign, approvalAvailable, team, workspaceTeam.PersonQuestions, story, c.liveTargetVersion(), initializing, draftState, targetBranch, targetBranchCommit,
		openBuild, targetWire, agreements, requiredFixes, checkable, unreadableNames, unknown, state.activity,
		state.terminalRequests})
	if err != nil {
		err = fmt.Errorf("encode change list version: %w", err)
		span.RecordError(err)
		span.SetStatus(codes.Error, "encode change list")
		return nil, err
	}
	sum := sha256.Sum256(raw)
	for _, pending := range designing {
		pending.Delivery = deliveryResults[pending.ChangeID]
	}
	state.list.Version = hex.EncodeToString(sum[:])
	return state, nil
}

// currentDesignLayoutVersion reads file metadata without opening the diagram
// at each poll. A save replaces the file, which changes the version. Only the
// snapshot's layout_digest identifies the file's content.
func currentDesignLayoutVersion(dir string, dev, ino uint64) (string, error) {
	_, project, err := openModuleRootWithIdentity(dir, dev, ino)
	if err != nil {
		return "", err
	}
	info, statErr := project.Lstat(diagramLayoutPath)
	if errors.Is(statErr, fs.ErrNotExist) {
		statErr = nil
	}
	if err := errors.Join(statErr, project.Close()); err != nil {
		return "", err
	}
	version := fmt.Sprintf("%d:%d", dev, ino)
	if info != nil {
		stat := info.Sys().(*syscall.Stat_t)
		version += fmt.Sprintf(":%d:%d:%d:%d", stat.Ino, info.Size(), info.ModTime().UnixNano(), info.Mode())
	}
	sum := sha256.Sum256([]byte(version))
	return hex.EncodeToString(sum[:]), nil
}

// compare puts the newer original brief first and uses its change ID for equal times.
func (submissions briefSubmissionTimes) compare(a, b string) int {
	return cmp.Or(submissions[b].Compare(submissions[a]), strings.Compare(a, b))
}

// briefSummary takes the first line of a saved brief for lists without changing the brief.
func briefSummary(brief string) string {
	summary, _, _ := strings.Cut(strings.TrimSpace(brief), "\n")
	runes := []rune(summary)
	if len(runes) > 120 {
		return strings.TrimRight(string(runes[:120]), " \t") + "…"
	}
	return summary
}

// firstChangeDraftState reports the control plane's own progress toward a
// project's first Change Card while no card is saved and init_project is idle.
func firstChangeDraftState(storyState string, hasDraft, initCompleted bool) *string {
	var state string
	switch {
	case storyState == storyRefreshStateRunning:
		state = "evaluating_story"
	case storyState == storyRefreshStateSucceeded:
		state = "story_ready"
	case storyState == storyRefreshStateFailed:
		state = "story_failed"
	case hasDraft:
		state = "editing"
	case initCompleted:
		state = "initialized"
	default:
		return nil
	}
	return &state
}

// changeVerification keeps a failed history read distinct from a change
// without any runs. The card remains available in both cases.
func (c *ControlPlane) changeVerification(
	ctx context.Context, kind CallerKind, record storedChangeCard,
	build buildFile, active bool, buildErr error,
) *genhighbay.ChangeVerification {
	result := &genhighbay.ChangeVerification{}
	if c.runsDir == "" {
		return result
	}
	_, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.change_verification",
		trace.WithAttributes(attribute.String("highbay.change_id", record.card.ChangeID)))
	defer span.End()
	if buildErr != nil {
		span.RecordError(buildErr)
		span.SetStatus(codes.Error, "read the active build's verification inputs")
		result.VerificationUnreadable = true
		return result
	}
	run, found, err := verifyrun.LatestForChange(c.runsDir, record.owner, record.card.ChangeID)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "read verification runs")
		result.VerificationUnreadable = true
	} else if found {
		result.LatestVerification = c.latestVerification(kind, record, build, active, run)
	}
	return result
}

// latestVerification gives list and detail readers the same outcome and
// freshness. Only an agent allowed to inspect this run gets its exact call.
func (c *ControlPlane) latestVerification(
	kind CallerKind, record storedChangeCard, build buildFile, active bool, run verifyrun.Run,
) *genhighbay.VerificationRunSummary {
	summary := &genhighbay.VerificationRunSummary{
		RunID: run.Request.RunID, State: verificationRunOutcome(run),
		InputsCurrent: c.verificationInputsCurrent(record, build, active, run.Request),
		AcceptedAt:    run.Request.AcceptedAt.UTC().Format(time.RFC3339Nano),
		Progress:      verificationProgress(run.State),
	}
	if (summary.State == "failed" || summary.State == "not_completed") &&
		kind != CallerUser && OperationAllowed(kind, "get_verification") {
		summary.GetVerification = &genhighbay.GetVerificationPayload{RunID: summary.RunID}
	}
	return summary
}

// verificationRunOutcome reduces the run's observed state to its displayable outcome.
func verificationRunOutcome(run verifyrun.Run) string {
	switch run.State.Kind {
	case verifyrun.StateRunning:
		return "running"
	case verifyrun.StateCompleted:
		if run.Passed() {
			return "passed"
		}
		return "failed"
	case verifyrun.StateNotCompleted:
		return "not_completed"
	default:
		panic("unknown verification run state")
	}
}

// studioRunMatchesBuildIdentity reports whether req carries the exact recorded
// Studio build provenance (build number, start time, target ID, base
// generation, and accepted-at bound) matching build.
func studioRunMatchesBuildIdentity(build buildFile, req verifyrun.Request) bool {
	target := build.newestAcceptedTarget()
	return target != nil && build.PendingBaseGen == nil && len(build.PendingTargets) == 0 && !req.AcceptedAt.Before(build.StartedAt) &&
		req.StoryContext.State == verifyrun.StoryRecorded &&
		req.StoryContext.BuildNumber == build.Number &&
		req.StoryContext.BuildStartedAt.Equal(build.StartedAt) &&
		req.StoryContext.TargetID == target.ID &&
		req.StoryContext.BaseGeneration != nil && *req.StoryContext.BaseGeneration == build.BaseGeneration &&
		build.startupMatches(req)
}

// verificationInputsCurrent compares only the agreed revision, Studio build
// target, base generation, assembled commit, and selected tests.
// Written tests use the build already read by the owning operation. Stored
// evaluators use the configured suite. Studio runs also require an active,
// undropped Studio build.
// A matching run remains historical evidence of its recorded candidate; it
// does not establish the state of a working tree, deployment or approval.
func (c *ControlPlane) verificationInputsCurrent(
	record storedChangeCard,
	build buildFile,
	found bool,
	req verifyrun.Request,
) bool {
	plan := req.Plan
	revision := record.agreedRevision()
	if build.ChangeID == req.ChangeID {
		revision = build.RequestRevision
	}
	if revision == "" || plan.RequestRevision != revision {
		return false
	}
	if req.StoryContext.TargetID != "" {
		target := build.newestAcceptedTarget()
		if !found || target == nil || target.ID != req.StoryContext.TargetID ||
			build.Number != req.StoryContext.BuildNumber || !build.StartedAt.Equal(req.StoryContext.BuildStartedAt) {
			return false
		}
	}
	if build.ChangeID == req.ChangeID {
		if !found || build.ChangeID != record.card.ChangeID || !c.usableBuild(build) {
			return false
		}
		if build.AssembledCommit == "" || plan.CandidateCommit != build.AssembledCommit {
			return false
		}
		if !build.TestWriterOnly && !allSlicesCheckedAt(build) {
			return false
		}
		if plan.Tests == verify.TestsWritten && plan.BaseCommit != build.testsBaseCommit() {
			return false
		}
		if !studioRunMatchesBuildIdentity(build, req) {
			return false
		}
	}
	switch v := c.verifier.(type) {
	case storedVerification:
		selected := v.cfg.Plan
		return plan.Tests == verify.TestsEvaluator &&
			plan.SuiteRepo == selected.SuiteRepo && plan.SuiteCommit == selected.SuiteCommit &&
			plan.SuiteModule == selected.SuiteModule && plan.SuiteCommand == selected.SuiteCommand
	case writtenTestVerification:
		return found && build.ChangeID == record.card.ChangeID && c.usableBuild(build) &&
			build.RequestRevision == revision && plan.Tests == verify.TestsWritten &&
			plan.SuiteCommit != "" && plan.SuiteCommit == build.writtenSuiteCommit()
	default:
		return false
	}
}
