// This file exports diagrams from the same saved design Studio displays.
package controlplane

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"goa.design/model/svg"
)

// ExportAgreedDesignView exports a diagram from the requested agreement using
// its evaluated Model and saved arrangement. The owner can export an earlier
// agreement while work on a newer proposal continues.
func (c *ControlPlane) ExportAgreedDesignView(
	ctx context.Context, p *genhighbay.ExportAgreedDesignViewPayload,
) (*genhighbay.ExportAgreedDesignViewResult, error) {
	if _, err := c.ownedTeam(ctx); err != nil {
		return nil, err
	}
	snapshot, err := c.GetStudioSnapshot(ctx, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &p.ChangeID, RequestRevision: &p.RequestRevision,
	})
	if err != nil {
		return nil, err
	}
	if snapshot.SubjectKind != "confirmed" {
		return nil, genhighbay.MakeConflict(errors.New("open an agreed design to export its diagram"))
	}
	sequence := p.Presentation == "sequence"
	if (!sequence && p.Presentation != "spatial") ||
		snapshot.ModelJSON == "" || !studioExportView(snapshot, p.ViewKey, sequence) {
		return nil, genhighbay.MakeUnprocessable(fmt.Errorf(
			"the agreed design has no %s diagram for view %q", p.Presentation, p.ViewKey,
		))
	}
	options := svg.Options{
		Views:       []string{p.ViewKey},
		Sequence:    sequence,
		BrowserPath: c.svgBrowserPath,
	}
	if !sequence {
		options.LayoutJSON = snapshot.LayoutJSON
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	stop := context.AfterFunc(c.serverCtx, cancel)
	defer stop()
	diagrams, err := svg.Render(ctx, snapshot.ModelJSON, options)
	if err != nil {
		return nil, genhighbay.MakeUnavailable(err)
	}
	return &genhighbay.ExportAgreedDesignViewResult{Svg: string(diagrams[0].SVG)}, nil
}

// studioExportView checks the diagram keys exposed to the reader. Only flow
// and branch views have a sequence presentation.
func studioExportView(snapshot *genhighbay.StudioSnapshot, key string, sequence bool) bool {
	if key == "" {
		return false
	}
	hasKey := func(view *genhighbay.StudioModelView) bool { return view.ViewKey == key }
	if !sequence && (derefStr(snapshot.ProposalViewKey) == key ||
		slices.ContainsFunc(snapshot.SystemContextViews, hasKey) ||
		slices.ContainsFunc(snapshot.LandscapeViews, hasKey) ||
		slices.ContainsFunc(snapshot.ServicesViews, hasKey)) {
		return true
	}
	for _, flow := range snapshot.Flows {
		if derefStr(flow.DiagramViewKey) == key ||
			slices.ContainsFunc(flow.Branches, func(branch *genhighbay.StudioFlowBranch) bool {
				return derefStr(branch.DiagramViewKey) == key
			}) {
			return true
		}
	}
	return false
}
