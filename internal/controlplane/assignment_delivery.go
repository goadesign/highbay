// This file owns delivery to a Builder or Tester whose assignment read is
// still live. Preparing a copy or saving a verdict does not confirm delivery.
package controlplane

import (
	"context"
	"slices"
)

type (
	// assignmentDelivery changes only delivery state in a validated build record.
	assignmentDelivery interface {
		markDelivered() bool
	}

	// legacyBuilderDelivery records the caller that received the shared copy.
	legacyBuilderDelivery struct {
		// build is the reloaded build that will be saved.
		build *buildFile
		// before holds the resume notice the caller saw while joining.
		before buildFile
		// handle identifies the caller that now owns the shared copy.
		handle string
	}

	// studioBuilderDelivery records delivery of one slice and its notices.
	studioBuilderDelivery struct {
		// build is the reloaded build that will be saved.
		build *buildFile
		// before holds the resume notice the caller saw while joining.
		before buildFile
		// index selects the revalidated slice. slot selects its copy notice.
		index, slot int
	}

	// currentBuilderClosureDelivery records a drop while the build is current.
	currentBuilderClosureDelivery struct {
		// builder is the reloaded assignment to acknowledge.
		builder *builderAssignment
		// handle identifies the Builder receiving the closure.
		handle string
	}

	// finishedBuilderClosureDelivery records a finished build's closure.
	finishedBuilderClosureDelivery struct {
		// builder is the finished build's reloaded assignment.
		builder *closedBuilderWork
		// handle identifies the Builder receiving the closure.
		handle string
	}

	// testerDelivery records a read of the current build's test cycle.
	testerDelivery struct {
		// tester is the reloaded assignment or verdict to acknowledge.
		tester *testWriterAssignment
		// outcome reports whether the reply carries a drop or could_not_run.
		outcome bool
	}

	// finishedTesterDelivery records a read of a finished build's test cycle.
	finishedTesterDelivery struct {
		// build is the reloaded finished build that holds the verdict.
		build *finishedBuild
		// outcome reports whether the reply carries a drop or could_not_run.
		outcome bool
	}
)

// commitAssignmentDelivery saves read markers for a target reloaded and
// validated by its caller under c.mu. If the caller has gone away, the
// stored record is unchanged and the next read can receive the work.
func (c *ControlPlane) commitAssignmentDelivery(
	ctx context.Context, state projectBuilds, delivery assignmentDelivery,
) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if !delivery.markDelivered() {
		return false, nil
	}
	if err := c.cards.commitProjectBuilds(ctx, state); err != nil {
		return false, err
	}
	return true, nil
}

// markDelivered records the Builder's read and retires the resume it saw.
func (d legacyBuilderDelivery) markDelivered() bool {
	changed := d.build.consumeBuilderCopyResume(d.before, 0) ||
		!d.build.Builder.Read || d.build.Builder.LegacyHandle != d.handle
	d.build.Builder.Read = true
	d.build.Builder.LegacyHandle = d.handle
	return changed
}

// markDelivered records the Studio Builder's read and retires its notices.
func (d studioBuilderDelivery) markDelivered() bool {
	changed := d.build.consumeBuilderCopyResume(d.before, d.slot)
	slice := &d.build.Slices[d.index]
	if !slice.Read || slice.RepairNoticeKind != "" {
		slice.Read = true
		slice.RepairNoticeKind = ""
		changed = true
	}
	if !d.build.Builder.Read && allActiveSlicesRead(*d.build) {
		d.build.Builder.Read = true
		changed = true
	}
	return changed
}

// markDelivered records the Builder's read in the current build.
func (d currentBuilderClosureDelivery) markDelivered() bool {
	return markBuilderClosureRecipient(&d.builder.TerminalRead, d.handle)
}

// markDelivered records the Builder's read in the finished build.
func (d finishedBuilderClosureDelivery) markDelivered() bool {
	return markBuilderClosureRecipient(&d.builder.Read, d.handle)
}

// markDelivered records the Tester's read in the current build.
func (d testerDelivery) markDelivered() bool {
	return markTesterReceipt(&d.tester.Read, &d.tester.OutcomeRead, d.outcome)
}

// markDelivered records the Tester's read in the finished build.
func (d finishedTesterDelivery) markDelivered() bool {
	return markTesterReceipt(&d.build.TestWriterRead, &d.build.TestWriterOutcomeRead, d.outcome)
}

// markBuilderClosureRecipient records a closure once for its recipient.
func markBuilderClosureRecipient(read *[]string, handle string) bool {
	if slices.Contains(*read, handle) {
		return false
	}
	*read = append(*read, handle)
	return true
}

// markTesterReceipt records the read and also acknowledges a drop or failure
// when the reply carries one.
func markTesterReceipt(read, outcomeRead *bool, outcome bool) bool {
	changed := !*read || (outcome && !*outcomeRead)
	*read = true
	if outcome {
		*outcomeRead = true
	}
	return changed
}
