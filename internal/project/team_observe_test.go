// These tests cover what the team observation derives from herdr-core's
// terminal records, Chorus's swarm and the open build's assignments.
package project

import (
	"strings"
	"testing"
	"time"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRoleActivity follows the active terminal and exact observed build.
func TestRoleActivity(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0)
	started := now
	clock := func() time.Time { return started }
	var observed teamObservation
	builder := teamRole{Role: "builder", Handle: "builder-1"}
	terminal := hc.Terminal{
		Address: "t1", State: hc.StateLive, Labels: map[string]string{labelRole: builder.Role},
		Reported: true, Status: &hc.Status{State: "working", Title: "Running checks"},
		StatusMS:   uint64(now.UnixMilli()),
		Foreground: &hc.Foreground{Argv: []string{"/bin/claude"}},
	}
	observed.replaceTerminals([]hc.Terminal{terminal})
	initial := controlplane.BuildIdentity{ChangeID: "chg-a", StartedAt: now}
	observed.assignmentsRead(controlplane.TeamAssignments{BuildIdentity: &initial, BuilderHasWork: true}, true)
	discardOld := observed.recordRoleActivity(clock, builder.Role, builder.Handle, "chg-a", "Implementing the change", &initial)
	replacement := controlplane.BuildIdentity{ChangeID: "chg-b", StartedAt: now.Add(time.Second)}
	started = now.Add(time.Second)
	discard := observed.recordRoleActivity(clock, builder.Role, builder.Handle, "chg-b", "Checking the code", &replacement)
	discardOld(controlplane.RoleStepRestore, "", "")

	state := observed.roleState(now, builder, "/bin/zsh")
	assert.Equal(t, new("chg-b"), state.ActiveChangeID, "a stale assignment read cannot hide the current build")
	assert.Equal(t, new("Checking the code"), state.Activity)
	assert.Equal(t, new(started.UTC().Format(time.RFC3339Nano)), state.ActivitySince)

	discard(controlplane.RoleStepRestore, "", "")
	state = observed.roleState(now, builder, "/bin/zsh")
	assert.Nil(t, state.ActiveChangeID)
	assert.Nil(t, state.Activity)
	assert.Nil(t, state.ActivitySince)

	observed.recordRoleActivity(time.Now, builder.Role, builder.Handle, "chg-a", "Implementing the old build", &initial)(controlplane.RoleStepRetain, "", "")
	observed.assignmentsRead(controlplane.TeamAssignments{BuildIdentity: &replacement, BuilderHasWork: true}, true)
	state = observed.roleState(now, builder, "/bin/zsh")
	assert.Nil(t, state.ActiveChangeID, "an older build does not become current again")

	acceptedAt := started.Add(time.Second)
	started = acceptedAt
	observed.recordRoleActivity(clock, builder.Role, builder.Handle, "chg-b", "Implementing the new build", &replacement)(controlplane.RoleStepRetain, "", "")
	started = started.Add(time.Second)
	first := observed.recordRoleActivity(clock, builder.Role, builder.Handle, "chg-b", "Checking the code", &replacement)
	started = started.Add(time.Second)
	second := observed.recordRoleActivity(clock, builder.Role, builder.Handle, "chg-b", "Verifying the change", &replacement)
	first(controlplane.RoleStepRestore, "", "")
	second(controlplane.RoleStepRestore, "", "")
	restored := observed.roleState(now, builder, "")
	assert.Equal(t, new("Implementing the new build"), restored.Activity,
		"a later refusal restores the last accepted step, not a refused overlapping request")
	assert.Equal(t, new(acceptedAt.UTC().Format(time.RFC3339Nano)), restored.ActivitySince)
	endWait := observed.recordRoleActivity(time.Now, builder.Role, builder.Handle, "chg-b", controlplane.WaitingForAssignment, &replacement)
	waiting := observed.roleState(now, builder, "")
	assert.Equal(t, "waiting", waiting.State, "the Builder has a waiting assignment request open")
	assert.Nil(t, waiting.Activity)
	assert.Nil(t, waiting.ObservedActivity)
	assert.Nil(t, waiting.StateSince)
	endWait(controlplane.RoleStepRestore, "", "")
	resumed := observed.roleState(now, builder, "")
	assert.Equal(t, "working", resumed.State)
	assert.Equal(t, new("Implementing the new build"), resumed.Activity)
	assert.Equal(t, new("Running checks"), resumed.ObservedActivity)
	assert.Equal(t, new(now.UTC().Format(time.RFC3339Nano)), resumed.StateSince)
	newest := controlplane.BuildIdentity{ChangeID: "chg-c", StartedAt: now.Add(time.Minute)}
	observed.recordRoleActivity(time.Now, builder.Role, builder.Handle, "chg-c", "Checking the code", &newest)(
		controlplane.RoleStepRestore, "", "")
	superseded := observed.roleState(now, builder, "")
	assert.Nil(t, superseded.Activity, "a refused call for a newer build never brings back the earlier build's step")
	assert.Nil(t, superseded.ActiveChangeID)
	terminal.State = hc.StateFinished
	observed.replaceTerminals([]hc.Terminal{terminal})
	state = observed.roleState(now, builder, "/bin/zsh")
	assert.Nil(t, state.ActiveChangeID)
	assert.Nil(t, state.Activity)
}

// TestGuideActivityEndsWithItsTurn verifies that work from an earlier
// conversation cannot appear again when the same terminal starts a turn.
func TestGuideActivityEndsWithItsTurn(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0)
	var observed teamObservation
	guide := teamRole{Role: "guide", Handle: "guide-1"}
	terminal := hc.Terminal{
		Address: "t1", State: hc.StateLive, Labels: map[string]string{labelRole: guide.Role},
		Reported: true, Status: &hc.Status{State: "working"},
		Foreground: &hc.Foreground{Argv: []string{"/bin/claude"}},
	}
	observed.replaceTerminals([]hc.Terminal{terminal})
	finish := observed.recordRoleActivity(time.Now, guide.Role, guide.Handle, "", "Defining outcomes", nil)
	pending := observed.roleState(now, guide, "")
	assert.Nil(t, pending.ActiveChangeID)
	finish(controlplane.RoleStepRetain, "previous", "Drafting the proposal")
	completed := observed.roleState(now, guide, "")
	assert.Equal(t, new("previous"), completed.ActiveChangeID)
	assert.Equal(t, new("Drafting the proposal"), completed.Activity)
	assert.Equal(t, new("Defining outcomes"), pending.Activity)
	assert.Nil(t, pending.ActiveChangeID, "publishing the saved ID leaves earlier snapshots intact")

	late := observed.recordRoleActivity(time.Now, guide.Role, guide.Handle, "", "Preparing another proposal", nil)
	observed.applyTerminals(hc.Event{Terminal: terminal.Address, Change: hc.StatusChanged{
		Reported: true, Status: &hc.Status{State: "idle"},
	}}, "")
	assert.Nil(t, observed.roleState(now, guide, "").Activity)
	late(controlplane.RoleStepRetain, "late", "")
	observed.applyTerminals(hc.Event{Terminal: terminal.Address, Change: hc.StatusChanged{
		Reported: true, Status: &hc.Status{State: "working"},
	}}, "")
	assert.Nil(t, observed.roleState(now, guide, "").ActiveChangeID)

	stale := observed.recordRoleActivity(time.Now, guide.Role, guide.Handle, "", "Defining outcomes", nil)
	observed.applyTerminals(hc.Event{Terminal: terminal.Address, Change: hc.StatusChanged{
		Reported: true, Status: &hc.Status{State: "done"},
	}}, "")
	observed.applyTerminals(hc.Event{Terminal: terminal.Address, Change: hc.StatusChanged{
		Reported: true, Status: &hc.Status{State: "working"},
	}}, "")
	next := observed.recordRoleActivity(time.Now, guide.Role, guide.Handle, "refunds", "Reading the brief", nil)
	stale(controlplane.RoleStepRestore, "", "")
	assert.Equal(t, new("Reading the brief"), observed.roleState(now, guide, "").Activity,
		"a call from the ended turn leaves the next turn's step")
	next(controlplane.RoleStepRetain, "", "")
}

// TestClearedStepLeavesNoEarlierWork covers an Architect operation whose
// result told it to wait. Its step ends with nothing current, rather than
// the step of an earlier read, and a clear that arrives after a newer
// operation began leaves that operation's step.
func TestClearedStepLeavesNoEarlierWork(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0)
	var observed teamObservation
	guide := teamRole{Role: "guide", Handle: "guide-1"}
	observed.replaceTerminals([]hc.Terminal{{
		Address: "t1", State: hc.StateLive, Labels: map[string]string{labelRole: guide.Role},
		Reported: true, Status: &hc.Status{State: "working"},
		Foreground: &hc.Foreground{Argv: []string{"/bin/claude"}},
	}})
	observed.recordRoleActivity(time.Now, guide.Role, guide.Handle, "refunds", "Reading the brief", nil)(
		controlplane.RoleStepRetain, "", "")
	wait := observed.recordRoleActivity(time.Now, guide.Role, guide.Handle, "refunds", "Reading the brief", nil)
	assert.Equal(t, new("Reading the brief"), observed.roleState(now, guide, "").Activity, "the read in flight")
	wait(controlplane.RoleStepClear, "", "")
	cleared := observed.roleState(now, guide, "")
	assert.Nil(t, cleared.Activity, "the earlier read is not current work")
	assert.Nil(t, cleared.ActiveChangeID)

	stale := observed.recordRoleActivity(time.Now, guide.Role, guide.Handle, "refunds", "Defining outcomes", nil)
	newer := observed.recordRoleActivity(time.Now, guide.Role, guide.Handle, "refunds", "Revising the proposal", nil)
	stale(controlplane.RoleStepClear, "", "")
	assert.Equal(t, new("Revising the proposal"), observed.roleState(now, guide, "").Activity,
		"a late clear never changes a newer operation's step")
	newer(controlplane.RoleStepRetain, "", "")
	assert.Equal(t, new("Revising the proposal"), observed.roleState(now, guide, "").Activity)
}

// TestOverlappingStepsKeepTheNewestResult covers an Architect that reads the
// brief again and answers a correction at once, after an accepted read. A
// refusal never brings the earlier read back over a wait, and a call that
// started before an accepted result never shows over it or replaces it,
// whichever call ends first.
func TestOverlappingStepsKeepTheNewestResult(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0)
	reading, answering, drafting := "Reading the brief", "Answering the correction", "Drafting the proposal"
	tests := []struct {
		name string
		// readEnd and correctionEnd end the newer read and the correction
		// that started after it; readFirst ends the read first.
		readEnd, correctionEnd controlplane.RoleStepEnd
		readFirst              bool
		// nextStep is the step the correction's accepted result names.
		nextStep string
		// between and after are the steps shown once the first call ends and
		// once both have ended.
		between, after *string
	}{
		{"the read's wait, then a refused correction", controlplane.RoleStepClear, controlplane.RoleStepRestore,
			true, "", &answering, nil},
		{"a refused correction, then the read's wait", controlplane.RoleStepClear, controlplane.RoleStepRestore,
			false, "", &reading, nil},
		{"the correction's wait, then the older read", controlplane.RoleStepRetain, controlplane.RoleStepClear,
			false, "", nil, nil},
		{"the correction's next step, then the older read", controlplane.RoleStepRetain, controlplane.RoleStepRetain,
			false, drafting, &drafting, &drafting},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var observed teamObservation
			guide := teamRole{Role: "guide", Handle: "guide-1"}
			observed.replaceTerminals([]hc.Terminal{{
				Address: "t1", State: hc.StateLive, Labels: map[string]string{labelRole: guide.Role},
				Reported: true, Status: &hc.Status{State: "working"},
				Foreground: &hc.Foreground{Argv: []string{"/bin/claude"}},
			}})
			observed.recordRoleActivity(time.Now, guide.Role, guide.Handle, "refunds", reading, nil)(
				controlplane.RoleStepRetain, "", "")
			read := observed.recordRoleActivity(time.Now, guide.Role, guide.Handle, "refunds", reading, nil)
			correction := observed.recordRoleActivity(time.Now, guide.Role, guide.Handle, "refunds", answering, nil)
			endRead := func() { read(tt.readEnd, "", "") }
			endCorrection := func() { correction(tt.correctionEnd, "", tt.nextStep) }
			first, second := endCorrection, endRead
			if tt.readFirst {
				first, second = endRead, endCorrection
			}
			shows := func(want *string, msg string) {
				t.Helper()
				state := observed.roleState(now, guide, "")
				assert.Equal(t, want, state.Activity, msg)
				var link *string
				if want != nil {
					link = new("refunds")
				}
				assert.Equal(t, link, state.ActiveChangeID, msg)
			}
			first()
			shows(tt.between, "once the first call ends")
			second()
			shows(tt.after, "once both calls end")
		})
	}
}

// TestRoleState checks the state, attention and terminal flag derived for a
// role from each kind of observation.
func TestRoleState(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	created := uint64(now.Add(-10 * time.Second).UnixMilli())
	agent := &hc.Foreground{Argv: []string{"/bin/claude"}}
	live := func(change func(*hc.Terminal)) hc.Terminal {
		terminal := hc.Terminal{
			Address: "t1", State: hc.StateLive, Labels: map[string]string{labelRole: "builder"},
			CreatedMS: created, Foreground: agent, Reported: true, Status: &hc.Status{State: "working"},
		}
		change(&terminal)
		return terminal
	}
	finished := hc.Terminal{Address: "t0", State: hc.StateFinished, Labels: map[string]string{labelRole: "builder"}}
	type want struct {
		state, attention string
		availability     genhighbay.RoleAvailability
		terminal         bool
		managed          bool
		managedIDs       []string
	}
	for _, test := range []struct {
		name      string
		terminals []hc.Terminal
		unknown   bool
		want      want
	}{
		{name: "never started", want: want{availability: "stopped", state: "not_started", attention: "none"}},
		{name: "herdr-core unreachable", unknown: true, want: want{availability: "unknown", state: "unknown", attention: "none"}},
		{name: "only a finished terminal", terminals: []hc.Terminal{finished}, want: want{availability: "stopped", state: "ended", attention: "none"}},
		{name: "working", terminals: []hc.Terminal{live(func(*hc.Terminal) {})}, want: want{availability: "connected", state: "working", attention: "none", terminal: true}},
		{
			name:      "managed working terminal",
			terminals: []hc.Terminal{live(func(t *hc.Terminal) { t.Labels[labelManaged] = "true" })},
			want:      want{availability: "running", state: "working", attention: "none", terminal: true, managed: true, managedIDs: []string{"t1"}},
		},
		{name: "idle", terminals: []hc.Terminal{live(func(t *hc.Terminal) { t.Status.State = "idle" })}, want: want{availability: "connected", state: "waiting", attention: "none", terminal: true}},
		{name: "done", terminals: []hc.Terminal{live(func(t *hc.Terminal) { t.Status.State = "done" })}, want: want{availability: "connected", state: "waiting", attention: "none", terminal: true}},
		{name: "error", terminals: []hc.Terminal{live(func(t *hc.Terminal) { t.Status.State = "error" })}, want: want{availability: "connected", state: "error", attention: "none", terminal: true}},
		{
			name:      "blocked on a permission",
			terminals: []hc.Terminal{live(func(t *hc.Terminal) { t.Status = &hc.Status{State: "blocked", Kind: "permission"} })},
			want:      want{availability: "connected", state: "needs_you", attention: "permission", terminal: true},
		},
		{
			name:      "blocked on a question",
			terminals: []hc.Terminal{live(func(t *hc.Terminal) { t.Status = &hc.Status{State: "blocked", Kind: "question"} })},
			want:      want{availability: "connected", state: "needs_you", attention: "question", terminal: true},
		},
		{
			name:      "blocked on sign-in",
			terminals: []hc.Terminal{live(func(t *hc.Terminal) { t.Status = &hc.Status{State: "blocked", Kind: "auth"} })},
			want:      want{availability: "connected", state: "needs_you", attention: "auth", terminal: true},
		},
		{
			name:      "blocked without a reason",
			terminals: []hc.Terminal{live(func(t *hc.Terminal) { t.Status = &hc.Status{State: "blocked"} })},
			want:      want{availability: "connected", state: "needs_you", attention: "unknown", terminal: true},
		},
		{
			name:      "a status word this version does not know",
			terminals: []hc.Terminal{live(func(t *hc.Terminal) { t.Status.State = "dreaming" })},
			want:      want{availability: "connected", state: "unknown", attention: "none", terminal: true},
		},
		{
			name:      "program not spawned yet",
			terminals: []hc.Terminal{live(func(t *hc.Terminal) { t.Reason = "spawn_pending" })},
			want:      want{availability: "connected", state: "starting", attention: "none", terminal: true},
		},
		{
			name: "no status reported just under the bound",
			terminals: []hc.Terminal{live(func(t *hc.Terminal) {
				t.Reported, t.Status = false, nil
				t.CreatedMS = uint64(now.Add(-teamSilentBound + time.Millisecond).UnixMilli())
			})},
			want: want{availability: "connected", state: "starting", attention: "none", terminal: true},
		},
		{
			name: "no status reported at the bound",
			terminals: []hc.Terminal{live(func(t *hc.Terminal) {
				t.Reported, t.Status = false, nil
				t.CreatedMS = uint64(now.Add(-teamSilentBound).UnixMilli())
			})},
			want: want{availability: "connected", state: "unknown", attention: "none", terminal: true},
		},
		{
			name: "a prior report with no current root status",
			terminals: []hc.Terminal{live(func(t *hc.Terminal) {
				t.Status = nil
				t.CreatedMS = uint64(now.Add(-teamSilentBound).UnixMilli())
			})},
			want: want{availability: "connected", state: "unknown", attention: "none", terminal: true},
		},
		{
			name:      "agent exited to its shell",
			terminals: []hc.Terminal{live(func(t *hc.Terminal) { t.Foreground = &hc.Foreground{Argv: []string{"-zsh"}} })},
			want:      want{availability: "stopped", state: "ended", attention: "none", terminal: true},
		},
		{
			name:      "no foreground reported counts as running",
			terminals: []hc.Terminal{live(func(t *hc.Terminal) { t.Foreground = nil })},
			want:      want{availability: "connected", state: "working", attention: "none", terminal: true},
		},
		{
			name:      "a finished terminal beside the live one",
			terminals: []hc.Terminal{finished, live(func(*hc.Terminal) {})},
			want:      want{availability: "connected", state: "working", attention: "none", terminal: true},
		},
		{
			name:      "two live terminals claim the role",
			terminals: []hc.Terminal{live(func(t *hc.Terminal) { t.Labels[labelManaged] = "true" }), live(func(t *hc.Terminal) { t.Address = "t2"; t.Labels[labelManaged] = "true" })},
			want:      want{availability: "running", state: "unknown", attention: "none", managedIDs: []string{"t1", "t2"}},
		},
		{
			name:      "a terminal of another role",
			terminals: []hc.Terminal{live(func(t *hc.Terminal) { t.Labels = map[string]string{labelRole: "test_writer"} })},
			want:      want{availability: "stopped", state: "not_started", attention: "none"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			var observed teamObservation
			if !test.unknown {
				observed.applyTerminals(hc.Snapshot{Terminals: test.terminals}, "project")
			}
			got := observed.roleState(now, teamRole{Role: "builder", Handle: "builder-1"}, "/bin/zsh")
			assert.Equal(t, &genhighbay.TeamRoleState{
				Role: "builder", Handle: "builder-1", HasTerminal: test.want.terminal, TerminalManaged: test.want.managed,
				ManagedTerminalIDs: append([]string{}, test.want.managedIDs...),
				Availability:       test.want.availability, State: test.want.state, Attention: test.want.attention, Assignment: "unknown",
			}, got)
		})
	}
}

// TestTerminalPromptFollowsTheObservedProgram checks the live report after a
// snapshot, an ordinary event, and a transition to work and back to a prompt.
func TestTerminalPromptFollowsTheObservedProgram(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0).UTC()
	role := teamRole{Role: "builder", Handle: "builder-1"}
	terminal := hc.Terminal{
		Address: "t1", State: hc.StateLive, Reported: true, StatusMS: uint64(now.UnixMilli()),
		Labels: map[string]string{labelRole: role.Role, labelManaged: "true"},
		Status: &hc.Status{State: "blocked", Kind: "permission", Title: "Run checks?", Msg: "Please review."},
	}
	var observation teamObservation
	observation.applyTerminals(hc.Snapshot{Terminals: []hc.Terminal{terminal}}, "project")
	read := func() *genhighbay.TerminalPrompt {
		t.Helper()
		_, _, _, work := observation.observeRole(now, role, "/bin/zsh")
		return work.Observation.Prompt
	}
	assert.Equal(t, &genhighbay.TerminalPrompt{
		Reason: "permission", Terminal: "managed", Title: new("Run checks?"),
		Message: new("Please review."), Since: new(now.Format(time.RFC3339Nano)),
	}, read())
	status := func(report *hc.Status, at uint64) {
		observation.applyTerminals(hc.Event{Terminal: terminal.Address, Change: hc.StatusChanged{
			Status: report, Reported: true, StatusMS: at,
		}}, "project")
	}
	status(&hc.Status{State: "blocked", Kind: "question", Msg: "Which account?"}, 0)
	assert.Equal(t, &genhighbay.TerminalPrompt{
		Reason: "question", Terminal: "managed", Message: new("Which account?"),
		Since: new(now.Format(time.RFC3339Nano)),
	}, read(), "an omitted timestamp leaves the known start of this blocked state intact")
	status(&hc.Status{State: "working"}, uint64(now.Add(time.Second).UnixMilli()))
	assert.Nil(t, read(), "a working program has no prompt")
	status(&hc.Status{State: "blocked", Kind: "auth"}, 0)
	assert.Equal(t, &genhighbay.TerminalPrompt{Reason: "auth", Terminal: "managed"}, read(),
		"the older event supplies neither prompt words nor the time it blocked")
	later := now.Add(2 * time.Second)
	status(&hc.Status{
		State: "blocked", Kind: "auth", Title: strings.Repeat("é", 161), Msg: strings.Repeat("✓", 513),
	}, uint64(later.UnixMilli()))
	assert.Equal(t, &genhighbay.TerminalPrompt{
		Reason: "auth", Terminal: "managed", Title: new(strings.Repeat("é", 160)),
		Message: new(strings.Repeat("✓", 512)), Since: new(later.Format(time.RFC3339Nano)),
	}, read(), "a stamped event supplies the bounded report from that same terminal")
	other := terminal
	other.Address = "t2"
	observation.applyTerminals(hc.Event{Terminal: other.Address, Change: hc.Created{Terminal: other}}, "project")
	assert.Nil(t, read(), "two live claimants cannot share either prompt")
}

// TestRoleStateWhileWatching verifies that only a foreground wait explains
// idle for a terminal that reports working, independent of its client.
func TestRoleStateWhileWatching(t *testing.T) {
	t.Parallel()
	now := time.Unix(1_700_000_000, 0)
	for _, test := range []struct {
		role       teamRole
		client     string
		unassigned controlplane.TeamAssignments
		assigned   controlplane.TeamAssignments
	}{
		{
			role:     teamRole{Role: "skeptic", Handle: "skeptic-1"},
			client:   "antigravity",
			assigned: controlplane.TeamAssignments{SkepticHasWork: true},
		},
		{
			role:   teamRole{Role: "builder", Handle: "builder-2"},
			client: "cursor",
			unassigned: controlplane.TeamAssignments{
				BuilderHasWork: true,
				WorkerHasWork:  map[string]bool{"builder-1": true, "builder-2": false},
			},
			assigned: controlplane.TeamAssignments{
				BuilderHasWork: true,
				WorkerHasWork:  map[string]bool{"builder-1": true, "builder-2": true},
			},
		},
		{
			role:     teamRole{Role: "test_writer", Handle: "tester-1"},
			client:   "opencode",
			assigned: controlplane.TeamAssignments{TestWriterHasWork: true, ReportCheckInFlight: true},
		},
		{
			role: teamRole{Role: "guide", Handle: "guide-1"},
		},
		{
			role:     teamRole{Role: "skeptic", Handle: "skeptic-1"},
			client:   "claude",
			assigned: controlplane.TeamAssignments{SkepticHasWork: true},
		},
		{
			role:     teamRole{Role: "builder", Handle: "builder-1"},
			client:   "codex",
			assigned: controlplane.TeamAssignments{BuilderHasWork: true},
		},
	} {
		t.Run(test.role.Role+"/"+test.client, func(t *testing.T) {
			var observed teamObservation
			terminal := hc.Terminal{
				Address: "t1", State: hc.StateLive,
				Labels:     map[string]string{labelRole: test.role.Role, "chorus.handle": test.role.Handle},
				Reported:   true,
				Status:     &hc.Status{State: "working"},
				Foreground: &hc.Foreground{Argv: []string{"/bin/codex"}},
			}
			if test.client != "" {
				terminal.Labels[labelManaged], terminal.Labels[labelLaunchClient] = "true", test.client
			}
			observed.replaceTerminals([]hc.Terminal{terminal})
			state := func() *genhighbay.TeamRoleState {
				return observed.roleState(now, test.role, "/bin/zsh")
			}
			observed.assignmentsRead(test.unassigned, true)
			observed.chorusRead(nil, true)
			assert.Equal(t, "working", state().State, "a connection without a view cannot establish a watch")
			observed.assignmentsRead(controlplane.TeamAssignments{}, false)
			watch := &genchorus.SwarmView{Agents: []*genchorus.Agent{
				{Handle: test.role.Handle, WatchingOnThisServer: true},
			}}
			observed.chorusRead(watch, true)
			if test.role.Role == "guide" {
				terminal.Foreground = &hc.Foreground{Argv: []string{"/bin/chorus", "watch", test.role.Handle}}
				observed.replaceTerminals([]hc.Terminal{terminal})
				assert.Equal(t, "waiting", state().State, "an attached guide can wait in a foreground Chorus watch")
				terminal.Foreground = &hc.Foreground{Argv: []string{"/bin/codex"}}
				observed.replaceTerminals([]hc.Terminal{terminal})
			}
			assert.Equal(t, "working", state().State, "assignments have not been read")
			observed.recordRoleActivity(time.Now, test.role.Role, test.role.Handle, "chg-a", "Last step", nil)(controlplane.RoleStepRetain, "", "")

			observed.assignmentsRead(test.assigned, true)
			working := state()
			assert.Equal(t, "working", working.State, "assignments still observed as open")
			assert.Equal(t, new("Last step"), working.Activity)
			observed.assignmentsRead(test.unassigned, true)
			parked := state()
			assert.Equal(t, "working", parked.State, "a background watch does not override reported work")
			assert.Equal(t, "no_work", parked.Assignment)
			assert.True(t, parked.HasTerminal)
			terminal.Foreground = &hc.Foreground{Argv: []string{"/bin/chorus", "watch", test.role.Handle}}
			observed.replaceTerminals([]hc.Terminal{terminal})
			parked = state()
			assert.Equal(t, "waiting", parked.State, "the foreground command confirms the wait")
			assert.Nil(t, parked.Activity)
			assert.Nil(t, parked.ActiveChangeID)
			if test.role.Role != "guide" {
				observed.assignmentsRead(test.assigned, true)
				assert.Equal(t, "working", state().State, "the next read observes newly assigned work")
			}
			terminal.Foreground = &hc.Foreground{Argv: []string{"/bin/codex"}}
			observed.replaceTerminals([]hc.Terminal{terminal})
			observed.assignmentsRead(controlplane.TeamAssignments{}, false)
			assert.Equal(t, "working", state().State, "a failed read cannot establish idle")

			observed.assignmentsRead(test.unassigned, true)
			observed.chorusRead(nil, false)
			assert.Equal(t, "working", state().State, "a disconnected view cannot establish a watch")
			observed.chorusRead(&genchorus.SwarmView{Agents: []*genchorus.Agent{
				{Handle: test.role.Handle, LastSeenUnix: now.Unix()},
				{Handle: "another-agent", WatchingOnThisServer: true},
			}}, true)
			assert.Equal(t, "working", state().State, "recent activity and someone else's watch are insufficient")

			observed.chorusRead(watch, true)
			observed.applyTerminals(hc.Event{Terminal: terminal.Address, Change: hc.StatusChanged{
				Reported: true, Status: &hc.Status{State: "blocked", Kind: "permission"},
			}}, "")
			assert.Equal(t, "needs_you", state().State)
			assert.Equal(t, "permission", state().Attention)
		})
	}
}

// TestRoleStateOfAGuideWithoutATerminal checks the guide session that runs
// outside herdr-core, known only through Chorus.
func TestRoleStateOfAGuideWithoutATerminal(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	guide := teamRole{Role: "guide", Handle: "guide-1"}
	for _, test := range []struct {
		name      string
		agent     *genchorus.Agent
		connected bool
		working   bool
		want      string
	}{
		{name: "holding a watch", agent: &genchorus.Agent{Handle: "guide-1", WatchingOnThisServer: true}, connected: true, want: "waiting"},
		{
			name:      "seen just inside the window",
			agent:     &genchorus.Agent{Handle: "guide-1", LastSeenUnix: now.Add(-chorusOnlineWindow + time.Second).Unix()},
			connected: true, want: "unknown",
		},
		{
			name:      "working with a background watch",
			agent:     &genchorus.Agent{Handle: guide.Handle, WatchingOnThisServer: true},
			connected: true, working: true, want: "working",
		},
		{
			name:      "last seen at the window's edge",
			agent:     &genchorus.Agent{Handle: "guide-1", LastSeenUnix: now.Add(-chorusOnlineWindow).Unix()},
			connected: true, want: "not_started",
		},
		{name: "another handle", agent: &genchorus.Agent{Handle: "guide-2", WatchingOnThisServer: true}, connected: true, want: "not_started"},
		{name: "not in the swarm", connected: true, want: "not_started"},
		{name: "Chorus unreachable", agent: &genchorus.Agent{Handle: "guide-1", WatchingOnThisServer: true}, want: "not_started"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var observed teamObservation
			observed.applyTerminals(hc.Snapshot{}, "project")
			view := &genchorus.SwarmView{}
			if test.agent != nil {
				view.Agents = []*genchorus.Agent{test.agent}
			}
			if test.working {
				// The operation is still pending: a finished one is no work.
				observed.recordRoleActivity(func() time.Time { return now }, guide.Role, guide.Handle, "",
					"Checking the design", nil)
			}
			observed.chorusRead(view, test.connected)
			got := observed.roleState(now, guide, "/bin/zsh")
			assert.Equal(t, test.want, got.State)
			assert.False(t, got.HasTerminal)
			assert.Equal(t, "no_work", got.Assignment, "the guide has no assignments")
		})
	}
}

// TestRoleAssignment checks a worker's assignment state for each outcome of
// the assignment read.
func TestRoleAssignment(t *testing.T) {
	for _, test := range []struct {
		name        string
		assignments controlplane.TeamAssignments
		known       bool
		want        string
	}{
		{name: "read failed", want: "unknown"},
		{name: "no work", known: true, want: "no_work"},
		{name: "work, nothing owed", assignments: controlplane.TeamAssignments{BuilderHasWork: true}, known: true, want: "nothing_owed"},
		{
			name: "work, read owed",
			assignments: controlplane.TeamAssignments{
				BuilderHasWork: true, Unread: []controlplane.AssignmentGeneration{{Role: "builder", Generation: "g1"}},
			},
			known: true, want: "unread",
		},
		{
			name: "another role owes a read",
			assignments: controlplane.TeamAssignments{
				BuilderHasWork: true, Unread: []controlplane.AssignmentGeneration{{Role: "test_writer", Generation: "g1"}},
			},
			known: true, want: "nothing_owed",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			var observed teamObservation
			observed.assignmentsRead(test.assignments, test.known)
			got := observed.roleState(time.Unix(0, 0), teamRole{Role: "builder", Handle: "builder-1"}, "/bin/zsh")
			assert.Equal(t, test.want, got.Assignment)
		})
	}
}

// TestApplyTerminals checks how each kind of change herdr-core reports
// updates the team's view of a terminal.
func TestApplyTerminals(t *testing.T) {
	exit := int32(3)
	labels := map[string]string{labelProject: "project", labelRole: "builder"}
	start := hc.Terminal{Address: "t1", State: hc.StateLive, PID: 7, Labels: labels, Foreground: &hc.Foreground{PID: 8}}
	other := hc.Terminal{Address: "t9", State: hc.StateLive, Labels: labels}
	for _, test := range []struct {
		name   string
		update hc.StreamUpdate
		want   map[string]hc.Terminal
	}{
		{
			name:   "created",
			update: hc.Event{Terminal: "t2", Change: hc.Created{Terminal: hc.Terminal{Address: "t2", State: hc.StateLive}}},
			want:   map[string]hc.Terminal{"t1": start, "t2": {Address: "t2", State: hc.StateLive}},
		},
		{
			name:   "restarted replaces the record",
			update: hc.Event{Terminal: "t1", Change: hc.Restarted{Terminal: hc.Terminal{Address: "t1", State: hc.StateLive, PID: 99}}},
			want:   map[string]hc.Terminal{"t1": {Address: "t1", State: hc.StateLive, PID: 99}},
		},
		{
			name:   "lost keeps it live without a program",
			update: hc.Event{Terminal: "t1", Change: hc.Lost{End: hc.CloseReason{Reason: "signaled"}}},
			want:   map[string]hc.Terminal{"t1": {Address: "t1", State: hc.StateLive, Labels: labels, Reason: "signaled"}},
		},
		{
			name:   "finished",
			update: hc.Event{Terminal: "t1", Change: hc.Finished{End: hc.CloseReason{Reason: "exited", ExitCode: &exit, FinishedMS: 5}}},
			want: map[string]hc.Terminal{"t1": {
				Address: "t1", State: hc.StateFinished, PID: 7, Labels: labels, Reason: "exited", ExitCode: &exit, FinishedMS: 5,
			}},
		},
		{name: "removed", update: hc.Event{Terminal: "t1", Change: hc.Removed{}}, want: map[string]hc.Terminal{}},
		{
			name:   "status",
			update: hc.Event{Terminal: "t1", Change: hc.StatusChanged{Status: &hc.Status{State: "idle"}, Reported: true}},
			want: map[string]hc.Terminal{"t1": {
				Address: "t1", State: hc.StateLive, PID: 7, Labels: labels, Foreground: start.Foreground,
				Status: &hc.Status{State: "idle"}, Reported: true,
			}},
		},
		{
			name:   "turn",
			update: hc.Event{Terminal: "t1", Change: hc.TurnEnded{Turn: 4, State: "done"}},
			want: map[string]hc.Terminal{"t1": {
				Address: "t1", State: hc.StateLive, PID: 7, Labels: labels, Foreground: start.Foreground, Turn: 4,
			}},
		},
		{
			name:   "title",
			update: hc.Event{Terminal: "t1", Change: hc.TitleChanged{Title: "builder"}},
			want: map[string]hc.Terminal{"t1": {
				Address: "t1", State: hc.StateLive, PID: 7, Labels: labels, Foreground: start.Foreground, Title: "builder",
			}},
		},
		{
			name:   "size",
			update: hc.Event{Terminal: "t1", Change: hc.SizeChanged{Cols: 120, Rows: 40}},
			want: map[string]hc.Terminal{"t1": {
				Address: "t1", State: hc.StateLive, PID: 7, Labels: labels, Foreground: start.Foreground, Cols: 120, Rows: 40,
			}},
		},
		{
			name:   "foreground cleared",
			update: hc.Event{Terminal: "t1", Change: hc.ForegroundChanged{}},
			want:   map[string]hc.Terminal{"t1": {Address: "t1", State: hc.StateLive, PID: 7, Labels: labels}},
		},
		{
			name:   "labels now name this project: the record arrives with them",
			update: hc.Event{Terminal: "t9", Change: hc.LabelsChanged{Labels: labels, Record: &other}},
			want:   map[string]hc.Terminal{"t1": start, "t9": other},
		},
		{
			name:   "labels no longer name this project",
			update: hc.Event{Terminal: "t1", Change: hc.LabelsChanged{Labels: map[string]string{}}},
			want:   map[string]hc.Terminal{},
		},
		{
			name:   "a change to a terminal never seen is ignored",
			update: hc.Event{Terminal: "t5", Change: hc.TitleChanged{Title: "stray"}},
			want:   map[string]hc.Terminal{"t1": start},
		},
		{name: "heartbeat", update: hc.Heartbeat{Seq: 9}, want: map[string]hc.Terminal{"t1": start}},
		{name: "missed replaces everything", update: hc.Missed{Terminals: []hc.Terminal{other}}, want: map[string]hc.Terminal{"t9": other}},
		{
			name:   "a kind this version does not decode changes nothing",
			update: hc.Event{Terminal: "t1", Change: hc.OtherChange{Type: "keep"}},
			want:   map[string]hc.Terminal{"t1": start},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			var observed teamObservation
			observed.applyTerminals(hc.Snapshot{Terminals: []hc.Terminal{start}}, "project")
			observed.applyTerminals(test.update, "project")
			assert.Len(t, observed.terminals, len(test.want))
			for address, terminal := range test.want {
				got, found := observed.terminals[address]
				assert.True(t, found, "terminal %s is present", address)
				assert.Equal(t, terminal, got.Terminal)
			}
			assert.True(t, observed.terminalsKnown)
		})
	}

	t.Run("a lost subscription leaves nothing known", func(t *testing.T) {
		var observed teamObservation
		observed.applyTerminals(hc.Snapshot{Terminals: []hc.Terminal{start}}, "project")
		observed.terminalsLost()
		assert.False(t, observed.terminalsKnown)
		assert.Empty(t, observed.terminals)
	})
}

// TestSilentAgentTerminal checks when a live agent's lack of reports
// qualifies for the workspace notice.
func TestSilentAgentTerminal(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	for _, test := range []struct {
		name   string
		age    time.Duration
		change func(*hc.Terminal)
		want   bool
	}{
		{name: "under the bound", age: teamSilentBound - time.Millisecond},
		{name: "at the bound", age: teamSilentBound, want: true},
		{name: "past the bound", age: teamSilentBound + time.Millisecond, want: true},
		{name: "reported and cleared", age: teamSilentBound, change: func(term *hc.Terminal) {
			term.Reported = true
		}},
		{name: "pending spawn", age: teamSilentBound, change: func(term *hc.Terminal) {
			term.Reason = "spawn_pending"
		}},
		{name: "foreground is a shell", age: teamSilentBound, change: func(term *hc.Terminal) {
			term.Foreground = &hc.Foreground{Argv: []string{"/bin/zsh"}}
		}},
		{name: "ended", age: teamSilentBound, change: func(term *hc.Terminal) {
			term.State = hc.StateFinished
		}},
		{name: "missing creation time", age: teamSilentBound, change: func(term *hc.Terminal) {
			term.CreatedMS = 0
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			term := hc.Terminal{
				State: hc.StateLive, CreatedMS: uint64(now.Add(-test.age).UnixMilli()),
				Foreground: &hc.Foreground{Argv: []string{"cursor-agent"}},
			}
			if test.change != nil {
				test.change(&term)
			}
			assert.Equal(t, test.want, silentAgentTerminal(term, "/bin/zsh", now))
		})
	}
}

// TestSkepticReviewDelivery checks the four ReviewDelivery outcomes, the
// Chorus-before-Core startup gap, the end-of-turn transition, and the
// observation-only Core-outage gate using one shared observation setup.
func TestSkepticReviewDelivery(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	const (
		projectID = "proj-1"
		swarm     = "team-1"
		channel   = "#" + swarm
		handle    = "skeptic-1"
		termAddr  = "t1"
	)
	managed := teamRole{Role: "skeptic", Handle: handle, Registered: true, ManagedTerminal: termAddr}
	unmanaged := teamRole{Role: "skeptic", Handle: handle, Registered: true}
	working := &hc.Status{State: "working"}

	for _, test := range []struct {
		name             string
		role             teamRole
		noTerminal       bool
		attached         bool
		status           *hc.Status
		turnEnded        uint64
		age              time.Duration
		processStart     string
		agent            *genchorus.Agent
		chorusDown       bool
		terminalsLost    bool
		launchMode       string // "in_flight" or "awaiting_snapshot"
		wantAvailability genhighbay.RoleAvailability
		wantState        string
		wantAttention    string
		wantDelivery     genhighbay.ReviewDelivery
	}{
		{
			name: "subscribed managed reviewer", role: managed, status: working, processStart: "42:start-id",
			agent:            &genchorus.Agent{Handle: handle, Channels: []string{channel}, TerminalAvailable: true},
			wantAvailability: "running", wantState: "working", wantDelivery: "subscribed",
		},
		{
			name: "managed first turn starting", role: managed,
			wantAvailability: "running", wantState: "starting", wantDelivery: "joining",
		},
		{
			name: "managed first turn working before join (delayed startup)", role: managed, status: working,
			agent:            &genchorus.Agent{Handle: handle, Channels: []string{channel}, LastSeenUnix: now.Unix()},
			wantAvailability: "running", wantState: "working", wantDelivery: "joining",
		},
		{
			name: "Chorus join arrives before matching Core label update", role: managed, status: working,
			agent:            &genchorus.Agent{Handle: handle, Channels: []string{channel}, TerminalAvailable: true},
			wantAvailability: "running", wantState: "working", wantDelivery: "joining",
		},
		{
			name: "managed first turn needs_you keeps prompt without reconnect", role: managed,
			status:           &hc.Status{State: "blocked", Kind: "permission"},
			wantAvailability: "running", wantState: "needs_you", wantAttention: "permission", wantDelivery: "joining",
		},
		{
			name: "mismatched process-start PID stays unconfirmed", role: managed, status: working, processStart: "99:other",
			agent:            &genchorus.Agent{Handle: handle, Channels: []string{channel}, TerminalAvailable: true},
			wantAvailability: "running", wantState: "working", wantDelivery: "unconfirmed",
		},
		{
			name: "competing non-terminal Chorus watcher stays unconfirmed", role: managed, status: working,
			agent:            &genchorus.Agent{Handle: handle, Channels: []string{channel}, WatchingOnThisServer: true},
			wantAvailability: "running", wantState: "working", wantDelivery: "unconfirmed",
		},
		{
			name: "after TurnEnded working without join becomes unconfirmed", role: managed, status: working, turnEnded: 1,
			wantAvailability: "running", wantState: "working", wantDelivery: "unconfirmed",
		},
		{
			name: "turn zero waiting without join is unconfirmed", role: managed, status: &hc.Status{State: "idle"},
			wantAvailability: "running", wantState: "waiting", wantDelivery: "unconfirmed",
		},
		{
			name: "turn zero silent past startup bound is unconfirmed", role: managed, age: teamSilentBound + time.Second,
			wantAvailability: "running", wantState: "unknown", wantDelivery: "unconfirmed",
		},
		{
			name: "user-attached terminal working without join stays unconfirmed", role: unmanaged, attached: true, status: working,
			wantAvailability: "connected", wantState: "working", wantDelivery: "unconfirmed",
		},
		{
			name: "terminal-less registered reviewer with healthy observations is unconfirmed", role: unmanaged, noTerminal: true,
			wantAvailability: "unknown", wantState: "unknown", wantDelivery: "unconfirmed",
		},
		{
			name: "Core outage after managed launch reports unknown (N1)", role: managed, launchMode: "awaiting_snapshot", terminalsLost: true,
			wantAvailability: "unknown", wantState: "unknown", wantDelivery: "unknown",
		},
		{
			name: "Chorus outage while managed reviewer runs reports unknown", role: managed, status: working, chorusDown: true,
			wantAvailability: "running", wantState: "working", wantDelivery: "unknown",
		},
		{
			name: "pre-snapshot managed launch awaits new terminal as joining", role: managed, noTerminal: true, launchMode: "awaiting_snapshot",
			wantAvailability: "unknown", wantState: "starting", wantDelivery: "joining",
		},
		{
			name: "in-flight Run before Core address reports joining", role: managed, noTerminal: true, launchMode: "in_flight",
			wantAvailability: "unknown", wantState: "starting", wantDelivery: "joining",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			var observed teamObservation
			if test.launchMode != "" {
				finish := observed.beginManagedLaunch(test.role, true)
				if test.launchMode == "awaiting_snapshot" {
					finish(termAddr, false)
				}
			}
			var terminals []hc.Terminal
			if !test.noTerminal {
				labels := map[string]string{labelProject: projectID, labelRole: "skeptic", "chorus.handle": handle}
				if !test.attached {
					labels[labelManaged] = "true"
				}
				if test.processStart != "" {
					labels["chorus.process-start"] = test.processStart
				}
				age := test.age
				if age == 0 {
					age = 5 * time.Second
				}
				term := hc.Terminal{
					Address: termAddr, State: hc.StateLive, PID: 42,
					CreatedMS: uint64(now.Add(-age).UnixMilli()), Labels: labels,
					Foreground: &hc.Foreground{Argv: []string{"codex"}},
					Status:     test.status, Reported: test.status != nil,
				}
				terminals = []hc.Terminal{term}
			}
			observed.applyTerminals(hc.Snapshot{Terminals: terminals}, projectID)
			if test.turnEnded > 0 {
				observed.applyTerminals(hc.Event{Terminal: termAddr, Change: hc.TurnEnded{Turn: test.turnEnded, State: "done"}}, projectID)
			}
			if test.terminalsLost {
				observed.terminalsLost()
			}
			view := &genchorus.SwarmView{Swarm: swarm}
			if test.agent != nil {
				view.Agents = []*genchorus.Agent{test.agent}
			}
			observed.chorusRead(view, !test.chorusDown)
			got := observed.roleState(now, test.role, "/bin/zsh")
			wantAttention := test.wantAttention
			if wantAttention == "" {
				wantAttention = "none"
			}
			assert.Equal(t, test.wantAvailability, got.Availability)
			assert.Equal(t, test.wantState, got.State)
			assert.Equal(t, wantAttention, got.Attention)
			require.NotNil(t, got.ReviewDelivery)
			assert.Equal(t, test.wantDelivery, *got.ReviewDelivery)
		})
	}
}
