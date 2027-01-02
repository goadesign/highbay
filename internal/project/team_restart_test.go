// These tests cover replacing a stopped agent, protecting the user's
// running agent, and releasing Herdr Core after the server closes.
package project

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/hc"
)

// restartSnapshotCore records the terminal inventory between removing the old
// terminal and starting its replacement.
type restartSnapshotCore struct {
	TeamTerminals
	capture bool
	update  hc.Missed
}

// Run records the restart gap before delegating the launch.
func (c *restartSnapshotCore) Run(ctx context.Context, request hc.RunRequest) (hc.Terminal, error) {
	if c.capture {
		terminals, err := c.List(ctx, hc.ListRequest{All: true})
		if err != nil {
			return hc.Terminal{}, err
		}
		c.update = hc.Missed{Seq: 1, Terminals: terminals}
	}
	return c.TeamTerminals.Run(ctx, request)
}

// TestRestartedGuideSurvivesDelayedSnapshot delivers the snapshot from the
// restart gap after the replacement is live and its address is saved.
func TestRestartedGuideSurvivesDelayedSnapshot(t *testing.T) {
	server, fakes := teamServer(t)
	fixtureAssignments(server, false)
	core := &restartSnapshotCore{TeamTerminals: fakes.core}
	server.team.dependencies.DialTerminals = func(context.Context) (TeamTerminals, error) {
		return core, nil
	}
	user := userContext(server.state)
	_, err := server.StartAgents(user, map[string]*genhighbay.RoleAgentChoice{
		"guide": {Client: "codex", Program: "/bin/codex"},
	})
	require.NoError(t, err)
	require.Equal(t, "t1", managedGuideAddress(server))

	core.capture = true
	require.NoError(t, restartRoleError(server, user, &genhighbay.RestartTeamRolePayload{
		Role: "guide", ManagedTerminalIDs: []string{"t1"},
	}))
	require.Equal(t, "t2", managedGuideAddress(server))
	require.Equal(t, uint64(1), core.update.Seq)
	require.Empty(t, core.update.Terminals)

	projectID := server.state.Record.ID
	server.team.observed.applyTerminals(core.update, projectID)
	server.reconcileManagedTerminalInventory(t.Context())
	live, found := fakes.core.record("t2")
	require.True(t, found)
	require.Equal(t, hc.StateLive, live.State)
	reopened, err := Discover(filepath.Dir(server.state.Dir), server.state.Record.Directory)
	require.NoError(t, err)
	guide := server.guide(reopened.Record, registeredTeamRoles(reopened.Record.Agents))
	assert.Equal(t, "t2", reopened.Record.Agents[guide.Handle].Terminal,
		"the live replacement keeps its saved registration")
}

// managedGuideAddress reads the current test project's saved guide binding.
func managedGuideAddress(server *Server) string {
	record, roles := server.currentTeam()
	return record.Agents[server.guide(record, roles).Handle].Terminal
}

// guidePresentInChorus makes Chorus show the project's guide as last active
// at seen, without a watch. It writes the server's observation directly, so
// it holds only while no control plane is bound: a bound one runs the
// server's own Chorus reader, which replaces it at its next read. Use
// changeChorus there.
func guidePresentInChorus(server *Server, seen time.Time) {
	record, roles := server.currentTeam()
	guide := server.guide(record, roles)
	server.team.observed.chorusRead(&genchorus.SwarmView{
		Agents: []*genchorus.Agent{{Handle: guide.Handle, LastSeenUnix: seen.Unix()}},
	}, true)
}

// observeCore copies herdr-core's terminals of this project into what the
// server has observed, as the supervisor's subscription does.
func observeCore(t *testing.T, server *Server, fakes *teamFakes) {
	t.Helper()
	terminals, err := fakes.core.List(t.Context(), hc.ListRequest{All: true, Labels: map[string]string{labelProject: server.state.Record.ID}})
	require.NoError(t, err)
	server.team.observed.applyTerminals(hc.Snapshot{Terminals: terminals}, server.state.Record.ID)
}

// TestAttachGuideFromItsOwnManagedTerminal follows the guide Highbay started:
// its first Highbay tool call attaches it from inside the terminal that
// already stands for the guide. That terminal keeps running and stays one
// Highbay started; an earlier guide terminal is replaced.
func TestAttachGuideFromItsOwnManagedTerminal(t *testing.T) {
	server, fakes := teamServer(t)
	user := userContext(server.state)
	_, err := server.SendMessage(user, &genhighbay.SendTeamMessagePayload{To: "guide", Text: "Hello"}, nil)
	require.NoError(t, err)
	started, found := fakes.core.record("t1")
	require.True(t, found, "sending the first message started the guide")
	require.Equal(t, "true", started.Labels[labelManaged])
	record, _ := server.currentTeam()
	fakes.core.add(hc.Terminal{Address: "old", State: hc.StateFinished, Labels: map[string]string{
		labelProject: record.ID, labelRole: "guide", labelManaged: "true",
	}})

	attached, err := server.AttachGuide(teamContext(server.state), &genproject.AttachGuidePayload{ProgramID: attachingProgram, HcTerminalID: &started.Address})
	require.NoError(t, err)
	assert.True(t, attached.HasTerminal)
	kept, found := fakes.core.record("t1")
	require.True(t, found, "the guide's own terminal was removed")
	assert.Equal(t, hc.StateLive, kept.State)
	assert.Equal(t, "true", kept.Labels[labelManaged], "it is still a terminal Highbay started")
	assert.Equal(t, "guide", kept.Labels[labelRole])
	assert.NotContains(t, fakes.core.kills, "t1")
	_, found = fakes.core.record("old")
	assert.False(t, found, "the earlier guide terminal is gone")
}

// TestAttachGuideFromOutsideForgetsEndedTerminals checks that an editor can
// attach after the old Architect exits or Core restores only its shell.
func TestAttachGuideFromOutsideForgetsEndedTerminals(t *testing.T) {
	server, fakes := teamServer(t)
	record, roles := server.currentTeam()
	labels := func(managed bool) map[string]string {
		labels := map[string]string{labelProject: record.ID, labelRole: "guide"}
		if managed {
			labels[labelManaged] = "true"
		}
		return labels
	}
	fakes.core.add(hc.Terminal{Address: "ended-managed", State: hc.StateFinished, Labels: labels(true)})
	fakes.core.add(hc.Terminal{Address: "ended-attached", State: hc.StateFinished, Labels: labels(false)})
	guide := server.guide(record, roles)
	keptLabels := roleLabels(record, guide)
	keptLabels[labelManaged] = "true"
	keptLabels[labelLaunchClient] = "codex"
	keptLabels["user.workspace"] = "planning"
	// Core's lost_kept_terminal_restarts_in_place_in_its_last_folder test
	// observes a new PID on the same address after it restores a shell.
	fakes.core.add(hc.Terminal{
		Address: "kept", State: hc.StateLive, PID: 42, Labels: keptLabels,
		Foreground: &hc.Foreground{Argv: []string{"-zsh"}},
	})

	attached, err := server.AttachGuide(teamContext(server.state), &genproject.AttachGuidePayload{ProgramID: attachingProgram})
	require.NoError(t, err)
	assert.False(t, attached.HasTerminal)
	_, found := fakes.core.record("ended-managed")
	assert.False(t, found, "an ended terminal Highbay started is removed")
	theirs, found := fakes.core.record("ended-attached")
	require.True(t, found, "the user's ended terminal is not removed")
	assert.NotContains(t, theirs.Labels, labelRole, "it only stops standing for the guide")
	kept, found := fakes.core.record("kept")
	require.True(t, found, "the kept pane stays open")
	assert.Equal(t, hc.StateLive, kept.State)
	assert.Equal(t, map[string]string{"user.workspace": "planning"}, kept.Labels)
	assert.Empty(t, fakes.core.kills)
}

// TestAttachGuideFromOutsideWaitsForKnownProgramState uses the same attach
// entry point while Core may still have an Architect in the managed pane.
func TestAttachGuideFromOutsideWaitsForKnownProgramState(t *testing.T) {
	for _, tc := range []struct {
		name     string
		terminal hc.Terminal
		named    bool
		recovery bool
		refusal  string
	}{
		{
			name:     "live without foreground",
			terminal: hc.Terminal{State: hc.StateLive},
			refusal:  "architect_active",
		},
		{
			// Core's keep_off_on_a_lost_terminal_reports_it_finished test
			// observes a live record with no PID until recovery is disabled.
			name:     "lost while Core recovers the terminal",
			terminal: hc.Terminal{State: hc.StateLive, Reason: "holder_lost"},
			recovery: true,
			refusal:  "architect_active",
		},
		{
			// The caller's own named terminal is recovering: Herdr may
			// resume the caller's session or start a shell there, so the
			// refusal must not call it the Architect's terminal.
			name:     "own named terminal recovering",
			terminal: hc.Terminal{State: hc.StateLive, Reason: "holder_lost"},
			named:    true,
			recovery: true,
			refusal:  "architect_active",
		},
		{
			name: "starting with a foreground shell",
			terminal: hc.Terminal{
				State: hc.StateLive, Reason: "spawn_pending", Foreground: &hc.Foreground{Argv: []string{"-zsh"}},
			},
			refusal: "architect_active",
		},
		{
			name:     "unknown state",
			terminal: hc.Terminal{State: "unknown"},
			refusal:  "team_unavailable",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, fakes := teamServer(t)
			record, roles := server.currentTeam()
			guide := server.guide(record, roles)
			terminal := tc.terminal
			terminal.Address = "managed"
			payload := &genproject.AttachGuidePayload{ProgramID: attachingProgram}
			if tc.named {
				// The caller's own terminal: named by its address and
				// inside the project folder, but carrying no guide labels.
				terminal.Cwd = record.Directory
				payload.HcTerminalID = &terminal.Address
			} else {
				terminal.Labels = roleLabels(record, guide)
				terminal.Labels[labelManaged] = "true"
			}
			fakes.core.add(terminal)

			attached, err := server.AttachGuide(teamContext(server.state), payload)
			require.Error(t, err)
			assert.Equal(t, tc.refusal, errorName(err))
			if tc.recovery {
				assert.Contains(t, err.Error(), "Wait for it to recover")
				assert.NotContains(t, err.Error(), "Architect's terminal")
			}
			assert.Nil(t, attached)
			remaining, found := fakes.core.record(terminal.Address)
			require.True(t, found)
			assert.Equal(t, terminal, remaining)
			assert.Empty(t, fakes.core.labels)
			assert.Empty(t, fakes.core.kills)
			assert.Empty(t, fakes.core.removes)
			assert.NotContains(t, server.state.Record.Agents, guide.Handle)
		})
	}
}

// TestAttachGuideFromAnotherTerminalWaitsForRecovery keeps the original
// pane's role while Core can still restart its program.
func TestAttachGuideFromAnotherTerminalWaitsForRecovery(t *testing.T) {
	server, fakes := teamServer(t)
	record, roles := server.currentTeam()
	guide := server.guide(record, roles)
	labels := roleLabels(record, guide)
	labels[labelManaged] = "true"
	recovering := hc.Terminal{Address: "t1", State: hc.StateLive, Reason: "holder_lost", Labels: labels}
	fakes.core.add(recovering)
	fakes.core.add(hc.Terminal{Address: "t2", State: hc.StateLive, PID: 42, Cwd: record.Directory})

	incoming := "t2"
	_, err := server.AttachGuide(teamContext(server.state), &genproject.AttachGuidePayload{
		ProgramID: attachingProgram, HcTerminalID: &incoming,
	})
	require.Error(t, err)
	assert.Equal(t, "architect_active", errorName(err))
	assert.Contains(t, err.Error(), "Wait for it to recover")
	assert.NotContains(t, err.Error(), "Architect's terminal")
	assert.Empty(t, fakes.core.kills)
	assert.Empty(t, fakes.core.removes)
	assert.Empty(t, fakes.core.labels)
	terminal, found := fakes.core.record(recovering.Address)
	require.True(t, found)
	assert.Equal(t, recovering, terminal)
}

// TestEndedGuideIsNotAtWork follows a guide Highbay started after it is
// gone. Chorus keeps showing an agent as recently active for minutes, which
// must neither show the guide as working nor keep a message from starting a
// new one.
func TestEndedGuideIsNotAtWork(t *testing.T) {
	t.Run("its program exited", func(t *testing.T) {
		for _, test := range []struct {
			name string
			exit int32
			want string
		}{
			{name: "cleanly", exit: 0, want: "ended"},
			{name: "with a failure", exit: 2, want: "error"},
		} {
			t.Run(test.name, func(t *testing.T) {
				server, fakes := teamServer(t)
				user := userContext(server.state)
				_, err := server.SendMessage(user, &genhighbay.SendTeamMessagePayload{To: "guide", Text: "Hello"}, nil)
				require.NoError(t, err)
				guide, _ := fakes.core.record("t1")
				guide.State, guide.ExitCode = hc.StateFinished, &test.exit
				fakes.core.add(guide)
				observeCore(t, server, fakes)
				guidePresentInChorus(server, server.now())

				state := roleOf(t, server, "guide")
				assert.Equal(t, test.want, state.State, "Chorus still shows it as just active")
				assert.False(t, state.HasTerminal, "an ended terminal cannot be opened")

				_, err = server.SendMessage(user, &genhighbay.SendTeamMessagePayload{To: "guide", Text: "Are you there?"}, nil)
				require.NoError(t, err)
				_, restarted := fakes.core.record("t2")
				assert.True(t, restarted, "the next message starts a new guide")
			})
		}
	})

	t.Run("restart ended the managed terminal", func(t *testing.T) {
		server, fakes := teamServer(t)
		user := userContext(server.state)
		_, err := server.SendMessage(user, &genhighbay.SendTeamMessagePayload{To: "guide", Text: "Hello"}, nil)
		require.NoError(t, err)
		guidePresentInChorus(server, server.now())

		fakes.core.runErr = hc.ErrClosed
		assert.Equal(t, "team_unavailable", errorName(restartRoleError(server, user, &genhighbay.RestartTeamRolePayload{
			Role: "guide", ManagedTerminalIDs: []string{"t1"},
		})))
		fakes.core.runErr = nil
		observeCore(t, server, fakes)

		stopped := roleOf(t, server, "guide")
		assert.Equal(t, "ended", stopped.State, "removing a started terminal keeps the recorded stop")
		assert.Equal(t, genhighbay.RoleAvailability("stopped"), stopped.Availability)
		assert.False(t, stopped.HasTerminal)
		_, err = server.SendMessage(user, &genhighbay.SendTeamMessagePayload{To: "guide", Text: "Are you there?"}, nil)
		require.NoError(t, err)
		_, restarted := fakes.core.record("t2")
		assert.True(t, restarted, "the next message starts a new guide")

		// A normal restart of a Chorus-active managed guide starts t3 rather than mistaking Chorus activity for an attached session.
		guidePresentInChorus(server, server.now())
		require.NoError(t, restartRoleError(server, user, &genhighbay.RestartTeamRolePayload{
			Role: "guide", ManagedTerminalIDs: []string{"t2"},
		}))
		_, restartedAgain := fakes.core.record("t3")
		assert.True(t, restartedAgain, "restart launches a replacement guide terminal")

		// A guide that attaches from an editor after a failed restart counts again.
		fakes.core.runErr = hc.ErrClosed
		assert.Equal(t, "team_unavailable", errorName(restartRoleError(server, user, &genhighbay.RestartTeamRolePayload{
			Role: "guide", ManagedTerminalIDs: []string{"t3"},
		})))
		fakes.core.runErr = nil
		observeCore(t, server, fakes)
		_, err = server.AttachGuide(teamContext(server.state), &genproject.AttachGuidePayload{ProgramID: attachingProgram})
		require.NoError(t, err)
		guidePresentInChorus(server, server.now())
		assert.Equal(t, "unknown", roleOf(t, server, "guide").State, "presence establishes reachability but no work")
		team, err := server.EnsureTeam(teamContext(server.state))
		require.NoError(t, err)
		require.Len(t, team.Roles, 1)
		assert.True(t, team.Roles[0].Running, "the management view still recognizes the attached session")
	})
}

// TestReopenedGuideIgnoresOrphanedWatch follows a reply after the project
// server has reopened and Chorus still sees the old guide's watch.
func TestReopenedGuideIgnoresOrphanedWatch(t *testing.T) {
	for _, stop := range []string{"launcher", "terminal event"} {
		t.Run(stop, func(t *testing.T) {
			server, fakes := teamServer(t)
			_, err := server.SendMessage(userContext(server.state),
				&genhighbay.SendTeamMessagePayload{To: "guide", Text: "Start this design."}, nil)
			require.NoError(t, err)
			record, roles := server.currentTeam()
			guide := server.guide(record, roles)
			terminal := managedGuideAddress(server)
			require.NotEmpty(t, terminal)
			ended, err := fakes.core.Kill(t.Context(), terminal)
			require.NoError(t, err)
			require.NoError(t, fakes.core.Remove(t.Context(), terminal))
			if stop == "launcher" {
				require.NoError(t, server.Close())
				require.NoError(t, server.state.RecordStoppedManagedTerminals([]hc.Terminal{ended}))
			} else {
				server.reconcileManagedTerminalEvent(t.Context(),
					hc.Event{Terminal: terminal, Change: hc.Removed{}}, record.ID)
				require.NoError(t, server.Close())
			}

			saved, err := Discover(filepath.Dir(server.state.Dir), server.state.Record.Directory)
			require.NoError(t, err)
			reopened, err := NewServer(saved, func() {}, server.team.dependencies)
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, reopened.Close()) })
			reopened.now = server.now
			observeCore(t, reopened, fakes)
			reopened.team.observed.chorusRead(&genchorus.SwarmView{Agents: []*genchorus.Agent{{
				Handle: guide.Handle, LastSeenUnix: reopened.now().Unix(), WatchingOnThisServer: true,
			}}}, true)

			state := roleOf(t, reopened, "guide")
			assert.Equal(t, genhighbay.RoleAvailability("stopped"), state.Availability)
			result, err := reopened.SendMessage(userContext(saved),
				&genhighbay.SendTeamMessagePayload{To: "guide", Text: "Use calendar days."}, nil)
			require.NoError(t, err)
			assert.Contains(t, result.Text, "Use calendar days.")
			assert.Equal(t, 2, len(fakes.core.runs), "the reply starts a replacement for the stopped Architect")
		})
	}
}

// TestManagedGuideEndSurvivesBindingWriteFailure checks the two writes in
// order. The orphaned watch stays excluded after a fresh server opens.
func TestManagedGuideEndSurvivesBindingWriteFailure(t *testing.T) {
	server, fakes := teamServer(t)
	_, err := server.SendMessage(userContext(server.state),
		&genhighbay.SendTeamMessagePayload{To: "guide", Text: "Start this design."}, nil)
	require.NoError(t, err)
	record, roles := server.currentTeam()
	guide := server.guide(record, roles)
	address := managedGuideAddress(server)
	_, err = fakes.core.Kill(t.Context(), address)
	require.NoError(t, err)
	require.NoError(t, fakes.core.Remove(t.Context(), address))

	path := filepath.Join(server.state.Dir, "project.json")
	backup := path + ".test-backup"
	require.NoError(t, os.Rename(path, backup))
	require.NoError(t, os.Mkdir(path, 0o700))
	assert.Error(t, server.state.confirmManagedTerminalEnded(address), "the legacy binding cannot be saved")
	require.NoError(t, os.Remove(path))
	require.NoError(t, os.Rename(backup, path))
	require.NoError(t, server.Close())

	saved, err := Discover(filepath.Dir(server.state.Dir), record.Directory)
	require.NoError(t, err)
	reopened, err := NewServer(saved, func() {}, server.team.dependencies)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, reopened.Close()) })
	reopened.now = server.now
	require.Equal(t, address, managedGuideAddress(reopened))
	require.True(t, saved.sessions[guide.Handle].Retired, "retirement is durable before clearing the binding")
	observeCore(t, reopened, fakes)
	reopened.team.observed.chorusRead(&genchorus.SwarmView{Agents: []*genchorus.Agent{{
		Handle: guide.Handle, LastSeenUnix: reopened.now().Unix(), WatchingOnThisServer: true,
	}}}, true)
	assert.Equal(t, genhighbay.RoleAvailability("stopped"), roleOf(t, reopened, "guide").Availability)
	_, err = reopened.team.terminals.client(t.Context(), reopened.team.dependencies.DialTerminals)
	require.NoError(t, err)
	reopened.reconcileManagedTerminalInventory(t.Context())
	assert.Empty(t, managedGuideAddress(reopened), "the confirmed end releases the old binding")
}

// TestStartAgentsDoesNotDuplicateAnAttachedGuide checks that choosing a
// coding agent for the guide is refused while a guide session without a
// terminal is present in Chorus.
func TestStartAgentsDoesNotDuplicateAnAttachedGuide(t *testing.T) {
	server, fakes := teamServer(t)
	fixtureAssignments(server, false)
	_, err := server.AttachGuide(teamContext(server.state), &genproject.AttachGuidePayload{ProgramID: attachingProgram})
	require.NoError(t, err)
	guidePresentInChorus(server, server.now())
	_, err = server.StartAgents(userContext(server.state), map[string]*genhighbay.RoleAgentChoice{
		"guide": {Client: "claude", Program: "/bin/claude"},
	})
	assert.Equal(t, "unprocessable", errorName(err))
	assert.ErrorContains(t, err, "already running")
	assert.Empty(t, fakes.core.runs, "no second guide was started")
}

// TestGuideActionsRespectAttachedAgent exercises the same availability rule
// through Models Start, Restart, and a reply to the Architect's question.
func TestGuideActionsRespectAttachedAgent(t *testing.T) {
	for _, test := range []struct {
		foreground  string
		replacement bool
	}{
		{foreground: "-zsh", replacement: true},
		{foreground: "codex"},
	} {
		for _, action := range []string{"start", "restart", "reply"} {
			t.Run(test.foreground+"/"+action, func(t *testing.T) {
				server, fakes := teamServer(t)
				record, _ := server.currentTeam()
				original := hc.Terminal{
					Address: "user-terminal", State: hc.StateLive, PID: 42, Cwd: record.Directory,
					Foreground: &hc.Foreground{Argv: []string{test.foreground}},
					Labels:     map[string]string{"user.workspace": "planning"},
				}
				fakes.core.add(original)
				attached, err := server.AttachGuide(teamContext(server.state),
					&genproject.AttachGuidePayload{ProgramID: attachingProgram, HcTerminalID: &original.Address})
				require.NoError(t, err)
				require.True(t, attached.HasTerminal)
				labeled, found := fakes.core.record(original.Address)
				require.True(t, found)
				require.Equal(t, "guide", labeled.Labels[labelRole])

				user := userContext(server.state)
				switch action {
				case "start":
					err = server.StartRole(user, &genhighbay.StartTeamRolePayload{Role: "guide"})
					if !test.replacement {
						assert.Equal(t, "conflict", errorName(err))
					}
				case "restart":
					err = restartRoleError(server, user, &genhighbay.RestartTeamRolePayload{Role: "guide"})
					if !test.replacement {
						assert.Equal(t, "role_not_running", errorName(err))
					}
				case "reply":
					channel := "#" + attached.Team
					seq := 1
					fakes.chorus.set(func(view *genchorus.SwarmView) {
						view.Channels = []*genchorus.Channel{{
							Name: channel, HeadSeq: seq, Messages: []*genchorus.Message{{
								Seq: seq, Sender: attached.Handle, Text: "Should reservations expire?",
							}},
						}}
						view.Agents = []*genchorus.Agent{{Handle: attached.Handle, Channels: []string{channel}}}
					})
					observeChorus(t, server, fakes)
					message, err := server.SendMessage(user, &genhighbay.SendTeamMessagePayload{
						To: "team", Text: "Expire after one day.", ReplyTo: &seq,
					}, nil)
					require.NoError(t, err)
					assert.Equal(t, &seq, message.ReplyTo)
					assert.Len(t, fakes.chorus.posted(), 1)
				}
				assert.Empty(t, fakes.core.kills, "no action may end a user terminal")
				assert.Empty(t, fakes.core.removes)
				remaining, found := fakes.core.record(original.Address)
				require.True(t, found)
				if test.replacement {
					require.NoError(t, err)
					assert.Equal(t, original, remaining, "release only the attachment labels")
					require.Len(t, fakes.core.runs, 1)
					assert.Equal(t, attached.Handle, fakes.core.runs[0].Labels["chorus.handle"])
					assert.Equal(t, "true", fakes.core.runs[0].Labels[labelManaged])
				} else {
					assert.Equal(t, labeled, remaining, "preserve the running agent's attachment")
					assert.Empty(t, fakes.core.runs)
				}
			})
		}
	}
}

// TestSimultaneousStartsKeepOneManagedTerminal overlaps two owner requests
// while Core is starting the first, then reopens the saved role binding.
func TestSimultaneousStartsKeepOneManagedTerminal(t *testing.T) {
	server, fakes := teamServer(t)
	user := userContext(server.state)
	record, roles := server.currentTeam()
	guide := server.guide(record, roles)
	accepted := make(chan struct{}, 2)
	server.team.withTimeout = func(ctx context.Context, duration time.Duration) (context.Context, context.CancelFunc) {
		accepted <- struct{}{}
		return context.WithTimeout(ctx, duration)
	}
	coreStarted := make(chan struct{})
	coreGate, releaseCore := context.WithCancel(t.Context())
	defer releaseCore()
	fakes.core.onRun = func(request hc.RunRequest) {
		if request.Argv[0] == "/bin/claude" {
			close(coreStarted)
			<-coreGate.Done()
		}
	}
	first, second := make(chan error, 1), make(chan error, 1)
	go func() {
		first <- server.StartRole(user, &genhighbay.StartTeamRolePayload{
			Role: "guide", Choice: &genhighbay.RoleAgentChoice{Client: "claude", Program: "/bin/claude"},
		})
	}()
	select {
	case <-coreStarted:
	case err := <-first:
		t.Fatalf("first Start returned before Core began the launch: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("first Start did not reach Core")
	}
	<-accepted
	go func() {
		second <- server.StartRole(user, &genhighbay.StartTeamRolePayload{
			Role: "guide", Choice: &genhighbay.RoleAgentChoice{Client: "codex", Program: "/bin/codex"},
		})
	}()
	select {
	case <-accepted:
	case <-time.After(2 * time.Second):
		t.Fatal("second Start did not enter the server")
	}
	select {
	case err := <-second:
		t.Fatalf("second Start returned during the first launch: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	releaseCore()
	require.NoError(t, <-first)
	assert.Equal(t, "conflict", errorName(<-second))
	require.Equal(t, 1, len(fakes.core.runs), "only one Start launches a terminal")
	assert.Empty(t, fakes.core.kills)
	assert.Empty(t, fakes.core.removes)
	terminal, found := fakes.core.record(fakes.core.runs[0].address)
	require.True(t, found)
	assert.Equal(t, hc.StateLive, terminal.State)
	assert.Equal(t, "claude", terminal.Labels[labelLaunchClient])
	saved, err := Discover(filepath.Dir(server.state.Dir), record.Directory)
	require.NoError(t, err)
	assert.Equal(t, terminal.Address, saved.Record.Agents[guide.Handle].Terminal)
}

// TestStartRoleRefusesTerminalThatBecameAvailable covers a session that Core
// first lists while Highbay is preparing a start for the same role. Neither
// that refusal nor a repeat with the session already visible saves the choice.
func TestStartRoleRefusesTerminalThatBecameAvailable(t *testing.T) {
	for _, tc := range []struct {
		name, refusal string
		terminal      hc.Terminal
		managed       bool
	}{
		{name: "managed", refusal: "conflict", terminal: hc.Terminal{State: hc.StateLive, PID: 42}, managed: true},
		{name: "attached", refusal: "conflict", terminal: hc.Terminal{State: hc.StateLive, PID: 42}},
		{name: "recovering managed", refusal: "conflict", managed: true, terminal: hc.Terminal{
			State: hc.StateLive, Reason: "holder_lost",
		}},
		{name: "recovering attached", refusal: "conflict", terminal: hc.Terminal{
			State: hc.StateLive, Reason: "signaled",
		}},
		{name: "pending spawn", refusal: "conflict", managed: true, terminal: hc.Terminal{
			State: hc.StateLive, Reason: "spawn_pending", Foreground: &hc.Foreground{Argv: []string{"-zsh"}},
		}},
		{name: "unknown terminal state", refusal: "team_unavailable", terminal: hc.Terminal{State: "unknown"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, fakes := teamServer(t)
			user := userContext(server.state)
			claude := &genhighbay.RoleAgentChoice{Client: "claude", Program: "/bin/claude"}
			require.NoError(t, server.saveChoices(user, map[string]*genhighbay.RoleAgentChoice{"guide": claude}))
			before, err := Open(server.state.Dir)
			require.NoError(t, err)
			record, roles := server.currentTeam()
			guide := server.guide(record, roles)
			require.NotContains(t, before.Record.Agents, guide.Handle)
			terminal := tc.terminal
			terminal.Address, terminal.Cwd = "concurrent-agent", record.Directory
			terminal.Labels = roleLabels(record, guide)
			terminal.Labels["user.workspace"] = "planning"
			if tc.managed {
				terminal.Labels[labelManaged] = "true"
			}
			agentEnv := server.team.dependencies.AgentEnv
			server.team.dependencies.AgentEnv = func(ctx context.Context, state *State) (map[string]string, error) {
				fakes.core.add(terminal)
				return agentEnv(ctx, state)
			}

			request := &genhighbay.StartTeamRolePayload{
				Role: "guide", Choice: &genhighbay.RoleAgentChoice{Client: "codex", Program: "/bin/codex"},
			}
			for _, phase := range []string{"listed at the final read", "listed at the initial read"} {
				err = server.StartRole(user, request)
				assert.Equal(t, tc.refusal, errorName(err), phase)
			}
			assert.Empty(t, fakes.core.kills)
			assert.Empty(t, fakes.core.removes)
			assert.Empty(t, fakes.core.labels)
			assert.Zero(t, len(fakes.core.runs), "another session already owns the role")
			remaining, found := fakes.core.record(terminal.Address)
			require.True(t, found)
			assert.Equal(t, terminal, remaining)
			saved, err := Open(server.state.Dir)
			require.NoError(t, err)
			assert.Equal(t, before.Record.SavedChoices, saved.Record.SavedChoices)
			assert.Equal(t, before.Record.Team, saved.Record.Team)
			assert.NotContains(t, saved.Record.Agents, guide.Handle)
			assert.NoFileExists(t, server.state.AgentFile(guide.Handle))
		})
	}
}

// restartRoleError reads the refusal in tests that inspect the resulting session separately.
func restartRoleError(server *Server, ctx context.Context, payload *genhighbay.RestartTeamRolePayload) error {
	if payload.AgentHandle == "" {
		record, roles := server.currentTeam()
		switch {
		case payload.ServiceKey != nil:
			role, _ := server.resolveBuilderForService(ctx, roles, *payload.ServiceKey)
			payload.AgentHandle = role.Handle
		case payload.Role == "guide":
			payload.AgentHandle = server.guide(record, roles).Handle
		case payload.Role == "skeptic":
			payload.AgentHandle = server.skeptic(record, roles).Handle
		default:
			for _, role := range roles {
				if role.Role == payload.Role {
					payload.AgentHandle = role.Handle
					break
				}
			}
		}
	}
	_, err := server.RestartRole(ctx, payload)
	return err
}

// TestRestartRole checks each outcome of restarting one role.
func TestRestartRole(t *testing.T) {
	t.Run("a stale agent handle cannot end the terminal", func(t *testing.T) {
		server, fakes := teamServer(t)
		owner := userContext(server.state)
		require.NoError(t, server.StartRole(owner, &genhighbay.StartTeamRolePayload{Role: "guide"}))
		_, err := server.RestartRole(owner, &genhighbay.RestartTeamRolePayload{
			Role: "guide", AgentHandle: "old-guide", ManagedTerminalIDs: []string{"t1"},
		})
		require.Equal(t, "conflict", errorName(err))
		assert.Empty(t, fakes.core.kills)
		assert.Empty(t, fakes.core.removes)
	})

	t.Run("a launch refusal is distinct from an unknown outcome", func(t *testing.T) {
		for _, test := range []struct {
			name string
			err  error
			want string
		}{
			{name: "core refuses before creating the replacement", err: &hc.KindError{Kind: "config"}, want: "unavailable"},
			{name: "connection closes during replacement", err: hc.ErrClosed, want: "team_unavailable"},
		} {
			t.Run(test.name, func(t *testing.T) {
				server, fakes := teamServer(t)
				owner := userContext(server.state)
				start := &genhighbay.StartTeamRolePayload{Role: "guide"}
				require.NoError(t, server.StartRole(owner, start))
				fakes.core.mu.Lock()
				fakes.core.runErr = test.err
				fakes.core.mu.Unlock()

				guide := server.guide(server.currentTeam())
				_, err := server.RestartRole(owner, &genhighbay.RestartTeamRolePayload{
					Role: "guide", AgentHandle: guide.Handle, ManagedTerminalIDs: []string{"t1"},
				})
				assert.Equal(t, test.want, errorName(err))
				assert.Equal(t, []string{"t1"}, fakes.core.removes)
			})
		}
	})

	t.Run("a running worker gets a new terminal and keeps its handle", func(t *testing.T) {
		server, fakes := teamServer(t)
		buildTeam(t, server)
		user := userContext(server.state)
		_, err := server.StartAgents(user, nil)
		require.NoError(t, err)
		before, _ := fakes.core.record("t1")
		_, roles := server.currentTeam()

		observeCore(t, server, fakes)
		shown := roleOf(t, server, "builder")
		require.Equal(t, []string{before.Address}, shown.ManagedTerminalIDs)
		restart := &genhighbay.RestartTeamRolePayload{
			Role: "builder", AgentHandle: shown.Handle, ManagedTerminalIDs: shown.ManagedTerminalIDs,
		}
		// Two requests may arrive before either gets its reply. Both name the
		// same observed terminal, so only one replaces it.
		replies := make(chan error, 2)
		for range 2 {
			go func() { replies <- restartRoleError(server, user, restart) }()
		}
		for range 2 {
			require.NoError(t, <-replies)
		}
		require.NoError(t, restartRoleError(server, user, &genhighbay.RestartTeamRolePayload{Role: "builder"}))
		assert.Equal(t, []string{"t1"}, fakes.core.kills)
		assert.Equal(t, []string{"t1"}, fakes.core.removes)
		after, found := fakes.core.record("t3")
		require.True(t, found, "the builder runs in a new terminal")
		assert.Equal(t, before.Labels, after.Labels, "same handle and labels")
		assert.Equal(t, before.Cwd, after.Cwd)
		_, rolesAfter := server.currentTeam()
		assert.Equal(t, roles, rolesAfter, "the role keeps its registration")
		other, found := fakes.core.record("t2")
		require.True(t, found, "the other worker is not touched")
		assert.Equal(t, hc.StateLive, other.State)
	})

	t.Run("only the confirmed live terminals can end", func(t *testing.T) {
		for _, tc := range []struct {
			name                          string
			shown, live, ended, remaining []string
			idle                          string
			outcome                       string
		}{
			{name: "replace one", shown: []string{"t1"}, live: []string{"t1"}, ended: []string{"t1"}, remaining: []string{"t3"}, outcome: "launched"},
			{name: "retry after one replacement", shown: []string{"t8"}, live: []string{"t1"}, remaining: []string{"t1"}, outcome: "kept_running"},
			{name: "replace both", shown: []string{"t1", "t8"}, live: []string{"t1", "t8"}, ended: []string{"t1", "t8"}, remaining: []string{"t3"}, outcome: "launched"},
			{name: "retry after two replacements", shown: []string{"t8", "t9"}, live: []string{"t1"}, remaining: []string{"t1"}, outcome: "kept_running"},
			{name: "end the authorized one and keep the other", shown: []string{"t1"}, live: []string{"t1", "t8"}, ended: []string{"t1"}, remaining: []string{"t8"}, outcome: "kept_running"},
			{name: "keep an unlisted session", shown: []string{}, live: []string{"t1"}, remaining: []string{"t1"}, outcome: "kept_running"},
			{name: "an idle restored shell cannot replace a running agent", shown: []string{"t1"}, live: []string{"t1"}, idle: "t8", ended: []string{"t1"}, remaining: []string{"t3"}, outcome: "launched"},
			{name: "a previously listed terminal now at a shell is kept open", shown: []string{"t1", "t8"}, live: []string{"t1"}, idle: "t8", ended: []string{"t1"}, remaining: []string{"t3"}, outcome: "launched"},
			{name: "refuse two unlisted sessions", shown: []string{}, live: []string{"t1", "t8"}, remaining: []string{"t1", "t8"}},
			{name: "leave even the authorized one beside two unlisted sessions", shown: []string{"t1"}, live: []string{"t1", "t8", "t9"}, remaining: []string{"t1", "t8", "t9"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				server, fakes := teamServer(t)
				buildTeam(t, server)
				user := userContext(server.state)
				_, err := server.StartAgents(user, nil)
				require.NoError(t, err)
				original, found := fakes.core.record("t1")
				require.True(t, found)
				for _, address := range tc.live {
					terminal := original
					terminal.Address = address
					fakes.core.add(terminal)
				}
				if tc.idle != "" {
					terminal := original
					terminal.Address = tc.idle
					terminal.Foreground = &hc.Foreground{Argv: []string{"-zsh"}}
					terminal.Labels = maps.Clone(terminal.Labels)
					terminal.Labels["user.workspace"] = "keep"
					fakes.core.add(terminal)
					observeCore(t, server, fakes)
					state := roleOf(t, server, "builder")
					assert.ElementsMatch(t, tc.live, state.ManagedTerminalIDs)
					assert.True(t, state.TerminalManaged, "the running Builder is still the role's terminal")
				}
				before, err := server.ReadTeam(t.Context())
				require.NoError(t, err)
				result, err := server.RestartRole(user, &genhighbay.RestartTeamRolePayload{
					Role: "builder", AgentHandle: original.Labels["chorus.handle"], ManagedTerminalIDs: tc.shown,
					Choice: &genhighbay.RoleAgentModel{Client: "codex", Program: "/bin/codex"},
				})
				if tc.outcome == "" {
					require.Equal(t, "conflict", errorName(err))
					assert.Contains(t, err.Error(), "choose Restart again")
				} else {
					require.NoError(t, err)
					assert.Equal(t, tc.outcome, result.Outcome)
				}
				assert.ElementsMatch(t, tc.ended, fakes.core.kills)
				assert.ElementsMatch(t, tc.ended, fakes.core.removes)
				terminals, err := fakes.core.List(t.Context(), hc.ListRequest{Labels: map[string]string{labelRole: "builder"}})
				require.NoError(t, err)
				var live []string
				for _, terminal := range terminals {
					assert.Equal(t, hc.StateLive, terminal.State)
					live = append(live, terminal.Address)
				}
				assert.ElementsMatch(t, tc.remaining, live)
				if tc.idle != "" {
					terminal, found := fakes.core.record(tc.idle)
					require.True(t, found, "the idle pane and its scrollback stay open")
					assert.Equal(t, hc.StateLive, terminal.State)
					assert.Equal(t, map[string]string{"user.workspace": "keep"}, terminal.Labels)
				}
				team, err := server.ReadTeam(t.Context())
				require.NoError(t, err)
				if tc.outcome == "launched" {
					require.NotNil(t, team.SavedChoices["builder"])
					assert.Equal(t, "codex", team.SavedChoices["builder"].Client)
				} else {
					assert.Equal(t, before.SavedChoices, team.SavedChoices)
				}
			})
		}
	})

	t.Run("with another coding agent, which is saved", func(t *testing.T) {
		server, fakes := teamServer(t)
		buildTeam(t, server)
		user := userContext(server.state)
		_, err := server.StartAgents(user, nil)
		require.NoError(t, err)
		before, found := fakes.core.record("t1")
		require.True(t, found)
		require.NoError(t, server.SetAgentPermissions(user, "builder", &genhighbay.RoleAgentModel{
			Client: before.Labels[labelLaunchClient], Program: before.Argv[0],
		}, false))
		require.NoError(t, restartRoleError(server, user, &genhighbay.RestartTeamRolePayload{Role: "builder", ManagedTerminalIDs: []string{"t1"}, Choice: &genhighbay.RoleAgentModel{Client: "codex", Program: "/bin/codex"}}))
		after, found := fakes.core.record("t3")
		require.True(t, found)
		assert.Equal(t, "/bin/codex", after.Argv[0])
		assert.Equal(t, "false", after.Labels[labelLaunchSkipPermissions])
		team, err := server.ReadTeam(t.Context())
		require.NoError(t, err)
		require.Contains(t, team.SavedChoices, "builder")
		assert.Equal(t, "codex", team.SavedChoices["builder"].Client)
		assert.Equal(t, genhighbay.RolePermissionKindChecksOn, team.SavedChoices["builder"].Permission.Kind())
	})

	t.Run("a role whose terminal ended is started", func(t *testing.T) {
		server, fakes := teamServer(t)
		buildTeam(t, server)
		user := userContext(server.state)
		_, err := server.StartAgents(user, nil)
		require.NoError(t, err)
		ended, _ := fakes.core.record("t1")
		ended.State = hc.StateFinished
		fakes.core.add(ended)
		require.NoError(t, restartRoleError(server, user, &genhighbay.RestartTeamRolePayload{Role: "builder"}))
		assert.Empty(t, fakes.core.kills, "nothing was running")
		assert.Equal(t, []string{"t1"}, fakes.core.removes)
		_, found := fakes.core.record("t3")
		assert.True(t, found)
	})

	t.Run("a guide that never started is started", func(t *testing.T) {
		server, fakes := teamServer(t)
		require.NoError(t, restartRoleError(server, userContext(server.state), &genhighbay.RestartTeamRolePayload{
			Role: "guide",
		}))
		guide, found := fakes.core.record("t1")
		require.True(t, found)
		assert.Equal(t, "guide", guide.Labels[labelRole])
		assert.Equal(t, "true", guide.Labels[labelManaged])
	})

	for _, refused := range []struct {
		name    string
		role    string
		arrange func(*testing.T, *Server, *teamFakes)
		choice  *genhighbay.RoleAgentModel
		want    string
	}{
		{
			name: "a terminal the user attached", role: "guide",
			arrange: func(t *testing.T, server *Server, fakes *teamFakes) {
				record, _ := server.currentTeam()
				fakes.core.add(hc.Terminal{Address: "mine", State: hc.StateLive, Labels: map[string]string{labelProject: record.ID, labelRole: "guide"}})
			},
			want: "role_not_running",
		},
		{
			name: "a guide present in Chorus without a terminal", role: "guide",
			arrange: func(t *testing.T, server *Server, _ *teamFakes) {
				_, err := server.AttachGuide(teamContext(server.state), &genproject.AttachGuidePayload{ProgramID: attachingProgram})
				require.NoError(t, err)
				guidePresentInChorus(server, server.now())
			},
			want: "role_not_running",
		},
		{name: "a worker no build has registered", role: "builder", arrange: func(*testing.T, *Server, *teamFakes) {}, want: "role_not_running"},
		{
			name: "a coding agent that is not installed", role: "guide",
			arrange: func(t *testing.T, server *Server, _ *teamFakes) {
				_, err := server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{To: "guide", Text: "Hello"}, nil)
				require.NoError(t, err)
			},
			choice: &genhighbay.RoleAgentModel{Client: "opencode", Program: "/bin/opencode"},
			want:   "unprocessable",
		},
		{
			name: "herdr-core cannot be reached", role: "guide",
			arrange: func(_ *testing.T, _ *Server, fakes *teamFakes) { fakes.core.callErr = hc.ErrClosed },
			want:    "team_unavailable",
		},
	} {
		t.Run("refused: "+refused.name, func(t *testing.T) {
			server, fakes := teamServer(t)
			refused.arrange(t, server, fakes)
			live, err := fakes.core.List(t.Context(), hc.ListRequest{})
			if fakes.core.callErr == nil {
				require.NoError(t, err)
			}
			kills, removes, runs := len(fakes.core.kills), len(fakes.core.removes), len(fakes.core.runs)
			err = restartRoleError(server, userContext(server.state), &genhighbay.RestartTeamRolePayload{
				Role: refused.role, Choice: refused.choice, ManagedTerminalIDs: []string{"t1"},
			})
			assert.Equal(t, refused.want, errorName(err))
			assert.Len(t, fakes.core.kills, kills, "a refused restart ends nothing")
			assert.Len(t, fakes.core.removes, removes)
			assert.Len(t, fakes.core.runs, runs, "and starts nothing")
			if fakes.core.callErr == nil {
				still, err := fakes.core.List(t.Context(), hc.ListRequest{})
				require.NoError(t, err)
				assert.ElementsMatch(t, live, still, "every terminal is as it was")
			}
		})
	}
}

// TestClosedServerLeavesHerdrCoreAlone checks that once the server closed
// its team, no operation opens a new connection to herdr-core: a connection
// opened then would start a client process that nothing ends.
func TestClosedServerLeavesHerdrCoreAlone(t *testing.T) {
	server, fakes := teamServer(t)
	buildTeam(t, server)
	user := userContext(server.state)
	_, err := server.StartAgents(user, nil)
	require.NoError(t, err)
	require.NoError(t, server.Close())
	dials := fakes.core.dials

	assert.Equal(t, "team_unavailable", errorName(restartRoleError(server, user, &genhighbay.RestartTeamRolePayload{
		Role: "builder",
	})))
	_, err = server.CreateTerminalTicket(user, terminalTestPayload(server.state, "builder"))
	assert.Equal(t, "terminal_unavailable", errorName(err))
	assert.Equal(t, dials, fakes.core.dials, "an operation dialed herdr-core after the server closed")
	assert.Empty(t, fakes.core.kills)
}
