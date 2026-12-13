// This file holds the test-side reads of the test writer's one work
// outcome: the raw outcome for tests that assert which outcome the writer
// sees, and the material for tests that work from the assignment itself.
package controlplane

import (
	"context"
	"fmt"

	"github.com/stretchr/testify/require"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// getTestWriterOutcome calls the test writer's one work read, which takes
// no payload: Highbay derives the outcome from the authenticated principal.
func getTestWriterOutcome(
	cp *ControlPlane, ctx context.Context,
) (*genhighbay.TestWriterAssignmentOutcome, error) {
	return cp.GetTestWriterAssignment(ctx)
}

// getTestWriterMaterial calls the work read and returns the assignment
// material, which only the assigned and findings outcomes carry. Any other
// outcome is an error naming the outcome the writer actually got.
func getTestWriterMaterial(
	cp *ControlPlane, ctx context.Context,
) (*genhighbay.TestWriterAssignment, error) {
	outcome, err := cp.GetTestWriterAssignment(ctx)
	if err != nil {
		return nil, err
	}
	switch outcome.Work.Kind() {
	case genhighbay.TestWriterWorkKindAssigned:
		assigned, ok := outcome.Work.AsAssigned()
		if !ok {
			return nil, fmt.Errorf("assigned outcome without an assignment")
		}
		return assigned.Assignment, nil
	case genhighbay.TestWriterWorkKindFindings:
		findings, ok := outcome.Work.AsFindings()
		if !ok {
			return nil, fmt.Errorf("findings outcome without an assignment")
		}
		return findings.Assignment, nil
	default:
		return nil, fmt.Errorf("the test writer's work is %q, want assigned or findings material", outcome.Work.Kind())
	}
}

// testWriterMaterial reads the assignment material or fails the test.
func testWriterMaterial(
	t *testing.T, cp *ControlPlane, ctx context.Context,
) *genhighbay.TestWriterAssignment {
	t.Helper()
	material, err := getTestWriterMaterial(cp, ctx)
	require.NoError(t, err)
	return material
}

// testWriterOutcome reads the work outcome or fails the test.
func testWriterOutcome(
	t *testing.T, cp *ControlPlane, ctx context.Context,
) *genhighbay.TestWriterAssignmentOutcome {
	t.Helper()
	outcome, err := getTestWriterOutcome(cp, ctx)
	require.NoError(t, err)
	return outcome
}
