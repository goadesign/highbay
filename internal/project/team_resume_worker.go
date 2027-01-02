// This file restarts ended managed workers for newly owed build assignments.
package project

import (
	"context"
	"slices"

	"go.opentelemetry.io/otel"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
)

// workerResume records a start attempt for one assignment. A successful
// attempt names the old address until the terminal stream catches up.
type workerResume struct {
	generation string
	replaced   string
}

// resumeManagedWorkers considers only exact workers with unread assignments.
// A pause retains the current attempt record for when the owner resumes.
// It returns false when a restart looked due but the final assignment or
// terminal check could not confirm an attempt. The next pass rechecks it.
func (s *Server) resumeManagedWorkers(
	ctx context.Context, read controlplane.AssignmentReader, current controlplane.TeamAssignments,
) bool {
	if current.Target == nil || current.Dropped || current.Merged || current.Paused || !current.TargetReady {
		return true
	}
	settled := true
	_, roles := s.currentTeam()
	for _, role := range roles {
		if !workerRole(role.Role) {
			continue
		}
		_, _, previous, _ := s.team.observed.observeRole(s.now(), role, s.team.dependencies.Shell)
		if previous == nil || !current.HasWorkForWorker(role.Role, role.Handle) {
			continue
		}
		generation := previous.NextGeneration(current.Target.ID, role.Role, role.Handle, current.Unread)
		if generation == "" {
			continue
		}
		attempt, err := s.resumeWorker(ctx, read, role, current.Target.ID, generation)
		if attempt.generation != "" {
			s.team.observed.workerResumeAttempted(current.Target.ID, role.Handle, attempt)
		} else {
			settled = false
		}
		if err != nil && ctx.Err() == nil {
			teamOutage(ctx, "highbay.team.resume_worker_failed", "worker launch", err)
		}
	}
	return settled
}

// resumeWorker checks the current assignment and core terminal while holding
// the same lock as manual starts, attaches, and stops. It keeps the ended
// record visible if launch fails. It never replaces an attached terminal.
func (s *Server) resumeWorker(
	ctx context.Context, read controlplane.AssignmentReader, role teamRole,
	targetID genhighbay.BuildTargetID, generation string,
) (workerResume, error) {
	ctx, cancel := context.WithTimeout(ctx, teamStartTimeout)
	defer cancel()
	ctx, span := otel.Tracer("highbay/project").Start(ctx, "highbay.project.resume_worker")
	defer span.End()
	s.team.Lock()
	defer s.team.Unlock()
	if s.team.closed || ctx.Err() != nil {
		return workerResume{}, nil
	}
	record, roles := s.currentTeam()
	if !slices.Contains(roles, role) {
		return workerResume{}, nil
	}
	current, err := read(ctx)
	if err != nil {
		return workerResume{}, err
	}
	if current.Target == nil || current.Target.ID != targetID || current.Paused || !current.TargetReady ||
		current.Dropped || current.Merged || !current.HasWorkForWorker(role.Role, role.Handle) ||
		(controlplane.WorkerRestartAttempt{}).NextGeneration(targetID, role.Role, role.Handle, current.Unread) != generation {
		return workerResume{}, nil
	}
	client, err := s.team.terminals.client(ctx, s.team.dependencies.DialTerminals)
	if err != nil {
		return workerResume{}, err
	}
	terminals, err := s.listWorkerTerminals(ctx, client, role)
	if err != nil {
		return workerResume{}, err
	}
	if len(terminals) != 1 || !endedManagedTerminal(terminals[0], role.Handle) {
		return workerResume{}, nil
	}
	attempt := workerResume{generation: generation}
	wanted := []teamRole{role}
	choices, err := s.resolveChoices(ctx, wanted, nil)
	if err != nil {
		return attempt, err
	}
	if err := s.prepareWorkerTrust(ctx, record, wanted, choices, true); err != nil {
		return attempt, err
	}
	if err := s.checkRoleFolder(ctx, role); err != nil {
		return attempt, err
	}
	env, err := s.team.dependencies.AgentEnv(ctx, s.state)
	if err != nil {
		return attempt, err
	}
	if err := s.runRole(ctx, client, record, role, choices[role.Role], env); err != nil {
		return attempt, err
	}
	attempt.replaced = terminals[0].Address
	return attempt, s.removeTerminal(ctx, client, terminals[0])
}

// workerRestartAttemptLocked reports the recorded attempt for an ended
// managed session. The observation lock is held.
func (o *teamObservation) workerRestartAttemptLocked(role teamRole, address string) *controlplane.WorkerRestartAttempt {
	attempt := o.resumes[role.Handle]
	if attempt.generation == "" {
		return &controlplane.WorkerRestartAttempt{}
	}
	return &controlplane.WorkerRestartAttempt{
		TargetID:         o.resumeTarget,
		Generation:       attempt.generation,
		AwaitingTerminal: attempt.replaced == address,
	}
}

// workerResumeAttempted publishes the result only while it names the observed target.
func (o *teamObservation) workerResumeAttempted(target genhighbay.BuildTargetID, handle string, attempt workerResume) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.resumeTarget == target {
		if o.resumes == nil {
			o.resumes = make(map[string]workerResume)
		}
		o.resumes[handle] = attempt
	}
}

// endedManagedTerminal proves which managed role used the retained terminal.
func endedManagedTerminal(terminal hc.Terminal, handle string) bool {
	return terminal.State == hc.StateFinished && terminal.Labels[labelManaged] == "true" &&
		handle != "" && terminal.Labels["chorus.handle"] == handle
}
