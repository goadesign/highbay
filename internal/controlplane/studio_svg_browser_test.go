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

// TestExportAgreedDesignViewUsesSavedDesign opens an agreed layout after an
// outside save and checks both its spatial export and its evaluated flow view.
func TestExportAgreedDesignViewUsesSavedDesign(t *testing.T) {
	repo, _, cp := newStudioBuildHarness(t, func(opts *Options) {
		opts.Checker, opts.CheckHelper = nil, nil
	})
	const spatial = "containers"
	const layout = `{"containers":{
		"alpha":{"x":500,"y":600},
		"caller":{"x":2500,"y":600},
		"e-call_ping_edge":[{"x":1500,"y":200}]
	}}`
	layoutPath := filepath.Join(repo, diagramLayoutPath)
	require.NoError(t, os.MkdirAll(filepath.Dir(layoutPath), 0o700))
	require.NoError(t, os.WriteFile(layoutPath, []byte(layout), 0o600))
	files, evaluation, dependencies, module := studioTwoServiceDesign(t)
	card := confirmStudioChange(t, cp, "export-agreement", productionBuildGit(t, repo, "rev-parse", "HEAD"), files, module, dependencies, evaluation)
	require.NoError(t, os.WriteFile(layoutPath, []byte(strings.Replace(layout, `"x":500`, `"x":900`, 1)), 0o600))

	user := asCaller(studioOwner, CallerUser)
	snapshot, err := cp.GetStudioSnapshot(user, &genhighbay.GetStudioSnapshotPayload{
		ChangeID: &card.ChangeID, RequestRevision: &card.RequestRevision,
	})
	require.NoError(t, err)
	assert.JSONEq(t, layout, snapshot.LayoutJSON)
	export := genhighbay.ExportAgreedDesignViewPayload{
		ChangeID: card.ChangeID, RequestRevision: card.RequestRevision, ViewKey: spatial, Presentation: "spatial",
	}
	spatialResult, err := cp.ExportAgreedDesignView(user, &export)
	require.NoError(t, err)
	_, tail, found := strings.Cut(spatialResult.Svg, `<script type="application/json"><![CDATA[`)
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

	require.NotEmpty(t, snapshot.Flows)
	require.NotNil(t, snapshot.Flows[0].DiagramViewKey)
	export.ViewKey, export.Presentation = *snapshot.Flows[0].DiagramViewKey, "sequence"
	sequenceResult, err := cp.ExportAgreedDesignView(user, &export)
	require.NoError(t, err)
	assert.Contains(t, sequenceResult.Svg, "sequence-lifeline")
	assert.Contains(t, sequenceResult.Svg, "Ping first service")
	export.ViewKey = spatial
	_, err = cp.ExportAgreedDesignView(user, &export)
	require.ErrorContains(t, err, "no sequence diagram")
}
