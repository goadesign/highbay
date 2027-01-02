// This file keeps what the project server last observed of its team: this
// project's terminals as herdr-core reports them, the project's Chorus swarm,
// and the open build's assignments. It derives each role's public state from
// those facts.
package project

import (
	"maps"
	"slices"
	"sync"
	"time"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
)

type (
	// teamObservation is the supervisor's latest view of the team. Reads
	// never call herdr-core or Chorus: they see what was last observed, and
	// a fact that could not be observed is reported as unknown.
	teamObservation struct {
		// mu guards every field below.
		mu sync.RWMutex
		// terminals holds this project's terminals by address, as the
		// subscription's snapshot and events describe them.
		terminals map[string]observedTerminal
		// terminalsKnown is true while the subscription to herdr-core is
		// established. False means terminals says nothing.
		terminalsKnown bool
		// view is the project's Chorus swarm as last read; nil before the
		// first read.
		view *genchorus.SwarmView
		// chorusConnected is true when the latest Chorus read succeeded.
		chorusConnected bool
		// assignments is the open build's work per role as last read.
		assignments controlplane.TeamAssignments
		// assignmentsKnown is false when the latest assignment read failed.
		assignmentsKnown bool
		// resumeTarget and resumes retain one automatic start outcome per
		// worker for the latest accepted target.
		resumeTarget genhighbay.BuildTargetID
		resumes      map[string]workerResume
		// activity keeps each registered role's Highbay work steps: its last
		// accepted result and its calls still running.
		activity map[string]*roleSteps
		// notices records delivery for the exact generations the owner still
		// reports as unread, opened, or temporarily unavailable.
		notices map[assignmentNoticeKey]assignmentDelivery
		// skepticQueue orders the current recovery against concurrent worker
		// reads and Chorus posts.
		skepticQueue skepticQueueDelivery
		// requests records the activity of authenticated assignment recipients.
		requests map[string]roleRequests
		// launches follows the first assigned turn of each current managed session.
		launches map[string]*managedLaunch
	}
	// reportCaller is what Highbay can prove, when it accepts a report, about
	// where the program making it runs. The zero value proves nothing.
	reportCaller struct {
		// terminal is the Herdr address of the terminal the program is proven
		// to run in: the one its attachment saved, or the one Highbay started
		// for the role when the relay names that same terminal.
		terminal string
		// outside says the program attached from outside any terminal, such
		// as an editor.
		outside bool
	}
	// observedTerminal keeps the current Core record and the receipt time of a
	// status transition when the live event did not supply its own timestamp.
	observedTerminal struct {
		hc.Terminal
		statusObservedAt time.Time
		// completedTurn is the last turn that ended with Herdr's done status.
		// Other turn endings can mean a permission pause, interruption, or exit.
		completedTurn uint64
	}
	// roleActivity binds the step to its worker assignment when observed.
	roleActivity struct {
		changeID string
		step     string
		// since is when Highbay started the operation described by step.
		since time.Time
		build *controlplane.BuildIdentity
		// pending is true while the operation that published this step runs.
		pending bool
	}
	// roleSteps holds one role's Highbay steps within its build or turn.
	roleSteps struct {
		// done is the step the last accepted result left, or nil when that
		// result asked the role to wait or none was accepted.
		done *roleActivity
		// running holds the calls still in flight that started after the
		// result in done, oldest first. A call that started before an
		// accepted result is superseded and leaves this list.
		running []*roleActivity
	}
)

const (
	// labelProject, labelRole and labelManaged mark a terminal as one of
	// this project's roles. Only a terminal Highbay started carries
	// labelManaged; a session the user attached does not, and Highbay never
	// ends it.
	labelProject = "highbay.project"
	labelRole    = "highbay.role"
	labelManaged = "highbay.managed"
	// Launch labels bind the initial task, client, and options to the terminal that used them.
	labelLaunchClient          = "highbay.launch.client"
	labelLaunchTask            = "highbay.launch.task"
	labelLaunchModel           = "highbay.launch.model"
	labelLaunchEffort          = "highbay.launch.effort"
	labelLaunchSkipPermissions = "highbay.launch.skip-permissions"
	// teamSilentBound is the startup window for a terminal's first status
	// report and the freshness window for observed Highbay work.
	teamSilentBound = 60 * time.Second
	// chorusOnlineWindow is how long after its last Chorus call an agent
	// without a terminal still counts as present. It equals Chorus's own
	// window for keeping a registration.
	chorusOnlineWindow = 5 * time.Minute
)

// activityKey selects the observation map key for an operation step so parallel
// Builder handles never overwrite one another's in-flight step.
func activityKey(role, callerID string) string {
	if role == "builder" && callerID != "" {
		return callerID
	}
	return role
}

// applyTerminals applies one update from the terminal subscription, following
// herdr-core's rules for each event. A terminal whose labels no longer name
// project leaves the view.
func (o *teamObservation) applyTerminals(update hc.StreamUpdate, project string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	switch update := update.(type) {
	case hc.Snapshot:
		o.replaceTerminals(update.Terminals)
	case hc.Missed:
		o.replaceTerminals(update.Terminals)
	case hc.Event:
		terminal, known := o.terminals[update.Terminal]
		switch change := update.Change.(type) {
		case hc.Created:
			terminal, known = observedTerminal{Terminal: change.Terminal}, true
		case hc.Restarted:
			o.finishManagedLaunch(update.Terminal)
			// The new PID keeps the old program's report from being this
			// program's checklist (see currentRoleProgress).
			terminal, known = observedTerminal{Terminal: change.Terminal}, true
		case hc.Lost:
			o.finishManagedLaunch(update.Terminal)
			terminal.Reason, terminal.ExitCode, terminal.Signal = change.End.Reason, change.End.ExitCode, change.End.Signal
			terminal.PID, terminal.Foreground = 0, nil
			terminal.StatusMS, terminal.statusObservedAt = 0, time.Time{}
		case hc.Finished:
			o.finishManagedLaunch(update.Terminal)
			terminal.State, terminal.FinishedMS = hc.StateFinished, change.End.FinishedMS
			terminal.Reason, terminal.ExitCode, terminal.Signal = change.End.Reason, change.End.ExitCode, change.End.Signal
			terminal.Foreground = nil
		case hc.Removed:
			o.finishManagedLaunch(update.Terminal)
			delete(o.terminals, update.Terminal)
			return
		case hc.StatusChanged:
			if statusWord(terminal.Status) != statusWord(change.Status) {
				terminal.StatusMS, terminal.statusObservedAt = 0, time.Now()
			}
			if change.StatusMS != 0 {
				terminal.StatusMS = change.StatusMS
			}
			terminal.Status, terminal.Records, terminal.Reported = change.Status, change.Records, change.Reported
			o.clearGuideActivityIfWaiting(terminal.Terminal)
		case hc.TurnEnded:
			terminal.Turn = change.Turn
			if change.State == "done" {
				terminal.completedTurn = change.Turn
			}
		case hc.TitleChanged:
			terminal.Title = change.Title
		case hc.LabelsChanged:
			if change.Record != nil {
				terminal, known = observedTerminal{Terminal: *change.Record}, true
			}
			terminal.Labels = change.Labels
			if change.Labels[labelProject] != project {
				o.finishManagedLaunch(update.Terminal)
				delete(o.terminals, update.Terminal)
				return
			}
		case hc.SizeChanged:
			terminal.Cols, terminal.Rows = change.Cols, change.Rows
		case hc.ForegroundChanged:
			terminal.Foreground = change.Foreground
		}
		if known {
			o.terminals[update.Terminal] = terminal
		}
	}
}

// replaceTerminals installs a whole snapshot. o.mu is held.
func (o *teamObservation) replaceTerminals(terminals []hc.Terminal) {
	previous := o.terminals
	o.terminals = make(map[string]observedTerminal, len(terminals))
	for _, terminal := range terminals {
		observed := observedTerminal{Terminal: terminal}
		if turn := previous[terminal.Address].completedTurn; turn <= terminal.Turn {
			observed.completedTurn = turn
		}
		if terminal.State == hc.StateLive && statusWord(terminal.Status) == "done" {
			observed.completedTurn = terminal.Turn
		}
		o.terminals[terminal.Address] = observed
		o.clearGuideActivityIfWaiting(terminal)
	}
	o.terminalsKnown = true
}

// terminalsLost records that the subscription ended: nothing is known about
// the terminals until the next snapshot.
func (o *teamObservation) terminalsLost() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.terminals, o.terminalsKnown = nil, false
}

// managedTerminalNeedsCheck reports a saved binding missing a matching live
// terminal in an established inventory. A disconnected subscription is
// insufficient evidence even to select a binding for this check.
func (o *teamObservation) managedTerminalNeedsCheck(binding managedTerminalBinding, project string) bool {
	o.mu.RLock()
	defer o.mu.RUnlock()
	if !o.terminalsKnown {
		return false
	}
	terminal, ok := o.terminals[binding.address]
	return !ok || terminal.State == hc.StateFinished || (!binding.detached && !binding.matches(terminal.Labels, project))
}

// chorusRead records the outcome of a Chorus read. A nil view leaves prior
// facts intact.
func (o *teamObservation) chorusRead(view *genchorus.SwarmView, connected bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if view != nil {
		o.view = view
	}
	o.chorusConnected = connected
}

// assignmentsRead drops delivery records that the owner no longer reports.
// An unavailable owner or a temporarily blocked build proves no completion.
func (o *teamObservation) assignmentsRead(assignments controlplane.TeamAssignments, known bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.assignmentsKnown = known
	if !known {
		return
	}
	previousBuild := o.assignments.BuildIdentity
	o.assignments = assignments
	var targetID genhighbay.BuildTargetID
	if assignments.Target != nil && !assignments.Dropped && !assignments.Merged {
		targetID = assignments.Target.ID
	}
	if o.resumeTarget != targetID {
		o.resumeTarget, o.resumes = targetID, nil
	}
	if len(o.notices) == 0 {
		return
	}
	stillPresent := make(map[assignmentNoticeKey]bool,
		len(assignments.Unread)+len(assignments.Opened)+len(assignments.UnresolvedSkeptic))
	for generation := range assignments.Generations {
		stillPresent[noticeKey(generation)] = true
	}
	for _, generation := range assignments.UnresolvedSkeptic {
		stillPresent[noticeKey(generation)] = true
	}
	build := assignments.BuildIdentity
	buildHeld := assignments.WorkerWorkBlocked && !assignments.Dropped && !assignments.Merged &&
		build != nil && previousBuild != nil && sameBuild(*build, *previousBuild)
	for key := range o.notices {
		if !stillPresent[key] && !(buildHeld && workerRole(key.role)) {
			delete(o.notices, key)
		}
	}
}

// workerSlices returns a copy of the latest observed handle-to-service_key map
// and whether assignments were known on that read.
func (o *teamObservation) workerSlices() (map[string]string, bool) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return maps.Clone(o.assignments.WorkerSlices), o.assignmentsKnown
}

// hasUnregisteredManagedWorkers reports whether the latest terminal observation
// contains any managed builder or test_writer terminal whose chorus.handle is
// not registered in roles.
func (o *teamObservation) hasUnregisteredManagedWorkers(roles []teamRole) bool {
	registered := make(map[string]bool, len(roles))
	for _, role := range roles {
		if workerRole(role.Role) && role.Handle != "" {
			registered[role.Role+"\x00"+role.Handle] = true
		}
	}
	o.mu.RLock()
	defer o.mu.RUnlock()
	for _, terminal := range o.terminals {
		roleName := terminal.Labels[labelRole]
		if !workerRole(roleName) || terminal.Labels[labelManaged] != "true" {
			continue
		}
		handle := terminal.Labels["chorus.handle"]
		if handle != "" && !registered[roleName+"\x00"+handle] {
			return true
		}
	}
	return false
}

// workerTerminalsLocked finds the role's terminals while the caller holds the
// observation lock. The worker matcher keeps sibling Builder slots separate.
func (o *teamObservation) workerTerminalsLocked(role teamRole) []observedTerminal {
	var terminals []observedTerminal
	for _, terminal := range o.terminals {
		if !matchesWorkerTerminal(terminal.Terminal, role) {
			continue
		}
		terminals = append(terminals, terminal)
	}
	return terminals
}

// roleState derives one role's public state at now. shell is the user's login
// shell, which tells a running agent from a terminal back at its prompt.
func (o *teamObservation) roleState(now time.Time, role teamRole, shell string) *genhighbay.TeamRoleState {
	state, _, _, _ := o.observeRole(now, role, shell)
	return state
}

// observeRole reads public role state, in-flight activity, and ended terminal
// ownership together. It does not infer ownership for ambiguous terminals.
func (o *teamObservation) observeRole(
	now time.Time, role teamRole, shell string,
) (
	state *genhighbay.TeamRoleState, activityPending bool, restart *controlplane.WorkerRestartAttempt,
	work controlplane.ObservedWorkspaceWork,
) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	terminals := o.workerTerminalsLocked(role)
	state = &genhighbay.TeamRoleState{
		Role:               role.Role,
		Handle:             role.Handle,
		State:              "unknown",
		Attention:          "none",
		Assignment:         o.workerAssignment(role),
		ManagedTerminalIDs: []string{},
	}
	state.Availability = o.roleAvailability(now, role, shell, func(yield func(hc.Terminal) bool) {
		for _, terminal := range terminals {
			if !yield(terminal.Terminal) {
				return
			}
		}
	}, o.terminalsKnown)
	if role.Role == "builder" {
		serviceKey := role.ServiceKey
		if o.assignmentsKnown && len(o.assignments.WorkerSlices) > 0 {
			serviceKey = o.assignments.WorkerSlices[role.Handle]
		}
		if serviceKey != "" {
			state.ServiceKey = &serviceKey
		}
	}
	assigned := o.currentWorkerTask(role.Role, role.Handle)
	work.AssignedTarget = genhighbay.BuildTargetID(assigned.TargetID)
	if workerRole(role.Role) && o.assignmentsKnown && o.assignments.BuildIdentity != nil {
		work.BoundBuild = *o.assignments.BuildIdentity
	}
	var live, idle []observedTerminal
	var since time.Time
	for _, terminal := range terminals {
		running := hc.RoleRunning(terminal.Terminal, shell)
		if !running && terminal.State != hc.StateLive {
			continue
		}
		if running || role.Role == "skeptic" {
			live = append(live, terminal)
		} else {
			idle = append(idle, terminal)
		}
		if running && terminal.Labels[labelManaged] == "true" {
			state.ManagedTerminalIDs = append(state.ManagedTerminalIDs, terminal.Address)
		}
	}
	if len(live) == 0 {
		live = idle
	}
	slices.Sort(state.ManagedTerminalIDs)
	// Keep the first request associated with its managed session even after
	// the program stops. Multiple competing live terminals prove no identity.
	if role.Role == "guide" {
		launch := live
		if len(launch) == 0 {
			launch = terminals
		}
		if len(launch) == 1 && launch[0].Labels[labelManaged] == "true" {
			work.LaunchTask = controlplane.ArchitectTask(parseLaunchTaskKey(launch[0].Labels[labelLaunchTask]))
		}
	}
	step := o.currentRoleActivity(state)
	progress, ended := o.currentRoleProgress(state, role, terminals, live)
	watching := o.chorusConnected && o.view != nil && o.watching(role.Handle)
	// unreported is a live terminal whose program has never reported a
	// status, so Highbay cannot see whether it is working or waiting.
	var unreported bool
	managedLaunch := o.launches[role.Handle]
	work.Observation.LaunchFailed = managedLaunch != nil && managedLaunch.refused &&
		state.Availability == "stopped"
	var awaitingSkepticTerminal bool
	if role.Role == "skeptic" && o.terminalsKnown && role.ManagedTerminal != "" &&
		managedLaunch != nil && managedLaunch.address == role.ManagedTerminal {
		_, seen := o.terminals[managedLaunch.address]
		awaitingSkepticTerminal = !seen
	}
	var skepticLaunching bool
	switch {
	case state.Availability != "running" && state.Availability != "connected" &&
		managedLaunch != nil && !managedLaunch.refused && (managedLaunch.address == "" || awaitingSkepticTerminal):
		// The last snapshot predates this launch. Wait for the new terminal
		// before treating an earlier end as the state of the launched role.
		state.Availability = "unknown"
		state.State = "starting"
		skepticLaunching = role.Role == "skeptic"
	case len(live) > 1:
		// Two live terminals claim the role: neither can be called its state.
		work.Observation.CompetingTerminals = true
	case len(live) == 1:
		state.HasTerminal = true
		state.TerminalManaged = live[0].Labels[labelManaged] == "true"
		if state.TerminalManaged {
			state.Launched = readManagedLaunch(live[0].Labels)
			state.FirstTurnWithoutTools = state.Availability == "running" && o.needsManagedToolRecovery(role, live[0])
		}
		terminal := live[0]
		state.State, state.Attention, since = terminalState(now, terminal, shell)
		if state.State == "needs_you" {
			work.Observation.Prompt = observedTerminalPrompt(terminal.Terminal, state.TerminalManaged, state.Attention)
		}
		unreported = terminal.Reason == "" && !terminal.Reported && terminal.Status == nil && terminal.CreatedMS != 0
		if unreported && (state.State == "starting" || state.State == "unknown") {
			// A report this program made shows it has started, though not
			// whether it works now.
			if progress != nil {
				state.State = "unknown"
			}
			parked := watching && foregroundChorusWatch(terminal.Foreground, role.Handle)
			work.Observation.Parked = parked
			applyUnreportedWork(state, step, parked)
		}
		// A foreground watch blocks the terminal. A background watch can
		// coexist with a model turn, so it does not change reported work.
		if state.State == "working" && watching && foregroundChorusWatch(terminal.Foreground, role.Handle) &&
			o.requests[role.Handle].active == 0 && (step == nil || !step.pending) &&
			(role.Role == "guide" || state.Assignment == "no_work") {
			state.State = "waiting"
			since = time.Time{}
		}
	case len(terminals) > 0:
		// The role's program ended. That outranks Chorus, which shows an
		// agent as recently active for minutes after it is gone.
		state.State = "ended"
		if workerRole(role.Role) && len(terminals) == 1 && endedManagedTerminal(terminals[0].Terminal, role.Handle) {
			restart = o.workerRestartAttemptLocked(role, terminals[0].Address)
		}
		for _, terminal := range terminals {
			if terminalProgramFailed(terminal.Terminal) {
				state.State = "error"
			}
		}
	case state.Availability == "connected":
		// Chorus shows the external role is connected. Only an operation
		// still pending shows it working; a background watcher can coexist
		// with that work.
		if step != nil && step.pending {
			state.State = "working"
		} else if watching {
			state.State = "waiting"
		}
	case state.Availability == "unknown":
	case state.Availability == "stopped" && (role.ManagedStopped || role.LastReport != nil):
		// The project confirmed there is no live session. A saved terminal
		// end or report distinguishes this role from one that never started.
		state.State = "ended"
	default:
		state.State = "not_started"
	}
	observedState := state.State
	work.Observation.WaitingForAssignment = step != nil && step.pending && step.step == controlplane.WaitingForAssignment
	if activeTeamState(state.State) && state.State != "waiting" && step != nil {
		applyRoleActivity(state, step)
	}
	if state.State == observedState && !since.IsZero() {
		state.StateSince = new(since.UTC().Format(time.RFC3339Nano))
	}
	// The checklist is current work only while Highbay sees the role working,
	// or waiting between steps of the build assignment it describes.
	if progress != nil && (state.State == "working" ||
		(state.State == "waiting" || state.State == "needs_you") && progress.Assignment != nil) {
		state.Progress = progress.currentReport()
	}
	// Any other accepted report is the role's dated last report, which claims
	// neither current work nor a stop. Highbay starting a new program for the
	// role and a changed assignment end it instead.
	if report := role.LastReport; report != nil && (state.Availability == "stopped" ||
		state.Progress == nil && !report.Retired && !ended) {
		assignment := "unknown"
		if o.assignmentsKnown {
			assignment = report.assignmentNow(assigned)
		}
		work.LastReport = report.pastReport(assignment)
	}
	if state.State == "working" {
		if len(live) == 1 && live[0].Reason == "" {
			if activity := terminalActivity(live[0].Terminal, state.Launched, shell); activity != "" {
				state.ObservedActivity = &activity
			}
		}
	}
	if role.Role == "skeptic" {
		delivery := o.reviewerDelivery(role, state.Availability, state.State, live, skepticLaunching)
		state.ReviewDelivery = &delivery
	}
	return state, step != nil && step.pending && state.Activity != nil, restart, work
}

// readManagedLaunch reports the selection from the observed terminal. A terminal
// with no launch facts cannot establish which default or explicit choice was used.
func readManagedLaunch(labels map[string]string) *genhighbay.ManagedAgentLaunch {
	client := labels[labelLaunchClient]
	if client == "" {
		return nil
	}
	launched := &genhighbay.ManagedAgentLaunch{
		Client: client, SkipPermissions: labels[labelLaunchSkipPermissions] == "true",
	}
	if model := labels[labelLaunchModel]; model != "" {
		launched.Model = &model
	}
	if effort := labels[labelLaunchEffort]; effort != "" {
		launched.Thinking = &effort
	}
	return launched
}

// recordRoleActivity publishes the build identity read by the control plane,
// without waiting for the team supervisor to observe the new build. A call for
// another build supersedes the earlier build's result and calls. The returned
// callback ends this call: a refusal only removes it, so the role shows its
// newest remaining call or its last accepted result. An accepted result
// replaces that result and supersedes every call that started before this
// one. A superseded call, or one whose turn or program ended, changes nothing.
func (o *teamObservation) recordRoleActivity(
	now func() time.Time,
	role, callerID, changeID, activity string, build *controlplane.BuildIdentity,
) func(controlplane.RoleStepEnd, string, string) {
	key := activityKey(role, callerID)
	step := &roleActivity{changeID: changeID, step: activity, build: build, since: now(), pending: true}
	o.mu.Lock()
	if o.activity == nil {
		o.activity = make(map[string]*roleSteps)
	}
	steps := o.activity[key]
	if steps == nil {
		steps = &roleSteps{}
		o.activity[key] = steps
	}
	if build != nil {
		otherBuild := func(a *roleActivity) bool { return a.build == nil || !sameBuild(*a.build, *build) }
		if steps.done != nil && otherBuild(steps.done) {
			steps.done = nil
		}
		steps.running = slices.DeleteFunc(steps.running, otherBuild)
	}
	steps.running = append(steps.running, step)
	o.mu.Unlock()
	return func(end controlplane.RoleStepEnd, savedChangeID, completedActivity string) {
		o.mu.Lock()
		defer o.mu.Unlock()
		if o.activity[key] != steps {
			return
		}
		i := slices.Index(steps.running, step)
		if i < 0 {
			return
		}
		switch end {
		case controlplane.RoleStepRetain:
			next := *step
			next.pending = false
			if completedActivity != "" {
				next.step = completedActivity
				next.since = now()
			}
			if savedChangeID != "" {
				next.changeID = savedChangeID
			}
			steps.done, steps.running = &next, slices.Delete(steps.running, 0, i+1)
		case controlplane.RoleStepClear:
			steps.done, steps.running = nil, slices.Delete(steps.running, 0, i+1)
		default:
			steps.running = slices.Delete(steps.running, i, i+1)
		}
		if steps.done == nil && len(steps.running) == 0 {
			delete(o.activity, key)
		}
	}
}

// currentRoleActivity selects the role's own step in the relevant build: its
// newest call still running, or else its last accepted result. The caller
// holds the observation's read lock.
func (o *teamObservation) currentRoleActivity(state *genhighbay.TeamRoleState) *roleActivity {
	steps := o.activity[activityKey(state.Role, state.Handle)]
	if steps == nil {
		steps = o.activity[state.Role]
	}
	if steps == nil {
		return nil
	}
	step := steps.done
	if n := len(steps.running); n > 0 {
		step = steps.running[n-1]
	}
	if step != nil && !o.workBelongsToRole(state, step.build) {
		return nil
	}
	return step
}

// applyRoleActivity exposes an active operation or a worker's assignment wait.
func applyRoleActivity(state *genhighbay.TeamRoleState, step *roleActivity) {
	if step.pending && step.step == controlplane.WaitingForAssignment && state.State == "working" {
		state.State = "waiting"
		return
	}
	state.Activity = &step.step
	state.ActivitySince = new(step.since.UTC().Format(time.RFC3339Nano))
	if step.changeID != "" {
		state.ActiveChangeID = &step.changeID
	}
}

// reportingProgram names the program making a report for role, from what
// Highbay proved about its caller and the current terminal observation. It
// names the caller's terminal only while that terminal is the role's one
// live terminal and Herdr does not show it between turns, and no terminal
// only for a caller that attached from outside any terminal while the role
// has none. It is nil, leaving the report dated, whenever the observation
// cannot confirm the caller: for example while it reconnects to Herdr Core,
// before it sees the terminal a new session attached in, for a started
// program whose relay does not name its terminal, or for a report that
// arrives once Herdr shows the turn ended, which the next turn would
// otherwise show as its own.
func (o *teamObservation) reportingProgram(role teamRole, caller reportCaller) *reportingProgram {
	o.mu.RLock()
	defer o.mu.RUnlock()
	if !o.terminalsKnown {
		return nil
	}
	terminals := o.workerTerminalsLocked(role)
	if caller.outside {
		if len(terminals) != 0 {
			return nil
		}
		return &reportingProgram{}
	}
	live, found := reportTerminal(terminals, caller.terminal)
	if !found || betweenTurns(live) {
		return nil
	}
	return &reportingProgram{Terminal: &programTerminal{
		Address: live.Address, PID: live.PID, Turn: live.Turn,
	}}
}

// userOwnsReportTerminal checks that the reporting relay names the role's
// only live terminal and that Highbay no longer manages it.
func (o *teamObservation) userOwnsReportTerminal(role teamRole, address string) bool {
	o.mu.RLock()
	defer o.mu.RUnlock()
	if !o.terminalsKnown || address == "" {
		return false
	}
	terminal, found := reportTerminal(o.workerTerminalsLocked(role), address)
	return found && terminal.Labels[labelManaged] != "true" && terminal.Labels["chorus.handle"] == role.Handle
}

// reportTerminal returns the named terminal only if it is the role's one
// live terminal. Multiple live terminals cannot identify the reporter.
func reportTerminal(terminals []observedTerminal, address string) (observedTerminal, bool) {
	var live observedTerminal
	for _, terminal := range terminals {
		if terminal.State != hc.StateLive || terminal.Reason != "" {
			continue
		}
		if live.Address != "" {
			return observedTerminal{}, false
		}
		live = terminal
	}
	return live, address != "" && live.Address == address
}

// betweenTurns reports whether Herdr shows terminal's program between
// turns: it reported that its last turn ended, or failed. A program in a
// turn, waiting on a permission prompt in one, or reporting no status at
// all is not.
func betweenTurns(terminal observedTerminal) bool {
	return terminal.Status != nil && terminal.Status.State != "working" && terminal.Status.State != "blocked"
}

// currentRoleProgress returns the role's saved report while it can still be
// the checklist of the program running for the role: the same terminal and
// process, and the same turn or build assignment. ended says the role's
// build assignment changed since the report. Neither holds for a report
// Highbay cannot tie to the program it observes now, for example while it
// cannot read the role's terminals or assignments, after the turn the report
// was made in, or when Highbay could not confirm the reporting program's
// terminal. Such a report stays the role's dated last report: Herdr orders
// a terminal's turns but not a report against them, so a later turn does not
// prove that the report's work ended. The caller holds the observation's read
// lock.
func (o *teamObservation) currentRoleProgress(
	state *genhighbay.TeamRoleState, role teamRole, terminals, live []observedTerminal,
) (current *savedAgentReport, ended bool) {
	report := role.LastReport
	if report == nil || report.Retired {
		return nil, false
	}
	// A build assignment ends whichever program reported on it.
	if o.assignmentsKnown {
		if report.Assignment == nil && workerRole(state.Role) || report.Assignment != nil &&
			reportAssignment(o.currentWorkerTask(state.Role, state.Handle)) != *report.Assignment {
			return nil, true
		}
	} else if report.Assignment != nil {
		return nil, false
	}
	if report.Program == nil || !o.terminalsKnown {
		return nil, false
	}
	made := report.Program.Terminal
	if made == nil {
		if len(terminals) != 0 || state.Availability != "connected" {
			return nil, false
		}
		return report, false
	}
	if len(live) != 1 || live[0].Address != made.Address || live[0].PID != made.PID || live[0].Reason != "" {
		return nil, false
	}
	if report.Assignment == nil && live[0].Turn != made.Turn {
		return nil, false
	}
	return report, false
}

// currentWorkerTask reads the assignment used to accept work and report its
// progress. The caller holds the observation's read lock.
func (o *teamObservation) currentWorkerTask(role, handle string) controlplane.BuildWork {
	if !o.assignmentsKnown || o.assignments.Paused || o.assignments.Merged || o.assignments.Dropped {
		return controlplane.BuildWork{}
	}
	if work, ok := o.assignments.WorkerTasks[activityKey(role, handle)]; ok {
		return work
	}
	return o.assignments.WorkerTasks[role]
}

// workBelongsToRole rejects a step or checklist superseded by a newer or
// ended build. An older supervisor read cannot hide work on a newly published
// build. The caller holds the observation's read lock.
func (o *teamObservation) workBelongsToRole(state *genhighbay.TeamRoleState, work *controlplane.BuildIdentity) bool {
	build := o.assignments.BuildIdentity
	if work == nil || !o.assignmentsKnown || build == nil {
		return true
	}
	if !sameBuild(*work, *build) {
		return build.StartedAt.Before(work.StartedAt)
	}
	return !o.assignments.Merged && !o.assignments.Dropped && o.assignments.HasWorkForWorker(state.Role, state.Handle)
}

// clearGuideActivityIfWaiting clears an idle or done design role's Highbay
// step before its next turn. A terminal that reports no status gives no such
// sign: a wait it shows cannot be ordered against the role's next call, and a
// finished step is no work. o.mu is held by terminal observation writers.
func (o *teamObservation) clearGuideActivityIfWaiting(terminal hc.Terminal) {
	role := terminal.Labels[labelRole]
	if terminal.Status == nil {
		return
	}
	if (role == "guide" || role == "skeptic") &&
		(terminal.Status.State == "idle" || terminal.Status.State == "done") {
		delete(o.activity, role)
	}
}

// clearWorkerActivity removes the previous process's step before a replacement runs.
func (o *teamObservation) clearWorkerActivity(role teamRole) {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.activity, activityKey(role.Role, role.Handle))
}

// workerAssignment is the role or worker slot's assignment state. The guide
// receives review notices through Chorus. o.mu is held.
func (o *teamObservation) workerAssignment(role teamRole) string {
	switch {
	case role.Role == "guide":
		return "no_work"
	case !o.assignmentsKnown:
		return "unknown"
	case !o.assignments.HasWorkForWorker(role.Role, role.Handle):
		if role.Role == "skeptic" && len(o.assignments.UnresolvedSkeptic) > 0 {
			return "unknown"
		}
		return "no_work"
	}
	for _, owed := range o.assignments.Unread {
		if owed.Role == role.Role && (owed.Handle == "" || owed.Handle == role.Handle) {
			return "unread"
		}
	}
	return "nothing_owed"
}

// chorusAgentPresent reports whether the assigned handle is listening or
// recently active in the supplied Chorus snapshot.
func chorusAgentPresent(view *genchorus.SwarmView, now time.Time, handle string) bool {
	if view == nil {
		return false
	}
	for _, agent := range view.Agents {
		if agent.Handle != handle {
			continue
		}
		if agent.WatchingOnThisServer {
			return true
		}
		seen := time.Unix(agent.LastSeenUnix, 0)
		return now.Sub(seen) < chorusOnlineWindow
	}
	return false
}

// watching reports whether Chorus holds a watch for handle. o.mu is held.
func (o *teamObservation) watching(handle string) bool {
	for _, agent := range o.view.Agents {
		if agent.Handle == handle {
			return agent.WatchingOnThisServer
		}
	}
	return false
}

// listening reports whether handle has joined channel in Chorus, so a post
// that mentions it there reaches it. A post made before an agent joins is
// behind its read position and would never wake it.
func (o *teamObservation) listening(handle, channel string) bool {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.listeningLocked(handle, channel)
}

// listeningLocked checks membership in the current, connected Chorus view.
// The caller holds the observation lock.
func (o *teamObservation) listeningLocked(handle, channel string) bool {
	if o.view == nil || !o.chorusConnected {
		return false
	}
	for _, agent := range o.view.Agents {
		if agent.Handle != handle {
			continue
		}
		for _, joined := range agent.Channels {
			if joined == channel {
				return true
			}
		}
	}
	return false
}

// terminalState derives a role's state and attention from its one live
// terminal. Herdr reports the program's own status. Without a report, the
// program is starting during its startup window and has unknown status after.
func terminalState(
	now time.Time, terminal observedTerminal, shell string,
) (state, attention string, since time.Time) {
	switch {
	case terminal.ProgramStarting():
		return "starting", "none", time.Time{}
	case !hc.RoleRunning(terminal.Terminal, shell):
		// The agent exited and left its terminal at a shell prompt.
		return "ended", "none", time.Time{}
	case !terminal.Reported || terminal.Status == nil:
		if terminal.Reported || terminal.Status != nil || terminal.CreatedMS == 0 ||
			silentAgentTerminal(terminal.Terminal, shell, now) {
			return "unknown", "none", time.Time{}
		}
		return "starting", "none", time.Time{}
	}
	since = terminal.statusObservedAt
	if terminal.StatusMS != 0 {
		since = terminalTime(terminal.StatusMS)
	}
	switch terminal.Status.State {
	case "working":
		return "working", "none", since
	case "idle", "done":
		return "waiting", "none", since
	case "error":
		return "error", "none", since
	case "blocked":
		switch terminal.Status.Kind {
		case "permission", "question", "auth":
			return "needs_you", terminal.Status.Kind, since
		}
		return "needs_you", "unknown", since
	}
	return "unknown", "none", time.Time{}
}

// observedTerminalPrompt passes through the blocked live program's report for
// the owner. The platform timestamp is available on snapshots and on newer
// status events. The time Highbay saw a report is not the time the state changed.
func observedTerminalPrompt(terminal hc.Terminal, managed bool, reason string) *genhighbay.TerminalPrompt {
	if reason == "unknown" {
		reason = "unspecified"
	}
	prompt := &genhighbay.TerminalPrompt{
		Reason: reason, Terminal: "attached",
		Title:   boundedPromptText(terminal.Status.Title, 160),
		Message: boundedPromptText(terminal.Status.Msg, 512),
	}
	if managed {
		prompt.Terminal = "managed"
	}
	if terminal.StatusMS != 0 {
		prompt.Since = new(terminalTime(terminal.StatusMS).UTC().Format(time.RFC3339Nano))
	}
	return prompt
}

// boundedPromptText keeps a report's original characters at the workspace's
// display limit, without splitting a multibyte character or making up text.
func boundedPromptText(message string, limit int) *string {
	if message == "" {
		return nil
	}
	for index := range message {
		if limit == 0 {
			return new(message[:index])
		}
		limit--
	}
	return &message
}

// terminalProgramFailed recognizes an abnormal end even when Herdr has
// only a reason and cannot supply an exit code.
func terminalProgramFailed(terminal hc.Terminal) bool {
	return terminal.ExitCode != nil && *terminal.ExitCode != 0 || terminal.Signal != nil ||
		terminal.Reason == "signaled" || terminal.Reason == "holder_lost"
}

// silentAgentTerminal reports whether a live agent has passed its startup
// window without ever reporting status so the workspace can show the gap.
func silentAgentTerminal(terminal hc.Terminal, shell string, now time.Time) bool {
	if terminal.Reported || terminal.Status != nil || terminal.CreatedMS == 0 ||
		terminal.ProgramStarting() ||
		!hc.RoleRunning(terminal, shell) {
		return false
	}
	return now.Sub(time.UnixMilli(int64(terminal.CreatedMS))) >= teamSilentBound
}
