// This file binds the control plane to owned project and workflow test fixtures.
package main

import (
	"context"

	genproject "github.com/goadesign/highbay/gen/project"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/project"
)

// attachingProgram is the attach_guide program_id of a test's coding session.
const attachingProgram = "0123456789abcdef0123456789abcdef"

// newControlPlaneFixture supplies established design evidence for tests
// that begin after project setup.
func newControlPlaneFixture(opts controlplane.Options) (*controlplane.ControlPlane, error) {
	if opts.ObserveWorkspace == nil {
		opts.ObserveWorkspace = observeEstablishedFixtureWorkspace
	}
	if opts.OperationObserver == nil {
		opts.OperationObserver = func(controlplane.Principal) func() { return func() {} }
	}
	return controlplane.New(opts)
}

// observeEstablishedFixtureWorkspace describes the design already present in
// a workflow fixture that exercises a later operation.
func observeEstablishedFixtureWorkspace(context.Context, string) (controlplane.WorkspaceObservation, error) {
	return controlplane.WorkspaceObservation{Established: true}, nil
}

// fixtureProjectOptions binds the workspace and owner from the same state the CLI attaches to.
func fixtureProjectOptions(state *project.State, team controlplane.Team) controlplane.Options {
	opts := controlplane.Options{
		CardsDir:     state.CardsDir(),
		WorkspaceDir: state.Record.Directory,
		Team:         &controlplane.TeamBinding{Owner: state.Record.Owner, Service: team},
	}
	if server, ok := team.(*project.Server); ok {
		opts.OperationObserver = server.BeginOperation
	}
	return opts
}

// openFixtureProjectCards holds the real writer lock when a scripted HTTP peer
// stands in for the project server. The caller owns and releases the lock.
func openFixtureProjectCards(state *project.State) (*controlplane.ControlPlane, error) {
	return newControlPlaneFixture(fixtureProjectOptions(state, &workflowTeamFixture{}))
}

// fixtureWorkflowTeam binds the team stand-in to the workflow's authenticated owner.
func fixtureWorkflowTeam(owner string) *controlplane.TeamBinding {
	return &controlplane.TeamBinding{Owner: owner, Service: &workflowTeamFixture{}}
}

// attachFixtureGuide issues a role through the project owner without a desktop pane.
func attachFixtureGuide(
	ctx context.Context, state *project.State, server *project.Server,
) (*genproject.AttachGuideResult, error) {
	management := controlplane.WithPrincipal(ctx, controlplane.Principal{
		ID: state.Record.Owner, CallerID: "management", Kind: controlplane.CallerManagement,
	})
	return server.AttachGuide(management, &genproject.AttachGuidePayload{ProgramID: attachingProgram})
}
