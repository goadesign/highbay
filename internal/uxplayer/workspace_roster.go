// This file exposes a real roster change to the browser's open agent controls.
package uxplayer

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
)

// showRosterTester adds the existing Tester a reader will use during the arrival.
func showRosterTester(ctx context.Context, ws *workspace) error {
	folder := filepath.Join(filepath.Dir(ws.dir), "operator")
	if err := ws.project.RegisterBuildRoles(ctx, controlplane.TestWriterOnly{TestWriterFolder: folder}); err != nil {
		return err
	}
	ws.run.summary = "The Tester is available in the team roster."
	return ws.showAttachedWorker(ctx, "test_writer", folder)
}

// showRosterBuilder adds a Builder that the server orders before the Tester.
func showRosterBuilder(ctx context.Context, ws *workspace) error {
	if err := ws.project.RegisterBuildRoles(ctx, controlplane.SliceBuilders{
		TestWriterFolder: filepath.Join(filepath.Dir(ws.dir), "operator"),
		Builders:         []controlplane.BuilderWorkerSlot{{Slot: 0, Folder: ws.dir, ServiceKey: "loans"}},
	}); err != nil {
		return err
	}
	ws.run.summary = "A Builder joined before the Tester in the registered team order."
	return ws.showAttachedWorker(ctx, "builder", ws.dir)
}

// showAttachedWorker publishes the external terminal for the exact saved role
// through the same Herdr observation as the managed fixture terminals.
func (ws *workspace) showAttachedWorker(ctx context.Context, role, folder string) (retErr error) {
	view, err := invoke[genhighbay.WorkspaceOverview](ctx, ws.user.GetWorkspace(), &genhighbay.GetWorkspacePayload{})
	if err != nil {
		return err
	}
	index := slices.IndexFunc(view.Team.Roles, func(item *genhighbay.TeamRoleState) bool {
		return item.Role == role
	})
	if index < 0 {
		return fmt.Errorf("the fixture did not register role %q", role)
	}
	handle := view.Team.Roles[index].Handle
	if _, alreadyAttached := ws.team.Terminal(handle); !alreadyAttached {
		terminal, err := ws.team.Dependencies(ctx).DialTerminals(ctx)
		if err != nil {
			return err
		}
		defer func() { retErr = errors.Join(retErr, terminal.Close()) }()
		if _, err := terminal.Run(ctx, hc.RunRequest{
			Argv: []string{"/fixture/codex"},
			Cwd:  folder,
			Labels: map[string]string{
				"highbay.project": ws.state.Record.ID,
				"highbay.role":    role,
				"chorus.swarm":    view.Team.Team,
				"chorus.handle":   handle,
			},
		}); err != nil {
			return err
		}
	}
	return ws.awaitWorkspace(ctx, func(view *genhighbay.WorkspaceOverview) bool {
		return slices.ContainsFunc(view.Team.Roles, func(item *genhighbay.TeamRoleState) bool {
			return item.Handle == handle && item.HasTerminal
		})
	})
}
