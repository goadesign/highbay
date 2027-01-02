// This file resets one project: after the person confirms the project folder
// in a terminal, it stops the project and removes what Highbay saved for it.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/abspath"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/goadesign/highbay/internal/project"
	"golang.org/x/term"
)

// stoppedScope is what resetting a project stops: its server, when running,
// and the live agents Highbay started for it. The preview shows it, and the
// reset refuses when more is running once the person confirmed.
type stoppedScope struct {
	// client reaches the running project server, or is nil when none runs.
	client *genproject.Client
	// agents are the live local terminals Highbay started for the project.
	agents []hc.Terminal
}

// resetOutcome describes what the command established about the saved project.
type resetOutcome int

const (
	// resetRemovalUnconfirmed leaves the removal outcome to the state's error.
	resetRemovalUnconfirmed resetOutcome = iota
	// resetProjectKept reports retention without suggesting a server launch.
	resetProjectKept
	// resetProjectReopenable can offer reopening when live work stopped.
	resetProjectReopenable
)

// errNoProjectToReset refuses a reset in a folder where no project started.
var errNoProjectToReset = errors.New("this folder has no Highbay project")

// reset removes the saved state of the project in the current folder: its
// changes, builds, verification history, questions, settings, attachments
// and agent credentials. The Architect's draft folder moves aside, so the
// next project can make its own. The project's files and every Git branch and
// commit stay.
func (runtime projectRuntime) reset(args []string, stdout io.Writer) (err error) {
	fs := flag.NewFlagSet("reset", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("reset takes no arguments")
	}
	// Finding the project only reads: it never creates or marks the folder
	// where Highbay keeps every project's saved state.
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	root, exists, err := runtime.existingOperatorRoot(cwd)
	if err != nil {
		return err
	}
	if !exists {
		return errNoProjectToReset
	}
	state, err := project.Discover(root, cwd)
	if err != nil {
		return err
	}
	if state.Record.ID == "" {
		return errNoProjectToReset
	}
	if err := refuseAgentFolder(state); err != nil {
		return err
	}

	// Show the exact project, what the reset removes, stops and keeps, then
	// ask for the folder name before shutdown or removal starts.
	inspect, cancel := context.WithTimeout(context.Background(), projectStopTimeout)
	plan, err := state.InspectReset(inspect)
	if err == nil {
		defer func() { err = errors.Join(err, plan.Close()) }()
	}
	var running stoppedScope
	if err == nil {
		running, err = runtime.inspectRunning(inspect, state)
	}
	cancel()
	if err != nil {
		return err
	}
	name := filepath.Base(state.Record.Directory)
	if _, err := fmt.Fprint(stdout, resetPreview(state.Record.Directory, plan.Scope, running)); err != nil {
		return err
	}
	in, interactive := runtime.consoleInput()
	if !interactive {
		return errors.New("the reset did not proceed. Run highbay reset in a terminal to confirm it")
	}
	if _, err := fmt.Fprintf(stdout, "Type the folder name %q to confirm: ", name); err != nil {
		return err
	}
	answer, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if strings.TrimSuffix(strings.TrimSuffix(answer, "\n"), "\r") != name {
		return errors.New("the folder name did not match. The reset did not proceed")
	}

	// Revalidate the confirmed project under its start lock and refuse
	// before stopping anything the preview did not show. Then stop the
	// project and remove its state.
	ctx, cancel := context.WithTimeout(context.Background(), projectStopTimeout)
	defer cancel()
	lock, err := state.Reopen(ctx, state.Record.ID)
	if errors.Is(err, project.ErrProjectReplaced) {
		return errors.New("the project was removed or replaced while you confirmed; nothing was removed. Run highbay reset again")
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	now, err := runtime.inspectRunning(ctx, state)
	if err != nil {
		return err
	}
	if !running.covers(now) {
		return errors.New("Highbay or one of its agents started for this project while you confirmed; nothing was stopped or removed. Run highbay reset again to review it")
	}
	if now.client != nil || len(now.agents) > 0 {
		if err := state.CheckResetWorkingCopyReviews(ctx, plan.Scope.WorkingCopyReviews); err != nil {
			if errors.Is(err, project.ErrResetScopeChanged) {
				return fmt.Errorf("%w. Reset stopped no server or agent. Reset kept the saved project and its checkouts. Run highbay reset again to review it", err)
			}
			return err
		}
	}
	// The server can finish launching an agent it accepted while it stops,
	// so the listing that drives the agent stops is checked against the
	// preview before any agent is stopped.
	late := errors.New("an agent started for this project after the reset preview")
	if now.client != nil {
		if err := stopProjectServer(ctx, state, now.client); err != nil {
			return resetFailure(fmt.Errorf("could not confirm that this project's server stopped: %w", err),
				false, 0, resetProjectKept)
		}
	}
	ended, err := stopProjectAgents(ctx, state, runtime.stopHerdr, func(agents []hc.Terminal) error {
		for _, term := range agents {
			if term.State != hc.StateFinished && !running.shows(term) {
				return late
			}
		}
		return nil
	})
	if err != nil {
		outcome := resetProjectKept
		// The shutdown owner returns these on their own only after saving
		// confirmed stops and releasing the writer lock without further errors.
		if _, cleanupOnly := err.(*terminalCleanupError); cleanupOnly || err == late {
			outcome = resetProjectReopenable
		}
		return resetFailure(err, now.client != nil, len(ended), outcome)
	}
	if err := state.Reset(ctx, lock, plan); err != nil {
		return resetFailure(err, now.client != nil, len(ended), resetRemovalUnconfirmed)
	}
	report := "Highbay's saved state for " + state.Record.Directory + " is removed."
	switch len(ended) {
	case 0:
	case 1:
		report += " Ended 1 agent."
	default:
		report += fmt.Sprintf(" Ended %d agents.", len(ended))
	}
	if to := plan.Scope.Draft.To; to != "" {
		report += " The Architect's old draft is in " + filepath.Join(state.Record.Directory, to) + "."
	}
	_, err = fmt.Fprintln(stdout, report)
	return err
}

// resetFailure adds the confirmed stops and the recovery the outcome supports.
func resetFailure(err error, stoppedServer bool, endedAgents int, outcome resetOutcome) error {
	var refusal *project.ResetRefusal
	if errors.As(err, &refusal) {
		outcome = resetProjectKept
		if refusal.CanReopen() {
			outcome = resetProjectReopenable
		}
	}
	var stopped []string
	if stoppedServer {
		stopped = append(stopped, "this project's server")
	}
	if endedAgents > 0 {
		stopped = append(stopped, countNoun(endedAgents, "managed agent"))
	}
	var details []string
	if len(stopped) > 0 {
		details = append(details, "Reset stopped "+strings.Join(stopped, " and ")+".")
	}
	if outcome != resetRemovalUnconfirmed {
		details = append(details, "Reset kept the saved project and its checkouts.")
		if outcome == resetProjectReopenable && len(stopped) > 0 {
			details = append(details, "Run highbay to reopen the project.")
		}
		if refusal == nil || !refusal.IncludesRecovery() {
			details = append(details, "To try the reset again, run highbay reset and review the current state.")
		}
	}
	if len(details) == 0 {
		return err
	}
	return fmt.Errorf("%w\n%s", err, strings.Join(details, " "))
}

// refuseAgentFolder refuses a reset from a folder Highbay keeps for its
// agents, such as a Builder's working copy or a test repair checkout, which
// project discovery maps to the project they serve.
func refuseAgentFolder(state *project.State) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	here, err := abspath.Stored(cwd)
	if err != nil {
		return err
	}
	inside, err := abspath.Within(state.Record.Directory, here)
	if err != nil {
		return err
	}
	if kind, _ := stdioWorkerRole(here); !inside || kind != controlplane.CallerGuide {
		return fmt.Errorf("run highbay reset in the project folder %s, not in a folder Highbay keeps for its agents", state.Record.Directory)
	}
	return nil
}

// inspectRunning reads what the reset would stop: the project server when
// it is running, and the live agents Highbay started for the project.
func (runtime projectRuntime) inspectRunning(ctx context.Context, state *project.State) (stoppedScope, error) {
	client, err := runningProjectClient(ctx, state)
	if err != nil {
		return stoppedScope{}, err
	}
	running := stoppedScope{client: client}
	herdr, err := runtime.stopHerdr(ctx)
	if err != nil || herdr == nil {
		return running, err
	}
	// A list without All holds only live terminals.
	listCtx, cancel := context.WithTimeout(ctx, companionProbeTimeout)
	terminals, err := herdr.List(listCtx, hc.ListRequest{})
	cancel()
	if err := errors.Join(err, herdr.Close()); err != nil {
		return stoppedScope{}, fmt.Errorf("list Highbay terminals in Herdr Core: %w", err)
	}
	running.agents = projectAgentTerminals(terminals, state.Record.ID)
	return running, nil
}

// covers reports whether everything running in now was already running when
// s was read, so the reset stops nothing the person was not shown.
func (s stoppedScope) covers(now stoppedScope) bool {
	if now.client != nil && s.client == nil {
		return false
	}
	for _, term := range now.agents {
		if !s.shows(term) {
			return false
		}
	}
	return true
}

// shows reports whether the agent term was running when s was read.
func (s stoppedScope) shows(term hc.Terminal) bool {
	return slices.ContainsFunc(s.agents, func(shown hc.Terminal) bool { return shown.Address == term.Address })
}

// resetPreview states the project folder and what the reset removes, stops,
// moves, leaves and keeps, plus any separate warning before the person
// confirms.
func resetPreview(directory string, scope project.ResetScope, running stoppedScope) string {
	removes := []string{"every change Highbay saved for this project, with its design, builds, " +
		"verification results and questions", "the credentials its agents use"}
	switch len(scope.Settings) {
	case 1:
		removes = append(removes, "its "+scope.Settings[0]+" settings")
	case 2:
		removes = append(removes, "its "+scope.Settings[0]+" and "+scope.Settings[1]+" settings")
	}
	if scope.Attachments > 0 {
		removes = append(removes, countNoun(scope.Attachments, "attached file"))
	}
	if len(scope.Checkouts) > 0 {
		removes = append(removes, countNoun(len(scope.Checkouts), "checkout")+" Highbay made (the commits stay in Git)")
	}
	if n := len(scope.WorkingCopyReviews.Reviews); n > 0 {
		removes = append(removes, countNoun(n, "saved working-copy review"))
	}
	if scope.WorkingCopyReviews.Unreadable {
		removes = append(removes, "the unreadable saved build state")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Reset Highbay for the project in %s. This cannot be undone.\n\n", directory)
	fmt.Fprintf(&b, "Removes: %s.\n", strings.Join(removes, "; "))
	if stops := running.describe(); stops != "" {
		fmt.Fprintf(&b, "Stops:   %s.\n", stops)
	}
	if draft := scope.Draft; draft != (controlplane.DraftMove{}) {
		fmt.Fprintf(&b, "Moves:   the Architect's draft folder from %s to %s in the project folder. "+
			"It can hold design edits that aren't saved anywhere else.\n", draft.From, draft.To)
	}
	// Files a finished check left outside the project's private folders stay:
	// those Highbay verified but could not remove, and any that remain where
	// Highbay could not confirm the removal. Saved working-copy reviews leave
	// any referenced working-copy files on disk, Git staging state inside the
	// repository's Git directory, and earlier restoration-attempt folders
	// untouched. Unreadable build.json is deleted with the project state, so
	// it never appears under Leaves.
	var checkLeaves []string
	if n := len(scope.KeptCheckFiles); n > 0 {
		checkLeaves = append(checkLeaves, "temporary files from "+countNoun(n, "check")+" that Highbay couldn't remove")
	}
	if n := len(scope.UnconfirmedCheckFiles); n > 0 {
		checkLeaves = append(checkLeaves, "any temporary files that remain from "+countNoun(n, "check")+
			" whose removal Highbay couldn't confirm")
	}
	var roleFolders, prepFolders []string
	unlocated := 0
	for _, review := range scope.WorkingCopyReviews.Reviews {
		if !slices.Contains(roleFolders, review.Folder) {
			roleFolders = append(roleFolders, review.Folder)
		}
		if review.PreparationFolder != "" && !slices.Contains(prepFolders, review.PreparationFolder) {
			prepFolders = append(prepFolders, review.PreparationFolder)
		}
		if review.PreparationUnlocated {
			unlocated++
		}
	}
	slices.Sort(roleFolders)
	slices.Sort(prepFolders)
	if n := len(scope.WorkingCopyReviews.Reviews); n > 0 {
		b.WriteString("Leaves:\n")
		for _, item := range checkLeaves {
			fmt.Fprintf(&b, "  - %s\n", item)
		}
		fmt.Fprintf(&b, "  - working-copy files on disk (if present) for: %s\n", quotedPaths(roleFolders))
		b.WriteString("  - any staged edits Git holds inside the repository's Git directory\n")
		if len(prepFolders) > 0 {
			fmt.Fprintf(&b, "  - %s on disk:\n", countNoun(len(prepFolders), "earlier restoration attempt folder"))
			for _, folder := range prepFolders {
				fmt.Fprintf(&b, "      %s\n", strconv.Quote(folder))
			}
		}
		if unlocated > 0 {
			fmt.Fprintf(&b, "  - any files remaining from %s whose folder Highbay couldn't locate\n",
				countNoun(unlocated, "earlier restoration attempt"))
		}
	} else if len(checkLeaves) > 0 {
		fmt.Fprintf(&b, "Leaves:  %s.\n", strings.Join(checkLeaves, "; "))
	}
	b.WriteString("Keeps:   the project's files, every Git branch and commit, your other projects and their agents, " +
		"and agent sessions you started yourself (they lose access to this project).\n")
	var warnings []string
	if len(scope.WorkingCopyReviews.Reviews) > 0 {
		warnings = append(warnings,
			"Reset removes access to Highbay recovery actions for open reviews.",
			"Save any uncommitted or staged edits before confirming; if a working-copy folder is missing, "+
				"later Git cleanup such as git worktree prune can discard its worktree record and staged edits.")
		if len(prepFolders) > 0 {
			warnings = append(warnings,
				"Check the restoration attempt paths listed above for files to keep before confirming.")
		}
		if unlocated > 0 {
			warnings = append(warnings,
				"Check the repository's Git directory for any unlocated restoration attempt folders with files to keep.")
		}
	}
	if scope.WorkingCopyReviews.Unreadable {
		warnings = append(warnings,
			"Highbay couldn't read this project's saved build state, so it couldn't check for "+
				"open working-copy reviews or earlier restoration attempt folders.",
			"Reset still deletes that record, and any saved working-copy reviews in it will be lost permanently.",
			"Before confirming, save any uncommitted or staged edits from Builder or Tester working copies, "+
				"and check git worktree list for missing folders whose staged edits later Git cleanup can discard.",
			"Also check the repository's Git directory for any earlier restoration attempt folders with files to keep.")
	}
	if len(warnings) > 0 {
		b.WriteString("\nWarning:\n")
		for _, line := range warnings {
			fmt.Fprintf(&b, "  %s\n", line)
		}
	}
	b.WriteString("\n")
	return b.String()
}

// describe names what the reset stops, such as "Highbay's server for this
// project, and its Architect and 2 Builders in Herdr", or "" for nothing.
func (s stoppedScope) describe() string {
	var roles []string
	counts := make(map[string]int)
	for _, term := range s.agents {
		role := project.ManagedTerminalRoleTitle(term)
		if counts[role] == 0 {
			roles = append(roles, role)
		}
		counts[role]++
	}
	for i, role := range roles {
		if counts[role] > 1 {
			roles[i] = fmt.Sprintf("%d %ss", counts[role], role)
		}
	}
	agents := ""
	switch len(roles) {
	case 0:
	case 1:
		agents = roles[0]
	default:
		agents = strings.Join(roles[:len(roles)-1], ", ") + " and " + roles[len(roles)-1]
	}
	switch {
	case s.client != nil && agents != "":
		return "Highbay's server for this project, and its " + agents + " in Herdr"
	case s.client != nil:
		return "Highbay's server for this project"
	case agents != "":
		return "this project's " + agents + " in Herdr"
	}
	return ""
}

// countNoun writes n and noun, adding "s" for more than one.
func countNoun(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// quotedPaths formats filesystem paths with strconv.Quote so spaces, quotes,
// newlines, and terminal control characters cannot spoof prompt lines.
func quotedPaths(paths []string) string {
	quoted := make([]string, len(paths))
	for i, p := range paths {
		quoted[i] = strconv.Quote(p)
	}
	return strings.Join(quoted, ", ")
}

// terminalConsoleInput opens a foreground question only on a real terminal.
func terminalConsoleInput() (io.Reader, bool) {
	return os.Stdin, term.IsTerminal(int(os.Stdin.Fd()))
}
