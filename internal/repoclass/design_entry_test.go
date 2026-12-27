package repoclass

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestGoaDesignEntry exercises entry selection without loading or running
// any of the source snippets.
func TestGoaDesignEntry(t *testing.T) {
	const api = `package api
import goa "goa.design/goa/v3/dsl"
var _ = goa.API("orders", func(){})
`
	const service = `package orders
import . "goa.design/goa/v3/dsl"
var _ = Service("orders", func(){})
`
	const unused = `package example
import . "goa.design/goa/v3/dsl"
func unused() { API("unused", func(){}) }
`
	const malformed = `package api
import . "goa.design/goa/v3/dsl"
var _ = API(
`
	for _, tc := range []struct {
		name, want, errText string
		files               map[string]string
	}{
		{
			name: "conventional entry can assemble imported packages",
			files: map[string]string{
				"design/design.go":                  "package design\nimport _ \"example.com/shop/services/orders/design\"",
				"services/orders/design/design.go":  service,
				"services/billing/design/design.go": service,
			},
			want: "design",
		},
		{
			name: "an established conventional entry takes precedence",
			files: map[string]string{
				"design/design.go":           api,
				"design/targetprompt/api.go": api,
			},
			want: "design",
		},
		{
			name: "an unrelated package comment does not hide the API",
			files: map[string]string{
				"design/doc.go":        "// Package design contains project design notes.\npackage design\n",
				"api/public/design.go": api,
			},
			want: "api/public",
		},
		{
			name: "one API chooses an entry alongside service packages",
			files: map[string]string{
				"api/public/design.go":              api,
				"services/orders/design/design.go":  service,
				"services/billing/design/design.go": service,
				"gen/old/design.go":                 api,
				"api/other/design_test.go":          api,
			},
			want: "api/public",
		},
		{
			name:  "one service without an API",
			files: map[string]string{"api/public/design.go": service, "examples/unused.go": unused},
			want:  "api/public",
		},
		{
			name: "two API entries are ambiguous",
			files: map[string]string{
				"api/mobile/design.go": api,
				"api/public/design.go": api,
				"design/doc.go":        "// Package design contains project design notes.\npackage design\n",
			},
			errText: "more than one Goa design package can be the entry: api/mobile, api/public",
		},
		{
			name: "two standalone services are ambiguous without an entry",
			files: map[string]string{
				"api/mobile/design.go": service,
				"api/public/design.go": service,
			},
			errText: "more than one Goa design package can be the entry: api/mobile, api/public",
		},
		{
			name:    "an unused function does not register an entry",
			files:   map[string]string{"examples/unused.go": unused},
			errText: "no Goa design package found",
		},
		{
			name: "a malformed design candidate requires a source fix",
			files: map[string]string{
				"api/mobile/design.go": malformed,
				"api/public/design.go": api,
			},
			errText: "read Goa design declarations in api/mobile/design.go",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := GoaDesignEntry(tc.files)
			if tc.errText != "" {
				require.ErrorContains(t, err, tc.errText)
				assert.Empty(t, got)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}
