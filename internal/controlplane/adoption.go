// This file owns first-use repository decisions and their effects on whether
// the Architect can start working on a saved feature request.
package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/repoclass"
	"golang.org/x/sys/unix"
)

type (
	// WorkspaceObservation reports established design evidence or a repository
	// inspection whose findings determine the first-use setup step.
	WorkspaceObservation struct {
		Established bool
		Inspection  repoclass.Inspection
	}

	// ObserveWorkspace supplies repository facts for the bound physical root.
	ObserveWorkspace func(context.Context, string) (WorkspaceObservation, error)

	// adoptionReading is one first-use readiness reading. The adoption is
	// nil once the workspace has an established design.
	adoptionReading struct {
		adoption *genhighbay.WorkspaceAdoption
		// stop is the owner's stop of a check on the reading's checkout, from
		// the same saved state, or nil. Discover shows a project blocker in
		// place of its restart, so the next action alone can hide it.
		stop *stoppedCheck
	}

	// adoptionTarget is the immutable module a baseline check applies to.
	adoptionTarget struct {
		Directory string                      `json:"directory"`
		Device    uint64                      `json:"device"`
		Inode     uint64                      `json:"inode"`
		VolumeID  string                      `json:"volume_id,omitempty"`
		Class     repoclass.Class             `json:"class"`
		Commit    genhighbay.RepositoryCommit `json:"commit"`
		Module    string                      `json:"module"`
	}

	// savedAdoption keeps the last baseline for this project.
	savedAdoption struct {
		Baseline       *genhighbay.BaselineCheck `json:"baseline,omitempty"`
		BaselineTarget adoptionTarget            `json:"baseline_target"`
		// BaselineStartedAt is when Baseline started. Discover shows it to the
		// owner who confirms that a baseline's commands ended.
		BaselineStartedAt time.Time `json:"baseline_started_at,omitzero"`
		// PreviousBaseline identifies the earlier failure on the selected
		// commit. Its original operation owns the logs and test source.
		PreviousBaseline *genhighbay.BaselineCheck `json:"previous_baseline,omitempty"`
		// Rerun records that the latest check used the explicit rerun action.
		// An older result can be visible without granting that authorization.
		Rerun bool `json:"rerun,omitempty"`
		// Dependencies records the outcome of selecting the committed design dependencies.
		Dependencies *adoptionDependencies `json:"dependencies,omitempty"`
		// Stopped holds the owner's stops, at most one per checkout; see
		// stoppedCheck. Every write of the saved adoption keeps them.
		Stopped []stoppedCheck `json:"stopped,omitempty"`
		// ImportScan distinguishes an older pass from an inspected module,
		// including a module that has no generated inventory.
		ImportScan importScanOutcome `json:"import_scan,omitempty"`
		// ImportCheckFailure persists a failed generation until the owner retries.
		ImportCheckFailure *genhighbay.ServiceImportCheckFailure `json:"import_check_failure,omitempty"`
		// ImportGeneration is read from the passed baseline's operation
		// when its generation no longer holds the operation lock.
		ImportGeneration *serviceImportGeneration `json:"-"`
		// ServiceImports summarizes the check output for Discover.
		ServiceImports *genhighbay.ServiceImportReview `json:"service_imports,omitempty"`
		// ImportDecision comes from the accepted request, never a second saved copy.
		ImportDecision genhighbay.RepositoryStrategy `json:"-"`
	}
)

const (
	// adoptionFile belongs to the project card store, outside the Git tree.
	adoptionFile = "workspace-adoption.json"
	// adoptionStaging holds the next complete state until it is synced.
	adoptionStaging = "workspace-adoption.json.tmp"
)

// requireAdoptionOwner admits only the project owner to repository setup.
func (c *ControlPlane) requireAdoptionOwner(ctx context.Context) error {
	p, ok := PrincipalFromContext(ctx)
	if !ok || p.ID != c.team.Owner || p.Kind != CallerUser {
		return genhighbay.MakeForbidden(errors.New("only the project owner can access repository setup"))
	}
	return nil
}

// inspectAdoption confirms the bound directory identity and reads its current
// repository. The caller holds workspaceMu through the inspection.
func (c *ControlPlane) inspectAdoption(ctx context.Context) (repoclass.Inspection, adoptionTarget, error) {
	return c.inspectAdoptionDirectory(ctx, c.activeWorkspaceDir, c.boundWorkspaceDev, c.boundWorkspaceIno)
}

// inspectAdoptionDirectory reads one workspace whose directory identity the caller owns.
func (c *ControlPlane) inspectAdoptionDirectory(
	ctx context.Context, dir string, dev, ino uint64,
) (repoclass.Inspection, adoptionTarget, error) {
	_, root, err := openModuleRootWithIdentity(dir, dev, ino)
	if err != nil {
		return repoclass.Inspection{}, adoptionTarget{}, err
	}
	observation, err := c.observeWorkspace(ctx, dir)
	if err := errors.Join(err, root.Close()); err != nil {
		return repoclass.Inspection{}, adoptionTarget{}, err
	}
	if observation.Established {
		return repoclass.Inspection{}, adoptionTarget{}, nil
	}
	insp := observation.Inspection
	if insp.Directory != dir {
		return repoclass.Inspection{}, adoptionTarget{}, errors.New("repository inspection returned a different workspace")
	}
	target := adoptionTarget{
		Directory: dir, Device: dev, Inode: ino, VolumeID: c.initialWorkspaceVolumeID, Class: insp.Class,
		Commit: genhighbay.RepositoryCommit(insp.Git.HeadCommit),
	}
	if insp.Module != nil {
		target.Module = insp.Module.Path
	}
	return insp, target, nil
}

// ObserveLocalWorkspace reads the actual repository through the project
// inspector. The card store supplies established design evidence separately.
func ObserveLocalWorkspace(ctx context.Context, dir string) (WorkspaceObservation, error) {
	insp, err := repoclass.Inspect(ctx, dir)
	return WorkspaceObservation{Inspection: insp}, err
}

// validateAdoptionCommit refuses operations without an exact observed Go module.
func validateAdoptionCommit(
	insp repoclass.Inspection, target adoptionTarget, expected genhighbay.RepositoryCommit,
) error {
	if target.Commit != expected {
		return genhighbay.MakeConflict(errors.New("the workspace commit changed; reopen Discover first"))
	}
	if !insp.Class.IsGo() || !insp.ScanComplete || target.Commit == "" {
		return genhighbay.MakeUnprocessable(errors.New("Discover needs a committed Go module before adoption can continue"))
	}
	return nil
}

// sameAdoptionTarget matches saved authorization to the same committed module.
func (c *ControlPlane) sameAdoptionTarget(saved, observed adoptionTarget) bool {
	return saved.Commit == observed.Commit && saved.Module == observed.Module &&
		saved.Class == observed.Class && c.sameAdoptionWorkspace(saved, observed)
}

// sameAdoptionWorkspace compares the inspected identity with the saved folder.
// When both inputs are saved records, the startup observation can resolve the
// second record's volume only if that record's own directory proof matches.
func (c *ControlPlane) sameAdoptionWorkspace(saved, observed adoptionTarget) bool {
	if c.matchesStartupAdoption(observed) {
		observed.Device = c.initialWorkspaceDev
		observed.VolumeID = c.initialWorkspaceVolumeID
	}
	return saved.matchesWorkspace(observed.Directory, observed.Device, observed.Inode, observed.VolumeID)
}

// matchesStartupAdoption checks the first-use directory without taking the
// workspace lock. An existing project's adoption uses that original folder.
func (c *ControlPlane) matchesStartupAdoption(target adoptionTarget) bool {
	return target.matchesWorkspace(c.initialWorkspaceRoot, c.initialWorkspaceDev,
		c.initialWorkspaceIno, c.initialWorkspaceVolumeID)
}

// matchesWorkspace accepts the saved physical directory. A record without
// a verified volume ID keeps the device and inode checks it originally had.
func (target adoptionTarget) matchesWorkspace(dir string, dev, ino uint64, volumeID string) bool {
	if target.Directory != dir || target.Inode != ino {
		return false
	}
	if target.VolumeID == "" {
		return target.Device == dev
	}
	return samePersistedVolume(target.Device, target.VolumeID, dev, volumeID)
}

// matchesBoundAdoption compares the saved target with the directory identity
// the running server holds. The caller holds the workspace lock.
func (c *ControlPlane) matchesBoundAdoption(target adoptionTarget) bool {
	return target.matchesWorkspace(c.activeWorkspaceDir, c.boundWorkspaceDev,
		c.boundWorkspaceIno, c.initialWorkspaceVolumeID)
}

// openBoundAdoptionRoot checks a saved target against the running binding,
// then opens the directory using the running server's device and inode.
// ErrWorkspaceReplaced identifies a mismatch with the saved identity. The
// caller holds the workspace lock.
func (c *ControlPlane) openBoundAdoptionRoot(target adoptionTarget) (*os.Root, error) {
	if !c.matchesBoundAdoption(target) {
		return nil, genhighbay.MakeUnprocessable(fmt.Errorf("the selected workspace changed: %w", ErrWorkspaceReplaced))
	}
	_, root, err := openModuleRootWithIdentity(target.Directory, c.boundWorkspaceDev, c.boundWorkspaceIno)
	return root, err
}

// requireRepositoryWorkWorkspace checks the physical module before checking
// or resuming an isolated repair or cleanup. The checkout may have advanced.
func (c *ControlPlane) requireRepositoryWorkWorkspace(target adoptionTarget, work string) error {
	root, err := c.openBoundAdoptionRoot(target)
	if err != nil {
		return genhighbay.MakeUnprocessable(fmt.Errorf(
			"the selected workspace changed since this %s started. Discard the isolated %s in Discover", work, work,
		))
	}
	return root.Close()
}

// openSavedAdoptionRoot verifies the physical location of saved import evidence.
// That evidence may apply to an ancestor commit and does not require a live
// checkout at the reviewed commit.
func openSavedAdoptionRoot(target adoptionTarget) (*os.Root, error) {
	dir, root, err := designeval.OpenModuleRoot(target.Directory)
	if err != nil {
		return nil, genhighbay.MakeUnprocessable(err)
	}
	dev, ino, volume, err := statWorkspaceRoot(root)
	if err != nil {
		return nil, errors.Join(genhighbay.MakeUnprocessable(err), root.Close())
	}
	if !target.matchesWorkspace(dir, dev, ino, volume) {
		refusal := genhighbay.MakeUnprocessable(errors.New("the checked workspace directory was replaced or removed"))
		return nil, errors.Join(refusal, root.Close())
	}
	return root, nil
}

// requireCurrentAdoption rechecks the workspace before accepting a brief or
// check. An external commit after this check leaves stale evidence,
// whose target cannot authorize any later wake on the new commit.
func (c *ControlPlane) requireCurrentAdoption(ctx context.Context, target adoptionTarget) error {
	root, err := c.openBoundAdoptionRoot(target)
	if err != nil {
		return err
	}
	_, _, commit, err := currentProjectCommit(ctx, target.Directory)
	if err := errors.Join(err, root.Close()); err != nil {
		return err
	}
	if genhighbay.RepositoryCommit(commit) != target.Commit {
		return genhighbay.MakeConflict(errors.New("the workspace commit changed; reopen Discover first"))
	}
	return nil
}

// workspaceHasDesign checks for a published starter or a saved evaluated
// design. Callers hold the workspace and card locks.
func (c *ControlPlane) workspaceHasDesign() (bool, error) {
	_, initialized, err := c.readWorkspaceRecord()
	if err != nil || initialized {
		return initialized, err
	}
	records, _, err := c.cards.scan()
	return hasSavedWorkspaceDesign(records), err
}

// requirePendingAdoption keeps first-use mutations out of established projects.
// Callers hold both the workspace and card locks.
func (c *ControlPlane) requirePendingAdoption() error {
	established, err := c.workspaceHasDesign()
	if err != nil {
		return err
	}
	if established {
		return genhighbay.MakeUnprocessable(errors.New("this workspace already has a Highbay design"))
	}
	return nil
}

// readWorkspaceAdoption returns first-use readiness and the selected baseline outcome.
func (c *ControlPlane) readWorkspaceAdoption(ctx context.Context) (*genhighbay.WorkspaceAdoption, error) {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	insp, target, err := c.inspectFirstUseRepository(ctx)
	if err != nil {
		return nil, err
	}
	reading, err := c.inspectedWorkspaceAdoption(insp, target)
	return reading.adoption, err
}

// inspectFirstUseRepository reads the checkout before the caller locks the
// saved checks and requests. An established workspace needs no inspection.
// The caller holds the workspace read lock across inspection and use.
func (c *ControlPlane) inspectFirstUseRepository(ctx context.Context) (repoclass.Inspection, adoptionTarget, error) {
	c.mu.RLock()
	established, err := c.workspaceHasDesign()
	c.mu.RUnlock()
	if err != nil || established {
		return repoclass.Inspection{}, adoptionTarget{}, err
	}
	return c.inspectAdoption(ctx)
}

// inspectedWorkspaceAdoption returns first-use readiness for an inspection the
// caller already holds. A new repository request's reply uses the inspection
// that admitted it. The caller holds the workspace lock across both steps.
func (c *ControlPlane) inspectedWorkspaceAdoption(
	insp repoclass.Inspection, target adoptionTarget,
) (adoptionReading, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.currentInspectedAdoption(insp, target)
}

// currentInspectedAdoption derives readiness from the saved checks, the check
// slot and the owner's import choice together. The Architect reads this under
// the same card lock that records its next step and any notice it is owed.
func (c *ControlPlane) currentInspectedAdoption(
	insp repoclass.Inspection, target adoptionTarget,
) (adoptionReading, error) {
	if insp.Class == "" {
		return adoptionReading{}, nil
	}
	saved, err := c.reviewedAdoption()
	if err != nil {
		return adoptionReading{}, err
	}
	reading := adoptionReading{adoption: c.adoptionForDesign(insp, target, saved, c.activeAdoptionBaseline)}
	if entry, stopped := c.stoppedCheckOf(saved, target); stopped {
		reading.stop = &entry
	}
	return reading, nil
}

// checkSlotTarget names the checkout of the first-use check whose operation
// holds the slot, from that check's saved record: the dependency check, or the
// baseline and the design-import check that reuses its operation. A finished
// check can keep the slot for the step after it, which then claims the next
// check or frees the slot. It reports false for a free slot, for a check the
// owner stopped, which keeps the slot only until its commands end, and for a
// check that keeps the slot only until the owner confirms its commands ended.
func checkSlotTarget(saved savedAdoption, op string) (adoptionTarget, bool) {
	if check, slot := saved.unconfirmedCheck(); check != nil && slot == op {
		return adoptionTarget{}, false
	}
	switch {
	case op == "", slices.ContainsFunc(saved.Stopped, func(entry stoppedCheck) bool { return entry.OpID == op }):
		return adoptionTarget{}, false
	}
	target, check := savedCheckAtSlot(saved, op)
	return target, check != ""
}

// savedCheckAtSlot identifies the saved check that owns the slot, including
// a check that has stopped running but still needs to settle.
func savedCheckAtSlot(saved savedAdoption, op string) (adoptionTarget, string) {
	switch {
	case saved.Dependencies != nil && saved.Dependencies.OpID == op:
		return saved.Dependencies.Target, stoppedDependencies
	case saved.needsDesignCheck() && saved.Baseline.OpID == op:
		return saved.BaselineTarget, "service_imports"
	case saved.Baseline != nil && saved.Baseline.OpID == op:
		return saved.BaselineTarget, stoppedBaseline
	}
	return adoptionTarget{}, ""
}

// adoptionForDesign projects the current commit's saved dependency and import
// checks without running Go, then presents the repository check that can
// hold up the checkout. Baseline tests use workspaceAdoption with the same
// presentation.
func (c *ControlPlane) adoptionForDesign(
	insp repoclass.Inspection, target adoptionTarget, saved savedAdoption, active string,
) *genhighbay.WorkspaceAdoption {
	state := c.designReadiness(insp, target, saved, active)
	c.presentRepositoryCheck(state, target, saved, active)
	return state
}

// presentRepositoryCheck puts the active check ahead of steps that would start
// a check or repair and need the same slot. It uses the operation and saved
// checks from the same card-lock reading.
func (c *ControlPlane) presentRepositoryCheck(
	state *genhighbay.WorkspaceAdoption, target adoptionTarget, saved savedAdoption, active string,
) {
	c.presentUnconfirmedCheck(state, saved)
	if active == "" {
		return
	}
	blockedStep := state.NextAction
	switch state.NextAction {
	case "run_baseline":
		// Completing the static scan of a recorded pass starts no check.
		if saved.needsImportScan() && c.sameAdoptionTarget(saved.BaselineTarget, target) {
			return
		}
	case "restart_check", "fix_tests", "prepare_dependency_update":
		// Restart, rerun and new repair each take the slot.
	case "retry_check_cleanup", "rerun_baseline":
		// Only the fresh check needs the slot. The held baseline still
		// tells the owner whether its cleanup can be retried.
		blockedStep = "rerun_baseline"
	default:
		return
	}

	var reason genhighbay.RepositoryCheckWaitReason
	if active == savedCheckUnread {
		reason = genhighbay.NewRepositoryCheckWaitReasonReadingSavedCheck(&genhighbay.ReadingSavedRepositoryCheck{})
	} else {
		checked, kind := savedCheckAtSlot(saved, active)
		if kind == "" || c.sameAdoptionTarget(checked, target) {
			return
		}
		reason = genhighbay.NewRepositoryCheckWaitReasonEarlierCheck(&genhighbay.EarlierRepositoryCheck{
			Check: kind, Commit: checked.Commit, ModulePath: checked.Module,
		})
	}
	state.RepositoryCheckWait = &genhighbay.RepositoryCheckWait{
		Reason: reason, BlockedStep: string(blockedStep), AcceptsRequests: c.adoptionAllowsBriefStart(state),
	}
	state.NextAction = "wait_for_repository_check"
}

// unconfirmedCheck returns the owner's exact confirmation subject and the
// repository slot it holds. A service check shares the saved baseline's slot.
func (saved savedAdoption) unconfirmedCheck() (*genhighbay.UnconfirmedCheck, string) {
	switch dependencies := saved.Dependencies; {
	case dependencies != nil && dependencies.State == "cleanup_failed":
		return &genhighbay.UnconfirmedCheck{
			OpID: dependencies.OpID, Check: stoppedDependencies,
			Commit: dependencies.Target.Commit, ModulePath: dependencies.Target.Module,
			StartedAt: dependencies.StartedAt.Format(time.RFC3339),
		}, dependencies.OpID
	case unconfirmedBaseline(saved):
		return &genhighbay.UnconfirmedCheck{
			OpID: saved.Baseline.OpID, Check: stoppedBaseline,
			Commit: saved.Baseline.Commit, ModulePath: saved.Baseline.ModulePath,
			StartedAt: saved.BaselineStartedAt.Format(time.RFC3339),
		}, saved.Baseline.OpID
	case saved.ImportGeneration != nil:
		return &genhighbay.UnconfirmedCheck{
			OpID: saved.ImportGeneration.ID, Check: "service_imports",
			Commit: saved.Baseline.Commit, ModulePath: saved.Baseline.ModulePath,
			StartedAt: saved.ImportGeneration.StartedAt.Format(time.RFC3339Nano),
		}, saved.Baseline.OpID
	}
	return nil, ""
}

// presentUnconfirmedCheck offers the owner's confirmation on every checkout
// while a saved check waits for it. The selected checkout's own readiness
// decides whether a new request can wait for the confirmation.
func (c *ControlPlane) presentUnconfirmedCheck(state *genhighbay.WorkspaceAdoption, saved savedAdoption) {
	check, _ := saved.unconfirmedCheck()
	if check == nil {
		return
	}
	check.AcceptsRequests = c.adoptionAllowsBriefStart(state) && state.NextAction != "review_service_imports"
	state.UnconfirmedCheck, state.DependencyCheck = check, nil
	state.NextAction = "confirm_check_stopped"
}

// designReadiness is the checkout's own first-use step for design: the
// workspace readiness with the current commit's saved dependency and import
// checks. adoptionForDesign presents it.
func (c *ControlPlane) designReadiness(
	insp repoclass.Inspection, target adoptionTarget, saved savedAdoption, active string,
) *genhighbay.WorkspaceAdoption {
	state := c.workspaceAdoption(insp, target, saved, active)
	if !insp.Class.IsGoa() || state.NextAction == "resolve_findings" {
		return state
	}
	if entry, stopped := c.stoppedCheckOf(saved, target); stopped && entry.Check == stoppedDependencies {
		// The owner's stop outlives the check's own record, which a check of
		// another commit can replace.
		check := &genhighbay.DependencyCheck{OpID: entry.OpID, Commit: target.Commit, State: "stopped"}
		state.NextAction = "restart_check"
		if entry.OpID == active {
			check.State, state.NextAction = "stopping", "checking_design_dependencies"
			state.RunningCheck = c.stoppingCheckProgress(entry.OpID)
		}
		state.DependencyCheck = check
		return state
	}
	result := c.adoptionDependencyResult(saved, target)
	if result != nil && result.OpID == active {
		// A passed check keeps the slot until its follow-up step starts the
		// baseline or releases it, so Discover never offers that step meanwhile.
		state.NextAction = "checking_design_dependencies"
		switch result.State {
		case "checking":
			state.DependencyCheck = &genhighbay.DependencyCheck{OpID: result.OpID, Commit: target.Commit, State: "running"}
			state.RunningCheck = &genhighbay.RunningRepositoryCheck{
				OpID: result.OpID, Progress: c.runningCheckProgress(result.OpID),
			}
		case "passed":
			state.DependencyCheck = &genhighbay.DependencyCheck{OpID: result.OpID, Commit: target.Commit, State: "passed"}
		}
		return state
	}
	if result == nil || result.State != "passed" {
		switch {
		case result != nil && result.State == "update":
			state.Repository.DependencyFloorBlock = result.Block
			state.NextAction = "prepare_dependency_update"
		case result != nil && result.retriedByPerson():
			message := result.failureMessage()
			state.DependencyCheck = &genhighbay.DependencyCheck{
				OpID: result.OpID, Commit: target.Commit, State: "failed", Message: &message,
			}
			state.NextAction = "retry_design_dependencies"
		case result != nil && result.State == "missing_manifest":
			state.Repository.Findings = append(state.Repository.Findings, &genhighbay.RepositoryFinding{
				Code: "dependency_resolution", Severity: "blocker", Title: "Commit the Go module files", Detail: result.Message,
				Files: genhighbay.NewRepositoryFindingFilesNone(&genhighbay.NoRepositoryFindingFiles{}),
			})
			state.NextAction = "resolve_findings"
		case result != nil && result.State == "checking",
			state.NextAction == "send_request", state.NextAction == "review_service_imports":
			state.NextAction = "check_design_dependencies"
		}
		return state
	}
	if state.NextAction == "send_request" && saved.ImportScan == needsDesignInventory {
		switch {
		case saved.Baseline.OpID == active:
			state.NextAction = "checking_service_imports"
		case saved.ImportCheckFailure != nil:
			state.NextAction = "retry_service_imports"
			state.ImportCheckFailure = saved.ImportCheckFailure
		default:
			state.NextAction = "prepare_service_imports"
		}
	}
	return state
}

// adoptionVersion covers first-use facts the browser has to refresh and
// reports, from that same read, the project's Activity for the check that
// holds the slot (slotActivity), or "" for none. It does not classify sources.
func (c *ControlPlane) adoptionVersion(
	ctx context.Context,
) (version string, check genhighbay.WorkspaceOperationActivity, err error) {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	c.mu.RLock()
	_, initialized, err := c.readWorkspaceRecord()
	if err != nil || initialized {
		c.mu.RUnlock()
		return "", "", err
	}
	saved, err := c.reviewedAdoption()
	active := c.activeAdoptionBaseline
	var (
		progress *checkHelperProgress
		unsaved  *genhighbay.UnsavedRepositoryCheck
	)
	if observed := c.runningCheck.Load(); observed != nil && observed.opID == active {
		progress, unsaved = &observed.progress, observed.unsaved
	}
	c.mu.RUnlock()
	if err != nil {
		return "", "", err
	}
	dir := c.activeWorkspaceDir
	ref, prefix, commit, err := currentProjectCommit(ctx, dir)
	if err != nil {
		return "", "", err
	}
	var status []byte
	if commit != "" {
		status, err = runGitRead(ctx, ref, "status", "--porcelain", "-z", "--branch", "--no-renames",
			"--untracked-files=normal", "--ignore-submodules=none")
	} else {
		var tree string
		tree, err = repoclass.WorkingTreeVersion(ctx, dir)
		status = []byte(tree)
	}
	if err != nil {
		return "", "", err
	}
	raw, err := json.Marshal(struct {
		Prefix, Commit string
		Status         []byte
		Saved          savedAdoption
		Decision       genhighbay.RepositoryStrategy
		Active         string
		Generation     *serviceImportGeneration           `json:",omitempty"`
		Progress       *checkHelperProgress               `json:",omitempty"`
		Unsaved        *genhighbay.UnsavedRepositoryCheck `json:",omitempty"`
	}{
		prefix, commit, status, saved, saved.ImportDecision, active, saved.ImportGeneration, progress, unsaved,
	})
	if err != nil {
		return "", "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), slotActivity(saved, active), nil
}

// slotActivity names, for the project's Activity, the first-use check whose
// operation active holds the slot: the check savedCheckAtSlot finds for it.
// The check keeps its name while it holds the slot, so a dependency check
// whose passed result waits for the next step to take the slot is still the
// dependency check, and the service boundary check that reuses the
// baseline's operation is never the baseline. A check waiting for the owner
// to confirm that its commands ended, and a free slot, have no Activity.
func slotActivity(saved savedAdoption, active string) genhighbay.WorkspaceOperationActivity {
	if _, unconfirmed := saved.unconfirmedCheck(); active == "" || unconfirmed == active {
		return ""
	}
	switch _, check := savedCheckAtSlot(saved, active); check {
	case stoppedDependencies:
		return "dependency_check"
	case "service_imports":
		return "service_import_check"
	case stoppedBaseline:
		return "baseline"
	}
	return ""
}

// workspaceAdoption projects current facts beside the last decisions and
// observations. No old choice or check can make a different target ready.
func (c *ControlPlane) workspaceAdoption(
	insp repoclass.Inspection, target adoptionTarget, saved savedAdoption, active string,
) *genhighbay.WorkspaceAdoption {
	repo := &genhighbay.RepositoryInspection{
		Class: string(insp.Class), Source: string(insp.Source),
		Dirty: insp.Git.Dirty, MainPackages: adoptionPackages(insp),
		Findings: make([]*genhighbay.RepositoryFinding, 0, len(insp.Findings)),
	}
	if packages := insp.Goa.OutsideServiceDesignPackages; insp.Class == repoclass.ClassGoaOffPath && len(packages) > 0 {
		repo.OutsideServiceDesignPackages = &genhighbay.OutsideServiceDesignPackages{
			Count: len(packages), ExampleDir: packages[0],
		}
	}
	var uncommittedDraftFiles []string
	for _, path := range insp.Git.ChangedPaths {
		if path == "go.mod" || path == "go.sum" || path == "diagram/layout.json" ||
			path == "design" || designeval.IsAuthoredDesignPath(path) ||
			(strings.HasPrefix(path, "design/") && strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go")) {
			uncommittedDraftFiles = append(uncommittedDraftFiles, path)
		}
	}
	if target.Commit != "" {
		repo.Commit = &target.Commit
	}
	if insp.Git.Branch != "" {
		repo.Branch = &insp.Git.Branch
	}
	if target.Module != "" {
		repo.ModulePath = &target.Module
	}
	baseline := saved.Baseline
	entry, stopped := c.stoppedCheckOf(saved, target)
	stopped = stopped && entry.Check == stoppedBaseline
	switch {
	case stopped && entry.OpID == active && baseline != nil && baseline.OpID == active:
		stopping := *baseline
		stopping.State = "stopping"
		baseline = &stopping
	case stopped:
		// The owner's stop outlives the baseline's own record, which a
		// check of another commit can replace.
		baseline = &genhighbay.BaselineCheck{
			OpID: entry.OpID, Commit: target.Commit, ModulePath: target.Module, State: "interrupted",
			FailureReason: new(genhighbay.BaselineFailureReason("stopped")), Message: new(baselineStoppedMessage),
		}
	case baseline != nil && baseline.State == "running" && baseline.OpID != active:
		interrupted := *baseline
		interrupted.State = "interrupted"
		interrupted.Message = new("Highbay has no result for this check.")
		baseline = &interrupted
	}
	readiness := "resolve_findings"
	var changesToCommit string
	switch {
	case !insp.ScanComplete:
	case slices.ContainsFunc(insp.Findings, func(f repoclass.ReadinessFinding) bool {
		return f.Severity == repoclass.SeverityBlocker
	}):
	case insp.Class == repoclass.ClassNew && insp.Git.Dirty:
		changesToCommit = "Commit the working tree changes before initializing this Git repository."
	case insp.Class == repoclass.ClassNew:
		readiness = "write_request"
	case !insp.Class.IsGo() || target.Commit == "":
	case baseline == nil || !c.sameAdoptionTarget(saved.BaselineTarget, target) || saved.needsImportScan():
		readiness = "run_baseline"
	default:
		switch baseline.State {
		case "running", "stopping":
			readiness = "wait_for_baseline"
		case "passed":
			if len(uncommittedDraftFiles) == 0 {
				readiness = "send_request"
			} else {
				files := strings.Join(uncommittedDraftFiles[:min(5, len(uncommittedDraftFiles))], ", ")
				if more := len(uncommittedDraftFiles) - 5; more > 0 {
					files += fmt.Sprintf(" and %d more", more)
				}
				changesToCommit = fmt.Sprintf("Commit the changed files the first draft reads (%s), then check the new commit.", files)
			}
		case "tests_failed":
			readiness = "fix_tests"
		case "cleanup_pending":
			readiness = "retry_check_cleanup"
		case "cleanup_unverified":
			readiness = "rerun_baseline"
		default:
			readiness = "run_baseline"
		}
	}
	if stopped && entry.OpID != active && readiness == "run_baseline" {
		readiness = "restart_check"
	}
	for _, f := range insp.Findings {
		if f.Code == repoclass.FindingUncommittedChanges && changesToCommit != "" {
			f.Severity = repoclass.SeverityBlocker
			f.Detail = changesToCommit
		}
		repo.Findings = append(repo.Findings, &genhighbay.RepositoryFinding{
			Code: string(f.Code), Severity: string(f.Severity), Title: f.Title, Detail: f.Detail,
			Files: repositoryFindingFileSummary(insp, target, f),
		})
	}
	state := &genhighbay.WorkspaceAdoption{
		Repository: repo, Baseline: baseline, NextAction: genhighbay.WorkspaceNextAction(readiness),
	}
	// A baseline shown as running holds the slot: any other saved running
	// check was replaced above by its interrupted or stopping form.
	switch {
	case baseline != nil && baseline.State == "running" && baseline.OpID == active:
		state.RunningCheck = &genhighbay.RunningRepositoryCheck{
			OpID: baseline.OpID, Progress: c.runningCheckProgress(baseline.OpID),
		}
	case baseline != nil && baseline.State == "stopping":
		state.RunningCheck = c.stoppingCheckProgress(baseline.OpID)
	}
	if saved.PreviousBaseline != nil && c.sameAdoptionWorkspace(saved.BaselineTarget, target) {
		state.PreviousBaseline = saved.PreviousBaseline
	}
	if readiness == "send_request" && saved.ServiceImports != nil {
		state.ServiceImports = saved.ServiceImports
		if saved.ImportDecision == "" {
			state.NextAction = "review_service_imports"
		}
	}
	return state
}

// requireAdoptionReady holds design work until the currently bound repository
// is ready. Saving or reading the user's words remains available during setup.
func (c *ControlPlane) requireAdoptionReady(ctx context.Context) error {
	state, err := c.readWorkspaceAdoption(ctx)
	if errors.Is(err, errCardsClosed) {
		return genhighbay.MakeUnavailable(errors.New("the control plane is shutting down"))
	}
	if err != nil {
		return err
	}
	if adoptionReady(state) {
		return nil
	}
	return adoptionNotReady()
}

// adoptionNotReady tells callers where the project owner can finish setup.
func adoptionNotReady() error {
	return genhighbay.MakeUnprocessable(errors.New("finish repository setup in Discover before sending this request to the Architect"))
}

// adoptionReady reports whether an attached or managed Architect can take a
// requested feature through design in this workspace.
func adoptionReady(state *genhighbay.WorkspaceAdoption) bool {
	return state == nil || state.NextAction == "write_request" || state.NextAction == "send_request"
}

// checkoutSetupStep keeps setup outcomes such as a failure or stop available
// to request admission while the active operation prevents the next check.
func checkoutSetupStep(state *genhighbay.WorkspaceAdoption) genhighbay.WorkspaceNextAction {
	if state.RepositoryCheckWait != nil {
		return genhighbay.WorkspaceNextAction(state.RepositoryCheckWait.BlockedStep)
	}
	return state.NextAction
}

// briefSetupAction derives the one repository-setup step for a single brief
// from the workspace adoption and the brief's saved scope (nil before any
// scope is saved, as in begin_change). A known baseline failure takes precedence
// over restarting the saved request on a different commit. When the scope is
// current, the workspace must finish setup before the owner chooses a missing
// service or the Architect can proceed. The result identifies who acts next.
// A nil adoption yields no setup step.
func briefSetupAction(
	adoption *genhighbay.WorkspaceAdoption, scope *genhighbay.RepositoryScope,
) *genhighbay.BriefNextActionOutcome {
	if adoption == nil {
		return nil
	}
	current := adoption.Repository.Commit
	if adoption.NextAction == "confirm_check_stopped" {
		// The owner confirms on every commit before any check can run.
		return &genhighbay.BriefNextActionOutcome{
			Actor: "person", Action: genhighbay.NewBriefNextActionWorkspace(
				&genhighbay.BriefWorkspaceAction{Action: adoption.NextAction}),
		}
	}
	if checkoutSetupStep(adoption) != "fix_tests" && scope != nil && current != nil &&
		scope.Commit != "" && scope.Commit != *current {
		return &genhighbay.BriefNextActionOutcome{
			Actor: "person",
			Action: genhighbay.NewBriefNextActionRestartForCurrentCommit(
				&genhighbay.RestartForCurrentCommit{SavedCommit: scope.Commit, Commit: *current}),
		}
	}
	if adoption.NextAction == "send_request" && current != nil && (scope == nil || scope.Service.Kind() == "") &&
		slices.ContainsFunc(adoption.Repository.Findings, func(f *genhighbay.RepositoryFinding) bool {
			return f.Code == string(repoclass.FindingNoServingEntrypoint)
		}) {
		return &genhighbay.BriefNextActionOutcome{
			Actor: "person",
			Action: genhighbay.NewBriefNextActionChooseService(
				&genhighbay.ChooseService{Commit: *current}),
		}
	}
	switch adoption.NextAction {
	case "wait_for_repository_check":
		return &genhighbay.BriefNextActionOutcome{
			Actor: "highbay", Action: genhighbay.NewBriefNextActionWorkspace(
				&genhighbay.BriefWorkspaceAction{Action: adoption.NextAction}),
		}
	case "write_request":
		return &genhighbay.BriefNextActionOutcome{
			Actor:  "architect",
			Action: genhighbay.NewBriefNextActionInitializeProject(&genhighbay.InitializeProject{}),
		}
	case "send_request":
		if current != nil {
			return &genhighbay.BriefNextActionOutcome{
				Actor: "architect",
				Action: genhighbay.NewBriefNextActionContinueDesign(
					&genhighbay.ContinueDesign{Commit: *current}),
			}
		}
	}
	return &genhighbay.BriefNextActionOutcome{
		Actor: "person",
		Action: genhighbay.NewBriefNextActionWorkspace(
			&genhighbay.BriefWorkspaceAction{Action: adoption.NextAction}),
	}
}

// adoptionPackages gives the module root the same name in selection and
// projection. A blank root directory would not be a valid selection.
func adoptionPackages(insp repoclass.Inspection) []string {
	packages := make([]string, 0, len(insp.Backend.MainPackages))
	for _, name := range insp.Backend.MainPackages {
		if name == "" {
			name = "."
		}
		packages = append(packages, name)
	}
	return packages
}

// loadAdoption reads and validates one current state under the card lock. A
// failed read is a storageError; content that fails to decode or validate is
// not.
func (s *cardStore) loadAdoption() (savedAdoption, error) {
	path := filepath.Join(s.dir, adoptionFile)
	raw, err := readCardRegularFileNoFollow(path)
	if errors.Is(err, fs.ErrNotExist) {
		return savedAdoption{}, nil
	}
	if errors.Is(err, fs.ErrPermission) {
		return savedAdoption{}, &storageError{err: fmt.Errorf(
			"read workspace adoption: the user running Highbay cannot read %s; restore that user's access to it: %w", path, err)}
	}
	if err != nil {
		return savedAdoption{}, &storageError{err: fmt.Errorf("read workspace adoption %s: %w", path, err)}
	}
	var saved savedAdoption
	if err := decodeObject(raw, &saved); err != nil {
		return savedAdoption{}, fmt.Errorf("decode workspace adoption: %s does not hold a valid saved repository setup: %w", path, err)
	}
	if err := saved.validate(); err != nil {
		return savedAdoption{}, fmt.Errorf("validate workspace adoption %s: %w", path, err)
	}
	return saved, nil
}

// validate checks saved operations before recovery uses them to select a
// folder or release the check slot.
func (saved savedAdoption) validate() error {
	if saved.Dependencies != nil {
		if err := validateSavedDependencyCheck(saved.Dependencies); err != nil {
			return err
		}
	}
	if err := validateStoppedChecks(saved.Stopped); err != nil {
		return err
	}
	for _, baseline := range []*genhighbay.BaselineCheck{saved.Baseline, saved.PreviousBaseline} {
		if baseline == nil {
			continue
		}
		if !opIDPattern.MatchString(baseline.OpID) {
			return errors.New("saved baseline has an invalid operation ID")
		}
		// A hold keeps the verdict it waits on, and the failure reason
		// belongs to that verdict.
		outcome, held := baseline.State, baseline.State == "cleanup_pending" || baseline.State == "cleanup_unverified"
		if held != (baseline.Verdict != nil) {
			return fmt.Errorf("saved baseline operation %s has a verdict that does not match its state", baseline.OpID)
		}
		if held {
			outcome = string(*baseline.Verdict)
		}
		if !validBaselineFailureReason(outcome, baseline.FailureReason) {
			return fmt.Errorf("saved baseline operation %s has an invalid failure reason", baseline.OpID)
		}
		if err := genhighbay.ValidateBaselineCheckValue(baseline); err != nil {
			return fmt.Errorf("invalid saved baseline: %w", err)
		}
	}
	// A baseline that may still hold the slot shows the owner its start time.
	if baseline := saved.Baseline; baseline != nil && (baseline.State == "running" || unconfirmedBaseline(saved)) &&
		saved.BaselineStartedAt.IsZero() {
		return errors.New("saved baseline has no start time")
	}
	return nil
}

// validateSavedDependencyCheck checks the saved inputs, the folder identity
// and the metadata each outcome needs. A repair can save a passed check
// without a start time. Only a check that may still hold the slot needs one.
func validateSavedDependencyCheck(check *adoptionDependencies) error {
	switch {
	case !opIDPattern.MatchString(check.OpID):
		return errors.New("saved dependency check has an invalid operation ID")
	case strings.TrimSpace(check.Policy) == "":
		return errors.New("saved dependency check has no policy")
	}
	if err := validateSavedTarget(check.Target); err != nil {
		return fmt.Errorf("saved dependency check has %w", err)
	}
	switch check.State {
	case "checking", "cleanup_failed":
		if check.StartedAt.IsZero() {
			return errors.New("saved dependency check has no start time")
		}
	case "update", "failed":
		if check.State == "update" || check.Block != nil {
			if err := genhighbay.ValidateDependencyFloorBlockValue(check.Block); err != nil {
				return fmt.Errorf("invalid saved dependency update: %w", err)
			}
		}
	case "passed", "missing_manifest", "stopped":
	default:
		return fmt.Errorf("invalid dependency check state %q", check.State)
	}
	return nil
}

// validateSavedTarget checks the checkout identity a saved check selects its
// folder and commit by. Its error completes "<saved check> has ...".
func validateSavedTarget(target adoptionTarget) error {
	switch {
	case !filepath.IsAbs(target.Directory) || target.Device == 0 || target.Inode == 0 || !target.Class.IsGo():
		return errors.New("an invalid workspace identity")
	case !commitIDPattern.MatchString(string(target.Commit)):
		return errors.New("an invalid target commit")
	case strings.TrimSpace(target.Module) == "":
		return errors.New("no module path")
	}
	return nil
}

// saveAdoption atomically replaces the private state under the card write
// lock. Once the rename publishes the new state, a failed flush of the
// directory returns *unflushedSaveError, so callers can finish what the
// published state says (savePublished); any earlier failure leaves the
// previous state, and a failure in storage is a storageError.
func (s *cardStore) saveAdoption(saved savedAdoption) error {
	raw, err := json.Marshal(saved)
	if err != nil {
		return err
	}
	staging := filepath.Join(s.dir, adoptionStaging)
	f, err := openRegularStaging(unix.AT_FDCWD, staging)
	if err != nil {
		return &storageError{err: err}
	}
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return &storageError{err: err}
	}
	if err := os.Rename(staging, filepath.Join(s.dir, adoptionFile)); err != nil {
		return &storageError{err: err}
	}
	if err := s.syncAdoptionDir(s.dir); err != nil {
		return &unflushedSaveError{err: err}
	}
	return nil
}
