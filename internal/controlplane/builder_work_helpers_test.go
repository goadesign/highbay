// This file reads Builder work through its endpoint or seeds the repair owner's state.
package controlplane

import (
	"context"
	"fmt"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// getBuilderMaterial returns actionable material or reports the outcome that
// prevented the caller from receiving a checkout.
func getBuilderMaterial(cp *ControlPlane, ctx context.Context) (*genhighbay.BuilderAssignment, error) {
	out, err := cp.GetBuilderAssignment(ctx)
	if err != nil {
		return nil, err
	}
	assignment := builderOutcomeAssignment(out)
	if assignment == nil {
		return nil, fmt.Errorf("Builder work is %q; want an actionable assignment", out.Work.Kind())
	}
	return assignment, nil
}

// reopenBuilderRepairForTest starts from the same captured build as the
// assignment endpoint, for tests that exercise only reopening the slices.
func reopenBuilderRepairForTest(cp *ControlPlane, ctx context.Context, principal Principal, changeID, workspace string) error {
	cp.mu.RLock()
	held, err := cp.workerOwnedBuild(principal, changeID)
	cp.mu.RUnlock()
	if err != nil {
		return nil
	}
	return cp.reopenStudioSlicesForRepair(ctx, principal, held, workspace)
}

// builderStateForTest examines the work derivation without checking out its
// branch or consuming any notification.
func builderStateForTest(cp *ControlPlane, ctx context.Context) (builderWorkSnapshot, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return builderWorkSnapshot{}, fmt.Errorf("authenticated Builder is required")
	}
	return cp.deriveBuilderWork(ctx, principal)
}
