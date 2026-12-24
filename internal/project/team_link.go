// This file holds the project server's one connection to herdr-core, which
// shows the server only the terminals on its own machine, and its resolved
// Chorus client, replacing either when it stops working.
package project

import (
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/goadesign/highbay/internal/hc"
	"go.opentelemetry.io/otel/trace"
)

type (
	// thisMachine is the herdr-core connection as the project server uses
	// it: it shows only the terminals on the server's own machine. Highbay
	// starts every agent there, and a session attaches only from a terminal
	// there, because it reaches the server on 127.0.0.1 and names the
	// terminal its own core runs it in. A terminal on a machine added with
	// `hc machine add` is never this server's, even when it carries the
	// project's labels, for example in a copy of the project on that
	// machine, so the server never shows, opens, labels or ends it. The
	// server labels, ends and attaches to only addresses that List returned
	// in the same operation, and asks Get only about a saved binding, which
	// managedTerminalLocked holds to this machine, so filtering List and the
	// event subscription keeps other machines out.
	thisMachine struct {
		TeamTerminals
	}

	// terminalLink holds the one connection to herdr-core that every team
	// operation and the supervisor share. A connection that ended is closed
	// and replaced on the next use.
	terminalLink struct {
		// mu serializes dialing, so concurrent users share one connection.
		mu sync.Mutex
		// current is the connection in use; nil before the first dial and
		// after close.
		current TeamTerminals
		// closed is true once the server closed the link. No connection is
		// opened afterwards: a dial would start a herdr-core client process
		// that nothing ends.
		closed bool
	}

	// chorusLink holds the Chorus client resolved for the running Chorus
	// server. A failed call forgets it, so the next use resolves the server
	// again, which also starts it when it stopped.
	chorusLink struct {
		// mu serializes resolution.
		mu sync.Mutex
		// current is the resolved client; nil until resolved and after a
		// failed call.
		current TeamChorus
	}
)

// errTeamClosed is returned for a herdr-core connection asked of a server
// that is shutting down.
var errTeamClosed = errors.New("the project server is stopping")

// List returns the listed terminals that are on this machine.
func (c thisMachine) List(ctx context.Context, req hc.ListRequest) ([]hc.Terminal, error) {
	terminals, err := c.TeamTerminals.List(ctx, req)
	if err != nil {
		return nil, err
	}
	return localTerminals(terminals), nil
}

// SubscribeEvents passes on what happens to this machine's terminals. A
// snapshot keeps only them, so an empty one still says none is here; an
// event about another machine's terminal is not passed on, and heartbeats
// pass unchanged.
func (c thisMachine) SubscribeEvents(
	ctx context.Context, labels map[string]string, emit func(hc.StreamUpdate),
) error {
	return c.TeamTerminals.SubscribeEvents(ctx, labels, func(update hc.StreamUpdate) {
		switch update := update.(type) {
		case hc.Snapshot:
			update.Terminals = localTerminals(update.Terminals)
			emit(update)
		case hc.Missed:
			update.Terminals = localTerminals(update.Terminals)
			emit(update)
		case hc.Event:
			if hc.IsLocal(update.Terminal) {
				emit(update)
			}
		default:
			emit(update)
		}
	})
}

// localTerminals keeps the terminals on this machine, in their order. It
// filters in place: hc decodes a new slice for every list, snapshot and
// missed update, and nothing else holds it.
func localTerminals(terminals []hc.Terminal) []hc.Terminal {
	return slices.DeleteFunc(terminals, func(terminal hc.Terminal) bool {
		return !hc.IsLocal(terminal.Address)
	})
}

// client returns the live connection to herdr-core, limited to this
// machine's terminals, dialing one when none is open or the last one ended.
func (l *terminalLink) client(ctx context.Context, dial func(context.Context) (TeamTerminals, error)) (TeamTerminals, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil, errTeamClosed
	}
	var ended error
	if l.current != nil {
		select {
		case <-l.current.Done():
			ended = l.current.Close()
			l.current = nil
		default:
			return l.current, nil
		}
	}
	client, err := dial(ctx)
	if err != nil {
		return nil, errors.Join(err, ended)
	}
	if ended != nil {
		// How the previous connection ended explains the reconnect.
		trace.SpanFromContext(ctx).RecordError(ended)
	}
	l.current = thisMachine{client}
	return l.current, nil
}

// connected lets a passive read use the supervisor's existing connection
// without dialing or starting herdr-core.
func (l *terminalLink) connected() TeamTerminals {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.current
}

// close ends the connection, if any, for good: every later client call
// fails with errTeamClosed.
func (l *terminalLink) close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	if l.current == nil {
		return nil
	}
	err := l.current.Close()
	l.current = nil
	return err
}

// client returns the resolved Chorus client, resolving the server first when
// needed.
func (l *chorusLink) client(ctx context.Context, connect func(context.Context) (TeamChorus, error)) (TeamChorus, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.current != nil {
		return l.current, nil
	}
	client, err := connect(ctx)
	if err != nil {
		return nil, err
	}
	l.current = client
	return client, nil
}

// forget drops failed, so the next use resolves the Chorus server again. A
// client that another caller already replaced is left alone.
func (l *chorusLink) forget(failed TeamChorus) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.current == failed {
		l.current = nil
	}
}
