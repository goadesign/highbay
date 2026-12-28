// This file owns the saved architecture review for the first proposal on a
// committed project. Work, Studio and Agreement read the same evidence.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/importguard"
)

type (
	// proposalArchitectureReview records the evaluated original and proposed
	// coverage and the new import findings the owner can inspect on the proposal.
	proposalArchitectureReview struct {
		// Target is the owner-authorized committed module the check opened.
		Target adoptionTarget `json:"target"`
		// Original is absent when Highbay could not evaluate the original design.
		Original *designeval.AuthoredArchitecture `json:"original,omitempty"`
		// Proposed identifies the relevant authored views in the saved proposal.
		Proposed *designeval.AuthoredArchitecture `json:"proposed,omitempty"`
		// Inherited is absent if the check could not establish the committed findings.
		Inherited *proposalImportEvidence `json:"inherited,omitempty"`
		// OriginalRules names the normalized scan input for this original design.
		OriginalRules *evidenceReference `json:"original_rules,omitempty"`
		// Kept records the owner's explicit Agreement to keep this architecture with the feature.
		Kept bool `json:"kept,omitempty"`
	}

	// proposalImportEvidence names an immutable list of the exact source issues
	// found under the proposed ownership rules in the authorized committed files.
	proposalImportEvidence struct {
		// Occurrences is the complete number of findings, including repeats.
		Occurrences int `json:"occurrences"`
		// Issues references the ordered issue identities the owner can inspect.
		Issues evidenceReference `json:"issues"`
	}

	// architectureRevisionIdentity describes the exact architecture choice that
	// the current proposal offers or its confirmed revision settles.
	architectureRevisionIdentity struct {
		// Commit is the authorized project commit whose source was reviewed.
		Commit string `json:"commit"`
		// Original identifies the authored coverage of the committed design.
		Original architectureViewCoverage `json:"original"`
		// Proposed identifies the authored coverage the feature supplies.
		Proposed architectureViewCoverage `json:"proposed"`
		// Inherited binds the exact occurrence identities without their prose.
		Inherited proposalImportEvidence `json:"inherited"`
		// Kept identifies an actual choice when the owner confirmed Agreement.
		Kept bool `json:"kept,omitempty"`
	}

	// architectureViewCoverage binds the reviewed systems and any unbound Goa services.
	architectureViewCoverage struct {
		// Systems identifies the covered systems and the connections still missing.
		Systems []systemViewCoverage `json:"systems"`
		// UnboundServices identifies relevant services with no evaluated owner.
		UnboundServices []string `json:"unbound_services"`
	}

	// systemViewCoverage records the evidence reviewed for one owning system.
	systemViewCoverage struct {
		// System is the owning system's stable Model key.
		System string `json:"system"`
		// Context reports that an authored context drawing shows the system.
		Context bool `json:"context"`
		// Services records which bound containers appear in authored Services views.
		Services []designeval.ArchitectureService `json:"services"`
		// MissingContext and MissingServices bind exact modeled connections left to show.
		MissingContext  []designeval.ArchitectureConnection `json:"missing_context"`
		MissingServices []designeval.ArchitectureConnection `json:"missing_services"`
	}

	// preparedProposalArchitecture holds evidence computed off the card lock.
	// The writer publishes it after checking the proposal and repository scope.
	preparedProposalArchitecture struct {
		// review contains both evaluated coverage results and any reused input reference.
		review proposalArchitectureReview
		// original is the original scan input when it has not been saved yet.
		original *importguard.ServiceSourceLayout
		// comparison contains the issues after a successful committed-source comparison.
		comparison *proposalImportComparison
	}

	// proposalImportComparison holds the exact new issues after both rules ran.
	proposalImportComparison struct {
		issues []importguard.SourceIssue
	}
)

// validate checks the exact repository scope and the saved import reference.
// A confirmed revision may carry an offer only after the owner kept it.
func (review *proposalArchitectureReview) validate(commit, status string) error {
	if review == nil {
		return nil
	}
	if !commitIDPattern.MatchString(commit) {
		return errors.New("the architecture review has no authorized project commit")
	}
	if string(review.Target.Commit) != commit {
		return errors.New("the architecture review belongs to a different project commit")
	}
	if err := validateSavedTarget(review.Target); err != nil {
		return err
	}
	if review.Inherited != nil {
		issues := review.Inherited.Issues
		if review.Inherited.Occurrences < 0 || issues.Size <= 0 || !cardFileDigestPattern.MatchString(issues.Digest) {
			return errors.New("the architecture review has invalid committed source evidence")
		}
	}
	if ref := review.OriginalRules; ref != nil && (ref.Size <= 0 || !cardFileDigestPattern.MatchString(ref.Digest)) {
		return errors.New("the architecture review has invalid original service rules")
	}
	if review.Kept && !review.offersKeep() || status == StatusConfirmed && review.blocker() != nil {
		return errors.New("the architecture review's consent does not match its offer")
	}
	return nil
}

// proposalArchitectureTarget binds an evaluated draft to the same commit as
// its saved repository authorization. A first-use request may open a new
// review. An existing review lets the same feature recheck a newly authorized
// commit after another change lands.
func (c *ControlPlane) proposalArchitectureTarget(
	ctx context.Context, brief briefRecord, snapshot refreshedSnapshot, previous *proposalArchitectureReview,
) (*adoptionTarget, error) {
	if brief.ArchitectureRepairFor != "" || brief.Delivery == nil || brief.Delivery.DesignTarget == nil || snapshot.madeFrom == nil ||
		snapshot.systemEval == nil || len(snapshot.systemEval.ServiceContracts) == 0 {
		return nil, nil
	}
	target := brief.Delivery.DesignTarget
	if !target.Class.IsGoa() || snapshot.madeFrom.projectCommit() != string(target.Commit) {
		return nil, nil
	}
	if previous == nil {
		c.mu.RLock()
		established, err := c.firstUseEnded(ctx)
		c.mu.RUnlock()
		if err != nil || established {
			return nil, err
		}
	}
	return target, nil
}

// prepareProposalArchitecture evaluates coverage from the saved Models and
// compares ownership in the authorized committed module. A failed comparison
// can be displayed with the proposal, with no inherited issues to approve.
func (c *ControlPlane) prepareProposalArchitecture(
	ctx context.Context, target *adoptionTarget, originalEval *designeval.SystemEvaluation,
	original *importguard.ServiceSourceLayout, previous *proposalArchitectureReview, snapshot refreshedSnapshot,
) (_ *preparedProposalArchitecture, retErr error) {
	if target == nil {
		if len(snapshot.pendingImports) != 0 {
			return nil, proposalImportRefusal(snapshot.pendingImports[0], "this request cannot review committed imports")
		}
		return nil, nil
	}
	commit := string(target.Commit)
	prepared := &preparedProposalArchitecture{
		review: proposalArchitectureReview{Target: *target}, original: original,
	}
	var err error
	if previous != nil && previous.OriginalRules != nil {
		prepared.review.OriginalRules = previous.OriginalRules
		original, err = readEvidence[importguard.ServiceSourceLayout](c.cards, *previous.OriginalRules)
		if err != nil {
			return nil, fmt.Errorf("read the original service rules: %w", err)
		}
	}
	if originalEval != nil {
		keys := evaluatedServiceKeys(originalEval)
		slices.Sort(keys)
		prepared.review.Original, err = designeval.AuthoredArchitectureOf(
			originalEval, keys,
		)
		if err != nil {
			return nil, err
		}
	} else if original != nil && len(original.Inventory) == 0 {
		prepared.review.Original = &designeval.AuthoredArchitecture{
			Systems: []designeval.SystemArchitectureViews{}, UnboundServices: []string{},
		}
	}
	keys := evaluatedServiceKeys(snapshot.systemEval)
	slices.Sort(keys)
	prepared.review.Proposed, err = designeval.AuthoredArchitectureOf(snapshot.systemEval, keys)
	if err != nil {
		return nil, err
	}
	proposed := sourceLayout(snapshot.entryDir, snapshot.packagePlan, snapshot.systemEval.ServiceLocations)
	if original == nil || proposed == nil {
		if len(snapshot.pendingImports) != 0 {
			return nil, proposalImportRefusal(snapshot.pendingImports[0], "Highbay could not compare the original and proposed package ownership")
		}
		return prepared, nil
	}

	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	c.initGate.RLock()
	defer c.initGate.RUnlock()
	repo, prefix, err := c.resolveRevisionRepository(work, target, commit)
	if err != nil {
		return nil, err
	}
	module, err := os.MkdirTemp(c.cards.dir, "architecture-source-")
	if err != nil {
		return nil, fmt.Errorf("prepare committed service source: %w", err)
	}
	defer func() { retErr = errors.Join(retErr, os.RemoveAll(module)) }()
	if err := exportBaselineModule(work, repo, prefix, commit, module); err != nil {
		return nil, err
	}
	design := &importguard.CheckedServiceDesignImports{
		Includes: func(name string) bool {
			return designeval.IsAuthoredDesignPath(name) ||
				designeval.IsGoaEntrySourcePath(name, original.EntryDir) ||
				designeval.IsGoaEntrySourcePath(name, proposed.EntryDir)
		},
		Draft:   snapshot.files,
		Pending: make(map[string][]importguard.SourceFinding),
	}
	for _, finding := range snapshot.pendingImports {
		design.Pending[finding.File] = append(design.Pending[finding.File], finding)
	}
	findings, err := importguard.ScanServiceSourceChanges(work, module, *original, *proposed, snapshot.files["go.mod"], design)
	if parse := (*importguard.UnparsableSourceError)(nil); errors.As(err, &parse) {
		if len(snapshot.pendingImports) != 0 {
			return nil, proposalImportRefusal(snapshot.pendingImports[0], "Highbay could not compare the committed source")
		}
		return prepared, nil
	}
	if err != nil {
		return nil, err
	}
	issues := make([]importguard.SourceIssue, len(findings))
	for i, finding := range findings {
		issues[i] = finding.SourceIssue
	}
	if _, blocked := importguard.PartitionSourceFindings(snapshot.pendingImports, issues); len(blocked) != 0 {
		return nil, proposalImportRefusal(blocked[0], "the committed comparison does not cover this occurrence")
	}
	prepared.comparison = &proposalImportComparison{issues: issues}
	return prepared, nil
}

// proposalImportRefusal reports the file and proposed rule when a saved
// request cannot present an unchanged occurrence for the owner's decision.
func proposalImportRefusal(finding importguard.SourceFinding, reason string) error {
	return genhighbay.MakeUnprocessable(fmt.Errorf(
		"%s %s. The import cannot be reviewed here because %s. Correct the import or change the proposed ownership before submitting",
		finding.File, finding.Message, reason,
	))
}

// saveProposalArchitecture publishes both evidence objects before the card
// names them. A failed or missing comparison remains distinct from zero issues.
func (s *cardStore) saveProposalArchitecture(prepared *preparedProposalArchitecture) (*proposalArchitectureReview, error) {
	if prepared == nil {
		return nil, nil
	}
	review := prepared.review
	if prepared.original != nil {
		ref, err := s.saveEvidence(prepared.original)
		if err != nil {
			return nil, err
		}
		review.OriginalRules = &ref
	}
	if prepared.comparison != nil {
		ref, err := s.saveEvidence(prepared.comparison.issues)
		if err != nil {
			return nil, err
		}
		review.Inherited = &proposalImportEvidence{Occurrences: len(prepared.comparison.issues), Issues: ref}
	}
	return &review, nil
}

// architectureTargetStillApplies checks that an intervening Start did not
// replace the repository context while the comparison read its committed files.
// The caller holds the card lock through the save.
func (c *ControlPlane) architectureTargetStillApplies(
	ctx context.Context, changeID string, target *adoptionTarget,
	previous *proposalArchitectureReview, pending []importguard.SourceFinding,
) error {
	if target == nil {
		return nil
	}
	brief, found, err := c.cards.loadBrief(changeID)
	if err != nil {
		return err
	}
	if !found || brief.Delivery == nil || brief.Delivery.DesignTarget == nil ||
		!c.sameAdoptionTarget(*target, *brief.Delivery.DesignTarget) {
		return genhighbay.MakeConflict(errors.New("the owner changed this request's repository scope; open the brief again"))
	}
	if len(pending) != 0 && previous == nil {
		established, err := c.firstUseEnded(ctx)
		if err != nil {
			return err
		}
		if established {
			return proposalImportRefusal(pending[0], "the project has already completed first use")
		}
	}
	return nil
}

// originalSourceLayout combines the original Go package plan and committed
// placements. A failed plan or unresolved placement cannot prove the old rules.
func (c *ControlPlane) originalSourceLayout(
	ctx context.Context, repo, prefix, commit, entryDir string,
	eval *designeval.SystemEvaluation, plan designeval.ServicePackagePlan,
) (*importguard.ServiceSourceLayout, error) {
	if plan.Failure != nil {
		return nil, nil
	}
	if len(plan.Services) == 0 {
		return &importguard.ServiceSourceLayout{EntryDir: entryDir, Inventory: importguard.Inventory{}}, nil
	}
	project, err := c.proposalServiceLayout(ctx, repo, prefix, commit, entryDir, eval)
	if err != nil {
		return nil, err
	}
	locations, _, issues := designeval.ResolveProjectServiceLocations(eval.ServicePackages, project)
	if len(issues) > 0 {
		return nil, nil
	}
	return sourceLayout(entryDir, plan, locations), nil
}

// sourceLayout pairs one complete package plan with its resolved project
// locations. A missing location or plan makes the comparison unavailable.
func sourceLayout(
	entryDir string, plan designeval.ServicePackagePlan, locations map[string]importguard.ServiceLocation,
) *importguard.ServiceSourceLayout {
	if plan.Failure != nil || len(plan.Services) != len(locations) {
		return nil
	}
	inventory := make(importguard.Inventory, len(locations))
	for key, service := range plan.Services {
		location, ok := locations[key]
		if !ok {
			return nil
		}
		inventory[key] = importguard.Service{ServiceLocation: location, ServicePackageOwnership: service}
	}
	return &importguard.ServiceSourceLayout{EntryDir: entryDir, Inventory: inventory}
}

// offersKeep reports whether the evidence is complete and asks the owner to
// review an original gap or an import the proposal newly restricts.
func (review *proposalArchitectureReview) offersKeep() bool {
	return review != nil && review.Original != nil && review.Inherited != nil &&
		hasAuthoredCoverage(review.Proposed) &&
		(!hasAuthoredCoverage(review.Original) || review.Inherited.Occurrences > 0)
}

// revisionIdentity binds only an actual architecture choice to the change's
// existing revision. Arrangement, view labels and diagnostic wording do not
// affect what the owner may agree to keep.
func (review *proposalArchitectureReview) revisionIdentity(commit string) *architectureRevisionIdentity {
	if !review.offersKeep() {
		return nil
	}
	return &architectureRevisionIdentity{
		Commit: commit, Original: viewCoverage(review.Original), Proposed: viewCoverage(review.Proposed),
		Inherited: *review.Inherited, Kept: review.Kept,
	}
}

// blocker gives the same next step to Work, the proposal page and ConfirmIntent.
func (review *proposalArchitectureReview) blocker() *genhighbay.StudioAgreementBlocker {
	if review == nil {
		return nil
	}
	coverage := architectureCoverage(review.Proposed)
	switch {
	case review.Proposed == nil:
		return &genhighbay.StudioAgreementBlocker{Kind: "architecture_evidence", Message: "Ask the Architect to check the proposed design again before Agreement."}
	case coverage.SystemContext == "missing" && coverage.Services == "missing":
		return &genhighbay.StudioAgreementBlocker{Kind: "architecture_evidence", Message: "Ask the Architect to show the system, its services, and their missing connections in the architecture drawings before agreeing."}
	case coverage.SystemContext == "missing":
		return &genhighbay.StudioAgreementBlocker{Kind: "architecture_evidence", Message: "Ask the Architect to show the system and its missing outside connections in the System context or Landscape drawings before agreeing."}
	case coverage.Services == "missing":
		return &genhighbay.StudioAgreementBlocker{Kind: "architecture_evidence", Message: "Ask the Architect to show the proposed services and their missing connections in the Services drawings before agreeing."}
	case review.Original == nil || review.Inherited == nil:
		return &genhighbay.StudioAgreementBlocker{Kind: "architecture_evidence", Message: "Highbay could not finish checking the original design and its imports. Ask the Architect to check the design again before agreeing."}
	case review.offersKeep() && !review.Kept:
		message := "Choose whether to include the architecture with this request."
		if review.Inherited.Occurrences > 0 {
			message = "Review and accept the existing imports affected by this proposal."
			if !hasAuthoredCoverage(review.Original) {
				message = "Review the existing imports and choose whether to include the architecture with this request."
			}
		}
		return &genhighbay.StudioAgreementBlocker{Kind: "architecture_choice", Message: message}
	default:
		return nil
	}
}

// snapshot returns only the architecture evidence the proposal page needs.
func (review *proposalArchitectureReview) snapshot() *genhighbay.ProposalArchitecture {
	if review == nil {
		return nil
	}
	view := &genhighbay.ProposalArchitecture{
		Original: architectureCoverage(review.Original), Proposed: architectureCoverage(review.Proposed),
		SystemContextViewKeys: []string{}, ServicesViewKeys: []string{},
	}
	if review.Proposed != nil {
		for _, system := range review.Proposed.Systems {
			view.SystemContextViewKeys = append(view.SystemContextViewKeys, system.ContextViewKeys...)
			view.ServicesViewKeys = append(view.ServicesViewKeys, system.ServicesViewKeys...)
		}
		slices.Sort(view.SystemContextViewKeys)
		slices.Sort(view.ServicesViewKeys)
		view.SystemContextViewKeys = slices.Compact(view.SystemContextViewKeys)
		view.ServicesViewKeys = slices.Compact(view.ServicesViewKeys)
	}
	view.InheritedImports = genhighbay.NewProposalImportComparisonUnavailable(&genhighbay.ImportComparisonUnavailable{})
	if review.Inherited != nil {
		view.InheritedImports = genhighbay.NewProposalImportComparisonChecked(&genhighbay.InheritedImportCount{
			Occurrences: review.Inherited.Occurrences,
		})
	}
	return view
}

// architectureCoverage summarizes the relevant service coverage, including
// the distinction between an absent view and an unavailable evaluation.
func architectureCoverage(views *designeval.AuthoredArchitecture) *genhighbay.ArchitectureCoverage {
	if views == nil {
		return &genhighbay.ArchitectureCoverage{SystemContext: "unavailable", Services: "unavailable"}
	}
	coverage := &genhighbay.ArchitectureCoverage{SystemContext: "missing", Services: "missing"}
	if views.CoversSystemContext() {
		coverage.SystemContext = "present"
	}
	if views.CoversServices() {
		coverage.Services = "present"
	}
	return coverage
}

// hasAuthoredCoverage requires the relevant systems, services, and connections
// to appear in the authored drawings the owner reviews.
func hasAuthoredCoverage(views *designeval.AuthoredArchitecture) bool {
	coverage := architectureCoverage(views)
	return coverage.SystemContext == "present" && coverage.Services == "present"
}

// viewCoverage binds what the author drew and the connections still missing.
func viewCoverage(architecture *designeval.AuthoredArchitecture) architectureViewCoverage {
	result := architectureViewCoverage{
		Systems: make([]systemViewCoverage, 0, len(architecture.Systems)), UnboundServices: architecture.UnboundServices,
	}
	for _, system := range architecture.Systems {
		result.Systems = append(result.Systems, systemViewCoverage{
			System: system.SystemKey, Context: len(system.ContextViewKeys) > 0, Services: system.Services,
			MissingContext: system.MissingContextConnections, MissingServices: system.MissingServiceConnections,
		})
	}
	return result
}
