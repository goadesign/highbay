// This file asks the restart questions and names the agents whose terminals
// they cover.
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/goadesign/highbay/internal/project"
	"golang.org/x/term"
)

// terminalConsoleInput opens a foreground question only on a real terminal.
func terminalConsoleInput() (io.Reader, bool) {
	return os.Stdin, term.IsTerminal(int(os.Stdin.Fd()))
}

// nameUpgradeAgents uses the launch client's display name and the existing
// project status for service-scoped Builder names when available.
func nameUpgradeAgents(
	ctx context.Context, client *genproject.Client, silent []hc.Terminal,
) []upgradeAgent {
	var roles []*genproject.RoleStatus
	if slices.ContainsFunc(silent, func(terminal hc.Terminal) bool {
		return terminal.Labels["highbay.role"] == "builder"
	}) {
		status, err := client.Status(ctx)
		if err == nil {
			roles = status.Roles
		}
	}
	agents := make([]upgradeAgent, len(silent))
	for i, terminal := range silent {
		role := project.ManagedTerminalRoleTitle(terminal)
		handle := terminal.Labels["chorus.handle"]
		for _, state := range roles {
			if state.Handle == handle && state.Role == "builder" && state.ServiceKey != nil {
				key := strings.Join(strings.Fields(hc.PrintableText(*state.ServiceKey)), " ")
				if key != "" {
					role += " (" + key + ")"
				}
				break
			}
		}
		agent := upgradeAgent{terminal: terminal, role: role}
		for _, known := range codingClients {
			if known.key == terminal.Labels["highbay.launch.client"] {
				agent.client = known.title
				break
			}
		}
		agents[i] = agent
	}
	return agents
}

// closeAnswer is the word the person types to close the terminals of agents
// that never reported whether they are busy. A y or yes, as the restart
// question takes, never closes a terminal.
const closeAnswer = "close"

// confirmSilentAgentClose asks whether to close the terminals of the named
// agents and restart. Only the typed word closeAnswer agrees; Enter, any
// other answer, or EOF cancels, closing nothing.
func confirmSilentAgentClose(in *bufio.Reader, out io.Writer, agents []upgradeAgent) error {
	describe, pronoun := describeSilentAgents(agents)
	object, subject := "its terminal", "it's"
	if pronoun == "them" {
		object, subject = "their terminals", "they're"
	}
	if _, err := fmt.Fprintf(out, "%s Type %s to close %s and restart Highbay, or press Enter to cancel: ",
		describe, closeAnswer, object); err != nil {
		return err
	}
	line, err := in.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("read Highbay restart confirmation: %w", err)
	}
	if err == nil && strings.EqualFold(strings.TrimSpace(line), closeAnswer) {
		return nil
	}
	return fmt.Errorf("This build wasn't started, and no terminal was closed. When %s waiting for you, run this same command again and type %s",
		subject, closeAnswer)
}

// confirmEarlierServerRestart asks once to restart a server whose build
// cannot switch builds while it runs, naming what the restart loses. A
// decline or EOF leaves everything running.
func confirmEarlierServerRestart(in *bufio.Reader, out io.Writer) error {
	if _, err := fmt.Fprint(out, "The running project server can't switch to this build while it runs. "+
		"Restarting it on this build signs out open Highbay pages and forgets a model chosen on the page "+
		"and model settings from other shells. Your saved project is kept, "+
		"and Highbay closes no agent's terminal without asking. Restart now? [y/N] "); err != nil {
		return err
	}
	line, err := in.ReadString('\n')
	if errors.Is(err, io.EOF) {
		return errEarlierServerKept
	}
	if err != nil {
		return fmt.Errorf("read Highbay restart confirmation: %w", err)
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return nil
	default:
		return errEarlierServerKept
	}
}

// describeSilentAgents groups agents using the same client and names
// each role and client separately when the clients differ.
func describeSilentAgents(agents []upgradeAgent) (sentence, object string) {
	names := make([]string, len(agents))
	client := agents[0].client
	sharedClient := client != "" && !slices.ContainsFunc(agents, func(agent upgradeAgent) bool {
		return agent.client != client
	})
	for i, agent := range agents {
		names[i] = agent.role
		if !sharedClient {
			names[i] = agent.displayName()
		}
	}
	slices.Sort(names)
	if len(agents) == 1 {
		if sharedClient {
			return "The " + names[0] + " runs in " + client + ", which doesn't report whether it's busy.", "it"
		}
		return "The " + names[0] + " doesn't report whether it's busy.", "it"
	}
	if sharedClient {
		return "The " + joinAgentNames(names) + " run in " + client +
			", which doesn't report whether they're busy.", "them"
	}
	return "The " + joinAgentNames(names) + " don't report whether they're busy.", "them"
}

// approvedAgentNotice reports only terminals the launcher closed with consent.
func approvedAgentNotice(agents []upgradeAgent) string {
	names := make([]string, len(agents))
	for i, agent := range agents {
		names[i] = agent.displayName()
	}
	slices.Sort(names)
	terminals := "terminal"
	if len(agents) > 1 {
		terminals = "terminals"
	}
	return "Closed the " + terminals + " of the " + joinAgentNames(names) + " as you asked."
}

// joinAgentNames renders the final conjunction for one or more named roles.
func joinAgentNames(names []string) string {
	if len(names) == 1 {
		return names[0]
	}
	if len(names) == 2 {
		return names[0] + " and " + names[1]
	}
	return strings.Join(names[:len(names)-1], ", ") + ", and " + names[len(names)-1]
}

// displayName identifies the same role and client in the prompt and result.
func (agent upgradeAgent) displayName() string {
	if agent.client == "" {
		return agent.role
	}
	return agent.role + " (" + agent.client + ")"
}
