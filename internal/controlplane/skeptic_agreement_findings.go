// This file selects the Skeptic evidence and unresolved defects of an exact
// Agreement when later reviews and proposals exist on the same Change Card.
package controlplane

import (
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// agreementFindingsWithFollowup includes late defects the selected Agreement
// still needs the Architect to consider, with their original review revision.
// Evidence already on this Agreement keeps its accepted rechecks.
func (record storedChangeCard) agreementFindingsWithFollowup(revision storedRevision) []*genhighbay.SkepticFinding {
	findings := record.agreementSkepticFindings(revision)
	earlier := record.earlierReviewDefects(revision, findings, record.deferredSkepticFindings, record.latest().skepticFindings)
	return record.skepticFindingsOnRevision(revision, slices.Concat(findings, earlier))
}

// hasPassedDefectRecheck proves that the accepted review of the waiting design
// passed this defect. A previously adopted repair remains valid on unchanged
// inputs, but does not make an unrelated waiting Agreement a required fix.
func (record storedChangeCard) hasPassedDefectRecheck(revision storedRevision, findingID string) bool {
	for _, finding := range revision.skepticFindings {
		if finding.ID == findingID {
			return slices.ContainsFunc(finding.Rechecks, func(check *genhighbay.SkepticRecheck) bool {
				return check.Outcome == "passed" && record.recheckBelongsToPass(revision, findingID, check)
			})
		}
	}
	return false
}

// skepticFindingsOnRevision retains failed checks and the passes that still
// apply to the selected revision. The underlying review history stays intact.
func (record storedChangeCard) skepticFindingsOnRevision(
	revision storedRevision, findings []*genhighbay.SkepticFinding,
) []*genhighbay.SkepticFinding {
	var selected []*genhighbay.SkepticFinding
	for i, finding := range findings {
		outsideRevision := func(check *genhighbay.SkepticRecheck) bool {
			return check.Outcome == "passed" && !record.recheckBelongsToPass(revision, finding.ID, check) &&
				!record.adoptedRepairStillApplies(revision, finding, check)
		}
		if slices.ContainsFunc(finding.Rechecks, outsideRevision) {
			if selected == nil {
				selected = slices.Clone(findings)
			}
			view := *finding
			view.Rechecks = slices.DeleteFunc(slices.Clone(finding.Rechecks), outsideRevision)
			selected[i] = &view
		}
	}
	if selected != nil {
		return selected
	}
	return findings
}

// adoptedRepairStillApplies checks whether the person adopted the repair in
// an earlier Agreement and the target of that finding is still the same.
func (record storedChangeCard) adoptedRepairStillApplies(
	revision storedRevision, finding *genhighbay.SkepticFinding, check *genhighbay.SkepticRecheck,
) bool {
	selected := revision.card.RequestRevision
	position := slices.Index(record.revisionOrder, selected)
	current := record.revisionTargets[selected][finding.TargetKey]
	if position < 0 || current == "" {
		return false
	}
	earlier := record.revisionOrder[:position]
	agreed := record.revisionInForce()
	if agreed.card.Status == StatusConfirmed && slices.Contains(earlier, agreed.card.RequestRevision) &&
		current == record.revisionTargets[agreed.card.RequestRevision][finding.TargetKey] &&
		record.recheckBelongsToPass(agreed, finding.ID, check) {
		return true
	}
	for _, id := range earlier {
		prior := record.designHistory[id].Revision
		if prior == nil || prior.Card.Status != StatusConfirmed || current != record.revisionTargets[id][finding.TargetKey] {
			continue
		}
		if record.savedRecheckMatchesPass(prior.SkepticPass, id, prior.SkepticFindings, finding.ID, check) {
			return true
		}
	}
	return false
}

// recheckBelongsToPass compares a verdict against the accepted review
// occurrence supplying this revision, even when a summary revision reused it.
func (record storedChangeCard) recheckBelongsToPass(
	revision storedRevision, findingID string, check *genhighbay.SkepticRecheck,
) bool {
	return record.savedRecheckMatchesPass(revision.skepticPass, revision.card.RequestRevision, revision.skepticFindings, findingID, check)
}

// savedRecheckMatchesPass uses the identity recorded at acceptance. Older
// passes used the assigning draft sequence. Prove an older check from the
// evidence in that pass's accepted report, including when Agreement carried
// the pass from an archived proposal.
func (record storedChangeCard) savedRecheckMatchesPass(
	pass savedSkepticPass, selected string, findings []*genhighbay.SkepticFinding,
	findingID string, check *genhighbay.SkepticRecheck,
) bool {
	if pass.ReportDigest == "" {
		return false
	}
	if pass.ReviewID != "" {
		return check.ReviewID != nil && string(*check.ReviewID) == pass.ReviewID
	}
	if check.ReviewID != nil || pass.DraftSeq == 0 {
		return false
	}
	if check.ReviewedRevision != selected {
		prior := record.designHistory[check.ReviewedRevision].Revision
		if prior == nil || prior.SkepticPass != pass {
			return false
		}
		findings = prior.SkepticFindings
	}
	report := &genhighbay.SubmitDesignReviewPayload{}
	matched := false
	for _, finding := range findings {
		if finding.ReviewedRevision == check.ReviewedRevision {
			report.Findings = append(report.Findings, &genhighbay.ReportedSkepticFinding{
				TargetKey: finding.TargetKey, Kind: finding.Kind, Title: finding.Title, SkepticView: finding.SkepticView,
			})
		}
		index := slices.IndexFunc(finding.Rechecks, func(saved *genhighbay.SkepticRecheck) bool {
			return saved.ReviewedRevision == check.ReviewedRevision
		})
		if index < 0 {
			continue
		}
		saved := finding.Rechecks[index]
		report.Rechecks = append(report.Rechecks, &genhighbay.ReportedSkepticRecheck{
			FindingID: finding.ID, Outcome: saved.Outcome, Observation: saved.Observation,
		})
		matched = matched || (finding.ID == findingID && saved.Outcome == check.Outcome && saved.Observation == check.Observation)
	}
	digest, err := skepticReviewDigest(report)
	return err == nil && matched && digest == pass.ReportDigest
}

// unresolvedAgreementDefects returns the open defects that apply to the
// selected Agreement. A changed subject still may need the Architect to
// investigate, but its earlier observation does not establish a defect here.
func (record storedChangeCard) unresolvedAgreementDefects(revision storedRevision) []*genhighbay.SkepticFinding {
	findings := record.agreementFindingsWithFollowup(revision)
	return slices.DeleteFunc(findings, func(finding *genhighbay.SkepticFinding) bool {
		return finding.StaleTarget || !openDefect(finding)
	})
}

// earlierReviewDefects recovers earlier observations absent from this
// Agreement's own evidence. A recheck stored on a different revision cannot
// change the selected Agreement's evidence or discharge its repair work.
func (record storedChangeCard) earlierReviewDefects(
	revision storedRevision, recorded []*genhighbay.SkepticFinding, sources ...[]*genhighbay.SkepticFinding,
) []*genhighbay.SkepticFinding {
	selected := revision.card.RequestRevision
	position := slices.Index(record.revisionOrder, selected)
	if position < 0 {
		return nil
	}
	targets := record.revisionTargets[selected]
	seen := make(map[string]bool, len(recorded))
	for _, finding := range recorded {
		seen[finding.ID] = true
	}
	var earlier []*genhighbay.SkepticFinding
	for _, findings := range sources {
		for _, finding := range findings {
			if finding.Kind != "defect" || seen[finding.ID] ||
				!slices.Contains(record.revisionOrder[:position], finding.ReviewedRevision) {
				continue
			}
			seen[finding.ID] = true
			observed := *finding
			observed.Rechecks = []*genhighbay.SkepticRecheck{}
			original := record.revisionTargets[finding.ReviewedRevision][finding.TargetKey]
			observed.StaleTarget = original == "" || original != targets[finding.TargetKey]
			earlier = append(earlier, &observed)
		}
	}
	return earlier
}
