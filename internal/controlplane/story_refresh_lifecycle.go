// This file retires Story evaluations when their draft changes or the server stops.
package controlplane

// ordinaryDraftRefreshChanged tells the Architect how to evaluate a draft
// that has a newer saved Design update.
const ordinaryDraftRefreshChanged = "A Design update was saved after this evaluation read the ordinary draft. " +
	"Call update_draft, correct any reported files, then call refresh_story again."

// retireOrdinaryDraftRefreshes closes the ordinary evaluations of this draft.
// The cutoff also covers readers preparing an operation and callers that have
// already selected one. The caller holds the workspace, draft and card locks.
func (c *ControlPlane) retireOrdinaryDraftRefreshes(write uint64) {
	c.storyRefreshMu.Lock()
	defer c.storyRefreshMu.Unlock()
	c.ordinaryDraftHandoffWrite = write
	c.retireStoryRefreshesLocked(func(key storyRefreshKey) bool {
		return key.source == nil && key.workspaceDir == c.activeWorkspaceDir &&
			key.workspaceDev == c.boundWorkspaceDev && key.workspaceIno == c.boundWorkspaceIno
	})
}

// ordinaryStoryRefreshInvalidated checks whether an ordinary draft input was
// read before the latest saved assignment's handoff. The draft write number
// advances for other reasons too. The caller holds storyRefreshMu.
func (c *ControlPlane) ordinaryStoryRefreshInvalidated(write uint64) bool {
	return write < c.ordinaryDraftHandoffWrite
}

// retireStoryRefreshesLocked releases selected operation slots before canceling
// their work so late results cannot replace a current operation.
func (c *ControlPlane) retireStoryRefreshesLocked(owns func(storyRefreshKey) bool) {
	for key, op := range c.storyRefreshes {
		if owns(key) {
			delete(c.storyRefreshes, key)
			if op.cancel != nil {
				op.cancel()
			}
		}
	}
}

// closeStoryRefreshes waits for all admitted Story refresh evaluations to
// finish after c.cancelServer() and removes any interrupted running entries so
// shutdown never leaves an operation running or publishes after Close.
func (c *ControlPlane) closeStoryRefreshes() {
	c.work.wait(storyRefreshWork)
	c.storyRefreshMu.Lock()
	for k, op := range c.storyRefreshes {
		if op.state == storyRefreshStateRunning {
			delete(c.storyRefreshes, k)
		}
	}
	c.storyRefreshMu.Unlock()
}
