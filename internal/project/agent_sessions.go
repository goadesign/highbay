// This file owns the managed-session facts used to route work after a restart.
package project

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/goadesign/highbay/internal/hc"
)

type (
	// managedAgentSession holds the terminal binding for a worker or the
	// retirement of a managed session, and the last accepted progress report
	// for the registration. The guide's live binding is already
	// stored with its credential registration for the stdio relay.
	managedAgentSession struct {
		Terminal string `json:"terminal,omitempty"`
		Retired  bool   `json:"retired,omitempty"`
		// LastReport survives terminal replacement and project server restart.
		// Its Program and Retired say whether it is still current work.
		LastReport *savedAgentReport `json:"last_report,omitempty"`
		// AttachedProgram is the program_id of the coding session that last
		// attached as the guide. The same session attaching again, for
		// example after the project server restarts, keeps its report as
		// current work. Empty after Highbay starts a program for the role.
		AttachedProgram string `json:"attached_program,omitempty"`
	}
	// managedTerminalBinding identifies a live session by its registered role.
	managedTerminalBinding struct {
		address string
		handle  string
		role    string
	}
)

// managedSessionsName is private to the project server and its stop commands.
// Older relays find the project through project.json and never read this file.
const managedSessionsName = "managed-agent-sessions.json"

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
			if !binding.matches(terminal.Labels, s.Record.ID) {
				continue
			}
			if binding.address != "" && binding.address != terminal.Address {
				continue
			}
			if err := s.retireManagedBindingLocked(handle, agent); err != nil {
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
	if err == nil && s.sessions == nil {
		return errors.New("managed agent sessions must be an object")
	}
	return err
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
	session.Terminal, session.Retired = terminal, false
	if agent.Role != "guide" {
		return s.saveManagedSessionLocked(handle, session)
	}
	if err := s.setGuideTerminalLocked(handle, agent, terminal); err != nil {
		return err
	}
	session.Terminal = ""
	return s.saveManagedSessionLocked(handle, session)
}

// managedTerminalBindings lists the saved sessions for terminal reconciliation.
func (s *State) managedTerminalBindings() []managedTerminalBinding {
	s.mu.Lock()
	defer s.mu.Unlock()
	var bound []managedTerminalBinding
	for handle, agent := range s.Record.Agents {
		if address := s.managedTerminalLocked(handle, agent); address != "" {
			bound = append(bound, managedTerminalBinding{address: address, handle: handle, role: agent.Role})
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
		if s.managedTerminalLocked(handle, agent) == terminal {
			return s.retireManagedBindingLocked(handle, agent)
		}
	}
	return nil
}

// retireManagedBindingLocked records the end before releasing a legacy guide
// binding. If the second write fails, the orphan watch is still excluded and
// the observer can retry releasing the old address.
func (s *State) retireManagedBindingLocked(handle string, agent agentRecord) error {
	session := s.sessions[handle]
	session.Terminal, session.Retired = "", true
	if err := s.saveManagedSessionLocked(handle, session); err != nil {
		return err
	}
	if agent.Role == "guide" {
		return s.setGuideTerminalLocked(handle, agent, "")
	}
	return nil
}

// retireReport records that Highbay is starting a new program for handle,
// so its last report stops describing current work. The report stays the
// stopped role's last report. Starts call it before the new program can
// report.
func (s *State) retireReport(handle string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.newProgramLocked(handle, "")
}

// attachProgram records that the coding session identified by program
// attached as handle and reports whether it is a new program for the role.
// Only a new program retires the last report: the session that attached
// last, attaching again after the project server restarts, keeps it.
func (s *State) attachProgram(handle, program string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessions[handle].AttachedProgram == program {
		return false, nil
	}
	return true, s.newProgramLocked(handle, program)
}

// newProgramLocked saves that program, or a program Highbay starts when
// program is empty, now runs as handle: the last report stops describing
// current work. The caller holds s.mu.
func (s *State) newProgramLocked(handle, program string) error {
	session := s.sessions[handle]
	session.AttachedProgram = program
	if session.LastReport != nil && !session.LastReport.Retired {
		session.LastReport = session.LastReport.retired()
	}
	return s.saveManagedSessionLocked(handle, session)
}

// managedTerminalLocked reads the one file that owns this role's live address.
func (s *State) managedTerminalLocked(handle string, agent agentRecord) string {
	if agent.Role == "guide" {
		return agent.Terminal
	}
	return s.sessions[handle].Terminal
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
		s.Record.Agents[handle] = before
		return err
	}
	return nil
}

// saveManagedSessionLocked writes one lifecycle change and restores the old
// value on error. The zero session removes the entry.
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
	if err := writeJSON(filepath.Join(s.Dir, managedSessionsName), s.sessions); err != nil {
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
