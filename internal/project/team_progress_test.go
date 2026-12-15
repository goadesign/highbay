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
	require.NoError(t, server.RecordRoleProgress("builder", agent.ActorID, &genhighbay.TeamRoleProgress{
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
	build, ok := report.stoppedReport(work).Subject.AsBuild()
	require.True(t, ok)
	assert.True(t, build.CurrentAssignment)
	work.RepairRunID = "repair-run"
	earlierBuild, ok := report.stoppedReport(work).Subject.AsBuild()
	require.True(t, ok)
	assert.False(t, earlierBuild.CurrentAssignment, "a repair of the same service is a new assignment")
	raw, err := readPrivate(path)
	require.NoError(t, err)
	assert.Contains(t, string(raw), "Compare pickup windows")
	assert.Contains(t, string(raw), "Read the contract")
	assert.NotContains(t, string(raw), "verifying")
	assert.NotContains(t, string(raw), "Wait for the picker")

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
	if managed {
		_, err := server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{
			To: "guide", Text: "Review the delivery options.",
		}, nil)
		require.NoError(t, err)
	} else {
		attached, err := server.AttachGuide(teamContext(server.state), &genproject.AttachGuidePayload{})
		require.NoError(t, err)
		require.False(t, attached.HasTerminal)
	}
	record, roles := server.currentTeam()
	guide := server.guide(record, roles)
	terminal := managedGuideAddress(server)
	observeCore(t, server, fakes)
	cp := progressControlPlane(t, server, fakes)
	if !managed {
		changeChorus(t, server, fakes, func(view *genchorus.SwarmView) {
			view.Agents = []*genchorus.Agent{{Handle: guide.Handle, LastSeenUnix: server.now().Unix()}}
		})
	}
	agent := controlplane.WithPrincipal(t.Context(), controlplane.Principal{
		ID: record.Owner, CallerID: guide.Handle, Kind: controlplane.CallerGuide,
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

	attached, err := reopened.AttachGuide(teamContext(saved), &genproject.AttachGuidePayload{})
	require.NoError(t, err)
	assert.Equal(t, guide.Handle, attached.Handle)
	changeChorus(t, reopened, fakes, func(view *genchorus.SwarmView) {
		view.Agents = []*genchorus.Agent{{Handle: guide.Handle, LastSeenUnix: reopened.now().Unix()}}
	})
	duringAttach, err := next.GetWorkspace(userContext(saved))
	require.NoError(t, err)
	assert.Empty(t, duringAttach.Activity, "the stopped report does not become live when the role attaches")

	replacement, err := next.ReportProgress(agent, &genhighbay.ReportProgressPayload{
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
	setObservedRoleProgress(t, obs, "guide", "guide-abc", &genhighbay.TeamRoleProgress{
		Stage:     "designing",
		Headline:  "Drafting refund flow and service boundaries",
		NextStep:  &nextStep,
		UpdatedAt: now.Format(time.RFC3339),
		Steps: []*genhighbay.ProgressStep{
			{Title: "Read brief and outcomes", Status: "done"},
			{Title: "Write Story flows", Status: "in_progress"},
		},
	}, nil)
	setObservedRoleProgress(t, obs, "builder", "builder-1-abc", &genhighbay.TeamRoleProgress{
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

	// Transitioning guide to blocked (needs_you) clears/hides stale progress immediately.
	obs.applyTerminals(hc.Event{
		Terminal: "t-guide",
		Change: hc.StatusChanged{
			Reported: true,
			Status:   &hc.Status{State: "blocked", Kind: "question"},
		},
	}, "p")
	gotBlocked := obs.roleState(now, guideRole, "/bin/zsh")
	assert.Equal(t, "needs_you", gotBlocked.State)
	assert.Equal(t, "question", gotBlocked.Attention)
	assert.Nil(t, gotBlocked.Progress, "stale working checklist must never sit beside a needs_you blocker")

	// Returning to working does not resurrect the cleared progress.
	obs.applyTerminals(hc.Event{
		Terminal: "t-guide",
		Change: hc.StatusChanged{
			Reported: true,
			Status:   &hc.Status{State: "working"},
		},
	}, "p")
	assert.Nil(t, obs.roleState(now, guideRole, "/bin/zsh").Progress)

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
	setObservedRoleProgress(t, obs, "guide", "guide-abc", &genhighbay.TeamRoleProgress{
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
	setObservedRoleProgress(t, &observed, sibling.Role, sibling.Handle, orderProgress, &orders)
	setObservedRoleProgress(t, &observed, idle.Role, idle.Handle, billingProgress, &billing)
	observed.applyTerminals(hc.Event{Terminal: "t2", Change: hc.StatusChanged{
		Status: &hc.Status{State: "idle"}, Reported: true,
	}}, "project")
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
	setObservedRoleProgress(t, &observed, idle.Role, idle.Handle, billingProgress, new(tasks.WorkerTasks[idle.Handle]))
	observed.clearWorkerActivity(idle)
	assert.Nil(t, observed.roleState(now, idle, "").Progress)
	assert.Equal(t, orderProgress, observed.roleState(now, sibling, "").Progress)
	tasks.Paused = true
	observed.assignmentsRead(tasks, true)
	_, _, _, pausedWork := observed.observeRole(now, idle, "")
	assert.Empty(t, pausedWork.AssignedTarget, "paused work has no active target")
}

// setObservedRoleProgress gives an observation test an already-accepted report.
func setObservedRoleProgress(
	t *testing.T, observation *teamObservation, role, handle string,
	report *genhighbay.TeamRoleProgress, work *controlplane.BuildWork,
) {
	t.Helper()
	reportedAt, err := time.Parse(time.RFC3339, report.UpdatedAt)
	require.NoError(t, err)
	observation.recordRoleProgress(role, handle, newRoleProgress(report, work, reportedAt))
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

	finish := server.RecordRoleActivity("guide", "guide-123", "chg-1", "Revising the proposal", nil)
	require.NotNil(t, finish)

	wt, err := server.ReadWorkspaceTeam(t.Context())
	require.NoError(t, err)
	key := controlplane.RoleActivityKey("guide", "guide-123")
	assert.True(t, wt.PendingActivities[key], "in-flight operation must be flagged pending on ReadWorkspaceTeam")

	finish(true, "", "")
	wt, err = server.ReadWorkspaceTeam(t.Context())
	require.NoError(t, err)
	assert.False(t, wt.PendingActivities[key], "completed operation must clear its pending marker on ReadWorkspaceTeam")
}
