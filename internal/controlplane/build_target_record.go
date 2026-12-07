// This file records the immutable inputs to each target of a numbered build.
package controlplane

import (
	"errors"
	"fmt"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

type (
	// buildAgreement pins the agreed revision of one change in a target.
	buildAgreement struct {
		ChangeID        string `json:"change_id"`
		RequestRevision string `json:"request_revision"`
	}

	// buildTargetInputs are fixed before Highbay moves any build branch.
	buildTargetInputs struct {
		ID            string           `json:"id"`
		Agreements    []buildAgreement `json:"agreements"`
		DesignCommit  string           `json:"design_commit"`
		ProjectCommit string           `json:"project_commit"`
		ProjectBranch string           `json:"project_branch,omitempty"`
		Cause         buildTargetCause `json:"cause"`
	}

	// savedBuildTarget records the generated commit workers can check out.
	savedBuildTarget struct {
		buildTargetInputs
		BaseCommit string `json:"base_commit"`
	}

	// pendingBuildTarget records the next accepted target before Git writes.
	// Its predecessor may itself still be preparing when this target is accepted.
	pendingBuildTarget struct {
		buildTargetInputs
		PredecessorID string `json:"predecessor_id,omitempty"`
	}

	// buildTargetCause identifies which input led to a new target.
	buildTargetCause string
)

const (
	// buildTargetAgreement applies accepted agreement membership.
	buildTargetAgreement buildTargetCause = "agreement"
	// buildTargetDependencies applies accepted module requirements.
	buildTargetDependencies buildTargetCause = "dependencies"
	// buildTargetProjectMoved applies the current checked-out project commit.
	buildTargetProjectMoved buildTargetCause = "project_moved"
	// buildTargetSetAside applies reconciled agreements after setting one aside.
	buildTargetSetAside buildTargetCause = "set_aside"
	// buildTargetRebuild identifies a new build from the same agreement.
	buildTargetRebuild buildTargetCause = "rebuild"
	// buildTargetCheckAgain starts fresh checks after an earlier merge.
	buildTargetCheckAgain buildTargetCause = "check_again"
)

// newestAcceptedTarget selects the identity to compare against a person's next
// action, including an action accepted while a predecessor is being prepared.
func (build buildFile) newestAcceptedTarget() *buildTargetInputs {
	if count := len(build.PendingTargets); count > 0 {
		return &build.PendingTargets[count-1].buildTargetInputs
	}
	if count := len(build.Targets); count > 0 {
		return &build.Targets[count-1].buildTargetInputs
	}
	return nil
}

// buildTargetResult exposes target membership without its private design ref.
func buildTargetResult(target *buildTargetInputs) *genhighbay.BuildTarget {
	out := &genhighbay.BuildTarget{
		ID: target.ID, ProjectCommit: target.ProjectCommit,
		Agreements: make([]*genhighbay.BuildAgreement, 0, len(target.Agreements)),
	}
	if target.ProjectBranch != "" {
		out.ProjectBranch = &target.ProjectBranch
	}
	for _, agreed := range target.Agreements {
		out.Agreements = append(out.Agreements, &genhighbay.BuildAgreement{
			ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision,
		})
	}
	return out
}

// validateBuildTargets checks the history and pending list form one ordered
// sequence. Decoding rejects ambiguous membership or predecessor identities.
func validateBuildTargets(build buildFile) error {
	ids := make(map[string]struct{}, len(build.Targets)+len(build.PendingTargets))
	var predecessor string
	for _, target := range build.Targets {
		if !commitIDPattern.MatchString(target.BaseCommit) {
			return errors.New("a published build target has an invalid base commit")
		}
		if err := validateBuildTargetInputs(target.buildTargetInputs, ids); err != nil {
			return err
		}
		predecessor = target.ID
	}
	for _, target := range build.PendingTargets {
		if target.PredecessorID != predecessor {
			return errors.New("a pending build target does not follow the preceding target")
		}
		if err := validateBuildTargetInputs(target.buildTargetInputs, ids); err != nil {
			return err
		}
		predecessor = target.ID
	}
	return nil
}

// validateBuildTargetInputs checks recorded references before a consumer reads
// a design or changes a build branch.
func validateBuildTargetInputs(target buildTargetInputs, ids map[string]struct{}) error {
	if !opIDPattern.MatchString(target.ID) || !commitIDPattern.MatchString(target.DesignCommit) ||
		!commitIDPattern.MatchString(target.ProjectCommit) {
		return errors.New("a build target has an invalid identity or input commit")
	}
	if _, exists := ids[target.ID]; exists {
		return errors.New("a build target repeats an earlier identity")
	}
	ids[target.ID] = struct{}{}
	if len(target.Agreements) == 0 {
		return errors.New("a build target has no agreements")
	}
	changes := make(map[string]struct{}, len(target.Agreements))
	for _, agreed := range target.Agreements {
		if agreed.ChangeID == "" || !cardFileDigestPattern.MatchString(agreed.RequestRevision) {
			return errors.New("a build target contains an invalid agreement")
		}
		if _, exists := changes[agreed.ChangeID]; exists {
			return fmt.Errorf("a build target contains more than one revision of change %q", agreed.ChangeID)
		}
		changes[agreed.ChangeID] = struct{}{}
	}
	switch target.Cause {
	case buildTargetAgreement, buildTargetDependencies, buildTargetProjectMoved, buildTargetSetAside,
		buildTargetRebuild, buildTargetCheckAgain:
		return nil
	default:
		return fmt.Errorf("a build target records an unknown cause %q", target.Cause)
	}
}
