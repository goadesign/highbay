// This file reads the exact target and revision that landed for each change.
package controlplane

import (
	"context"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// mergedAgreement binds one agreement to the passed result that landed it.
type mergedAgreement struct {
	revision string
	proof    *buildMerge
}

// mergedAgreements selects the latest landing for each member of the exact
// landed target. A newer observed merge takes precedence over saved history.
func (state projectBuilds) mergedAgreements(observed *buildMerge) map[string]mergedAgreement {
	merges := make(map[string]mergedAgreement)
	for _, build := range state.Finished {
		if target := build.mergedTarget(); target != nil {
			for _, agreement := range target.Agreements {
				merges[agreement.ChangeID] = mergedAgreement{revision: agreement.RequestRevision, proof: build.Merge}
			}
		}
	}
	if observed != nil && state.Current != nil {
		for _, target := range state.Current.Targets {
			if target.ID == observed.TargetID {
				for _, agreement := range target.Agreements {
					merges[agreement.ChangeID] = mergedAgreement{revision: agreement.RequestRevision, proof: observed}
				}
				break
			}
		}
	}
	return merges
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

// changeMerge reads a change's latest landing without reading unrelated
// verification runs. Callers capture the record and project builds together.
func (c *ControlPlane) changeMerge(
	ctx context.Context, record storedChangeCard, state projectBuilds, active bool,
) (*genhighbay.MergedChange, error) {
	var observed *buildMerge
	if active && c.usableBuild(*state.Current) && slices.ContainsFunc(state.Current.Targets,
		func(target publishedBuildTarget) bool {
			return slices.ContainsFunc(target.Agreements, func(agreement buildAgreement) bool {
				return agreement.ChangeID == record.card.ChangeID
			})
		}) {
		passed, err := c.eligibleBuildRuns(ctx, record.owner, *state.Current)
		if err != nil {
			return nil, err
		}
		if len(passed) > 0 {
			observed, err = c.projectBuildMerge(ctx, passed)
			if err != nil {
				return nil, err
			}
		}
	}
	return state.mergedAgreements(observed)[record.card.ChangeID].change(record), nil
}

// projectBuildMerge checks whether Git holds one of the build's passed results.
// An observed merge identifies its run and target without a saved branch landing.
func (c *ControlPlane) projectBuildMerge(ctx context.Context, passed []verifyrun.Run) (*buildMerge, error) {
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	repo, _, err := resolveStarterRepo(work, c.currentWorkspaceDir())
	if err != nil {
		return nil, err
	}
	head, err := runGitRead(work, repo, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return nil, err
	}
	merged, err := buildRunTaken(work, repo, strings.TrimSpace(string(head)), passed)
	if err != nil || merged == nil {
		return nil, err
	}
	return &buildMerge{TargetID: merged.Request.StoryContext.TargetID, RunID: merged.Request.RunID}, nil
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
