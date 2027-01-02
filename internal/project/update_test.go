// These tests cover the server's version reports and the in-place update,
// with stand-ins for the release source, the installer and the replacement.
package project

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/selfexe"
	"github.com/goadesign/highbay/internal/selfupdate"
)

// fakeUpdates stands in for the composition root's release bindings and
// records what the server asked of them.
type fakeUpdates struct {
	// latest and latestErr are what Latest returns.
	latest    selfupdate.Release
	latestErr error
	// manual is the command CanAutoUpdate reports; empty means the
	// installation can be updated in place.
	manual string
	// installErr, prepareErr, bindErr and replaceErr fail those steps;
	// replaceErr is a handoff the build could not prepare.
	installErr, prepareErr, bindErr, replaceErr error
	// installed is the digest of the build the installed path holds.
	installed string
	// busy is the control plane work running before the release is
	// installed, and busyAtReplace the work running once it is set up.
	busy, busyAtReplace controlplane.ProjectWork
	// teamBusy and teamBusyAtReplace hold the team lock at those two points.
	teamBusy, teamBusyAtReplace bool
	// startHeld has a highbay command hold the project's start lock while
	// the server decides, as highbay update does from before it asks until
	// the new server answers.
	startHeld bool
	// duringReplace runs inside the replacement, while the server holds the
	// team lock to decide it.
	duringReplace func()
	// start is the start lock the server handed to the replacement, which
	// only a build replacement takes.
	start *Lock
	// model is the model state the control plane passes to the
	// replacement, and handoff what the server handed the replacement.
	model   controlplane.ModelState
	handoff Handoff
	// calls records the steps in order.
	calls []string
}

// fakeRelease stands in for a release the installer installed or the build
// at the installed path, recording
// what the server did with it in its fakeUpdates' calls.
type fakeRelease struct {
	// updates is the stand-in that installed it.
	updates *fakeUpdates
}

// updateWork stands in for the control plane's work as an update reads it:
// the work its fakeUpdates says is running at each point.
type updateWork struct {
	// updates says which work is running.
	updates *fakeUpdates
	// server is the server whose team lock a running team operation holds.
	server *Server
}

// bind gives server the stand-ins, reporting version.
func (f *fakeUpdates) bind(server *Server, version string) {
	server.BindUpdates(UpdateDependencies{
		Version: version,
		Latest: func(context.Context) (selfupdate.Release, error) {
			f.calls = append(f.calls, "latest")
			return f.latest, f.latestErr
		},
		CanAutoUpdate: func() (bool, string) { return f.manual == "", f.manual },
		Install: func(_ context.Context, version string) (InstalledRelease, error) {
			f.calls = append(f.calls, "install "+version)
			if f.installErr != nil {
				return nil, f.installErr
			}
			return fakeRelease{updates: f}, nil
		},
		BindInstalled: func() (ReplacementBuild, string, error) {
			f.calls = append(f.calls, "bind")
			if f.bindErr != nil {
				return nil, "", f.bindErr
			}
			return fakeRelease{updates: f}, f.installed, nil
		},
	})
	server.BindShutdownWork(updateWork{updates: f, server: server})
}

// Prepare records the setup and fails it as the stand-in says.
func (r fakeRelease) Prepare(context.Context) error {
	r.updates.calls = append(r.updates.calls, "prepare")
	return r.updates.prepareErr
}

// Replace records the replacement, the start lock and the handoff it
// receives, and runs the case's step inside it. With replaceErr it keeps
// neither, as a build that could not prepare the handoff changes nothing.
func (r fakeRelease) Replace(start *Lock, handoff Handoff) error {
	r.updates.calls = append(r.updates.calls, "replace")
	if r.updates.replaceErr != nil {
		return r.updates.replaceErr
	}
	r.updates.start, r.updates.handoff = start, handoff
	if r.updates.duringReplace != nil {
		r.updates.duringReplace()
	}
	return nil
}

// Close records that the server gave the release up.
func (r fakeRelease) Close() error {
	r.updates.calls = append(r.updates.calls, "close")
	return nil
}

// StopWhileIdle is not part of an update.
func (updateWork) StopWhileIdle(
	context.Context, func(controlplane.WorkGeneration) bool,
) (bool, controlplane.ProjectWork, error) {
	return false, controlplane.NoProjectWork, errors.New("an update does not stop the server while idle")
}

// InterruptedWork reports the work running before the release is installed.
func (w updateWork) InterruptedWork() controlplane.ProjectWork {
	return w.updates.busy
}

// ReplaceWhileIdle refuses for the work running once the release is set up,
// and otherwise lets the server decide, holding the team lock when a team
// operation runs.
func (w updateWork) ReplaceWhileIdle(replace func(controlplane.ModelState) bool) (bool, controlplane.ProjectWork) {
	if w.updates.busyAtReplace != controlplane.NoProjectWork {
		return false, w.updates.busyAtReplace
	}
	if w.updates.teamBusyAtReplace {
		w.server.team.Lock()
		defer w.server.team.Unlock()
	}
	return replace(w.updates.model), controlplane.NoProjectWork
}

// callerOf returns a context for one kind of caller of the project's owner.
func callerOf(state *State, kind controlplane.CallerKind) context.Context {
	return controlplane.WithPrincipal(context.Background(), controlplane.Principal{ID: state.Record.Owner, CallerID: string(kind), Kind: kind})
}

// TestServerReportsItsVersion checks where the running version and the page
// build are reported: to the highbay command with the project's identity,
// and to the page with its session.
func TestServerReportsItsVersion(t *testing.T) {
	for _, test := range []struct {
		name  string
		bound string
		want  string
	}{
		{name: "a release", bound: "v0.5.0", want: "v0.5.0"},
		{name: "a build that reports no version", bound: "", want: "(devel)"},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, _ := teamServer(t)
			(&fakeUpdates{}).bind(server, test.bound)
			identity, err := server.Identity(teamContext(server.state))
			require.NoError(t, err)
			assert.Equal(t, test.want, identity.Version)
			session := browserSession(t, server)
			assert.Equal(t, test.want, session.Version)
			assert.Equal(t, controlplane.ViewsPageScriptSHA256, session.UIBuild)
			assert.NotEmpty(t, session.UIBuild)
			assert.NotContains(t, session.UIBuild, "'", "the digest is reported without its policy quoting")
		})
	}
}

// TestGetUpdateStatus checks what the page learns about releases.
func TestGetUpdateStatus(t *testing.T) {
	release := selfupdate.Release{Version: "0.5.1", URL: "https://github.com/goadesign/highbay/releases/tag/v0.5.1"}
	manual := "npm install -g @goadesign/highbay@latest"
	for _, test := range []struct {
		name    string
		version string
		updates fakeUpdates
		want    *genproject.UpdateStatusResult
	}{
		{
			name: "a newer release", version: "v0.5.0", updates: fakeUpdates{latest: release},
			want: &genproject.UpdateStatusResult{CurrentVersion: "v0.5.0", LatestVersion: "v0.5.1", UpdateAvailable: true, ReleaseURL: release.URL, CanAutoUpdate: true},
		},
		{
			name: "the same release", version: "v0.5.1", updates: fakeUpdates{latest: release},
			want: &genproject.UpdateStatusResult{CurrentVersion: "v0.5.1", LatestVersion: "v0.5.1", ReleaseURL: release.URL, CanAutoUpdate: true},
		},
		{
			name: "a release older than the running one", version: "v0.6.0", updates: fakeUpdates{latest: release},
			want: &genproject.UpdateStatusResult{CurrentVersion: "v0.6.0", LatestVersion: "v0.5.1", ReleaseURL: release.URL, CanAutoUpdate: true},
		},
		{
			name: "an installation that updates another way", version: "v0.5.0", updates: fakeUpdates{latest: release, manual: manual},
			want: &genproject.UpdateStatusResult{CurrentVersion: "v0.5.0", LatestVersion: "v0.5.1", UpdateAvailable: true, ReleaseURL: release.URL, ManualCommand: &manual},
		},
		{
			name: "a development build", version: "", updates: fakeUpdates{latest: release, manual: "go install github.com/goadesign/highbay/cmd/highbay@latest"},
			want: &genproject.UpdateStatusResult{
				CurrentVersion: "(devel)", LatestVersion: "v0.5.1", ReleaseURL: release.URL,
				ManualCommand: func() *string {
					command := "go install github.com/goadesign/highbay/cmd/highbay@latest"
					return &command
				}(),
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			server, _ := teamServer(t)
			test.updates.bind(server, test.version)
			status, err := server.GetUpdateStatus(userContext(server.state))
			require.NoError(t, err)
			assert.Equal(t, test.want, status)
		})
	}

	t.Run("the release cannot be read", func(t *testing.T) {
		server, _ := teamServer(t)
		(&fakeUpdates{latestErr: errors.New("GET https://api.invalid/private-path: 503")}).bind(server, "v0.5.0")
		_, err := server.GetUpdateStatus(userContext(server.state))
		assert.Equal(t, "release_unavailable", errorName(err))
		assert.NotContains(t, err.Error(), "private-path", "what the release server answered stays out of the refusal")
	})

	t.Run("a server without release bindings", func(t *testing.T) {
		server, _ := teamServer(t)
		_, err := server.GetUpdateStatus(userContext(server.state))
		assert.Equal(t, "release_unavailable", errorName(err))
	})

	for _, kind := range []controlplane.CallerKind{controlplane.CallerManagement, controlplane.CallerGuide, controlplane.CallerBuilder, controlplane.CallerTestWriter} {
		t.Run("refused for "+string(kind), func(t *testing.T) {
			server, _ := teamServer(t)
			updates := &fakeUpdates{}
			updates.bind(server, "v0.5.0")
			_, err := server.GetUpdateStatus(callerOf(server.state, kind))
			assert.Equal(t, "forbidden", errorName(err))
			assert.Empty(t, updates.calls)
		})
	}
}

// TestApplyUpdate checks each outcome of installing a release in place.
func TestApplyUpdate(t *testing.T) {
	apply := func(t *testing.T, updates *fakeUpdates, running, version string, kind controlplane.CallerKind) (*genproject.ApplyUpdateResult, error) {
		t.Helper()
		server, _ := teamServer(t)
		updates.bind(server, running)
		if updates.teamBusy {
			server.team.Lock()
			defer server.team.Unlock()
		}
		if updates.startHeld {
			opening, err := server.state.TryStartLock()
			require.NoError(t, err)
			require.NotNil(t, opening)
			defer func() { assert.NoError(t, opening.Close()) }()
		}
		t.Cleanup(func() {
			if updates.start != nil {
				assert.NoError(t, updates.start.Close())
			}
		})
		return server.ApplyUpdate(callerOf(server.state, kind), &genproject.ApplyUpdatePayload{Version: version})
	}

	for _, kind := range []controlplane.CallerKind{controlplane.CallerUser, controlplane.CallerManagement} {
		t.Run("installs, prepares and replaces for "+string(kind), func(t *testing.T) {
			updates := &fakeUpdates{}
			result, err := apply(t, updates, "v0.5.0", "v0.5.1", kind)
			require.NoError(t, err)
			assert.Equal(t, &genproject.ApplyUpdateResult{Status: "restarting", Version: "v0.5.1"}, result)
			assert.Equal(t, []string{"install 0.5.1", "prepare", "replace"}, updates.calls,
				"the release is kept, with the installer's lock, for the replacement")
		})
	}

	t.Run("the update route checks the browser build before installing", func(t *testing.T) {
		server, _ := teamServer(t)
		updates := &fakeUpdates{}
		updates.bind(server, "v0.5.0")
		page := browserSession(t, server)
		handler := server.Handler(http.NotFoundHandler())
		request := func(token string) *http.Request {
			r := httptest.NewRequest(http.MethodPost, server.state.Origin()+"/project/update",
				strings.NewReader(`{"version":"0.5.1"}`))
			r.Header.Set("Authorization", "Bearer "+token)
			r.Header.Set("Content-Type", "application/json")
			return r
		}
		fromEarlierPage := request(page.Session)
		fromEarlierPage.Header.Set("Sec-Fetch-Site", "same-origin")
		fromEarlierPage.Header.Set("Origin", server.state.Origin())
		fromEarlierPage.Header.Set("Highbay-UI-Build", "earlier-page")
		refused := httptest.NewRecorder()
		handler.ServeHTTP(refused, fromEarlierPage)
		assert.Equal(t, http.StatusConflict, refused.Code)
		assert.Contains(t, refused.Body.String(), "ui_build_changed")
		assert.Empty(t, updates.calls)

		accepted := httptest.NewRecorder()
		handler.ServeHTTP(accepted, request(server.management))
		assert.Equal(t, http.StatusOK, accepted.Code)
		assert.Equal(t, []string{"install 0.5.1", "prepare", "replace"}, updates.calls)
	})

	t.Run("replaces while the highbay update command holds the start lock", func(t *testing.T) {
		updates := &fakeUpdates{startHeld: true}
		result, err := apply(t, updates, "v0.5.0", "v0.5.1", controlplane.CallerManagement)
		require.NoError(t, err)
		assert.Equal(t, &genproject.ApplyUpdateResult{Status: "restarting", Version: "v0.5.1"}, result)
		assert.Equal(t, []string{"install 0.5.1", "prepare", "replace"}, updates.calls)
		assert.Nil(t, updates.start, "an update passes no start lock on: the command that asked holds it")
	})

	t.Run("keeps open pages signed in while it is replaced", func(t *testing.T) {
		server, _ := teamServer(t)
		(&fakeUpdates{}).bind(server, "v0.5.0")
		_, err := server.ApplyUpdate(userContext(server.state), &genproject.ApplyUpdatePayload{Version: "0.5.1"})
		require.NoError(t, err)
		request := httptest.NewRequest(http.MethodGet, server.state.Origin()+"/project/identity", nil)
		request.Header.Set("Authorization", "Bearer "+server.management)
		_, err = server.Authenticate(request)
		assert.NoError(t, err, "a request during the replacement is not refused as a sign-out")
	})

	t.Run("hands the open pages' sessions and the model state over, then issues no session", func(t *testing.T) {
		server, _ := teamServer(t)
		open := browserSession(t, server)
		link, err := server.newBrowserLink()
		require.NoError(t, err)
		gateway := genhighbay.NewModelEndpointGateway(&genhighbay.ModelGateway{GatewayAddr: "127.0.0.1:9000"})
		updates := &fakeUpdates{model: controlplane.ModelState{Connection: gateway}}
		updates.bind(server, "v0.5.0")
		_, err = server.ApplyUpdate(userContext(server.state), &genproject.ApplyUpdatePayload{Version: "0.5.1"})
		require.NoError(t, err)
		assert.Len(t, updates.handoff.Sessions, 1)
		assert.Contains(t, updates.handoff.Sessions, open.Session)
		assert.Equal(t, updates.model, updates.handoff.Model)
		_, err = server.ExchangeBrowserLink(t.Context(), &genproject.ExchangeBrowserLinkPayload{
			Link: link.URL[len(server.state.Origin()+"/views#link="):],
		})
		assert.ErrorContains(t, err, "being replaced", "a session issued now would be unknown to the next server")
	})

	t.Run("refused: the handoff cannot be prepared, and the server keeps serving", func(t *testing.T) {
		server, _ := teamServer(t)
		updates := &fakeUpdates{replaceErr: errors.New("no room for 1048577 bytes")}
		updates.bind(server, "v0.5.0")
		user := userContext(server.state)
		_, err := server.ApplyUpdate(user, &genproject.ApplyUpdatePayload{Version: "0.5.1"})
		assert.Equal(t, "conflict", errorName(err))
		assert.ErrorContains(t, err, "v0.5.1 is installed, but this server still runs v0.5.0 because it could not pass its open pages' sign-ins and model settings")
		assert.ErrorContains(t, err, "run highbay stop, then highbay")
		assert.Equal(t, []string{"install 0.5.1", "prepare", "replace", "close"}, updates.calls)
		browserSession(t, server)
		selected := &genhighbay.RoleAgentModel{Client: "claude", Program: "/bin/claude"}
		assert.NoError(t, server.SetAgentPermissions(user, "builder", selected, false), "the team still takes work")
		updates.replaceErr = nil
		result, err := server.ApplyUpdate(user, &genproject.ApplyUpdatePayload{Version: "0.5.1"})
		require.NoError(t, err, "the update can be asked for again")
		assert.Equal(t, "restarting", result.Status)
	})

	t.Run("refuses team work that waited for the replacement", func(t *testing.T) {
		server, fakes := teamServer(t)
		user := userContext(server.state)
		selected := &genhighbay.RoleAgentModel{Client: "claude", Program: "/bin/claude"}
		require.NoError(t, server.SetAgentPermissions(user, "builder", selected, false))
		buildTeam(t, server)
		err := server.StartBuildWorkers(user, fixtureBuildTargetID)
		require.NoError(t, err)
		kills, removes, runs := len(fakes.core.kills), len(fakes.core.removes), len(fakes.core.runs)
		waited := make(chan error, 2)
		updates := &fakeUpdates{duringReplace: func() {
			// Each request starts while the decision holds the team lock, so
			// it takes the lock only after the update committed, with a
			// request context that stays live through the drain.
			go func() {
				waited <- restartRoleError(server, user, &genhighbay.RestartTeamRolePayload{
					Role: "builder", ManagedTerminalIDs: []string{"t1"},
				})
			}()
			go func() { waited <- server.SetAgentPermissions(user, "builder", selected, true) }()
		}}
		updates.bind(server, "v0.5.0")
		result, err := server.ApplyUpdate(user, &genproject.ApplyUpdatePayload{Version: "0.5.1"})
		require.NoError(t, err)
		assert.Equal(t, "restarting", result.Status)
		for range 2 {
			assert.Equal(t, "team_unavailable", errorName(<-waited), "the team takes no new work once the update commits")
		}
		assert.Len(t, fakes.core.kills, kills, "no agent is ended")
		assert.Len(t, fakes.core.removes, removes)
		assert.Len(t, fakes.core.runs, runs, "and none is started")
		assert.Equal(t, checksOn(), server.state.Record.SavedChoices["builder"].Permission,
			"the permission edit is not saved")
	})

	t.Run("accepts the version without its prefix", func(t *testing.T) {
		updates := &fakeUpdates{}
		result, err := apply(t, updates, "v0.5.0", "0.5.1", controlplane.CallerUser)
		require.NoError(t, err)
		assert.Equal(t, "v0.5.1", result.Version)
	})

	t.Run("the running server already is that version", func(t *testing.T) {
		updates := &fakeUpdates{}
		result, err := apply(t, updates, "v0.5.1", "v0.5.1", controlplane.CallerUser)
		require.NoError(t, err)
		assert.Equal(t, &genproject.ApplyUpdateResult{Status: "up_to_date", Version: "v0.5.1"}, result)
		assert.Empty(t, updates.calls, "nothing is installed")
	})

	t.Run("a development build installs the release it is asked for", func(t *testing.T) {
		updates := &fakeUpdates{}
		result, err := apply(t, updates, "", "v0.5.1", controlplane.CallerUser)
		require.NoError(t, err)
		assert.Equal(t, "restarting", result.Status)
	})

	for _, refused := range []struct {
		name    string
		updates fakeUpdates
		version string
		want    string
		calls   []string
		says    string
	}{
		{name: "a version that is not three numbers", version: "latest", want: "unprocessable", says: "three numbers"},
		{name: "a pre-release", version: "v0.5.1-rc1", want: "unprocessable"},
		{
			name: "an installation that updates another way", updates: fakeUpdates{manual: "npx @goadesign/highbay@latest"},
			version: "v0.5.1", want: "conflict", says: "npx @goadesign/highbay@latest",
		},
		{
			name:    "the release cannot be fetched",
			updates: fakeUpdates{installErr: fmt.Errorf("%w: GET /private-path: 404", selfupdate.ErrReleaseUnavailable)},
			version: "v0.5.1", want: "release_unavailable", calls: []string{"install 0.5.1"},
		},
		{
			name:    "the installed executable is already newer",
			updates: fakeUpdates{installErr: fmt.Errorf("%w: /private-path reports v0.6.0", selfupdate.ErrWouldDowngrade)},
			version: "v0.5.1", want: "conflict", calls: []string{"install 0.5.1"}, says: "already newer",
		},
		{
			name:    "the installation fails",
			updates: fakeUpdates{installErr: errors.New("rename /private-path: permission denied")},
			version: "v0.5.1", want: "conflict", calls: []string{"install 0.5.1"}, says: "highbay update",
		},
		{
			name: "this system does not let the server run its copy of the release",
			updates: fakeUpdates{installErr: fmt.Errorf("%w: %w: /private-path: permission denied",
				selfexe.ErrCopyRefused, selfexe.ErrExecuteDenied)},
			version: "v0.5.1", want: "conflict", calls: []string{"install 0.5.1"},
			says: "Highbay v0.5.1 is installed, but this server still runs v0.5.0 because this system did not allow it to run the new version from the project's state folder; to start v0.5.1, run highbay stop, then highbay",
		},
		{
			name: "this system cannot check that the server may run the installed release",
			updates: fakeUpdates{installErr: fmt.Errorf("%w for the installed highbay: /private-path: function not implemented",
				selfexe.ErrExecuteCheckUnavailable)},
			version: "v0.5.1", want: "conflict", calls: []string{"install 0.5.1"},
			says: "because this system could not check that it may run the installed highbay; once highbay version reports v0.5.1 in a terminal, run highbay stop, then highbay",
		},
		{
			name:    "the new build's setup fails",
			updates: fakeUpdates{prepareErr: errors.New("/private-path up --yes did not finish")},
			version: "v0.5.1", want: "conflict", calls: []string{"install 0.5.1", "prepare", "close"}, says: "highbay up",
		},
		{
			name: "a check is running", updates: fakeUpdates{busy: "check"},
			version: "v0.5.1", want: "conflict", says: "cannot update while a check or repair is running",
		},
		{
			name: "a team operation is running", updates: fakeUpdates{teamBusy: true},
			version: "v0.5.1", want: "conflict", says: "cannot update while a team operation is running",
		},
		{
			name: "a build starts preparing while the release is set up", updates: fakeUpdates{busyAtReplace: "build_preparation"},
			version: "v0.5.1", want: "conflict", calls: []string{"install 0.5.1", "prepare", "close"},
			says: "Highbay v0.5.1 is installed, but this server still runs v0.5.0 because a build is being prepared",
		},
		{
			name: "a team operation starts while the release is set up", updates: fakeUpdates{teamBusyAtReplace: true},
			version: "v0.5.1", want: "conflict", calls: []string{"install 0.5.1", "prepare", "close"},
			says: "still runs v0.5.0 because a team operation is running",
		},
	} {
		t.Run("refused: "+refused.name, func(t *testing.T) {
			_, err := apply(t, &refused.updates, "v0.5.0", refused.version, controlplane.CallerUser)
			assert.Equal(t, refused.want, errorName(err))
			require.Error(t, err)
			assert.Contains(t, err.Error(), refused.says)
			assert.NotContains(t, err.Error(), "private-path", "a dependency's own text stays out of the refusal")
			assert.Equal(t, refused.calls, refused.updates.calls, "a refused update gives the release up and does not replace the server")
		})
	}

	t.Run("refused: a server that cannot read its work", func(t *testing.T) {
		server, _ := teamServer(t)
		updates := &fakeUpdates{}
		updates.bind(server, "v0.5.0")
		server.BindShutdownWork(nil)
		_, err := server.ApplyUpdate(userContext(server.state), &genproject.ApplyUpdatePayload{Version: "0.5.1"})
		assert.Equal(t, "conflict", errorName(err))
		assert.ErrorContains(t, err, "cannot confirm what work it is running")
		assert.Empty(t, updates.calls, "nothing is installed")
	})

	for _, kind := range []controlplane.CallerKind{controlplane.CallerGuide, controlplane.CallerBuilder, controlplane.CallerTestWriter} {
		t.Run("refused for "+string(kind), func(t *testing.T) {
			updates := &fakeUpdates{}
			_, err := apply(t, updates, "v0.5.0", "v0.5.1", kind)
			assert.Equal(t, "forbidden", errorName(err))
			assert.Empty(t, updates.calls)
		})
	}

	t.Run("one update at a time, and none once the server is being replaced", func(t *testing.T) {
		server, _ := teamServer(t)
		updates := &fakeUpdates{}
		updates.bind(server, "v0.5.0")
		user := userContext(server.state)
		// A refused update leaves the next one free to run.
		updates.prepareErr = errors.New("setup failed")
		_, err := server.ApplyUpdate(user, &genproject.ApplyUpdatePayload{Version: "0.5.1"})
		require.Equal(t, "conflict", errorName(err))
		updates.prepareErr = nil
		_, err = server.ApplyUpdate(user, &genproject.ApplyUpdatePayload{Version: "0.5.1"})
		require.NoError(t, err)
		_, err = server.ApplyUpdate(user, &genproject.ApplyUpdatePayload{Version: "0.5.2"})
		assert.Equal(t, "conflict", errorName(err))
		assert.ErrorContains(t, err, "already in progress")
	})
}
