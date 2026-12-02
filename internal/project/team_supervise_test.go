// These tests run the supervisor's loops against the stand-ins, on a virtual
// clock, to cover what they keep current and how they recover.
package project

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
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
func supervise(t *testing.T, server *Server, source *assignmentSource) {
	t.Helper()
	server.BindAssignments(source.read)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- server.Supervise(ctx, source.read) }()
	t.Cleanup(func() {
		cancel()
		assert.NoError(t, <-done)
	})
	synctest.Wait()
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
		}}
		supervise(t, server, source)
		assert.Equal(t, "not_started", roleOf(t, server, "builder").State)

		_, err := server.StartAgents(userContext(server.state), nil)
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
		assert.Equal(t, "Hello", conversation.Messages[0].Text)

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
		supervise(t, server, source)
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
			Text: "@" + builder + " Highbay: you have an unread assignment. Use list_builder_assignments and get_builder_assignment to read it. Highbay reads no replies.",
		}, posts[0])

		time.Sleep(2 * teamAssignmentInterval)
		synctest.Wait()
		assert.Len(t, fakes.chorus.posted(), 1, "one notice per assignment generation")

		fakes.chorus.fail(errors.New("connection refused"))
		source.set(owed("g2"), nil)
		time.Sleep(teamAssignmentInterval)
		synctest.Wait()
		assert.Len(t, fakes.chorus.posted(), 1, "the failed post is not counted as told")
		fakes.chorus.fail(nil)
		time.Sleep(teamAssignmentInterval + teamRetryDelay)
		synctest.Wait()
		assert.Len(t, fakes.chorus.posted(), 2, "the new generation is told once Chorus is back")

		source.set(controlplane.TeamAssignments{}, errors.New("store locked"))
		time.Sleep(teamAssignmentInterval)
		synctest.Wait()
		assert.Equal(t, "unknown", roleOf(t, server, "builder").Assignment, "a failed read is unknown, not no work")
	})
}

// TestSuperviseDeduplicatesOverlappingSkepticGenerations verifies that
// overlapping Skeptic revisions ([A] -> [A, B] -> [A], simultaneous [C, D] -> [C],
// transient read failures, and rollback re-entry [A] -> [] -> [A]) notify once
// per newly owed revision without re-announcing unchanged owed revisions.
func TestSuperviseDeduplicatesOverlappingSkepticGenerations(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server, fakes := teamServer(t)
		server.team.dependencies.DiscoverAgents = func(context.Context) ([]*genhighbay.InstalledAgentOption, error) {
			return []*genhighbay.InstalledAgentOption{
				{Client: "codex", Program: "/bin/codex", ModelSupported: true},
			}, nil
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
		require.NoError(t, server.EnsureSkeptic(t.Context()))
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

// TestSuperviseStopsWorkersOfAFinishedBuild checks that the workers of a
// merged build are ended without anyone asking.
func TestSuperviseStopsWorkersOfAFinishedBuild(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		server, fakes := teamServer(t)
		buildTeam(t, server)
		build := controlplane.BuildIdentity{ChangeID: "change", StartedAt: time.Unix(10, 0)}
		source := &assignmentSource{assignments: controlplane.TeamAssignments{BuildIdentity: &build, BuilderHasWork: true, TestWriterHasWork: true}}
		supervise(t, server, source)
		_, err := server.StartAgents(userContext(server.state), nil)
		require.NoError(t, err)
		synctest.Wait()
		require.Len(t, fakes.core.runs, 2)

		source.set(controlplane.TeamAssignments{BuildIdentity: &build, Merged: true}, nil)
		time.Sleep(teamAssignmentInterval)
		synctest.Wait()
		assert.Len(t, fakes.core.kills, 2)
		assert.Equal(t, "not_started", roleOf(t, server, "builder").State, "the removed terminal leaves nothing behind")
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
		go func() { done <- server.Supervise(t.Context(), (&assignmentSource{}).read) }()
		synctest.Wait()
		stop()
		assert.NoError(t, <-done)
	})
}

// rmapChorusStandin mirrors Chorus v1.2.0's View and readUnread contracts:
// PostMessage and drainUnread cursor writes wake rmap subscribers, whereas
// acquireWatch and releaseWatch mutate WatchingOnThisServer in memory without
// signaling rmap subscribers, and View rebuilds at call entry only.
type rmapChorusStandin struct {
	mu       sync.Mutex
	swarm    string
	channel  string
	watching map[string]bool
	readSeq  map[string]int
	mention  map[string]int
	messages []*genchorus.Message
	subs     map[chan struct{}]struct{}
}

func newRmapChorusStandin(swarm string, handles ...string) *rmapChorusStandin {
	watching := make(map[string]bool, len(handles))
	readSeq := make(map[string]int, len(handles))
	for _, h := range handles {
		watching[h] = true
		readSeq[h] = 0
	}
	return &rmapChorusStandin{
		swarm:    swarm,
		channel:  "#" + swarm,
		watching: watching,
		readSeq:  readSeq,
		mention:  map[string]int{},
		subs:     make(map[chan struct{}]struct{}),
	}
}

func (c *rmapChorusStandin) connect(context.Context) (TeamChorus, error) { return c, nil }

func (c *rmapChorusStandin) notifyRmapLocked() {
	for ch := range c.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// setWatch mutates WatchingOnThisServer without signaling rmap subscribers,
// matching Chorus's in-memory acquireWatch and defer releaseWatch.
func (c *rmapChorusStandin) setWatch(handle string, active bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.watching[handle] = active
}

// drainBeforeRelease simulates Chorus readUnread committing cursorMapKey in
// drainUnread while WatchingOnThisServer is still true (right before defer
// releaseWatch executes).
func (c *rmapChorusStandin) drainBeforeRelease(handle string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.messages) > 0 {
		c.readSeq[handle] = c.messages[len(c.messages)-1].Seq
	}
	c.notifyRmapLocked()
}

func (c *rmapChorusStandin) buildLocked() *genchorus.SwarmView {
	var agents []*genchorus.Agent
	var positions []*genchorus.Position
	head := len(c.messages)
	handles := make([]string, 0, len(c.readSeq))
	for handle := range c.readSeq {
		handles = append(handles, handle)
	}
	slices.Sort(handles)
	for _, handle := range handles {
		read := c.readSeq[handle]
		agents = append(agents, &genchorus.Agent{
			Handle:               handle,
			LastSeenUnix:         1_700_000_000,
			Channels:             []string{c.channel},
			WatchingOnThisServer: c.watching[handle],
		})
		positions = append(positions, &genchorus.Position{
			Handle:    handle,
			ReadSeq:   read,
			Behind:    max(0, head-read),
			Mentioned: c.mention[strings.ToLower(handle)] > read,
		})
	}
	msgs := make([]*genchorus.Message, len(c.messages))
	copy(msgs, c.messages)
	view := &genchorus.SwarmView{
		Swarm:  c.swarm,
		Agents: agents,
		Channels: []*genchorus.Channel{{
			Name:      c.channel,
			HeadSeq:   head,
			Positions: positions,
			Messages:  msgs,
		}},
		Inboxes: []*genchorus.Inbox{},
	}
	raw, err := json.Marshal(view)
	if err != nil {
		panic(err)
	}
	sum := sha256.Sum256(raw)
	view.Etag = `"` + hex.EncodeToString(sum[:16]) + `"`
	return view
}

func (c *rmapChorusStandin) View(ctx context.Context, p *genchorus.ViewPayload) (*genchorus.SwarmView, error) {
	known := ""
	if p.IfNoneMatch != nil {
		known = *p.IfNoneMatch
	}
	c.mu.Lock()
	var notify chan struct{}
	if known != "" && p.Wait > 0 {
		notify = make(chan struct{}, 1)
		c.subs[notify] = struct{}{}
		defer func() {
			c.mu.Lock()
			delete(c.subs, notify)
			c.mu.Unlock()
		}()
	}
	res := c.buildLocked()
	c.mu.Unlock()
	if res.Etag != known {
		return res, nil
	}
	if p.Wait == 0 {
		return nil, genchorus.MakeNotModified(errors.New("not modified"))
	}
	timer := time.NewTimer(time.Duration(p.Wait) * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
			return nil, genchorus.MakeNotModified(errors.New("not modified"))
		case <-notify:
			c.mu.Lock()
			res = c.buildLocked()
			c.mu.Unlock()
			if res.Etag != known {
				return res, nil
			}
		}
	}
}

func (c *rmapChorusStandin) PostMessage(_ context.Context, p *genchorus.PostMessagePayload) (*genchorus.PostMessageResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	seq := len(c.messages) + 1
	human := p.Kind == "human"
	msg := &genchorus.Message{
		Seq:      seq,
		Sender:   p.Sender,
		Text:     p.Text,
		SentAtMs: int64(1_700_000_000_000 + seq),
		Human:    &human,
		Model:    &p.Kind,
	}
	c.messages = append(c.messages, msg)
	for handle := range c.readSeq {
		if strings.Contains(strings.ToLower(p.Text), "@"+strings.ToLower(handle)) {
			c.mention[strings.ToLower(handle)] = seq
		}
	}
	c.notifyRmapLocked()
	return &genchorus.PostMessageResult{Target: p.To, Message: msg}, nil
}

// TestSuperviseCodexChorusWatchReleaseWithoutRmapSignal verifies that when a
// user posts a message to a Codex guide waiting on chorus watch, drainUnread
// commits ReadSeq while WatchingOnThisServer is still true, and defer
// releaseWatch clears WatchingOnThisServer without emitting an rmap signal,
// Highbay reports "working" throughout ordinary work (without Highbay RPCs),
// preserves accepted guide activity during that work, and clears it only once
// a new idle watch is observed.
func TestSuperviseCodexChorusWatchReleaseWithoutRmapSignal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		state := testState(t)
		fakes, dependencies := fixtureTeam(t.Context())
		guideHandle := teamName("guide", state.Record.ID)
		b1Handle := builderSlotHandle(1, state.Record.ID)
		b2Handle := builderSlotHandle(2, state.Record.ID)
		team := teamName(filepath.Base(state.Record.Directory), state.Record.ID)
		chorusStandin := newRmapChorusStandin(team, guideHandle, b1Handle, b2Handle)
		dependencies.ConnectChorus = chorusStandin.connect

		server, err := NewServer(state, func() {}, dependencies)
		require.NoError(t, err)
		b1Dir := filepath.Join(filepath.Dir(state.Record.Directory), ".highbay-build-1")
		b2Dir := filepath.Join(filepath.Dir(state.Record.Directory), ".highbay-build-2")
		server.state.mu.Lock()
		server.state.Record.Agents = map[string]agentRecord{
			guideHandle: {Role: "guide", Folder: state.Record.Directory},
			b1Handle:    {Role: "builder", Folder: b1Dir},
			b2Handle:    {Role: "builder", Folder: b2Dir},
		}
		server.state.Record.SavedChoices = map[string]roleChoice{
			"guide":   {Client: "codex", Program: "/bin/codex"},
			"builder": {Client: "codex", Program: "/bin/codex"},
		}
		server.state.mu.Unlock()

		codexTerm := func(addr, role, handle, cwd string) hc.Terminal {
			return hc.Terminal{
				Address:    addr,
				State:      hc.StateLive,
				Argv:       []string{"/bin/codex"},
				Cwd:        cwd,
				Labels:     map[string]string{labelProject: state.Record.ID, labelRole: role, labelManaged: "true", "chorus.handle": handle},
				Reported:   true,
				Status:     &hc.Status{App: "codex", State: "working"},
				Foreground: &hc.Foreground{Argv: []string{"/bin/codex"}},
			}
		}
		fakes.core.mu.Lock()
		fakes.core.terminals["t1"] = codexTerm("t1", "guide", guideHandle, state.Record.Directory)
		fakes.core.terminals["t2"] = codexTerm("t2", "builder", b1Handle, b1Dir)
		fakes.core.terminals["t3"] = codexTerm("t3", "builder", b2Handle, b2Dir)
		fakes.core.mu.Unlock()

		source := &assignmentSource{
			assignments: controlplane.TeamAssignments{
				WorkerSlices: map[string]string{
					b1Handle: "intake",
					b2Handle: "correlator",
				},
			},
		}
		supervise(t, server, source)
		assert.Equal(t, "waiting", roleOf(t, server, "guide").State, "initial Codex chorus watch reports waiting")

		roleByHandle := func(handle string) *genhighbay.TeamRoleState {
			team, readErr := server.ReadTeam(t.Context())
			require.NoError(t, readErr)
			for _, r := range team.Roles {
				if r.Handle == handle {
					return r
				}
			}
			require.FailNow(t, "missing handle", handle)
			return nil
		}

		// 0a. An ordinary Team post with no @mention and no ReplyTo does not wake
		// an idle mention-only watcher: Codex guide stays "waiting" both immediately
		// and after the replicated update.
		_, err = server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{
			To:   "team",
			Text: "Thanks, everyone.",
		}, nil)
		require.NoError(t, err)
		assert.Equal(t, "waiting", roleOf(t, server, "guide").State, "unmentioned Team post must not mark Codex guide working")
		synctest.Wait()
		assert.Equal(t, "waiting", roleOf(t, server, "guide").State, "unmentioned Team post keeps Codex guide waiting after view update")

		// 0b. Messaging one service-scoped Builder invalidates only that slice's handle,
		// leaving the sibling Codex Builder waiting.
		intakeKey := "intake"
		_, err = server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{
			To:         "builder",
			ServiceKey: &intakeKey,
			Text:       "Check intake validation",
		}, nil)
		require.NoError(t, err)
		assert.Equal(t, "working", roleByHandle(b1Handle).State, "targeted Builder slice wakes immediately")
		assert.Equal(t, "waiting", roleByHandle(b2Handle).State, "untouched sibling Builder slice stays waiting")
		synctest.Wait()
		assert.Equal(t, "waiting", roleByHandle(b2Handle).State, "untouched sibling Builder slice stays waiting after view update")

		// 1. User posts a message mentioning @guide: ReadTeam immediately reports
		// "working" even before followChorus processes the Chorus notification, so
		// Studio's architectWorking gate cannot prompt a duplicate repair request.
		_, err = server.SendMessage(userContext(server.state), &genhighbay.SendTeamMessagePayload{
			To:   "guide",
			Text: "Add rate limiting",
		}, nil)
		require.NoError(t, err)
		assert.Equal(t, "working", roleOf(t, server, "guide").State, "SendMessage synchronously invalidates cached idle watch before followChorus runs")
		synctest.Wait()
		assert.Equal(t, "working", roleOf(t, server, "guide").State, "unread mention keeps Codex working")

		// 2. Chorus readUnread commits ReadSeq in drainUnread while WatchingOnThisServer is still true,
		// then defer releaseWatch clears WatchingOnThisServer without firing rmap.
		chorusStandin.drainBeforeRelease(guideHandle)
		synctest.Wait()
		assert.Equal(t, "working", roleOf(t, server, "guide").State, "drainUnread snapshot before releaseWatch must not report waiting")

		chorusStandin.setWatch(guideHandle, false)
		time.Sleep(watchReleaseRecheckDelay)
		synctest.Wait()

		// 3. Codex records an accepted step and then spends 15s doing ordinary model/shell work with no Highbay RPCs.
		finish := server.RecordRoleActivity("guide", guideHandle, "chg-1", "Updating draft", nil)
		finish(true, "chg-1")
		for range 15 {
			time.Sleep(time.Second)
			synctest.Wait()
			guideState := roleOf(t, server, "guide")
			assert.Equal(t, "working", guideState.State, "Codex stays working across multi-second shell/model work")
			if assert.NotNil(t, guideState.Activity, "accepted step must survive ordinary work") {
				assert.Equal(t, "Updating draft", *guideState.Activity)
			}
		}

		// 4. Codex finishes its turn and starts a fresh chorus watch (no rmap signal on acquireWatch).
		chorusStandin.setWatch(guideHandle, true)
		time.Sleep(time.Duration(codexChorusViewWait)*time.Second + 100*time.Millisecond)
		synctest.Wait()
		guideState := roleOf(t, server, "guide")
		assert.Equal(t, "waiting", guideState.State, "fresh chorus watch returns Codex to waiting within codexChorusViewWait")
		assert.Nil(t, guideState.Activity, "entering a new idle watch clears the completed turn's step")
	})
}
