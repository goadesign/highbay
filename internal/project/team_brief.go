// This file wakes the Architect for work the control plane already saved.
package project

import (
	"context"
	"fmt"
	"slices"
	"strings"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
)

// launchTaskKey identifies committed work supplied in a managed terminal's first task.
type launchTaskKey controlplane.ArchitectTask

// String returns the terminal label shared with existing managed sessions.
// A Design update's label gains its return ID only once the update has
// returned to the Architect's queue, so other labels keep their form.
func (key launchTaskKey) String() string {
	base := string(key.Kind) + ":" + key.ChangeID
	switch key.Kind {
	case controlplane.ArchitectBrief, controlplane.ArchitectBriefReady:
		return base
	case controlplane.ArchitectBriefCorrection:
		return base + ":" + key.CorrectionID
	case controlplane.ArchitectDesignUpdate:
		if key.ReturnID == "" {
			return base + ":" + key.UpdateID
		}
		return base + ":" + key.UpdateID + ":" + key.ReturnID
	case controlplane.ArchitectMigration, controlplane.ArchitectDrawingRefresh:
		return base + ":" + string(key.StartingCommit)
	default:
		return ""
	}
}

// WakeArchitect delivers a saved task in a new Architect's first instruction
// or posts it to an Architect who is already running or attached.
func (s *Server) WakeArchitect(ctx context.Context, notice controlplane.ArchitectNotice) error {
	_, err := s.wakeArchitect(ctx, notice)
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
	task, _ := architectLaunchTask(work)
	return task, nil
}

// architectLaunchTask gives the managed terminal its instruction and the
// channel the corresponding notice when a different launch already exists.
func architectLaunchTask(work controlplane.ArchitectTask) (roleTask, string) {
	switch work.Kind {
	case controlplane.ArchitectBrief:
		notice := fmt.Sprintf("A saved brief is ready. Call get_brief for change `%s`.", work.ChangeID)
		return roleTask{
			key: launchTaskKey(work),
			instruction: "Open the saved request before reading any background guidance. " + notice +
				" Make get_brief your first Highbay call.",
		}, notice
	case controlplane.ArchitectBriefReady:
		notice := fmt.Sprintf("The repository checks for change `%s` passed. Call get_brief and follow its next_action.", work.ChangeID)
		return roleTask{key: launchTaskKey(work), instruction: notice}, notice
	case controlplane.ArchitectDrawingRefresh:
		notice := fmt.Sprintf("The owner asked for a fresh proposal for change `%s` on commit `%s` after its drawing review. Call get_brief and follow its next_action.", work.ChangeID, work.StartingCommit)
		return roleTask{key: launchTaskKey(work), instruction: notice}, notice
	case controlplane.ArchitectBriefCorrection:
		notice := fmt.Sprintf("The person corrected the saved scope or outcomes for change `%s`. Call get_brief and follow its next_action.", work.ChangeID)
		return roleTask{key: launchTaskKey(work), instruction: notice}, notice
	case controlplane.ArchitectDesignUpdate:
		notice := fmt.Sprintf("A Design update is ready. Call take_design_update for change `%s`.", work.ChangeID)
		return roleTask{key: launchTaskKey(work), instruction: notice}, notice
	case controlplane.ArchitectMigration:
		notice := fmt.Sprintf("The owner authorized a repository migration. Its starting tests passed. Inspect the existing Go module, then call begin_migration_change with change_id `%s`, starting_commit `%s`, and a brief describing the existing behavior to preserve. Open the returned migration change to design it.", work.ChangeID, work.StartingCommit)
		return roleTask{key: launchTaskKey(work), instruction: notice}, notice
	default:
		return roleTask{}, ""
	}
}

// parseLaunchTaskKey reads the exact work carried by an observed managed
// terminal. A label String could not have written reads as no task, so it
// never matches a notice. A readiness label also reads as no task: it names
// the request rather than one readiness, and a request can owe readiness
// again during the first turn, so that turn never covers a readiness notice.
func parseLaunchTaskKey(label string) launchTaskKey {
	kind, identity, ok := strings.Cut(label, ":")
	if !ok || identity == "" {
		return launchTaskKey{}
	}
	key := launchTaskKey{Kind: controlplane.ArchitectTaskKind(kind)}
	switch key.Kind {
	case controlplane.ArchitectBrief:
		key.ChangeID = identity
		return key
	case controlplane.ArchitectBriefCorrection, controlplane.ArchitectDesignUpdate:
		// Change, correction, update and return IDs never contain ':', so the
		// label has two fields. A Design update that returned to the queue
		// has a third.
		fields := strings.Split(identity, ":")
		returned := key.Kind == controlplane.ArchitectDesignUpdate && len(fields) == 3
		if len(fields) != 2 && !returned || slices.Contains(fields, "") {
			return launchTaskKey{}
		}
		key.ChangeID = fields[0]
		if key.Kind == controlplane.ArchitectBriefCorrection {
			key.CorrectionID = fields[1]
			return key
		}
		key.UpdateID = fields[1]
		if returned {
			key.ReturnID = fields[2]
		}
		return key
	case controlplane.ArchitectMigration, controlplane.ArchitectDrawingRefresh:
		separator := strings.LastIndexByte(identity, ':')
		if separator <= 0 || separator == len(identity)-1 {
			return launchTaskKey{}
		}
		key.ChangeID = identity[:separator]
		key.StartingCommit = genhighbay.RepositoryCommit(identity[separator+1:])
		return key
	default:
		return launchTaskKey{}
	}
}

// wakeArchitect starts an Architect if needed. A matching first instruction
// in that new terminal delivers the notice. An existing first instruction can
// cover an automatic notice when the caller's claim allows it. The sequence
// identifies any Project channel post.
func (s *Server) wakeArchitect(ctx context.Context, notice controlplane.ArchitectNotice) (int, error) {
	task, message := architectLaunchTask(notice.Task)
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
	if err != nil || carryingTask && (existing == nil || !notice.FreshDelivery) {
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
