// This file lets the interactive highbay command run its own build in the
// project server's process when another build runs it: the server checks
// both builds, hands its browser sign-ins and model settings to this build,
// and keeps its process.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"

	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/project"
)

// serverInstance is one lifetime of a project server as a launcher observed
// it: the record it published, whose management credential is new on every
// start, and the identity it answered under that credential.
type serverInstance struct {
	running  project.Running
	identity *genproject.ProjectIdentity
}

// switchBuildStep is how the person switches the project to the build they
// ran when Highbay leaves the running server on its own build. It names the
// command they ran rather than highbay, which may start another executable.
const switchBuildStep = "To switch, wait for its work to finish, run highbay stop, then run this same command again"

// errServerChanged reports that the server lifetime or build a launcher
// observed is gone before the launcher acted on it.
var errServerChanged = errors.New("The running project server changed while Highbay was checking it. Highbay changed nothing. Run this same command again")

// Results of a replacement the server accepted. None claims the project is
// unchanged, and none starts a server: the person reopens the project.
var (
	// errReplacementStopped reports that no server holds the project once the
	// accepted replacement has ended.
	errReplacementStopped = errors.New("The project server stopped while starting this build. " +
		"Your saved project is kept. Sign-ins in open pages, a model chosen on the page and model settings from other shells were not kept. " +
		"Run this same command again to open the project on this build")
	// errReplacementTakenOver reports that another process serves the project
	// once the accepted replacement has ended.
	errReplacementTakenOver = errors.New("The project server stopped while starting this build, " +
		"and another highbay command opened the project. Your saved project is kept. " +
		"Sign-ins in open pages, a model chosen on the page and model settings from other shells were not kept. " +
		"Run this same command again to open the project")
	// errReplacementReverted reports that the server's process came back on
	// the build it ran before.
	errReplacementReverted = errors.New("This build wasn't started: the project server is running its previous build again. " +
		"The project is still running. " + switchBuildStep)
	// errReplacementUnconfirmed reports that no answer within
	// updateRestartTimeout tells the replacement's outcome.
	errReplacementUnconfirmed = errors.New("Highbay could not confirm that the project server started this build. " +
		"Run this same command again to check")
)

// replaceRunningBuild asks the project server, which another build runs, to
// become this command's build, and attaches to it once the handoff has
// finished. The request names the build this command observed and its own
// build; the server refuses unless it runs the first and its installed path
// holds the second. On acceptance the server holds the project's start lock
// until the replacement has published its record or the process has ended,
// so this command waits for that lock instead of starting a server, and then
// compares the process, credential and build that answer. The switch never
// starts or stops a server.
func replaceRunningBuild(
	ctx context.Context, state *project.State, out io.Writer,
) (*genproject.Client, error) {
	own, err := project.BuildIdentity()
	if err != nil {
		return nil, err
	}
	client := projectClient(state)
	check, cancelCheck := context.WithTimeout(ctx, projectStopTimeout)
	defer cancelCheck()
	before, err := observeServer(check, state, client)
	if err != nil {
		return nil, err
	}
	if before.identity.Build == own {
		// Another highbay command switched it since this one looked.
		return client, nil
	}
	err = client.ReplaceBuild(check, &genproject.ReplaceBuildPayload{Running: before.identity.Build, Next: own})
	cancelCheck()
	var refused *genproject.BuildReplacementRefusal
	switch {
	case errors.As(err, &refused):
		return nil, buildReplacementRefused(refused.Cause)
	case err != nil:
		return nil, fmt.Errorf("Highbay could not confirm that the running project server took this build. Run this same command again to check: %w", err)
	}
	if err := awaitReplacement(ctx, state, client, before, own); err != nil {
		return nil, err
	}
	_, err = fmt.Fprintln(out, "Restarted Highbay with the current build.")
	return client, err
}

// observeServer reads the published record, the identity and the record
// again, so the identity is known to come from the server lifetime that
// published that record.
func observeServer(ctx context.Context, state *project.State, client *genproject.Client) (serverInstance, error) {
	running, err := state.ReadRunning()
	if err != nil {
		return serverInstance{}, err
	}
	identity, err := confirmProject(ctx, state, client)
	if err != nil {
		return serverInstance{}, err
	}
	again, err := state.ReadRunning()
	if err != nil {
		return serverInstance{}, err
	}
	if again != running {
		return serverInstance{}, errServerChanged
	}
	return serverInstance{running: running, identity: identity}, nil
}

// awaitReplacement waits for the project's start lock, which the server holds
// from accepting the replacement until the replacement has published its
// record or the process has ended, and reports which happened: this build
// answers in the same process, the same process answers on its previous
// build, another process answers, or nothing does.
func awaitReplacement(
	ctx context.Context, state *project.State, client *genproject.Client, before serverInstance, own string,
) (err error) {
	wait, cancel := context.WithTimeout(ctx, updateRestartTimeout)
	defer cancel()
	lock, err := state.StartLock(wait)
	if err != nil {
		if wait.Err() != nil {
			return errReplacementUnconfirmed
		}
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	inUse, err := controlplane.CardStoreInUse(state.CardsDir())
	if err != nil {
		return err
	}
	if !inUse {
		return errReplacementStopped
	}
	after, err := observeServer(wait, state, client)
	if errors.Is(err, errServerChanged) {
		// Its advice is for a server nothing has asked to change yet.
		return errReplacementUnconfirmed
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errReplacementUnconfirmed, err)
	}
	switch {
	case after.running.PID != before.running.PID:
		return errReplacementTakenOver
	case after.running.ManagementCredential == before.running.ManagementCredential:
		// The lifetime that accepted still answers, so it never handed over.
		return errReplacementUnconfirmed
	case after.identity.Build == own:
		return nil
	case after.identity.Build == before.identity.Build:
		return errReplacementReverted
	}
	return errReplacementUnconfirmed
}

// buildReplacementRefused maps a replace_build refusal to the next step. The
// server changed nothing before refusing.
func buildReplacementRefused(cause string) error {
	switch cause {
	case "installed_differs":
		return errors.New("This build wasn't started: it doesn't match the copy at the project server's original location. " +
			"The project is still running. " + switchBuildStep)
	case "in_progress":
		return errors.New("Highbay is already updating the project server or switching its build. Run this same command again when it finishes")
	case "execute_denied":
		return errors.New("This build wasn't started: this system did not allow the project server to run it. " +
			"The project is still running. To switch, run highbay stop, then run this same command again")
	case "execute_check_unavailable":
		return errors.New("This build wasn't started: the project server could not check that this system allows it to run it. " +
			"The project is still running. To switch, run highbay stop, then run this same command again")
	case "handoff_failed":
		return errors.New("This build wasn't started: the project server could not pass its open pages' sign-ins and model settings to it. " +
			"The project is still running. To switch, run highbay stop, then run this same command again")
	case "work_state_unknown":
		return errors.New("Highbay could not confirm what work the project server owns. Check the project, then run this same command again")
	case "build_changed":
		return errors.New("The running Highbay build changed while it was being checked. Run this same command again")
	}
	work := project.BlockedWorkPhrase(cause)
	if work == "" {
		return errors.New("Highbay could not confirm an idle project. Check its current work and run this same command again")
	}
	return fmt.Errorf("Highbay cannot restart while %s. Run this same command again when it finishes", work)
}
