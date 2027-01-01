//go:build e2e

// This file drives the whole team journey through the real project server:
// the server `highbay serve` runs, with in-memory stand-ins for herdr-core and
// Chorus, and scripted programs in place of the guide, the builder and the
// test writer, each connected with its own role's credential exactly as an
// agent started in its role's folder is. The user acts through a views-page
// session obtained the way the page obtains one.
package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbaytools "github.com/goadesign/highbay/gen/highbay/toolsets/highbay"
	genhttpclient "github.com/goadesign/highbay/gen/http/highbay/client"
	genprojectclient "github.com/goadesign/highbay/gen/http/project/client"
	genmcphighbay "github.com/goadesign/highbay/gen/mcp_highbay"
	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/project"
	"github.com/goadesign/highbay/internal/testwriter"
	"github.com/goadesign/highbay/internal/verify"
)

type (
	// wholeJourney carries what each step of the journey hands the next. Its
	// steps run as subtests of one test; everything that outlives a step (the
	// folders, the working directory, the environment and the server) belongs
	// to that test, t, so a step's own test only asserts.
	wholeJourney struct {
		// t is the journey's test, which owns every resource the steps share.
		// Steps call only its Cleanup and Chdir, whose effects must outlive
		// the step; they assert with their own test.
		t *testing.T
		// workspace is the empty folder the user creates the project in.
		workspace string
		// dir is the project folder, as the server stores it: symlink-free.
		dir string
		// builderFolder is the working folder returned by the builder's
		// assignment, where generation and authored candidate commits belong.
		builderFolder string
		// projectCommit is the starter's first commit, where the build's
		// working copy for the test writer starts.
		projectCommit string
		// state is the project's private state, which the server owns.
		state *project.State
		// user is the user's views-page session.
		user *genhighbay.Client
		// guide, builder and testWriter are the scripted agents' connections.
		guide, builder, testWriter *genmcphighbay.Client
		// testsFolder is the test writer's working copy, as its roster row
		// names it.
		testsFolder string
		// draftFolder is the guide's draft of the project's design, which its
		// first Story refresh makes and where it drafts every flow.
		draftFolder string
		// changeID, muffinID and bagelID are allocated by Highbay when each brief is saved.
		changeID, muffinID, bagelID string
		// proposed and confirmed are the first change's revisions before and
		// after the user confirmed it; confirmed is the agreed revision build 1
		// is for.
		proposed, confirmed string
		// startedAt is when the user started build 1, as every later read of
		// that build reports it.
		startedAt string
		// targetID, assembled and required identify the first build's target,
		// checked candidate and published coverage requirements.
		targetID  genhighbay.BuildTargetID
		assembled string
		required  []*genhighbay.RequiredTest
		// testsCommit is the selected commit of the Tester's accepted tests.
		testsCommit string
		// passed is the most recently observed passing verification run.
		passed *genhighbay.VerificationRun
		// muffin and bagel are the agreed revisions of the second and the third
		// change.
		muffin, bagel string
		// merged is the project branch's commit once the user merged build 1's
		// passed run: the base of builds 2 and 3.
		merged string
		// leftBehind is the tip of build 2's builder branch when the user drops
		// that build: the builder's one commit for the second change.
		leftBehind string
	}
)

const (
	// journeyDraftFolder is the guide's draft folder inside the project
	// folder, as the control plane names it (draftFolderName).
	journeyDraftFolder = ".highbay-draft"
	// The Studio starter keeps its Story and implementation in the system tree.
	journeyStoryPath   = "design/stories/prices.go"
	journeyServicePath = "services/shop/service.go"
	// journeyCookieFlow is the existing finished flow that the Guide extends.
	journeyCookieFlow = `	Flow("prices-cookie", "Price a cookie", func() {
		Trigger("ask_cookie_price", "price_customer", "The customer asks how much a cookie costs", func() {
			InArea("pricing")
			Calls("shop", "ask")
		})
		Happens("cookie_priced", "The helper answers that a cookie costs $1.25", func() {
			After("ask_cookie_price")
			InArea("pricing")
			AsOutcome()
		})
		Example("cookie_price", "A cookie in the catalog", func() {
			Input("How much is a cookie?")
			Expect("The helper answers $1.25 from the catalog.")
			Kind("deterministic")
		})
	})
`
	// journeySconeFlow is the new flow and its concrete example.
	journeySconeFlow = `	Flow("prices-scone", "Price a scone", func() {
		Trigger("ask_scone_price", "price_customer", "The customer asks how much a scone costs", func() {
			InArea("pricing")
			Calls("shop", "ask")
		})
		Happens("scone_priced", "The helper answers that a scone costs $2.75", func() {
			After("ask_scone_price")
			InArea("pricing")
			AsOutcome()
		})
		Example("scone_price", "A scone in the catalog", func() {
			Input("How much is a scone?")
			Expect("The helper answers $2.75 from the catalog.")
			Kind("deterministic")
		})
	})
`
	// journeyCookieHook ends the starter's PricesCookie hook in
	// eval/acceptance/acceptance.go, after which the test writer adds its own.
	journeyCookieHook = `	return h.ask(ctx, "How much is cookie?", "[scripted] Cookie costs $1.25.", true)
}
`
	// journeySconeHook is the hook the test writer writes for prices_scone.
	journeySconeHook = `
// PricesScone is the test the Story's finished flow prices-scone requires.
func (h *Hooks) PricesScone(ctx context.Context) (eval.Result, error) {
	return h.ask(ctx, "How much is scone?", "[scripted] Scone costs $2.75.", true)
}
`
	// journeyCookiePrice is the starter's catalog line after which the builder
	// prices scones.
	journeyCookiePrice = `	"cookie": 125,
`
	// journeyStepWait bounds a Story evaluation, a build start, or the test
	// writer's first read of a build, which prepares the required tests. The
	// control plane allows each 5 minutes of work (defaultStoryRefreshTimeout,
	// defaultBuildStartTimeout), followed by up to 20 seconds of evaluator
	// cleanup and, for a build start, 45 seconds for the team's window phase
	// (teamStartTimeout). The remaining time lets the owner report its result
	// before this wait ends.
	journeyStepWait = 7 * time.Minute
	// journeyGenerateWait bounds one generate_code call. The server sets no
	// limit of its own on it, so this is the journey's: generous for a slow
	// machine, and short enough that a hung generation fails under its name.
	journeyGenerateWait = 3 * time.Minute
	// journeyCheckWait bounds one check of the test writer's report, from the
	// report to the verdict. The control plane gives the whole check 15
	// minutes (checkLimit in internal/controlplane), within which its
	// build has 10 minutes and its listing 60 seconds, and reaches
	// could_not_run itself at that limit; one more minute lets that verdict
	// arrive before this wait ends. The verification run's wait is
	// journeyOwnerWait, the server's own run limit plus its stop path.
	journeyCheckWait = 16 * time.Minute
	// journeyWrittenTestsNotice is the fixed notice every run of written tests,
	// and every approval of one, carries.
	journeyWrittenTestsNotice = "These tests were written by a separate agent on this machine " +
		"and are not isolated from the builder."
)

// journeyScenarios are the scenarios a run of the first change's accepted
// tests reports: the starter suite's own and one per finished flow of the
// agreed Story.
var journeyScenarios = []string{
	"prices_tea", "unknown_item", "prices_cookie", "prices_scone",
}

// printedFirstCommit returns the commands highbay init printed to make the
// first commit: its first block of indented lines, which ends with highbay,
// the command that starts the project's server.
func printedFirstCommit(t *testing.T, printed string) []string {
	t.Helper()
	var commands []string
	for _, line := range strings.Split(printed, "\n") {
		command, indented := strings.CutPrefix(line, "  ")
		if !indented && len(commands) > 0 {
			break
		}
		if indented {
			commands = append(commands, command)
		}
	}
	require.NotEmpty(t, commands, "highbay init prints the first commit's commands:\n%s", printed)
	require.Equal(t, "highbay", commands[len(commands)-1], "the commands end by starting Highbay")
	return commands
}

// initStudioStarter runs the CLI and follows its printed Git instructions.
// The caller owns the workspace and starts its own project server afterward.
func initStudioStarter(t *testing.T, dir string, example bool) string {
	t.Helper()
	var printed strings.Builder
	args := []string{"-dir", dir, "-module", "example.com/shop", "-highbay-version", starterHighbayVersion}
	if example {
		args = append(args, "-example")
	}
	require.NoError(t, runInit(args, &printed))
	if example {
		assert.Contains(t, printed.String(), "Created the shop service as Highbay's worked example")
	}
	commands := printedFirstCommit(t, printed.String())
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	shell := exec.CommandContext(ctx, "/bin/sh", "-c", strings.Join(commands[:len(commands)-1], " && "))
	shell.Dir = filepath.Dir(dir)
	shell.Env = testGitEnv()
	out, err := shell.CombinedOutput()
	require.NoError(t, err, "the printed commands %q: %s", commands, out)
	assert.Empty(t, runTestGit(t, dir, "status", "--porcelain", "--untracked-files=all"),
		"the printed Git commands commit every starter file")
	seedRepoGitIdentity(t, dir)
	return strings.TrimSpace(runTestGit(t, dir, "rev-parse", "HEAD"))
}

// seedRepoGitIdentity writes a repository-local Git identity and disables GPG
// signing so server-owned merge commits (which strip GIT_* variables with
// cleanGitEnv) succeed on runners without a global ~/.gitconfig.
func seedRepoGitIdentity(t *testing.T, dir string) {
	t.Helper()
	runTestGit(t, dir, "config", "user.name", "Highbay Test")
	runTestGit(t, dir, "config", "user.email", "test@example.com")
	runTestGit(t, dir, "config", "commit.gpgsign", "false")
}

// newWholeJourney isolates the journey from the user's Highbay configuration,
// the Git identity of the commits the test and the server make, model keys,
// trace export and the caller's Herdr terminal, and moves into an empty
// workspace. The product's own read-only git calls still read the user's Git
// configuration, as they do for every user.
func newWholeJourney(t *testing.T) *wholeJourney {
	t.Helper()
	workspace := isolateServeWorkspace(t)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Highbay Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Highbay Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.com")
	// The in-process serve removes every model provider variable from this
	// process; isolating them first restores the caller's own afterwards.
	isolateProviderFamilies(t)
	for _, name := range []string{
		verify.LiveModelGatewayEnv, verify.LiveModelProviderEnv, verify.LiveModelNameEnv,
		"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT",
		// The in-process server would otherwise record the caller's own Herdr
		// terminal in the project's running record.
		"HC_TERMINAL_ID",
	} {
		t.Setenv(name, "")
	}
	return &wholeJourney{t: t, workspace: workspace}
}

// commitStarter creates the pricing project using the worked CLI starter.
func (j *wholeJourney) commitStarter(t *testing.T) {
	dir := filepath.Join(j.workspace, "shop")
	commit := initStudioStarter(t, dir, true)
	assert.Regexp(t, "^[0-9a-f]{40}$", commit)
	assert.Empty(t, runTestGit(t, dir, "status", "--porcelain", "--untracked-files=all"),
		"the fixture commits every file in the existing repository")
	physical, err := filepath.EvalSymlinks(dir)
	require.NoError(t, err)
	j.dir, j.projectCommit = physical, commit
}

// serveProject creates the project the way highbay does and runs the real
// highbay serve composition in the project folder, with the fixture team
// effects; ensures the team through the CLI's management client; and turns a
// browser link into the user's page session.
func (j *wholeJourney) serveProject(t *testing.T) {
	runtime := testProjectRuntime()
	bindFixtureTeamEffects(&runtime)
	j.serveProjectWithRuntime(t, runtime)
}

// serveProjectWithRuntime opens the project's management, user, and guide
// sessions using the supplied test-owned team effects.
func (j *wholeJourney) serveProjectWithRuntime(t *testing.T, runtime projectRuntime) {
	state, err := fixtureProjectState(j.dir)
	require.NoError(t, err)
	j.state = state
	j.t.Chdir(j.dir)
	j.startServer(t, runtime)

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	management := projectClient(state)
	attached, err := management.AttachGuide(ctx, &genproject.AttachGuidePayload{ProgramID: attachingProgram})
	require.NoError(t, err)
	assert.NotEmpty(t, attached.Handle)
	assert.False(t, attached.HasTerminal, "the fixture guide connects outside herdr-core")
	team, err := management.EnsureTeam(ctx)
	require.NoError(t, err)
	require.Len(t, team.Roles, 1, "only the guide is registered before a build")
	assert.Equal(t, "guide", team.Roles[0].Role)

	link, err := management.BrowserLink(ctx)
	require.NoError(t, err)
	require.NoError(t, validateProjectViewsLink(state, link.URL))
	page := genprojectclient.NewClient("http", state.Address(),
		credentialDoer{client: &http.Client{}, header: j.pageHeader()},
		goahttp.RequestEncoder, goahttp.ResponseDecoder, false)
	exchanged, err := page.ExchangeBrowserLink()(ctx, &genproject.ExchangeBrowserLinkPayload{
		Link: strings.TrimPrefix(link.URL, state.Origin()+"/views#link="),
	})
	require.NoError(t, err)
	header := j.pageHeader()
	header.Set("Authorization", "Bearer "+exchanged.(*genproject.BrowserSession).Session)
	transport := genhttpclient.NewClient("http", state.Address(),
		credentialDoer{client: &http.Client{}, header: header},
		goahttp.RequestEncoder, goahttp.ResponseDecoder, false, nil, nil)
	j.user = &genhighbay.Client{
		GetTeamEndpoint:                 transport.GetTeam(),
		GetStudioSnapshotEndpoint:       transport.GetStudioSnapshot(),
		AnswerDecisionsEndpoint:         transport.AnswerDecisions(),
		ReviewVerificationEndpoint:      transport.ReviewVerification(),
		GetLiveTargetEndpoint:           transport.GetLiveTarget(),
		StopLiveTargetEndpoint:          transport.StopLiveTarget(),
		ListTargetVerificationsEndpoint: transport.ListTargetVerifications(),
		PrepareMergeReviewEndpoint:      transport.PrepareMergeReview(),
		ApproveAndMergeEndpoint:         transport.ApproveAndMerge(),
		ConfirmIntentEndpoint:           transport.ConfirmIntent(),
		AddToBuildEndpoint:              transport.AddToBuild(),
		GetWorkspaceEndpoint:            transport.GetWorkspace(),
		WaitForChangesEndpoint:          transport.WaitForChanges(),
		RunBaselineCheckEndpoint:        transport.RunBaselineCheck(),
		StartRepositoryBriefEndpoint:    transport.StartRepositoryBrief(),
		GetBuildEndpoint:                transport.GetBuild(),
		GetVerificationEndpoint:         transport.GetVerification(),
		DropBuildEndpoint:               transport.DropBuild(),
		GetTestFindingsEndpoint:         transport.GetTestFindings(),
		ListChangesEndpoint:             transport.ListChanges(),
		GetChangeEndpoint:               transport.GetChange(),
		ApproveMergeEndpoint:            transport.ApproveMerge(),
	}
	seen, err := j.user.GetTeam(ctx)
	require.NoError(t, err, "the user's session reads the team")
	require.Len(t, seen.Roles, 1)
	assert.Equal(t, team.Roles[0].Handle, seen.Roles[0].Handle)

	var folder string
	j.guide, folder = j.scriptedAgent(t, "guide")
	assert.Equal(t, j.dir, folder, "the guide works in the project")
}

// completeBaselineCheck uses Discover to check the committed project and waits
// for that baseline's verdict. Starting a request authorizes design separately.
func (j *wholeJourney) completeBaselineCheck(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), defaultCheckTimeout+3*time.Minute)
	defer cancel()
	ws, err := j.user.GetWorkspace(ctx)
	require.NoError(t, err)
	require.NotNil(t, ws.Adoption, "an unestablished committed Go repo opens in Discover adoption")
	require.Equal(t, genhighbay.WorkspaceNextAction("run_baseline"), ws.Adoption.NextAction)
	require.NotNil(t, ws.Adoption.Repository.Commit)
	require.Equal(t, genhighbay.RepositoryCommit(j.projectCommit), *ws.Adoption.Repository.Commit)
	started, err := j.user.RunBaselineCheck(ctx, &genhighbay.RunBaselineCheckPayload{
		Commit: *ws.Adoption.Repository.Commit,
	})
	require.NoError(t, err)
	for {
		ws, err = j.user.GetWorkspace(ctx)
		require.NoError(t, err, "read baseline operation %s", started.OpID)
		require.NotNil(t, ws.Adoption)
		baseline := ws.Adoption.Baseline
		require.NotNil(t, baseline, "Discover shows the baseline it started")
		require.Equal(t, started.OpID, baseline.OpID)
		if baseline.State != "running" {
			if baseline.Message != nil && baseline.State != "passed" {
				t.Log(*baseline.Message)
			}
			require.Equal(t, "passed", baseline.State,
				"baseline check %s ended with Discover action %q", started.OpID, ws.Adoption.NextAction)
			return
		}
		_, err = j.user.WaitForChanges(ctx, &genhighbay.WaitForChangesPayload{Since: ws.Version})
		require.NoError(t, err, "wait for baseline operation %s (Discover action %q)", started.OpID, ws.Adoption.NextAction)
	}
}

// startRepositoryRequest has the project owner start a first-use request on
// its checked commit and waits for any checks this Start authorized.
func (j *wholeJourney) startRepositoryRequest(t *testing.T, request genhighbay.StartRepositoryBriefPayload) string {
	t.Helper()
	request.Progress = "start"
	request.Commit = genhighbay.RepositoryCommit(j.projectCommit)
	request.Attachments = []*genhighbay.TeamMessageAttachment{}
	submitted, err := j.user.StartRepositoryBrief(stepContext(t, journeyQuickWait), &request)
	require.NoError(t, err, "start %q on %s in Discover", request.Brief, request.Commit)
	require.NotEmpty(t, submitted.ChangeID)
	require.Equal(t, request.Brief, submitted.Brief)
	require.NotNil(t, submitted.Delivery)
	require.Equal(t, request.Commit, submitted.Delivery.Commit)

	ctx := stepContext(t, journeyStepWait)
	for {
		workspace, err := j.user.GetWorkspace(ctx)
		require.NoError(t, err, "read setup for request %s on %s", submitted.ChangeID, request.Commit)
		require.NotNil(t, workspace.Adoption, "the first change has yet to land")
		adoption := workspace.Adoption
		require.Equal(t, &request.Commit, adoption.Repository.Commit, "the request's checkout still holds its Start commit")
		switch adoption.NextAction {
		case "send_request":
			return submitted.ChangeID
		case "checking_design_dependencies", "checking_service_imports":
			_, err = j.user.WaitForChanges(ctx, &genhighbay.WaitForChangesPayload{Since: workspace.Version})
			require.NoError(t, err, "wait for %s for request %s on %s", adoption.NextAction, submitted.ChangeID, request.Commit)
		default:
			t.Fatalf("request %s on %s cannot draft after Start: Discover action %q", submitted.ChangeID, request.Commit, adoption.NextAction)
		}
	}
}

// readJourneyBrief opens the request as the Architect and returns the revision
// the proposal must cite.
func (j *wholeJourney) readJourneyBrief(t *testing.T, changeID string) *genhighbay.ArchitectBrief {
	t.Helper()
	args, err := genhighbaytools.MarshalGetBriefPayload(&genhighbaytools.GetBriefPayload{ChangeID: changeID})
	require.NoError(t, err)
	brief, err := genhighbay.DecodeArchitectBrief(
		trustedSuiteCall(t, stepContext(t, journeyQuickWait), j.guide, "get_brief", args))
	require.NoError(t, err)
	require.Equal(t, changeID, brief.ChangeID)
	return brief
}

// proposeAndConfirm has the guide make its draft with a first Story refresh,
// add the finished flow prices-scone to the Story the starter shipped there,
// evaluate it and propose the change with it, then the user confirm the
// proposal on the page, which makes the confirmed revision the change's agreed
// one. The guide's work stays in its draft: the project folder's own design
// file and its git status are as the starter's commit left them.
func (j *wholeJourney) proposeAndConfirm(t *testing.T) {
	story := filepath.Join(j.dir, journeyStoryPath)
	shipped, err := os.ReadFile(story)
	require.NoError(t, err)
	j.changeID = j.startRepositoryRequest(t, genhighbay.StartRepositoryBriefPayload{
		SubmissionKey: "11111111-1111-4111-8111-111111111111",
		Brief:         journeySconeProposal.prompt,
	})
	seedCtx, seedCancel := context.WithTimeout(t.Context(), journeyStepWait)
	seed := trustedSuiteRefresh(t, seedCtx, j.guide)
	seedCancel()
	require.NotEmpty(t, seed.DraftFolder)
	require.NotEqual(t, j.dir, seed.DraftFolder)
	assert.Equal(t, filepath.Join(j.dir, journeyDraftFolder), seed.DraftFolder,
		"the guide drafts in its own folder inside the project folder")
	j.draftFolder = seed.DraftFolder
	j.proposed, j.confirmed = j.agreeChange(t, j.changeID, journeySconeProposal)

	assert.Empty(t, runTestGit(t, j.dir, "status", "--porcelain", "--untracked-files=all"),
		"the draft and the agreed change leave the project's git status empty")
	after, err := os.ReadFile(story)
	require.NoError(t, err)
	assert.Equal(t, string(shipped), string(after),
		"the guide's flow is in its draft, not in the project's design")
}

// startBuild adds the confirmed agreement to a new build, then connects the builder and the
// test writer with the roles and credentials that start registered, and has
// each read its assignment. The start makes both working copies on build 1's
// branches without changing the project's git status. The Test Writer reads
// the required scenarios and their concrete examples from its assignment.
func (j *wholeJourney) startBuild(t *testing.T) {
	_, err := j.user.AddToBuild(stepContext(t, journeyStepWait), firstBuildAgreement(j.changeID, j.confirmed))
	require.NoError(t, err)
	started := j.awaitBuild(t, j.changeID)
	assert.Equal(t, j.confirmed, started.RequestRevision)
	assert.True(t, started.InForce)
	assert.Equal(t, 2, started.RequiredTestCount, "one test per finished flow")
	assert.Equal(t, genhighbay.WrittenTestProgressKindAssigned, started.TestWriter.Tests.Kind())
	require.NotNil(t, started.TargetProgress)
	assert.Nil(t, started.TargetProgress.ServiceStartup, "the starter uses Highbay's generated listeners")
	require.NotNil(t, started.TargetProgress.Target)
	j.targetID = started.TargetProgress.Target.ID
	j.startedAt = started.StartedAt
	j.required = started.RequiredTests
	base := journeyBranchTip(t, j.dir, testwriter.BaseBranch(1, 0))
	handles := j.awaitTeamHandles(t)

	buildCopyDir := filepath.Join(j.dir, testwriter.BuilderSlotRole(0).Folder)
	assert.Equal(t, base, strings.TrimSpace(runTestGit(t, buildCopyDir, "rev-parse", "HEAD")))
	assert.Equal(t, testwriter.SliceBranch(1, "shop"),
		strings.TrimSpace(runTestGit(t, buildCopyDir, "symbolic-ref", "--short", "HEAD")))
	copyDir := filepath.Join(j.dir, testwriter.Folder)
	assert.Equal(t, base, strings.TrimSpace(runTestGit(t, copyDir, "rev-parse", "HEAD")))
	assert.Equal(t, testwriter.TestsRole.Branch(1),
		strings.TrimSpace(runTestGit(t, copyDir, "symbolic-ref", "--short", "HEAD")))
	assert.Empty(t, runTestGit(t, j.dir, "status", "--porcelain", "--untracked-files=all"),
		"the working copies do not show in the project's git status")

	for _, role := range []string{"guide", "builder", "test_writer"} {
		assert.NotEmpty(t, handles[role], "the team lists the %s", role)
	}
	saved, err := project.Discover(filepath.Dir(j.state.Dir), j.state.Record.Directory)
	require.NoError(t, err)
	credentials := map[string]bool{}
	var roles []string
	for handle, role := range saved.Record.Agents {
		raw, err := os.ReadFile(saved.AgentFile(handle))
		require.NoError(t, err)
		credentials[string(raw)] = true
		roles = append(roles, role.Role)
	}
	assert.ElementsMatch(t, []string{"guide", "skeptic", "builder", "test_writer"}, roles)
	assert.Equal(t, len(roles), len(credentials), "each role receives its own credential")

	var folder string
	j.builder, folder = j.scriptedAgent(t, "builder")
	assert.Equal(t, buildCopyDir, folder, "the builder works in its own copy")
	j.testWriter, j.testsFolder = j.scriptedAgent(t, "test_writer")
	require.Equal(t, copyDir, j.testsFolder, "the test writer works in its own copy")

	// The build has started and the Builder can join its assignment.
	ctx := stepContext(t, journeyQuickWait)
	built := j.readBuilderAssignment(t, ctx, j.changeID)
	j.builderFolder = built.WorkingFolder
	require.Equal(t, buildCopyDir, j.builderFolder)
	assert.Equal(t, j.confirmed, built.RequestRevision)
	assert.True(t, built.InForce)
	assert.True(t, built.Read)
	assert.Equal(t, genhighbay.AcceptedTestSnapshotKindNotYetAccepted, built.WrittenTests.Kind(),
		"the builder sees that no tests are accepted yet")

	outcome := j.testWriterOutcome(t, ctx)
	assignedNow, ok := outcome.Work.AsAssigned()
	require.True(t, ok, "the test writer's work read gives it the open build's assignment, got %q", outcome.Work.Kind())
	assert.Equal(t, j.changeID, assignedNow.Assignment.ChangeID)
	// The Story table declares the required tests, and the suite generated
	// from it the hook each one calls.
	table := filepath.Join(copyDir, "eval", "design", "story_tests.go")
	suite := filepath.Join(copyDir, "eval", "gen", "evals", "shop_acceptance", "suite.go")
	const (
		sconeRow  = `{name: "prices_scone", description: `
		sconeHook = "PricesScone(context.Context) (eval.Result, error)"
	)
	// The first read prepares the required tests under the server's own
	// build-start limit, so it waits as long as a start does.
	assignment := j.readTestWriterAssignment(t, stepContext(t, journeyStepWait), j.changeID)
	assert.Contains(t, journeyFile(t, table), sconeRow,
		"the test writer's first read writes the Story's required tests into its copy")
	assert.Contains(t, journeyFile(t, suite), sconeHook,
		"the test writer's first read generates the test module with the new flow's hook")
	assert.Equal(t, j.confirmed, assignment.RequestRevision)
	assert.Equal(t, copyDir, assignment.WorkingFolder)
	assert.Equal(t, j.required, assignment.RequiredTests)
	require.Len(t, assignment.RequiredTests, 2)
	assert.Equal(t, "prices_cookie", assignment.RequiredTests[0].Scenario)
	assert.Equal(t, "prices_scone", assignment.RequiredTests[1].Scenario)
	assert.NotEmpty(t, assignment.RequiredTests[1].ExampleIds)
	assert.Equal(t, genhighbay.WrittenTestProgressKindAssigned, assignment.Progress.Tests.Kind())
	assert.True(t, assignment.Progress.Read)
	assert.Empty(t, runTestGit(t, j.dir, "status", "--porcelain", "--untracked-files=all"),
		"the workers' reads leave the project's git status empty")
}

// refuseEarlierReport has the test writer report its tests for the proposal's
// revision, which the build is not for; the refusal leaves its assignment as
// it was.
func (j *wholeJourney) refuseEarlierReport(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	refused := journeyRefusal(t, ctx, j.testWriter, "report_tests_finished",
		j.journeyReportArgs(t, j.changeID, j.proposed))
	assert.Contains(t, refused, fmt.Sprintf("is for request_revision %q, not %q", j.confirmed, j.proposed))
	assignment := j.readTestWriterAssignment(t, ctx, j.changeID)
	assert.Equal(t, genhighbay.WrittenTestProgressKindAssigned, assignment.Progress.Tests.Kind(),
		"a refused report changes nothing")
}

// refuseUnacceptedVerification attempts to verify the assembled candidate
// before the Tester has an accepted report. The refusal starts no run.
func (j *wholeJourney) refuseUnacceptedVerification(t *testing.T) {
	require.NotEmpty(t, j.assembled)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	refused := journeyRefusal(t, ctx, j.builder, "verify_change",
		journeyVerifyArgs(t, j.changeID, j.confirmed, j.assembled))
	assert.Contains(t, refused, "the tests of this build are not accepted; their state is assigned")
	assert.Contains(t, refused, "the test writer writes the required tests and reports them finished")
	assert.Empty(t, listRuns(t, ctx, j.builder, j.changeID), "a refused verification starts no run")
}

// sendBackOutsideChange has the test writer change the README at the top of
// its working copy, outside the test module, and report. Highbay's check sends
// the report back: every role that reads the build sees how many findings it
// has, only the test writer and the user read their text, and the tests
// branch stays where the build started it.
func (j *wholeJourney) sendBackOutsideChange(t *testing.T) {
	readme := filepath.Join(j.testsFolder, "README.md")
	raw, err := os.ReadFile(readme)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(readme, append(raw, "\nThe test writer's notes.\n"...), 0o644))

	build := j.reportTests(t, stepContext(t, journeyCheckWait), j.changeID, j.confirmed, 1)
	ctx := stepContext(t, journeyQuickWait)
	needs, ok := build.TestWriter.Tests.AsNeedsChanges()
	require.True(t, ok, "the report is sent back: %s", build.TestWriter.Tests.Kind())
	assert.Equal(t, 1, needs.FindingCount, "one file changed outside the test module")
	for role, client := range map[string]*genmcphighbay.Client{
		"guide": j.guide, "builder": j.builder, "test writer": j.testWriter,
	} {
		seen := readBuild(t, ctx, client, j.changeID)
		assert.Equal(t, build.TestWriter.Tests, seen.TestWriter.Tests, "the %s sees the count", role)
	}
	page, err := j.user.GetBuild(ctx, &genhighbay.GetBuildPayload{ChangeID: j.changeID})
	require.NoError(t, err)
	shown, ok := page.Build.AsStarted()
	require.True(t, ok)
	assert.Equal(t, build.TestWriter.Tests, shown.TestWriter.Tests, "the user's page sees the count")

	findings, err := j.user.GetTestFindings(ctx, &genhighbay.GetTestFindingsPayload{ChangeID: j.changeID})
	require.NoError(t, err)
	assert.Equal(t, j.confirmed, findings.RequestRevision)
	assert.Equal(t, 1, findings.Report)
	require.Len(t, findings.Findings, 1)
	assert.Contains(t, findings.Findings[0], "README.md is changed outside the test module eval")
	assignment := j.readTestWriterAssignment(t, ctx, j.changeID)
	assert.Equal(t, findings.Findings, assignment.Findings, "the test writer reads the user's findings")
	for role, client := range map[string]*genmcphighbay.Client{"guide": j.guide, "builder": j.builder} {
		raw := trustedSuiteCall(t, ctx, client, "get_build", journeyChangeArgs(j.changeID))
		assert.NotContains(t, string(raw), "README.md", "the %s's build holds no finding text", role)
		refused := journeyRefusal(t, ctx, client, "get_test_writer_assignment", []byte(`{}`))
		assert.Contains(t, refused, "caller may not call get_test_writer_assignment", "the %s", role)
		_, err := client.ToolsCall(ctx, &genmcphighbay.ToolsCallPayload{
			Name: "get_test_findings", Arguments: journeyChangeArgs(j.changeID),
		})
		assert.ErrorContains(t, err, "unknown tool", "no tool gives the %s the findings", role)
	}
	assert.Equal(t, journeyBranchTip(t, j.dir, testwriter.BaseBranch(1, 0)), j.testsBranch(t, 1), "a report sent back records nothing")
}

// sendBackMissingHook has the test writer restore the README and report
// again before it wrote the hook the new flow requires. Highbay's check builds
// the test program, which does not compile without that hook, and sends the
// report back with the compiler's finding naming it, for the test writer and
// the user; the tests branch stays where the build started it.
func (j *wholeJourney) sendBackMissingHook(t *testing.T) {
	runTestGit(t, j.testsFolder, "checkout", "--", "README.md")

	build := j.reportTests(t, stepContext(t, journeyCheckWait), j.changeID, j.confirmed, 2)
	ctx := stepContext(t, journeyQuickWait)
	needs, ok := build.TestWriter.Tests.AsNeedsChanges()
	require.True(t, ok, "a test program without the hook is sent back: %s", build.TestWriter.Tests.Kind())
	assert.Equal(t, 1, needs.FindingCount, "the build is the one step that failed")
	findings, err := j.user.GetTestFindings(ctx, &genhighbay.GetTestFindingsPayload{ChangeID: j.changeID})
	require.NoError(t, err)
	assert.Equal(t, 2, findings.Report)
	require.Len(t, findings.Findings, 1)
	assert.True(t, strings.HasPrefix(findings.Findings[0], "The suite command does not compile:"),
		"the finding is the compiler's: %s", findings.Findings[0])
	assert.Contains(t, findings.Findings[0], "PricesScone", "the compiler names the missing hook")
	assignment := j.readTestWriterAssignment(t, ctx, j.changeID)
	assert.Equal(t, findings.Findings, assignment.Findings, "the test writer reads the compiler's finding")
	assert.Equal(t, journeyBranchTip(t, j.dir, testwriter.BaseBranch(1, 0)), j.testsBranch(t, 1), "a report sent back records nothing")
}

// acceptTests has the test writer write the hook the new flow requires and
// report again. Highbay accepts the tests and records them on the tests branch.
// The checked candidate is ready for automatic verification.
func (j *wholeJourney) acceptTests(t *testing.T) {
	replaceOnce(t, filepath.Join(j.testsFolder, "eval", "acceptance", "acceptance.go"),
		journeyCookieHook, journeyCookieHook+journeySconeHook)

	build := j.reportTests(t, stepContext(t, journeyCheckWait), j.changeID, j.confirmed, 3)
	ctx := stepContext(t, journeyQuickWait)
	accepted, ok := build.TestWriter.Tests.AsAccepted()
	require.True(t, ok, "the tests are accepted: %s", build.TestWriter.Tests.Kind())
	require.Regexp(t, "^[0-9a-f]{40}$", accepted.Commit)
	assert.NotEqual(t, j.projectCommit, accepted.Commit, "the accepted tests are a new commit")
	assert.Equal(t, accepted.Commit, j.testsBranch(t, 1), "the accepted commit is the tests branch's tip")
	acceptedOutcome := j.testWriterOutcome(t, ctx)
	acceptedWork, ok := acceptedOutcome.Work.AsAccepted()
	require.True(t, ok, "the test writer reads its tests accepted, got %q", acceptedOutcome.Work.Kind())
	assert.EqualValues(t, accepted.Commit, acceptedWork.Commit)
	assert.Equal(t, 3, acceptedWork.Report)

	j.assertBuilderWaits(t, ctx, "Highbay owns verification of the checked candidate")
	j.testsCommit = accepted.Commit
}

// verifyAcceptedTests follows the automatic verification of the checked
// assembly until it passes every scenario of the accepted tests
// and says where they came from; the test writer reads it, a caller the policy
// does not allow is refused, and the builder and the user's page see it as the
// change's latest verification, passed, with current inputs. After the pass
// the project's branch is where the starter's commit left it, the build reads
// passed with the two commits to merge and the branches they were verified
// on, and the builder has no assignment left to work on.
func (j *wholeJourney) verifyAcceptedTests(t *testing.T) {
	assert.Equal(t, j.projectCommit, strings.TrimSpace(runTestGit(t, j.dir, "rev-parse", "HEAD")),
		"the builder never moves the user's project branch")
	assert.Empty(t, runTestGit(t, j.dir, "diff", "--", journeyStoryPath, journeyServicePath),
		"guide and builder work leave the user's source unchanged")

	run := j.passAutomaticRun(t, stepContext(t, journeyOwnerWait))
	ctx := stepContext(t, journeyQuickWait)
	args, err := genhighbay.EncodeGetVerificationPayload(&genhighbay.GetVerificationPayload{RunID: run.RunID})
	require.NoError(t, err)
	read, err := genhighbay.DecodeVerificationRun(
		trustedSuiteCall(t, ctx, j.testWriter, "get_verification", args))
	require.NoError(t, err)
	assert.Equal(t, run, read, "the test writer reads the run of its assignment's change")
	runs := listRuns(t, ctx, j.testWriter, j.changeID)
	require.Len(t, runs, 1)
	assert.Equal(t, run.RunID, runs[0].RunID)
	running, err := j.state.ReadRunning()
	require.NoError(t, err)
	management := genhttpclient.NewClient("http", j.state.Address(), credentialDoer{
		client: &http.Client{},
		header: http.Header{"Authorization": {"Bearer " + running.ManagementCredential}},
	}, goahttp.RequestEncoder, goahttp.ResponseDecoder, false, nil, nil)
	_, err = management.GetVerification()(ctx, &genhighbay.GetVerificationPayload{RunID: run.RunID})
	var refused *goa.ServiceError
	require.ErrorAs(t, err, &refused, "the management credential may not read a run")
	assert.Equal(t, "forbidden", refused.Name)
	for who, latest := range j.latestVerifications(t, ctx, j.changeID) {
		assert.Equal(t, &genhighbay.VerificationRunSummary{
			RunID: run.RunID, State: "passed", InputsCurrent: true, AcceptedAt: run.AcceptedAt,
		}, latest, "the %s sees the run passed, for the revision and tests selected now", who)
	}
	j.passed = run

	assert.Equal(t, j.projectCommit, strings.TrimSpace(runTestGit(t, j.dir, "rev-parse", "HEAD")),
		"a passed run does not move the user's project branch")
	j.assertPassedTaking(t, ctx)
	assert.Equal(t, genhighbay.BuilderWorkKindWaiting, j.builderOutcome(t, ctx).Work.Kind())
}

// approvePassedRun has the user approve the passing run on the page, with the
// call the page's Approve control makes. The project has no promotion
// settings, so the page offers approval and the approval records no binary
// digests; it names the builder's commit, the accepted tests' commit, the
// suite and environment the run's report declared, and where the tests came
// from. The user's next read of the change returns the same approval.
func (j *wholeJourney) approvePassedRun(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	list, err := j.user.ListChanges(ctx)
	require.NoError(t, err)
	assert.True(t, list.ApprovalAvailable, "the page offers approval without promotion settings")

	approved, err := j.user.ApproveMerge(ctx, j.approvePayload(t))
	require.NoError(t, err)
	completed, ok := j.passed.State.AsCompleted()
	require.True(t, ok)
	want := &genhighbay.PromotionApproval{
		ApprovedBy:      j.state.Record.Owner,
		TargetID:        j.passed.TargetID,
		RunID:           j.passed.RunID,
		Agreements:      j.passed.Agreements,
		ReportDigest:    completed.Report.ReportDigest,
		CandidateCommit: j.passed.CandidateCommit,
		SuiteID:         completed.SuiteID,
		SuiteCommit:     j.testsCommit,
		Environment:     completed.Environment,
		Artifacts:       map[string]string{},
		ScenarioCount:   len(journeyScenarios),
		TestSource: genhighbay.NewVerificationTestSourceWrittenTests(&genhighbay.AgentWrittenTests{
			Commit: j.testsCommit, Notice: journeyWrittenTestsNotice,
		}),
	}
	assert.Equal(t, j.confirmed, approved.RequestRevision, "approval does not change the revision")
	assert.Equal(t, want, approved.Approval)
	read, err := j.user.GetChange(ctx, &genhighbay.GetChangePayload{ChangeID: j.changeID})
	require.NoError(t, err)
	assert.Equal(t, want, read.Approval, "the user's next read of the change returns the approval")
	assert.Nil(t, read.UnverifiedApproval)
}

// acceptLaterTests has the test writer change a comment in its test module
// after the passing run was approved and report again. Highbay accepts the
// changed tests at a new commit. The earlier run remains readable by ID,
// but its inputs and approval are stale as soon as the new tests are selected.
func (j *wholeJourney) acceptLaterTests(t *testing.T) {
	ctx := stepContext(t, journeyStepWait)
	review, err := j.user.PrepareMergeReview(ctx, &genhighbay.PrepareMergeReviewPayload{RunID: j.passed.RunID})
	require.NoError(t, err)
	replaceOnce(t, filepath.Join(j.testsFolder, "eval", "acceptance", "acceptance.go"),
		"// PricesScone is the test the Story's finished flow prices-scone requires.\n",
		"// PricesScone is the test the Story's finished flow prices-scone requires:\n"+
			"// the helper answers a scone's price from the catalog.\n")

	build := j.reportTests(t, stepContext(t, journeyCheckWait), j.changeID, j.confirmed, 4)
	ctx = stepContext(t, journeyQuickWait)
	accepted, ok := build.TestWriter.Tests.AsAccepted()
	require.True(t, ok, "the changed tests are accepted: %s", build.TestWriter.Tests.Kind())
	assert.NotEqual(t, j.testsCommit, accepted.Commit, "Highbay records the changed tests anew")
	assert.Equal(t, accepted.Commit, j.testsBranch(t, 1))
	assert.Equal(t, j.testsCommit, strings.TrimSpace(runTestGit(t, j.dir, "rev-parse", accepted.Commit+"^")),
		"the new tests follow the earlier ones on the tests branch")
	acceptedOutcome := j.testWriterOutcome(t, ctx)
	acceptedWork, ok := acceptedOutcome.Work.AsAccepted()
	require.True(t, ok, "the test writer reads its changed tests accepted, got %q", acceptedOutcome.Work.Kind())
	assert.EqualValues(t, accepted.Commit, acceptedWork.Commit)
	assert.Equal(t, 4, acceptedWork.Report)

	j.assertBuilderWaits(t, ctx, "accepting new tests leaves verification with Highbay")

	args, err := genhighbay.EncodeGetVerificationPayload(&genhighbay.GetVerificationPayload{RunID: j.passed.RunID})
	require.NoError(t, err)
	earlier, err := genhighbay.DecodeVerificationRun(
		trustedSuiteCall(t, ctx, j.builder, "get_verification", args))
	require.NoError(t, err)
	completed, ok := earlier.State.AsCompleted()
	require.True(t, ok)
	assert.True(t, completed.Report.Passed, "the earlier run still reads passed")
	assert.Equal(t, j.passed.RunID, earlier.RunID)
	assert.Equal(t, j.testsCommit, earlier.SuiteCommit, "it ran the earlier tests")
	assert.False(t, earlier.InputsCurrent, "the earlier run did not use the newly accepted tests")

	read, err := j.user.GetChange(ctx, &genhighbay.GetChangePayload{ChangeID: j.changeID})
	require.NoError(t, err)
	assert.Nil(t, read.Approval, "the approval of the earlier tests is no longer shown")
	assert.Nil(t, read.UnverifiedApproval)
	branch := strings.TrimSpace(runTestGit(t, j.dir, "branch", "--show-current"))
	head := journeyBranchTip(t, j.dir, branch)
	_, err = j.user.ApproveMerge(ctx, j.approvePayload(t))
	var refused *goa.ServiceError
	require.ErrorAs(t, err, &refused, "the earlier run cannot be approved after accepting new tests")
	// The replacement run can be accepted before this request reaches Highbay.
	switch refused.Name {
	case "conflict":
		assert.Contains(t, refused.Message, "A newer verification was accepted for this target")
	case "unprocessable":
		assert.Contains(t, refused.Message, "The verification used tests at "+j.testsCommit)
		assert.Contains(t, refused.Message, accepted.Commit, "the refusal names the accepted tests")
		assert.Contains(t, refused.Message, "Highbay starts verification when the current build is ready.")
	default:
		t.Fatalf("unexpected refusal of the earlier run: %s: %s", refused.Name, refused.Message)
	}
	_, err = j.user.ApproveAndMerge(ctx, &genhighbay.ApproveAndMergePayload{
		ChangeID: j.changeID, RunID: j.passed.RunID, ReviewID: review.ID,
	})
	require.ErrorAs(t, err, &refused, "the earlier comparison cannot be approved and merged")
	assert.Equal(t, "stale_merge_review", refused.Name)
	assert.Equal(t, head, journeyBranchTip(t, j.dir, branch), "the refusal leaves the project branch unchanged")
	j.testsCommit = accepted.Commit
}
