// This file verifies that every browser control or drawer label quoted in
// server-authored user guidance exists as an exact rendered JSX text node or
// string literal (excluding comments and identifier substrings) in the Studio
// UI TSX sources, preventing server recovery messages from naming stale or
// non-existent UI labels.
package controlplane

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	genhighbay "github.com/goadesign/highbay/gen/highbay"
)

func TestServerQuotedUILabelsExistVerbatimInStudioSource(t *testing.T) {
	t.Parallel()

	studioDir := filepath.Join("..", "..", "ui", "checkpoint", "src", "studio")
	entries, err := os.ReadDir(studioDir)
	require.NoError(t, err)

	files := make(map[string]string, len(entries))
	renderedFrom := func(sources map[string]string) map[string]bool {
		out := make(map[string]bool)
		for _, src := range sources {
			for _, tok := range extractRenderedTSXLabels(src) {
				out[tok] = true
			}
		}
		return out
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".tsx") {
			continue
		}
		raw, readErr := os.ReadFile(filepath.Join(studioDir, entry.Name()))
		require.NoError(t, readErr)
		files[entry.Name()] = string(raw)
	}
	rendered := renderedFrom(files)
	require.NotEmpty(t, rendered)

	// Sanity-check that comment-only or identifier-substring tokens are NOT matched,
	// and that renaming the visible bar button or TryLive Model heading breaks the check.
	assert.False(t, rendered["ModelViewer"], "component names must not match rendered text")
	assert.False(t, rendered["Approve & Merge"], "bar button renders \"Approve & Merge…\", not bare comment text")

	mutatedBar := make(map[string]string, len(files))
	for k, v := range files {
		mutatedBar[k] = v
	}
	mutatedBar["studio-bar.tsx"] = strings.ReplaceAll(mutatedBar["studio-bar.tsx"], `"Approve & Merge…"`, `"Land change…"`)
	assert.False(t, renderedFrom(mutatedBar)["Approve & Merge…"], "renaming studio-bar.tsx button must fail label check")

	mutatedModel := make(map[string]string, len(files))
	for k, v := range files {
		mutatedModel[k] = v
	}
	mutatedModel["try-live.tsx"] = strings.ReplaceAll(mutatedModel["try-live.tsx"], ">Model<", ">LLM<")
	assert.False(t, renderedFrom(mutatedModel)["Model"], "renaming try-live.tsx Model heading must fail label check")

	// Every UI label referenced in server recovery messages must appear as a
	// whole rendered JSX text node or string literal in Studio TSX components.
	for _, label := range []string{
		"Verification evidence",
		"Check again",
		"Approve & Merge…",
		"Try it live",
		"Model",
		"Start the agents",
	} {
		assert.True(t, rendered[label], "Studio TSX must render exact UI label %q", label)
	}

	// Verify the live server constants and helpers emit the exact Studio labels
	// and none of the retired pre-Studio labels.
	assert.Contains(t, msgLiveModelRequired, "under Model in Try it live on the views page")
	assert.NotContains(t, msgLiveModelRequired, "Try Live")

	teamStep := buildTeamStep("")
	assert.Contains(t, teamStep, "Start the agents")
	assert.NotContains(t, teamStep, "Start workers")

	target := &promotionTargetStub{artifactsErr: errors.New("unreadable release dir")}
	cp := newControlPlane(t, buildFixtureOptions(t, Options{
		BuildCacheDir:   t.TempDir(),
		Verification:    verificationConfig(t),
		PromotionTarget: target,
	}))
	alice := WithPrincipal(t.Context(), Principal{ID: "alice@example.com", CallerID: "alice@example.com", Kind: CallerUser})
	saveStoredCardBuildFixture(t, cp, &genhighbay.ApprovalItem{
		ApprovedBy:      "alice@example.com",
		ReportDigest:    strings.Repeat("d", 64),
		CandidateCommit: strings.Repeat("c", 40),
		SuiteID:         "orders",
		SuiteCommit:     strings.Repeat("b", 40),
		Environment:     "sim",
		Artifacts:       map[string]string{"orders": strings.Repeat("e", 64)},
		ScenarioCount:   5,
	})
	got, err := cp.GetChange(alice, &genhighbay.GetChangePayload{ChangeID: "chg"})
	require.NoError(t, err)
	require.NotNil(t, got.UnverifiedApproval)
	assert.Contains(t, got.UnverifiedApproval.Reason, "Check again in Verification evidence")
	assert.Contains(t, got.UnverifiedApproval.Reason, "Approve & Merge")
	for _, retired := range []string{"Check current approval", "Approve this result", "Proof view", "Live target view"} {
		assert.NotContains(t, got.UnverifiedApproval.Reason, retired)
	}
}

// extractRenderedTSXLabels strips // and /* ... */ comments from src and returns
// exact JS string literals ("..." / '...') and trimmed JSX text segments (>text<).
// English apostrophes inside JSX text (such as "run's") are preserved as text
// rather than opening JS single-quoted string literals.
func extractRenderedTSXLabels(src string) []string {
	clean := stripTSXComments(src)
	var labels []string
	braceDepth := 0

	for i := 0; i < len(clean); i++ {
		ch := clean[i]
		if ch == '{' {
			braceDepth++
			continue
		}
		if ch == '}' && braceDepth > 0 {
			braceDepth--
			continue
		}
		if ch == '"' || ch == '\'' {
			quote := ch
			var lit strings.Builder
			i++
			for i < len(clean) && clean[i] != quote && clean[i] != '\n' {
				if clean[i] == '\\' && i+1 < len(clean) {
					i++
				}
				lit.WriteByte(clean[i])
				i++
			}
			if i < len(clean) && clean[i] == quote {
				if s := strings.TrimSpace(lit.String()); s != "" {
					labels = append(labels, s)
				}
			}
			continue
		}
		if ch == '>' && (i == 0 || clean[i-1] != '=') {
			end := strings.IndexByte(clean[i+1:], '<')
			if end < 0 {
				continue
			}
			seg := clean[i+1 : i+1+end]
			if !strings.ContainsAny(seg, "{}>=") {
				if trimmed := strings.TrimSpace(seg); trimmed != "" {
					labels = append(labels, trimmed)
				}
				i += end
			}
		}
	}
	return labels
}

// stripTSXComments removes // line comments and /* ... */ block comments while
// preserving single-line "..." and '...' literals and multiline `...` templates.
func stripTSXComments(src string) string {
	var out strings.Builder
	out.Grow(len(src))
	for i := 0; i < len(src); i++ {
		ch := src[i]
		if ch == '"' || ch == '\'' || ch == '`' {
			quote := ch
			out.WriteByte(ch)
			i++
			for i < len(src) {
				if quote != '`' && src[i] == '\n' {
					out.WriteByte('\n')
					break
				}
				out.WriteByte(src[i])
				if src[i] == '\\' && i+1 < len(src) {
					i++
					out.WriteByte(src[i])
					i++
					continue
				}
				if src[i] == quote {
					break
				}
				i++
			}
			continue
		}
		if ch == '/' && i+1 < len(src) && src[i+1] == '/' {
			i += 2
			for i < len(src) && src[i] != '\n' {
				i++
			}
			out.WriteByte('\n')
			continue
		}
		if ch == '/' && i+1 < len(src) && src[i+1] == '*' {
			i += 2
			for i+1 < len(src) && !(src[i] == '*' && src[i+1] == '/') {
				i++
			}
			i++
			continue
		}
		out.WriteByte(ch)
	}
	return out.String()
}
