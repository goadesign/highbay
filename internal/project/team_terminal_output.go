// This file reads a selected agent's live terminal screen without attaching a viewer.
package project

import (
	"context"
	"errors"
	"slices"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/hc"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
)

// unicodeTerminalSpinners are common single-cell progress animation glyphs.
const unicodeTerminalSpinners = "⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏⠁⠂⠄⡀⢀⠠⠐⠈⣾⣽⣻⢿⡿⣟⣯⣷◐◓◑◒"

// ReadAgentTerminalOutput returns the last printable screen line from the
// registered agent's live Herdr terminal. The control plane validates the
// assignment, and this read never opens a terminal or sends it input.
func (s *Server) ReadAgentTerminalOutput(ctx context.Context, handle string) (genhighbay.AgentTerminalOutput, error) {
	ctx, span := otel.Tracer("highbay/project").Start(ctx, "highbay.project.read_agent_terminal_output")
	defer span.End()
	unavailable := func(err error) (genhighbay.AgentTerminalOutput, error) {
		if ctx.Err() != nil {
			return genhighbay.AgentTerminalOutput{}, ctx.Err()
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, "terminal read failed")
		return genhighbay.AgentTerminalOutput{}, genhighbay.MakeTeamUnavailable(
			errors.New("Could not read the agent's terminal."),
		)
	}
	// Check exact registration and labels before reading any terminal text.
	record, roles := s.currentTeam()
	index := slices.IndexFunc(roles, func(role teamRole) bool { return role.Handle == handle })
	if index < 0 {
		return genhighbay.AgentTerminalOutput{}, genhighbay.MakeNotFound(
			errors.New("The project has no registered agent with that handle."),
		)
	}
	client := s.team.terminals.connected()
	if client == nil {
		return unavailable(errors.New("no Herdr connection"))
	}
	role := roles[index]
	labels := map[string]string{labelProject: record.ID, labelRole: role.Role}
	if role.Role != "guide" {
		labels["chorus.handle"] = handle
	}
	// The project's single Architect can be attached by the owner from a
	// terminal that already belongs to an independent Chorus identity.
	terminals, err := client.List(ctx, hc.ListRequest{All: true, Labels: labels})
	if err != nil {
		return unavailable(err)
	}
	shell := s.team.dependencies.Shell
	live := slices.DeleteFunc(terminals, func(t hc.Terminal) bool {
		return t.Reason != "" || !hc.RoleRunning(t, shell)
	})
	if len(live) == 0 && len(terminals) > 0 {
		return genhighbay.NewAgentTerminalOutputNoOutput("stopped"), nil
	}
	if len(live) > 1 {
		return genhighbay.NewAgentTerminalOutputNoOutput("several_terminals"), nil
	}
	if len(live) == 0 {
		return genhighbay.NewAgentTerminalOutputNoOutput("no_terminal"), nil
	}
	before := live[0]
	text, err := client.ReadScreen(ctx, before.Address)
	if errors.Is(err, hc.ErrNotFound) {
		return genhighbay.NewAgentTerminalOutputNoOutput("stopped"), nil
	}
	if err != nil {
		return unavailable(err)
	}
	// Herdr can finish or release the terminal while the screen read is in
	// flight. A retained screen or a replacement process must not escape.
	after, err := client.Get(ctx, before.Address)
	if errors.Is(err, hc.ErrNotFound) {
		return genhighbay.NewAgentTerminalOutputNoOutput("stopped"), nil
	}
	if err != nil {
		return unavailable(err)
	}
	if after.Reason != "" || !hc.RoleRunning(after, shell) {
		return genhighbay.NewAgentTerminalOutputNoOutput("stopped"), nil
	}
	for key, value := range labels {
		if after.Labels[key] != value {
			return genhighbay.NewAgentTerminalOutputNoOutput("assignment_changed"), nil
		}
	}
	if before.PID != after.PID {
		return genhighbay.NewAgentTerminalOutputNoOutput("assignment_changed"), nil
	}
	if attachedHandle := after.Labels["chorus.handle"]; role.Role == "guide" &&
		attachedHandle != "" && attachedHandle != handle {
		roles = append(roles, teamRole{Role: role.Role, Handle: attachedHandle})
	}
	line := visibleTerminalLine(text, roles)
	if line == "" {
		return genhighbay.NewAgentTerminalOutputNoOutput("no_printable_output"), nil
	}
	return genhighbay.NewAgentTerminalOutputOutput(&genhighbay.AgentTerminalLine{Line: line}), nil
}

// visibleTerminalLine selects the bottom printable row, ignoring isolated
// spinner marks and changing registered handles into their project role labels.
func visibleTerminalLine(text string, roles []teamRole) string {
	rows := strings.Split(hc.PrintableText(text), "\n")
	for i := len(rows) - 1; i >= 0; i-- {
		line := strings.TrimSpace(rows[i])
		if strings.Trim(line, unicodeTerminalSpinners+" ") == "" ||
			len(line) == 1 && strings.ContainsRune(`|/-\`, rune(line[0])) {
			continue
		}
		return truncatePrintableLine(rewriteTerminalHandles(line, roles), observedActivityLimit)
	}
	return ""
}

// rewriteTerminalHandles replaces whole registered handles and their mentions,
// preserving surrounding punctuation and unknown handles.
func rewriteTerminalHandles(line string, roles []teamRole) string {
	var display strings.Builder
	for start := 0; start < len(line); {
		handleStart := start
		if line[start] == '@' && start+1 < len(line) {
			handleStart++
		}
		if !terminalHandleByte(line[handleStart]) {
			display.WriteByte(line[start])
			start++
			continue
		}
		end := handleStart + 1
		for end < len(line) && terminalHandleByte(line[end]) {
			end++
		}
		handle := line[handleStart:end]
		index := slices.IndexFunc(roles, func(role teamRole) bool { return role.Handle == handle })
		if index >= 0 {
			display.WriteString(roleTitle(roles[index].Role))
		} else {
			display.WriteString(line[start:end])
		}
		start = end
	}
	return display.String()
}

// terminalHandleByte identifies the ASCII token characters Chorus uses in handles.
func terminalHandleByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' ||
		b == '-' || b == '_'
}
