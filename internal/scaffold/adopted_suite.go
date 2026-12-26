// This file renders a first test module for a project that already has a system.
package scaffold

import (
	"fmt"

	"github.com/goadesign/highbay/internal/designeval"
	"github.com/goadesign/highbay/internal/gomod"
)

// AdoptedSuite renders the first test module for an existing project from
// its module path. Story refresh resolves dependencies against its design.
func AdoptedSuite(modulePath, highbayVersion, projectSums string) (map[string]string, error) {
	major, err := gomod.LocalModuleMajor(modulePath)
	if err != nil {
		return nil, err
	}
	if _, err := gomod.LocalModuleMajor(designeval.TestModulePath(modulePath)); err != nil {
		return nil, fmt.Errorf("the design compiler cannot load the adjacent test module: %w", err)
	}
	d, err := moduleData(modulePath, highbayVersion)
	if err != nil {
		return nil, err
	}
	d.ParentVersion = major + ".0.0"
	d.Adopted = true
	files := map[string]string{SuiteDir + "/go.sum": projectSums}
	err = visitTemplates(blankTemplates+"/eval", d, func(name string, content []byte) error {
		files[SuiteDir+"/"+name] = string(content)
		return nil
	}, func(string) bool { return true })
	return files, err
}
