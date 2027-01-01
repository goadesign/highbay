// Package testchange checks that a test or preview scenario can continue with
// the request or design an Architect saved. A partial success cannot supply
// that fixture, even though it is a valid reply to the Architect.
package testchange

import (
	"fmt"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// OpenedRequest requires both the save and the read for tests that need a
// usable brief. The tests of partial success inspect the reply directly.
func OpenedRequest(result *genhighbay.BegunChange, err error) (*genhighbay.ArchitectBrief, error) {
	if err != nil {
		return nil, err
	}
	brief, ok := result.Request.AsOpened()
	if !ok {
		return nil, fmt.Errorf("expected an opened request, got %s", result.Request.Kind())
	}
	return brief, nil
}

// OpenedDesignCard checks that the save opened the design before a test
// continues with the Change Card. A refusal retains its original error.
func OpenedDesignCard(result *genhighbay.SavedDesign, err error) (*genhighbay.ChangeCard, error) {
	if err != nil {
		return nil, err
	}
	opened, ok := result.Design.AsOpened()
	if !ok {
		return nil, fmt.Errorf("expected an opened design, got %s", result.Design.Kind())
	}
	return opened.Card, nil
}
