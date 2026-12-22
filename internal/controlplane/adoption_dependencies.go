// This file selects dependencies after the owner saves a repository request.
package controlplane

import (
	"context"
	"errors"
	"os/exec"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/repoclass"
	"go.opentelemetry.io/otel"
)

// adoptionDependencies records the current dependency check for one committed
// module. A different module, commit, or compatibility policy needs its own check.
type adoptionDependencies struct {
	Target  adoptionTarget                   `json:"target"`
	Policy  string                           `json:"policy"`
	OpID    string                           `json:"op_id"`
	State   string                           `json:"state"`
	Block   *genhighbay.DependencyFloorBlock `json:"block,omitempty"`
	Message string                           `json:"message,omitempty"`
}

// adoptionDependencyResult returns the recorded check only for its inputs.
func (c *ControlPlane) adoptionDependencyResult(saved savedAdoption, target adoptionTarget) *adoptionDependencies {
	result := saved.Dependencies
	if result != nil && c.sameAdoptionTarget(result.Target, target) && result.Policy == c.moduleFloorPolicy {
		return result
	}
	return nil
}

// dependencyRetryTarget identifies the unchanged repository authorized by
// Start when its dependency check is missing, failed, or interrupted. The
// caller holds the card lock and has confirmed that no check is live.
func (c *ControlPlane) dependencyRetryTarget(
	ctx context.Context, brief briefRecord, saved savedAdoption,
) (*adoptionTarget, error) {
	insp, target, err := c.inspectAdoption(ctx)
	if err != nil {
		return nil, err
	}
	if !insp.Class.IsGoa() || !insp.ScanComplete || target.Commit != brief.Delivery.Commit {
		return nil, nil
	}
	if result := c.adoptionDependencyResult(saved, target); result != nil &&
		result.State != "failed" && result.State != "checking" {
		return nil, nil
	}
	if err := c.requirePendingAdoption(); err != nil {
		return nil, err
	}
	if err := c.requireCurrentAdoption(ctx, target); err != nil {
		return nil, err
	}
	return &target, nil
}

// claimAdoptionDependencyCheck saves and starts the check while the caller
// holds the workspace read lock and the card lock, so a request saved in the
// same hold reads as checking from its first response. The commit is rechecked
// immediately before the claim, and again before the result is saved.
func (c *ControlPlane) claimAdoptionDependencyCheck(
	ctx context.Context, insp repoclass.Inspection, target adoptionTarget,
) error {
	saved, err := c.cards.loadAdoption()
	if err != nil || c.activeAdoptionBaseline != "" {
		return err
	}
	if result := c.adoptionDependencyResult(saved, target); result != nil && result.State != "checking" {
		return nil
	}
	if err := c.requireCurrentAdoption(ctx, target); err != nil {
		return err
	}
	check := adoptionDependencies{Target: target, Policy: c.moduleFloorPolicy, OpID: newOperationID(), State: "checking"}
	saved.Dependencies = &check
	if saved.BaselineTarget.VolumeID == "" && c.sameAdoptionTarget(saved.BaselineTarget, target) {
		// Retain proof on this authorized write only if the existing check
		// still matches its original device, directory and committed module.
		saved.BaselineTarget.VolumeID = target.VolumeID
	}
	if err := c.cards.saveAdoption(saved); err != nil {
		return err
	}
	c.activeAdoptionBaseline = check.OpID
	c.work.start(checkWork, func() {
		if err := c.finishAdoptionDependencyCheck(context.WithoutCancel(ctx), insp, check); err != nil &&
			!expectedRequestRefusal(err) && !errors.Is(err, context.Canceled) {
			otel.Handle(err)
		}
	})
	return nil
}

// finishAdoptionDependencyCheck resolves the graph without holding storage or
// workspace locks. Only a saved result for the accepted commit can release it.
func (c *ControlPlane) finishAdoptionDependencyCheck(
	ctx context.Context, insp repoclass.Inspection, check adoptionDependencies,
) error {
	defer c.advanceBriefsAfterCheckoutChange(check.Target.Commit)
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.check_design_dependencies")
	operation, cancel := context.WithTimeout(ctx, defaultStoryRefreshTimeout)
	stop := context.AfterFunc(c.serverCtx, cancel)
	block, err := c.committedModuleFloors(operation, insp.GitRoot, insp.ModulePrefix, string(check.Target.Commit))
	timedOut := errors.Is(operation.Err(), context.DeadlineExceeded)
	stop()
	cancel()
	endCheckRequestSpan(span, err)
	switch {
	case timedOut:
		check.State = "failed"
		check.Message = "The dependency check timed out. Check that Go can download the required modules, then retry."
	case errors.Is(err, errCommittedModuleManifestMissing):
		check.State = "missing_manifest"
		check.Message = "Commit go.mod and go.sum for the selected module, then reopen the saved request in Discover."
	case errors.Is(err, exec.ErrNotFound):
		check.State = "failed"
		check.Message = "Highbay could not find Go. Make the project’s Go toolchain available, then retry the dependency check."
	case err != nil:
		check.State = "failed"
		check.Message = "Highbay could not resolve the committed design dependencies. Check go.mod and go.sum, then retry."
	case block != nil:
		check.State, check.Block = "update", block
	default:
		check.State = "passed"
	}
	if c.serverCtx.Err() != nil {
		// Startup resumes the saved authorization if the server stopped mid-check.
		return c.serverCtx.Err()
	}
	if err := c.saveAdoptionDependencyResult(ctx, check); err != nil {
		return err
	}
	if check.State == "passed" {
		// The passed check still holds the slot, so Discover keeps showing it
		// until its follow-up starts the baseline or releases it.
		c.advanceRepositoryBriefs(c.serverCtx, check.Target.Commit, check.OpID)
	}
	return nil
}

// saveAdoptionDependencyResult rechecks the check's saved identity before
// replacing the outcome that Discover and brief delivery read. A passed check
// keeps the slot for its follow-up step; any other outcome releases it.
func (c *ControlPlane) saveAdoptionDependencyResult(ctx context.Context, check adoptionDependencies) error {
	c.workspaceMu.RLock()
	defer c.workspaceMu.RUnlock()
	probe, cancel := context.WithTimeout(ctx, workspaceGitTimeout)
	currentErr := c.requireCurrentAdoption(probe, check.Target)
	cancel()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.activeAdoptionBaseline != check.OpID {
		return errors.New("the design dependency check lost its active operation")
	}
	c.activeAdoptionBaseline = ""
	if currentErr != nil {
		return currentErr
	}
	saved, err := c.cards.loadAdoption()
	if err != nil {
		return err
	}
	current := c.adoptionDependencyResult(saved, check.Target)
	if current == nil || current.OpID != check.OpID {
		return errors.New("the design dependency check lost its saved operation")
	}
	saved.Dependencies = &check
	if err := c.cards.saveAdoption(saved); err != nil {
		return err
	}
	if check.State == "passed" {
		c.activeAdoptionBaseline = check.OpID
	}
	return nil
}
