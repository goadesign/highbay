// These tests exercise invalid generation-owned package inventories.
package importguard

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Report every invalid location in service order, including a shared
// directory only once. An incomplete inventory provides no ownership data.
func TestParseInventoryRejectsMissingServiceLocation(t *testing.T) {
	inventory, err := ParseInventory([]byte(`{
		"intake":{"service_package":"gen/intake","generated":[],"clients":[]},
		"billing":{"service_package":"gen/billing","composition":"project","implementation_dir":"shared","command_dir":"cmd/billing","generated":[],"clients":[]},
		"alerts":{"service_package":"gen/alerts","composition":"project","implementation_dir":"shared","command_dir":"cmd/alerts","generated":[],"clients":[]}
	}`))
	assert.EqualError(t, err, InventoryPath+`: services "alerts" and "billing" share shared
invalid implementation directory "" for service "intake"`)
	assert.Nil(t, inventory)
}

func TestParseInventoryRefusesInvalidPackageOwnership(t *testing.T) {
	const entry = `{"service_package":"gen/intake","composition":"highbay","implementation_dir":"services/intake","command_dir":"services/intake/cmd/intake","generated":[],"clients":[]}`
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
		{"invalid service package", `{"intake":{"service_package":"gen/peer/nested","composition":"highbay","implementation_dir":"services/intake","command_dir":"services/intake/cmd/intake","generated":[],"clients":[]}}`, "invalid generated service package"},
		{"outside generated tree", `{"intake":{"service_package":"gen/intake","composition":"highbay","implementation_dir":"services/intake","command_dir":"services/intake/cmd/intake","generated":["other/type"],"clients":[]}}`, "invalid generated import"},
		{"invalid client package name", `{"intake":{"service_package":"gen/intake","composition":"highbay","implementation_dir":"services/intake","command_dir":"services/intake/cmd/intake","generated":[],"clients":["type"]}}`, "invalid client package"},
		{"unknown external client", `{"intake":{"service_package":"gen/intake","composition":"highbay","implementation_dir":"services/intake","command_dir":"services/intake/cmd/intake","generated":[],"clients":[],"external_clients":["sdk"]}}`, "undeclared external client"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseInventory([]byte(tc.data))
			assert.ErrorContains(t, err, tc.message)
		})
	}
}
