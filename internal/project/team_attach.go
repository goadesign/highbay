// This file attaches the coding session that invoked Highbay as the
// project's guide.
package project

import (
	"context"
	"errors"
	"slices"

	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/hc"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
)

// ProgramHeader carries the coding session's program ID on each call from
// `highbay stdio`. Highbay compares it with
// the program attached last before it saves the role's report or activity.
const ProgramHeader = "X-Highbay-Program"

// AttachGuide registers the calling coding session as this project's guide
// and returns the team name and the guide's Chorus handle.
//
// When the session runs inside a herdr-core terminal in the project folder,
// named by its terminal ID or found by the session's process IDs, Highbay
// labels that terminal as the guide: the page can then open it, and Chorus
// can wake it. Such a terminal is the user's own; Highbay never ends it. A
// session anywhere else, such as an editor, can attach when Core's terminal
// inventory shows no Architect running or starting. If Core is unreachable,
// this attach is available only without a saved managed terminal. A refusal
// preserves the current Architect's terminal and credential. After a
// successful attach, the former Architect's idle shell stays open and loses
// its old role labels.
//
// The attach is committed when the program is saved in the project's managed
// agent sessions. Every refusal comes before that save, or from a save that
// left the file as it was, so a refused session has attached nothing and its
// next call attaches again. A save that replaced the file but could not sync
// its folder has attached the program: every reader on this machine sees it,
// so AttachGuide returns success and records the sync failure on its span.
// That success does not promise the attach survives a power loss or an
// operating-system crash before the folder reaches the disk; after one, the
// previous program may be the attached one, and this session's reports are
// refused until the user restarts it.
func (s *Server) AttachGuide(ctx context.Context, p *genproject.AttachGuidePayload) (*genproject.AttachGuideResult, error) {
	if err := managementOnly(ctx, "attach_guide"); err != nil {
		return nil, err
	}
	ctx, cancel := s.acceptedTeamContext(ctx)
	defer cancel()
	ctx, span := otel.Tracer("highbay/project").Start(ctx, "highbay.project.attach_guide")
	defer span.End()
	s.team.Lock()
	defer s.team.Unlock()
	if s.team.closed || ctx.Err() != nil {
		return nil, teamUnavailable(ctx, "lifetime", "stopping")
	}
	record, roles := s.currentTeam()
	guide := s.guide(record, roles)
	// terminal is the address of the Herdr terminal the session runs in,
	// and empty when it attaches from anywhere else.
	var terminal, managedTerminal string
	if p.HcTerminalID != nil || len(p.AncestorPids) > 0 {
		var managed bool
		var err error
		if terminal, managed, err = s.labelGuideTerminal(ctx, record, guide, p); err != nil {
			var recovering *occupiedRoleStart
			if errors.As(err, &recovering) {
				return nil, guideRecovering()
			}
			return nil, teamUnavailable(ctx, "label_guide", "hc")
		}
		if managed {
			managedTerminal = terminal
		}
	}
	attached := terminal != ""
	if !attached {
		if err := s.admitGuideWithoutTerminal(ctx, guide); err != nil {
			return nil, err
		}
	}
	handle, err := s.registerAgent(guide.Handle, agentRecord{Role: "guide", Folder: record.Directory})
	if err != nil {
		return nil, stateUnavailable(ctx, "register_guide", err)
	}
	if err := s.saveTeamName(ctx, record.Team); err != nil {
		return nil, err
	}
	if err := s.state.bindAgentSession(handle, managedTerminal); err != nil {
		return nil, stateUnavailable(ctx, "bind_guide", s.recordWriteFailure(err))
	}
	// The user's own shell can keep its terminal and PID across programs, so
	// only the program_id tells a new program apart from the one that
	// attached last.
	var clientFamily string
	if p.Client != nil {
		clientFamily = *p.Client
	}
	newProgram, err := s.state.attachProgram(handle, p.ProgramID, terminal, clientFamily)
	if err != nil && !fileReplaced(err) {
		return nil, stateUnavailable(ctx, "bind_guide", s.recordWriteFailure(err))
	}
	if err != nil {
		// The program is attached, so nothing below may refuse this call.
		span.RecordError(err)
		span.SetStatus(codes.Error, "the attached program was saved but its folder could not be synced")
	}
	if !attached {
		s.releaseInactiveGuideTerminals(ctx)
	}
	if newProgram {
		s.team.observed.clearWorkerActivity(teamRole{Role: "guide", Handle: handle})
	}
	span.SetAttributes(attribute.Bool("team.guide_terminal", attached))
	return &genproject.AttachGuideResult{Team: record.Team, Handle: handle, HasTerminal: attached}, nil
}

// admitGuideWithoutTerminal checks live project terminals before letting a
// terminal-less session claim it. The team lock keeps launches serialized
// with this decision. A guide's terminal binding survives a failed Core
// inspection.
func (s *Server) admitGuideWithoutTerminal(ctx context.Context, guide teamRole) error {
	client, err := s.team.terminals.client(ctx, s.team.dependencies.DialTerminals)
	if err != nil {
		if guide.ManagedTerminal != "" {
			return teamUnavailable(ctx, "check_guide_terminal", "hc")
		}
		return nil
	}
	terminals, err := s.listRoleTerminals(ctx, client, "guide")
	if err != nil {
		return teamUnavailable(ctx, "check_guide_terminal", "hc")
	}
	for _, terminal := range terminals {
		if terminal.State != hc.StateLive && terminal.State != hc.StateFinished {
			return teamUnavailable(ctx, "check_guide_terminal", "hc")
		}
		if terminal.ProgramRecovering() {
			return guideRecovering()
		}
		if hc.RoleRunning(terminal, s.team.dependencies.Shell) {
			return genproject.MakeArchitectActive(errors.New(
				"The Architect is already running in Highbay. Continue with it in Project channel.",
			))
		}
	}
	return nil
}

// guideRecovering tells an incoming session to wait for Herdr to finish
// restoring a terminal before attaching another session.
func guideRecovering() error {
	return genproject.MakeArchitectActive(errors.New(
		"Herdr is restoring a terminal. Wait for it to recover before attaching another session.",
	))
}

// validProgramID accepts what attach_guide's program_id pattern accepts:
// 32 lowercase hexadecimal digits.
func validProgramID(program string) bool {
	if len(program) != 32 {
		return false
	}
	for _, r := range program {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// guideSessionTerminal reports whether terminal is the one the calling
// session runs in: it is named by the session's terminal ID, or its program
// or foreground process is one of the session's processes, and it works in
// the project folder or below it.
func guideSessionTerminal(terminal hc.Terminal, directory string, p *genproject.AttachGuidePayload) bool {
	named := p.HcTerminalID != nil && (*p.HcTerminalID == terminal.Address || *p.HcTerminalID == terminal.Name)
	owned := slices.Contains(p.AncestorPids, int(terminal.PID)) && terminal.PID != 0 ||
		terminal.Foreground != nil && slices.Contains(p.AncestorPids, int(terminal.Foreground.PID))
	if p.HcTerminalID != nil && !named || p.HcTerminalID == nil && !owned {
		return false
	}
	cwd := terminal.Cwd
	if terminal.Foreground != nil && terminal.Foreground.Cwd != "" {
		cwd = terminal.Foreground.Cwd
	}
	// The two paths may spell one folder differently (a symbolic link such
	// as /tmp, or another letter case), so they are compared as resolved.
	within, err := abspath.Within(directory, cwd)
	return err == nil && within
}

// labelGuideTerminal finds the herdr-core terminal the calling session runs
// in, labels it as the guide and returns its address, and whether Highbay
// started that terminal. It returns no address, without an error, when the
// session runs in no terminal of this project folder or herdr-core cannot be
// reached: the session is then a guide without a terminal. Other terminals
// that stood for the guide stop doing so.
func (s *Server) labelGuideTerminal(
	ctx context.Context, record Record, guide teamRole, p *genproject.AttachGuidePayload,
) (address string, managed bool, err error) {
	client, err := s.team.terminals.client(ctx, s.team.dependencies.DialTerminals)
	if err != nil {
		// Without herdr-core the session cannot be inside one of its terminals.
		return "", false, nil
	}
	live, err := client.List(ctx, hc.ListRequest{})
	if err != nil {
		return "", false, err
	}
	var found []hc.Terminal
	for _, terminal := range live {
		if guideSessionTerminal(terminal, record.Directory, p) {
			found = append(found, terminal)
		}
	}
	if len(found) != 1 {
		// None, or several that cannot be told apart: label nothing.
		return "", false, nil
	}
	if found[0].ProgramRecovering() {
		return "", false, &occupiedRoleStart{availability: "running"}
	}
	// The session's own terminal is kept: a guide Highbay started calls
	// this from inside the terminal that already stands for the guide.
	if err := s.replaceWorkerTerminals(ctx, client, record, guide, found[0].Address); err != nil {
		return "", false, err
	}
	terminal := found[0]
	labels := roleLabels(record, guide)
	swarm, handle := terminal.Labels["chorus.swarm"], terminal.Labels["chorus.handle"]
	if (swarm != "" && swarm != record.Team) || (handle != "" && handle != guide.Handle) {
		labels = map[string]string{labelProject: record.ID, labelRole: guide.Role}
	}
	if _, err := client.Label(ctx, terminal.Address, labels); err != nil {
		return "", false, err
	}
	return terminal.Address, terminal.Labels[labelManaged] == "true", nil
}

// releaseInactiveGuideTerminals releases the previous guide's role labels
// after an outside attachment is saved. Idle shells stay open with their
// unrelated labels intact. Finished managed records can be removed.
func (s *Server) releaseInactiveGuideTerminals(ctx context.Context) {
	client, err := s.team.terminals.client(ctx, s.team.dependencies.DialTerminals)
	if err != nil {
		return
	}
	terminals, err := s.listRoleTerminals(ctx, client, "guide")
	if err != nil {
		return
	}
	record, roles := s.currentTeam()
	guide := s.guide(record, roles)
	for _, terminal := range terminals {
		finished := terminal.State == hc.StateFinished
		if !finished && (terminal.State != hc.StateLive || hc.RoleRunning(terminal, s.team.dependencies.Shell)) {
			continue
		}
		if finished && terminal.Labels[labelManaged] == "true" {
			err = s.removeTerminal(ctx, client, terminal)
		} else {
			_, err = client.Label(ctx, terminal.Address, clearedRoleLabels(record, guide, terminal))
		}
		if err != nil && !errors.Is(err, hc.ErrNotFound) {
			return
		}
	}
}
