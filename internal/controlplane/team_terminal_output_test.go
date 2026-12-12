// These tests verify that an agent screen can be read only for the current detail.
package controlplane

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbayclient "github.com/goadesign/highbay/gen/http/highbay/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"
	goa "goa.design/goa/v3/pkg"
)

// TestAgentTerminalOutputIsOnDemand follows an Architect between two changes.
// The workspace reads the activity before and after the explicit detail read.
func TestAgentTerminalOutputIsOnDemand(t *testing.T) {
	const owner, handle = "owner", "guide-123"
	role := &genhighbay.TeamRoleState{
		Role: "guide", Handle: handle, Availability: "running", HasTerminal: true,
		State: "working", Attention: "none", Assignment: "no_work",
		ActiveChangeID: new("change-a"), Activity: new("Writing the design"),
	}
	team := &teamServiceFixture{
		snapshot: genhighbay.TeamSnapshot{Roles: []*genhighbay.TeamRoleState{role}},
	}
	changeDuringRead := false
	team.readScreen = func(context.Context, string) (genhighbay.AgentTerminalOutput, error) {
		if changeDuringRead {
			team.mu.Lock()
			team.snapshot.Roles[0].ActiveChangeID = new("change-b")
			team.mu.Unlock()
		}
		return genhighbay.NewAgentTerminalOutputOutput(&genhighbay.AgentTerminalLine{Line: "Writing the design"}), nil
	}
	cp, err := newControlPlaneFixture(Options{
		CardsDir: t.TempDir(), WorkspaceDir: realTempDir(t),
		Team: &TeamBinding{Owner: owner, Service: team},
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, cp.Close()) })
	api := httptest.NewServer(NewHTTPHandler(cp, func(*http.Request) (Principal, error) {
		return Principal{ID: owner, CallerID: "browser", Kind: CallerUser}, nil
	}))
	t.Cleanup(api.Close)
	address, err := url.Parse(api.URL)
	require.NoError(t, err)
	httpClient := genhighbayclient.NewClient(
		address.Scheme, address.Host, api.Client(), goahttp.RequestEncoder,
		goahttp.ResponseDecoder, false, nil, nil,
	)
	page := &genhighbay.Client{
		GetWorkspaceEndpoint: httpClient.GetWorkspace(), GetAgentTerminalOutputEndpoint: httpClient.GetAgentTerminalOutput(),
	}
	ctx := t.Context()
	read := &genhighbay.GetAgentTerminalOutputPayload{
		AgentHandle: handle, Assignment: genhighbay.NewAgentTerminalAssignmentArchitect("change-a"),
	}
	_, err = page.GetWorkspace(ctx)
	require.NoError(t, err)
	assert.Zero(t, countScreenReads(team, handle))

	reading, err := page.GetAgentTerminalOutput(ctx, read)
	require.NoError(t, err)
	line, ok := reading.Reading.AsOutput()
	require.True(t, ok)
	assert.Equal(t, "Writing the design", line.Line)
	_, err = page.GetWorkspace(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, countScreenReads(team, handle))

	changeDuringRead = true
	reading, err = page.GetAgentTerminalOutput(ctx, read)
	require.NoError(t, err)
	reason, ok := reading.Reading.AsNoOutput()
	require.True(t, ok)
	assert.Equal(t, genhighbay.AgentTerminalAbsence("assignment_changed"), reason)
	changeDuringRead = false
	reading, err = page.GetAgentTerminalOutput(ctx, read)
	require.NoError(t, err)
	reason, ok = reading.Reading.AsNoOutput()
	require.True(t, ok)
	assert.Equal(t, genhighbay.AgentTerminalAbsence("assignment_changed"), reason)
	assert.Equal(t, 2, countScreenReads(team, handle), "the stale detail did not read the new assignment")

	team.mu.Lock()
	team.snapshot.Roles[0].Availability = "stopped"
	team.mu.Unlock()
	read.Assignment = genhighbay.NewAgentTerminalAssignmentArchitect("change-b")
	reading, err = page.GetAgentTerminalOutput(ctx, read)
	require.NoError(t, err)
	reason, ok = reading.Reading.AsNoOutput()
	require.True(t, ok)
	assert.Equal(t, genhighbay.AgentTerminalAbsence("stopped"), reason)
	assert.Equal(t, 2, countScreenReads(team, handle))
	read.AgentHandle = "unknown-agent"
	_, err = page.GetAgentTerminalOutput(ctx, read)
	var missing *goa.ServiceError
	require.ErrorAs(t, err, &missing)
	assert.Equal(t, "not_found", missing.Name)

	team.mu.Lock()
	team.snapshot.Roles[0].Availability = "running"
	team.readScreen = func(context.Context, string) (genhighbay.AgentTerminalOutput, error) {
		return genhighbay.NewAgentTerminalOutputNoOutput("several_terminals"), nil
	}
	team.mu.Unlock()
	read.AgentHandle = handle
	reading, err = page.GetAgentTerminalOutput(ctx, read)
	require.NoError(t, err)
	reason, ok = reading.Reading.AsNoOutput()
	require.True(t, ok)
	assert.Equal(t, genhighbay.AgentTerminalAbsence("several_terminals"), reason)
}

// TestAgentTerminalOutputChecksSavedBuildAssignment refuses a previous target
// and a previous service even when the team's last observation says it is active.
func TestAgentTerminalOutputChecksSavedBuildAssignment(t *testing.T) {
	const handle = "builder-1"
	current := genhighbay.BuildTargetID(strings.Repeat("a", 32))
	previous := genhighbay.BuildTargetID(strings.Repeat("b", 32))
	saved := buildFile{
		ChangeID: "workshop", RequestRevision: strings.Repeat("2", 64), StartedAt: time.Now().UTC(),
		Number: 1, Base: strings.Repeat("3", 40), Roles: buildRolesBuilderAndTestWriter,
		DesignCommit: strings.Repeat("d", 40),
		MadeFrom:     madeFromSnapshot{Start: madeFromStart{Write: 1}},
		TestWriter:   testWriterAssignment{State: testsAssigned},
		TargetSetup:  buildTargetSetup{State: "ready"},
		Targets: []publishedBuildTarget{{
			buildTarget: buildTarget{
				ID: string(current), ProjectCommit: strings.Repeat("3", 40), DesignCommit: strings.Repeat("d", 40),
				Cause:      buildTargetAgreement,
				Agreements: []buildAgreement{{ChangeID: "workshop", RequestRevision: strings.Repeat("2", 64)}},
			},
			BaseCommit: strings.Repeat("3", 40),
		}},
		WorkerSlots: []savedBuilderWorkerSlot{{Slot: 1, Handle: handle}},
		Slices: []sliceAssignment{{
			ServiceKey: "loans", State: "active", WorkerSlot: 1,
		}},
	}
	cards, err := openCardStore(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, cards.close()) })
	require.NoError(t, cards.saveOpenBuild(saved))
	cp := &ControlPlane{cards: cards}
	role := &genhighbay.TeamRoleState{Role: "builder", Handle: handle}
	for _, test := range []struct {
		name    string
		target  genhighbay.BuildTargetID
		service string
		want    bool
	}{
		{name: "current", target: current, service: "loans", want: true},
		{name: "previous target", target: previous, service: "loans"},
		{name: "previous service", target: current, service: "catalog"},
	} {
		t.Run(test.name, func(t *testing.T) {
			role.ServiceKey = new(test.service)
			matches, err := cp.workerTerminalAssignment(role, ObservedWorkspaceWork{AssignedTarget: test.target},
				genhighbay.NewAgentTerminalAssignmentBuilder(&genhighbay.BuilderTerminalAssignment{
					TargetID: test.target, ServiceKey: test.service,
				}))
			require.NoError(t, err)
			assert.Equal(t, test.want, matches)
		})
	}
}

// TestAgentTerminalOutputPreservesAssignmentError keeps the storage failure
// and leaves the screen unread when the agent's assignment cannot be verified.
func TestAgentTerminalOutputPreservesAssignmentError(t *testing.T) {
	const owner, handle = "owner", "tester-1"
	team := &teamServiceFixture{
		snapshot: genhighbay.TeamSnapshot{Roles: []*genhighbay.TeamRoleState{
			{Role: "test_writer", Handle: handle, Availability: "running", HasTerminal: true},
		}},
	}
	cp := &ControlPlane{cards: &cardStore{}, team: TeamBinding{Owner: owner, Service: team}}
	ctx := WithPrincipal(t.Context(), Principal{ID: owner, CallerID: "browser", Kind: CallerUser})
	_, err := cp.GetAgentTerminalOutput(ctx, &genhighbay.GetAgentTerminalOutputPayload{
		AgentHandle: handle,
		Assignment:  genhighbay.NewAgentTerminalAssignmentTester(genhighbay.BuildTargetID(strings.Repeat("a", 32))),
	})
	assert.ErrorIs(t, err, errCardsClosed)
	assert.Zero(t, countScreenReads(team, handle))
}

// countScreenReads counts the fixture's screen reads for one registered agent.
func countScreenReads(team *teamServiceFixture, handle string) int {
	team.mu.Lock()
	defer team.mu.Unlock()
	count := 0
	for _, call := range team.calls {
		if call == "screen:"+handle {
			count++
		}
	}
	return count
}
