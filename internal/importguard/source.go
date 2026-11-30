// This file shares the inventory contract with the target's generator program,
// which resolves dependencies from the user's module.
package importguard

import _ "embed"

// GeneratorInventorySource is the declaration and decoder for the inventory
// file. The standalone generator compiles it with its other source files.
//
//go:embed inventory.go
var GeneratorInventorySource string

// GeneratorExternalMockSource renders a builder-owned client's mock in the
// staged generator with the same code used by read-only checks.
//
//go:embed external_mock.go
var GeneratorExternalMockSource string
