// This file defines the module and command paths shared by the local starter
// and the C4 evaluator generator. The generator compiles it inside its own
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
// keyword nor main. The service module's path ends in it, and the program the
// generator writes for its test module is named after it.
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

// TestModuleService returns the service whose Highbay test module has the path
// modulePath, <service module>/eval, and whether modulePath is one: its last
// element is TestModuleDir and the element before it is a ValidServiceName.
// For example, example.com/shop/eval gives shop.
func TestModuleService(modulePath string) (string, bool) {
	serviceModule, dir := path.Split(modulePath)
	if dir != TestModuleDir || serviceModule == "" {
		return "", false
	}
	service := path.Base(serviceModule)
	if !ValidServiceName(service) {
		return "", false
	}
	return service, true
}

// SuiteCommandPackage returns the package, relative to the test module, of
// the program the generator writes for service's test module: the suite
// command that builds the module's evaluation suite from the generated tests
// and the author's acceptance package. For example, shop gives
// ./gen/cmd/shop-evals.
func SuiteCommandPackage(service string) string {
	return "./gen/cmd/" + service + "-evals"
}
