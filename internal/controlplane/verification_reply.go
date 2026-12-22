// This file binds a reply to the exact saved failed check and the Builder
// currently assigned to repair it. Message delivery remains with the team.
package controlplane

import (
	"context"
	"errors"
	"io/fs"
	"slices"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/goadesign/highbay/internal/verifyrun"
)

// VerificationReplySource carries the shareable line and owning change after
// the control plane checks the recipient. It is used for one dispatch only.
type VerificationReplySource struct {
	// ChangeID is the change the original run verified.
	ChangeID string
	// Line is the same concise, shareable text the person saw beside Reply.
	Line string
}

// VerificationReplySourceReader checks the current repair assignment at send
// time. The team keeps its own lock while resolving the registered handle and
// dispatches to that handle without another lookup by service.
type VerificationReplySourceReader func(context.Context) (VerificationReplySource, error)

// verificationReplySource refuses a closed or reassigned repair. The same
// summary and assignment code supplies the workspace row and the posted quote.
func (c *ControlPlane) verificationReplySource(
	ctx context.Context, reply *genhighbay.VerificationFailureReply,
) (VerificationReplySource, error) {
	if err := ctx.Err(); err != nil {
		return VerificationReplySource{}, err
	}
	stale := genhighbay.MakeConflict(errors.New("This failed check no longer has the Builder assignment you saw."))
	c.mu.RLock()
	defer c.mu.RUnlock()
	build, found, err := c.cards.loadOpenBuild()
	if err != nil {
		return VerificationReplySource{}, err
	}
	if !found || build.LastRepairedRunID != reply.RunID {
		return VerificationReplySource{}, stale
	}
	active, err := c.activeBuildFound(build, found)
	if err != nil {
		return VerificationReplySource{}, err
	}
	if !active || !c.usableBuild(build) {
		return VerificationReplySource{}, stale
	}
	record, err := c.ownedCardWorkflow(c.team.Owner, build.ChangeID)
	if err != nil {
		return VerificationReplySource{}, err
	}
	request, state, err := verifyrun.Read(c.runsDir, reply.RunID)
	if errors.Is(err, fs.ErrNotExist) {
		return VerificationReplySource{}, stale
	}
	if err != nil {
		return VerificationReplySource{}, errors.New("Highbay could not read the saved verification result.")
	}
	run := verifyrun.Run{Request: request, State: state}
	builder, err := c.verificationRepairBuilder(build, &record, run, reply.Check.ScenarioID)
	if err != nil {
		return VerificationReplySource{}, err
	}
	if builder == nil || *builder != *reply.Builder {
		return VerificationReplySource{}, stale
	}
	lines, err := verificationFailureReasons(build, run)
	if err != nil {
		return VerificationReplySource{}, err
	}
	for _, line := range lines {
		if line.Check != nil && *line.Check == *reply.Check {
			return VerificationReplySource{ChangeID: build.ChangeID, Line: line.Reason}, nil
		}
	}
	return VerificationReplySource{}, stale
}

// verificationRepairBuilder derives one current assignee from a public
// scenario's agreed service scope. Text that happens to name a service path
// cannot establish the recipient. The saved assignment is definitive.
func (c *ControlPlane) verificationRepairBuilder(
	build buildFile, record *storedChangeCard, run verifyrun.Run, scenarioID string,
) (*genhighbay.VerificationRepairBuilder, error) {
	req := run.Request
	story := req.StoryContext
	if run.State.Kind != verifyrun.StateCompleted || run.State.Report.Passed || req.ReplaysRunID != "" ||
		build.LastRepairedRunID != req.RunID || req.Owner != record.owner || req.ChangeID != build.ChangeID ||
		story.BuildNumber != build.Number || !story.BuildStartedAt.Equal(build.StartedAt) ||
		!build.isPublishedRepairTarget(story.TargetID) || req.AcceptedAt.Before(build.StartedAt) ||
		req.Plan.RequestRevision != build.RequestRevision || record.card.RequestRevision != build.RequestRevision {
		return nil, nil
	}
	if err := c.cards.readBoundEvaluation(&record.systemEval, &record.evaluation); err != nil {
		return nil, err
	}
	if record.systemEval == nil {
		return nil, nil
	}
	sliceServices := make(map[string]bool, len(build.Slices))
	for _, slice := range build.Slices {
		sliceServices[slice.ServiceKey] = true
	}
	topology := buildStudioServiceTopology(record.systemEval)
	scope := studioScenarioServices(build, *record, sliceServices, &topology)[scenarioID]
	if len(scope) != 1 {
		return nil, nil
	}
	for _, slice := range build.Slices {
		if !scope[slice.ServiceKey] || !slices.Contains(story.CheckedServices, slice.ServiceKey) ||
			!isWorkingSliceState(slice.State) || slice.WorkerHandle == "" {
			continue
		}
		if !slices.ContainsFunc(build.WorkerSlots, func(slot savedBuilderWorkerSlot) bool {
			return slot.Slot == slice.WorkerSlot && slot.Handle == slice.WorkerHandle
		}) {
			return nil, nil
		}
		assignment, err := studioSliceNotice(build, slice, slice.WorkerHandle)
		if err != nil {
			return nil, err
		}
		return &genhighbay.VerificationRepairBuilder{
			Handle: assignment.Handle, ServiceKey: slice.ServiceKey, Generation: assignment.Generation,
		}, nil
	}
	return nil, nil
}
