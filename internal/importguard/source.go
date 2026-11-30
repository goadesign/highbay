// This file shares the inventory contract with the target's generator program,
// which resolves dependencies from the user's module.
package importguard

import _ "embed"

// GeneratorInventorySource is the declaration and decoder for the inventory
// file. The standalone generator compiles it with its other source files.
//
//go:embed inventory.go
var GeneratorInventorySource string
