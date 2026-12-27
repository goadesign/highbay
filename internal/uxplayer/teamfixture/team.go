// Package teamfixture stands in for Herdr and Chorus while a named journey
// drives the real project server. It never launches an agent or reaches a host service.
package teamfixture

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	genchorus "github.com/goadesign/chorus/gen/view"
	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/hc"
	"github.com/goadesign/highbay/internal/project"
)

type (
	// Team carries the terminal and conversation events of one isolated project.
	Team struct {
		mu            sync.Mutex
		terms         map[string]fixtureTerminal
		members       map[string]*genchorus.Agent
		posts         map[string][]*genchorus.Message
		positions     map[string]map[string]int
		wake          []Observation
		termsChanged  chan struct{}
		chorusChanged chan struct{}
		next          int
		version       uint64
	}

	// fixtureTerminal retains the program ID delivered in this terminal's launch environment.
	fixtureTerminal struct {
		hc.Terminal
		program string
	}

	// Observation records a label or addressed post at the external boundary.
	// The stand-in does not claim to wake a real terminal.
	Observation struct {
		Kind      string `json:"kind"`
		Recipient string `json:"recipient"`
		Seq       int    `json:"seq,omitempty"`
		ReplyTo   int    `json:"reply_to,omitempty"`
	}
)

// streamGeneration is the generation of every stream the fixture opens.
// Chorus starts a new generation only when it recreates a stream, which the
// fixture never does.
const streamGeneration = "1"

// New creates independent in-memory effects for the project server.
func New() *Team {
	return &Team{
		terms: make(map[string]fixtureTerminal), members: make(map[string]*genchorus.Agent),
		posts: make(map[string][]*genchorus.Message), positions: make(map[string]map[string]int),
		termsChanged: make(chan struct{}), chorusChanged: make(chan struct{}),
	}
}

// Dependencies supplies the test's terminals, channel, and a scripted client
// option. Lifetime ends the project supervisor and the connection.
func (t *Team) Dependencies(lifetime context.Context) project.TeamDependencies {
	options := []*genhighbay.InstalledAgentOption{{
		Client: "codex", Program: "/fixture/codex", Title: "Codex",
		Models: []*genhighbay.InstalledAgentModel{}, DefaultEfforts: []string{},
		CatalogStatus: "unavailable", SignInStatus: "unknown", LaunchOptionsStatus: "reported", ModelSupported: true,
	}}
	return project.TeamDependencies{
		Lifetime:   lifetime,
		IdleWindow: 24 * time.Hour,
		Shell:      "/bin/sh",
		DialTerminals: func(context.Context) (project.TeamTerminals, error) {
			return TerminalConnection{team: t, done: lifetime.Done()}, nil
		},
		ConnectChorus: func(context.Context) (project.TeamChorus, error) {
			return t, nil
		},
		InstalledAgents: func(context.Context) ([]project.InstalledAgent, error) {
			return []project.InstalledAgent{{Option: options[0]}}, nil
		},
		DiscoverAgents: func(context.Context) ([]*genhighbay.InstalledAgentOption, error) {
			return options, nil
		},
		AgentCommand: func(choice *genhighbay.RoleAgentChoice, _ []string, _ string) ([]string, error) {
			return []string{choice.Program}, nil
		},
		AgentEnv: func(context.Context, *project.State) (map[string]string, error) { return nil, nil },
	}
}

// SetStatus reports the program state of the specified terminal via the same
// subscription as Run. Empty status clears the report.
func (t *Team) SetStatus(address, state string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	term, found := t.terms[address]
	if !found {
		return missingTerminal(address)
	}
	if state == "" {
		term.Status = nil
	} else {
		term.Status = &hc.Status{State: state}
		term.Reported = true
		term.StatusMS = uint64(time.Now().UnixMilli())
	}
	t.terms[address] = term
	t.notifyTerms()
	return nil
}

// Terminal returns the live terminal labeled for the exact participant.
func (t *Team) Terminal(handle string) (hc.Terminal, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, term := range t.terms {
		if term.Labels["chorus.handle"] == handle && term.State == hc.StateLive {
			return term.Terminal, true
		}
	}
	return hc.Terminal{}, false
}

// ManagedLaunch returns the address and program ID the fixture received for
// the participant's live managed launch. Scripted clients keep that pair
// for their lifetime, so a client from before a restart remains identifiable.
func (t *Team) ManagedLaunch(handle string) (address, program string, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, term := range t.terms {
		if term.Labels["chorus.handle"] != handle ||
			term.Labels["highbay.managed"] != "true" || term.State != hc.StateLive {
			continue
		}
		if address != "" {
			return "", "", fmt.Errorf("multiple live managed launches for %s", handle)
		}
		address, program = term.Address, term.program
	}
	if program == "" {
		return "", "", fmt.Errorf("no live managed launch with a program ID for %s", handle)
	}
	return address, program, nil
}

// EndTerminal publishes a normal exit without removing the terminal record.
// User-owned sessions and managed agents can both end this way.
func (t *Team) EndTerminal(address string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	term, found := t.terms[address]
	if !found {
		return missingTerminal(address)
	}
	term.State = hc.StateFinished
	term.FinishedMS = uint64(time.Now().UnixMilli())
	term.Foreground = nil
	t.terms[address] = term
	delete(t.members, term.Labels["chorus.handle"])
	t.notifyTerms()
	t.notifyChorus()
	return nil
}

// LabelTerminal changes external terminal ownership without changing saved
// Highbay credentials, as a separately owned fixture terminal would appear.
func (t *Team) LabelTerminal(address string, values map[string]string) error {
	_, err := TerminalConnection{team: t}.Label(context.Background(), address, values)
	return err
}

// AgentMessage posts as the named scripted participant through the Chorus seam.
func (t *Team) AgentMessage(channel, sender, text string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.join(channel, sender)
	t.appendPost(channel, &genchorus.Message{
		Sender: sender, Text: text, Model: new("scripted"),
	})
}

// SetWatching starts or ends a scripted Chorus watch without moving the
// registered participant's read position.
func (t *Team) SetWatching(handle string, watching bool) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	agent, found := t.members[handle]
	if !found || agent.WatchingOnThisServer == watching {
		return fmt.Errorf("%s must be registered with watch state %t", handle, !watching)
	}
	updated := *agent
	updated.WatchingOnThisServer = watching
	t.members[handle] = &updated
	t.notifyChorus()
	return nil
}

// Observations returns only the observed label and post facts for this run.
func (t *Team) Observations() []Observation {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]Observation{}, t.wake...)
}

// View returns an immutable snapshot, or waits for a change at the caller's ETag.
func (t *Team) View(ctx context.Context, p *genchorus.ViewPayload) (*genchorus.SwarmView, error) {
	deadline := time.NewTimer(time.Duration(p.Wait) * time.Second)
	defer deadline.Stop()
	for {
		t.mu.Lock()
		tag := strconv.FormatUint(t.version, 10)
		if p.IfNoneMatch == nil || *p.IfNoneMatch != tag {
			result := t.swarmView(p.Swarm, tag)
			t.mu.Unlock()
			return result, nil
		}
		changed := t.chorusChanged
		t.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline.C:
			return nil, genchorus.MakeNotModified(errors.New("the scripted channel did not change"))
		case <-changed:
		}
	}
}

// PostMessage preserves the human/service distinction and exact reply target
// from Highbay's generated Chorus client, and records who was addressed.
func (t *Team) PostMessage(_ context.Context, p *genchorus.PostMessagePayload) (*genchorus.PostMessageResult, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	message := &genchorus.Message{
		Sender: p.Sender, Text: p.Text, ReplyTo: p.ReplyTo,
		Model: new(p.Kind), Human: new(p.Kind == "human"),
	}
	t.appendPost(p.To, message)
	recipient := ""
	if strings.HasPrefix(p.To, "@") {
		recipient = p.To[1:]
	} else if words := strings.Fields(p.Text); len(words) > 0 && strings.HasPrefix(words[0], "@") {
		recipient = strings.TrimRight(words[0][1:], ",:;.")
	}
	switch {
	case recipient != "" && p.Kind == "service":
		t.wake = append(t.wake, Observation{Kind: "assignment_notice", Recipient: recipient, Seq: message.Seq})
	case p.Kind == "human" && p.ReplyTo != nil && *p.ReplyTo > 0 && *p.ReplyTo < message.Seq:
		replied := t.posts[p.To][*p.ReplyTo-1]
		t.wake = append(t.wake, Observation{
			Kind: "user_reply", Recipient: replied.Sender, Seq: message.Seq, ReplyTo: *p.ReplyTo,
		})
	}
	return &genchorus.PostMessageResult{Target: p.To, Message: message}, nil
}

// join records the participant's channel membership and keeps any existing
// watch on that handle. The caller holds mu.
func (t *Team) join(channel, handle string) {
	if channel == "" || handle == "" {
		return
	}
	agent := &genchorus.Agent{
		Handle: handle, Channels: []string{channel}, Model: new("scripted"),
		LastSeenUnix: time.Now().Unix(),
	}
	if previous := t.members[handle]; previous != nil {
		agent.WatchingOnThisServer = previous.WatchingOnThisServer
	}
	t.members[handle] = agent
	if _, found := t.posts[channel]; !found {
		t.posts[channel] = nil
	}
}

// appendPost creates an immutable message within its own target's sequence,
// at the position Chorus gives a stored entry: the stream's generation and its
// entry ID. Send times never go back within a stream, as entry IDs don't.
func (t *Team) appendPost(target string, message *genchorus.Message) {
	posts := t.posts[target]
	message.Seq = len(posts) + 1
	message.SentAtMs = time.Now().UnixMilli()
	if len(posts) > 0 {
		message.SentAtMs = max(message.SentAtMs, posts[len(posts)-1].SentAtMs)
	}
	message.Position = &genchorus.MessagePosition{
		Generation: streamGeneration, Anchor: entryID(posts, message.SentAtMs),
	}
	t.posts[target] = append(posts, message)
	t.notifyChorus()
}

// MarkChannelRead advances handle's observed read watermark on channel so
// Chorus delivery indicators reflect messages the scripted agent has read.
func (t *Team) MarkChannelRead(channel, handle string, seq int) {
	if channel == "" || handle == "" || seq <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.positions[channel] == nil {
		t.positions[channel] = make(map[string]int)
	}
	if seq > t.positions[channel][handle] {
		t.positions[channel][handle] = seq
		t.notifyChorus()
	}
}

// swarmView returns a detached set of immutable facts. The caller holds mu.
func (t *Team) swarmView(swarm, etag string) *genchorus.SwarmView {
	result := &genchorus.SwarmView{Swarm: swarm, Etag: etag}
	available := make(map[string]bool)
	for _, term := range t.terms {
		if handle := term.chorusProcessHandle(); handle != "" {
			available[handle] = true
		}
	}
	for _, key := range slices.Sorted(maps.Keys(t.members)) {
		agent := *t.members[key]
		agent.TerminalAvailable = available[key]
		result.Agents = append(result.Agents, &agent)
	}
	for _, key := range slices.Sorted(maps.Keys(t.posts)) {
		messages := slices.Clone(t.posts[key])
		if strings.HasPrefix(key, "#") {
			var positions []*genchorus.Position
			for _, handle := range slices.Sorted(maps.Keys(t.positions[key])) {
				readSeq := t.positions[key][handle]
				positions = append(positions, &genchorus.Position{
					Handle:  handle,
					ReadSeq: readSeq,
					Behind:  max(0, len(messages)-readSeq),
				})
			}
			result.Channels = append(result.Channels, &genchorus.Channel{
				Name: key, Generation: new(streamGeneration), HeadSeq: len(messages), Messages: messages,
				Positions: positions,
			})
		} else {
			result.Inboxes = append(result.Inboxes, &genchorus.Inbox{
				Recipient: strings.TrimPrefix(key, "@"), HeadSeq: len(messages), Messages: messages,
			})
		}
	}
	return result
}

// notifyTerms wakes the fake subscription after terminal state changes, under mu.
func (t *Team) notifyTerms() {
	close(t.termsChanged)
	t.termsChanged = make(chan struct{})
}

// notifyChorus wakes the fake View after membership or messages change, under mu.
func (t *Team) notifyChorus() {
	t.version++
	close(t.chorusChanged)
	t.chorusChanged = make(chan struct{})
}

// entryID returns the Redis stream entry ID of a post sent at sentAtMs after
// posts, "<milliseconds>-<index>": the index counts the earlier posts sent in
// the same millisecond.
func entryID(posts []*genchorus.Message, sentAtMs int64) string {
	index := 0
	for i := len(posts) - 1; i >= 0 && posts[i].SentAtMs == sentAtMs; i-- {
		index++
	}
	return fmt.Sprintf("%d-%d", sentAtMs, index)
}
