//go:build browser

// This file exercises agreed exports against the real Model browser renderer.
package controlplane

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

// TestExportAgreedDesignViewUsesSavedDesignInARealBrowser opens an archived agreement after
// an outside layout save and a later agreement. It checks the archived spatial
// layout and the evaluated flow's sequence.
func TestExportAgreedDesignViewUsesSavedDesignInARealBrowser(t *testing.T) {
	repo := realTempDir(t)
	require.NoError(t, initCommittedFixtureGit(repo))
	cp := newControlPlane(t, Options{WorkspaceDir: repo})
	owner := cp.team.Owner
	user := asCaller(owner, CallerUser)
	guide := asCaller(owner, CallerGuide)
	const spatial = "containers"
	const originalFlow = "Send alerts to the incident lead"
	const laterFlow = "Record the alert before rollback"
	const layout = `{"containers":{
		"intake":{"x":500,"y":600},
		"commander":{"x":2500,"y":600},
		"e-alert_handoff":[{"x":1500,"y":620}]
	}}`
	const model = `{
		"name":"Incident Platform",
		"model":{"softwareSystems":[{"id":"incidents","name":"Incident Platform","containers":[
			{"id":"intake","key":"intake","name":"Intake","relationships":[
				{"id":"alert_handoff","key":"alert_handoff","sourceId":"intake","destinationId":"commander","description":"Sends an alert"}
			]},
			{"id":"commander","key":"commander","name":"Commander"}
		]}]},
		"views":{"containerViews":[{"key":"containers","softwareSystemId":"incidents",
			"elements":[{"id":"intake"},{"id":"commander"}],"relationships":[{"id":"alert_handoff"}]}]}
	}`
	// Only the compiler output is seeded. The project saves and archives both
	// agreements through the same operations it uses for an evaluated draft.
	seed := func(title, opID string) string {
		evaluation := baseStudioSystemEval()
		evaluation.ModelJSON = model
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
	firstOp := seed(originalFlow, strings.Repeat("a", 32))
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
	require.NoError(t, os.WriteFile(layoutPath, []byte(newLayout), 0o600))
	nextOp := seed(laterFlow, strings.Repeat("b", 32))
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
	t.Run("spatial layout", func(t *testing.T) {
		result, err := observeSVGExport(t, "spatial_layout", func() (*genhighbay.ExportAgreedDesignViewResult, error) {
			return cp.ExportAgreedDesignView(user, &export)
		})
		require.NoError(t, err)
		_, tail, found := strings.Cut(result.Svg, `<script type="application/json"><![CDATA[`)
		raw, _, closed := strings.Cut(tail, "]]></script>")
		require.True(t, found && closed, "spatial SVG did not contain the rendered layout")
		var diagram struct {
			Layout map[string]json.RawMessage `json:"layout"`
		}
		require.NoError(t, json.Unmarshal([]byte(raw), &diagram))
		assert.JSONEq(t, `{"x":500,"y":600}`, string(diagram.Layout["intake"]))
		var route []struct{ X, Y float64 }
		require.NoError(t, json.Unmarshal(diagram.Layout["e-alert_handoff"], &route))
		require.NotEmpty(t, route)
		assert.Equal(t, struct{ X, Y float64 }{X: 1500, Y: 620}, route[0])
	})

	t.Run("sequence", func(t *testing.T) {
		require.NotEmpty(t, snapshot.Flows)
		require.NotNil(t, snapshot.Flows[0].DiagramViewKey)
		export.ViewKey, export.Presentation = *snapshot.Flows[0].DiagramViewKey, "sequence"
		result, err := observeSVGExport(t, "sequence", func() (*genhighbay.ExportAgreedDesignViewResult, error) {
			return cp.ExportAgreedDesignView(user, &export)
		})
		require.NoError(t, err)
		assert.Contains(t, result.Svg, "sequence-lifeline")
		assert.Contains(t, result.Svg, originalFlow)
		assert.NotContains(t, result.Svg, laterFlow)
		export.ViewKey = spatial
		_, err = cp.ExportAgreedDesignView(user, &export)
		require.ErrorContains(t, err, "no sequence diagram")
	})
}

// observeSVGExport logs direct browser child identity, state, wait channel,
// and CPU/fault/read counters at +1s and +8s on hosted Linux Actions runs,
// joining immediately on return with zero added wait.
func observeSVGExport[T any](t *testing.T, subtest string, fn func() (T, error)) (T, error) {
	t.Helper()
	if runtime.GOOS != "linux" || os.Getenv("GITHUB_ACTIONS") != "true" {
		return fn()
	}
	var out T
	err := runSVGExportProbe(t, subtest, "/proc", []time.Duration{time.Second, 8 * time.Second}, func() error {
		var callErr error
		out, callErr = fn()
		return callErr
	})
	return out, err
}

// runSVGExportProbe samples new direct children under procRoot at offsets while
// fn executes and logs samples plus a boolean-error summary after joining.
func runSVGExportProbe(
	t *testing.T, subtest, procRoot string, offsets []time.Duration, fn func() error,
) error {
	t.Helper()
	start := time.Now()
	base, _ := procDirectChildren(procRoot)
	stop := make(chan struct{})
	var (
		wg      sync.WaitGroup
		samples []string
	)
	wg.Go(func() {
		var prev time.Duration
		for _, off := range offsets {
			timer := time.NewTimer(max(off-prev, 0))
			prev = off
			select {
			case <-stop:
				timer.Stop()
				return
			case <-timer.C:
			}
			samples = append(samples, fmt.Sprintf(
				"svg_probe subtest=%s sample=%s elapsed_ms=%d children=%s",
				subtest, off.Round(time.Millisecond), time.Since(start).Milliseconds(),
				procNewChildren(procRoot, base),
			))
		}
	})
	err := fn()
	close(stop)
	wg.Wait()
	for _, s := range samples {
		t.Log(s)
	}
	t.Logf("svg_probe subtest=%s elapsed_ms=%d err=%t samples=%d",
		subtest, time.Since(start).Milliseconds(), err != nil, len(samples))
	return err
}

// procDirectChildren reads numeric direct-child PIDs across procRoot/self/task/*/children.
func procDirectChildren(procRoot string) (map[string]struct{}, bool) {
	paths, err := filepath.Glob(filepath.Join(procRoot, "self", "task", "*", "children"))
	if err != nil || len(paths) == 0 {
		return nil, false
	}
	out, ok := make(map[string]struct{}), false
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		ok = true
		for pid := range strings.FieldsSeq(string(raw)) {
			if _, err := strconv.ParseUint(pid, 10, 64); err == nil {
				out[pid] = struct{}{}
			}
		}
	}
	return out, ok
}

// procNewChildren summarizes up to 4 direct children spawned after base with
// allowlisted executable labels, /proc/<pid>/stat fields, wchan, and read_bytes.
func procNewChildren(procRoot string, base map[string]struct{}) string {
	cur, ok := procDirectChildren(procRoot)
	if !ok {
		return "unknown"
	}
	added := make([]string, 0, len(cur))
	for pid := range cur {
		if _, existed := base[pid]; !existed {
			added = append(added, pid)
		}
	}
	if len(added) == 0 {
		return "none"
	}
	slices.Sort(added)
	added = added[:min(len(added), 4)]
	parts := make([]string, 0, len(added))
	for _, pid := range added {
		dir := filepath.Join(procRoot, pid)
		exe := "unknown"
		if target, err := os.Readlink(filepath.Join(dir, "exe")); err == nil && target != "" {
			clean, deleted := strings.CutSuffix(target, " (deleted)")
			exe = "other"
			if clean == "/opt/google/chrome/chrome" {
				exe = "chrome"
			} else if clean == "/usr/local/share/chromium/chrome-linux/chrome" {
				exe = "chromium-snapshot"
			}
			if deleted {
				exe += "(deleted)"
			}
		}
		state, ticks, majflt := "unknown", "unknown", "unknown"
		if raw, err := os.ReadFile(filepath.Join(dir, "stat")); err == nil {
			if idx := bytes.LastIndexByte(raw, ')'); idx >= 0 {
				f := strings.Fields(string(raw[idx+1:]))
				if len(f) > 0 && len(f[0]) == 1 && f[0][0] >= 'A' && f[0][0] <= 'Z' {
					state = f[0]
				}
				if len(f) > 12 {
					if n, err := strconv.ParseUint(f[9], 10, 64); err == nil {
						majflt = strconv.FormatUint(n, 10)
					}
					u, ue := strconv.ParseUint(f[11], 10, 64)
					s, se := strconv.ParseUint(f[12], 10, 64)
					if ue == nil && se == nil {
						ticks = strconv.FormatUint(u+s, 10)
					}
				}
			}
		}
		wchan := "unknown"
		if raw, err := os.ReadFile(filepath.Join(dir, "wchan")); err == nil {
			s := strings.TrimSpace(string(raw))
			if s != "" && len(s) <= 48 && strings.IndexFunc(s, func(r rune) bool {
				return r < '!' || r > '~' || strings.ContainsRune(",;=\\/", r)
			}) < 0 {
				wchan = s
			}
		}
		readBytes := "unknown"
		if raw, err := os.ReadFile(filepath.Join(dir, "io")); err == nil {
			for line := range strings.SplitSeq(string(raw), "\n") {
				if val, ok := strings.CutPrefix(line, "read_bytes:"); ok {
					if n, err := strconv.ParseUint(strings.TrimSpace(val), 10, 64); err == nil {
						readBytes = strconv.FormatUint(n, 10)
					}
				}
			}
		}
		parts = append(parts, fmt.Sprintf(
			"exe=%s,state=%s,wchan=%s,cpu_ticks=%s,majflt=%s,read_bytes=%s",
			exe, state, wchan, ticks, majflt, readBytes,
		))
	}
	return strings.Join(parts, ";")
}
