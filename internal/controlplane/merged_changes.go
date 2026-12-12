// This file reads the exact target and revision that landed for each change.
package controlplane

import genhighbay "github.com/goadesign/highbay/gen/highbay"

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
	for _, build := range state.Finished {
		if target := build.mergedTarget(); target != nil {
			target.recordMergedAgreements(merges, build.Merge, build.Number)
		}
	}
	return merges
}

// observedAgreements selects the members of the open target that reached Git
// before its landing was recorded.
func (state projectBuilds) observedAgreements(proof *buildMerge) map[string]mergedAgreement {
	if proof == nil || state.Current == nil {
		return nil
	}
	for _, target := range state.Current.Targets {
		if target.ID == proof.TargetID {
			merges := make(map[string]mergedAgreement, len(target.Agreements))
			target.recordMergedAgreements(merges, proof, state.Current.Number)
			return merges
		}
	}
	return nil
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
