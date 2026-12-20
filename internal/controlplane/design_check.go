// This file owns the progress of Highbay's design check: the stage a running
// check has reached, and the count of refresh_story calls still reading the
// draft before any check starts. storyEvaluation reports both on the project.
package controlplane

import (
	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

const (
	// The stages of a running check, in the order it reaches them; a check
	// skips the stages its draft does not need. The evaluator reports the
	// compiling and generating stages.
	designCheckReadingDraft       genhighbay.DesignCheckStep = "reading_draft"
	designCheckCompiling          genhighbay.DesignCheckStep = "compiling"
	designCheckGenerating         genhighbay.DesignCheckStep = "generating"
	designCheckFindingServiceCode genhighbay.DesignCheckStep = "finding_service_code"
	designCheckFinishing          genhighbay.DesignCheckStep = "finishing"
)

// beginStoryRefreshAdmissionLocked counts one refresh_story call for key that
// is reading the draft. The caller holds storyRefreshMu.
func (c *ControlPlane) beginStoryRefreshAdmissionLocked(key storyRefreshKey) {
	if c.storyRefreshAdmissions == nil {
		c.storyRefreshAdmissions = make(map[storyRefreshKey]int)
	}
	c.storyRefreshAdmissions[key]++
}

// endStoryRefreshAdmissionLocked removes the count one call added for key,
// deleting the entry when no call for key is still reading the draft. The
// caller holds storyRefreshMu.
func (c *ControlPlane) endStoryRefreshAdmissionLocked(key storyRefreshKey) {
	if remaining := c.storyRefreshAdmissions[key] - 1; remaining > 0 {
		c.storyRefreshAdmissions[key] = remaining
	} else {
		delete(c.storyRefreshAdmissions, key)
	}
}

// enterDesignCheckStep records the stage op has reached while op is still the
// running operation for key. A replaced or finished operation keeps its last
// stage, which no reader shows.
func (c *ControlPlane) enterDesignCheckStep(
	key storyRefreshKey, op *storyRefreshOp, step genhighbay.DesignCheckStep,
) {
	c.storyRefreshMu.Lock()
	defer c.storyRefreshMu.Unlock()
	if c.storyRefreshes[key] == op && op.state == storyRefreshStateRunning {
		op.step = step
	}
}
