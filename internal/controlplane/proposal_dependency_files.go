// This file reads the committed Go manifests a proposal would change.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/gitread"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// dependencyFileChange holds the two exact versions of a changed manifest
// for the lifetime of a proposal read.
type dependencyFileChange struct {
	evidence      dependencyFileEvidence
	before, after fileVersion
}

// dependencyFileEvidence binds the selected path to both versions of its text.
type dependencyFileEvidence struct {
	Name   genhighbay.DependencyFile `json:"name"`
	Digest string                    `json:"digest"`
}

// savedDependencyReview records the result of comparing two immutable
// manifest versions. An empty list records a completed comparison.
type savedDependencyReview struct {
	Files []dependencyFileEvidence `json:"files"`
}

// dependencyFailure explains why Highbay couldn't verify a proposal's
// dependency changes.
type dependencyFailure struct {
	// cause completes "It …" for one failed attempt. It gives no next step,
	// so it stays true after the owner recovers.
	cause string
	// current tells the owner what to do while the failure lasts.
	current *genhighbay.UnavailableDependencyComparison
}

// agreementDependencyCheck holds a proposal's comparison before Agreement
// takes the card lock. A dropped Build can also reuse an earlier comparison.
type agreementDependencyCheck struct {
	// proposal names the exact saved sources that supplied this check.
	proposal storedRevision
	// review and err are the result of comparing those sources.
	review *savedDependencyReview
	err    error
	// priorDesign is the earlier agreement checked for a dropped Build.
	priorDesign        string
	priorMatchesReview bool
}

const (
	// dependencyComparisonNeedsRefresh explains how to replace an unsaved or invalid comparison.
	dependencyComparisonNeedsRefresh = "Highbay couldn’t verify the saved dependency comparison. Ask the Architect to update the draft and publish a new proposal."
	// dependencyComparisonNeedsProjectSource explains how to recover the original comparison.
	dependencyComparisonNeedsProjectSource = "Highbay couldn’t read the dependency comparison. Restore project commit %s and its dependency files, then select Try again."
	// dependencyComparisonRetry asks the owner to reread the same evidence after a transient error.
	dependencyComparisonRetry = "Highbay couldn’t read the dependency comparison. Try again to review this proposal."
)

var (
	// errProposalDependencyBasis marks a proposal whose saved comparison cannot be verified.
	errProposalDependencyBasis = errors.New("the saved proposal no longer supplies its dependency comparison")
	// errProposalProjectSource marks an unavailable Git object in the project used by a proposal.
	errProposalProjectSource = errors.New("the proposal's project source is unavailable")
	// errProposalSavedSource marks a proposal that cannot supply its own saved manifest.
	errProposalSavedSource = errors.New("the saved proposal does not supply its dependency files")
	// dependencyFiles lists the committed Go manifest paths the next Build consumes.
	dependencyFiles = [...]genhighbay.DependencyFile{"go.mod", "go.sum"}
)

// reviewsDependencies reports whether this revision can supply a Studio Build.
func (revision storedRevision) reviewsDependencies() bool {
	return revision.designCommit != "" && revision.evaluation.hasServiceContracts(revision.systemEval)
}

// needsDependencyComparison reports that a waiting proposal did not save
// the evidence it must present before the owner can agree.
func (revision storedRevision) needsDependencyComparison() bool {
	return revision.reviewsDependencies() && (revision.madeFrom == nil || revision.dependencyReview == nil)
}

// mayChangeDependencyFile says a proposal may have added dependency edits
// the server needs to separate from its original project manifest.
func (revision storedRevision) mayChangeDependencyFile(name genhighbay.DependencyFile) bool {
	return revision.dependencyReview == nil || slices.ContainsFunc(
		revision.dependencyReview.Files, func(file dependencyFileEvidence) bool { return file.Name == name },
	)
}

// dependencyComparisonFailure names the cause a refused Agreement reports, and
// tells each reader of the proposal whether the owner can retry it after
// following the reason or needs a fresh proposal.
func dependencyComparisonFailure(revision storedRevision, err error) dependencyFailure {
	switch {
	case errors.Is(err, errProposalProjectSource):
		commit := revision.madeFrom.projectCommit()
		return dependencyFailure{
			cause: fmt.Sprintf("couldn’t read the dependency files at project commit %s.", commit),
			current: &genhighbay.UnavailableDependencyComparison{
				Reason:   fmt.Sprintf(dependencyComparisonNeedsProjectSource, commit),
				CanRetry: true,
			},
		}
	case missingProposalComparison(err):
		return dependencyFailure{
			cause:   "couldn’t verify the saved dependency comparison.",
			current: &genhighbay.UnavailableDependencyComparison{Reason: dependencyComparisonNeedsRefresh},
		}
	default:
		return dependencyFailure{
			cause:   "temporarily couldn’t read the dependency comparison.",
			current: &genhighbay.UnavailableDependencyComparison{Reason: dependencyComparisonRetry, CanRetry: true},
		}
	}
}

// dependencyComparisonBlocker gives Agreement the same reason as the file
// comparison. Work uses it when a proposal has no saved comparison to review.
func dependencyComparisonBlocker(failure *genhighbay.UnavailableDependencyComparison) *genhighbay.StudioAgreementBlocker {
	return &genhighbay.StudioAgreementBlocker{
		Kind: "dependencies_unavailable", Message: failure.Reason,
	}
}

// missingProposalComparison reports that retrying alone cannot recover the comparison.
func missingProposalComparison(err error) bool {
	return errors.Is(err, errProposalDependencyBasis) || errors.Is(err, errProposalProjectSource) ||
		errors.Is(err, errProposalSavedSource) ||
		errors.Is(err, gitread.ErrMissingObject)
}

// recordProposalComparisonError reports Git read failures on the caller's span.
// A proposal with no usable saved comparison is an expected refusal.
func recordProposalComparisonError(ctx context.Context, err error, operation string) {
	if err == errProposalDependencyBasis {
		return
	}
	span := trace.SpanFromContext(ctx)
	span.RecordError(err)
	span.SetStatus(codes.Error, operation)
}

// sameDependencyReview compares the dependency changes covered by two
// revisions. An older record without comparison metadata contributes no files.
func sameDependencyReview(a, b *savedDependencyReview) bool {
	if a == nil {
		return b == nil || len(b.Files) == 0
	}
	if b == nil {
		return len(a.Files) == 0
	}
	return slices.Equal(a.Files, b.Files)
}

// GetProposalDependencyFile opens a listed manifest for the project owner.
// A revision that changed while Git was reading must be reopened first.
func (c *ControlPlane) GetProposalDependencyFile(
	ctx context.Context, p *genhighbay.GetProposalDependencyFilePayload,
) (*genhighbay.FileChangeDetail, error) {
	owner, ok := PrincipalFromContext(ctx)
	if !ok || owner.Kind != CallerUser || owner.ID != c.team.Owner {
		return nil, genhighbay.MakeForbidden(errors.New("only the project owner can read this proposal comparison"))
	}
	c.initGate.RLock()
	defer c.initGate.RUnlock()
	workspace := c.currentWorkspaceDir()
	revision, err := c.dependencyProposal(owner.ID, p.ChangeID, p.RequestRevision)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(dependencyFiles[:], p.File) {
		return nil, genhighbay.MakeNotFound(errors.New("the selected file has no change in this proposal"))
	}
	saved := revision.dependencyReview
	if saved == nil && revision.card.Status == StatusNeedsConfirmation {
		return nil, genhighbay.MakeUnavailable(errors.New(dependencyComparisonNeedsRefresh))
	}
	var selected int
	if saved != nil {
		selected = slices.IndexFunc(saved.Files, func(file dependencyFileEvidence) bool { return file.Name == p.File })
		if selected < 0 {
			return nil, genhighbay.MakeNotFound(errors.New("the selected file has no change in this proposal"))
		}
	}
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	names := []genhighbay.DependencyFile{p.File}
	project, err := readDependencyBasis(ctx, workspace, revision.madeFrom, names)
	if err != nil {
		return nil, genhighbay.MakeUnavailable(errors.New(dependencyComparisonFailure(revision, err).current.Reason))
	}
	proposed, err := readDependencyManifests(ctx, filepath.Join(c.cards.dir, designRepoName), "", revision.designCommit, names)
	if err != nil {
		return nil, genhighbay.MakeUnavailable(errors.New(dependencyComparisonFailure(revision, err).current.Reason))
	}
	if _, present := proposed["go.mod"]; p.File == "go.mod" && !present {
		return nil, genhighbay.MakeUnavailable(errors.New(dependencyComparisonNeedsRefresh))
	}
	change, changed := compareDependencyFile(p.File, project, proposed)
	if saved != nil && change.evidence != saved.Files[selected] {
		return nil, genhighbay.MakeUnavailable(errors.New(dependencyComparisonNeedsRefresh))
	}
	if !changed {
		return nil, genhighbay.MakeNotFound(errors.New("the selected file has no change in this proposal"))
	}
	patch, err := compareFileVersions(ctx, c.cards.dir, change.before, change.after)
	if err != nil {
		return nil, genhighbay.MakeUnavailable(err)
	}
	if _, err := c.dependencyProposal(owner.ID, p.ChangeID, p.RequestRevision); err != nil {
		return nil, err
	}
	return &genhighbay.FileChangeDetail{
		Before: change.before.fileText(), After: change.after.fileText(), Patch: patch,
	}, nil
}

// dependencyProposal authorizes a read of the owner's current design revision.
func (c *ControlPlane) dependencyProposal(owner, changeID, requestRevision string) (storedRevision, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	record, err := c.ownedCardWorkflow(owner, changeID)
	if err != nil {
		return storedRevision{}, err
	}
	proposal := record.latest()
	if proposal.card.RequestRevision != requestRevision {
		return storedRevision{}, genhighbay.MakeConflict(errors.New("the proposal changed; reopen it before reading dependency changes"))
	}
	return proposal, nil
}

// readProposalDependencyChanges checks the saved result against the exact
// project basis used by the draft. An earlier Agreement can still supply its
// own exact source. A waiting proposal must have saved its comparison.
func (c *ControlPlane) readProposalDependencyChanges(
	ctx context.Context, workspace string, revision storedRevision,
) (*savedDependencyReview, error) {
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	manifests, err := readDependencyManifests(
		ctx, filepath.Join(c.cards.dir, designRepoName), "", revision.designCommit, dependencyFiles[:],
	)
	if errors.Is(err, gitread.ErrMissingObject) {
		return nil, errors.Join(errProposalSavedSource, err)
	}
	if err != nil {
		return nil, err
	}
	if _, present := manifests["go.mod"]; !present {
		return nil, errProposalSavedSource
	}
	if revision.card.Status == StatusNeedsConfirmation && revision.needsDependencyComparison() {
		return nil, errProposalDependencyBasis
	}
	review, err := compareProposalDependencies(ctx, workspace, revision.madeFrom, manifests)
	if err != nil {
		return nil, err
	}
	if saved := revision.dependencyReview; saved != nil && !sameDependencyReview(saved, review) {
		return nil, fmt.Errorf("the saved proposal does not match its dependency comparison: %w", errProposalDependencyBasis)
	}
	return review, nil
}

// checkAgreementDependencies reads the proposal's exact dependencies without
// holding the card lock. The dropped Build path can compare its prior design
// on this proposal's project commit to see if a new Agreement is required.
func (c *ControlPlane) checkAgreementDependencies(
	ctx context.Context, workspace string, revision storedRevision, priorDesign string,
) agreementDependencyCheck {
	review, err := c.readProposalDependencyChanges(ctx, workspace, revision)
	check := agreementDependencyCheck{proposal: revision, review: review, err: err}
	if err != nil {
		recordProposalComparisonError(ctx, err, "read proposal dependency comparison for Agreement")
	}
	if revision.madeFrom != nil && revision.madeFrom.Start.Dropped != nil && priorDesign != revision.designCommit {
		check.priorDesign = priorDesign
		if err == nil {
			prior, err := c.readDependencyChangesAt(ctx, workspace, priorDesign, revision.madeFrom)
			check.priorMatchesReview = err == nil && sameDependencyReview(prior, review)
		}
	}
	return check
}

// admit accepts the read result only for the same saved evidence and source.
// The caller holds the card lock and has already checked the proposal revision.
func (check agreementDependencyCheck) admit(
	current storedRevision, priorDesign string, recoverPrior bool,
) (*savedDependencyReview, bool, error) {
	if !sameProposalDependencySource(check.proposal, current) ||
		recoverPrior && current.designCommit != priorDesign && check.priorDesign != priorDesign {
		return nil, false, genhighbay.MakeConflict(errors.New(
			"The proposal changed while Highbay checked its dependencies. Reopen the proposal before agreeing.",
		))
	}
	if check.err != nil {
		// The page keeps this message after the owner recovers, so it reports
		// only what stopped this attempt. The proposal shows what to do now.
		refusal := errors.New("Highbay didn’t save this agreement. It " + dependencyComparisonFailure(current, check.err).cause)
		if missingProposalComparison(check.err) {
			return nil, false, genhighbay.MakeUnprocessable(refusal)
		}
		return nil, false, genhighbay.MakeUnavailable(refusal)
	}
	keepsPrior := recoverPrior && (current.designCommit == priorDesign || check.priorMatchesReview)
	return check.review, keepsPrior, nil
}

// sameProposalDependencySource compares the saved inputs of Agreement and
// proposal refresh, including provenance that can change without a new proposal ID.
func sameProposalDependencySource(checked, current storedRevision) bool {
	if checked.card == nil || checked.card.RequestRevision != current.card.RequestRevision ||
		checked.designCommit != current.designCommit ||
		checked.needsDependencyComparison() != current.needsDependencyComparison() ||
		!sameDependencyReview(checked.dependencyReview, current.dependencyReview) {
		return false
	}
	if checked.madeFrom == nil || current.madeFrom == nil {
		return checked.madeFrom == current.madeFrom
	}
	return checked.madeFrom.Start.ProjectCommit == current.madeFrom.Start.ProjectCommit &&
		checked.madeFrom.projectCommit() == current.madeFrom.projectCommit()
}

// readDependencyChangesAt compares the saved design to its exact project basis.
// Agreement recovery also uses it to compare the prior design on a new basis.
func (c *ControlPlane) readDependencyChangesAt(
	ctx context.Context, workspace, designCommit string, basis *madeFromSnapshot,
) (*savedDependencyReview, error) {
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	agreed, err := readDependencyManifests(ctx, filepath.Join(c.cards.dir, designRepoName), "", designCommit, dependencyFiles[:])
	if err != nil {
		return nil, err
	}
	return compareProposalDependencies(ctx, workspace, basis, agreed)
}

// compareProposalDependencies returns the changes Build applies on the
// draft's committed basis and a digest of the exact displayed versions.
// Build keeps project checksums and adds the checksums from the proposal.
func compareProposalDependencies(
	ctx context.Context, workspace string, basis *madeFromSnapshot, proposed map[string]string,
) (*savedDependencyReview, error) {
	if _, present := proposed["go.mod"]; !present {
		return nil, fmt.Errorf("the proposal has no saved go.mod: %w", errProposalDependencyBasis)
	}
	project, err := readDependencyBasis(ctx, workspace, basis, dependencyFiles[:])
	if err != nil {
		return nil, err
	}
	review := &savedDependencyReview{Files: []dependencyFileEvidence{}}
	for _, name := range dependencyFiles {
		if change, changed := compareDependencyFile(name, project, proposed); changed {
			review.Files = append(review.Files, change.evidence)
		}
	}
	return review, nil
}

// compareDependencyFile uses Build's checksum union on the reviewed project
// basis. It records the presence and exact text of each changed version.
func compareDependencyFile(
	name genhighbay.DependencyFile, project, proposed map[string]string,
) (dependencyFileChange, bool) {
	before, existed := project[string(name)]
	after, present := proposed[string(name)]
	if name == "go.sum" {
		after, present = studioBuildGoSum(project, after, nil)
	}
	if before == after && existed == present {
		return dependencyFileChange{}, false
	}
	change := dependencyFileChange{}
	compared := make(map[string]string, 2)
	if existed {
		compared["before"] = before
		change.before = describeFileText([]byte(before))
	}
	if present {
		compared["after"] = after
		change.after = describeFileText([]byte(after))
	}
	change.evidence = dependencyFileEvidence{Name: name, Digest: designeval.SnapshotDigest(compared)}
	return change, true
}

// readDependencyBasis reads the files from the commit the draft was made from.
func readDependencyBasis(
	ctx context.Context, workspace string, basis *madeFromSnapshot, names []genhighbay.DependencyFile,
) (map[string]string, error) {
	if basis == nil {
		return nil, fmt.Errorf("the proposal has no saved project basis: %w", errProposalDependencyBasis)
	}
	commit := basis.projectCommit()
	if commit == "" {
		return nil, nil
	}
	repo, prefix, err := resolveStarterRepo(ctx, workspace)
	if errors.Is(err, errNoRepository) || errors.Is(err, fs.ErrNotExist) {
		return nil, errors.Join(errProposalProjectSource, err)
	}
	if err != nil {
		return nil, err
	}
	manifests, err := readDependencyManifests(ctx, repo, prefix, commit, names)
	if errors.Is(err, gitread.ErrMissingObject) {
		return nil, errors.Join(errProposalProjectSource, err)
	}
	if err != nil && ctx.Err() == nil {
		present, checkErr := commitExists(ctx, repo, commit)
		if checkErr == nil && !present {
			return nil, errors.Join(errProposalProjectSource, err)
		}
	}
	return manifests, err
}

// readDependencyManifests reads only root module files, retaining the
// distinction between a missing blob and a present empty blob.
func readDependencyManifests(
	ctx context.Context, repo, prefix, commit string, names []genhighbay.DependencyFile,
) (_ map[string]string, resultErr error) {
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	source := gitread.NewModuleSource(ctx, repo, "", commit)
	defer func() { resultErr = errors.Join(resultErr, source.Close()) }()
	manifests := make(map[string]string, len(names))
	for _, name := range names {
		data, err := readGitManifest(source, path.Join(prefix, string(name)))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("commit %s: %w", commit, err)
		}
		manifests[string(name)] = data
	}
	return manifests, designeval.ValidateUTF8Snapshot(manifests)
}
