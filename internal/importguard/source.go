// This file shares the inventory contract with the target's generator program,
// which resolves dependencies from the user's module.
package importguard

import _ "embed"

// GeneratorInventorySource is the declaration and decoder for the inventory
// file. The standalone generator compiles it with its other source files.
//
//go:embed inventory.go
var GeneratorInventorySource string

// ServicePackageOwnershipSource is the declaration shared by the generator
// and the proposal evaluator, which both compile with the target's Goa version.
//
//go:embed service_package_ownership.go
var ServicePackageOwnershipSource string
