// This file defines the module and command paths shared by Highbay and the
// system's evaluator generator. The generator compiles it inside its own
// harness, so these rules depend only on the standard library.
package designeval

import (
	"go/token"
	"path"
)

const (
	// TestModuleDir is the folder, inside a service module, that holds
	// Highbay's test module: highbay init makes the module <service module>/eval
	// there.
	TestModuleDir = "eval"
	// AcceptancePackage is the evaluator module's package of authored Hooks
	// and the New function that constructs them with its generated harness.
	AcceptancePackage = "acceptance"
)

// ValidServiceName reports whether name can name a service in Highbay's layout:
// lowercase ASCII letters and digits, starting with a letter, and neither a Go
// keyword nor main. Existing evaluator commands also use this naming rule.
func ValidServiceName(name string) bool {
	if name == "main" || !token.IsIdentifier(name) {
		return false
	}
	for i, r := range name {
		if !('a' <= r && r <= 'z' || i > 0 && '0' <= r && r <= '9') {
			return false
		}
	}
	return true
}

// TestModulePath returns the Go module declared by the adjacent test module.
// For example, the tests for example.com/shop use example.com/shop/eval.
func TestModulePath(parentModule string) string {
	return parentModule + "/" + TestModuleDir
}

// SuiteCommandPackage returns the package, relative to the test module, of
// the evaluator program for a validated parent module. Existing service-shaped
// names keep their package (example.com/shop gives ./gen/cmd/shop-evals).
// Other modules use ./gen/cmd/highbay-evals. The program gets the project's
// actual services from its generated topology.
func SuiteCommandPackage(parentModule string) string {
	name := path.Base(parentModule)
	if ValidServiceName(name) {
		return "./gen/cmd/" + name + "-evals"
	}
	return "./gen/cmd/highbay-evals"
}
