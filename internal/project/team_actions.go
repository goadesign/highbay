// This file reads the team for the page and the CLI, records a build's worker
// roles, and turns team failures into the user's next step.
package project

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/testwriter"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
)

// workersStep is the management read's stable next action.
const workersStep = "Start build workers from the Highbay page."

// ReadTeam returns the registered roles with the state last observed for
// each. It starts no terminal and calls neither herdr-core nor Chorus: a fact
// that could not be observed is reported as unknown, and a role that was
// never started is a value, not_started.
func (s *Server) ReadTeam(ctx context.Context) (*genhighbay.TeamSnapshot, error) {
	record, roles := s.currentTeam()
	observed, err := s.readTeam(ctx, record, roles)
	return observed.Snapshot, err
}

// ReadWorkspaceTeam pairs the role read with pending in-flight operation
// keys and the saved open person questions. No channel reads run on the
// workspace request.
func (s *Server) ReadWorkspaceTeam(ctx context.Context) (controlplane.WorkspaceTeam, error) {
	record, roles := s.currentTeam()
	result, err := s.readTeam(ctx, record, roles)
	if err != nil {
		return controlplane.WorkspaceTeam{}, err
	}
	result.PersonQuestions = s.openPersonQuestions()
	return result, nil
}

// readTeam builds the role states, channel preview, and readable incoming
// positions from the latest observation without calling Chorus.
func (s *Server) readTeam(
	ctx context.Context, record Record, roles []teamRole,
) (controlplane.WorkspaceTeam, error) {
	if err := ctx.Err(); err != nil {
		return controlplane.WorkspaceTeam{}, err
	}
	effectiveRoles := s.rolesWithLiveSlices(ctx, roles)
	view, chorusStatus := s.team.observed.chorusView()
	result := &genhighbay.TeamSnapshot{
		Team:             record.Team,
		Channel:          "#" + record.Team,
		Roles:            make([]*genhighbay.TeamRoleState, 0, len(roles)),
		RecentMessages:   []*genhighbay.TeamMessage{},
		SavedChoices:     make(map[string]*genhighbay.SavedAgentChoice, len(record.SavedChoices)),
		DismissedNotices: append([]string{}, record.DismissedNotices...),
		ChorusStatus:     chorusStatus,
	}
	var readSeqByHandle map[string]int
	var primaryChannel *genchorus.Channel
	if view != nil {
		s.state.mu.Lock()
		questions := slices.Clone(s.state.Record.PersonQuestions)
		s.state.mu.Unlock()
		result.ConversationVersion = conversationVersion(view.Etag, questions)
		for _, channel := range view.Channels {
			if channel.Name == result.Channel {
				primaryChannel = channel
				if len(channel.Positions) > 0 {
					readSeqByHandle = make(map[string]int, len(channel.Positions))
					for _, pos := range channel.Positions {
						if pos != nil && pos.Handle != "" {
							readSeqByHandle[pos.Handle] = pos.ReadSeq
						}
					}
				}
				for i := len(channel.Messages) - 1; i >= 0 && len(result.RecentMessages) < 5; i-- {
					item := teamMessage(result.Channel, channel.Messages[i], record, effectiveRoles)
					if item.SenderRole == "service" {
						continue
					}
					result.RecentMessages = append(result.RecentMessages, item)
				}
				for left, right := 0, len(result.RecentMessages)-1; left < right; left, right = left+1, right-1 {
					result.RecentMessages[left], result.RecentMessages[right] = result.RecentMessages[right], result.RecentMessages[left]
				}
				break
			}
		}
	}
	result.MaxParallelBuilders = record.MaxParallelBuilders
	if result.MaxParallelBuilders == 0 {
		result.MaxParallelBuilders = testwriter.MaxParallelBuilders
	}
	for role, saved := range record.SavedChoices {
		result.SavedChoices[role] = saved.snapshot()
	}
	now := s.now()
	guideClient := s.state.guideClient()
	observed := controlplane.WorkspaceTeam{Snapshot: result}
	if view != nil && chorusStatus == "connected" {
		observed.ConversationActivity = conversationActivity(
			view, primaryChannel, result.Channel, userHandle(record),
		)
	}
	for _, role := range roles {
		state, activityPending, recovery, work := s.team.observed.observeRole(now, role, s.team.dependencies.Shell)
		if work != (controlplane.ObservedWorkspaceWork{}) {
			if observed.ObservedWork == nil {
				observed.ObservedWork = make(map[string]controlplane.ObservedWorkspaceWork)
			}
			observed.ObservedWork[role.Handle] = work
		}
		if activityPending {
			if observed.PendingActivities == nil {
				observed.PendingActivities = make(map[string]bool)
			}
			observed.PendingActivities[controlplane.RoleActivityKey(role.Role, role.Handle)] = true
		}
		if recovery.ended {
			if observed.EndedManagedWorkers == nil {
				observed.EndedManagedWorkers = make(map[string]bool)
			}
			observed.EndedManagedWorkers[role.Handle] = true
		}
		if recovery.targetID != "" {
			if observed.RestartingWorkers == nil {
				observed.RestartingWorkers = make(map[string]genhighbay.BuildTargetID)
			}
			observed.RestartingWorkers[role.Handle] = recovery.targetID
		}
		state.Choice = result.SavedChoices[role.Role]
		if role.Role == "guide" && guideClient != "" {
			state.AttachedClient = &guideClient
		}
		if seq, ok := readSeqByHandle[role.Handle]; ok {
			seqCopy := seq
			state.ChannelReadSeq = &seqCopy
		}
		result.Roles = append(result.Roles, state)
	}
	return observed, nil
}

// SaveParallelBuilderLimit records the owner's future build limit. The
// caller validates its bound before this operation. When the save fails and
// leaves project.json as it was, the previous limit continues to apply; a
// save that replaced the file keeps the new limit (see fileReplaced).
func (s *Server) SaveParallelBuilderLimit(ctx context.Context, limit int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	record := &s.state.Record
	previous := record.MaxParallelBuilders
	if limit == previous {
		return nil
	}
	record.MaxParallelBuilders = limit
	if err := s.state.save(); err != nil {
		if !fileReplaced(err) {
			record.MaxParallelBuilders = previous
		}
		return userTeamError(stateUnavailable(ctx, "save_builder_limit", s.recordWriteFailure(err)))
	}
	return nil
}

// RecordRoleActivity publishes the in-flight Highbay work step. The returned
// callback ends it as the operation's controlplane.RoleStepEnd says: a
// refusal leaves the role's last accepted result, and a cleared step leaves
// none.
// Herdr and Chorus still report liveness. A call from a program that no
// longer runs the role publishes nothing and returns nil: its work is not the
// role's.
func (s *Server) RecordRoleActivity(
	ctx context.Context, caller controlplane.Principal, changeID, activity string,
	build *controlplane.BuildIdentity,
) func(controlplane.RoleStepEnd, string, string) {
	// An attach that replaces the program saves the new one under this lock
	// and then clears the role's activity: a step published before it is
	// cleared, and none is published after it.
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	role := teamRole{Role: string(caller.Kind), Handle: caller.CallerID}
	session, accepted := s.roleReporterLocked(role, caller.Program, caller.Terminal)
	if !accepted {
		return nil
	}
	if s.state.sessions[role.Handle].Program != session.Program {
		if err := s.saveReportingSessionLocked(role, session); err != nil {
			teamOutage(ctx, "highbay.team.claim_progress_reporter", "project_state", err)
			return nil
		}
	}
	return s.team.observed.recordRoleActivity(s.now, role.Role, role.Handle, changeID, activity, build)
}

// RecordRoleProgress saves a registration's latest checklist before the
// browser reads it. Terminal retirement keeps the saved report. A report
// that cannot identify the current reporting program returns architect_replaced
// without saving. The check shares a lock with attach and managed start, so
// reports already in flight when a replacement takes over are refused too.
//
// The report records the terminal that made it only when Highbay can prove
// the caller runs there: the terminal the attached session's attachment
// found, or, for a program Highbay started, the terminal the caller's relay
// names. While Highbay keeps a started terminal for the role, only that
// terminal counts: the program it replaced can still run in the earlier
// one. Once that terminal ended or the person took it over, the relay's
// terminal counts when it is the role's one live terminal. terminal is the
// relay's Herdr address, empty when it sends none. Any other report is saved
// as the role's dated last report, never as its current checklist.
func (s *Server) RecordRoleProgress(
	role, callerID, program, terminal string,
	progress *genhighbay.TeamRoleProgress, work *controlplane.BuildWork,
) error {
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	agent, registered := s.state.Record.Agents[callerID]
	if !registered {
		return errors.New("the reporting agent's registration ended")
	}
	reporter := teamRole{Role: role, Handle: callerID}
	session, accepted := s.roleReporterLocked(reporter, program, terminal)
	if !accepted {
		if program == "" && validManagedProgramID(session.Program) {
			return genhighbay.MakeArchitectReplaced(errors.New(
				"Highbay did not receive this connection's program ID, so it did not save the progress report. " +
					"Ask the project owner to update your Highbay setup and reconnect your client.",
			))
		}
		if role != "guide" || validManagedProgramID(program) {
			return genhighbay.MakeArchitectReplaced(errors.New(
				"Another program now runs this role, so Highbay did not save this report. Continue the work in that program.",
			))
		}
		return genhighbay.MakeArchitectReplaced(errors.New(
			"Another session now runs this project's Architect, so Highbay did not save this report. " +
				"Continue the work in that session.",
		))
	}
	var caller reportCaller
	switch {
	case validProgramID(program):
		caller = reportCaller{terminal: session.AttachedTerminal, outside: session.AttachedTerminal == ""}
	case terminal != "":
		if saved := s.state.managedTerminalLocked(callerID, agent); saved == "" || saved == terminal {
			caller.terminal = terminal
		}
	}
	madeBy := s.team.observed.reportingProgram(reporter, caller)
	session.LastReport = newAgentReport(progress, work, s.now(), madeBy)
	if err := s.saveReportingSessionLocked(reporter, session); err != nil {
		return err
	}
	progress.UpdatedAt = session.LastReport.ReportedAt.Format(time.RFC3339)
	return nil
}

// roleReporterLocked checks the current program. A worker whose managed
// binding retired can also claim reporting without a launch ID from its
// one live user-owned terminal. The caller holds the project state lock.
func (s *Server) roleReporterLocked(role teamRole, program, terminal string) (managedAgentSession, bool) {
	session := s.state.sessions[role.Handle]
	if session.Program == program {
		return session, true
	}
	if program != "" || session.Terminal == "" || !session.Retired ||
		!s.team.observed.userOwnsReportTerminal(role, terminal) {
		return session, false
	}
	session.Program = ""
	session.Terminal = ""
	if role.Role == "skeptic" {
		session.Terminal, session.ReviewerOutcome = terminal, ""
	}
	session.LastReport = session.LastReport.retired()
	return session, true
}

// saveReportingSessionLocked persists a report or ownership change. A new
// reporter clears the previous program's activity even if the file was
// replaced before a write error. The caller holds the project state lock.
func (s *Server) saveReportingSessionLocked(role teamRole, session managedAgentSession) error {
	previous := s.state.sessions[role.Handle].Program
	err := s.state.saveManagedSessionLocked(role.Handle, session)
	if s.state.sessions[role.Handle].Program != previous {
		s.team.observed.clearWorkerActivity(role)
	}
	return err
}

// EnsureTeam is the existing management view of saved team metadata. It
// performs no preparation; the guide attaches and users start workers explicitly.
func (s *Server) EnsureTeam(ctx context.Context) (*genproject.ProjectTeam, error) {
	if err := managementOnly(ctx, "ensure_team"); err != nil {
		return nil, err
	}
	team, err := s.ReadTeam(ctx)
	if err != nil {
		return nil, err
	}
	roles := make([]*genproject.ProjectTeamRole, 0, len(team.Roles))
	for _, role := range team.Roles {
		roles = append(roles, &genproject.ProjectTeamRole{
			Role:        role.Role,
			ServiceKey:  cloneChoiceOption(role.ServiceKey),
			Handle:      role.Handle,
			HasTerminal: role.HasTerminal,
			Running:     role.Availability == "running" || role.Availability == "connected",
		})
	}
	return &genproject.ProjectTeam{Team: team.Team, Roles: roles, Step: workersStep}, nil
}

// RegisterBuildRoles saves the accepted build's worker roles and folders.
// A replacement suite names the current target to add a Tester while keeping
// its Builders. Registration starts no terminal, so worker launch can retry.
func (s *Server) RegisterBuildRoles(ctx context.Context, folders controlplane.BuildFolders) error {
	ctx, span := otel.Tracer("highbay/project").Start(ctx, "highbay.project.register_build_roles")
	defer span.End()
	type plannedBuilder struct {
		slot   int
		record agentRecord
	}
	var (
		builders   []plannedBuilder
		testWriter *agentRecord
		testTarget *genhighbay.BuildTargetID
	)
	switch value := folders.(type) {
	case controlplane.SliceBuilders:
		if len(value.Builders) == 0 || len(value.Builders) > testwriter.MaxParallelBuilders {
			err := errors.New("slice build registration requires between 1 and 4 builder slots")
			span.RecordError(err)
			span.SetStatus(codes.Error, "invalid build role folders")
			return err
		}
		seenSlots := map[int]bool{}
		seenFolders := map[string]bool{}
		for _, slot := range value.Builders {
			validSlot := slot.Slot == 0 && len(value.Builders) == 1 ||
				slot.Slot >= 1 && slot.Slot <= testwriter.MaxParallelBuilders
			if !validSlot || slot.ServiceKey == "" || seenSlots[slot.Slot] || seenFolders[slot.Folder] {
				err := errors.New("slice build registration requires unique builder slots, folders, and service keys")
				span.RecordError(err)
				span.SetStatus(codes.Error, "invalid build role folders")
				return err
			}
			seenSlots[slot.Slot] = true
			seenFolders[slot.Folder] = true
			builders = append(builders, plannedBuilder{
				slot:   slot.Slot,
				record: agentRecord{Role: "builder", Folder: slot.Folder, ServiceKey: slot.ServiceKey},
			})
		}
		if value.TestWriterFolder != "" {
			testWriter = &agentRecord{Role: "test_writer", Folder: value.TestWriterFolder}
		}
	case controlplane.TestWriterOnly:
		testWriter = &agentRecord{Role: "test_writer", Folder: value.TestWriterFolder}
	case controlplane.TestWriterForTarget:
		testTarget = &value.TargetID
		testWriter = &agentRecord{Role: "test_writer", Folder: value.TestWriterFolder}
	default:
		err := errors.New("build registration requires worker working folders")
		span.RecordError(err)
		span.SetStatus(codes.Error, "invalid build role folders")
		return err
	}
	workerCount := len(builders)
	if testWriter != nil {
		workerCount++
	}
	span.SetAttributes(attribute.Int("team.worker_roles", workerCount))
	// Validate the complete constructed input before changing the registry.
	for _, b := range builders {
		if err := validateAgent(builderSlotHandle(b.slot, s.state.Record.ID), b.record); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "invalid build role folders")
			return err
		}
	}
	if testWriter != nil {
		if err := validateAgent(teamName("test_writer", s.state.Record.ID), *testWriter); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, "invalid build role folders")
			return err
		}
	}
	s.team.Lock()
	defer s.team.Unlock()
	if testTarget != nil {
		assignments, err := s.readAssignments(ctx)
		if err != nil {
			return stateUnavailable(ctx, "assignments", err)
		}
		if assignments.Target == nil || assignments.Target.ID != *testTarget ||
			assignments.Merged || assignments.Dropped {
			return &genhighbay.BuildTargetChanged{
				Name: "target_changed", Message: "The build changed before the Tester was registered.",
				Target: assignments.Target,
			}
		}
		return s.setBuildTestWriter(ctx, testWriter)
	}
	existingBuilders := s.countSavedRole("builder")
	keptBuilders := make(map[string]bool, len(builders))
	if len(builders) > 1 || len(builders) == 1 && builders[0].slot > 0 || existingBuilders > 1 {
		// Prune stale builder slot handles before registering so Record.Agents
		// never transiently exceeds MaxParallelBuilders or mixes slot-0 and slot-k handles.
		targetHandles := make(map[string]bool, len(builders))
		for _, b := range builders {
			targetHandles[builderSlotHandle(b.slot, s.state.Record.ID)] = true
		}
		if err := s.removeBuildersExcept(targetHandles); err != nil {
			return teamUnavailable(ctx, "remove_builders", "project_state")
		}
		existingBuilders = s.countSavedRole("builder")
	}
	for _, b := range builders {
		handle := builderSlotHandle(b.slot, s.state.Record.ID)
		matchSingle := len(builders) == 1 && b.slot == 0 && existingBuilders <= 1
		savedHandle, err := s.registerSlotAgent(handle, matchSingle, b.record)
		if err != nil {
			return teamUnavailable(ctx, "register_role", "project_state")
		}
		keptBuilders[savedHandle] = true
	}
	if err := s.removeBuildersExcept(keptBuilders); err != nil {
		return teamUnavailable(ctx, "remove_builders", "project_state")
	}
	return s.setBuildTestWriter(ctx, testWriter)
}

// setBuildTestWriter updates the Tester credential under the team operation
// lock. The caller has validated the folder and selected its build target.
func (s *Server) setBuildTestWriter(ctx context.Context, testWriter *agentRecord) error {
	if testWriter != nil {
		if _, err := s.registerAgent(teamName("test_writer", s.state.Record.ID), *testWriter); err != nil {
			return teamUnavailable(ctx, "register_role", "project_state")
		}
	} else {
		if err := s.removeTestWriter(); err != nil {
			return teamUnavailable(ctx, "remove_test_writer", "project_state")
		}
	}
	return nil
}

// activeTeamState describes the states that establish a running agent.
func activeTeamState(state string) bool {
	switch state {
	case "starting", "needs_you", "working", "waiting":
		return true
	}
	return false
}

// guideRole selects the registered guide.
func guideRole(roles []teamRole) (teamRole, bool) {
	for _, role := range roles {
		if role.Role == "guide" {
			return role, true
		}
	}
	return teamRole{}, false
}

// skepticRole selects the registered skeptic.
func skepticRole(roles []teamRole) (teamRole, bool) {
	for _, role := range roles {
		if role.Role == "skeptic" {
			return role, true
		}
	}
	return teamRole{}, false
}

// userTeamError sanitizes a team failure before the control plane chooses its
// user-facing transport. A typed team failure becomes the page's step for its
// cause and stays its error's cause, so a build start can give its own step
// for the same cause. A client-policy refusal passes through for the control
// plane to phrase.
func userTeamError(err error) error {
	var policy *controlplane.TeamPolicyRefusal
	if errors.As(err, &policy) {
		return err
	}
	var unavailable *genproject.TeamUnavailable
	if !errors.As(err, &unavailable) {
		return genhighbay.MakeTeamUnavailable(errors.New("project team could not be prepared; try again"))
	}
	// Wrapping only the typed failure keeps any peer text around it out. A
	// project_state failure from this server's own state carries its repair.
	failure := genhighbay.MakeTeamUnavailable(unavailable)
	failure.Message = userTeamStep(unavailable.Cause)
	var state *teamStateUnavailable
	if errors.As(err, &state) {
		failure.Message = state.repair
	}
	return failure
}

// userTeamStep gives the page's fixed sentence for one team failure cause. A
// project_state failure from this server's own state replaces it with a repair
// naming the affected path (stateRepair); this sentence covers the rest.
func userTeamStep(cause string) string {
	switch cause {
	case "stopping":
		return "the project server is stopping; run highbay in the project folder, or ask your coding agent to open Highbay views, which starts it again and opens a fresh page, then try again there"
	case "chorus":
		return "Highbay could not connect to Chorus. Run highbay up, then try again."
	case "hc":
		return "Highbay could not start or control an agent terminal. Run highbay up, then try again."
	case "project_state":
		return "this project's private state could not be read or written; try again, and if it keeps failing, restore this project's Highbay state from a backup"
	case "role_folder":
		return "a team role's working folder could not be read; make sure this account can open the project folder and its build working folders, then start the agents again"
	}
	return "project team could not be prepared; try again"
}

// countRole counts how many registered entries in roles have roleName.
func countRole(roles []teamRole, roleName string) int {
	n := 0
	for _, r := range roles {
		if r.Role == roleName {
			n++
		}
	}
	return n
}

// currentTeam copies the saved record and its roles while concurrent
// authentication and preference operations may be active. The team name is
// the saved one, or the one the project will save at its first team start.
func (s *Server) currentTeam() (Record, []teamRole) {
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	record := s.state.Record
	if record.Team == "" {
		record.Team = teamName(filepath.Base(record.Directory), record.ID)
	}
	roles := registeredTeamRoles(record.Agents)
	for i, role := range roles {
		session := s.state.sessions[role.Handle]
		roles[i].ManagedStopped = session.Retired
		switch role.Role {
		case "guide":
			roles[i].ManagedTerminal = s.state.managedTerminalLocked(role.Handle, record.Agents[role.Handle])
		case "skeptic":
			roles[i].ManagedTerminal = s.state.managedTerminalLocked(role.Handle, record.Agents[role.Handle])
			if session.Retired {
				roles[i].ReleasedReviewerTerminal = session.Terminal
			}
			roles[i].ManagedStopped = session.ReviewerOutcome == reviewerEnded
			roles[i].FirstReviewerStartRefused = session.ReviewerOutcome == reviewerFirstStartRefused
		}
		roles[i].LastReport = session.LastReport
	}
	return record, roles
}

// saveTeamName saves the project's Chorus team name the first time the team
// is used, so it stays the same if the project folder is later renamed.
func (s *Server) saveTeamName(ctx context.Context, team string) error {
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	if s.state.Record.Team == team {
		return nil
	}
	before := s.state.Record.Team
	s.state.Record.Team = team
	if err := s.state.save(); err != nil {
		if !fileReplaced(err) {
			s.state.Record.Team = before
		}
		return stateUnavailable(ctx, "save_team", s.recordWriteFailure(err))
	}
	return nil
}

// teamResult reports the registered roles as the latest observation has them,
// with step as the user's next action.
func (s *Server) teamResult(record Record, roles []teamRole, step string) *genhighbay.ProjectTeam {
	result := &genhighbay.ProjectTeam{Team: record.Team, Step: step, Roles: make([]*genhighbay.ProjectTeamRole, 0, len(roles))}
	now := s.now()
	for _, role := range roles {
		state := s.team.observed.roleState(now, role, s.team.dependencies.Shell)
		result.Roles = append(result.Roles, &genhighbay.ProjectTeamRole{
			Role:        role.Role,
			ServiceKey:  cloneChoiceOption(state.ServiceKey),
			Handle:      role.Handle,
			HasTerminal: state.HasTerminal,
			Running:     state.Availability == "running" || state.Availability == "connected",
		})
	}
	return result
}

// resolveBuilderForService selects the registered Builder worker currently
// assigned to serviceKey. When a live assignment reader is bound, its
// WorkerSlices map is authoritative (empty or error fails closed so stale
// assignments never authorize terminal or restart actions). Only when no live
// assignment reader is configured does it fall back to observed or initial
// persisted role bindings.
func (s *Server) resolveBuilderForService(ctx context.Context, roles []teamRole, serviceKey string) (teamRole, bool) {
	if serviceKey == "" {
		return teamRole{}, false
	}
	if reader := s.team.assignments.Load(); reader != nil && *reader != nil {
		assignments, err := (*reader)(ctx)
		if err != nil {
			return teamRole{}, false
		}
		for _, role := range roles {
			if role.Role == "builder" && assignments.WorkerSlices[role.Handle] == serviceKey {
				role.ServiceKey = serviceKey
				return role, true
			}
		}
		return teamRole{}, false
	}
	if slices, known := s.team.observed.workerSlices(); known {
		for _, role := range roles {
			if role.Role == "builder" && slices[role.Handle] == serviceKey {
				role.ServiceKey = serviceKey
				return role, true
			}
		}
		return teamRole{}, false
	}
	for _, role := range roles {
		if role.Role == "builder" && role.ServiceKey == serviceKey {
			return role, true
		}
	}
	return teamRole{}, false
}

// countSavedRole counts persisted entries of roleName in s.state.Record.Agents.
func (s *Server) countSavedRole(roleName string) int {
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	n := 0
	for _, agent := range s.state.Record.Agents {
		if agent.Role == roleName {
			n++
		}
	}
	return n
}

// removeBuildersExcept revokes and removes any persisted builder handles not in keep.
// The team operation lock serializes this update with starting agents.
func (s *Server) removeBuildersExcept(keep map[string]bool) error {
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	for handle, agent := range s.state.Record.Agents {
		if agent.Role != "builder" || keep[handle] {
			continue
		}
		if err := s.retireAgentLocked(handle); err != nil {
			return err
		}
	}
	return nil
}

// conversationVersion combines Chorus's view Etag with the project's saved
// person questions so asking, answering, dismissing, or withdrawing one
// prompts open browser tabs to refresh even when no Chorus post occurred.
// The caller passes a private copy cloned under the state lock; this
// function sorts it in place.
func conversationVersion(etag string, questions []personQuestion) *string {
	if etag == "" && len(questions) == 0 {
		return nil
	}
	if len(questions) == 0 {
		return new(etag)
	}
	sorted := questions
	slices.SortFunc(sorted, func(a, b personQuestion) int {
		return cmp.Compare(a.ID, b.ID)
	})
	buf := make([]byte, 0, len(etag)+len(sorted)*48)
	buf = append(buf, etag...)
	buf = append(buf, 0)
	for _, item := range sorted {
		buf = append(buf, item.ID...)
		buf = append(buf, 0)
		buf = append(buf, item.State...)
		buf = append(buf, 0)
		buf = strconv.AppendInt(buf, int64(item.Seq), 10)
		buf = append(buf, '\n')
	}
	sum := sha256.Sum256(buf)
	digest := hex.EncodeToString(sum[:])[:16]
	if etag == "" {
		return new("d:" + digest)
	}
	return new(etag + ":d:" + digest)
}

// removeTestWriter revokes an unused test writer before withdrawing its saved role.
// The operation lock serializes this exact-role update with starting agents.
func (s *Server) removeTestWriter() error {
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	for handle, agent := range s.state.Record.Agents {
		if agent.Role != "test_writer" {
			continue
		}
		return s.retireAgentLocked(handle)
	}
	return nil
}
