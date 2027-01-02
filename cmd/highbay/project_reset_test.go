// These tests run highbay reset from a project folder with a scripted
// terminal answer.
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/goadesign/highbay/internal/project"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lateAgentHerdr is a Herdr Core whose listing that drives the agent stops
// holds one more of the project's agents than the earlier listings, as when
// the project server finishes launching an agent it accepted while it stops.
type lateAgentHerdr struct {
	*fakeHerdrDownClient
	// late is the agent a listing of every terminal adds.
	late hc.Terminal
}

// resetReviewHerdr makes a review change visible when the CLI lists terminals
// after the project server has released its store.
type resetReviewHerdr struct {
	*fakeHerdrDownClient
	changeReview func()
	killErr      error
	removeErr    error
	closeErr     error
	cleaning     bool
}

// TestResetAsksForTheFolderNameBeforeRemovingTheProject checks that reset
// shows what it removes, changes nothing until the person types the
// project's folder name in a terminal, then ends only this project's agents
// and removes its saved state.
func TestResetAsksForTheFolderNameBeforeRemovingTheProject(t *testing.T) {
	cases := []struct {
		name        string
		args        []string
		folder      string
		answer      string
		interactive bool
		uninit      bool
		// parentProject saves a project in the containing folder only.
		parentProject bool
		// keepParent saves a separate parent project beside the project to reset.
		keepParent bool
		// noRoot leaves out Highbay's folder for saved projects.
		noRoot bool
		// replace starts a new project in the folder while the person
		// confirms, launch starts another agent for the project, and serve
		// starts its server.
		replace, launch, serve bool
		// running starts the server before the preview, and late adds an
		// agent once the server is stopping.
		running, late bool
		// draft gives the project an Architect's draft folder.
		draft   bool
		refusal string
	}{
		{name: "the folder name typed", answer: "shop\n", interactive: true},
		{name: "a project with a draft", answer: "shop\n", interactive: true, draft: true},
		{name: "a nested project reset keeps its parent", answer: "shop\n", interactive: true, keepParent: true},
		{name: "another name typed", answer: "shop2\n", interactive: true, refusal: "the folder name did not match. The reset did not proceed"},
		{name: "a space before the name", answer: " shop\n", interactive: true, refusal: "the folder name did not match. The reset did not proceed"},
		{name: "an agent started while confirming", launch: true, answer: "shop\n", interactive: true,
			refusal: "Highbay or one of its agents started for this project while you confirmed; nothing was stopped or removed. Run highbay reset again to review it"},
		{name: "no terminal", interactive: false, refusal: "the reset did not proceed. Run highbay reset in a terminal to confirm it"},
		{name: "preview finds only the parent project", parentProject: true,
			refusal: "the reset did not proceed. Run highbay reset in a terminal to confirm it"},
		{name: "an argument", args: []string{"shop"}, interactive: true, refusal: "reset takes no arguments"},
		{name: "a Builder copy", folder: ".highbay-build", answer: "shop\n", interactive: true, refusal: "run highbay reset in the project folder {workspace}, not in a folder Highbay keeps for its agents"},
		{name: "a new project while confirming", replace: true, answer: "shop\n", interactive: true,
			refusal: "the project was removed or replaced while you confirmed; nothing was removed. Run highbay reset again"},
		{name: "the server started while confirming", serve: true, answer: "shop\n", interactive: true,
			refusal: "Highbay or one of its agents started for this project while you confirmed; nothing was stopped or removed. Run highbay reset again to review it"},
		{name: "an agent launched while the server stopped", running: true, late: true, answer: "shop\n", interactive: true,
			refusal: "an agent started for this project after the reset preview\n" +
				"Reset stopped this project's server. Reset kept the saved project and its checkouts. " +
				"Run highbay to reopen the project. To try the reset again, run highbay reset and review the current state."},
		{name: "an agent started during the reset", late: true, answer: "shop\n", interactive: true,
			refusal: "an agent started for this project after the reset preview\n" +
				"Reset kept the saved project and its checkouts. To try the reset again, run highbay reset and review the current state."},
		{name: "no project", uninit: true, answer: "shop\n", interactive: true, refusal: "this folder has no Highbay project"},
		{name: "no Highbay folder yet", noRoot: true, refusal: "this folder has no Highbay project"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parent, err := abspath.Eval(t.TempDir())
			require.NoError(t, err)
			workspace := filepath.Join(parent, "shop")
			require.NoError(t, os.MkdirAll(filepath.Join(workspace, ".highbay-build"), 0o700))
			t.Chdir(workspace)
			ctx := t.Context()
			config := t.TempDir()
			runtime := testProjectRuntimeAt(config)
			if tc.noRoot {
				require.EqualError(t, runtime.reset(nil, io.Discard), tc.refusal)
				assert.NoDirExists(t, filepath.Join(config, "highbay"), "the reset never creates Highbay's folder")
				return
			}
			projectFolder := workspace
			if tc.parentProject {
				projectFolder = parent
			}
			state, err := runtime.admitAndDiscover(ctx, projectFolder)
			require.NoError(t, err)
			if !tc.uninit {
				lock, err := state.StartLock(ctx)
				require.NoError(t, err)
				_, initErr := state.Initialize("uid:test")
				require.NoError(t, lock.Close())
				require.NoError(t, initErr)
				require.NoError(t, state.SaveSettings("promotion", []byte(`{}`)))
			}
			var savedParent *project.State
			if tc.keepParent {
				savedParent, err = runtime.admitAndDiscover(ctx, parent)
				require.NoError(t, err)
				lock, err := savedParent.StartLock(ctx)
				require.NoError(t, err)
				_, initErr := savedParent.Initialize("uid:test")
				require.NoError(t, lock.Close())
				require.NoError(t, initErr)
			}
			ours := hc.Terminal{Address: "t1", State: hc.StateLive,
				Labels: map[string]string{"highbay.managed": "true", "highbay.project": state.Record.ID, "highbay.role": "guide"}}
			theirs := hc.Terminal{Address: "t2", State: hc.StateLive,
				Labels: map[string]string{"highbay.managed": "true", "highbay.project": "another-project"}}
			finished := ours
			finished.Address, finished.State = "t4", hc.StateFinished
			var events []string
			core := &fakeHerdrDownClient{events: &events, terminals: []hc.Terminal{ours, theirs, finished}}
			runtime.stopHerdr = func(context.Context) (herdrDownClient, error) { return core, nil }
			if tc.late {
				late := ours
				late.Address = "t5"
				runtime.stopHerdr = func(context.Context) (herdrDownClient, error) {
					return lateAgentHerdr{fakeHerdrDownClient: core, late: late}, nil
				}
			}
			var stopped <-chan struct{}
			if tc.running {
				stopped = serveFixtureIdentity(t, state, testBuild(t))
			}
			runtime.consoleInput = func() (io.Reader, bool) {
				if tc.replace {
					require.NoError(t, os.Remove(filepath.Join(state.Dir, "project.json")))
					fresh, err := runtime.admitAndDiscover(ctx, workspace)
					require.NoError(t, err)
					lock, err := fresh.StartLock(ctx)
					require.NoError(t, err)
					_, initErr := fresh.Initialize("uid:test")
					require.NoError(t, lock.Close())
					require.NoError(t, initErr)
				}
				if tc.serve {
					serveFixtureIdentity(t, state, testBuild(t))
				}
				if tc.launch {
					later := ours
					later.Address = "t3"
					core.terminals = append(core.terminals, later)
				}
				return strings.NewReader(tc.answer), tc.interactive
			}
			if tc.folder != "" {
				t.Chdir(filepath.Join(workspace, tc.folder))
			}
			var moves, moved string
			if tc.draft {
				draft := filepath.Join(workspace, ".highbay-draft")
				require.NoError(t, os.Mkdir(draft, 0o700))
				require.NoError(t, os.WriteFile(filepath.Join(draft, ".gitignore"), []byte("# highbay draft 1\n*\n"), 0o600))
				moves = "Moves:   the Architect's draft folder from .highbay-draft to .highbay-draft-old in the project folder. " +
					"It can hold design edits that aren't saved anywhere else.\n"
				moved = " The Architect's old draft is in " + draft + "-old."
			}

			var out bytes.Buffer
			err = runtime.reset(tc.args, &out)
			if tc.refusal != "" {
				require.EqualError(t, err, strings.ReplaceAll(tc.refusal, "{workspace}", workspace))
				assert.NotContains(t, strings.Join(events, " "), "hc.kill", "nothing is stopped")
				if tc.uninit {
					assert.Empty(t, out.String())
				} else if !tc.interactive {
					assert.True(t, strings.HasPrefix(out.String(), "Reset Highbay for the project in "+projectFolder+"."))
					assert.NotContains(t, out.String(), "to confirm:")
				}
				if !tc.uninit {
					assert.FileExists(t, filepath.Join(state.Dir, "project.json"))
				}
				if tc.running {
					select {
					case <-stopped:
					default:
						t.Error("the refusal says the server is stopped, so it must be")
					}
				}
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "Reset Highbay for the project in "+workspace+". This cannot be undone.\n\n"+
				"Removes: every change Highbay saved for this project, with its design, builds, verification results and questions; "+
				"the credentials its agents use; its promotion settings.\n"+
				"Stops:   this project's Architect in Herdr.\n"+moves+
				"Keeps:   the project's files, every Git branch and commit, your other projects and their agents, "+
				"and agent sessions you started yourself (they lose access to this project).\n\n"+
				`Type the folder name "shop" to confirm: `, strings.SplitAfter(out.String(), "to confirm: ")[0])
			assert.True(t, strings.HasSuffix(out.String(), "Highbay's saved state for "+workspace+" is removed. Ended 1 agent."+moved+"\n"))
			if tc.draft {
				assert.FileExists(t, filepath.Join(workspace, ".highbay-draft-old", ".gitignore"))
			}
			assert.Contains(t, events, "hc.kill:t1")
			assert.NotContains(t, events, "hc.kill:t2", "another project's agent keeps running")
			assert.NoDirExists(t, state.Dir)
			next, err := runtime.admitAndDiscover(ctx, workspace)
			require.NoError(t, err)
			if tc.keepParent {
				assert.Equal(t, savedParent.Record.ID, next.Record.ID)
				assert.Equal(t, parent, next.Record.Directory)
			} else {
				assert.Empty(t, next.Record.ID, "there is no project record in this fixture's folder or its parents")
			}
		})
	}
}

// TestResetKeepsTheProjectWhenWorkingCopyReviewsChange checks that a review
// swapped before shutdown leaves live work running. When shutdown or the last
// check fails, the CLI reports the verified effects and leaves saved work.
func TestResetKeepsTheProjectWhenWorkingCopyReviewsChange(t *testing.T) {
	killErr := errors.New("Herdr did not confirm the terminal stopped")
	removeErr := errors.New("Herdr could not remove the terminal record")
	closeErr := errors.New("Herdr did not finish closing the connection")
	cases := []struct {
		name                         string
		server, late, dirty, restart bool
		stopRefused                  bool
		attachmentsUnreadable        bool
		killErr, removeErr, closeErr error
		confirmStops                 string
		reopen                       bool
	}{
		{name: "while confirming with a server and agent", server: true},
		{name: "while confirming with only an agent"},
		{name: "after the server stops", server: true, late: true, confirmStops: "this project's server and 1 managed agent", reopen: true},
		{name: "after the server stops and a checkout gains new work", server: true, late: true, dirty: true,
			confirmStops: "this project's server and 1 managed agent", reopen: true},
		{name: "after the server stops and saved attachments cannot be inspected", server: true, late: true,
			attachmentsUnreadable: true, confirmStops: "this project's server and 1 managed agent"},
		{name: "after one terminal is removed and a second cannot be removed", server: true, late: true,
			removeErr: removeErr, confirmStops: "this project's server and 2 managed agents", reopen: true},
		{name: "after a terminal removal and a connection close fail", server: true, late: true,
			removeErr: removeErr, closeErr: closeErr, confirmStops: "this project's server and 2 managed agents"},
		{name: "after one terminal is removed and a second stop is unconfirmed", server: true, late: true,
			killErr: killErr, confirmStops: "this project's server and 1 managed agent"},
		{name: "the server stop is unconfirmed", server: true, late: true, stopRefused: true},
		{name: "a server takes the card store before agent cleanup", late: true, restart: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parent, err := abspath.Eval(t.TempDir())
			require.NoError(t, err)
			workspace := filepath.Join(parent, "shop")
			require.NoError(t, os.Mkdir(workspace, 0o700))
			if tc.dirty {
				runTestGit(t, workspace, "init", "--quiet", "--initial-branch=main")
				runTestGit(t, workspace, "commit", "--quiet", "--allow-empty", "-m", "Initial state")
			}
			t.Chdir(workspace)
			runtime := testProjectRuntimeAt(t.TempDir())
			state, err := runtime.admitAndDiscover(t.Context(), workspace)
			require.NoError(t, err)
			lock, _, err := createOrLoadProject(t.Context(), state)
			require.NoError(t, err)
			require.NoError(t, lock.Close())

			var stopped <-chan struct{}
			if tc.stopRefused {
				stopped = serveFixtureIdentity(t, state, testBuild(t), func(w http.ResponseWriter) {
					http.Error(w, "fixture could not acknowledge stop", http.StatusServiceUnavailable)
				})
			} else if tc.server {
				stopped = serveFixtureIdentity(t, state, testBuild(t))
			}
			buildPath := filepath.Join(state.CardsDir(), "build.json")
			require.NoError(t, os.MkdirAll(state.CardsDir(), 0o700))
			var untracked string
			const checkoutWork = "Keep this draft."
			if tc.dirty {
				checkout := filepath.Join(state.CardsDir(), ".highbay-test-repair-"+strings.Repeat("b", 32))
				runTestGit(t, workspace, "worktree", "add", "--quiet", "-b", "highbay/fix-1", checkout, "HEAD")
				untracked = filepath.Join(checkout, "notes.txt")
			}
			buildRecord := func(id string) []byte {
				return []byte(fmt.Sprintf(`{"copy_updates":[{"id":%q,"build_number":1,"attempt_id":"attempt-1",`+
					`"target_id":%q,"slot":-1,"setup_recovery":{"registration":{"device":1,"inode":1}}}]}`,
					id, strings.Repeat("a", 32)))
			}
			original := buildRecord(strings.Repeat("1", 32))
			require.NoError(t, os.WriteFile(buildPath, original, 0o600))
			replacement := buildRecord(strings.Repeat("2", 32))
			changeReview := func() {
				require.NoError(t, os.WriteFile(buildPath, replacement, 0o600))
				if tc.dirty {
					require.NoError(t, os.WriteFile(untracked, []byte(checkoutWork), 0o600))
				}
				if tc.attachmentsUnreadable {
					require.NoError(t, os.WriteFile(state.AttachmentsDir(), []byte("keep this file"), 0o600))
				}
			}
			var events []string
			core := &fakeHerdrDownClient{events: &events, terminals: []hc.Terminal{{
				Address: "t1", State: hc.StateLive,
				Labels: map[string]string{"highbay.managed": "true", "highbay.project": state.Record.ID},
			}}}
			if tc.killErr != nil || tc.removeErr != nil {
				second := core.terminals[0]
				second.Address = "t2"
				core.terminals = append(core.terminals, second)
			}
			var dials int
			runtime.stopHerdr = func(context.Context) (herdrDownClient, error) {
				dials++
				if tc.restart && dials == 2 {
					stopped = serveFixtureIdentity(t, state, testBuild(t))
				}
				if tc.late {
					return &resetReviewHerdr{
						fakeHerdrDownClient: core, changeReview: changeReview,
						killErr: tc.killErr, removeErr: tc.removeErr, closeErr: tc.closeErr,
					}, nil
				}
				return core, nil
			}
			runtime.consoleInput = func() (io.Reader, bool) {
				if !tc.late {
					changeReview()
				}
				return strings.NewReader("shop\n"), true
			}

			var preview bytes.Buffer
			err = runtime.reset(nil, &preview)
			t.Logf("highbay: %v", err)
			switch {
			case tc.dirty:
				require.ErrorContains(t, err, "has uncommitted or untracked files")
				assert.ErrorContains(t, err, filepath.Dir(untracked))
				assert.ErrorContains(t, err, "Commit or remove them, then run highbay reset again")
				assert.NotErrorIs(t, err, project.ErrResetScopeChanged)
				assert.Contains(t, preview.String(), "1 checkout Highbay made")
				kept, readErr := os.ReadFile(untracked)
				require.NoError(t, readErr)
				assert.Equal(t, checkoutWork, string(kept))
			case tc.removeErr != nil:
				require.ErrorIs(t, err, tc.removeErr)
				assert.ErrorContains(t, err, "remove Highbay terminal t2")
				assert.Contains(t, events, "hc.rm:t1")
				if tc.closeErr != nil {
					assert.ErrorIs(t, err, tc.closeErr)
				}
			case tc.killErr != nil:
				require.ErrorIs(t, err, tc.killErr)
				assert.ErrorContains(t, err, "stop Highbay terminal t2")
				assert.Contains(t, events, "hc.rm:t1")
				assert.NotContains(t, events, "hc.rm:t2")
			case tc.attachmentsUnreadable:
				require.ErrorContains(t, err, state.AttachmentsDir())
				assert.ErrorContains(t, err, "To try the reset again, run highbay reset and review the current state.")
				assert.FileExists(t, state.AttachmentsDir())
			case tc.stopRefused:
				require.ErrorContains(t, err, "could not confirm that this project's server stopped")
				assert.NotContains(t, events, "hc.list:all")
			case tc.restart:
				require.ErrorContains(t, err, "project restarted during shutdown")
				assert.NotContains(t, events, "hc.list:all")
			default:
				require.ErrorIs(t, err, project.ErrResetScopeChanged)
			}
			assert.ErrorContains(t, err, "kept the saved project and its checkouts")
			assert.NotContains(t, err.Error(), "nothing was removed")
			assert.Contains(t, preview.String(), "1 saved working-copy review")
			assert.FileExists(t, filepath.Join(state.Dir, "project.json"))
			saved, readErr := os.ReadFile(buildPath)
			require.NoError(t, readErr)
			if tc.stopRefused || tc.restart {
				assert.Equal(t, original, saved)
			} else {
				assert.Equal(t, replacement, saved)
			}
			select {
			case <-stopped:
				assert.True(t, tc.late && !tc.stopRefused && !tc.restart, "the CLI stopped the fixture server")
			default:
				assert.True(t, !tc.late || tc.stopRefused || tc.restart, "the CLI should have confirmed the late stop")
			}
			if tc.confirmStops != "" {
				assert.Contains(t, events, "hc.kill:t1")
				assert.ErrorContains(t, err, "Reset stopped "+tc.confirmStops+".")
			} else if !tc.late {
				assert.NotContains(t, events, "hc.list:all", "the CLI never began terminal shutdown")
				assert.ErrorContains(t, err, "Reset stopped no server or agent.")
			} else {
				assert.NotContains(t, err.Error(), "Reset stopped")
			}
			if tc.reopen {
				assert.ErrorContains(t, err, "Run highbay to reopen the project")
			} else {
				assert.NotContains(t, err.Error(), "Run highbay to reopen the project")
			}
		})
	}
}

// TestResetPreviewNamesWhatItRemovesStopsAndKeeps checks the preview's
// Removes, Stops and Leaves lines for each combination of saved and running
// work and of files finished checks left.
func TestResetPreviewNamesWhatItRemovesStopsAndKeeps(t *testing.T) {
	agent := func(address, role string) hc.Terminal {
		return hc.Terminal{Address: address, State: hc.StateLive, Labels: map[string]string{"highbay.role": role}}
	}
	cases := []struct {
		name    string
		scope   project.ResetScope
		running stoppedScope
		removes string
		stops   string
		leaves  string
		warning string
		// absent strings must never appear in the rendered preview.
		absent []string
	}{
		{name: "nothing running",
			scope:   project.ResetScope{Settings: []string{"verification", "promotion"}, Attachments: 2, Checkouts: []string{"a"}},
			removes: "its verification and promotion settings; 2 attached files; 1 checkout Highbay made (the commits stay in Git).\n"},
		{name: "a server and agents",
			scope: project.ResetScope{Checkouts: []string{"a", "b"}},
			running: stoppedScope{client: &genproject.Client{},
				agents: []hc.Terminal{agent("t1", "guide"), agent("t2", "builder"), agent("t3", "builder")}},
			removes: "the credentials its agents use; 2 checkouts Highbay made (the commits stay in Git).\n",
			stops:   "Stops:   Highbay's server for this project, and its Architect and 2 Builders in Herdr.\n"},
		{name: "only a server", running: stoppedScope{client: &genproject.Client{}},
			removes: "the credentials its agents use.\n", stops: "Stops:   Highbay's server for this project.\n"},
		{name: "files finished checks left",
			scope:   project.ResetScope{KeptCheckFiles: []string{"a"}, UnconfirmedCheckFiles: []string{"b", "c"}},
			removes: "the credentials its agents use.\n",
			leaves: "Leaves:  temporary files from 1 check that Highbay couldn't remove; any temporary files " +
				"that remain from 2 checks whose removal Highbay couldn't confirm.\n"},
		{name: "only unconfirmed check files", scope: project.ResetScope{UnconfirmedCheckFiles: []string{"b"}},
			removes: "the credentials its agents use.\n",
			leaves:  "Leaves:  any temporary files that remain from 1 check whose removal Highbay couldn't confirm.\n"},
		{name: "one working-copy review with escaped preparation path",
			scope: project.ResetScope{WorkingCopyReviews: controlplane.WorkingCopyResetSummary{
				Reviews: []controlplane.WorkingCopyResetReview{{
					ID:                "rev-1",
					Kind:              "setup_hold",
					Folder:            ".highbay-tests",
					PreparationStage:  "highbay-preparation-1",
					PreparationFolder: "/work/my \"shop\"\nrepo/.git/highbay-preparation-1",
				}},
			}},
			removes: "the credentials its agents use; 1 saved working-copy review.\n",
			leaves: "Leaves:\n" +
				"  - working-copy files on disk (if present) for: \".highbay-tests\"\n" +
				"  - any staged edits Git holds inside the repository's Git directory\n" +
				"  - 1 earlier restoration attempt folder on disk:\n" +
				`      "/work/my \"shop\"\nrepo/.git/highbay-preparation-1"` + "\n",
			warning: "\nWarning:\n" +
				"  Reset removes access to Highbay recovery actions for open reviews.\n" +
				"  Save any uncommitted or staged edits before confirming; if a working-copy folder is missing, later Git cleanup such as git worktree prune can discard its worktree record and staged edits.\n" +
				"  Check the restoration attempt paths listed above for files to keep before confirming.\n\n",
			absent: []string{"remove them manually", "unlocated restoration attempt"}},
		{name: "multiple working-copy reviews with long paths, unlocated attempt, and kept check files",
			scope: project.ResetScope{
				KeptCheckFiles: []string{"check-1"},
				WorkingCopyReviews: controlplane.WorkingCopyResetSummary{
					Reviews: []controlplane.WorkingCopyResetReview{
						{
							ID:                "rev-1",
							Kind:              "setup_hold",
							Folder:            ".highbay-tests",
							PreparationStage:  "highbay-preparation-1",
							PreparationFolder: "/work/very-long-organization-name/payments-service-monorepo/.git/highbay-preparation-0123456789abcdef",
						},
						{
							ID:                   "rev-2",
							Kind:                 "branch_update",
							Folder:               ".highbay-build",
							PreparationStage:     "highbay-recreate-2",
							PreparationUnlocated: true,
						},
						{
							ID:                "rev-3",
							Kind:              "branch_update",
							Folder:            ".highbay-build-2",
							PreparationStage:  "highbay-recreate-3",
							PreparationFolder: "/work/very-long-organization-name/payments-service-monorepo/.git/worktrees/.highbay-build-2/highbay-recreate-3",
						},
					},
				},
			},
			removes: "the credentials its agents use; 3 saved working-copy reviews.\n",
			leaves: "Leaves:\n" +
				"  - temporary files from 1 check that Highbay couldn't remove\n" +
				"  - working-copy files on disk (if present) for: \".highbay-build\", \".highbay-build-2\", \".highbay-tests\"\n" +
				"  - any staged edits Git holds inside the repository's Git directory\n" +
				"  - 2 earlier restoration attempt folders on disk:\n" +
				"      \"/work/very-long-organization-name/payments-service-monorepo/.git/highbay-preparation-0123456789abcdef\"\n" +
				"      \"/work/very-long-organization-name/payments-service-monorepo/.git/worktrees/.highbay-build-2/highbay-recreate-3\"\n" +
				"  - any files remaining from 1 earlier restoration attempt whose folder Highbay couldn't locate\n",
			warning: "\nWarning:\n" +
				"  Reset removes access to Highbay recovery actions for open reviews.\n" +
				"  Save any uncommitted or staged edits before confirming; if a working-copy folder is missing, later Git cleanup such as git worktree prune can discard its worktree record and staged edits.\n" +
				"  Check the restoration attempt paths listed above for files to keep before confirming.\n" +
				"  Check the repository's Git directory for any unlocated restoration attempt folders with files to keep.\n\n",
			absent: []string{"remove them manually"}},
		{name: "unreadable build state warns separately and never claims build state is left behind",
			scope:   project.ResetScope{WorkingCopyReviews: controlplane.WorkingCopyResetSummary{Unreadable: true}},
			removes: "the credentials its agents use; the unreadable saved build state.\n",
			warning: "\nWarning:\n" +
				"  Highbay couldn't read this project's saved build state, so it couldn't check for open working-copy reviews or earlier restoration attempt folders.\n" +
				"  Reset still deletes that record, and any saved working-copy reviews in it will be lost permanently.\n" +
				"  Before confirming, save any uncommitted or staged edits from Builder or Tester working copies, and check git worktree list for missing folders whose staged edits later Git cleanup can discard.\n" +
				"  Also check the repository's Git directory for any earlier restoration attempt folders with files to keep.\n\n",
			absent: []string{"Leaves:", "Leaves:  saved build state", "removing them manually"}},
		{name: "unreadable build state alongside kept check files leaves only check files",
			scope: project.ResetScope{
				KeptCheckFiles:     []string{"check-1"},
				WorkingCopyReviews: controlplane.WorkingCopyResetSummary{Unreadable: true},
			},
			removes: "the credentials its agents use; the unreadable saved build state.\n",
			leaves:  "Leaves:  temporary files from 1 check that Highbay couldn't remove.\n",
			warning: "\nWarning:\n" +
				"  Highbay couldn't read this project's saved build state, so it couldn't check for open working-copy reviews or earlier restoration attempt folders.\n" +
				"  Reset still deletes that record, and any saved working-copy reviews in it will be lost permanently.\n" +
				"  Before confirming, save any uncommitted or staged edits from Builder or Tester working copies, and check git worktree list for missing folders whose staged edits later Git cleanup can discard.\n" +
				"  Also check the repository's Git directory for any earlier restoration attempt folders with files to keep.\n\n",
			absent: []string{"saved build state that Highbay couldn't read", "removing them manually"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			preview := resetPreview("/work/shop", tc.scope, tc.running)
			assert.True(t, strings.HasPrefix(preview, "Reset Highbay for the project in /work/shop. This cannot be undone.\n\n"))
			assert.Contains(t, preview, tc.removes)
			if tc.stops == "" {
				assert.NotContains(t, preview, "Stops:")
			} else {
				assert.Contains(t, preview, tc.stops)
			}
			if tc.leaves == "" {
				assert.NotContains(t, preview, "Leaves:")
			} else {
				assert.Contains(t, preview, tc.leaves)
			}
			if tc.warning == "" {
				assert.NotContains(t, preview, "Warning:")
			} else {
				assert.Contains(t, preview, tc.warning)
			}
			for _, forbidden := range tc.absent {
				assert.NotContains(t, preview, forbidden)
			}
		})
	}
}

// List adds late to the terminal table before a listing of every terminal.
func (c lateAgentHerdr) List(ctx context.Context, req hc.ListRequest) ([]hc.Terminal, error) {
	if req.All && !slices.ContainsFunc(c.terminals, func(term hc.Terminal) bool { return term.Address == c.late.Address }) {
		c.terminals = append(c.terminals, c.late)
	}
	return c.fakeHerdrDownClient.List(ctx, req)
}

// List publishes the changed review at the point where the CLI already
// stopped the server but has not yet removed any saved state.
func (c *resetReviewHerdr) List(ctx context.Context, req hc.ListRequest) ([]hc.Terminal, error) {
	if req.All {
		c.cleaning = true
		c.changeReview()
	}
	return c.fakeHerdrDownClient.List(ctx, req)
}

// Kill can fail to confirm the second terminal ended after the first was removed.
func (c *resetReviewHerdr) Kill(ctx context.Context, address string) (hc.Terminal, error) {
	if address == "t2" && c.killErr != nil {
		return hc.Terminal{}, c.killErr
	}
	return c.fakeHerdrDownClient.Kill(ctx, address)
}

// Remove can refuse after Kill has already confirmed the program stopped.
func (c *resetReviewHerdr) Remove(ctx context.Context, address string) error {
	if address == "t2" && c.removeErr != nil {
		return c.removeErr
	}
	return c.fakeHerdrDownClient.Remove(ctx, address)
}

// Close can fail after the shutdown listing and terminal cleanup.
func (c *resetReviewHerdr) Close() error {
	err := c.fakeHerdrDownClient.Close()
	if c.cleaning {
		return errors.Join(err, c.closeErr)
	}
	return err
}
