// This file stops one project server and its Highbay-managed local agents.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/goadesign/highbay/internal/project"
)

// stop ends this project's server and the local agents Highbay launched for it.
func (runtime projectRuntime) stop(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("stop", flag.ContinueOnError)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("stop takes no arguments")
	}
	state, err := runtime.discover()
	if err != nil {
		return err
	}
	if state.Record.ID == "" {
		return errors.New("this folder has no Highbay project")
	}
	ctx, cancel := context.WithTimeout(context.Background(), projectStopTimeout)
	defer cancel()
	return runtime.stopProject(ctx, state, stdout)
}

// stopProject holds the start lock from the server check through agent cleanup.
func (runtime projectRuntime) stopProject(ctx context.Context, state *project.State, stdout io.Writer) (err error) {
	lock, err := state.StartLock(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	client, err := runningProjectClient(ctx, state)
	if err != nil {
		return err
	}
	var changeTitle string
	if client != nil {
		// Read the current change for the stop summary if status answers within two seconds.
		statusCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		status, err := client.Status(statusCtx)
		cancel()
		if err == nil {
			changeTitle = status.ChangeTitle
		}
		if err := stopProjectServer(ctx, state, client); err != nil {
			return err
		}
	}
	ended, err := stopProjectAgents(ctx, state, runtime.stopHerdr, admitEveryAgent)
	if err != nil {
		return fmt.Errorf("finish stopping the project's managed agents: %w", err)
	}

	var report strings.Builder
	if client == nil {
		report.WriteString("Highbay is stopped.")
	} else {
		report.WriteString("Highbay stopped.")
	}
	switch len(ended) {
	case 0:
	case 1:
		report.WriteString(" Ended 1 agent.")
	default:
		fmt.Fprintf(&report, " Ended %d agents.", len(ended))
	}
	if changeTitle != "" {
		fmt.Fprintf(&report, "\nCurrent change %q.", changeTitle)
	}
	_, err = fmt.Fprintln(stdout, report.String())
	return err
}

// stopState stops state's running project server in order under its start lock,
// returning true when a running server was stopped and false when none was running.
func (runtime projectRuntime) stopState(ctx context.Context, state *project.State) (stopped bool, err error) {
	lock, err := state.StartLock(ctx)
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	client, err := runningProjectClient(ctx, state)
	if err != nil || client == nil {
		return false, err
	}
	err = stopProjectServer(ctx, state, client)
	return err == nil, err
}

// projectAgentTerminals keeps the local terminals Highbay started for the
// project projectID. Highbay stop and reset end only these; a session the
// person started and another project's agents are never among them.
func projectAgentTerminals(terminals []hc.Terminal, projectID string) []hc.Terminal {
	var owned []hc.Terminal
	for _, term := range terminals {
		if hc.IsLocal(term.Address) && managedAgentProject(term) == projectID {
			owned = append(owned, term)
		}
	}
	return owned
}

// admitEveryAgent lets stopProjectAgents end every agent it lists for the
// project, as highbay stop does.
func admitEveryAgent([]hc.Terminal) error {
	return nil
}

// runningProjectClient verifies the writer's identity before a management call.
// It returns nil when no process holds the project store.
func runningProjectClient(ctx context.Context, state *project.State) (*genproject.Client, error) {
	inUse, err := controlplane.CardStoreInUse(state.CardsDir())
	if err != nil || !inUse {
		return nil, err
	}
	client := projectClient(state)
	if _, err := confirmProject(ctx, state, client); err != nil {
		return nil, fmt.Errorf("%s: %w", projectHolder(state), err)
	}
	return client, nil
}

// stopProjectServer waits for the authenticated server to release the card store.
// The caller holds the start lock so a normal launch cannot replace this server.
func stopProjectServer(ctx context.Context, state *project.State, client *genproject.Client) error {
	if err := client.Stop(ctx); err != nil {
		return err
	}
	return waitForProjectStop(ctx, state)
}

// waitForProjectStop waits for ordered shutdown to release the writer lock.
// The caller holds the start lock so a normal launch cannot replace the owner.
func waitForProjectStop(ctx context.Context, state *project.State) error {
	for {
		held, err := controlplane.CardStoreInUse(state.CardsDir())
		if err != nil {
			return err
		}
		if !held {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("server has not finished stopping: %w", ctx.Err())
		case <-time.After(25 * time.Millisecond):
		}
	}
}

// dialHerdrForProjectStop connects to the same local Core that down uses.
// An installation without hc cannot have agents to end through this command.
func dialHerdrForProjectStop(ctx context.Context) (herdrDownClient, error) {
	program, installed, err := findInstalledCompanion("hc")
	if err != nil || !installed {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, companionProbeTimeout)
	defer cancel()
	client, err := dialHerdrCore(ctx, program, os.Environ())
	if err != nil {
		return nil, fmt.Errorf("connect to Herdr Core: %w", err)
	}
	return client, nil
}

// stopProjectAgents ends only the project's Highbay-launched local
// terminals and records confirmed ends after the project server releases the
// card store. The caller holds the start lock. admit sees the project's
// terminals in the listing that drives the stops, finished ones included, and
// an error from it stops before any is removed. A refusal or terminal record
// removal error is returned on its own only if the other shutdown steps succeed.
func stopProjectAgents(
	ctx context.Context, state *project.State,
	dial func(context.Context) (herdrDownClient, error),
	admit func(agents []hc.Terminal) error,
) (ended []hc.Terminal, err error) {
	var refusal error
	idle, err := controlplane.WithIdleCardStore(state.CardsDir(), func() (err error) {
		var confirmed []hc.Terminal
		defer func() { err = errors.Join(err, state.RecordStoppedManagedTerminals(confirmed)) }()
		client, err := dial(ctx)
		if err != nil {
			return err
		}
		if client == nil {
			return state.ReleaseUnavailableManagedBindings()
		}
		defer func() { err = errors.Join(err, client.Close()) }()
		listCtx, cancel := context.WithTimeout(ctx, companionProbeTimeout)
		terminals, err := client.List(listCtx, hc.ListRequest{All: true})
		cancel()
		if err != nil {
			return fmt.Errorf("list Highbay terminals in Herdr Core: %w", err)
		}
		agents := projectAgentTerminals(terminals, state.Record.ID)
		if err := admit(agents); err != nil {
			refusal = err
			return nil
		}
		for _, term := range agents {
			stopped, err := removeHighbayTerminal(ctx, client, term)
			if stopped {
				ended = append(ended, term)
			}
			if stopped || err == nil {
				confirmed = append(confirmed, term)
			}
			var removal *terminalCleanupError
			if errors.As(err, &removal) {
				refusal = err
				return nil
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return ended, errors.Join(refusal, err)
	}
	if !idle {
		return ended, errors.New("project restarted during shutdown")
	}
	return ended, refusal
}
