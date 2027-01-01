// This file reports what the app accepted and how the Builder can resume work.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"strings"

	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// DraftOverride replaces a prompt on the running app and reports what it
// accepted. A Builder with a held copy waits for an assignment notice.
// Other Builders can read their current work, even if the app runs an earlier
// commit or Highbay could not check the copy after the app accepted the text.
func (c *ControlPlane) DraftOverride(
	ctx context.Context, p *genhighbay.DraftOverridePayload,
) (*genhighbay.DraftOverrideResult, error) {
	principal, ok := PrincipalFromContext(ctx)
	if !ok {
		return nil, errors.New("authenticated principal is required")
	}
	service := ""
	if p.ServiceKey != nil {
		service = strings.TrimSpace(*p.ServiceKey)
	}
	lt, err := c.boundLive()
	if err != nil {
		return nil, err
	}
	prompt := strings.TrimSpace(p.PromptID)
	version, service, err := c.draftLive(ctx, lt, service, prompt, p.NewContent)
	if err != nil {
		return nil, err
	}

	promptName := fmt.Sprintf("prompt %q", prompt)
	if service != "" {
		promptName += fmt.Sprintf(" on service %q", service)
	}
	reply := &genhighbay.DraftOverrideResult{
		PromptVersion: version,
		Message: fmt.Sprintf("The app accepted version %s of %s for commit %s. This changes only that running app. Your source files are unchanged.",
			version, promptName, lt.commit),
	}
	_, span := c.tracer("highbay/controlplane").Start(ctx, "controlplane.draft_builder_copy_availability")
	defer span.End()
	if err := c.requireDraftBuilderCopyAvailable(principal); err != nil {
		var refusal *goa.ServiceError
		if errors.As(err, &refusal) && refusal.Name == "working_copy_busy" {
			reply.Message += " Your working copy is held for review. Wait for the assignment notice."
			reply.NextActions = []genhighbay.BuilderNextAction{}
			return reply, nil
		}
		recordBuildError(span, err, "read Builder copy availability")
		reply.Message += " Highbay could not check whether your working copy is held for review."
	}
	reply.Message += " Call get_builder_assignment to see what you can do now."
	reply.NextActions = []genhighbay.BuilderNextAction{"get_builder_assignment"}
	return reply, nil
}

// requireDraftBuilderCopyAvailable inspects the caller's current slot without
// joining the checkout or treating the app's commit as an assignment. A caller
// without an owned slot has no copy to check and can still read its work.
func (c *ControlPlane) requireDraftBuilderCopyAvailable(principal Principal) error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	state, err := c.cards.loadProjectBuilds()
	if err != nil || state.Current == nil {
		return err
	}
	slot, assigned := resolveBuilderSlot(*state.Current, principal.CallerID)
	if !assigned {
		return nil
	}
	record, found, err := c.cards.loadWorkflow(state.Current.ChangeID)
	if err != nil {
		return err
	}
	if !found {
		return errors.New("the open build's Change Card could not be read")
	}
	if record.owner != principal.ID {
		return nil
	}
	return state.requireBuilderCopyAvailable(slot)
}
