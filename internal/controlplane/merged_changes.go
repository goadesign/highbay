// This file reads the targets that landed and assigns their revisions to changes.
package controlplane

import (
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// mergedAgreement binds one agreement to the passed result that landed it.
type mergedAgreement struct {
	// revision identifies the agreement included in the landed target.
	revision string
	// proof identifies the target and passed run that landed.
	proof *buildMerge
	// buildNumber orders landings because one build closes before the next opens.
	buildNumber int
}

// mergedAgreements selects each change's most recent recorded landing.
func (state projectBuilds) mergedAgreements() map[string]mergedAgreement {
	merges := make(map[string]mergedAgreement)
	for build, target := range state.landedTargets {
		target.recordMergedAgreements(merges, build.Merge, build.Number)
	}
	return merges
}

// landedTargets visits each finished build and the exact target its merge
// recorded, in build order. An earlier target can still be needed after a
// later landing replaces its agreement in mergedAgreements.
func (state projectBuilds) landedTargets(yield func(finishedBuild, *buildTarget) bool) {
	for _, build := range state.Finished {
		if target := build.mergedTarget(); target != nil && !yield(build, target) {
			return
		}
	}
}

// hasLanding reports whether a change has landed on the project. A project
// Highbay did not initialize stays in first use until one lands
// (firstUseEnded). A reader holding the held build's observed merge asks
// the record withObservedMerge returns, so it decides as Merged lists it.
func (state projectBuilds) hasLanding() bool {
	for range state.landedTargets {
		return true
	}
	return false
}

// withObservedMerge returns the build record as Highbay saves it once it
// records a merge of the current build that Git already shows: the build is
// finished and only the target proof names landed, even when a later target
// of the same build also passed. GetWorkspace, the Start build and Add checks,
// Run checks again and the project status read it until that save, so each
// places agreements, lists landings and offers checks as it will afterward.
// A nil proof leaves the record unchanged.
func (state projectBuilds) withObservedMerge(proof *buildMerge) projectBuilds {
	if proof == nil || state.Current == nil {
		return state
	}
	state.Finished = slices.Clone(state.Finished)
	state.finishCurrentBuild(proof)
	return state
}

// recordMergedAgreements assigns the landing to the exact revisions in the
// target. Reviewing builds in order lets a later landing replace an older one.
func (target buildTarget) recordMergedAgreements(merges map[string]mergedAgreement, proof *buildMerge, buildNumber int) {
	for _, agreement := range target.Agreements {
		merges[agreement.ChangeID] = mergedAgreement{
			revision: agreement.RequestRevision, proof: proof, buildNumber: buildNumber,
		}
	}
}

// change renders a selected landing with the title of the exact agreed revision.
func (landing mergedAgreement) change(record storedChangeCard) *genhighbay.MergedChange {
	if landing.proof == nil {
		return nil
	}
	title, found := record.agreementSummary(landing.revision)
	if !found {
		return nil
	}
	return &genhighbay.MergedChange{
		ChangeID: record.card.ChangeID, RequestRevision: landing.revision, Summary: title,
		TargetID: genhighbay.BuildTargetID(landing.proof.TargetID), RunID: landing.proof.RunID,
		Landing: landing.proof.Landing,
	}
}

// landedApproval reports the saved approval of this exact landing, including
// an earlier revision's approval after the user adopts a replacement.
func (record storedChangeCard) landedApproval(landing *genhighbay.MergedChange) *genhighbay.PromotionApproval {
	if landing == nil {
		return nil
	}
	var approval *genhighbay.PromotionApproval
	if record.card.RequestRevision == landing.RequestRevision {
		approval = record.card.Approval
	} else if history, found := record.designHistory[landing.RequestRevision]; found {
		approval = approvalItemOf(history.Revision.Card.Approval)
	}
	if approval != nil && approval.TargetID == landing.TargetID && approval.RunID == landing.RunID {
		return approval
	}
	return nil
}
