// This file saves which managed session is bound to each project agent.
package project

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/goadesign/highbay/internal/hc"
)

type (
	// managedTerminalBinding identifies one saved managed session.
	managedTerminalBinding struct {
		address string
		handle  string
		role    string
	}
)

// RecordStoppedManagedTerminals records the exact managed terminals a CLI
// command confirmed ended. The caller holds the start lock and idle card
// store; reloading preserves changes made by the previous server.
func (s *State) RecordStoppedManagedTerminals(ended []hc.Terminal) error {
	if len(ended) == 0 {
		return nil
	}
	return s.updateStoppedBindings(func(disk *Record) bool {
		changed := false
		for _, terminal := range ended {
			if terminal.Labels[labelProject] != disk.ID || terminal.Labels[labelManaged] != "true" {
				continue
			}
			handle := terminal.Labels["chorus.handle"]
			agent, registered := disk.Agents[handle]
			if !registered || agent.Role != terminal.Labels[labelRole] || agent.ManagedStopped {
				continue
			}
			if agent.Terminal != "" && agent.Terminal != terminal.Address {
				continue
			}
			agent.Terminal, agent.ManagedStopped = "", true
			disk.Agents[handle] = agent
			changed = true
		}
		return changed
	})
}

// ReleaseUnavailableManagedBindings retires saved bindings when the operator
// stops Highbay without an installed Core client. The CLI has no evidence
// that the terminals ended. Keeping their addresses would prevent a later
// editor session from attaching without Core.
func (s *State) ReleaseUnavailableManagedBindings() error {
	return s.updateStoppedBindings(func(disk *Record) bool {
		changed := false
		for handle, agent := range disk.Agents {
			if agent.Terminal == "" {
				continue
			}
			agent.Terminal, agent.ManagedStopped = "", true
			disk.Agents[handle] = agent
			changed = true
		}
		return changed
	})
}

// updateStoppedBindings reopens the record while the CLI has the writer locks
// so ending terminal ownership preserves everything the old server saved.
func (s *State) updateStoppedBindings(update func(*Record) bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := filepath.Join(s.Dir, "project.json")
	var disk Record
	if err := readJSON(path, &disk); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if !update(&disk) {
		return nil
	}
	if err := writeJSON(path, disk); err != nil {
		return err
	}
	s.Record = disk
	return nil
}

// bindAgentSession saves the exact address of a new managed session, or
// releases the managed binding when an editor session takes the role.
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
	if agent.Terminal == terminal && !agent.ManagedStopped {
		return nil
	}
	before := agent
	agent.Terminal, agent.ManagedStopped = terminal, false
	s.Record.Agents[handle] = agent
	if err := s.save(); err != nil {
		s.Record.Agents[handle] = before
		return err
	}
	return nil
}

// managedTerminalBindings lists the saved sessions for terminal reconciliation.
func (s *State) managedTerminalBindings() []managedTerminalBinding {
	s.mu.Lock()
	defer s.mu.Unlock()
	var bound []managedTerminalBinding
	for handle, agent := range s.Record.Agents {
		if agent.Terminal != "" {
			bound = append(bound, managedTerminalBinding{address: agent.Terminal, handle: handle, role: agent.Role})
		}
	}
	return bound
}

// confirmManagedTerminalEnded records the end of the exact bound terminal.
// A delayed event cannot change a role whose terminal was replaced.
func (s *State) confirmManagedTerminalEnded(terminal string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var (
		changed  bool
		previous = make(map[string]agentRecord)
	)
	for handle, agent := range s.Record.Agents {
		if agent.Terminal == "" || agent.Terminal != terminal {
			continue
		}
		previous[handle] = agent
		agent.Terminal, agent.ManagedStopped = "", true
		s.Record.Agents[handle] = agent
		changed = true
	}
	if !changed {
		return nil
	}
	if err := s.save(); err != nil {
		for handle, agent := range previous {
			s.Record.Agents[handle] = agent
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
