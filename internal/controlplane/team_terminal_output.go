// This file authorizes a terminal screen read for the owner viewing one exact assignment.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// GetAgentTerminalOutput returns one line only while the selected assignment
// still belongs to that agent. A stale selection or an ended session returns a
// no-output reason. An unknown handle is not_found. The request owns the read.
func (c *ControlPlane) GetAgentTerminalOutput(
	ctx context.Context, p *genhighbay.GetAgentTerminalOutputPayload,
) (*genhighbay.GetAgentTerminalOutputResult, error) {
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return nil, err
	}
	noOutput := func(reason genhighbay.AgentTerminalAbsence) *genhighbay.GetAgentTerminalOutputResult {
		return &genhighbay.GetAgentTerminalOutputResult{
			Reading: genhighbay.NewAgentTerminalOutputNoOutput(reason),
		}
	}
	reason, err := c.agentTerminalAssignment(ctx, team, p)
	if err != nil {
		return nil, err
	}
	if reason != "" {
		return noOutput(reason), nil
	}
	reading, err := team.ReadAgentTerminalOutput(ctx, p.AgentHandle)
	if err != nil {
		return nil, err
	}
	// A worker can change assignments while Herdr formats its screen.
	// Discard a line that no longer belongs to the open detail.
	if _, hasLine := reading.AsOutput(); hasLine {
		reason, err = c.agentTerminalAssignment(ctx, team, p)
		if err != nil {
			return nil, err
		}
		if reason != "" {
			return noOutput(reason), nil
		}
	}
	return &genhighbay.GetAgentTerminalOutputResult{Reading: reading}, nil
}

// agentTerminalAssignment verifies the selected assignment against the
// observed agent and its current saved work without reading a terminal screen.
func (c *ControlPlane) agentTerminalAssignment(
	ctx context.Context, team Team, p *genhighbay.GetAgentTerminalOutputPayload,
) (genhighbay.AgentTerminalAbsence, error) {
	workspace, err := team.ReadWorkspaceTeam(ctx)
	if err != nil {
		return "", err
	}
	at := slices.IndexFunc(workspace.Snapshot.Roles, func(role *genhighbay.TeamRoleState) bool {
		return role.Handle == p.AgentHandle
	})
	if at < 0 {
		return "", genhighbay.MakeNotFound(errors.New("The project has no registered agent with that handle."))
	}
	role := workspace.Snapshot.Roles[at]
	if role.Availability == "stopped" {
		return "stopped", nil
	}
	if !role.HasTerminal {
		return "no_terminal", nil
	}
	facts := workspace.ObservedWork[role.Handle]
	var matches bool
	if changeID, architect := p.Assignment.AsArchitect(); architect {
		matches, err = c.architectTerminalAssignment(role, facts.LaunchTask, string(changeID))
	} else {
		matches, err = c.workerTerminalAssignment(role, facts, p.Assignment)
	}
	if err != nil {
		return "", fmt.Errorf("read the agent's assignment: %w", err)
	}
	if !matches {
		return "assignment_changed", nil
	}
	return "", nil
}

// architectTerminalAssignment checks the scoped saved launch only until the
// Architect has reported work for a change.
func (c *ControlPlane) architectTerminalAssignment(
	role *genhighbay.TeamRoleState, launch ArchitectTask, changeID string,
) (bool, error) {
	if role.Role != "guide" {
		return false, nil
	}
	if active := workspaceAgentChange(role, launch, false, nil); active != "" {
		return active == changeID, nil
	}
	if launch.ChangeID != changeID {
		return false, nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	record, found, err := c.cards.load(changeID)
	if err != nil {
		return false, err
	}
	if found {
		return record.owner == c.team.Owner &&
			workspaceAgentChange(role, launch, false, record.firstUnfinishedDesignUpdate()) == changeID, nil
	}
	brief, pending, err := c.cards.loadBrief(changeID)
	if err != nil {
		return false, err
	}
	return workspaceAgentChange(role, launch, pending && brief.Owner == c.team.Owner, nil) == changeID, nil
}

// workerTerminalAssignment checks the current accepted target and, for a
// Builder, the worker slot's saved service. A cached observation cannot
// authorize the previous target or the previous service.
func (c *ControlPlane) workerTerminalAssignment(
	role *genhighbay.TeamRoleState, facts ObservedWorkspaceWork, assignment genhighbay.AgentTerminalAssignment,
) (bool, error) {
	target, tester := assignment.AsTester()
	builder, building := assignment.AsBuilder()
	if building {
		target = builder.TargetID
		if role.Role != "builder" || derefString(role.ServiceKey) != builder.ServiceKey {
			return false, nil
		}
	} else if !tester || role.Role != "test_writer" {
		return false, nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	builds, err := c.cards.loadProjectBuilds()
	if err != nil {
		return false, err
	}
	if builds.Current == nil {
		return false, nil
	}
	current := builds.Current
	active := current.newestAcceptedTarget()
	if active == nil || active.ID != string(target) || !workerHasActiveTarget(facts, target, current.Paused) {
		return false, nil
	}
	if tester {
		return true, nil
	}
	return slices.ContainsFunc(current.WorkerSlots, func(slot savedBuilderWorkerSlot) bool {
		if slot.Handle != role.Handle {
			return false
		}
		slice := builderDisplaySlice(*current, slot.Slot)
		return slice != nil && slice.WorkerSlot == slot.Slot && slice.ServiceKey == builder.ServiceKey
	}), nil
}
