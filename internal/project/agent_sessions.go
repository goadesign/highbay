// This file owns the managed-session facts used to route work after a restart.
package project

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/goadesign/highbay/internal/hc"
)

type (
	// managedAgentSession holds the terminal binding for a worker or the
	// retirement of a managed session, and the last accepted progress report
	// for the registration. The guide's live binding is already
	// stored with its credential registration for the stdio relay.
	managedAgentSession struct {
		// Terminal identifies the current or last managed worker terminal, or
		// the Skeptic's terminal after the user took over. The guide's address
		// is kept with its registration.
		Terminal string `json:"terminal,omitempty"`
		// Retired records that Highbay released terminal ownership.
		Retired bool `json:"retired,omitempty"`
		// ReviewerOutcome records Core's proven result for the current Skeptic
		// program. Retirement alone does not say whether the program ended.
		ReviewerOutcome reviewerProgramOutcome `json:"reviewer_outcome,omitempty"`
		// LastReport survives terminal replacement and project server restart.
		// Its Program and Retired say whether it is still current work.
		LastReport *savedAgentReport `json:"last_report,omitempty"`
		// Program identifies the attached or started program that may report
		// for the role. The saved key also reads sessions already on disk.
		Program string `json:"attached_program,omitempty"`
		// AttachedTerminal is the Herdr address of the terminal the attached
		// session runs in, as attach_guide found it, and empty when it
		// attached outside any terminal or Highbay started the program. A
		// report from the attached session counts as made in this terminal.
		AttachedTerminal string `json:"attached_terminal,omitempty"`
		// Client is the coding-agent client family of the role's current
		// program: the one the attached session named, or the one Highbay
		// started. Empty when unknown.
		Client string `json:"client,omitempty"`
		// UnattendedProgram names the executable started in unattended mode.
		// An empty value records that Highbay did not select that mode.
		UnattendedProgram string `json:"unattended_program,omitempty"`
	}
	// reviewerProgramOutcome states which exact Core result permits retry.
	reviewerProgramOutcome string
	// managedTerminalBinding identifies a live session by its registered role.
	managedTerminalBinding struct {
		address  string
		handle   string
		role     string
		detached bool
	}
	// programStart is one startProgram transition for the role with handle:
	// the session it replaced and the session it saved.
	programStart struct {
		handle        string
		before, after managedAgentSession
		firstSkeptic  bool
	}
)

const (
	// reviewerEnded requires a released terminal address whose program ended.
	reviewerEnded reviewerProgramOutcome = "ended"
	// reviewerFirstStartRefused means Core rejected the first reserved
	// program before it could launch. The role has no terminal address.
	reviewerFirstStartRefused reviewerProgramOutcome = "first_start_refused"
)

// managedSessionsName is private to the project server and its stop commands.
// Older relays find the project through project.json and never read this file.
const managedSessionsName = "managed-agent-sessions.json"

// ManagedProgramEnv carries the program ID from a managed terminal launch
// to every Highbay relay started by that coding session.
const ManagedProgramEnv = "HIGHBAY_MANAGED_PROGRAM"

// managedProgramPrefix distinguishes launch IDs from attached-program IDs.
const managedProgramPrefix = "managed:"

// RecordStoppedManagedTerminals records the exact managed terminals the CLI
// confirmed ended. The caller holds the start lock and idle card store.
func (s *State) RecordStoppedManagedTerminals(ended []hc.Terminal) error {
	if len(ended) == 0 {
		return nil
	}
	return s.updateStoppedBindings(func() error {
		for _, terminal := range ended {
			handle := terminal.Labels["chorus.handle"]
			agent, registered := s.Record.Agents[handle]
			if !registered {
				continue
			}
			binding := managedTerminalBinding{
				address: s.managedTerminalLocked(handle, agent), handle: handle, role: agent.Role,
			}
			if agent.Role == "skeptic" {
				binding.address = s.sessions[handle].Terminal
				if binding.address != terminal.Address {
					continue
				}
			}
			if !binding.matches(terminal.Labels, s.Record.ID) {
				continue
			}
			if binding.address != "" && binding.address != terminal.Address {
				continue
			}
			if err := s.finishManagedBindingLocked(handle, agent); err != nil {
				return err
			}
		}
		return nil
	})
}

// ReleaseUnavailableManagedBindings retires saved bindings when the operator
// stops Highbay without an installed Core client. It leaves terminal
// availability unknown until the server observes the terminal inventory.
func (s *State) ReleaseUnavailableManagedBindings() error {
	return s.updateStoppedBindings(func() error {
		for handle, agent := range s.Record.Agents {
			if s.managedTerminalLocked(handle, agent) == "" {
				continue
			}
			if err := s.retireManagedBindingLocked(handle, agent); err != nil {
				return err
			}
		}
		return nil
	})
}

// updateStoppedBindings reopens both private records after the old server
// releases them so a CLI stop cannot overwrite its last saved changes.
func (s *State) updateStoppedBindings(update func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var disk Record
	if err := readJSON(filepath.Join(s.Dir, "project.json"), &disk); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := s.loadManagedSessions(); err != nil {
		return err
	}
	s.Record = disk
	return update()
}

// loadManagedSessions loads the server's lifecycle facts before it accepts
// requests, or while the CLI holds the project's writer locks.
func (s *State) loadManagedSessions() error {
	s.sessions = map[string]managedAgentSession{}
	err := readJSON(filepath.Join(s.Dir, managedSessionsName), &s.sessions)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if s.sessions == nil {
		return errors.New("managed agent sessions must be an object")
	}
	for _, session := range s.sessions {
		switch session.ReviewerOutcome {
		case "":
		case reviewerEnded:
			if !session.Retired || !validTerminalAddress(session.Terminal) {
				return errors.New("a stopped reviewer must name its released terminal")
			}
		case reviewerFirstStartRefused:
			if session.Retired || session.Terminal != "" || session.Program != "" {
				return errors.New("a refused first reviewer start cannot name a running program or terminal")
			}
		default:
			return errors.New("unknown reviewer program outcome")
		}
	}
	return nil
}

// bindAgentSession records the current managed terminal. An empty address
// means the guide attached from an editor or a terminal Highbay does not own.
func (s *State) bindAgentSession(handle, terminal string) error {
	if terminal != "" && !validTerminalAddress(terminal) {
		return errors.New("invalid managed terminal address")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	agent, registered := s.Record.Agents[handle]
	if !registered {
		return errors.New("cannot bind an unregistered agent")
	}
	session := s.sessions[handle]
	session.Terminal, session.Retired, session.ReviewerOutcome = terminal, false, ""
	if agent.Role != "guide" {
		return s.saveManagedSessionLocked(handle, session)
	}
	if err := s.setGuideTerminalLocked(handle, agent, terminal); err != nil {
		return err
	}
	session.Terminal = ""
	return s.saveManagedSessionLocked(handle, session)
}

// trackedTerminalBindings lists the managed terminals to reconcile. Core
// still owns the address of a Skeptic terminal Highbay released while live.
func (s *State) trackedTerminalBindings() []managedTerminalBinding {
	s.mu.Lock()
	defer s.mu.Unlock()
	var bound []managedTerminalBinding
	for handle, agent := range s.Record.Agents {
		binding := managedTerminalBinding{handle: handle, role: agent.Role}
		binding.address = s.managedTerminalLocked(handle, agent)
		if session := s.sessions[handle]; agent.Role == "skeptic" && session.Retired && session.ReviewerOutcome != reviewerEnded {
			binding.address = session.Terminal
			binding.detached = true
		}
		if binding.address != "" {
			bound = append(bound, binding)
		}
	}
	return bound
}

// confirmManagedTerminalEnded records the end of the exact bound terminal.
// A delayed event cannot change a role whose terminal was replaced.
func (s *State) confirmManagedTerminalEnded(terminal string) error {
	if terminal == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for handle, agent := range s.Record.Agents {
		bound := s.managedTerminalLocked(handle, agent)
		if agent.Role == "skeptic" {
			bound = s.sessions[handle].Terminal
		}
		if bound == terminal {
			return s.finishManagedBindingLocked(handle, agent)
		}
	}
	return nil
}

// releaseManagedTerminal gives up Highbay's control after Core reports a
// change of ownership. This event does not establish that the program ended.
func (s *State) releaseManagedTerminal(terminal string) error {
	if terminal == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for handle, agent := range s.Record.Agents {
		if s.managedTerminalLocked(handle, agent) == terminal {
			return s.retireManagedBindingLocked(handle, agent)
		}
	}
	return nil
}

// finishManagedBindingLocked records the observed end. A Skeptic can start
// again after Core has confirmed the old address is closed.
func (s *State) finishManagedBindingLocked(handle string, agent agentRecord) error {
	if agent.Role != "skeptic" {
		return s.retireManagedBindingLocked(handle, agent)
	}
	session := s.sessions[handle]
	session.Retired, session.ReviewerOutcome = true, reviewerEnded
	return s.saveManagedSessionLocked(handle, session)
}

// retireManagedBindingLocked records the end before releasing a legacy guide
// binding. If the second write fails, the orphan watch is still excluded and
// the observer can retry releasing the old address.
func (s *State) retireManagedBindingLocked(handle string, agent agentRecord) error {
	session := s.sessions[handle]
	session.Retired = true
	if err := s.saveManagedSessionLocked(handle, session); err != nil {
		return err
	}
	if agent.Role == "guide" {
		return s.setGuideTerminalLocked(handle, agent, "")
	}
	return nil
}

// startProgram records that Highbay is starting a new program for handle
// from client, so the last report stops describing current work and the
// previous program can no longer report. The report stays the stopped role's
// last report. Starts call it before the new program can report, and pass
// the returned transition to undoProgramStart when Herdr Core refuses the
// launch. The caller has already released or confirmed the old worker
// terminal ended; its address cannot belong to the new program.
func (s *State) startProgram(handle, client, unattendedProgram string) (programStart, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.startProgramLocked(handle, client, unattendedProgram)
}

// startProgramLocked reserves the exact program while the state lock is held.
func (s *State) startProgramLocked(handle, client, unattendedProgram string) (programStart, error) {
	id, err := randomCredential()
	if err != nil {
		return programStart{}, err
	}
	before := s.sessions[handle]
	if before.Terminal != "" {
		before.Retired = true
	}
	starting := before
	starting.Terminal = ""
	if s.Record.Agents[handle].Role == "skeptic" {
		// An indeterminate Core Run cannot inherit an earlier stop.
		starting.Retired, starting.ReviewerOutcome = false, ""
	}
	program := managedAgentSession{
		Program: managedProgramPrefix + id, Client: client, UnattendedProgram: unattendedProgram,
	}
	if err := s.newProgramLocked(handle, starting, program); err != nil {
		return programStart{}, err
	}
	return programStart{handle: handle, before: before, after: s.sessions[handle]}, nil
}

// undoProgramStart gives the role back what start replaced, after Herdr Core
// refused the launch start prepared: the attached session, its terminal and
// client, and its last report unless a report replaced it since.
// The caller holds the team lock from startProgram on, so no other start or
// attachment saved in between. A report did not wait for that lock, and it
// stays. The old worker terminal was already released, so rollback restores
// its reporting identity without binding its terminal again.
func (s *State) undoProgramStart(start programStart) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	session := s.sessions[start.handle]
	if session.Program != start.after.Program {
		return nil
	}
	session.Program = start.before.Program
	session.AttachedTerminal = start.before.AttachedTerminal
	session.Client = start.before.Client
	session.UnattendedProgram = start.before.UnattendedProgram
	session.Terminal = start.before.Terminal
	if session.Retired == start.after.Retired && session.ReviewerOutcome == start.after.ReviewerOutcome {
		session.Retired, session.ReviewerOutcome = start.before.Retired, start.before.ReviewerOutcome
		if start.firstSkeptic && start.before == (managedAgentSession{}) && session.LastReport == start.after.LastReport {
			session.ReviewerOutcome = reviewerFirstStartRefused
		}
	}
	if session.LastReport == start.after.LastReport {
		session.LastReport = start.before.LastReport
	}
	return s.saveManagedSessionLocked(start.handle, session)
}

// attachProgram records that the coding session identified by program
// attached as handle, from client, in the terminal at terminal or outside
// any terminal when it is empty. It reports whether this is a new program
// for the role. Only a new program retires the last report.
func (s *State) attachProgram(handle, program, terminal, client string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	attached := managedAgentSession{Program: program, AttachedTerminal: terminal, Client: client}
	session := s.sessions[handle]
	if session.Program != program {
		return true, s.newProgramLocked(handle, session, attached)
	}
	session.AttachedTerminal, session.Client = terminal, client
	return false, s.saveManagedSessionLocked(handle, session)
}

// guideClient returns the coding-agent client family of the program that
// runs as the project's guide, or "" when unknown or no guide is registered.
func (s *State) guideClient() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for handle, agent := range s.Record.Agents {
		if agent.Role == "guide" {
			return s.sessions[handle].Client
		}
	}
	return ""
}

// newProgramLocked saves that the program program describes now runs as
// handle: its program_id, terminal and client replace the previous
// program's, and the last report stops describing current work. The caller
// holds s.mu.
func (s *State) newProgramLocked(handle string, session, program managedAgentSession) error {
	session.Program = program.Program
	session.AttachedTerminal = program.AttachedTerminal
	session.Client = program.Client
	session.UnattendedProgram = program.UnattendedProgram
	session.LastReport = session.LastReport.retired()
	return s.saveManagedSessionLocked(handle, session)
}

// validManagedProgramID recognizes the ID assigned before starting a role.
func validManagedProgramID(program string) bool {
	id, managed := strings.CutPrefix(program, managedProgramPrefix)
	return managed && issuedCredential(id)
}

// managedTerminalLocked reads the one file that owns this role's live address.
// The guide's address is the terminal that started it or that its session
// attached from. An attach could once save a terminal on another machine
// that Herdr Core added, when that terminal shared a process ID with the
// session. Such an address never identifies a session this machine runs, so
// it binds nothing. That says nothing about whether the remote process
// ended, so no end is recorded for it, and the session's next attach
// replaces it. A worker's address comes only from its launch on this machine.
func (s *State) managedTerminalLocked(handle string, agent agentRecord) string {
	if agent.Role == "guide" {
		if !hc.IsLocal(agent.Terminal) {
			return ""
		}
		return agent.Terminal
	}
	session := s.sessions[handle]
	if session.Retired {
		return ""
	}
	return session.Terminal
}

// setGuideTerminalLocked updates the live binding used by managed stdio.
func (s *State) setGuideTerminalLocked(handle string, agent agentRecord, terminal string) error {
	if agent.Terminal == terminal {
		return nil
	}
	before := agent
	agent.Terminal = terminal
	s.Record.Agents[handle] = agent
	if err := s.save(); err != nil {
		if !fileReplaced(err) {
			s.Record.Agents[handle] = before
		}
		return err
	}
	return nil
}

// saveManagedSessionLocked writes one lifecycle change and restores the old
// value when the write left the file as it was; a file it replaced keeps the
// change in memory too (see fileReplaced). The zero session removes the
// entry.
func (s *State) saveManagedSessionLocked(handle string, session managedAgentSession) error {
	before, had := s.sessions[handle]
	if before == session {
		return nil
	}
	if session == (managedAgentSession{}) {
		delete(s.sessions, handle)
	} else {
		s.sessions[handle] = session
	}
	if err := writeJSON(filepath.Join(s.Dir, managedSessionsName), s.sessions, s.syncFolder); err != nil {
		if fileReplaced(err) {
			return err
		}
		if had {
			s.sessions[handle] = before
		} else {
			delete(s.sessions, handle)
		}
		return err
	}
	return nil
}

// matches reports whether the terminal still belongs to this role and project.
func (binding managedTerminalBinding) matches(labels map[string]string, project string) bool {
	return labels[labelProject] == project && labels[labelManaged] == "true" &&
		labels[labelRole] == binding.role && labels["chorus.handle"] == binding.handle
}
