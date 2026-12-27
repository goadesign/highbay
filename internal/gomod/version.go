// This file derives versions for local replacements of project modules.
package gomod

import (
	"fmt"

	"golang.org/x/mod/module"
)

// LocalModuleMajor validates a module path used with a local replacement
// and returns its required major version, or v0 when it has no version suffix.
// A local module need not have a downloadable module path.
func LocalModuleMajor(modulePath string) (string, error) {
	if err := module.CheckImportPath(modulePath); err != nil {
		return "", err
	}
	_, suffix, ok := module.SplitPathVersion(modulePath)
	if !ok {
		return "", fmt.Errorf("module path %q has an invalid major version suffix", modulePath)
	}
	if suffix == "" {
		return "v0", nil
	}
	return module.PathMajorPrefix(suffix), nil
}
