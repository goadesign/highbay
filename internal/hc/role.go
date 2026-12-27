// This file tells a terminal running an agent from one sitting at an idle
// shell prompt.

package hc

import (
	"path/filepath"
	"strings"
)

// idleShells are the command interpreters that, sitting in a terminal's
// foreground without a command to run, mean no agent is running there.
var idleShells = []string{"sh", "bash", "zsh", "fish", "dash", "ksh", "csh", "tcsh", "nu", "pwsh", "xonsh", "elvish"}

// RoleRunning reports whether a terminal still holds a role because its
// program is running, starting, or recovering. shell is the user's login
// shell, normally the SHELL environment variable.
//
// A live terminal without a known foreground holds the role. Once its
// program starts, a reported idle shell releases the role. An idle shell's
// argv[0] base name, with leading dashes removed, matches a known shell or the
// configured login shell. A -c or single-dash flag group containing c (such
// as -lic) in argv[1] or argv[2] means the shell is running a command.
func RoleRunning(t Terminal, shell string) bool {
	if t.State != StateLive {
		return false
	}
	if t.ProgramStarting() || t.Foreground == nil {
		return true
	}
	argv := t.Foreground.Argv
	if len(argv) == 0 || argv[0] == "" {
		return true
	}
	if !IsShell(argv[0], shell) {
		return true
	}
	for _, arg := range argv[1:min(len(argv), 3)] {
		if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.Contains(arg[1:], "c") {
			return true
		}
	}
	return false
}

// IsShell identifies a known command interpreter or the user's configured shell.
func IsShell(program, shell string) bool {
	name := shellName(program)
	if shell != "" && name == shellName(shell) {
		return true
	}
	for _, candidate := range idleShells {
		if name == candidate {
			return true
		}
	}
	return false
}

// ProgramStarting reports that Core may still start the program at this
// live address. It covers both an initial spawn and recovery after a loss.
func (t Terminal) ProgramStarting() bool {
	return t.State == StateLive && t.Reason == "spawn_pending" || t.ProgramRecovering()
}

// ProgramRecovering reports the live record Core keeps between Lost and
// Restarted. The old process ended, but its terminal may resume the agent
// or start a shell. A finished terminal never recovers.
func (t Terminal) ProgramRecovering() bool {
	return t.State == StateLive && t.PID == 0 && t.Reason != "" && t.Reason != "spawn_pending"
}

// shellName reduces a program path or a login shell's argv[0] ("-zsh") to its
// bare name.
func shellName(program string) string {
	return strings.TrimLeft(filepath.Base(strings.TrimLeft(program, "-")), "-")
}
