// This file lets the page's terminal drawer attach to a role's terminal: it
// mints the single-use ticket that authorizes one WebSocket, and relays that
// connection's frames to and from herdr-core.
package project

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/controlplane"
	"github.com/goadesign/highbay/internal/hc"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
)

type (
	// terminalTickets holds the tickets that were minted and not yet used.
	// A ticket stands in for the session credential on the one request that
	// cannot carry it: a browser sets no header on a WebSocket upgrade.
	terminalTickets struct {
		// mu guards open.
		mu sync.Mutex
		// open maps each unused ticket to what it authorizes.
		open map[string]terminalTicket
	}

	// terminalTicket authorizes one attach to one role's terminal by the
	// session that asked for it.
	terminalTicket struct {
		// role is the role whose terminal may be attached.
		role string
		// handle is the registered agent the owner selected.
		handle string
		// terminal is the addressed herdr-core terminal when the ticket was minted.
		terminal string
		// serviceKey is the scoped service slice key when minted for a
		// service-slice builder, or "" otherwise.
		serviceKey string
		// caller is the browser session's caller identity.
		caller string
		// expires is when the ticket stops being accepted.
		expires time.Time
	}
)

const (
	// terminalTicketLifetime is how long a ticket is accepted. The page uses
	// it in the request that immediately follows minting it.
	terminalTicketLifetime = 30 * time.Second
	// terminalHistory is how many scrollback lines a viewer's first paint
	// includes.
	terminalHistory = 200
	// terminalOpenFailed refuses an attach when opening or listing the
	// agent's terminal in Herdr failed: the caller checks that Herdr is
	// running, then reconnects.
	terminalOpenFailed = "Highbay failed to open the terminal. Check that Herdr is running, then reconnect."
	// terminalSelectionStale refuses when the ticket's selection no longer
	// matches the registered roles: the caller chooses an agent again.
	terminalSelectionStale = "The terminal selection is no longer valid. Choose an agent again in Agents."
	// terminalMissing refuses when the agent has no live terminal: the
	// caller checks its status in Agents.
	terminalMissing = "This agent has no open terminal. Check its status in Agents."
)

// CreateTerminalTicket mints a single-use ticket for the registered agent and
// terminal selected by the caller. A service slice must still belong to that agent.
func (s *Server) CreateTerminalTicket(
	ctx context.Context, p *genhighbay.CreateTerminalTicketPayload,
) (*genhighbay.TerminalTicketResult, error) {
	principal, ok := controlplane.PrincipalFromContext(ctx)
	if !ok {
		return nil, genhighbay.MakeForbidden(errors.New("caller may not access this project team"))
	}
	grant := terminalTicket{role: p.Role, handle: p.AgentHandle, caller: principal.CallerID}
	if p.ServiceKey != nil {
		grant.serviceKey = *p.ServiceKey
	}
	terminal, err := s.resolveTicketTerminal(ctx, grant)
	if err != nil {
		return nil, err
	}
	grant.terminal = terminal.Address
	ticket, err := randomCredential()
	if err != nil {
		return nil, err
	}
	expires := s.team.tickets.add(ticket, grant, s.now())
	return &genhighbay.TerminalTicketResult{
		Ticket: ticket, TerminalID: grant.terminal, ExpiresAt: expires.UTC().Format(time.RFC3339Nano),
	}, nil
}

// AttachTerminal consumes the request's ticket and relays one viewer's
// frames between the page and the role's terminal until the page disconnects
// or the terminal's stream closes. A terminal the user attached (lacking
// labelManaged) is always observed passively so the browser never resizes or
// sends keystrokes into the user's own session. An unusable ticket is
// unprocessable; a role with no live terminal, or with more than one, is
// terminal_unavailable. Both are answered before the connection is upgraded.
func (s *Server) AttachTerminal(
	ctx context.Context, p *genhighbay.AttachRoleTerminalPayload, viewer genhighbay.AttachRoleTerminalServerStream,
) error {
	ctx, span := otel.Tracer("highbay/project").Start(ctx, "highbay.project.attach_terminal")
	defer span.End()
	span.SetAttributes(attribute.String("team.role", p.Role), attribute.Bool("terminal.observe", p.Observe))
	var serviceKey string
	if p.ServiceKey != nil {
		serviceKey = *p.ServiceKey
		span.SetAttributes(attribute.String("team.service_key", serviceKey))
	}
	principal, ok := controlplane.PrincipalFromContext(ctx)
	var grant terminalTicket
	if ok {
		grant, ok = s.team.tickets.takeGrant(p.Ticket, terminalTicket{
			role:       p.Role,
			serviceKey: serviceKey,
			caller:     principal.CallerID,
		}, s.now())
	}
	if !ok {
		return genhighbay.MakeUnprocessable(errors.New("the terminal ticket is used, expired or for another role; open the terminal again"))
	}
	terminal, err := s.resolveTicketTerminal(ctx, grant)
	if err != nil {
		return err
	}
	if terminal.Address != grant.terminal {
		return terminalUnavailable(terminalSelectionStale)
	}
	observe := p.Observe || terminal.Labels[labelManaged] != "true"
	span.SetAttributes(attribute.Bool("terminal.observe", observe))
	client, err := s.team.terminals.client(ctx, s.team.dependencies.DialTerminals)
	if err != nil {
		return terminalUnavailable(terminalOpenFailed)
	}
	stream, err := client.Attach(ctx, hc.AttachRequest{
		Terminal: terminal.Address,
		Cols:     uint16(p.Cols),
		Rows:     uint16(p.Rows),
		History:  terminalHistory,
		Observe:  observe,
	})
	if err != nil {
		return terminalUnavailable(terminalOpenFailed)
	}
	err = errors.Join(relayTerminal(ctx, stream, viewer, observe), stream.Close())
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "terminal stream failed")
	}
	// The connection is already upgraded: there is no response left to carry
	// an error, and the page sees the stream end.
	return nil
}

// relayTerminal copies the terminal's events to the viewer and, on its own
// goroutine, the viewer's frames to the terminal. When observe is true, only
// flow-control credit frames from the viewer are forwarded so passive watching
// never sends input, focus changes, or grid resizes. It returns when the
// terminal's stream closes, after telling the viewer why, or when the viewer
// disconnects. A viewer that simply leaves is not an error.
func relayTerminal(
	ctx context.Context, stream TerminalStream, viewer genhighbay.AttachRoleTerminalServerStream, observe bool,
) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	viewerLeft := make(chan error, 1)
	go relayViewerFrames(ctx, stream, viewer, observe, cancel, viewerLeft)
	err := relayTerminalEvents(ctx, stream, viewer)
	// Closing the viewer's connection ends relayViewerFrames' read.
	closeErr := viewer.Close()
	inputErr := <-viewerLeft
	if ctx.Err() != nil && errors.Is(err, context.Canceled) {
		// The viewer left first; its own error, if any, is the cause.
		return inputErr
	}
	return errors.Join(err, closeErr)
}

// relayTerminalEvents sends each event of the terminal's stream to the
// viewer until the stream closes or ctx ends.
func relayTerminalEvents(ctx context.Context, stream TerminalStream, viewer genhighbay.AttachRoleTerminalServerStream) error {
	for {
		event, err := stream.Recv(ctx)
		if err != nil {
			return err
		}
		var frame genhighbay.TerminalServerEvent
		switch event := event.(type) {
		case hc.TerminalOutput:
			frame = genhighbay.NewTerminalServerEventOutput(&genhighbay.TerminalOutputFrame{Data: event.Data})
		case hc.TerminalResized:
			frame = genhighbay.NewTerminalServerEventResize(&genhighbay.TerminalResize{Cols: int(event.Cols), Rows: int(event.Rows)})
		case hc.TerminalClosed:
			closed := &genhighbay.TerminalClosed{Reason: event.Reason.Reason}
			if closed.Reason == "" {
				closed.Reason = "detached"
			}
			if code := event.Reason.ExitCode; code != nil {
				value := int(*code)
				closed.ExitCode = &value
			}
			if signal := event.Reason.Signal; signal != nil {
				value := int(*signal)
				closed.Signal = &value
			}
			return viewer.SendWithContext(ctx, &genhighbay.TerminalServerFrame{ServerFrame: genhighbay.NewTerminalServerEventClosed(closed)})
		}
		if err := viewer.SendWithContext(ctx, &genhighbay.TerminalServerFrame{ServerFrame: frame}); err != nil {
			return err
		}
	}
}

// relayViewerFrames applies each frame the viewer sends to the terminal:
// typed bytes, a new size, a focus change, or credit for output the page has
// drawn. In read-only observe mode, input, resize, and focus frames are
// ignored and only output credit is granted. When the viewer's connection ends
// it cancels the relay and reports on left why, or nil for a viewer that closed
// its connection.
func relayViewerFrames(
	ctx context.Context, stream TerminalStream, viewer genhighbay.AttachRoleTerminalServerStream,
	observe bool, cancel context.CancelFunc, left chan<- error,
) {
	defer cancel()
	for {
		frame, err := viewer.RecvWithContext(ctx)
		if err != nil {
			// The read fails when the page closes the connection and when
			// relayTerminal does; neither is a failure of the stream.
			left <- nil
			return
		}
		if credit, ok := frame.ClientFrame.AsCredit(); ok {
			err = stream.GrantCredit(uint32(credit.Bytes))
		} else if observe {
			continue
		} else if input, ok := frame.ClientFrame.AsInput(); ok {
			err = stream.WriteInput(input.Data)
		} else if resize, ok := frame.ClientFrame.AsResize(); ok {
			err = stream.Resize(uint16(resize.Cols), uint16(resize.Rows))
		} else if focus, ok := frame.ClientFrame.AsFocus(); ok {
			err = stream.Focus(focus.Focused)
		}
		if err != nil {
			left <- err
			return
		}
	}
}

// terminalUnavailable is the page's answer when a role's terminal cannot be
// attached. reason is one of the terminal refusal messages above.
func terminalUnavailable(reason string) error {
	return genhighbay.MakeTerminalUnavailable(errors.New(reason))
}

// resolveTicketTerminal keeps ticket minting and attachment on the same
// registered handle and, for a parallel Builder, the same active service.
func (s *Server) resolveTicketTerminal(ctx context.Context, grant terminalTicket) (hc.Terminal, error) {
	_, roles := s.currentTeam()
	if grant.serviceKey != "" {
		if grant.role != "builder" {
			return hc.Terminal{}, terminalUnavailable(terminalSelectionStale)
		}
		role, found := s.resolveBuilderForService(ctx, roles, grant.serviceKey)
		if !found || role.Handle != grant.handle {
			return hc.Terminal{}, terminalUnavailable(terminalSelectionStale)
		}
		return s.liveWorkerTerminal(ctx, role)
	}
	if grant.role == "builder" && countRole(roles, "builder") > 1 {
		return hc.Terminal{}, terminalUnavailable(terminalSelectionStale)
	}
	at := slices.IndexFunc(roles, func(role teamRole) bool {
		return role.Role == grant.role && role.Handle == grant.handle
	})
	if at < 0 {
		return hc.Terminal{}, terminalUnavailable(terminalSelectionStale)
	}
	return s.liveWorkerTerminal(ctx, roles[at])
}

// liveWorkerTerminal asks herdr-core for the role's one live terminal. It
// matches repair and labeled Builder terminals by their exact Chorus handles.
// Any program can label a terminal in Herdr, so more than one live terminal
// can carry the agent's labels; Highbay then opens none of them, because it
// cannot tell which one is the agent's. Ticket minting and attachment both
// call it, so Highbay also refuses an attach when a second matching terminal
// appeared after the ticket was minted.
func (s *Server) liveWorkerTerminal(ctx context.Context, role teamRole) (hc.Terminal, error) {
	client, err := s.team.terminals.client(ctx, s.team.dependencies.DialTerminals)
	if err != nil {
		return hc.Terminal{}, terminalUnavailable(terminalOpenFailed)
	}
	terminals, err := s.listWorkerTerminals(ctx, client, role)
	if err != nil {
		return hc.Terminal{}, terminalUnavailable(terminalOpenFailed)
	}
	var live []hc.Terminal
	for _, terminal := range terminals {
		if terminal.State == hc.StateLive {
			live = append(live, terminal)
		}
	}
	switch len(live) {
	case 0:
		return hc.Terminal{}, terminalUnavailable(terminalMissing)
	case 1:
		return live[0], nil
	default:
		return hc.Terminal{}, ambiguousTerminal(live)
	}
}

// ambiguousTerminal is the page's answer when more than one live terminal
// carries the agent's labels. It names the first terminals by their Herdr
// addresses, which include the machine for a remote terminal, so the person
// can find them; the count of the rest keeps the message short.
func ambiguousTerminal(terminals []hc.Terminal) error {
	const shown = 3
	addresses := make([]string, 0, min(len(terminals), shown))
	for _, terminal := range terminals[:min(len(terminals), shown)] {
		addresses = append(addresses, terminal.Address)
	}
	list := strings.Join(addresses, ", ")
	if rest := len(terminals) - len(addresses); rest > 0 {
		list += fmt.Sprintf(" and %d more", rest)
	}
	return genhighbay.MakeTerminalUnavailable(fmt.Errorf(
		"More than one terminal matches this agent (%s). Check the agent labels in Herdr, then try again.", list,
	))
}

// add records an unused ticket and returns when it expires. Expired tickets
// are dropped on the way.
func (t *terminalTickets) add(ticket string, grant terminalTicket, now time.Time) time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.open == nil {
		t.open = make(map[string]terminalTicket)
	}
	for value, open := range t.open {
		if !now.Before(open.expires) {
			delete(t.open, value)
		}
	}
	grant.expires = now.Add(terminalTicketLifetime)
	t.open[ticket] = grant
	return grant.expires
}

// grant returns the role and session an unused, unexpired ticket was minted
// for, without using the ticket up.
func (t *terminalTickets) grant(ticket string, now time.Time) (terminalTicket, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	grant, found := t.find(ticket)
	if !found || !now.Before(grant.expires) {
		return terminalTicket{}, false
	}
	return grant, true
}

// take uses a ticket up. It reports whether the ticket was unused, unexpired
// and minted for want's role, service slice and session. A ticket presented for
// anything else is used up too.
func (t *terminalTickets) take(ticket string, want terminalTicket, now time.Time) bool {
	_, ok := t.takeGrant(ticket, want, now)
	return ok
}

// takeGrant atomically consumes ticket and returns its full stored grant when
// it matches want's role, serviceKey, and caller before expiry.
func (t *terminalTickets) takeGrant(ticket string, want terminalTicket, now time.Time) (terminalTicket, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	grant, found := t.find(ticket)
	if !found {
		return terminalTicket{}, false
	}
	delete(t.open, ticket)
	if !now.Before(grant.expires) || grant.role != want.role || grant.serviceKey != want.serviceKey || grant.caller != want.caller {
		return terminalTicket{}, false
	}
	return grant, true
}

// find looks a ticket up without leaking how much of it matched. t.mu is held.
func (t *terminalTickets) find(ticket string) (terminalTicket, bool) {
	var grant terminalTicket
	found := false
	for value, open := range t.open {
		if credentialEqual(ticket, value) {
			grant, found = open, true
		}
	}
	return grant, found
}
