//go:build browser

// This file exercises agreed exports against the real Model browser renderer.
package controlplane

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	goa "goa.design/goa/v3/pkg"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// TestExportAgreedDesignViewUsesSavedDesignInARealBrowser opens an archived agreement after
// an outside layout save and a later agreement. It checks the archived Services
// and Landscape layouts and the evaluated flow's sequence.
func TestExportAgreedDesignViewUsesSavedDesignInARealBrowser(t *testing.T) {
	repo := realTempDir(t)
	require.NoError(t, initCommittedFixtureGit(repo))
	cp := newControlPlane(t, Options{WorkspaceDir: repo})
	cp.svgBrowserPath = explicitTestBrowser(t)
	owner := cp.team.Owner
	user := asCaller(owner, CallerUser)
	guide := asCaller(owner, CallerGuide)
	const spatial = "containers"
	const landscape = "incident-landscape"
	const enterprise = "Dispatch Alliance"
	const originalFlow = "Send alerts to the incident lead"
	const laterFlow = "Record the alert before rollback"
	const layout = `{"containers":{
		"intake":{"x":500,"y":600},
		"commander":{"x":2500,"y":600},
		"e-alert_handoff":[{"x":1500,"y":620}]
	},"incident-landscape":{"dispatcher":{"x":800,"y":900}}}`
	const model = `{
		"name":"Incident Platform",
		"model":{
			"people":[{"id":"dispatcher","name":"Dispatcher"}],
			"softwareSystems":[{"id":"incidents","name":"Incident Platform","containers":[
				{"id":"intake","key":"intake","name":"Intake","serviceName":"intake","relationships":[
					{"id":"alert_handoff","key":"alert_handoff","sourceId":"intake","destinationId":"commander","description":"Sends an alert"}
				]},
				{"id":"commander","key":"commander","name":"Commander"}
			]},{"id":"supplier","name":"Supplier"}]
		},
		"views":{
			"systemContextViews":[{"key":"incident-context","softwareSystemId":"incidents","elements":[{"id":"incidents"}]}],
			"systemLandscapeViews":[
				{"key":"supplier-landscape","elements":[{"id":"supplier"}]},
				{"key":"incident-landscape","title":"Dispatch landscape","elements":[{"id":"incidents"},{"id":"dispatcher"}]}
			],
			"containerViews":[{"key":"containers","softwareSystemId":"incidents",
				"elements":[{"id":"intake"},{"id":"commander"}],"relationships":[{"id":"alert_handoff"}]}]
		}
	}`
	// Only the compiler output is seeded. The project saves and archives both
	// agreements through the same operations it uses for an evaluated draft.
	seed := func(modelJSON, title, opID string) string {
		evaluation := baseStudioSystemEval()
		evaluation.ModelJSON = modelJSON
		evaluation.Decisions = nil
		flow := evaluation.Flows[0]
		flow.Title = title
		evaluation.TraceTicks = []*genhighbay.TraceTick{{
			FlowKey: flow.Key,
			Steps: []*genhighbay.TraceStepCue{{
				StepKey: flow.Steps[0].Key, C4EdgeKeys: []string{"alert_handoff"},
			}},
		}}
		return seedStudioRefreshOp(t, cp, owner, opID, title, evaluation)
	}

	layoutPath := filepath.Join(repo, diagramLayoutPath)
	require.NoError(t, os.MkdirAll(filepath.Dir(layoutPath), 0o700))
	require.NoError(t, os.WriteFile(layoutPath, []byte(layout), 0o600))
	firstOp := seed(model, originalFlow, strings.Repeat("a", 32))
	first, err := proposeWithBriefFixture(t, cp, guide, "Track incident alerts.", &genhighbay.ProposeChangePayload{
		ChangeID: "export-agreement", StoryRefreshOpID: &firstOp, Analysis: studioCP1Analysis(),
	})
	require.NoError(t, err)
	firstReview := fixtureReviewID(t, cp, first.ChangeID, first.RequestRevision)
	require.NotEmpty(t, firstReview)
	card, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: first.ChangeID, RequestRevision: first.RequestRevision,
		Answers: map[string]string{}, Examples: first.Examples, WaiveSkeptic: true, WaiveReviewID: &firstReview,
	})
	require.NoError(t, err)

	newLayout := strings.Replace(layout, `"x":500`, `"x":900`, 1)
	newLayout = strings.Replace(newLayout, `"x":800`, `"x":1200`, 1)
	require.NoError(t, os.WriteFile(layoutPath, []byte(newLayout), 0o600))
	namedModel := strings.Replace(model, `"model":{`, `"model":{"enterprise":{"name":"`+enterprise+`"},`, 1)
	nextOp := seed(namedModel, laterFlow, strings.Repeat("b", 32))
	next, err := cp.ReviseChange(guide, &genhighbay.ReviseChangePayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, Prompt: card.Prompt,
		RevisionNote: laterFlow, StoryRefreshOpID: &nextOp, Analysis: studioCP1RevisionAnalysis(card.Examples),
	})
	require.NoError(t, err)
	require.NotNil(t, next.ProposedRevision)
	nextReview := fixtureReviewID(t, cp, card.ChangeID, next.ProposedRevision.RequestRevision)
	require.NotEmpty(t, nextReview)
	require.NotEqual(t, firstReview, nextReview)
	newAgreement, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: next.ProposedRevision.RequestRevision,
		Answers: map[string]string{}, Examples: card.Examples, WaiveSkeptic: true, WaiveReviewID: &nextReview,
	})
	require.NoError(t, err)
	require.NotEqual(t, card.RequestRevision, newAgreement.RequestRevision)
	current, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &card.ChangeID, RequestRevision: &newAgreement.RequestRevision,
	})
	require.NoError(t, err)
	assert.JSONEq(t, newLayout, current.LayoutJSON)
	require.NotEmpty(t, current.Flows)
	assert.Equal(t, laterFlow, current.Flows[0].Title)

	snapshot, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &card.ChangeID, RequestRevision: &card.RequestRevision,
	})
	require.NoError(t, err)
	assert.JSONEq(t, layout, snapshot.LayoutJSON)
	export := genhighbay.ExportAgreedDesignViewPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, ViewKey: spatial, Presentation: "spatial",
	}
	// Read the positions the viewer actually embedded in its downloaded SVG.
	diagramLayout := func(t *testing.T, svg string) map[string]json.RawMessage {
		t.Helper()
		_, tail, found := strings.Cut(svg, `<script type="application/json"><![CDATA[`)
		raw, _, closed := strings.Cut(tail, "]]></script>")
		require.True(t, found && closed, "spatial SVG did not contain the rendered layout")
		var diagram struct {
			Layout map[string]json.RawMessage `json:"layout"`
		}
		require.NoError(t, json.Unmarshal([]byte(raw), &diagram))
		return diagram.Layout
	}
	t.Run("landscape", func(t *testing.T) {
		view := export
		view.ViewKey = "supplier-landscape"
		_, err := cp.ExportAgreedDesignView(user, &view)
		require.ErrorContains(t, err, "the agreed design has no spatial diagram")

		require.Len(t, snapshot.SystemContextViews, 1)
		assert.Equal(t, "incident-context", snapshot.SystemContextViews[0].ViewKey)
		require.Len(t, snapshot.LandscapeViews, 1)
		eligible := snapshot.LandscapeViews[0]
		require.Equal(t, landscape, eligible.ViewKey)
		require.NotNil(t, eligible.Title)
		assert.Equal(t, "Dispatch landscape", *eligible.Title)
		view.ViewKey = eligible.ViewKey
		result, err := cp.ExportAgreedDesignView(user, &view)
		require.NoError(t, err)
		assert.Contains(t, result.Svg, ">Dispatcher<")
		assert.NotContains(t, result.Svg, `class="group"`)
		assert.JSONEq(t, `{"x":800,"y":900}`, string(diagramLayout(t, result.Svg)["dispatcher"]))

		view.RequestRevision = newAgreement.RequestRevision
		result, err = cp.ExportAgreedDesignView(user, &view)
		require.NoError(t, err)
		assert.Contains(t, result.Svg, ">Dispatcher<")
		assert.Contains(t, result.Svg, `class="group"`)
		assert.Contains(t, result.Svg, ">"+enterprise+"<")
		assert.JSONEq(t, `{"x":1200,"y":900}`, string(diagramLayout(t, result.Svg)["dispatcher"]))
	})

	t.Run("spatial layout", func(t *testing.T) {
		result, err := cp.ExportAgreedDesignView(user, &export)
		require.NoError(t, err)
		actual := diagramLayout(t, result.Svg)
		assert.JSONEq(t, `{"x":500,"y":600}`, string(actual["intake"]))
		var route []struct{ X, Y float64 }
		require.NoError(t, json.Unmarshal(actual["e-alert_handoff"], &route))
		require.NotEmpty(t, route)
		assert.Equal(t, struct{ X, Y float64 }{X: 1500, Y: 620}, route[0])
	})

	t.Run("sequence", func(t *testing.T) {
		require.NotEmpty(t, snapshot.Flows)
		require.NotNil(t, snapshot.Flows[0].DiagramViewKey)
		export.ViewKey, export.Presentation = *snapshot.Flows[0].DiagramViewKey, "sequence"
		result, err := cp.ExportAgreedDesignView(user, &export)
		require.NoError(t, err)
		assert.Contains(t, result.Svg, "sequence-lifeline")
		assert.Contains(t, result.Svg, originalFlow)
		assert.NotContains(t, result.Svg, laterFlow)
		export.ViewKey = spatial
		_, err = cp.ExportAgreedDesignView(user, &export)
		require.ErrorContains(t, err, "no sequence diagram")
	})

	t.Run("explicit browser path", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing-browser")
		previous := cp.svgBrowserPath
		cp.svgBrowserPath = missing
		t.Cleanup(func() { cp.svgBrowserPath = previous })
		export.ViewKey, export.Presentation = spatial, "spatial"
		_, err := cp.ExportAgreedDesignView(user, &export)
		var svcErr *goa.ServiceError
		require.ErrorAs(t, err, &svcErr)
		assert.Equal(t, "unavailable", svcErr.GoaErrorName())
		assert.ErrorContains(t, err, "missing-browser")
	})
}

// explicitTestBrowser returns the executable named by HIGHBAY_TEST_BROWSER
// after verifying it exists and is not a directory, or "" when unset so
// callers preserve normal browser discovery.
func explicitTestBrowser(t *testing.T) string {
	t.Helper()
	explicit := os.Getenv("HIGHBAY_TEST_BROWSER")
	if explicit == "" {
		return ""
	}
	info, err := os.Stat(explicit)
	require.NoError(t, err, "%s names a browser that does not exist", "HIGHBAY_TEST_BROWSER")
	require.False(t, info.IsDir(), "%s must name the browser's executable, not a directory", "HIGHBAY_TEST_BROWSER")
	return explicit
}
