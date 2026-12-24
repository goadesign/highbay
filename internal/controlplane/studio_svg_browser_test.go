//go:build browser

// This file exercises agreed exports against the real Model browser renderer.
package controlplane

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestExportAgreedDesignViewUsesSavedDesignInARealBrowser opens an archived agreement after
// an outside layout save and a later agreement. It checks the archived spatial
// layout and the evaluated flow's sequence.
func TestExportAgreedDesignViewUsesSavedDesignInARealBrowser(t *testing.T) {
	repo, _, cp := newStudioBuildHarness(t, func(opts *Options) {
		opts.CheckHelper = nil
	})
	const spatial = "containers"
	const originalFlow = "Ping first service"
	const laterFlow = "Record who sent the ping"
	const layout = `{"containers":{
		"alpha":{"x":500,"y":600},
		"caller":{"x":2500,"y":600},
		"e-call_ping_edge":[{"x":1500,"y":200}]
	}}`
	layoutPath := filepath.Join(repo, diagramLayoutPath)
	require.NoError(t, os.MkdirAll(filepath.Dir(layoutPath), 0o700))
	require.NoError(t, os.WriteFile(layoutPath, []byte(layout), 0o600))
	const document = "docs/design/notes.md"
	files, evaluation, dependencies, module := studioTwoServiceDesign(t)
	files[document] = "# Ping notes\n\nRecord the ping.\n"
	card := confirmStudioChange(t, cp, "export-agreement", productionBuildGit(t, repo, "rev-parse", "HEAD"), files, module, dependencies, evaluation)
	newLayout := strings.Replace(layout, `"x":500`, `"x":900`, 1)
	require.NoError(t, os.WriteFile(layoutPath, []byte(newLayout), 0o600))
	user := asCaller(studioOwner, CallerUser)
	guide := asCaller(studioOwner, CallerGuide)
	_, err := cp.SubmitDesignUpdate(user, &genhighbay.SubmitDesignUpdatePayload{
		ChangeID: card.ChangeID, Base: designRevisionBase(card.RequestRevision), Path: document,
		Markdown: "# Ping notes\n\nRecord the ping and who sent it.\n", IdempotencyKey: "new-ping-design",
	})
	require.NoError(t, err)
	assignment, err := cp.TakeDesignUpdate(guide, &genhighbay.TakeDesignUpdatePayload{ChangeID: card.ChangeID})
	require.NoError(t, err)
	work, ok := assignment.Work.AsApplying()
	require.True(t, ok)
	next := applyAssignedDesignFixture(t, cp, repo, card, work, func(files map[string]string) {
		const flows = "design/stories/flows.go"
		files[flows] = strings.Replace(files[flows], originalFlow, laterFlow, 1)
		files[flows] = strings.Replace(files[flows], `Expect("Alpha recorded item")`, `Expect("Alpha records who sent the ping")`, 1)
	})
	newAgreement, err := cp.ConfirmIntent(user, &genhighbay.ConfirmIntentPayload{
		ChangeID: card.ChangeID, RequestRevision: next.RequestRevision,
		Answers: map[string]string{}, Examples: card.Examples, WaiveSkeptic: true,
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
	t.Run("spatial layout", func(t *testing.T) {
		result, err := cp.ExportAgreedDesignView(user, &export)
		require.NoError(t, err)
		_, tail, found := strings.Cut(result.Svg, `<script type="application/json"><![CDATA[`)
		raw, _, closed := strings.Cut(tail, "]]></script>")
		require.True(t, found && closed, "spatial SVG did not contain the rendered layout")
		var diagram struct {
			Layout map[string]json.RawMessage `json:"layout"`
		}
		require.NoError(t, json.Unmarshal([]byte(raw), &diagram))
		assert.JSONEq(t, `{"x":500,"y":600}`, string(diagram.Layout["alpha"]))
		var route []struct{ X, Y float64 }
		require.NoError(t, json.Unmarshal(diagram.Layout["e-call_ping_edge"], &route))
		require.NotEmpty(t, route)
		assert.Equal(t, struct{ X, Y float64 }{X: 1500, Y: 200}, route[0])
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
}
