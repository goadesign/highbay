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

	// builderClosureDelivery records a drop or replacement for one handle.
	builderClosureDelivery struct {
		// read points into the reloaded build, whether current or finished.
		read *[]string
		// handle identifies the Builder receiving the closure.
		handle string
	}

	// testerDelivery refers to the read markers for an open or finished cycle.
	testerDelivery struct {
		// read is the cycle's marker for its material or ordinary verdict.
		read *bool
		// outcomeRead is the separate marker for a drop or preparation failure.
		outcomeRead *bool
		// outcome reports whether this response carries that drop or failure.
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

// markDelivered records a closure once for the Builder who received it.
func (d builderClosureDelivery) markDelivered() bool {
	if slices.Contains(*d.read, d.handle) {
		return false
	}
	*d.read = append(*d.read, d.handle)
	return true
}

// markDelivered records the Tester read, including a drop or failure when
// the outcome carries one.
func (d testerDelivery) markDelivered() bool {
	changed := !*d.read || (d.outcome && !*d.outcomeRead)
	*d.read = true
	if d.outcome {
		*d.outcomeRead = true
	}
	return changed
}
