// These tests run the supervisor's loops against the stand-ins, on a virtual
// clock, to cover what they keep current and how they recover.
package project

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	genhighbayserver "github.com/goadesign/highbay/gen/http/highbay/server"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// assignmentSource is an assignment reader a test can change while the
// supervisor runs.
type assignmentSource struct {
	mu          sync.Mutex
	assignments controlplane.TeamAssignments
	err         error
}

// heldBuilderRead keeps a real generated HTTP endpoint in flight until the
// supervisor test lets the work read complete.
type heldBuilderRead struct {
	genhighbay.Service
	controlplane.OperationObserver
	started chan<- struct{}
	release <-chan struct{}
}

// missedTerminalCore lets the test hold the team lock until the subscriber
// returns from applying a missed update.
type missedTerminalCore struct {
	TeamTerminals
	delivered chan<- struct{}
}

// SubscribeEvents acknowledges the missed update only after the callback returns.
func (c missedTerminalCore) SubscribeEvents(
	ctx context.Context, labels map[string]string, emit func(hc.StreamUpdate),
) error {
	return c.TeamTerminals.SubscribeEvents(ctx, labels, func(update hc.StreamUpdate) {
		emit(update)
		if _, ok := update.(hc.Missed); ok {
			close(c.delivered)
		}
	})
}

// GetBuilderAssignment completes when the test releases the work read.
func (s heldBuilderRead) GetBuilderAssignment(context.Context) (*genhighbay.BuilderAssignmentOutcome, error) {
	close(s.started)
	<-s.release
	return &genhighbay.BuilderAssignmentOutcome{
		Work:        genhighbay.NewBuilderWorkNoWork(&genhighbay.BuilderNoWork{}),
		NextActions: []genhighbay.BuilderNextAction{},
		Answers:     []*genhighbay.PersonQuestionAnswer{},
	}, nil
}

// read is the controlplane.AssignmentReader.
func (a *assignmentSource) read(context.Context) (controlplane.TeamAssignments, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.assignments, a.err
}

// set replaces what the reader returns.
func (a *assignmentSource) set(assignments controlplane.TeamAssignments, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.assignments, a.err = assignments, err
}

// supervise runs the supervisor until the test ends and checks that it then
// returns nil. It must be called inside a synctest bubble.
func supervise(t *testing.T, server *Server, source *assignmentSource) chan struct{} {
	t.Helper()
	server.BindAssignments(source.read)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	changed := make(chan struct{}, 1)
	go func() { done <- server.Supervise(ctx, source.read, changed) }()
	t.Cleanup(func() {
		cancel()
		assert.NoError(t, <-done)
	})
	synctest.Wait()
	return changed
}

// roleOf reads the team and returns one role's state.
func roleOf(t *testing.T, server *Server, role string) *genhighbay.TeamRoleState {
	t.Helper()
	team, err := server.ReadTeam(t.Context())
	require.NoError(t, err)
	for _, state := range team.Roles {
		if state.Role == role {
			return state
		}
	}
	require.FailNow(t, "role is not registered", role)
	return nil
}

// TestSuperviseFollowsTerminals checks that a role's state follows its
// terminal, turns unknown while herdr-core is unreachable, and recovers from
// a fresh snapshot once the connection is back.
func TestSuperviseFollowsTerminals(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server, fakes := teamServer(t)
		buildTeam(t, server)
		source := &assignmentSource{assignments: controlplane.TeamAssignments{
			BuildIdentity: &controlplane.BuildIdentity{ChangeID: "change", StartedAt: time.Unix(10, 0)}, BuilderHasWork: true,
			Target: &genhighbay.BuildTarget{ID: fixtureBuildTargetID}, TargetReady: true,
		}}
		// A copy of the project on a machine this core added runs its own
		// Builder: the core reports it in the snapshot, in an event, and in
		// the list a slow subscriber catches up with.
		record, _ := server.currentTeam()
		remote := hc.Terminal{
			Address: "studio/t1", State: hc.StateLive, PID: 900, Foreground: &hc.Foreground{PID: 901, Argv: []string{"claude"}},
			Labels: map[string]string{labelProject: record.ID, labelRole: "builder", labelManaged: "true"},
		}
		fakes.core.add(remote)
		supervise(t, server, source)
		assert.Equal(t, "not_started", roleOf(t, server, "builder").State,
			"only this machine's terminals are known, and none runs the Builder")
		assert.False(t, roleOf(t, server, "builder").HasTerminal)
		fakes.core.updates <- hc.Missed{Terminals: []hc.Terminal{remote}}
		synctest.Wait()
		assert.Equal(t, "not_started", roleOf(t, server, "builder").State)

		err := server.StartBuildWorkers(userContext(server.state), fixtureBuildTargetID)
		require.NoError(t, err)
		synctest.Wait()
		assert.Equal(t, "starting", roleOf(t, server, "builder").State)
		assert.True(t, roleOf(t, server, "builder").HasTerminal)
		assert.Equal(t, "nothing_owed", roleOf(t, server, "builder").Assignment)

		terminal, found := fakes.core.record("t1")
		require.True(t, found)
		terminal.Reported, terminal.Status = true, &hc.Status{State: "blocked", Kind: "permission"}
		fakes.core.change(terminal, hc.StatusChanged{Status: terminal.Status, Reported: true})
		synctest.Wait()
		assert.Equal(t, "needs_you", roleOf(t, server, "builder").State)
		assert.Equal(t, "permission", roleOf(t, server, "builder").Attention)

		fakes.core.drop()
		synctest.Wait()
		assert.Equal(t, "unknown", roleOf(t, server, "builder").State, "nothing is known while herdr-core is unreachable")
		time.Sleep(teamRetryDelay)
		synctest.Wait()
		assert.Equal(t, 2, fakes.core.dials, "the connection is dialed again")
		assert.Equal(t, "needs_you", roleOf(t, server, "builder").State, "the fresh snapshot restores the state")
	})
}

// TestSuperviseReconcilesAContendedTerminalGap checks that one missed update
// is enough to retire a removed reviewer even while a team action holds the lock.
func TestSuperviseReconcilesAContendedTerminalGap(t *testing.T) {
	server, fakes := teamServer(t)
	fixtureAssignments(server, false)
	missed := make(chan struct{})
	server.team.dependencies.DialTerminals = func(context.Context) (TeamTerminals, error) {
		core, err := fakes.core.dial()
		if err != nil {
			return nil, err
		}
		return missedTerminalCore{TeamTerminals: core, delivered: missed}, nil
	}
	require.NoError(t, ensureSkepticForTest(server, t.Context()))
	bindings := server.state.trackedTerminalBindings()
	require.Len(t, bindings, 1)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	changed := make(chan struct{}, 1)
	go func() { done <- server.Supervise(ctx, (&assignmentSource{}).read, changed) }()
	t.Cleanup(func() {
		cancel()
		assert.NoError(t, <-done)
	})
	require.Eventually(t, server.team.observed.terminalsSeen, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, genhighbay.RoleAvailability("running"), roleOf(t, server, "skeptic").Availability)

	func() {
		server.team.Lock()
		defer server.team.Unlock()
		fakes.core.mu.Lock()
		delete(fakes.core.terminals, bindings[0].address)
		fakes.core.mu.Unlock()
		fakes.core.updates <- hc.Missed{}
		select {
		case <-missed:
			assert.Equal(t, bindings, server.state.trackedTerminalBindings())
		case <-time.After(5 * time.Second):
			t.Fatal("the missed update waited for the team lock")
		}
	}()

	require.EventuallyWithT(t, func(probe *assert.CollectT) {
		assert.Empty(probe, server.state.trackedTerminalBindings(), "the same missed update must retire the binding")
	}, 5*time.Second, 10*time.Millisecond)
	skeptic := roleOf(t, server, "skeptic")
	assert.Equal(t, genhighbay.RoleAvailability("stopped"), skeptic.Availability)
	assert.Equal(t, "ended", skeptic.State)
}

// TestSuperviseFollowsChorus checks the Chorus status and the conversation as
// the swarm changes, Chorus fails and comes back.
func TestSuperviseFollowsChorus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server, fakes := teamServer(t)
		supervise(t, server, &assignmentSource{})
		team, err := server.ReadTeam(t.Context())
		require.NoError(t, err)
		assert.Equal(t, "connected", team.ChorusStatus)

		_, err = server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{To: "team", Text: "Hello"}, nil)
		require.NoError(t, err)
		time.Sleep(time.Second)
		synctest.Wait()
		conversation, err := server.ReadConversation(t.Context())
		require.NoError(t, err)
		require.Len(t, conversation.Messages, 1, "the posted message is read back from Chorus")
		guide := teamName("guide", server.state.Record.ID)
		assert.Equal(t, "@"+guide+" Hello", conversation.Messages[0].Text)
		assert.Equal(t, []*genhighbay.TeamMessageMention{{Handle: guide, Role: "guide"}}, conversation.Messages[0].Mentions)

		fakes.chorus.fail(errors.New("connection refused"))
		time.Sleep(time.Second)
		synctest.Wait()
		conversation, err = server.ReadConversation(t.Context())
		require.NoError(t, err)
		assert.Equal(t, "unavailable", conversation.ChorusStatus)
		assert.Len(t, conversation.Messages, 1, "the last conversation read stays readable")

		fakes.chorus.fail(nil)
		time.Sleep(teamRetryDelay)
		synctest.Wait()
		team, err = server.ReadTeam(t.Context())
		require.NoError(t, err)
		assert.Equal(t, "connected", team.ChorusStatus)
		assert.GreaterOrEqual(t, fakes.chorus.connects, 2, "Chorus is resolved again after a failed read")
	})
}

// TestSuperviseNotifiesUnreadAssignments checks the one message Highbay
// posts for each assignment a worker has not read: only once the worker has
// joined the channel, once per generation, and again after a failed post.
func TestSuperviseNotifiesUnreadAssignments(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server, fakes := teamServer(t)
		buildTeam(t, server)
		record, _ := server.currentTeam()
		builder, channel := teamName("builder", record.ID), "#"+record.Team
		owed := func(generation string) controlplane.TeamAssignments {
			return controlplane.TeamAssignments{
				BuildIdentity:  &controlplane.BuildIdentity{ChangeID: "change", StartedAt: time.Unix(10, 0)},
				BuilderHasWork: true, Unread: []controlplane.AssignmentGeneration{{Role: "builder", Generation: generation}},
			}
		}
		source := &assignmentSource{assignments: owed("g1")}
		changed := supervise(t, server, source)
		assert.Equal(t, "unread", roleOf(t, server, "builder").Assignment)
		time.Sleep(2 * teamAssignmentInterval)
		synctest.Wait()
		assert.Empty(t, fakes.chorus.posted(), "a worker that has not joined the channel is not told yet")

		fakes.chorus.set(func(view *genchorus.SwarmView) {
			view.Agents = []*genchorus.Agent{{Handle: builder, Channels: []string{channel}}}
		})
		time.Sleep(time.Second)
		synctest.Wait()
		posts := fakes.chorus.posted()
		require.Len(t, posts, 1)
		title := "Highbay"
		assert.Equal(t, &genchorus.PostMessagePayload{
			Swarm: record.Team, Sender: teamName("highbay", record.ID), Kind: "service", Role: &title, To: channel,
			Text: "@" + builder + " Highbay: you have an unread assignment. Call get_builder_assignment to read it and follow its next actions. Highbay reads no replies.",
		}, posts[0])

		time.Sleep(2 * teamAssignmentInterval)
		synctest.Wait()
		assert.Len(t, fakes.chorus.posted(), 1, "one notice per assignment generation")

		// An assignment read can commit while both external feeds are quiet.
		read := owed("g1")
		read.Unread = nil
		source.set(read, nil)
		signalChange(changed)
		synctest.Wait()
		assert.Equal(t, "nothing_owed", roleOf(t, server, "builder").Assignment)

		fakes.chorus.fail(errors.New("connection refused"))
		source.set(owed("g2"), nil)
		time.Sleep(teamAssignmentInterval)
		synctest.Wait()
		assert.Len(t, fakes.chorus.posted(), 1, "the failed post is not counted as told")
		fakes.chorus.fail(nil)
		time.Sleep(teamAssignmentInterval + teamRetryDelay)
		synctest.Wait()
		assert.Len(t, fakes.chorus.posted(), 2, "the new generation is told once Chorus is back")

		// An owner's successful recheck gives that same Builder new work
		// even though the earlier generation was already announced.
		resumed := owed("copy-review-1")
		resumed.Unread[0].Handle = builder
		resumed.Unread[0].ChangeID = "change"
		resumed.Unread[0].NoticeKind = controlplane.NoticeBuilderCopyReady
		source.set(resumed, nil)
		signalChange(changed)
		synctest.Wait()
		posts = fakes.chorus.posted()
		require.Len(t, posts, 3)
		assert.Equal(t, "@"+builder+" Highbay: your working copy passed the owner's recheck. Call get_builder_assignment to continue.", posts[2].Text)
		signalChange(changed)
		synctest.Wait()
		assert.Len(t, fakes.chorus.posted(), 3, "the same recheck issues one notice")

		// The channel member has no watcher. A failed verification gives it a
		// repair notice, and the next slice gives it a new assignment.
		repair := owed("repair-1")
		repair.Unread[0].Handle = builder
		repair.Unread[0].NoticeKind = controlplane.NoticeVerificationRepair
		source.set(repair, nil)
		signalChange(changed)
		synctest.Wait()
		posts = fakes.chorus.posted()
		require.Len(t, posts, 4)
		assert.Contains(t, posts[3].Text, "@"+builder+" Highbay: verification did not pass")
		assert.Contains(t, posts[3].Text, "Call get_builder_assignment")
		assert.Contains(t, posts[3].Text, "Highbay will start verification")

		source.set(owed("next-slice"), nil)
		signalChange(changed)
		synctest.Wait()
		posts = fakes.chorus.posted()
		require.Len(t, posts, 5)
		assert.Equal(t, posts[0].Text, posts[4].Text)

		source.set(controlplane.TeamAssignments{}, errors.New("store locked"))
		time.Sleep(teamAssignmentInterval)
		synctest.Wait()
		assert.Equal(t, "unknown", roleOf(t, server, "builder").Assignment, "a failed read is unknown, not no work")
	})
}

// TestSuperviseRemindsArchitectOfPendingDesignUpdate follows an update from
// first delivery through taking it, ending the turn, and the one reminder
// after the quiet interval.
func TestSuperviseRemindsArchitectOfPendingDesignUpdate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server, fakes := teamServer(t)
		server.now = time.Now
		record, _ := server.currentTeam()
		handle := teamName("guide", record.ID)
		fakes.chorus.set(func(view *genchorus.SwarmView) {
			view.Agents = []*genchorus.Agent{{Handle: handle, Channels: []string{"#" + record.Team}}}
		})
		require.NoError(t, server.StartRole(userContext(server.state), &genhighbay.StartTeamRolePayload{Role: "guide"}))
		terminal, found := fakes.core.record("t1")
		require.True(t, found)
		terminal.Reported, terminal.Status = true, &hc.Status{State: "working"}
		fakes.core.add(terminal)
		synctest.Wait()
		head := controlplane.ArchitectTask{Kind: controlplane.ArchitectDesignUpdate, ChangeID: "change-1", UpdateID: "first"}
		work := func(task controlplane.ArchitectTask, delivery controlplane.AssignmentDelivery) controlplane.TeamAssignments {
			generation := controlplane.AssignmentGeneration{
				Role: "guide", Generation: task.UpdateID, ArchitectTask: &task, Delivery: delivery,
			}
			if generation.Unread() {
				return controlplane.TeamAssignments{Unread: []controlplane.AssignmentGeneration{generation}}
			}
			return controlplane.TeamAssignments{Opened: []controlplane.AssignmentGeneration{generation}}
		}
		source := &assignmentSource{assignments: work(head, controlplane.AssignmentUnreadWork)}
		changed := supervise(t, server, source)
		posts := fakes.chorus.posted()
		require.Len(t, posts, 1)
		assert.Equal(t, "@"+handle+" A Design update is ready. Call take_design_update for change `change-1`.", posts[0].Text)

		time.Sleep(teamAssignmentInterval)
		synctest.Wait()
		require.Len(t, fakes.chorus.posted(), 1, "no repeat while the notice is still unread")

		// The Architect takes the update and its turn ends. Neither the
		// newer turn nor the completed turn qualifies on its own: the
		// reminder waits for the quiet interval like every other client's.
		source.set(work(head, controlplane.AssignmentOpenedWork), nil)
		signalChange(changed)
		synctest.Wait()
		fakes.chorus.set(func(view *genchorus.SwarmView) {
			view.Channels[0].Positions = []*genchorus.Position{{Handle: handle, ReadSeq: 1}}
			view.Channels[0].HeadSeq = 1
		})
		terminal.Turn, terminal.Status = 1, &hc.Status{State: "done"}
		fakes.core.add(terminal)
		synctest.Wait()
		time.Sleep(teamAssignmentInterval)
		synctest.Wait()
		require.Len(t, fakes.chorus.posted(), 1, "a completed turn alone does not qualify before the quiet interval")

		fakes.chorus.fail(errors.New("Chorus is unavailable"))
		time.Sleep(chorusOnlineWindow + teamAssignmentInterval)
		synctest.Wait()
		require.Len(t, fakes.chorus.posted(), 1, "failed transmission does not count as a reminder")
		fakes.chorus.fail(nil)
		time.Sleep(teamAssignmentInterval + teamRetryDelay)
		synctest.Wait()
		posts = fakes.chorus.posted()
		require.Len(t, posts, 2, "the update remains owed after the Architect takes it")
		assert.Contains(t, posts[1].Text, "Highbay reminder:")
		assert.Contains(t, posts[1].Text, "take_design_update")

		time.Sleep(chorusOnlineWindow + teamAssignmentInterval)
		synctest.Wait()
		require.Len(t, fakes.chorus.posted(), 2, "one quiet interval after the reminder grants no second one")

		source.set(controlplane.TeamAssignments{}, nil)
		signalChange(changed)
		synctest.Wait()
		require.Len(t, fakes.chorus.posted(), 2, "an update held for the person cannot prompt the Architect")
		source.set(work(head, controlplane.AssignmentUnreadWork), nil)
		signalChange(changed)
		synctest.Wait()
		require.Len(t, fakes.chorus.posted(), 3, "the person's reply makes the same held update eligible for a new notice")
		head.UpdateID = "next"
		source.set(work(head, controlplane.AssignmentUnreadWork), nil)
		signalChange(changed)
		synctest.Wait()
		require.Len(t, fakes.chorus.posted(), 4, "the next saved update gets its own first notice")
		time.Sleep(teamAssignmentInterval)
		synctest.Wait()
		assert.Len(t, fakes.chorus.posted(), 4, "the next head has no reminder evidence yet")
	})
}

// TestSuperviseRemindsLaunchedArchitectOfUntakenDesignUpdate covers the
// delivery where the Architect starts with the update in its first
// instruction and never opens it: the launch is the delivery evidence, so
// the one reminder follows the quiet interval even though the work stays
// unread, and never before it.
func TestSuperviseRemindsLaunchedArchitectOfUntakenDesignUpdate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server, fakes := teamServer(t)
		server.now = time.Now
		record, _ := server.currentTeam()
		handle := teamName("guide", record.ID)
		fakes.chorus.set(func(view *genchorus.SwarmView) {
			view.Agents = []*genchorus.Agent{{Handle: handle, Channels: []string{"#" + record.Team}}}
		})
		task := controlplane.ArchitectTask{Kind: controlplane.ArchitectDesignUpdate, ChangeID: "change-1", UpdateID: "first"}
		work := controlplane.AssignmentGeneration{
			Role: "guide", Generation: task.UpdateID, ArchitectTask: &task,
			Delivery: controlplane.AssignmentUnreadWork,
		}
		source := &assignmentSource{assignments: controlplane.TeamAssignments{
			Unread: []controlplane.AssignmentGeneration{work},
		}}
		supervise(t, server, source)
		require.Empty(t, fakes.chorus.posted(), "the launch instruction carries the update; no channel notice is posted")

		time.Sleep(teamAssignmentInterval)
		synctest.Wait()
		require.Empty(t, fakes.chorus.posted(), "no reminder before the quiet interval")

		time.Sleep(chorusOnlineWindow + teamAssignmentInterval)
		synctest.Wait()
		posts := fakes.chorus.posted()
		require.Len(t, posts, 1, "an untaken launched update earns one reminder after the quiet interval")
		assert.Contains(t, posts[0].Text, "Highbay reminder:")
		assert.Contains(t, posts[0].Text, "take_design_update")

		time.Sleep(chorusOnlineWindow + teamAssignmentInterval)
		synctest.Wait()
		require.Len(t, fakes.chorus.posted(), 1, "one quiet interval after the reminder grants no second one")
	})
}

// TestReminderRechecksActivityAfterConnectingToChorus admits a Builder
// request while the supervisor resolves the Chorus client.
func TestReminderRechecksActivityAfterConnectingToChorus(t *testing.T) {
	server, fakes := teamServer(t)
	buildTeam(t, server)
	record, _ := server.currentTeam()
	worker := teamRole{Role: "builder", Handle: teamName("builder", record.ID)}
	channel := "#" + record.Team
	server.team.observed.chorusRead(&genchorus.SwarmView{
		Agents: []*genchorus.Agent{{Handle: worker.Handle, Channels: []string{channel}}},
		Channels: []*genchorus.Channel{{Name: channel,
			Positions: []*genchorus.Position{{Handle: worker.Handle, ReadSeq: 1}},
		}},
	}, true)
	work := controlplane.AssignmentGeneration{
		Role: worker.Role, Handle: worker.Handle, Generation: "slice",
		Delivery: controlplane.AssignmentOpenedWork,
	}
	server.team.observed.assignmentPosted(work, initialAssignmentPost, server.now().Add(-chorusOnlineWindow), 1, 0)
	server.team.chorus.forget(fakes.chorus)
	server.team.dependencies.ConnectChorus = func(ctx context.Context) (TeamChorus, error) {
		server.team.observed.beginRoleRequest(worker, server.now())
		return fakes.chorus, nil
	}

	assignments := controlplane.TeamAssignments{Opened: []controlplane.AssignmentGeneration{work}}
	server.notifyAssignments(t.Context(), assignments, 0)
	assert.Empty(t, fakes.chorus.posted(), "the new request holds the reminder")

	server.team.observed.finishRoleRequest(worker.Handle, server.now())
	current := server.now()
	server.now = func() time.Time { return current.Add(chorusOnlineWindow) }
	server.notifyAssignments(t.Context(), assignments, 0)
	assert.Len(t, fakes.chorus.posted(), 1, "the next quiet period still earns one reminder")
}

// TestSuperviseRemindsQuietBuilderAfterReadThrough checks the non-reporting
// path against a real authenticated request and the exact Chorus read sequence.
func TestSuperviseRemindsQuietBuilderAfterReadThrough(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server, fakes := teamServer(t)
		server.now = time.Now
		buildTeam(t, server)
		record, _ := server.currentTeam()
		handle, channel := teamName("builder", record.ID), "#"+record.Team
		fakes.chorus.set(func(view *genchorus.SwarmView) {
			view.Agents = []*genchorus.Agent{{Handle: handle, Channels: []string{channel}}}
		})
		identity := &controlplane.BuildIdentity{ChangeID: "build", StartedAt: time.Now()}
		work := controlplane.AssignmentGeneration{
			Role: "builder", Handle: handle, Generation: "slice", Delivery: controlplane.AssignmentUnreadWork,
		}
		source := &assignmentSource{assignments: controlplane.TeamAssignments{
			BuildIdentity: identity, Unread: []controlplane.AssignmentGeneration{work},
		}}
		changed := supervise(t, server, source)
		require.Len(t, fakes.chorus.posted(), 1)

		work.Delivery = controlplane.AssignmentOpenedWork
		opened := controlplane.TeamAssignments{
			BuildIdentity: identity, Opened: []controlplane.AssignmentGeneration{work},
		}
		source.set(opened, nil)
		signalChange(changed)
		time.Sleep(chorusOnlineWindow + teamAssignmentInterval)
		synctest.Wait()
		require.Len(t, fakes.chorus.posted(), 1, "opening the checkout does not consume the channel mention")

		requestStarted, release := make(chan struct{}), make(chan struct{})
		defer func() {
			select {
			case <-release:
			default:
				close(release)
			}
		}()
		handler := server.Handler(controlplane.NewHTTPHandler(
			heldBuilderRead{OperationObserver: server.BeginOperation, started: requestStarted, release: release},
			server.Authenticate,
		))
		token, err := readCredential(server.state.AgentFile(handle))
		require.NoError(t, err)
		request := httptest.NewRequest(http.MethodGet, server.state.Origin()+genhighbayserver.GetBuilderAssignmentHighbayPath(), nil)
		request.Header.Set("Authorization", "Bearer "+token)
		reply := httptest.NewRecorder()
		go handler.ServeHTTP(reply, request)
		synctest.Wait()
		select {
		case <-requestStarted:
		default:
			t.Fatalf("the Builder request was not admitted: %s", reply.Body)
		}
		fakes.chorus.set(func(view *genchorus.SwarmView) {
			view.Channels[0].Positions = []*genchorus.Position{{Handle: handle, ReadSeq: 1, Behind: 1, Mentioned: true}}
			view.Channels[0].HeadSeq = 2
			view.Agents[0].UnreadMentions = 1
		})
		time.Sleep(chorusOnlineWindow + teamAssignmentInterval)
		synctest.Wait()
		require.Len(t, fakes.chorus.posted(), 1, "an active request holds the reminder")

		close(release)
		synctest.Wait()
		require.Equal(t, http.StatusOK, reply.Code, reply.Body.String())
		time.Sleep(chorusOnlineWindow - time.Second)
		synctest.Wait()
		require.Len(t, fakes.chorus.posted(), 1, "the completed request starts the quiet period again")
		for _, frame := range []struct {
			method, response string
			status           int
		}{
			{method: "ping", response: `"code":-32601`, status: http.StatusNotFound},
			{method: "tools/list", response: `"result"`, status: http.StatusOK},
		} {
			body := `{"jsonrpc":"2.0","id":1,"method":"` + frame.method + `","params":{` +
				`"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}}}`
			request := httptest.NewRequest(http.MethodPost, server.state.Origin()+"/mcp", strings.NewReader(body))
			request.Header.Set("Authorization", "Bearer "+token)
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Accept", "application/json")
			request.Header.Set("MCP-Protocol-Version", "2026-07-28")
			request.Header.Set("Mcp-Method", frame.method)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			require.Equal(t, frame.status, response.Code, frame.method)
			require.True(t, strings.Contains(response.Body.String(), frame.response), frame.method)
		}
		time.Sleep(time.Second)
		signalChange(changed)
		synctest.Wait()
		posts := fakes.chorus.posted()
		require.Len(t, posts, 2, "authenticated MCP protocol traffic does not reset the completed work read's quiet period")
		assert.Contains(t, posts[1].Text, "@"+handle+" Highbay reminder:")
		assert.Contains(t, posts[1].Text, "get_builder_assignment")

		source.set(controlplane.TeamAssignments{BuildIdentity: identity, Paused: true, WorkerWorkBlocked: true}, nil)
		signalChange(changed)
		synctest.Wait()
		source.set(opened, nil)
		signalChange(changed)
		time.Sleep(chorusOnlineWindow + teamAssignmentInterval)
		synctest.Wait()
		assert.Len(t, fakes.chorus.posted(), 2, "resuming the same generation cannot grant a second reminder")
	})
}

// TestSuperviseRemindsReportingReviewAndTestWork checks that agents on
// terminals that report turn status follow the same reminder rule as every
// other client: a turn ending right after reading owed work earns its one
// reminder only after the quiet interval, never at the turn's end.
func TestSuperviseRemindsReportingReviewAndTestWork(t *testing.T) {
	for _, tc := range []struct {
		role, tool string
		marksRead  bool
	}{
		{role: "skeptic", tool: "get_skeptic_assignment"},
		{role: "test_writer", tool: "get_test_writer_assignment", marksRead: true},
	} {
		t.Run(tc.role, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				server, fakes := teamServer(t)
				server.now = time.Now
				buildTeam(t, server)
				if tc.role == "skeptic" {
					server.BindAssignments(func(context.Context) (controlplane.TeamAssignments, error) {
						return controlplane.TeamAssignments{SkepticHasWork: true}, nil
					})
					require.NoError(t, ensureSkepticForTest(server, t.Context()))
				} else {
					require.NoError(t, server.StartRole(userContext(server.state), &genhighbay.StartTeamRolePayload{Role: tc.role}))
				}
				record, _ := server.currentTeam()
				handle := teamName(tc.role, record.ID)
				fakes.chorus.set(func(view *genchorus.SwarmView) {
					view.Agents = []*genchorus.Agent{{Handle: handle, Channels: []string{"#" + record.Team}}}
				})
				terminal, found := fakes.core.record("t1")
				require.True(t, found)
				terminal.Reported, terminal.Status = true, &hc.Status{State: "working"}
				fakes.core.add(terminal)
				work := controlplane.AssignmentGeneration{
					Role: tc.role, Generation: "pass", Delivery: controlplane.AssignmentUnreadWork,
				}
				source := &assignmentSource{assignments: controlplane.TeamAssignments{
					Unread: []controlplane.AssignmentGeneration{work},
				}}
				changed := supervise(t, server, source)
				require.Len(t, fakes.chorus.posted(), 1)
				if tc.marksRead {
					work.Delivery = controlplane.AssignmentOpenedWork
					source.set(controlplane.TeamAssignments{Opened: []controlplane.AssignmentGeneration{work}}, nil)
					signalChange(changed)
					synctest.Wait()
				}
				// Both cases also read the channel through the first notice:
				// opening the work alone is not the read-through evidence.
				fakes.chorus.set(func(view *genchorus.SwarmView) {
					view.Channels[0].Positions = []*genchorus.Position{{Handle: handle, ReadSeq: 1}}
					view.Channels[0].HeadSeq = 1
				})

				// The turn ends right after the agent read its owed work.
				// That alone never qualifies: the reminder waits out the
				// quiet interval like every other client's.
				terminal.Turn, terminal.Status = 1, &hc.Status{State: "idle"}
				fakes.core.add(terminal)
				time.Sleep(teamAssignmentInterval)
				synctest.Wait()
				require.Len(t, fakes.chorus.posted(), 1,
					"a completed turn alone does not qualify before the quiet interval")

				time.Sleep(chorusOnlineWindow + teamAssignmentInterval)
				synctest.Wait()
				posts := fakes.chorus.posted()
				require.Len(t, posts, 2, "the one reminder follows after the quiet interval")
				assert.Contains(t, posts[1].Text, "@"+handle+" Highbay reminder:")
				assert.Contains(t, posts[1].Text, tc.tool)
			})
		})
	}
}

// TestSuperviseNotifiesArchitectOfSkepticNotes checks who receives the
// service notice and that it identifies the Architect's next action.
func TestSuperviseNotifiesArchitectOfSkepticNotes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server, fakes := teamServer(t)
		record, roles := server.currentTeam()
		architect, channel := server.guide(record, roles).Handle, "#"+record.Team
		notice := &assignmentSource{assignments: controlplane.TeamAssignments{
			Unread: []controlplane.AssignmentGeneration{
				{Role: "guide", Generation: "saved-note", NoticeKind: controlplane.NoticeSkepticFollowup, ChangeID: "alerts-@team"},
			},
		}}
		supervise(t, server, notice)
		assert.Empty(t, fakes.chorus.posted(), "the Architect has yet to join")

		fakes.chorus.set(func(view *genchorus.SwarmView) {
			view.Agents = []*genchorus.Agent{{Handle: architect, Channels: []string{channel}}}
		})
		time.Sleep(time.Second)
		synctest.Wait()
		posts := fakes.chorus.posted()
		require.Len(t, posts, 1)
		assert.Equal(t, highbayHandle(record), posts[0].Sender)
		assert.Equal(t, "service", posts[0].Kind)
		assert.Equal(t, channel, posts[0].To)
		assert.Contains(t, posts[0].Text, "@"+architect+" Highbay: The Skeptic's review needs your attention.")
		assert.Contains(t, posts[0].Text, "get_change with change_id \"alerts-\\u0040team\"")
		assert.NotContains(t, posts[0].Text, "@team")
		assert.Contains(t, posts[0].Text, "get_studio_snapshot")
		assert.Contains(t, posts[0].Text, "the waiting proposal, or for the current revision if no proposal is waiting")
		assert.Contains(t, posts[0].Text, "Repair open defects, then save a revised proposal for the Skeptic to recheck.")
		assert.Contains(t, posts[0].Text, "For a needs_decision finding whose stale_target is false and that has no addressed_by_decision_key, link a Decision and ask the person to answer it.")
	})
}

// TestSuperviseDeduplicatesOverlappingSkepticGenerations verifies that
// overlapping Skeptic revisions ([A] -> [A, B] -> [A], simultaneous [C, D] -> [C],
// transient read failures, and rollback re-entry [A] -> [] -> [A]) notify once
// per newly owed revision without re-announcing unchanged owed revisions.
func TestSuperviseDeduplicatesOverlappingSkepticGenerations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server, fakes := teamServer(t)
		server.team.dependencies.InstalledAgents = func(context.Context) ([]InstalledAgent, error) {
			return []InstalledAgent{{
				Option: &genhighbay.InstalledAgentOption{Client: "codex", Program: "/bin/codex", ModelSupported: true, LaunchOptionsStatus: "reported"},
			}}, nil
		}
		skepticSet := func(gens ...string) controlplane.TeamAssignments {
			unread := make([]controlplane.AssignmentGeneration, 0, len(gens))
			for _, g := range gens {
				unread = append(unread, controlplane.AssignmentGeneration{Role: "skeptic", Generation: g})
			}
			return controlplane.TeamAssignments{
				SkepticHasWork: len(gens) > 0,
				Unread:         unread,
			}
		}
		source := &assignmentSource{assignments: skepticSet("gen-a")}
		supervise(t, server, source)
		require.NoError(t, ensureSkepticForTest(server, t.Context()))
		record, _ := server.currentTeam()
		skepticHandle, channel := teamName("skeptic", record.ID), "#"+record.Team
		fakes.chorus.set(func(view *genchorus.SwarmView) {
			view.Agents = []*genchorus.Agent{{Handle: skepticHandle, Channels: []string{channel}}}
		})
		time.Sleep(time.Second)
		synctest.Wait()
		require.Len(t, fakes.chorus.posted(), 1, "initial revision A wakes Skeptic once")

		// Card B arrives alongside unreviewed card A -> wakes once for B.
		source.set(skepticSet("gen-a", "gen-b"), nil)
		time.Sleep(teamAssignmentInterval)
		synctest.Wait()
		require.Len(t, fakes.chorus.posted(), 2, "new card B wakes Skeptic once while A remains owed")

		// Skeptic reviews only B, leaving A owed -> must NOT re-announce A.
		source.set(skepticSet("gen-a"), nil)
		time.Sleep(teamAssignmentInterval)
		synctest.Wait()
		assert.Len(t, fakes.chorus.posted(), 2, "reviewing B must not re-announce unchanged running card A")

		// Transient read error preserves notified state for A.
		source.set(controlplane.TeamAssignments{}, errors.New("temporary read error"))
		time.Sleep(teamAssignmentInterval)
		synctest.Wait()
		source.set(skepticSet("gen-a"), nil)
		time.Sleep(teamAssignmentInterval)
		synctest.Wait()
		assert.Len(t, fakes.chorus.posted(), 2, "transient assignment read failure must not re-announce A")

		// Simultaneous [C, D] arriving before one scan coalesces into one Chorus post,
		// and reviewing D leaves C without a duplicate notice.
		source.set(skepticSet("gen-c", "gen-d"), nil)
		time.Sleep(teamAssignmentInterval)
		synctest.Wait()
		require.Len(t, fakes.chorus.posted(), 3, "simultaneous [C, D] coalesces into one Chorus notice")
		source.set(skepticSet("gen-c"), nil)
		time.Sleep(teamAssignmentInterval)
		synctest.Wait()
		assert.Len(t, fakes.chorus.posted(), 3, "reviewing D after coalesced [C, D] must not re-announce C")

		// Clearing all owed work and later re-entering gen-c (e.g. rollback revision) wakes Skeptic again.
		source.set(skepticSet(), nil)
		time.Sleep(teamAssignmentInterval)
		synctest.Wait()
		source.set(skepticSet("gen-c"), nil)
		time.Sleep(teamAssignmentInterval)
		synctest.Wait()
		assert.Len(t, fakes.chorus.posted(), 4, "re-entering gen-c after leaving Unread wakes Skeptic again")
	})
}

// TestSkepticQueueRecoveryReawakensOnce proves recovery wakes a Skeptic
// even after its reminder was sent. A served self-read retires the wake,
// and a newer failure survives both an older read and an in-flight post.
func TestSkepticQueueRecoveryReawakensOnce(t *testing.T) {
	server, fakes := teamServer(t)
	server.team.dependencies.InstalledAgents = func(context.Context) ([]InstalledAgent, error) {
		return []InstalledAgent{{
			Option: &genhighbay.InstalledAgentOption{
				Client: "codex", Program: "/bin/codex", ModelSupported: true, LaunchOptionsStatus: "reported",
			},
		}}, nil
	}
	require.NoError(t, ensureSkepticForTest(server, t.Context()))
	record, _ := server.currentTeam()
	handle, channel := teamName("skeptic", record.ID), "#"+record.Team
	server.team.observed.chorusRead(&genchorus.SwarmView{
		Agents: []*genchorus.Agent{{Handle: handle, Channels: []string{channel}}},
	}, true)
	archived := controlplane.AssignmentGeneration{
		Role: "skeptic", Generation: "archived", Delivery: controlplane.AssignmentUnreadWork,
	}
	current := controlplane.AssignmentGeneration{
		Role: "skeptic", Generation: "current", Delivery: controlplane.AssignmentUnreadWork,
	}
	newReview := controlplane.AssignmentGeneration{
		Role: "skeptic", Generation: "new-review", Delivery: controlplane.AssignmentUnreadWork,
	}
	healthy := controlplane.TeamAssignments{
		SkepticHasWork: true, Unread: []controlplane.AssignmentGeneration{archived, current},
	}
	read := func(assignments controlplane.TeamAssignments) {
		t.Helper()
		_, known := server.refreshAssignments(t.Context(), func(context.Context) (controlplane.TeamAssignments, error) {
			return assignments, nil
		})
		require.True(t, known)
	}
	read(healthy)
	require.Len(t, fakes.chorus.posted(), 1)
	server.team.observed.assignmentPosted(current, reminderAssignmentPost, server.now(), 2, 0)
	read(controlplane.TeamAssignments{
		SkepticHasWork: true, Unread: []controlplane.AssignmentGeneration{current, newReview},
		UnresolvedSkeptic: []controlplane.AssignmentGeneration{archived},
	})
	posts := fakes.chorus.posted()
	require.Len(t, posts, 2)
	assert.Contains(t, posts[1].Text, "Highbay will notify you when it can read the assignment")
	assert.True(t, server.team.observed.notifiedOf(archived), "unknown eligibility does not discard its delivery")

	healthy.Unread = append(healthy.Unread, newReview)
	_, known := server.refreshAssignments(t.Context(), func(context.Context) (controlplane.TeamAssignments, error) {
		server.SkepticQueueReadBlocked()
		return healthy, nil
	})
	assert.True(t, known)
	assert.Len(t, fakes.chorus.posted(), 2, "a failure during the read requires fresh evidence")
	read(healthy)
	posts = fakes.chorus.posted()
	require.Len(t, posts, 3, "recovery wakes all affected reviews in one post even after the reminder")
	assert.Contains(t, posts[2].Text, "design review work is available")
	read(healthy)
	assert.Len(t, fakes.chorus.posted(), 3, "the next read has no recovery notice to send")

	server.SkepticQueueReadBlocked()
	server.BeginSkepticQueueRead().Assignment(archived)
	read(healthy)
	assert.Len(t, fakes.chorus.posted(), 3, "an exact agent read already delivered work")

	server.SkepticQueueReadBlocked()
	olderRead := server.BeginSkepticQueueRead()
	server.SkepticQueueReadBlocked()
	olderRead.Assignment(archived)
	fakes.chorus.mu.Lock()
	fakes.chorus.beforePost = func(context.Context, *genchorus.PostMessagePayload) error {
		server.SkepticQueueReadBlocked()
		return nil
	}
	fakes.chorus.mu.Unlock()
	read(healthy)
	require.Len(t, fakes.chorus.posted(), 4, "the older exact read did not cover the newer failure")
	fakes.chorus.mu.Lock()
	fakes.chorus.beforePost = nil
	fakes.chorus.mu.Unlock()
	read(healthy)
	require.Len(t, fakes.chorus.posted(), 5, "the preceding post did not cover the failure it raced")
	read(healthy)
	assert.Len(t, fakes.chorus.posted(), 5, "the fresh accepted post covers that failure once")
}

// TestSkepticWakesWhenAnExcludedReviewReturns exercises the posts a waiting
// Skeptic sees when the supervisor missed the checkout's interval at landing.
func TestSkepticWakesWhenAnExcludedReviewReturns(t *testing.T) {
	server, fakes := teamServer(t)
	server.team.dependencies.InstalledAgents = func(context.Context) ([]InstalledAgent, error) {
		return []InstalledAgent{{
			Option: &genhighbay.InstalledAgentOption{
				Client: "codex", Program: "/bin/codex", ModelSupported: true, LaunchOptionsStatus: "reported",
			},
		}}, nil
	}
	require.NoError(t, ensureSkepticForTest(server, t.Context()))
	record, _ := server.currentTeam()
	handle, channel := teamName("skeptic", record.ID), "#"+record.Team
	server.team.observed.chorusRead(&genchorus.SwarmView{
		Agents: []*genchorus.Agent{{Handle: handle, Channels: []string{channel}}},
	}, true)
	archived := controlplane.AssignmentGeneration{
		Role: "skeptic", Generation: "archived", Delivery: controlplane.AssignmentUnreadWork,
	}
	newReview := controlplane.AssignmentGeneration{
		Role: "skeptic", Generation: "new-review", Delivery: controlplane.AssignmentUnreadWork,
	}
	owed := controlplane.TeamAssignments{
		SkepticHasWork: true, Unread: []controlplane.AssignmentGeneration{archived},
	}
	landed := []controlplane.AssignmentGeneration{archived}
	reviewRead := func(assignments controlplane.TeamAssignments) {
		t.Helper()
		_, known := server.refreshAssignments(t.Context(), func(context.Context) (controlplane.TeamAssignments, error) {
			return assignments, nil
		})
		require.True(t, known)
	}
	wake := func(index int) {
		t.Helper()
		post := fakes.chorus.posted()[index]
		assert.Equal(t, channel, post.To)
		assert.Contains(t, post.Text, "@"+handle+" Highbay: design review work is available.")
		assert.Contains(t, post.Text, "get_skeptic_assignment")
	}

	reviewRead(owed)
	require.Len(t, fakes.chorus.posted(), 1)
	server.team.observed.assignmentPosted(archived, reminderAssignmentPost, server.now(), 2, 0)
	served := server.BeginSkepticQueueRead()
	require.True(t, served.NoWork(landed))
	require.False(t, served.NoWork(landed), "an older copy of the same result has no effect")
	reviewRead(owed)
	require.Len(t, fakes.chorus.posted(), 2, "the checkout moved back before the supervisor saw landing")
	wake(1)
	reviewRead(owed)
	require.Len(t, fakes.chorus.posted(), 2)

	olderNoWork := server.BeginSkepticQueueRead()
	server.BeginSkepticQueueRead().Assignment(archived)
	require.False(t, olderNoWork.NoWork(landed), "an older landed sample cannot replace an exact read")
	require.True(t, server.BeginSkepticQueueRead().NoWork(landed))
	_, known := server.refreshAssignments(t.Context(), func(context.Context) (controlplane.TeamAssignments, error) {
		server.BeginSkepticQueueRead().Assignment(archived)
		return owed, nil
	})
	require.True(t, known)
	reviewRead(owed)
	require.Len(t, fakes.chorus.posted(), 2, "the exact read racing the renewed wake already delivered the work")

	require.True(t, server.BeginSkepticQueueRead().NoWork(landed))
	fakes.chorus.interceptPosts(func(context.Context, *genchorus.PostMessagePayload) error {
		assert.True(t, server.BeginSkepticQueueRead().NoWork(landed))
		return nil
	})
	reviewRead(owed)
	require.Len(t, fakes.chorus.posted(), 3)
	fakes.chorus.interceptPosts(nil)
	reviewRead(owed)
	require.Len(t, fakes.chorus.posted(), 4, "a post in flight cannot satisfy a later served no-work result")
	wake(3)
	reviewRead(owed)
	require.Len(t, fakes.chorus.posted(), 4)

	require.True(t, server.BeginSkepticQueueRead().NoWork(landed))
	unrelated := controlplane.TeamAssignments{
		SkepticHasWork: true, Unread: []controlplane.AssignmentGeneration{newReview},
	}
	reviewRead(unrelated)
	posts := fakes.chorus.posted()
	require.Len(t, posts, 5)
	assert.Contains(t, posts[4].Text, "@"+handle+" Highbay: design review is waiting.")
	reviewRead(unrelated)
	assert.Len(t, fakes.chorus.posted(), 5, "a review that stays landed never wakes the worker again")
}

// TestTesterNoticesReachAJoinedMember checks that a new verdict reaches the
// same Tester after its assignment, even without a Chorus watcher.
func TestTesterNoticesReachAJoinedMember(t *testing.T) {
	server, fakes := teamServer(t)
	require.NoError(t, server.RegisterBuildRoles(t.Context(), controlplane.TestWriterOnly{
		TestWriterFolder: t.TempDir(),
	}))
	record, _ := server.currentTeam()
	tester := teamName("test_writer", record.ID)
	channel := "#" + record.Team
	source := &assignmentSource{assignments: controlplane.TeamAssignments{
		Unread: []controlplane.AssignmentGeneration{{Role: "test_writer", Generation: "assignment"}},
	}}
	server.refreshAssignments(t.Context(), source.read)
	require.Empty(t, fakes.chorus.posted())

	server.team.observed.chorusRead(&genchorus.SwarmView{
		Agents: []*genchorus.Agent{{Handle: tester, Channels: []string{channel}}},
	}, true)
	server.refreshAssignments(t.Context(), source.read)
	require.Len(t, fakes.chorus.posted(), 1)
	source.set(controlplane.TeamAssignments{
		Unread: []controlplane.AssignmentGeneration{{Role: "test_writer", Generation: "verdict"}},
	}, nil)
	server.refreshAssignments(t.Context(), source.read)
	server.refreshAssignments(t.Context(), source.read)
	posts := fakes.chorus.posted()
	require.Len(t, posts, 2)
	for _, post := range posts {
		assert.Equal(t, channel, post.To)
		assert.Contains(t, post.Text, "@"+tester+" ")
		assert.Contains(t, post.Text, "get_test_writer_assignment")
	}
}

// TestSuperviseStopsWorkersOfAFinishedBuild checks that the workers of a
// merged build are ended without anyone asking.
func TestSuperviseStopsWorkersOfAFinishedBuild(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server, fakes := teamServer(t)
		buildTeam(t, server)
		build := controlplane.BuildIdentity{ChangeID: "change", StartedAt: time.Unix(10, 0)}
		source := &assignmentSource{assignments: controlplane.TeamAssignments{BuildIdentity: &build, BuilderHasWork: true, TestWriterHasWork: true,
			Target: &genhighbay.BuildTarget{ID: fixtureBuildTargetID}, TargetReady: true}}
		supervise(t, server, source)
		err := server.StartBuildWorkers(userContext(server.state), fixtureBuildTargetID)
		require.NoError(t, err)
		synctest.Wait()
		require.Len(t, fakes.core.runs, 2)

		source.set(controlplane.TeamAssignments{BuildIdentity: &build, Merged: true}, nil)
		time.Sleep(teamAssignmentInterval)
		synctest.Wait()
		assert.Len(t, fakes.core.kills, 2)
		stopped := roleOf(t, server, "builder")
		assert.Equal(t, "ended", stopped.State, "the removed terminal keeps the confirmed stop")
		assert.Equal(t, genhighbay.RoleAvailability("stopped"), stopped.Availability)
		assert.False(t, stopped.HasTerminal)
	})
}

// TestSuperviseEndsWithTheServer checks that the supervisor returns when the
// server's lifetime ends, even though its caller's context lives on.
func TestSuperviseEndsWithTheServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		state := testState(t)
		lifetime, stop := context.WithCancel(t.Context())
		_, dependencies := fixtureTeam(lifetime)
		server, err := NewServer(state, func() {}, dependencies)
		require.NoError(t, err)
		done := make(chan error, 1)
		go func() {
			done <- server.Supervise(t.Context(), (&assignmentSource{}).read, make(chan struct{}, 1))
		}()
		synctest.Wait()
		stop()
		assert.NoError(t, <-done)
	})
}
