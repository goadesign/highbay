// This file keeps what the project server last observed of its team: this
// project's terminals as herdr-core reports them, the project's Chorus swarm,
// and the open build's assignments. It derives each role's public state from
// those facts.
package project

import (
	"maps"
	"path/filepath"
	"strings"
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
		// activity keeps the most recent Highbay work step for each registered role.
		activity map[string]*roleActivity
		// progress keeps the most recent agent-reported live checklist per registered role.
		progress map[string]*roleProgress
		// notices records delivery for the exact generations the owner still
		// reports as unread, opened, or temporarily unavailable.
		notices map[assignmentNoticeKey]assignmentDelivery
		// requests records the activity of authenticated assignment recipients.
		requests map[string]roleRequests
		// launches follows the first assigned turn of each current managed session.
		launches map[string]*managedLaunch
		// processes is the latest OS process snapshot by process ID, and
		// children its parent-to-children index. processesKnown is false
		// when the last snapshot could not be taken; the snapshot then says
		// nothing and waiting is judged from terminal facts alone.
		processes      map[int]ProcessInfo
		children       map[int][]int
		processesKnown bool
		// guideClient records the coding-agent client family reported by the
		// most recently attached or started guide session.
		guideClient string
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
		// finishedAt is the last actual work observation after the call accepts.
		finishedAt time.Time
		build      *controlplane.BuildIdentity
		// pending is true until the operation accepts this step.
		pending bool
		// previous is the last accepted step in the same build or guide turn.
		// Accepted steps have no previous pointer.
		previous *roleActivity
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
	// teamSilentBound is how long a started agent may run without reporting
	// any status before the user is told it may need them.
	teamSilentBound = 60 * time.Second
	// clientHelperAge bounds how long after the client itself a direct child
	// may start and still count as the client's own helper rather than a
	// later job.
	clientHelperAge = 10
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

// hasLiveManagedTerminal reports whether the saved session still has a live
// terminal in the current Herdr Core inventory.
func (o *teamObservation) hasLiveManagedTerminal(binding managedTerminalBinding, project string) bool {
	o.mu.RLock()
	defer o.mu.RUnlock()
	if !o.terminalsKnown {
		return false
	}
	terminal, ok := o.terminals[binding.address]
	return ok && terminal.State == hc.StateLive && binding.matches(terminal.Labels, project)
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

// processesRead records the latest OS process snapshot. A failed snapshot
// (known false) keeps no stale table: the fact then says nothing, and
// waiting falls back to the foreground-watcher rule alone.
func (o *teamObservation) processesRead(processes map[int]ProcessInfo, known bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.processesKnown = known
	if !known {
		o.processes, o.children = nil, nil
		return
	}
	o.processes = processes
	o.children = make(map[int][]int, len(processes))
	for pid, info := range processes {
		o.children[info.PPID] = append(o.children[info.PPID], pid)
	}
}

// clientProcessRoot finds the coding client process in a terminal's process
// tree. The terminal's own program is normally the client; when a shell or a
// launcher wrapper started it, the foreground leader below it is. A shell
// root serves no client. Zero means no client process was identified.
// o.mu is held.
func (o *teamObservation) clientProcessRoot(terminal observedTerminal, shell string) int {
	terminalPID := int(terminal.PID)
	if foreground := terminal.Foreground; foreground != nil && foreground.PID > 0 &&
		int(foreground.PID) != terminalPID {
		if info, found := o.processes[int(foreground.PID)]; found && !hc.IsShell(processProgram(info.Args), shell) {
			return int(foreground.PID)
		}
	}
	if info, found := o.processes[terminalPID]; found && !hc.IsShell(processProgram(info.Args), shell) {
		return terminalPID
	}
	return 0
}

// watcherOnlyRunning reports whether the terminal's only running job is the
// role's own Chorus watcher: the client process's descendants contain a
// `chorus watch <handle>` process and nothing else that runs work. A shell
// whose whole subtree is that watcher (possibly through nested shells) is
// the watcher's launcher. A direct child of the client that started within
// clientHelperAge of the client itself is a client helper such as an MCP
// stdio server, and its subtree is ignored; the same process started later
// is a job, because a shell given one command replaces itself with it, so a
// real command can sit exactly where a helper sits. Anything else — a
// non-watcher command under a shell, a watcher for another handle, a deeper
// stray process — is a job and keeps the agent working. The caller has
// already established the status-age and request-quiet guards. o.mu is held.
func (o *teamObservation) watcherOnlyRunning(terminal observedTerminal, shell, handle string) bool {
	if !o.processesKnown || terminal.PID == 0 {
		return false
	}
	root := o.clientProcessRoot(terminal, shell)
	if root == 0 {
		return false
	}
	rootAge := o.processes[root].AgeSeconds
	found := false
	seen := map[int]bool{root: true}
	var shellSubtree func(pid int) bool
	shellSubtree = func(pid int) bool {
		if seen[pid] {
			return false
		}
		seen[pid] = true
		for _, child := range o.children[pid] {
			info := o.processes[child]
			switch {
			case isChorusWatchFor(info.Args, handle):
				found = true
			case hc.IsShell(processProgram(info.Args), shell):
				if !shellSubtree(child) {
					return false
				}
			default:
				return false
			}
		}
		return true
	}
	for _, child := range o.children[root] {
		info := o.processes[child]
		switch {
		case isChorusWatchFor(info.Args, handle):
			found = true
		case hc.IsShell(processProgram(info.Args), shell):
			if !shellSubtree(child) {
				return false
			}
		case clientHelperStarted(rootAge, info.AgeSeconds):
			// A client helper such as an MCP stdio server; its own
			// subtree belongs to the helper, not to a job.
		default:
			return false
		}
	}
	return found
}

// clientHelperStarted reports whether a process that started at ageSeconds
// began within clientHelperAge of the client, which started at clientAge.
func clientHelperStarted(clientAge, ageSeconds int) bool {
	return ageSeconds >= clientAge-clientHelperAge && ageSeconds <= clientAge+2
}

// isChorusWatchFor reports whether a command line is a Chorus watch for the
// exact handle, so another agent's watcher never counts as this one's.
func isChorusWatchFor(args, handle string) bool {
	fields := strings.Fields(args)
	if len(fields) < 3 || filepath.Base(fields[0]) != "chorus" || fields[1] != "watch" {
		return false
	}
	return fields[2] == handle ||
		len(fields) > 3 && fields[2] == "-agent" && fields[3] == handle
}

// processProgram returns the program (first word) of a command line.
func processProgram(args string) string {
	if program, _, found := strings.Cut(args, " "); found {
		return program
	}
	return args
}

// statusUnchangedFor reports whether Herdr's last status change for the
// terminal is at least one quiet bound old. A client that keeps
// re-reporting never reaches the bound and simply keeps today's behaviour.
func statusUnchangedFor(now time.Time, terminal observedTerminal) bool {
	return terminal.StatusMS != 0 && now.Sub(terminalTime(terminal.StatusMS)) >= teamSilentBound
}

// noRecentRoleRequest reports whether the agent made no Highbay request in
// the last quiet bound and has none in flight, using the same request
// activity the reminder rule reads. o.mu is held.
func (o *teamObservation) noRecentRoleRequest(now time.Time, handle string) bool {
	requests := o.requests[handle]
	return requests.active == 0 &&
		(requests.lastActivity.IsZero() || now.Sub(requests.lastActivity) >= teamSilentBound)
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
	stillPresent := make(map[assignmentNoticeKey]bool, len(assignments.Unread)+len(assignments.Opened))
	for generation := range assignments.Generations {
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
	state *genhighbay.TeamRoleState, activityPending bool, recovery workerRecovery,
	work controlplane.ObservedWorkspaceWork,
) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	terminals := o.workerTerminalsLocked(role)
	state = &genhighbay.TeamRoleState{
		Role:       role.Role,
		Handle:     role.Handle,
		State:      "unknown",
		Attention:  "none",
		Assignment: o.workerAssignment(role),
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
	if state.Availability == "stopped" && role.LastReport != nil {
		work.LastReport = role.LastReport.stoppedReport(assigned)
	}
	var live []observedTerminal
	var since time.Time
	for _, terminal := range terminals {
		if terminal.State == hc.StateLive {
			live = append(live, terminal)
		}
	}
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
	progress := o.currentRoleProgress(state)
	watching := o.chorusConnected && o.view != nil && o.watching(role.Handle)
	switch {
	case len(live) > 1:
		// Two live terminals claim the role: neither can be called its state.
		state.HasTerminal = true
	case len(live) == 1:
		state.HasTerminal = true
		state.TerminalManaged = live[0].Labels[labelManaged] == "true"
		if state.TerminalManaged {
			state.Launched = readManagedLaunch(live[0].Labels)
			state.FirstTurnWithoutTools = state.Availability == "running" && o.needsManagedToolRecovery(role, live[0])
		}
		terminal := live[0]
		state.State, state.Attention, since = terminalState(now, terminal, shell)
		// A foreground watcher blocks the terminal itself, so it proves the
		// wait at once. A background watcher proves it only when the process
		// tree shows no other job, the reported status has been unchanged
		// for a full quiet bound, and the agent made no Highbay request in
		// that window; an agent silently generating between tool calls can
		// otherwise match the watcher-only shape for a few seconds.
		foregroundWait := watching && foregroundChorusWatch(terminal.Foreground)
		backgroundWait := watching && o.watcherOnlyRunning(terminal, shell, role.Handle) &&
			statusUnchangedFor(now, terminal) && o.noRecentRoleRequest(now, role.Handle)
		if terminal.Reason == "" && (state.State == "starting" || state.Attention == "silent") {
			applyUnreportedWork(now, state, step, progress, watching)
		}
		// A watcher can keep the turn open while the agent waits.
		if state.State == "working" && (foregroundWait || backgroundWait) && (step == nil || !step.pending) &&
			(role.Role == "guide" || state.Assignment == "no_work") {
			state.State = "waiting"
			since = time.Time{}
		}
	case len(terminals) > 0:
		// The role's program ended. That outranks Chorus, which shows an
		// agent as recently active for minutes after it is gone.
		state.State = "ended"
		if workerRole(role.Role) && len(terminals) == 1 && endedManagedTerminal(terminals[0].Terminal, role.Handle) {
			recovery = o.workerRecoveryLocked(role, terminals[0].Address)
		}
		for _, terminal := range terminals {
			if terminalProgramFailed(terminal.Terminal) {
				state.State = "error"
			}
		}
	case state.Availability == "connected":
		// Chorus shows the external role is connected. Work evidence
		// can coexist with a background watcher.
		if hasRecentRoleWork(now, step, progress) {
			state.State = "working"
		} else if watching {
			state.State = "waiting"
		}
	case state.Availability == "unknown":
	default:
		state.State = "not_started"
	}
	observedState := state.State
	if activeTeamState(state.State) && state.State != "waiting" && state.Attention != "silent" && step != nil {
		applyRoleActivity(state, step)
	}
	if state.State == observedState && !since.IsZero() {
		state.StateSince = new(since.UTC().Format(time.RFC3339Nano))
	}
	if progress != nil && (state.State == "working" ||
		((state.State == "waiting" || state.State == "needs_you") && progress.report.Assignment != nil)) {
		state.Progress = progress.currentReport()
	}
	if state.State == "working" {
		if len(live) == 1 && live[0].Reason == "" {
			if activity := terminalActivity(live[0].Terminal, state.Launched, shell); activity != "" {
				state.ObservedActivity = &activity
			}
		}
	}
	return state, step != nil && step.pending && state.Activity != nil, recovery, work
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
// without waiting for the team supervisor to observe the new build.
func (o *teamObservation) recordRoleActivity(
	now func() time.Time,
	role, callerID, changeID, activity string, build *controlplane.BuildIdentity,
) func(bool, string, string) {
	key := activityKey(role, callerID)
	o.mu.Lock()
	previous := o.activity[key]
	if previous != nil && previous.pending {
		previous = previous.previous
	}
	if previous != nil && build != nil && (previous.build == nil || !sameBuild(*previous.build, *build)) {
		previous = nil
	}
	step := &roleActivity{
		changeID: changeID, step: activity, build: build,
		since: now(), pending: true, previous: previous,
	}
	if o.activity == nil {
		o.activity = make(map[string]*roleActivity)
	}
	o.activity[key] = step
	o.mu.Unlock()
	return func(accepted bool, savedChangeID, completedActivity string) {
		o.mu.Lock()
		defer o.mu.Unlock()
		if o.activity[key] != step {
			return
		}
		if accepted {
			next := *step
			next.pending, next.previous = false, nil
			next.finishedAt = now()
			if completedActivity != "" {
				next.step = completedActivity
				next.since = next.finishedAt
			}
			if savedChangeID != "" {
				next.changeID = savedChangeID
			}
			o.activity[key] = &next
		} else if step.previous != nil {
			o.activity[key] = step.previous
		} else {
			delete(o.activity, key)
		}
	}
}

// currentRoleActivity selects the role's own step in the relevant build. The
// caller holds the observation's read lock.
func (o *teamObservation) currentRoleActivity(state *genhighbay.TeamRoleState) *roleActivity {
	step := o.activity[activityKey(state.Role, state.Handle)]
	if step == nil {
		step = o.activity[state.Role]
	}
	if step != nil && !o.workBelongsToRole(state, step.build) {
		return nil
	}
	return step
}

// applyRoleActivity exposes an active operation or the Builder's assignment wait.
func applyRoleActivity(state *genhighbay.TeamRoleState, step *roleActivity) {
	if step.pending && step.step == controlplane.WaitingForBuilderAssignment && state.State == "working" {
		state.State = "waiting"
		return
	}
	state.Activity = &step.step
	state.ActivitySince = new(step.since.UTC().Format(time.RFC3339Nano))
	if step.changeID != "" {
		state.ActiveChangeID = &step.changeID
	}
}

// recordRoleProgress stores the calling agent's checklist for the browser.
// The control plane supplies the exact work it observed when accepting it.
func (o *teamObservation) recordRoleProgress(role, callerID string, report *roleProgress) {
	key := activityKey(role, callerID)
	o.mu.Lock()
	defer o.mu.Unlock()
	if report == nil {
		delete(o.progress, key)
		return
	}
	if o.progress == nil {
		o.progress = make(map[string]*roleProgress)
	}
	o.progress[key] = report
}

// currentRoleProgress selects the role's own checklist for the observed work.
// The caller holds the observation's read lock.
func (o *teamObservation) currentRoleProgress(state *genhighbay.TeamRoleState) *roleProgress {
	entry := o.progress[activityKey(state.Role, state.Handle)]
	if entry == nil {
		entry = o.progress[state.Role]
	}
	if entry == nil {
		return nil
	}
	assignment := entry.report.Assignment
	if assignment == nil {
		if workerRole(state.Role) && o.assignmentsKnown {
			return nil
		}
		return entry
	}
	if reportAssignment(o.currentWorkerTask(state.Role, state.Handle)) != *assignment {
		return nil
	}
	return entry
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

// clearGuideActivityIfWaiting clears a non-working design or maintenance role's report.
// An idle or done design role also clears its Highbay step before the next turn.
// o.mu is held by terminal observation writers.
func (o *teamObservation) clearGuideActivityIfWaiting(terminal hc.Terminal) {
	role := terminal.Labels[labelRole]
	if terminal.Status == nil {
		return
	}
	if terminal.Status.State != "working" && !workerRole(role) {
		key := activityKey(role, terminal.Labels["chorus.handle"])
		delete(o.progress, key)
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
	key := activityKey(role.Role, role.Handle)
	delete(o.activity, key)
	delete(o.progress, key)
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
		return "no_work"
	}
	for _, owed := range o.assignments.Unread {
		if owed.Role == role.Role && (owed.Handle == "" || owed.Handle == role.Handle) {
			return "unread"
		}
	}
	return "nothing_owed"
}

// present reports whether the assigned handle is registered and listening
// or recently active in Chorus. Only the role availability owner uses it.
func (o *teamObservation) present(now time.Time, handle string) bool {
	if o.view == nil || !o.chorusConnected {
		return false
	}
	for _, agent := range o.view.Agents {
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

// guideEnded drops the coding-client display name of the ended guide.
func (o *teamObservation) guideEnded() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.guideClient = ""
}

// guideBegan remembers the coding client when the guide starts or attaches.
func (o *teamObservation) guideBegan(client string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if client != "" {
		o.guideClient = client
	}
}

// attachedGuideClient returns the coding-agent client family recorded for the
// active guide session, or "" when unknown.
func (o *teamObservation) attachedGuideClient() string {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.guideClient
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
// terminal. herdr-core never infers status: a program that reports none is
// starting until teamSilentBound passes, after which the user may be needed.
func terminalState(
	now time.Time, terminal observedTerminal, shell string,
) (state, attention string, since time.Time) {
	switch {
	case terminal.Reason == "spawn_pending":
		return "starting", "none", time.Time{}
	case terminal.PID == 0 && terminal.Reason != "":
		// A kept terminal can outlive its program and its last status.
		if terminalProgramFailed(terminal.Terminal) {
			return "error", "none", time.Time{}
		}
		return "ended", "none", time.Time{}
	case !hc.RoleRunning(terminal.Terminal, shell):
		// The agent exited and left its terminal at a shell prompt.
		return "ended", "none", time.Time{}
	case !terminal.Reported || terminal.Status == nil:
		if SilentAgentTerminal(terminal.Terminal, shell, now) {
			return "needs_you", "silent", time.Time{}
		}
		if terminal.Reported || terminal.Status != nil || terminal.CreatedMS == 0 {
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

// terminalProgramFailed recognizes an abnormal exit even when Herdr knows
// only why the program was lost and cannot supply its exit code.
func terminalProgramFailed(terminal hc.Terminal) bool {
	return terminal.ExitCode != nil && *terminal.ExitCode != 0 || terminal.Signal != nil ||
		terminal.Reason == "signaled" || terminal.Reason == "holder_lost"
}
