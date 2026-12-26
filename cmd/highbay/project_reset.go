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

// errNoProjectToReset refuses a reset in a folder where no project started.
var errNoProjectToReset = errors.New("this folder has no Highbay project")

// reset removes the saved state of the project in the current folder: its
// changes, builds, verification history, questions, settings, attachments
// and agent credentials. The project's files and every Git branch and commit
// stay. The next highbay in the folder starts a new project.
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
	// ask for the folder name. Nothing changes before the answer matches.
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
		return errors.New("run highbay reset in a terminal to confirm it; nothing was changed")
	}
	if _, err := fmt.Fprintf(stdout, "Type the folder name %q to confirm: ", name); err != nil {
		return err
	}
	answer, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if strings.TrimSuffix(strings.TrimSuffix(answer, "\n"), "\r") != name {
		return errors.New("the folder name did not match; nothing was changed")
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
	// The server can finish launching an agent it accepted while it stops,
	// so the listing that drives the agent stops is checked against the
	// preview before any agent is stopped.
	late := errors.New("an agent started for this project during the reset; nothing was stopped or removed. " +
		"Run highbay reset again to review it")
	if now.client != nil {
		if err := stopProjectServer(ctx, state, now.client); err != nil {
			return err
		}
		late = errors.New("an agent started for this project while its server was stopping. " +
			"Highbay's server for this project is stopped, but no agent was stopped and nothing was removed. " +
			"Run highbay reset again to review it, or run highbay to start the project again")
	}
	ended, err := stopProjectAgents(ctx, state, runtime.stopHerdr, func(agents []hc.Terminal) error {
		for _, term := range agents {
			if term.State != hc.StateFinished && !running.shows(term) {
				return late
			}
		}
		return nil
	})
	if errors.Is(err, late) {
		return err
	}
	if err != nil {
		return fmt.Errorf("stop the project's managed agents before the reset; nothing was removed: %w", err)
	}
	if err := state.Reset(ctx, lock, plan); err != nil {
		return err
	}
	report := "Highbay's saved state for " + state.Record.Directory + " is removed."
	switch len(ended) {
	case 0:
	case 1:
		report += " Ended 1 agent."
	default:
		report += fmt.Sprintf(" Ended %d agents.", len(ended))
	}
	_, err = fmt.Fprintln(stdout, report+" Run highbay in this folder to start a new project.")
	return err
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
// leaves and keeps, before the person confirms.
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
		pronoun := "them"
		if n == 1 {
			pronoun = "it"
		}
		removes = append(removes, countNoun(n, "saved working-copy review")+
			" (Highbay recovery actions for "+pronoun+" won't be available after reset)")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Reset Highbay for the project in %s. This cannot be undone.\n\n", directory)
	fmt.Fprintf(&b, "Removes: %s.\n", strings.Join(removes, "; "))
	if stops := running.describe(); stops != "" {
		fmt.Fprintf(&b, "Stops:   %s.\n", stops)
	}
	// Files a finished check left outside the project's private folders stay:
	// those Highbay verified but could not remove, and any that remain where
	// Highbay could not confirm the removal. Saved working-copy reviews also
	// leave any referenced working copies, Git staging state, and earlier
	// restoration-attempt folders untouched inside the repository.
	var leaves []string
	if n := len(scope.KeptCheckFiles); n > 0 {
		leaves = append(leaves, "temporary files from "+countNoun(n, "check")+" that Highbay couldn't remove")
	}
	if n := len(scope.UnconfirmedCheckFiles); n > 0 {
		leaves = append(leaves, "any temporary files that remain from "+countNoun(n, "check")+
			" whose removal Highbay couldn't confirm")
	}
	if n := len(scope.WorkingCopyReviews.Reviews); n > 0 {
		var roleFolders, prepFolders []string
		unlocated := 0
		for _, review := range scope.WorkingCopyReviews.Reviews {
			if review.Folder != "" && !slices.Contains(roleFolders, review.Folder) {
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
		if len(roleFolders) > 0 {
			leaves = append(leaves, "any working copy or Git staging state referenced by "+
				countNoun(n, "open working-copy review")+
				" (Git may still hold staged edits for "+quotedPaths(roleFolders)+
				" inside the repository's Git directory, and Git cleanup can remove missing worktree records)")
		} else {
			leaves = append(leaves, "any working copy or Git staging state referenced by "+
				countNoun(n, "open working-copy review")+
				" (Git may still hold staged edits inside the repository's Git directory, and Git cleanup can remove missing worktree records)")
		}
		if len(prepFolders) > 0 {
			leaves = append(leaves, countNoun(len(prepFolders), "earlier restoration attempt folder")+
				" left in place: "+quotedPaths(prepFolders))
		}
		if unlocated > 0 {
			leaves = append(leaves, "any files remaining from "+countNoun(unlocated, "earlier restoration attempt")+
				" whose folder Highbay couldn't locate")
		}
	}
	if scope.WorkingCopyReviews.Unreadable {
		leaves = append(leaves, "saved build state that Highbay couldn't read "+
			"(couldn't check for open working-copy reviews or earlier restoration attempt folders inside the repository's Git directory)")
	}
	if len(leaves) > 0 {
		fmt.Fprintf(&b, "Leaves:  %s.\n", strings.Join(leaves, "; "))
	}
	b.WriteString("Keeps:   the project's files, every Git branch and commit, your other projects and their agents, " +
		"and agent sessions you started yourself (they lose access to this project).\n\n")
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
