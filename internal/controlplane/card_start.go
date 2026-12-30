// This file owns the person's Start of a request that already has a Change
// Card while the project is in first use: when that Start applies, the one
// action the request's Work row and page offer for it, and its admission.
package controlplane

import (
	"context"
	"errors"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// cardKeepsImports refuses a migrate-first Start of a request with a Change
// Card. The card can keep the imports the person reviewed on the check's
// result; Discover offers the migration that needs no request.
const cardKeepsImports = "A request with a proposal or agreement can only keep the imports this check found. " +
	"To fix them first, choose Fix imports first in Discover."

// cardKeepsDesign refuses the same Start when no imports await review.
const cardKeepsDesign = "A request with a proposal or agreement can’t start a separate migration first. " +
	"Open its design to use the current commit."

// admitCardStart admits the person's Start of brief, a request that already
// has a Change Card, proposed or agreed, only when cardStarts allows it: in
// first use and outside a migration. setFirstUseScope then refuses the Start,
// with the step the checks need, unless briefActions offers it, so a
// Start is admitted exactly when cardOffersStart offers it. The Start takes
// the first-use admission on this checkout and authorizes the request's next
// draft here; the card keeps its revision. The caller holds the workspace
// read lock and the card lock.
func (c *ControlPlane) admitCardStart(ctx context.Context, brief briefRecord) error {
	established, err := c.firstUseEnded(ctx)
	if err != nil {
		return err
	}
	reading := adoptionReading{established: established}
	if !established {
		insp, target, err := c.inspectAdoption(ctx)
		if err != nil {
			return err
		}
		if reading, err = c.currentInspectedAdoption(insp, target); err != nil {
			return err
		}
	}
	if !c.cardStarts(brief, reading) {
		return genhighbay.MakeConflict(errors.New("this request already has a Change Card; open it in the workspace"))
	}
	return nil
}

// cardOffersStart reports whether the person can start brief, a request that
// already has a Change Card, proposed or agreed. A card closes the request's
// other actions, so it offers only a Start, when the person's Start applies to
// the card (cardStarts) and the checks on the checkout in reading offer a
// Start (briefActions). GetWorkspace shows it on a proposal's Work row,
// briefResponse on the request's page, and the Start is admitted by the same
// two checks (admitCardStart).
func (c *ControlPlane) cardOffersStart(brief briefRecord, reading adoptionReading) bool {
	return c.cardStarts(brief, reading) && c.briefActions(brief, reading, nil).Start
}

// cardStarts reports whether the person's Start can apply to brief, a request
// with a Change Card: in first use and outside a migration. briefActions
// then decides whether the checks on the checkout offer a Start: one that
// covers a checkout the card was drafted before (requireOwnStart), or, on a
// checkout the request's Start already covers, the retry of a check or the
// review of its findings.
func (c *ControlPlane) cardStarts(brief briefRecord, reading adoptionReading) bool {
	return reading.adoption != nil && !briefNeedsMigration(brief) &&
		(brief.Delivery == nil || brief.Delivery.Migration == nil)
}
