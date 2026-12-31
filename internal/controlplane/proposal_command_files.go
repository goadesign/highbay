// This file reads the committed command files that a proposal would adopt.
package controlplane

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"path"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/testwriter"
	"go.opentelemetry.io/otel/codes"
)

// proposalCommandScope identifies the exact committed module and project command.
// start and proposed are the commits where its request started and, for an
// earlier request, was proposed.
type proposalCommandScope struct {
	commit   string
	start    string
	proposed string
	request  changeRevision
	program  designeval.AdoptedProgram
	location importguard.ServiceLocation
	target   adoptionTarget
}

// proposalCommandFilePageSize bounds the file names one browser read renders.
const proposalCommandFilePageSize = 12

// ListProposalCommandFiles pages regular files in a current proposal's adopted
// command. The saved scope, not the working tree, owns the list.
func (c *ControlPlane) ListProposalCommandFiles(
	ctx context.Context, p *genhighbay.ListProposalCommandFilesPayload,
) (*genhighbay.ProposalCommandFiles, error) {
	work, span := c.tracer("highbay/controlplane").Start(ctx, "highbay.controlplane.list_proposal_command_files")
	defer span.End()
	work, cancel := context.WithTimeout(work, layoutReadTimeout)
	defer cancel()
	c.initGate.RLock()
	defer c.initGate.RUnlock()
	scope, err := c.currentProposalCommand(work, p.ChangeID, p.RequestRevision, p.ServiceKey)
	if err != nil {
		return nil, err
	}
	cursorKey := p.ChangeID + "/" + p.RequestRevision + "/" + p.ServiceKey + "/" + scope.commit
	var offset int64
	if p.Cursor != nil {
		key, next, err := decodeCursor(*p.Cursor)
		if err != nil || key != cursorKey || next == 0 {
			return nil, genhighbay.MakeUnprocessable(errors.New("select the next page of this service's command files at the current proposal revision"))
		}
		offset = next
	}
	repo, prefix, generated, err := c.proposalCommandRepository(work, scope)
	if err != nil {
		if expectedRequestRefusal(err) {
			return nil, err
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, "locate the proposed program's repository")
		return nil, genhighbay.MakeUnavailable(errors.New("the proposal's command files could not be read from its repository"))
	}
	paths, err := listCommittedProposalCommandFiles(work, repo, prefix, scope.commit, scope.location, generated)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "list committed command files")
		return nil, genhighbay.MakeUnavailable(errors.New("the committed command directory could not be listed"))
	}
	if offset > 0 && offset >= int64(len(paths)) {
		return nil, genhighbay.MakeUnprocessable(errors.New("the cursor is past this proposal's command files"))
	}
	end := min(int(offset)+proposalCommandFilePageSize, len(paths))
	page := &genhighbay.ProposalCommandFiles{
		Commit: genhighbay.RepositoryCommit(scope.commit), Paths: paths[offset:end],
	}
	if end < len(paths) {
		page.NextCursor = new(encodeCursor(cursorKey, int64(end)))
	}
	if err := c.recheckProposalCommand(work, p.ChangeID, p.RequestRevision, p.ServiceKey, scope); err != nil {
		return nil, err
	}
	return page, nil
}

// listCommittedProposalCommandFiles gives refresh and the browser the same
// committed file set without opening blobs or traversing sibling directories.
func listCommittedProposalCommandFiles(
	ctx context.Context, repo, prefix, commit string, location importguard.ServiceLocation, generated []string,
) ([]string, error) {
	tree := commit
	if dir := path.Join(prefix, location.Command); dir != "." && dir != "" {
		tree += ":" + dir
	}
	listing, err := runGitRead(ctx, repo, "ls-tree", "-z", "--full-tree", tree)
	if err != nil {
		return nil, err
	}
	entries, err := parseCommittedTreeEntries(listing, "")
	if err != nil {
		return nil, err
	}
	paths := make([]string, 0, len(entries))
	for name, entry := range entries {
		file := path.Join(location.Command, name)
		if entry.regular() && proposalCommandFile(location, file, generated) {
			paths = append(paths, file)
		}
	}
	slices.Sort(paths)
	return paths, nil
}

// GetProposalCommandFile reads one regular existing file from the immutable
// commit and module of the owner's current proposal.
func (c *ControlPlane) GetProposalCommandFile(
	ctx context.Context, p *genhighbay.GetProposalCommandFilePayload,
) (*genhighbay.CheckedFileSource, error) {
	c.initGate.RLock()
	defer c.initGate.RUnlock()
	scope, err := c.currentProposalCommand(ctx, p.ChangeID, p.RequestRevision, p.ServiceKey)
	if err != nil {
		return nil, err
	}
	if err := validateCheckedFilePath(p.Path); err != nil {
		return nil, err
	}
	return c.readCheckedSource(ctx, func(work context.Context) (*genhighbay.CheckedFileSource, error) {
		repo, prefix, generated, err := c.proposalCommandRepository(work, scope)
		if err != nil {
			return nil, err
		}
		if !proposalCommandFile(scope.location, p.Path, generated) {
			return nil, genhighbay.MakeNotFound(errors.New("the path is outside this proposal's command files"))
		}
		leaf, found, err := readCommittedLeaf(work, repo, scope.commit, path.Join(prefix, p.Path))
		if err != nil {
			return nil, err
		}
		if !found || !leaf.regular() {
			return nil, genhighbay.MakeNotFound(errors.New("the proposal's commit has no regular command file at this path"))
		}
		result, err := checkedSourceContent(work, repo, genhighbay.RepositoryCommit(scope.commit), p.Path, leaf)
		if err != nil {
			return nil, err
		}
		if err := c.recheckProposalCommand(work, p.ChangeID, p.RequestRevision, p.ServiceKey, scope); err != nil {
			return nil, err
		}
		return result, nil
	})
}

// proposalCommandFile applies the same path membership to the count, list
// and source read, using the command and generated ownership of the Build.
func proposalCommandFile(location importguard.ServiceLocation, name string, generated []string) bool {
	if !fs.ValidPath(name) || !testwriter.ProjectCommandFile(location, name) {
		return false
	}
	_, generatedFile := slices.BinarySearch(generated, name)
	return !generatedFile && testwriter.IsSliceWritablePath(location, name, nil)
}

// currentProposalCommand authorizes the owner and selects the current proposal
// before opening its evidence or accessing the project repository.
func (c *ControlPlane) currentProposalCommand(
	ctx context.Context, changeID, revision, serviceKey string,
) (proposalCommandScope, error) {
	owner, ok := PrincipalFromContext(ctx)
	if !ok || owner.Kind != CallerUser || owner.ID != c.team.Owner {
		return proposalCommandScope{}, genhighbay.MakeForbidden(errors.New("only the project owner can read proposal command files"))
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	record, err := c.ownedCardWorkflow(owner.ID, changeID)
	if err != nil {
		return proposalCommandScope{}, err
	}
	selected, err := studioRevisionAt(&record, &revision)
	if err != nil {
		return proposalCommandScope{}, err
	}
	if !selected.isLatest || selected.subjectKind != "proposal" {
		return proposalCommandScope{}, genhighbay.MakeConflict(errors.New("the proposal changed; reopen it before reading command files"))
	}
	workflow, err := record.revisionWorkflow(selected.revision)
	if err != nil {
		return proposalCommandScope{}, err
	}
	if workflow == nil || workflow.Services == nil || selected.revision.madeFrom == nil {
		return proposalCommandScope{}, genhighbay.MakeNotFound(errors.New("this proposal does not adopt an existing command"))
	}
	services := workflow.Services
	program, found := services.AdoptedPrograms[serviceKey]
	if !found {
		return proposalCommandScope{}, genhighbay.MakeNotFound(errors.New("this service does not adopt an existing command in the proposal"))
	}
	grants, err := c.revisionProgramGrants(owner.ID, selected.revision, services)
	if err != nil {
		return proposalCommandScope{}, changedCommandScope(err)
	}
	grant, granted := grants[serviceKey]
	if !granted {
		return proposalCommandScope{}, genhighbay.MakeConflict(errors.New("this program's change has already merged; read it in the project"))
	}
	if grant.request.ChangeID == changeID {
		grant.request.RequestRevision = revision
	}
	return proposalCommandScope{
		commit: selected.revision.madeFrom.projectCommit(), start: grant.start, proposed: grant.proposed, request: grant.request, program: program,
		location: grant.location, target: grant.target,
	}, nil
}

// changedCommandScope tells the owner to reopen a proposal whose program choice
// no longer applies. A failed read keeps its own error.
func changedCommandScope(err error) error {
	if err != nil && expectedRequestRefusal(err) {
		return genhighbay.MakeConflict(errors.New("the proposal's command scope changed; reopen the proposal"))
	}
	return err
}

// revisionProgramGrants binds a saved proposal's programs for the review view,
// for Agree and for file reads. It leaves out a program whose earlier request
// has merged since, because the project already contains that change. The
// caller holds the card read lock, and checks the grants' histories after
// releasing it.
func (c *ControlPlane) revisionProgramGrants(
	owner string, revision storedRevision, services *designeval.ServiceInputs,
) (map[string]proposalProgramGrant, error) {
	changeID := revision.card.ChangeID
	brief, found, err := c.cards.loadBrief(changeID)
	if err != nil {
		return nil, err
	}
	if !found || brief.Owner != owner {
		return nil, genhighbay.MakeNotFound(errors.New("this change's saved brief is unavailable"))
	}
	if revision.madeFrom == nil {
		return nil, genhighbay.MakeConflict(errors.New("the proposal's committed design input is unavailable; refresh the proposal"))
	}
	plan := proposalProgramLayout{
		commit: revision.madeFrom.projectCommit(), locations: services.Locations,
		newCode: services.NewServiceCode, programs: services.AdoptedPrograms,
	}
	earlier, err := c.earlierProposalPrograms(brief.Owner, revision.card.BasedOn)
	if err != nil {
		return nil, err
	}
	return c.bindProgramsInRevision(brief, plan, earlier)
}

// bindProgramsInRevision applies the evaluated command rules after removing
// programs which an earlier request already landed in the project.
func (c *ControlPlane) bindProgramsInRevision(
	brief briefRecord, plan proposalProgramLayout, earlier earlierPrograms,
) (map[string]proposalProgramGrant, error) {
	plan.programs, plan.newCode = maps.Clone(plan.programs), slices.Clone(plan.newCode)
	for key, grant := range earlier.merged {
		if grant.location == plan.locations[key] && grant.modulePrefix == plan.programs[key].ModulePrefix {
			delete(plan.programs, key)
			plan.newCode = slices.DeleteFunc(plan.newCode, func(service string) bool { return service == key })
		}
	}
	return c.bindProposalPrograms(brief, earlier.pending, plan)
}

// proposalCommandRepository refuses a program granted on an unrelated history
// or in a different module, even if its Git repository contains the same
// commit. The caller holds initGate read-locked.
func (c *ControlPlane) proposalCommandRepository(
	ctx context.Context, scope proposalCommandScope,
) (repo, prefix string, generated []string, err error) {
	related, err := c.programOnOneHistory(ctx, scope.target, scope.start, scope.proposed, scope.commit)
	if err == nil && !related {
		err = unrelatedProgramHistory()
	}
	if err != nil {
		return "", "", nil, changedCommandScope(err)
	}
	var target *adoptionTarget
	if scope.target.Directory != "" {
		target = &scope.target
	}
	repo, prefix, err = c.resolveRevisionRepository(ctx, target, scope.commit)
	if err != nil {
		return "", "", nil, err
	}
	if prefix != scope.program.ModulePrefix {
		return "", "", nil, genhighbay.MakeConflict(errors.New("the proposal used a different repository module; reopen it before reading command files"))
	}
	generated, err = testwriter.SliceHighbayGeneratedFiles(ctx, repo, prefix, scope.commit, scope.location)
	return repo, prefix, generated, err
}

// recheckProposalCommand refuses a file read that outlasts its current proposal.
func (c *ControlPlane) recheckProposalCommand(
	ctx context.Context, changeID, revision, serviceKey string, before proposalCommandScope,
) error {
	current, err := c.currentProposalCommand(ctx, changeID, revision, serviceKey)
	if err != nil {
		return err
	}
	if current != before {
		return genhighbay.MakeConflict(errors.New("the proposal's command scope changed; reopen the proposal"))
	}
	return nil
}
