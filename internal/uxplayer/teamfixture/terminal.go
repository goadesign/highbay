// This file implements the Herdr operations used by the preview and
// the scripted CLI journeys without invoking an agent.
package teamfixture

import (
	"context"
	"io"
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/goadesign/highbay/internal/hc"
	"github.com/goadesign/highbay/internal/project"
)

type (
	// TerminalConnection follows the fixture events until its project stops.
	TerminalConnection struct {
		team *Team
		done <-chan struct{}
	}

	// fixtureStream shows that the terminal can be opened from the real page.
	fixtureStream struct {
		greeting  chan []byte
		closed    chan struct{}
		closeOnce sync.Once
	}
)

// Run publishes the terminal Highbay started and the scripted agent's
// corresponding registration in Chorus.
func (c TerminalConnection) Run(_ context.Context, req hc.RunRequest) (hc.Terminal, error) {
	t := c.team
	t.mu.Lock()
	defer t.mu.Unlock()
	t.next++
	term := hc.Terminal{
		Address: "t" + strconv.Itoa(t.next), Labels: maps.Clone(req.Labels),
		Argv: slices.Clone(req.Argv), Cwd: req.Cwd, State: hc.StateLive,
		PID: uint32(1000 + t.next), CreatedMS: uint64(time.Now().UnixMilli()),
		Cols: 100, Rows: 32,
	}
	handle := term.Labels["chorus.handle"]
	if handle != "" {
		t.joinTerminal(&term, handle)
		t.notifyChorus()
	}
	t.terms[term.Address] = fixtureTerminal{Terminal: term, program: req.Env[project.ManagedProgramEnv]}
	t.notifyTerms()
	return term, nil
}

// List returns the current terminals that match Herdr's requested selection.
func (c TerminalConnection) List(_ context.Context, req hc.ListRequest) ([]hc.Terminal, error) {
	t := c.team
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.matches(req), nil
}

// Get reads the exact terminal record or reports it missing.
func (c TerminalConnection) Get(_ context.Context, address string) (hc.Terminal, error) {
	t := c.team
	t.mu.Lock()
	defer t.mu.Unlock()
	term, found := t.terms[address]
	if !found {
		return hc.Terminal{}, missingTerminal(address)
	}
	return term.Terminal, nil
}

// Label applies changes to a terminal's labels as Herdr does.
func (c TerminalConnection) Label(_ context.Context, address string, labels map[string]string) (hc.Terminal, error) {
	t := c.team
	t.mu.Lock()
	defer t.mu.Unlock()
	term, found := t.terms[address]
	if !found {
		return hc.Terminal{}, missingTerminal(address)
	}
	previous := term.Labels["chorus.handle"]
	previousTerminal := term.chorusProcessHandle()
	term.Labels = maps.Clone(term.Labels)
	for key, value := range labels {
		if value == "" {
			delete(term.Labels, key)
		} else {
			term.Labels[key] = value
		}
	}
	handle := term.Labels["chorus.handle"]
	if handle != "" && handle != previous {
		delete(t.members, previous)
		t.joinTerminal(&term.Terminal, handle)
	}
	t.terms[address] = term
	if handle != previous || term.chorusProcessHandle() != previousTerminal {
		t.notifyChorus()
	}
	t.notifyTerms()
	return term.Terminal, nil
}

// Kill publishes the terminal's exit; Remove can discard its retained record.
func (c TerminalConnection) Kill(ctx context.Context, address string) (hc.Terminal, error) {
	if err := c.team.EndTerminal(address); err != nil {
		return hc.Terminal{}, err
	}
	return c.Get(ctx, address)
}

// Remove withdraws a terminal that Highbay asked Herdr to remove.
func (c TerminalConnection) Remove(_ context.Context, address string) error {
	c.team.RemoveTerminal(address)
	return nil
}

// RemoveTerminal withdraws the Core record. A Chorus watch for its handle is
// independent and can remain present after the terminal disappears.
func (t *Team) RemoveTerminal(address string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	term := t.terms[address]
	delete(t.terms, address)
	t.notifyTerms()
	if term.chorusProcessHandle() != "" {
		t.notifyChorus()
	}
}

// SubscribeEvents reports an initial snapshot and replaces it when the
// fixture changes, just as Herdr supplies a replacement after missed events.
func (c TerminalConnection) SubscribeEvents(
	ctx context.Context, labels map[string]string, emit func(hc.StreamUpdate),
) error {
	t := c.team
	seq := uint64(0)
	for {
		t.mu.Lock()
		update := t.matches(hc.ListRequest{All: true, Labels: labels})
		changed := t.termsChanged
		t.mu.Unlock()
		if seq == 0 {
			emit(hc.Snapshot{Seq: seq, Terminals: update})
		} else {
			emit(hc.Missed{Seq: seq, Terminals: update})
		}
		seq++
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-changed:
		}
	}
}

// Attach gives Chromium an actual terminal viewer stream with a plain fixture
// greeting. No input is executed or sent to the host.
func (c TerminalConnection) Attach(ctx context.Context, req hc.AttachRequest) (project.TerminalStream, error) {
	term, err := c.Get(ctx, req.Terminal)
	if err != nil {
		return nil, err
	}
	if term.State != hc.StateLive {
		return nil, hc.ErrFinished
	}
	stream := &fixtureStream{greeting: make(chan []byte, 1), closed: make(chan struct{})}
	stream.greeting <- []byte("Highbay scripted agent\r\n")
	return stream, nil
}

// Done closes when the owning fixture ends.
func (c TerminalConnection) Done() <-chan struct{} { return c.done }

// Close leaves the fixture's state intact for the duration of its scenario.
func (c TerminalConnection) Close() error { return nil }

// Recv serves the fixture greeting, then waits for the viewer to leave.
func (s *fixtureStream) Recv(ctx context.Context) (hc.AttachEvent, error) {
	select {
	case greeting := <-s.greeting:
		return hc.TerminalOutput{Data: greeting}, nil
	case <-s.closed:
		return nil, io.EOF
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// WriteInput accepts fixture keystrokes without executing them.
func (s *fixtureStream) WriteInput([]byte) error { return nil }

// Resize acknowledges a size change from the fixture viewer.
func (s *fixtureStream) Resize(uint16, uint16) error { return nil }

// Focus acknowledges a focus change from the fixture viewer.
func (s *fixtureStream) Focus(bool) error { return nil }

// GrantCredit acknowledges bytes consumed by the fixture viewer.
func (s *fixtureStream) GrantCredit(uint32) error { return nil }

// Close unblocks the fixture viewer.
func (s *fixtureStream) Close() error {
	s.closeOnce.Do(func() { close(s.closed) })
	return nil
}

// joinTerminal records the scripted Chorus join and its claim on this process.
// The caller holds mu.
func (t *Team) joinTerminal(term *hc.Terminal, handle string) {
	term.Labels["chorus.process-start"] = strconv.FormatUint(uint64(term.PID), 10) + ":fixture"
	t.wake = append(t.wake, Observation{Kind: "terminal_labeled", Recipient: handle})
	t.join("#"+term.Labels["chorus.swarm"], handle)
}

// chorusProcessHandle returns the participant whose terminal is still available.
func (term fixtureTerminal) chorusProcessHandle() string {
	if term.State != hc.StateLive || term.Labels["chorus.process-start"] == "" {
		return ""
	}
	return term.Labels["chorus.handle"]
}

// matches returns stable address order so parallel script actors are reproducible.
func (t *Team) matches(req hc.ListRequest) []hc.Terminal {
	matched := []hc.Terminal{}
	for _, address := range slices.Sorted(maps.Keys(t.terms)) {
		term := t.terms[address]
		labelsMatch := true
		for key, value := range req.Labels {
			if term.Labels[key] != value {
				labelsMatch = false
				break
			}
		}
		if labelsMatch && (req.All || term.State == hc.StateLive) {
			matched = append(matched, term.Terminal)
		}
	}
	return matched
}

// missingTerminal returns the same typed absence as the Herdr client.
func missingTerminal(address string) error {
	return &hc.KindError{Kind: "not_found", Message: "no terminal " + address}
}
