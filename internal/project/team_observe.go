// This file keeps what the project server last observed of its team: this
// project's terminals as herdr-core reports them, the project's Chorus swarm,
// and the open build's assignments. It derives each role's public state from
// those facts.
package project

import (
	"maps"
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
		// notified records each [owedNoticeKey, Generation] pair still present in
		// assignments.Unread that Highbay has already announced in Chorus during
		// this server run.
		notified map[[2]string]bool
		// guideClient records the coding-agent client family reported by the
		// most recently attached or started guide session.
		guideClient string
	}
	// observedTerminal keeps the current Core record and the receipt time of a
	// status transition when the live event did not supply its own timestamp.
	observedTerminal struct {
		hc.Terminal
		statusObservedAt time.Time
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
	// roleProgress binds the checklist to the assignment accepted by the control plane.
	roleProgress struct {
		progress *genhighbay.TeamRoleProgress
		work     *controlplane.BuildWork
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
			terminal, known = observedTerminal{Terminal: change.Terminal}, true
		case hc.Lost:
			terminal.Reason, terminal.ExitCode, terminal.Signal = change.End.Reason, change.End.ExitCode, change.End.Signal
			terminal.PID, terminal.Foreground = 0, nil
			terminal.StatusMS, terminal.statusObservedAt = 0, time.Time{}
		case hc.Finished:
			terminal.State, terminal.FinishedMS = hc.StateFinished, change.End.FinishedMS
			terminal.Reason, terminal.ExitCode, terminal.Signal = change.End.Reason, change.End.ExitCode, change.End.Signal
			terminal.Foreground = nil
		case hc.Removed:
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
		case hc.TitleChanged:
			terminal.Title = change.Title
		case hc.LabelsChanged:
			if change.Record != nil {
				terminal, known = observedTerminal{Terminal: *change.Record}, true
			}
			terminal.Labels = change.Labels
			if change.Labels[labelProject] != project {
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
	o.terminals = make(map[string]observedTerminal, len(terminals))
	for _, terminal := range terminals {
		o.terminals[terminal.Address] = observedTerminal{Terminal: terminal}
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

// assignmentsRead records the outcome of an assignment read and drops notified
// generation markers that have left assignments.Unread on a known read.
func (o *teamObservation) assignmentsRead(assignments controlplane.TeamAssignments, known bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.assignments, o.assignmentsKnown = assignments, known
	if known {
		var targetID genhighbay.BuildTargetID
		if assignments.Target != nil && !assignments.Dropped && !assignments.Merged {
			targetID = assignments.Target.ID
		}
		if o.resumeTarget != targetID {
			o.resumeTarget, o.resumes = targetID, nil
		}
	}
	if !known || len(o.notified) == 0 {
		return
	}
	stillUnread := make(map[[2]string]bool, len(assignments.Unread))
	for _, owed := range assignments.Unread {
		stillUnread[owedGenerationKey(owed)] = true
	}
	for key := range o.notified {
		if !stillUnread[key] {
			delete(o.notified, key)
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
	state, _, _ := o.observeRole(now, role, shell)
	return state
}

// observeRole reads public role state, in-flight activity, and ended terminal
// ownership together. It does not infer ownership for ambiguous terminals.
func (o *teamObservation) observeRole(
	now time.Time, role teamRole, shell string,
) (state *genhighbay.TeamRoleState, activityPending bool, recovery workerRecovery) {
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
	if work := o.currentWorkerTask(role.Role, role.Handle); work.TargetID != "" {
		state.ActiveTargetID = new(genhighbay.BuildTargetID(work.TargetID))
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
			key := launch[0].Labels[labelLaunchTask]
			if briefID, ok := strings.CutPrefix(key, string(controlplane.ArchitectBrief)+":"); ok && briefID != "" {
				state.LaunchBriefID = &briefID
			}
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
		}
		terminal := live[0]
		state.State, state.Attention, since = terminalState(now, terminal, shell)
		reportedWorking := state.State == "working"
		if terminal.Reason == "" && (state.State == "starting" || state.Attention == "silent") {
			applyUnreportedWork(now, state, step, progress, watching)
		}
		// A foreground watch parks the Architect even while the client still
		// reports an open turn. A background watch leaves its work visible.
		parkedGuide := role.Role == "guide" && foregroundChorusWatch(terminal.Foreground) &&
			(step == nil || !step.pending)
		parkedWorker := reportedWorking && (role.Role == "skeptic" || workerRole(role.Role)) && state.Assignment == "no_work"
		if state.State == "working" && watching && (parkedGuide || parkedWorker) {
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
		// Chorus presence says the external role is reachable. Work evidence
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
		((state.State == "waiting" || state.State == "needs_you") && progress.work != nil)) {
		state.Progress = cloneTeamRoleProgress(progress.progress)
		if state.Progress.ChangeID == nil && progress.work != nil {
			state.Progress.ChangeID = new(progress.work.ChangeID)
		}
	}
	if state.State == "working" {
		if len(live) == 1 && live[0].Reason == "" {
			if activity := terminalActivity(live[0].Terminal, state.Launched, shell); activity != "" {
				state.ObservedActivity = &activity
			}
		}
	}
	return state, step != nil && step.pending && state.Activity != nil, recovery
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
func (o *teamObservation) recordRoleProgress(
	role, callerID string, progress *genhighbay.TeamRoleProgress, work *controlplane.BuildWork,
) {
	key := activityKey(role, callerID)
	o.mu.Lock()
	defer o.mu.Unlock()
	if progress == nil {
		delete(o.progress, key)
		return
	}
	if o.progress == nil {
		o.progress = make(map[string]*roleProgress)
	}
	o.progress[key] = &roleProgress{
		progress: cloneTeamRoleProgress(progress),
		work:     work,
	}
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
	if entry.work == nil {
		if workerRole(state.Role) && o.assignmentsKnown {
			return nil
		}
		return entry
	}
	if o.currentWorkerTask(state.Role, state.Handle) != *entry.work {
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

// cloneTeamRoleProgress copies a progress checklist so reads never share mutable slices.
func cloneTeamRoleProgress(in *genhighbay.TeamRoleProgress) *genhighbay.TeamRoleProgress {
	if in == nil {
		return nil
	}
	out := &genhighbay.TeamRoleProgress{
		Stage:     in.Stage,
		Headline:  in.Headline,
		UpdatedAt: in.UpdatedAt,
	}
	if in.ChangeID != nil {
		v := *in.ChangeID
		out.ChangeID = &v
	}
	if in.NextStep != nil {
		v := *in.NextStep
		out.NextStep = &v
	}
	if len(in.Steps) > 0 {
		out.Steps = make([]*genhighbay.ProgressStep, len(in.Steps))
		for i, step := range in.Steps {
			item := &genhighbay.ProgressStep{
				Title:  step.Title,
				Status: step.Status,
			}
			if step.Detail != nil {
				v := *step.Detail
				item.Detail = &v
			}
			out.Steps[i] = item
		}
	}
	return out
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
