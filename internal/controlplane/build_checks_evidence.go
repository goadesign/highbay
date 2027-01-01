// This file reads the saved verification and agreements required for fresh checks.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// checksAgainCandidate carries an eligible saved target or the exact request
// and retained base ref needed to decide an older landing.
type checksAgainCandidate struct {
	// target is the exact result that landed.
	target *buildTarget
	// request identifies the verification for an earlier legacy landing.
	request verifyrun.Request
	// baseRef identifies the generated base Git retained for that request.
	baseRef string
}

var (
	// errChecksAgainUnproved means the saved landing cannot establish its mode.
	errChecksAgainUnproved = errors.New("The saved verification for this merged target does not establish whether its agreements changed a service.")
	// errChecksAgainIneligible means the target is known and cannot be checked again.
	errChecksAgainIneligible = errors.New("Run checks again requires an earlier merged target whose agreements changed no service.")
	// errChecksAgainAgreement means a referenced Agreement is unavailable as an exact input.
	errChecksAgainAgreement = errors.New("An agreement from this merged target is no longer available at the saved revision.")
)

// checkableMerges selects what Workspace can start from the owner-card
// snapshot. It reads retained Git refs once, and only for earlier legacy
// landings whose saved requests claim they tested their generated base.
func (c *ControlPlane) checkableMerges(
	ctx context.Context, owner string, records []storedChangeCard, state projectBuilds,
	requests map[string]verifyrun.Request, latest map[string]verifyrun.Run,
) []*buildTarget {
	var candidates []checksAgainCandidate
	var refs []string
	var cards map[string]storedChangeCard
	for build, target := range state.landedTargets {
		candidate := checksAgainCandidate{target: target}
		decision := build.checksAgainDecision(target)
		if decision == nil {
			candidate.request = requests[build.Merge.RunID]
			ref, err := build.earlierChecksBaseRef(owner, target, candidate.request)
			if err != nil {
				continue
			}
			candidate.baseRef = ref
		} else if !*decision {
			continue
		}
		if cards == nil {
			cards = make(map[string]storedChangeCard, len(records))
			for _, record := range records {
				cards[record.card.ChangeID] = record
			}
		}
		_, err := c.checksAgainAgreements(target, func(agreement buildAgreement) (storedChangeCard, storedRevision, error) {
			return checksAgainAgreement(cards[agreement.ChangeID], owner, agreement)
		})
		if err != nil {
			recordChecksAgainEvidenceError(ctx, err)
			continue
		}
		candidates = append(candidates, candidate)
		if candidate.baseRef != "" {
			refs = append(refs, candidate.baseRef)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	bases, err := readCommitReferences(ctx, c.currentWorkspaceDir(), refs)
	recordChecksAgainEvidenceError(ctx, err)
	var targets []*buildTarget
	for _, candidate := range candidates {
		if candidate.baseRef != "" {
			req := candidate.request
			if err := c.readEarlierChecksProof(req, bases[candidate.baseRef], latest[req.ChangeID]); err != nil {
				recordChecksAgainEvidenceError(ctx, err)
				continue
			}
		}
		targets = append(targets, candidate.target)
	}
	return targets
}

// checkLandedTarget resolves the saved mode or reads the exact request and
// retained base for a legacy landing selected by Run checks again.
func (c *ControlPlane) checkLandedTarget(
	ctx context.Context, owner, repo string, build finishedBuild, target *buildTarget,
) error {
	if decision := build.checksAgainDecision(target); decision != nil {
		if *decision {
			return nil
		}
		return errChecksAgainIneligible
	}
	if c.runsDir == "" {
		return errChecksAgainUnproved
	}
	req, err := verifyrun.ReadRequest(c.runsDir, build.Merge.RunID)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return errChecksAgainUnproved
	case err != nil:
		return err
	}
	ref, err := build.earlierChecksBaseRef(owner, target, req)
	if err != nil {
		return err
	}
	bases, err := readCommitReferences(ctx, repo, []string{ref})
	if err != nil {
		return err
	}
	return c.readEarlierChecksProof(req, bases[ref], verifyrun.Run{})
}

// earlierChecksBaseRef selects the ref that the build published for this
// exact target. Published targets start at generation zero. A replacement
// suite uses the same generated base as its predecessor. The finished record
// adds pending targets after the published targets.
func (build finishedBuild) earlierChecksBaseRef(
	owner string, target *buildTarget, req verifyrun.Request,
) (string, error) {
	if req.RunID != build.Merge.RunID || req.Owner != owner ||
		req.StoryContext.BuildNumber != build.Number || !req.StoryContext.BuildStartedAt.Equal(build.StartedAt) ||
		req.AcceptedAt.Before(build.StartedAt) {
		return "", errChecksAgainUnproved
	}
	mode := verifiedChecksOnly(target, req)
	if mode == nil {
		return "", errChecksAgainUnproved
	}
	if !*mode {
		return "", errChecksAgainIneligible
	}
	generation := 0
	for i, saved := range build.Targets {
		if i > 0 && saved.Cause != buildTargetStoryTests {
			generation++
		}
		if saved.ID == target.ID {
			if generation != *req.StoryContext.BaseGeneration {
				return "", errChecksAgainUnproved
			}
			return "refs/heads/" + testwriter.BaseBranch(build.Number, generation), nil
		}
	}
	return "", errChecksAgainUnproved
}

// readCommitReferences resolves exact Git commit IDs or refs in one bounded
// query. Missing references are absent from the result.
func readCommitReferences(ctx context.Context, repo string, refs []string) (map[string]string, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	if repo == "" {
		return nil, errors.New("the project repository is unavailable")
	}
	work, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	var input strings.Builder
	for _, ref := range refs {
		input.WriteString(ref)
		input.WriteString("^{commit}\n")
	}
	out, err := runGitReadInput(work, repo, strings.NewReader(input.String()),
		"cat-file", "--batch-check=%(objectname) %(objecttype)")
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(lines) != len(refs) {
		return nil, errors.New("Git did not return one result for each commit reference")
	}
	bases := make(map[string]string, len(refs))
	for index, ref := range refs {
		oid, details, ok := strings.Cut(lines[index], " ")
		switch {
		case ok && oid == ref+"^{commit}" && details == "missing":
			continue
		case ok && details == "commit" && commitIDPattern.MatchString(oid):
			bases[ref] = oid
		default:
			return nil, errors.New("Git returned an invalid commit reference")
		}
	}
	return bases, nil
}

// readEarlierChecksProof requires both the retained base and the issued
// result of the exact run. The overview can reuse a report it already read.
func (c *ControlPlane) readEarlierChecksProof(
	req verifyrun.Request, generatedBase string, latest verifyrun.Run,
) error {
	if generatedBase != req.Plan.BaseCommit {
		return errChecksAgainUnproved
	}
	state := latest.State
	if latest.Request.RunID != req.RunID {
		var err error
		_, state, err = verifyrun.Read(c.runsDir, req.RunID)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return errChecksAgainUnproved
		case err != nil:
			return err
		}
	}
	if !passedAsAccepted(req, state) {
		return errChecksAgainUnproved
	}
	return nil
}

// passedAsAccepted reports whether the run's suite passed and its report names
// the candidate, tests and revision that Highbay accepted for the run. A report
// about other code proves nothing about this run.
func passedAsAccepted(req verifyrun.Request, state verifyrun.State) bool {
	binding := state.Report.Binding
	return state.Kind == verifyrun.StateCompleted && state.Report.Passed &&
		binding.CandidateCommit == req.Plan.CandidateCommit &&
		binding.SuiteCommit == req.Plan.SuiteCommit &&
		binding.RequestRevision == req.Plan.RequestRevision
}

// checksAgainAgreements confirms that verification can read the exact group
// before an action is offered or saved. It returns the final revision used
// to populate the new build, without computing changes to flows.
func (c *ControlPlane) checksAgainAgreements(
	target *buildTarget, read func(buildAgreement) (storedChangeCard, storedRevision, error),
) (storedRevision, error) {
	var last storedRevision
	for input, err := range c.agreementWorkflows(target.Agreements, read) {
		if err != nil {
			return storedRevision{}, err
		}
		last = input.revision
	}
	if last.madeFrom == nil || last.designCommit != target.DesignCommit {
		return storedRevision{}, errChecksAgainAgreement
	}
	return last, nil
}

// checksAgainAgreement resolves an exact confirmed revision within an
// already readable card owned by this project.
func checksAgainAgreement(
	record storedChangeCard, owner string, agreement buildAgreement,
) (storedChangeCard, storedRevision, error) {
	if record.card != nil && record.owner == owner {
		revision, found, err := record.confirmedAgreement(agreement.RequestRevision)
		if err != nil {
			return storedChangeCard{}, storedRevision{}, fmt.Errorf("read the saved agreement: %w", err)
		}
		if found {
			return record, revision, nil
		}
	}
	return storedChangeCard{}, storedRevision{}, fmt.Errorf(
		"%w Change %q, revision %q.", errChecksAgainAgreement, agreement.ChangeID, agreement.RequestRevision,
	)
}

// loadChecksAgainAgreement reloads only the selected cards before saving a
// build. The caller holds the card lock. It applies the same card readability
// requirements as the Workspace snapshot.
func (c *ControlPlane) loadChecksAgainAgreement(
	owner string, agreement buildAgreement,
) (storedChangeCard, storedRevision, error) {
	record, _, err := c.cards.loadWorkflow(agreement.ChangeID)
	if err != nil {
		return storedChangeCard{}, storedRevision{}, err
	}
	record, revision, err := checksAgainAgreement(record, owner, agreement)
	if err != nil {
		return storedChangeCard{}, storedRevision{}, err
	}
	if err := c.cards.checkCurrentEvidence(record); err != nil {
		return storedChangeCard{}, storedRevision{}, err
	}
	if _, err := c.cards.originalBrief(record); err != nil {
		return storedChangeCard{}, storedRevision{}, err
	}
	return record, revision, nil
}

// checksAgainConflict identifies a missing proof or input the owner cannot
// use, rather than a read operation that failed.
func checksAgainConflict(err error) bool {
	return errors.Is(err, errChecksAgainUnproved) || errors.Is(err, errChecksAgainIneligible) ||
		errors.Is(err, errChecksAgainAgreement)
}

// recordChecksAgainEvidenceError keeps an old target's read failure visible
// in the trace without treating an ineligible landing as a failed operation.
func recordChecksAgainEvidenceError(ctx context.Context, err error) {
	if err == nil || checksAgainConflict(err) {
		return
	}
	span := trace.SpanFromContext(ctx)
	span.RecordError(err)
	span.SetStatus(codes.Error, "read saved inputs for fresh checks")
}
