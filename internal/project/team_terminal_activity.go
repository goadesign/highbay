// This file projects known terminal observations for the project workspace.
package project

import (
	"path/filepath"
	"strings"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
)

// observedActivityLimit matches the browser contract's line length in runes.
const observedActivityLimit = 120

// terminalActivity describes the working role using a displayable terminal
// status or the name of an observed subprocess. The caller established that
// this terminal's status is working.
func terminalActivity(terminal hc.Terminal, launched *genhighbay.ManagedAgentLaunch, shell string) string {
	if status := terminal.Status; status != nil {
		if title := activityLine(status.Title); title != "" {
			return title
		}
		if message := activityLine(status.Msg); message != "" {
			return message
		}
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

// foregroundChorusWatch distinguishes a blocked terminal from a background
// watcher using the exact foreground command Herdr observed.
func foregroundChorusWatch(foreground *hc.Foreground) bool {
	return foreground != nil && len(foreground.Argv) >= 2 &&
		filepath.Base(foreground.Argv[0]) == "chorus" && foreground.Argv[1] == "watch"
}

// applyUnreportedWork supplements missing terminal status using work accepted
// by Highbay and the observed assignment. It cannot date a state transition.
func applyUnreportedWork(
	now time.Time, state *genhighbay.TeamRoleState, step *roleActivity,
	progress *controlplane.AcceptedRoleProgress, watching bool,
) {
	if step != nil && step.pending {
		state.State, state.Attention = "working", "none"
		if step.step == controlplane.WaitingForBuilderAssignment {
			state.State = "waiting"
		}
		return
	}
	if hasRecentRoleWork(now, step, progress) {
		state.State, state.Attention = "working", "none"
	} else if watching || state.Role != "guide" && state.Assignment == "no_work" {
		state.State, state.Attention = "waiting", "none"
	}
}

// hasRecentRoleWork uses only work observed by Highbay. A Chorus watcher or
// presence refresh is not work evidence.
func hasRecentRoleWork(now time.Time, step *roleActivity, progress *controlplane.AcceptedRoleProgress) bool {
	if step != nil && (step.pending || now.Sub(step.finishedAt) < teamSilentBound) {
		return true
	}
	if progress != nil {
		updatedAt, err := time.Parse(time.RFC3339, progress.Report.UpdatedAt)
		return err == nil && now.Sub(updatedAt) < teamSilentBound
	}
	return false
}

// activityLine converts a terminal string into one bounded line for the user's
// workspace, cutting cleanly on a word boundary before appending an ellipsis.
func activityLine(text string) string {
	return truncateWordSafe(text, observedActivityLimit)
}

// truncateWordSafe normalizes printable text to one line of at most limit runes.
// When truncation is required, it cuts at the last word boundary in the final
// two-thirds of the budget and appends "…" so prose never splits mid-word.
func truncateWordSafe(text string, limit int) string {
	line := strings.Join(strings.Fields(hc.PrintableText(text)), " ")
	return truncatePrintableLine(line, limit)
}

// truncatePrintableLine clips a single plain-text line at a nearby word
// boundary. Callers have already removed controls and chosen the line.
func truncatePrintableLine(line string, limit int) string {
	if limit <= 0 {
		return ""
	}
	count := 0
	cutIndex := -1
	for index := range line {
		if count == limit-1 {
			cutIndex = index
		}
		if count == limit {
			prefix := line[:cutIndex]
			if line[cutIndex] != ' ' {
				if lastSpace := strings.LastIndexByte(prefix, ' '); lastSpace > 0 && lastSpace >= len(prefix)/3 {
					prefix = prefix[:lastSpace]
				}
			}
			return strings.TrimRight(prefix, " ") + "…"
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
