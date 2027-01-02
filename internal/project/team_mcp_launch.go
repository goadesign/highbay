// This file observes tool use by the managed terminal that received a task.
package project

import "github.com/goadesign/highbay/internal/hc"

type (
	// managedLaunch follows one role's current launch until its terminal ends.
	// Its fields are read and written under the observation lock.
	managedLaunch struct {
		address string
		first   *assignedTurn
		calls   uint64
		// refused means Core confirmed that this launch started no program.
		refused bool
		// early holds addresses seen during the Core Run call. The launch
		// consumes the calls for the address Herdr returns, then drops the map.
		early map[string]uint64
	}

	// assignedTurn records the terminal and tool-call counts when work was
	// sent. An idle Architect can have taken unrelated turns before a brief.
	assignedTurn struct {
		afterTurn  uint64
		afterCalls uint64
	}
)

// ManagedTerminalHeader carries the relay's Herdr address on authenticated
// loopback MCP requests. It grants no permission.
const ManagedTerminalHeader = "X-Highbay-Terminal"

// beginManagedLaunch starts observing a role before Herdr starts its process.
// The caller finishes with the address from Herdr and whether Herdr proved the
// launch failed. Its first message delivers any work selected for the launch.
func (o *teamObservation) beginManagedLaunch(role teamRole, tasked bool) func(string, bool) {
	launch := &managedLaunch{}
	if tasked {
		launch.first = &assignedTurn{}
	}
	o.mu.Lock()
	if o.launches == nil {
		o.launches = make(map[string]*managedLaunch)
	}
	o.launches[role.Handle] = launch
	o.mu.Unlock()
	return func(address string, refused bool) {
		o.mu.Lock()
		defer o.mu.Unlock()
		launch.address = address
		launch.calls = launch.early[address]
		launch.early = nil
		launch.refused = refused
		if address == "" && !refused && o.launches[role.Handle] == launch {
			delete(o.launches, role.Handle)
		}
	}
}

// finishManagedLaunch removes evidence only for the terminal that ended.
// o.mu is held.
func (o *teamObservation) finishManagedLaunch(address string) {
	for handle, launch := range o.launches {
		if launch.address == address {
			delete(o.launches, handle)
			return
		}
	}
}

// prepareManagedTask observes the live Architect before Chorus posts its
// first task. The callback runs once Chorus accepts the notice, even if the
// terminal has already reported a completed turn in the meantime.
func (o *teamObservation) prepareManagedTask(handle string, terminal hc.Terminal) func() {
	o.mu.RLock()
	launch := o.launches[handle]
	if launch == nil || launch.address != terminal.Address || launch.first != nil {
		o.mu.RUnlock()
		return nil
	}
	first := assignedTurn{afterTurn: terminal.Turn, afterCalls: launch.calls}
	o.mu.RUnlock()
	return func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		if o.launches[handle] == launch && launch.first == nil {
			launch.first = &first
		}
	}
}

// managedToolAdmitted records a tool call after the MCP endpoint authorizes
// it. A worker can send its first call before Run returns. Keep that evidence
// by address until the terminal service confirms which address it started.
func (o *teamObservation) managedToolAdmitted(handle, address string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	launch := o.launches[handle]
	if launch == nil || launch.refused {
		return
	}
	switch launch.address {
	case "":
		if launch.early == nil {
			launch.early = make(map[string]uint64)
		}
		launch.early[address]++
	case address:
		launch.calls++
	}
}

// needsManagedToolRecovery reports the first assigned turn's result for
// the exact terminal that the workspace can restart. o.mu is held.
func (o *teamObservation) needsManagedToolRecovery(role teamRole, terminal observedTerminal) bool {
	launch := o.launches[role.Handle]
	return launch != nil && launch.address == terminal.Address && launch.first != nil &&
		terminal.completedTurn > launch.first.afterTurn && launch.calls == launch.first.afterCalls
}
