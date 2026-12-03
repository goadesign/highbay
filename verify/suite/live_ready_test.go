// These tests exercise the verifier's readiness decoder across both supported
// evaluator message shapes.
package suite

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDecodeLiveReady(t *testing.T) {
	const origin = "http://127.0.0.1:4100"
	legacy := `{"url":"` + origin + `"}`
	ready, err := DecodeLiveReady([]byte(legacy))
	require.NoError(t, err)
	assert.Equal(t, LiveReady{URL: origin}, ready)

	const svc = `"url":"` + origin + `"`
	const cluster = `{"url":"` + origin + `","services":`
	for _, tc := range []struct {
		name, message, reason string
	}{
		{"non-loopback service", cluster + `{"app":{"url":"http://10.0.0.5:4101","prompt_ids":[]}}}`, "origin"},
		{"unknown field", `{"url":"` + origin + `","extra":true}`, "unknown field"},
		{"two messages", legacy + legacy, "exactly one"},
		{"missing list", cluster + `{"app":{` + svc + `}}}`, "prompt_ids must be a list"},
		{"duplicate ID in one service", cluster + `{"app":{` + svc + `,"prompt_ids":["same","same"]}}}`, "duplicate prompt ID"},
		{"entry point missing", cluster + `{"worker":{"url":"http://127.0.0.1:4101","prompt_ids":[]}}}`, "entry point must name a ready service"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecodeLiveReady([]byte(tc.message))
			assert.ErrorContains(t, err, tc.reason)
		})
	}
}
