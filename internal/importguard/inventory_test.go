// These tests exercise invalid generation-owned package inventories.
package importguard

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestParseInventoryRefusesInvalidPackageOwnership(t *testing.T) {
	const entry = `{"generated":["gen/intake"],"clients":[]}`
	for _, tc := range []struct {
		name, data, message string
	}{
		{"invalid JSON", `{"intake":`, "read gen/highbay_imports.json"},
		{"object required", `null`, "one package inventory object"},
		{"extra JSON", `{} {}`, "one package inventory object"},
		{"duplicate service", `{"intake":` + entry + `,"intake":` + entry + `}`, `repeats service "intake"`},
		{"unknown field", `{"intake":{"generated":[],"clients":[],"network":true}}`, "unknown field"},
		{"outside service", `{"../intake":` + entry + `}`, "invalid package ownership"},
		{"missing client list", `{"intake":{"generated":[]}}`, "invalid package ownership"},
		{"outside generated tree", `{"intake":{"generated":["other/type"],"clients":[]}}`, "invalid generated import"},
		{"invalid client package name", `{"intake":{"generated":[],"clients":["type"]}}`, "invalid client package"},
		{"unknown external client", `{"intake":{"generated":[],"clients":[],"external_clients":["sdk"]}}`, "undeclared external client"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseInventory([]byte(tc.data))
			assert.ErrorContains(t, err, tc.message)
		})
	}
}
