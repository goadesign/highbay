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
	"time"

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
		Approved *startupApproval `json:"approved,omitempty"`
	}

	// startupProposal ties one version to the accepted Build target for which
	// the Tester prepared it. It cannot be approved from a stale Build view.
	startupProposal struct {
		// TargetID names the accepted Build target that offered the review.
		TargetID string `json:"target_id"`
		// Setup holds the pinned sources and proposed service inputs.
		Setup verify.ServiceStartup `json:"setup"`
		// DevelopmentSources records the named references found in each cited blob.
		DevelopmentSources map[string][]string `json:"development_sources,omitempty"`
	}

	// startupApproval records the exact proposal and when the owner approved it.
	startupApproval struct {
		startupProposal
		// ApprovedAt stays fixed when the same version is read or used again.
		ApprovedAt time.Time `json:"approved_at"`
	}

	// serviceStartupInputs identifies the project commands and source commit
	// that a proposal or run must match.
	serviceStartupInputs struct {
		targetID        string
		repo            string
		prefix          string
		sourceCommit    string
		candidateCommit string
		commands        map[string]string
		binaries        map[string]string
	}

	// verificationReadiness decides whether the accepted target can proceed
	// with its suite and then whether the project-owned commands need review.
	verificationReadiness struct {
		inputs          serviceStartupInputs
		approved        *startupApproval
		pending         *startupProposal
		runtimeUpdate   *verify.SuiteRuntimeUpdate
		requiresRebuild bool
	}
)

var (
	// errStartupReviewChanged tells the person to reopen the current review.
	errStartupReviewChanged = errors.New("The launch setup changed. Open the current setup before approving it.")
	// errStartupReviewNeeded holds automatic verification until the project
	// has approved the exact commands and cited files this run would use.
	errStartupReviewNeeded = errors.New("Review service startup before running verification.")
	// errInvalidStartupSetup distinguishes input validation from failed reads.
	errInvalidStartupSetup = errors.New("invalid launch setup")
)

// prepareServiceStartup resolves citations from the Tester's committed source.
// The caller rechecks the Build target before publishing the prepared proposal.
func prepareServiceStartup(
	ctx context.Context, inputs serviceStartupInputs, launch suite.LaunchSetup,
) (startupProposal, error) {
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	citations, err := launch.SourceFiles()
	if err != nil {
		return startupProposal{}, fmt.Errorf("%w: %w", errInvalidStartupSetup, err)
	}
	files, err := startupSourceBlobs(ctx, inputs.repo, inputs.prefix, inputs.sourceCommit, citations)
	if err != nil {
		return startupProposal{}, err
	}
	setup := verify.ServiceStartup{
		ID: verifyrun.NewRunID(), SourceCommit: inputs.sourceCommit, SourceBlobs: files,
		Commands: inputs.commands, Launch: launch,
	}
	if err := setup.Validate(); err != nil {
		return startupProposal{}, fmt.Errorf("%w: %w", errInvalidStartupSetup, err)
	}
	sources, err := readStartupDevelopmentSources(ctx, inputs.repo, files, startupDevelopmentClaims(launch))
	if err != nil {
		return startupProposal{}, err
	}
	return startupProposal{TargetID: inputs.targetID, Setup: setup, DevelopmentSources: sources}, nil
}

// runReadiness refuses a target that needs a rebuild before asking the owner
// to review its startup. Both Verify and Try it live use this decision.
func (c *ControlPlane) runReadiness(
	ctx context.Context, workspace string, build buildFile, candidate string,
) (verificationReadiness, error) {
	if build.Number == 0 || c.storedEvaluator() {
		return verificationReadiness{}, nil
	}
	c.mu.RLock()
	record, err := c.cards.loadServiceStartup()
	c.mu.RUnlock()
	if err != nil {
		return verificationReadiness{}, err
	}
	ready, err := c.verificationReadinessAt(ctx, workspace, build, candidate, record)
	if err != nil {
		return ready, err
	}
	if ready.requiresRebuild {
		return ready, errSuiteRebuildRequired
	}
	if len(ready.inputs.commands) != 0 && ready.approved == nil {
		return ready, errStartupReviewNeeded
	}
	return ready, nil
}

// bind pins the startup approval checked by runReadiness to the run's plan.
// The caller rechecks the selected approval under its acceptance lock.
func (ready verificationReadiness) bind(plan *verify.Plan) {
	if ready.approved == nil {
		return
	}
	plan.CandidateRepo = ready.inputs.repo
	plan.CandidateModule = cleanPrefixDir(ready.inputs.prefix)
	plan.Binaries = ready.inputs.binaries
	plan.Startup = &ready.approved.Setup
}

// verificationReadinessAt reads the suite version, published command
// inventory, and candidate source. The Tester, owner and run admission
// all use this decision.
func (c *ControlPlane) verificationReadinessAt(
	ctx context.Context, workspace string, build buildFile, candidate string, record serviceStartupRecord,
) (verificationReadiness, error) {
	var ready verificationReadiness
	if build.Number == 0 || c.storedEvaluator() {
		return ready, nil
	}
	ctx, cancel := context.WithTimeout(ctx, layoutReadTimeout)
	defer cancel()
	repo, prefix, err := resolveStarterRepo(ctx, workspace)
	if errors.Is(err, errNoRepository) {
		return ready, &layoutRefusal{reason: refusedNoRepository, folder: workspace}
	}
	if err != nil {
		return ready, err
	}
	acceptedTests := build.writtenSuiteCommit()
	suiteCommit := acceptedTests
	if suiteCommit == "" {
		suiteCommit = build.testsBaseCommit()
	}
	ready.runtimeUpdate, err = c.suiteRuntimeUpdateAt(ctx, repo, prefix, suiteCommit)
	if err != nil {
		// The version read needs a real commit. Report a lost accepted tip
		// with the same recovery step as the test plan's layout check.
		if acceptedTests != "" {
			found, probeErr := commitExists(ctx, repo, acceptedTests)
			if probeErr == nil && !found {
				return ready, &layoutRefusal{reason: refusedMissingTests, commit: acceptedTests, actor: testWriterActs}
			}
		}
		return ready, err
	}
	ready.requiresRebuild = ready.runtimeUpdate != nil && build.existingSuiteCommit() != ""
	if ready.requiresRebuild {
		return ready, nil
	}
	base := build.CurrentBaseCommit()
	_, inventory, err := readStudioImportInventory(ctx, repo, prefix, base)
	if err != nil {
		return ready, err
	}
	commands := make(map[string]string)
	for key, service := range inventory {
		if service.Composition == importguard.ProjectComposition {
			commands[key] = service.Command
		}
	}
	if len(commands) == 0 {
		return ready, nil
	}
	if candidate == "" {
		candidate = base
	}
	ready.inputs = serviceStartupInputs{
		repo: repo, prefix: prefix, sourceCommit: base, candidateCommit: candidate,
		commands: commands, binaries: serviceBinaries(inventory),
	}
	if target := build.newestAcceptedTarget(); target != nil {
		ready.inputs.targetID = target.ID
	}
	if record.Approved != nil {
		approved, err := ready.inputs.matches(ctx, &record.Approved.startupProposal)
		if err != nil {
			return ready, err
		}
		if approved {
			ready.approved = record.Approved
		}
	}
	if record.Pending == nil || record.Pending.TargetID != ready.inputs.targetID {
		return ready, nil
	}
	pending, err := ready.inputs.matches(ctx, record.Pending)
	if pending {
		ready.pending = record.Pending
	}
	return ready, err
}

// matches checks which commands and files the person would be approving.
// A different commit is compatible when all of those inputs match.
func (inputs serviceStartupInputs) matches(ctx context.Context, proposal *startupProposal) (bool, error) {
	if proposal == nil || !maps.Equal(inputs.commands, proposal.Setup.Commands) {
		return false, nil
	}
	if _, missing := uncitedDevelopmentVariable(startupDevelopmentClaims(proposal.Setup.Launch), proposal.DevelopmentSources); missing {
		return false, nil
	}
	return startupSourcesCurrent(ctx, inputs.repo, inputs.prefix, inputs.candidateCommit, proposal.Setup)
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
	if req.Plan.Tests == verify.TestsEvaluator {
		return true
	}
	approved := b.startup.Approved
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
		return nil, fmt.Errorf("%w: service startup requires an exact commit and cited files", errInvalidStartupSetup)
	}
	treePaths := make([]string, len(citations))
	for i, name := range citations {
		if !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\\\x00") {
			return nil, fmt.Errorf("%w: invalid startup source %q", errInvalidStartupSetup, name)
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
func (record *serviceStartupRecord) approve(targetID, versionID string, approvedAt time.Time) error {
	pending := record.Pending
	if pending == nil || pending.TargetID != targetID || pending.Setup.ID != versionID {
		return errStartupReviewChanged
	}
	record.Approved = &startupApproval{startupProposal: *pending, ApprovedAt: approvedAt}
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
		if record.Approved.ApprovedAt.IsZero() {
			return errors.New("approved service startup requires an approval time")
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
