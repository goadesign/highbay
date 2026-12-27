// This file names the adjacent test module that Highbay writes and recognizes.
package gomod

import "strings"

// TestModuleDir holds the project's Highbay test module.
const TestModuleDir = "eval"

// TestModulePath returns the module path Highbay declares in eval/go.mod.
// For gopkg.in projects, Go requires the final .vN suffix on the test
// module itself. For example, gopkg.in/shop.v2 uses gopkg.in/shop.v2/eval.v0.
func TestModulePath(parentModule string) string {
	modulePath := parentModule + "/" + TestModuleDir
	if strings.HasPrefix(parentModule, "gopkg.in/") {
		return modulePath + ".v0"
	}
	return modulePath
}
