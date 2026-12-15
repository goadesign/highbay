// This file wakes the Architect for work the control plane already saved.
package project

import (
	"context"
	"fmt"
	"strings"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
)

// launchTaskKey identifies committed work supplied in a managed terminal's first task.
type launchTaskKey controlplane.ArchitectTask

// String returns the terminal label shared with existing managed sessions.
func (key launchTaskKey) String() string {
	base := string(key.Kind) + ":" + key.ChangeID
	switch key.Kind {
	case controlplane.ArchitectBrief:
		return base
	case controlplane.ArchitectDesignUpdate:
		return base + ":" + key.UpdateID
	case controlplane.ArchitectMigration:
		return base + ":" + string(key.StartingCommit)
	case controlplane.ArchitectGenerationUpdate:
		return base + ":" + key.RequestRevision + ":" + string(key.StartingCommit)
	default:
		return ""
	}
}

// WakeArchitect delivers a saved brief in a new Architect's first task or
// posts its ID to an Architect who is already running or attached.
func (s *Server) WakeArchitect(ctx context.Context, changeID string, adoption *genhighbay.WorkspaceAdoption) error {
	_, err := s.wakeArchitect(ctx, controlplane.ArchitectTask{
		Kind: controlplane.ArchitectBrief, ChangeID: changeID,
	}, adoption)
	return err
}

// WakeAfterGenerationUpdate resumes the draft that was waiting for the applied commit.
func (s *Server) WakeAfterGenerationUpdate(
	ctx context.Context, commit genhighbay.RepositoryCommit, draft genhighbay.ChangeRevision,
) error {
	_, err := s.wakeArchitect(ctx, controlplane.ArchitectTask{
		Kind: controlplane.ArchitectGenerationUpdate, StartingCommit: commit,
		ChangeID: draft.ChangeID, RequestRevision: draft.RequestRevision,
	}, nil)
	return err
}

// WakeRepositoryMigration asks the Architect to frame the authorized migration.
func (s *Server) WakeRepositoryMigration(ctx context.Context, featureID string, commit genhighbay.RepositoryCommit) error {
	_, err := s.wakeArchitect(ctx, controlplane.ArchitectTask{
		Kind: controlplane.ArchitectMigration, ChangeID: featureID, StartingCommit: commit,
	}, nil)
	return err
}

// BindArchitectTaskReader connects Architect startup to the saved work owner.
// The reader runs with the team lock held and cannot call back into the team.
func (s *Server) BindArchitectTaskReader(read func(context.Context) (controlplane.ArchitectTask, error)) {
	s.team.Lock()
	defer s.team.Unlock()
	s.team.architectTask = read
}

// firstRoleTask reads saved work unless the caller already selected a task.
// An empty result starts the role with its ordinary first message.
func (s *Server) firstRoleTask(ctx context.Context, role teamRole, assigned *roleTask) (roleTask, error) {
	if assigned != nil {
		return *assigned, nil
	}
	if role.Role != "guide" || s.team.architectTask == nil {
		return roleTask{}, nil
	}
	work, err := s.team.architectTask(ctx)
	if err != nil {
		return roleTask{}, userTeamError(stateUnavailable(ctx, "read_architect_task", err))
	}
	task, _ := architectLaunchTask(work, nil)
	return task, nil
}

// architectLaunchTask gives the managed terminal its instruction and the
// channel the corresponding notice when a different launch already exists.
func architectLaunchTask(work controlplane.ArchitectTask, adoption *genhighbay.WorkspaceAdoption) (roleTask, string) {
	switch work.Kind {
	case controlplane.ArchitectBrief:
		notice := architectBriefMessage(work.ChangeID, adoption)
		return roleTask{
			key: launchTaskKey(work),
			instruction: "Open the saved request before reading any background guidance. " + notice +
				" Make get_brief your first Highbay call.",
		}, notice
	case controlplane.ArchitectDesignUpdate:
		notice := fmt.Sprintf("A Design update is ready. Call take_design_update for change `%s`.", work.ChangeID)
		return roleTask{key: launchTaskKey(work), instruction: notice}, notice
	case controlplane.ArchitectMigration:
		notice := "The owner chose to migrate this repository before starting their saved feature. Its starting tests passed. Inspect the existing Go module, then call begin_migration_change with a brief describing the existing behavior to preserve. Open the returned migration change to design it."
		return roleTask{key: launchTaskKey(work), instruction: notice}, notice
	case controlplane.ArchitectGenerationUpdate:
		notice := fmt.Sprintf("Highbay applied the checked project update at commit `%s`. Draft `%s` at revision `%s` was waiting on this update. Call `update_draft`, then `refresh_story` to continue it.",
			work.StartingCommit, work.ChangeID, work.RequestRevision)
		return roleTask{key: launchTaskKey(work), instruction: notice}, notice
	default:
		return roleTask{}, ""
	}
}

// parseLaunchTaskKey reads the exact work carried by an observed managed terminal.
func parseLaunchTaskKey(label string) launchTaskKey {
	kind, identity, ok := strings.Cut(label, ":")
	if !ok || identity == "" {
		return launchTaskKey{}
	}
	key := launchTaskKey{Kind: controlplane.ArchitectTaskKind(kind)}
	if key.Kind == controlplane.ArchitectBrief {
		key.ChangeID = identity
		return key
	}
	if key.Kind == controlplane.ArchitectGenerationUpdate {
		changeID, revisionAndCommit, hasChange := strings.Cut(identity, ":")
		revision, commit, hasRevision := strings.Cut(revisionAndCommit, ":")
		if !hasChange || !hasRevision || changeID == "" || revision == "" || commit == "" {
			return launchTaskKey{}
		}
		key.ChangeID, key.RequestRevision = changeID, revision
		key.StartingCommit = genhighbay.RepositoryCommit(commit)
		return key
	}
	separator := strings.LastIndexByte(identity, ':')
	if separator <= 0 || separator == len(identity)-1 {
		return launchTaskKey{}
	}
	key.ChangeID = identity[:separator]
	detail := identity[separator+1:]
	switch key.Kind {
	case controlplane.ArchitectDesignUpdate:
		key.UpdateID = detail
	case controlplane.ArchitectMigration:
		key.StartingCommit = genhighbay.RepositoryCommit(detail)
	default:
		return launchTaskKey{}
	}
	return key
}

// wakeArchitect starts an Architect if needed. It posts the notice unless a
// managed terminal already carries the same task in its first message. It
// returns the sequence of any notice it publishes.
func (s *Server) wakeArchitect(
	ctx context.Context, work controlplane.ArchitectTask, adoption *genhighbay.WorkspaceAdoption,
) (int, error) {
	task, message := architectLaunchTask(work, adoption)
	ctx, cancel := s.acceptedTeamContext(ctx)
	defer cancel()
	s.team.Lock()
	defer s.team.Unlock()
	if s.team.closed || ctx.Err() != nil {
		return 0, userTeamError(teamUnavailable(ctx, "lifetime", "stopping"))
	}
	record, roles := s.currentTeam()
	guide := s.guide(record, roles)
	carryingTask, existing, err := s.startDesignRole(ctx, record, roles, guide, nil, &task)
	if err != nil || carryingTask {
		return 0, err
	}
	var delivered func()
	if existing != nil {
		delivered = s.team.observed.prepareManagedTask(guide.Handle, *existing)
	}
	chorus, err := s.assignmentNoticeChorus(ctx)
	if err != nil {
		return 0, err
	}
	seq, err := s.postAssignmentNotice(ctx, chorus, record, guide.Handle, message)
	if err == nil && delivered != nil {
		delivered()
	}
	return seq, err
}

// assignmentNoticeChorus resolves the service before a caller commits to posting a notice.
func (s *Server) assignmentNoticeChorus(ctx context.Context) (TeamChorus, error) {
	chorus, err := s.team.chorus.client(ctx, s.team.dependencies.ConnectChorus)
	if err != nil {
		return nil, userTeamError(teamUnavailable(ctx, "connect_chorus", "chorus"))
	}
	return chorus, nil
}

// postAssignmentNotice publishes the saved work reference and returns the
// exact sequence the recipient can read through.
func (s *Server) postAssignmentNotice(
	ctx context.Context, chorus TeamChorus, record Record, handle, message string,
) (int, error) {
	title := "Highbay"
	text := "@" + handle + " " + message
	reply, err := chorus.PostMessage(ctx, &genchorus.PostMessagePayload{
		Swarm: record.Team, Sender: highbayHandle(record), Kind: "service", Role: &title,
		To: "#" + record.Team, Text: text,
	})
	if err != nil {
		s.team.chorus.forget(chorus)
		return 0, userTeamError(teamUnavailable(ctx, "post_message", "chorus"))
	}
	return reply.Message.Seq, nil
}
