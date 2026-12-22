// This file gives the project owner installed executables and model picker options.
package controlplane

import (
	"context"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// ListTeamInstalledAgents gives the project owner the choices needed before starting
// design or a build. The project team resolves executables without running them.
func (c *ControlPlane) ListTeamInstalledAgents(
	ctx context.Context,
) (*genhighbay.ListTeamInstalledAgentsResult, error) {
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return nil, err
	}
	result, err := team.ListInstalledAgents(ctx)
	if err != nil {
		return nil, err
	}
	result.BuildRoles = c.initialBuildAgentRoles()
	return result, nil
}

// ListTeamAgentOptions discovers installed options only on the user's explicit read.
func (c *ControlPlane) ListTeamAgentOptions(ctx context.Context) (*genhighbay.ListTeamAgentOptionsResult, error) {
	team, err := c.ownedTeam(ctx)
	if err != nil {
		return nil, err
	}
	result, err := team.ListAgentOptions(ctx)
	if err != nil {
		return nil, err
	}
	result.BuildRoles = c.initialBuildAgentRoles()
	return result, nil
}

// initialBuildAgentRoles selects the role choices that a new build uses with
// the current verification settings. The actual build resolves its work later.
func (c *ControlPlane) initialBuildAgentRoles() []string {
	if c.storedEvaluator() {
		return []string{"builder"}
	}
	return []string{"builder", "test_writer"}
}
