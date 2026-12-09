// This file projects known terminal observations for the project workspace.
package project

import (
	"path/filepath"
	"strings"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/hc"
)

// observedActivityLimit matches the browser contract's line length in runes.
const observedActivityLimit = 120

// terminalActivity describes the working role using a displayable terminal
// status or the name of an observed subprocess. The caller established that
// this terminal's status is working.
func terminalActivity(terminal hc.Terminal, launched *genhighbay.ManagedAgentLaunch, shell string) string {
	if title := activityLine(terminal.Status.Title); title != "" {
		return title
	}
	if message := activityLine(terminal.Status.Msg); message != "" {
		return message
	}
	foreground := terminal.Foreground
	if launched == nil || foreground == nil || foreground.PID <= 0 || terminal.PID == 0 ||
		uint32(foreground.PID) == terminal.PID || len(terminal.Argv) == 0 {
		return ""
	}
	name := activityLine(filepath.Base(foreground.Name))
	if name == "" || name == "." || name == string(filepath.Separator) || hc.IsShell(name, shell) ||
		strings.EqualFold(name, launched.Client) || strings.EqualFold(name, filepath.Base(terminal.Argv[0])) {
		return ""
	}
	return activityLine("Running " + name)
}

// activityLine converts a terminal string into one bounded line for the user's
// workspace. It truncates after whole characters, matching Goa validation.
func activityLine(text string) string {
	line := strings.Join(strings.Fields(hc.PrintableText(text)), " ")
	count := 0
	for index := range line {
		if count == observedActivityLimit {
			return strings.TrimSpace(line[:index])
		}
		count++
	}
	return line
}

// statusWord returns the state word that changes the terminal's elapsed time.
func statusWord(status *hc.Status) string {
	if status == nil {
		return ""
	}
	return status.State
}

// terminalTime converts a timestamp supplied by Herdr, where zero is unknown.
func terminalTime(milliseconds uint64) time.Time {
	if milliseconds == 0 {
		return time.Time{}
	}
	return time.UnixMilli(int64(milliseconds))
}
