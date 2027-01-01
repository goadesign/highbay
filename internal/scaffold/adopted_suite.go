// This file renders a first test module for a project that already has a system.
package scaffold

// AdoptedSuite renders the first test module for an existing project from
// its module path and selected Goa entry. Story refresh resolves dependencies
// against that design.
func AdoptedSuite(modulePath, entryDir, highbayVersion, projectSums string) (map[string]string, error) {
	d, err := moduleData(modulePath, entryDir)
	if err != nil {
		return nil, err
	}
	if err := pinSuiteVersion(&d, highbayVersion); err != nil {
		return nil, err
	}
	files := map[string]string{SuiteDir + "/go.sum": projectSums}
	err = visitTemplates(blankTemplates+"/eval", d, func(name string, content []byte) error {
		files[SuiteDir+"/"+name] = string(content)
		return nil
	}, func(string) bool { return true })
	return files, err
}
