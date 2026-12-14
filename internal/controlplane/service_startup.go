// This file stores the project owner's approved service startup and verifies
// the committed files on which the approval depends.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/verify"
	"github.com/goadesign/highbay/internal/verifyrun"
	"github.com/goadesign/highbay/verify/suite"
)

type (
	// serviceStartupRecord is the bound project's startup decision. A proposal
	// can wait for review while the previous approval remains available.
	serviceStartupRecord struct {
		// Pending holds the exact setup currently offered to the person.
		Pending *startupProposal `json:"pending,omitempty"`
		// Approved holds the version eligible for a new verification run.
		Approved *startupProposal `json:"approved,omitempty"`
	}

	// startupProposal ties one version to the accepted Build target for which
	// the Tester prepared it. It cannot be approved from a stale Build view.
	startupProposal struct {
		// TargetID names the accepted Build target that offered the review.
		TargetID string `json:"target_id"`
		// Setup holds the pinned sources and proposed service inputs.
		Setup verify.ServiceStartup `json:"setup"`
	}
)

// errStartupReviewChanged tells the person to reopen the current setup review.
var errStartupReviewChanged = errors.New("The launch setup changed. Open the current setup before approving it.")

// prepareServiceStartup resolves citations from the Tester's committed source.
// The caller rechecks the Build target before publishing the prepared proposal.
func prepareServiceStartup(
	ctx context.Context, repo, prefix, commit string,
	launch suite.LaunchSetup, citations []string,
) (verify.ServiceStartup, error) {
	files, err := startupSourceBlobs(ctx, repo, prefix, commit, citations)
	if err != nil {
		return verify.ServiceStartup{}, err
	}
	setup := verify.ServiceStartup{
		ID: verifyrun.NewRunID(), SourceCommit: commit, SourceBlobs: files, Launch: launch,
	}
	if err := setup.Validate(); err != nil {
		return verify.ServiceStartup{}, err
	}
	return setup, nil
}

// bindVerificationStartup uses the accepted Build inventory to decide whether
// this run needs a startup approval. It reads Git before the acceptance lock
// is taken. The caller rechecks the selected approval inside that lock.
func (c *ControlPlane) bindVerificationStartup(
	ctx context.Context, workspace string, build buildFile, plan *verify.Plan,
) error {
	if !build.StudioBuild {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	repo, prefix, err := resolveStarterRepo(ctx, workspace)
	if err != nil {
		return err
	}
	_, inventory, err := readStudioImportInventory(ctx, repo, prefix, build.CurrentBaseCommit())
	if err != nil {
		return err
	}
	projectServices := make(map[string]bool)
	for key, service := range inventory {
		if service.Composition == importguard.ProjectComposition {
			projectServices[key] = true
		}
	}
	if len(projectServices) == 0 {
		return nil
	}

	c.mu.RLock()
	record, err := c.cards.loadServiceStartup()
	c.mu.RUnlock()
	if err != nil {
		return err
	}
	if record.Approved == nil {
		return genhighbay.MakeConflict(errors.New("Review how Highbay will start this project's services before running verification."))
	}
	setup := &record.Approved.Setup
	if len(projectServices) != len(setup.Launch.Services) {
		return genhighbay.MakeConflict(errors.New("The services to start have changed. Ask the Tester for an updated launch setup."))
	}
	for key := range setup.Launch.Services {
		if !projectServices[key] {
			return genhighbay.MakeConflict(errors.New("The services to start have changed. Ask the Tester for an updated launch setup."))
		}
	}
	current, err := startupSourcesCurrent(ctx, repo, prefix, plan.CandidateCommit, *setup)
	if err != nil {
		return err
	}
	if !current {
		return genhighbay.MakeConflict(errors.New("The project's startup files changed. Review an updated launch setup before running verification."))
	}
	plan.CandidateRepo = repo
	plan.CandidateModule = cleanPrefixDir(prefix)
	plan.Binaries = serviceBinaries(inventory)
	plan.Startup = setup
	return nil
}

// checkStartupApproval confirms that a prepared run still has the approved
// version when the control plane commits its verification request.
func (c *ControlPlane) checkStartupApproval(setup *verify.ServiceStartup) error {
	if setup == nil {
		return nil
	}
	record, err := c.cards.loadServiceStartup()
	if err != nil {
		return err
	}
	if record.Approved == nil || record.Approved.Setup.ID != setup.ID {
		return genhighbay.MakeConflict(errors.New("The approved launch setup changed while Highbay prepared verification. Review the current setup and verify again."))
	}
	return nil
}

// startupMatches reports whether a run still matches the project's approval.
// An older run without a setup cannot stand in for the target whose owner
// has since reviewed one. Historical runs retain their original setup.
func (b buildFile) startupMatches(req verifyrun.Request) bool {
	approved := b.approvedStartup
	if req.Plan.Startup != nil {
		return approved != nil && approved.Setup.ID == req.Plan.Startup.ID
	}
	return approved == nil || approved.TargetID != req.StoryContext.TargetID
}

// startupSourcesCurrent compares the actual candidate's cited files with the
// files the person reviewed. A different commit alone does not change approval.
func startupSourcesCurrent(
	ctx context.Context, repo, prefix, candidate string, setup verify.ServiceStartup,
) (bool, error) {
	files, err := startupSourceBlobs(ctx, repo, prefix, candidate, slices.Sorted(maps.Keys(setup.SourceBlobs)))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return maps.Equal(files, setup.SourceBlobs), nil
}

// startupSourceBlobs reads Git identities for the cited regular files in one
// query. It does not read their contents or open any file from the checkout.
func startupSourceBlobs(
	ctx context.Context, repo, prefix, commit string, citations []string,
) (map[string]string, error) {
	if !verify.IsCommitID(commit) || len(citations) == 0 {
		return nil, errors.New("service startup requires an exact commit and cited files")
	}
	treePaths := make([]string, len(citations))
	for i, name := range citations {
		if !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\\\x00") {
			return nil, fmt.Errorf("invalid startup source %q", name)
		}
		treePaths[i] = path.Join(prefix, name)
	}
	args := append([]string{"--literal-pathspecs", "ls-tree", "-z", "--full-tree", commit, "--"}, treePaths...)
	raw, err := runGitRead(ctx, repo, args...)
	if err != nil {
		return nil, fmt.Errorf("read startup sources: %w", err)
	}
	entries, err := parseCommittedTreeEntries(raw, "")
	if err != nil {
		return nil, err
	}
	files := make(map[string]string, len(citations))
	for i, name := range citations {
		entry := entries[treePaths[i]]
		if entry.mode != "100644" && entry.mode != "100755" {
			return nil, fmt.Errorf("startup source %q is not a regular file at %s: %w", name, commit, fs.ErrNotExist)
		}
		files[name] = entry.oid
	}
	return files, nil
}

// approve moves the reviewed version to Approved. The control plane checks
// that targetID is still the current Build target while holding its write lock.
func (record *serviceStartupRecord) approve(targetID, versionID string) error {
	pending := record.Pending
	if pending == nil || pending.TargetID != targetID || pending.Setup.ID != versionID {
		return errStartupReviewChanged
	}
	record.Approved = pending
	record.Pending = nil
	return nil
}

// validate checks the project decision before it is stored or consumed.
func (record serviceStartupRecord) validate() error {
	if record.Pending != nil {
		if record.Pending.TargetID == "" {
			return errors.New("pending service startup requires a Build target")
		}
		if err := record.Pending.Setup.Validate(); err != nil {
			return err
		}
	}
	if record.Approved != nil {
		if record.Approved.TargetID == "" {
			return errors.New("approved service startup requires its review target")
		}
		return record.Approved.Setup.Validate()
	}
	return nil
}

// loadServiceStartup reads the project's decision while the caller holds the
// card lock. A project can have neither a pending setup nor an approval yet.
func (s *cardStore) loadServiceStartup() (serviceStartupRecord, error) {
	state, err := s.loadProjectBuilds()
	return state.Startup, err
}

// saveServiceStartup publishes one complete project decision. The caller
// holds the card write lock through comparison and publication.
func (s *cardStore) saveServiceStartup(record serviceStartupRecord) error {
	state, err := s.loadProjectBuilds()
	if err != nil {
		return err
	}
	state.Startup = record
	return s.saveProjectBuilds(state)
}
