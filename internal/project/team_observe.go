// This file keeps what the project server last observed of its team: this
// project's terminals as herdr-core reports them, the project's Chorus swarm,
// and the open build's assignments. It derives each role's public state from
// those facts.
package project

import (
	"maps"
	"path/filepath"
	"slices"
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
		terminals map[string]hc.Terminal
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
		// activity keeps the most recent Highbay work step for each registered role.
		activity map[string]*roleActivity
		// notified records each [owedNoticeKey, Generation] pair still present in
		// assignments.Unread that Highbay has already announced in Chorus during
		// this server run.
		notified map[[2]string]bool
		// guideStopped is when Highbay last ended the guide's terminal;
		// zero when it has not, or since a guide started or attached again.
		// Chorus keeps showing the guide as recently active for minutes
		// after its program is gone, which must not count as a guide.
		guideStopped time.Time
		// guideClient records the coding-agent client family reported by the
		// most recently attached or started guide session.
		guideClient string
		// drainGen increments each time a handle's cached Chorus watch is
		// invalidated by a non-self cursor advance or an active Highbay RPC.
		drainGen uint64
		// justDrained maps a Chorus handle to the drainGen at which its cached
		// WatchingOnThisServer became stale, cleared once a Chorus read started
		// at or after that generation confirms current watch state.
		justDrained map[string]uint64
	}
	// roleActivity binds the step to its worker assignment when observed.
	roleActivity struct {
		changeID string
		step     string
		build    *controlplane.BuildIdentity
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
			terminal, known = change.Terminal, true
		case hc.Restarted:
			terminal, known = change.Terminal, true
		case hc.Lost:
			terminal.Reason, terminal.ExitCode, terminal.Signal = change.End.Reason, change.End.ExitCode, change.End.Signal
			terminal.PID, terminal.Foreground = 0, nil
		case hc.Finished:
			terminal.State, terminal.FinishedMS = hc.StateFinished, change.End.FinishedMS
			terminal.Reason, terminal.ExitCode, terminal.Signal = change.End.Reason, change.End.ExitCode, change.End.Signal
			terminal.Foreground = nil
		case hc.Removed:
			delete(o.terminals, update.Terminal)
			return
		case hc.StatusChanged:
			terminal.Status, terminal.Records, terminal.Reported = change.Status, change.Records, change.Reported
			o.clearGuideActivityIfWaiting(terminal)
		case hc.TurnEnded:
			terminal.Turn = change.Turn
		case hc.TitleChanged:
			terminal.Title = change.Title
		case hc.LabelsChanged:
			if change.Record != nil {
				terminal, known = *change.Record, true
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
	o.terminals = make(map[string]hc.Terminal, len(terminals))
	for _, terminal := range terminals {
		o.terminals[terminal.Address] = terminal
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

// chorusRead records the outcome of a Chorus read started at callGen, clears
// accepted design-role activity only when idleWatching transitions from false
// to true, and reports whether the supervisor should recheck shortly because a
// watch drained a non-self message just before defer releaseWatch completed.
// A nil view leaves prior swarm data intact.
func (o *teamObservation) chorusRead(
	view *genchorus.SwarmView, connected bool, guide string, callGen uint64,
) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !connected {
		o.chorusConnected = false
		clear(o.justDrained)
		return false
	}
	wasExternalGuideIdle := guide != "" && o.idleWatching(guide)
	var wasRoleIdle [2]bool
	for _, terminal := range o.terminals {
		if terminal.State != hc.StateLive || !isCodexTerminal(terminal) {
			continue
		}
		switch terminal.Labels[labelRole] {
		case "guide":
			wasRoleIdle[0] = wasRoleIdle[0] || o.idleWatching(terminal.Labels["chorus.handle"])
		case "skeptic":
			wasRoleIdle[1] = wasRoleIdle[1] || o.idleWatching(terminal.Labels["chorus.handle"])
		}
	}
	for handle, gen := range o.justDrained {
		if gen <= callGen {
			delete(o.justDrained, handle)
		}
	}
	recheck := false
	if view != nil {
		prev := o.view
		for handle := range o.justDrained {
			if !watchingIn(view, handle) {
				delete(o.justDrained, handle)
			}
		}
		if prev != nil {
			for _, agent := range view.Agents {
				if agent.WatchingOnThisServer && nonSelfReadAdvanced(prev, view, agent.Handle) {
					o.markWatchDrained(agent.Handle)
					recheck = true
				}
			}
		}
		o.view = view
	}
	o.chorusConnected = true
	liveGuide := false
	for _, terminal := range o.terminals {
		if terminal.State != hc.StateLive {
			continue
		}
		role := terminal.Labels[labelRole]
		if role == "guide" {
			liveGuide = true
		}
		if !isCodexTerminal(terminal) {
			continue
		}
		handle := terminal.Labels["chorus.handle"]
		switch role {
		case "guide":
			if !wasRoleIdle[0] && o.idleWatching(handle) && (o.activity["guide"] == nil || !o.activity["guide"].pending) {
				delete(o.activity, "guide")
			}
		case "skeptic":
			if !wasRoleIdle[1] && o.idleWatching(handle) && (o.activity["skeptic"] == nil || !o.activity["skeptic"].pending) {
				delete(o.activity, "skeptic")
			}
		}
	}
	if !liveGuide && guide != "" && !wasExternalGuideIdle && o.idleWatching(guide) &&
		(o.activity["guide"] == nil || !o.activity["guide"].pending) {
		delete(o.activity, "guide")
	}
	return recheck
}

// assignmentsRead records the outcome of an assignment read and drops notified
// generation markers that have left assignments.Unread on a known read.
func (o *teamObservation) assignmentsRead(assignments controlplane.TeamAssignments, known bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.assignments, o.assignmentsKnown = assignments, known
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

// roleTerminals returns the terminals labeled for role, and whether the
// terminals are known at all.
func (o *teamObservation) roleTerminals(role string) ([]hc.Terminal, bool) {
	return o.workerTerminals(teamRole{Role: role})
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

// workerTerminals returns the terminals belonging to role, matching labeled
// Builder terminals by exact chorus.handle so sibling or stale Builder slots
// never alias.
func (o *teamObservation) workerTerminals(role teamRole) ([]hc.Terminal, bool) {
	o.mu.RLock()
	defer o.mu.RUnlock()
	var terminals []hc.Terminal
	for _, terminal := range o.terminals {
		if !matchesWorkerTerminal(terminal, role) {
			continue
		}
		terminals = append(terminals, terminal)
	}
	return terminals, o.terminalsKnown
}

// roleState derives one role's public state at now. shell is the user's login
// shell, which tells a running agent from a terminal back at its prompt.
func (o *teamObservation) roleState(now time.Time, role teamRole, shell string) *genhighbay.TeamRoleState {
	terminals, known := o.workerTerminals(role)
	o.mu.RLock()
	defer o.mu.RUnlock()
	state := &genhighbay.TeamRoleState{
		Role:       role.Role,
		Handle:     role.Handle,
		State:      "unknown",
		Attention:  "none",
		Assignment: o.workerAssignment(role),
	}
	if role.Role == "builder" {
		serviceKey := role.ServiceKey
		if o.assignmentsKnown && len(o.assignments.WorkerSlices) > 0 {
			serviceKey = o.assignments.WorkerSlices[role.Handle]
		}
		if serviceKey != "" {
			state.ServiceKey = &serviceKey
		}
	}
	var live []hc.Terminal
	for _, terminal := range terminals {
		if terminal.State == hc.StateLive {
			live = append(live, terminal)
		}
	}
	switch {
	case len(live) > 1:
		// Two live terminals claim the role: neither can be called its state.
		state.HasTerminal = true
	case len(live) == 1:
		state.HasTerminal = true
		state.TerminalManaged = live[0].Labels[labelManaged] == "true"
		state.State, state.Attention = terminalState(now, live[0], shell)
		step := o.activity[activityKey(role.Role, role.Handle)]
		if state.State == "working" && isCodexTerminal(live[0]) &&
			o.idleWatching(role.Handle) &&
			(step == nil || !step.pending) &&
			(role.Role == "guide" || o.assignmentsKnown && !o.assignments.HasWorkForWorker(role.Role, role.Handle)) {
			state.State = "waiting"
		}
	case len(terminals) > 0:
		// The role's program ended. That outranks Chorus, which shows an
		// agent as recently active for minutes after it is gone.
		state.State = "ended"
		for _, terminal := range terminals {
			if terminal.ExitCode != nil && *terminal.ExitCode != 0 || terminal.Signal != nil {
				state.State = "error"
			}
		}
	case (role.Role == "guide" || role.Role == "skeptic") && o.present(now, role.Handle):
		// A design role session outside herdr-core is known only through Chorus.
		state.State = "working"
		if o.idleWatching(role.Handle) {
			state.State = "waiting"
		}
	case !known:
	default:
		state.State = "not_started"
	}
	if activeTeamState(state.State) && state.State != "waiting" {
		o.applyRoleActivity(state)
	}
	return state
}

// recordRoleActivity publishes the build identity read by the control plane,
// without waiting for the team supervisor to observe the new build.
func (o *teamObservation) recordRoleActivity(
	role, callerID, changeID, activity string, build *controlplane.BuildIdentity,
) func(bool, string) {
	key := activityKey(role, callerID)
	o.mu.Lock()
	if o.view != nil {
		if callerID != "" && watchingIn(o.view, callerID) {
			o.markWatchDrained(callerID)
		} else if callerID == "" {
			for _, terminal := range o.terminals {
				handle := terminal.Labels["chorus.handle"]
				if terminal.State == hc.StateLive && terminal.Labels[labelRole] == role &&
					handle != "" && watchingIn(o.view, handle) {
					o.markWatchDrained(handle)
				}
			}
		}
	}
	previous := o.activity[key]
	if previous != nil && previous.pending {
		previous = previous.previous
	}
	if previous != nil && build != nil && (previous.build == nil || !sameBuild(*previous.build, *build)) {
		previous = nil
	}
	step := &roleActivity{
		changeID: changeID, step: activity, build: build,
		pending: true, previous: previous,
	}
	if o.activity == nil {
		o.activity = make(map[string]*roleActivity)
	}
	o.activity[key] = step
	o.mu.Unlock()
	return func(accepted bool, savedChangeID string) {
		o.mu.Lock()
		defer o.mu.Unlock()
		if o.activity[key] != step {
			return
		}
		if accepted {
			next := *step
			next.pending, next.previous = false, nil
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

// applyRoleActivity hides steps ended by newer or terminal assignment state.
// An older supervisor read cannot hide a step on a newly published build.
// The caller holds the observation's read lock.
func (o *teamObservation) applyRoleActivity(state *genhighbay.TeamRoleState) {
	var step *roleActivity
	if state.Role == "builder" && state.Handle != "" {
		step = o.activity[state.Handle]
	}
	if step == nil {
		step = o.activity[state.Role]
	}
	if step == nil {
		return
	}
	if build := o.assignments.BuildIdentity; step.build != nil && o.assignmentsKnown && build != nil {
		if !sameBuild(*step.build, *build) && !build.StartedAt.Before(step.build.StartedAt) {
			return
		}
		if sameBuild(*step.build, *build) && (o.assignments.Merged || o.assignments.Dropped || !o.assignments.HasWorkForWorker(state.Role, state.Handle)) {
			return
		}
	}
	state.Activity = &step.step
	if step.changeID != "" {
		state.ActiveChangeID = &step.changeID
	}
}

// clearGuideActivityIfWaiting prevents an idle managed guide or skeptic's last
// step carrying into its next turn. o.mu is held by terminal observation writers.
func (o *teamObservation) clearGuideActivityIfWaiting(terminal hc.Terminal) {
	role := terminal.Labels[labelRole]
	if (role == "guide" || role == "skeptic") && terminal.Status != nil &&
		(terminal.Status.State == "idle" || terminal.Status.State == "done") {
		delete(o.activity, role)
	}
}

// clearWorkerActivity removes the previous process's step before a replacement runs.
func (o *teamObservation) clearWorkerActivity(role teamRole) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if role.Handle != "" {
		delete(o.activity, role.Handle)
	}
	delete(o.activity, role.Role)
}

// workerAssignment is the role or worker slot's assignment state. The guide has
// no assignments. o.mu is held.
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

// present reports whether Chorus shows the guide, handle, as registered and
// listening or recently active. Activity from before Highbay ended the
// guide's terminal does not count. o.mu is held.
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
		return now.Sub(seen) < chorusOnlineWindow && seen.After(o.guideStopped)
	}
	return false
}

// guideEnded records that Highbay ended the guide's terminal at now.
func (o *teamObservation) guideEnded(now time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.guideStopped = now
	o.guideClient = ""
}

// guideBegan records that a guide started or attached, so its activity in
// Chorus counts again, and remembers the session's coding-agent client family.
func (o *teamObservation) guideBegan(client string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.guideStopped = time.Time{}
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

// currentDrainGen returns the latest Chorus watch-invalidation generation.
func (o *teamObservation) currentDrainGen() uint64 {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.drainGen
}

// hasLiveCodexTerminal reports whether any live observed terminal runs Codex.
func (o *teamObservation) hasLiveCodexTerminal() bool {
	o.mu.RLock()
	defer o.mu.RUnlock()
	for _, terminal := range o.terminals {
		if terminal.State == hc.StateLive && isCodexTerminal(terminal) {
			return true
		}
	}
	return false
}

// noteChannelPostCommitted invalidates cached idle Chorus watches only for
// subscribed non-sender handles actually woken by the committed channel post
// (@<handle>, @all, or ReplyTo author), matching Chorus's publication wake
// contract without a second recipient-resolution switch.
func (o *teamObservation) noteChannelPostCommitted(
	channel, sender, text string, replyTo *int,
) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.view == nil || !o.chorusConnected {
		return
	}
	mentions := extractChorusMentions(text)
	if replyTo != nil && *replyTo > 0 {
		if author := replyAuthorInView(o.view, channel, *replyTo); author != "" {
			lower := strings.ToLower(author)
			if !slices.Contains(mentions, lower) {
				mentions = append(mentions, lower)
			}
		}
	}
	if len(mentions) == 0 {
		return
	}
	senderLower := strings.ToLower(sender)
	allMentioned := slices.Contains(mentions, "all")
	for _, agent := range o.view.Agents {
		if !agent.WatchingOnThisServer || !slices.Contains(agent.Channels, channel) {
			continue
		}
		lower := strings.ToLower(agent.Handle)
		if lower == senderLower {
			continue
		}
		if allMentioned || slices.Contains(mentions, lower) {
			o.markWatchDrained(agent.Handle)
		}
	}
}

// markWatchDrained records that handle's cached WatchingOnThisServer predates a
// non-self cursor advance or an active Highbay RPC. o.mu is held.
func (o *teamObservation) markWatchDrained(handle string) {
	if handle == "" {
		return
	}
	o.drainGen++
	if o.justDrained == nil {
		o.justDrained = make(map[string]uint64)
	}
	o.justDrained[handle] = o.drainGen
}

// idleWatching reports whether Chorus holds an active watch for handle with no
// unread wake and no unconfirmed post-drain or post-RPC watch state. o.mu is held.
func (o *teamObservation) idleWatching(handle string) bool {
	if handle == "" || o.view == nil || !o.chorusConnected {
		return false
	}
	if _, stale := o.justDrained[handle]; stale {
		return false
	}
	return watchingIn(o.view, handle) && !hasUnreadWakeIn(o.view, handle)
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

// watchingIn reports whether view lists an active Chorus watch for handle.
func watchingIn(view *genchorus.SwarmView, handle string) bool {
	for _, agent := range view.Agents {
		if agent.Handle == handle {
			return agent.WatchingOnThisServer
		}
	}
	return false
}

// hasUnreadWakeIn reports whether view carries an unread channel mention/reply
// or unread direct message that wakes handle's Chorus watch.
func hasUnreadWakeIn(view *genchorus.SwarmView, handle string) bool {
	for _, ch := range view.Channels {
		for _, pos := range ch.Positions {
			if pos.Handle == handle && pos.Mentioned {
				return true
			}
		}
	}
	for _, inbox := range view.Inboxes {
		if inbox.Recipient == handle && inbox.Behind > 0 {
			return true
		}
	}
	return false
}

// nonSelfReadAdvanced reports whether handle's read cursor advanced between
// prev and curr across at least one message not authored by handle. In Chorus,
// drainUnread commits that cursor right before defer releaseWatch ends the
// watch without emitting a second replicated-map notification.
func nonSelfReadAdvanced(prev, curr *genchorus.SwarmView, handle string) bool {
	for _, ch := range curr.Channels {
		var prevPos *genchorus.Position
		for _, pCh := range prev.Channels {
			if pCh.Name != ch.Name {
				continue
			}
			for _, pPos := range pCh.Positions {
				if pPos.Handle == handle {
					prevPos = pPos
					break
				}
			}
			break
		}
		if prevPos == nil {
			continue
		}
		for _, pos := range ch.Positions {
			if pos.Handle == handle && pos.ReadSeq > prevPos.ReadSeq &&
				hasNonSelfMessageInRange(ch.Messages, prevPos.ReadSeq, pos.ReadSeq, handle) {
				return true
			}
		}
	}
	for _, inbox := range curr.Inboxes {
		if inbox.Recipient != handle {
			continue
		}
		prevRead := 0
		for _, pInbox := range prev.Inboxes {
			if pInbox.Recipient == handle {
				prevRead = pInbox.ReadSeq
				break
			}
		}
		if inbox.ReadSeq > prevRead &&
			hasNonSelfMessageInRange(inbox.Messages, prevRead, inbox.ReadSeq, handle) {
			return true
		}
	}
	return false
}

// hasNonSelfMessageInRange reports whether messages cannot prove that every
// entry in (fromSeq, toSeq] was authored by handle. messages is ordered
// oldest-first by Seq; work is bounded by len(messages), never toSeq-fromSeq.
func hasNonSelfMessageInRange(
	messages []*genchorus.Message, fromSeq, toSeq int, handle string,
) bool {
	if toSeq <= fromSeq {
		return false
	}
	if toSeq-fromSeq > len(messages) {
		return true
	}
	expected := fromSeq + 1
	for _, msg := range messages {
		if msg.Seq < expected {
			continue
		}
		if msg.Seq > toSeq {
			break
		}
		if msg.Seq != expected || msg.Sender != handle {
			return true
		}
		expected++
	}
	return expected <= toSeq
}

// replyAuthorInView returns the sender of message seq in channel from view's
// pin or retained message slice, or "" when absent.
func replyAuthorInView(view *genchorus.SwarmView, channel string, seq int) string {
	for _, ch := range view.Channels {
		if ch.Name != channel {
			continue
		}
		if ch.Pin != nil && ch.Pin.Seq == seq {
			return ch.Pin.Sender
		}
		for i := len(ch.Messages) - 1; i >= 0; i-- {
			if ch.Messages[i].Seq == seq {
				return ch.Messages[i].Sender
			}
			if ch.Messages[i].Seq < seq {
				break
			}
		}
		break
	}
	return ""
}

// extractChorusMentions extracts lowercase @<handle> tokens (including "all")
// from text using Chorus's exact ASCII token boundary rules.
func extractChorusMentions(text string) []string {
	var handles []string
	for i := 0; i < len(text); i++ {
		if text[i] != '@' {
			continue
		}
		if i > 0 && isChorusHandleByte(text[i-1]) {
			continue
		}
		start := i + 1
		if start >= len(text) || !isChorusAlnumByte(text[start]) {
			continue
		}
		end := start + 1
		for end < len(text) && isChorusHandleByte(text[end]) {
			end++
		}
		if end-start <= 32 {
			h := strings.ToLower(text[start:end])
			if !slices.Contains(handles, h) {
				handles = append(handles, h)
			}
		}
		i = end - 1
	}
	return handles
}

// isChorusAlnumByte reports whether b is an ASCII letter or digit.
func isChorusAlnumByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// isChorusHandleByte reports whether b is a valid Chorus handle character.
func isChorusHandleByte(b byte) bool {
	return isChorusAlnumByte(b) || b == '_' || b == '-'
}

// isCodexTerminal reports whether t runs the Codex CLI, which stays in-turn
// ("working") while waiting on chorus watch via write_stdin.
func isCodexTerminal(t hc.Terminal) bool {
	if t.Status != nil && t.Status.App == "codex" {
		return true
	}
	return len(t.Argv) > 0 && filepath.Base(t.Argv[0]) == "codex"
}

// terminalState derives a role's state and attention from its one live
// terminal. herdr-core never infers status: a program that reports none is
// starting until teamSilentBound passes, after which the user may be needed.
func terminalState(now time.Time, terminal hc.Terminal, shell string) (state, attention string) {
	switch {
	case terminal.Reason == "spawn_pending":
		return "starting", "none"
	case !hc.RoleRunning(terminal, shell):
		// The agent exited and left its terminal at a shell prompt.
		return "ended", "none"
	case !terminal.Reported || terminal.Status == nil:
		if now.Sub(time.UnixMilli(int64(terminal.CreatedMS))) < teamSilentBound {
			return "starting", "none"
		}
		return "needs_you", "silent"
	}
	switch terminal.Status.State {
	case "working":
		return "working", "none"
	case "idle", "done":
		return "waiting", "none"
	case "error":
		return "error", "none"
	case "blocked":
		switch terminal.Status.Kind {
		case "permission", "question", "auth":
			return "needs_you", terminal.Status.Kind
		}
		return "needs_you", "unknown"
	}
	return "unknown", "none"
}
