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

// EnsureSkeptic starts the project's read-only Skeptic role when missing,
// resolving its saved or distinct-family default coding agent, and prompts
// immediate Chorus notification when a Skeptic session is already listening.
func (s *Server) EnsureSkeptic(ctx context.Context) error {
	ctx, cancel := s.acceptedTeamContext(ctx)
	defer cancel()
	ctx, span := otel.Tracer("highbay/project").Start(ctx, "highbay.project.ensure_skeptic")
	defer span.End()
	s.team.Lock()
	defer s.team.Unlock()
	if s.team.closed || ctx.Err() != nil {
		return userTeamError(teamUnavailable(ctx, "lifetime", "stopping"))
	}
	record, roles := s.currentTeam()
	target := s.skeptic(record, roles)
	choices, err := s.resolveChoices(ctx, []teamRole{target}, nil)
	if err != nil {
		return err
	}
	if err := s.startRoles(ctx, record, roles, []teamRole{target}, choices, nil, false); err != nil {
		return err
	}
	if s.team.wakeAssignments != nil {
		signalChange(s.team.wakeAssignments)
	}
	return nil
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

// WhileWorkersClosed lists this project's Builder and Tester terminals from
// herdr-core now and calls remove only while none of them runs a session,
// whether Highbay started it or the person attached it. It never reads the
// supervisor's observation, so a first snapshot still on its way, a lost
// subscription or a stale stopped state cannot clear a session. It holds the
// team lock from that read until remove returns: every start, restart and
// stop of a role takes the same lock, so none begins in a working copy remove
// is deleting, and one requested meanwhile runs afterwards on the state
// remove saved. A rebuild calls it after StopWorkers ended the paused build's
// managed terminals. remove must not call this Server; it may take the
// control plane's card lock, which is the order the team's assignment reads
// already use. It returns controlplane.ErrWorkersRunning for a running
// session and team_unavailable when herdr-core cannot be reached or listed,
// without calling remove, and otherwise remove's own error.
func (s *Server) WhileWorkersClosed(ctx context.Context, remove func() error) error {
	ctx, cancel := s.acceptedTeamContext(ctx)
	defer cancel()
	ctx, span := otel.Tracer("highbay/project").Start(ctx, "highbay.project.while_workers_closed")
	defer span.End()
	s.team.Lock()
	defer s.team.Unlock()
	if s.team.closed || ctx.Err() != nil {
		return teamUnavailable(ctx, "lifetime", "stopping")
	}
	client, err := s.team.terminals.client(ctx, s.team.dependencies.DialTerminals)
	if err != nil {
		return teamUnavailable(ctx, "dial_terminals", "hc")
	}
	for _, role := range []string{"builder", "test_writer"} {
		terminals, err := s.listRoleTerminals(ctx, client, role)
		if err != nil {
			return teamUnavailable(ctx, "list_terminals", "hc")
		}
		if s.team.observed.liveAvailability(s.now(), teamRole{Role: role}, s.team.dependencies.Shell, terminals) != "stopped" {
			span.SetAttributes(attribute.String("team.running_role", role))
			return controlplane.ErrWorkersRunning
		}
	}
	return remove()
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
	switch s.team.observed.liveAvailability(s.now(), target, s.team.dependencies.Shell, terminals) {
	case "running":
		return genhighbay.MakeConflict(errors.New("this agent is already running"))
	case "connected":
		return genhighbay.MakeConflict(errors.New("this agent is running in an attached session"))
	}
	requested := map[string]*genhighbay.RoleAgentChoice{}
	if p.Choice != nil {
		requested[target.Role] = p.Choice
	}
	wanted := []teamRole{target}
	choices, err := s.resolveChoices(ctx, wanted, requested)
	if err != nil {
		return err
	}
	env, err := s.team.dependencies.AgentEnv(ctx, s.state)
	if err != nil {
		return userTeamError(stateUnavailable(ctx, "agent_environment", err))
	}
	return s.launchRoles(ctx, client, record, wanted, choices, requested, env)
}

// RestartRole ends the terminal Highbay started for role, if any, and starts
// the role again in a new one, keeping its handle and credential. The coding
// agent is requested, else the role's saved choice, else an installed
// default. A role whose terminal already ended, or that never started, is
// simply started.
//
// It returns role_not_running, and changes nothing, when the role runs in a
// session Highbay did not start (a terminal the user attached, or a guide
// that is present in Chorus without a terminal) or is a worker no build has
// registered. The choice is resolved and the coding client's settings are
// checked before the running terminal is ended, so a refusal leaves the
// role running.
func (s *Server) RestartRole(ctx context.Context, role string, requested *genhighbay.RoleAgentChoice) error {
	ctx, cancel := s.acceptedTeamContext(ctx)
	defer cancel()
	ctx, span := otel.Tracer("highbay/project").Start(ctx, "highbay.project.restart_role")
	defer span.End()
	span.SetAttributes(attribute.String("team.role", role))
	s.team.Lock()
	defer s.team.Unlock()
	if s.team.closed || ctx.Err() != nil {
		return userTeamError(teamUnavailable(ctx, "lifetime", "stopping"))
	}
	record, roles := s.currentTeam()
	var target teamRole
	switch role {
	case "guide":
		target = s.guide(record, roles)
	case "skeptic":
		target = s.skeptic(record, roles)
	default:
		if role == "builder" && countRole(roles, "builder") > 1 {
			return genhighbay.MakeUnprocessable(errors.New("multiple service-scoped builders are registered; specify service_key to restart one"))
		}
		if at := slices.IndexFunc(roles, func(registered teamRole) bool { return registered.Role == role }); at >= 0 {
			target = roles[at]
		} else {
			return genhighbay.MakeRoleNotRunning(errors.New("that role is not part of this project's team yet; it joins when a build starts"))
		}
	}
	return s.restartTargetLocked(ctx, record, roles, target, requested)
}

// RestartBuilderSlice ends and restarts the managed herdr-core terminal of the
// Builder worker currently assigned to serviceKey, preserving sibling Builder
// terminals.
func (s *Server) RestartBuilderSlice(ctx context.Context, serviceKey string, requested *genhighbay.RoleAgentChoice) error {
	ctx, cancel := s.acceptedTeamContext(ctx)
	defer cancel()
	ctx, span := otel.Tracer("highbay/project").Start(ctx, "highbay.project.restart_builder_slice")
	defer span.End()
	span.SetAttributes(attribute.String("team.role", "builder"), attribute.String("team.service_key", serviceKey))
	s.team.Lock()
	defer s.team.Unlock()
	if s.team.closed || ctx.Err() != nil {
		return userTeamError(teamUnavailable(ctx, "lifetime", "stopping"))
	}
	record, roles := s.currentTeam()
	target, found := s.resolveBuilderForService(ctx, roles, serviceKey)
	if !found {
		return genhighbay.MakeRoleNotRunning(errors.New("that service-scoped builder role is not part of this project's team yet; it joins when a multi-service build starts"))
	}
	return s.restartTargetLocked(ctx, record, roles, target, requested)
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

// matchesWorkerTerminal reports whether terminal belongs to role, requiring an
// exact chorus.handle match for labeled Builder terminals so sibling or stale
// Builder slots never alias onto a single-slot Builder.
func matchesWorkerTerminal(terminal hc.Terminal, role teamRole) bool {
	if terminal.Labels[labelRole] != role.Role {
		return false
	}
	if role.Role == string(controlplane.CallerTestRepair) || role.Role == string(controlplane.CallerLegacyCleanup) {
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

// clearedRoleLabels releases the attachment. If the terminal still carries
// this role's Chorus assignment, clear those labels too. An attached terminal
// can carry its own Chorus identity independently of Highbay.
func clearedRoleLabels(record Record, role teamRole, terminal hc.Terminal) map[string]string {
	labels := map[string]string{labelProject: "", labelRole: ""}
	if terminal.Labels["chorus.swarm"] == record.Team && terminal.Labels["chorus.handle"] == role.Handle &&
		terminal.Labels[labelAssignedChorusIdentity] != "true" {
		labels["chorus.project"] = ""
		labels["chorus.swarm"] = ""
		labels["chorus.role"] = ""
		labels["chorus.handle"] = ""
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

// restartTargetLocked validates and restarts one resolved teamRole while s.team.Lock is held.
func (s *Server) restartTargetLocked(
	ctx context.Context, record Record, roles []teamRole, target teamRole, requested *genhighbay.RoleAgentChoice,
) error {
	client, err := s.team.terminals.client(ctx, s.team.dependencies.DialTerminals)
	if err != nil {
		return userTeamError(teamUnavailable(ctx, "dial_terminals", "hc"))
	}
	terminals, err := s.listWorkerTerminals(ctx, client, target)
	if err != nil {
		return userTeamError(teamUnavailable(ctx, "list_terminals", "hc"))
	}
	if s.team.observed.liveAvailability(s.now(), target, s.team.dependencies.Shell, terminals) == "connected" {
		return genhighbay.MakeRoleNotRunning(errors.New("that role runs in a session Highbay did not start; restart it there"))
	}
	explicit := map[string]*genhighbay.RoleAgentChoice{}
	if requested != nil {
		explicit[target.Role] = requested
	}
	choices, err := s.resolveChoices(ctx, []teamRole{target}, explicit)
	if err != nil {
		return err
	}
	if err := s.prepareWorkerTrust(ctx, record, []teamRole{target}, choices, true); err != nil {
		return err
	}
	launch := choices[target.Role]
	task, err := s.firstRoleTask(ctx, target, launch.firstTask)
	if err != nil {
		return err
	}
	launch.firstTask = &task
	choices[target.Role] = launch
	env, err := s.team.dependencies.AgentEnv(ctx, s.state)
	if err != nil {
		return userTeamError(stateUnavailable(ctx, "agent_environment", err))
	}
	if err := s.removeManagedWorkerTerminals(ctx, client, target); err != nil {
		return userTeamError(teamUnavailable(ctx, "stop_role", "hc"))
	}
	if err := s.pruneStaleWorkerTerminals(ctx, client, roles); err != nil {
		return userTeamError(teamUnavailable(ctx, "stop_role", "hc"))
	}
	return s.launchRoles(ctx, client, record, []teamRole{target}, choices, explicit, env)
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
		available := s.team.observed.liveAvailability(s.now(), role, s.team.dependencies.Shell, terminals) != "stopped"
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
	return s.launchRoles(ctx, client, record, missing, choices, requested, env)
}

// launchRoles registers and starts the roles whose eligibility and terminal
// state have already been checked. The team operation lock is held.
func (s *Server) launchRoles(
	ctx context.Context, client TeamTerminals, record Record, missing []teamRole,
	choices map[string]roleLaunch, requested map[string]*genhighbay.RoleAgentChoice,
	env map[string]string,
) error {
	if err := s.prepareWorkerTrust(ctx, record, missing, choices, true); err != nil {
		return err
	}
	if err := s.saveTeamName(ctx, record.Team); err != nil {
		return userTeamError(err)
	}
	saved := make(map[string]*genhighbay.RoleAgentChoice)
	for _, role := range missing {
		if role.Role == "guide" || role.Role == "skeptic" {
			if _, err := s.registerAgent(role.Handle, agentRecord{Role: role.Role, Folder: role.Folder}); err != nil {
				return userTeamError(stateUnavailable(ctx, "register_"+role.Role, err))
			}
		}
		if choice, explicit := requested[role.Role]; explicit {
			saved[role.Role] = choice
		}
	}
	// Resolved defaults are launch facts. Saving one here could overwrite a
	// preference the user set while the terminal was being prepared.
	if err := s.saveChoices(ctx, saved); err != nil {
		return err
	}
	for _, role := range missing {
		if err := s.startRole(ctx, client, record, role, choices[role.Role], env); err != nil {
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

// startRole clears what is left of the role's earlier terminals and starts a
// new one running the chosen coding agent in the role's folder. The terminal
// has no parent and outlives this server, so the agent keeps working across a
// server restart.
func (s *Server) startRole(
	ctx context.Context, client TeamTerminals, record Record, role teamRole, launch roleLaunch,
	env map[string]string,
) error {
	if err := s.checkRoleFolder(ctx, role); err != nil {
		return err
	}
	task, err := s.firstRoleTask(ctx, role, launch.firstTask)
	if err != nil {
		return err
	}
	launch.firstTask = &task
	if err := s.replaceWorkerTerminals(ctx, client, record, role, ""); err != nil {
		return userTeamError(teamUnavailable(ctx, "clear_role", "hc"))
	}
	return s.runRole(ctx, client, record, role, launch, env)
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
	start, err := s.state.startProgram(role.Handle, choice.Client, unattendedProgram)
	if err != nil {
		return programStart{}, err
	}
	s.team.observed.clearWorkerActivity(role)
	return start, nil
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
	switch role.Role {
	case "guide", "skeptic", "builder", "test_writer":
		tasked := role.Role != "guide" || (launch.firstTask != nil && launch.firstTask.instruction != "")
		finish := s.team.observed.beginManagedLaunch(role, tasked)
		defer func() { finish(observedAddress) }()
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
		// Herdr Core proved that it started no program, so the previous one
		// keeps reporting. Any other failure may have started it, including
		// an "unavailable" answer after a start the core could not save: the
		// previous program then stays refused.
		if hc.RunRefused(err) {
			if undoErr := s.state.undoProgramStart(start); undoErr != nil {
				return userTeamError(stateUnavailable(ctx, "restore_report", s.recordWriteFailure(undoErr)))
			}
		}
		return userTeamError(teamUnavailable(ctx, "run_terminal", "hc"))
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
		if terminal.Labels[labelManaged] != "true" {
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
	err := client.Remove(ctx, terminal.Address)
	if errors.Is(err, hc.ErrNotFound) {
		err = nil
	}
	return errors.Join(err, s.state.confirmManagedTerminalEnded(terminal.Address))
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
