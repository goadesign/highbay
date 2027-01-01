// These tests own the live role progress checklist and Chorus channel read
// sequence projection on ReadTeam. Worker checklists follow their assignments,
// parallel slots stay isolated, and ChannelReadSeq mirrors Chorus positions.
package project

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"
)

// TestManagedSessionReportUsesPrivateStorageTypes protects the file from
// changes in the generated RPC types and keeps live-only text off disk.
func TestManagedSessionReportUsesPrivateStorageTypes(t *testing.T) {
	t.Parallel()
	server, _ := teamServer(t)
	agent, err := registerTestAgent(server, "builder-report", "builder", t.TempDir())
	require.NoError(t, err)
	started := server.now().In(time.FixedZone("build-time", -5*60*60))
	work := controlplane.BuildWork{
		BuildIdentity: controlplane.BuildIdentity{ChangeID: "chg-pickup", StartedAt: started},
		TargetID:      strings.Repeat("a", 32),
		ServiceKey:    "catalog",
	}
	require.NoError(t, server.RecordRoleProgress("builder", agent.ActorID, "", "", &genhighbay.TeamRoleProgress{
		Stage: "verifying", Headline: "Compare pickup windows", NextStep: new("Wait for the picker"),
		Steps: []*genhighbay.ProgressStep{{Title: "Read the contract", Status: "done"}},
	}, &work))

	path := filepath.Join(server.state.Dir, managedSessionsName)
	var sessions map[string]managedAgentSession
	require.NoError(t, readJSON(path, &sessions))
	report := sessions[agent.ActorID].LastReport
	require.NotNil(t, report)
	assert.Equal(t, "Compare pickup windows", report.Headline)
	assert.Equal(t, server.now().UTC(), report.ReportedAt)
	require.Len(t, report.Steps, 1)
	assert.Equal(t, savedAgentStep{Title: "Read the contract", Status: "done"}, report.Steps[0])
	require.NotNil(t, report.Assignment)
	assert.Equal(t, work.TargetID, report.Assignment.TargetID)
	assert.Equal(t, work.ServiceKey, report.Assignment.ServiceKey)
	assert.Equal(t, started.UTC(), report.Assignment.StartedAt)
	assert.Equal(t, "current", report.assignmentNow(work))
	work.RepairRunID = "repair-run"
	assert.Equal(t, "earlier", report.assignmentNow(work), "a repair of the same service is a new assignment")
	build, ok := report.pastReport("unknown").Subject.AsBuild()
	require.True(t, ok)
	assert.Equal(t, "unknown", build.Assignment)
	raw, err := readPrivate(path)
	require.NoError(t, err)
	assert.Contains(t, string(raw), "Compare pickup windows")
	assert.Contains(t, string(raw), "Read the contract")
	// The live checklist survives a server restart with its phase.
	assert.Equal(t, "verifying", report.Stage)
	assert.Equal(t, new("Wait for the picker"), report.NextStep)
	assert.Nil(t, report.Program, "Highbay saw no terminals, so it cannot name the reporting program")

	examined := map[reflect.Type]bool{}
	var checkType func(reflect.Type)
	checkType = func(typ reflect.Type) {
		if examined[typ] {
			return
		}
		examined[typ] = true
		assert.NotContains(t, typ.PkgPath(), "/gen/", "%v must be independent of RPC type generation", typ)
		switch typ.Kind() {
		case reflect.Array, reflect.Pointer, reflect.Slice:
			checkType(typ.Elem())
		case reflect.Map:
			checkType(typ.Key())
			checkType(typ.Elem())
		case reflect.Struct:
			for field := range typ.Fields() {
				if field.IsExported() && field.Tag.Get("json") != "-" {
					checkType(field.Type)
				}
			}
		case reflect.Interface:
			t.Errorf("untyped field %v can hide a generated type in a session record", typ)
		}
	}
	checkType(reflect.TypeFor[managedAgentSession]())

	// A new assignment field must survive a restart and affect the comparison.
	savedAssignment := reflect.TypeFor[savedAgentAssignment]()
	for _, field := range reflect.VisibleFields(reflect.TypeFor[controlplane.BuildWork]()) {
		if field.Anonymous {
			continue
		}
		saved, ok := savedAssignment.FieldByName(field.Name)
		if assert.True(t, ok, "the session file must preserve BuildWork.%s", field.Name) {
			assert.Equal(t, field.Type, saved.Type, "type of BuildWork.%s", field.Name)
		}
	}
}

// TestWorkspaceKeepsStoppedReportAfterServerRestart checks the browser's
// workspace read after a terminal and the project server have both stopped.
func TestWorkspaceKeepsStoppedReportAfterServerRestart(t *testing.T) {
	t.Parallel()
	for _, session := range []string{"managed terminal", "attached editor"} {
		t.Run(session, func(t *testing.T) {
			checkStoppedReportAfterServerRestart(t, session == "managed terminal")
		})
	}
}

// checkStoppedReportAfterServerRestart runs the report through each of the
// project's two ways of registering an Architect.
func checkStoppedReportAfterServerRestart(t *testing.T, managed bool) {
	t.Helper()
	server, fakes := teamServer(t)
	// The relay sends the ID of its managed launch or its attachment.
	program := attachingProgram
	if managed {
		_, err := server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{
			To: "guide", Text: "Review the delivery options.",
		}, nil)
		require.NoError(t, err)
	} else {
		attached, err := server.AttachGuide(teamContext(server.state), &genproject.AttachGuidePayload{ProgramID: attachingProgram})
		require.NoError(t, err)
		require.False(t, attached.HasTerminal)
	}
	record, roles := server.currentTeam()
	guide := server.guide(record, roles)
	if managed {
		program = fakes.core.launchedProgram(guide.Handle)
		require.NotEmpty(t, program)
	}
	terminal := managedGuideAddress(server)
	observeCore(t, server, fakes)
	cp := progressControlPlane(t, server, fakes)
	if !managed {
		changeChorus(t, server, fakes, func(view *genchorus.SwarmView) {
			view.Agents = []*genchorus.Agent{{Handle: guide.Handle, LastSeenUnix: server.now().Unix()}}
		})
	}
	agent := controlplane.WithPrincipal(t.Context(), controlplane.Principal{
		ID: record.Owner, CallerID: guide.Handle, Kind: controlplane.CallerGuide, Program: program,
	})
	report, err := cp.ReportProgress(agent, &genhighbay.ReportProgressPayload{
		Stage: "designing", Headline: "Reviewing delivery options",
		Steps: []*genhighbay.ProgressStep{
			{Title: "Read the request", Status: "done"},
			{Title: "Compare delivery options", Status: "in_progress"},
		},
	})
	require.NoError(t, err)
	require.NotEmpty(t, report.UpdatedAt)

	// Block the session document's replacement without relying on OS permissions.
	path := filepath.Join(server.state.Dir, managedSessionsName)
	backup := path + ".before-write"
	require.NoError(t, os.Rename(path, backup))
	require.NoError(t, os.Mkdir(path, 0o700))
	refused, err := cp.ReportProgress(agent, &genhighbay.ReportProgressPayload{
		Stage: "designing", Headline: "This report could not be saved",
	})
	assert.Nil(t, refused)
	assert.EqualError(t, err, "Highbay could not save the progress report. Try again later.")
	require.NoError(t, os.Remove(path))
	require.NoError(t, os.Rename(backup, path))
	savedRecord, savedRoles := server.currentTeam()
	savedGuide := server.guide(savedRecord, savedRoles)
	require.NotNil(t, savedGuide.LastReport)
	assert.Equal(t, report.Headline, savedGuide.LastReport.Headline,
		"a failed write must not replace the stopped report in memory")

	var ended []hc.Terminal
	if managed {
		require.NotEmpty(t, terminal)
		value, err := fakes.core.Kill(t.Context(), terminal)
		require.NoError(t, err)
		require.NoError(t, fakes.core.Remove(t.Context(), terminal))
		ended = append(ended, value)

		// An in-flight report and the terminal observer can finish in either
		// order. Both updates belong in the same registration record.
		terminalEnd := make(chan error, 1)
		go func() { terminalEnd <- server.state.confirmManagedTerminalEnded(terminal) }()
		report, err = cp.ReportProgress(agent, &genhighbay.ReportProgressPayload{
			Stage: "designing", Headline: "Comparing pickup windows",
			Steps: []*genhighbay.ProgressStep{{Title: "Check closing times", Status: "in_progress"}},
		})
		require.NoError(t, <-terminalEnd)
		require.NoError(t, err)
	}
	require.NoError(t, cp.Close())
	require.NoError(t, server.Close())
	require.NoError(t, server.state.RecordStoppedManagedTerminals(ended))
	// The attached editor left with the stopped server.
	fakes.chorus.set(func(view *genchorus.SwarmView) { view.Agents = nil })

	saved, err := Discover(filepath.Dir(server.state.Dir), record.Directory)
	require.NoError(t, err)
	reopened, err := NewServer(saved, func() {}, server.team.dependencies)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, reopened.Close()) })
	observeCore(t, reopened, fakes)
	require.Equal(t, genhighbay.RoleAvailability("stopped"), roleOf(t, reopened, "guide").Availability)
	next := progressControlPlane(t, reopened, fakes)
	t.Cleanup(func() { assert.NoError(t, next.Close()) })
	workspace, err := next.GetWorkspace(userContext(saved))
	require.NoError(t, err)
	require.Len(t, workspace.Activity, 1, "the browser can read the Architect's last report after reopening")
	require.Len(t, workspace.Activity[0].Work, 1)
	agentActivity, ok := workspace.Activity[0].Work[0].Actor.AsAgent()
	require.True(t, ok)
	assert.Equal(t, guide.Handle, agentActivity.Handle)
	stopped, ok := agentActivity.State.AsStopped()
	require.True(t, ok)
	lastReport, ok := stopped.LastReport.AsReported()
	require.True(t, ok)
	assert.Equal(t, report.Headline, lastReport.Headline)
	assert.Equal(t, report.UpdatedAt, lastReport.ReportedAt)
	assert.Equal(t, report.Steps, lastReport.Steps)
	_, isProject := lastReport.Subject.AsProject()
	assert.True(t, isProject)
	if managed {
		savedRecord, savedRoles := reopened.currentTeam()
		assert.True(t, reopened.guide(savedRecord, savedRoles).ManagedStopped)
	}

	// A new session attaches for the stopped Architect.
	newProgram := strings.Repeat("b", 32)
	attached, err := reopened.AttachGuide(teamContext(saved), &genproject.AttachGuidePayload{
		ProgramID: newProgram,
	})
	require.NoError(t, err)
	assert.Equal(t, guide.Handle, attached.Handle)
	changeChorus(t, reopened, fakes, func(view *genchorus.SwarmView) {
		view.Agents = []*genchorus.Agent{{Handle: guide.Handle, LastSeenUnix: reopened.now().Unix()}}
	})
	duringAttach, err := next.GetWorkspace(userContext(saved))
	require.NoError(t, err)
	assert.Empty(t, duringAttach.Activity, "the stopped report does not become live when the role attaches")

	newSession := controlplane.WithPrincipal(t.Context(), controlplane.Principal{
		ID: record.Owner, CallerID: guide.Handle, Kind: controlplane.CallerGuide, Program: newProgram,
	})
	replacement, err := next.ReportProgress(newSession, &genhighbay.ReportProgressPayload{
		Stage: "designing", Headline: "Reviewing the new delivery request",
	})
	require.NoError(t, err)
	changeChorus(t, reopened, fakes, func(view *genchorus.SwarmView) { view.Agents = nil })
	afterReplacement, err := next.GetWorkspace(userContext(saved))
	require.NoError(t, err)
	require.Len(t, afterReplacement.Activity, 1)
	replacementActor, ok := afterReplacement.Activity[0].Work[0].Actor.AsAgent()
	require.True(t, ok)
	replacementStopped, ok := replacementActor.State.AsStopped()
	require.True(t, ok)
	replacementReport, ok := replacementStopped.LastReport.AsReported()
	require.True(t, ok)
	assert.Equal(t, replacement.Headline, replacementReport.Headline)
	assert.Empty(t, replacementReport.Steps)
}

// progressControlPlane binds a workspace read and report to the same project
// server. Binding starts the server's own Chorus reader, which keeps
// reading fakes; it waits for that reader's first read, so no older swarm
// can replace one the test sets later with changeChorus.
func progressControlPlane(t *testing.T, server *Server, fakes *teamFakes) *controlplane.ControlPlane {
	t.Helper()
	cp, err := newControlPlaneFixture(controlplane.Options{
		CardsDir:     server.state.CardsDir(),
		WorkspaceDir: server.state.Record.Directory,
		Team:         &controlplane.TeamBinding{Owner: server.state.Record.Owner, Service: server},
	})
	require.NoError(t, err)
	awaitChorusRead(t, server, fakes)
	return cp
}

// changeChorus changes what the fake Chorus shows and waits until the
// server's own Chorus reader has applied it. While a control plane is bound,
// that reader keeps reading the fake, so a swarm written into the
// observation directly would last only until its next read.
func changeChorus(t *testing.T, server *Server, fakes *teamFakes, change func(view *genchorus.SwarmView)) {
	t.Helper()
	fakes.chorus.set(change)
	awaitChorusRead(t, server, fakes)
}

// awaitChorusRead waits until the server's Chorus reader has applied the
// swarm the fake Chorus shows now. The reader then asks only for a newer one.
func awaitChorusRead(t *testing.T, server *Server, fakes *teamFakes) {
	t.Helper()
	fakes.chorus.mu.Lock()
	etag := fakes.chorus.view.Etag
	fakes.chorus.mu.Unlock()
	require.Eventually(t, func() bool {
		observed := &server.team.observed
		observed.mu.RLock()
		defer observed.mu.RUnlock()
		return observed.view != nil && observed.view.Etag == etag
	}, 3*time.Second, 10*time.Millisecond, "the server's Chorus reader did not read swarm %s", etag)
}

// TestTeamObservationProgressLifetime verifies that agent-reported progress
// hides when the design role is blocked or the Builder's work is settled.
func TestTeamObservationProgressLifetime(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	guideRole := teamRole{Role: "guide", Handle: "guide-abc"}
	builder1 := teamRole{Role: "builder", Handle: "builder-1-abc", ServiceKey: "orders"}
	builder2 := teamRole{Role: "builder", Handle: "builder-2-abc", ServiceKey: "billing"}
	build1 := controlplane.BuildIdentity{ChangeID: "chg-1", StartedAt: now.Add(-time.Minute)}
	orders := controlplane.BuildWork{BuildIdentity: build1, ServiceKey: "orders"}

	obs := &teamObservation{
		terminalsKnown: true,
		terminals: map[string]observedTerminal{
			"t-guide": {Terminal: hc.Terminal{
				Address:    "t-guide",
				State:      hc.StateLive,
				Reported:   true,
				Labels:     map[string]string{labelProject: "p", labelRole: "guide", "chorus.handle": "guide-abc"},
				Status:     &hc.Status{State: "working"},
				Foreground: &hc.Foreground{Name: "claude"},
			}},
			"t-b1": {Terminal: hc.Terminal{
				Address:    "t-b1",
				State:      hc.StateLive,
				Reported:   true,
				Labels:     map[string]string{labelProject: "p", labelRole: "builder", "chorus.handle": "builder-1-abc"},
				Status:     &hc.Status{State: "working"},
				Foreground: &hc.Foreground{Name: "claude"},
			}},
			"t-b2": {Terminal: hc.Terminal{
				Address:    "t-b2",
				State:      hc.StateLive,
				Reported:   true,
				Labels:     map[string]string{labelProject: "p", labelRole: "builder", "chorus.handle": "builder-2-abc"},
				Status:     &hc.Status{State: "working"},
				Foreground: &hc.Foreground{Name: "claude"},
			}},
		},
		assignmentsKnown: true,
		assignments: controlplane.TeamAssignments{
			BuildIdentity: &build1,
			WorkerHasWork: map[string]bool{"builder-1-abc": true, "builder-2-abc": true},
			WorkerSlices:  map[string]string{"builder-1-abc": "orders", "builder-2-abc": "billing"},
			WorkerTasks:   map[string]controlplane.BuildWork{builder1.Handle: orders},
		},
	}

	nextStep := "Run refresh_story once draft compiles"
	guideRole = reportedRole(t, obs, guideRole, reportCaller{terminal: "t-guide"}, &genhighbay.TeamRoleProgress{
		Stage:     "designing",
		Headline:  "Drafting refund flow and service boundaries",
		NextStep:  &nextStep,
		UpdatedAt: now.Format(time.RFC3339),
		Steps: []*genhighbay.ProgressStep{
			{Title: "Read brief and outcomes", Status: "done"},
			{Title: "Write Story flows", Status: "in_progress"},
		},
	}, nil)
	builder1 = reportedRole(t, obs, builder1, reportCaller{terminal: "t-b1"}, &genhighbay.TeamRoleProgress{
		Stage:     "building",
		Headline:  "Implementing orders service handlers",
		UpdatedAt: now.Format(time.RFC3339),
		Steps:     []*genhighbay.ProgressStep{{Title: "Write handlers", Status: "in_progress"}},
	}, &orders)

	gotGuide := obs.roleState(now, guideRole, "/bin/zsh")
	require.NotNil(t, gotGuide.Progress)
	assert.Equal(t, "Drafting refund flow and service boundaries", gotGuide.Progress.Headline)
	require.Len(t, gotGuide.Progress.Steps, 2)

	// Parallel Builder slots never cross-contaminate, and omitted change_id
	// derives from the active build identity at projection time.
	gotB1 := obs.roleState(now, builder1, "/bin/zsh")
	require.NotNil(t, gotB1.Progress)
	assert.Equal(t, "Implementing orders service handlers", gotB1.Progress.Headline)
	require.NotNil(t, gotB1.Progress.ChangeID)
	assert.Equal(t, "chg-1", *gotB1.Progress.ChangeID)
	gotB2 := obs.roleState(now, builder2, "/bin/zsh")
	assert.Nil(t, gotB2.Progress)

	// Transitioning guide to blocked (needs_you) clears/hides stale progress
	// immediately. Herdr Core ends the turn as the status leaves working.
	obs.applyTerminals(hc.Event{
		Terminal: "t-guide",
		Change: hc.StatusChanged{
			Reported: true,
			Status:   &hc.Status{State: "blocked", Kind: "question"},
		},
	}, "p")
	obs.applyTerminals(hc.Event{Terminal: "t-guide", Change: hc.TurnEnded{Turn: 1, State: "blocked"}}, "p")
	gotBlocked := obs.roleState(now, guideRole, "/bin/zsh")
	assert.Equal(t, "needs_you", gotBlocked.State)
	assert.Equal(t, "question", gotBlocked.Attention)
	assert.Nil(t, gotBlocked.Progress, "stale working checklist must never sit beside a needs_you blocker")
	// The report stays the Architect's dated last report: a later turn does
	// not prove that the work it described ended.
	_, _, _, blockedWork := obs.observeRole(now, guideRole, "/bin/zsh")
	if assert.NotNil(t, blockedWork.LastReport, "the turn the report was made in ended") {
		assert.Equal(t, "Drafting refund flow and service boundaries", blockedWork.LastReport.Headline)
	}

	// Returning to working does not resurrect the cleared progress.
	obs.applyTerminals(hc.Event{
		Terminal: "t-guide",
		Change: hc.StatusChanged{
			Reported: true,
			Status:   &hc.Status{State: "working"},
		},
	}, "p")
	assert.Nil(t, obs.roleState(now, guideRole, "/bin/zsh").Progress)

	// Nor does a turn that ended while the observer missed its events: a
	// snapshot that shows the next turn at work retires the earlier report.
	guideRole = reportedRole(t, obs, guideRole, reportCaller{terminal: "t-guide"}, &genhighbay.TeamRoleProgress{
		Stage: "designing", Headline: "Comparing refund windows", UpdatedAt: now.Format(time.RFC3339),
	}, nil)
	require.NotNil(t, obs.roleState(now, guideRole, "/bin/zsh").Progress)
	next := obs.terminals["t-guide"].Terminal
	next.Turn++
	obs.applyTerminals(hc.Missed{Terminals: []hc.Terminal{
		next, obs.terminals["t-b1"].Terminal, obs.terminals["t-b2"].Terminal,
	}}, "p")
	assert.Equal(t, "working", obs.roleState(now, guideRole, "/bin/zsh").State)
	assert.Nil(t, obs.roleState(now, guideRole, "/bin/zsh").Progress,
		"the report described the turn that ended unseen")

	// Merging the open build hides the finished build's worker progress.
	obs.assignmentsRead(controlplane.TeamAssignments{
		BuildIdentity: &build1,
		Merged:        true,
	}, true)
	assert.Nil(t, obs.roleState(now, builder1, "/bin/zsh").Progress)
}

// TestReadTeamProjectsChorusChannelReadSeq verifies that ReadTeam populates
// ChannelReadSeq from Chorus Channel.Positions for the project's primary
// channel without altering roles absent from Positions.
func TestReadTeamProjectsChorusChannelReadSeq(t *testing.T) {
	t.Parallel()
	server, _ := teamServer(t)
	record, _ := server.currentTeam()
	_, err := registerTestAgent(server, "guide-123", "guide", t.TempDir())
	require.NoError(t, err)
	_, err = registerTestAgent(server, "builder-123", "builder", t.TempDir())
	require.NoError(t, err)
	server.team.observed.chorusRead(&genchorus.SwarmView{
		Swarm: record.Team,
		Etag:  "v7",
		Channels: []*genchorus.Channel{{
			Name:    "#" + record.Team,
			HeadSeq: 12,
			Positions: []*genchorus.Position{
				{Handle: "guide-123", ReadSeq: 12, Behind: 0},
				{Handle: "builder-123", ReadSeq: 9, Behind: 3, Mentioned: true},
			},
		}},
	}, true)

	snap, err := server.ReadTeam(t.Context())
	require.NoError(t, err)
	byHandle := make(map[string]*genhighbay.TeamRoleState, len(snap.Roles))
	for _, role := range snap.Roles {
		byHandle[role.Handle] = role
	}
	require.NotNil(t, byHandle["guide-123"].ChannelReadSeq)
	assert.Equal(t, 12, *byHandle["guide-123"].ChannelReadSeq)
	require.NotNil(t, byHandle["builder-123"].ChannelReadSeq)
	assert.Equal(t, 9, *byHandle["builder-123"].ChannelReadSeq)
}

// TestProgressScopeStaysFixedAcrossActiveChangeSwitch proves an Architect
// progress checklist recorded without a change_id stays Project-only even after
// the Architect later switches activity onto a different change.
func TestProgressScopeStaysFixedAcrossActiveChangeSwitch(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	guideRole := teamRole{Role: "guide", Handle: "guide-abc"}
	obs := &teamObservation{
		terminalsKnown: true,
		terminals: map[string]observedTerminal{
			"t-guide": {Terminal: hc.Terminal{
				Address:    "t-guide",
				State:      hc.StateLive,
				Reported:   true,
				Labels:     map[string]string{labelProject: "p", labelRole: "guide", "chorus.handle": "guide-abc"},
				Status:     &hc.Status{State: "working"},
				Foreground: &hc.Foreground{Name: "claude"},
			}},
		},
	}

	obs.recordRoleActivity(time.Now, "guide", "guide-abc", "chg-receipts", "Reading receipts brief", nil)
	guideRole = reportedRole(t, obs, guideRole, reportCaller{terminal: "t-guide"}, &genhighbay.TeamRoleProgress{
		Stage:     "discovering",
		Headline:  "Mapping receipt delivery paths",
		UpdatedAt: now.Format(time.RFC3339),
		Steps:     []*genhighbay.ProgressStep{{Title: "Inspect receipts brief", Status: "in_progress"}},
	}, nil)

	// Architect later reads a separate invoices brief without sending a new report_progress.
	obs.recordRoleActivity(time.Now, "guide", "guide-abc", "chg-invoices", "Reading invoices brief", nil)

	got := obs.roleState(now, guideRole, "/bin/zsh")
	require.NotNil(t, got.ActiveChangeID)
	assert.Equal(t, "chg-invoices", *got.ActiveChangeID)
	require.NotNil(t, got.Progress)
	assert.Nil(t, got.Progress.ChangeID, "omitted progress change_id must stay Project-only and never re-bind to a later ActiveChangeID")
}

// TestBuilderProgressFollowsAssignment keeps each checklist between turns and
// retires it when its Builder moves to a new service or restarts.
func TestBuilderProgressFollowsAssignment(t *testing.T) {
	var observed teamObservation
	now := time.Now().UTC()
	sibling := teamRole{Role: "builder", Handle: "builder-first"}
	idle := teamRole{Role: "builder", Handle: "builder-second"}
	build := controlplane.BuildIdentity{ChangeID: "change", StartedAt: now}
	orders := controlplane.BuildWork{BuildIdentity: build, TargetID: "target-1", ServiceKey: "orders"}
	billing := controlplane.BuildWork{BuildIdentity: build, TargetID: "target-1", ServiceKey: "billing"}
	tasks := controlplane.TeamAssignments{BuildIdentity: &build, WorkerTasks: map[string]controlplane.BuildWork{
		sibling.Handle: orders, idle.Handle: billing,
	}}
	observed.assignmentsRead(tasks, true)
	observed.applyTerminals(hc.Snapshot{Terminals: []hc.Terminal{
		{Address: "t1", State: hc.StateLive, Reported: true, Status: &hc.Status{State: "working"},
			Labels: map[string]string{labelRole: sibling.Role, "chorus.handle": sibling.Handle}},
		{Address: "t2", State: hc.StateLive, Reported: true, Status: &hc.Status{State: "working"},
			Labels: map[string]string{labelRole: idle.Role, "chorus.handle": idle.Handle}},
	}}, "project")
	orderProgress := &genhighbay.TeamRoleProgress{
		Stage: "building", Headline: "Implementing orders", UpdatedAt: now.Format(time.RFC3339), ChangeID: &build.ChangeID,
	}
	billingProgress := &genhighbay.TeamRoleProgress{
		Stage: "building", Headline: "Implementing billing", UpdatedAt: now.Format(time.RFC3339), ChangeID: &build.ChangeID,
	}
	sibling = reportedRole(t, &observed, sibling, reportCaller{terminal: "t1"}, orderProgress, &orders)
	idle = reportedRole(t, &observed, idle, reportCaller{terminal: "t2"}, billingProgress, &billing)
	observed.applyTerminals(hc.Event{Terminal: "t2", Change: hc.StatusChanged{
		Status: &hc.Status{State: "idle"}, Reported: true,
	}}, "project")
	// The assignment's checklist outlives the turn that ended.
	observed.applyTerminals(hc.Event{Terminal: "t2", Change: hc.TurnEnded{Turn: 1, State: "idle"}}, "project")
	role, _, _, waitingWork := observed.observeRole(now, idle, "")
	assert.Equal(t, "waiting", role.State)
	assert.Equal(t, billingProgress, role.Progress)
	assert.Equal(t, genhighbay.BuildTargetID("target-1"), waitingWork.AssignedTarget)
	assert.Equal(t, orderProgress, observed.roleState(now, sibling, "").Progress)
	observed.applyTerminals(hc.Event{Terminal: "t2", Change: hc.StatusChanged{
		Status: &hc.Status{State: "blocked", Kind: "auth"}, Reported: true,
	}}, "project")
	blocked := observed.roleState(now, idle, "")
	assert.Equal(t, "needs_you", blocked.State)
	assert.Equal(t, billingProgress, blocked.Progress, "a sign-in prompt keeps this assignment's checklist")
	observed.applyTerminals(hc.Event{Terminal: "t2", Change: hc.StatusChanged{
		Status: &hc.Status{State: "working"}, Reported: true,
	}}, "project")
	assert.Equal(t, billingProgress, observed.roleState(now, idle, "").Progress)

	tasks.WorkerTasks = map[string]controlplane.BuildWork{
		sibling.Handle: orders, idle.Handle: {BuildIdentity: build, TargetID: "target-2", ServiceKey: "notices"},
	}
	observed.assignmentsRead(tasks, true)
	reassigned, _, _, newWork := observed.observeRole(now, idle, "")
	assert.Equal(t, genhighbay.BuildTargetID("target-2"), newWork.AssignedTarget)
	assert.Nil(t, reassigned.Progress, "the new target must not show the previous target's checklist")
	idle = reportedRole(t, &observed, idle, reportCaller{terminal: "t2"}, billingProgress, new(tasks.WorkerTasks[idle.Handle]))
	require.NotNil(t, observed.roleState(now, idle, "").Progress)
	observed.applyTerminals(hc.Event{Terminal: "t2", Change: hc.Restarted{Terminal: hc.Terminal{
		Address: "t2", State: hc.StateLive, PID: 7, Reported: true, Status: &hc.Status{State: "working"},
		Labels: map[string]string{labelRole: idle.Role, "chorus.handle": idle.Handle},
	}}}, "project")
	assert.Nil(t, observed.roleState(now, idle, "").Progress, "the restarted program did none of that work")
	assert.Equal(t, orderProgress, observed.roleState(now, sibling, "").Progress)
	tasks.Paused = true
	observed.assignmentsRead(tasks, true)
	_, _, _, pausedWork := observed.observeRole(now, idle, "")
	assert.Empty(t, pausedWork.AssignedTarget, "paused work has no active target")
}

// TestConnectedArchitectShowsItsLastReport follows an Architect that runs
// outside Herdr. Its checklist is live only while a Highbay operation it
// called is pending, and only when Highbay saw, while accepting the report,
// that no terminal stands for it. Otherwise, including a quiet minute after
// the report and while it waits for messages, the report is its dated last
// report. A report accepted while Highbay reconnects to Herdr Core names no
// program.
func TestConnectedArchitectShowsItsLastReport(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	quiet := now.Add(time.Minute)
	guide := teamRole{Role: "guide", Handle: "guide-abc"}
	var obs teamObservation
	obs.chorusRead(&genchorus.SwarmView{Agents: []*genchorus.Agent{
		{Handle: guide.Handle, LastSeenUnix: quiet.Unix()},
	}}, true)
	progress := &genhighbay.TeamRoleProgress{
		Stage: "designing", Headline: "Reading the request", UpdatedAt: now.Format(time.RFC3339),
	}
	// dated asserts the Architect shows the report only as dated history.
	dated := func(role teamRole, at time.Time, state, why string) {
		t.Helper()
		observed, _, _, work := obs.observeRole(at, role, "")
		assert.Equal(t, genhighbay.RoleAvailability("connected"), observed.Availability, why)
		assert.Equal(t, state, observed.State, why)
		assert.Nil(t, observed.Progress, why)
		if assert.NotNil(t, work.LastReport, why) {
			assert.Equal(t, progress.Headline, work.LastReport.Headline, why)
		}
	}
	finish := obs.recordRoleActivity(func() time.Time { return now }, guide.Role, guide.Handle, "", "Reviewing the request", nil)
	unseen := reportedRole(t, &obs, guide, reportCaller{outside: true}, progress, nil)
	obs.applyTerminals(hc.Snapshot{}, "p")
	dated(unseen, now, "working", "Highbay could not tell which program reported")

	seen := reportedRole(t, &obs, guide, reportCaller{outside: true}, progress, nil)
	assert.Equal(t, progress, obs.roleState(now, seen, "").Progress, "the Architect is working on what it reported")
	finish(controlplane.RoleStepRetain, "", "")
	dated(seen, now, "unknown", "the operation returned")
	dated(seen, quiet, "unknown", "a quiet minute later")
	obs.chorusRead(&genchorus.SwarmView{Agents: []*genchorus.Agent{
		{Handle: guide.Handle, WatchingOnThisServer: true},
	}}, true)
	dated(seen, quiet, "waiting", "waiting for messages")
}

// TestAttachedArchitectStartsWithoutEarlierChecklist starts Architect
// programs the way a coding session does, through attach_guide. In the user's
// own shell the terminal and its PID stay the same, so only the program_id
// tells the programs apart. The program that attached last keeps its report
// when it attaches again after the project server restarts. A new program
// shows none of the earlier report, and neither does the earlier session
// attaching again after Highbay started a program for the role. The
// registration keeps each report as the stopped role's last report. A session
// another program replaced, still connected or with a call in flight, can no
// longer report or show a step as the Architect's. A start that Herdr Core
// refuses replaces nothing: the attached session keeps its report, unless a
// report arrived since, and its authority to report.
func TestAttachedArchitectStartsWithoutEarlierChecklist(t *testing.T) {
	t.Parallel()
	server, fakes := teamServer(t)
	first, second := strings.Repeat("a", 32), strings.Repeat("b", 32)
	attach := func(server *Server, program string) string {
		t.Helper()
		attached, err := server.AttachGuide(teamContext(server.state), &genproject.AttachGuidePayload{ProgramID: program})
		require.NoError(t, err)
		guidePresentInChorus(server, server.now())
		observeCore(t, server, fakes)
		require.NotEqual(t, genhighbay.RoleAvailability("stopped"), roleOf(t, server, "guide").Availability,
			"a stopped role shows its last report whichever program attached")
		return attached.Handle
	}
	report := func(server *Server, handle, program, headline string) error {
		t.Helper()
		return server.RecordRoleProgress("guide", handle, program, "", &genhighbay.TeamRoleProgress{
			Stage: "designing", Headline: headline,
		}, nil)
	}
	// replaced asserts that a report from program is refused as one from a
	// session that no longer runs the Architect.
	replaced := func(err error) {
		t.Helper()
		var refusal *goa.ServiceError
		require.ErrorAs(t, err, &refusal)
		assert.Equal(t, "architect_replaced", refusal.Name)
	}
	// history reads the report Activity shows as the Architect's last one.
	history := func(server *Server) *genhighbay.AgentReport {
		record, roles := server.currentTeam()
		_, _, _, work := server.team.observed.observeRole(server.now(), server.guide(record, roles), "")
		return work.LastReport
	}
	handle := attach(server, first)
	require.NoError(t, report(server, handle, first, "Reviewing delivery options"))
	require.NotNil(t, history(server))

	reopened := reopenTeamServer(t, server)
	attach(reopened, first)
	require.NotNil(t, history(reopened), "the program that attached last keeps its report after a restart")
	assert.Equal(t, "Reviewing delivery options", history(reopened).Headline)

	attach(reopened, second)
	assert.Nil(t, roleOf(t, reopened, "guide").Progress, "the new program has not reported yet")
	assert.Nil(t, history(reopened), "the new program shows no earlier report")
	// The first session is still connected, or its call was in flight while
	// the second attached: neither its report nor its step is the Architect's.
	replaced(report(reopened, handle, first, "Still reviewing delivery options"))
	assert.Nil(t, history(reopened), "the replaced session's report is not saved")
	guide := controlplane.Principal{Kind: controlplane.CallerGuide, CallerID: handle, Program: first}
	assert.Nil(t, reopened.RecordRoleActivity(t.Context(), guide, "", "Reviewing the request", nil))
	assert.NotEqual(t, "working", roleOf(t, reopened, "guide").State, "the replaced session's step is not shown")
	guide.Program = second
	finish := reopened.RecordRoleActivity(t.Context(), guide, "", "Reviewing the request", nil)
	working := roleOf(t, reopened, "guide")
	assert.Equal(t, "working", working.State)
	assert.Nil(t, working.Progress, "the new program's work is not the earlier report")
	finish(controlplane.RoleStepRetain, "", "")
	record, roles := reopened.currentTeam()
	require.NotNil(t, reopened.guide(record, roles).LastReport)
	assert.Equal(t, "Reviewing delivery options", reopened.guide(record, roles).LastReport.Headline)

	start, err := reopened.forgetPreviousProgram(teamRole{Role: "guide", Handle: handle}, &genhighbay.RoleAgentChoice{Client: "codex"})
	require.NoError(t, err)
	replaced(report(reopened, handle, second, "Choosing a carrier"))
	replaced(report(reopened, handle, "", "Choosing a carrier"))
	require.NoError(t, report(reopened, handle, start.after.Program, "Comparing carriers"))
	require.NotNil(t, history(reopened), "the program Highbay started reported")
	assert.Equal(t, "Comparing carriers", history(reopened).Headline)
	attach(reopened, second)
	assert.Nil(t, history(reopened), "the earlier session attaching again is a new program")

	// Once the attached session's Chorus presence expires, a start can replace
	// it. A start that Herdr Core refuses runs no program: the attached
	// session keeps its report and still reports. A start whose outcome is
	// unknown may run one, so the attached session no longer reports.
	require.NoError(t, report(reopened, handle, second, "Booking the carrier"))
	shown := []string{}
	restart := func(launch error) error {
		t.Helper()
		guidePresentInChorus(reopened, reopened.now().Add(-2*chorusOnlineWindow))
		fakes.core.mu.Lock()
		fakes.core.runErr = launch
		fakes.core.mu.Unlock()
		defer func() {
			fakes.core.mu.Lock()
			fakes.core.runErr = nil
			fakes.core.mu.Unlock()
			guidePresentInChorus(reopened, reopened.now())
		}()
		return restartRoleError(reopened, userContext(reopened.state), &genhighbay.RestartTeamRolePayload{
			Role: "guide", ManagedTerminalIDs: shown,
		})
	}
	refusal := &hc.KindError{Code: -32000, Kind: "name_taken", Message: "a live terminal is already named \"guide\""}
	assert.Equal(t, "team_unavailable", errorName(restart(refusal)))
	require.NotNil(t, history(reopened), "a refused start keeps the attached session's report")
	assert.Equal(t, "Booking the carrier", history(reopened).Headline)
	require.NoError(t, report(reopened, handle, second, "Confirming the booking"),
		"a refused start keeps the attached session's authority to report")
	// A report saved while the refused start ran stays: the start gives back
	// only what it changed.
	fakes.core.mu.Lock()
	fakes.core.onRun = func(req hc.RunRequest) {
		program := req.Env[ManagedProgramEnv]
		assert.True(t, validManagedProgramID(program))
		assert.NoError(t, report(reopened, handle, program, "Reported during the start"))
	}
	fakes.core.mu.Unlock()
	assert.Equal(t, "team_unavailable", errorName(restart(refusal)))
	fakes.core.mu.Lock()
	fakes.core.onRun = nil
	fakes.core.mu.Unlock()
	require.NotNil(t, history(reopened))
	assert.Equal(t, "Reported during the start", history(reopened).Headline)
	// Herdr Core answers "unavailable" after a start whose terminals it could
	// not save, and a closed connection says nothing: either start may run a
	// program, so the attached session no longer reports.
	for _, start := range []struct {
		program string
		outcome error
	}{
		{program: second, outcome: &hc.KindError{Code: -32000, Kind: "unavailable",
			Message: "cannot save terminals: no space left on device; the operation may already have completed"}},
		{program: first, outcome: hc.ErrClosed},
	} {
		attach(reopened, start.program)
		require.NoError(t, report(reopened, handle, start.program, "Paying the carrier"))
		assert.Equal(t, "team_unavailable", errorName(restart(start.outcome)))
		replaced(report(reopened, handle, start.program, "Still paying the carrier"))
	}

	// Successive managed launches reuse the registration. Each launch can
	// report as soon as it starts, and only its reports count afterward.
	var programs []string
	fakes.core.mu.Lock()
	fakes.core.onRun = func(req hc.RunRequest) {
		program := req.Env[ManagedProgramEnv]
		programs = append(programs, program)
		assert.True(t, validManagedProgramID(program))
		assert.NoError(t, report(reopened, handle, program, "Starting the managed Architect"))
	}
	fakes.core.mu.Unlock()
	require.NoError(t, restart(nil))
	terminals, err := fakes.core.List(t.Context(), hc.ListRequest{Labels: map[string]string{labelRole: "guide"}})
	require.NoError(t, err)
	require.Len(t, terminals, 1)
	shown = []string{terminals[0].Address}
	require.NoError(t, restart(nil))
	require.Len(t, programs, 2)
	assert.NotEqual(t, programs[0], programs[1])
	replaced(report(reopened, handle, programs[0], "Reporting from the previous launch"))
	previousGuide := controlplane.Principal{Kind: controlplane.CallerGuide, CallerID: handle, Program: programs[0]}
	assert.Nil(t, reopened.RecordRoleActivity(t.Context(), previousGuide, "", "Previous launch", nil))
	require.NotNil(t, history(reopened))
	assert.Equal(t, "Starting the managed Architect", history(reopened).Headline)
}

// TestAttachedArchitectReportNeedsItsOwnTerminal attaches a second Architect
// session in its own terminal while Highbay still sees the first session's
// terminal as the Architect's. The second session's first report, made
// before Highbay sees its terminal relabeled, is saved as its dated last
// report: the terminal Highbay sees is not the one the session attached in,
// so the report never becomes that terminal's checklist. Its next report,
// once Highbay sees its terminal, is the Architect's current checklist.
func TestAttachedArchitectReportNeedsItsOwnTerminal(t *testing.T) {
	t.Parallel()
	server, fakes := teamServer(t)
	record, _ := server.currentTeam()
	first, second := strings.Repeat("a", 32), strings.Repeat("b", 32)
	// session adds a live terminal in the project folder whose program works
	// on a turn, and attaches the program from it.
	session := func(address string, pid uint32, program string) string {
		t.Helper()
		fakes.core.add(hc.Terminal{
			Address: address, State: hc.StateLive, PID: pid, Cwd: record.Directory,
			Reported: true, Status: &hc.Status{State: "working"},
			Foreground: &hc.Foreground{Argv: []string{"/bin/claude"}, PID: int32(pid)},
		})
		attached, err := server.AttachGuide(teamContext(server.state), &genproject.AttachGuidePayload{
			ProgramID: program, HcTerminalID: &address,
		})
		require.NoError(t, err)
		require.True(t, attached.HasTerminal)
		return attached.Handle
	}
	report := func(handle, program, headline string) {
		t.Helper()
		require.NoError(t, server.RecordRoleProgress("guide", handle, program, "", &genhighbay.TeamRoleProgress{
			Stage: "designing", Headline: headline,
		}, nil))
	}
	// history reads the report Activity shows as the Architect's last one.
	history := func() *genhighbay.AgentReport {
		record, roles := server.currentTeam()
		_, _, _, work := server.team.observed.observeRole(server.now(), server.guide(record, roles), "")
		return work.LastReport
	}

	handle := session("t-first", 11, first)
	observeCore(t, server, fakes)
	guidePresentInChorus(server, server.now())
	report(handle, first, "Reading the request")
	require.NotNil(t, roleOf(t, server, "guide").Progress)

	session("t-second", 12, second)
	report(handle, second, "Comparing pickup windows")
	assert.Nil(t, roleOf(t, server, "guide").Progress,
		"Highbay sees only the first session's terminal at work, which did not make the report")
	if dated := history(); assert.NotNil(t, dated) {
		assert.Equal(t, "Comparing pickup windows", dated.Headline)
	}
	observeCore(t, server, fakes)
	assert.Nil(t, roleOf(t, server, "guide").Progress,
		"a report saved without its terminal stays dated once Highbay sees that terminal")

	report(handle, second, "Drafting the pickup flow")
	current := roleOf(t, server, "guide")
	require.NotNil(t, current.Progress)
	assert.Equal(t, "Drafting the pickup flow", current.Progress.Headline)
}

// reportedRole gives an observation test role with report as Highbay accepted
// it at its UpdatedAt time from caller, naming the program the observation
// confirms for role.
func reportedRole(
	t *testing.T, observation *teamObservation, role teamRole, caller reportCaller,
	report *genhighbay.TeamRoleProgress, work *controlplane.BuildWork,
) teamRole {
	t.Helper()
	reportedAt, err := time.Parse(time.RFC3339, report.UpdatedAt)
	require.NoError(t, err)
	role.LastReport = newAgentReport(report, work, reportedAt, observation.reportingProgram(role, caller))
	return role
}

// TestReadWorkspaceTeamReportsPendingActivityState verifies that
// ReadWorkspaceTeam surfaces in-flight Highbay operations in PendingActivities
// atomically with the role snapshot and clears the pending marker once the
// operation completes.
func TestReadWorkspaceTeamReportsPendingActivityState(t *testing.T) {
	t.Parallel()
	server, _ := teamServer(t)
	_, err := registerTestAgent(server, "guide-123", "guide", t.TempDir())
	require.NoError(t, err)
	server.team.observed.replaceTerminals([]hc.Terminal{{
		Address:  "t-guide",
		State:    hc.StateLive,
		Reported: true,
		Labels:   map[string]string{labelRole: "guide", "chorus.handle": "guide-123", labelManaged: "true"},
		Status:   &hc.Status{State: "working"},
	}})

	guide := controlplane.Principal{Kind: controlplane.CallerGuide, CallerID: "guide-123"}
	finish := server.RecordRoleActivity(t.Context(), guide, "chg-1", "Revising the proposal", nil)
	require.NotNil(t, finish)

	wt, err := server.ReadWorkspaceTeam(t.Context())
	require.NoError(t, err)
	key := controlplane.RoleActivityKey("guide", "guide-123")
	assert.True(t, wt.PendingActivities[key], "in-flight operation must be flagged pending on ReadWorkspaceTeam")

	finish(controlplane.RoleStepRetain, "", "")
	wt, err = server.ReadWorkspaceTeam(t.Context())
	require.NoError(t, err)
	assert.False(t, wt.PendingActivities[key], "completed operation must clear its pending marker on ReadWorkspaceTeam")
}

// TestBuilderReportAcceptedWhileTerminalIdleStaysDated proves a Builder
// report accepted from its live terminal while Herdr reports the terminal
// idle is dated history, never current progress, even after the terminal
// turns working. The positive control (working at acceptance) is current.
func TestBuilderReportAcceptedWhileTerminalIdleStaysDated(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	builder := teamRole{Role: "builder", Handle: "builder-1-abc", ServiceKey: "orders"}
	build := controlplane.BuildIdentity{ChangeID: "chg-1", StartedAt: now.Add(-time.Minute)}
	work := controlplane.BuildWork{BuildIdentity: build, ServiceKey: "orders"}
	progress := &genhighbay.TeamRoleProgress{
		Stage: "building", Headline: "Implementing orders service handlers",
		UpdatedAt: now.Format(time.RFC3339),
	}
	observe := func(status string) (*teamObservation, teamRole) {
		obs := &teamObservation{
			terminalsKnown: true,
			terminals: map[string]observedTerminal{
				"t-b1": {Terminal: hc.Terminal{
					Address:    "t-b1",
					State:      hc.StateLive,
					Reported:   true,
					Labels:     map[string]string{labelProject: "p", labelRole: "builder", "chorus.handle": builder.Handle, labelManaged: "true"},
					Status:     &hc.Status{State: status},
					Foreground: &hc.Foreground{Name: "claude"},
				}},
			},
			assignmentsKnown: true,
			assignments: controlplane.TeamAssignments{
				BuildIdentity: &build,
				WorkerHasWork: map[string]bool{builder.Handle: true},
				WorkerTasks:   map[string]controlplane.BuildWork{builder.Handle: work},
			},
		}
		return obs, reportedRole(t, obs, builder, reportCaller{terminal: "t-b1"}, progress, &work)
	}

	idleObs, idleRole := observe("idle")
	idleObs.applyTerminals(hc.Event{Terminal: "t-b1", Change: hc.StatusChanged{
		Reported: true,
		Status:   &hc.Status{State: "working"},
	}}, "p")
	assert.Nil(t, idleObs.roleState(now, idleRole, "").Progress,
		"a report accepted while the terminal was idle must never become current when it turns working")
	_, _, _, idleWork := idleObs.observeRole(now, idleRole, "")
	if assert.NotNil(t, idleWork.LastReport, "the idle-accepted report is kept as dated history") {
		assert.Equal(t, progress.Headline, idleWork.LastReport.Headline)
	}

	workingObs, workingRole := observe("working")
	got := workingObs.roleState(now, workingRole, "")
	require.NotNil(t, got.Progress, "a report accepted while the terminal was working is current")
	assert.Equal(t, progress.Headline, got.Progress.Headline)
}

// TestStartedBuilderProgressNeedsOwnTerminal proves a Builder Highbay
// started only earns current progress when its report
// arrives from its own terminal. A missing terminal header or a different
// terminal keeps the report dated, headline kept. While Highbay keeps a
// replacement terminal for the role, the terminal it replaced stays dated
// even when it is the only one live. A person who takes over the terminal
// can keep its running relay or start a fresh one that takes over reporting.
func TestStartedBuilderProgressNeedsOwnTerminal(t *testing.T) {
	t.Parallel()
	server, _ := teamServer(t)
	agent, err := registerTestAgent(server, "builder-1", "builder", t.TempDir())
	require.NoError(t, err)
	handle := agent.ActorID
	now := time.Now().UTC()
	build := controlplane.BuildIdentity{ChangeID: "chg-1", StartedAt: now.Add(-time.Minute)}
	work := controlplane.BuildWork{BuildIdentity: build, ServiceKey: "orders"}

	start, err := server.state.startProgram(handle, "codex", "")
	require.NoError(t, err)
	program := start.after.Program
	require.True(t, validManagedProgramID(program))
	require.NoError(t, server.state.bindAgentSession(handle, "t-b1"))

	server.team.observed.replaceTerminals([]hc.Terminal{{
		Address:  "t-b1",
		PID:      1001,
		State:    hc.StateLive,
		Reported: true,
		Labels:   map[string]string{labelRole: "builder", "chorus.handle": handle, labelManaged: "true"},
		Status:   &hc.Status{State: "working"},
	}})
	server.team.observed.assignmentsRead(controlplane.TeamAssignments{
		BuildIdentity: &build,
		WorkerHasWork: map[string]bool{handle: true},
		WorkerTasks:   map[string]controlplane.BuildWork{handle: work},
	}, true)

	dated := func(terminal, headline string) {
		t.Helper()
		require.NoError(t, server.RecordRoleProgress("builder", handle, program, terminal, &genhighbay.TeamRoleProgress{
			Stage: "building", Headline: headline,
		}, &work))
		assert.Nil(t, roleOf(t, server, "builder").Progress,
			"report from terminal %q must stay dated", terminal)
		_, _, _, roleWork := server.team.observed.observeRole(server.now(),
			teamRole{Role: "builder", Handle: handle, LastReport: server.state.sessions[handle].LastReport}, "")
		if assert.NotNil(t, roleWork.LastReport, "the dated report is kept") {
			assert.Equal(t, headline, roleWork.LastReport.Headline)
		}
	}
	dated("", "Implementing orders handlers")
	dated("t-old", "Implementing orders handlers again")

	require.NoError(t, server.RecordRoleProgress("builder", handle, program, "t-b1", &genhighbay.TeamRoleProgress{
		Stage: "building", Headline: "Implementing orders handlers live",
	}, &work))
	got := roleOf(t, server, "builder")
	require.NotNil(t, got.Progress, "a report from the saved managed terminal is current")
	assert.Equal(t, "Implementing orders handlers live", got.Progress.Headline)

	for _, tc := range []struct {
		name    string
		program string
		message string
	}{
		{"missing program", "", "Highbay did not receive this connection's program ID"},
		{"different program", managedProgramPrefix + strings.Repeat("a", 64), "Another program now runs this role"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := server.RecordRoleProgress("builder", handle, tc.program, "t-b1", &genhighbay.TeamRoleProgress{
				Stage: "building", Headline: "This report must be refused",
			}, &work)
			var refusal *goa.ServiceError
			require.ErrorAs(t, err, &refusal)
			assert.Equal(t, "architect_replaced", refusal.Name)
			assert.Contains(t, refusal.Message, tc.message)
			assert.Equal(t, got.Progress, roleOf(t, server, "builder").Progress)
		})
	}

	// Highbay saved a replacement terminal that Herdr does not show yet; the
	// program in t-b1 still runs and reports.
	require.NoError(t, server.state.bindAgentSession(handle, "t-b2"))
	dated("t-b1", "Implementing orders handlers in the replaced terminal")

	// The person took t-b1 over: Highbay no longer keeps a terminal for the
	// Builder, and t-b1 is the role's one live terminal.
	require.NoError(t, server.state.bindAgentSession(handle, "t-b1"))
	server.team.observed.replaceTerminals([]hc.Terminal{{
		Address:  "t-b1",
		PID:      1001,
		State:    hc.StateLive,
		Reported: true,
		Labels:   map[string]string{labelRole: "builder", "chorus.handle": handle},
		Status:   &hc.Status{State: "working"},
	}})
	require.NoError(t, server.state.confirmManagedTerminalEnded("t-b1"))
	require.NoError(t, server.RecordRoleProgress("builder", handle, program, "t-b1", &genhighbay.TeamRoleProgress{
		Stage: "building", Headline: "Continuing after the person took over",
	}, &work), "relabeling the terminal keeps the same running reporter")
	assert.Equal(t, program, server.state.sessions[handle].Program)
	assert.Error(t, server.RecordRoleProgress("builder", handle, "", "t-old", &genhighbay.TeamRoleProgress{
		Stage: "building", Headline: "Reporting from a different terminal",
	}, &work))

	server.team.observed.replaceTerminals([]hc.Terminal{{
		Address:  "t-b1",
		PID:      1002,
		State:    hc.StateLive,
		Reported: true,
		Labels:   map[string]string{labelRole: "builder", "chorus.handle": handle},
		Status:   &hc.Status{State: "working"},
	}})
	require.NoError(t, server.RecordRoleProgress("builder", handle, "", "t-b1", &genhighbay.TeamRoleProgress{
		Stage: "building", Headline: "Implementing orders handlers in the person's terminal",
	}, &work))
	got = roleOf(t, server, "builder")
	require.NotNil(t, got.Progress, "a report from the terminal the person took over is current")
	assert.Equal(t, "Implementing orders handlers in the person's terminal", got.Progress.Headline)
	assert.Empty(t, server.state.sessions[handle].Program)
	assert.Error(t, server.RecordRoleProgress("builder", handle, program, "t-b1", &genhighbay.TeamRoleProgress{
		Stage: "building", Headline: "Reporting after the new client took over",
	}, &work))
	caller := controlplane.Principal{Kind: controlplane.CallerBuilder, CallerID: handle, Terminal: "t-b1"}
	previous := caller
	previous.Program = program
	assert.Nil(t, server.RecordRoleActivity(t.Context(), previous, build.ChangeID, "Old work", &build))
	finish := server.RecordRoleActivity(t.Context(), caller, build.ChangeID, "Checking the code", &build)
	require.NotNil(t, finish)
	finish(controlplane.RoleStepRetain, "", "")

	// A new Highbay launch invalidates the user reporter before the terminal
	// is saved, even if the retirement event for its old binding arrives late.
	require.NoError(t, server.state.bindAgentSession(handle, "t-b1"))
	replacement, err := server.state.startProgram(handle, "codex", "")
	require.NoError(t, err)
	require.NoError(t, server.state.confirmManagedTerminalEnded("t-b1"))
	assert.Nil(t, server.RecordRoleActivity(t.Context(), caller, build.ChangeID, "Old work", &build))
	assert.Error(t, server.RecordRoleProgress("builder", handle, "", "t-b1", &genhighbay.TeamRoleProgress{
		Stage: "building", Headline: "Reporting after Highbay restarted the role",
	}, &work))
	assert.Equal(t, replacement.after.Program, server.state.sessions[handle].Program)
	require.NoError(t, server.state.undoProgramStart(replacement))
	assert.Empty(t, server.state.sessions[handle].Program, "a refused launch restores the user reporter")
	assert.Empty(t, server.state.trackedTerminalBindings(), "a refused launch does not restore the retired terminal binding")
	assert.True(t, server.state.sessions[handle].Retired)
	replacement, err = server.state.startProgram(handle, "codex", "")
	require.NoError(t, err)
	require.NoError(t, server.state.bindAgentSession(handle, "t-b2"))
	server.team.observed.replaceTerminals([]hc.Terminal{{
		Address:  "t-b2",
		PID:      1003,
		State:    hc.StateLive,
		Reported: true,
		Labels:   map[string]string{labelRole: "builder", "chorus.handle": handle},
		Status:   &hc.Status{State: "working"},
	}})
	require.NoError(t, server.state.confirmManagedTerminalEnded("t-b2"))
	caller.Terminal = "t-b2"
	finish = server.RecordRoleActivity(t.Context(), caller, build.ChangeID, "Checking the restarted client", &build)
	require.NotNil(t, finish, "an activity step can claim reporting before the first checklist")
	finish(controlplane.RoleStepRetain, "", "")
	assert.Empty(t, server.state.sessions[handle].Program)
	previous.Terminal, previous.Program = "t-b2", replacement.after.Program
	assert.Nil(t, server.RecordRoleActivity(t.Context(), previous, build.ChangeID, "Old launch work", &build))
}
