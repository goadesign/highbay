// This file verifies the saved project design when a proposal no longer needs
// to wait for an earlier request to land.
package controlplane

import (
	"context"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/goadesign/highbay/internal/designversion"
)

// reconciledPredecessor ties a removed predecessor to the design that landed
// in the project. The original and replacement choices must agree.
type reconciledPredecessor struct {
	// landing is the Git commit that contains the approved target.
	landing string
	// revision pins that predecessor's agreed design and choices.
	revision storedRevision
}

// verifiesReconciledAgreement proves that the evaluated project contains each
// earlier design removed from the proposal, and that the proposal preserves the
// authored design, Flows and Decisions of its own Agreement. It runs before
// publication, with Git reads outside the Change Card lock.
func (c *ControlPlane) verifiesReconciledAgreement(
	ctx context.Context, record storedChangeCard, next storedRevision,
) (bool, error) {
	if record.agreedRevision() == "" || record.madeFrom == nil || next.baselineDesignCommit == "" || next.baselineEval == nil ||
		next.baselineCommit != next.madeFrom.projectCommit() || next.baselineCommit == record.madeFrom.projectCommit() {
		return false, nil
	}
	before := changeRevisions(record.card.BasedOn)
	after := changeRevisions(next.card.BasedOn)
	var removed []changeRevision
	for _, prior := range before {
		if len(after) != 0 && prior == after[0] {
			after = after[1:]
			continue
		}
		removed = append(removed, prior)
	}
	if len(removed) == 0 || len(after) != 0 {
		return false, nil
	}
	current := record.revisionInForce()
	beforeWorkflow, err := record.revisionWorkflow(current)
	if err != nil || beforeWorkflow == nil || next.systemEval == nil {
		return false, err
	}
	workflow := agreementWorkflowOf(next.systemEval)
	if !reflect.DeepEqual(nonNilSlice(beforeWorkflow.Flows), nonNilSlice(workflow.Flows)) ||
		!reflect.DeepEqual(nonNilSlice(beforeWorkflow.Decisions), nonNilSlice(workflow.Decisions)) {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	sameAuthored, err := c.cards.sameReconciledAuthoredInputs(ctx, current.designCommit, next.designCommit)
	if err != nil || !sameAuthored {
		return false, err
	}
	if !workflowHasCompleteFlow(workflowOf(next.baselineEval)) {
		return false, nil
	}
	predecessors, err := c.landedPredecessorRevisions(record.owner, removed)
	if err != nil || len(predecessors) != len(removed) {
		return false, err
	}
	repo, prefix, _, err := currentProjectCommit(ctx, c.currentWorkspaceDir())
	if err != nil || repo == "" {
		return false, err
	}
	for _, prior := range predecessors {
		inHistory, err := architectureCommitInHistory(ctx, repo, prior.landing, next.baselineCommit)
		if err != nil || !inHistory {
			return false, err
		}
		retained, err := c.cards.retainsLandedDesign(ctx, repo, prefix, prior, next)
		if err != nil || !retained {
			return false, err
		}
	}
	return true, nil
}

// sameReconciledAuthoredInputs compares the exact authored design, assets and
// scenarios. Module manifests and generated Markdown evidence can be refreshed.
func (s *cardStore) sameReconciledAuthoredInputs(ctx context.Context, before, after string) (bool, error) {
	paths, err := s.changedDesignCommitPaths(ctx, before, after)
	if err != nil {
		return false, err
	}
	paths = slices.DeleteFunc(paths, isModuleManifest)
	return sameAuthoredDesignDocuments(ctx, filepath.Join(s.dir, designRepoName), "", before, after, paths)
}

// sameAuthoredDesignDocuments accepts changed paths only when all are design
// documents and their authored text is identical. The server can regenerate
// verification and decision blocks without changing the design.
func sameAuthoredDesignDocuments(
	ctx context.Context, repo, prefix, before, after string, paths []string,
) (bool, error) {
	for _, path := range paths {
		name, underModule := strings.CutPrefix(path, prefix)
		if !underModule || !validDesignDocumentPath(name) {
			return false, nil
		}
		old, exists, err := readGitBlob(ctx, repo, before, path)
		if err != nil || !exists {
			return false, err
		}
		updated, exists, err := readGitBlob(ctx, repo, after, path)
		if err != nil || !exists {
			return false, err
		}
		authored, err := designversion.AuthoredText(name, string(old))
		if err != nil {
			return false, err
		}
		revised, err := designversion.AuthoredText(name, string(updated))
		if err != nil || authored != revised {
			return false, err
		}
	}
	return true, nil
}

// landedPredecessorRevisions reads the project owner's most recent recorded
// landings and the exact revisions in them. A design without a recorded landing
// or with different approved choices cannot supply the project comparison.
func (c *ControlPlane) landedPredecessorRevisions(
	owner string, removed []changeRevision,
) ([]reconciledPredecessor, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	state, err := c.cards.loadProjectBuilds()
	if err != nil {
		return nil, err
	}
	merges := state.mergedAgreements()
	preceding := make([]reconciledPredecessor, 0, len(removed))
	matches := matchingEarlierDesigns{}
	for _, prior := range removed {
		merged, ok := merges[prior.ChangeID]
		if !ok || merged.proof.Landing == nil {
			return nil, nil
		}
		record, found, err := c.cards.loadWorkflow(prior.ChangeID)
		if err != nil || !found || record.owner != owner {
			return nil, err
		}
		planned, found, err := record.revisionMetadataAt(prior.RequestRevision)
		if err != nil || !found {
			return nil, err
		}
		landed, found, err := record.revisionMetadataAt(merged.revision)
		if err != nil || !found {
			return nil, err
		}
		if landed.card.Status != StatusConfirmed || !samePublishedBehavior(planned, landed) ||
			!studioCommitmentsMatch(planned, landed, StatusConfirmed) {
			return nil, nil
		}
		matching, err := matches.compareBasis(record, planned.card, landed.card)
		if err != nil || !matching {
			return nil, err
		}
		preceding = append(preceding, reconciledPredecessor{string(merged.proof.Landing.HeadCommit), landed})
	}
	return preceding, nil
}

// retainsLandedDesign checks the evaluated project's files that the predecessor
// supplied, including embedded inputs and test scenarios. A revert can leave
// a landing in Git history while these inputs no longer match.
func (s *cardStore) retainsLandedDesign(
	ctx context.Context, repo, prefix string, prior reconciledPredecessor, next storedRevision,
) (bool, error) {
	landed := prior.revision
	if landed.designCommit == "" {
		return false, nil
	}
	for key, version := range landed.designDeps {
		if next.baselineEval.DesignDeps[key] != version {
			return false, nil
		}
	}
	contributed, err := s.changedDesignCommitPaths(ctx, landed.baselineDesignCommit, landed.designCommit)
	if err != nil {
		return false, err
	}
	// Merge can add generated material to a contributed document. The landed
	// Git tree supplies the actual bytes for every contributed path.
	args := []string{"diff-tree", "--no-commit-id", "--name-only", "--no-renames", "-r", "-z",
		prior.landing, next.baselineCommit, "--"}
	beforePaths := len(args)
	for _, path := range contributed {
		if !isModuleManifest(path) {
			args = append(args, prefix+path)
		}
	}
	if len(args) == beforePaths {
		return true, nil
	}
	changes, err := runGitRead(ctx, repo, args...)
	if err != nil || len(changes) == 0 {
		return err == nil, err
	}
	paths := strings.Split(strings.TrimSuffix(string(changes), "\x00"), "\x00")
	return sameAuthoredDesignDocuments(ctx, repo, prefix, prior.landing, next.baselineCommit, paths)
}
