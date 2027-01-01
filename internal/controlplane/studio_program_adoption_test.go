// This journey checks that one saved request can adopt a plain Go command.
package controlplane

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/importguard"
	"github.com/goadesign/highbay/internal/testchange"
	"github.com/goadesign/highbay/internal/testmodule"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestProposalProgramSelectionRefusesFreeCommand exercises publication when
// Discover selected an existing main and the draft reserves a new command.
func TestProposalProgramSelectionRefusesFreeCommand(t *testing.T) {
	const commit = "0123456789012345678901234567890123456789"
	brief := briefRecord{
		ChangeID: "change-ping",
		Delivery: queuedRepositoryDelivery(commit,
			genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "cmd/ping"})),
	}
	snapshot := refreshedSnapshot{
		madeFrom: &madeFromSnapshot{Start: madeFromStart{ProjectCommit: commit}},
		systemEval: &designeval.SystemEvaluation{
			ServiceLocations: map[string]importguard.ServiceLocation{
				"alpha": {Implementation: "services/alpha", Command: "cmd/new-ping"},
			},
			NewServiceCode: []string{"alpha"},
		},
	}
	assertRefusalSays(t, bindDraftPrograms(new(ControlPlane), brief, nil, snapshot), "unprocessable", "cmd/ping")
}

// TestProposalProgramsKeepEarlierSelections checks that two saved requests can
// place their own programs and that the owner can read only the chosen service.
func TestProposalProgramsKeepEarlierSelections(t *testing.T) {
	repo := realTempDir(t)
	files := map[string]string{"go.mod": "module example.com/programs\n\ngo 1.27\n"}
	for _, key := range []string{"alpha", "beta"} {
		command := "cmd/" + key
		files[command+"/main.go"] = "package main\n\nfunc main() {}\n"
		for i := range proposalCommandFilePageSize {
			files[fmt.Sprintf("%s/source%02d.go", command, i)] = "package main\n"
		}
	}
	writeWorkspaceFiles(t, repo, files)
	require.NoError(t, initCommittedFixtureGit(repo))
	commit := genhighbay.RepositoryCommit(productionBuildGit(t, repo, "rev-parse", "HEAD"))
	team := testTeamBinding()
	cp := newControlPlane(t, Options{CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team})

	alphaSelection := genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "cmd/alpha"})
	betaSelection := genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "cmd/beta"})
	alpha := importguard.ServiceLocation{
		Command: "cmd/alpha", Implementation: "services/alpha", Composition: importguard.ProjectComposition,
	}
	beta := importguard.ServiceLocation{
		Command: "cmd/beta", Implementation: "services/beta", Composition: importguard.ProjectComposition,
	}
	program := designeval.AdoptedProgram{FileCount: proposalCommandFilePageSize + 1}
	first := &designeval.SystemEvaluation{
		ServiceLocations: map[string]importguard.ServiceLocation{"alpha": alpha},
		NewServiceCode:   []string{"alpha"},
		AdoptedPrograms:  map[string]designeval.AdoptedProgram{"alpha": program},
	}
	earlier := saveProgramProposalFixture(t, cp, "chg-first-program", commit, alphaSelection, first, nil)
	basis := []*genhighbay.ChangeRevision{{ChangeID: earlier.ChangeID, RequestRevision: earlier.RequestRevision}}
	both := &designeval.SystemEvaluation{
		ServiceLocations: map[string]importguard.ServiceLocation{"alpha": alpha, "beta": beta},
		NewServiceCode:   []string{"alpha", "beta"},
		AdoptedPrograms:  map[string]designeval.AdoptedProgram{"alpha": program, "beta": program},
	}
	added := &designeval.SystemEvaluation{
		ServiceLocations: both.ServiceLocations,
		NewServiceCode:   both.NewServiceCode,
		AdoptedPrograms:  first.AdoptedPrograms,
	}
	addNew := genhighbay.NewAdoptionServiceNewService(&genhighbay.NewService{})
	t.Run("proposal refresh checks an added program against its earlier request", func(t *testing.T) {
		later := saveProgramProposalFixture(t, cp, "chg-refresh-programs", commit, betaSelection, &designeval.SystemEvaluation{
			ServiceLocations: map[string]importguard.ServiceLocation{"beta": beta},
			NewServiceCode:   []string{"beta"},
			AdoptedPrograms:  map[string]designeval.AdoptedProgram{"beta": program},
		}, nil)
		record := loadMetadataRecord(t, cp, later.ChangeID)
		refs := changeRevisions(basis)
		selected := proposalPredecessors{basis: refs, selected: refs, added: true}
		cp.mu.RLock()
		grants, err := cp.proposalRefreshPrograms(record, selected)
		cp.mu.RUnlock()
		require.NoError(t, err)
		assert.Empty(t, grants.refusal)
		require.Len(t, grants.grants, 2)
		assert.Equal(t, refs[0], grants.grants["alpha"].request)
		assert.Equal(t, beta.Command, grants.grants["beta"].location.Command)
		require.NoError(t, cp.checkProgramHistories(t.Context(), grants.grants, string(commit)))

		changedAlpha := alpha
		changedAlpha.Command = "cmd/alternate"
		changed := *both
		changed.ServiceLocations = map[string]importguard.ServiceLocation{"alpha": changedAlpha, "beta": beta}
		brief := briefRecord{Owner: team.Owner, Delivery: queuedRepositoryDelivery(commit, betaSelection)}
		candidate := refreshedSnapshot{madeFrom: record.latest().madeFrom, systemEval: &changed}
		assertRefusalSays(t, bindDraftPrograms(cp, brief, basis, candidate), "unprocessable", "restore the service alpha and its selected command cmd/alpha")

		old, found, err := cp.cards.loadBrief(earlier.ChangeID)
		require.NoError(t, err)
		require.True(t, found)
		t.Cleanup(func() { require.NoError(t, cp.cards.replaceBriefManifest(old)) })
		altered := old
		delivery := *old.Delivery
		delivery.Service = new(genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: "cmd/alternate"}))
		altered.Delivery = &delivery
		require.NoError(t, cp.cards.replaceBriefManifest(altered))
		cp.mu.RLock()
		invalid, err := cp.proposalRefreshPrograms(record, selected)
		cp.mu.RUnlock()
		require.NoError(t, err)
		assert.Equal(t, earlier.ChangeID, invalid.request)
		assertRefusalSays(t, grants.admit(invalid), "unprocessable", "review its existing program before updating this proposal")
		assert.Empty(t, loadMetadataRecord(t, cp, later.ChangeID).designUpdates)
	})
	for _, tc := range []struct {
		name      string
		selection genhighbay.AdoptionService
		layout    *designeval.SystemEvaluation
	}{
		{"new service keeps the earlier program", addNew, added},
		{"no current selection keeps the earlier program", genhighbay.AdoptionService{}, added},
		{"another selection has its own service", betaSelection, both},
		{"an explicit follow-up keeps the original service", alphaSelection, first},
	} {
		t.Run(tc.name, func(t *testing.T) {
			brief := briefRecord{Owner: team.Owner, Delivery: queuedRepositoryDelivery(commit, tc.selection)}
			snapshot := refreshedSnapshot{
				madeFrom: &madeFromSnapshot{Start: madeFromStart{ProjectCommit: string(commit)}}, systemEval: tc.layout,
			}
			require.NoError(t, bindDraftPrograms(cp, brief, basis, snapshot))
		})
	}
	t.Run("new service cannot adopt an unselected second program", func(t *testing.T) {
		brief := briefRecord{Owner: team.Owner, Delivery: queuedRepositoryDelivery(commit, addNew)}
		snapshot := refreshedSnapshot{
			madeFrom: &madeFromSnapshot{Start: madeFromStart{ProjectCommit: string(commit)}}, systemEval: both,
		}
		assertRefusalSays(t, bindDraftPrograms(cp, brief, basis, snapshot), "unprocessable", "Name a free commandPackage")
	})
	t.Run("a serving repository with no selection gives an available next step", func(t *testing.T) {
		brief := briefRecord{Owner: team.Owner, Delivery: queuedRepositoryDelivery(commit, genhighbay.AdoptionService{})}
		snapshot := refreshedSnapshot{
			madeFrom: &madeFromSnapshot{Start: madeFromStart{ProjectCommit: string(commit)}}, systemEval: both,
		}
		assertRefusalSays(t, bindDraftPrograms(cp, brief, basis, snapshot), "unprocessable", "Use an already linked service")
	})
	t.Run("an unavailable earlier revision supplies no selection", func(t *testing.T) {
		brief := briefRecord{Owner: team.Owner, Delivery: queuedRepositoryDelivery(commit, addNew)}
		snapshot := refreshedSnapshot{
			madeFrom: &madeFromSnapshot{Start: madeFromStart{ProjectCommit: string(commit)}}, systemEval: added,
		}
		stale := []*genhighbay.ChangeRevision{{
			ChangeID: earlier.ChangeID, RequestRevision: strings.Repeat("0", 64),
		}}
		assertServiceError(t, bindDraftPrograms(cp, brief, stale, snapshot), "unprocessable")
	})
	t.Run("the earlier service key keeps its placement", func(t *testing.T) {
		brief := briefRecord{Owner: team.Owner, Delivery: queuedRepositoryDelivery(commit, alphaSelection)}
		changed := &designeval.SystemEvaluation{
			ServiceLocations: map[string]importguard.ServiceLocation{"renamed": alpha},
			NewServiceCode:   []string{"renamed"},
			AdoptedPrograms:  map[string]designeval.AdoptedProgram{"renamed": program},
		}
		snapshot := refreshedSnapshot{
			madeFrom: &madeFromSnapshot{Start: madeFromStart{ProjectCommit: string(commit)}}, systemEval: changed,
		}
		assertRefusalSays(t, bindDraftPrograms(cp, brief, basis, snapshot), "unprocessable", "restore the service alpha")
	})

	later := saveProgramProposalFixture(t, cp, "chg-second-program", commit, betaSelection, both, basis)
	assertRefusalSays(t, cp.checkRevisedProposalBrief(architectureBriefWork{}, team.Owner, later.ChangeID, basis, refreshedSnapshot{
		madeFrom: &madeFromSnapshot{Start: madeFromStart{ProjectCommit: string(commit)}}, systemEval: both,
	}, nil), "conflict", "changed while the proposal was checked")
	user := asCaller(team.Owner, CallerUser)
	alphaList := &genhighbay.ListProposalCommandFilesPayload{
		ChangeID: later.ChangeID, RequestRevision: later.RequestRevision, ServiceKey: "alpha",
	}
	betaList := *alphaList
	betaList.ServiceKey = "beta"
	for _, list := range []*genhighbay.ListProposalCommandFilesPayload{alphaList, &betaList} {
		page, err := cp.ListProposalCommandFiles(user, list)
		require.NoError(t, err)
		require.Len(t, page.Paths, proposalCommandFilePageSize)
		assert.Contains(t, page.Paths, "cmd/"+list.ServiceKey+"/main.go")
		require.NotNil(t, page.NextCursor)
		list.Cursor = page.NextCursor
		second, err := cp.ListProposalCommandFiles(user, list)
		require.NoError(t, err)
		assert.Equal(t, []string{"cmd/" + list.ServiceKey + "/source11.go"}, second.Paths)
	}
	betaList.Cursor = alphaList.Cursor
	_, err := cp.ListProposalCommandFiles(user, &betaList)
	assertServiceError(t, err, "unprocessable")
	file := &genhighbay.GetProposalCommandFilePayload{
		ChangeID: later.ChangeID, RequestRevision: later.RequestRevision, ServiceKey: "alpha", Path: "cmd/beta/main.go",
	}
	_, err = cp.GetProposalCommandFile(user, file)
	assertServiceError(t, err, "not_found")
	file.Path = "cmd/alpha/main.go"
	source, err := cp.GetProposalCommandFile(user, file)
	require.NoError(t, err)
	assert.Equal(t, commit, source.Commit)

	snapshot, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{ChangeID: &later.ChangeID})
	require.NoError(t, err)
	require.Len(t, snapshot.NewServiceCode, 2)
	for _, placement := range snapshot.NewServiceCode {
		assert.Equal(t, &program.FileCount, placement.AdoptedCommandFileCount)
	}

	// The page, the workspace and Agree must agree on whether a program can
	// be reviewed. Merging the earlier request settles its program.
	review := func() (programs []string, blocker, request string) {
		t.Helper()
		page, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{ChangeID: &later.ChangeID})
		require.NoError(t, err)
		for _, placement := range page.NewServiceCode {
			programs = append(programs, placement.ServiceKey)
		}
		for _, item := range page.Agreement.Blockers {
			if item.Kind == "existing_program" {
				blocker, request = item.Message, *item.TargetKey
			}
		}
		return programs, blocker, request
	}
	agree := func() error {
		_, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
			ChangeID: later.ChangeID, RequestRevision: later.RequestRevision,
			Answers: map[string]string{}, Examples: later.Examples,
		})
		return err
	}
	// Only an agreement can be set aside. This proposal uses its program.
	record := loadMetadataRecord(t, cp, earlier.ChangeID)
	record.card.Status = StatusConfirmed
	record.card.RequestRevision, err = computeCanonicalRevision(record.card, record.owner, record.designCommit)
	require.NoError(t, err)
	saveMetadataRecord(t, cp, record)
	agreed := record.card
	later = saveProgramProposalFixture(t, cp, "chg-agreed-program", commit, betaSelection, both,
		[]*genhighbay.ChangeRevision{{ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision}})
	file.ChangeID, file.RequestRevision = later.ChangeID, later.RequestRevision
	reference := buildAgreement{ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision}
	require.NoError(t, cp.cards.saveProjectBuilds(projectBuilds{SetAside: []buildAgreement{reference}}))
	_, err = cp.GetProposalCommandFile(user, file)
	assertServiceError(t, err, "conflict")
	programs, blocker, chooser := review()
	assert.Empty(t, programs)
	assert.Equal(t, earlier.ChangeID, chooser)
	assert.Equal(t, "To change cmd/alpha, resume the request you set aside.", blocker)
	refusal := "To change the existing program cmd/alpha, resume “" + earlier.Summary + "”, which you set aside."
	before := loadChange(t, cp, later.ChangeID)
	assertRefusalSays(t, agree(), "unprocessable", refusal)
	assert.Equal(t, before, loadChange(t, cp, later.ChangeID), "a refused Agree saves nothing")
	request, err := cp.proposalRequest(t.Context(), nil, before, nil)
	require.NoError(t, err)
	assert.Empty(t, request.architectureChoice, "the Architect completes this design before the owner resumes the request")
	assert.Equal(t, "blocked", request.agreementState)

	// Only an exact set-aside agreement is offered for Resume. A design made
	// from another revision, or from no known request, gets no such advice.
	saved := before.latest()
	workflow, err := before.revisionWorkflow(saved)
	require.NoError(t, err)
	explain := func(based ...*genhighbay.ChangeRevision) agreementPrograms {
		t.Helper()
		design := saved
		card := *saved.card
		card.BasedOn = based
		design.card = &card
		programs, err := cp.withdrawnAgreementProgram(team.Owner, design, workflow.Services)
		require.NoError(t, err)
		return programs
	}
	revised := explain(&genhighbay.ChangeRevision{ChangeID: earlier.ChangeID, RequestRevision: strings.Repeat("0", 64)})
	assert.Equal(t, earlier.ChangeID, revised.request)
	assert.Contains(t, revised.refusal, "was revised after this design")
	assert.Contains(t, revised.pageRefusal, "was revised after this design")
	// Needs you lists the program only for a step the owner can take now.
	blocked := func(kinds ...string) *genhighbay.StudioAgreementReadiness {
		readiness := &genhighbay.StudioAgreementReadiness{State: "blocked"}
		for _, kind := range append(kinds, "existing_program") {
			readiness.Blockers = append(readiness.Blockers, &genhighbay.StudioAgreementBlocker{Kind: kind})
		}
		return readiness
	}
	setAside := agreementPrograms{refusal: refusal, ownerActs: true}
	assert.Equal(t, refusal, setAside.ownerStep(blocked()))
	assert.Equal(t, refusal, setAside.ownerStep(blocked("architecture_choice")))
	assert.Empty(t, setAside.ownerStep(blocked("diagnostic")), "the Architect repairs the design first")
	assert.Empty(t, revised.ownerStep(blocked()), "a revised request leaves the owner no step")
	assert.Equal(t, agreementPrograms{
		refusal: "This proposal changes an existing program that no current request chose.",
	}, explain())
	// This page links to the request that starts again from its own page.
	inherited, err := cp.unrelatedAgreementProgram(t.Context(), proposalProgramGrant{
		request: changeRevision{ChangeID: earlier.ChangeID}, start: strings.Repeat("b", 40), location: alpha,
	}, saved)
	require.NoError(t, err)
	assert.Contains(t, inherited.refusal, "the request that chose it, “"+earlier.Summary+"”, now starts from commit bbbbbbb on an unrelated branch.")
	assert.Contains(t, inherited.pageRefusal, "Open it, then start it again from a branch that contains this proposal's commit.")

	require.NoError(t, cp.RestoreSetAsideChange(user, &genhighbay.BuildAgreement{
		ChangeID: agreed.ChangeID, RequestRevision: agreed.RequestRevision,
	}))
	programs, blocker, _ = review()
	assert.Equal(t, []string{"alpha", "beta"}, programs)
	assert.Empty(t, blocker)

	saveLandingFixture(t, cp, commit, reference)
	programs, blocker, _ = review()
	assert.Equal(t, []string{"beta"}, programs, "the merged program needs no review")
	assert.Empty(t, blocker)
	_, err = cp.GetProposalCommandFile(user, file)
	assertRefusalSays(t, err, "conflict", "already merged")

	// Agree compares the choice it checked before taking the lock with the saved one.
	checked := agreementPrograms{grants: map[string]proposalProgramGrant{"alpha": {start: string(commit)}}}
	require.NoError(t, checked.admit(checked))
	assertRefusalSays(t, agreementPrograms{}.admit(checked), "conflict", "changed while Highbay checked it")
}

// TestProposalProgramsReviewLaterCommit checks that later requests review the
// current committed program while the original request keeps its own evidence.
func TestProposalProgramsReviewLaterCommit(t *testing.T) {
	repo := realTempDir(t)
	const command = "cmd/alpha"
	const mainPath = command + "/main.go"
	const helperPath = command + "/helper.go"
	const originalSource = "package main\n\nfunc main() {}\n"
	const laterSource = "package main\n\nfunc main() { announce() }\n"
	writeWorkspaceFiles(t, repo, map[string]string{
		"go.mod": "module example.com/programs\n\ngo 1.27\n",
		mainPath: originalSource,
	})
	require.NoError(t, initCommittedFixtureGit(repo))
	originalCommit := genhighbay.RepositoryCommit(productionBuildGit(t, repo, "rev-parse", "HEAD"))
	team := testTeamBinding()
	cp := newControlPlane(t, Options{CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace})
	selection := genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: command})
	evaluate := func(commit genhighbay.RepositoryCommit, command string) *designeval.SystemEvaluation {
		t.Helper()
		eval := &designeval.SystemEvaluation{
			ServicePackages: map[string]string{"alpha": "example.com/programs/gen/alpha"},
			ServiceSelections: map[string]designeval.ProjectServiceSelection{
				"alpha": {Implementation: "services/alpha", Command: command},
			},
		}
		require.NoError(t, cp.resolveProposalServices(t.Context(), repo, "", string(commit), "design", eval))
		return eval
	}
	original := saveProgramProposalFixture(t, cp, "chg-original-program", originalCommit, selection,
		evaluate(originalCommit, command), nil)
	firstRef := &genhighbay.ChangeRevision{ChangeID: original.ChangeID, RequestRevision: original.RequestRevision}
	writeWorkspaceFiles(t, repo, map[string]string{
		mainPath: laterSource, helperPath: "package main\n\nfunc announce() {}\n",
		"cmd/other/main.go": originalSource,
	})
	productionBuildGit(t, repo, "add", "--", mainPath, helperPath, "cmd/other/main.go")
	productionBuildGit(t, repo, "commit", "-m", "Extend the existing program")
	laterCommit := genhighbay.RepositoryCommit(productionBuildGit(t, repo, "rev-parse", "HEAD"))
	laterEval := evaluate(laterCommit, command)
	require.Empty(t, laterEval.Diagnostics)
	require.Equal(t, 2, laterEval.AdoptedPrograms["alpha"].FileCount)
	later := saveProgramProposalFixture(t, cp, "chg-later-selection", laterCommit, selection, laterEval, nil)
	laterRef := &genhighbay.ChangeRevision{ChangeID: later.ChangeID, RequestRevision: later.RequestRevision}
	brief := briefRecord{Owner: team.Owner}
	snapshot := refreshedSnapshot{
		madeFrom:   &madeFromSnapshot{Start: madeFromStart{ProjectCommit: string(laterCommit)}},
		systemEval: laterEval,
	}
	t.Run("keep an earlier selection", func(t *testing.T) {
		require.NoError(t, bindDraftPrograms(cp, brief, []*genhighbay.ChangeRevision{firstRef}, snapshot))
	})
	t.Run("keep both selections of the same service", func(t *testing.T) {
		require.NoError(t, bindDraftPrograms(cp, brief, []*genhighbay.ChangeRevision{firstRef, laterRef}, snapshot))
	})
	t.Run("every commit of a permission is on one line", func(t *testing.T) {
		first, later := string(originalCommit), string(laterCommit)
		other := productionBuildGit(t, repo, "commit-tree", first+"^{tree}", "-p", first, "-m", "Diverge")
		for _, tc := range []struct {
			name, start, proposed, used string
			want                        bool
		}{
			{"the project moved on", first, first, later, true},
			{"the owner started again later", later, first, later, true},
			{"the Start is on another branch", other, first, later, false},
			{"the earlier proposal is on another branch", first, other, later, false},
			{"the draft is on another branch", later, first, other, false},
		} {
			related, err := cp.programOnOneHistory(t.Context(), adoptionTarget{}, tc.start, tc.proposed, tc.used)
			require.NoError(t, err, tc.name)
			assert.Equal(t, tc.want, related, tc.name)
		}
		_, target, err := cp.inspectAdoption(t.Context())
		require.NoError(t, err)
		target.Inode++
		_, err = cp.programOnOneHistory(t.Context(), target, first, "", later)
		assertServiceError(t, err, "not_found")
	})
	t.Run("a selecting request keeps its Start commit during setup", func(t *testing.T) {
		selecting := briefRecord{Owner: team.Owner, Delivery: queuedRepositoryDelivery(originalCommit, selection)}
		assertRefusalSays(t, cp.checkLaterProposalCommit(t.Context(), *selecting.Delivery, architectureBriefWork{}, string(laterCommit)),
			"unprocessable", "used an older repository commit")
	})
	t.Run("refuse a different command for the same service", func(t *testing.T) {
		changed := snapshot
		changed.systemEval = evaluate(laterCommit, "cmd/other")
		assertRefusalSays(t, bindDraftPrograms(cp, brief, []*genhighbay.ChangeRevision{firstRef}, changed),
			"unprocessable", "restore the service alpha")
	})
	t.Run("refuse the inherited command without a main function", func(t *testing.T) {
		removedCommit := commitStudioDeletion(t, repo, string(laterCommit), "remove-alpha-entrypoint", mainPath)
		changed := refreshedSnapshot{
			madeFrom:   &madeFromSnapshot{Start: madeFromStart{ProjectCommit: removedCommit}},
			systemEval: evaluate(genhighbay.RepositoryCommit(removedCommit), command),
		}
		require.Len(t, changed.systemEval.Diagnostics, 1)
		assert.Equal(t, "missing_program_entrypoint", changed.systemEval.Diagnostics[0].Code)
		assertRefusalSays(t, bindDraftPrograms(cp, brief, []*genhighbay.ChangeRevision{firstRef}, changed),
			"unprocessable", "restore the service alpha")
	})
	combined := saveProgramProposalFixture(t, cp, "chg-combined-program", laterCommit, genhighbay.AdoptionService{},
		laterEval, []*genhighbay.ChangeRevision{firstRef, laterRef})
	user := asCaller(team.Owner, CallerUser)
	for _, tc := range []struct {
		card   *genhighbay.ChangeCard
		commit genhighbay.RepositoryCommit
		source string
		paths  []string
	}{
		{original, originalCommit, originalSource, []string{mainPath}},
		{combined, laterCommit, laterSource, []string{helperPath, mainPath}},
	} {
		t.Run(tc.card.ChangeID, func(t *testing.T) {
			view, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{ChangeID: &tc.card.ChangeID})
			require.NoError(t, err)
			require.Len(t, view.NewServiceCode, 1)
			placement := view.NewServiceCode[0]
			assert.Equal(t, new(command), placement.CommandDir)
			assert.Equal(t, new(len(tc.paths)), placement.AdoptedCommandFileCount)
			page, err := cp.ListProposalCommandFiles(user, &genhighbay.ListProposalCommandFilesPayload{
				ChangeID: tc.card.ChangeID, RequestRevision: tc.card.RequestRevision, ServiceKey: "alpha",
			})
			require.NoError(t, err)
			assert.Equal(t, tc.commit, page.Commit)
			assert.Equal(t, tc.paths, page.Paths)
			file, err := cp.GetProposalCommandFile(user, &genhighbay.GetProposalCommandFilePayload{
				ChangeID: tc.card.ChangeID, RequestRevision: tc.card.RequestRevision, ServiceKey: "alpha", Path: mainPath,
			})
			require.NoError(t, err)
			text, ok := file.Content.AsText()
			require.True(t, ok)
			assert.Equal(t, tc.commit, file.Commit)
			assert.Equal(t, tc.source, string(text))
		})
	}
}

// saveProgramProposalFixture records the exact saved choice and evaluated
// placement for downstream tests. The native journey exercises their producers.
func saveProgramProposalFixture(
	t *testing.T, cp *ControlPlane, changeID string, commit genhighbay.RepositoryCommit,
	selection genhighbay.AdoptionService, evaluation *designeval.SystemEvaluation, basis []*genhighbay.ChangeRevision,
) *genhighbay.ChangeCard {
	t.Helper()
	owner := cp.team.Owner
	saveProposedCardFixture(t, cp, owner, changeID, "Serve a Go command.", refundAnalysis("Serve a Go command."))
	attachBuildSnapshot(t, cp, changeID)
	brief, found, err := cp.cards.loadBrief(changeID)
	require.NoError(t, err)
	require.True(t, found)
	brief.Delivery = queuedRepositoryDelivery(commit, selection)
	if cp.currentWorkspaceDir() != "" {
		_, target, err := cp.inspectAdoption(t.Context())
		require.NoError(t, err)
		brief.Delivery.DesignTarget = &target
	}
	require.NoError(t, cp.cards.replaceBriefManifest(brief))
	record := loadMetadataRecord(t, cp, changeID)
	record.systemEval = evaluation
	record.card.BasedOn = basis
	record.card.RequestRevision, err = computeCanonicalRevision(record.card, record.owner, record.designCommit)
	require.NoError(t, err)
	saveMetadataRecord(t, cp, record)
	return record.card
}

// TestSelectedProgramReachesBuilderAssignment uses the saved Discover choice
// through Story refresh, proposal publication, and the first agreeing owner.
func TestSelectedProgramReachesBuilderAssignment(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("runs the staged Go generator")
	}
	checkGo := newFakeCheckGo(t)
	runtimeVersion, err := testmodule.AdoptedSuiteRuntimeVersion(filepath.Join("..", ".."))
	require.NoError(t, err)
	repo := realTempDir(t)
	const command = "cmd/ping"
	const otherCommand = "cmd/report"
	const noEntrypoint = "cmd/empty"
	const mainFile = command + "/run.go"
	const mainSource = "package main\n\nfunc main() {}\n"
	const implementation = "services/alpha"
	goMod, goSum := studioManifests(t)
	const nested = command + "/diagnose"
	projectFiles := map[string]string{
		"go.mod": goMod, "go.sum": goSum, mainFile: mainSource,
		otherCommand + "/main.go": mainSource,
		noEntrypoint + "/app.go":  "package main\n",
		"shared/flags/flags.go":   "package flags\n\nvar Verbose bool\n",
		nested + "/go.mod":        "module example.com/diagnose\n\ngo 1.27\n",
		nested + "/main.go":       mainSource,
	}
	const existingFiles = 16
	for _, file := range []string{
		"args.go", "config.go", "env.go", "errors.go", "format.go", "listen.go", "log.go", "metrics.go",
		"options.go", "parse.go", "report.go", "serve.go", "signal.go", "status.go", "version.go",
	} {
		projectFiles[command+"/"+file] = "package main\n"
	}
	writeWorkspaceFiles(t, repo, projectFiles)
	require.NoError(t, initCommittedFixtureGit(repo))
	commit := genhighbay.RepositoryCommit(productionBuildGit(t, repo, "rev-parse", "HEAD"))
	team := testTeamBinding()
	cp := newControlPlane(t, Options{
		CardsDir: t.TempDir(), WorkspaceDir: repo, Team: team, ObserveWorkspace: ObserveLocalWorkspace,
		CheckHelper: checkGo.checkHelper(t), CheckTimeout: 2 * time.Minute,
		BuildCacheDir: testmodule.CompilerCache(t), HighbayVersion: runtimeVersion,
	})
	user, guide := asCaller(team.Owner, CallerUser), asCaller(team.Owner, CallerGuide)
	start := func(key, directory string) *genhighbay.SubmittedBrief {
		t.Helper()
		brief, err := cp.StartRepositoryBrief(user, &genhighbay.StartRepositoryBriefPayload{
			Progress:      "start",
			SubmissionKey: key, Brief: "Add a service that returns the supplied ping.",
			Attachments: []*genhighbay.TeamMessageAttachment{}, Commit: commit,
			Strategy: new(genhighbay.RepositoryStrategy("adopt_with_request")),
			Service:  genhighbay.NewAdoptionServiceExisting(&genhighbay.ExistingService{PackageDir: directory}),
		})
		require.NoError(t, err)
		cp.work.wait(checkWork)
		opened, err := cp.GetBrief(guide, &genhighbay.GetBriefPayload{ChangeID: brief.ChangeID})
		require.NoError(t, err)
		require.NotNil(t, opened.RepositoryScope)
		require.NotNil(t, opened.RepositoryScope.Service)
		selected, ok := opened.RepositoryScope.Service.AsExisting()
		require.True(t, ok)
		assert.Equal(t, directory, selected.PackageDir)
		assert.Equal(t, commit, opened.RepositoryScope.Commit)
		return brief
	}
	chosen := start("36d63ad7-06b7-4fde-9c9f-4b8766222519", command)
	other := start("305654ec-6c66-411d-a073-5ed8a280175b", otherCommand)

	draft, err := cp.UpdateDraft(guide)
	require.NoError(t, err)
	files := buildMinimalStudioDesign([]string{"alpha"})
	const model = "diagram/model/model.go"
	files[model] = strings.Replace(files[model], `Key("alpha")`, `Key("alpha")
			Prop("implementationPackage", "`+implementation+`")
			Prop("commandPackage", "`+command+`")`, 1)
	writeWorkspaceFiles(t, draft.DraftFolder, files)
	writeWorkspaceFiles(t, draft.DraftFolder, map[string]string{
		model: strings.Replace(files[model], `"`+command+`"`, `"`+noEntrypoint+`"`, 1),
	})
	unusable := mustRefreshStory(t, cp, guide)
	assert.Empty(t, unusable.ServicePlacements)
	assert.True(t, slices.ContainsFunc(unusable.Diagnostics, func(diagnostic *genhighbay.StudioDesignDiagnostic) bool {
		return diagnostic.Code == "missing_program_entrypoint" && derefStr(diagnostic.CommandDir) == noEntrypoint &&
			strings.Contains(diagnostic.Message, "reopen the saved request in Discover on the new commit")
	}), "the first refresh explains which program needs a main function")
	writeWorkspaceFiles(t, draft.DraftFolder, map[string]string{model: files[model]})

	// Placement must enable the usual import check even for a source file
	// ignored by this host's Go compiler.
	const invalidImport = implementation + "/design/flags_plan9.go"
	const flagsPackage = "example.com/studiobuild/shared/flags"
	writeWorkspaceFiles(t, draft.DraftFolder, map[string]string{
		invalidImport: "package design\n\nimport _ \"" + flagsPackage + "\"\n",
	})
	_, err = cp.RefreshStory(guide)
	require.NoError(t, err)
	cp.work.wait(storyRefreshWork)
	blocked, err := cp.GetStoryRefresh(guide)
	require.NoError(t, err)
	require.Equal(t, "failed", blocked.State)
	require.NotNil(t, blocked.Diagnostic)
	assert.Contains(t, *blocked.Diagnostic, invalidImport)
	assert.Contains(t, *blocked.Diagnostic, flagsPackage)
	require.NoError(t, os.Remove(filepath.Join(draft.DraftFolder, filepath.FromSlash(invalidImport))))

	refresh := mustRefreshStory(t, cp, guide)
	placement := &genhighbay.ServicePlacement{
		ServiceKey: "alpha", ImplementationDir: implementation, CommandDir: new(command),
		Code: "new", AdoptedCommandFileCount: new(existingFiles),
	}
	require.Contains(t, refresh.ServicePlacements, placement, "%+v", refresh.Diagnostics)
	propose := &genhighbay.ProposeChangePayload{
		ChangeID: other.ChangeID, StoryRefreshOpID: refresh.OpID,
		Analysis: &genhighbay.CP1Analysis{
			Summary:     "The ping command serves a Goa method that returns the supplied text.",
			Ambiguities: []*genhighbay.CP1AnalysisAmbiguity{}, Examples: []*genhighbay.CP1AnalysisExample{},
			PreservedBehaviors: []string{},
		},
	}
	_, err = cp.ProposeChange(guide, propose)
	assertRefusalSays(t, err, "unprocessable", "the proposal must use the main package selected for this request in Discover")
	propose.ChangeID = chosen.ChangeID
	card, err := testchange.OpenedDesignCard(cp.ProposeChange(guide, propose))
	require.NoError(t, err)
	proposal, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{ChangeID: &card.ChangeID})
	require.NoError(t, err)
	require.Equal(t, []*genhighbay.ServicePlacement{placement}, proposal.NewServiceCode)
	list := &genhighbay.ListProposalCommandFilesPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, ServiceKey: "alpha",
	}
	first, err := cp.ListProposalCommandFiles(user, list)
	require.NoError(t, err)
	require.Len(t, first.Paths, proposalCommandFilePageSize)
	require.NotNil(t, first.NextCursor)
	list.Cursor = new(encodeCursor(other.ChangeID+"/"+card.RequestRevision+"/alpha", proposalCommandFilePageSize))
	_, err = cp.ListProposalCommandFiles(user, list)
	assertRefusalSays(t, err, "unprocessable", "select the next page of this service's command files")
	list.Cursor = first.NextCursor
	second, err := cp.ListProposalCommandFiles(user, list)
	require.NoError(t, err)
	assert.Equal(t, existingFiles, len(first.Paths)+len(second.Paths))
	assert.Equal(t, commit, second.Commit)
	assert.Nil(t, second.NextCursor)
	assert.Contains(t, first.Paths, mainFile)
	selectFile := &genhighbay.GetProposalCommandFilePayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, ServiceKey: "alpha", Path: mainFile,
	}
	writeWorkspaceFiles(t, repo, map[string]string{mainFile: mainSource + "// local edits\n"})
	committed, err := cp.GetProposalCommandFile(user, selectFile)
	require.NoError(t, err)
	text, ok := committed.Content.AsText()
	require.True(t, ok)
	assert.Equal(t, mainSource, string(text))
	assert.Equal(t, commit, committed.Commit)
	writeWorkspaceFiles(t, repo, map[string]string{mainFile: mainSource})
	for _, outside := range []string{otherCommand + "/main.go", nested + "/main.go", "go.mod"} {
		_, err := cp.GetProposalCommandFile(user, &genhighbay.GetProposalCommandFilePayload{
			ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, ServiceKey: "alpha", Path: outside,
		})
		assertRefusalSays(t, err, "not_found", "outside this proposal's command files")
	}
	_, err = cp.GetProposalCommandFile(guide, selectFile)
	assertRefusalSays(t, err, "forbidden", "only the project owner")
	_, err = cp.GetProposalCommandFile(user, &genhighbay.GetProposalCommandFilePayload{
		ChangeID: other.ChangeID, RequestRevision: card.RequestRevision, ServiceKey: "alpha", Path: mainFile,
	})
	assertServiceError(t, err, "not_found")
	resolvedSuite, err := cp.cards.readDraftSuiteCommit(t.Context(), loadChange(t, cp, card.ChangeID).designCommit)
	require.NoError(t, err)
	require.Contains(t, resolvedSuite["eval/go.mod"], "module example.com/studiobuild/eval")

	// Running the standalone generator over that design cannot take the
	// existing command even though the proposal can describe it.
	standalone := t.TempDir()
	writeWorkspaceFiles(t, standalone, files)
	writeWorkspaceFiles(t, standalone, map[string]string{"go.mod": goMod, "go.sum": goSum, mainFile: mainSource})
	root, err := os.OpenRoot(standalone)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, root.Close()) })
	snapshot, err := designeval.ReadModuleSnapshotFromRoot(t.Context(), standalone, root)
	require.NoError(t, err)
	generated, err := cp.evaluator.GenerateRepository(t.Context(), root, designeval.ModuleSnapshot{
		Files: snapshot, Source: designeval.SourceFromRoot(root),
	}, "design")
	assert.ErrorContains(t, err, "would take over "+mainFile)
	assert.Empty(t, generated)
	assert.NoFileExists(t, filepath.Join(standalone, importguard.InventoryPath))

	agreement, err := confirmStudioFixture(t, cp, user, &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision,
		Answers: map[string]string{}, Examples: card.Examples, WaiveSkeptic: true,
	})
	require.NoError(t, err)
	_, err = cp.GetProposalCommandFile(user, selectFile)
	assertServiceError(t, err, "conflict")
	started, err := addSingleAgreement(cp, user, &genhighbay.BuildAgreement{
		ChangeID: agreement.ChangeID, RequestRevision: agreement.RequestRevision,
	})
	require.NoError(t, err)
	require.Equal(t, genhighbay.BuildSetupStateKindReady, started.Progress.Setup.Progress.Kind(), "%+v", started.Progress.Setup)
	saved := mustOpenBuildFile(t, cp)
	require.Len(t, saved.Slices, 1)
	builder := WithPrincipal(t.Context(), Principal{ID: team.Owner, CallerID: saved.Slices[0].WorkerHandle, Kind: CallerBuilder})
	assignment, err := getBuilderMaterial(cp, builder)
	require.NoError(t, err)
	require.NotNil(t, assignment.ImplementationDir)
	assert.Equal(t, implementation, *assignment.ImplementationDir)
	require.NotNil(t, assignment.WritableCommandDir)
	assert.Equal(t, command, *assignment.WritableCommandDir)
	assert.FileExists(t, filepath.Join(assignment.WorkingFolder, "gen", "alpha", "service.go"))
	for _, dir := range []string{repo, standalone, assignment.WorkingFolder} {
		got, err := os.ReadFile(filepath.Join(dir, mainFile))
		require.NoError(t, err)
		assert.Equal(t, mainSource, string(got))
	}

	// The saved agreement continues to distinguish this existing command
	// from a planned new directory when the project's base changes.
	moved := commitStudioDeletion(t, repo, string(commit), "remove-ping-command", mainFile)
	revision, found, err := loadChange(t, cp, agreement.ChangeID).revisionAt(agreement.RequestRevision)
	require.NoError(t, err)
	require.True(t, found)
	base, _, err := cp.synthesizeBuildTargetBase(t.Context(), revision, testSourceWrittenSuite,
		repo, "", buildTarget{ProjectCommit: moved}, 1, 0, buildFile{})
	assert.Empty(t, base)
	assert.ErrorContains(t, err, "the selected program at "+command+" needs a func main")

	writeWorkspaceFiles(t, draft.DraftFolder, map[string]string{
		model: strings.Replace(files[model], `"`+command+`"`, `"`+otherCommand+`"`, 1),
	})
	changed := mustRefreshStory(t, cp, guide)
	analysis := studioCP1RevisionAnalysis(agreement.Examples)
	analysis.Summary = "Return the supplied ping through another program."
	_, err = cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: agreement.ChangeID, RequestRevision: agreement.RequestRevision,
		Prompt: agreement.Prompt, RevisionNote: "Move the ping endpoint to the reporting command.",
		StoryRefreshOpID: changed.OpID, Analysis: analysis,
	})
	assertRefusalSays(t, err, "unprocessable", "the proposal must use the main package selected for this request in Discover")
	assert.Equal(t, agreement.RequestRevision, loadChange(t, cp, agreement.ChangeID).latest().card.RequestRevision)
}

// bindDraftPrograms returns only whether an evaluated draft may use its programs.
func bindDraftPrograms(
	cp *ControlPlane, brief briefRecord, basis []*genhighbay.ChangeRevision, snapshot refreshedSnapshot,
) error {
	_, err := cp.proposedPrograms(brief, basis, snapshot)
	return err
}
