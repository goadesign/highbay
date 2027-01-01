// This file reports what the app accepted and how the Builder can resume work.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"strings"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// DraftOverride replaces a prompt on the running app and reports what it
// accepted. When a held copy blocks the assignment read, the Builder waits
// for an assignment notice.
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
	ctx, span := c.tracer("highbay/controlplane").Start(ctx, "controlplane.draft_builder_copy_availability")
	defer span.End()
	work, err := c.deriveBuilderWork(ctx, principal)
	if err != nil {
		recordBuildError(span, err, "read Builder copy availability")
		reply.Message += " Highbay could not check whether your working copy is held for review."
	} else if work.copyHeldForReview {
		reply.Message += " Your working copy is held for review. Wait for the assignment notice."
		reply.NextActions = []genhighbay.BuilderNextAction{}
		return reply, nil
	}
	reply.Message += " Call get_builder_assignment to see what you can do now."
	reply.NextActions = []genhighbay.BuilderNextAction{"get_builder_assignment"}
	return reply, nil
}
