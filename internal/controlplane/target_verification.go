// This file serves the project owner's exact-target verification operations.
package controlplane

import (
	"context"
	"errors"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// VerifyBuildTarget accepts a new verification for the owner's exact assembled target.
func (c *ControlPlane) VerifyBuildTarget(
	context.Context, *genhighbay.VerifyBuildTargetPayload,
) (*genhighbay.VerificationRun, error) {
	return nil, genhighbay.MakeUnavailable(errors.New("Target verification is unavailable."))
}

// ListTargetVerifications reads the saved runs of one numbered build.
func (c *ControlPlane) ListTargetVerifications(
	context.Context, *genhighbay.ListTargetVerificationsPayload,
) (*genhighbay.BuildVerificationList, error) {
	return nil, genhighbay.MakeUnavailable(errors.New("Target verification history is unavailable."))
}
