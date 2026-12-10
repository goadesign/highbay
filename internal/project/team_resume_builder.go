// This file restarts ended managed Builders for newly owed build assignments.
package project

import (
	"context"
	"slices"

	"go.opentelemetry.io/otel"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
)

// builderResumes remembers the last automatic attempt per Builder slot in the
// current target. Only the server's assignment follower accesses this state.
type builderResumes struct {
	targetID  genhighbay.BuildTargetID
	attempted map[string]string
}

// resumeManagedBuilders considers only the exact Builder slots with unread
// work. A paused target retains its attempt record if the owner later resumes.
func (s *Server) resumeManagedBuilders(
	ctx context.Context, read controlplane.AssignmentReader, current controlplane.TeamAssignments,
	resumes *builderResumes,
) {
	if current.Target == nil || current.Dropped || current.Merged {
		*resumes = builderResumes{}
		return
	}
	if resumes.targetID != current.Target.ID {
		*resumes = builderResumes{targetID: current.Target.ID, attempted: make(map[string]string)}
	}
	if current.Paused || !current.TargetReady {
		return
	}
	_, roles := s.currentTeam()
	for _, role := range roles {
		if role.Role != "builder" {
			continue
		}
		generation := unreadBuilderGeneration(current, role)
		if generation == "" || resumes.attempted[role.Handle] == generation {
			continue
		}
		_, _, ended := s.team.observed.observeRole(s.now(), role, s.team.dependencies.Shell)
		if !ended {
			continue
		}
		attempted, err := s.resumeBuilder(ctx, read, role, resumes.targetID, generation)
		if attempted {
			resumes.attempted[role.Handle] = generation
		}
		if err != nil && ctx.Err() == nil {
			teamOutage(ctx, "highbay.team.resume_builder_failed", "builder launch", err)
		}
	}
}

// resumeBuilder checks the current assignment and core terminal while holding
// the same lock as manual starts, attaches, and stops. It keeps the ended
// record visible if launch fails. It never replaces an attached terminal.
func (s *Server) resumeBuilder(
	ctx context.Context, read controlplane.AssignmentReader, role teamRole,
	targetID genhighbay.BuildTargetID, generation string,
) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, teamStartTimeout)
	defer cancel()
	ctx, span := otel.Tracer("highbay/project").Start(ctx, "highbay.project.resume_builder")
	defer span.End()
	s.team.Lock()
	defer s.team.Unlock()
	if s.team.closed || ctx.Err() != nil {
		return false, nil
	}
	record, roles := s.currentTeam()
	if !slices.Contains(roles, role) {
		return false, nil
	}
	current, err := read(ctx)
	if err != nil {
		return false, err
	}
	if current.Target == nil || current.Target.ID != targetID || current.Paused || !current.TargetReady ||
		current.Dropped || current.Merged || unreadBuilderGeneration(current, role) != generation {
		return false, nil
	}
	client, err := s.team.terminals.client(ctx, s.team.dependencies.DialTerminals)
	if err != nil {
		return false, err
	}
	terminals, err := s.listWorkerTerminals(ctx, client, role)
	if err != nil {
		return false, err
	}
	if len(terminals) != 1 || !endedManagedTerminal(terminals[0], role.Handle) {
		return false, nil
	}
	wanted := []teamRole{role}
	choices, err := s.resolveChoices(ctx, wanted, nil)
	if err != nil {
		return true, err
	}
	if err := s.prepareWorkerTrust(ctx, record, wanted, choices, true); err != nil {
		return true, err
	}
	if err := s.checkRoleFolder(ctx, role); err != nil {
		return true, err
	}
	if err := s.runRole(ctx, client, record, role, choices[role.Role]); err != nil {
		return true, err
	}
	return true, s.removeTerminal(ctx, client, terminals[0])
}

// unreadBuilderGeneration selects a slot's notice, including the singleton
// Builder notice emitted for a build without service slices.
func unreadBuilderGeneration(assignments controlplane.TeamAssignments, role teamRole) string {
	if !assignments.HasWorkForWorker(role.Role, role.Handle) {
		return ""
	}
	for _, owed := range assignments.Unread {
		if owed.Role == role.Role && (owed.Handle == "" || owed.Handle == role.Handle) {
			return owed.Generation
		}
	}
	return ""
}

// endedManagedTerminal proves which managed role used the retained terminal.
func endedManagedTerminal(terminal hc.Terminal, handle string) bool {
	return terminal.State == hc.StateFinished && terminal.Labels[labelManaged] == "true" &&
		handle != "" && terminal.Labels["chorus.handle"] == handle
}
