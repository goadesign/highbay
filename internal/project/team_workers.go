// This file starts and stops the team's coding agents in herdr-core
// terminals: the guide and a build's workers.
package project

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/agentstate"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// labelAssignedChorusIdentity tells Chorus to require the role's assigned
// swarm and handle on claims from the terminal.
const labelAssignedChorusIdentity = "chorus.assigned-identity"

// StartAgents starts the agents that are missing: the guide when the caller
// names a choice for it, and each worker role that has work on the open
// build. It never replaces a running agent: a guide choice for a running
// guide is refused, and a running worker is left alone. The control plane
// authorizes the user once. A disconnected request can repeat the operation.
func (s *Server) StartAgents(ctx context.Context, requested map[string]*genhighbay.RoleAgentChoice) (*genhighbay.ProjectTeam, error) {
	return s.startAgents(ctx, requested, "")
}

// StartBuildWorkers starts missing assigned workers for the observed target.
// The comparison occurs in the same serialized operation as role selection.
func (s *Server) StartBuildWorkers(ctx context.Context, targetID genhighbay.BuildTargetID) error {
	_, err := s.startAgents(ctx, nil, targetID)
	if err == nil {
		s.team.Lock()
		signalChange(s.team.wakeAssignments)
		s.team.Unlock()
	}
	return err
}

// AssignmentNotified reports the observation recorded when Chorus accepted
// the exact assignment notice.
func (s *Server) AssignmentNotified(owed controlplane.AssignmentGeneration) bool {
	return s.team.observed.notifiedOf(owed)
}

// startAgents selects roles from the saved assignments reported by Highbay.
// A request for a specific target must still match that observation.
func (s *Server) startAgents(
	ctx context.Context, requested map[string]*genhighbay.RoleAgentChoice, targetID genhighbay.BuildTargetID,
) (*genhighbay.ProjectTeam, error) {
	ctx, cancel := s.acceptedTeamContext(ctx)
	defer cancel()
	ctx, span := otel.Tracer("highbay/project").Start(ctx, "highbay.project.start_agents")
	defer span.End()
	s.team.Lock()
	defer s.team.Unlock()
	if s.team.closed || ctx.Err() != nil {
		return nil, userTeamError(teamUnavailable(ctx, "lifetime", "stopping"))
	}
	record, roles := s.currentTeam()
	assignments, err := s.readAssignments(ctx)
	if err != nil {
		return nil, userTeamError(stateUnavailable(ctx, "assignments", err))
	}
	if targetID != "" {
		current := assignments.Target
		if assignments.Merged || assignments.Dropped {
			current = nil
		}
		if current == nil || current.ID != targetID {
			return nil, &genhighbay.BuildTargetChanged{
				Name: "target_changed", Message: "Review the current build before starting its workers.", Target: current,
			}
		}
		if !assignments.TargetReady || assignments.Paused {
			return nil, genhighbay.MakeConflict(errors.New("Resume the build or finish setup before starting its workers."))
		}
	}
	var wanted []teamRole
	choice, explicitGuide := requested["guide"]
	if explicitGuide {
		if choice == nil {
			return nil, invalidWorkerChoice()
		}
		wanted = append(wanted, s.guide(record, roles))
	}
	if skepticChoice, explicitSkeptic := requested["skeptic"]; explicitSkeptic {
		if skepticChoice == nil {
			return nil, invalidWorkerChoice()
		}
		wanted = append(wanted, s.skeptic(record, roles))
	}
	if assignments.BuildIdentity != nil && !assignments.Merged && !assignments.Dropped {
		for _, role := range roles {
			if workerRole(role.Role) && assignments.HasWorkForWorker(role.Role, role.Handle) {
				wanted = append(wanted, role)
			}
		}
	}
	choices, err := s.resolveChoices(ctx, wanted, requested)
	if err != nil {
		return nil, err
	}
	if len(wanted) == 0 {
		if assignments.BuildIdentity != nil && !assignments.Merged && !assignments.Dropped &&
			s.team.observed.hasUnregisteredManagedWorkers(roles) {
			if client, dialErr := s.team.terminals.client(ctx, s.team.dependencies.DialTerminals); dialErr == nil {
				if pruneErr := s.pruneStaleWorkerTerminals(ctx, client, roles); pruneErr != nil {
					return nil, userTeamError(teamUnavailable(ctx, "stop_role", "hc"))
				}
			}
		}
		return s.teamResult(record, roles, "No build workers need work."), nil
	}
	if err := s.startRoles(ctx, record, roles, wanted, choices, requested, explicitGuide); err != nil {
		return nil, err
	}
	record, roles = s.currentTeam()
	return s.teamResult(record, roles, "The agents are starting. Follow them on the Highbay page."), nil
}

// EnsureSkeptic serializes checking a saved review, making a Skeptic available,
// and recording the outcome. The control plane can decline to call start if
// the report arrived or the proposal changed while the request was waiting.
func (s *Server) EnsureSkeptic(
	ctx context.Context, review func(ctx context.Context, start func() error) error,
) error {
	ctx, cancel := s.acceptedTeamContext(ctx)
	defer cancel()
	ctx, span := otel.Tracer("highbay/project").Start(ctx, "highbay.project.ensure_skeptic")
	defer span.End()
	s.team.Lock()
	defer s.team.Unlock()
	if s.team.closed || ctx.Err() != nil {
		return userTeamError(teamUnavailable(ctx, "lifetime", "stopping"))
	}
	return review(ctx, func() error {
		record, roles := s.currentTeam()
		target := s.skeptic(record, roles)
		if _, _, err := s.startDesignRole(ctx, record, roles, target, nil, nil); err != nil {
			return err
		}
		if s.team.wakeAssignments != nil {
			signalChange(s.team.wakeAssignments)
		}
		return nil
	})
}

// StopWorkers ends managed terminals for the exact paused, merged, or dropped
// build. Pausing keeps the assignments and permits resuming the same build.
func (s *Server) StopWorkers(ctx context.Context, build controlplane.BuildIdentity) error {
	ctx, cancel := s.acceptedTeamContext(ctx)
	defer cancel()
	ctx, span := otel.Tracer("highbay/project").Start(ctx, "highbay.project.stop_workers")
	defer span.End()
	s.team.Lock()
	defer s.team.Unlock()
	if s.team.closed || sameBuild(s.team.lastStopped, build) {
		return nil
	}
	assignments, err := s.readAssignments(ctx)
	if err != nil {
		return stateUnavailable(ctx, "assignments", err)
	}
	current := assignments.BuildIdentity
	if current == nil || !sameBuild(*current, build) {
		return nil
	}
	finished := assignments.Merged || assignments.Dropped
	if !assignments.Paused && (!finished || assignments.BuilderHasWork || assignments.TestWriterHasWork) {
		return nil
	}
	client, err := s.team.terminals.client(ctx, s.team.dependencies.DialTerminals)
	if err != nil {
		return teamUnavailable(ctx, "dial_terminals", "hc")
	}
	for _, role := range []string{"builder", "test_writer"} {
		if err := s.removeManagedRoleTerminals(ctx, client, role); err != nil {
			return teamUnavailable(ctx, "stop_workers", "hc")
		}
	}
	if finished {
		s.team.lastStopped = build
	}
	return nil
}

// StartRole starts only the selected role. It reads terminal state and any
// worker assignment under the same operation lock used by other starts and
// refuses an already running or externally attached session.
func (s *Server) StartRole(ctx context.Context, p *genhighbay.StartTeamRolePayload) error {
	ctx, cancel := s.acceptedTeamContext(ctx)
	defer cancel()
	ctx, span := otel.Tracer("highbay/project").Start(ctx, "highbay.project.start_role")
	defer span.End()
	span.SetAttributes(attribute.String("team.role", p.Role))
	s.team.Lock()
	defer s.team.Unlock()
	if s.team.closed || ctx.Err() != nil {
		return userTeamError(teamUnavailable(ctx, "lifetime", "stopping"))
	}
	if (p.Role == "builder") != (p.ServiceKey != nil) {
		return genhighbay.MakeUnprocessable(errors.New("choose a service for a Builder, or a role without a service"))
	}
	record, roles := s.currentTeam()
	target, err := s.startableRole(ctx, record, roles, p.Role, p.ServiceKey)
	if err != nil {
		return err
	}
	client, err := s.team.terminals.client(ctx, s.team.dependencies.DialTerminals)
	if err != nil {
		return userTeamError(teamUnavailable(ctx, "dial_terminals", "hc"))
	}
	terminals, err := s.listWorkerTerminals(ctx, client, target)
	if err != nil {
		return userTeamError(teamUnavailable(ctx, "list_terminals", "hc"))
	}
	availability, err := s.liveRoleAvailability(ctx, client, target, terminals)
	if err != nil {
		return err
	}
	switch agentstate.StartRefusal(agentstate.LaunchFacts{Role: target.Role, Availability: availability, HasAssignment: true}) {
	case "":
	case "already_running", "attached_session":
		return genhighbay.MakeConflict(&occupiedRoleStart{availability: availability})
	default:
		return userTeamError(teamUnavailable(ctx, "list_terminals", "hc"))
	}
	requested := map[string]*genhighbay.RoleAgentChoice{}
	if p.Choice != nil {
		requested[target.Role] = p.Choice
	}
	wanted := []teamRole{target}
	choices, err := s.resolveChoices(ctx, wanted, requested)
	if err != nil {
		return launchOptionsRefusal(err)
	}
	env, err := s.team.dependencies.AgentEnv(ctx, s.state)
	if err != nil {
		return userTeamError(stateUnavailable(ctx, "agent_environment", err))
	}
	if err := s.prepareWorkerTrust(ctx, record, wanted, choices, true); err != nil {
		return err
	}
	err = s.startRole(ctx, client, record, target, choices[target.Role], p.Choice, env)
	var occupied *occupiedRoleStart
	if errors.As(err, &occupied) {
		return genhighbay.MakeConflict(occupied)
	}
	return confirmedRoleLaunchRefusal(err)
}

// RestartRole ends only the live managed terminals the owner authorized for
// this role. It launches one replacement or keeps an unlisted session. If
// several unlisted terminals remain, the owner must review the current set.
// Attached sessions and workers absent from the team are refused unchanged.
func (s *Server) RestartRole(ctx context.Context, p *genhighbay.RestartTeamRolePayload) (*genhighbay.RestartTeamRoleResult, error) {
	ctx, cancel := s.acceptedTeamContext(ctx)
	defer cancel()
	ctx, span := otel.Tracer("highbay/project").Start(ctx, "highbay.project.restart_role")
	defer span.End()
	role := p.Role
	span.SetAttributes(attribute.String("team.role", role))
	s.team.Lock()
	defer s.team.Unlock()
	if s.team.closed || ctx.Err() != nil {
		return nil, userTeamError(teamUnavailable(ctx, "lifetime", "stopping"))
	}
	record, roles := s.currentTeam()
	var target teamRole
	switch {
	case p.ServiceKey != nil:
		if role != "builder" {
			return nil, genhighbay.MakeRoleNotRunning(errors.New("service_key targets only a builder worker"))
		}
		span.SetAttributes(attribute.String("team.service_key", *p.ServiceKey))
		resolved, found := s.resolveBuilderForService(ctx, roles, *p.ServiceKey)
		if !found {
			return nil, genhighbay.MakeRoleNotRunning(errors.New("that service-scoped builder role is not part of this project's team yet; it joins when a multi-service build starts"))
		}
		target = resolved
	case role == "guide":
		target = s.guide(record, roles)
	case role == "skeptic":
		target = s.skeptic(record, roles)
	default:
		if role == "builder" && countRole(roles, "builder") > 1 {
			return nil, genhighbay.MakeUnprocessable(errors.New("multiple service-scoped builders are registered; specify service_key to restart one"))
		}
		if at := slices.IndexFunc(roles, func(registered teamRole) bool { return registered.Role == role }); at >= 0 {
			target = roles[at]
		} else {
			return nil, genhighbay.MakeRoleNotRunning(errors.New("that role is not part of this project's team yet; it joins when a build starts"))
		}
	}
	if target.Handle != p.AgentHandle {
		return nil, genhighbay.MakeConflict(errors.New("the selected agent changed; read the team before restarting"))
	}
	return s.restartTargetLocked(ctx, record, target, p)
}

// Close ends the connection to herdr-core and refuses further team work. The
// agents keep running in their terminals: they belong to the user's session
// with herdr-core, not to this server process.
func (s *Server) Close() error {
	s.team.Lock()
	defer s.team.Unlock()
	s.team.closed = true
	return s.team.terminals.close()
}

// matchesWorkerTerminal identifies the role's terminal. A Skeptic requires its
// exact Chorus handle, and a labeled Builder must match its service slot.
func matchesWorkerTerminal(terminal hc.Terminal, role teamRole) bool {
	if terminal.Labels[labelRole] != role.Role {
		return false
	}
	if role.Role == "skeptic" && role.Handle != "" ||
		role.Role == string(controlplane.CallerTestRepair) || role.Role == string(controlplane.CallerLegacyCleanup) {
		return terminal.Labels["chorus.handle"] == role.Handle
	}
	if role.Role == "builder" && role.Handle != "" {
		handle := terminal.Labels["chorus.handle"]
		return handle == "" || handle == role.Handle
	}
	return true
}

// roleLabels are the labels that make a terminal stand for role: Highbay's
// own, which the supervisor follows, and Chorus's, which let Chorus keep the
// agent present and wake it at a turn boundary.
func roleLabels(record Record, role teamRole) map[string]string {
	return map[string]string{
		labelProject:     record.ID,
		labelRole:        role.Role,
		"chorus.project": record.Directory,
		"chorus.swarm":   record.Team,
		"chorus.role":    role.Role,
		"chorus.handle":  role.Handle,
	}
}

// clearedRoleLabels releases a terminal that no longer stands for role. Only
// a managed terminal loses its launch labels. An attached terminal can carry
// its own Chorus identity independently of Highbay.
func clearedRoleLabels(record Record, role teamRole, terminal hc.Terminal) map[string]string {
	labels := map[string]string{labelProject: "", labelRole: ""}
	managed := terminal.Labels[labelManaged] == "true"
	if managed {
		for _, key := range [...]string{
			labelManaged, labelLaunchClient, labelLaunchTask, labelLaunchModel,
			labelLaunchEffort, labelLaunchSkipPermissions,
		} {
			labels[key] = ""
		}
	}
	if terminal.Labels["chorus.swarm"] == record.Team && terminal.Labels["chorus.handle"] == role.Handle &&
		(managed || terminal.Labels[labelAssignedChorusIdentity] != "true") {
		labels["chorus.project"] = ""
		labels["chorus.swarm"] = ""
		labels["chorus.role"] = ""
		labels["chorus.handle"] = ""
		if managed {
			labels[labelAssignedChorusIdentity] = ""
		}
	}
	return labels
}

// guideAlreadyRunning preserves the running guide session.
func guideAlreadyRunning() error {
	return genhighbay.MakeUnprocessable(errors.New("The Architect is already running."))
}

// sameBuild compares the saved change and timestamp, regardless of time location.
func sameBuild(a, b controlplane.BuildIdentity) bool {
	return a.ChangeID == b.ChangeID && a.StartedAt.Equal(b.StartedAt)
}

// ensurePrivateSkepticFolder creates <root>/skeptic-<id>/.highbay-skeptic with
// 0700 permissions and verifies both directories are private to this account.
func ensurePrivateSkepticFolder(folder string) error {
	parent := filepath.Dir(folder)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return &teamStateFailure{path: folder, dir: true, write: true, err: err}
	}
	if err := privateDirectory(parent); err != nil {
		return &teamStateFailure{path: parent, dir: true, err: err}
	}
	if err := privateDirectory(folder); err != nil {
		return &teamStateFailure{path: folder, dir: true, err: err}
	}
	return nil
}

// guide returns the registered guide, or the guide this project would
// register: its handle is derived from the project, and it works in the
// project folder.
func (s *Server) guide(record Record, roles []teamRole) teamRole {
	if guide, found := guideRole(roles); found {
		return guide
	}
	return teamRole{Role: "guide", Handle: teamName("guide", record.ID), Folder: record.Directory}
}

// skeptic returns the registered skeptic, or the read-only skeptic this project
// would register in its private skeptic-<id>/.highbay-skeptic folder outside
// the Git workspace.
func (s *Server) skeptic(record Record, roles []teamRole) teamRole {
	if skeptic, found := skepticRole(roles); found {
		skeptic.Folder = s.state.SkepticDir()
		return skeptic
	}
	return teamRole{Role: "skeptic", Handle: teamName("skeptic", record.ID), Folder: s.state.SkepticDir()}
}

// restartTargetLocked checks the fresh terminal inventory and caller's list
// before it ends a session or resolves a model. The team lock covers launch.
func (s *Server) restartTargetLocked(
	ctx context.Context, record Record, target teamRole, p *genhighbay.RestartTeamRolePayload,
) (*genhighbay.RestartTeamRoleResult, error) {
	client, err := s.team.terminals.client(ctx, s.team.dependencies.DialTerminals)
	if err != nil {
		return nil, userTeamError(teamUnavailable(ctx, "dial_terminals", "hc"))
	}
	terminals, err := s.listWorkerTerminals(ctx, client, target)
	if err != nil {
		return nil, userTeamError(teamUnavailable(ctx, "list_terminals", "hc"))
	}
	availability, err := s.liveRoleAvailability(ctx, client, target, terminals)
	if err != nil {
		return nil, err
	}
	switch agentstate.RestartRefusal(agentstate.LaunchFacts{Role: target.Role, Availability: availability}) {
	case "":
	case "attached_session":
		return nil, genhighbay.MakeRoleNotRunning(errors.New("that role runs in a session Highbay did not start; restart it there"))
	default:
		return nil, userTeamError(teamUnavailable(ctx, "list_terminals", "hc"))
	}
	var ending, finished, stopped []hc.Terminal
	var unlisted int
	for _, terminal := range terminals {
		switch {
		case terminal.State == hc.StateFinished && terminal.Labels[labelManaged] == "true":
			finished = append(finished, terminal)
		case !hc.RoleRunning(terminal, s.team.dependencies.Shell):
			if target.Role == "skeptic" && terminal.State == hc.StateLive {
				return nil, reviewerConnectionConflict()
			}
			if target.Role != "skeptic" {
				stopped = append(stopped, terminal)
			}
		case slices.Contains(p.ManagedTerminalIDs, terminal.Address):
			ending = append(ending, terminal)
		default:
			unlisted++
		}
	}
	if unlisted > 1 {
		return nil, genhighbay.MakeConflict(errors.New("More than one terminal is running for this role. Review the current state and choose Restart again to replace them."))
	}
	if unlisted == 1 {
		if err := s.endRestartTerminals(ctx, client, ending); err != nil {
			return nil, err
		}
		if err := s.releaseStoppedRoleBindings(ctx, client, record, target, stopped); err != nil {
			return nil, err
		}
		return &genhighbay.RestartTeamRoleResult{Outcome: "kept_running"}, nil
	}
	return s.launchRestartedRole(ctx, client, record, target, agentModelChoice(p.Choice), append(ending, finished...), stopped)
}

// launchRestartedRole validates the new launch before ending the authorized
// sessions. Only a successful launch writes the optional model preference.
func (s *Server) launchRestartedRole(
	ctx context.Context, client TeamTerminals, record Record, target teamRole,
	model *genhighbay.RoleAgentChoice, ending, stopped []hc.Terminal,
) (*genhighbay.RestartTeamRoleResult, error) {
	launch, err := s.resolveRestartChoice(ctx, target, model)
	if err != nil {
		return nil, launchOptionsRefusal(err)
	}
	choices := map[string]roleLaunch{target.Role: launch}
	if err := s.prepareWorkerTrust(ctx, record, []teamRole{target}, choices, true); err != nil {
		return nil, err
	}
	task, err := s.firstRoleTask(ctx, target, launch.firstTask)
	if err != nil {
		return nil, err
	}
	launch.firstTask = &task
	choices[target.Role] = launch
	env, err := s.team.dependencies.AgentEnv(ctx, s.state)
	if err != nil {
		return nil, userTeamError(stateUnavailable(ctx, "agent_environment", err))
	}
	if err := s.checkRoleFolder(ctx, target); err != nil {
		return nil, err
	}
	if err := s.endRestartTerminals(ctx, client, ending); err != nil {
		return nil, err
	}
	if err := s.prepareWorkerTrust(ctx, record, []teamRole{target}, choices, true); err != nil {
		return nil, err
	}
	if err := s.releaseStoppedRoleBindings(ctx, client, record, target, stopped); err != nil {
		return nil, err
	}
	if err := s.saveRoleLaunch(ctx, record, target, nil); err != nil {
		return nil, err
	}
	if err := s.runRole(ctx, client, record, target, launch, env); err != nil {
		return nil, confirmedRoleLaunchRefusal(err)
	}
	if model != nil {
		if err := s.saveAgentModels(ctx, map[string]*genhighbay.RoleAgentChoice{target.Role: model}); err != nil {
			return nil, err
		}
	}
	return &genhighbay.RestartTeamRoleResult{Outcome: "launched"}, nil
}

// endRestartTerminals uses the exact addresses selected from the fresh read.
func (s *Server) endRestartTerminals(ctx context.Context, client TeamTerminals, terminals []hc.Terminal) error {
	for _, terminal := range terminals {
		if err := s.removeTerminal(ctx, client, terminal); err != nil {
			return userTeamError(teamUnavailable(ctx, "stop_role", "hc"))
		}
	}
	return nil
}

// launchOptionsRefusal marks an unavailable prelaunch read as a definite
// refusal. Terminal failures later in the operation can leave its outcome unknown.
func launchOptionsRefusal(err error) error {
	var result interface{ GoaErrorName() string }
	if errors.As(err, &result) && result.GoaErrorName() == "team_unavailable" {
		return genhighbay.MakeUnavailable(err)
	}
	return err
}

// confirmedRoleLaunchRefusal tells a caller that Core refused to start the
// requested terminal. Other failures can leave a replacement running.
func confirmedRoleLaunchRefusal(err error) error {
	var refused *roleLaunchRefusal
	if errors.As(err, &refused) {
		return genhighbay.MakeUnavailable(refused)
	}
	return err
}

// startRoles starts a terminal for each wanted role that has no running
// agent. choices names the coding agent and launch switches for each wanted
// role. With refuseRunningGuide, a running guide is an error instead of being
// left alone. The team lock is held.
func (s *Server) startRoles(
	ctx context.Context, record Record, allRoles, wanted []teamRole,
	choices map[string]roleLaunch, requested map[string]*genhighbay.RoleAgentChoice,
	refuseRunningGuide bool,
) error {
	client, err := s.team.terminals.client(ctx, s.team.dependencies.DialTerminals)
	if err != nil {
		return userTeamError(teamUnavailable(ctx, "dial_terminals", "hc"))
	}
	if err := s.pruneStaleWorkerTerminals(ctx, client, allRoles); err != nil {
		return userTeamError(teamUnavailable(ctx, "stop_role", "hc"))
	}
	var missing []teamRole
	for _, role := range wanted {
		terminals, err := s.listWorkerTerminals(ctx, client, role)
		if err != nil {
			return userTeamError(teamUnavailable(ctx, "list_terminals", "hc"))
		}
		availability, err := s.liveRoleAvailability(ctx, client, role, terminals)
		if err != nil {
			return err
		}
		available := availability != "stopped"
		switch {
		case available && role.Role == "guide" && refuseRunningGuide:
			return guideAlreadyRunning()
		case !available:
			missing = append(missing, role)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	env, err := s.team.dependencies.AgentEnv(ctx, s.state)
	if err != nil {
		return userTeamError(stateUnavailable(ctx, "agent_environment", err))
	}
	if err := s.prepareWorkerTrust(ctx, record, missing, choices, true); err != nil {
		return err
	}
	for _, role := range missing {
		err := s.startRole(ctx, client, record, role, choices[role.Role], requested[role.Role], env)
		var occupied *occupiedRoleStart
		if errors.As(err, &occupied) {
			if role.Role == "guide" && refuseRunningGuide {
				return guideAlreadyRunning()
			}
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// startableRole resolves a design role or a worker with the named current
// assignment. It uses the assignment owner's read for the service binding.
func (s *Server) startableRole(
	ctx context.Context, record Record, roles []teamRole, role string, serviceKey *string,
) (teamRole, error) {
	if role == "guide" {
		return s.guide(record, roles), nil
	}
	assignments, err := s.readAssignments(ctx)
	if err != nil {
		return teamRole{}, userTeamError(stateUnavailable(ctx, "assignments", err))
	}
	if role == "skeptic" && assignments.SkepticHasWork {
		return s.skeptic(record, roles), nil
	}
	if role == "skeptic" && len(assignments.UnresolvedSkeptic) > 0 {
		return teamRole{}, userTeamError(stateUnavailable(ctx, "assignments", errAssignmentsUnavailable))
	}
	if assignments.BuildIdentity != nil && !assignments.Merged && !assignments.Dropped {
		for _, current := range roles {
			if current.Role != role || !assignments.HasWorkForWorker(role, current.Handle) {
				continue
			}
			if serviceKey != nil && assignments.WorkerSlices[current.Handle] != *serviceKey {
				continue
			}
			return current, nil
		}
	}
	return teamRole{}, genhighbay.MakeConflict(errors.New("this agent no longer has the selected build assignment"))
}

// checkRoleFolder verifies the terminal's working directory before launch.
func (s *Server) checkRoleFolder(ctx context.Context, role teamRole) error {
	if role.Role == "skeptic" {
		if err := ensurePrivateSkepticFolder(role.Folder); err != nil {
			return userTeamError(stateUnavailable(ctx, "skeptic_folder", err))
		}
	}
	info, err := os.Stat(role.Folder)
	if err != nil || !filepath.IsAbs(role.Folder) || !info.IsDir() {
		return userTeamError(teamUnavailable(ctx, "role_folder", "role_folder"))
	}
	return nil
}

// forgetPreviousProgram ends what role's previous program was doing before
// Highbay starts a new program for it from client: its Highbay step, and its
// last report as current work. The report stays the stopped role's last
// report, and a coding session that attached earlier can no longer report.
// A start calls it before the new program holds a way to report. The new
// program is saved before the step is cleared, so a session that attached
// earlier can no longer publish a step once it is cleared. It returns the
// saved transition, which a launch Herdr Core refuses undoes.
func (s *Server) forgetPreviousProgram(role teamRole, choice *genhighbay.RoleAgentChoice) (programStart, error) {
	var unattendedProgram string
	if choice.Yolo {
		unattendedProgram = choice.Program
	}
	var start programStart
	var err error
	if role.Role == "skeptic" {
		start, err = s.reserveSkepticProgram(role, choice.Client, unattendedProgram)
	} else {
		start, err = s.state.startProgram(role.Handle, choice.Client, unattendedProgram)
	}
	if err != nil {
		return programStart{}, err
	}
	s.team.observed.clearWorkerActivity(role)
	return start, nil
}

// reserveSkepticProgram saves the role only after launch preparation. The
// credential and exact program become available to tool calls together under
// the state lock, including a call the new program makes before Core replies.
func (s *Server) reserveSkepticProgram(role teamRole, client, unattendedProgram string) (programStart, error) {
	agent := agentRecord{Role: role.Role, Folder: role.Folder}
	if err := validateAgent(role.Handle, agent); err != nil {
		return programStart{}, err
	}
	s.state.mu.Lock()
	defer s.state.mu.Unlock()
	_, registered := s.state.Record.Agents[role.Handle]
	if _, err := s.registerSlotAgentLocked(role.Handle, true, agent); err != nil {
		return programStart{}, err
	}
	start, err := s.state.startProgramLocked(role.Handle, client, unattendedProgram)
	start.firstSkeptic = !registered
	return start, err
}

// runRole starts a verified role in a new terminal. Callers own the previous
// terminal's lifetime and hold the team lock throughout.
func (s *Server) runRole(
	ctx context.Context, client TeamTerminals, record Record, role teamRole, launch roleLaunch,
	launchEnv map[string]string,
) (err error) {
	choice := launch.choice
	message := roleFirstMessage(role, record.Team)
	if launch.firstTask != nil && launch.firstTask.instruction != "" {
		message = launch.firstTask.instruction + "\n\n" + message
	}
	argv, err := s.team.dependencies.AgentCommand(choice, launch.launchArgs, message)
	if err != nil {
		return invalidWorkerChoice()
	}
	labels := roleLabels(record, role)
	labels[labelManaged] = "true"
	labels[labelAssignedChorusIdentity] = "true"
	labels[labelLaunchClient] = choice.Client
	if launch.firstTask != nil && launch.firstTask.key.Kind != "" {
		labels[labelLaunchTask] = launch.firstTask.key.String()
	}
	labels[labelLaunchSkipPermissions] = strconv.FormatBool(choice.Yolo)
	if choice.Model != nil {
		labels[labelLaunchModel] = *choice.Model
	}
	if choice.Thinking != nil {
		labels[labelLaunchEffort] = *choice.Thinking
	}
	if role.Role == "guide" {
		started := time.Now()
		guideLock, lockErr := s.state.LockGuideLaunch(ctx)
		trace.SpanFromContext(ctx).AddEvent("agent.guide_launch_lock",
			trace.WithAttributes(attribute.Int64("elapsed_us", time.Since(started).Microseconds())))
		if lockErr != nil {
			return userTeamError(stateUnavailable(ctx, "register_guide", lockErr))
		}
		defer func() {
			if closeErr := guideLock.Close(); closeErr != nil && err == nil {
				err = userTeamError(stateUnavailable(ctx, "register_guide", closeErr))
			}
		}()
	}
	start, err := s.forgetPreviousProgram(role, choice)
	if err != nil {
		return userTeamError(stateUnavailable(ctx, "release_report", s.recordWriteFailure(err)))
	}
	var observedAddress string
	var launchRefused bool
	switch role.Role {
	case "guide", "skeptic", "builder", "test_writer":
		tasked := role.Role != "guide" || (launch.firstTask != nil && launch.firstTask.instruction != "")
		finish := s.team.observed.beginManagedLaunch(role, tasked)
		defer func() { finish(observedAddress, launchRefused) }()
	}
	env := make(map[string]string, len(launchEnv)+1)
	maps.Copy(env, launchEnv)
	env[ManagedProgramEnv] = start.after.Program
	started := time.Now()
	created, err := client.Run(ctx, hc.RunRequest{
		Argv:          argv,
		Cwd:           role.Folder,
		Env:           env,
		Labels:        labels,
		Size:          &hc.Size{Cols: 100, Rows: 32},
		NoParent:      true,
		OutliveParent: true,
		NoNotify:      true,
	})
	if err != nil {
		trace.SpanFromContext(ctx).SetAttributes(attribute.String("team.role", role.Role))
		failure := userTeamError(teamUnavailable(ctx, "run_terminal", "hc"))
		// Herdr Core proved that it started no program, so the previous one
		// keeps reporting. Any other failure may have started it, including
		// an "unavailable" answer after a start the core could not save: the
		// previous program then stays refused.
		if hc.RunRefused(err) {
			launchRefused = true
			if undoErr := s.state.undoProgramStart(start); undoErr != nil {
				return userTeamError(stateUnavailable(ctx, "restore_report", s.recordWriteFailure(undoErr)))
			}
			return &roleLaunchRefusal{cause: failure}
		}
		return failure
	}
	trace.SpanFromContext(ctx).AddEvent("agent.terminal_started",
		trace.WithAttributes(attribute.String("herdr.terminal", created.Address),
			attribute.String("team.role", role.Role), attribute.Int64("elapsed_us", time.Since(started).Microseconds())))
	started = time.Now()
	if bindErr := s.state.bindAgentSession(role.Handle, created.Address); bindErr != nil {
		return userTeamError(stateUnavailable(ctx, "bind_agent",
			errors.Join(s.recordWriteFailure(bindErr), s.removeTerminal(ctx, client, created))))
	}
	observedAddress = created.Address
	trace.SpanFromContext(ctx).AddEvent("agent.terminal_bound",
		trace.WithAttributes(attribute.String("herdr.terminal", observedAddress),
			attribute.Int64("elapsed_us", time.Since(started).Microseconds())))
	return nil
}

// pruneStaleWorkerTerminals stops and removes managed builder and test_writer
// terminals whose chorus.handle is no longer registered in allRoles (for
// example when an in-place replacement build shrinks from 4 parallel builders
// to 1 unified builder or a test-writer-only build).
func (s *Server) pruneStaleWorkerTerminals(ctx context.Context, client TeamTerminals, allRoles []teamRole) error {
	registered := make(map[string]bool, len(allRoles))
	for _, role := range allRoles {
		if workerRole(role.Role) && role.Handle != "" {
			registered[role.Role+"\x00"+role.Handle] = true
		}
	}
	for _, roleName := range []string{"builder", "test_writer"} {
		terminals, err := s.listRoleTerminals(ctx, client, roleName)
		if err != nil {
			return err
		}
		for _, terminal := range terminals {
			if terminal.Labels[labelManaged] != "true" {
				continue
			}
			handle := terminal.Labels["chorus.handle"]
			if handle == "" {
				continue
			}
			if !registered[roleName+"\x00"+handle] {
				if err := s.removeTerminal(ctx, client, terminal); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// listRoleTerminals asks herdr-core for this project's terminals labeled for
// role, finished ones included. It asks the core rather than the supervisor's
// view so a start or stop decides on the core's state at that moment.
func (s *Server) listRoleTerminals(ctx context.Context, client TeamTerminals, role string) ([]hc.Terminal, error) {
	return client.List(ctx, hc.ListRequest{All: true, Labels: map[string]string{
		labelProject: s.state.Record.ID,
		labelRole:    role,
	}})
}

// listWorkerTerminals lists terminals for one registered role or Builder slot,
// filtering labeled Builder terminals by exact chorus.handle so sibling or
// stale Builder slots never alias.
func (s *Server) listWorkerTerminals(
	ctx context.Context, client TeamTerminals, role teamRole,
) ([]hc.Terminal, error) {
	all, err := s.listRoleTerminals(ctx, client, role.Role)
	if err != nil {
		return nil, err
	}
	matched := make([]hc.Terminal, 0, len(all))
	for _, terminal := range all {
		if matchesWorkerTerminal(terminal, role) {
			matched = append(matched, terminal)
		}
	}
	return matched, nil
}

// replaceWorkerTerminals makes the terminal at keep the only one that stands
// for role (scoped by chorus.handle for Builder slots), ending managed
// terminals and clearing labels on user-attached terminals.
func (s *Server) replaceWorkerTerminals(
	ctx context.Context, client TeamTerminals, record Record, role teamRole, keep string,
) error {
	terminals, err := s.listWorkerTerminals(ctx, client, role)
	if err != nil {
		return err
	}
	if role.Role == "skeptic" {
		return removeFinishedReviewerTerminals(ctx, client, terminals)
	}
	if keep != "" && slices.ContainsFunc(terminals, hc.Terminal.ProgramRecovering) {
		// Attaching from another pane must wait for Core. Explicit
		// Restart has no pane to keep and ends a managed one first.
		return &occupiedRoleStart{availability: "running"}
	}
	for _, terminal := range terminals {
		switch {
		case terminal.Address == keep:
		case terminal.Labels[labelManaged] == "true":
			if err := s.removeTerminal(ctx, client, terminal); err != nil {
				return err
			}
		default:
			labels := clearedRoleLabels(record, role, terminal)
			if _, err := client.Label(ctx, terminal.Address, labels); err != nil && !errors.Is(err, hc.ErrNotFound) {
				return err
			}
		}
	}
	return nil
}

// removeManagedRoleTerminals ends and removes all managed terminals for role
// across the project (including all parallel Builder slots on StopWorkers).
func (s *Server) removeManagedRoleTerminals(ctx context.Context, client TeamTerminals, role string) error {
	return s.removeManagedWorkerTerminals(ctx, client, teamRole{Role: role})
}

// removeManagedWorkerTerminals ends and removes the terminals Highbay started
// for role (scoped by chorus.handle for Builder slots). It touches no
// user-attached terminal.
func (s *Server) removeManagedWorkerTerminals(
	ctx context.Context, client TeamTerminals, role teamRole,
) error {
	terminals, err := s.listWorkerTerminals(ctx, client, role)
	if err != nil {
		return err
	}
	for _, terminal := range terminals {
		if terminal.Labels[labelManaged] != "true" ||
			(role.Role == "skeptic" && terminal.Address != role.ManagedTerminal) {
			continue
		}
		if err := s.removeTerminal(ctx, client, terminal); err != nil {
			return err
		}
	}
	return nil
}

// removeTerminal ends terminal's program when it still runs and removes the
// terminal. One that is already gone is not an error.
func (s *Server) removeTerminal(ctx context.Context, client TeamTerminals, terminal hc.Terminal) error {
	if terminal.State == hc.StateLive {
		if _, err := client.Kill(ctx, terminal.Address); err != nil && !errors.Is(err, hc.ErrNotFound) {
			return err
		}
	}
	if err := client.Remove(ctx, terminal.Address); err != nil && !errors.Is(err, hc.ErrNotFound) {
		return err
	}
	return s.state.confirmManagedTerminalEnded(terminal.Address)
}

// prepareWorkerTrust checks explicit client restrictions and pre-populates
// missing user-scoped folder trust for the project root and each role folder
// about to launch. Any explicit policy restriction or unusable client
// configuration returns a typed refusal before any terminal is started.
func (s *Server) prepareWorkerTrust(
	ctx context.Context,
	record Record,
	roles []teamRole,
	choices map[string]roleLaunch,
	requireChorus bool,
) error {
	for _, role := range roles {
		if role.Role == "skeptic" {
			if err := ensurePrivateSkepticFolder(role.Folder); err != nil {
				return userTeamError(stateUnavailable(ctx, "skeptic_folder", err))
			}
		}
	}
	prepare := s.team.dependencies.PrepareWorkerTrust
	if prepare == nil || len(roles) == 0 {
		return nil
	}
	var targets []WorkerTrustTarget
	for _, role := range roles {
		choice := choices[role.Role].choice
		if choice == nil || choice.Client == "" || role.Folder == "" {
			continue
		}
		target := WorkerTrustTarget{
			Role:          role.Role,
			ProjectDir:    record.Directory,
			Folder:        role.Folder,
			Client:        choice.Client,
			Yolo:          choice.Yolo,
			RequireChorus: requireChorus,
		}
		if !slices.Contains(targets, target) {
			targets = append(targets, target)
		}
	}
	if len(targets) == 0 {
		return nil
	}
	if err := prepare(ctx, targets); err != nil {
		var policyErr *controlplane.TeamPolicyRefusal
		if errors.As(err, &policyErr) {
			return policyErr
		}
		if ctx.Err() != nil || s.team.closed {
			return userTeamError(teamUnavailable(ctx, "worker_trust", "stopping"))
		}
		trace.SpanFromContext(ctx).AddEvent("team.worker_trust_failed")
		return &controlplane.TeamPolicyRefusal{Kind: controlplane.PolicyConfigUnusable}
	}
	return nil
}
